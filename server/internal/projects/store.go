package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Pool defines the interface for database pool operations.
// This allows for mocking in tests using pgxmock.
type Pool interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Close()
}

// Errors returned by the project store.
var (
	ErrProjectNotFound      = errors.New("project not found")
	ErrDuplicateName        = errors.New("project name already exists")
	ErrDuplicateNamespace   = errors.New("target namespace already exists")
	ErrDuplicateServiceName = errors.New("service name already exists")
	ErrInvalidName          = errors.New("invalid project name: must be lowercase alphanumeric with dashes")
)

// DNS-1123 subdomain name pattern for Kubernetes resources
var namePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// Store exposes project persistence operations.
type Store interface {
	Create(ctx context.Context, req CreateProjectRequest) (*Project, error)
	Get(ctx context.Context, id uuid.UUID) (*Project, error)
	GetByName(ctx context.Context, name string) (*Project, error)
	GetByServiceName(ctx context.Context, serviceName string) (*Project, error)
	List(ctx context.Context, filter ListFilter) ([]Project, error)
	Update(ctx context.Context, id uuid.UUID, req UpdateProjectRequest) (*Project, error)
	UpdateAndRestart(ctx context.Context, id uuid.UUID, req UpdateProjectRequest, message string) (*Project, error)
	Delete(ctx context.Context, id uuid.UUID) error
	HardDelete(ctx context.Context, id uuid.UUID) error

	// Status updates
	SetStatus(ctx context.Context, id uuid.UUID, status ProjectStatus, message string) error
	SetPaused(ctx context.Context, id uuid.UUID, paused bool) error
	UpdateHealthCheck(ctx context.Context, id uuid.UUID, podIP string) error
	UpdateLastActivity(ctx context.Context, projectName string) error

	// SetPendingChanges stores the drift check result for a project
	// (cluster-services-1024). Nil or empty clears it.
	SetPendingChanges(ctx context.Context, id uuid.UUID, changes []PendingChange) error

	// AutoFollowImage moves an idle project from fromTag to toTag and sets it
	// to updating, in one conditional UPDATE (cluster-services-1376). It only
	// applies while the project is running, unpaused, opted in, still on
	// fromTag, has had no activity since idleBefore, and has no open gateway
	// tab. It reports whether the row changed; false means one of those
	// conditions did not hold, and nothing was written.
	AutoFollowImage(ctx context.Context, id uuid.UUID, fromTag, toTag string, idleBefore time.Time) (bool, error)

	// List projects by status for controller reconciliation
	ListByStatuses(ctx context.Context, statuses []ProjectStatus) ([]Project, error)

	// Dashboard methods
	GetStatusCounts(ctx context.Context) (map[ProjectStatus]int, error)
	GetRecentlyFailed(ctx context.Context, since time.Time, limit int) ([]Project, error)
}

// PGStore is a pgx-backed Store implementation.
type PGStore struct {
	pool            Pool
	targetNamespace string // Target namespace for all projects (from controller config)
}

// NewStore creates a new store using its own connection pool.
func NewStore(ctx context.Context, config *pgxpool.Config, targetNamespace string) (*PGStore, error) {
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("project store connect: %w", err)
	}
	return &PGStore{pool: pool, targetNamespace: targetNamespace}, nil
}

// Close releases the connection pool.
func (s *PGStore) Close() {
	if s.pool != nil {
		s.pool.Close()
	}
}

// NewStoreFromPool reuses an existing pool.
func NewStoreFromPool(pool *pgxpool.Pool, targetNamespace string) *PGStore {
	return &PGStore{pool: pool, targetNamespace: targetNamespace}
}

// NewStoreWithPool creates a PGStore with a pre-configured pool.
// This is primarily used for testing with mock pools.
func NewStoreWithPool(pool Pool, targetNamespace string) *PGStore {
	return &PGStore{pool: pool, targetNamespace: targetNamespace}
}

