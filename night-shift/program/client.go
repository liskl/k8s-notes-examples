package main

import (
	"os"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// The board's own namespace. The WorkItems and the budget ConfigMap live here.
const boardNamespace = "night-shift"

var workItemGVR = schema.GroupVersionResource{
	Group:    "board.nightshift.example",
	Version:  "v1alpha1",
	Resource: "workitems",
}

// clients builds the typed and dynamic clients: from the kubeconfig NIGHTSHIFT_KUBECONFIG names, or
// inside a Pod from its ServiceAccount. The reader's own kubeconfig is never consulted.
func clients() (kubernetes.Interface, dynamic.Interface, error) {
	var cfg *rest.Config
	var err error
	if path := os.Getenv("NIGHTSHIFT_KUBECONFIG"); path != "" {
		cfg, err = clientcmd.BuildConfigFromFlags("", path)
	} else {
		cfg, err = rest.InClusterConfig()
	}
	if err != nil {
		return nil, nil, err
	}
	// client-go's default is 5 requests a second, which throttles a sweep or a 50-way race.
	cfg.QPS = 100
	cfg.Burst = 200
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, nil, err
	}
	dc, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, nil, err
	}
	return cs, dc, nil
}
