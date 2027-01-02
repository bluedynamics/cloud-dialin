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
	"time"

	"github.com/bluedynamics/cloud-dialin/internal/epslices"
	"github.com/bluedynamics/cloud-dialin/internal/hold"
	"github.com/bluedynamics/cloud-dialin/internal/probe"
	"github.com/bluedynamics/cloud-dialin/internal/proxy"
)

const (
	// deleteSlicesTimeout bounds the deletion of the slices of the pod's sites
	// when the drain starts.
	deleteSlicesTimeout = 3 * time.Second
	// lastStepTimeout bounds the drain's last address-state save and the
	// deletion of the pod's slice of the WireGuard Service after it, both
	// together.
	lastStepTimeout = 3 * time.Second
)

// drainParts are what the drain takes out of service, in its order.
type drainParts struct {
	slices *loop // the slice loop, the only user of writer
	writer *epslices.Writer
	px     *proxy.Proxy
	// tracker, prober, listed and saveFrom are the state loop's.
	tracker  *hold.Tracker
	prober   *probe.Prober
	listed   []listedPeer
	saveFrom time.Time
	// state is the state loop; nil when Run's context ended before the
	// takeover allowed readiness.
	state *loop
}

// drain takes the pod out of service once Run's context has ended, so that
// callers move to other pods before it goes, and runs the first four steps
// of the shutdown (C15):
//
//  1. /readyz answers 503, Apply returns ErrStopped from now on, the slice
//     loop stops and the slices of the pod's sites are deleted with one call,
//     within deleteSlicesTimeout;
//  2. it waits until DrainDelay after the drain's start while the cluster's
//     data plane drops the pod; the site ports, the proxy, the probes and
//     the tunnels keep working. Step 1 runs inside the delay: while it fits
//     into DrainDelay, the drain takes at most DrainDelay plus DrainTimeout
//     plus lastStepTimeout, with the defaults 28 s of the pod's grace period
//     of 30 s. Step 1 waits for a sync of the slice loop to end and then up
//     to deleteSlicesTimeout; when it outlasts the delay, the drain is
//     longer by the difference;
//  3. the proxy refuses new connections and waits up to DrainTimeout for the
//     running ones, then closes the rest;
//  4. the held peers are counted as released for the shutdown, the address
//     state is saved one last time, and the node's slice of the WireGuard
//     Service is deleted while it names this pod, both within
//     lastStepTimeout. Until here that slice stays as it is: the tunnels carry
//     the running connections, and a data plane may delete the UDP flows of an
//     endpoint that leaves.
//
// The fifth step, stopping the loops and closing the device, is Run's: the
// loops that work through the drain run on a context that Run's context does
// not end, so the member Lease is renewed until then. Every step logs its
// failure and the drain goes on.
func (g *Gateway) drain(d drainParts) {
	g.log.Info("draining", "delay", g.opts.DrainDelay, "timeout", g.opts.DrainTimeout)
	delayEnd := time.Now().Add(g.opts.DrainDelay)
	g.setDraining()
	// No Apply changes the parts while they go out of service.
	g.stopApplying()
	// The Writer is not safe for concurrent use: DeleteAll may run only once
	// the slice loop's Sync can no longer.
	d.slices.stop()
	g.deleteSlices(d.writer)

	time.Sleep(time.Until(delayEnd)) // no wait when step 1 outlasted the delay

	g.shutdownProxy(d.px)

	d.tracker.ReleaseAll(hold.ReasonShutdown)
	ctx, cancel := context.WithTimeout(context.Background(), lastStepTimeout)
	defer cancel()
	if d.state == nil {
		// The state loop never ran, so the stored state stays as loaded.
		g.log.Info("no address-state save at shutdown", "reason", "takeover not ended")
	} else {
		// No periodic save may land after the last one.
		d.state.stop()
		g.lastSave(ctx, d.tracker, d.prober, d.listed, d.saveFrom)
	}
	// The writer logs a failure. A slice left behind names an address on this
	// node only, and the next start on the node takes it over.
	_ = d.writer.DeleteGateway(ctx)
}

// setDraining makes /readyz answer 503 for the rest of the gateway's life.
func (g *Gateway) setDraining() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.draining = true
}

// deleteSlices deletes the slices of the pod's sites, so that no new caller is
// sent to the pod.
func (g *Gateway) deleteSlices(w *epslices.Writer) {
	ctx, cancel := context.WithTimeout(context.Background(), deleteSlicesTimeout)
	defer cancel()
	// Slices left behind are deleted by the other pods once the pod's member
	// Lease has expired.
	if err := w.DeleteAll(ctx); err != nil {
		g.log.Warn("delete the slices of the pod's sites at shutdown failed", "node", g.opts.Node, "error", err)
		return
	}
	g.log.Info("deleted the slices of the pod's sites at shutdown", "node", g.opts.Node)
}

// shutdownProxy closes the site ports and waits up to DrainTimeout for the
// running connections; the proxy closes the rest then.
func (g *Gateway) shutdownProxy(px *proxy.Proxy) {
	ctx, cancel := context.WithTimeout(context.Background(), g.opts.DrainTimeout)
	defer cancel()
	if err := px.Shutdown(ctx); err != nil {
		g.log.Warn("drain timeout passed, closed the connections still open", "timeout", g.opts.DrainTimeout)
	}
}

// lastSave saves the address state as it is now, whatever saveDue would
// say, so that the next pod on this address finds the newest endpoints.
// Before saveFrom, after a failed load, it saves nothing; see loadState.
func (g *Gateway) lastSave(ctx context.Context, tracker *hold.Tracker, prober *probe.Prober,
	listed []listedPeer, saveFrom time.Time) {
	now := time.Now()
	if now.Before(saveFrom) {
		g.log.Info("no address-state save at shutdown", "reason", "failed load", "keepUntil", saveFrom)
		return
	}
	st := g.currentState(tracker, prober, listed, now)
	if err := g.opts.Store.Save(ctx, st); err != nil {
		g.log.Error("save address state at shutdown failed", "error", err)
		return
	}
	g.log.Info("address state saved at shutdown", "peers", len(st.Peers))
}
