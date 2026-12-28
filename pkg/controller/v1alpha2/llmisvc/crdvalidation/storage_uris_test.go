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

package crdvalidation_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

var _ = Describe("LLMInferenceService storageUris", func() {
	const base = "  - uri: oci://registry.example.com/base:v1\n    mountPath: /mnt/models\n"
	const draft = "  - uri: oci://registry.example.com/draft:v1\n    mountPath: /mnt/models-spec/draft\n"

	DescribeTable("validates the model source", func(ctx SpecContext, version, modelSpec, storageURIs, rejection string) {
		const manifest = `kind: LLMInferenceService
metadata:
  name: storage-uris-test
  namespace: default
spec:
  model:
    name: base-model
`
		resource := &unstructured.Unstructured{}
		Expect(yaml.Unmarshal([]byte("apiVersion: serving.kserve.io/"+version+"\n"+manifest+modelSpec+storageURIs), resource)).To(Succeed())
		err := envTest.Create(ctx, resource, client.DryRunAll)
		if rejection == "" {
			Expect(err).NotTo(HaveOccurred())
		} else {
			Expect(err).To(MatchError(ContainSubstring(rejection)))
		}
	},
		Entry("a single legacy URI", "v1alpha2", "    uri: oci://registry.example.com/base:v1\n", "", ""),
		Entry("two OCI sources", "v1alpha2", "", "  storageUris:\n"+draft+base, ""),
		Entry("a default base mount", "v1alpha2", "", "  storageUris:\n"+draft+"  - uri: oci://registry.example.com/base:v1\n", ""),
		Entry("both source forms", "v1alpha2", "    uri: oci://registry.example.com/base:v1\n", "  storageUris:\n"+base+draft, "mutually exclusive"),
		Entry("without a base mount", "v1alpha2", "", "  storageUris:\n"+draft, "exactly one base model"),
		Entry("two base mounts", "v1alpha2", "", "  storageUris:\n"+base+base, "exactly one base model"),
		Entry("without a model source", "v1alpha2", "", "", "spec.model.uri or spec.storageUris is required"),
	)
})