func (s *PGStore) Create(ctx context.Context, req CreateProjectRequest) (*Project, error) {
	// Validate name
	if !namePattern.MatchString(req.Name) {
		return nil, ErrInvalidName
	}

	// Apply defaults
	req.ApplyDefaults()

	// Generate IDs and derived values
	id := uuid.New()
	sessionID := uuid.New()
	targetNamespace := s.targetNamespace
	if targetNamespace == "" {
		// Fallback for legacy behavior if no namespace configured
		targetNamespace = fmt.Sprintf("kubetty-%s", req.Name)
	}
	serviceName := ComputeServiceName(req.Name)

	// Serialize JSON fields
	adminNS, _ := json.Marshal(req.AdminNamespaces)
	readNS, _ := json.Marshal(req.ReadNamespaces)
	envVars, _ := json.Marshal(req.EnvVars)

	const stmt = `
INSERT INTO kubetty_projects (
    id, name, display_name, description, icon,
    target_namespace, service_name, session_id, user_name,
    cpu_request, cpu_limit, memory_request, memory_limit,
    storage_size, storage_class,
    admin_namespaces, read_namespaces,
    max_tabs_per_client, max_tabs_total, session_mode,
    dind_enabled, gui_enabled, gui_resolution, gui_vnc_port,
    env_vars,
    image_repository, image_tag,
    status, github_repo
)
VALUES (
    $1, $2, $3, $4, $5,
    $6, $7, $8, $9,
    $10, $11, $12, $13,
    $14, $15,
    $16, $17,
    $18, $19, $20,
    $21, $22, $23, $24,
    $25,
    $26, $27,
    'pending', $28
)
RETURNING id, name, display_name, description, icon,
    target_namespace, service_name, session_id, user_name,
    cpu_request, cpu_limit, memory_request, memory_limit,
    storage_size, storage_class,
    admin_namespaces, read_namespaces,
    max_tabs_per_client, max_tabs_total, session_mode,
    dind_enabled, gui_enabled, gui_resolution, gui_vnc_port,
    env_vars,
    image_repository, image_tag,
    status, status_message, last_health_check, last_activity, pod_ip, paused,
    created_at, updated_at, deleted_at,
    pending_changes, drift_checked_at, image_auto_follow, COALESCE(github_repo, '')`

	row := s.pool.QueryRow(ctx, stmt,
		id, req.Name, req.DisplayName, nullIfEmpty(req.Description), nullIfEmpty(req.Icon),
		targetNamespace, serviceName, sessionID, req.UserName,
		req.CPURequest, req.CPULimit, req.MemoryRequest, req.MemoryLimit,
		req.StorageSize, req.StorageClass,
		adminNS, readNS,
		req.MaxTabsPerClient, req.MaxTabsTotal, req.SessionMode,
		*req.DinDEnabled, *req.GUIEnabled, req.GUIResolution, req.GUIVNCPort,
		envVars,
		req.ImageRepository, req.ImageTag,
		nullIfEmpty(req.GitHubRepo),
	)

	return scanProject(row)
}

func (s *PGStore) Get(ctx context.Context, id uuid.UUID) (*Project, error) {
	const stmt = `
SELECT id, name, display_name, description, icon,
    target_namespace, service_name, session_id, user_name,
    cpu_request, cpu_limit, memory_request, memory_limit,
    storage_size, storage_class,
    admin_namespaces, read_namespaces,
    max_tabs_per_client, max_tabs_total, session_mode,
    dind_enabled, gui_enabled, gui_resolution, gui_vnc_port,
    env_vars,
    image_repository, image_tag,
    status, status_message, last_health_check, last_activity, pod_ip, paused,
    created_at, updated_at, deleted_at,
    pending_changes, drift_checked_at, image_auto_follow, COALESCE(github_repo, '')
FROM kubetty_projects
WHERE id = $1 AND deleted_at IS NULL`

	row := s.pool.QueryRow(ctx, stmt, id)
	return scanProject(row)
}

