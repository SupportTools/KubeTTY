package gwssh

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/transport/spdy"
	utilexec "k8s.io/client-go/util/exec"
)

type Target struct {
	Namespace string
	Selector  string
	Container string
}

type kube struct {
	cfg      *rest.Config
	client   kubernetes.Interface
	target   Target
	protocol string

	mu       sync.Mutex
	pod      string
	podUntil time.Time
}

const podCacheTTL = 10 * time.Second

func newKube(cfg *rest.Config, target Target, protocol string) (*kube, error) {
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &kube{cfg: cfg, client: client, target: target, protocol: protocol}, nil
}

func (k *kube) findPod(ctx context.Context) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.pod != "" && time.Now().Before(k.podUntil) {
		return k.pod, nil
	}
	pods, err := k.client.CoreV1().Pods(k.target.Namespace).List(ctx, metav1.ListOptions{LabelSelector: k.target.Selector})
	if err != nil {
		return "", fmt.Errorf("list pods: %w", err)
	}
	var best *corev1.Pod
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.DeletionTimestamp != nil || p.Status.Phase != corev1.PodRunning || !containerReady(p, k.target.Container) {
			continue
		}
		if best == nil || p.CreationTimestamp.After(best.CreationTimestamp.Time) {
			best = p
		}
	}
	if best == nil {
		return "", fmt.Errorf("no ready pod matches %q in %s", k.target.Selector, k.target.Namespace)
	}
	k.pod, k.podUntil = best.Name, time.Now().Add(podCacheTTL)
	return k.pod, nil
}

func (k *kube) forgetPod() {
	k.mu.Lock()
	k.pod = ""
	k.mu.Unlock()
}

func containerReady(p *corev1.Pod, name string) bool {
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Name == name {
			return cs.Ready
		}
	}
	return false
}

type execRequest struct {
	command []string
	stdin   io.Reader
	stdout  io.Writer
	stderr  io.Writer
	tty     bool
	sizes   remotecommand.TerminalSizeQueue
}

func (k *kube) exec(ctx context.Context, pod string, r execRequest) error {
	req := k.client.CoreV1().RESTClient().Post().
		Resource("pods").Namespace(k.target.Namespace).Name(pod).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: k.target.Container,
			Command:   r.command,
			Stdin:     true,
			Stdout:    true,
			Stderr:    !r.tty,
			TTY:       r.tty,
		}, scheme.ParameterCodec)

	spdyExec, err := remotecommand.NewSPDYExecutor(k.cfg, http.MethodPost, req.URL())
	if err != nil {
		return err
	}
	wsExec, err := remotecommand.NewWebSocketExecutor(k.cfg, http.MethodGet, req.URL().String())
	if err != nil {
		return err
	}
	var executor remotecommand.Executor
	switch k.protocol {
	case "spdy":
		executor = spdyExec
	case "ws":
		executor = wsExec
	default:
		if executor, err = remotecommand.NewFallbackExecutor(wsExec, spdyExec, upgradeFailed); err != nil {
			return err
		}
	}

	opts := remotecommand.StreamOptions{Stdin: r.stdin, Stdout: r.stdout, Tty: r.tty}
	if r.tty {
		opts.TerminalSizeQueue = r.sizes
	} else {
		opts.Stderr = r.stderr
	}
	return executor.StreamWithContext(ctx, opts)
}

func (k *kube) dialPortForward(pod string) (httpstream.Connection, error) {
	req := k.client.CoreV1().RESTClient().Post().
		Resource("pods").Namespace(k.target.Namespace).Name(pod).SubResource("portforward")

	transport, upgrader, err := spdy.RoundTripperFor(k.cfg)
	if err != nil {
		return nil, err
	}
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, req.URL())
	if k.protocol == "spdy" {
		conn, _, err := dialer.Dial(portforward.PortForwardProtocolV1Name)
		return conn, err
	}
	tunneling, err := portforward.NewSPDYOverWebsocketDialer(req.URL(), k.cfg)
	if err != nil {
		return nil, err
	}
	conn, _, err := portforward.NewFallbackDialer(tunneling, dialer, upgradeFailed).Dial(portforward.PortForwardProtocolV1Name)
	return conn, err
}

func upgradeFailed(err error) bool {
	return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
}

func exitStatus(err error) (uint32, bool) {
	if err == nil {
		return 0, true
	}
	var ee utilexec.ExitError
	if errors.As(err, &ee) && ee.Exited() {
		return uint32(ee.ExitStatus()), true
	}
	return 255, false
}
