package auth

import (
	"context"
	"crypto/sha256"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func newDeviceTestStore(t *testing.T) (*PGStore, context.Context) {
	t.Helper()
	ctx := context.Background()
	store := newTestStore(t)
	var exists bool
	err := store.pool.QueryRow(ctx, `SELECT to_regclass('kubetty_device_codes') IS NOT NULL`).Scan(&exists)
	if err != nil || !exists {
		store.Close()
		t.Skipf("Skipping database test: kubetty_device_codes table not found: %v", err)
	}
	cleanupDevices(t, ctx, store)
	t.Cleanup(func() {
		cleanupDevices(t, ctx, store)
		cleanupUsers(t, ctx, store)
		store.Close()
	})
	return store, ctx
}

func cleanupDevices(t *testing.T, ctx context.Context, store *PGStore) {
	t.Helper()
	for _, table := range []string{"kubetty_device_tokens", "kubetty_device_codes", "kubetty_rate_limits"} {
		_, err := store.pool.Exec(ctx, "DELETE FROM "+table)
		require.NoError(t, err)
	}
}

func createDeviceTestUser(t *testing.T, ctx context.Context, store *PGStore, name string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	require.NoError(t, store.CreateUser(ctx, User{ID: id, Username: name, PasswordHash: []byte("!test"), IsActive: true}))
	return id
}

func newTestDeviceCode(userCode string, now time.Time) DeviceCode {
	sum := sha256.Sum256([]byte("device-" + userCode))
	return DeviceCode{
		ID:             uuid.New(),
		DeviceCodeHash: sum[:],
		UserCode:       userCode,
		ClientName:     "laptop",
		ClientOS:       "darwin/arm64",
		ClientVersion:  "1.0.0",
		ClientIP:       "203.0.113.7",
		CreatedAt:      now,
		ExpiresAt:      now.Add(10 * time.Minute),
	}
}

func TestPGStore_DeviceCodeCreateAndGet(t *testing.T) {
	store, ctx := newDeviceTestStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)

	code := newTestDeviceCode("BCDFGHJK", now)
	require.NoError(t, store.CreateDeviceCode(ctx, code))

	got, err := store.GetDeviceCodeByUserCode(ctx, "BCDFGHJK")
	require.NoError(t, err)
	require.Equal(t, code.ID, got.ID)
	require.Equal(t, code.DeviceCodeHash, got.DeviceCodeHash)
	require.Equal(t, DeviceCodePending, got.Status)
	require.Equal(t, "laptop", got.ClientName)
	require.Equal(t, "darwin/arm64", got.ClientOS)
	require.Equal(t, "1.0.0", got.ClientVersion)
	require.Equal(t, "203.0.113.7", got.ClientIP)
	require.True(t, code.ExpiresAt.Equal(got.ExpiresAt))
	require.Nil(t, got.UserID)
	require.Nil(t, got.LastPolledAt)

	dup := newTestDeviceCode("BCDFGHJK", now)
	dup.DeviceCodeHash = []byte("other-hash")
	require.ErrorIs(t, store.CreateDeviceCode(ctx, dup), ErrUserCodeTaken)

	_, err = store.GetDeviceCodeByUserCode(ctx, "ZZZZZZZZ")
	require.ErrorIs(t, err, ErrDeviceCodeNotFound)
}

func TestPGStore_DecideDeviceCode(t *testing.T) {
	store, ctx := newDeviceTestStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	userID := createDeviceTestUser(t, ctx, store, "decider")

	require.NoError(t, store.CreateDeviceCode(ctx, newTestDeviceCode("APPROVE1", now)))
	got, err := store.DecideDeviceCode(ctx, "APPROVE1", userID, DeviceCodeApproved, "work laptop", now.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, DeviceCodeApproved, got.Status)
	require.NotNil(t, got.UserID)
	require.Equal(t, userID, *got.UserID)
	require.Equal(t, "work laptop", got.DeviceName)
	require.NotNil(t, got.DecidedAt)

	_, err = store.DecideDeviceCode(ctx, "APPROVE1", userID, DeviceCodeDenied, "", now.Add(2*time.Minute))
	require.ErrorIs(t, err, ErrDeviceCodeNotPending, "a decided code can't be decided again")

	require.NoError(t, store.CreateDeviceCode(ctx, newTestDeviceCode("DENYCODE", now)))
	got, err = store.DecideDeviceCode(ctx, "DENYCODE", userID, DeviceCodeDenied, "", now.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, DeviceCodeDenied, got.Status)

	require.NoError(t, store.CreateDeviceCode(ctx, newTestDeviceCode("EXPIRED1", now)))
	_, err = store.DecideDeviceCode(ctx, "EXPIRED1", userID, DeviceCodeApproved, "late", now.Add(10*time.Minute))
	require.ErrorIs(t, err, ErrDeviceCodeNotPending, "a code at its expiry time can't be approved")

	_, err = store.DecideDeviceCode(ctx, "MISSING1", userID, DeviceCodeApproved, "x", now)
	require.ErrorIs(t, err, ErrDeviceCodeNotPending)

	_, err = store.DecideDeviceCode(ctx, "EXPIRED1", userID, DeviceCodeRedeemed, "x", now)
	require.Error(t, err)
}

