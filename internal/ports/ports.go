/*
Copyright 2026.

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

// Package ports allocates the gateway pods' listener ports to the sites'
// ports (C31). It holds no state; the controller keeps each gateway's
// allocation.
package ports

import "maps"

// Key is a port of a site: the site's name and the port's name.
type Key struct{ Site, Port string }

// Range is a range of ports, both ends included.
type Range struct{ From, To int32 }

// Allocation maps site ports to gateway ports.
type Allocation map[Key]int32

// Allocate keeps every entry of current, then gives each key of want without one the
// port of fromSlices when it is free, otherwise the lowest free port of r, in the order
// of want. It returns the new allocation and the keys it could not serve.
//
// A port of fromSlices is an allocation whose record was lost, so every one
// is handed out before the first lowest free port, and also when it lies
// outside r: an allocation stays after a range change. current is not
// changed.
func Allocate(r Range, current Allocation, want []Key, fromSlices Allocation) (Allocation, []Key) {
	alloc := maps.Clone(current)
	if alloc == nil {
		alloc = Allocation{}
	}
	used := make(map[int32]bool, len(alloc))
	for _, port := range alloc {
		used[port] = true
	}
	var rest []Key
	for _, k := range want {
		if _, ok := alloc[k]; ok {
			continue
		}
		if port, ok := fromSlices[k]; ok && !used[port] {
			alloc[k], used[port] = port, true
			continue
		}
		rest = append(rest, k)
	}
	var unserved []Key
	next := r.From // ports only get taken, so the lowest free one never moves down
	for _, k := range rest {
		if _, ok := alloc[k]; ok {
			continue
		}
		for next <= r.To && used[next] {
			next++
		}
		if next > r.To {
			unserved = append(unserved, k)
			continue
		}
		alloc[k], used[next] = next, true
	}
	return alloc, unserved
}
