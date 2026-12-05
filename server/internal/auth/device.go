package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	log "github.com/sirupsen/logrus"
)

// UserCodeAlphabet is the RFC 8628 section 6.1 consonant alphabet.
const UserCodeAlphabet = "BCDFGHJKLMNPQRSTVWXZ"

const (
	userCodeLength     = 8
	deviceTokenPrefix  = "kdt_"
	codeStartBucket    = "device_code:"
	userCodeAttempts   = 5
	expiredCodeKeepFor = time.Hour
)

var (
	ErrAuthorizationPending = errors.New("authorization pending")
	ErrSlowDown             = errors.New("polling too fast")
	ErrDeviceCodeExpired    = errors.New("device code expired or already used")
	ErrAccessDenied         = errors.New("device login denied")
)

// RateLimitError means the caller must wait RetryAfter before trying again.
type RateLimitError struct {
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("rate limited, retry after %s", e.RetryAfter)
}

type DeviceFlowConfig struct {
	CodeTTL         time.Duration
	PollInterval    time.Duration
	TokenTTL        time.Duration
	StartsPerMinute int
	Now             func() time.Time
}

func DefaultDeviceFlowConfig() DeviceFlowConfig {
	return DeviceFlowConfig{
		CodeTTL:         10 * time.Minute,
		PollInterval:    5 * time.Second,
		TokenTTL:        30 * 24 * time.Hour,
		StartsPerMinute: 10,
		Now:             time.Now,
	}
}

// DeviceClient is what the CLI reports about itself, plus the client IP.
type DeviceClient struct {
	Name    string
	OS      string
	Version string
	IP      string
}

type DeviceStart struct {
	DeviceCode string
	UserCode   string
	ExpiresIn  time.Duration
	Interval   time.Duration
}

// DeviceFlow is the CLI device login: the CLI starts a code, the user decides in the browser, the CLI redeems it once.
type DeviceFlow struct {
	store DeviceStore
	cfg   DeviceFlowConfig
}

func NewDeviceFlow(store DeviceStore, cfg DeviceFlowConfig) *DeviceFlow {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &DeviceFlow{store: store, cfg: cfg}
}

func (f *DeviceFlow) Config() DeviceFlowConfig {
	return f.cfg
}

// Start creates a device code, at most StartsPerMinute per client IP across all replicas.
func (f *DeviceFlow) Start(ctx context.Context, client DeviceClient) (*DeviceStart, error) {
	now := f.cfg.Now()
	window := now.Truncate(time.Minute)
	hits, err := f.store.HitRateLimit(ctx, codeStartBucket+client.IP, window)
	if err != nil {
		return nil, err
	}
	if hits > f.cfg.StartsPerMinute {
		return nil, &RateLimitError{RetryAfter: window.Add(time.Minute).Sub(now)}
	}

	deviceCode, err := randomToken()
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(deviceCode))
	for range userCodeAttempts {
		userCode, err := newUserCode()
		if err != nil {
			return nil, err
		}
		err = f.store.CreateDeviceCode(ctx, DeviceCode{
			ID:             uuid.New(),
			DeviceCodeHash: sum[:],
			UserCode:       userCode,
			ClientName:     client.Name,
			ClientOS:       client.OS,
			ClientVersion:  client.Version,
			ClientIP:       client.IP,
			CreatedAt:      now,
			ExpiresAt:      now.Add(f.cfg.CodeTTL),
		})
		if errors.Is(err, ErrUserCodeTaken) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return &DeviceStart{
			DeviceCode: deviceCode,
			UserCode:   FormatUserCode(userCode),
			ExpiresIn:  f.cfg.CodeTTL,
			Interval:   f.cfg.PollInterval,
		}, nil
	}
	return nil, fmt.Errorf("start device login: no free user code after %d attempts", userCodeAttempts)
}

// Lookup returns a live pending code for the approval page.
func (f *DeviceFlow) Lookup(ctx context.Context, userCode string) (*DeviceCode, error) {
	code, ok := NormalizeUserCode(userCode)
	if !ok {
		return nil, ErrDeviceCodeNotFound
	}
	c, err := f.store.GetDeviceCodeByUserCode(ctx, code)
	if err != nil {
		return nil, err
	}
	if c.Status != DeviceCodePending || !f.cfg.Now().Before(c.ExpiresAt) {
		return nil, ErrDeviceCodeExpired
	}
	return c, nil
}

func (f *DeviceFlow) Decide(ctx context.Context, userCode string, userID uuid.UUID, approve bool, deviceName string) (*DeviceCode, error) {
	code, ok := NormalizeUserCode(userCode)
	if !ok {
		return nil, ErrDeviceCodeNotFound
	}
	status := DeviceCodeDenied
	if approve {
		status = DeviceCodeApproved
	} else {
		deviceName = ""
	}
	c, err := f.store.DecideDeviceCode(ctx, code, userID, status, deviceName, f.cfg.Now())
	if !errors.Is(err, ErrDeviceCodeNotPending) {
		return c, err
	}
	if _, err := f.store.GetDeviceCodeByUserCode(ctx, code); err != nil {
		return nil, err
	}
	return nil, ErrDeviceCodeExpired
}

