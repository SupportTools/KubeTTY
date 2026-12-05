package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type testClock struct{ t time.Time }

func (c *testClock) now() time.Time          { return c.t }
func (c *testClock) advance(d time.Duration) { c.t = c.t.Add(d) }
func newTestClock() *testClock               { return &testClock{t: time.Date(2026, 12, 5, 10, 0, 30, 0, time.UTC)} }
func laptop(ip string) DeviceClient {
	return DeviceClient{Name: "laptop", OS: "darwin/arm64", Version: "1.0.0", IP: ip}
}
func newTestFlow(store DeviceStore, clock *testClock) *DeviceFlow {
	cfg := DefaultDeviceFlowConfig()
	cfg.Now = clock.now
	return NewDeviceFlow(store, cfg)
}

func TestDeviceFlow_Start(t *testing.T) {
	store := NewMockDeviceStore()
	flow := newTestFlow(store, newTestClock())

	start, err := flow.Start(context.Background(), laptop("203.0.113.7"))
	require.NoError(t, err)
	require.Equal(t, 10*time.Minute, start.ExpiresIn)
	require.Equal(t, 5*time.Second, start.Interval)
	require.NotEmpty(t, start.DeviceCode)
	require.Len(t, start.UserCode, 9)
	require.Equal(t, byte('-'), start.UserCode[4])
	for _, r := range strings.ReplaceAll(start.UserCode, "-", "") {
		require.Contains(t, UserCodeAlphabet, string(r))
	}

	c, err := flow.Lookup(context.Background(), start.UserCode)
	require.NoError(t, err)
	require.Equal(t, "laptop", c.ClientName)
	require.Equal(t, "203.0.113.7", c.ClientIP)
	sum := sha256.Sum256([]byte(start.DeviceCode))
	require.Equal(t, sum[:], c.DeviceCodeHash, "only the hash of the device code is stored")
}

func TestDeviceFlow_StartRateLimitPerIP(t *testing.T) {
	clock := newTestClock()
	flow := newTestFlow(NewMockDeviceStore(), clock)
	ctx := context.Background()

	for i := range 10 {
		_, err := flow.Start(ctx, laptop("203.0.113.7"))
		require.NoError(t, err, "start %d", i+1)
	}
	_, err := flow.Start(ctx, laptop("203.0.113.7"))
	var rl *RateLimitError
	require.ErrorAs(t, err, &rl, "the 11th start in a minute is refused")
	require.Equal(t, 30*time.Second, rl.RetryAfter, "retry when the minute window ends")

	_, err = flow.Start(ctx, laptop("198.51.100.1"))
	require.NoError(t, err, "another address has its own limit")

	clock.advance(30 * time.Second)
	_, err = flow.Start(ctx, laptop("203.0.113.7"))
	require.NoError(t, err, "a new minute starts a new window")
}

type takenOnceStore struct {
	*MockDeviceStore
	calls int
}

func (s *takenOnceStore) CreateDeviceCode(ctx context.Context, c DeviceCode) error {
	s.calls++
	if s.calls == 1 {
		return ErrUserCodeTaken
	}
	return s.MockDeviceStore.CreateDeviceCode(ctx, c)
}

func TestDeviceFlow_StartRetriesTakenUserCode(t *testing.T) {
	store := &takenOnceStore{MockDeviceStore: NewMockDeviceStore()}
	flow := newTestFlow(store, newTestClock())
	_, err := flow.Start(context.Background(), laptop("203.0.113.7"))
	require.NoError(t, err)
	require.Equal(t, 2, store.calls)
}

