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

package placement

import (
	"fmt"
	"maps"
	"slices"
)

// RoleResult is how a role's requirements fit. A role is a workload whose pods
// need their own nodes, named by the caller. Its requirements are
// alternatives, and the first one that fits wins.
type RoleResult struct {
	Result
	// Requirement indexes the alternative that fits, or is -1 when none does or
	// the role has none.
	Requirement int
}

// MatchRole matches a role's alternatives in order and stops at the first that
// fits. A role without requirements fits any cluster, even one without nodes,
// while an empty alternative needs a node, so without nodes it is Unknown. When
// none fits, the result is Unknown if any alternative is, with what any of them
// misses, and NoMatchingNodes otherwise.
func (m *Matcher) MatchRole(alternatives []NodeRequirement) (RoleResult, error) {
	if len(alternatives) == 0 {
		return RoleResult{Result: Result{Fit: FitCompatible}, Requirement: -1}, nil
	}

	combined := RoleResult{Result: Result{Fit: FitNoMatchingNodes}, Requirement: -1}
	for i, req := range alternatives {
		result, err := m.Match(req)
		if err != nil {
			return RoleResult{}, fmt.Errorf("requirement %d: %w", i, err)
		}
		if result.Fit == FitCompatible {
			return RoleResult{Result: result, Requirement: i}, nil
		}
		if result.Fit == FitUnknown {
			combined.Fit = FitUnknown
		}
		combined.MissingLabels = append(combined.MissingLabels, result.MissingLabels...)
	}
	slices.Sort(combined.MissingLabels)
	combined.MissingLabels = slices.Compact(combined.MissingLabels)
	return combined, nil
}

// MatchRoles matches each role's alternatives.
func (m *Matcher) MatchRoles(roles map[string][]NodeRequirement) (map[string]RoleResult, error) {
	results := make(map[string]RoleResult, len(roles))
	for _, role := range slices.Sorted(maps.Keys(roles)) {
		result, err := m.MatchRole(roles[role])
		if err != nil {
			return nil, fmt.Errorf("role %s: %w", role, err)
		}
		results[role] = result
	}
	return results, nil
}

// CombineRoles is the fit of a candidate whose roles fit as given: Compatible
// only when every role is, NoMatchingNodes when any role is, and Unknown
// otherwise.
func CombineRoles(results map[string]RoleResult) Fit {
	fit := FitCompatible
	for _, result := range results {
		switch result.Fit {
		case FitNoMatchingNodes:
			return FitNoMatchingNodes
		case FitUnknown:
			fit = FitUnknown
		}
	}
	return fit
}