// Poll returns the device token and its plain value once, after approval.
func (f *DeviceFlow) Poll(ctx context.Context, deviceCode string) (*DeviceToken, string, error) {
	now := f.cfg.Now()
	sum := sha256.Sum256([]byte(deviceCode))
	c, prev, err := f.store.PollDeviceCode(ctx, sum[:], now)
	if err != nil {
		return nil, "", err
	}
	if !now.Before(c.ExpiresAt) {
		return nil, "", ErrDeviceCodeExpired
	}
	if prev != nil && now.Sub(*prev) < f.cfg.PollInterval {
		return nil, "", ErrSlowDown
	}
	switch c.Status {
	case DeviceCodePending:
		return nil, "", ErrAuthorizationPending
	case DeviceCodeDenied:
		return nil, "", ErrAccessDenied
	case DeviceCodeApproved:
	default:
		return nil, "", ErrDeviceCodeExpired
	}

	tokenID := uuid.New()
	secret, err := randomBytes(32)
	if err != nil {
		return nil, "", err
	}
	tok, err := f.store.RedeemDeviceCode(ctx, c.ID, tokenID, hashSecret(secret), now.Add(f.cfg.TokenTTL), now)
	if errors.Is(err, ErrDeviceCodeNotReady) {
		return nil, "", ErrDeviceCodeExpired
	}
	if err != nil {
		return nil, "", err
	}
	return tok, deviceTokenPrefix + tokenID.String() + RefreshTokenDelimiter + base64.RawURLEncoding.EncodeToString(secret), nil
}

// Cleanup deletes codes that expired over an hour ago and old rate limit windows.
func (f *DeviceFlow) Cleanup(ctx context.Context) error {
	cutoff := f.cfg.Now().Add(-expiredCodeKeepFor)
	codes, err := f.store.DeleteExpiredDeviceCodes(ctx, cutoff)
	if err != nil {
		return err
	}
	windows, err := f.store.DeleteRateLimitsBefore(ctx, cutoff)
	if err != nil {
		return err
	}
	log.WithFields(log.Fields{"device_codes": codes, "rate_limit_windows": windows}).Debug("auth/device: cleanup done")
	return nil
}

func (f *DeviceFlow) RunCleanup(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := f.Cleanup(ctx); err != nil && ctx.Err() == nil {
			log.WithError(err).Warn("auth/device: cleanup failed")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// AuthenticateDevice checks a plain device token from the CLI and records its use.
func (f *DeviceFlow) AuthenticateDevice(ctx context.Context, plain string) (*DeviceToken, error) {
	id, secret, err := ParseDeviceToken(plain)
	if err != nil {
		return nil, err
	}
	tok, err := f.store.GetDeviceToken(ctx, id)
	if errors.Is(err, ErrDeviceTokenNotFound) {
		return nil, ErrTokenMalformed
	}
	if err != nil {
		return nil, err
	}
	if !hmac.Equal(tok.TokenHash, hashSecret(secret)) {
		return nil, ErrTokenMalformed
	}
	if err := f.active(tok); err != nil {
		return nil, err
	}
	if err := f.store.TouchDeviceToken(ctx, tok.ID, f.cfg.Now()); err != nil {
		log.WithError(err).WithField("device_id", tok.ID.String()).Warn("auth/device: could not record device use")
	}
	return tok, nil
}

// CheckDevice is the did check: the device token must belong to userID and be neither revoked nor expired.
func (f *DeviceFlow) CheckDevice(ctx context.Context, deviceID, userID uuid.UUID) error {
	tok, err := f.store.GetDeviceToken(ctx, deviceID)
	if errors.Is(err, ErrDeviceTokenNotFound) {
		return ErrTokenRevoked
	}
	if err != nil {
		return err
	}
	if tok.UserID != userID {
		return ErrTokenRevoked
	}
	return f.active(tok)
}

func (f *DeviceFlow) active(tok *DeviceToken) error {
	if tok.RevokedAt != nil {
		return ErrTokenRevoked
	}
	if !f.cfg.Now().Before(tok.ExpiresAt) {
		return ErrTokenExpired
	}
	return nil
}

func (f *DeviceFlow) ListDevices(ctx context.Context, userID uuid.UUID) ([]DeviceToken, error) {
	return f.store.ListDeviceTokens(ctx, userID)
}

func (f *DeviceFlow) RevokeDevice(ctx context.Context, userID, deviceID uuid.UUID) error {
	return f.store.RevokeDeviceToken(ctx, userID, deviceID, f.cfg.Now())
}

func (f *DeviceFlow) Now() time.Time {
	return f.cfg.Now()
}

// IsDeviceToken reports whether s looks like a device token rather than a browser refresh token.
func IsDeviceToken(s string) bool {
	return strings.HasPrefix(s, deviceTokenPrefix)
}

func ParseDeviceToken(s string) (uuid.UUID, []byte, error) {
	rest, ok := strings.CutPrefix(s, deviceTokenPrefix)
	if !ok {
		return uuid.Nil, nil, ErrTokenMalformed
	}
	return ParseRefreshToken(rest)
}

// NormalizeUserCode accepts a user code in any case, with or without the dash.
func NormalizeUserCode(s string) (string, bool) {
	s = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(s)))
	if len(s) != userCodeLength {
		return "", false
	}
	for _, r := range s {
		if !strings.ContainsRune(UserCodeAlphabet, r) {
			return "", false
		}
	}
	return s, true
}

func FormatUserCode(code string) string {
	if len(code) != userCodeLength {
		return code
	}
	return code[:4] + "-" + code[4:]
}

func newUserCode() (string, error) {
	max := big.NewInt(int64(len(UserCodeAlphabet)))
	b := make([]byte, userCodeLength)
	for i := range b {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", fmt.Errorf("rand user code: %w", err)
		}
		b[i] = UserCodeAlphabet[n.Int64()]
	}
	return string(b), nil
}

func randomToken() (string, error) {
	b, err := randomBytes(32)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