func (s *PGStore) GetByName(ctx context.Context, name string) (*Project, error) {
	const stmt = `
SELECT id, name, display_name, description, icon,
    target_namespace, service_name, session_id, user_name,
    cpu_request, cpu_limit, memory_request, memory_limit,
    storage_size, storage_class,
    admin_namespaces, read_namespaces,
    max_tabs_per_client, max_tabs_total, session_mode,
    dind_enabled, gui_enabled, gui_resolution, gui_vnc_port,
    env_vars,
    image_repository, image_tag,
    status, status_message, last_health_check, last_activity, pod_ip, paused,
    created_at, updated_at, deleted_at,
    pending_changes, drift_checked_at, image_auto_follow, COALESCE(github_repo, '')
FROM kubetty_projects
WHERE name = $1 AND deleted_at IS NULL`

	row := s.pool.QueryRow(ctx, stmt, name)
	return scanProject(row)
}

func (s *PGStore) GetByServiceName(ctx context.Context, serviceName string) (*Project, error) {
	const stmt = `
SELECT id, name, display_name, description, icon,
    target_namespace, service_name, session_id, user_name,
    cpu_request, cpu_limit, memory_request, memory_limit,
    storage_size, storage_class,
    admin_namespaces, read_namespaces,
    max_tabs_per_client, max_tabs_total, session_mode,
    dind_enabled, gui_enabled, gui_resolution, gui_vnc_port,
    env_vars,
    image_repository, image_tag,
    status, status_message, last_health_check, last_activity, pod_ip, paused,
    created_at, updated_at, deleted_at,
    pending_changes, drift_checked_at, image_auto_follow, COALESCE(github_repo, '')
FROM kubetty_projects
WHERE service_name = $1 AND deleted_at IS NULL`

	row := s.pool.QueryRow(ctx, stmt, serviceName)
	return scanProject(row)
}

func (s *PGStore) List(ctx context.Context, filter ListFilter) ([]Project, error) {
	query := `
SELECT id, name, display_name, description, icon,
    target_namespace, service_name, session_id, user_name,
    cpu_request, cpu_limit, memory_request, memory_limit,
    storage_size, storage_class,
    admin_namespaces, read_namespaces,
    max_tabs_per_client, max_tabs_total, session_mode,
    dind_enabled, gui_enabled, gui_resolution, gui_vnc_port,
    env_vars,
    image_repository, image_tag,
    status, status_message, last_health_check, last_activity, pod_ip, paused,
    created_at, updated_at, deleted_at,
    pending_changes, drift_checked_at, image_auto_follow, COALESCE(github_repo, '')
FROM kubetty_projects
WHERE 1=1`

	args := []interface{}{}
	argN := 1

	if !filter.IncludeAll {
		query += " AND deleted_at IS NULL"
	}

	if filter.Status != "" {
		query += fmt.Sprintf(" AND status = $%d", argN)
		args = append(args, filter.Status)
		argN++
	}

	if filter.UserName != "" {
		query += fmt.Sprintf(" AND user_name = $%d", argN)
		args = append(args, filter.UserName)
		argN++
	}

	query += " ORDER BY created_at DESC"

	if filter.Limit > 0 {
		query += fmt.Sprintf(" LIMIT $%d", argN)
		args = append(args, filter.Limit)
		argN++
	}

	if filter.Offset > 0 {
		query += fmt.Sprintf(" OFFSET $%d", argN)
		args = append(args, filter.Offset)
	}

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	defer rows.Close()

	var projects []Project
	for rows.Next() {
		project, err := scanProjectRows(rows)
		if err != nil {
			return nil, err
		}
		projects = append(projects, *project)
	}
	return projects, rows.Err()
}

