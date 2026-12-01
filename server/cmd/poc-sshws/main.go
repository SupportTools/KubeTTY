// Command poc-sshws carries SSH over WebSockets for the pod-network transport POC.
//
//	bridge: in the project pod, /ssh upgrades to a WebSocket and dials sshd.
//	relay:  gateway stand-in; /ssh/ws dials the bridge, /ssh/pf opens a SPDY pods/portforward to sshd.
//	proxy:  ssh ProxyCommand that pipes stdin/stdout over a WebSocket to the relay.
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
)

const bufSize = 64 << 10

var (
	upgrader = websocket.Upgrader{ReadBufferSize: bufSize, WriteBufferSize: bufSize, CheckOrigin: func(*http.Request) bool { return true }}
	dialer   = &websocket.Dialer{ReadBufferSize: bufSize, WriteBufferSize: bufSize, HandshakeTimeout: 10 * time.Second}
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: poc-sshws bridge|relay|proxy [flags]")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "bridge":
		runBridge(os.Args[2:])
	case "relay":
		runRelay(os.Args[2:])
	case "proxy":
		runProxy(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		os.Exit(2)
	}
}

type counters struct {
	Conns, Active, Up, Down, Failures atomic.Int64
}

func (c *counters) snapshot() map[string]any {
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	sec := func(t syscall.Timeval) float64 { return float64(t.Sec) + float64(t.Usec)/1e6 }
	return map[string]any{
		"cpu_s":      sec(ru.Utime) + sec(ru.Stime),
		"max_rss_kb": ru.Maxrss,
		"conns":      c.Conns.Load(),
		"active":     c.Active.Load(),
		"bytes_up":   c.Up.Load(),
		"bytes_down": c.Down.Load(),
		"failures":   c.Failures.Load(),
	}
}

func keepalive(ws *websocket.Conn, done <-chan struct{}) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			if err := ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)); err != nil {
				return
			}
		}
	}
}

func wsToWriter(ws *websocket.Conn, w io.Writer, n *atomic.Int64) error {
	for {
		_, r, err := ws.NextReader()
		if err != nil {
			return err
		}
		k, err := io.Copy(w, r)
		n.Add(k)
		if err != nil {
			return err
		}
	}
}

func readerToWS(r io.Reader, ws *websocket.Conn, n *atomic.Int64) error {
	buf := make([]byte, bufSize)
	for {
		k, err := r.Read(buf)
		if k > 0 {
			if werr := ws.WriteMessage(websocket.BinaryMessage, buf[:k]); werr != nil {
				return werr
			}
			n.Add(int64(k))
		}
		if err != nil {
			return err
		}
	}
}

func closeWS(ws *websocket.Conn) {
	_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	_ = ws.Close()
}

// pipeWSConn copies a WebSocket to a byte stream both ways until either side ends.
func pipeWSConn(label string, ws *websocket.Conn, conn io.ReadWriteCloser, c *counters) {
	c.Conns.Add(1)
	c.Active.Add(1)
	defer c.Active.Add(-1)
	start := time.Now()
	done := make(chan struct{})
	go keepalive(ws, done)
	errc := make(chan error, 2)
	go func() { errc <- fmt.Errorf("ws->conn: %w", wsToWriter(ws, conn, &c.Up)) }()
	go func() { errc <- fmt.Errorf("conn->ws: %w", readerToWS(conn, ws, &c.Down)) }()
	err := <-errc
	close(done)
	closeWS(ws)
	_ = conn.Close()
	<-errc
	log.Printf("%s: closed after %s: %v", label, time.Since(start).Round(time.Millisecond), err)
}

