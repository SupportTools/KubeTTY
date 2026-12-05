package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

const hostKeyCacheTTL = 10 * time.Minute

// cmdKnownHosts is ssh's KnownHostsCommand: it prints the project's host keys under the alias ssh looks up (%k).
func cmdKnownHosts(ctx context.Context, a *app, args []string) error {
	rest, err := parseArgs(newFlags(a, "known-hosts", "<host>"), args, 1)
	if err != nil {
		return err
	}
	project, err := parseProject(rest[0])
	if err != nil {
		return err
	}
	keys, err := a.cachedHostKeys(ctx, project)
	if err != nil {
		return err
	}
	for _, k := range keys {
		fmt.Fprintln(a.stdout, knownhosts.Line([]string{rest[0]}, k))
	}
	return nil
}

func (a *app) cachedHostKeys(ctx context.Context, project string) ([]ssh.PublicKey, error) {
	path := filepath.Join(a.dir, "known_hosts", project)
	if fi, err := os.Stat(path); err == nil && a.now().Sub(fi.ModTime()) < hostKeyCacheTTL {
		if b, err := os.ReadFile(path); err == nil {
			if keys, err := parseKeys(bytes.Split(b, []byte("\n"))); err == nil && len(keys) > 0 {
				return keys, nil
			}
		}
	}
	sess, err := a.session(ctx)
	if err != nil {
		return nil, err
	}
	keys, err := fetchHostKeys(ctx, sess, project)
	if err != nil {
		return nil, err
	}
	var cache bytes.Buffer
	for _, k := range keys {
		cache.Write(ssh.MarshalAuthorizedKey(k))
	}
	if err := writeFileAtomic(path, cache.Bytes(), 0o644); err != nil {
		return nil, err
	}
	return keys, nil
}

func fetchHostKeys(ctx context.Context, sess *session, project string) ([]ssh.PublicKey, error) {
	resp, err := sess.client.HostKeys(ctx, sess.access(), project)
	if err != nil {
		return nil, fmt.Errorf("get the host keys for %s: %w", project, explain(err, project))
	}
	lines := make([][]byte, 0, len(resp.HostKeys))
	for _, k := range resp.HostKeys {
		lines = append(lines, []byte(k))
	}
	keys, err := parseKeys(lines)
	if err != nil {
		return nil, fmt.Errorf("read the host keys for %s: %w", project, err)
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("the gateway has no host key for %s yet", project)
	}
	return keys, nil
}

func parseKeys(lines [][]byte) ([]ssh.PublicKey, error) {
	var keys []ssh.PublicKey
	for _, line := range lines {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		k, _, _, _, err := ssh.ParseAuthorizedKey(line)
		if err != nil {
			return nil, err
		}
		if _, isCert := k.(*ssh.Certificate); isCert {
			return nil, errors.New("got a certificate where a host key was expected")
		}
		keys = append(keys, k)
	}
	return keys, nil
}
