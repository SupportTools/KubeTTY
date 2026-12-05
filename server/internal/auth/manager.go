package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	log "github.com/sirupsen/logrus"
	"golang.org/x/crypto/bcrypt"
)

// RefreshTokenDelimiter separates the token ID and secret.
const RefreshTokenDelimiter = "."

// Errors returned by Manager operations.
var (
	ErrInvalidCredentials = errors.New("invalid username or password")
	ErrTokenMalformed     = errors.New("token malformed")
	ErrTokenExpired       = errors.New("token expired")
	ErrTokenRevoked       = errors.New("token revoked")
	ErrWeakPassword       = errors.New("password must be at least 8 characters")
	// ErrNotAdmitted means the account may no longer sign in (for example it left the GitHub team).
	ErrNotAdmitted = errors.New("account is not allowed to sign in")
)

// Roles carried in the access token.
const (
	RoleAdmin = "admin"
	RoleUser  = "user"
)

// Admission decides, when tokens are issued or refreshed, whether user may
// sign in and with which role. It returns ErrNotAdmitted to refuse.
type Admission func(ctx context.Context, user *User) (role string, err error)

// TokenPair captures newly issued JWT + refresh token values.
type TokenPair struct {
	AccessToken      string
	AccessExpiresAt  time.Time
	RefreshToken     string
	RefreshTokenID   uuid.UUID
	RefreshExpiresAt time.Time
	AccessIssuedAt   time.Time
	RefreshIssuedAt  time.Time
}

// TokenMetadata stores optional metadata for refresh tokens.
type TokenMetadata struct {
	CreatedBy string
	UserAgent string
	ClientIP  string
}

// AccessClaims defines our JWT payload.
type AccessClaims struct {
	Username    string `json:"username"`
	Role        string `json:"role,omitempty"`
	GitHubLogin string `json:"gh,omitempty"`
	// DeviceID is the device token this access token was minted from.
	DeviceID string `json:"did,omitempty"`
	jwt.RegisteredClaims
}

// Manager handles password and token workflows.
type Manager struct {
	store      Store
	secret     []byte
	issuer     string
	accessTTL  time.Duration
	refreshTTL time.Duration
	now        func() time.Time
	admission  Admission
}

// NewManager configures an auth manager.
// SetAdmission installs the admission check. Without one every active
// account is admitted as admin, which is how local and Access modes behave.
func (m *Manager) SetAdmission(a Admission) {
	m.admission = a
}

func (m *Manager) admit(ctx context.Context, user *User) (string, error) {
	if m.admission == nil {
		return RoleAdmin, nil
	}
	return m.admission(ctx, user)
}

func NewManager(store Store, secret string, issuer string, accessTTL, refreshTTL time.Duration) (*Manager, error) {
	key, err := decodeSecret(secret)
	if err != nil {
		return nil, err
	}
	return &Manager{
		store:      store,
		secret:     key,
		issuer:     issuer,
		accessTTL:  accessTTL,
		refreshTTL: refreshTTL,
		now:        time.Now,
	}, nil
}

// Authenticate verifies username/password and ensures the user is active.
func (m *Manager) Authenticate(ctx context.Context, username, password string) (*User, error) {
	log.WithFields(log.Fields{
		"username": username,
	}).Debug("auth/manager: authentication attempt")

	user, err := m.store.GetUserByUsername(ctx, username)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) {
			log.WithFields(log.Fields{
				"username": username,
			}).Debug("auth/manager: user not found")
			return nil, ErrInvalidCredentials
		}
		log.WithFields(log.Fields{
			"username": username,
			"error":    err.Error(),
		}).Error("auth/manager: failed to get user")
		return nil, err
	}
	if !user.IsActive {
		log.WithFields(log.Fields{
			"username": username,
			"user_id":  user.ID.String(),
		}).Warn("auth/manager: inactive user authentication attempt")
		return nil, ErrInvalidCredentials
	}
	if err := bcrypt.CompareHashAndPassword(user.PasswordHash, []byte(password)); err != nil {
		log.WithFields(log.Fields{
			"username": username,
			"user_id":  user.ID.String(),
		}).Warn("auth/manager: password validation failed")
		return nil, ErrInvalidCredentials
	}
	log.WithFields(log.Fields{
		"username": username,
		"user_id":  user.ID.String(),
	}).Info("auth/manager: authentication successful")
	return user, nil
}

