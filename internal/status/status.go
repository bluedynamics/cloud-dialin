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

// Package status computes a site's status from the gateway pods' address
// states and the members the controller judges alive, as the spec's
// "Diagnosis" describes it, and the Events of condition changes.
package status

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
)

// Inputs is what the status of a gateway's sites is computed from.
type Inputs struct {
	Gateway *v1alpha1.DialinGateway  // its status.endpoints list the gateway's nodes
	States  []addrstate.State        // every address-state ConfigMap of the gateway
	Alive   func(node string) bool   // whether the gateway's member on node is alive
	Zone    func(node string) string // from the gateway's status.endpoints
}

// SiteResult is the computed status of a site.
type SiteResult struct {
	Status   v1alpha1.DialinSiteStatus // all fields but Accepted, serviceName and the ports' gatewayPort
	HeldPods map[string]int            // per public key, the live members whose state holds the peer
}

// Site computes the status of an accepted site; previous supplies each peer's
// last node.
//
// A peer is Connected when the state of a live member lists it held. A peer
// that is not connected has the node of the state that lists it with the
// latest handshake, or else its node in previous. It is ServerDown when that
// node's member is dead, or, without a node, when no member of the gateway is
// alive; otherwise it is NoHandshake. A port is reachable when a live member
// that holds a peer reports it passing.
func Site(site *v1alpha1.DialinSite, previous v1alpha1.DialinSiteStatus, in Inputs) SiteResult {
	anyAlive := in.anyMemberAlive()
	out := SiteResult{HeldPods: make(map[string]int, len(site.Spec.Peers))}
	passing := sets.New[string]()
	var connected, missing []v1alpha1.SitePeerStatus
	for _, p := range site.Spec.Peers {
		ps, holders, ports := in.peer(site.Name, p, previousPeer(previous, p.PublicKey), anyAlive)
		out.Status.Peers = append(out.Status.Peers, ps)
		out.HeldPods[p.PublicKey] = holders
		passing = passing.Union(ports)
		if ps.State == v1alpha1.PeerConnected {
			connected = append(connected, ps)
		} else {
			missing = append(missing, ps)
		}
	}
	var unreachable []string
	for _, p := range site.Spec.Ports {
		reachable := passing.Has(p.Name)
		out.Status.Ports = append(out.Status.Ports, v1alpha1.SitePortStatus{Name: p.Name, Reachable: reachable})
		if !reachable {
			unreachable = append(unreachable, p.Name)
		}
	}
	zones := sets.New[string]()
	for _, ps := range connected {
		if ps.Zone != "" {
			zones.Insert(ps.Zone)
		}
	}
	out.Status.ReadyPeers = int32(len(connected))
	out.Status.Zones = int32(zones.Len())

	cond := func(typ string, status metav1.ConditionStatus, reason, message string) {
		out.Status.Conditions = append(out.Status.Conditions, metav1.Condition{
			Type: typ, Status: status, Reason: reason, Message: message, ObservedGeneration: site.Generation,
		})
	}
	ready(cond, out.Status.Peers, connected, unreachable, portNames(site))
	degraded(cond, connected, missing)
	zoneRedundant(cond, connected, zones)
	return out
}

type setCondition func(typ string, status metav1.ConditionStatus, reason, message string)

func ready(cond setCondition, peers, connected []v1alpha1.SitePeerStatus, unreachable, ports []string) {
	switch {
	case len(connected) == 0 && allServerDown(peers):
		cond(v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonGatewayUnavailable,
			fmt.Sprintf("no peer connected, the gateway server of every peer down: %s; %s unreachable",
				describe(peers), portList(ports)))
	case len(connected) == 0:
		cond(v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNoPeerConnected,
			fmt.Sprintf("no peer connected: %s; %s unreachable", describe(peers), portList(ports)))
	case len(unreachable) > 0:
		cond(v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonPortUnreachable,
			fmt.Sprintf("%s unreachable through the connected %s", portList(unreachable), describeAs("peer", connected)))
	default:
		cond(v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonAllPortsReachable,
			fmt.Sprintf("%s reachable through %s", portList(ports), describeAs("peer", connected)))
	}
}

func degraded(cond setCondition, connected, missing []v1alpha1.SitePeerStatus) {
	switch {
	case len(connected) == 0:
		cond(v1alpha1.ConditionDegraded, metav1.ConditionFalse, v1alpha1.ReasonNoPeerConnected,
			"no peer connected: "+describe(missing))
	case len(missing) > 0:
		cond(v1alpha1.ConditionDegraded, metav1.ConditionTrue, v1alpha1.ReasonPeerMissing,
			fmt.Sprintf("not connected: %s; connected: %s", describe(missing), describe(connected)))
	default:
		cond(v1alpha1.ConditionDegraded, metav1.ConditionFalse, v1alpha1.ReasonAllPeersConnected,
			"connected: "+describe(connected))
	}
}

