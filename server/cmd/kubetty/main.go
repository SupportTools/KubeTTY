// Command kubetty connects ssh, VS Code and agents to KubeTTY projects over the gateway's HTTPS path.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/supporttools/KubeTTY/server/internal/cliapi"
)

var version = "dev"

const usage = `kubetty connects your terminal, ssh and VS Code to KubeTTY projects.

Usage:
  kubetty login [--server URL]       sign in this device with a code you approve in the browser
  kubetty config-ssh [--dry-run]     add your projects to ~/.ssh/config as <project>.kubetty
  kubetty doctor [project]           check OpenSSH, login, project access and certificates
  kubetty version                    print the CLI version

Run by ssh through the config-ssh entries:
  kubetty cert <project>             fetch a 10 minute SSH certificate
  kubetty known-hosts <host>         print a project's host keys (KnownHostsCommand)
  kubetty ssh-proxy <project>        carry SSH over HTTPS (ProxyCommand)

Environment:
  KUBETTY_CONFIG_DIR    config directory (default ~/.config/kubetty)
  KUBETTY_TOKEN_STORE   "file" keeps the device token in a 0600 file instead of the system keychain
`

type app struct {
	stdin      io.Reader
	stdout     io.Writer
	stderr     io.Writer
	dir        string
	home       string
	executable string
	tokens     *tokenStore
	newClient  func(server *url.URL) *cliapi.Client
	sshVersion func(ctx context.Context) (string, error)
	hostname   func() (string, error)
	now        func() time.Time
	sleep      func(ctx context.Context, d time.Duration) error
}

type command func(ctx context.Context, a *app, args []string) error

var commands = map[string]command{
	"login":       cmdLogin,
	"cert":        cmdCert,
	"known-hosts": cmdKnownHosts,
	"ssh-proxy":   cmdSSHProxy,
	"config-ssh":  cmdConfigSSH,
	"doctor":      cmdDoctor,
	"version":     cmdVersion,
}

type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

type quietError struct{ err error }

func (e quietError) Error() string { return e.err.Error() }
func (e quietError) Unwrap() error { return e.err }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	a, err := newApp()
	if err != nil {
		fmt.Fprintf(os.Stderr, "kubetty: %v\n", err)
		os.Exit(1)
	}
	code := run(ctx, a, os.Args[1:])
	stop()
	os.Exit(code)
}

func newApp() (*app, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	dir := configDir(home)
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return &app{
		stdin:      os.Stdin,
		stdout:     os.Stdout,
		stderr:     os.Stderr,
		dir:        dir,
		home:       home,
		executable: exe,
		tokens:     newTokenStore(dir, os.Stderr),
		newClient: func(server *url.URL) *cliapi.Client {
			return cliapi.New(server, userAgent())
		},
		sshVersion: func(ctx context.Context) (string, error) {
			out, err := exec.CommandContext(ctx, "ssh", "-V").CombinedOutput()
			return strings.TrimSpace(string(out)), err
		},
		hostname: os.Hostname,
		now:      time.Now,
		sleep:    sleepCtx,
	}, nil
}

func run(ctx context.Context, a *app, args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(a.stdout, usage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	cmd, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(a.stderr, "kubetty: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
	err := cmd(ctx, a, args[1:])
	var uerr usageError
	var qerr quietError
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.As(err, &uerr):
		fmt.Fprintf(a.stderr, "kubetty: %v\n", err)
		return 2
	case errors.As(err, &qerr):
		return 1
	default:
		fmt.Fprintf(a.stderr, "kubetty: %v\n", err)
		return 1
	}
}

func newFlags(a *app, name, args string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	fs.Usage = func() {
		fmt.Fprintf(a.stderr, "Usage: kubetty %s %s\n", name, args)
		fs.PrintDefaults()
	}
	return fs
}

func parseArgs(fs *flag.FlagSet, args []string, want int) ([]string, error) {
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() != want {
		fs.Usage()
		return nil, usageError{fmt.Sprintf("%s takes %d argument(s)", fs.Name(), want)}
	}
	return fs.Args(), nil
}

func userAgent() string {
	return fmt.Sprintf("kubetty/%s (%s/%s)", version, runtime.GOOS, runtime.GOARCH)
}

func cmdVersion(_ context.Context, a *app, args []string) error {
	if _, err := parseArgs(newFlags(a, "version", ""), args, 0); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "kubetty %s (%s/%s)\n", version, runtime.GOOS, runtime.GOARCH)
	return nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
