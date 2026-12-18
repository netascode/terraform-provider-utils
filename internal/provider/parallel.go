// Copyright © 2022 Cisco Systems, Inc. and its affiliates.
// All rights reserved.
//
// Licensed under the Mozilla Public License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     https://mozilla.org/MPL/2.0/
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"runtime"
	"sync"
	"sync/atomic"
)

// renderWorkers returns the number of goroutines that render the targets of
// one function call: a Terraform run usually calls a render function once, on
// its critical path, so the call uses all CPUs. Tests set it to 1 to compare
// parallel with serial results.
var renderWorkers = func() int { return runtime.GOMAXPROCS(0) }

// forEachParallel calls fn(i) for every i in [0, n), on up to workers
// goroutines, and returns when all calls have returned. Indexes are handed out
// in order. fn must only write results of its own index (e.g. results[i]), so
// that the results are the same as of a serial loop; with workers <= 1 or a
// single index, it is one.
func forEachParallel(n, workers int, fn func(i int)) {
	if workers > n {
		workers = n
	}
	if workers <= 1 {
		for i := 0; i < n; i++ {
			fn(i)
		}
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				fn(i)
			}
		}()
	}
	wg.Wait()
}

// cacheLoad returns the entry of a cache map guarded by mu. Caches filled by
// concurrent renders look entries up with cacheLoad, compute missing entries
// without holding mu (which computing them may take again) and store them with
// cacheStore.
func cacheLoad[K comparable, V any](mu *sync.Mutex, m *map[K]V, key K) (V, bool) {
	mu.Lock()
	defer mu.Unlock()
	v, ok := (*m)[key]
	return v, ok
}

// cacheStore stores an entry in a cache map guarded by mu (creating the map if
// it is nil) and returns it, or the entry stored first if another render
// computed it at the same time, so that all renders use the same entry.
func cacheStore[K comparable, V any](mu *sync.Mutex, m *map[K]V, key K, v V) V {
	mu.Lock()
	defer mu.Unlock()
	if first, ok := (*m)[key]; ok {
		return first
	}
	if *m == nil {
		*m = make(map[K]V)
	}
	(*m)[key] = v
	return v
}
