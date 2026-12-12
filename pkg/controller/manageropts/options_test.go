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

package manageropts_test

import (
	"errors"
	"testing"

	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kserve/kserve/pkg/controller/manageropts"
)

func TestApply(t *testing.T) {
	g := gomega.NewWithT(t)
	existing := &corev1.Secret{}
	scheme := runtime.NewScheme()
	opts := ctrl.Options{
		Scheme: scheme,
		Client: client.Options{Cache: &client.CacheOptions{DisableFor: []client.Object{existing}}},
	}
	extra := &corev1.Namespace{}

	g.Expect(manageropts.Apply(&opts,
		manageropts.WithSchemes(corev1.AddToScheme),
		manageropts.WithDirectReads(extra),
	)).To(gomega.Succeed())

	g.Expect(opts.Client.Cache.DisableFor).To(gomega.Equal([]client.Object{existing, extra}))
	g.Expect(scheme.Recognizes(corev1.SchemeGroupVersion.WithKind("Namespace"))).To(gomega.BeTrue())
}

func TestWithDirectReadsWithoutClientCache(t *testing.T) {
	g := gomega.NewWithT(t)
	opts := ctrl.Options{}
	g.Expect(manageropts.WithDirectReads(&corev1.Namespace{})(&opts)).To(gomega.Succeed())
	g.Expect(opts.Client.Cache.DisableFor).To(gomega.HaveLen(1))
}

func TestWithSchemesRefusesGlobalScheme(t *testing.T) {
	g := gomega.NewWithT(t)
	g.Expect(manageropts.WithSchemes(corev1.AddToScheme)(&ctrl.Options{})).NotTo(gomega.Succeed())
}

func TestApplyStopsAtFirstError(t *testing.T) {
	g := gomega.NewWithT(t)
	boom := errors.New("boom")
	ran := false
	err := manageropts.Apply(&ctrl.Options{},
		func(*ctrl.Options) error { return boom },
		func(*ctrl.Options) error { ran = true; return nil },
	)
	g.Expect(err).To(gomega.MatchError(boom))
	g.Expect(ran).To(gomega.BeFalse())
}