// ChangePassword verifies the current password and updates to the new password.
// It also revokes all existing refresh tokens for security.
func (m *Manager) ChangePassword(ctx context.Context, userID uuid.UUID, currentPassword, newPassword string) error {
	log.WithFields(log.Fields{
		"user_id": userID.String(),
	}).Debug("auth/manager: password change attempt")

	// Validate new password strength
	if len(newPassword) < 8 {
		log.WithFields(log.Fields{
			"user_id": userID.String(),
		}).Warn("auth/manager: password change failed - weak password")
		return ErrWeakPassword
	}

	// Get the user
	user, err := m.store.GetUser(ctx, userID)
	if err != nil {
		log.WithFields(log.Fields{
			"user_id": userID.String(),
			"error":   err.Error(),
		}).Error("auth/manager: failed to get user for password change")
		return err
	}

	// Verify current password
	if err := bcrypt.CompareHashAndPassword(user.PasswordHash, []byte(currentPassword)); err != nil {
		log.WithFields(log.Fields{
			"user_id":  userID.String(),
			"username": user.Username,
		}).Warn("auth/manager: password change failed - current password incorrect")
		return ErrInvalidCredentials
	}

	// Hash new password
	newHash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		log.WithFields(log.Fields{
			"user_id": userID.String(),
			"error":   err.Error(),
		}).Error("auth/manager: failed to hash new password")
		return fmt.Errorf("hash new password: %w", err)
	}

	// Update password in store
	if err := m.store.UpdateUserPassword(ctx, userID, newHash); err != nil {
		log.WithFields(log.Fields{
			"user_id": userID.String(),
			"error":   err.Error(),
		}).Error("auth/manager: failed to update password in store")
		return err
	}

	// Revoke all existing refresh tokens for security
	revokedCount, err := m.store.RevokeRefreshTokensByUser(ctx, userID, m.now())
	if err != nil {
		log.WithFields(log.Fields{
			"user_id": userID.String(),
			"error":   err.Error(),
		}).Warn("auth/manager: failed to revoke refresh tokens after password change")
		// Log the error but don't fail the password change
		// The password was successfully changed
		return nil
	}

	log.WithFields(log.Fields{
		"user_id":        userID.String(),
		"username":       user.Username,
		"revoked_tokens": revokedCount,
	}).Info("auth/manager: password changed successfully")

	return nil
}

// IssueTokenPair creates signed access/refresh tokens for the user.
func (m *Manager) IssueTokenPair(ctx context.Context, user *User, meta TokenMetadata) (*TokenPair, error) {
	log.WithFields(log.Fields{
		"user_id":   user.ID.String(),
		"username":  user.Username,
		"client_ip": meta.ClientIP,
	}).Debug("auth/manager: issuing token pair")

	role, err := m.admit(ctx, user)
	if err != nil {
		return nil, err
	}
	now := m.now()
	accessExp := now.Add(m.accessTTL)
	accessToken, err := m.signAccessToken(user, role, "", now, accessExp)
	if err != nil {
		log.WithFields(log.Fields{
			"user_id":  user.ID.String(),
			"username": user.Username,
			"error":    err.Error(),
		}).Error("auth/manager: failed to sign access token")
		return nil, err
	}
	refresh, err := m.createRefreshToken(ctx, user.ID, now, meta)
	if err != nil {
		log.WithFields(log.Fields{
			"user_id":  user.ID.String(),
			"username": user.Username,
			"error":    err.Error(),
		}).Error("auth/manager: failed to create refresh token")
		return nil, err
	}
	log.WithFields(log.Fields{
		"user_id":            user.ID.String(),
		"username":           user.Username,
		"refresh_token_id":   refresh.record.TokenID.String(),
		"access_expires_at":  accessExp.Format("2006-01-02T15:04:05Z07:00"),
		"refresh_expires_at": refresh.record.ExpiresAt.Format("2006-01-02T15:04:05Z07:00"),
	}).Info("auth/manager: token pair issued successfully")
	return &TokenPair{
		AccessToken:      accessToken,
		AccessExpiresAt:  accessExp,
		AccessIssuedAt:   now,
		RefreshToken:     refresh.plain,
		RefreshTokenID:   refresh.record.TokenID,
		RefreshExpiresAt: refresh.record.ExpiresAt,
		RefreshIssuedAt:  refresh.record.IssuedAt,
	}, nil
}

