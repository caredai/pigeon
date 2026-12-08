package neonvm

import (
	"fmt"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// NewFromKubeconfig returns a Runtime whose client uses kubeconfig, or the
// in-cluster service account when kubeconfig is empty.
func NewFromKubeconfig(kubeconfig string, cfg Config) (*Runtime, error) {
	var (
		rc  *rest.Config
		err error
	)
	if kubeconfig == "" {
		rc, err = rest.InClusterConfig()
	} else {
		rc, err = clientcmd.BuildConfigFromFlags("", kubeconfig)
	}
	if err != nil {
		return nil, fmt.Errorf("neonvm: Kubernetes config: %w", err)
	}
	dc, err := dynamic.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("neonvm: %w", err)
	}
	return New(dc, cfg)
}
