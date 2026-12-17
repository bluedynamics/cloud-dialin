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

// Package metrics exports the gateway's state as Prometheus metrics. The
// collector keeps no state: every scrape builds the series from the
// snapshots of the tracker, the prober and the proxy.
package metrics

import (
	"net/netip"
	"slices"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/bluedynamics/cloud-dialin/internal/hold"
	"github.com/bluedynamics/cloud-dialin/internal/probe"
	"github.com/bluedynamics/cloud-dialin/internal/proxy"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// Sources are what the collector reads at every scrape.
type Sources struct {
	// Gateway and Node are the const labels of every series.
	Gateway, Node string
	Config        func() sites.Config
	Hold          func() []hold.State
	Probes        func() []probe.Result
	Proxy         func() []proxy.Stats
	// Takeover returns the seconds from the pod's start until it was ready,
	// and whether it was ready yet.
	Takeover func() (seconds float64, done bool)
	// BlockedInitiations returns the handshake initiations the gate blocked;
	// nil when the pod has no gate.
	BlockedInitiations func() uint64
	// NoPeerDetail leaves out every series with a peer label, which are the
	// bulk of a pod's series at the capacity target.
	NoPeerDetail bool
}

type metricDesc struct {
	name, help string
	labels     []string
}

// The label names.
const (
	lSite      = "site"
	lPort      = "port"
	lPeer      = "peer"
	lReason    = "reason"
	lResult    = "result"
	lDirection = "direction"
)

// The metrics, in the order of the spec's table.
var (
	portReachable      = metricDesc{"dialin_port_reachable", "1 when some held peer passes the probe on the port.", []string{lSite, lPort}}
	probeSuccess       = metricDesc{"dialin_port_probe_success", "1 when the last probe succeeded, 0 when it failed; only while the peer is probed.", []string{lSite, lPort, lPeer}}
	probeFailures      = metricDesc{"dialin_port_probe_failures_total", "Failed probes, by reason.", []string{lSite, lPort, lPeer, lReason}}
	probeDuration      = metricDesc{"dialin_port_probe_duration_seconds", "Duration of the last successful probe.", []string{lSite, lPort, lPeer}}
	peerConnected      = metricDesc{"dialin_peer_connected", "1 while the pod holds the peer.", []string{lSite, lPeer}}
	handshakeAge       = metricDesc{"dialin_peer_handshake_age_seconds", "Seconds since the peer's last handshake.", []string{lSite, lPeer}}
	peerTransfer       = metricDesc{"dialin_peer_transfer_bytes_total", "Bytes received from (rx) and sent to (tx) the peer. The tx count also includes handshake initiations the gate blocked, because the bind reports them as sent.", []string{lSite, lPeer, lDirection}}
	endpointChanges    = metricDesc{"dialin_peer_endpoint_changes_total", "Endpoints of the peer that differed from the one before.", []string{lSite, lPeer}}
	peerReleased       = metricDesc{"dialin_peer_released_total", "Times the pod let go of the peer, by reason.", []string{lSite, lPeer, lReason}}
	proxyConnections   = metricDesc{"dialin_proxy_connections_total", "Ended connections, by result. A connection aborted while it was dialing counts as dial-error.", []string{lSite, lPort, lResult}}
	proxyActive        = metricDesc{"dialin_proxy_active_connections", "Connections that are dialing or spliced.", []string{lSite, lPort}}
	proxyBytes         = metricDesc{"dialin_proxy_bytes_total", "Bytes spliced to the site (to-site) and from it (from-site).", []string{lSite, lPort, lDirection}}
	takeoverSeconds    = metricDesc{"dialin_gateway_takeover_seconds", "Seconds from the pod's start until it was ready.", nil}
	gatewayPeers       = metricDesc{"dialin_gateway_peers", "Peers in the configuration.", nil}
	blockedInitiations = metricDesc{"dialin_gateway_blocked_initiations_total", "Handshake initiations the gate blocked.", nil}

	allMetrics = []metricDesc{
		portReachable, probeSuccess, probeFailures, probeDuration,
		peerConnected, handshakeAge, peerTransfer, endpointChanges, peerReleased,
		proxyConnections, proxyActive, proxyBytes,
		takeoverSeconds, gatewayPeers, blockedInitiations,
	}
)

// Names returns every metric name the collector can emit, sorted.
func Names() []string {
	names := make([]string, 0, len(allMetrics))
	for _, m := range allMetrics {
		names = append(names, m.name)
	}
	slices.Sort(names)
	return names
}

type collector struct {
	s     Sources
	descs map[string]*prometheus.Desc
	now   func() time.Time
}

// NewCollector returns the collector of the gateway's metrics.
func NewCollector(s Sources) prometheus.Collector {
	c := &collector{s: s, descs: make(map[string]*prometheus.Desc, len(allMetrics)), now: time.Now}
	constLabels := prometheus.Labels{"gateway": s.Gateway, "node": s.Node}
	for _, m := range allMetrics {
		c.descs[m.name] = prometheus.NewDesc(m.name, m.help, m.labels, constLabels)
	}
	return c
}

func (c *collector) Describe(ch chan<- *prometheus.Desc) {
	for _, m := range allMetrics {
		ch <- c.descs[m.name]
	}
}

func (c *collector) emit(ch chan<- prometheus.Metric, m metricDesc, t prometheus.ValueType, v float64, labels ...string) {
	ch <- prometheus.MustNewConstMetric(c.descs[m.name], t, v, labels...)
}

func (c *collector) Collect(ch chan<- prometheus.Metric) {
	if !c.s.NoPeerDetail {
		c.collectPeers(ch)
	}
	c.collectProbes(ch)
	c.collectProxy(ch)
	c.collectGateway(ch)
}

type peerInfo struct{ site, address string }

func (c *collector) collectPeers(ch chan<- prometheus.Metric) {
	if c.s.Hold == nil {
		return
	}
	known := make(map[wgdev.Key]peerInfo)
	for _, sp := range c.config().Peers() {
		known[sp.PublicKey] = peerInfo{sp.Site, sp.Address.String()}
	}
	for _, st := range c.s.Hold() {
		p, ok := known[st.PublicKey]
		if !ok {
			continue
		}
		connected := 0.0
		if st.Held {
			connected = 1
		}
		c.emit(ch, peerConnected, prometheus.GaugeValue, connected, p.site, p.address)
		if !st.LastHandshake.IsZero() {
			c.emit(ch, handshakeAge, prometheus.GaugeValue, max(0, c.now().Sub(st.LastHandshake).Seconds()), p.site, p.address)
		}
		c.emit(ch, peerTransfer, prometheus.CounterValue, float64(st.RxBytes), p.site, p.address, "rx")
		c.emit(ch, peerTransfer, prometheus.CounterValue, float64(st.TxBytes), p.site, p.address, "tx")
		c.emit(ch, endpointChanges, prometheus.CounterValue, float64(st.EndpointChanges), p.site, p.address)
		for reason, n := range st.Released {
			c.emit(ch, peerReleased, prometheus.CounterValue, float64(n), p.site, p.address, reason)
		}
	}
}

// collectProbes emits dialin_port_reachable per site and port, 1 when any
// result passes, and the per-peer probe series with one result per site,
// port and peer address. During an Apply the prober keeps an old entry next
// to the new one of a port whose target port changed, both with the same
// labels (Prober.Extend); the series take the later one, as the prober's own
// index does, because a label set emitted twice fails the scrape (carry-over
// item 1).
func (c *collector) collectProbes(ch chan<- prometheus.Metric) {
	type portKey struct{ site, port string }
	type peerKey struct {
		site, port string
		address    netip.Addr
	}
	reachable := make(map[portKey]bool)
	for _, s := range c.config().Sites {
		for _, p := range s.Ports {
			reachable[portKey{s.Name, p.Name}] = false
		}
	}
	var results []probe.Result
	if c.s.Probes != nil {
		results = c.s.Probes()
	}
	last := make(map[peerKey]int, len(results))
	for i, r := range results {
		if r.Passing {
			reachable[portKey{r.Site, r.Port}] = true
		}
		last[peerKey{r.Site, r.Port, r.Address}] = i
	}
	for i, r := range results {
		if c.s.NoPeerDetail || last[peerKey{r.Site, r.Port, r.Address}] != i {
			continue
		}
		addr := r.Address.String()
		if r.Probed {
			ok := 0.0
			if r.Passing {
				ok = 1
			}
			c.emit(ch, probeSuccess, prometheus.GaugeValue, ok, r.Site, r.Port, addr)
		}
		if r.Duration > 0 {
			c.emit(ch, probeDuration, prometheus.GaugeValue, r.Duration.Seconds(), r.Site, r.Port, addr)
		}
		for reason, n := range r.Failures {
			c.emit(ch, probeFailures, prometheus.CounterValue, float64(n), r.Site, r.Port, addr, reason)
		}
	}
	for k, ok := range reachable {
		v := 0.0
		if ok {
			v = 1
		}
		c.emit(ch, portReachable, prometheus.GaugeValue, v, k.site, k.port)
	}
}

func (c *collector) collectProxy(ch chan<- prometheus.Metric) {
	if c.s.Proxy == nil {
		return
	}
	for _, st := range c.s.Proxy() {
		for result, n := range st.Connections {
			c.emit(ch, proxyConnections, prometheus.CounterValue, float64(n), st.Site, st.Port, result)
		}
		c.emit(ch, proxyActive, prometheus.GaugeValue, float64(st.Active), st.Site, st.Port)
		c.emit(ch, proxyBytes, prometheus.CounterValue, float64(st.BytesToSite), st.Site, st.Port, "to-site")
		c.emit(ch, proxyBytes, prometheus.CounterValue, float64(st.BytesFromSite), st.Site, st.Port, "from-site")
	}
}

func (c *collector) collectGateway(ch chan<- prometheus.Metric) {
	if c.s.Takeover != nil {
		if seconds, done := c.s.Takeover(); done {
			c.emit(ch, takeoverSeconds, prometheus.GaugeValue, seconds)
		}
	}
	c.emit(ch, gatewayPeers, prometheus.GaugeValue, float64(len(c.config().Peers())))
	if c.s.BlockedInitiations != nil {
		c.emit(ch, blockedInitiations, prometheus.CounterValue, float64(c.s.BlockedInitiations()))
	}
}

// config returns the configuration now, an empty one when no source is set.
func (c *collector) config() sites.Config {
	if c.s.Config == nil {
		return sites.Config{}
	}
	return c.s.Config()
}
