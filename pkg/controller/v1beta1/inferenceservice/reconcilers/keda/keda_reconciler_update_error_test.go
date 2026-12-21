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

package keda

import (
	"context"
	"errors"
	"testing"

	kedav1alpha1 "github.com/kedacore/keda/v2/apis/keda/v1alpha1"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
)

var errUpdateRejected = errors.New("injected: the API server rejected the update")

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
		return errUpdateRejected
	}
	return c.Client.Update(ctx, obj, opts...)
}

// A failed ScaledObject update must be returned to the caller so the
// component reconcile fails, the InferenceService status is updated and the
// request is requeued. Logging and returning nil leaves the autoscaler on the
// cluster with the old spec while the InferenceService reports Ready.
func TestReconcile_UpdateErrorIsReturned(t *testing.T) {
	require.NoError(t, kedav1alpha1.AddToScheme(scheme.Scheme))
	base := fake.NewClientBuilder().WithScheme(scheme.Scheme).Build()

	componentMeta := metav1.ObjectMeta{Name: "test-component", Namespace: "test-namespace"}
	componentExt := &v1beta1.ComponentExtensionSpec{
		MinReplicas: ptr.To(int32(1)),
		MaxReplicas: 3,
	}

	rejecting := &updateRejectingClient{Client: base}
	r, err := NewKedaReconciler(rejecting, scheme.Scheme, componentMeta, componentExt, &corev1.ConfigMap{})
	require.NoError(t, err)

	existing := &kedav1alpha1.ScaledObject{
		ObjectMeta: metav1.ObjectMeta{Name: "test-component", Namespace: "test-namespace"},
		Spec: kedav1alpha1.ScaledObjectSpec{
			MinReplicaCount: ptr.To(int32(1)),
			MaxReplicaCount: ptr.To(int32(5)),
		},
	}
	require.NoError(t, base.Create(t.Context(), existing))

	err = r.Reconcile(t.Context())
	require.Equal(t, 1, rejecting.rejected, "the desired ScaledObject differs from the existing one, so the update must be attempted")
	require.ErrorIs(t, err, errUpdateRejected)
}
