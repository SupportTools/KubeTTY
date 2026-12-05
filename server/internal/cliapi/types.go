// Package cliapi holds the gateway API contract used by the kubetty CLI and a client for it.
package cliapi

import "time"

const (
	PathDeviceCode    = "/api/device/code"
	PathDeviceToken   = "/api/device/token"
	PathDeviceRefresh = "/api/device/refresh"
	PathSSHCert       = "/api/ssh/cert"
	PathSSHCA         = "/api/ssh/ca"
	PathSSH           = "/ssh"
	PathProjects      = "/api/projects"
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
	ClientName    string `json:"client_name"`
	ClientOS      string `json:"client_os"`
	ClientVersion string `json:"client_version"`
}

type DeviceCodeResponse struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

type DeviceTokenRequest struct {
	DeviceCode string `json:"device_code"`
}

// DeviceTokenResponse is sent once, when the user approves the code.
type DeviceTokenResponse struct {
	DeviceToken string    `json:"device_token"`
	DeviceID    string    `json:"device_id"`
	DeviceName  string    `json:"device_name"`
	ExpiresAt   time.Time `json:"expires_at"`
	User        User      `json:"user"`
}

type User struct {
	Username    string `json:"username"`
	GitHubLogin string `json:"github_login,omitempty"`
}

type RefreshRequest struct {
	DeviceToken string `json:"device_token"`
}

type RefreshResponse struct {
	AccessToken     string    `json:"access_token"`
	AccessExpiresAt time.Time `json:"access_expires_at"`
	DeviceID        string    `json:"device_id"`
	DeviceName      string    `json:"device_name"`
	ExpiresAt       time.Time `json:"expires_at"`
}

type CertRequest struct {
	Project   string `json:"project"`
	PublicKey string `json:"public_key"`
	Client    string `json:"client"`
}

type CertResponse struct {
	Certificate string `json:"certificate"`
}

type HostKeysResponse struct {
	Project    string   `json:"project"`
	HostKeys   []string `json:"host_keys"`
	UserCAKeys []string `json:"user_ca_keys"`
}

type Project struct {
	ID              string `json:"id"`
	DisplayName     string `json:"displayName"`
	LifecycleStatus string `json:"lifecycleStatus"`
}

type ProjectsResponse struct {
	Projects []Project `json:"projects"`
}

// ErrorBody reads shared/errors.ErrorResponse, the device API's RFC 8628 errors and the auth middleware's {"error": "..."}.
type ErrorBody struct {
	Error            string `json:"error"`
	Message          string `json:"message,omitempty"`
	ErrorDescription string `json:"error_description,omitempty"`
}
