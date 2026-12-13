package main

import (
	"flag"
	"os"

	"github.com/odigos-io/odigos/odigosauth"

	"github.com/odigos-io/odigos/api/k8sconsts"
	"github.com/odigos-io/odigos/instrumentor"

	commonlogger "github.com/odigos-io/odigos/common/logger"
	"sigs.k8s.io/controller-runtime/pkg/manager/signals"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	_ "k8s.io/client-go/plugin/pkg/client/auth"

	_ "net/http/pprof"
)

func getLogLevel() string {
	if lvl := os.Getenv("ODIGOS_LOG_LEVEL"); lvl != "" {
		return lvl
	}
	return "info"
}

func main() {
	commonlogger.Init(getLogLevel(), "instrumentor")
	logger := commonlogger.LoggerCompat().With("subsystem", "startup")

	var opts instrumentor.Options
	flag.StringVar(&opts.ManagerOptions.MetricsServerBindAddress, "metrics-bind-address", ":8080", "The address the metric endpoint binds to.")
	flag.StringVar(&opts.ManagerOptions.HealthProbeBindAddress, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.IntVar(&opts.ManagerOptions.WebhookPort, "webhook-port", webhook.DefaultPort, "The port the webhook server listens on.")
	flag.IntVar(&opts.PprofPort, "pprof-port", int(k8sconsts.DefaultPprofEndpointPort), "The port the pprof server listens on.")
	flag.BoolVar(&opts.ManagerOptions.EnableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&opts.TelemetryDisabled, "telemetry-disabled", false, "Disable telemetry")
	flag.Parse()

	odigosauth.AssertEnterpriseOdigosToken(commonlogger.LoggerCompat())

	logger.Info("Starting instrumentor")

	i, err := instrumentor.New(opts)
	if err != nil {
		logger.Error("Failed to initialize instrumentor", "err", err)
		os.Exit(1)
	}

	ctx := signals.SetupSignalHandler()
	expirationChan, err := odigosauth.TokenExpirationChannel()
	if err != nil {
		logger.Error("Failed to get token expiration channel", "err", err)
		os.Exit(1)
	}
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-expirationChan:
			logger.Info("Odigos token has expired, shutting down instrumentor. Please contact Odigos support to renew your token.")
			os.Exit(1)
		}
	}()

	i.Run(ctx)
	logger.Info("instrumentor exiting")
}
