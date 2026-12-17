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
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/bluedynamics/cloud-dialin/internal/hold"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/takeover"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// ErrStopped is Apply's error once Run's context has ended or Run returned.
var ErrStopped = errors.New("gateway stopped")

// applied is what Apply changes of a Run besides its parts, the device's
// peers and the takeover, with Run's context. Gateway.applyMu guards it.
type applied struct {
	// ctx is Run's context. Run drains only after ctx has ended, so Apply's
	// wait for the first probes of the entries it adds, which ends with
	// ctx, never holds the drain back.
	ctx context.Context
	dev *wgdev.Device
	// peers are the peers dev has, each with the address it was added for
	// and the site it serves. Apply diffs the next configuration against
	// them, so a removal or an addition that failed is tried again.
	peers map[wgdev.Key]sites.SitePeer
	// takeover is the restart takeover; nil without one.
	takeover *takeover.Takeover
}

// Apply makes cfg the configuration the pod serves. It validates cfg like New
// and returns the error without changing anything. Before Run has built its
// parts it replaces the configuration Run starts with; while Run builds them
// it waits and then applies to them. While Run serves it applies the
// difference (C26):
//
//  1. the proxy takes cfg: it opens the new ports and closes the removed
//     ones, and a port whose gateway port changed closes and opens again.
//     An error ends Apply: the status, the metrics, the slices, the address
//     state and the prober then follow what the proxy still serves
//     (Proxy.Config), the old configuration without the ports the proxy
//     closed, and the device and the tracker stay as they were;
//  2. a peer that cfg moves to another site with the same address keeps its
//     device peer, its session and its hold: only its connections end,
//     those through its old site among them, and its probes follow it to
//     the new site;
//  3. the peers that cfg removes, or gives another address, are released
//     with reason removed, which ends their connections, and their probes
//     end; so do the probes of the moved peers at their old site;
//  4. the prober adds the entries that cfg brings, for new or changed ports
//     and for the moved peers at their new site, and probes those of held
//     peers at once; Apply waits for these first probes, at most for
//     ProbeTimeout, and for no other. The entries of the old ports stay
//     meanwhile, so a site's slice, judged by the old ports, does not lose
//     its readiness for a port that cfg leaves as it is. Then the status,
//     the metrics, the slices and the address state read cfg; and the
//     takeover of the removed and the moved peers ends, so such a listed
//     peer no longer holds readiness back;
//  5. the device removes the peers of step 3 and adds them with their new
//     address, and the new peers, without endpoint: the session of a peer
//     with a new address drops, and its remote has to start a handshake
//     again;
//  6. the tracker and the prober take every peer the device has as cfg says;
//     the prober drops the entries of the old ports.
//
// A removed site's slice goes at the next slice sync, because the pod holds
// no peer of it. Apply remembers the peers the device has, so a later Apply
// after a failed removal or addition tries it again; such a peer counts as
// not held until then. From the start of the drain on, and after
// Run returned, Apply returns ErrStopped. Calls are serialized.
func (g *Gateway) Apply(cfg sites.Config) error {
	if err := cfg.Validate(g.opts.Device.Address); err != nil {
		return fmt.Errorf("gateway: site configuration: %w", err)
	}
	cfg = cloneSites(cfg)
	g.applyMu.Lock()
	defer g.applyMu.Unlock()
	switch {
	case g.stopped:
		return ErrStopped
	case g.run == nil:
		g.cfg.Store(&cfg)
		return nil
	}
	return g.applyRunning(cfg)
}

// applyRunning applies cfg to the parts of the running Run in Apply's order.
// The caller holds applyMu.
func (g *Gateway) applyRunning(cfg sites.Config) error {
	p := g.parts.Load()
	if err := p.proxy.SetConfig(cfg); err != nil {
		served := p.proxy.Config()
		g.cfg.Store(&served)
		p.prober.SetConfig(g.run.syncedConfig(served))
		return fmt.Errorf("gateway: apply the site ports: %w", err)
	}
	gone, added, moved := g.run.diff(cfg)
	for _, sp := range moved {
		p.proxy.Abort(sp.PublicKey)
	}
	// The tracker forgets the gone peers before the device removes them: a
	// reset of a peer it still tracked would add the peer again. It keeps a
	// moved peer, whose key and address stay.
	p.tracker.SetPeers(holdPeers(g.run.synced(cfg)))
	p.prober.SetConfig(g.run.staying(g.config(), cfg))
	p.prober.Extend(g.run.ctx, g.run.syncedConfig(cfg))
	// Before the takeover lets go of a listed peer: that can make the
	// gateway ready, and the address-state save that follows must already
	// leave a removed peer out.
	g.cfg.Store(&cfg)
	if g.run.takeover != nil {
		for _, pub := range gone {
			g.run.takeover.Remove(pub)
		}
		for _, sp := range moved {
			g.run.takeover.Remove(sp.PublicKey)
		}
	}
	errs := g.run.update(gone, added)
	for _, sp := range moved {
		g.run.peers[sp.PublicKey] = sp
	}
	p.tracker.SetPeers(holdPeers(g.run.synced(cfg)))
	p.prober.SetConfig(cfg)
	g.log.Info("site configuration applied", "sites", len(cfg.Sites),
		"peersRemoved", len(gone), "peersAdded", len(added), "peersMoved", len(moved))
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("gateway: apply the peers to the device: %w", err)
	}
	return nil
}

