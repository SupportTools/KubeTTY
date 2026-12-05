package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/supporttools/KubeTTY/server/internal/cliapi"
)

var errNotLoggedIn = errors.New("not logged in, run kubetty login")

type login struct {
	server      *url.URL
	deviceToken string
	tokenSource string
}

type session struct {
	login
	client *cliapi.Client
	token  *cliapi.RefreshResponse
}

func (a *app) loadLogin() (*login, error) {
	cfg, err := a.loadConfig()
	if err != nil {
		return nil, err
	}
	if cfg.Server == "" {
		return nil, errNotLoggedIn
	}
	server, err := cliapi.ParseServer(cfg.Server)
	if err != nil {
		return nil, err
	}
	token, source, err := a.tokens.Load(server.String())
	if errors.Is(err, errNoToken) {
		return nil, errNotLoggedIn
	}
	if err != nil {
		return nil, err
	}
	return &login{server: server, deviceToken: token, tokenSource: source}, nil
}

func (a *app) refresh(ctx context.Context, l *login) (*session, error) {
	client := a.newClient(l.server)
	tok, err := client.RefreshAccess(ctx, l.deviceToken)
	if err != nil {
		if status := cliapi.StatusOf(err); status >= 400 && status < 500 && status != http.StatusTooManyRequests {
			return nil, fmt.Errorf("device token refused: %v; run kubetty login", err)
		}
		return nil, fmt.Errorf("reach %s: %w", l.server, err)
	}
	return &session{login: *l, client: client, token: tok}, nil
}

func (a *app) session(ctx context.Context) (*session, error) {
	l, err := a.loadLogin()
	if err != nil {
		return nil, err
	}
	return a.refresh(ctx, l)
}

func (s *session) access() string {
	return s.token.AccessToken
}

func explain(err error, project string) error {
	switch cliapi.StatusOf(err) {
	case http.StatusUnauthorized:
		return fmt.Errorf("gateway refused the login: %v; run kubetty login", err)
	case http.StatusNotFound:
		return fmt.Errorf("no access to project %s, or it doesn't exist: %v", project, err)
	}
	return err
}
