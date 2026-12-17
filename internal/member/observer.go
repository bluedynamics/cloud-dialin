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

package member

import (
	"cmp"
	"slices"
	"strings"
	"sync"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
)

// Observer judges members from reads of their Leases. A member is dead when
// its Lease keeps the same renewTime and holder for the Lease's duration,
// timed on the observer's clock only: the timestamps inside a Lease are
// compared with each other, never with that clock.
type Observer struct {
	mu       sync.Mutex
	duration time.Duration
	lastRead time.Time               // zero before the first read
	observed map[string]*observation // by Lease name
	dead     []Member
	alive    map[string]bool // nodes with a Lease not judged dead
	renewed  map[string]bool // of those, the nodes with a Lease seen to change since its count started
}

// observation is what the observer saw of one Lease.
type observation struct {
	renewTime time.Time
	holder    string
	seen      time.Time // when this renewTime and holder were first read
	duration  time.Duration
	dead      bool
	// unproven marks a Lease first read when a count started, with the
	// observer or after a lapse: no renewal of it has been seen since.
	unproven bool
}

// Member is a member judged dead: the node its Lease names and the identity
// that held the Lease, which the slices of that pod start carry.
type Member struct{ Node, Holder string }

// NewObserver returns an Observer. duration is the default for a Lease
// without a positive duration, and the lapse rule uses half of it.
func NewObserver(duration time.Duration) *Observer {
	return &Observer{duration: duration, observed: map[string]*observation{}}
}

// SetDuration makes d the default for a Lease without a positive duration
// and the base of the lapse rule. The counts go on: each Lease is timed by
// its own duration, which every read takes again, so a member judged dead
// stays dead (carry-over item 41).
func (o *Observer) SetDuration(d time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.duration = d
}

// Observe takes one read of the Leases, made at now. The caller takes now
// before it lists the Leases, so a slow list cannot make a Lease that was
// renewed in time look expired. After a lapse of more than half the duration
// since the previous read every count starts again: renewals may have gone
// unseen. Leases without the node annotation are no members.
func (o *Observer) Observe(now time.Time, leases []coordinationv1.Lease) {
	o.mu.Lock()
	defer o.mu.Unlock()
	restart := o.lastRead.IsZero() || now.Sub(o.lastRead) > o.duration/2
	next := map[string]*observation{}
	alive, renewed := map[string]bool{}, map[string]bool{}
	var dead []Member
	for i := range leases {
		lease := &leases[i]
		node := lease.Annotations[AnnotationNode]
		if node == "" {
			continue
		}
		obs := o.observe(lease, now, restart)
		next[lease.Name] = obs
		if !obs.dead && now.Sub(obs.seen) >= obs.duration {
			obs.dead = true
		}
		if !obs.dead {
			alive[node] = true
			renewed[node] = renewed[node] || !obs.unproven
			continue
		}
		if mem := (Member{Node: node, Holder: obs.holder}); !slices.Contains(dead, mem) {
			dead = append(dead, mem)
		}
	}
	slices.SortFunc(dead, func(a, b Member) int {
		return cmp.Or(strings.Compare(a.Node, b.Node), strings.Compare(a.Holder, b.Holder))
	})
	o.observed = next
	o.dead = dead
	o.alive, o.renewed = alive, renewed
	o.lastRead = now
}

// Dead returns the members judged dead at the last read, sorted by node and
// holder: one entry per (node, holder), also when several Leases name them.
func (o *Observer) Dead() []Member {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.dead)
}

// Alive reports whether, at the last read, a Lease named node and was not
// judged dead.
func (o *Observer) Alive(node string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.alive[node]
}

// AliveAsCarried reports whether node counts as alive for a caller that
// carried the members' liveness from before the observer's counts started,
// as the controller does in a gateway's status, and that carried node as
// ready or not. A count starts with the observer and again after a lapse,
// and its first read has seen no renewal. A node carried as ready counts as
// alive as Alive says. One carried as not ready counts as alive only once a
// Lease of it that is not judged dead has changed renewTime or holder, or
// appeared, since the count started: so a member that died before the count
// started is not reported alive for one duration. Dead is the same for both.
func (o *Observer) AliveAsCarried(node string, carriedReady bool) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if carriedReady {
		return o.alive[node]
	}
	return o.renewed[node]
}

// observe returns the observation for a Lease: the earlier one while renewTime
// and holder are unchanged and the count goes on, a fresh one otherwise,
// unproven when the count starts with this read. A Lease without a positive
// duration gets the observer's. The caller holds o.mu.
func (o *Observer) observe(lease *coordinationv1.Lease, now time.Time, restart bool) *observation {
	var renew time.Time
	if lease.Spec.RenewTime != nil {
		renew = lease.Spec.RenewTime.Time
	}
	holder := ""
	if lease.Spec.HolderIdentity != nil {
		holder = *lease.Spec.HolderIdentity
	}
	// A duration of 0 s or less, from another writer or from a duration below
	// 1 s cut to whole seconds, would make the member dead at first sight.
	duration := o.duration
	if d := lease.Spec.LeaseDurationSeconds; d != nil && *d > 0 {
		duration = time.Duration(*d) * time.Second
	}
	prev := o.observed[lease.Name]
	if prev != nil && !restart && prev.renewTime.Equal(renew) && prev.holder == holder {
		prev.duration = duration
		return prev
	}
	return &observation{renewTime: renew, holder: holder, seen: now, duration: duration, unproven: restart}
}