// Refresh validates the refresh token and issues a new access token.
// The refresh token is reused (no rotation) to avoid race conditions
// when multiple refresh requests occur close together.
func (m *Manager) Refresh(ctx context.Context, token string, meta TokenMetadata) (*TokenPair, error) {
	tokenID, secret, err := ParseRefreshToken(token)
	if err != nil {
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Warn("auth/manager: refresh token parse failed")
		return nil, err
	}
	log.WithFields(log.Fields{
		"token_id":  tokenID.String(),
		"client_ip": meta.ClientIP,
	}).Debug("auth/manager: refresh token validation attempt")

	record, err := m.store.GetRefreshToken(ctx, tokenID)
	if err != nil {
		log.WithFields(log.Fields{
			"token_id": tokenID.String(),
			"error":    err.Error(),
		}).Warn("auth/manager: refresh token not found in store")
		return nil, err
	}
	now := m.now()
	if record.RevokedAt != nil {
		log.WithFields(log.Fields{
			"token_id":   tokenID.String(),
			"user_id":    record.UserID.String(),
			"revoked_at": record.RevokedAt.Format("2006-01-02T15:04:05Z07:00"),
		}).Warn("auth/manager: refresh token was revoked")
		return nil, ErrTokenRevoked
	}
	if now.After(record.ExpiresAt) {
		log.WithFields(log.Fields{
			"token_id":   tokenID.String(),
			"user_id":    record.UserID.String(),
			"expires_at": record.ExpiresAt.Format("2006-01-02T15:04:05Z07:00"),
		}).Warn("auth/manager: refresh token expired")
		return nil, ErrTokenExpired
	}
	if !hmac.Equal(record.TokenHash, hashSecret(secret)) {
		log.WithFields(log.Fields{
			"token_id": tokenID.String(),
			"user_id":  record.UserID.String(),
		}).Warn("auth/manager: refresh token secret mismatch")
		return nil, ErrTokenMalformed
	}
	user, err := m.store.GetUser(ctx, record.UserID)
	if err != nil {
		log.WithFields(log.Fields{
			"token_id": tokenID.String(),
			"user_id":  record.UserID.String(),
			"error":    err.Error(),
		}).Error("auth/manager: failed to get user for refresh")
		return nil, err
	}
	if !user.IsActive {
		log.WithFields(log.Fields{
			"token_id": tokenID.String(),
			"user_id":  user.ID.String(),
			"username": user.Username,
		}).Warn("auth/manager: refresh token for inactive user")
		return nil, ErrInvalidCredentials
	}
	role, err := m.admit(ctx, user)
	if errors.Is(err, ErrNotAdmitted) {
		if rerr := m.store.RevokeRefreshToken(ctx, tokenID, now); rerr != nil {
			log.WithError(rerr).WithField("token_id", tokenID.String()).Warn("auth/manager: could not revoke refresh token of a refused account")
		}
		log.WithFields(log.Fields{
			"user_id":  user.ID.String(),
			"username": user.Username,
		}).Warn("auth/manager: refresh refused, account no longer admitted")
		return nil, ErrNotAdmitted
	}
	if err != nil {
		return nil, err
	}

	// Issue new access token only (no rotation - reuse existing refresh token)
	accessExp := now.Add(m.accessTTL)
	accessToken, err := m.signAccessToken(user, role, "", now, accessExp)
	if err != nil {
		log.WithFields(log.Fields{
			"token_id": tokenID.String(),
			"user_id":  user.ID.String(),
			"username": user.Username,
			"error":    err.Error(),
		}).Error("auth/manager: failed to sign new access token during refresh")
		return nil, err
	}

	log.WithFields(log.Fields{
		"token_id":          tokenID.String(),
		"user_id":           user.ID.String(),
		"username":          user.Username,
		"access_expires_at": accessExp.Format("2006-01-02T15:04:05Z07:00"),
	}).Info("auth/manager: refresh successful, new access token issued")

	return &TokenPair{
		AccessToken:      accessToken,
		AccessExpiresAt:  accessExp,
		AccessIssuedAt:   now,
		RefreshToken:     token, // Return the same refresh token
		RefreshTokenID:   tokenID,
		RefreshExpiresAt: record.ExpiresAt, // Original expiry
		RefreshIssuedAt:  record.IssuedAt,  // Original issue time
	}, nil
}

// DeviceAccess is an access token minted from a device token.
type DeviceAccess struct {
	Token     string
	ExpiresAt time.Time
	Role      string
	User      *User
}

// IssueDeviceAccessToken admits the device token's user again and signs an
// access token with its did claim, never outliving the device token.
func (m *Manager) IssueDeviceAccessToken(ctx context.Context, device *DeviceToken) (*DeviceAccess, error) {
	user, err := m.store.GetUser(ctx, device.UserID)
	if err != nil {
		return nil, err
	}
	if !user.IsActive {
		return nil, ErrInvalidCredentials
	}
	role, err := m.admit(ctx, user)
	if err != nil {
		return nil, err
	}
	now := m.now()
	exp := now.Add(m.accessTTL)
	if device.ExpiresAt.Before(exp) {
		exp = device.ExpiresAt
	}
	token, err := m.signAccessToken(user, role, device.ID.String(), now, exp)
	if err != nil {
		return nil, err
	}
	return &DeviceAccess{Token: token, ExpiresAt: exp, Role: role, User: user}, nil
}

