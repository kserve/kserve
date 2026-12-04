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

package inferenceservice

import (
	corev1 "k8s.io/api/core/v1"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
)

var _ = ginkgo.Describe("client cache bypass options", func() {
	ginkgo.It("preserves defaults and appends additional bypass types", func() {
		defaults, err := NewClientOptions(cfg)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())

		additional := &corev1.Namespace{}
		options, err := NewClientOptions(cfg, additional)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(options.Cache.DisableFor).To(
			gomega.HaveLen(len(defaults.Cache.DisableFor) + 1),
		)
		gomega.Expect(options.Cache.DisableFor[:len(defaults.Cache.DisableFor)]).To(
			gomega.Equal(defaults.Cache.DisableFor),
		)
		gomega.Expect(options.Cache.DisableFor[len(defaults.Cache.DisableFor)]).To(gomega.BeIdenticalTo(additional))
	})
})
