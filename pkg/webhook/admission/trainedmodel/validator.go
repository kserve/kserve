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

package trainedmodel

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kserve/kserve/pkg/apis/serving/v1alpha1"
	"github.com/kserve/kserve/pkg/types"
	"github.com/kserve/kserve/pkg/utils"
)

// regular expressions for validation of isvc name
const (
	CommaSpaceSeparator                 = ", "
	TmNameFmt                    string = "[a-zA-Z0-9_-]+"
	InvalidTmNameFormatError            = "the Trained Model \"%s\" is invalid: a Trained Model name must consist of alphanumeric characters, '_', or '-'. (e.g. \"my-Name\" or \"abc_123\", regex used for validation is '%s')"
	InvalidStorageUriFormatError        = "the Trained Model \"%s\" storageUri field is invalid. The storage uri must start with one of the prefixes: %s. (the storage uri given is \"%s\")"
	InvalidTmMemoryModification         = "the Trained Model \"%s\" memory field is immutable. The memory was \"%s\" but it is updated to \"%s\""
)

var (
	// log is for logging in this package.
	tmLogger = logf.Log.WithName("trainedmodel-alpha1-validator")
	// regular expressions for validation of tm name
	TmRegexp = regexp.MustCompile("^" + TmNameFmt + "$")
	// protocols that are accepted by storage uri
	StorageUriProtocols = strings.Join(types.GetAllStorageProtocols(), CommaSpaceSeparator)
)

// TrainedModelValidator is responsible for setting default values on the TrainedModel resources
// when created or updated.
type TrainedModelValidator struct{}

// +kubebuilder:webhook:verbs=create;update,path=/validate-trainedmodel,mutating=false,failurePolicy=fail,groups=serving.kserve.io,resources=trainedmodels,versions=v1alpha1,name=trainedmodel.kserve-webhook-server.validator

var _ admission.Validator[*v1alpha1.TrainedModel] = &TrainedModelValidator{}

// ValidateCreate implements webhook.Validator so a webhook will be registered for the type
func (v *TrainedModelValidator) ValidateCreate(ctx context.Context, tm *v1alpha1.TrainedModel) (admission.Warnings, error) {
	tmLogger.Info("validate create", "name", tm.Name)
	return nil, utils.FirstNonNilError([]error{
		validateTrainedModel(tm),
	})
}

// ValidateUpdate implements webhook.Validator so a webhook will be registered for the type
func (v *TrainedModelValidator) ValidateUpdate(ctx context.Context, oldTm, newTm *v1alpha1.TrainedModel) (admission.Warnings, error) {
	if newTm.GetDeletionTimestamp() != nil {
		return nil, nil
	}
	tmLogger.Info("validate update", "name", newTm.Name)

	return nil, utils.FirstNonNilError([]error{
		validateTrainedModel(newTm),
		validateMemorySpecNotModified(newTm, oldTm),
	})
}

// ValidateDelete implements webhook.Validator so a webhook will be registered for the type
func (v *TrainedModelValidator) ValidateDelete(ctx context.Context, tm *v1alpha1.TrainedModel) (admission.Warnings, error) {
	tmLogger.Info("validate delete", "name", tm.Name)
	return nil, nil
}

// Validates ModelSpec memory is not modified from previous TrainedModel state
func validateMemorySpecNotModified(tm, oldTm *v1alpha1.TrainedModel) error {
	newTmMemory := tm.Spec.Model.Memory
	oldTmMemory := oldTm.Spec.Model.Memory
	if !newTmMemory.Equal(oldTmMemory) {
		return fmt.Errorf(InvalidTmMemoryModification, tm.Name, oldTmMemory.String(), newTmMemory.String())
	}
	return nil
}

// Validates format of TrainedModel's fields
func validateTrainedModel(tm *v1alpha1.TrainedModel) error {
	return utils.FirstNonNilError([]error{
		validateTrainedModelName(tm),
		validateStorageURI(tm),
	})
}

// Validates format for TrainedModel's name
func validateTrainedModelName(tm *v1alpha1.TrainedModel) error {
	if !TmRegexp.MatchString(tm.Name) {
		return fmt.Errorf(InvalidTmNameFormatError, tm.Name, TmRegexp)
	}
	return nil
}

// Validates TrainModel's storageURI
func validateStorageURI(tm *v1alpha1.TrainedModel) error {
	if !utils.IsPrefixSupported(tm.Spec.Model.StorageURI, types.GetAllStorageProtocols()) {
		return fmt.Errorf(InvalidStorageUriFormatError, tm.Name, StorageUriProtocols, tm.Spec.Model.StorageURI)
	}
	return nil
}
