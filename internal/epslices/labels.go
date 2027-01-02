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
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	// LabelNode names the node of the pod that wrote a slice, so a starting
	// pod can delete its crashed predecessor's site slices with one call (C20).
	LabelNode = "dialin.bluedynamics.eu/node"
	// LabelPod holds the identity of the pod start that wrote a slice: the
	// pod's name with a suffix of its own per start. So the slices of a dead
	// or leaving start go with one call that cannot hit those of the start
	// that replaces it on the node, whether a new pod or the same pod after
	// a container restart (C20). The slice of the WireGuard Service has no
	// such label, so these deletes leave it.
	LabelPod = "dialin.bluedynamics.eu/pod"

	labelCut        = 50
	labelHashLength = 12
)

// LabelValue returns s when it is a valid label value. Otherwise it returns its first
// 50 characters, cut back to end alphanumeric, then "-" and the first 12 hex digits of
// the SHA-256 of s. A node or pod name, a DNS subdomain of up to 253
// characters, so always gives a valid label value of at most 63 characters (K6).
func LabelValue(s string) string {
	if len(validation.IsValidLabelValue(s)) == 0 {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	cut := strings.TrimRight(s[:min(len(s), labelCut)], "-._")
	return cut + "-" + hex.EncodeToString(sum[:])[:labelHashLength]
}