// AccessTokenDevice returns the did claim and subject of a valid access token, without logging.
func (m *Manager) AccessTokenDevice(token string) (deviceID, subject string, ok bool) {
	parser := jwt.NewParser(jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), jwt.WithIssuer(m.issuer))
	claims := &AccessClaims{}
	if _, err := parser.ParseWithClaims(token, claims, func(*jwt.Token) (interface{}, error) { return m.secret, nil }); err != nil {
		return "", "", false
	}
	return claims.DeviceID, claims.Subject, true
}

// ValidateAccessToken parses and verifies a JWT access token.
func (m *Manager) ValidateAccessToken(token string) (*AccessClaims, error) {
	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(m.issuer),
	)
	claims := &AccessClaims{}
	_, err := parser.ParseWithClaims(token, claims, func(t *jwt.Token) (interface{}, error) {
		return m.secret, nil
	})
	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			log.WithFields(log.Fields{
				"username": claims.Username,
				"subject":  claims.Subject,
			}).Debug("auth/manager: access token expired")
			return nil, ErrTokenExpired
		}
		log.WithFields(log.Fields{
			"error": err.Error(),
		}).Warn("auth/manager: access token validation failed")
		return nil, fmt.Errorf("parse access token: %w", err)
	}
	log.WithFields(log.Fields{
		"username": claims.Username,
		"subject":  claims.Subject,
	}).Debug("auth/manager: access token validated successfully")
	return claims, nil
}

type refreshResult struct {
	plain  string
	record RefreshToken
}

func (m *Manager) signAccessToken(user *User, role, deviceID string, issuedAt, expiresAt time.Time) (string, error) {
	claims := AccessClaims{
		Username:    user.Username,
		Role:        role,
		GitHubLogin: user.GitHubLogin,
		DeviceID:    deviceID,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   user.ID.String(),
			Issuer:    m.issuer,
			IssuedAt:  jwt.NewNumericDate(issuedAt),
			NotBefore: jwt.NewNumericDate(issuedAt),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString(m.secret)
	if err != nil {
		return "", fmt.Errorf("sign access token: %w", err)
	}
	return signed, nil
}

func (m *Manager) createRefreshToken(ctx context.Context, userID uuid.UUID, now time.Time, meta TokenMetadata) (*refreshResult, error) {
	tokenID := uuid.New()
	secretBytes, err := randomBytes(32)
	if err != nil {
		return nil, err
	}
	secretEncoded := base64.RawURLEncoding.EncodeToString(secretBytes)
	plain := fmt.Sprintf("%s%s%s", tokenID.String(), RefreshTokenDelimiter, secretEncoded)
	rec := RefreshToken{
		TokenID:   tokenID,
		UserID:    userID,
		TokenHash: hashSecret(secretBytes),
		IssuedAt:  now,
		ExpiresAt: now.Add(m.refreshTTL),
		CreatedBy: meta.CreatedBy,
		UserAgent: meta.UserAgent,
		ClientIP:  meta.ClientIP,
	}
	if err := m.store.InsertRefreshToken(ctx, rec); err != nil {
		return nil, err
	}
	return &refreshResult{plain: plain, record: rec}, nil
}

func decodeSecret(secret string) ([]byte, error) {
	if secret == "" {
		return nil, fmt.Errorf("jwt secret required")
	}
	if decoded, err := base64.StdEncoding.DecodeString(secret); err == nil {
		if len(decoded) < 32 {
			return nil, fmt.Errorf("decoded JWT secret must be at least 32 bytes")
		}
		return decoded, nil
	}
	if len(secret) < 32 {
		return nil, fmt.Errorf("JWT secret must be base64-encoded or >=32 bytes")
	}
	return []byte(secret), nil
}

// ParseRefreshToken splits the encoded refresh token string.
func ParseRefreshToken(token string) (uuid.UUID, []byte, error) {
	parts := strings.Split(token, RefreshTokenDelimiter)
	if len(parts) != 2 {
		return uuid.Nil, nil, ErrTokenMalformed
	}
	tokenID, err := uuid.Parse(parts[0])
	if err != nil {
		return uuid.Nil, nil, ErrTokenMalformed
	}
	secretBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return uuid.Nil, nil, ErrTokenMalformed
	}
	return tokenID, secretBytes, nil
}

func hashSecret(secret []byte) []byte {
	sum := sha256.Sum256(secret)
	return sum[:]
}

func randomBytes(n int) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("rand read: %w", err)
	}
	return buf, nil
}
