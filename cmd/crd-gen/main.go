/*
Copyright 2023 The KServe Authors.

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

package main

import (
	"os"
	"path/filepath"

	"sigs.k8s.io/yaml"
)

type obj = map[string]interface{}

func removeCRDValidation(filename string) {
	data, err := os.ReadFile(filepath.Clean(filename)) //nolint:gosec // G703: path is a CLI argument to this build-time tool
	if err != nil {
		panic(err)
	}
	crd := make(obj)
	err = yaml.Unmarshal(data, &crd)
	if err != nil {
		panic(err)
	}
	spec := crd["spec"].(obj)
	versions := spec["versions"].([]interface{})
	version := versions[0].(obj)
	schema := version["schema"].(obj)["openAPIV3Schema"].(obj)
	// The first version is made schemaless below, so root-level CEL rules that
	// inspect spec or status fields would refer to fields the API server cannot
	// type-check in the minimal CRD.
	delete(schema, "x-kubernetes-validations")
	properties := schema["properties"].(obj)
	for k := range properties {
		if k == "spec" || k == "status" {
			properties[k] = obj{"type": "object", "x-kubernetes-preserve-unknown-fields": true, "x-kubernetes-map-type": "atomic"}
		}
	}
	data, err = yaml.Marshal(crd)
	if err != nil {
		panic(err)
	}
	err = os.WriteFile(filename, data, 0o600) //nolint:gosec // G703: path is a CLI argument to this build-time tool
	if err != nil {
		panic(err)
	}
}

func main() {
	switch os.Args[1] {
	case "removecrdvalidation":
		removeCRDValidation(os.Args[2])
	default:
		panic(os.Args[1])
	}
}
