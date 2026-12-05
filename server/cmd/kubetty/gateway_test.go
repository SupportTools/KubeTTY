package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/supporttools/KubeTTY/server/internal/cliapi"
)

// TestMain lets ssh run this test binary as kubetty in the end-to-end tests.
func TestMain(m *testing.M) {
	if os.Getenv("KUBETTY_TEST_RUN_MAIN") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

const (
	testDeviceCode  = "dc-1"
	testDeviceToken = "dt-1"
	testAccessToken = "at-1"
)

// fakeGateway stands in for the device, cert, host key, projects and /ssh endpoints.
type fakeGateway struct {
	t   *testing.T
	srv *httptest.Server
	ca  ssh.Signer

	mu             sync.Mutex
	projects       []string
	servedHostKeys map[string][]ssh.PublicKey
	sshdHostKey    map[string]ssh.Signer
	pollScript     []string
	polls          int
	revoked        bool
	signOtherKey   bool
	drainingLeft   int
	sshRefusal     *cliapi.Error
	sshMode        string
	closeText      string
	received       bytes.Buffer
	hits           map[string]int
	deviceCodeReq  cliapi.DeviceCodeRequest
	certReqs       []cliapi.CertRequest
	userAgents     []string
}

func newFakeGateway(t *testing.T, projects ...string) *fakeGateway {
	t.Helper()
	g := &fakeGateway{
		t:              t,
		ca:             newSigner(t),
		projects:       projects,
		servedHostKeys: map[string][]ssh.PublicKey{},
		sshdHostKey:    map[string]ssh.Signer{},
		hits:           map[string]int{},
		sshMode:        "echo",
	}
	for _, p := range projects {
		g.setHostKey(p, newSigner(t))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+cliapi.PathDeviceCode, g.handleDeviceCode)
	mux.HandleFunc("POST "+cliapi.PathDeviceToken, g.handleToken)
	mux.HandleFunc("POST "+cliapi.PathDeviceRefresh, g.handleRefresh)
	mux.HandleFunc("POST "+cliapi.PathSSHCert, g.auth(g.handleCert))
	mux.HandleFunc("GET "+cliapi.PathSSHCA, g.auth(g.handleCA))
	mux.HandleFunc("GET "+cliapi.PathProjects, g.auth(g.handleProjects))
	mux.HandleFunc("GET "+cliapi.PathSSH, g.auth(g.handleSSH))
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.hits[r.URL.Path]++
		g.userAgents = append(g.userAgents, r.UserAgent())
		g.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func newSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	s, err := ssh.NewSignerFromKey(priv)
	require.NoError(t, err)
	return s
}

func (g *fakeGateway) url() *url.URL {
	u, err := url.Parse(g.srv.URL)
	require.NoError(g.t, err)
	return u
}

// setHostKey makes sshd use key and the gateway serve it.
func (g *fakeGateway) setHostKey(project string, key ssh.Signer) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.sshdHostKey[project] = key
	g.servedHostKeys[project] = []ssh.PublicKey{key.PublicKey()}
}

func (g *fakeGateway) addProject(project string) {
	g.mu.Lock()
	g.projects = append(g.projects, project)
	g.mu.Unlock()
	g.setHostKey(project, newSigner(g.t))
}

func (g *fakeGateway) hitCount(path string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.hits[path]
}

func (g *fakeGateway) allowed(project string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Contains(g.projects, project)
}

