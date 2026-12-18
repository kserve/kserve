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
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/fsnotify/fsnotify"
	"github.com/google/go-cmp/cmp"
	"go.uber.org/zap"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/constants"
	"github.com/kserve/kserve/pkg/modelconfig"
)

type Watcher struct {
	configDir    string
	ModelTracker map[string]modelWrapper
	ModelEvents  chan ModelOp
	logger       *zap.SugaredLogger
}

func NewWatcher(configDir string, modelDir string, logger *zap.SugaredLogger) Watcher {
	modelTracker, err := SyncModelDir(modelDir, logger)
	if err != nil {
		logger.Errorf("Failed to sync model dir %v", err)
	}
	watcher := Watcher{
		configDir:    configDir,
		ModelTracker: modelTracker,
		logger:       logger,
	}
	modelConfigFile := filepath.Join(configDir, constants.ModelConfigFileName)
	var startupOps []ModelOp
	err = watcher.reconcileModelConfig(modelConfigFile, true, func(op ModelOp) {
		startupOps = append(startupOps, op)
	})
	if err != nil {
		logger.Errorf("Failed to sync model config file %v", err)
	}
	// The puller starts after construction and counts the queued startup work.
	watcher.ModelEvents = make(chan ModelOp, max(100, len(startupOps)))
	for _, op := range startupOps {
		watcher.ModelEvents <- op
	}
	return watcher
}

type modelWrapper struct {
	Spec  *v1alpha1.ModelSpec
	stale bool
}

func (w *Watcher) reconcileModelConfig(modelConfigFile string, initializing bool, emit func(ModelOp)) error {
	file, err := os.ReadFile(filepath.Clean(modelConfigFile))
	if err != nil {
		return err
	}
	var modelConfigs modelconfig.ModelConfigs
	if err := json.Unmarshal(file, &modelConfigs); err != nil {
		return err
	}
	w.reconcileModels(modelConfigs, initializing, emit)
	return nil
}

func (w *Watcher) enqueueModelOp(op ModelOp) {
	w.ModelEvents <- op
}

func (w *Watcher) Start() {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		w.logger.Error(err, "Failed to create model dir watcher")
		panic(err)
	}
	defer func(watcher *fsnotify.Watcher) {
		closeErr := watcher.Close()
		if closeErr != nil {
			w.logger.Error(closeErr, "Failed to close watcher")
		}
	}(watcher)
	if err = watcher.Add(w.configDir); err != nil {
		w.logger.Error(err, "Failed to add watcher config dir")
	}
	w.logger.Info("Start to watch model config event")
	done := make(chan bool)
	go func() {
		for {
			select {
			case event, ok := <-watcher.Events:
				if !ok {
					return
				}
				isCreate := event.Op&fsnotify.Create != 0
				eventPath := filepath.Clean(event.Name)
				isDataDir := filepath.Base(eventPath) == "..data"
				// TODO: Should we use atomic integer or timestamp??
				if isDataDir && isCreate {
					w.logger.Infof("Processing event %s", event)
					symlink, _ := filepath.EvalSymlinks(eventPath)
					modelConfigFile := filepath.Join(symlink, constants.ModelConfigFileName)
					err := w.reconcileModelConfig(modelConfigFile, false, w.enqueueModelOp)
					if err != nil {
						w.logger.Error(err, "Failed to sync model config file")
					}
				}
			case err, ok := <-watcher.Errors:
				if ok { // 'Errors' channel is not closed
					w.logger.Error(err, "watcher error")
				}
				if !ok {
					return
				}
			}
		}
	}()
	// Add a first create event to the channel to force initial sync
	watchPath := filepath.Join(w.configDir, "../data", constants.ModelConfigFileName)
	watcher.Events <- fsnotify.Event{
		Name: filepath.Join(w.configDir, "..data/"+constants.ModelConfigFileName),
		Op:   fsnotify.Create,
	}
	w.logger.Infof("Watching %s", watchPath)
	<-done
}

func (w *Watcher) reconcileModels(modelConfigs modelconfig.ModelConfigs, initializing bool, emit func(ModelOp)) {
	for _, modelConfig := range modelConfigs {
		name, spec := modelConfig.Name, modelConfig.Spec
		existing, exists := w.ModelTracker[name]
		switch {
		case !exists:
			// New - add
			w.ModelTracker[name] = modelWrapper{Spec: &spec}
			w.logger.Infof("adding model %s", name)
			emit(ModelOp{OnStartup: initializing, ModelName: name, Op: Add, Spec: &spec})
		case !cmp.Equal(spec, *existing.Spec):
			w.ModelTracker[name] = modelWrapper{
				Spec:  existing.Spec,
				stale: false,
			}
			// Changed - replace
			w.logger.Infof("removing model %s", name)
			emit(ModelOp{OnStartup: initializing, ModelName: name, Op: Remove})
			w.logger.Infof("adding model %s", name)
			emit(ModelOp{OnStartup: initializing, ModelName: name, Op: Add, Spec: &spec})
		default:
			// This model didn't change, mark the stale flag to false
			w.ModelTracker[name] = modelWrapper{
				Spec:  existing.Spec,
				stale: false,
			}
		}
	}
	for name, wrapper := range w.ModelTracker {
		if wrapper.stale {
			// Remove the models that are marked as stale
			delete(w.ModelTracker, name)
			w.logger.Infof("removing model %s", name)
			emit(ModelOp{OnStartup: initializing, ModelName: name, Op: Remove})
		} else {
			// Mark all the models as stale by default, when the next CREATE event is triggered
			// the watcher will mark stale: false to all the models that didn't change so they won't
			// be removed.
			w.ModelTracker[name] = modelWrapper{
				Spec:  wrapper.Spec,
				stale: true,
			}
		}
	}
}
