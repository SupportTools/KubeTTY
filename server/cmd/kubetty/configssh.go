package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/supporttools/KubeTTY/server/internal/cliapi"
)

const (
	blockStart = "# ------------START-KUBETTY------------"
	blockEnd   = "# ------------END-KUBETTY--------------"
	sshUser    = "mmattox"
)

func cmdConfigSSH(ctx context.Context, a *app, args []string) error {
	flags := newFlags(a, "config-ssh", "[--dry-run] [--ssh-config PATH]")
	dryRun := flags.Bool("dry-run", false, "print the kubetty block instead of writing it")
	path := flags.String("ssh-config", filepath.Join(a.home, ".ssh", "config"), "ssh config file to update")
	if _, err := parseArgs(flags, args, 0); err != nil {
		return err
	}
	// An ssh older than 8.5 rejects the whole config file on the unknown KnownHostsCommand option.
	if _, err := a.checkOpenSSH(ctx); err != nil {
		return err
	}
	sess, err := a.session(ctx)
	if err != nil {
		return err
	}
	projects, err := sess.client.Projects(ctx, sess.access())
	if err != nil {
		return fmt.Errorf("list projects: %w", err)
	}
	names := a.projectNames(projects)
	block, err := a.sshBlock(names)
	if err != nil {
		return err
	}
	if *dryRun {
		fmt.Fprint(a.stdout, block)
		return nil
	}

	target, err := filepath.EvalSymlinks(*path)
	if errors.Is(err, fs.ErrNotExist) {
		target = *path
	} else if err != nil {
		return err
	}
	var existing []byte
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(target); err == nil {
		mode = fi.Mode().Perm()
		if existing, err = os.ReadFile(target); err != nil {
			return err
		}
	}
	updated, err := replaceBlock(string(existing), block)
	if err != nil {
		return fmt.Errorf("%s: %w", target, err)
	}
	if err := writeFileAtomic(target, []byte(updated), mode); err != nil {
		return err
	}

	hosts := make([]string, len(names))
	for i, n := range names {
		hosts[i] = n + hostSuffix
	}
	fmt.Fprintf(a.stdout, "Updated %s with %d project(s): %s\n", target, len(names), strings.Join(hosts, ", "))
	if len(hosts) > 0 {
		fmt.Fprintf(a.stdout, "Connect with: ssh %s\n", hosts[0])
	}
	return nil
}

func (a *app) projectNames(projects []cliapi.Project) []string {
	seen := map[string]bool{}
	var names []string
	for _, p := range projects {
		name, err := parseProject(p.ID)
		if err != nil || name != p.ID {
			fmt.Fprintf(a.stderr, "kubetty: skipping project %q: not a valid host name\n", p.ID)
			continue
		}
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func (a *app) sshBlock(projects []string) (string, error) {
	for _, p := range []string{a.executable, a.dir} {
		if strings.ContainsAny(p, "'\"\n") {
			return "", fmt.Errorf("path %q has a quote or newline, which ssh config can't hold", p)
		}
	}
	exe := "'" + escapeTokens(a.executable) + "'"
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", blockStart)
	b.WriteString("# Managed by kubetty config-ssh. Run it again to update; edits inside this block are lost.\n")
	fmt.Fprintf(&b, "Match host *%s exec \"%s cert --quiet %%n\"\n", hostSuffix, exe)
	for _, p := range projects {
		host := p + hostSuffix
		fmt.Fprintf(&b, "\nHost %s\n", host)
		fmt.Fprintf(&b, "  HostKeyAlias %s\n", host)
		fmt.Fprintf(&b, "  User %s\n", sshUser)
		fmt.Fprintf(&b, "  ProxyCommand %s ssh-proxy %s\n", exe, p)
		fmt.Fprintf(&b, "  KnownHostsCommand %s known-hosts %%k\n", exe)
		b.WriteString("  UserKnownHostsFile /dev/null\n")
		b.WriteString("  StrictHostKeyChecking yes\n")
		fmt.Fprintf(&b, "  IdentityFile \"%s\"\n", escapeTokens(a.keyPath()))
		fmt.Fprintf(&b, "  CertificateFile \"%s\"\n", escapeTokens(a.certPath(p)))
		b.WriteString("  IdentitiesOnly yes\n")
		b.WriteString("  ServerAliveInterval 30\n")
		b.WriteString("  ServerAliveCountMax 4\n")
		b.WriteString("  ForwardAgent yes\n")
		b.WriteString("  ForwardX11 no\n")
	}
	// Match all ends the block's scope, so global options that followed it keep applying to every host.
	fmt.Fprintf(&b, "\nMatch all\n%s\n", blockEnd)
	return b.String(), nil
}

func escapeTokens(s string) string {
	return strings.ReplaceAll(s, "%", "%%")
}

// replaceBlock swaps the kubetty block in place, or puts it first so its options win over later Host * entries.
func replaceBlock(existing, block string) (string, error) {
	starts, ends := strings.Count(existing, blockStart), strings.Count(existing, blockEnd)
	if starts == 0 && ends == 0 {
		if existing == "" {
			return block, nil
		}
		return block + "\n" + existing, nil
	}
	start, end := strings.Index(existing, blockStart), strings.Index(existing, blockEnd)
	if starts != 1 || ends != 1 || end < start {
		return "", errors.New("the kubetty block markers are broken; delete the block by hand and run kubetty config-ssh again")
	}
	end += len(blockEnd)
	if end < len(existing) && existing[end] == '\n' {
		end++
	}
	return existing[:start] + block + existing[end:], nil
}
