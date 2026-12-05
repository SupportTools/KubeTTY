package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type DeviceCodeStatus string

const (
	DeviceCodePending  DeviceCodeStatus = "pending"
	DeviceCodeApproved DeviceCodeStatus = "approved"
	DeviceCodeDenied   DeviceCodeStatus = "denied"
	DeviceCodeRedeemed DeviceCodeStatus = "redeemed"
)

var (
	ErrDeviceCodeNotFound   = errors.New("device code not found")
	ErrUserCodeTaken        = errors.New("user code already in use")
	ErrDeviceCodeNotPending = errors.New("device code is not pending")
	ErrDeviceCodeNotReady   = errors.New("device code is not approved or was already used")
	ErrDeviceTokenNotFound  = errors.New("device token not found")
)

// DeviceCode is a CLI login request. Only a hash of the device code is stored.
type DeviceCode struct {
	ID             uuid.UUID
	DeviceCodeHash []byte
	UserCode       string
	ClientName     string
	ClientOS       string
	ClientVersion  string
	ClientIP       string
	CreatedAt      time.Time
	ExpiresAt      time.Time
	LastPolledAt   *time.Time
	Status         DeviceCodeStatus
	UserID         *uuid.UUID
	DeviceName     string
	DecidedAt      *time.Time
	RedeemedAt     *time.Time
	DeviceTokenID  *uuid.UUID
}

// DeviceToken is a named CLI credential; its ID is the did claim of access tokens minted from it.
type DeviceToken struct {
	ID            uuid.UUID
	UserID        uuid.UUID
	Name          string
	TokenHash     []byte
	ClientOS      string
	ClientVersion string
	ClientIP      string
	CreatedAt     time.Time
	ExpiresAt     time.Time
	LastUsedAt    *time.Time
	RevokedAt     *time.Time
}

type DeviceStore interface {
	CreateDeviceCode(ctx context.Context, code DeviceCode) error
	GetDeviceCodeByUserCode(ctx context.Context, userCode string) (*DeviceCode, error)
	// DecideDeviceCode moves a live pending code to approved or denied.
	DecideDeviceCode(ctx context.Context, userCode string, userID uuid.UUID, status DeviceCodeStatus, deviceName string, now time.Time) (*DeviceCode, error)
	// PollDeviceCode records a CLI poll and returns the code with the time of the poll before it.
	PollDeviceCode(ctx context.Context, deviceCodeHash []byte, now time.Time) (*DeviceCode, *time.Time, error)
	// RedeemDeviceCode marks a live approved code used and creates its device token in one statement.
	RedeemDeviceCode(ctx context.Context, codeID uuid.UUID, tokenID uuid.UUID, tokenHash []byte, tokenExpiresAt, now time.Time) (*DeviceToken, error)
	DeleteExpiredDeviceCodes(ctx context.Context, cutoff time.Time) (int64, error)

	GetDeviceToken(ctx context.Context, id uuid.UUID) (*DeviceToken, error)
	ListDeviceTokens(ctx context.Context, userID uuid.UUID) ([]DeviceToken, error)
	RevokeDeviceToken(ctx context.Context, userID, id uuid.UUID, now time.Time) error
	TouchDeviceToken(ctx context.Context, id uuid.UUID, now time.Time) error

	HitRateLimit(ctx context.Context, bucket string, windowStart time.Time) (int, error)
	DeleteRateLimitsBefore(ctx context.Context, cutoff time.Time) (int64, error)
}

var _ DeviceStore = (*PGStore)(nil)

const deviceCodeColumns = `id, device_code_hash, user_code, client_name, client_os, client_version, client_ip,
       created_at, expires_at, last_polled_at, status, user_id, device_name, decided_at, redeemed_at, device_token_id`

const deviceTokenColumns = `id, user_id, name, token_hash, client_os, client_version, client_ip,
       created_at, expires_at, last_used_at, revoked_at`

