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

package epslices

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/util/validation"
)

func TestLabelValue(t *testing.T) {
	assert.Equal(t, "worker-1", LabelValue("worker-1"))

	long := strings.Repeat("a", 60) + "-node-1234"
	require.Len(t, long, 70)
	v := LabelValue(long)
	assert.LessOrEqual(t, len(v), 63)
	assert.Empty(t, validation.IsValidLabelValue(v), "%q", v)
	assert.Equal(t, v, LabelValue(long), "the value is stable")
	assert.True(t, strings.HasPrefix(v, long[:50]), "%q keeps the first 50 characters", v)
	// Two names that share their first 60 characters.
	assert.NotEqual(t, v, LabelValue(strings.Repeat("a", 60)+"-node-5678"))

	// The 50th character is ".": the cut ends before it.
	dotted := strings.Repeat("b", 49) + "." + strings.Repeat("c", 20)
	d := LabelValue(dotted)
	assert.Empty(t, validation.IsValidLabelValue(d), "%q", d)
	suffix := d[strings.LastIndex(d, "-"):]
	require.Len(t, suffix, 13, "%q ends in - and 12 hex digits", d)
	assert.Equal(t, strings.Repeat("b", 49), strings.TrimSuffix(d, suffix), "the cut does not end in .")
}
