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

package llmisvc

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	disaggregatedsetv1 "sigs.k8s.io/lws/api/disaggregatedset/v1"
	lwsapi "sigs.k8s.io/lws/api/leaderworkerset/v1"
)

func TestInfoMetricsCacheReadinessRunnableRunsOnFollowers(t *testing.T) {
	ready := &atomic.Bool{}
	runnable := newInfoMetricsCacheReadinessRunnable(syncedCache{}, ready)

	require.False(t, runnable.NeedLeaderElection())
	require.NoError(t, runnable.Start(context.Background()))
	require.True(t, ready.Load())
}

type syncedCache struct{}

func (syncedCache) WaitForCacheSync(context.Context) bool { return true }

func TestCachedMetricsOwnerKindsFollowClientOptions(t *testing.T) {
	opts := client.Options{Cache: &client.CacheOptions{
		DisableFor: []client.Object{&lwsapi.LeaderWorkerSet{}},
	}}

	require.Equal(t, []client.Object{&lwsapi.LeaderWorkerSet{}, &disaggregatedsetv1.DisaggregatedSet{}},
		cachedMetricsOwnerKinds(client.Options{}))
	require.Equal(t, []client.Object{&disaggregatedsetv1.DisaggregatedSet{}}, cachedMetricsOwnerKinds(opts))
	require.Equal(t, map[schema.GroupVersionKind]struct{}{
		lwsapi.GroupVersion.WithKind("LeaderWorkerSet"): {},
	}, unavailableMetricsOwnerGVKs(opts))
}
