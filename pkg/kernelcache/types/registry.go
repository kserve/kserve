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

package types

import "net/http"

// RegistrySettings contains the registry client settings shared by signing
// and verification requests.
type RegistrySettings struct {
	// RegistryTransport supplies the configured registry TLS transport. Nil uses
	// the default transport.
	RegistryTransport http.RoundTripper

	// RegistryCredentials authenticates to the registry of the image reference. Nil
	// uses the ambient keychain.
	RegistryCredentials *RegistryCredentials

	// RegistryInsecure allows plain HTTP registry references for an explicit
	// registry.insecure configuration.
	RegistryInsecure bool
}

// RegistryCredentials is the basic auth pair for one registry.
type RegistryCredentials struct {
	Username string
	Password string `json:"-"`
}

// String leaves out the password, which is a ServiceAccount token.
func (c RegistryCredentials) String() string {
	return c.Username + ":<redacted>"
}
