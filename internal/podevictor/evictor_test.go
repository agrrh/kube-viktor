package podevictor

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	clientgotesting "k8s.io/client-go/testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// makePod builds a minimal Pod for evictor tests. annotations may be nil,
// like real Pods without annotations.
func makePod(name, ns string, annotations map[string]string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   ns,
			Annotations: annotations,
		},
	}
}

// podWithAction builds a Pod carrying the handle-action annotation.
func podWithAction(action string) *corev1.Pod {
	return makePod("payload-abc", "prod", map[string]string{AnnotationActionKey: action})
}

// testLogger returns a logger writing to a buffer plus the buffer itself, so
// tests can assert on logged messages.
func testLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, nil)), &buf
}

// recordingEvictions records CreateEviction calls instead of talking to a
// cluster, mirroring the Python tests' FakeKubeApi.
type recordingEvictions struct {
	calls []string // "namespace/name" per call
}

func (r *recordingEvictions) CreateEviction(_ context.Context, namespace, name string) error {
	r.calls = append(r.calls, namespace+"/"+name)
	return nil
}

// recordingDeletions records DeletePod calls instead of talking to a cluster.
type recordingDeletions struct {
	calls []string // "namespace/name" per call
}

func (r *recordingDeletions) DeletePod(_ context.Context, namespace, name string) error {
	r.calls = append(r.calls, namespace+"/"+name)
	return nil
}

// failingEvictions always fails with the configured error.
type failingEvictions struct {
	err error
}

func (f *failingEvictions) CreateEviction(context.Context, string, string) error {
	return f.err
}

// failingDeletions always fails with the configured error.
type failingDeletions struct {
	err error
}

func (f *failingDeletions) DeletePod(context.Context, string, string) error {
	return f.err
}

func TestDefaultActionWithoutAnnotations(t *testing.T) {
	// Real Pods without annotations carry annotations=nil, which must not crash.
	evictions := &recordingEvictions{}
	deletions := &recordingDeletions{}
	log, _ := testLogger()
	evictor, err := New("evict", evictions, deletions, log)
	require.NoError(t, err)

	evictor.Handle(context.Background(), makePod("payload-abc", "prod", nil))

	assert.Equal(t, []string{"prod/payload-abc"}, evictions.calls)
	assert.Empty(t, deletions.calls)
}

func TestInvalidDefaultActionRejected(t *testing.T) {
	log, _ := testLogger()
	evictor, err := New("explode", &recordingEvictions{}, &recordingDeletions{}, log)
	require.Error(t, err)
	assert.Nil(t, evictor)

	message := err.Error()
	assert.Contains(t, message, "explode")
	assert.Contains(t, message, "log")
	assert.Contains(t, message, "evict")
	assert.Contains(t, message, "delete")
}

func TestLogActionTouchesNothing(t *testing.T) {
	evictions := &recordingEvictions{}
	deletions := &recordingDeletions{}
	log, buf := testLogger()
	evictor, err := New("log", evictions, deletions, log)
	require.NoError(t, err)

	evictor.Handle(context.Background(), makePod("payload-abc", "prod", nil))

	assert.Empty(t, evictions.calls)
	assert.Empty(t, deletions.calls)
	assert.Contains(t, buf.String(), "Performing LOG action")
	assert.Contains(t, buf.String(), "prod/payload-abc")
}

func TestEvictActionCreatesEviction(t *testing.T) {
	evictions := &recordingEvictions{}
	deletions := &recordingDeletions{}
	log, _ := testLogger()
	evictor, err := New("evict", evictions, deletions, log)
	require.NoError(t, err)

	evictor.Handle(context.Background(), makePod("payload-abc", "prod", nil))

	assert.Equal(t, []string{"prod/payload-abc"}, evictions.calls)
	assert.Empty(t, deletions.calls)
}

func TestDeleteActionDeletesPod(t *testing.T) {
	evictions := &recordingEvictions{}
	deletions := &recordingDeletions{}
	log, _ := testLogger()
	evictor, err := New("log", evictions, deletions, log)
	require.NoError(t, err)

	evictor.Handle(context.Background(), podWithAction("delete"))

	assert.Equal(t, []string{"prod/payload-abc"}, deletions.calls)
	assert.Empty(t, evictions.calls)
}

func TestAnnotationOverridesDefault(t *testing.T) {
	evictions := &recordingEvictions{}
	deletions := &recordingDeletions{}
	log, _ := testLogger()
	evictor, err := New("log", evictions, deletions, log)
	require.NoError(t, err)

	evictor.Handle(context.Background(), podWithAction("evict"))

	assert.Equal(t, []string{"prod/payload-abc"}, evictions.calls)
	assert.Empty(t, deletions.calls)
}

func TestUnknownAnnotationFallsBackToDefault(t *testing.T) {
	cases := []struct {
		name   string
		action string
	}{
		{name: "unknown", action: "explode"},
		// Strict comparison: a whitespace-prefixed value is NOT "evict".
		{name: "whitespace-prefixed", action: " evict"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			evictions := &recordingEvictions{}
			deletions := &recordingDeletions{}
			log, buf := testLogger()
			evictor, err := New("evict", evictions, deletions, log)
			require.NoError(t, err)

			evictor.Handle(context.Background(), podWithAction(tc.action))

			// Fell back to the default "evict" instead of doing nothing or raising.
			assert.Equal(t, []string{"prod/payload-abc"}, evictions.calls)
			assert.Empty(t, deletions.calls)
			assert.Contains(t, buf.String(), "Not overriding handle action")
			assert.Contains(t, buf.String(), "level=ERROR")
		})
	}
}

