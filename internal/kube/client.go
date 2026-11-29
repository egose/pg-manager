// Package kube implements access to Crunchy PGO PostgresCluster resources.
package kube

import (
	"context"
	"fmt"

	"github.com/egose/pg-manager/internal/version"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// Client contains the Kubernetes clients for one explicitly selected context.
type Client struct {
	Dynamic    dynamic.Interface
	Kubernetes kubernetes.Interface
	Context    string
}

// LoadOptions selects either in-cluster credentials or a kubeconfig context.
type LoadOptions struct {
	Kubeconfig string
	Context    string
	Contexts   []string
	InCluster  bool
	Timeout    time.Duration
}

// LoadAll creates one client for every explicitly requested context.
func LoadAll(options LoadOptions) ([]*Client, error) {
	if len(options.Contexts) > 0 && (options.InCluster || options.Context != "") {
		return nil, fmt.Errorf("multiple contexts cannot be combined with in-cluster mode or a singular context")
	}
	if len(options.Contexts) == 0 {
		client, err := Load(options)
		if err != nil {
			return nil, err
		}
		return []*Client{client}, nil
	}
	clients := make([]*Client, 0, len(options.Contexts))
	seen := make(map[string]struct{}, len(options.Contexts))
	for _, contextName := range options.Contexts {
		if _, exists := seen[contextName]; exists {
			return nil, fmt.Errorf("duplicate Kubernetes context %q", contextName)
		}
		seen[contextName] = struct{}{}
		clientOptions := options
		clientOptions.Context = contextName
		clientOptions.Contexts = nil
		client, err := Load(clientOptions)
		if err != nil {
			return nil, fmt.Errorf("load context %q: %w", contextName, err)
		}
		clients = append(clients, client)
	}
	return clients, nil
}

// Load creates clients without mutating the process-global kubeconfig.
func Load(options LoadOptions) (*Client, error) {
	var (
		restConfig  *rest.Config
		contextName string
		err         error
	)
	if options.InCluster {
		restConfig, err = rest.InClusterConfig()
		contextName = "in-cluster"
	} else {
		loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
		if options.Kubeconfig != "" {
			loadingRules.ExplicitPath = options.Kubeconfig
		}
		overrides := &clientcmd.ConfigOverrides{CurrentContext: options.Context}
		deferred := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides)
		restConfig, err = deferred.ClientConfig()
		if err == nil {
			var rawConfig clientcmdapi.Config
			rawConfig, err = deferred.RawConfig()
			contextName = options.Context
			if contextName == "" {
				contextName = rawConfig.CurrentContext
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("load Kubernetes configuration: %w", err)
	}
	restConfig.UserAgent = "pg-manager/" + version.Version
	if options.Timeout > 0 {
		restConfig.Timeout = options.Timeout
	} else {
		restConfig.Timeout = 15 * time.Second
	}
	dynamicClient, err := dynamic.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("create dynamic Kubernetes client: %w", err)
	}
	kubernetesClient, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("create Kubernetes client: %w", err)
	}
	return &Client{Dynamic: dynamicClient, Kubernetes: kubernetesClient, Context: contextName}, nil
}

// Ready verifies that the Kubernetes API responds to discovery.
func (c *Client) Ready(ctx context.Context) error {
	if err := c.Kubernetes.Discovery().RESTClient().Get().AbsPath("/version").Do(ctx).Error(); err != nil {
		return fmt.Errorf("Kubernetes discovery failed: %w", err)
	}
	return nil
}
