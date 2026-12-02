/*
Copyright 2026 The KServe Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Command kserve-integrations runs the controllers and webhooks of the enabled KServe integrations
// in one manager.
package main

import (
	"context"
	"flag"
	"os"

	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/manager/signals"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	"github.com/kserve/kserve/kserve-integrations/pkg/integration"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	kservemetrics "github.com/kserve/kserve/pkg/metrics"
	"github.com/kserve/kserve/pkg/oteljson"
)

var setupLog = ctrl.Log.WithName("setup")

const (
	LeaderLockName = "kserve-integrations-manager-leader-lock"
)

// Options defines the program configurable options that may be passed on the command line.
type Options struct {
	metricsAddr          string
	webhookPort          int
	enableLeaderElection bool
	probeAddr            string
	metricsSecure        bool
	metricsCertPath      string
	tlsMinVersion        string
	tlsCipherSuites      string
	integrations         string
	zapOpts              zap.Options
	logFormat            oteljson.Format
}

// DefaultOptions returns the default values for the program options.
func DefaultOptions() Options {
	return Options{
		metricsAddr:          ":8080",
		webhookPort:          9443,
		enableLeaderElection: false,
		probeAddr:            ":8081",
		zapOpts:              zap.Options{},
		logFormat:            oteljson.FormatZap,
	}
}

// GetOptions parses the program flags and returns them as Options.
func GetOptions() Options {
	opts := DefaultOptions()
	flag.StringVar(&opts.metricsAddr, "metrics-addr", opts.metricsAddr, "The address the metric endpoint binds to.")
	flag.IntVar(&opts.webhookPort, "webhook-port", opts.webhookPort, "The port that the webhook server binds to.")
	flag.BoolVar(&opts.enableLeaderElection, "leader-elect", opts.enableLeaderElection,
		"Enable leader election for the kserve-integrations manager. "+
			"Enabling this will ensure there is only one active kserve-integrations manager.")
	flag.StringVar(&opts.probeAddr, "health-probe-addr", opts.probeAddr, "The address the probe endpoint binds to.")
	flag.BoolVar(&opts.metricsSecure, "metrics-secure", opts.metricsSecure, "Serve metrics over HTTPS with Kubernetes authentication and authorization.")
	flag.StringVar(&opts.metricsCertPath, "metrics-cert-path", opts.metricsCertPath, "Directory containing tls.crt and tls.key for the metrics server. If empty, self-signed certificates are generated.")
	flag.StringVar(&opts.tlsMinVersion, "tls-min-version", opts.tlsMinVersion, "Minimum TLS version (VersionTLS12, VersionTLS13). Defaults to VersionTLS12.")
	flag.StringVar(&opts.tlsCipherSuites, "tls-cipher-suites", opts.tlsCipherSuites, "Comma-separated list of TLS cipher suites (Go names). If empty, Go defaults are used.")
	flag.StringVar(&opts.integrations, "integrations", opts.integrations, "Comma-separated names of the integrations to run. If empty, no integration runs.")
	opts.zapOpts.BindFlags(flag.CommandLine)
	oteljson.BindFlags(flag.CommandLine, &opts.logFormat)
	flag.Parse()
	return opts
}

func main() {
	options := GetOptions()
	if options.logFormat == oteljson.FormatOTelJSON {
		oteljson.Apply(&options.zapOpts, "kserve-integrations", os.Stdout)
	}
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&options.zapOpts)))

	registry, err := newRegistry()
	if err != nil {
		setupLog.Error(err, "unable to register integrations")
		os.Exit(1)
	}
	enabled, err := registry.Select(splitNames(options.integrations))
	if err != nil {
		setupLog.Error(err, "unable to select integrations")
		os.Exit(1)
	}
	if len(enabled) == 0 {
		setupLog.Info("No integration is enabled", "registered", registry.Names())
	}

	scheme, err := newScheme(enabled)
	if err != nil {
		setupLog.Error(err, "unable to set up scheme")
		os.Exit(1)
	}

	// Get a config to talk to the apiserver
	setupLog.Info("Setting up client for manager")
	cfg, err := config.GetConfig()
	if err != nil {
		setupLog.Error(err, "unable to set up client config")
		os.Exit(1)
	}

	tlsOpts, err := resolveTLS(context.Background(), options.tlsMinVersion, options.tlsCipherSuites)
	if err != nil {
		setupLog.Error(err, "unable to resolve TLS configuration")
		os.Exit(1)
	}

	metricsServerOptions, err := kservemetrics.ConfigureServerOptions(metricsserver.Options{
		BindAddress:   options.metricsAddr,
		SecureServing: options.metricsSecure,
		CertDir:       options.metricsCertPath,
		TLSOpts:       tlsOpts,
	})
	if err != nil {
		setupLog.Error(err, "unable to configure metrics server")
		os.Exit(1)
	}

	setupLog.Info("Setting up manager")
	mgr, err := manager.New(cfg, manager.Options{
		Scheme:  scheme,
		Metrics: metricsServerOptions,
		WebhookServer: webhook.NewServer(webhook.Options{
			Port:    options.webhookPort,
			TLSOpts: tlsOpts,
		}),
		LeaderElection:         options.enableLeaderElection,
		LeaderElectionID:       LeaderLockName,
		HealthProbeBindAddress: options.probeAddr,
	})
	if err != nil {
		setupLog.Error(err, "unable to set up overall controller manager")
		os.Exit(1)
	}

	ctx := signals.SetupSignalHandler()
	for _, i := range enabled {
		setupLog.Info("Setting up integration", "integration", i.Name())
		if err := i.SetupWithManager(ctx, mgr); err != nil {
			setupLog.Error(err, "unable to set up integration", "integration", i.Name())
			os.Exit(1)
		}
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("Starting the manager")
	startCtx, err := setupDistroStartup(ctx, mgr)
	if err != nil {
		setupLog.Error(err, "Failed to set up distro startup; profile changes will not trigger a restart")
	}
	if err := mgr.Start(startCtx); err != nil {
		setupLog.Error(err, "unable to run the manager")
		os.Exit(1)
	}
}

// newScheme returns a scheme with the client-go types, the KServe types of InferenceService
// (v1beta1) and LLMInferenceService (v1alpha2), and the types of the enabled integrations.
func newScheme(enabled []integration.Integration) (*runtime.Scheme, error) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, err
	}
	if err := v1beta1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	if err := v1alpha2.AddToScheme(scheme); err != nil {
		return nil, err
	}
	for _, i := range enabled {
		if err := i.AddToScheme(scheme); err != nil {
			return nil, err
		}
	}
	return scheme, nil
}
