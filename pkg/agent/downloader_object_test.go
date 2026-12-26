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

package agent

import (
	"path/filepath"
	"testing"

	"github.com/onsi/gomega"
	"go.uber.org/zap"

	"github.com/kserve/kserve/pkg/agent/mocks"
	"github.com/kserve/kserve/pkg/agent/storage"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
)

func TestDownloadModelObjectPaths(t *testing.T) {
	const key = "models/iris/model.joblib"
	scenarios := map[string]string{
		"single object":                   key,
		"folder with a trailing slash":    "models/iris/",
		"folder without a trailing slash": "models/iris",
	}
	for name, path := range scenarios {
		for _, protocol := range []storage.Protocol{storage.S3, storage.GCS} {
			t.Run(name+" "+string(protocol), func(t *testing.T) {
				g := gomega.NewGomegaWithT(t)
				gcs := mocks.NewMockClient()
				bucket := gcs.Bucket("bucket")
				g.Expect(bucket.Create(t.Context(), "project", nil)).To(gomega.Succeed())
				_, err := bucket.Object(key).NewWriter(t.Context()).Write([]byte("model"))
				g.Expect(err).NotTo(gomega.HaveOccurred())

				modelDir := t.TempDir()
				downloader := &Downloader{
					ModelDir: modelDir,
					Providers: map[storage.Protocol]storage.Provider{
						storage.GCS: &storage.GCSProvider{Client: gcs},
						storage.S3: &storage.S3Provider{
							Client:         &mocks.MockS3PaginatedClient{Pages: [][]string{{key}}},
							TransferClient: &mocks.MockS3TransferClient{},
						},
					},
					Logger: zap.NewNop().Sugar(),
				}
				spec := &v1alpha1.ModelSpec{StorageURI: string(protocol) + "bucket/" + path, Framework: "sklearn"}

				g.Expect(downloader.DownloadModel("iris", spec)).To(gomega.Succeed())
				g.Expect(filepath.Join(modelDir, "iris", "model.joblib")).To(gomega.BeARegularFile())
				g.Expect(filepath.Join(modelDir, "iris", "SUCCESS."+storage.AsSha256(spec))).To(gomega.BeARegularFile())
			})
		}
	}
}
