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

package controller

import (
	"context"

	"k8s.io/apimachinery/pkg/types"

	"github.com/bluedynamics/cloud-dialin/internal/ports"
)

// SlicePorts exports slicePorts: an entry of no site changes no allocation, so
// nothing else shows one.
func (r *SitesReconciler) SlicePorts(ctx context.Context, gateway types.NamespacedName) (ports.Allocation, error) {
	return r.slicePorts(ctx, gateway)
}
