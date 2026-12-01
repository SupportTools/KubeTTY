// Package gwssh is a POC SSH server backed by pods/exec and pods/portforward.
package gwssh

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	log "github.com/sirupsen/logrus"
	"golang.org/x/crypto/ssh"
	"k8s.io/client-go/rest"
)

type Identity struct {
	User     string
	Project  string
	ClientID string
}

type Config struct {
	HostKey           ssh.Signer
	AuthorizedKeys    []ssh.PublicKey
	Identity          Identity
	Target            Target
	KeepaliveInterval time.Duration
	KeepaliveMax      int
	Protocol          string
}

type Server struct {
	cfg  Config
	kube *kube
	ssh  *ssh.ServerConfig
}

func New(cfg Config, rc *rest.Config) (*Server, error) {
	k, err := newKube(rc, cfg.Target, cfg.Protocol)
	if err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, kube: k}
	s.ssh = &ssh.ServerConfig{
		ServerVersion:     "SSH-2.0-KubeTTY-POC",
		PublicKeyCallback: s.checkKey,
	}
	s.ssh.AddHostKey(cfg.HostKey)
	return s, nil
}

// Production: the WebSocket handler checks the CLI Bearer token and passes Identity to ServeConn.
func (s *Server) checkKey(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
	for _, k := range s.cfg.AuthorizedKeys {
		if bytes.Equal(k.Marshal(), key.Marshal()) {
			return &ssh.Permissions{Extensions: map[string]string{"fp": ssh.FingerprintSHA256(key)}}, nil
		}
	}
	return nil, fmt.Errorf("unknown key for %s", meta.User())
}

func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	for {
		nc, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go s.ServeConn(ctx, nc, s.cfg.Identity)
	}
}

func (s *Server) ServeConn(ctx context.Context, nc net.Conn, id Identity) {
	defer nc.Close()
	start := time.Now()
	sconn, chans, reqs, err := ssh.NewServerConn(nc, s.ssh)
	if err != nil {
		log.WithError(err).WithField("remote", nc.RemoteAddr().String()).Warn("gwssh: handshake failed")
		return
	}
	fields := log.Fields{
		"user":         id.User,
		"project":      id.Project,
		"client_id":    id.ClientID,
		"remote":       nc.RemoteAddr().String(),
		"ssh_user":     sconn.User(),
		"client":       string(sconn.ClientVersion()),
		"key_fp":       sconn.Permissions.Extensions["fp"],
		"handshake_ms": time.Since(start).Milliseconds(),
	}
	log.WithFields(fields).Info("gwssh: connect")

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go ssh.DiscardRequests(reqs)
	go s.keepalive(ctx, sconn)

	fwd := &forwarder{kube: s.kube, id: id}
	defer fwd.close()
	for nch := range chans {
		switch nch.ChannelType() {
		case "session":
			go s.handleSession(ctx, id, nch)
		case "direct-tcpip":
			go fwd.handle(ctx, nch)
		default:
			_ = nch.Reject(ssh.UnknownChannelType, "unsupported channel type")
		}
	}
	delete(fields, "handshake_ms")
	fields["duration_s"] = int(time.Since(start).Seconds())
	log.WithFields(fields).Info("gwssh: disconnect")
}

func (s *Server) keepalive(ctx context.Context, conn ssh.Conn) {
	if s.cfg.KeepaliveInterval <= 0 {
		return
	}
	t := time.NewTicker(s.cfg.KeepaliveInterval)
	defer t.Stop()
	missed := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		reply := make(chan error, 1)
		go func() {
			_, _, err := conn.SendRequest("keepalive@openssh.com", true, nil)
			reply <- err
		}()
		select {
		case err := <-reply:
			if err != nil {
				_ = conn.Close()
				return
			}
			missed = 0
		case <-time.After(s.cfg.KeepaliveInterval):
			missed++
			if missed >= s.cfg.KeepaliveMax {
				log.WithField("ssh_user", conn.User()).Warn("gwssh: keepalive timeout, closing")
				_ = conn.Close()
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

func LoadOrCreateHostKey(path string) (ssh.Signer, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		_, priv, gerr := ed25519.GenerateKey(rand.Reader)
		if gerr != nil {
			return nil, gerr
		}
		block, merr := ssh.MarshalPrivateKey(priv, "kubetty-gwssh-host")
		if merr != nil {
			return nil, merr
		}
		data = pem.EncodeToMemory(block)
		if werr := os.WriteFile(path, data, 0o600); werr != nil {
			return nil, werr
		}
	} else if err != nil {
		return nil, err
	}
	return ssh.ParsePrivateKey(data)
}

func LoadAuthorizedKeys(path string) ([]ssh.PublicKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var keys []ssh.PublicKey
	for len(bytes.TrimSpace(data)) > 0 {
		key, _, _, rest, err := ssh.ParseAuthorizedKey(data)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
		data = rest
	}
	if len(keys) == 0 {
		return nil, errors.New("no authorized keys")
	}
	return keys, nil
}