func zoneRedundant(cond setCondition, connected []v1alpha1.SitePeerStatus, zones sets.Set[string]) {
	inZones := make([]string, 0, len(connected))
	for _, ps := range connected {
		zone := ps.Zone
		if zone == "" {
			zone = "no zone"
		}
		inZones = append(inZones, ps.Address+" in "+zone)
	}
	switch {
	case zones.Len() >= 2:
		cond(v1alpha1.ConditionZoneRedundant, metav1.ConditionTrue, v1alpha1.ReasonMultipleZones,
			fmt.Sprintf("connected peers in the zones %s: %s", strings.Join(sets.List(zones), ", "), strings.Join(inZones, ", ")))
	case len(connected) == 0:
		cond(v1alpha1.ConditionZoneRedundant, metav1.ConditionFalse, v1alpha1.ReasonSingleZone, "no peer connected")
	default:
		cond(v1alpha1.ConditionZoneRedundant, metav1.ConditionFalse, v1alpha1.ReasonSingleZone,
			"connected peers in fewer than two zones: "+strings.Join(inZones, ", "))
	}
}

// sighting is a state's entry for a peer, with the state's node.
type sighting struct {
	node  string
	entry addrstate.PeerState
}

// peer returns the status of p, the number of live members that hold it,
// and the ports that pass through them.
func (in Inputs) peer(site string, p v1alpha1.SitePeer, previous *v1alpha1.SitePeerStatus,
	anyAlive bool) (v1alpha1.SitePeerStatus, int, sets.Set[string]) {
	var listing, holding []sighting
	for _, s := range in.States {
		for _, e := range s.Peers {
			if e.PublicKey != p.PublicKey || e.Site != site {
				continue
			}
			listing = append(listing, sighting{node: s.Node, entry: e})
			if e.Held && in.alive(s.Node) {
				holding = append(holding, sighting{node: s.Node, entry: e})
			}
		}
	}
	out := v1alpha1.SitePeerStatus{PublicKey: p.PublicKey, Address: p.Address}
	holders, ports := sets.New[string](), sets.New[string]()
	switch {
	case len(holding) > 0:
		latest := latestOf(holding)
		out.State, out.Node, out.LastHandshake = v1alpha1.PeerConnected, latest.node, handshake(latest.entry)
		for _, s := range holding {
			holders.Insert(s.node)
			for name, passes := range s.entry.Ports {
				if passes {
					ports.Insert(name)
				}
			}
		}
	case len(listing) > 0:
		latest := latestOf(listing)
		out.Node, out.LastHandshake = latest.node, handshake(latest.entry)
	case previous != nil:
		out.Node, out.LastHandshake = previous.Node, previous.LastHandshake.DeepCopy()
	}
	if out.State == "" {
		up := anyAlive
		if out.Node != "" {
			up = in.alive(out.Node)
		}
		out.State = v1alpha1.PeerNoHandshake
		if !up {
			out.State = v1alpha1.PeerServerDown
		}
	}
	if out.Node != "" && in.Zone != nil {
		out.Zone = in.Zone(out.Node)
	}
	return out, holders.Len(), ports
}

func (in Inputs) alive(node string) bool { return in.Alive != nil && in.Alive(node) }

// anyMemberAlive tells whether the member of any node in the gateway's
// status.endpoints is alive.
func (in Inputs) anyMemberAlive() bool {
	if in.Gateway == nil {
		return false
	}
	return slices.ContainsFunc(in.Gateway.Status.Endpoints, func(ep v1alpha1.GatewayEndpoint) bool {
		return in.alive(ep.Node)
	})
}

// latestOf returns the sighting with the latest handshake, the one of the
// first node by name among equals.
func latestOf(s []sighting) sighting {
	return slices.MinFunc(s, func(a, b sighting) int {
		if c := b.entry.LastHandshake.Compare(a.entry.LastHandshake); c != 0 {
			return c
		}
		return cmp.Compare(a.node, b.node)
	})
}

// handshake returns the entry's last handshake at the second, as the API
// stores it, so an unchanged time compares equal to the stored status.
func handshake(e addrstate.PeerState) *metav1.Time {
	if e.LastHandshake.IsZero() {
		return nil
	}
	t := metav1.NewTime(e.LastHandshake).Rfc3339Copy()
	return &t
}

func previousPeer(previous v1alpha1.DialinSiteStatus, key string) *v1alpha1.SitePeerStatus {
	i := slices.IndexFunc(previous.Peers, func(p v1alpha1.SitePeerStatus) bool { return p.PublicKey == key })
	if i < 0 {
		return nil
	}
	return &previous.Peers[i]
}

func allServerDown(peers []v1alpha1.SitePeerStatus) bool {
	return len(peers) > 0 && !slices.ContainsFunc(peers, func(p v1alpha1.SitePeerStatus) bool {
		return p.State != v1alpha1.PeerServerDown
	})
}

