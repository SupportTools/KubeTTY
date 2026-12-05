package main

import (
	"context"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/supporttools/KubeTTY/server/internal/cliapi"
)

func TestLoginStoresDeviceTokenAndKey(t *testing.T) {
	g := newFakeGateway(t)
	g.pollScript = []string{cliapi.CodeAuthorizationPending, cliapi.CodeSlowDown, cliapi.CodeAuthorizationPending}
	ta := newTestApp(t, g)

	require.Equal(t, 0, ta.run("login", "--server", g.srv.URL))

	out := ta.out.String()
	require.Contains(t, out, "Open "+g.srv.URL+"/device and enter this code:")
	require.Contains(t, out, "    WDJB-MJHT\n")
	require.Contains(t, out, "Logged in as @mattox on matts-mbp.\n")
	require.Equal(t, []time.Duration{5 * time.Second, 5 * time.Second, 10 * time.Second, 10 * time.Second}, ta.sleeps)
	require.Equal(t, "matts-mbp", g.deviceCodeReq.ClientName)
	require.Equal(t, version, g.deviceCodeReq.ClientVersion)
	require.Contains(t, g.deviceCodeReq.ClientOS, "/")
	require.Equal(t, testDeviceToken, ta.keyring.secrets[keyringService+"/"+g.srv.URL])
	cfg, err := ta.loadConfig()
	require.NoError(t, err)
	require.Equal(t, g.srv.URL, cfg.Server)
	fi, err := os.Stat(ta.keyPath())
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	require.Contains(t, g.userAgents, "kubetty/test (test/test)")
}

func TestLoginReusesServerAndKey(t *testing.T) {
	g := newFakeGateway(t)
	ta := newTestApp(t, g)
	require.Equal(t, 0, ta.run("login", "--server", g.srv.URL))
	key, err := os.ReadFile(ta.keyPath())
	require.NoError(t, err)

	require.Equal(t, 0, ta.run("login"))

	again, err := os.ReadFile(ta.keyPath())
	require.NoError(t, err)
	require.Equal(t, key, again)
}

func TestLoginKeychainFallbackWarns(t *testing.T) {
	g := newFakeGateway(t)
	ta := newTestApp(t, g)
	ta.keyring.setErr = errors.New("no secret service")

	require.Equal(t, 0, ta.run("login", "--server", g.srv.URL))

	require.Contains(t, ta.errOut.String(), "warning: system keychain unavailable (no secret service)")
	l, err := ta.loadLogin()
	require.NoError(t, err)
	require.Equal(t, testDeviceToken, l.deviceToken)
	require.Equal(t, ta.tokens.file, l.tokenSource)
}

func TestLoginFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script []string
		want   string
	}{
		{"expired", []string{cliapi.CodeExpiredToken}, "kubetty: the code expired, run kubetty login again\n"},
		{"denied", []string{cliapi.CodeAccessDenied}, "kubetty: the login was denied in the browser\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newFakeGateway(t)
			g.pollScript = tc.script
			ta := newTestApp(t, g)

			require.Equal(t, 1, ta.run("login", "--server", g.srv.URL))

			require.Equal(t, tc.want, ta.errOut.String())
			_, err := ta.loadLogin()
			require.ErrorIs(t, err, errNotLoggedIn)
		})
	}
}

func TestLoginStopsWhenCodeLifetimeEnds(t *testing.T) {
	g := newFakeGateway(t)
	g.pollScript = make([]string, 1000)
	for i := range g.pollScript {
		g.pollScript[i] = cliapi.CodeAuthorizationPending
	}
	ta := newTestApp(t, g)
	clock := time.Unix(1_800_000_000, 0)
	ta.now = func() time.Time { return clock }
	ta.sleep = func(_ context.Context, d time.Duration) error {
		clock = clock.Add(d)
		return nil
	}

	require.Equal(t, 1, ta.run("login", "--server", g.srv.URL))

	require.Contains(t, ta.errOut.String(), "the code expired")
	require.Equal(t, 120, g.polls)
}

func TestLoginNeedsServer(t *testing.T) {
	ta := newTestApp(t, newFakeGateway(t))

	require.Equal(t, 2, ta.run("login"))
	require.Contains(t, ta.errOut.String(), "run kubetty login --server")

	require.Equal(t, 2, ta.run("login", "--server", "http://kubetty.example.com"))
	require.Contains(t, ta.errOut.String(), "must use https")
}

func TestDeviceURLIgnoresOtherHosts(t *testing.T) {
	server, _ := url.Parse("https://kubetty.example.com")
	require.Equal(t, "https://kubetty.example.com/device", deviceURL(server, "https://kubetty.example.com/device"))
	require.Equal(t, "https://kubetty.example.com/device", deviceURL(server, "https://evil.example.net/device"))
	require.Equal(t, "https://kubetty.example.com/device", deviceURL(server, ""))
}
