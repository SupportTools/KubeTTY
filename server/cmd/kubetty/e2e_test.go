package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// sshClient runs the real OpenSSH client against a config written by config-ssh, with this test binary as kubetty.
type sshClient struct {
	t      *testing.T
	config string
	env    []string
}

func newSSHClient(t *testing.T, g *fakeGateway) (*sshClient, *testApp) {
	t.Helper()
	if testing.Short() || runtime.GOOS == "windows" {
		t.Skip("needs the OpenSSH client")
	}
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh not installed")
	}
	ta := newTestApp(t, g)
	ta.sshVersion = realSSHVersion
	if _, err := ta.checkOpenSSH(context.Background()); err != nil {
		t.Skipf("local ssh can't run this test: %v", err)
	}
	ta.tokens = &tokenStore{file: filepath.Join(ta.dir, "token"), warn: ta.errOut}
	ta.loggedIn(t, g)
	c := &sshClient{
		t:      t,
		config: filepath.Join(ta.home, "ssh_config"),
		env: append(os.Environ(),
			"KUBETTY_TEST_RUN_MAIN=1",
			"KUBETTY_CONFIG_DIR="+ta.dir,
			"KUBETTY_TOKEN_STORE=file",
			"GORACE=atexit_sleep_ms=0",
		),
	}
	c.configure(ta)
	return c, ta
}

func realSSHVersion(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "ssh", "-V").CombinedOutput()
	return string(bytes.TrimSpace(out)), err
}

func (c *sshClient) configure(ta *testApp) {
	c.t.Helper()
	require.Equal(c.t, 0, ta.run("config-ssh", "--ssh-config", c.config), ta.errOut.String())
}

func (c *sshClient) run(host string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", "-F", c.config, "-o", "BatchMode=yes", "-o", "ConnectTimeout=20", host, "echo", "hi")
	cmd.Env = c.env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		return stdout.String() + stderr.String(), err
	}
	return stdout.String(), nil
}

func (c *sshClient) mustConnect(host string) {
	c.t.Helper()
	out, err := c.run(host)
	require.NoError(c.t, err, out)
	require.Equal(c.t, "ran: echo hi\n", out)
}

func expireHostKeyCache(t *testing.T, ta *testApp, project string) {
	t.Helper()
	old := time.Now().Add(-hostKeyCacheTTL - time.Minute)
	require.NoError(t, os.Chtimes(filepath.Join(ta.dir, "known_hosts", project), old, old))
}

func TestOpenSSHConnectsThroughKubetty(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	g.sshMode = "sshd"
	c, ta := newSSHClient(t, g)

	c.mustConnect("alpha.kubetty")

	cert := readCert(t, ta.certPath("alpha"))
	require.Equal(t, []string{"kubetty-project:alpha"}, cert.ValidPrincipals)
}

func TestOpenSSHEightParallelConnects(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	g.sshMode = "sshd"
	c, _ := newSSHClient(t, g)

	var wg sync.WaitGroup
	errs := make([]error, 8)
	outs := make([]string, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			outs[i], errs[i] = c.run("alpha.kubetty")
		}()
	}
	wg.Wait()
	for i := range 8 {
		require.NoError(t, errs[i], outs[i])
		require.Equal(t, "ran: echo hi\n", outs[i])
	}
}

func TestOpenSSHNewProjectConnectsOnFirstTry(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	g.sshMode = "sshd"
	c, ta := newSSHClient(t, g)
	g.addProject("beta")

	c.configure(ta)

	c.mustConnect("beta.kubetty")
}

func TestOpenSSHPicksUpChangedHostKeyAfterCache(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	g.sshMode = "sshd"
	c, ta := newSSHClient(t, g)
	c.mustConnect("alpha.kubetty")

	g.setHostKey("alpha", newSigner(t))
	out, err := c.run("alpha.kubetty")
	require.Error(t, err, "the cached old key must not match the new host key")
	require.Contains(t, out, "Host key verification failed")

	expireHostKeyCache(t, ta, "alpha")
	c.mustConnect("alpha.kubetty")
}

func TestOpenSSHRejectsWrongHostKey(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	g.sshMode = "sshd"
	c, _ := newSSHClient(t, g)
	g.mu.Lock()
	g.sshdHostKey["alpha"] = newSigner(t)
	g.mu.Unlock()

	out, err := c.run("alpha.kubetty")

	require.Error(t, err)
	require.Contains(t, out, "Host key verification failed")
}

func TestOpenSSHFailsWithoutCertWhenLoggedOut(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	g.sshMode = "sshd"
	c, ta := newSSHClient(t, g)
	require.NoError(t, os.Remove(filepath.Join(ta.dir, "token")))

	out, err := c.run("alpha.kubetty")

	require.Error(t, err)
	require.Contains(t, out, "not logged in, run kubetty login")
	require.NoFileExists(t, ta.certPath("alpha"))
}