func TestDeviceFlow_ApproveAndRedeemOnce(t *testing.T) {
	clock := newTestClock()
	flow := newTestFlow(NewMockDeviceStore(), clock)
	ctx := context.Background()
	userID := uuid.New()

	start, err := flow.Start(ctx, laptop("203.0.113.7"))
	require.NoError(t, err)

	_, _, err = flow.Poll(ctx, start.DeviceCode)
	require.ErrorIs(t, err, ErrAuthorizationPending)
	clock.advance(2 * time.Second)
	_, _, err = flow.Poll(ctx, start.DeviceCode)
	require.ErrorIs(t, err, ErrSlowDown, "polls closer than 5 s get slow_down")

	clock.advance(time.Second)
	_, err = flow.Decide(ctx, strings.ToLower(start.UserCode), userID, true, "work laptop")
	require.NoError(t, err)

	clock.advance(5 * time.Second)
	tok, plain, err := flow.Poll(ctx, start.DeviceCode)
	require.NoError(t, err)
	require.Equal(t, userID, tok.UserID)
	require.Equal(t, "work laptop", tok.Name)
	require.Equal(t, clock.t.Add(30*24*time.Hour), tok.ExpiresAt)

	require.True(t, strings.HasPrefix(plain, "kdt_"+tok.ID.String()+"."), "plain token carries its id")
	secret, err := base64.RawURLEncoding.DecodeString(strings.SplitN(plain, ".", 2)[1])
	require.NoError(t, err)
	require.Equal(t, hashSecret(secret), tok.TokenHash, "only the hash of the device token is stored")

	clock.advance(5 * time.Second)
	_, _, err = flow.Poll(ctx, start.DeviceCode)
	require.ErrorIs(t, err, ErrDeviceCodeExpired, "a code works once")

	_, err = flow.Lookup(ctx, start.UserCode)
	require.ErrorIs(t, err, ErrDeviceCodeExpired, "a used code can't be looked up")
}

func TestDeviceFlow_Deny(t *testing.T) {
	clock := newTestClock()
	flow := newTestFlow(NewMockDeviceStore(), clock)
	ctx := context.Background()

	start, err := flow.Start(ctx, laptop("203.0.113.7"))
	require.NoError(t, err)
	c, err := flow.Decide(ctx, start.UserCode, uuid.New(), false, "ignored")
	require.NoError(t, err)
	require.Equal(t, DeviceCodeDenied, c.Status)
	require.Empty(t, c.DeviceName)

	_, _, err = flow.Poll(ctx, start.DeviceCode)
	require.ErrorIs(t, err, ErrAccessDenied)

	_, err = flow.Decide(ctx, start.UserCode, uuid.New(), true, "late")
	require.ErrorIs(t, err, ErrDeviceCodeExpired, "a decided code can't be decided again")
}

func TestDeviceFlow_Expiry(t *testing.T) {
	clock := newTestClock()
	flow := newTestFlow(NewMockDeviceStore(), clock)
	ctx := context.Background()

	start, err := flow.Start(ctx, laptop("203.0.113.7"))
	require.NoError(t, err)
	clock.advance(10 * time.Minute)

	_, err = flow.Lookup(ctx, start.UserCode)
	require.ErrorIs(t, err, ErrDeviceCodeExpired)
	_, err = flow.Decide(ctx, start.UserCode, uuid.New(), true, "late")
	require.ErrorIs(t, err, ErrDeviceCodeExpired)
	_, _, err = flow.Poll(ctx, start.DeviceCode)
	require.ErrorIs(t, err, ErrDeviceCodeExpired)

	approved, err := flow.Start(ctx, laptop("203.0.113.7"))
	require.NoError(t, err)
	_, err = flow.Decide(ctx, approved.UserCode, uuid.New(), true, "slow cli")
	require.NoError(t, err)
	clock.advance(10 * time.Minute)
	_, _, err = flow.Poll(ctx, approved.DeviceCode)
	require.ErrorIs(t, err, ErrDeviceCodeExpired, "an approved code expires if the CLI never redeems it")
}

func TestDeviceFlow_UnknownCodes(t *testing.T) {
	flow := newTestFlow(NewMockDeviceStore(), newTestClock())
	ctx := context.Background()

	for _, code := range []string{"", "BCDF", "BCDF-GHJKL", "AEIO-UBCD", "BCDF-GHJ1"} {
		_, err := flow.Lookup(ctx, code)
		require.ErrorIs(t, err, ErrDeviceCodeNotFound, code)
	}
	_, err := flow.Lookup(ctx, "BCDF-GHJK")
	require.ErrorIs(t, err, ErrDeviceCodeNotFound)
	_, err = flow.Decide(ctx, "BCDF-GHJK", uuid.New(), true, "x")
	require.ErrorIs(t, err, ErrDeviceCodeNotFound)
	_, _, err = flow.Poll(ctx, "not-a-device-code")
	require.ErrorIs(t, err, ErrDeviceCodeNotFound)
}

