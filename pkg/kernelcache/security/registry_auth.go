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

package security

import (
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/kserve/kserve/pkg/kernelcache/types"
)

// withRegistryAuth authenticates with the given credentials, or with the ambient keychain when they are nil.
func withRegistryAuth(credentials *types.RegistryCredentials) remote.Option {
	if credentials == nil {
		return remote.WithAuthFromKeychain(authn.DefaultKeychain)
	}
	return remote.WithAuth(authn.FromConfig(authn.AuthConfig{
		Username: credentials.Username,
		Password: credentials.Password,
	}))
}
