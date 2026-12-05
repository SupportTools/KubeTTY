package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/supporttools/KubeTTY/server/internal/cliapi"
)

// cmdCert runs from ssh's Match exec before every connect; with --quiet, failures stay silent and kubetty doctor explains them.
func cmdCert(ctx context.Context, a *app, args []string) error {
	fs := newFlags(a, "cert", "[--quiet] <project>")
	quiet := fs.Bool("quiet", false, "print nothing on failure (used by the ssh config)")
	rest, err := parseArgs(fs, args, 1)
	if err != nil {
		return err
	}
	err = a.writeCert(ctx, rest[0])
	if err != nil && *quiet {
		return quietError{err}
	}
	return err
}

func (a *app) writeCert(ctx context.Context, arg string) error {
	project, err := parseProject(arg)
	if err != nil {
		return err
	}
	sess, err := a.session(ctx)
	if err != nil {
		return err
	}
	cert, err := a.fetchCert(ctx, sess, project)
	if err != nil {
		return err
	}
	return writeFileAtomic(a.certPath(project), ssh.MarshalAuthorizedKey(cert), 0o644)
}

func (a *app) fetchCert(ctx context.Context, sess *session, project string) (*ssh.Certificate, error) {
	pub, err := a.publicKey()
	if err != nil {
		return nil, err
	}
	resp, err := sess.client.IssueCert(ctx, sess.access(), cliapi.CertRequest{
		Project:   project,
		PublicKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))),
		Client:    cliapi.ClientSSH,
	})
	if err != nil {
		return nil, fmt.Errorf("get a certificate for %s: %w", project, explain(err, project))
	}
	parsed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(resp.Certificate))
	if err != nil {
		return nil, fmt.Errorf("read the certificate for %s: %w", project, err)
	}
	cert, ok := parsed.(*ssh.Certificate)
	if !ok || cert.CertType != ssh.UserCert {
		return nil, fmt.Errorf("the gateway sent no user certificate for %s", project)
	}
	if !bytes.Equal(cert.Key.Marshal(), pub.Marshal()) {
		return nil, errors.New("the gateway signed a different key than this device's")
	}
	return cert, nil
}