func TestDeviceFlow_StoreErrors(t *testing.T) {
	store := NewMockDeviceStore()
	flow := newTestFlow(store, newTestClock())
	store.Err = errors.New("db down")
	_, err := flow.Start(context.Background(), laptop("203.0.113.7"))
	require.ErrorContains(t, err, "db down")
	var rl *RateLimitError
	require.False(t, errors.As(err, &rl))
}

func TestDeviceFlow_Cleanup(t *testing.T) {
	clock := newTestClock()
	store := NewMockDeviceStore()
	flow := newTestFlow(store, clock)
	ctx := context.Background()

	old, err := flow.Start(ctx, laptop("203.0.113.7"))
	require.NoError(t, err)
	clock.advance(70 * time.Minute)
	recent, err := flow.Start(ctx, laptop("203.0.113.7"))
	require.NoError(t, err)
	clock.advance(15 * time.Minute)

	require.NoError(t, flow.Cleanup(ctx))
	_, err = flow.Lookup(ctx, old.UserCode)
	require.ErrorIs(t, err, ErrDeviceCodeNotFound, "codes expired over an hour ago are deleted")
	_, err = flow.Lookup(ctx, recent.UserCode)
	require.ErrorIs(t, err, ErrDeviceCodeExpired, "recently expired codes stay so the page can say expired")
}

func TestNormalizeUserCode(t *testing.T) {
	for in, want := range map[string]string{
		"BCDF-GHJK":   "BCDFGHJK",
		"bcdf-ghjk":   "BCDFGHJK",
		"bcdfghjk":    "BCDFGHJK",
		" BCDF GHJK ": "BCDFGHJK",
	} {
		got, ok := NormalizeUserCode(in)
		require.True(t, ok, in)
		require.Equal(t, want, got, in)
	}
	require.Equal(t, "BCDF-GHJK", FormatUserCode("BCDFGHJK"))
}

func TestPGStore_DeviceFlowEndToEnd(t *testing.T) {
	store, ctx := newDeviceTestStore(t)
	userID := createDeviceTestUser(t, ctx, store, "flow-user")
	clock := &testClock{t: time.Now().UTC().Truncate(time.Minute).Add(30 * time.Second)}
	flow := newTestFlow(store, clock)

	for range 10 {
		_, err := flow.Start(ctx, laptop("203.0.113.9"))
		require.NoError(t, err)
	}
	_, err := flow.Start(ctx, laptop("203.0.113.9"))
	var rl *RateLimitError
	require.ErrorAs(t, err, &rl, "the limit holds in Postgres")

	start, err := flow.Start(ctx, laptop("203.0.113.10"))
	require.NoError(t, err)
	_, err = flow.Lookup(ctx, strings.ToLower(start.UserCode))
	require.NoError(t, err)
	_, _, err = flow.Poll(ctx, start.DeviceCode)
	require.ErrorIs(t, err, ErrAuthorizationPending)
	_, err = flow.Decide(ctx, start.UserCode, userID, true, "pg laptop")
	require.NoError(t, err)
	clock.advance(5 * time.Second)
	tok, plain, err := flow.Poll(ctx, start.DeviceCode)
	require.NoError(t, err)
	require.Equal(t, "pg laptop", tok.Name)
	require.True(t, strings.HasPrefix(plain, "kdt_"+tok.ID.String()))
	clock.advance(5 * time.Second)
	_, _, err = flow.Poll(ctx, start.DeviceCode)
	require.ErrorIs(t, err, ErrDeviceCodeExpired)

	clock.advance(2 * time.Hour)
	require.NoError(t, flow.Cleanup(ctx))
	_, err = flow.Lookup(ctx, start.UserCode)
	require.ErrorIs(t, err, ErrDeviceCodeNotFound)
}
