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

package llmisvc

import (
	"testing"

	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
)

func TestWarnOnChange(t *testing.T) {
	g := NewGomegaWithT(t)
	recorder := record.NewFakeRecorder(1)
	r := &LLMISVCReconciler{EventRecorder: recorder}
	expectSent := func(uid types.UID, reason, message string, want bool, step string) {
		r.warnOnChange(&v1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{UID: uid}}, reason, message)
		if !want {
			g.Expect(recorder.Events).To(BeEmpty(), step)
			return
		}
		g.Expect(recorder.Events).To(HaveLen(1), step)
		g.Expect(<-recorder.Events).To(Equal("Warning "+reason+" "+message), step)
	}

	expectSent("a", "Reason", "m1", true, "first pass")
	expectSent("a", "Reason", "m1", false, "unchanged")
	expectSent("a", "Other", "m1", true, "another reason")
	expectSent("b", "Reason", "m1", true, "another service")
	expectSent("a", "Reason", "m2", true, "changed")
	expectSent("a", "Reason", "", false, "problem gone")
	expectSent("a", "Reason", "m2", true, "problem back")

	r.forgetWarnings("a")
	expectSent("a", "Reason", "m2", true, "forgotten")
	expectSent("b", "Reason", "m1", false, "other service still remembered")
}
