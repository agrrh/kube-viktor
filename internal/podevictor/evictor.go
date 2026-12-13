// Package podevictor performs the configured action (log, evict or delete)
// for Pods selected by the controller, mirroring the Python pod_evictor
// module.
package podevictor

import (
	"context"
	"fmt"
	"log/slog"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// AnnotationActionKey overrides the configured default action for a single
// Pod. An empty or missing annotation falls back to the default; an unknown
// value is logged and ignored.
const AnnotationActionKey = "kube-viktor.agrrh.com/handle-action"

// possibleActions are the actions the evictor knows how to perform.
var possibleActions = []string{"log", "evict", "delete"}

// EvictionCreator creates an Eviction for a Pod.
type EvictionCreator interface {
	CreateEviction(ctx context.Context, namespace, name string) error
}

// PodDeleter deletes a Pod.
type PodDeleter interface {
	DeletePod(ctx context.Context, namespace, name string) error
}

// Evictor performs the action selected for a Pod: the handle-action
// annotation if it carries a valid value, otherwise the configured default.
type Evictor struct {
	defaultAction string
	evictions     EvictionCreator
	pods          PodDeleter
	log           *slog.Logger
}

// New builds an Evictor. defaultAction must be one of "log", "evict",
// "delete"; anything else is an error (the Go replacement for the Python
// constructor's TypeError).
func New(defaultAction string, evictions EvictionCreator, pods PodDeleter, log *slog.Logger) (*Evictor, error) {
	if !isValidAction(defaultAction) {
		return nil, fmt.Errorf("action must be one of %v, got %q instead", possibleActions, defaultAction)
	}

	return &Evictor{
		defaultAction: defaultAction,
		evictions:     evictions,
		pods:          pods,
		log:           log,
	}, nil
}

// NewFromClientset builds an Evictor backed by a real Kubernetes clientset.
func NewFromClientset(cs kubernetes.Interface, defaultAction string, log *slog.Logger) (*Evictor, error) {
	return New(defaultAction, clientsetEvictions{cs: cs}, clientsetPods{cs: cs}, log)
}

// isValidAction reports whether action is one of the supported ones.
func isValidAction(action string) bool {
	for _, known := range possibleActions {
		if action == known {
			return true
		}
	}
	return false
}

// selectAction picks the action for the Pod: the handle-action annotation if
// it is a valid action, otherwise the configured default. An empty or missing
// annotation silently means the default; an unknown value is logged as an
// error and ignored, mirroring the Python original.
func (e *Evictor) selectAction(pod *corev1.Pod) string {
	override := pod.Annotations[AnnotationActionKey]
	if override == "" {
		return e.defaultAction
	}

	if !isValidAction(override) {
		e.log.Error(fmt.Sprintf("Not overriding handle action, value unknown: %q", override))
		return e.defaultAction
	}

	e.log.Info(fmt.Sprintf("Annotation overrides handle action, %q becomes %q", e.defaultAction, override))
	return override
}

// Handle performs the action selected for the Pod. API errors are logged and
// swallowed, never returned or raised: the controller loop must survive a
// rejected eviction (e.g. a PodDisruptionBudget Conflict) or a vanished Pod.
func (e *Evictor) Handle(ctx context.Context, pod *corev1.Pod) {
	action := e.selectAction(pod)
	ref := fmt.Sprintf("%s/%s", pod.Namespace, pod.Name)

	switch action {
	case "log":
		e.log.Warn(fmt.Sprintf("Performing LOG action: %s", ref))

	case "evict":
		e.log.Warn(fmt.Sprintf("Performing EVICT action: %s", ref))
		if err := e.evictions.CreateEviction(ctx, pod.Namespace, pod.Name); err != nil {
			e.log.Error(fmt.Sprintf("Failed to create eviction for Pod %s", ref), "error", err)
		}

	case "delete":
		e.log.Warn(fmt.Sprintf("Performing DELETE action: %s", ref))
		if err := e.pods.DeletePod(ctx, pod.Namespace, pod.Name); err != nil {
			e.log.Error(fmt.Sprintf("Failed to delete Pod %s", ref), "error", err)
		}
	}
}

// clientsetEvictions creates Evictions through a kubernetes.Interface.
type clientsetEvictions struct {
	cs kubernetes.Interface
}

func (c clientsetEvictions) CreateEviction(ctx context.Context, namespace, name string) error {
	eviction := &policyv1.Eviction{
		// TypeMeta is set explicitly so the serialized body carries
		// kind/apiVersion: the fake tracker does not require it, but the API
		// server needs it to deserialize the Eviction.
		TypeMeta: metav1.TypeMeta{
			Kind:       "Eviction",
			APIVersion: "policy/v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
	}

	// Evictions are a pods subresource: client-go exposes them through
	// Evict (POST .../pods/<name>/eviction), not a top-level Create.
	return c.cs.PolicyV1().Evictions(namespace).Evict(ctx, eviction)
}

// clientsetPods deletes Pods through a kubernetes.Interface.
type clientsetPods struct {
	cs kubernetes.Interface
}

func (c clientsetPods) DeletePod(ctx context.Context, namespace, name string) error {
	// No explicit options: the default grace period applies, like in Python.
	return c.cs.CoreV1().Pods(namespace).Delete(ctx, name, metav1.DeleteOptions{})
}
