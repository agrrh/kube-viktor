package kubeconf

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLoadValidKubeconfigFile checks that a well-formed kubeconfig file is
// loaded as-is: Load must return a non-nil rest.Config and no error.
func TestLoadValidKubeconfigFile(t *testing.T) {
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig.yaml")
	content := `apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "https://example.invalid:6443"}}]
contexts: [{name: ctx, context: {cluster: c, user: u}}]
users: [{name: u, user: {}}]
current-context: ctx
`
	require.NoError(t, os.WriteFile(kubeconfig, []byte(content), 0o600))

	cfg, err := Load(kubeconfig)
	require.NoError(t, err)
	assert.NotNil(t, cfg)
}

// clearInClusterEnv blanks the in-cluster service-discovery variables so
// rest.InClusterConfig() deterministically fails in the test environment
// (also when the suite happens to run inside a Pod).
func clearInClusterEnv(t *testing.T) {
	t.Helper()
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
}

// TestLoadEmptyFallsBackToInCluster checks that an empty path skips the
// file-loading attempt and goes straight to the in-cluster fallback. In a
// test environment there is no service account, so InClusterConfig fails;
// the returned error mentioning "in-cluster" proves the fallback fired.
func TestLoadEmptyFallsBackToInCluster(t *testing.T) {
	clearInClusterEnv(t)

	cfg, err := Load("")
	assert.Nil(t, cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "in-cluster")
}

// TestLoadMalformedFallsBackToInCluster checks deviation #7: on ANY error
// loading the file (here: invalid YAML) Load falls back to in-cluster
// instead of returning the file error.
func TestLoadMalformedFallsBackToInCluster(t *testing.T) {
	clearInClusterEnv(t)

	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig.yaml")
	require.NoError(t, os.WriteFile(kubeconfig, []byte(`{invalid yaml`), 0o600))

	cfg, err := Load(kubeconfig)
	assert.Nil(t, cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "in-cluster")
}
