package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"runtime"
	"strings"
	"time"

	"github.com/supporttools/KubeTTY/server/internal/cliapi"
)

const (
	defaultPollInterval = 5 * time.Second
	defaultCodeLifetime = 10 * time.Minute
	slowDownStep        = 5 * time.Second
)

func cmdLogin(ctx context.Context, a *app, args []string) error {
	fs := newFlags(a, "login", "[--server URL]")
	serverFlag := fs.String("server", "", "KubeTTY URL, for example https://kubetty.example.com (default: the last one used)")
	if _, err := parseArgs(fs, args, 0); err != nil {
		return err
	}
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	raw := *serverFlag
	if raw == "" {
		raw = cfg.Server
	}
	if raw == "" {
		return usageError{"no server yet, run kubetty login --server https://<your KubeTTY host>"}
	}
	server, err := cliapi.ParseServer(raw)
	if err != nil {
		return usageError{err.Error()}
	}
	if err := a.ensureKey(); err != nil {
		return fmt.Errorf("create the SSH key: %w", err)
	}

	client := a.newClient(server)
	code, err := client.StartDeviceLogin(ctx, cliapi.DeviceCodeRequest{
		ClientName:    a.clientName(),
		ClientOS:      runtime.GOOS + "/" + runtime.GOARCH,
		ClientVersion: version,
	})
	if err != nil {
		return fmt.Errorf("start login at %s: %w", server, err)
	}
	fmt.Fprintf(a.stdout, "Open %s and enter this code:\n\n    %s\n\nWaiting for approval...\n", deviceURL(server, code.VerificationURI), code.UserCode)

	tok, err := a.pollToken(ctx, client, code)
	if err != nil {
		return err
	}
	if tok.DeviceToken == "" {
		return errors.New("the gateway approved the login but sent no device token")
	}
	if err := a.tokens.Save(server.String(), tok.DeviceToken); err != nil {
		return fmt.Errorf("store the device token: %w", err)
	}
	cfg.Server = server.String()
	if err := a.saveConfig(cfg); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "Logged in as @%s on %s.\n", displayUser(tok.User), tok.DeviceName)
	return nil
}

func (a *app) pollToken(ctx context.Context, client *cliapi.Client, code *cliapi.DeviceCodeResponse) (*cliapi.DeviceTokenResponse, error) {
	interval := time.Duration(code.Interval) * time.Second
	if interval <= 0 {
		interval = defaultPollInterval
	}
	lifetime := time.Duration(code.ExpiresIn) * time.Second
	if lifetime <= 0 {
		lifetime = defaultCodeLifetime
	}
	deadline := a.now().Add(lifetime)
	for {
		if err := a.sleep(ctx, interval); err != nil {
			return nil, err
		}
		tok, err := client.PollDeviceToken(ctx, code.DeviceCode)
		switch {
		case err == nil:
			return tok, nil
		case cliapi.HasCode(err, cliapi.CodeAuthorizationPending):
		case cliapi.HasCode(err, cliapi.CodeSlowDown):
			interval += slowDownStep
		case cliapi.HasCode(err, cliapi.CodeExpiredToken):
			return nil, errors.New("the code expired, run kubetty login again")
		case cliapi.HasCode(err, cliapi.CodeAccessDenied):
			return nil, errors.New("the login was denied in the browser")
		default:
			return nil, fmt.Errorf("wait for approval: %w", err)
		}
		if !a.now().Before(deadline) {
			return nil, errors.New("the code expired, run kubetty login again")
		}
	}
}

func (a *app) clientName() string {
	name, err := a.hostname()
	if err != nil || name == "" {
		return "unknown"
	}
	return strings.TrimSuffix(name, ".local")
}

// deviceURL shows the gateway's /device page and ignores a verification URI on another host.
func deviceURL(server *url.URL, verificationURI string) string {
	if u, err := url.Parse(verificationURI); err == nil && u.Scheme == server.Scheme && u.Host == server.Host {
		return u.String()
	}
	return strings.TrimRight(server.String(), "/") + "/device"
}

func displayUser(u cliapi.User) string {
	if u.GitHubLogin != "" {
		return u.GitHubLogin
	}
	return u.Username
}
