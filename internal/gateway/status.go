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

package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/bluedynamics/cloud-dialin/internal/hold"
	"github.com/bluedynamics/cloud-dialin/internal/metrics"
	"github.com/bluedynamics/cloud-dialin/internal/probe"
	"github.com/bluedynamics/cloud-dialin/internal/proxy"
	"github.com/bluedynamics/cloud-dialin/internal/takeover"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// Status is the gateway's state, as GET /status reports it.
type Status struct {
	// Ready is set once the takeover allows it and a sync of the pod's slices
	// with the first probe results has succeeded after that (see Run), and
	// stays set; /readyz answers 503 nonetheless once the gateway drains.
	Ready bool `json:"ready"`
	// Takeover is the restart takeover of the peers in the address state.
	Takeover TakeoverStatus `json:"takeover"`
	// Peers lists every configured peer per site, in file order.
	Peers []PeerStatus `json:"peers"`
}

// TakeoverStatus is the state of the restart takeover.
type TakeoverStatus struct {
	// Done is set once the takeover has ended for every listed peer, at once
	// when there is nothing to take over.
	Done bool `json:"done"`
	// Listed counts the configured peers whose session from the address
	// state is still within its 180 s window.
	Listed int `json:"listed"`
	// Recovered counts the listed peers the takeover recovered.
	Recovered int `json:"recovered"`
	// Peers follows the order of the listed peers. While the takeover is off
	// its entries hold only the public key.
	Peers []TakeoverPeer `json:"peers"`
}

// TakeoverPeer is the takeover result of one listed peer.
type TakeoverPeer struct {
	// PublicKey is the peer's base64 public key.
	PublicKey string `json:"publicKey"`
	// SourceSeen is set once a datagram from the peer's previous endpoint arrived.
	SourceSeen bool `json:"sourceSeen"`
	// SourceAfterSeconds is the time from the takeover's start to that datagram.
	SourceAfterSeconds float64 `json:"sourceAfterSeconds"`
	// Recovered is set once the device reported a handshake with the peer,
	// or a dial to its site's first target port succeeded; the pod then
	// holds the peer.
	Recovered bool `json:"recovered"`
	// AfterSeconds is the time from the takeover's start to the recovery.
	AfterSeconds float64 `json:"afterSeconds"`
}

// PeerStatus is the state of one configured peer.
type PeerStatus struct {
	// Site names the peer's site.
	Site string `json:"site"`
	// PublicKey is the peer's base64 public key.
	PublicKey string `json:"publicKey"`
	// Address is the peer's tunnel address.
	Address string `json:"address"`
	// Endpoint is the peer's current endpoint on the device; empty while
	// there is none, and outside Run.
	Endpoint string `json:"endpoint"`
	// LastHandshake is the device's last handshake with the peer; zero
	// while there was none, and outside Run.
	LastHandshake time.Time `json:"lastHandshake"`
	// Held is set while the pod holds the peer, CanSend while it may send
	// to it.
	Held    bool `json:"held"`
	CanSend bool `json:"canSend"`
	// Ports follows the order of the site's ports.
	Ports []PortStatus `json:"ports"`
	// ProbeOK is set while every port passes at the peer.
	ProbeOK bool `json:"probeOK"`
	// ProbeAt is the time of the latest probe of any port at the peer.
	ProbeAt time.Time `json:"probeAt"`
}

// PortStatus is the probe state of one port at a peer.
type PortStatus struct {
	Name string `json:"name"`
	// OK is set while the port passes at the peer.
	OK bool `json:"ok"`
	// Reason is the last probe's failure reason while the port does not
	// pass, "" while it does.
	Reason string `json:"reason"`
}

// probeKey names the probe state of one port at one peer.
type probeKey struct {
	peer wgdev.Key
	port string
}

// Status returns a snapshot of the gateway's state. It is safe to call at any
// time, also before and after Run.
func (g *Gateway) Status() Status {
	stats := g.deviceStats()
	holds := map[wgdev.Key]hold.State{}
	probes := map[probeKey]probe.Result{}
	if p := g.parts.Load(); p != nil {
		for _, s := range p.tracker.Snapshot() {
			holds[s.PublicKey] = s
		}
		for _, r := range p.prober.Snapshot() {
			probes[probeKey{r.Peer, r.Port}] = r
		}
	}
	g.mu.Lock()
	st := Status{Ready: g.ready, Takeover: g.tk}
	st.Takeover.Peers = slices.Clone(g.tk.Peers)
	g.mu.Unlock()
	st.Peers = []PeerStatus{}
	for _, s := range g.config().Sites {
		for _, peer := range s.Peers {
			h := holds[peer.PublicKey]
			ps := PeerStatus{
				Site: s.Name, PublicKey: peer.PublicKey.String(), Address: peer.Address.String(),
				Held: h.Held, CanSend: h.CanSend, Ports: make([]PortStatus, 0, len(s.Ports)), ProbeOK: true,
			}
			if d, ok := stats[peer.PublicKey]; ok {
				ps.Endpoint, ps.LastHandshake = d.Endpoint, d.LastHandshake
			}
			for _, port := range s.Ports {
				r := probes[probeKey{peer.PublicKey, port.Name}]
				p := PortStatus{Name: port.Name, OK: r.Passing}
				if !r.Passing {
					p.Reason = r.LastReason
				}
				ps.Ports = append(ps.Ports, p)
				ps.ProbeOK = ps.ProbeOK && r.Passing
				if r.LastAt.After(ps.ProbeAt) {
					ps.ProbeAt = r.LastAt
				}
			}
			st.Peers = append(st.Peers, ps)
		}
	}
	return st
}

