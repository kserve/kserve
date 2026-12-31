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
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gstorage "cloud.google.com/go/storage"
	"github.com/googleapis/google-cloud-go-testing/storage/stiface"
	"github.com/onsi/gomega"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

type gcsTestTransport func(*http.Request) (*http.Response, error)

func (f gcsTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func gcsTestResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

func newGCSTestProvider(t *testing.T, transport gcsTestTransport) *GCSProvider {
	t.Helper()
	g := gomega.NewWithT(t)
	t.Setenv("STORAGE_EMULATOR_HOST", "")
	client, err := gstorage.NewClient(t.Context(), option.WithoutAuthentication(),
		option.WithHTTPClient(&http.Client{Transport: transport}), gstorage.WithXMLReads())
	g.Expect(err).NotTo(gomega.HaveOccurred())
	t.Cleanup(func() { g.Expect(client.Close()).To(gomega.Succeed()) })
	return &GCSProvider{Client: stiface.AdaptClient(client)}
}

func TestGCSDownloadModelGeneration(t *testing.T) {
	const (
		generation = "9007199254740993"
		modelURI   = "gs://models/nested/model.bin"
		body       = "retained model bytes"
	)
	for _, tc := range []struct {
		name        string
		status      int
		badChecksum bool
	}{
		{name: "retained generation", status: http.StatusOK},
		{name: "missing generation", status: http.StatusNotFound},
		{name: "denied read", status: http.StatusForbidden},
		{name: "corrupt download", status: http.StatusOK, badChecksum: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			requests := 0
			provider := newGCSTestProvider(t, func(req *http.Request) (*http.Response, error) {
				requests++
				g.Expect(req.Method).To(gomega.Equal(http.MethodGet))
				g.Expect(req.URL.Path).To(gomega.Equal("/models/nested/model.bin"))
				g.Expect(req.URL.Query()["generation"]).To(gomega.Equal([]string{generation}))
				response := gcsTestResponse(tc.status, body)
				if tc.badChecksum {
					response.Header.Set("X-Goog-Hash", "crc32c=AAAAAA==")
				}
				return response, nil
			})

			modelDir := t.TempDir()
			destination := filepath.Join(modelDir, "model")
			g.Expect(os.WriteFile(destination, []byte("previous local model"), 0o600)).To(gomega.Succeed())

			err := provider.DownloadModelGeneration(t.Context(), modelDir, "model", modelURI, generation)
			want := "previous local model"
			switch {
			case tc.badChecksum:
				g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("CRC")))
			case tc.status == http.StatusOK:
				g.Expect(err).NotTo(gomega.HaveOccurred())
				want = body
			case tc.status == http.StatusNotFound:
				g.Expect(err).To(gomega.MatchError(gstorage.ErrObjectNotExist))
			case tc.status == http.StatusForbidden:
				var apiErr *googleapi.Error
				g.Expect(errors.As(err, &apiErr)).To(gomega.BeTrue())
				g.Expect(apiErr.Code).To(gomega.Equal(http.StatusForbidden))
			}
			g.Expect(requests).To(gomega.Equal(1))
			g.Expect(os.ReadFile(filepath.Clean(destination))).To(gomega.Equal([]byte(want)))
			entries, err := os.ReadDir(modelDir)
			g.Expect(err).NotTo(gomega.HaveOccurred())
			g.Expect(entries).To(gomega.HaveLen(1))
		})
	}
}

func TestGCSDownloadModelGenerationRejectsInvalidInput(t *testing.T) {
	for _, tc := range []struct {
		uri        string
		generation string
	}{
		{uri: "gs://models/model.bin", generation: ""},
		{uri: "gs://models/model.bin", generation: "0"},
		{uri: "gs://models/model.bin", generation: "-1"},
		{uri: "gs://models/model.bin", generation: "+1"},
		{uri: "gs://models/model.bin", generation: "1e3"},
		{uri: "gs://models/model.bin", generation: " 1"},
		{uri: "gs://models/model.bin", generation: "9223372036854775808"},
		{uri: "gs://models", generation: "1"},
		{uri: "gs://models/", generation: "1"},
		{uri: "gs://models/folder/", generation: "1"},
		{uri: "gs:///model.bin", generation: "1"},
		{uri: "s3://models/model.bin", generation: "1"},
	} {
		t.Run(tc.uri+" generation="+tc.generation, func(t *testing.T) {
			g := gomega.NewWithT(t)
			// An SDK call would dereference the nil client.
			provider := &GCSProvider{}
			modelDir := t.TempDir()
			g.Expect(provider.DownloadModelGeneration(t.Context(), modelDir, "model", tc.uri, tc.generation)).
				NotTo(gomega.Succeed())
			g.Expect(os.ReadDir(modelDir)).To(gomega.BeEmpty())
		})
	}
}

func TestGCSDownloadModelUnpinned(t *testing.T) {
	for _, tc := range []struct {
		name       string
		prefix     string
		pageTokens []string
		keys       []string
	}{
		{
			name: "exact object", prefix: "nested/model.bin",
			pageTokens: []string{""}, keys: []string{"nested/model.bin"},
		},
		{
			name: "paginated prefix", prefix: "nested/",
			pageTokens: []string{"", "next"}, keys: []string{"nested/model.bin", "nested/config.json"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			var pageTokens []string
			var keys []string
			provider := newGCSTestProvider(t, func(req *http.Request) (*http.Response, error) {
				g.Expect(req.Method).To(gomega.Equal(http.MethodGet))
				query := req.URL.Query()
				g.Expect(query.Has("generation")).To(gomega.BeFalse())
				switch req.URL.Path {
				case "/storage/v1/b/models/o":
					g.Expect(query.Get("prefix")).To(gomega.Equal(tc.prefix))
					page := query.Get("pageToken")
					pageTokens = append(pageTokens, page)
					if page == "next" {
						return gcsTestResponse(http.StatusOK, `{"items":[{"bucket":"models","name":"nested/config.json"}]}`), nil
					}
					if len(tc.pageTokens) > 1 {
						return gcsTestResponse(http.StatusOK, `{"items":[{"bucket":"models","name":"nested/model.bin"}],"nextPageToken":"next"}`), nil
					}
					return gcsTestResponse(http.StatusOK, `{"items":[{"bucket":"models","name":"nested/model.bin"}]}`), nil
				default:
					keys = append(keys, strings.TrimPrefix(req.URL.Path, "/models/"))
					return gcsTestResponse(http.StatusOK, req.URL.Path), nil
				}
			})

			modelDir := t.TempDir()
			g.Expect(provider.DownloadModel(modelDir, "model", "gs://models/"+tc.prefix)).To(gomega.Succeed())
			g.Expect(pageTokens).To(gomega.Equal(tc.pageTokens))
			g.Expect(keys).To(gomega.Equal(tc.keys))
			for _, key := range tc.keys {
				destination := filepath.Join(modelDir, "model", strings.TrimPrefix(key, tc.prefix))
				g.Expect(os.ReadFile(filepath.Clean(destination))).To(gomega.Equal([]byte("/models/" + key)))
			}
		})
	}
}
