package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/gorilla/websocket"

	"github.com/supporttools/KubeTTY/server/internal/cliapi"
)

const (
	pingInterval = 30 * time.Second
	drainRetries = 3
	closeWait    = 2 * time.Second
	copyBufBytes = 64 << 10
)

// cmdSSHProxy is ssh's ProxyCommand. stdout carries SSH bytes only; every message goes to stderr.
func cmdSSHProxy(ctx context.Context, a *app, args []string) error {
	rest, err := parseArgs(newFlags(a, "ssh-proxy", "<project>"), args, 1)
	if err != nil {
		return err
	}
	project, err := parseProject(rest[0])
	if err != nil {
		return err
	}
	sess, err := a.session(ctx)
	if err != nil {
		return err
	}
	conn, err := a.dialRelay(ctx, sess, project)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", project, explain(err, project))
	}
	return pipeSSH(ctx, conn, a.stdin, a.stdout)
}

// dialRelay retries a draining replica; the next attempt lands on another one.
func (a *app) dialRelay(ctx context.Context, sess *session, project string) (*websocket.Conn, error) {
	for attempt := 1; ; attempt++ {
		conn, err := sess.client.DialSSH(ctx, sess.access(), project, cliapi.ClientSSH)
		if err == nil || attempt > drainRetries || !cliapi.HasCode(err, cliapi.CodeDraining) {
			return conn, err
		}
		if err := a.sleep(ctx, time.Duration(attempt)*time.Second); err != nil {
			return nil, err
		}
	}
}

func pipeSSH(ctx context.Context, conn *websocket.Conn, in io.Reader, out io.Writer) error {
	defer func() { _ = conn.Close() }()
	done := make(chan struct{})
	defer close(done)
	go keepalive(conn, done)

	fromWS := make(chan error, 1)
	fromIn := make(chan error, 1)
	go func() { fromWS <- copyFromWS(conn, out) }()
	go func() { fromIn <- copyToWS(in, conn) }()

	select {
	case err := <-fromWS:
		return closeReason(err)
	case err := <-fromIn:
		if err != nil {
			return err
		}
		msg := websocket.FormatCloseMessage(websocket.CloseNormalClosure, "")
		_ = conn.WriteControl(websocket.CloseMessage, msg, time.Now().Add(time.Second))
		select {
		case err := <-fromWS:
			return closeReason(err)
		case <-time.After(closeWait):
			return nil
		}
	case <-ctx.Done():
		return nil
	}
}

func keepalive(conn *websocket.Conn, done <-chan struct{}) {
	t := time.NewTicker(pingInterval)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)); err != nil {
				return
			}
		}
	}
}

func copyFromWS(conn *websocket.Conn, out io.Writer) error {
	for {
		kind, r, err := conn.NextReader()
		if err != nil {
			return err
		}
		if kind != websocket.BinaryMessage {
			continue
		}
		if _, err := io.Copy(out, r); err != nil {
			return err
		}
	}
}

func copyToWS(in io.Reader, conn *websocket.Conn) error {
	buf := make([]byte, copyBufBytes)
	for {
		n, err := in.Read(buf)
		if n > 0 {
			if werr := conn.WriteMessage(websocket.BinaryMessage, buf[:n]); werr != nil {
				return werr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func closeReason(err error) error {
	var ce *websocket.CloseError
	if errors.As(err, &ce) {
		if ce.Text != "" {
			return fmt.Errorf("connection closed: %s", ce.Text)
		}
		if ce.Code == websocket.CloseNormalClosure || ce.Code == websocket.CloseGoingAway {
			return nil
		}
	}
	return fmt.Errorf("connection lost: %w", err)
}
