package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConfigSSHWritesBlockFirstAndKeepsTheRest(t *testing.T) {
	g := newFakeGateway(t, "beta", "alpha")
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)
	path := filepath.Join(ta.home, ".ssh", "config")
	userConfig := "ServerAliveInterval 60\n\nHost *\n  ForwardAgent no\n"
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(userConfig), 0o640))

	require.Equal(t, 0, ta.run("config-ssh"))

	b, err := os.ReadFile(path)
	require.NoError(t, err)
	got := string(b)
	require.True(t, strings.HasPrefix(got, blockStart+"\n"))
	require.True(t, strings.HasSuffix(got, "Match all\n"+blockEnd+"\n\n"+userConfig))
	exe := "'" + ta.executable + "'"
	for _, line := range []string{
		"Match host *.kubetty exec \"" + exe + " cert --quiet %n\"",
		"Host alpha.kubetty",
		"  HostKeyAlias alpha.kubetty",
		"  User mmattox",
		"  ProxyCommand " + exe + " ssh-proxy alpha",
		"  KnownHostsCommand " + exe + " known-hosts %k",
		"  UserKnownHostsFile /dev/null",
		"  StrictHostKeyChecking yes",
		"  IdentityFile \"" + ta.keyPath() + "\"",
		"  CertificateFile \"" + ta.certPath("alpha") + "\"",
		"  IdentitiesOnly yes",
		"  ServerAliveInterval 30",
		"  ServerAliveCountMax 4",
		"  ForwardAgent yes",
		"  ForwardX11 no",
		"Host beta.kubetty",
	} {
		require.Contains(t, got, line+"\n")
	}
	require.NotContains(t, got, "@cert-authority")
	require.Less(t, strings.Index(got, "Host alpha.kubetty"), strings.Index(got, "Host beta.kubetty"))
	fi, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o640), fi.Mode().Perm())
	require.Contains(t, ta.out.String(), "with 2 project(s): alpha.kubetty, beta.kubetty")
	require.Contains(t, ta.out.String(), "Connect with: ssh alpha.kubetty")
}

func TestConfigSSHReplacesBlockInPlace(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)
	path := filepath.Join(ta.home, "ssh_config")
	require.NoError(t, os.WriteFile(path, []byte("Host first\n  User a\n\n"+blockStart+"\nHost stale.kubetty\n"+blockEnd+"\nHost last\n  User b\n"), 0o600))

	require.Equal(t, 0, ta.run("config-ssh", "--ssh-config", path))
	once, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, 0, ta.run("config-ssh", "--ssh-config", path))
	twice, err := os.ReadFile(path)
	require.NoError(t, err)

	require.Equal(t, string(once), string(twice))
	require.True(t, strings.HasPrefix(string(once), "Host first\n  User a\n\n"+blockStart))
	require.True(t, strings.HasSuffix(string(once), blockEnd+"\nHost last\n  User b\n"))
	require.NotContains(t, string(once), "stale.kubetty")
	require.Contains(t, string(once), "Host alpha.kubetty\n")
}

func TestConfigSSHFollowsSymlink(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)
	target := filepath.Join(ta.home, "dotfiles", "ssh_config")
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o700))
	require.NoError(t, os.WriteFile(target, []byte("Host x\n"), 0o600))
	link := filepath.Join(ta.home, "config-link")
	require.NoError(t, os.Symlink(target, link))

	require.Equal(t, 0, ta.run("config-ssh", "--ssh-config", link))

	fi, err := os.Lstat(link)
	require.NoError(t, err)
	require.Equal(t, os.ModeSymlink, fi.Mode().Type())
	b, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Contains(t, string(b), "Host alpha.kubetty")
}

func TestConfigSSHDryRunWritesNothing(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)
	path := filepath.Join(ta.home, "ssh_config")

	require.Equal(t, 0, ta.run("config-ssh", "--dry-run", "--ssh-config", path))

	require.NoFileExists(t, path)
	require.True(t, strings.HasPrefix(ta.out.String(), blockStart))
}

func TestConfigSSHRefusesOldOpenSSH(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)
	ta.sshVersion = func(context.Context) (string, error) {
		return "OpenSSH_8.4p1 Debian-5+deb11u3, OpenSSL 1.1.1w  11 Sep 2023", nil
	}
	path := filepath.Join(ta.home, "ssh_config")

	require.Equal(t, 1, ta.run("config-ssh", "--ssh-config", path))

	require.Contains(t, ta.errOut.String(), "OpenSSH 8.4p1 is too old; kubetty needs OpenSSH 8.5 or newer")
	require.NoFileExists(t, path)
}

func TestConfigSSHRefusesBrokenMarkers(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)
	path := filepath.Join(ta.home, "ssh_config")
	broken := "Host a\n" + blockStart + "\nHost b\n"
	require.NoError(t, os.WriteFile(path, []byte(broken), 0o600))

	require.Equal(t, 1, ta.run("config-ssh", "--ssh-config", path))

	require.Contains(t, ta.errOut.String(), "markers are broken")
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, broken, string(b))
}

func TestConfigSSHSkipsUnsafeProjectNames(t *testing.T) {
	g := newFakeGateway(t, "alpha", "Bad Name")
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)

	require.Equal(t, 0, ta.run("config-ssh", "--dry-run"))

	require.Contains(t, ta.errOut.String(), `skipping project "Bad Name"`)
	require.NotContains(t, ta.out.String(), "Bad Name")
}

func TestReplaceBlockOnEmptyFile(t *testing.T) {
	got, err := replaceBlock("", "BLOCK\n")
	require.NoError(t, err)
	require.Equal(t, "BLOCK\n", got)
}
