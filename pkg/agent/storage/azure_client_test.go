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

package storage

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"

	"github.com/onsi/gomega"

	"github.com/kserve/kserve/pkg/credentials/azure"
)

// unsetAzureEnv clears every Azure variable the client reads, so that the
// test does not pick up credentials from the machine running it.
func unsetAzureEnv(t *testing.T) {
	t.Helper()
	for _, key := range azure.AzureEnvKeys {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInitializeAzureClientSignsWithStorageAccessKey(t *testing.T) {
	accountKey := base64.StdEncoding.EncodeToString([]byte("not-a-real-storage-account-key"))

	testCases := map[string]struct {
		accountName string
		servicePath string
		wantAccount string
	}{
		"account from AZURE_ACCOUNT_NAME": {
			accountName: "logacct",
			servicePath: "/",
			wantAccount: "logacct",
		},
		"account from the service url path of an IP endpoint": {
			servicePath: "/devstoreaccount1/",
			wantAccount: "devstoreaccount1",
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			g := gomega.NewGomegaWithT(t)

			var mu sync.Mutex
			var authHeaders []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				authHeaders = append(authHeaders, r.Header.Get("Authorization"))
				mu.Unlock()
				w.WriteHeader(http.StatusCreated)
			}))
			defer server.Close()

			unsetAzureEnv(t)
			t.Setenv(azure.AzureServiceUrl, server.URL+tc.servicePath)
			t.Setenv(azure.AzureStorageAccessKey, accountKey)
			if tc.accountName != "" {
				t.Setenv(azure.AzureAccountName, tc.accountName)
			}

			client, err := initializeAzureClient()
			g.Expect(err).ToNot(gomega.HaveOccurred())

			_, err = client.UploadBuffer(t.Context(), "logs", "default/isvc/predictor/1-request.json", []byte(`{}`), nil)
			g.Expect(err).ToNot(gomega.HaveOccurred())

			mu.Lock()
			defer mu.Unlock()
			g.Expect(authHeaders).To(gomega.HaveLen(1))
			g.Expect(authHeaders[0]).To(gomega.HavePrefix("SharedKey " + tc.wantAccount + ":"))
		})
	}
}

func TestInitializeAzureClientWithoutKeyOrToken(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	unsetAzureEnv(t)
	t.Setenv(azure.AzureAccountName, "logacct")
	t.Setenv(azure.AzureTenantId, "00000000-0000-0000-0000-000000000000")
	t.Setenv(azure.AzureClientId, "00000000-0000-0000-0000-000000000001")
	t.Setenv(azure.AzureClientSecret, "client-secret")

	// Service principal credentials alone are enough to build a client.
	client, err := initializeAzureClient()
	g.Expect(err).ToNot(gomega.HaveOccurred())
	g.Expect(client).ToNot(gomega.BeNil())
}

func TestAzureAccountName(t *testing.T) {
	testCases := map[string]struct {
		accountName string
		serviceUrl  string
		want        string
		wantErr     bool
	}{
		"AZURE_ACCOUNT_NAME wins":  {accountName: "fromenv", serviceUrl: "https://other.blob.core.windows.net/", want: "fromenv"},
		"public endpoint host":     {serviceUrl: "https://myacct.blob.core.windows.net/", want: "myacct"},
		"sovereign cloud host":     {serviceUrl: "https://myacct.blob.core.chinacloudapi.cn", want: "myacct"},
		"azurite on localhost":     {serviceUrl: "http://localhost:10000/devstoreaccount1", want: "devstoreaccount1"},
		"ip endpoint without path": {serviceUrl: "http://127.0.0.1:10000/", wantErr: true},
	}
	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			g := gomega.NewGomegaWithT(t)
			unsetAzureEnv(t)
			if tc.accountName != "" {
				t.Setenv(azure.AzureAccountName, tc.accountName)
			}
			got, err := azureAccountName(tc.serviceUrl)
			if tc.wantErr {
				g.Expect(err).To(gomega.HaveOccurred())
				return
			}
			g.Expect(err).ToNot(gomega.HaveOccurred())
			g.Expect(got).To(gomega.Equal(tc.want))
		})
	}
}