func (s *PGStore) CreateDeviceCode(ctx context.Context, c DeviceCode) error {
	const stmt = `
INSERT INTO kubetty_device_codes (id, device_code_hash, user_code, client_name, client_os, client_version, client_ip, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`
	_, err := s.pool.Exec(ctx, stmt, c.ID, c.DeviceCodeHash, c.UserCode, c.ClientName, c.ClientOS, c.ClientVersion, c.ClientIP, c.CreatedAt, c.ExpiresAt)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "kubetty_device_codes_user_code_key" {
		return ErrUserCodeTaken
	}
	if err != nil {
		return fmt.Errorf("create device code: %w", err)
	}
	return nil
}

func (s *PGStore) GetDeviceCodeByUserCode(ctx context.Context, userCode string) (*DeviceCode, error) {
	stmt := `SELECT ` + deviceCodeColumns + ` FROM kubetty_device_codes WHERE user_code=$1`
	return scanDeviceCode(s.pool.QueryRow(ctx, stmt, userCode))
}

func (s *PGStore) DecideDeviceCode(ctx context.Context, userCode string, userID uuid.UUID, status DeviceCodeStatus, deviceName string, now time.Time) (*DeviceCode, error) {
	if status != DeviceCodeApproved && status != DeviceCodeDenied {
		return nil, fmt.Errorf("decide device code: invalid status %q", status)
	}
	stmt := `
UPDATE kubetty_device_codes
SET status=$3, user_id=$2, device_name=$4, decided_at=$5
WHERE user_code=$1 AND status='pending' AND expires_at > $5
RETURNING ` + deviceCodeColumns
	c, err := scanDeviceCode(s.pool.QueryRow(ctx, stmt, userCode, userID, string(status), deviceName, now))
	if errors.Is(err, ErrDeviceCodeNotFound) {
		return nil, ErrDeviceCodeNotPending
	}
	return c, err
}

func (s *PGStore) PollDeviceCode(ctx context.Context, deviceCodeHash []byte, now time.Time) (*DeviceCode, *time.Time, error) {
	const stmt = `
UPDATE kubetty_device_codes d
SET last_polled_at=$2
FROM (SELECT id, last_polled_at FROM kubetty_device_codes WHERE device_code_hash=$1 FOR UPDATE) prev
WHERE d.id = prev.id
RETURNING d.id, d.device_code_hash, d.user_code, d.client_name, d.client_os, d.client_version, d.client_ip,
          d.created_at, d.expires_at, d.last_polled_at, d.status, d.user_id, d.device_name, d.decided_at,
          d.redeemed_at, d.device_token_id, prev.last_polled_at`
	var c DeviceCode
	var status string
	var prev *time.Time
	err := s.pool.QueryRow(ctx, stmt, deviceCodeHash, now).Scan(
		&c.ID, &c.DeviceCodeHash, &c.UserCode, &c.ClientName, &c.ClientOS, &c.ClientVersion, &c.ClientIP,
		&c.CreatedAt, &c.ExpiresAt, &c.LastPolledAt, &status, &c.UserID, &c.DeviceName, &c.DecidedAt,
		&c.RedeemedAt, &c.DeviceTokenID, &prev)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrDeviceCodeNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("poll device code: %w", err)
	}
	c.Status = DeviceCodeStatus(status)
	return &c, prev, nil
}

func (s *PGStore) RedeemDeviceCode(ctx context.Context, codeID uuid.UUID, tokenID uuid.UUID, tokenHash []byte, tokenExpiresAt, now time.Time) (*DeviceToken, error) {
	stmt := `
WITH redeemed AS (
  UPDATE kubetty_device_codes
  SET status='redeemed', redeemed_at=$3, device_token_id=$2
  WHERE id=$1 AND status='approved' AND expires_at > $3
  RETURNING user_id, device_name, client_os, client_version, client_ip
)
INSERT INTO kubetty_device_tokens (id, user_id, name, token_hash, client_os, client_version, client_ip, created_at, expires_at)
SELECT $2, user_id, device_name, $4, client_os, client_version, client_ip, $3, $5 FROM redeemed
RETURNING ` + deviceTokenColumns
	t, err := scanDeviceToken(s.pool.QueryRow(ctx, stmt, codeID, tokenID, now, tokenHash, tokenExpiresAt))
	if errors.Is(err, ErrDeviceTokenNotFound) {
		return nil, ErrDeviceCodeNotReady
	}
	return t, err
}