func portNames(site *v1alpha1.DialinSite) []string {
	names := make([]string, 0, len(site.Spec.Ports))
	for _, p := range site.Spec.Ports {
		names = append(names, p.Name)
	}
	return names
}

// describe names the peers by address, with where they stand.
func describe(peers []v1alpha1.SitePeerStatus) string {
	out := make([]string, 0, len(peers))
	for _, p := range peers {
		var where string
		switch {
		case p.State == v1alpha1.PeerConnected:
			where = " on " + p.Node
		case p.State == v1alpha1.PeerServerDown && p.Node != "":
			where = " with its server " + p.Node + " down"
		case p.State == v1alpha1.PeerServerDown:
			where = " with no gateway server up"
		case p.Node != "":
			where = " without handshake, its server " + p.Node + " up"
		default:
			where = " without handshake"
		}
		out = append(out, p.Address+where)
	}
	return strings.Join(out, ", ")
}

// describeAs is describe after noun, in the plural for more than one peer.
func describeAs(noun string, peers []v1alpha1.SitePeerStatus) string {
	if len(peers) != 1 {
		noun += "s"
	}
	return noun + " " + describe(peers)
}

// portList is "port" or "ports" and the port names.
func portList(names []string) string {
	if len(names) == 1 {
		return "port " + names[0]
	}
	return "ports " + strings.Join(names, ", ")
}

// SetSite writes r into site's status. It keeps Accepted, serviceName and the
// ports' gatewayPort, and the lastTransitionTime of a condition whose status
// stays.
func SetSite(site *v1alpha1.DialinSite, r SiteResult) {
	reachable := make(map[string]bool, len(r.Status.Ports))
	for _, p := range r.Status.Ports {
		reachable[p.Name] = p.Reachable
	}
	for i := range site.Status.Ports {
		site.Status.Ports[i].Reachable = reachable[site.Status.Ports[i].Name]
	}
	site.Status.Peers = r.Status.Peers
	site.Status.ReadyPeers = r.Status.ReadyPeers
	site.Status.Zones = r.Status.Zones
	for _, c := range r.Status.Conditions {
		meta.SetStatusCondition(&site.Status.Conditions, c)
	}
}

// SetNotAccepted gives a site that is not accepted Ready=False (NotAccepted),
// with the reason of its Accepted condition, and clears what only an
// accepted site has: Degraded, ZoneRedundant, the peers, their counts and
// the ports' reachability.
func SetNotAccepted(site *v1alpha1.DialinSite) {
	message := "the site is not accepted"
	if c := meta.FindStatusCondition(site.Status.Conditions, v1alpha1.ConditionAccepted); c != nil {
		message += ": " + c.Reason
	}
	meta.SetStatusCondition(&site.Status.Conditions, metav1.Condition{
		Type: v1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonNotAccepted,
		Message: message, ObservedGeneration: site.Generation,
	})
	meta.RemoveStatusCondition(&site.Status.Conditions, v1alpha1.ConditionDegraded)
	meta.RemoveStatusCondition(&site.Status.Conditions, v1alpha1.ConditionZoneRedundant)
	for i := range site.Status.Ports {
		site.Status.Ports[i].Reachable = false
	}
	site.Status.Peers = nil
	site.Status.ReadyPeers = 0
	site.Status.Zones = 0
}

// noteLimit is the most bytes an Event's note may hold.
const noteLimit = 1024

// Event is a Kubernetes Event of a condition that changed.
type Event struct {
	Type      string // corev1.EventTypeNormal or corev1.EventTypeWarning
	Condition string // the condition's type
	Reason    string
	Note      string // the condition's message, cut to what a note may hold
}

// goodStatus is the status each condition has when all is well.
var goodStatus = map[string]metav1.ConditionStatus{
	v1alpha1.ConditionReady:         metav1.ConditionTrue,
	v1alpha1.ConditionKeyReady:      metav1.ConditionTrue,
	v1alpha1.ConditionAccepted:      metav1.ConditionTrue,
	v1alpha1.ConditionZoneRedundant: metav1.ConditionTrue,
	v1alpha1.ConditionDegraded:      metav1.ConditionFalse,
}

// Events returns an Event for each condition of after that before lacks or
// has with another status or reason: Normal when the condition has its good
// status, otherwise Warning. A condition that went away gives none.
func Events(before, after []metav1.Condition) []Event {
	var out []Event
	for _, c := range after {
		old := meta.FindStatusCondition(before, c.Type)
		if old != nil && old.Status == c.Status && old.Reason == c.Reason {
			continue
		}
		typ := corev1.EventTypeWarning
		if c.Status == goodStatus[c.Type] {
			typ = corev1.EventTypeNormal
		}
		note := c.Message
		if len(note) > noteLimit {
			note = note[:noteLimit]
		}
		out = append(out, Event{Type: typ, Condition: c.Type, Reason: c.Reason, Note: note})
	}
	return out
}