func writeAPIError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"status": status, "error": code, "message": msg})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (g *fakeGateway) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testAccessToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"authentication required"}`))
			return
		}
		next(w, r)
	}
}

func (g *fakeGateway) handleDeviceCode(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	_ = json.NewDecoder(r.Body).Decode(&g.deviceCodeReq)
	g.mu.Unlock()
	writeJSON(w, cliapi.DeviceCodeResponse{
		DeviceCode:      testDeviceCode,
		UserCode:        "WDJB-MJHT",
		VerificationURI: g.srv.URL + "/device",
		ExpiresIn:       600,
		Interval:        5,
	})
}

// writeDeviceError uses the device API's RFC 8628 error body.
func writeDeviceError(w http.ResponseWriter, status int, code, desc string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": desc})
}

func (g *fakeGateway) handleToken(w http.ResponseWriter, r *http.Request) {
	var req cliapi.DeviceTokenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.DeviceCode != testDeviceCode {
		writeDeviceError(w, http.StatusBadRequest, "invalid_grant", "unknown code")
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.polls < len(g.pollScript) {
		code := g.pollScript[g.polls]
		g.polls++
		writeDeviceError(w, http.StatusBadRequest, code, code)
		return
	}
	writeJSON(w, cliapi.DeviceTokenResponse{
		DeviceToken: testDeviceToken,
		DeviceID:    "d-1",
		DeviceName:  "matts-mbp",
		ExpiresAt:   time.Now().Add(30 * 24 * time.Hour),
		User:        cliapi.User{Username: "matt", GitHubLogin: "mattox"},
	})
}

func (g *fakeGateway) handleRefresh(w http.ResponseWriter, r *http.Request) {
	var req cliapi.RefreshRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	g.mu.Lock()
	revoked := g.revoked
	g.mu.Unlock()
	if req.DeviceToken != testDeviceToken || revoked {
		writeDeviceError(w, http.StatusUnauthorized, "invalid_grant", "device revoked")
		return
	}
	writeJSON(w, cliapi.RefreshResponse{
		AccessToken:     testAccessToken,
		AccessExpiresAt: time.Now().Add(15 * time.Minute),
		DeviceID:        "d-1",
		DeviceName:      "matts-mbp",
		ExpiresAt:       time.Now().Add(30 * 24 * time.Hour),
	})
}

func (g *fakeGateway) handleCert(w http.ResponseWriter, r *http.Request) {
	var req cliapi.CertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_request", "bad json")
		return
	}
	g.mu.Lock()
	g.certReqs = append(g.certReqs, req)
	signOther := g.signOtherKey
	g.mu.Unlock()
	if !g.allowed(req.Project) {
		writeAPIError(w, http.StatusNotFound, "not_found", "project not found")
		return
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(req.PublicKey))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_request", "bad public key")
		return
	}
	if signOther {
		pub = newSigner(g.t).PublicKey()
	}
	now := time.Now()
	cert := &ssh.Certificate{
		Key:             pub,
		CertType:        ssh.UserCert,
		KeyId:           "matt",
		ValidPrincipals: []string{"kubetty-project:" + req.Project},
		ValidAfter:      uint64(now.Add(-time.Minute).Unix()),
		ValidBefore:     uint64(now.Add(10 * time.Minute).Unix()),
	}
	if err := cert.SignCert(rand.Reader, g.ca); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, cliapi.CertResponse{Certificate: string(ssh.MarshalAuthorizedKey(cert))})
}

func (g *fakeGateway) handleCA(w http.ResponseWriter, r *http.Request) {
	project := r.URL.Query().Get("project")
	if !g.allowed(project) {
		writeAPIError(w, http.StatusNotFound, "not_found", "project not found")
		return
	}
	g.mu.Lock()
	resp := cliapi.HostKeysResponse{Project: project, UserCAKeys: []string{string(ssh.MarshalAuthorizedKey(g.ca.PublicKey()))}}
	for _, k := range g.servedHostKeys[project] {
		resp.HostKeys = append(resp.HostKeys, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))))
	}
	g.mu.Unlock()
	writeJSON(w, resp)
}

func (g *fakeGateway) handleProjects(w http.ResponseWriter, _ *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var resp cliapi.ProjectsResponse
	for _, p := range g.projects {
		resp.Projects = append(resp.Projects, cliapi.Project{ID: p, DisplayName: p, LifecycleStatus: "running"})
	}
	writeJSON(w, resp)
}

var testUpgrader = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

func (g *fakeGateway) handleSSH(w http.ResponseWriter, r *http.Request) {
	project := r.URL.Query().Get("project")
	g.mu.Lock()
	draining := g.drainingLeft > 0
	if draining {
		g.drainingLeft--
	}
	refusal, mode, closeText := g.sshRefusal, g.sshMode, g.closeText
	g.mu.Unlock()
	switch {
	case draining:
		writeAPIError(w, http.StatusServiceUnavailable, cliapi.CodeDraining, "gateway draining")
		return
	case refusal != nil:
		writeAPIError(w, refusal.Status, refusal.Code, refusal.Message)
		return
	case !g.allowed(project):
		writeAPIError(w, http.StatusNotFound, "not_found", "project not found")
		return
	case r.URL.Query().Get("client") != cliapi.ClientSSH:
		writeAPIError(w, http.StatusBadRequest, "bad_request", "client must be ssh")
		return
	}
	ws, err := testUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = ws.Close() }()
	switch mode {
	case "close":
		msg := websocket.FormatCloseMessage(websocket.CloseNormalClosure, closeText)
		_ = ws.WriteControl(websocket.CloseMessage, msg, time.Now().Add(time.Second))
		_, _, _ = ws.ReadMessage()
	case "sshd":
		g.bridgeToSSHD(ws, project)
	default:
		g.echo(ws)
	}
}

func (g *fakeGateway) echo(ws *websocket.Conn) {
	if err := ws.WriteMessage(websocket.BinaryMessage, []byte("SSH-2.0-fake\r\n")); err != nil {
		return
	}
	_ = ws.WriteMessage(websocket.TextMessage, []byte("not for stdout"))
	for {
		kind, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		g.mu.Lock()
		g.received.Write(data)
		g.mu.Unlock()
		if err := ws.WriteMessage(kind, data); err != nil {
			return
		}
	}
}

// bridgeToSSHD runs an in-process sshd that, like the pod's, accepts only CA certs for kubetty-project:<project>.
func (g *fakeGateway) bridgeToSSHD(ws *websocket.Conn, project string) {
	g.mu.Lock()
	hostKey := g.sshdHostKey[project]
	g.mu.Unlock()
	caKey := g.ca.PublicKey().Marshal()
	checker := &ssh.CertChecker{IsUserAuthority: func(k ssh.PublicKey) bool { return bytes.Equal(k.Marshal(), caKey) }}
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			cert, ok := key.(*ssh.Certificate)
			if !ok || !checker.IsUserAuthority(cert.SignatureKey) || meta.User() != sshUser {
				return nil, errors.New("certificates from the KubeTTY CA only")
			}
			return &ssh.Permissions{}, checker.CheckCert("kubetty-project:"+project, cert)
		},
	}
	cfg.AddHostKey(hostKey)

	server, client := net.Pipe()
	go serveSSH(server, cfg)
	go func() {
		for {
			_, r, err := ws.NextReader()
			if err != nil {
				_ = client.Close()
				return
			}
			if _, err := io.Copy(client, r); err != nil {
				return
			}
		}
	}()
	buf := make([]byte, 32<<10)
	for {
		n, err := client.Read(buf)
		if n > 0 {
			if werr := ws.WriteMessage(websocket.BinaryMessage, buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// serveSSH answers exec requests with "ran: <command>" and exit status 0.
func serveSSH(conn net.Conn, cfg *ssh.ServerConfig) {
	defer func() { _ = conn.Close() }()
	sconn, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	defer func() { _ = sconn.Close() }()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "session only")
			continue
		}
		ch, chReqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer func() { _ = ch.Close() }()
			for req := range chReqs {
				if req.Type != "exec" || len(req.Payload) < 4 {
					_ = req.Reply(false, nil)
					continue
				}
				_ = req.Reply(true, nil)
				cmd := string(req.Payload[4 : 4+binary.BigEndian.Uint32(req.Payload)])
				_, _ = io.WriteString(ch, "ran: "+cmd+"\n")
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
				return
			}
		}()
	}
}

type fakeKeyring struct {
	mu      sync.Mutex
	secrets map[string]string
	setErr  error
	getErr  error
}

func newFakeKeyring() *fakeKeyring {
	return &fakeKeyring{secrets: map[string]string{}}
}

func (k *fakeKeyring) Get(service, account string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.getErr != nil {
		return "", k.getErr
	}
	s, ok := k.secrets[service+"/"+account]
	if !ok {
		return "", keyringNotFound
	}
	return s, nil
}

func (k *fakeKeyring) Set(service, account, secret string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.setErr != nil {
		return k.setErr
	}
	k.secrets[service+"/"+account] = secret
	return nil
}

type testApp struct {
	*app
	out     *syncBuffer
	errOut  *syncBuffer
	keyring *fakeKeyring
	sleeps  []time.Duration
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newTestApp(t *testing.T, g *fakeGateway) *testApp {
	t.Helper()
	dir := t.TempDir()
	ta := &testApp{out: &syncBuffer{}, errOut: &syncBuffer{}, keyring: newFakeKeyring()}
	exe, err := os.Executable()
	require.NoError(t, err)
	ta.app = &app{
		stdin:      strings.NewReader(""),
		stdout:     ta.out,
		stderr:     ta.errOut,
		dir:        dir,
		home:       t.TempDir(),
		executable: exe,
		tokens:     &tokenStore{keyring: ta.keyring, file: dir + "/token", warn: ta.errOut},
		newClient: func(server *url.URL) *cliapi.Client {
			return cliapi.New(server, "kubetty/test (test/test)")
		},
		sshVersion: func(context.Context) (string, error) { return "OpenSSH_9.6p1, LibreSSL 3.3.6", nil },
		hostname:   func() (string, error) { return "matts-mbp.local", nil },
		now:        time.Now,
		sleep: func(ctx context.Context, d time.Duration) error {
			ta.sleeps = append(ta.sleeps, d)
			return ctx.Err()
		},
	}
	return ta
}

// loggedIn stores a device token and key as kubetty login would.
func (ta *testApp) loggedIn(t *testing.T, g *fakeGateway) {
	t.Helper()
	require.NoError(t, ta.saveConfig(config{Server: g.url().String()}))
	require.NoError(t, ta.tokens.Save(g.url().String(), testDeviceToken))
	require.NoError(t, ta.ensureKey())
}

func (ta *testApp) run(args ...string) int {
	return run(context.Background(), ta.app, args)
}
