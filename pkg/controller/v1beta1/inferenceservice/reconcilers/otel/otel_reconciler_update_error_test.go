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

package otel

import (
	"context"
	"errors"
	"testing"

	otelv1beta1 "github.com/open-telemetry/opentelemetry-operator/apis/v1beta1"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
)

var errCollectorUpdateRejected = errors.New("injected: the API server rejected the update")

// updateRejectingClient fails the real (non-dry-run) Update and lets every
// other call, including the dry-run update, through to the wrapped client.
type updateRejectingClient struct {
	client.Client
	rejected     int
}

func (c *updateRejectingClient) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	o := &client.UpdateOptions{}
	o.ApplyOptions(opts)
	if len(o.DryRun) == 0 {
		c.rejected++
		return errCollectorUpdateRejected
	}
	return c.Client.Update(ctx, obj, opts...)
}

// A failed OpenTelemetryCollector update must be returned to the caller so the
// component reconcile fails and is requeued. Logging and returning nil leaves
// the collector on the cluster with the old config while the InferenceService
// reports Ready.
func TestReconcile_UpdateErrorIsReturned(t *testing.T) {
	testScheme := runtime.NewScheme()
	require.NoError(t, otelv1beta1.AddToScheme(testScheme))

	existing := &otelv1beta1.OpenTelemetryCollector{
		ObjectMeta: metav1.ObjectMeta{Name: "test-service", Namespace: "default"},
		Spec: otelv1beta1.OpenTelemetryCollectorSpec{
			Mode: otelv1beta1.ModeDeployment,
		},
	}
	base := fake.NewClientBuilder().WithScheme(testScheme).WithObjects(existing).Build()

	otelConfig := v1beta1.OtelCollectorConfig{
		ScrapeInterval:         "15s",
		MetricReceiverEndpoint: "otel-collector:4317",
	}
	componentMeta := metav1.ObjectMeta{Name: "test-service", Namespace: "default"}

	rejecting := &updateRejectingClient{Client: base}
	reconciler, err := NewOtelReconciler(rejecting, testScheme, componentMeta, []string{}, otelConfig)
	require.NoError(t, err)

	err = reconciler.Reconcile(t.Context())
	require.Equal(t, 1, rejecting.rejected, "the desired collector differs from the existing one, so the update must be attempted")
	require.ErrorIs(t, err, errCollectorUpdateRejected)
}