func (s *PGStore) ListByStatuses(ctx context.Context, statuses []ProjectStatus) ([]Project, error) {
	if len(statuses) == 0 {
		return []Project{}, nil
	}

	// Check if we're looking for deleting status - these have deleted_at set
	// because Delete() sets both deleted_at=NOW() and status='deleting'
	includeDeleting := false
	for _, status := range statuses {
		if status == StatusDeleting {
			includeDeleting = true
			break
		}
	}

	query := `
SELECT id, name, display_name, description, icon,
    target_namespace, service_name, session_id, user_name,
    cpu_request, cpu_limit, memory_request, memory_limit,
    storage_size, storage_class,
    admin_namespaces, read_namespaces,
    max_tabs_per_client, max_tabs_total, session_mode,
    dind_enabled, gui_enabled, gui_resolution, gui_vnc_port,
    env_vars,
    image_repository, image_tag,
    status, status_message, last_health_check, last_activity, pod_ip, paused,
    created_at, updated_at, deleted_at,
    pending_changes, drift_checked_at, image_auto_follow, COALESCE(github_repo, '')
FROM kubetty_projects
WHERE status = ANY($1)`

	// Only filter out deleted projects if we're not looking for deleting status
	if !includeDeleting {
		query += " AND deleted_at IS NULL"
	}

	query += " ORDER BY created_at ASC"

	// Convert to string slice for pgx
	statusStrings := make([]string, len(statuses))
	for i, s := range statuses {
		statusStrings[i] = string(s)
	}

	rows, err := s.pool.Query(ctx, query, statusStrings)
	if err != nil {
		return nil, fmt.Errorf("list projects by status: %w", err)
	}
	defer rows.Close()

	var projects []Project
	for rows.Next() {
		project, err := scanProjectRows(rows)
		if err != nil {
			return nil, err
		}
		projects = append(projects, *project)
	}
	return projects, rows.Err()
}

func (s *PGStore) Update(ctx context.Context, id uuid.UUID, req UpdateProjectRequest) (*Project, error) {
	setClauses, args := updateSetClauses(req, id)
	if len(setClauses) == 0 {
		return s.Get(ctx, id)
	}
	return s.update(ctx, setClauses, args)
}

// UpdateAndRestart saves req and sets the project to updating in one
// statement, so a failure leaves neither written.
func (s *PGStore) UpdateAndRestart(ctx context.Context, id uuid.UUID, req UpdateProjectRequest, message string) (*Project, error) {
	setClauses, args := updateSetClauses(req, id)
	setClauses = append(setClauses,
		fmt.Sprintf("status = $%d", len(args)+1),
		fmt.Sprintf("status_message = $%d", len(args)+2))
	args = append(args, StatusUpdating, nullIfEmpty(message))
	return s.update(ctx, setClauses, args)
}

