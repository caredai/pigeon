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
	dc, err := dynamicClient(kubeconfig)
	if err != nil {
		return nil, err
	}
	return New(dc, cfg)
}

// NewDataAPIFromKubeconfig is NewFromKubeconfig for a DataAPIRuntime.
func NewDataAPIFromKubeconfig(kubeconfig string, cfg DataAPIConfig) (*DataAPIRuntime, error) {
	dc, err := dynamicClient(kubeconfig)
	if err != nil {
		return nil, err
	}
	return NewDataAPI(dc, cfg)
}

// DynamicClient returns a dynamic client for kubeconfig, or for the
// in-cluster service account when kubeconfig is empty. Tests use it to
// watch the VirtualMachines a Runtime creates.
func DynamicClient(kubeconfig string) (dynamic.Interface, error) {
	return dynamicClient(kubeconfig)
}

func dynamicClient(kubeconfig string) (dynamic.Interface, error) {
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
	// client-go defaults to 5 QPS / 10 burst, which throttles warm-pool
	// reconciliation, compute readiness polling, and Data API watches.
	if rc.QPS == 0 {
		rc.QPS = 50
	}
	if rc.Burst == 0 {
		rc.Burst = 100
	}
	dc, err := dynamic.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("neonvm: %w", err)
	}
	return dc, nil
}
