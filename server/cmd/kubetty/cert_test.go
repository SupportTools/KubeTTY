package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/supporttools/KubeTTY/server/internal/cliapi"
)

func readCert(t *testing.T, path string) *ssh.Certificate {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	k, _, _, _, err := ssh.ParseAuthorizedKey(b)
	require.NoError(t, err)
	cert, ok := k.(*ssh.Certificate)
	require.True(t, ok)
	return cert
}

func TestCertWritesProjectCert(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)

	require.Equal(t, 0, ta.run("cert", "alpha.kubetty"))

	cert := readCert(t, ta.certPath("alpha"))
	pub, err := ta.publicKey()
	require.NoError(t, err)
	require.Equal(t, pub.Marshal(), cert.Key.Marshal())
	require.Equal(t, []string{"kubetty-project:alpha"}, cert.ValidPrincipals)
	require.Equal(t, cliapi.ClientSSH, g.certReqs[0].Client)
	require.Empty(t, ta.out.String())
}

func TestCertFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setup   func(g *fakeGateway, ta *testApp)
		project string
		want    string
	}{
		{"not logged in", func(*fakeGateway, *testApp) {}, "alpha", "not logged in, run kubetty login"},
		{"revoked device", func(g *fakeGateway, ta *testApp) { ta.loggedIn(t, g); g.revoked = true }, "alpha", "device token refused: device revoked (HTTP 401); run kubetty login"},
		{"no access", func(g *fakeGateway, ta *testApp) { ta.loggedIn(t, g) }, "beta", "no access to project beta, or it doesn't exist"},
		{"other key signed", func(g *fakeGateway, ta *testApp) { ta.loggedIn(t, g); g.signOtherKey = true }, "alpha", "signed a different key"},
		{"no key", func(g *fakeGateway, ta *testApp) { ta.loggedIn(t, g); require.NoError(t, os.Remove(ta.keyPath())) }, "alpha", "no SSH key for this device, run kubetty login"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newFakeGateway(t, "alpha")
			ta := newTestApp(t, g)
			tc.setup(g, ta)

			require.Equal(t, 1, ta.run("cert", tc.project))

			require.Contains(t, ta.errOut.String(), tc.want)
			require.NoFileExists(t, ta.certPath(tc.project))
		})
	}
}

func TestCertQuietPrintsNothing(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	ta := newTestApp(t, g)

	require.Equal(t, 1, ta.run("cert", "--quiet", "alpha.kubetty"))

	require.Empty(t, ta.errOut.String())
	require.Empty(t, ta.out.String())
}

func TestCertRejectsBadProjectNames(t *testing.T) {
	ta := newTestApp(t, newFakeGateway(t))
	for _, name := range []string{"../etc", "a/b", "x-", "UPPER_case", strings.Repeat("a", 64)} {
		require.Equal(t, 2, ta.run("cert", name), name)
	}
}

// TestCertParallelWritesNeverTear runs 8 cert fetches for one project, as VS Code does, while readers parse the file.
func TestCertParallelWritesNeverTear(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)
	require.NoError(t, ta.writeCert(context.Background(), "alpha"))

	stop := make(chan struct{})
	var readers sync.WaitGroup
	for range 4 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				b, err := os.ReadFile(ta.certPath("alpha"))
				if err != nil {
					t.Error(err)
					return
				}
				if _, _, _, _, err := ssh.ParseAuthorizedKey(b); err != nil {
					t.Errorf("torn cert file: %v", err)
					return
				}
			}
		}()
	}
	var writers sync.WaitGroup
	for range 8 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			require.NoError(t, ta.writeCert(context.Background(), "alpha"))
		}()
	}
	writers.Wait()
	close(stop)
	readers.Wait()

	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(ta.certPath("alpha")), ".*"))
	require.NoError(t, err)
	require.Empty(t, leftovers)
}

func TestKnownHostsPrintsAndCachesHostKey(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)
	first := g.servedHostKeys["alpha"][0]

	require.Equal(t, 0, ta.run("known-hosts", "alpha.kubetty"))
	require.Equal(t, "alpha.kubetty "+string(ssh.MarshalAuthorizedKey(first)), ta.out.String())
	require.Equal(t, 1, g.hitCount(cliapi.PathSSHCA))

	rotated := newSigner(t)
	g.setHostKey("alpha", rotated)
	ta.out = &syncBuffer{}
	ta.stdout = ta.out
	require.Equal(t, 0, ta.run("known-hosts", "alpha.kubetty"))
	require.Equal(t, "alpha.kubetty "+string(ssh.MarshalAuthorizedKey(first)), ta.out.String(), "inside 10 min the cache answers")
	require.Equal(t, 1, g.hitCount(cliapi.PathSSHCA))

	cache := filepath.Join(ta.dir, "known_hosts", "alpha")
	old := time.Now().Add(-hostKeyCacheTTL - time.Second)
	require.NoError(t, os.Chtimes(cache, old, old))
	ta.out = &syncBuffer{}
	ta.stdout = ta.out
	require.Equal(t, 0, ta.run("known-hosts", "alpha.kubetty"))
	require.Equal(t, "alpha.kubetty "+string(ssh.MarshalAuthorizedKey(rotated.PublicKey())), ta.out.String(), "after 10 min the new key is used")
	require.Equal(t, 2, g.hitCount(cliapi.PathSSHCA))
}

func TestKnownHostsPrintsEveryKeyDuringRotation(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)
	second := newSigner(t).PublicKey()
	g.servedHostKeys["alpha"] = append(g.servedHostKeys["alpha"], second)

	require.Equal(t, 0, ta.run("known-hosts", "alpha.kubetty"))

	lines := strings.Split(strings.TrimSpace(ta.out.String()), "\n")
	require.Len(t, lines, 2)
	require.Equal(t, "alpha.kubetty "+strings.TrimSpace(string(ssh.MarshalAuthorizedKey(second))), lines[1])
}

func TestKnownHostsFailures(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)
	g.servedHostKeys["alpha"] = nil

	require.Equal(t, 1, ta.run("known-hosts", "alpha.kubetty"))
	require.Contains(t, ta.errOut.String(), "the gateway has no host key for alpha yet")

	require.Equal(t, 1, ta.run("known-hosts", "beta.kubetty"))
	require.Contains(t, ta.errOut.String(), "no access to project beta")
	require.Empty(t, ta.out.String())
}
