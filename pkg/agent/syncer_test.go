/*
Copyright 2021 The KServe Authors.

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
	"errors"
	"os"
	"path/filepath"
	"testing"

	"go.uber.org/zap"
)

func TestSyncModelDirMissingRoot(t *testing.T) {
	modelDir := filepath.Join(t.TempDir(), "missing")
	models, err := SyncModelDir(modelDir, zap.NewNop().Sugar())
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected a missing-directory error, got %v", err)
	}
	if len(models) != 0 {
		t.Fatalf("unexpected recovered models: %v", models)
	}
}

func TestSyncModelDirRestoresValidMarkersBeforeMalformedMarker(t *testing.T) {
	modelDir := t.TempDir()
	logger := zap.NewNop().Sugar()
	models, err := SyncModelDir(modelDir, logger)
	if err != nil || len(models) != 0 {
		t.Fatalf("expected empty recovery, got %v and %v", models, err)
	}
	for name, contents := range map[string]string{
		"a-valid/SUCCESS.model":  "{\"storageUri\":\"s3://models/example\"}",
		"b-other/notes.txt":      "ignored",
		"c-broken/SUCCESS.model": "{",
	} {
		path := filepath.Join(modelDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	models, err = SyncModelDir(modelDir, logger)
	if err == nil {
		t.Fatal("expected a malformed marker error")
	}
	recovered := models["a-valid"]
	if len(models) != 1 || recovered.Spec == nil ||
		recovered.Spec.StorageURI != "s3://models/example" || !recovered.stale {
		t.Fatalf("expected the valid model to remain recovered, got %v", models)
	}
}

func TestSyncModelDirReturnsWalkError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission checks do not apply to root")
	}
	modelDir := t.TempDir()
	logger := zap.NewNop().Sugar()
	if err := os.MkdirAll(filepath.Join(modelDir, "a-valid"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelDir, "a-valid", "SUCCESS.model"), []byte(`{"storageUri":"s3://models/example"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(modelDir, "blocked")
	if err := os.MkdirAll(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(blocked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0o700) })

	// A walk that cannot read a directory hands the callback a nil FileInfo and a non-nil error.
	// Returning that error is the point: touching info first panics.
	if _, err := SyncModelDir(modelDir, logger); err == nil {
		t.Fatal("expected the walk error to be returned")
	}
}
