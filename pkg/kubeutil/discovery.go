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

package kubeutil

import (
	"sync"

	apierr "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
)

var gvResourcesCache sync.Map

// IsCrdAvailable checks if a given CRD is present in the cluster by verifying the
// existence of its API.
func IsCrdAvailable(config *rest.Config, groupVersion, kind string) (bool, error) {
	gvResources, err := GetAvailableResourcesForApi(config, groupVersion)
	if err != nil {
		return false, err
	}

	found := false
	if gvResources != nil {
		for _, crd := range gvResources.APIResources {
			if crd.Kind == kind {
				found = true
				break
			}
		}
	}

	return found, nil
}

// GetAvailableResourcesForApi returns the list of discovered resources that belong
// to the API specified in groupVersion. The first query to a specific groupVersion will
// query the cluster API server to discover the available resources and the discovered
// resources will be cached and returned to subsequent invocations to prevent additional
// queries to the API server.
func GetAvailableResourcesForApi(config *rest.Config, groupVersion string) (*metav1.APIResourceList, error) {
	if cached, ok := gvResourcesCache.Load(groupVersion); ok {
		return cached.(*metav1.APIResourceList), nil
	}

	discoveryClient, newClientErr := discovery.NewDiscoveryClientForConfig(config)
	if newClientErr != nil {
		return nil, newClientErr
	}

	gvResources, getGvResourcesErr := discoveryClient.ServerResourcesForGroupVersion(groupVersion)
	if getGvResourcesErr != nil && !apierr.IsNotFound(getGvResourcesErr) {
		return nil, getGvResourcesErr
	}

	SetAvailableResourcesForApi(groupVersion, gvResources)

	return gvResources, nil
}

// SetAvailableResourcesForApi stores the value of resources argument in the global cache
// of discovered API resources. This function should never be called directly. It is exported
// for usage in tests.
func SetAvailableResourcesForApi(groupVersion string, resources *metav1.APIResourceList) {
	gvResourcesCache.Store(groupVersion, resources)
}

// ResetAPIResourceDiscoveryCacheForTest clears cached discovery between test clusters.
func ResetAPIResourceDiscoveryCacheForTest() {
	gvResourcesCache.Clear()
}
