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
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	gstorage "cloud.google.com/go/storage"
	"github.com/onsi/gomega"

	"github.com/kserve/kserve/pkg/agent/mocks"
)

func TestGCSDownloadModelFolderPlaceholder(t *testing.T) {
	const contents = "model contents"
	scenarios := map[string]struct {
		objects  map[string]string
		uri      string
		expected []string
		err      error
	}{
		"folder without a trailing slash": {
			objects:  map[string]string{"models/bert/": "", "models/bert/model.pt": contents},
			uri:      "gs://bucket/models/bert",
			expected: []string{"model.pt"},
		},
		"folder with a trailing slash": {
			objects:  map[string]string{"models/bert/": "", "models/bert/model.pt": contents},
			uri:      "gs://bucket/models/bert/",
			expected: []string{"model.pt"},
		},
		"nested folder": {
			objects:  map[string]string{"models/bert/vocab/": "", "models/bert/vocab/en.txt": contents, "models/bert/model.pt": contents},
			uri:      "gs://bucket/models/bert/",
			expected: []string{"model.pt", "vocab/en.txt"},
		},
		"empty folder": {
			objects: map[string]string{"models/bert/": ""},
			uri:     "gs://bucket/models/bert/",
			err:     gstorage.ErrObjectNotExist,
		},
	}
	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			g := gomega.NewGomegaWithT(t)
			client := mocks.NewMockClient()
			bucket := client.Bucket("bucket")
			g.Expect(bucket.Create(t.Context(), "project", nil)).To(gomega.Succeed())
			for object, data := range scenario.objects {
				_, err := bucket.Object(object).NewWriter(t.Context()).Write([]byte(data))
				g.Expect(err).NotTo(gomega.HaveOccurred())
			}

			modelDir := t.TempDir()
			err := (&GCSProvider{Client: client}).DownloadModel(modelDir, "bert", scenario.uri)
			if scenario.err != nil {
				g.Expect(err).To(gomega.MatchError(scenario.err))
				return
			}
			g.Expect(err).NotTo(gomega.HaveOccurred())
			files := []string{}
			root := filepath.Join(modelDir, "bert")
			g.Expect(filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return err
				}
				data, err := os.ReadFile(filepath.Clean(path))
				if err != nil {
					return err
				}
				g.Expect(string(data)).To(gomega.Equal(contents))
				file, err := filepath.Rel(root, path)
				files = append(files, filepath.ToSlash(file))
				return err
			})).To(gomega.Succeed())
			g.Expect(files).To(gomega.ConsistOf(scenario.expected))
		})
	}
}
