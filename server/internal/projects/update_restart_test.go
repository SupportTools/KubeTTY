package projects

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestPGStore_UpdateAndRestart_OneStatement(t *testing.T) {
	mock, store := setupMockPool(t)
	defer mock.Close()

	id := uuid.New()
	cpu := "2"
	mock.ExpectQuery(`UPDATE kubetty_projects\s+SET cpu_limit = \$2, status = \$3, status_message = \$4\s+WHERE id = \$1`).
		WithArgs(id, cpu, StatusUpdating, "Applying configuration changes").
		WillReturnError(errors.New("boom"))

	_, err := store.UpdateAndRestart(context.Background(), id, UpdateProjectRequest{CPULimit: &cpu}, "Applying configuration changes")
	require.ErrorContains(t, err, "boom")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestIntegration_UpdateAndRestart(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	ctx := context.Background()
	pool := store.pool

	p, err := store.Create(ctx, CreateProjectRequest{Name: "restart-int", DisplayName: "R", UserName: "u", CPULimit: "500m"})
	require.NoError(t, err)
	require.NoError(t, store.SetStatus(ctx, p.ID, StatusRunning, ""))

	_, err = pool.Exec(ctx, `ALTER TABLE kubetty_projects ADD CONSTRAINT test_refuse_updating
CHECK (name <> 'restart-int' OR status <> 'updating') NOT VALID`)
	require.NoError(t, err)
	defer func() {
		_, _ = pool.Exec(context.Background(), `ALTER TABLE kubetty_projects DROP CONSTRAINT IF EXISTS test_refuse_updating`)
	}()

	cpu := "2"
	_, err = store.UpdateAndRestart(ctx, p.ID, UpdateProjectRequest{CPULimit: &cpu}, "Applying configuration changes")
	require.ErrorContains(t, err, "test_refuse_updating")
	got, err := store.Get(ctx, p.ID)
	require.NoError(t, err)
	require.Equal(t, "500m", got.CPULimit, "a failed status write must not save the change")
	require.Equal(t, StatusRunning, got.Status)

	_, err = pool.Exec(ctx, `ALTER TABLE kubetty_projects DROP CONSTRAINT test_refuse_updating`)
	require.NoError(t, err)
	got, err = store.UpdateAndRestart(ctx, p.ID, UpdateProjectRequest{CPULimit: &cpu}, "Applying configuration changes")
	require.NoError(t, err)
	require.Equal(t, "2", got.CPULimit)
	require.Equal(t, StatusUpdating, got.Status)
	require.Equal(t, "Applying configuration changes", got.StatusMessage)
}
