/*
Copyright 2022 The KServe Authors.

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
	logger "log"
	"os"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"

	"github.com/kserve/kserve/pkg/agent/mocks"
	"github.com/kserve/kserve/pkg/agent/storage"
	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/modelconfig"
)

var _ = Describe("Downloader", func() {
	var modelDir string
	var downloader *Downloader
	BeforeEach(func() {
		dir, err := os.MkdirTemp("", "example")
		if err != nil {
			logger.Fatal(err)
		}
		modelDir = dir
		logger.Printf("Creating temp dir %v\n", modelDir)
		zapLogger, _ := zap.NewProduction()
		sugar := zapLogger.Sugar()
		downloader = &Downloader{
			ModelDir: modelDir + "/test",
			Providers: map[storage.Protocol]storage.Provider{
				storage.S3: &storage.S3Provider{
					Client:         &mocks.MockS3Client{},
					TransferClient: &mocks.MockS3TransferClient{},
				},
			},
			Logger: sugar,
		}
	})
	AfterEach(func() {
		_ = os.RemoveAll(modelDir)
		logger.Printf("Deleted temp dir %v\n", modelDir)
	})

	Context("When protocol is invalid", func() {
		It("Should fail out and return error", func() {
			modelConfig := modelconfig.ModelConfig{
				Name: "model1",
				Spec: v1alpha1.ModelSpec{
					StorageURI: "sss://models/model1",
					Framework:  "sklearn",
				},
			}
			err := downloader.DownloadModel(modelConfig.Name, &modelConfig.Spec)
			Expect(err).Should(HaveOccurred())
		})
	})

	Context("When storage uri is empty", func() {
		It("Should fail out and return error", func() {
			modelConfig := modelconfig.ModelConfig{
				Name: "model1",
				Spec: v1alpha1.ModelSpec{
					StorageURI: "",
					Framework:  "sklearn",
				},
			}
			err := downloader.DownloadModel(modelConfig.Name, &modelConfig.Spec)
			Expect(err).Should(HaveOccurred())
		})
	})

	Context("When storage uri is invalid", func() {
		It("Should fail out and return error", func() {
			modelConfig := modelconfig.ModelConfig{
				Name: "model1",
				Spec: v1alpha1.ModelSpec{
					StorageURI: "s3:://models/model1",
					Framework:  "sklearn",
				},
			}
			err := downloader.DownloadModel(modelConfig.Name, &modelConfig.Spec)
			Expect(err).Should(HaveOccurred())
		})
	})

	Context("When the success file cannot be stat'ed for a reason other than ENOENT", func() {
		It("Should return the error instead of reporting the model as downloaded", func() {
			// Put a regular file where the model directory should be, so the
			// stat of the success file inside it fails with ENOTDIR rather
			// than ENOENT.
			require := func(err error) {
				Expect(err).ShouldNot(HaveOccurred())
			}
			require(os.MkdirAll(modelDir, 0o755))
			blocker := modelDir + "/test"
			require(os.WriteFile(blocker, []byte("not a directory"), 0o600))
			defer func() { _ = os.Remove(blocker) }()

			modelConfig := modelconfig.ModelConfig{
				Name: "model1",
				Spec: v1alpha1.ModelSpec{
					StorageURI: "s3://models/model1",
					Framework:  "sklearn",
				},
			}

			err := downloader.DownloadModel(modelConfig.Name, &modelConfig.Spec)
			Expect(err).Should(HaveOccurred())
			Expect(err.Error()).Should(ContainSubstring("failed to stat model success file"))
		})
	})

	Context("When the success file does not exist", func() {
		It("Should still attempt the download", func() {
			modelConfig := modelconfig.ModelConfig{
				Name: "model1",
				Spec: v1alpha1.ModelSpec{
					StorageURI: "sss://models/model1",
					Framework:  "sklearn",
				},
			}

			err := downloader.DownloadModel(modelConfig.Name, &modelConfig.Spec)
			Expect(err).Should(HaveOccurred())
			// The failure is the unsupported protocol, which is only reached
			// when the ENOENT branch still calls download().
			Expect(err.Error()).Should(ContainSubstring("failed to download model"))
		})
	})
})
