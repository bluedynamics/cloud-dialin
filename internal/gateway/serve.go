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
	"context"
	"sync"
	"time"

	"github.com/bluedynamics/cloud-dialin/internal/epslices"
	"github.com/bluedynamics/cloud-dialin/internal/hold"
	"github.com/bluedynamics/cloud-dialin/internal/member"
	"github.com/bluedynamics/cloud-dialin/internal/probe"
)

const (
	// sliceInterval is the time between two syncs of the pod's slices.
	sliceInterval = time.Second
	// sliceResyncInterval is the time between two reads of the pod's slices
	// from the API, so a slice deleted or changed behind the pod returns.
	sliceResyncInterval = 5 * time.Minute
	// deadDeleteInterval is the time after which the slices of a member that
	// is still dead are deleted once more, in case its pod wrote one meanwhile.
	deadDeleteInterval = 60 * time.Second
	// deadQueueSize is the capacity of each channel between the member loop
	// and the cleanup goroutine.
	deadQueueSize = 64
)

// sliceGate holds the pod's readiness back until its slices are written
// (C21): Run closes takeoverDone once the takeover allows readiness, and the
// slice loop closes synced after the first Sync that started after that and
// returned without error.
type sliceGate struct {
	takeoverDone chan struct{}
	synced       chan struct{}
}

func newSliceGate() sliceGate {
	return sliceGate{takeoverDone: make(chan struct{}), synced: make(chan struct{})}
}

// deadQueue carries the dead members whose slices are due for a delete from
// the member loop to the cleanup goroutine, and back those whose delete
// failed. Neither side waits on a full channel.
type deadQueue struct {
	due    chan member.Member
	failed chan member.Member
}

func newDeadQueue() deadQueue {
	return deadQueue{due: make(chan member.Member, deadQueueSize), failed: make(chan member.Member, deadQueueSize)}
}

// startServing starts the member loop, the cleanup goroutine and the slice
// loop; all join wg and end with ctx, the slice loop also when stopped. It
// returns the slice loop's writer, which the drain uses once the loop has
// stopped, and the slice loop.
func (g *Gateway) startServing(ctx context.Context, wg *sync.WaitGroup, tracker *hold.Tracker,
	prober *probe.Prober, gate sliceGate) (*epslices.Writer, *loop) {
	membership := member.New(member.Options{
		Client: g.opts.Client, Namespace: g.opts.Namespace, Gateway: g.opts.Gateway, Node: g.opts.Node,
		Identity: g.opts.Identity, Duration: g.opts.LeaseDuration, Owner: g.opts.Owner, Logger: g.log,
	})
	slicesOpts := epslices.Options{
		Client: g.opts.Client, Namespace: g.opts.Namespace, Gateway: g.opts.Gateway, Node: g.opts.Node,
		Identity: g.opts.Identity, Zone: g.opts.Zone, PodIP: g.opts.PodIP, Logger: g.log,
	}
	writer := epslices.NewWriter(slicesOpts)
	dead := newDeadQueue()
	wg.Go(func() { g.memberLoop(ctx, membership, writer, dead) })
	wg.Go(func() { g.cleanupLoop(ctx, slicesOpts, dead) })
	return writer, startLoop(ctx, wg, func(ctx context.Context) { g.sliceLoop(ctx, writer, tracker, prober, gate) })
}