func pipeWSWS(label string, a, b *websocket.Conn, c *counters) {
	c.Conns.Add(1)
	c.Active.Add(1)
	defer c.Active.Add(-1)
	start := time.Now()
	done := make(chan struct{})
	go keepalive(a, done)
	go keepalive(b, done)
	copyWS := func(src, dst *websocket.Conn, n *atomic.Int64) error {
		for {
			mt, r, err := src.NextReader()
			if err != nil {
				return err
			}
			w, err := dst.NextWriter(mt)
			if err != nil {
				return err
			}
			k, err := io.Copy(w, r)
			n.Add(k)
			if err != nil {
				return err
			}
			if err := w.Close(); err != nil {
				return err
			}
		}
	}
	errc := make(chan error, 2)
	go func() { errc <- fmt.Errorf("up->down: %w", copyWS(a, b, &c.Up)) }()
	go func() { errc <- fmt.Errorf("down->up: %w", copyWS(b, a, &c.Down)) }()
	err := <-errc
	close(done)
	closeWS(a)
	closeWS(b)
	<-errc
	log.Printf("%s: closed after %s: %v", label, time.Since(start).Round(time.Millisecond), err)
}

func serveStats(c *counters, extra func() map[string]any) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		s := c.snapshot()
		if extra != nil {
			for k, v := range extra() {
				s[k] = v
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s)
	}
}

func runBridge(args []string) {
	fs := flag.NewFlagSet("bridge", flag.ExitOnError)
	listen := fs.String("listen", ":8022", "listen address")
	target := fs.String("target", "127.0.0.1:22", "sshd address")
	_ = fs.Parse(args)
	var c counters
	mux := http.NewServeMux()
	mux.HandleFunc("/ssh", func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		tcp, err := net.DialTimeout("tcp", *target, 5*time.Second)
		if err != nil {
			c.Failures.Add(1)
			log.Printf("bridge: dial %s: %v", *target, err)
			closeWS(ws)
			return
		}
		pipeWSConn("bridge "+r.RemoteAddr, ws, tcp, &c)
	})
	mux.HandleFunc("/stats", serveStats(&c, nil))
	log.Printf("bridge: listening on %s, target %s", *listen, *target)
	log.Fatal(http.ListenAndServe(*listen, mux))
}

type relay struct {
	token      []byte
	wsTarget   string
	bridgeStat string
	ns         string
	selector   string
	port       int
	rest       *rest.Config
	kube       kubernetes.Interface
	ws, pf     counters
}

func (rl *relay) authorized(r *http.Request) bool {
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	return len(rl.token) > 0 && subtle.ConstantTimeCompare([]byte(got), rl.token) == 1
}

func (rl *relay) serveWS(w http.ResponseWriter, r *http.Request) {
	if !rl.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	down, _, err := dialer.DialContext(r.Context(), rl.wsTarget, http.Header{"X-Kubetty-Project": {"poc-sshd"}})
	if err != nil {
		rl.ws.Failures.Add(1)
		log.Printf("relay ws: dial %s: %v", rl.wsTarget, err)
		http.Error(w, "bridge unreachable", http.StatusBadGateway)
		return
	}
	up, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		_ = down.Close()
		return
	}
	pipeWSWS("relay ws "+r.RemoteAddr, up, down, &rl.ws)
}

type pfStream struct {
	httpstream.Stream
	conn httpstream.Connection
}

func (s pfStream) Close() error {
	_ = s.Reset()
	return s.conn.Close()
}

func (rl *relay) dialPortForward(ctx context.Context) (io.ReadWriteCloser, error) {
	pods, err := rl.kube.CoreV1().Pods(rl.ns).List(ctx, metav1.ListOptions{LabelSelector: rl.selector, FieldSelector: "status.phase=Running"})
	if err != nil {
		return nil, err
	}
	if len(pods.Items) == 0 {
		return nil, errors.New("no running pod")
	}
	transport, up, err := spdy.RoundTripperFor(rl.rest)
	if err != nil {
		return nil, err
	}
	u := rl.kube.CoreV1().RESTClient().Post().Resource("pods").Namespace(rl.ns).Name(pods.Items[0].Name).SubResource("portforward").URL()
	conn, _, err := spdy.NewDialer(up, &http.Client{Transport: transport}, http.MethodPost, u).Dial(portforward.PortForwardProtocolV1Name)
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	h.Set(corev1.StreamType, corev1.StreamTypeError)
	h.Set(corev1.PortHeader, strconv.Itoa(rl.port))
	h.Set(corev1.PortForwardRequestIDHeader, "0")
	errStream, err := conn.CreateStream(h)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = errStream.Close()
	go func() {
		if b, _ := io.ReadAll(errStream); len(b) > 0 {
			log.Printf("relay pf: kubelet error stream: %s", b)
		}
	}()
	h.Set(corev1.StreamType, corev1.StreamTypeData)
	data, err := conn.CreateStream(h)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return pfStream{Stream: data, conn: conn}, nil
}