func TestPGStore_PollDeviceCode(t *testing.T) {
	store, ctx := newDeviceTestStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	code := newTestDeviceCode("POLLCODE", now)
	require.NoError(t, store.CreateDeviceCode(ctx, code))

	got, prev, err := store.PollDeviceCode(ctx, code.DeviceCodeHash, now.Add(5*time.Second))
	require.NoError(t, err)
	require.Nil(t, prev)
	require.Equal(t, code.ID, got.ID)
	require.NotNil(t, got.LastPolledAt)
	require.True(t, got.LastPolledAt.Equal(now.Add(5*time.Second)))

	_, prev, err = store.PollDeviceCode(ctx, code.DeviceCodeHash, now.Add(7*time.Second))
	require.NoError(t, err)
	require.NotNil(t, prev)
	require.True(t, prev.Equal(now.Add(5*time.Second)))

	_, _, err = store.PollDeviceCode(ctx, []byte("unknown"), now)
	require.ErrorIs(t, err, ErrDeviceCodeNotFound)
}

func TestPGStore_RedeemDeviceCode(t *testing.T) {
	store, ctx := newDeviceTestStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	userID := createDeviceTestUser(t, ctx, store, "redeemer")
	tokenExpiry := now.Add(30 * 24 * time.Hour)

	pending := newTestDeviceCode("PENDING1", now)
	require.NoError(t, store.CreateDeviceCode(ctx, pending))
	_, err := store.RedeemDeviceCode(ctx, pending.ID, uuid.New(), []byte("hash"), tokenExpiry, now)
	require.ErrorIs(t, err, ErrDeviceCodeNotReady, "a pending code can't be redeemed")

	approved := newTestDeviceCode("APPROVED", now)
	require.NoError(t, store.CreateDeviceCode(ctx, approved))
	_, err = store.DecideDeviceCode(ctx, "APPROVED", userID, DeviceCodeApproved, "ci box", now)
	require.NoError(t, err)

	tokenID := uuid.New()
	tok, err := store.RedeemDeviceCode(ctx, approved.ID, tokenID, []byte("token-hash"), tokenExpiry, now.Add(time.Second))
	require.NoError(t, err)
	require.Equal(t, tokenID, tok.ID)
	require.Equal(t, userID, tok.UserID)
	require.Equal(t, "ci box", tok.Name)
	require.Equal(t, []byte("token-hash"), tok.TokenHash)
	require.Equal(t, "darwin/arm64", tok.ClientOS)
	require.Equal(t, "1.0.0", tok.ClientVersion)
	require.Equal(t, "203.0.113.7", tok.ClientIP)
	require.True(t, tok.ExpiresAt.Equal(tokenExpiry))
	require.Nil(t, tok.RevokedAt)

	code, err := store.GetDeviceCodeByUserCode(ctx, "APPROVED")
	require.NoError(t, err)
	require.Equal(t, DeviceCodeRedeemed, code.Status)
	require.NotNil(t, code.DeviceTokenID)
	require.Equal(t, tokenID, *code.DeviceTokenID)

	_, err = store.RedeemDeviceCode(ctx, approved.ID, uuid.New(), []byte("hash"), tokenExpiry, now.Add(2*time.Second))
	require.ErrorIs(t, err, ErrDeviceCodeNotReady, "a code works once")

	late := newTestDeviceCode("LATECODE", now)
	require.NoError(t, store.CreateDeviceCode(ctx, late))
	_, err = store.DecideDeviceCode(ctx, "LATECODE", userID, DeviceCodeApproved, "late", now)
	require.NoError(t, err)
	_, err = store.RedeemDeviceCode(ctx, late.ID, uuid.New(), []byte("hash"), tokenExpiry, now.Add(10*time.Minute))
	require.ErrorIs(t, err, ErrDeviceCodeNotReady, "an expired code can't be redeemed")

	tokens, err := store.ListDeviceTokens(ctx, userID)
	require.NoError(t, err)
	require.Len(t, tokens, 1)
}

func TestPGStore_RedeemDeviceCodeConcurrent(t *testing.T) {
	store, ctx := newDeviceTestStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	userID := createDeviceTestUser(t, ctx, store, "racer")
	code := newTestDeviceCode("RACECODE", now)
	require.NoError(t, store.CreateDeviceCode(ctx, code))
	_, err := store.DecideDeviceCode(ctx, "RACECODE", userID, DeviceCodeApproved, "racer", now)
	require.NoError(t, err)

	var wg sync.WaitGroup
	results := make(chan error, 10)
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := store.RedeemDeviceCode(ctx, code.ID, uuid.New(), []byte("hash"), now.Add(time.Hour), now)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	var ok, refused int
	for err := range results {
		if err == nil {
			ok++
		} else {
			require.ErrorIs(t, err, ErrDeviceCodeNotReady)
			refused++
		}
	}
	require.Equal(t, 1, ok)
	require.Equal(t, 9, refused)
}

