package main

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// doctorLines maps each check to its status word, from lines like "ok    login         ...".
func doctorLines(out string) map[string]string {
	re := regexp.MustCompile(`^(ok|FAIL|skip)\s+(OpenSSH|login|device token|ssh key|project|host keys|cert)\b`)
	got := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if m := re.FindStringSubmatch(line); m != nil {
			got[m[2]] = m[1]
		}
	}
	return got
}

func TestDoctorAllChecksPass(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)

	require.Equal(t, 0, ta.run("doctor", "alpha.kubetty"))

	require.Equal(t, map[string]string{
		"OpenSSH": "ok", "login": "ok", "device token": "ok", "ssh key": "ok",
		"project": "ok", "host keys": "ok", "cert": "ok",
	}, doctorLines(ta.out.String()))
	require.Contains(t, ta.out.String(), "valid for matts-mbp, expires")
	require.Contains(t, ta.out.String(), "principals kubetty-project:alpha")
	require.NoFileExists(t, ta.certPath("alpha"), "doctor only checks, it writes no cert")
}

func TestDoctorWithoutProject(t *testing.T) {
	g := newFakeGateway(t, "alpha")
	ta := newTestApp(t, g)
	ta.loggedIn(t, g)

	require.Equal(t, 0, ta.run("doctor"))

	require.Equal(t, map[string]string{"OpenSSH": "ok", "login": "ok", "device token": "ok", "ssh key": "ok"}, doctorLines(ta.out.String()))
	require.Contains(t, ta.out.String(), "Run kubetty doctor <project>")
}

func TestDoctorFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setup   func(g *fakeGateway, ta *testApp)
		project string
		want    map[string]string
		reason  string
	}{
		{
			name: "old OpenSSH",
			setup: func(g *fakeGateway, ta *testApp) {
				ta.loggedIn(t, g)
				ta.sshVersion = sshVersionOut("OpenSSH_8.0p1, OpenSSL 1.1.1k  FIPS 25 Mar 2021")
			},
			project: "alpha",
			want:    map[string]string{"OpenSSH": "FAIL", "login": "ok", "device token": "ok", "ssh key": "ok", "project": "ok", "host keys": "ok", "cert": "ok"},
			reason:  "OpenSSH 8.0p1 is too old",
		},
		{
			name: "no ssh",
			setup: func(g *fakeGateway, ta *testApp) {
				ta.loggedIn(t, g)
				ta.sshVersion = failing("exec: \"ssh\": executable file not found in $PATH")
			},
			project: "alpha",
			want:    map[string]string{"OpenSSH": "FAIL", "login": "ok", "device token": "ok", "ssh key": "ok", "project": "ok", "host keys": "ok", "cert": "ok"},
			reason:  "run ssh -V",
		},
		{
			name:    "not logged in",
			setup:   func(*fakeGateway, *testApp) {},
			project: "alpha",
			want:    map[string]string{"OpenSSH": "ok", "login": "FAIL", "device token": "skip", "ssh key": "skip", "project": "skip", "host keys": "skip", "cert": "skip"},
			reason:  "not logged in, run kubetty login",
		},
		{
			name:    "revoked device",
			setup:   func(g *fakeGateway, ta *testApp) { ta.loggedIn(t, g); g.revoked = true },
			project: "alpha",
			want:    map[string]string{"OpenSSH": "ok", "login": "ok", "device token": "FAIL", "ssh key": "ok", "project": "skip", "host keys": "skip", "cert": "skip"},
			reason:  "device token refused: device revoked (HTTP 401); run kubetty login",
		},
		{
			name:    "missing key",
			setup:   func(g *fakeGateway, ta *testApp) { ta.loggedIn(t, g); require.NoError(t, os.Remove(ta.keyPath())) },
			project: "alpha",
			want:    map[string]string{"OpenSSH": "ok", "login": "ok", "device token": "ok", "ssh key": "FAIL", "project": "ok", "host keys": "ok", "cert": "skip"},
			reason:  "no SSH key for this device",
		},
		{
			name:    "no project access",
			setup:   func(g *fakeGateway, ta *testApp) { ta.loggedIn(t, g) },
			project: "beta",
			want:    map[string]string{"OpenSSH": "ok", "login": "ok", "device token": "ok", "ssh key": "ok", "project": "FAIL", "host keys": "skip", "cert": "skip"},
			reason:  "no access to beta, or it doesn't exist",
		},
		{
			name:    "no host key",
			setup:   func(g *fakeGateway, ta *testApp) { ta.loggedIn(t, g); g.servedHostKeys["alpha"] = nil },
			project: "alpha",
			want:    map[string]string{"OpenSSH": "ok", "login": "ok", "device token": "ok", "ssh key": "ok", "project": "ok", "host keys": "FAIL", "cert": "ok"},
			reason:  "the gateway has no host key for alpha yet",
		},
		{
			name:    "cert refused",
			setup:   func(g *fakeGateway, ta *testApp) { ta.loggedIn(t, g); g.signOtherKey = true },
			project: "alpha",
			want:    map[string]string{"OpenSSH": "ok", "login": "ok", "device token": "ok", "ssh key": "ok", "project": "ok", "host keys": "ok", "cert": "FAIL"},
			reason:  "signed a different key",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newFakeGateway(t, "alpha")
			ta := newTestApp(t, g)
			tc.setup(g, ta)

			require.Equal(t, 1, ta.run("doctor", tc.project))

			require.Equal(t, tc.want, doctorLines(ta.out.String()))
			require.Contains(t, ta.out.String(), tc.reason)
			require.Empty(t, ta.errOut.String())
		})
	}
}

func TestCheckOpenSSHVersions(t *testing.T) {
	for out, ok := range map[string]bool{
		"OpenSSH_10.5p1, LibreSSL 3.3.6":                   true,
		"OpenSSH_9.6p1 Ubuntu-3ubuntu13.5, OpenSSL 3.0.13": true,
		"OpenSSH_8.5p1, OpenSSL 1.1.1k":                    true,
		"OpenSSH_for_Windows_9.5p1, LibreSSL 3.8.2":        true,
		"OpenSSH_8.4p1 Debian-5+deb11u3, OpenSSL 1.1.1w":   false,
		"OpenSSH_7.4p1, OpenSSL 1.0.2k-fips":               false,
		"Sun_SSH_1.1":                                      false,
	} {
		ta := newTestApp(t, newFakeGateway(t))
		ta.sshVersion = sshVersionOut(out)
		_, err := ta.checkOpenSSH(context.Background())
		require.Equal(t, ok, err == nil, out)
	}
}

func sshVersionOut(out string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return out, nil }
}

func failing(msg string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return "", errors.New(msg) }
}
