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

package ports_test

import (
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/bluedynamics/cloud-dialin/internal/ports"
)

func TestAllocate(t *testing.T) {
	var (
		acmeHTTP  = ports.Key{Site: "acme", Port: "http"}
		acmeAlt   = ports.Key{Site: "acme", Port: "alt"}
		otherHTTP = ports.Key{Site: "other", Port: "http"}
		otherAlt  = ports.Key{Site: "other", Port: "alt"}
		wide      = ports.Range{From: 20000, To: 29999}
	)
	tests := []struct {
		name       string
		r          ports.Range
		current    ports.Allocation
		want       []ports.Key
		fromSlices ports.Allocation
		alloc      ports.Allocation
		unserved   []ports.Key
	}{
		{
			name:  "lowest free",
			r:     wide,
			want:  []ports.Key{acmeHTTP, acmeAlt},
			alloc: ports.Allocation{acmeHTTP: 20000, acmeAlt: 20001},
		},
		{
			name:    "lowest free fills a gap",
			r:       wide,
			current: ports.Allocation{acmeHTTP: 20000, otherHTTP: 20002},
			want:    []ports.Key{acmeHTTP, otherHTTP, acmeAlt},
			alloc:   ports.Allocation{acmeHTTP: 20000, otherHTTP: 20002, acmeAlt: 20001},
		},
		{
			name:    "kept outside a changed range",
			r:       ports.Range{From: 30000, To: 30009},
			current: ports.Allocation{acmeHTTP: 20005},
			want:    []ports.Key{acmeHTTP, acmeAlt},
			alloc:   ports.Allocation{acmeHTTP: 20005, acmeAlt: 30000},
		},
		{
			name:    "kept when not wanted",
			r:       wide,
			current: ports.Allocation{acmeHTTP: 20000},
			want:    []ports.Key{otherHTTP},
			alloc:   ports.Allocation{acmeHTTP: 20000, otherHTTP: 20001},
		},
		{
			name:       "from slices when free",
			r:          wide,
			want:       []ports.Key{acmeHTTP, acmeAlt},
			fromSlices: ports.Allocation{acmeHTTP: 20005},
			alloc:      ports.Allocation{acmeHTTP: 20005, acmeAlt: 20000},
		},
		{
			name:       "from slices outside the range",
			r:          ports.Range{From: 30000, To: 30009},
			want:       []ports.Key{acmeHTTP},
			fromSlices: ports.Allocation{acmeHTTP: 20005},
			alloc:      ports.Allocation{acmeHTTP: 20005},
		},
		{
			name:       "not from slices when taken",
			r:          wide,
			current:    ports.Allocation{otherHTTP: 20005},
			want:       []ports.Key{otherHTTP, acmeHTTP},
			fromSlices: ports.Allocation{acmeHTTP: 20005},
			alloc:      ports.Allocation{otherHTTP: 20005, acmeHTTP: 20000},
		},
		{
			name:       "an existing entry wins over the slices",
			r:          wide,
			current:    ports.Allocation{acmeHTTP: 20001},
			want:       []ports.Key{acmeHTTP},
			fromSlices: ports.Allocation{acmeHTTP: 20005},
			alloc:      ports.Allocation{acmeHTTP: 20001},
		},
		{
			// A port from the slices is an allocation that lost its record;
			// an earlier key without one must not take it.
			name:       "ports from slices go before the lowest free",
			r:          wide,
			want:       []ports.Key{acmeHTTP, otherHTTP},
			fromSlices: ports.Allocation{otherHTTP: 20000},
			alloc:      ports.Allocation{acmeHTTP: 20001, otherHTTP: 20000},
		},
		{
			name:       "two keys with the same port from slices",
			r:          wide,
			want:       []ports.Key{acmeHTTP, otherHTTP},
			fromSlices: ports.Allocation{acmeHTTP: 20003, otherHTTP: 20003},
			alloc:      ports.Allocation{acmeHTTP: 20003, otherHTTP: 20000},
		},
		{
			name:     "exhausted keys returned",
			r:        ports.Range{From: 20000, To: 20001},
			want:     []ports.Key{acmeHTTP, acmeAlt, otherHTTP, otherAlt},
			alloc:    ports.Allocation{acmeHTTP: 20000, acmeAlt: 20001},
			unserved: []ports.Key{otherHTTP, otherAlt},
		},
		{
			name:     "exhausted by entries outside the range only through the range",
			r:        ports.Range{From: 20000, To: 20000},
			current:  ports.Allocation{acmeHTTP: 25000},
			want:     []ports.Key{acmeHTTP, acmeAlt, otherHTTP},
			alloc:    ports.Allocation{acmeHTTP: 25000, acmeAlt: 20000},
			unserved: []ports.Key{otherHTTP},
		},
		{
			name:  "order of want",
			r:     wide,
			want:  []ports.Key{otherHTTP, acmeHTTP, otherAlt},
			alloc: ports.Allocation{otherHTTP: 20000, acmeHTTP: 20001, otherAlt: 20002},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			current := maps.Clone(tt.current)

			alloc, unserved := ports.Allocate(tt.r, tt.current, tt.want, tt.fromSlices)

			assert.Equal(t, tt.alloc, alloc)
			assert.Equal(t, tt.unserved, unserved)
			assert.Equal(t, current, tt.current, "current is left alone")
		})
	}
}
