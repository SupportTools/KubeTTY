// Package cliapi holds the gateway API contract used by the kubetty CLI and a client for it.
package cliapi

import "time"

const (
	PathDeviceCode  = "/api/device/code"
	PathDeviceToken = "/api/device/token"
	PathSSHCert     = "/api/ssh/cert"
	PathSSHCA       = "/api/ssh/ca"
	PathSSH         = "/ssh"
	PathProjects    = "/api/projects"
)

const (
	GrantDeviceCode   = "device_code"
	GrantRefreshToken = "refresh_token"
)

const (
	CodeAuthorizationPending = "authorization_pending"
	CodeSlowDown             = "slow_down"
	CodeExpiredToken         = "expired_token"
	CodeAccessDenied         = "access_denied"
	CodeDraining             = "draining"
)

const (
	ClientSSH = "ssh"
	ClientMCP = "mcp"
)

type DeviceCodeRequest struct {
	ClientName string `json:"clientName"`
	OS         string `json:"os"`
	Arch       string `json:"arch"`
	CLIVersion string `json:"cliVersion"`
}

type DeviceCodeResponse struct {
	DeviceCode      string `json:"deviceCode"`
	UserCode        string `json:"userCode"`
	VerificationURI string `json:"verificationUri"`
	ExpiresIn       int    `json:"expiresIn"`
	Interval        int    `json:"interval"`
}

// TokenRequest polls a device code (GrantDeviceCode) or trades a device token for an access token (GrantRefreshToken).
type TokenRequest struct {
	GrantType   string `json:"grantType"`
	DeviceCode  string `json:"deviceCode,omitempty"`
	DeviceToken string `json:"deviceToken,omitempty"`
}

// TokenResponse carries DeviceToken only on the device code grant.
type TokenResponse struct {
	DeviceToken     string    `json:"deviceToken,omitempty"`
	AccessToken     string    `json:"accessToken"`
	AccessExpiresAt time.Time `json:"accessExpiresAt"`
	DeviceExpiresAt time.Time `json:"deviceExpiresAt"`
	User            User      `json:"user"`
	Device          Device    `json:"device"`
}

type User struct {
	Username    string `json:"username"`
	GitHubLogin string `json:"githubLogin,omitempty"`
}

type Device struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type CertRequest struct {
	Project   string `json:"project"`
	PublicKey string `json:"publicKey"`
	Client    string `json:"client"`
}

type CertResponse struct {
	Certificate string `json:"certificate"`
}

type HostKeysResponse struct {
	Project    string   `json:"project"`
	HostKeys   []string `json:"hostKeys"`
	UserCAKeys []string `json:"userCAKeys"`
}

type Project struct {
	ID              string `json:"id"`
	DisplayName     string `json:"displayName"`
	LifecycleStatus string `json:"lifecycleStatus"`
}

type ProjectsResponse struct {
	Projects []Project `json:"projects"`
}

// ErrorBody matches both shared/errors.ErrorResponse and the auth middleware's {"error": "..."}.
type ErrorBody struct {
	Error   string `json:"error"`
	Message string `json:"message,omitempty"`
}
