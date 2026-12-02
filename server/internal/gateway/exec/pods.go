package exec

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// ErrNoReadyPod means no pod matching the selector is Running and Ready.
var ErrNoReadyPod = errors.New("no running and ready pod")

// FindReadyPod returns the name of a Running, Ready, not terminating pod that matches selector.
func FindReadyPod(ctx context.Context, client kubernetes.Interface, namespace, selector string) (string, error) {
	pods, err := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return "", fmt.Errorf("list pods %q in namespace %s: %w", selector, namespace, err)
	}
	for i := range pods.Items {
		if podServing(&pods.Items[i]) {
			return pods.Items[i].Name, nil
		}
	}
	return "", fmt.Errorf("%w for %q in namespace %s", ErrNoReadyPod, selector, namespace)
}

func podServing(pod *corev1.Pod) bool {
	if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodReady {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return false
}
