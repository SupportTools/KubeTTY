package main

import (
	"context"
	"flag"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	log "github.com/sirupsen/logrus"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/supporttools/KubeTTY/server/internal/gwssh"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:2222", "listen address")
	hostKey := flag.String("host-key", "gwssh_host_ed25519", "host key path, created if missing")
	authKeys := flag.String("authorized-keys", "authorized_keys", "authorized public keys")
	kubeconfig := flag.String("kubeconfig", os.Getenv("KUBECONFIG"), "kubeconfig path")
	kubeContext := flag.String("context", "", "kubeconfig context")
	namespace := flag.String("namespace", "kubetty-poc-gwssh", "project namespace")
	selector := flag.String("selector", "kubetty.io/project=poc-gwssh", "project pod label selector")
	container := flag.String("container", "kubetty", "container to exec into")
	user := flag.String("user", "mmattox", "audit identity: user")
	project := flag.String("project", "poc-gwssh", "audit identity: project")
	keepalive := flag.Duration("keepalive", 30*time.Second, "server keepalive interval, 0 disables")
	protocol := flag.String("protocol", "auto", "exec/portforward transport: auto (websocket, fall back to spdy), ws or spdy")
	as := flag.String("as", "", "impersonate this user, e.g. the gateway ServiceAccount")
	debug := flag.Bool("debug", false, "debug logging")
	flag.Parse()

	log.SetFormatter(&log.JSONFormatter{})
	if *debug {
		log.SetLevel(log.DebugLevel)
	}

	rc, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		&clientcmd.ClientConfigLoadingRules{ExplicitPath: *kubeconfig},
		&clientcmd.ConfigOverrides{CurrentContext: *kubeContext},
	).ClientConfig()
	if err != nil {
		log.WithError(err).Fatal("kubeconfig")
	}
	rc.QPS, rc.Burst = 50, 100
	rc.Impersonate.UserName = *as

	signer, err := gwssh.LoadOrCreateHostKey(*hostKey)
	if err != nil {
		log.WithError(err).Fatal("host key")
	}
	keys, err := gwssh.LoadAuthorizedKeys(*authKeys)
	if err != nil {
		log.WithError(err).Fatal("authorized keys")
	}

	srv, err := gwssh.New(gwssh.Config{
		HostKey:           signer,
		AuthorizedKeys:    keys,
		Identity:          gwssh.Identity{User: *user, Project: *project, ClientID: "poc-tcp"},
		Target:            gwssh.Target{Namespace: *namespace, Selector: *selector, Container: *container},
		KeepaliveInterval: *keepalive,
		KeepaliveMax:      3,
		Protocol:          *protocol,
	}, rc)
	if err != nil {
		log.WithError(err).Fatal("server")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.WithError(err).Fatal("listen")
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	log.WithFields(log.Fields{"listen": *listen, "protocol": *protocol, "as": *as}).Info("poc-gwssh: listening")
	if err := srv.Serve(ctx, ln); err != nil {
		log.WithError(err).Fatal("serve")
	}
}
