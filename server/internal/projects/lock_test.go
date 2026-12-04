package projects

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pashagolub/pgxmock/v2"
	"github.com/stretchr/testify/require"
)

func TestAdmitSession(t *testing.T) {
	id := uuid.New()
	boom := errors.New("boom")

	tests := []struct {
		name    string
		expect  func(m pgxmock.PgxPoolIface)
		wantErr error
	}{
		{
			name: "no project row is admitted without a lock",
			expect: func(m pgxmock.PgxPoolIface) {
				m.ExpectQuery(`SELECT id FROM kubetty_projects WHERE name = \$1`).WithArgs("static").
					WillReturnError(pgx.ErrNoRows)
			},
		},
		{
			name: "running project is admitted under the lock",
			expect: func(m pgxmock.PgxPoolIface) {
				m.ExpectQuery(`SELECT id FROM kubetty_projects WHERE name = \$1`).WithArgs("static").
					WillReturnRows(pgxmock.NewRows([]string{"id"}).AddRow(id))
				m.ExpectExec(`SELECT pg_advisory_xact_lock\(\$1, \$2\)`).WithArgs(LockClassProject, projectLockKey(id)).
					WillReturnResult(pgxmock.NewResult("SELECT", 1))
				m.ExpectQuery(`SELECT status FROM kubetty_projects WHERE id = \$1`).WithArgs(id).
					WillReturnRows(pgxmock.NewRows([]string{"status"}).AddRow(StatusRunning))
			},
		},
		{
			name: "updating project is refused",
			expect: func(m pgxmock.PgxPoolIface) {
				m.ExpectQuery(`SELECT id FROM kubetty_projects`).WithArgs("static").
					WillReturnRows(pgxmock.NewRows([]string{"id"}).AddRow(id))
				m.ExpectExec(`pg_advisory_xact_lock`).WithArgs(LockClassProject, projectLockKey(id)).
					WillReturnResult(pgxmock.NewResult("SELECT", 1))
				m.ExpectQuery(`SELECT status FROM kubetty_projects`).WithArgs(id).
					WillReturnRows(pgxmock.NewRows([]string{"status"}).AddRow(StatusUpdating))
			},
			wantErr: ErrProjectRestarting,
		},
		{
			name: "lookup failure is returned",
			expect: func(m pgxmock.PgxPoolIface) {
				m.ExpectQuery(`SELECT id FROM kubetty_projects`).WithArgs("static").WillReturnError(boom)
			},
			wantErr: boom,
		},
		{
			name: "lock failure is returned",
			expect: func(m pgxmock.PgxPoolIface) {
				m.ExpectQuery(`SELECT id FROM kubetty_projects`).WithArgs("static").
					WillReturnRows(pgxmock.NewRows([]string{"id"}).AddRow(id))
				m.ExpectExec(`pg_advisory_xact_lock`).WithArgs(LockClassProject, projectLockKey(id)).WillReturnError(boom)
			},
			wantErr: boom,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock, _ := setupMockPool(t)
			defer mock.Close()
			mock.ExpectBegin()
			tt.expect(mock)

			tx, err := mock.Begin(context.Background())
			require.NoError(t, err)
			err = AdmitSession(context.Background(), tx, "static")
			if tt.wantErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tt.wantErr)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestPGStore_AutoFollowImage_RollsBackOnError(t *testing.T) {
	mock, store := setupMockPool(t)
	defer mock.Close()

	id := uuid.New()
	mock.ExpectBegin()
	mock.ExpectExec(`pg_advisory_xact_lock`).WithArgs(LockClassProject, projectLockKey(id)).
		WillReturnResult(pgxmock.NewResult("SELECT", 1))
	mock.ExpectExec(`UPDATE kubetty_projects p`).
		WithArgs(id, "1.15.0", "1.16.1", "Auto-upgrading to 1.16.1", pgxmock.AnyArg()).
		WillReturnError(errors.New("boom"))
	mock.ExpectRollback()

	ok, err := store.AutoFollowImage(context.Background(), id, "1.15.0", "1.16.1", time.Now())
	require.ErrorContains(t, err, "auto-follow image: boom")
	require.False(t, ok)
	require.NoError(t, mock.ExpectationsWereMet())
}
