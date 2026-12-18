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
	"slices"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/status"
)

// siteLabels are the labels of every site series; the namespace is among
// them because names repeat across namespaces (C38).
var siteLabels = []string{labelNamespace, labelGateway, "site"}

// The site metrics of the spec's "Monitoring", which mirror the sites'
// status.
var (
	siteReady = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "dialin_site_ready",
		Help: "Whether the site is ready (1): every port reachable through some gateway pod.",
	}, siteLabels)
	siteZones = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "dialin_site_zones",
		Help: "The number of distinct zones of the site's connected peers.",
	}, siteLabels)
	siteCondition = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "dialin_site_condition",
		Help: "The site's conditions: 1 for True, 0 for False, one series per condition with its current reason.",
	}, slices.Concat(siteLabels, []string{"condition", "reason"}))
	peerHeldPods = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "dialin_peer_held_pods",
		Help: "The number of live gateway members that hold the peer, by its tunnel address; above 1 means a duplicate identity.",
	}, slices.Concat(siteLabels, []string{"peer"}))
)

// MetricNames returns the names of the controller's own metrics: dialin_site_ready,
// dialin_site_zones, dialin_site_condition, dialin_peer_held_pods, dialin_gateway_member_up.
func MetricNames() []string {
	return []string{"dialin_site_ready", "dialin_site_zones", "dialin_site_condition", "dialin_peer_held_pods", "dialin_gateway_member_up"}
}

func init() {
	metrics.Registry.MustRegister(siteReady, siteZones, siteCondition, peerHeldPods)
}

// siteSeries is what siteMetrics exported of one site.
type siteSeries struct {
	conditions map[string]string // condition type → reason
	peers      sets.Set[string]  // peer addresses
}

// siteMetrics exports the site metrics of each gateway's sites and remembers
// the series it set, so it can remove those of deleted sites, removed peers
// and replaced reasons. The zero value is ready to use.
type siteMetrics struct {
	mu       sync.Mutex
	exported map[types.NamespacedName]map[string]siteSeries // gateway → site name → series
}

// export sets the series of the gateway's sites from their status, with held
// as each site's live members per peer public key, and removes the series it
// exported before that no longer apply.
func (m *siteMetrics) export(gw types.NamespacedName, sites []*v1alpha1.DialinSite, held map[string]map[string]int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.exported == nil {
		m.exported = map[types.NamespacedName]map[string]siteSeries{}
	}
	before := m.exported[gw]
	now := make(map[string]siteSeries, len(sites))
	for _, site := range sites {
		labels := []string{gw.Namespace, gw.Name, site.Name}
		ready := 0.0
		if meta.IsStatusConditionTrue(site.Status.Conditions, v1alpha1.ConditionReady) {
			ready = 1
		}
		siteReady.WithLabelValues(labels...).Set(ready)
		siteZones.WithLabelValues(labels...).Set(float64(site.Status.Zones))
		series := siteSeries{conditions: map[string]string{}, peers: sets.New[string]()}
		for _, c := range site.Status.Conditions {
			value := 0.0
			if c.Status == metav1.ConditionTrue {
				value = 1
			}
			siteCondition.WithLabelValues(slices.Concat(labels, []string{c.Type, c.Reason})...).Set(value)
			series.conditions[c.Type] = c.Reason
		}
		for _, p := range site.Status.Peers {
			peerHeldPods.WithLabelValues(slices.Concat(labels, []string{p.Address})...).Set(float64(held[site.Name][p.PublicKey]))
			series.peers.Insert(p.Address)
		}
		now[site.Name] = series
		removeStale(labels, before[site.Name], series)
	}
	for name, old := range before {
		if _, ok := now[name]; !ok {
			labels := []string{gw.Namespace, gw.Name, name}
			siteReady.DeleteLabelValues(labels...)
			siteZones.DeleteLabelValues(labels...)
			removeStale(labels, old, siteSeries{})
		}
	}
	if len(now) == 0 {
		delete(m.exported, gw)
		return
	}
	m.exported[gw] = now
}

// removeStale removes the condition and peer series of old that now lacks.
func removeStale(labels []string, old, now siteSeries) {
	for typ, reason := range old.conditions {
		if now.conditions[typ] != reason {
			siteCondition.DeleteLabelValues(slices.Concat(labels, []string{typ, reason})...)
		}
	}
	for address := range old.peers {
		if !now.peers.Has(address) {
			peerHeldPods.DeleteLabelValues(slices.Concat(labels, []string{address})...)
		}
	}
}

// recordEvents emits an Event about obj for each condition whose status or
// reason differs between before and after; see status.Events. A nil
// recorder emits none.
func recordEvents(recorder events.EventRecorder, obj runtime.Object, before, after []metav1.Condition) {
	if recorder == nil {
		return
	}
	for _, e := range status.Events(before, after) {
		recorder.Eventf(obj, nil, e.Type, e.Reason, e.Condition, "%s", e.Note)
	}
}
