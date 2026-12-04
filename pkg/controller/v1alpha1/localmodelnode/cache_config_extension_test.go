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

package localmodelnode

import (
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestNewClientOptionsAdditionalCacheBypassTypes(t *testing.T) {
	additional := &corev1.Namespace{}
	defaults := NewClientOptions()
	options := NewClientOptions(additional)

	if got, want := len(options.Cache.DisableFor), len(defaults.Cache.DisableFor)+1; got != want {
		t.Fatalf("got %d bypass types, want %d", got, want)
	}
	if !reflect.DeepEqual(options.Cache.DisableFor[:len(defaults.Cache.DisableFor)], defaults.Cache.DisableFor) {
		t.Fatal("adding a bypass type changed the default bypass list")
	}
	if got := options.Cache.DisableFor[len(defaults.Cache.DisableFor)]; got != additional {
		t.Fatalf("got additional bypass type %T, want the supplied Namespace", got)
	}
}
