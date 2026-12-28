package main

import (
	"flag"
	"fmt"
	"log/slog"
	"os"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/manager/signals"

	commonlogger "github.com/odigos-io/odigos/common/logger"
	"github.com/odigos-io/odigos/mitigation/pkg/controller"
	"github.com/odigos-io/odigos/mitigation/pkg/kube"
)

// runController runs odigos-mitigation-controller until it is told to stop, or
// loses its Lease.
func runController(args []string) int {
	fs := flag.NewFlagSet("mitigation controller", flag.ExitOnError)
	kubeconfig := fs.String("kubeconfig", "", "the cluster in this kubeconfig; without it, the one the pod runs in")
	namespace := fs.String("namespace", "", "where the leader election Lease is; defaults to the pod's namespace, and is required with -kubeconfig")
	healthProbeBindAddress := fs.String("health-probe-bind-address", ":8081", "The address the probe endpoint binds to; 0 serves no probes.")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "usage: mitigation controller [flags]\n\n")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if fs.NArg() > 0 || (*kubeconfig != "" && *namespace == "") {
		fs.Usage()
		return 2
	}

	commonlogger.Init(os.Getenv("ODIGOS_LOG_LEVEL"), "mitigation-controller")
	ctrl.SetLogger(commonlogger.ToLogr())
	logger := slog.New(commonlogger.NewSlogHandler("controller"))

	cfg, err := kube.Config(*kubeconfig)
	if err != nil {
		logger.Error("cannot start", "error", fmt.Errorf("cluster configuration: %w", err))
		return 1
	}
	mgr, err := controller.New(cfg, controller.Options{Namespace: *namespace, HealthProbeBindAddress: *healthProbeBindAddress})
	if err != nil {
		logger.Error("cannot start", "error", err)
		return 1
	}
	ctx := signals.SetupSignalHandler()
	go func() {
		select {
		case <-mgr.Elected():
			logger.Info("leading")
		case <-ctx.Done():
		}
	}()
	if err := mgr.Start(ctx); err != nil {
		logger.Error("stopped", "error", err)
		return 1
	}
	return 0
}
