/*
Copyright 2025 The KServe Authors.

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

package fixture

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"path/filepath"
	"sync"
	"time"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/controller/manageropts"
	"github.com/kserve/kserve/pkg/controller/v1alpha2/llmisvc"
	pkgtest "github.com/kserve/kserve/pkg/testing"
	llmisvcwebhook "github.com/kserve/kserve/pkg/webhook/admission/llminferenceservice"

	ctrl "sigs.k8s.io/controller-runtime"
)

// certificateKey is shared by every workload certificate the suite issues. RSA 4096
// generation otherwise dominates the test process's CPU time, and no spec depends on
// certificates having distinct keys.
var certificateKey = sync.OnceValues(func() (*rsa.PrivateKey, error) {
	return rsa.GenerateKey(rand.Reader, 4096)
})

func SetupTestEnv(ctx context.Context) *pkgtest.Client {
	duration, err := time.ParseDuration(constants.GetEnvOrDefault("ENVTEST_DEFAULT_TIMEOUT", "30s"))
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	gomega.SetDefaultEventuallyTimeout(duration)
	gomega.SetDefaultEventuallyPollingInterval(50 * time.Millisecond)
	gomega.EnforceDefaultTimeoutsWhenUsingContexts()

	ginkgo.By("Setting up the test environment")
	systemNs := constants.KServeNamespace

	llmCtrlFunc := func(cfg *rest.Config, mgr ctrl.Manager) error {
		clientSet, err := kubernetes.NewForConfig(cfg)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		clientOpts, err := llmisvc.NewClientOptions(cfg)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())

		eventBroadcaster := record.NewBroadcaster()
		eventBroadcaster.StartRecordingToSink(&typedcorev1.EventSinkImpl{Interface: clientSet.CoreV1().Events("")})

		llmCtrl := llmisvc.LLMISVCReconciler{
			Client:        mgr.GetClient(),
			Config:        cfg,
			Clientset:     clientSet,
			EventRecorder: eventBroadcaster.NewRecorder(mgr.GetScheme(), corev1.EventSource{Component: "LLMInferenceServiceController"}),

			GenerateCertificateKey: certificateKey,
			// Group members deleted together finalize after their peers release them;
			// the default requeue would make every such spec wait it out.
			FinalizationRequeueAfter: ptr.To(250 * time.Millisecond),
		}
		return llmCtrl.SetupWithManager(mgr, clientOpts)
	}

	llmConfigCtrlFunc := func(_ *rest.Config, mgr ctrl.Manager) error {
		eventBroadcaster := record.NewBroadcaster()
		llmConfigCtrl := llmisvc.LLMISVCConfigReconciler{
			Client:        mgr.GetClient(),
			EventRecorder: eventBroadcaster.NewRecorder(mgr.GetScheme(), corev1.EventSource{Component: "LLMInferenceServiceConfigController"}),
		}
		return llmConfigCtrl.SetupWithManager(mgr)
	}

	// The production manifest, not a copy of it: envtest rewrites clientConfig to
	// its own local address, so the kustomize $(...) placeholders never matter,
	// and there is no second file to drift.
	webhookManifests := pkgtest.WithWebhookManifests(
		filepath.Join(pkgtest.ProjectRoot(), "config", "webhook", "llmisvc", "manifests.yaml"))
	envTest := pkgtest.NewEnvTest(append([]pkgtest.Option{webhookManifests}, additionalEnvTestOptions()...)...).
		WithWebhooks(SetupWebhooks).
		WithControllers(llmCtrlFunc, llmConfigCtrlFunc).
		WithManagerOptions(func(opts *ctrl.Options, cfg *rest.Config) {
			clientOpts, err := llmisvc.NewClientOptions(cfg)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			opts.Client = clientOpts
			// Reconcile with the production worker count, so the suite catches reconciles of
			// different objects interfering with each other.
			opts.Controller.MaxConcurrentReconciles = llmisvc.DefaultMaxConcurrentReconciles
			opts.Cache.ReaderFailOnMissingInformer = true
			gomega.Expect(manageropts.Apply(opts, llmisvc.PlatformOptions(cfg)...)).To(gomega.Succeed())
		}).
		// The suite manager/webhook must outlive BeforeSuite node context.
		Start(context.Background()) //nolint:contextcheck // intentional: manager context must not be tied to BeforeSuite

	RequiredResources(ctx, envTest.Client, systemNs)

	return envTest
}

// SetupWebhooks registers the handlers declared by the production LLMInferenceService webhook manifest.
// Upgrade tests can reuse these handlers without starting the service controllers.
func SetupWebhooks(cfg *rest.Config, mgr ctrl.Manager) error {
	// Create validation function for config template validation
	v2ConfigValidationFunc := func(ctx context.Context, config *v1alpha2.LLMInferenceServiceConfig) error {
		llmisvcConfig, err := llmisvc.LoadConfig(ctx, mgr.GetAPIReader())
		if err != nil {
			return err
		}
		_, err = llmisvc.ReplaceVariables(llmisvc.LLMInferenceServiceSample(), config, llmisvcConfig)
		return err
	}
	v1ConfigValidationFunc := func(ctx context.Context, config *v1alpha1.LLMInferenceServiceConfig) error {
		v2Config := &v1alpha2.LLMInferenceServiceConfig{}
		if err := config.ConvertTo(v2Config); err != nil {
			return err
		}
		return v2ConfigValidationFunc(ctx, v2Config)
	}

	// Register v1alpha1 validators
	v1alpha1LLMValidator := &v1alpha1.LLMInferenceServiceValidator{
		InlineRouteDryRun: llmisvc.NewInlineRouteDryRun(mgr.GetAPIReader(), mgr.GetClient()),
		InlineRouteCap:    llmisvc.NewInlineRouteCapCheck(mgr.GetAPIReader()),
	}
	if err := v1alpha1LLMValidator.SetupWithManager(mgr); err != nil {
		return err
	}

	v1alpha1ConfigValidator := &v1alpha1.LLMInferenceServiceConfigValidator{
		ConfigValidationFunc: v1ConfigValidationFunc,
	}
	if err := v1alpha1ConfigValidator.SetupWithManager(mgr); err != nil {
		return err
	}

	// Register v1alpha2 validators
	v1alpha2LLMValidator := &v1alpha2.LLMInferenceServiceValidator{
		InlineRouteDryRun: llmisvc.NewInlineRouteDryRun(mgr.GetAPIReader(), mgr.GetClient()),
		InlineRouteCap:    llmisvc.NewInlineRouteCapCheck(mgr.GetAPIReader()),
	}
	if err := v1alpha2LLMValidator.SetupWithManager(mgr); err != nil {
		return err
	}

	v1alpha2ConfigValidator := &v1alpha2.LLMInferenceServiceConfigValidator{
		ConfigValidationFunc: v2ConfigValidationFunc,
	}
	if err := v1alpha2ConfigValidator.SetupWithManager(mgr); err != nil {
		return err
	}

	// Both mutating defaulters, matching config/webhook/llmisvc/manifests.yaml.
	// Every webhook that manifest declares must be registered here: they all
	// carry failurePolicy: Fail, so a missing handler blocks every create.
	defaulterClientSet, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}

	if err := ctrl.NewWebhookManagedBy(mgr, &v1alpha1.LLMInferenceService{}).
		WithDefaulter(&llmisvcwebhook.LLMInferenceServiceDefaulterV1Alpha1{
			Client:    mgr.GetClient(),
			Clientset: defaulterClientSet,
		}).
		Complete(); err != nil {
		return err
	}

	return ctrl.NewWebhookManagedBy(mgr, &v1alpha2.LLMInferenceService{}).
		WithDefaulter(&llmisvcwebhook.LLMInferenceServiceDefaulterV1Alpha2{
			Client:    mgr.GetClient(),
			Clientset: defaulterClientSet,
		}).
		Complete()
}
