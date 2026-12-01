package gwssh

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
)

type forwarder struct {
	kube *kube
	id   Identity

	mu     sync.Mutex
	conn   httpstream.Connection
	nextID int
}

func (f *forwarder) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conn != nil {
		_ = f.conn.Close()
	}
}

func (f *forwarder) connection(ctx context.Context) (httpstream.Connection, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conn != nil {
		select {
		case <-f.conn.CloseChan():
			f.conn = nil
		default:
		}
	}
	if f.conn == nil {
		pod, err := f.kube.findPod(ctx)
		if err != nil {
			return nil, 0, err
		}
		conn, err := f.kube.dialPortForward(pod)
		if err != nil {
			f.kube.forgetPod()
			return nil, 0, fmt.Errorf("portforward %s: %w", pod, err)
		}
		f.conn = conn
	}
	f.nextID++
	return f.conn, f.nextID, nil
}

func (f *forwarder) handle(ctx context.Context, nch ssh.NewChannel) {
	var p struct {
		Host     string
		Port     uint32
		OrigHost string
		OrigPort uint32
	}
	if err := ssh.Unmarshal(nch.ExtraData(), &p); err != nil {
		_ = nch.Reject(ssh.ConnectionFailed, "bad direct-tcpip payload")
		return
	}
	if !isLoopback(p.Host) || p.Port == 0 || p.Port > 65535 {
		_ = nch.Reject(ssh.Prohibited, "only 127.0.0.1 inside the project pod is reachable")
		return
	}

	conn, requestID, err := f.connection(ctx)
	if err != nil {
		log.WithError(err).Warn("gwssh: portforward dial failed")
		_ = nch.Reject(ssh.ConnectionFailed, err.Error())
		return
	}

	headers := http.Header{}
	headers.Set(corev1.PortHeader, strconv.Itoa(int(p.Port)))
	headers.Set(corev1.PortForwardRequestIDHeader, strconv.Itoa(requestID))
	headers.Set(corev1.StreamType, corev1.StreamTypeError)
	errorStream, err := conn.CreateStream(headers)
	if err != nil {
		_ = nch.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	_ = errorStream.Close()
	headers.Set(corev1.StreamType, corev1.StreamTypeData)
	dataStream, err := conn.CreateStream(headers)
	if err != nil {
		conn.RemoveStreams(errorStream)
		_ = nch.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	defer conn.RemoveStreams(dataStream, errorStream)

	ch, reqs, err := nch.Accept()
	if err != nil {
		_ = dataStream.Reset()
		return
	}
	go ssh.DiscardRequests(reqs)
	defer ch.Close()

	remoteErr := make(chan string, 1)
	go func() {
		msg, _ := io.ReadAll(errorStream)
		remoteErr <- string(msg)
	}()
	remoteDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(ch, dataStream)
		_ = ch.CloseWrite()
		close(remoteDone)
	}()
	go func() {
		_, _ = io.Copy(dataStream, ch)
		_ = dataStream.Close()
	}()

	var msg string
	select {
	case msg = <-remoteErr:
		if msg != "" {
			_ = dataStream.Reset()
		}
		<-remoteDone
	case <-remoteDone:
		select {
		case msg = <-remoteErr:
		case <-time.After(time.Second):
		}
	case <-ctx.Done():
		_ = dataStream.Reset()
		return
	}
	if msg != "" {
		log.WithFields(log.Fields{"user": f.id.User, "port": p.Port}).Warn("gwssh: portforward: " + msg)
	}
}

func isLoopback(host string) bool {
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}
