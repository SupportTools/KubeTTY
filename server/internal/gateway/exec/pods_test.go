package exec

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

const (
	testNamespace = "kubetty-projects-dev"
	testSelector  = "app.kubernetes.io/name=kubetty,app.kubernetes.io/instance=alpha"
)

func projectPod(name, project string, phase corev1.PodPhase, ready bool) *corev1.Pod {
	readyStatus := corev1.ConditionFalse
	if ready {
		readyStatus = corev1.ConditionTrue
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: testNamespace,
			Labels: map[string]string{
				"app.kubernetes.io/name":     "kubetty",
				"app.kubernetes.io/instance": project,
			},
		},
		Status: corev1.PodStatus{
			Phase:      phase,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: readyStatus}},
		},
	}
}

func terminating(pod *corev1.Pod) *corev1.Pod {
	now := metav1.Now()
	pod.DeletionTimestamp = &now
	pod.Finalizers = []string{"test"}
	return pod
}

func TestFindReadyPod(t *testing.T) {
	tests := []struct {
		name    string
		pods    []runtime.Object
		want    string
		wantErr error
	}{
		{
			name:    "no pods",
			wantErr: ErrNoReadyPod,
		},
		{
			name:    "running but not ready",
			pods:    []runtime.Object{projectPod("alpha-1", "alpha", corev1.PodRunning, false)},
			wantErr: ErrNoReadyPod,
		},
		{
			name:    "pending",
			pods:    []runtime.Object{projectPod("alpha-1", "alpha", corev1.PodPending, false)},
			wantErr: ErrNoReadyPod,
		},
		{
			name:    "ready but terminating",
			pods:    []runtime.Object{terminating(projectPod("alpha-1", "alpha", corev1.PodRunning, true))},
			wantErr: ErrNoReadyPod,
		},
		{
			name:    "only another project is ready",
			pods:    []runtime.Object{projectPod("beta-1", "beta", corev1.PodRunning, true)},
			wantErr: ErrNoReadyPod,
		},
		{
			name: "ready pod",
			pods: []runtime.Object{projectPod("alpha-1", "alpha", corev1.PodRunning, true)},
			want: "alpha-1",
		},
		{
			name: "skips the old pod during a rollout",
			pods: []runtime.Object{
				terminating(projectPod("alpha-old", "alpha", corev1.PodRunning, true)),
				projectPod("alpha-new", "alpha", corev1.PodRunning, true),
			},
			want: "alpha-new",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := fake.NewClientset(tt.pods...)
			got, err := FindReadyPod(context.Background(), client, testNamespace, testSelector)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("pod = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestExecRelayNoReadyPodKeepsRelayOpen(t *testing.T) {
	r := NewExecRelay(&rest.Config{Host: "http://127.0.0.1:1"}, RelayConfig{
		Namespace:   testNamespace,
		PodSelector: testSelector,
		Container:   "kubetty",
	})
	r.podClient = fake.NewClientset(projectPod("alpha-1", "alpha", corev1.PodRunning, false))

	err := r.ensureSession(context.Background())
	if !errors.Is(err, ErrNoReadyPod) {
		t.Fatalf("ensureSession error = %v, want ErrNoReadyPod", err)
	}
	if got := r.Status(); got != RelayStatusIdle {
		t.Errorf("status = %v, want %v so the next connect retries", got, RelayStatusIdle)
	}
}
