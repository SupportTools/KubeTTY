package cliapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

const (
	maxBodyBytes  = 1 << 20
	wsBufferBytes = 64 << 10
)

type Error struct {
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	msg := e.Message
	if msg == "" {
		msg = e.Code
	}
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	return fmt.Sprintf("%s (HTTP %d)", msg, e.Status)
}

func HasCode(err error, code string) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.Code == code
}

func StatusOf(err error) int {
	var apiErr *Error
	if errors.As(err, &apiErr) {
		return apiErr.Status
	}
	return 0
}

type Client struct {
	BaseURL   *url.URL
	HTTP      *http.Client
	UserAgent string
}

// ParseServer accepts https URLs, and http only for loopback hosts.
func ParseServer(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid server URL %q", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		host := u.Hostname()
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return nil, fmt.Errorf("server URL %q must use https", raw)
		}
	default:
		return nil, fmt.Errorf("server URL %q must use https", raw)
	}
	u.RawQuery, u.Fragment = "", ""
	return u, nil
}

func New(server *url.URL, userAgent string) *Client {
	return &Client{
		BaseURL:   server,
		HTTP:      &http.Client{Timeout: 30 * time.Second},
		UserAgent: userAgent,
	}
}

func (c *Client) StartDeviceLogin(ctx context.Context, req DeviceCodeRequest) (*DeviceCodeResponse, error) {
	var out DeviceCodeResponse
	if err := c.do(ctx, http.MethodPost, PathDeviceCode, nil, "", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PollDeviceToken(ctx context.Context, deviceCode string) (*DeviceTokenResponse, error) {
	var out DeviceTokenResponse
	if err := c.do(ctx, http.MethodPost, PathDeviceToken, nil, "", DeviceTokenRequest{DeviceCode: deviceCode}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) RefreshAccess(ctx context.Context, deviceToken string) (*RefreshResponse, error) {
	var out RefreshResponse
	if err := c.do(ctx, http.MethodPost, PathDeviceRefresh, nil, "", RefreshRequest{DeviceToken: deviceToken}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueCert(ctx context.Context, accessToken string, req CertRequest) (*CertResponse, error) {
	var out CertResponse
	if err := c.do(ctx, http.MethodPost, PathSSHCert, nil, accessToken, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) HostKeys(ctx context.Context, accessToken, project string) (*HostKeysResponse, error) {
	var out HostKeysResponse
	q := url.Values{"project": {project}}
	if err := c.do(ctx, http.MethodGet, PathSSHCA, q, accessToken, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) Projects(ctx context.Context, accessToken string) ([]Project, error) {
	var out ProjectsResponse
	if err := c.do(ctx, http.MethodGet, PathProjects, nil, accessToken, nil, &out); err != nil {
		return nil, err
	}
	return out.Projects, nil
}

func (c *Client) DialSSH(ctx context.Context, accessToken, project, client string) (*websocket.Conn, error) {
	u := c.endpoint(PathSSH, url.Values{"project": {project}, "client": {client}})
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	}
	dialer := websocket.Dialer{
		Proxy:            http.ProxyFromEnvironment,
		HandshakeTimeout: 15 * time.Second,
		ReadBufferSize:   wsBufferBytes,
		WriteBufferSize:  wsBufferBytes,
	}
	conn, resp, err := dialer.DialContext(ctx, u.String(), c.headers(accessToken))
	if err != nil {
		if resp != nil {
			defer func() { _ = resp.Body.Close() }()
			return nil, decodeError(resp)
		}
		return nil, err
	}
	return conn, nil
}

func (c *Client) endpoint(path string, q url.Values) *url.URL {
	u := *c.BaseURL
	u.Path = strings.TrimRight(u.Path, "/") + path
	u.RawQuery = q.Encode()
	return &u
}

func (c *Client) headers(accessToken string) http.Header {
	h := http.Header{}
	h.Set("User-Agent", c.UserAgent)
	if accessToken != "" {
		h.Set("Authorization", "Bearer "+accessToken)
	}
	return h
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, accessToken string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint(path, q).String(), body)
	if err != nil {
		return err
	}
	req.Header = c.headers(accessToken)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return decodeError(resp)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes)).Decode(out); err != nil {
		return fmt.Errorf("decode %s response: %w", path, err)
	}
	return nil
}

func decodeError(resp *http.Response) error {
	apiErr := &Error{Status: resp.StatusCode}
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
		apiErr.RetryAfter = time.Duration(s) * time.Second
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	var body ErrorBody
	if json.Unmarshal(raw, &body) == nil {
		apiErr.Code, apiErr.Message = body.Error, body.Message
		if apiErr.Message == "" {
			apiErr.Message = body.ErrorDescription
		}
	} else if text := strings.TrimSpace(string(raw)); len(text) <= 200 {
		apiErr.Message = text
	}
	return apiErr
}