func TestEmptyAnnotationFallsBackToDefault(t *testing.T) {
	evictions := &recordingEvictions{}
	deletions := &recordingDeletions{}
	log, buf := testLogger()
	evictor, err := New("delete", evictions, deletions, log)
	require.NoError(t, err)

	evictor.Handle(context.Background(), podWithAction(""))

	assert.Equal(t, []string{"prod/payload-abc"}, deletions.calls)
	assert.Empty(t, evictions.calls)
	// An empty annotation is the default, not an unknown value: no error log.
	assert.NotContains(t, buf.String(), "Not overriding handle action")
}

func TestAPIErrorsLoggedNotRaised(t *testing.T) {
	t.Run("eviction conflict is logged", func(t *testing.T) {
		log, buf := testLogger()
		evictor, err := New("evict",
			&failingEvictions{err: errors.New(`Evictions.policy/v1 "payload-abc" is forbidden: Conflict`)},
			&recordingDeletions{}, log)
		require.NoError(t, err)

		require.NotPanics(t, func() {
			evictor.Handle(context.Background(), makePod("payload-abc", "prod", nil))
		})

		assert.Contains(t, buf.String(), "Conflict")
		assert.Contains(t, buf.String(), "level=ERROR")
	})

	t.Run("delete not found is logged", func(t *testing.T) {
		log, buf := testLogger()
		evictor, err := New("delete",
			&recordingEvictions{},
			&failingDeletions{err: errors.New(`pods "payload-abc" not found: Not Found`)}, log)
		require.NoError(t, err)

		require.NotPanics(t, func() {
			evictor.Handle(context.Background(), makePod("payload-abc", "prod", nil))
		})

		assert.Contains(t, buf.String(), "Not Found")
		assert.Contains(t, buf.String(), "level=ERROR")
	})
}

func TestValidDefaultActionsAccepted(t *testing.T) {
	log, _ := testLogger()

	for _, action := range []string{"log", "evict", "delete"} {
		t.Run(action, func(t *testing.T) {
			evictor, err := New(action, &recordingEvictions{}, &recordingDeletions{}, log)
			require.NoError(t, err)
			require.NotNil(t, evictor)
		})
	}
}

// TestClientsetAdapter checks the NewFromClientset wiring against the fake
// clientset: evictions are created with the Pod's metadata, deletes go to the
// right Pod, and the default action is validated the same way as in New.
func TestClientsetAdapter(t *testing.T) {
	t.Run("eviction is created with pod metadata", func(t *testing.T) {
		// Seed the Pod: the fake's subresource-create branch GETs the parent
		// Pod, so without it the eviction fails with NotFound and the test
		// would silently pass on the error path.
		pod := makePod("payload-abc", "prod", nil)
		cs := fake.NewSimpleClientset(pod)
		log, buf := testLogger()
		evictor, err := NewFromClientset(cs, "evict", log)
		require.NoError(t, err)

		evictor.Handle(context.Background(), pod)

		// The eviction must succeed: no error may be logged.
		assert.NotContains(t, buf.String(), "Failed to create eviction")

		// Evictions go through the pods/eviction subresource, so the fake
		// records a create action rather than storing a trackable Eviction.
		actions := cs.Actions()
		require.Len(t, actions, 1)
		createAction, ok := actions[0].(clientgotesting.CreateAction)
		require.True(t, ok, "expected a create action, got %T", actions[0])
		assert.Equal(t, "create", createAction.GetVerb())
		assert.Equal(t, "eviction", createAction.GetSubresource())
		assert.Equal(t, "prod", createAction.GetNamespace())

		eviction, ok := createAction.GetObject().(*policyv1.Eviction)
		require.True(t, ok, "expected a *policyv1.Eviction, got %T", createAction.GetObject())
		assert.Equal(t, "payload-abc", eviction.Name)
		assert.Equal(t, "prod", eviction.Namespace)
		// TypeMeta must be set explicitly so the API server can deserialize
		// the Eviction body (the fake tracker does not require it).
		assert.Equal(t, "Eviction", eviction.TypeMeta.Kind)
		assert.Equal(t, "policy/v1", eviction.TypeMeta.APIVersion)
	})

	t.Run("pod is deleted through the clientset", func(t *testing.T) {
		pod := makePod("payload-abc", "prod", nil)
		cs := fake.NewSimpleClientset(pod)
		log, _ := testLogger()
		evictor, err := NewFromClientset(cs, "delete", log)
		require.NoError(t, err)

		evictor.Handle(context.Background(), pod)

		_, err = cs.CoreV1().Pods("prod").Get(context.Background(), "payload-abc", metav1.GetOptions{})
		assert.True(t, apierrors.IsNotFound(err), "expected the Pod to be gone, got %v", err)
	})

	t.Run("invalid default action is rejected", func(t *testing.T) {
		log, _ := testLogger()
		evictor, err := NewFromClientset(fake.NewSimpleClientset(), "explode", log)
		require.Error(t, err)
		assert.Nil(t, evictor)
	})
}
