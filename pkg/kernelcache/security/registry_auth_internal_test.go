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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kserve/kserve/pkg/kernelcache/types"
)

func TestWithRegistryAuth(t *testing.T) {
	var gotUser, gotPassword string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, password, ok := r.BasicAuth(); ok {
			gotUser, gotPassword = user, password
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")

	dockerConfig := t.TempDir()
	t.Setenv("DOCKER_CONFIG", dockerConfig)
	require.NoError(t, os.WriteFile(filepath.Join(dockerConfig, "config.json"),
		[]byte(`{"auths":{"`+host+`":{"username":"ambient","password":"from-keychain"}}}`), 0o600))

	ref, err := name.ParseReference(host+"/team/cache:latest", name.Insecure)
	require.NoError(t, err)

	tests := map[string]struct {
		credentials  *types.RegistryCredentials
		wantUser     string
		wantPassword string
	}{
		"given credentials": {
			credentials:  &types.RegistryCredentials{Username: "unused", Password: "projected-token"},
			wantUser:     "unused",
			wantPassword: "projected-token",
		},
		"nil uses the ambient keychain": {
			wantUser:     "ambient",
			wantPassword: "from-keychain",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			gotUser, gotPassword = "", ""
			_, err := remote.Head(ref, remote.WithContext(t.Context()), withRegistryAuth(tt.credentials))
			require.Error(t, err) // the server rejects every request
			assert.Equal(t, tt.wantUser, gotUser)
			assert.Equal(t, tt.wantPassword, gotPassword)
		})
	}
}
