/*
Copyright 2024 The KServe Authors.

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

package main

import (
	"context"
	"flag"
	"os"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	_ "k8s.io/client-go/plugin/pkg/client/auth/gcp"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/manager/signals"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/controller/manageropts"
	kernelcachecontroller "github.com/kserve/kserve/pkg/controller/v1alpha1/kernelcache"
	localmodelcontroller "github.com/kserve/kserve/pkg/controller/v1alpha1/localmodel"
	kservemetrics "github.com/kserve/kserve/pkg/metrics"
	"github.com/kserve/kserve/pkg/oteljson"
	kservescheme "github.com/kserve/kserve/pkg/scheme"
	kernelcachewebhook "github.com/kserve/kserve/pkg/webhook/admission/kernelcache"
	localmodelwebhook "github.com/kserve/kserve/pkg/webhook/admission/localmodelcache"
	localmodelnamespacecachewebhook "github.com/kserve/kserve/pkg/webhook/admission/localmodelnamespacecache"
)

var setupLog = ctrl.Log.WithName("setup")

const (
	LeaderLockName = "kserve-local-model-manager-leader-lock"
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
		"Enable leader election for kserve controller manager. "+
			"Enabling this will ensure there is only one active kserve controller manager.")
	flag.StringVar(&opts.probeAddr, "health-probe-addr", opts.probeAddr, "The address the probe endpoint binds to.")
	flag.BoolVar(&opts.metricsSecure, "metrics-secure", opts.metricsSecure, "Serve metrics over HTTPS with Kubernetes authentication and authorization.")
	flag.StringVar(&opts.metricsCertPath, "metrics-cert-path", opts.metricsCertPath, "Directory containing tls.crt and tls.key for the metrics server. If empty, self-signed certificates are generated.")
	flag.StringVar(&opts.tlsMinVersion, "tls-min-version", opts.tlsMinVersion, "Minimum TLS version (VersionTLS12, VersionTLS13). Defaults to VersionTLS12.")
	flag.StringVar(&opts.tlsCipherSuites, "tls-cipher-suites", opts.tlsCipherSuites, "Comma-separated list of TLS cipher suites (Go names). If empty, Go defaults are used.")
	opts.zapOpts.BindFlags(flag.CommandLine)
	oteljson.BindFlags(flag.CommandLine, &opts.logFormat)
	flag.Parse()
	return opts
}

func main() {
	options := GetOptions()
	if options.logFormat == oteljson.FormatOTelJSON {
		oteljson.Apply(&options.zapOpts, "kserve-localmodel-controller", os.Stdout)
	}
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&options.zapOpts)))

	// Get a config to talk to the apiserver
	setupLog.Info("Setting up client for manager")
	cfg, err := config.GetConfig()
	if err != nil {
		setupLog.Error(err, "unable to set up client config")
		os.Exit(1)
	}

	// Setup clientset to directly talk to the api server
	clientSet, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		setupLog.Error(err, "unable to create clientSet")
		os.Exit(1)
	}

	tlsOpts, err := resolveTLS(context.Background(), options.tlsMinVersion, options.tlsCipherSuites)
	if err != nil {
		setupLog.Error(err, "unable to resolve TLS configuration")
		os.Exit(1)
	}

	// Create a new Cmd to provide shared dependencies and start components
	setupLog.Info("Setting up manager")
	// Cache policies resolve custom resource types while the manager is created.
	scheme := runtime.NewScheme()
	if err := kservescheme.AddControllerAPIs(scheme); err != nil {
		setupLog.Error(err, "unable to add controller APIs to scheme")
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

	mgrOpts := manager.Options{
		Scheme:  scheme,
		Metrics: metricsServerOptions,
		WebhookServer: webhook.NewServer(webhook.Options{
			Port:    options.webhookPort,
			TLSOpts: tlsOpts,
		}),
		LeaderElection:         options.enableLeaderElection,
		LeaderElectionID:       LeaderLockName,
		HealthProbeBindAddress: options.probeAddr,
		Cache:                  localmodelcontroller.NewCacheOptions(),
		Client:                 localmodelcontroller.NewClientOptions(),
	}
	if err := manageropts.Apply(&mgrOpts, localmodelcontroller.PlatformOptions(cfg)...); err != nil {
		setupLog.Error(err, "unable to apply platform manager options")
		os.Exit(1)
	}
	mgr, err := manager.New(cfg, mgrOpts)
	if err != nil {
		setupLog.Error(err, "unable to set up overall controller manager")
		os.Exit(1)
	}

	setupLog.Info("Registering Components.")

	// Setup LocalModel controller
	localModelEventBroadcaster := record.NewBroadcaster()
	setupLog.Info("Setting up v1alpha1 LocalModel controller")
	localModelEventBroadcaster.StartRecordingToSink(&typedcorev1.EventSinkImpl{Interface: clientSet.CoreV1().Events("")})
	if err = (&localmodelcontroller.LocalModelReconciler{
		Client:    mgr.GetClient(),
		Clientset: clientSet,
		Log:       ctrl.Log.WithName("v1alpha1Controllers").WithName("LocalModel"),
		Scheme:    mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "v1alpha1Controllers", "LocalModel")
		os.Exit(1)
	}

	// Setup LocalModelNamespaceCache controller
	setupLog.Info("Setting up v1alpha1 LocalModelNamespaceCache controller")
	if err = (&localmodelcontroller.LocalModelNamespaceCacheReconciler{
		Client:    mgr.GetClient(),
		Clientset: clientSet,
		Log:       ctrl.Log.WithName("v1alpha1Controllers").WithName("LocalModelNamespaceCache"),
		Scheme:    mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "v1alpha1Controllers", "LocalModelNamespaceCache")
		os.Exit(1)
	}

	// Setup KernelCache capture identity and status controllers.
	setupLog.Info("Setting up v1alpha1 KernelCache capture controller")
	if err = (&kernelcachecontroller.KernelCacheCaptureControllerReconciler{
		Client:                 mgr.GetClient(),
		Clientset:              clientSet,
		Reader:                 mgr.GetAPIReader(),
		OperatorNamespace:      constants.KServeNamespace,
		OperatorServiceAccount: "kserve-localmodel-controller-manager",
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "v1alpha1Controllers", "KernelCacheCapture")
		os.Exit(1)
	}
	if err = (&kernelcachecontroller.KernelCacheCaptureReconciler{
		Client: mgr.GetClient(),
		Reader: mgr.GetAPIReader(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "v1alpha1Controllers", "KernelCacheCapture")
		os.Exit(1)
	}

	// Setup KernelCacheNode lifecycle controller.
	setupLog.Info("Setting up v1alpha1 KernelCacheNode controller")
	if err = (&kernelcachecontroller.KernelCacheNodeReconciler{
		Client: mgr.GetClient(),
		Reader: mgr.GetAPIReader(),
		Log:    ctrl.Log.WithName("v1alpha1Controllers").WithName("KernelCacheNode"),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "v1alpha1Controllers", "KernelCacheNode")
		os.Exit(1)
	}

	// Setup KernelCache preparation and aggregation controller.
	setupLog.Info("Setting up v1alpha1 KernelCache controller")
	if err = (&kernelcachecontroller.KernelCacheReconciler{
		Client: mgr.GetClient(),
		Reader: mgr.GetAPIReader(),
		Log:    ctrl.Log.WithName("v1alpha1Controllers").WithName("KernelCache"),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "v1alpha1Controllers", "KernelCache")
		os.Exit(1)
	}

	// Setup Pod-scoped pull access for extract consumer Pods.
	setupLog.Info("Setting up v1alpha1 KernelCache extract pull access controller")
	if err = (&kernelcachecontroller.KernelCacheExtractPullAccessReconciler{
		Client:                 mgr.GetClient(),
		Clientset:              clientSet,
		Reader:                 mgr.GetAPIReader(),
		OperatorNamespace:      constants.KServeNamespace,
		OperatorServiceAccount: "kserve-localmodel-controller-manager",
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "v1alpha1Controllers", "KernelCacheExtractPullAccess")
		os.Exit(1)
	}

	// Setup webhook
	setupLog.Info("setting up webhook server")
	// Validation checks status references even after a consumer loses its cache
	// label, so it must not read through the filtered consumer informer.
	validationClient, err := client.New(cfg, client.Options{Scheme: mgr.GetScheme()})
	if err != nil {
		setupLog.Error(err, "unable to create validation client")
		os.Exit(1)
	}
	if err = ctrl.NewWebhookManagedBy(mgr, &v1alpha1.LocalModelCache{}).
		WithValidator(&localmodelwebhook.LocalModelCacheValidator{Client: validationClient}).
		Complete(); err != nil {
		setupLog.Error(err, "unable to create webhook", "webhook", "LocalModelCache")
		os.Exit(1)
	}

	if err = ctrl.NewWebhookManagedBy(mgr, &v1alpha1.LocalModelNamespaceCache{}).
		WithValidator(&localmodelnamespacecachewebhook.LocalModelNamespaceCacheValidator{Client: validationClient}).
		Complete(); err != nil {
		setupLog.Error(err, "unable to create webhook", "webhook", "LocalModelNamespaceCache")
		os.Exit(1)
	}

	setupLog.Info("registering KernelCache pod mutating webhook")
	mgr.GetWebhookServer().Register("/mutate-kernelcache-pods", &webhook.Admission{
		Handler: &kernelcachewebhook.PodMutator{
			Client:    mgr.GetClient(),
			Reader:    mgr.GetAPIReader(),
			Clientset: clientSet,
			Decoder:   admission.NewDecoder(mgr.GetScheme()),
		},
	})
	mgr.GetWebhookServer().Register("/validate-kernelcachecapture-status", &webhook.Admission{
		Handler: &kernelcachewebhook.CaptureStatusValidator{
			Decoder: admission.NewDecoder(mgr.GetScheme()),
		},
	})

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	// Start the Cmd
	setupLog.Info("Starting the Cmd.")
	startCtx, err := setupDistroStartup(signals.SetupSignalHandler(), mgr)
	if err != nil {
		setupLog.Error(err, "Failed to set up distro startup; profile changes will not trigger a restart")
	}
	if err := mgr.Start(startCtx); err != nil {
		setupLog.Error(err, "unable to run the manager")
		os.Exit(1)
	}
}
