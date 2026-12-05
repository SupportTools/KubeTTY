package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/supporttools/KubeTTY/server/internal/cliapi"
)

func TestSSHProxyCarriesOnlySSHBytes(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)
	ta.stdin = strings.NewReader("SSH-2.0-OpenSSH_9.6\r\nclient bytes")

	require.Equal(t, 0, ta.run("ssh-proxy", "alpha.kubetty"))

	require.Equal(t, "SSH-2.0-fake\r\nSSH-2.0-OpenSSH_9.6\r\nclient bytes", ta.out.String())
	require.Empty(t, ta.errOut.String())
	g.mu.Lock()
	defer g.mu.Unlock()
	require.Equal(t, "SSH-2.0-OpenSSH_9.6\r\nclient bytes", g.received.String())
}

func TestSSHProxyRetriesDrainingReplica(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	g.drainingLeft = 2
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)

	require.Equal(t, 0, ta.run("ssh-proxy", "alpha"))

	require.Equal(t, []time.Duration{time.Second, 2 * time.Second}, ta.sleeps)
	require.Equal(t, 3, g.hitCount(cliapi.PathSSH))
}

func TestSSHProxyGivesUpAfterThreeDrainRetries(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	g.drainingLeft = 10
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)

	require.Equal(t, 1, ta.run("ssh-proxy", "alpha"))

	require.Equal(t, 4, g.hitCount(cliapi.PathSSH))
	require.Contains(t, ta.errOut.String(), "gateway draining (HTTP 503)")
	require.Empty(t, ta.out.String())
}

func TestSSHProxyRefusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refusal *cliapi.Error
		project string
		want    string
	}{
		{"cap", &cliapi.Error{Status: http.StatusServiceUnavailable, Code: "busy", Message: "16 connections per user"}, "alpha", "kubetty: connect to alpha: 16 connections per user (HTTP 503)\n"},
		{"no access", nil, "beta", "kubetty: connect to beta: no access to project beta, or it doesn't exist: project not found (HTTP 404)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newFakeGateway(t, "alpha")
			g.sshRefusal = tc.refusal
			ta := newTestApp(t, g)
			ta.loggedIn(t, g)

			require.Equal(t, 1, ta.run("ssh-proxy", tc.project))

			require.Equal(t, tc.want, ta.errOut.String())
			require.Empty(t, ta.out.String())
			require.Empty(t, ta.sleeps)
		})
	}
}

func TestSSHProxyShowsRelayCloseReason(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	g.sshMode = "close"
	g.closeText = "lost contact with the database, reconnect"
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)
	stdin, keepOpen := io.Pipe()
	t.Cleanup(func() { _ = keepOpen.Close() })
	ta.stdin = stdin

	require.Equal(t, 1, ta.run("ssh-proxy", "alpha"))

	require.Equal(t, "kubetty: connection closed: lost contact with the database, reconnect\n", ta.errOut.String())
	require.Empty(t, ta.out.String())
}

func TestSSHProxyNeedsLogin(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	ta := newTestApp(t, g)

	require.Equal(t, 1, ta.run("ssh-proxy", "alpha"))

	require.Equal(t, "kubetty: not logged in, run kubetty login\n", ta.errOut.String())
	require.Zero(t, g.hitCount(cliapi.PathSSH))
}