// updateSetClauses builds the SET clauses for the fields present in req.
// args[0] is the project id, bound to $1.
func updateSetClauses(req UpdateProjectRequest, id uuid.UUID) ([]string, []interface{}) {
	setClauses := []string{}
	args := []interface{}{id}
	argN := 2

	if req.DisplayName != nil {
		setClauses = append(setClauses, fmt.Sprintf("display_name = $%d", argN))
		args = append(args, *req.DisplayName)
		argN++
	}
	if req.Description != nil {
		setClauses = append(setClauses, fmt.Sprintf("description = $%d", argN))
		args = append(args, nullIfEmpty(*req.Description))
		argN++
	}
	if req.Icon != nil {
		setClauses = append(setClauses, fmt.Sprintf("icon = $%d", argN))
		args = append(args, nullIfEmpty(*req.Icon))
		argN++
	}
	if req.CPURequest != nil {
		setClauses = append(setClauses, fmt.Sprintf("cpu_request = $%d", argN))
		args = append(args, *req.CPURequest)
		argN++
	}
	if req.CPULimit != nil {
		setClauses = append(setClauses, fmt.Sprintf("cpu_limit = $%d", argN))
		args = append(args, *req.CPULimit)
		argN++
	}
	if req.MemoryRequest != nil {
		setClauses = append(setClauses, fmt.Sprintf("memory_request = $%d", argN))
		args = append(args, *req.MemoryRequest)
		argN++
	}
	if req.MemoryLimit != nil {
		setClauses = append(setClauses, fmt.Sprintf("memory_limit = $%d", argN))
		args = append(args, *req.MemoryLimit)
		argN++
	}
	if req.StorageSize != nil {
		setClauses = append(setClauses, fmt.Sprintf("storage_size = $%d", argN))
		args = append(args, *req.StorageSize)
		argN++
	}
	if req.MaxTabsPerClient != nil {
		setClauses = append(setClauses, fmt.Sprintf("max_tabs_per_client = $%d", argN))
		args = append(args, *req.MaxTabsPerClient)
		argN++
	}
	if req.MaxTabsTotal != nil {
		setClauses = append(setClauses, fmt.Sprintf("max_tabs_total = $%d", argN))
		args = append(args, *req.MaxTabsTotal)
		argN++
	}
	if req.SessionMode != nil {
		setClauses = append(setClauses, fmt.Sprintf("session_mode = $%d", argN))
		args = append(args, *req.SessionMode)
		argN++
	}
	if req.DinDEnabled != nil {
		setClauses = append(setClauses, fmt.Sprintf("dind_enabled = $%d", argN))
		args = append(args, *req.DinDEnabled)
		argN++
	}
	if req.GUIEnabled != nil {
		setClauses = append(setClauses, fmt.Sprintf("gui_enabled = $%d", argN))
		args = append(args, *req.GUIEnabled)
		argN++
	}
	if req.GUIResolution != nil {
		setClauses = append(setClauses, fmt.Sprintf("gui_resolution = $%d", argN))
		args = append(args, *req.GUIResolution)
		argN++
	}
	if req.GUIVNCPort != nil {
		setClauses = append(setClauses, fmt.Sprintf("gui_vnc_port = $%d", argN))
		args = append(args, *req.GUIVNCPort)
		argN++
	}
	if req.EnvVars != nil {
		envJSON, _ := json.Marshal(req.EnvVars)
		setClauses = append(setClauses, fmt.Sprintf("env_vars = $%d", argN))
		args = append(args, envJSON)
		argN++
	}
	if req.ImageTag != nil {
		setClauses = append(setClauses, fmt.Sprintf("image_tag = $%d", argN))
		args = append(args, *req.ImageTag)
		argN++
	}
	if req.GitHubRepo != nil {
		setClauses = append(setClauses, fmt.Sprintf("github_repo = $%d", argN))
		args = append(args, nullIfEmpty(*req.GitHubRepo))
		argN++
	}
	if req.ImageAutoFollow != nil {
		setClauses = append(setClauses, fmt.Sprintf("image_auto_follow = $%d", argN))
		args = append(args, *req.ImageAutoFollow)
		argN++
	}

	return setClauses, args
}

func (s *PGStore) update(ctx context.Context, setClauses []string, args []interface{}) (*Project, error) {
	query := fmt.Sprintf(`
UPDATE kubetty_projects
SET %s
WHERE id = $1 AND deleted_at IS NULL
RETURNING id, name, display_name, description, icon,
    target_namespace, service_name, session_id, user_name,
    cpu_request, cpu_limit, memory_request, memory_limit,
    storage_size, storage_class,
    admin_namespaces, read_namespaces,
    max_tabs_per_client, max_tabs_total, session_mode,
    dind_enabled, gui_enabled, gui_resolution, gui_vnc_port,
    env_vars,
    image_repository, image_tag,
    status, status_message, last_health_check, last_activity, pod_ip, paused,
    created_at, updated_at, deleted_at,
    pending_changes, drift_checked_at, image_auto_follow, COALESCE(github_repo, '')`,
		joinStrings(setClauses, ", "))

	row := s.pool.QueryRow(ctx, query, args...)
	return scanProject(row)
}