func (rl *relay) servePF(w http.ResponseWriter, r *http.Request) {
	if !rl.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	stream, err := rl.dialPortForward(r.Context())
	if err != nil {
		rl.pf.Failures.Add(1)
		log.Printf("relay pf: %v", err)
		http.Error(w, "portforward failed", http.StatusBadGateway)
		return
	}
	up, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		_ = stream.Close()
		return
	}
	pipeWSConn("relay pf "+r.RemoteAddr, up, stream, &rl.pf)
}

func (rl *relay) bridgeStats() map[string]any {
	out := map[string]any{"pf": rl.pf.snapshot(), "ws": rl.ws.snapshot()}
	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(rl.bridgeStat)
	if err != nil {
		out["bridge_error"] = err.Error()
		return out
	}
	defer func() { _ = resp.Body.Close() }()
	var b map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&b); err == nil {
		out["bridge"] = b
	}
	return out
}

func runRelay(args []string) {
	fs := flag.NewFlagSet("relay", flag.ExitOnError)
	rl := &relay{}
	listen := fs.String("listen", ":8080", "listen address")
	tokenFile := fs.String("token-file", "", "file holding the bearer token clients must send")
	fs.StringVar(&rl.wsTarget, "ws-target", "", "bridge WebSocket URL")
	fs.StringVar(&rl.bridgeStat, "bridge-stats", "", "bridge /stats URL")
	fs.StringVar(&rl.ns, "namespace", "", "namespace of the project pod")
	fs.StringVar(&rl.selector, "selector", "", "label selector of the project pod")
	fs.IntVar(&rl.port, "port", 22, "sshd port for pods/portforward")
	_ = fs.Parse(args)
	tok, err := os.ReadFile(*tokenFile)
	if err != nil {
		log.Fatalf("relay: token: %v", err)
	}
	rl.token = []byte(strings.TrimSpace(string(tok)))
	if rl.rest, err = rest.InClusterConfig(); err != nil {
		log.Fatalf("relay: in-cluster config: %v", err)
	}
	if rl.kube, err = kubernetes.NewForConfig(rl.rest); err != nil {
		log.Fatalf("relay: client: %v", err)
	}
	var none counters
	mux := http.NewServeMux()
	mux.HandleFunc("/ssh/ws", rl.serveWS)
	mux.HandleFunc("/ssh/pf", rl.servePF)
	mux.HandleFunc("/stats", serveStats(&none, rl.bridgeStats))
	log.Printf("relay: listening on %s", *listen)
	log.Fatal(http.ListenAndServe(*listen, mux))
}

func runProxy(args []string) {
	fs := flag.NewFlagSet("proxy", flag.ExitOnError)
	url := fs.String("url", "", "relay WebSocket URL")
	tokenFile := fs.String("token-file", "", "file holding the bearer token")
	_ = fs.Parse(args)
	h := http.Header{}
	if *tokenFile != "" {
		tok, err := os.ReadFile(*tokenFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ssh-proxy: token: %v\n", err)
			os.Exit(1)
		}
		h.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	ws, resp, err := dialer.Dial(*url, h)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		fmt.Fprintf(os.Stderr, "ssh-proxy: dial %s: %v (http %d)\n", *url, err, status)
		os.Exit(1)
	}
	done := make(chan struct{})
	go keepalive(ws, done)
	var n atomic.Int64
	fromWS := make(chan error, 1)
	fromStdin := make(chan error, 1)
	go func() { fromWS <- wsToWriter(ws, os.Stdout, &n) }()
	go func() { fromStdin <- readerToWS(os.Stdin, ws, &n) }()
	select {
	case <-fromWS:
	case <-fromStdin:
		closeWS(ws)
		select {
		case <-fromWS:
		case <-time.After(2 * time.Second):
		}
	}
	close(done)
	_ = ws.Close()
}
