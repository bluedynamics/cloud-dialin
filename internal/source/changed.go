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

package source

import (
	"slices"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
)

// ServedChanged tells whether an update of a site from oldSite to newSite can
// change what Translate makes of it or of another site of the gateway: its
// generation (every spec change and the start of its deletion), the status of
// its Accepted condition, status.serviceName, or status.ports as (name,
// gatewayPort) pairs. The other status fields (peers, readyPeers, zones, the
// other conditions, ports[].reachable) never reach Translate.
func ServedChanged(oldSite, newSite *v1alpha1.DialinSite) bool {
	return oldSite.Generation != newSite.Generation ||
		acceptedStatus(oldSite) != acceptedStatus(newSite) ||
		oldSite.Status.ServiceName != newSite.Status.ServiceName ||
		!slices.EqualFunc(oldSite.Status.Ports, newSite.Status.Ports,
			func(a, b v1alpha1.SitePortStatus) bool { return a.Name == b.Name && a.GatewayPort == b.GatewayPort })
}

// acceptedStatus is the status of the site's Accepted condition, empty when
// it has none.
func acceptedStatus(site *v1alpha1.DialinSite) metav1.ConditionStatus {
	if c := meta.FindStatusCondition(site.Status.Conditions, v1alpha1.ConditionAccepted); c != nil {
		return c.Status
	}
	return ""
}
