// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package kube

import (
	"fmt"
	"log/slog"

	"github.com/go-logr/logr"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	toolscache "k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// Options configure a controller manager.
type Options struct {
	// Kubeconfig is the path to a kubeconfig file; empty means in-cluster
	// config (with the usual KUBECONFIG/service-account fallbacks).
	Kubeconfig string
	// LeaderElectionID is the Lease name; empty disables leader election.
	// Deployments stay replicas:1 + Recreate. The lease is cheap insurance
	// against two replicas racing during a botched rollout.
	LeaderElectionID string
	// LeaderElectionNamespace holds the Lease; required when running outside
	// the cluster (in-cluster it defaults to the pod's namespace).
	LeaderElectionNamespace string
	// Namespaces scopes the cache; empty watches the manager's default.
	Namespaces []string
	// AgentNamespace confines the Job and Pod informers to the agents
	// namespace instead of Namespaces. The job controllers' RBAC grants
	// jobs/pods only there (Role patchy-agent-jobs). Caching those kinds in the
	// release namespace too would need grants the controllers must not have,
	// and caching the CR kinds in the agents namespace trips forbidden
	// list/watch errors that keep the cache from ever syncing. Empty leaves
	// every kind on Namespaces.
	AgentNamespace string
	// MetricsAddr for controller-runtime's own metrics server; empty disables
	// it (patchy's telemetry is OpenTelemetry via internal/telemetry).
	MetricsAddr string
	// HealthAddr serves /healthz and /readyz for kubelet probes; empty
	// disables the endpoint.
	HealthAddr string
	// Transforms trims the cached copies of the given kinds, replacing the
	// default managedFields strip for each. A controller that reads only a
	// few fields of a large kind (source-controller reads a Finding's phase)
	// keeps only those in memory. The transform's result must hold every
	// field the controller reads.
	Transforms map[client.Object]toolscache.TransformFunc
	// Log is bridged to controller-runtime's logr. nil discards.
	Log *slog.Logger
}

// Scheme returns a runtime scheme holding the client-go kinds, batch Jobs,
// and the patchy API group.
func Scheme() *runtime.Scheme {
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(batchv1.AddToScheme(s))
	utilruntime.Must(v1alpha1.AddToScheme(s))
	return s
}

// RestConfig resolves the REST config from an explicit kubeconfig path or
// the standard in-cluster/KUBECONFIG chain.
func RestConfig(kubeconfig string) (*rest.Config, error) {
	if kubeconfig != "" {
		cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
		if err != nil {
			return nil, fmt.Errorf("kubeconfig %s: %w", kubeconfig, err)
		}
		if cfg.QPS == 0 {
			// Match ctrl.GetConfig's in-cluster behavior: disable the
			// client-side rate limiter and rely on API priority and fairness.
			// Left at zero, client-go defaults to 5 QPS, a hidden ceiling on
			// every controller run with an explicit kubeconfig (e2e, the load
			// tests, out-of-cluster operation).
			cfg.QPS = -1
		}
		return cfg, nil
	}
	cfg, err := ctrl.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("kubernetes config: %w", err)
	}
	return cfg, nil
}

// ClientConfig resolves the REST config the way kubectl does: the standard
// loading rules (explicit path, then $KUBECONFIG, then ~/.kube/config) with an
// optional context override. It also returns the namespace that context
// selects.
//
// Controllers use RestConfig: they run with a ServiceAccount and one identity.
// ClientConfig is for the CLI, which carries a human's kubeconfig and has to
// honour --context and the per-context namespace the same way every other
// Kubernetes tool does. The namespace follows kubectl's rule exactly, including
// its "default" when nothing declares one, so `patchy get` and `kubectl get`
// never disagree about where they are looking.
func ClientConfig(kubeconfig, context string) (*rest.Config, string, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfig != "" {
		rules.ExplicitPath = kubeconfig
	}
	overrides := &clientcmd.ConfigOverrides{}
	if context != "" {
		overrides.CurrentContext = context
	}
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides)

	cfg, err := cc.ClientConfig()
	if err != nil {
		return nil, "", fmt.Errorf("kubernetes client config: %w", err)
	}
	ns, _, err := cc.Namespace()
	if err != nil {
		return nil, "", fmt.Errorf("kubernetes namespace: %w", err)
	}
	return cfg, ns, nil
}

// NewManager builds a controller manager per Options. Secrets are never
// cached: provider/forge secretRefs are read on demand through the API
// reader, so no controller needs a namespace-wide secret list/watch grant.
func NewManager(opts Options) (ctrl.Manager, error) {
	log := opts.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	ctrl.SetLogger(logr.FromSlogHandler(log.Handler()))

	cfg, err := RestConfig(opts.Kubeconfig)
	if err != nil {
		return nil, err
	}

	mgrOpts := ctrl.Options{
		Scheme:                 Scheme(),
		Metrics:                metricsserver.Options{BindAddress: bindAddr(opts.MetricsAddr)},
		HealthProbeBindAddress: opts.HealthAddr,
		Client: client.Options{
			Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}},
		},
		// managedFields are server-side-apply bookkeeping no controller reads,
		// and on a Finding they can rival the object itself in size. At a
		// 2M-findings backlog that is gigabytes of informer memory for
		// nothing. Nothing else is stripped: ingest, projection, and the
		// enhancers all read spec.alerts (snippets included) from this cache.
		Cache: cache.Options{DefaultTransform: cache.TransformStripManagedFields()},
	}
	if opts.LeaderElectionID != "" {
		mgrOpts.LeaderElection = true
		mgrOpts.LeaderElectionID = opts.LeaderElectionID
		mgrOpts.LeaderElectionNamespace = opts.LeaderElectionNamespace
	}
	if len(opts.Namespaces) > 0 {
		nss := make(map[string]cache.Config, len(opts.Namespaces))
		for _, ns := range opts.Namespaces {
			nss[ns] = cache.Config{}
		}
		mgrOpts.Cache.DefaultNamespaces = nss
	}
	if opts.AgentNamespace != "" || len(opts.Transforms) > 0 {
		mgrOpts.Cache.ByObject = map[client.Object]cache.ByObject{}
	}
	if opts.AgentNamespace != "" {
		agentNS := map[string]cache.Config{opts.AgentNamespace: {}}
		mgrOpts.Cache.ByObject[&batchv1.Job{}] = cache.ByObject{Namespaces: agentNS}
		mgrOpts.Cache.ByObject[&corev1.Pod{}] = cache.ByObject{Namespaces: agentNS}
	}
	for obj, transform := range opts.Transforms {
		mgrOpts.Cache.ByObject[obj] = cache.ByObject{Transform: transform}
	}

	mgr, err := ctrl.NewManager(cfg, mgrOpts)
	if err != nil {
		return nil, fmt.Errorf("build manager: %w", err)
	}
	if opts.HealthAddr != "" {
		if err := mgr.AddHealthzCheck("ping", healthz.Ping); err != nil {
			return nil, fmt.Errorf("add healthz check: %w", err)
		}
		if err := mgr.AddReadyzCheck("ping", healthz.Ping); err != nil {
			return nil, fmt.Errorf("add readyz check: %w", err)
		}
	}
	return mgr, nil
}

// bindAddr maps the empty MetricsAddr to controller-runtime's "disabled"
// sentinel.
func bindAddr(addr string) string {
	if addr == "" {
		return "0"
	}
	return addr
}
