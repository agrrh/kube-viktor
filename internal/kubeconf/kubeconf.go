// Package kubeconf loads Kubernetes client configuration: a kubeconfig
// file when one is configured, with the in-cluster configuration as
// fallback.
package kubeconf

import (
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Load returns a rest.Config for talking to the Kubernetes API.
//
// When kubeconfigFile is not empty it is loaded via
// clientcmd.BuildConfigFromFlags. On ANY error (and for an empty path)
// Load falls back to rest.InClusterConfig — deviation #7 of the design
// spec, wider than the Python ConfigException trap: a broken kubeconfig
// must not crash the process, the in-cluster attempt takes over. The
// in-cluster error, if any, is returned to the caller as-is.
func Load(kubeconfigFile string) (*rest.Config, error) {
	if kubeconfigFile != "" {
		cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfigFile)
		if err == nil {
			return cfg, nil
		}
	}
	return rest.InClusterConfig()
}
