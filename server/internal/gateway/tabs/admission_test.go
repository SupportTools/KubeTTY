package tabs

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/supporttools/KubeTTY/server/internal/projects"
)

// A blocker transaction holds the project lock while the test queues two
// callers on it in a chosen order. Postgres grants a released lock to waiters
// first come, first served, so releasing the blocker fixes the commit order.
func TestIntegration_AdmissionVsAutoFollow(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool := store.pool
	projStore := projects.NewStoreFromPool(pool, "kubetty-test-ns")
	const name = "lock-int"
	defer func() { _, _ = pool.Exec(context.Background(), `DELETE FROM kubetty_projects WHERE name = $1`, name) }()

	idleRunningProject := func(t *testing.T) *projects.Project {
		_, err := pool.Exec(ctx, `DELETE FROM kubetty_projects WHERE name = $1`, name)
		require.NoError(t, err)
		p, err := projStore.Create(ctx, projects.CreateProjectRequest{Name: name, DisplayName: "Lock", UserName: "u", ImageTag: "1.0.0"})
		require.NoError(t, err)
		require.NoError(t, projStore.SetStatus(ctx, p.ID, projects.StatusRunning, ""))
		_, err = pool.Exec(ctx, `UPDATE kubetty_projects SET last_activity = NOW() - INTERVAL '2 hours' WHERE id = $1`, p.ID)
		require.NoError(t, err)
		return p
	}
	holdLock := func(t *testing.T, id uuid.UUID) pgx.Tx {
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		require.NoError(t, projects.LockProject(ctx, tx, id))
		return tx
	}
	waitForWaiters := func(t *testing.T, n int) {
		require.Eventually(t, func() bool {
			var waiting int
			err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted`).Scan(&waiting)
			return err == nil && waiting == n
		}, 10*time.Second, 10*time.Millisecond, "expected %d waiters on the project lock", n)
	}
	type followResult struct {
		ok  bool
		err error
	}
	autoFollow := func(id uuid.UUID) <-chan followResult {
		ch := make(chan followResult, 1)
		go func() {
			ok, err := projStore.AutoFollowImage(ctx, id, "1.0.0", "1.1.0", time.Now().Add(-30*time.Minute))
			ch <- followResult{ok, err}
		}()
		return ch
	}
	createTab := func() <-chan error {
		ch := make(chan error, 1)
		go func() {
			ch <- store.Create(ctx, Tab{TabID: uuid.NewString(), ProjectID: name, ClientID: "c1", Status: StatusConnecting})
		}()
		return ch
	}
	openTabs := func(t *testing.T) int {
		var n int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM gateway_tabs WHERE project_id = $1`, name).Scan(&n))
		return n
	}

	t.Run("tab commits first, auto-follow sees it", func(t *testing.T) {
		p := idleRunningProject(t)
		blocker := holdLock(t, p.ID)
		defer func() { _ = blocker.Rollback(ctx) }()

		tabErr := createTab()
		waitForWaiters(t, 1)
		followed := autoFollow(p.ID)
		waitForWaiters(t, 2)
		require.NoError(t, blocker.Commit(ctx))

		require.NoError(t, <-tabErr)
		r := <-followed
		require.NoError(t, r.err)
		require.False(t, r.ok, "auto-follow must not restart a project with a tab admitted before it")
		got, err := projStore.Get(ctx, p.ID)
		require.NoError(t, err)
		require.Equal(t, projects.StatusRunning, got.Status)
		require.Equal(t, "1.0.0", got.ImageTag)
		require.Equal(t, 1, openTabs(t))
	})

	t.Run("auto-follow commits first, tab is refused", func(t *testing.T) {
		_, err := pool.Exec(ctx, `DELETE FROM gateway_tabs WHERE project_id = $1`, name)
		require.NoError(t, err)
		p := idleRunningProject(t)
		blocker := holdLock(t, p.ID)
		defer func() { _ = blocker.Rollback(ctx) }()

		followed := autoFollow(p.ID)
		waitForWaiters(t, 1)
		tabErr := createTab()
		waitForWaiters(t, 2)
		require.NoError(t, blocker.Commit(ctx))

		r := <-followed
		require.NoError(t, r.err)
		require.True(t, r.ok)
		require.ErrorIs(t, <-tabErr, projects.ErrProjectRestarting)
		got, err := projStore.Get(ctx, p.ID)
		require.NoError(t, err)
		require.Equal(t, projects.StatusUpdating, got.Status)
		require.Equal(t, 0, openTabs(t))
	})
}
