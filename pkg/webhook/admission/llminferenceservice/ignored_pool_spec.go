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

package llminferenceservice

import (
	"context"
	"fmt"
	"net/http"

	"gomodules.xyz/jsonpatch/v2"
	admissionv1 "k8s.io/api/admission/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

const ignoredPoolSpecWarning = "spec.router.scheduler.pool.spec is ignored without extensionRef.name. Use pool: {}, or set the name to apply the spec"

// ignoredPoolSpecHandler removes an inline pool without an extensionRef from a v1alpha1 update, with a
// warning, when the service is stored with an empty pool. Earlier releases stored the empty pool for such a
// spec, so an unchanged manifest stays valid and ignored. The validating webhook rejects every other new one.
type ignoredPoolSpecHandler struct {
	reader  client.Reader
	decoder admission.Decoder
}

func (h *ignoredPoolSpecHandler) Handle(ctx context.Context, req admission.Request) admission.Response {
	if req.Operation != admissionv1.Update {
		return admission.Allowed("")
	}
	llmSvc := &v1alpha1.LLMInferenceService{}
	if err := h.decoder.Decode(req, llmSvc); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	// With a reference next to the spec, removing the spec would still change the stored pool.
	if router := llmSvc.Spec.Router; !router.PoolLacksExtensionRef() || router.Scheduler.Pool.Ref != nil {
		return admission.Allowed("")
	}

	// The old object in the request comes from the watch cache of the API server. After an upgrade it can
	// still be a conversion of the previous release, which showed a pool without a picker as an empty pool.
	key := types.NamespacedName{Namespace: req.Namespace, Name: req.Name}
	stored := &v1alpha2.LLMInferenceService{}
	if err := h.reader.Get(ctx, key, stored); err != nil {
		return admission.Errored(http.StatusInternalServerError, fmt.Errorf("failed to read the stored LLMInferenceService %s: %w", key, err))
	}
	if !hasEmptyPool(stored.Spec.Router) {
		return admission.Allowed("")
	}
	return admission.Patched("", jsonpatch.NewOperation("remove", "/spec/router/scheduler/pool/spec", nil)).
		WithWarnings(ignoredPoolSpecWarning)
}

func hasEmptyPool(router *v1alpha2.RouterSpec) bool {
	return router != nil && router.Scheduler != nil && router.Scheduler.Pool != nil &&
		*router.Scheduler.Pool == (v1alpha2.InferencePoolSpec{})
}