// stopApplying makes every later Apply return ErrStopped, once a running
// one has returned.
func (g *Gateway) stopApplying() {
	g.applyMu.Lock()
	defer g.applyMu.Unlock()
	g.stopped = true
}

// config returns the configuration the pod serves. Callers must not change
// it: Apply stores a new one instead of changing the old.
func (g *Gateway) config() sites.Config {
	return *g.cfg.Load()
}

// diff returns, sorted, the keys of the device's peers that cfg removes or
// gives another address; the peers of cfg that the device lacks or has with
// another address; and the peers of cfg that the device has with their
// address for another site. The last two are in the order of cfg.
func (a *applied) diff(cfg sites.Config) (gone []wgdev.Key, added, moved []sites.SitePeer) {
	want := peerMap(cfg)
	for _, sp := range cfg.Peers() {
		have, ok := a.peers[sp.PublicKey]
		switch {
		case !ok || have.Peer != sp.Peer:
			added = append(added, sp)
		case have.Site != sp.Site:
			moved = append(moved, sp)
		}
	}
	for pub, have := range a.peers {
		if sp, ok := want[pub]; !ok || sp.Peer != have.Peer {
			gone = append(gone, pub)
		}
	}
	slices.SortFunc(gone, func(x, y wgdev.Key) int { return bytes.Compare(x[:], y[:]) })
	return gone, added, moved
}

// update removes the gone peers from the device, then adds the added ones,
// and records what the device has. It returns the device's errors. A moved
// peer whose removal failed is not added: the device keeps it as it was, and
// the next Apply tries both again.
func (a *applied) update(gone []wgdev.Key, added []sites.SitePeer) []error {
	var errs []error
	for _, pub := range gone {
		if err := a.dev.RemovePeer(pub); err != nil {
			errs = append(errs, err)
			continue
		}
		delete(a.peers, pub)
	}
	for _, sp := range added {
		if _, ok := a.peers[sp.PublicKey]; ok {
			continue
		}
		if err := a.dev.AddPeer(sp.PublicKey, sp.AllowedIPs()); err != nil {
			errs = append(errs, err)
			continue
		}
		a.peers[sp.PublicKey] = sp
	}
	return errs
}

// synced returns the peers of cfg that the device has with their address,
// in the order of cfg.
func (a *applied) synced(cfg sites.Config) []sites.SitePeer {
	var out []sites.SitePeer
	for _, sp := range cfg.Peers() {
		if a.has(sp.Peer) {
			out = append(out, sp)
		}
	}
	return out
}

// syncedConfig returns a copy of cfg with only the peers that the device has
// with their address.
func (a *applied) syncedConfig(cfg sites.Config) sites.Config {
	out := cloneSites(cfg)
	for i, s := range out.Sites {
		out.Sites[i].Peers = slices.DeleteFunc(s.Peers, func(p sites.Peer) bool { return !a.has(p) })
	}
	return out
}

// staying returns a copy of old with only the peers that cfg keeps at their
// site and address and that the device has, with all the old ports.
func (a *applied) staying(old, cfg sites.Config) sites.Config {
	want := peerMap(cfg)
	out := cloneSites(old)
	for i, s := range out.Sites {
		out.Sites[i].Peers = slices.DeleteFunc(s.Peers, func(p sites.Peer) bool {
			return want[p.PublicKey] != sites.SitePeer{Site: s.Name, Peer: p} || !a.has(p)
		})
	}
	return out
}

// has reports whether the device has p with its address.
func (a *applied) has(p sites.Peer) bool {
	have, ok := a.peers[p.PublicKey]
	return ok && have.Peer == p
}

// cloneSites copies the sites with their ports and peers, so that the
// caller's later changes do not reach the gateway.
func cloneSites(c sites.Config) sites.Config {
	out := sites.Config{Sites: slices.Clone(c.Sites)}
	for i := range out.Sites {
		out.Sites[i].Ports = slices.Clone(out.Sites[i].Ports)
		out.Sites[i].Peers = slices.Clone(out.Sites[i].Peers)
	}
	return out
}

// peerMap returns the peers of cfg by public key.
func peerMap(cfg sites.Config) map[wgdev.Key]sites.SitePeer {
	sp := cfg.Peers()
	out := make(map[wgdev.Key]sites.SitePeer, len(sp))
	for _, p := range sp {
		out[p.PublicKey] = p
	}
	return out
}

// holdPeers returns the peers for the tracker.
func holdPeers(sp []sites.SitePeer) []hold.Peer {
	peers := make([]hold.Peer, 0, len(sp))
	for _, p := range sp {
		peers = append(peers, hold.Peer{PublicKey: p.PublicKey, Allowed: p.AllowedIPs()})
	}
	return peers
}

// configuredPeers returns every peer of cfg by its base64 public key, with
// the address the takeover probes: the first target port of its site.
func configuredPeers(cfg sites.Config) map[string]listedPeer {
	out := map[string]listedPeer{}
	for _, s := range cfg.Sites {
		for _, p := range s.Peers {
			out[p.PublicKey.String()] = listedPeer{
				peer:  sites.SitePeer{Site: s.Name, Peer: p},
				probe: netip.AddrPortFrom(p.Address, s.Ports[0].TargetPort),
			}
		}
	}
	return out
}