func (s *PGStore) DeleteExpiredDeviceCodes(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM kubetty_device_codes WHERE expires_at < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("delete expired device codes: %w", err)
	}
	return tag.RowsAffected(), nil
}

func (s *PGStore) GetDeviceToken(ctx context.Context, id uuid.UUID) (*DeviceToken, error) {
	stmt := `SELECT ` + deviceTokenColumns + ` FROM kubetty_device_tokens WHERE id=$1`
	return scanDeviceToken(s.pool.QueryRow(ctx, stmt, id))
}

func (s *PGStore) ListDeviceTokens(ctx context.Context, userID uuid.UUID) ([]DeviceToken, error) {
	stmt := `SELECT ` + deviceTokenColumns + ` FROM kubetty_device_tokens WHERE user_id=$1 ORDER BY created_at DESC, id`
	rows, err := s.pool.Query(ctx, stmt, userID)
	if err != nil {
		return nil, fmt.Errorf("list device tokens: %w", err)
	}
	defer rows.Close()
	var out []DeviceToken
	for rows.Next() {
		t, err := scanDeviceToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

func (s *PGStore) RevokeDeviceToken(ctx context.Context, userID, id uuid.UUID, now time.Time) error {
	const stmt = `
UPDATE kubetty_device_tokens
SET revoked_at=COALESCE(revoked_at, $3)
WHERE id=$1 AND user_id=$2`
	tag, err := s.pool.Exec(ctx, stmt, id, userID, now)
	if err != nil {
		return fmt.Errorf("revoke device token: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrDeviceTokenNotFound
	}
	return nil
}

func (s *PGStore) TouchDeviceToken(ctx context.Context, id uuid.UUID, now time.Time) error {
	tag, err := s.pool.Exec(ctx, `UPDATE kubetty_device_tokens SET last_used_at=$2 WHERE id=$1`, id, now)
	if err != nil {
		return fmt.Errorf("touch device token: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrDeviceTokenNotFound
	}
	return nil
}

func (s *PGStore) HitRateLimit(ctx context.Context, bucket string, windowStart time.Time) (int, error) {
	const stmt = `
INSERT INTO kubetty_rate_limits (bucket, window_start, hits)
VALUES ($1, $2, 1)
ON CONFLICT (bucket, window_start) DO UPDATE SET hits = kubetty_rate_limits.hits + 1
RETURNING hits`
	var hits int
	if err := s.pool.QueryRow(ctx, stmt, bucket, windowStart).Scan(&hits); err != nil {
		return 0, fmt.Errorf("hit rate limit: %w", err)
	}
	return hits, nil
}

func (s *PGStore) DeleteRateLimitsBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM kubetty_rate_limits WHERE window_start < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("delete rate limits: %w", err)
	}
	return tag.RowsAffected(), nil
}

func scanDeviceCode(row pgx.Row) (*DeviceCode, error) {
	var c DeviceCode
	var status string
	err := row.Scan(&c.ID, &c.DeviceCodeHash, &c.UserCode, &c.ClientName, &c.ClientOS, &c.ClientVersion, &c.ClientIP,
		&c.CreatedAt, &c.ExpiresAt, &c.LastPolledAt, &status, &c.UserID, &c.DeviceName, &c.DecidedAt, &c.RedeemedAt, &c.DeviceTokenID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrDeviceCodeNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scan device code: %w", err)
	}
	c.Status = DeviceCodeStatus(status)
	return &c, nil
}

func scanDeviceToken(row pgx.Row) (*DeviceToken, error) {
	var t DeviceToken
	err := row.Scan(&t.ID, &t.UserID, &t.Name, &t.TokenHash, &t.ClientOS, &t.ClientVersion, &t.ClientIP,
		&t.CreatedAt, &t.ExpiresAt, &t.LastUsedAt, &t.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrDeviceTokenNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scan device token: %w", err)
	}
	return &t, nil
}
