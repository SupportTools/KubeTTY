package projects

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Advisory lock classes: the first key of pg_advisory_xact_lock(int, int).
// Every advisory lock on the gateway database needs its own class.
const (
	LockClassProject int32 = 1
)

// ErrProjectRestarting refuses a new session while its project is updating.
var ErrProjectRestarting = errors.New("project restarting, try again")

func projectLockKey(id uuid.UUID) int32 {
	h := fnv.New32a()
	_, _ = h.Write(id[:])
	return int32(h.Sum32())
}

// LockProject holds the project's lock until tx ends. Session admission and
// every switch to updating take it, so a new session row and the switch
// commit in one order or the other, never interleaved.
func LockProject(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, LockClassProject, projectLockKey(id)); err != nil {
		return fmt.Errorf("lock project: %w", err)
	}
	return nil
}

// AdmitSession takes the lock of the project named name and refuses with
// ErrProjectRestarting while the project is updating. The caller inserts its
// session row in tx before committing. A name with no project row, such as a
// static catalog entry, is admitted without a lock.
func AdmitSession(ctx context.Context, tx pgx.Tx, name string) error {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM kubetty_projects WHERE name = $1 AND deleted_at IS NULL`, name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("admit session: %w", err)
	}
	if err := LockProject(ctx, tx, id); err != nil {
		return err
	}
	var status ProjectStatus
	if err := tx.QueryRow(ctx, `SELECT status FROM kubetty_projects WHERE id = $1`, id).Scan(&status); err != nil {
		return fmt.Errorf("admit session: %w", err)
	}
	if status == StatusUpdating {
		return ErrProjectRestarting
	}
	return nil
}

func (s *PGStore) withProjectLock(ctx context.Context, id uuid.UUID, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockProject(ctx, tx, id); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
