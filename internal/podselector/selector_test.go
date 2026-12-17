package podselector

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testLogger returns a logger discarding all output; the podselector tests do
// not assert on log lines, only on behavior.
func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// makePod builds a fully suitable Running Pod with the app=x label and a
// 100Mi memory limit, mirroring tests/helpers.py's make_pod defaults. Tests
// tweak the returned Pod to create unsuitable variants.
func makePod(name, namespace string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels:    map[string]string{"app": "x"},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "main",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceMemory: resource.MustParse("100Mi"),
						},
					},
				},
			},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

// startSelector starts the informer with a cancellable context and makes sure
// the context is cancelled when the test finishes.
func startSelector(t *testing.T, s *Selector) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.Start(ctx)
}

// newTestSelector builds a Selector watching Pods with the app=x label.
func newTestSelector(cs kubernetes.Interface) *Selector {
	return New(cs, map[string]any{"app": "x"}, testLogger())
}

func TestSerializeLabelSelector(t *testing.T) {
	cases := []struct {
		name   string
		labels map[string]any
		want   string
	}{
		{
			name:   "sorted keys joined with commas",
			labels: map[string]any{"tier": "db", "kube-viktor.agrrh.com/enabled": "true"},
			want:   "kube-viktor.agrrh.com/enabled=true,tier=db",
		},
		{
			name:   "empty map serializes to empty string",
			labels: map[string]any{},
			want:   "",
		},
		{
			name:   "non-string value via fmt.Sprint",
			labels: map[string]any{"app": 1},
			want:   "app=1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, serializeLabelSelector(tc.labels))
		})
	}
}

func TestOnlyFullySuitablePods(t *testing.T) {
	ok := makePod("ok", "default")

	noLabels := makePod("no-labels", "default")
	noLabels.Labels = nil // real Pods without labels carry nil, not an empty map

	succeeded := makePod("succeeded", "default")
	succeeded.Status.Phase = corev1.PodSucceeded

	noLimits := makePod("no-limits", "default")
	noLimits.Spec.Containers[0].Resources.Limits = corev1.ResourceList{}

	cpuOnly := makePod("cpu-only", "default")
	cpuOnly.Spec.Containers[0].Resources.Limits = corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("2"),
	}

	noContainers := makePod("no-containers", "default")
	noContainers.Spec.Containers = nil

	cs := fake.NewClientset(ok, noLabels, succeeded, noLimits, cpuOnly, noContainers)
	selector := newTestSelector(cs)
	startSelector(t, selector)
	selector.WaitReady(5 * time.Second)

	require.Eventually(t, func() bool {
		pods := selector.SuitablePods()
		if len(pods) != 1 {
			return false
		}
		return pods[0].Name == "ok"
	}, 5*time.Second, 50*time.Millisecond, "only the fully suitable Pod 'ok' should be reported")
}

func TestTerminatingPodNotSuitable(t *testing.T) {
	ok := makePod("ok", "default")

	// A Pod that already received an eviction/delete keeps phase Running
	// until termination completes, but carries a deletionTimestamp: the
	// controller must not act on it again.
	terminating := makePod("terminating", "default")
	now := metav1.Now()
	terminating.DeletionTimestamp = &now

	cs := fake.NewClientset(ok, terminating)
	selector := newTestSelector(cs)
	startSelector(t, selector)
	selector.WaitReady(5 * time.Second)

	require.Eventually(t, func() bool {
		pods := selector.SuitablePods()
		if len(pods) != 1 {
			return false
		}
		return pods[0].Name == "ok"
	}, 5*time.Second, 50*time.Millisecond, "a terminating Pod must not be reported as suitable")
}