// memberLoop steps the membership every LeaseRenewInterval until ctx ends. A
// renewal after a lapse makes the writer read the pod's slices again, since
// other pods may have deleted them meanwhile. After a step without error it
// hands every member that turned dead, and every member still dead once more
// every deadDeleteInterval, to the cleanup goroutine, which deletes their
// slices. The loop never waits for a slice call, so a slow API server does
// not delay the renewal of the pod's own Lease. A failed step hands nothing
// on: while this pod cannot read the Leases, it cannot tell a dead member
// from a live one it no longer sees renew.
func (g *Gateway) memberLoop(ctx context.Context, m *member.Membership, w *epslices.Writer, q deadQueue) {
	tick := time.NewTicker(g.opts.LeaseRenewInterval)
	defer tick.Stop()
	handed := map[member.Member]time.Time{} // dead member → its last hand-off
	for {
		recovered, err := m.Step(ctx)
		if recovered {
			w.Resync()
		}
		if err == nil {
			handed = q.handOff(m.Dead(), handed, time.Now())
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// handOff hands each dead member to the cleanup goroutine that has no
// hand-off in handed, whose last one is deadDeleteInterval back, or whose
// delete failed since, and returns the record of the dead members' hand-offs.
// A member that the full channel does not take is handed at the next step; a
// member no longer dead drops out.
func (q deadQueue) handOff(dead []member.Member, handed map[member.Member]time.Time,
	now time.Time) map[member.Member]time.Time {
	for drained := false; !drained; {
		select {
		case m := <-q.failed:
			delete(handed, m)
		default:
			drained = true
		}
	}
	record := make(map[member.Member]time.Time, len(dead))
	for _, m := range dead {
		if last, ok := handed[m]; ok && now.Sub(last) < deadDeleteInterval {
			record[m] = last
			continue
		}
		select {
		case q.due <- m:
			record[m] = now
		default:
		}
	}
	return record
}

// cleanupLoop deletes the slices of each dead member that the member loop
// hands it, with one call per member, until ctx ends. It hands a member whose
// delete failed back, so the member loop hands it again at its next step.
func (g *Gateway) cleanupLoop(ctx context.Context, o epslices.Options, q deadQueue) {
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-q.due:
			if err := epslices.DeletePod(ctx, o, m.Holder); err != nil {
				if ctx.Err() != nil {
					return
				}
				g.log.Warn("delete the slices of a dead member failed", "node", m.Node, "holder", m.Holder, "error", err)
				select {
				case q.failed <- m:
				default: // the member loop hands it again after deadDeleteInterval
				}
				continue
			}
			g.log.Info("deleted the slices of a dead member", "node", m.Node, "holder", m.Holder)
		}
	}
}

// sliceLoop syncs the pod's slices every sliceInterval until ctx ends, and
// makes the writer read them from the API first every sliceResyncInterval.
// When the takeover ends it syncs at once instead of at the next tick, and
// after the first sync since then that returned without error it closes
// gate.synced.
func (g *Gateway) sliceLoop(ctx context.Context, w *epslices.Writer, tracker *hold.Tracker,
	prober *probe.Prober, gate sliceGate) {
	tick := time.NewTicker(sliceInterval)
	defer tick.Stop()
	lastResync := time.Now()
	wake := gate.takeoverDone // nil once a sync after the takeover has started
	synced := false
	for {
		if time.Since(lastResync) >= sliceResyncInterval {
			w.Resync()
			lastResync = time.Now()
		}
		afterTakeover := isClosed(gate.takeoverDone)
		if afterTakeover {
			wake = nil
		}
		// The writer logs every failed write; the next round retries.
		err := w.Sync(ctx, g.desiredSlices(tracker, prober))
		if err != nil && ctx.Err() == nil {
			g.log.Debug("sync endpoint slices failed", "error", err)
		}
		if err == nil && afterTakeover && !synced {
			close(gate.synced)
			synced = true
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-wake:
		}
	}
}

// isClosed reports whether ch is closed.
func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// desiredSlices returns one slice per site of the configuration of which the
// pod holds a peer, ready while every port of the site in the configuration
// passes its probes, in the order of the sites.
func (g *Gateway) desiredSlices(tracker *hold.Tracker, prober *probe.Prober) []epslices.Desired {
	var out []epslices.Desired
	for _, s := range g.config().Sites {
		for _, p := range s.Peers {
			if tracker.Held(p.PublicKey) {
				out = append(out, epslices.Desired{
					Site: s.Name, ServiceName: s.ServiceName, Ports: s.Ports, Ready: prober.SiteReady(s),
					SiteUID: s.UID,
				})
				break
			}
		}
	}
	return out
}