func (s *PGStore) Delete(ctx context.Context, id uuid.UUID) error {
	const stmt = `
UPDATE kubetty_projects
SET deleted_at = NOW(), status = 'deleting'
WHERE id = $1 AND deleted_at IS NULL`

	tag, err := s.pool.Exec(ctx, stmt, id)
	if err != nil {
		return fmt.Errorf("delete project: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrProjectNotFound
	}
	return nil
}

func (s *PGStore) HardDelete(ctx context.Context, id uuid.UUID) error {
	const stmt = `DELETE FROM kubetty_projects WHERE id = $1`

	tag, err := s.pool.Exec(ctx, stmt, id)
	if err != nil {
		return fmt.Errorf("hard delete project: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrProjectNotFound
	}
	return nil
}

func (s *PGStore) SetStatus(ctx context.Context, id uuid.UUID, status ProjectStatus, message string) error {
	const stmt = `
UPDATE kubetty_projects
SET status = $2, status_message = $3
WHERE id = $1`

	tag, err := s.pool.Exec(ctx, stmt, id, status, nullIfEmpty(message))
	if err != nil {
		return fmt.Errorf("set project status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrProjectNotFound
	}
	return nil
}

func (s *PGStore) UpdateHealthCheck(ctx context.Context, id uuid.UUID, podIP string) error {
	const stmt = `
UPDATE kubetty_projects
SET last_health_check = NOW(), pod_ip = $2
WHERE id = $1 AND deleted_at IS NULL`

	tag, err := s.pool.Exec(ctx, stmt, id, nullIfEmpty(podIP))
	if err != nil {
		return fmt.Errorf("update health check: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrProjectNotFound
	}
	return nil
}

func (s *PGStore) UpdateLastActivity(ctx context.Context, projectName string) error {
	const stmt = `
UPDATE kubetty_projects
SET last_activity = NOW()
WHERE name = $1 AND deleted_at IS NULL`

	tag, err := s.pool.Exec(ctx, stmt, projectName)
	if err != nil {
		return fmt.Errorf("update last activity: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrProjectNotFound
	}
	return nil
}

func (s *PGStore) SetPaused(ctx context.Context, id uuid.UUID, paused bool) error {
	const stmt = `
UPDATE kubetty_projects
SET paused = $2, updated_at = NOW()
WHERE id = $1 AND deleted_at IS NULL`

	tag, err := s.pool.Exec(ctx, stmt, id, paused)
	if err != nil {
		return fmt.Errorf("set paused: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrProjectNotFound
	}
	return nil
}

// SetPendingChanges records the result of a drift check: the fields where the
// running Deployment differs from the DB row (nil or empty clears them) and the
// time of the check. Like the health check's UpdateHealthCheck, the row's
// updated_at trigger still fires on this write.
func (s *PGStore) SetPendingChanges(ctx context.Context, id uuid.UUID, changes []PendingChange) error {
	const stmt = `
UPDATE kubetty_projects
SET pending_changes = $2, drift_checked_at = NOW()
WHERE id = $1 AND deleted_at IS NULL`

	var payload interface{}
	if len(changes) > 0 {
		b, err := json.Marshal(changes)
		if err != nil {
			return fmt.Errorf("marshal pending changes: %w", err)
		}
		payload = b
	}

	tag, err := s.pool.Exec(ctx, stmt, id, payload)
	if err != nil {
		return fmt.Errorf("set pending changes: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrProjectNotFound
	}
	return nil
}

// autoFollowImageStmt is the whole safety check for an automatic image
// upgrade, evaluated atomically by Postgres. gateway_tabs.project_id holds the
// project name (the gateway catalog ID). A tab that is connecting, connected
// or reconnecting counts as an active session: the gateway keeps it until the
// user closes it or TAB_IDLE_TIMEOUT expires, so an attached but quiet user
// still blocks the upgrade.
//
// last_activity is a TIMESTAMP without time zone (migration 0010), written as
// NOW() in the session time zone. Both sides are cast to timestamptz so the
// cutoff compares instants; without the casts pgx sends the Go time's local
// wall clock and the comparison is off by the gateway's UTC offset.
const autoFollowImageStmt = `
UPDATE kubetty_projects p
SET image_tag = $3, status = 'updating', status_message = $4
WHERE p.id = $1
  AND p.deleted_at IS NULL
  AND p.image_tag = $2
  AND p.status = 'running'
  AND p.paused = FALSE
  AND p.image_auto_follow = TRUE
  AND (p.last_activity IS NULL OR p.last_activity::timestamptz < $5::timestamptz)
  AND NOT EXISTS (
    SELECT 1 FROM gateway_tabs t
    WHERE t.project_id = p.name
      AND t.status IN ('connecting', 'connected', 'reconnecting')
  )`

func (s *PGStore) AutoFollowImage(ctx context.Context, id uuid.UUID, fromTag, toTag string, idleBefore time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, autoFollowImageStmt, id, fromTag, toTag,
		"Auto-upgrading to "+toTag, idleBefore)
	if err != nil {
		return false, fmt.Errorf("auto-follow image: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func scanProject(row pgx.Row) (*Project, error) {
	var p Project
	var description, icon, statusMessage, podIP, serviceName, guiResolution *string
	var guiVNCPort *int
	var adminNS, readNS, envVars, pendingChanges []byte

	err := row.Scan(
		&p.ID, &p.Name, &p.DisplayName, &description, &icon,
		&p.TargetNamespace, &serviceName, &p.SessionID, &p.UserName,
		&p.CPURequest, &p.CPULimit, &p.MemoryRequest, &p.MemoryLimit,
		&p.StorageSize, &p.StorageClass,
		&adminNS, &readNS,
		&p.MaxTabsPerClient, &p.MaxTabsTotal, &p.SessionMode,
		&p.DinDEnabled, &p.GUIEnabled, &guiResolution, &guiVNCPort,
		&envVars,
		&p.ImageRepository, &p.ImageTag,
		&p.Status, &statusMessage, &p.LastHealthCheck, &p.LastActivity, &podIP, &p.Paused,
		&p.CreatedAt, &p.UpdatedAt, &p.DeletedAt,
		&pendingChanges, &p.DriftCheckedAt, &p.ImageAutoFollow, &p.GitHubRepo,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrProjectNotFound
		}
		return nil, fmt.Errorf("scan project: %w", err)
	}

	// Handle nullable strings
	if description != nil {
		p.Description = *description
	}
	if icon != nil {
		p.Icon = *icon
	}
	if serviceName != nil {
		p.ServiceName = *serviceName
	}
	if statusMessage != nil {
		p.StatusMessage = *statusMessage
	}
	if podIP != nil {
		p.PodIP = *podIP
	}
	if guiResolution != nil {
		p.GUIResolution = *guiResolution
	}
	if guiVNCPort != nil {
		p.GUIVNCPort = *guiVNCPort
	}

	// Parse JSON fields
	if err := json.Unmarshal(adminNS, &p.AdminNamespaces); err != nil {
		p.AdminNamespaces = []string{}
	}
	if err := json.Unmarshal(readNS, &p.ReadNamespaces); err != nil {
		p.ReadNamespaces = []string{}
	}
	if err := json.Unmarshal(envVars, &p.EnvVars); err != nil {
		p.EnvVars = map[string]string{}
	}
	if len(pendingChanges) > 0 {
		if err := json.Unmarshal(pendingChanges, &p.PendingChanges); err != nil {
			p.PendingChanges = nil
		}
	}

	return &p, nil
}

func scanProjectRows(rows pgx.Rows) (*Project, error) {
	var p Project
	var description, icon, statusMessage, podIP, serviceName, guiResolution *string
	var guiVNCPort *int
	var adminNS, readNS, envVars, pendingChanges []byte

	err := rows.Scan(
		&p.ID, &p.Name, &p.DisplayName, &description, &icon,
		&p.TargetNamespace, &serviceName, &p.SessionID, &p.UserName,
		&p.CPURequest, &p.CPULimit, &p.MemoryRequest, &p.MemoryLimit,
		&p.StorageSize, &p.StorageClass,
		&adminNS, &readNS,
		&p.MaxTabsPerClient, &p.MaxTabsTotal, &p.SessionMode,
		&p.DinDEnabled, &p.GUIEnabled, &guiResolution, &guiVNCPort,
		&envVars,
		&p.ImageRepository, &p.ImageTag,
		&p.Status, &statusMessage, &p.LastHealthCheck, &p.LastActivity, &podIP, &p.Paused,
		&p.CreatedAt, &p.UpdatedAt, &p.DeletedAt,
		&pendingChanges, &p.DriftCheckedAt, &p.ImageAutoFollow, &p.GitHubRepo,
	)
	if err != nil {
		return nil, fmt.Errorf("scan project row: %w", err)
	}

	// Handle nullable strings
	if description != nil {
		p.Description = *description
	}
	if icon != nil {
		p.Icon = *icon
	}
	if serviceName != nil {
		p.ServiceName = *serviceName
	}
	if statusMessage != nil {
		p.StatusMessage = *statusMessage
	}
	if podIP != nil {
		p.PodIP = *podIP
	}
	if guiResolution != nil {
		p.GUIResolution = *guiResolution
	}
	if guiVNCPort != nil {
		p.GUIVNCPort = *guiVNCPort
	}

	// Parse JSON fields
	if err := json.Unmarshal(adminNS, &p.AdminNamespaces); err != nil {
		p.AdminNamespaces = []string{}
	}
	if err := json.Unmarshal(readNS, &p.ReadNamespaces); err != nil {
		p.ReadNamespaces = []string{}
	}
	if err := json.Unmarshal(envVars, &p.EnvVars); err != nil {
		p.EnvVars = map[string]string{}
	}
	if len(pendingChanges) > 0 {
		if err := json.Unmarshal(pendingChanges, &p.PendingChanges); err != nil {
			p.PendingChanges = nil
		}
	}

	return &p, nil
}

func nullIfEmpty(val string) interface{} {
	if val == "" {
		return nil
	}
	return val
}

func joinStrings(strs []string, sep string) string {
	if len(strs) == 0 {
		return ""
	}
	result := strs[0]
	for i := 1; i < len(strs); i++ {
		result += sep + strs[i]
	}
	return result
}

// GetStatusCounts returns a count of projects grouped by status.
func (s *PGStore) GetStatusCounts(ctx context.Context) (map[ProjectStatus]int, error) {
	const stmt = `
SELECT status, COUNT(*) as count
FROM kubetty_projects
WHERE deleted_at IS NULL
GROUP BY status`

	rows, err := s.pool.Query(ctx, stmt)
	if err != nil {
		return nil, fmt.Errorf("get status counts: %w", err)
	}
	defer rows.Close()

	counts := make(map[ProjectStatus]int)
	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return nil, fmt.Errorf("scan status count: %w", err)
		}
		counts[ProjectStatus(status)] = count
	}

	return counts, rows.Err()
}

// GetRecentlyFailed returns projects that changed to failed status since the given time.
func (s *PGStore) GetRecentlyFailed(ctx context.Context, since time.Time, limit int) ([]Project, error) {
	const stmt = `
SELECT id, name, display_name, description, icon,
    target_namespace, service_name, session_id, user_name,
    cpu_request, cpu_limit, memory_request, memory_limit,
    storage_size, storage_class,
    admin_namespaces, read_namespaces,
    max_tabs_per_client, max_tabs_total, session_mode,
    dind_enabled, gui_enabled, gui_resolution, gui_vnc_port,
    env_vars,
    image_repository, image_tag,
    status, status_message, last_health_check, last_activity, pod_ip, paused,
    created_at, updated_at, deleted_at,
    pending_changes, drift_checked_at, image_auto_follow, COALESCE(github_repo, '')
FROM kubetty_projects
WHERE status = 'failed' AND updated_at >= $1 AND deleted_at IS NULL
ORDER BY updated_at DESC
LIMIT $2`

	rows, err := s.pool.Query(ctx, stmt, since, limit)
	if err != nil {
		return nil, fmt.Errorf("get recently failed: %w", err)
	}
	defer rows.Close()

	var projects []Project
	for rows.Next() {
		project, err := scanProjectRows(rows)
		if err != nil {
			return nil, err
		}
		projects = append(projects, *project)
	}
	return projects, rows.Err()
}