func TestMemoryLimitsOnAnyContainer(t *testing.T) {
	pod := makePod("ok", "default")
	pod.Spec.Containers = []corev1.Container{
		{
			Name:      "sidecar",
			Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{}},
		},
		{
			Name: "main",
			Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					corev1.ResourceMemory: resource.MustParse("64Mi"),
				},
			},
		},
	}

	cs := fake.NewClientset(pod)
	selector := newTestSelector(cs)
	startSelector(t, selector)
	selector.WaitReady(5 * time.Second)

	require.Eventually(t, func() bool {
		pods := selector.SuitablePods()
		if len(pods) != 1 {
			return false
		}
		return pods[0].Name == "ok"
	}, 5*time.Second, 50*time.Millisecond, "a Pod is suitable if any container has memory limits")
}

func TestDeletedPodForgotten(t *testing.T) {
	pod := makePod("ok", "default")
	cs := fake.NewClientset(pod)
	selector := newTestSelector(cs)
	startSelector(t, selector)
	selector.WaitReady(5 * time.Second)

	require.Eventually(t, func() bool {
		return len(selector.SuitablePods()) == 1
	}, 5*time.Second, 50*time.Millisecond, "Pod should be visible after sync")

	err := cs.CoreV1().Pods("default").Delete(context.Background(), "ok", metav1.DeleteOptions{})
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return len(selector.SuitablePods()) == 0
	}, 5*time.Second, 50*time.Millisecond, "deleted Pod should disappear from the store")
}

func TestModifiedPodReevaluated(t *testing.T) {
	pod := makePod("ok", "default")
	cs := fake.NewClientset(pod)
	selector := newTestSelector(cs)
	startSelector(t, selector)
	selector.WaitReady(5 * time.Second)

	require.Eventually(t, func() bool {
		return len(selector.SuitablePods()) == 1
	}, 5*time.Second, 50*time.Millisecond, "Running Pod should be visible")

	ctx := context.Background()
	current, err := cs.CoreV1().Pods("default").Get(ctx, "ok", metav1.GetOptions{})
	require.NoError(t, err)
	current.Status.Phase = corev1.PodSucceeded
	_, err = cs.CoreV1().Pods("default").Update(ctx, current, metav1.UpdateOptions{})
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return len(selector.SuitablePods()) == 0
	}, 5*time.Second, 50*time.Millisecond, "non-Running Pod should be reevaluated out of the suitable set")
}

func TestWaitReadyReturnsAfterSync(t *testing.T) {
	t.Run("with pods", func(t *testing.T) {
		cs := fake.NewClientset(makePod("ok", "default"))
		selector := newTestSelector(cs)
		startSelector(t, selector)

		start := time.Now()
		selector.WaitReady(2 * time.Second)
		assert.Less(t, time.Since(start), time.Second, "WaitReady should return on sync, not on timeout")
	})

	t.Run("empty fake", func(t *testing.T) {
		// Spec deviation #1: zero Pods must not wait for the full timeout —
		// cache sync succeeds with an empty list, unlike the Python version
		// whose ready event only fires on the first ADDED/MODIFIED.
		cs := fake.NewClientset()
		selector := newTestSelector(cs)
		startSelector(t, selector)

		start := time.Now()
		selector.WaitReady(2 * time.Second)
		assert.Less(t, time.Since(start), time.Second, "zero Pods must not wait for the full timeout")
	})
}

func TestSuitablePodsSorted(t *testing.T) {
	// Created in an order that is the reverse of the expected sorted result.
	betaZ := makePod("z", "beta")
	alphaZ := makePod("z", "alpha")
	alphaA := makePod("a", "alpha")

	cs := fake.NewClientset(betaZ, alphaZ, alphaA)
	selector := newTestSelector(cs)
	startSelector(t, selector)
	selector.WaitReady(5 * time.Second)

	require.Eventually(t, func() bool {
		pods := selector.SuitablePods()
		if len(pods) != 3 {
			return false
		}

		got := make([]string, len(pods))
		for i, pod := range pods {
			got[i] = pod.Namespace + "/" + pod.Name
		}
		return slices.Equal(got, []string{"alpha/a", "alpha/z", "beta/z"})
	}, 5*time.Second, 50*time.Millisecond, "SuitablePods should be sorted by (namespace, name)")
}
