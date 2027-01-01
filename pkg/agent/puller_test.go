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
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/modelconfig"
)

func TestParseConfigMarksStartupRemovalsAsStartup(t *testing.T) {
	for _, initializing := range []bool{true, false} {
		name := "initializing=false"
		if initializing {
			name = "initializing=true"
		}
		t.Run(name, func(t *testing.T) {
			watcher := Watcher{
				ModelTracker: map[string]modelWrapper{
					"stale-model": {Spec: &v1alpha1.ModelSpec{}, stale: true},
				},
				ModelEvents: make(chan ModelOp, 1),
				logger:      zap.NewNop().Sugar(),
			}

			watcher.parseConfig(modelconfig.ModelConfigs{}, initializing)

			select {
			case op := <-watcher.ModelEvents:
				if op.Op != Remove || op.ModelName != "stale-model" {
					t.Fatalf("unexpected model op: %+v", op)
				}
				if op.OnStartup != initializing {
					t.Fatalf("OnStartup = %v, want %v", op.OnStartup, initializing)
				}
			default:
				t.Fatal("expected a Remove event for the stale model")
			}
		})
	}
}

func TestProcessCommandsReturnsWhenCompletionsChannelCloses(t *testing.T) {
	completions := make(chan *ModelOp)
	close(completions)

	puller := Puller{
		channelMap:  map[string]*ModelChannel{},
		completions: completions,
		opStats:     map[string]map[OpType]int{},
		logger:      zap.NewNop().Sugar(),
	}

	commands := make(chan ModelOp)
	close(commands)

	done := make(chan struct{})
	go func() {
		puller.processCommands(commands)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("processCommands did not return after the completions channel closed")
	}
}

func TestStartPullerCompletesStartupRemoveOp(t *testing.T) {
	commands := make(chan ModelOp, 1)
	commands <- ModelOp{
		OnStartup: true,
		ModelName: "missing-model",
		Op:        Remove,
	}
	close(commands)

	downloader := &Downloader{ModelDir: t.TempDir()}
	done := make(chan struct{})
	go func() {
		StartPullerAndProcessModels(downloader, commands, zap.NewNop().Sugar())
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("StartPullerAndProcessModels deadlocked on a startup Remove op")
	}
}
