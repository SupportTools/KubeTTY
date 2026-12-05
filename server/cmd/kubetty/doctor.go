package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

var openSSHVersionPattern = regexp.MustCompile(`OpenSSH_(?:for_Windows_)?((\d+)\.(\d+)(?:p\d+)?)`)

const timeLayout = "2006-01-02 15:04 MST"

func cmdDoctor(ctx context.Context, a *app, args []string) error {
	fs := newFlags(a, "doctor", "[project]")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		fs.Usage()
		return usageError{"doctor takes at most one project"}
	}
	var project string
	if fs.NArg() == 1 {
		var err error
		if project, err = parseProject(fs.Arg(0)); err != nil {
			return err
		}
	}

	failed := false
	report := func(name, detail string, err error) bool {
		if err != nil {
			failed = true
			fmt.Fprintf(a.stdout, "FAIL  %-13s %v\n", name, err)
			return false
		}
		fmt.Fprintf(a.stdout, "ok    %-13s %s\n", name, detail)
		return true
	}
	skip := func(names ...string) {
		for _, n := range names {
			fmt.Fprintf(a.stdout, "skip  %s\n", n)
		}
	}
	projectChecks := []string{"project", "host keys", "cert"}
	result := func() error {
		if project == "" && !failed {
			fmt.Fprintln(a.stdout, "Run kubetty doctor <project> to also check a project.")
		}
		if failed {
			return quietError{errors.New("doctor found problems")}
		}
		return nil
	}

	ver, err := a.checkOpenSSH(ctx)
	report("OpenSSH", ver, err)

	l, err := a.loadLogin()
	if !report("login", loginDetail(l), err) {
		skip("device token", "ssh key")
		if project != "" {
			skip(projectChecks...)
		}
		return result()
	}
	sess, err := a.refresh(ctx, l)
	tokenOK := report("device token", tokenDetail(sess), err)
	_, err = a.publicKey()
	keyOK := report("ssh key", a.keyPath(), err)
	if project == "" {
		return result()
	}
	if !tokenOK {
		skip(projectChecks...)
		return result()
	}

	if !report("project", project, a.checkProjectAccess(ctx, sess, project)) {
		skip("host keys", "cert")
		return result()
	}
	keys, err := fetchHostKeys(ctx, sess, project)
	report("host keys", fmt.Sprintf("%d key(s) for %s%s", len(keys), project, hostSuffix), err)
	if !keyOK {
		skip("cert")
		return result()
	}
	cert, err := a.fetchCert(ctx, sess, project)
	report("cert", certDetail(cert), err)
	return result()
}

func (a *app) checkProjectAccess(ctx context.Context, sess *session, project string) error {
	projects, err := sess.client.Projects(ctx, sess.access())
	if err != nil {
		return fmt.Errorf("list projects: %w", err)
	}
	for _, p := range projects {
		if p.ID == project {
			return nil
		}
	}
	return fmt.Errorf("no access to %s, or it doesn't exist", project)
}

// checkOpenSSH needs 8.5+, the first release with KnownHostsCommand.
func (a *app) checkOpenSSH(ctx context.Context) (string, error) {
	out, runErr := a.sshVersion(ctx)
	m := openSSHVersionPattern.FindStringSubmatch(out)
	if m == nil {
		if runErr != nil {
			return "", fmt.Errorf("run ssh -V: %v", runErr)
		}
		return "", fmt.Errorf("can't read the OpenSSH version from %q", out)
	}
	major, _ := strconv.Atoi(m[2])
	minor, _ := strconv.Atoi(m[3])
	if major < 8 || (major == 8 && minor < 5) {
		return m[1], fmt.Errorf("OpenSSH %s is too old; kubetty needs OpenSSH 8.5 or newer for KnownHostsCommand", m[1])
	}
	return m[1], nil
}

func loginDetail(l *login) string {
	if l == nil {
		return ""
	}
	return fmt.Sprintf("%s, token in %s", l.server, l.tokenSource)
}

func tokenDetail(s *session) string {
	if s == nil {
		return ""
	}
	detail := "valid"
	if who := displayUser(s.token.User); who != "" {
		detail = "@" + who
		if s.token.Device.Name != "" {
			detail += " on " + s.token.Device.Name
		}
	}
	if !s.token.DeviceExpiresAt.IsZero() {
		detail += ", expires " + s.token.DeviceExpiresAt.Local().Format(timeLayout)
	}
	return detail
}

func certDetail(c *ssh.Certificate) string {
	if c == nil {
		return ""
	}
	until := "never"
	if c.ValidBefore != ssh.CertTimeInfinity {
		until = time.Unix(int64(c.ValidBefore), 0).Local().Format(timeLayout)
	}
	return fmt.Sprintf("valid until %s, principals %s", until, strings.Join(c.ValidPrincipals, ","))
}