// deviceStats reads the peers of the open device, keyed by public key; nil
// outside Run.
func (g *Gateway) deviceStats() map[wgdev.Key]wgdev.PeerStats {
	g.devMu.RLock()
	defer g.devMu.RUnlock()
	if g.dev == nil {
		return nil
	}
	stats, err := g.dev.Peers()
	if err != nil {
		g.log.Debug("read device state for status", "error", err)
		return nil
	}
	m := make(map[wgdev.Key]wgdev.PeerStats, len(stats))
	for _, s := range stats {
		m[s.PublicKey] = s
	}
	return m
}

// Collector returns the collector of the gateway's metrics. Before Run built
// its parts it reports only the configuration.
func (g *Gateway) Collector() prometheus.Collector {
	return g.collector
}

// metricSources are the collector's sources: the parts of Run, read at
// every scrape.
func (g *Gateway) metricSources() metrics.Sources {
	return metrics.Sources{
		Gateway: g.opts.Gateway,
		Node:    g.opts.Node,
		Config:  g.config,
		Hold: func() []hold.State {
			if p := g.parts.Load(); p != nil {
				return p.tracker.Snapshot()
			}
			return nil
		},
		Probes: func() []probe.Result {
			if p := g.parts.Load(); p != nil {
				return p.prober.Snapshot()
			}
			return nil
		},
		Proxy: func() []proxy.Stats {
			if p := g.parts.Load(); p != nil {
				return p.proxy.Snapshot()
			}
			return nil
		},
		Takeover:     g.takeoverSeconds,
		NoPeerDetail: g.opts.NoPeerMetrics,
		BlockedInitiations: func() uint64 {
			if p := g.parts.Load(); p != nil {
				return p.blocked()
			}
			return 0
		},
	}
}

// takeoverSeconds returns the seconds from Run's start until the gateway was
// ready, and whether it is.
func (g *Gateway) takeoverSeconds() (float64, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.readyAfter.Seconds(), g.ready
}

// Handler serves GET /status as JSON, and GET /readyz and /healthz: /readyz
// answers 200 once the gateway is ready (see Status.Ready) and 503 before
// and from the start of the drain on, /healthz 200 while Run runs and the
// device still receives, and 503 otherwise.
func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(g.Status())
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, g.isReady(), "ready", "not ready")
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, g.running.Load() && g.deviceHealthy(), "ok", "not running or not receiving")
	})
	return mux
}

// answer writes 200 with okText when ok holds, otherwise 503 with failText.
func answer(w http.ResponseWriter, ok bool, okText, failText string) {
	if !ok {
		http.Error(w, failText, http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(okText + "\n"))
}

// deviceHealthy reports whether the open device still receives. It is true
// while there is no device yet.
func (g *Gateway) deviceHealthy() bool {
	g.devMu.RLock()
	dev := g.dev
	g.devMu.RUnlock()
	return dev == nil || dev.Healthy()
}

func (g *Gateway) isReady() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ready && !g.draining
}

// setRunStart records the start of Run, from which the takeover seconds count.
func (g *Gateway) setRunStart(t time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runStart = t
}

// setReady marks the gateway ready; it is never unset.
func (g *Gateway) setReady(reason string) {
	g.mu.Lock()
	g.ready = true
	g.readyAfter = time.Since(g.runStart)
	listed, recovered := g.tk.Listed, g.tk.Recovered
	g.mu.Unlock()
	g.log.Info("gateway ready", "reason", reason, "listed", listed, "recovered", recovered)
}

// setListed records the listed peers before the takeover starts.
func (g *Gateway) setListed(listed []listedPeer) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.tk.Listed = len(listed)
	g.tk.Peers = make([]TakeoverPeer, len(listed))
	for i, l := range listed {
		g.tk.Peers[i].PublicKey = l.state.PublicKey
	}
}

// setTakeoverDone marks the takeover as ended without touching its results.
func (g *Gateway) setTakeoverDone() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.tk.Done = true
}

// applyTakeover copies takeover results into the status and reports whether
// every listed peer has recovered or was removed by Apply.
func (g *Gateway) applyTakeover(results []takeover.Result, done bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	recovered, removed := 0, 0
	for i, r := range results {
		g.tk.Peers[i] = TakeoverPeer{
			PublicKey:          r.PublicKey.String(),
			SourceSeen:         r.SourceSeen,
			SourceAfterSeconds: r.SourceAfter.Seconds(),
			Recovered:          r.Recovered,
			AfterSeconds:       r.After.Seconds(),
		}
		switch {
		case r.Recovered:
			recovered++
		case errors.Is(r.Err, takeover.ErrRemoved):
			removed++
		}
	}
	g.tk.Recovered = recovered
	g.tk.Done = g.tk.Done || done
	return recovered+removed == len(results)
}

// recoveredListed reports per listed peer whether the takeover recovered it.
func (g *Gateway) recoveredListed() []bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]bool, len(g.tk.Peers))
	for i, p := range g.tk.Peers {
		out[i] = p.Recovered
	}
	return out
}
