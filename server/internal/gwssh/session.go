package gwssh

import (
	"context"
	"fmt"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"
	"golang.org/x/crypto/ssh"
	"k8s.io/client-go/tools/remotecommand"
)

const sftpServer = "/usr/lib/openssh/sftp-server"

// sshd semantics: start in $HOME and apply accepted client env before the command.
const prelude = `cd "$HOME" 2>/dev/null; exec env "$@"`

type sizeQueue struct {
	ch   chan remotecommand.TerminalSize
	done <-chan struct{}
}

func (q *sizeQueue) Next() *remotecommand.TerminalSize {
	select {
	case s := <-q.ch:
		return &s
	case <-q.done:
		return nil
	}
}

func (q *sizeQueue) push(cols, rows uint32) {
	s := remotecommand.TerminalSize{Width: uint16(cols), Height: uint16(rows)}
	for {
		select {
		case q.ch <- s:
			return
		default:
			select {
			case <-q.ch:
			default:
			}
		}
	}
}

type session struct {
	srv     *Server
	id      Identity
	ch      ssh.Channel
	env     []string
	tty     bool
	sizes   *sizeQueue
	started bool
}

func (s *Server) handleSession(ctx context.Context, id Identity, nch ssh.NewChannel) {
	ch, reqs, err := nch.Accept()
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	sess := &session{srv: s, id: id, ch: ch, sizes: &sizeQueue{ch: make(chan remotecommand.TerminalSize, 1), done: ctx.Done()}}
	for req := range reqs {
		ok := sess.handle(ctx, req)
		if req.WantReply {
			_ = req.Reply(ok, nil)
		}
	}
}

func (sess *session) handle(ctx context.Context, req *ssh.Request) bool {
	switch req.Type {
	case "pty-req":
		var p struct {
			Term                      string
			Cols, Rows, Width, Height uint32
			Modes                     string
		}
		if sess.started || ssh.Unmarshal(req.Payload, &p) != nil {
			return false
		}
		sess.tty = true
		sess.env = append(sess.env, "TERM="+p.Term)
		sess.sizes.push(p.Cols, p.Rows)
		return true
	case "window-change":
		var w struct{ Cols, Rows, Width, Height uint32 }
		if ssh.Unmarshal(req.Payload, &w) != nil {
			return false
		}
		sess.sizes.push(w.Cols, w.Rows)
		return true
	case "env":
		var e struct{ Name, Value string }
		if sess.started || ssh.Unmarshal(req.Payload, &e) != nil || !acceptEnv(e.Name) {
			return false
		}
		sess.env = append(sess.env, e.Name+"="+e.Value)
		return true
	case "shell", "exec", "subsystem":
		if sess.started {
			return false
		}
		argv, kind, err := sess.command(req)
		if err != nil {
			log.WithError(err).Debug("gwssh: rejected session request")
			return false
		}
		sess.started = true
		go sess.run(ctx, kind, argv, sess.tty && kind != "subsystem")
		return true
	}
	return false
}

func (sess *session) command(req *ssh.Request) ([]string, string, error) {
	base := append([]string{"/bin/sh", "-c", prelude, "kubetty-ssh"}, sess.env...)
	switch req.Type {
	case "shell":
		return append(base, "/bin/bash", "-l"), "shell", nil
	case "exec":
		var p struct{ Command string }
		if err := ssh.Unmarshal(req.Payload, &p); err != nil {
			return nil, "", err
		}
		return append(base, "/bin/bash", "-c", p.Command), "exec", nil
	default:
		var p struct{ Name string }
		if err := ssh.Unmarshal(req.Payload, &p); err != nil {
			return nil, "", err
		}
		if p.Name != "sftp" {
			return nil, "", fmt.Errorf("unsupported subsystem %q", p.Name)
		}
		return append(base, sftpServer), "subsystem", nil
	}
}

func (sess *session) run(ctx context.Context, kind string, argv []string, tty bool) {
	start := time.Now()
	fields := log.Fields{"user": sess.id.User, "project": sess.id.Project, "client_id": sess.id.ClientID, "kind": kind, "tty": tty}

	code, exited := uint32(255), false
	pod, err := sess.srv.kube.findPod(ctx)
	if err == nil {
		fields["pod"] = pod
		err = sess.srv.kube.exec(ctx, pod, execRequest{
			command: argv,
			stdin:   sess.ch,
			stdout:  sess.ch,
			stderr:  sess.ch.Stderr(),
			tty:     tty,
			sizes:   sess.sizes,
		})
		code, exited = exitStatus(err)
		if !exited {
			sess.srv.kube.forgetPod()
		}
	}
	if !exited {
		fmt.Fprintf(sess.ch.Stderr(), "kubetty: %v\r\n", err)
	}
	fields["exit_status"] = code
	fields["duration_ms"] = time.Since(start).Milliseconds()
	log.WithFields(fields).WithError(err).Info("gwssh: session ended")

	_, _ = sess.ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
	_ = sess.ch.CloseWrite()
	_ = sess.ch.Close()
}

func acceptEnv(name string) bool {
	return name == "LANG" || strings.HasPrefix(name, "LC_")
}
