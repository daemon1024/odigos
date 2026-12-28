// Package controller is odigos-mitigation-controller: the one place for work
// that concerns the cluster and not a node. It will own the mitigation
// catalog, the status combined from the agents' reports, and cleanup. It
// keeps nothing itself: state is in Kubernetes objects, and the agents
// enforce without it.
package controller

import (
	"fmt"
	"time"

	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

// LeaderElectionID is the Lease the leader holds. The controller's Role
// (config/controller) names it.
const LeaderElectionID = "odigos-mitigation-controller"

// Options configure the controller.
type Options struct {
	// Namespace is where the Lease is. Empty in a pod: the pod's own.
	Namespace string
	// HealthProbeBindAddress serves /healthz and /readyz; "0" serves nothing.
	HealthProbeBindAddress string
}

// New returns the controller's manager.
func New(cfg *rest.Config, opts Options) (ctrl.Manager, error) {
	// The same timing as the instrumentor's leader election.
	leaseDuration, renewDeadline, retryPeriod := 30*time.Second, 20*time.Second, 5*time.Second
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		// Nothing to measure yet.
		Metrics:                 metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress:  opts.HealthProbeBindAddress,
		LeaderElection:          true,
		LeaderElectionID:        LeaderElectionID,
		LeaderElectionNamespace: opts.Namespace,
		LeaseDuration:           &leaseDuration,
		RenewDeadline:           &renewDeadline,
		RetryPeriod:             &retryPeriod,
		// The process ends when the manager does.
		LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		return nil, fmt.Errorf("create the manager: %w", err)
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return nil, err
	}
	// Ready without the Lease too, or a rolling update would wait for a new pod
	// that waits for the old one's Lease.
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return nil, err
	}
	return mgr, nil
}
