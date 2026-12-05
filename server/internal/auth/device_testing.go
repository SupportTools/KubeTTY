package auth

import (
	"bytes"
	"context"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
)

// MockDeviceStore is an in-memory DeviceStore for unit tests.
type MockDeviceStore struct {
	mu     sync.Mutex
	codes  map[uuid.UUID]*DeviceCode
	tokens map[uuid.UUID]*DeviceToken
	limits map[string]int
	Err    error
}

var _ DeviceStore = (*MockDeviceStore)(nil)

func NewMockDeviceStore() *MockDeviceStore {
	return &MockDeviceStore{
		codes:  map[uuid.UUID]*DeviceCode{},
		tokens: map[uuid.UUID]*DeviceToken{},
		limits: map[string]int{},
	}
}

func (m *MockDeviceStore) CreateDeviceCode(_ context.Context, c DeviceCode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return m.Err
	}
	for _, existing := range m.codes {
		if existing.UserCode == c.UserCode {
			return ErrUserCodeTaken
		}
	}
	c.Status = DeviceCodePending
	m.codes[c.ID] = &c
	return nil
}

func (m *MockDeviceStore) GetDeviceCodeByUserCode(_ context.Context, userCode string) (*DeviceCode, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return nil, m.Err
	}
	for _, c := range m.codes {
		if c.UserCode == userCode {
			cp := *c
			return &cp, nil
		}
	}
	return nil, ErrDeviceCodeNotFound
}

func (m *MockDeviceStore) DecideDeviceCode(_ context.Context, userCode string, userID uuid.UUID, status DeviceCodeStatus, deviceName string, now time.Time) (*DeviceCode, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return nil, m.Err
	}
	for _, c := range m.codes {
		if c.UserCode == userCode && c.Status == DeviceCodePending && now.Before(c.ExpiresAt) {
			c.Status = status
			c.UserID = &userID
			c.DeviceName = deviceName
			c.DecidedAt = &now
			cp := *c
			return &cp, nil
		}
	}
	return nil, ErrDeviceCodeNotPending
}

func (m *MockDeviceStore) PollDeviceCode(_ context.Context, hash []byte, now time.Time) (*DeviceCode, *time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return nil, nil, m.Err
	}
	for _, c := range m.codes {
		if bytes.Equal(c.DeviceCodeHash, hash) {
			prev := c.LastPolledAt
			c.LastPolledAt = &now
			cp := *c
			return &cp, prev, nil
		}
	}
	return nil, nil, ErrDeviceCodeNotFound
}

func (m *MockDeviceStore) RedeemDeviceCode(_ context.Context, codeID, tokenID uuid.UUID, tokenHash []byte, tokenExpiresAt, now time.Time) (*DeviceToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return nil, m.Err
	}
	c, ok := m.codes[codeID]
	if !ok || c.Status != DeviceCodeApproved || !now.Before(c.ExpiresAt) || c.UserID == nil {
		return nil, ErrDeviceCodeNotReady
	}
	c.Status = DeviceCodeRedeemed
	c.RedeemedAt = &now
	c.DeviceTokenID = &tokenID
	t := &DeviceToken{
		ID:            tokenID,
		UserID:        *c.UserID,
		Name:          c.DeviceName,
		TokenHash:     tokenHash,
		ClientOS:      c.ClientOS,
		ClientVersion: c.ClientVersion,
		ClientIP:      c.ClientIP,
		CreatedAt:     now,
		ExpiresAt:     tokenExpiresAt,
	}
	m.tokens[tokenID] = t
	cp := *t
	return &cp, nil
}

func (m *MockDeviceStore) DeleteExpiredDeviceCodes(_ context.Context, cutoff time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for id, c := range m.codes {
		if c.ExpiresAt.Before(cutoff) {
			delete(m.codes, id)
			n++
		}
	}
	return n, m.Err
}

func (m *MockDeviceStore) GetDeviceToken(_ context.Context, id uuid.UUID) (*DeviceToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return nil, m.Err
	}
	t, ok := m.tokens[id]
	if !ok {
		return nil, ErrDeviceTokenNotFound
	}
	cp := *t
	return &cp, nil
}

func (m *MockDeviceStore) ListDeviceTokens(_ context.Context, userID uuid.UUID) ([]DeviceToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return nil, m.Err
	}
	var out []DeviceToken
	for _, t := range m.tokens {
		if t.UserID == userID {
			out = append(out, *t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MockDeviceStore) RevokeDeviceToken(_ context.Context, userID, id uuid.UUID, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return m.Err
	}
	t, ok := m.tokens[id]
	if !ok || t.UserID != userID {
		return ErrDeviceTokenNotFound
	}
	if t.RevokedAt == nil {
		t.RevokedAt = &now
	}
	return nil
}

func (m *MockDeviceStore) TouchDeviceToken(_ context.Context, id uuid.UUID, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return m.Err
	}
	t, ok := m.tokens[id]
	if !ok {
		return ErrDeviceTokenNotFound
	}
	t.LastUsedAt = &now
	return nil
}

func (m *MockDeviceStore) HitRateLimit(_ context.Context, bucket string, windowStart time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return 0, m.Err
	}
	key := bucket + "@" + windowStart.UTC().Format(time.RFC3339Nano)
	m.limits[key]++
	return m.limits[key], nil
}

func (m *MockDeviceStore) DeleteRateLimitsBefore(context.Context, time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := int64(len(m.limits))
	m.limits = map[string]int{}
	return n, m.Err
}
