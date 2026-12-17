// Package podselector keeps a label-selector-filtered view of the cluster's
// Pods in sync through a client-go SharedIndexInformer, mirroring the Python
// pod_selector module.
package podselector

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
)

// Selector watches Pods cluster-wide with a label selector through a
// client-go informer and reports the suitable ones. It is the Go replacement
// for the Python PodSelector: the informer's store replaces the hand-rolled
// uid-keyed map, and cache sync replaces the first-event ready flag.
type Selector struct {
	informer cache.SharedIndexInformer
	synced   chan struct{}
	log      *slog.Logger
}

// New builds a Selector. labels is serialized into a Kubernetes label
// selector (keys sorted, values via fmt.Sprint, pairs joined with commas) and
// applied to the Pods watch across all namespaces.
func New(cs kubernetes.Interface, labels map[string]any, log *slog.Logger) *Selector {
	serialized := serializeLabelSelector(labels)
	pods := cs.CoreV1().Pods(metav1.NamespaceAll)

	// Same ListWatch shape as cache.NewFilteredListWatchFromClient does
	// internally (label selector on List and Watch), but built on the typed
	// clientset instead of the raw REST client: the fake clientset's
	// RESTClient() is nil, and the typed client works for both real and fake
	// clientsets.
	lw := &cache.ListWatch{
		ListFunc: func(options metav1.ListOptions) (runtime.Object, error) {
			options.LabelSelector = serialized
			return pods.List(context.TODO(), options)
		},
		WatchFunc: func(options metav1.ListOptions) (watch.Interface, error) {
			options.LabelSelector = serialized
			return pods.Watch(context.TODO(), options)
		},
	}

	// resyncPeriod 0: a pure watch without periodic resyncs, like the Python
	// hand-rolled watch loop.
	informer := cache.NewSharedIndexInformer(lw, &corev1.Pod{}, 0, cache.Indexers{})

	return &Selector{
		informer: informer,
		synced:   make(chan struct{}),
		log:      log,
	}
}

// Start launches the informer in the background; it does not block. The
// informer stops when ctx is cancelled. A background goroutine closes the
// synced channel once the initial cache sync completes.
func (s *Selector) Start(ctx context.Context) {
	s.log.Info("Starting Pods subscription")
	s.log.Info("Subscribing to Pods from all namespaces")

	go s.informer.Run(ctx.Done())

	go func() {
		cache.WaitForCacheSync(ctx.Done(), s.informer.HasSynced)
		close(s.synced)
	}()
}

// WaitReady waits until the informer's cache has synced or timeout elapses,
// whichever comes first; on timeout it proceeds anyway, mirroring the Python
// Event.wait(timeout). Unlike Python, an empty cluster syncs immediately
// instead of waiting out the full timeout (spec deviation #1).
func (s *Selector) WaitReady(timeout time.Duration) {
	select {
	case <-s.synced:
	case <-time.After(timeout):
	}
}

// SuitablePods returns the Pods passing the suitable filter (Running phase,
// non-empty labels, no deletionTimestamp, at least one container with a memory
// limit), sorted by (namespace, name).
func (s *Selector) SuitablePods() []*corev1.Pod {
	s.log.Debug("Iterating through remembered pods")

	objects := s.informer.GetStore().List()

	suitable := make([]*corev1.Pod, 0, len(objects))
	for _, obj := range objects {
		pod, ok := obj.(*corev1.Pod)
		if !ok {
			continue
		}

		s.log.Debug("Checking pod", "pod", pod.Namespace+"/"+pod.Name)

		if s.isSuitable(pod) {
			suitable = append(suitable, pod)
		}
	}

	slices.SortFunc(suitable, func(a, b *corev1.Pod) int {
		if c := cmp.Compare(a.Namespace, b.Namespace); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})

	return suitable
}

// isSuitable reports whether the Pod passes the kube-viktor filter: non-empty
// labels, Running phase, no deletionTimestamp, and at least one container with
// a memory limit. The deletionTimestamp check has no Python counterpart: the
// Python selector kept re-processing terminating Pods (their phase stays
// Running), so every loop iteration re-sent evictions for them.
func (s *Selector) isSuitable(pod *corev1.Pod) bool {
	s.log.Debug("Checking if Pod labels are empty")
	if len(pod.Labels) == 0 {
		return false
	}

	s.log.Debug("Checking if Pod is running")
	if pod.Status.Phase != corev1.PodRunning {
		return false
	}

	s.log.Debug("Checking if Pod is being deleted")
	if !pod.DeletionTimestamp.IsZero() {
		return false
	}

	s.log.Debug("Checking if Pod has memory limits")
	for _, container := range pod.Spec.Containers {
		if _, ok := container.Resources.Limits[corev1.ResourceMemory]; ok {
			return true
		}
	}

	return false
}

// serializeLabelSelector renders labels as a Kubernetes label selector: keys
// sorted, values via fmt.Sprint, pairs as k=v joined with commas. An empty
// (or nil) map serializes to the empty string.
func serializeLabelSelector(labels map[string]any) string {
	if len(labels) == 0 {
		return ""
	}

	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	slices.Sort(keys)

	pairs := make([]string, 0, len(keys))
	for _, key := range keys {
		pairs = append(pairs, key+"="+fmt.Sprint(labels[key]))
	}

	return strings.Join(pairs, ",")
}