func TestPGStore_DeviceTokens(t *testing.T) {
	store, ctx := newDeviceTestStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	alice := createDeviceTestUser(t, ctx, store, "alice")
	bob := createDeviceTestUser(t, ctx, store, "bob")

	issue := func(userID uuid.UUID, userCode, name string, at time.Time) *DeviceToken {
		c := newTestDeviceCode(userCode, at)
		require.NoError(t, store.CreateDeviceCode(ctx, c))
		_, err := store.DecideDeviceCode(ctx, userCode, userID, DeviceCodeApproved, name, at)
		require.NoError(t, err)
		tok, err := store.RedeemDeviceCode(ctx, c.ID, uuid.New(), []byte(userCode), at.Add(30*24*time.Hour), at)
		require.NoError(t, err)
		return tok
	}
	older := issue(alice, "ALICEONE", "old laptop", now.Add(-time.Hour))
	newer := issue(alice, "ALICETWO", "new laptop", now)
	bobs := issue(bob, "BOBTOKEN", "bob laptop", now)

	list, err := store.ListDeviceTokens(ctx, alice)
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.Equal(t, newer.ID, list[0].ID, "newest first")
	require.Equal(t, older.ID, list[1].ID)

	require.ErrorIs(t, store.RevokeDeviceToken(ctx, alice, bobs.ID, now), ErrDeviceTokenNotFound, "a user can't revoke another user's device")
	got, err := store.GetDeviceToken(ctx, bobs.ID)
	require.NoError(t, err)
	require.Nil(t, got.RevokedAt)

	require.NoError(t, store.RevokeDeviceToken(ctx, alice, older.ID, now))
	require.NoError(t, store.RevokeDeviceToken(ctx, alice, older.ID, now.Add(time.Hour)), "revoke is idempotent")
	got, err = store.GetDeviceToken(ctx, older.ID)
	require.NoError(t, err)
	require.NotNil(t, got.RevokedAt)
	require.True(t, got.RevokedAt.Equal(now), "a second revoke keeps the first time")

	require.NoError(t, store.TouchDeviceToken(ctx, newer.ID, now.Add(time.Minute)))
	got, err = store.GetDeviceToken(ctx, newer.ID)
	require.NoError(t, err)
	require.NotNil(t, got.LastUsedAt)
	require.True(t, got.LastUsedAt.Equal(now.Add(time.Minute)))

	require.ErrorIs(t, store.TouchDeviceToken(ctx, uuid.New(), now), ErrDeviceTokenNotFound)
	_, err = store.GetDeviceToken(ctx, uuid.New())
	require.ErrorIs(t, err, ErrDeviceTokenNotFound)
}

func TestPGStore_DeleteExpiredDeviceCodes(t *testing.T) {
	store, ctx := newDeviceTestStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	require.NoError(t, store.CreateDeviceCode(ctx, newTestDeviceCode("OLDCODE1", now.Add(-time.Hour))))
	require.NoError(t, store.CreateDeviceCode(ctx, newTestDeviceCode("LIVECODE", now)))

	n, err := store.DeleteExpiredDeviceCodes(ctx, now)
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
	_, err = store.GetDeviceCodeByUserCode(ctx, "OLDCODE1")
	require.ErrorIs(t, err, ErrDeviceCodeNotFound)
	_, err = store.GetDeviceCodeByUserCode(ctx, "LIVECODE")
	require.NoError(t, err)
}

func TestPGStore_RateLimit(t *testing.T) {
	store, ctx := newDeviceTestStore(t)
	window := time.Now().UTC().Truncate(time.Minute)

	for want := 1; want <= 3; want++ {
		hits, err := store.HitRateLimit(ctx, "device_code:203.0.113.7", window)
		require.NoError(t, err)
		require.Equal(t, want, hits)
	}
	hits, err := store.HitRateLimit(ctx, "device_code:198.51.100.1", window)
	require.NoError(t, err)
	require.Equal(t, 1, hits, "buckets are counted apart")
	hits, err = store.HitRateLimit(ctx, "device_code:203.0.113.7", window.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, 1, hits, "a new window starts at 1")

	n, err := store.DeleteRateLimitsBefore(ctx, window.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, int64(2), n)
}

func TestPGStore_RateLimitConcurrent(t *testing.T) {
	store, ctx := newDeviceTestStore(t)
	window := time.Now().UTC().Truncate(time.Minute)

	var wg sync.WaitGroup
	var mu sync.Mutex
	var seen []int
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hits, err := store.HitRateLimit(ctx, "device_code:concurrent", window)
			require.NoError(t, err)
			mu.Lock()
			seen = append(seen, hits)
			mu.Unlock()
		}()
	}
	wg.Wait()
	sort.Ints(seen)
	for i, hits := range seen {
		require.Equal(t, i+1, hits, "each hit gets its own count, so two replicas can't both pass the limit")
	}
}
