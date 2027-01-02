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

package gateway_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	discoveryclient "k8s.io/client-go/kubernetes/typed/discovery/v1"
	k8stesting "k8s.io/client-go/testing"

	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/gateway"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
	"github.com/bluedynamics/cloud-dialin/internal/wgtest"
)

// drainOptions configures a gateway on b with a drain delay of 500 ms and a
// drain timeout of 2 s.
func drainOptions(b *siteBed, store addrstate.Store) gateway.Options {
	opts := b.options(store)
	opts.DrainDelay = 500 * time.Millisecond
	opts.DrainTimeout = 2 * time.Second
	return opts
}

func TestDrainOrder(t *testing.T) {
	b, acme := newAcmeBed(t)
	g := serveAcmeWith(t, b, acme, drainOptions(b, &memStore{}))
	h := g.g.Handler()
	addr := g.g.ProxyAddr("acme", "http")
	open := dialProxy(t, addr)
	roundTrip(t, open, "before the drain")
	require.Equal(t, http.StatusOK, readyzCode(h))

	cancelled := time.Now()
	g.cancel()
	renewedAtCancel, err := leaseRenewTime(b.client, workerNode)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return sliceGone(b.client, acmeSlice) && readyzCode(h) == http.StatusServiceUnavailable
	}, time.Until(cancelled.Add(300*time.Millisecond)), 10*time.Millisecond,
		"300 ms after the cancel the slice is still there or /readyz answers 200")

	time.Sleep(time.Until(cancelled.Add(400 * time.Millisecond)))
	during := dialProxy(t, addr)
	roundTrip(t, during, "during the drain delay")
	// Closed at once, so that only the first connection keeps the drain going.
	require.NoError(t, during.Close())

	time.Sleep(time.Until(cancelled.Add(700 * time.Millisecond)))
	late, err := net.DialTimeout("tcp", addr.String(), time.Second)
	if err == nil {
		_ = late.Close()
	}
	require.ErrorIs(t, err, syscall.ECONNREFUSED, "a new connection 700 ms after the cancel")
	roundTrip(t, open, "after the site ports closed")
	// The member Lease is renewed until the drain's last step.
	waitRenewals(t, b.client, workerNode, renewedAtCancel, 2, time.Second)
	require.False(t, g.finished(), "Run returned while a connection was still open")

	closed := time.Now()
	require.NoError(t, open.Close())
	require.NoError(t, g.wait(time.Second), "Run after the last connection closed")
	t.Logf("Run returned %v after the last connection closed, %v after the cancel",
		time.Since(closed), time.Since(cancelled))
}

func TestDrainDelayCountsFromTheCancel(t *testing.T) {
	b, acme := newAcmeBed(t)
	// Every DeleteCollection of slices takes 400 ms, so the drain's DeleteAll
	// does. The fake API server holds its lock meanwhile, which only slows
	// the gateway's other requests.
	var deletedAt atomic.Int64 // UnixNano
	b.client.PrependReactor("delete-collection", "endpointslices", func(k8stesting.Action) (bool, runtime.Object, error) {
		time.Sleep(400 * time.Millisecond)
		deletedAt.Store(time.Now().UnixNano())
		return false, nil, nil
	})
	g := serveAcmeWith(t, b, acme, drainOptions(b, &memStore{}))
	addr := g.g.ProxyAddr("acme", "http")

	cancelled := time.Now()
	g.cancel()
	// The 500 ms drain delay counts from the cancel: the slow DeleteAll runs
	// inside it instead of before it.
	time.Sleep(time.Until(cancelled.Add(700 * time.Millisecond)))
	late, err := net.DialTimeout("tcp", addr.String(), time.Second)
	if err == nil {
		_ = late.Close()
	}
	require.ErrorIs(t, err, syscall.ECONNREFUSED, "the site ports still took connections 700 ms after the cancel")
	require.GreaterOrEqual(t, time.Unix(0, deletedAt.Load()).Sub(cancelled), 400*time.Millisecond,
		"the drain's slice delete was not slowed; the test proves nothing")
	assert.True(t, sliceGone(b.client, acmeSlice))
}

func TestDrainTimeoutClosesConnections(t *testing.T) {
	b, acme := newAcmeBed(t)
	g := serveAcmeWith(t, b, acme, drainOptions(b, &memStore{}))
	open := dialProxy(t, g.g.ProxyAddr("acme", "http"))
	roundTrip(t, open, "before the drain")

	cancelled := time.Now()
	g.cancel()
	require.NoError(t, g.wait(3500*time.Millisecond))
	took := time.Since(cancelled)
	t.Logf("Run returned %v after the cancel", took)
	// The drain delay of 500 ms plus the drain timeout of 2 s.
	assert.GreaterOrEqual(t, took, 2400*time.Millisecond, "Run returned before the drain timeout")

	require.NoError(t, open.SetReadDeadline(time.Now().Add(time.Second)))
	_, err := open.Read(make([]byte, 1))
	require.Error(t, err, "the connection still answers after the drain")
	var ne net.Error
	assert.False(t, errors.As(err, &ne) && ne.Timeout(), "the connection is still open after the drain")
}

func TestLastSaveAtShutdown(t *testing.T) {
	b, acme := newAcmeBed(t)
	store := &memStore{}
	opts := b.options(store)
	// Only the state loop's first round saves, before the remote dials: the
	// peer can reach the store through the last save only.
	opts.StateInterval = time.Hour
	g := run(t, opts)
	require.Eventually(t, func() bool { return len(store.savedStates()) == 1 }, time.Second, poll,
		"the state loop's first round did not save")
	b.startRemote(t, acme).ServeEcho(t, 8080)
	require.Eventually(t, func() bool { return sliceReady(b.client, acmeSlice) }, 15*time.Second, sitePoll,
		"the slice of acme never turned ready")
	require.Empty(t, store.current().Peers, "a save before the shutdown listed the peer; the test proves nothing")

	g.stop(t)
	st := store.current()
	require.Len(t, st.Peers, 1, "the last save does not list the held peer")
	assert.Equal(t, workerNode, st.Node)
	assert.Equal(t, acme.pub().String(), st.Peers[0].PublicKey)
	assert.Equal(t, acme.source.String(), st.Peers[0].Endpoint)
	assert.WithinDuration(t, time.Now(), st.Peers[0].LastHandshake, wgtest.SessionTimeout+5*time.Second)
}

func TestLastSaveIgnoresTheRateLimit(t *testing.T) {
	b, acme := newAcmeBed(t)
	store := &memStore{}
	g := serveAcmeWith(t, b, acme, b.options(store))
	require.Eventually(t, func() bool {
		p := store.current().Peers
		return len(p) == 1 && p[0].Endpoint == acme.source.String()
	}, wgtest.SessionTimeout, poll, "the store never held the peer")

	cancelled := time.Now()
	g.stop(t)
	saves := store.savedStates()
	require.GreaterOrEqual(t, len(saves), 2)
	last, before := saves[len(saves)-1], saves[len(saves)-2]
	assert.True(t, last.at.After(cancelled), "no save after the cancel")
	require.Len(t, last.state.Peers, 1)
	require.Len(t, before.state.Peers, 1)
	assert.True(t, samePeerState(before.state.Peers[0], last.state.Peers[0]),
		"the state changed, so a periodic save may have written it; the test proves nothing")
}

func TestNoLastSaveBeforeTheTakeoverEnds(t *testing.T) {
	tb := newTestbed(t)
	// The listed peer's remote never runs: the gateway waits for the 20 s
	// deadline, and its takeover has not ended when the test stops it.
	store := &memStore{state: tb.pendingState(time.Now().Add(-10 * time.Second))}
	g := run(t, tb.options(store))
	require.Eventually(t, func() bool { return g.g.ProxyAddr("acme", "http") != nil }, time.Second, poll,
		"the device did not open")
	require.Equal(t, 1, g.status().Takeover.Listed)
	require.False(t, g.status().Takeover.Done)

	g.stop(t)
	assert.Empty(t, store.savedStates(), "a gateway whose takeover never ended saved at shutdown")
}

func TestNoLastSaveWhileTheFailedLoadHolds(t *testing.T) {
	tb := newTestbed(t)
	pending := tb.pendingState(time.Now().Add(-10 * time.Second))
	store := &memStore{loadErr: errors.New("injected load failure"), state: pending}
	opts := tb.options(store)
	opts.LoadTimeout = 300 * time.Millisecond
	g := run(t, opts)
	g.waitReady(t, opts.LoadTimeout+500*time.Millisecond)

	g.stop(t)
	assert.Empty(t, store.savedStates(), "saved at shutdown within 180 s after a failed load")
	kept := store.current()
	require.Len(t, kept.Peers, 1)
	assert.True(t, samePeerState(pending.Peers[0], kept.Peers[0]), "the stored state is kept")
}

func TestDrainResetsUnrecoveredListedPeers(t *testing.T) {
	b, acme := newAcmeBed(t)
	store := &memStore{state: addrstate.State{Node: workerNode, Peers: []addrstate.PeerState{{
		PublicKey: acme.pub().String(), Endpoint: acme.source.String(),
		// The window ends 20 s from now, long after the drain began.
		LastHandshake: time.Now().Add(-160 * time.Second),
	}}}}
	opts := b.options(store)
	opts.DrainDelay = 3 * time.Second
	g := run(t, opts)
	require.Eventually(t, func() bool { return g.g.ProxyAddr("acme", "http") != nil }, time.Second, poll,
		"the device did not open")
	// A remote with another key at the listed endpoint, as in
	// TestUnrecoveredListedPeerIsReset: the takeover sets the endpoint, but no
	// handshake with the listed peer can complete.
	impostorKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	b.startRemote(t, siteRemote{key: impostorKey, addr: acme.addr, source: acme.source})
	require.Eventually(t, func() bool {
		st := g.status()
		return st.Takeover.Peers[0].SourceSeen && st.Peers[0].Endpoint == acme.source.String()
	}, 5*time.Second, poll, "the takeover did not set the listed endpoint")
	require.False(t, g.status().Ready, "the takeover must still run when the drain starts")

	cancelled := time.Now()
	g.cancel()
	require.Eventually(t, func() bool { return g.status().Peers[0].Endpoint == "" }, time.Second, poll,
		"the endpoint the interrupted takeover set outlived it")
	// Outside Run the status reports no endpoint for any peer.
	require.False(t, g.finished(), "Run returned already; the endpoint check proves nothing")
	assert.Less(t, time.Since(cancelled), opts.DrainDelay)
	assert.Equal(t, 0, g.status().Takeover.Recovered)
}

// A drain that starts while an Apply waits for the first probe of a port it
// adds does not wait for that probe: the slices go within 3 s of the
// cancel, and Run returns.
func TestDrainDoesNotWaitForAnApplysProbe(t *testing.T) {
	b, acme := newAcmeBed(t)
	opts := drainOptions(b, &memStore{})
	// Far beyond the 3 s bound of the slice deletion.
	opts.ProbeTimeout = 20 * time.Second
	g := serveAcmeWith(t, b, acme, opts)
	// acme's remote answers no more, so the first probe of the port the
	// Apply adds hangs for ProbeTimeout.
	b.net.Drop(acme.source, gwSource, true)
	withAlt := cloneConfig(b.sites)
	withAlt.Sites[0].Ports = append(withAlt.Sites[0].Ports, sitePort(t, "alt", 8081))
	releaseSitePorts(withAlt)
	applied := make(chan error, 1)
	go func() { applied <- g.g.Apply(withAlt) }()
	require.Never(t, func() bool { return len(applied) > 0 }, 300*time.Millisecond, 10*time.Millisecond,
		"Apply did not wait for alt's probe; the test proves nothing")

	cancelled := time.Now()
	g.cancel()
	require.Eventually(t, func() bool { return sliceGone(b.client, acmeSlice) },
		time.Until(cancelled.Add(3*time.Second)), 10*time.Millisecond, "the slices outlived the cancel by 3 s")
	require.NoError(t, g.wait(3*time.Second), "Run after the cancel")
	t.Logf("Run returned %v after the cancel", time.Since(cancelled))
	select {
	case err := <-applied:
		require.NoError(t, err)
	default:
		t.Fatal("Apply had not returned when Run did")
	}
}

// sliceStore is a memStore that keeps the pod's slice of the WireGuard
// Service as it was at the last Save, nil when there was none. Read it once
// Run has returned.
type sliceStore struct {
	memStore
	client *fake.Clientset
	atSave *discoveryv1.EndpointSlice
}

func (s *sliceStore) Save(ctx context.Context, st addrstate.State) error {
	s.atSave = nil
	if slice, err := getSlice(s.client, gatewaySlice); err == nil {
		s.atSave = slice
	}
	return s.memStore.Save(ctx, st)
}

// The pod's endpoint in the WireGuard Service stays as it is while the pod
// drains, since the tunnels carry the running connections until the end, and
// goes after the last save.
func TestGatewaySliceStaysThroughTheDrain(t *testing.T) {
	b, acme := newAcmeBed(t)
	store := &sliceStore{client: b.client}
	g := serveAcmeWith(t, b, acme, drainOptions(b, store))
	addr := g.g.ProxyAddr("acme", "http")
	open := dialProxy(t, addr)
	roundTrip(t, open, "before the drain")
	before, err := getSlice(b.client, gatewaySlice)
	require.NoError(t, err)

	cancelled := time.Now()
	g.cancel()
	require.Eventually(t, func() bool { return sliceGone(b.client, acmeSlice) }, 300*time.Millisecond, poll,
		"the site's slice is still there")
	// The site ports have closed, and the open connection holds the drain.
	time.Sleep(time.Until(cancelled.Add(700 * time.Millisecond)))
	late, err := net.DialTimeout("tcp", addr.String(), time.Second)
	if err == nil {
		_ = late.Close()
	}
	require.ErrorIs(t, err, syscall.ECONNREFUSED, "a new connection 700 ms after the cancel")
	roundTrip(t, open, "after the site ports closed")
	during, err := getSlice(b.client, gatewaySlice)
	require.NoError(t, err)
	assert.Equal(t, before, during)

	closed := time.Now()
	require.NoError(t, open.Close())
	require.NoError(t, g.wait(time.Second), "Run after the last connection closed")
	saves := store.savedStates()
	require.True(t, saves[len(saves)-1].at.After(closed), "no save after the proxy's shutdown; the test proves nothing")
	assert.Equal(t, before, store.atSave, "the slice at the last save")
	assert.True(t, sliceGone(b.client, gatewaySlice), "the slice outlived Run")
	assert.Equal(t, 1, sliceWrites(b.client, gatewaySlice))
}

// A pod that is stopped while its takeover still runs saves nothing, and
// deletes its slice of the WireGuard Service all the same.
func TestDrainBeforeTheTakeoverEndsDeletesTheGatewaySlice(t *testing.T) {
	tb := newTestbed(t)
	// The listed peer's remote never runs.
	store := &memStore{state: tb.pendingState(time.Now().Add(-10 * time.Second))}
	g := run(t, tb.options(store))
	slice := "main-wireguard." + nodeName
	require.Eventually(t, func() bool { return !sliceGone(tb.client, slice) }, time.Second, poll,
		"no slice of the WireGuard Service")
	require.False(t, g.status().Takeover.Done)

	g.stop(t)
	require.Empty(t, store.savedStates(), "the state loop ran; the test proves nothing")
	assert.True(t, sliceGone(tb.client, slice))
}

// hangingStore is a memStore whose Saves hang until their context ends, once
// hang is set.
type hangingStore struct {
	memStore
	hang atomic.Bool
}

func (s *hangingStore) Save(ctx context.Context, st addrstate.State) error {
	if s.hang.Load() {
		<-ctx.Done()
		return ctx.Err()
	}
	return s.memStore.Save(ctx, st)
}

// hangingDelete is a clientset whose Delete of a slice hangs until its
// context ends.
type hangingDelete struct{ kubernetes.Interface }

func (c hangingDelete) DiscoveryV1() discoveryclient.DiscoveryV1Interface {
	return hangingDiscovery{c.Interface.DiscoveryV1()}
}

type hangingDiscovery struct {
	discoveryclient.DiscoveryV1Interface
}

func (d hangingDiscovery) EndpointSlices(ns string) discoveryclient.EndpointSliceInterface {
	return hangingSlices{d.DiscoveryV1Interface.EndpointSlices(ns)}
}

type hangingSlices struct {
	discoveryclient.EndpointSliceInterface
}

func (hangingSlices) Delete(ctx context.Context, _ string, _ metav1.DeleteOptions) error {
	<-ctx.Done()
	return ctx.Err()
}

// The last save and the delete of the slice after it have 3 s together, so an
// API server that answers neither does not stretch the drain beyond its
// bound.
func TestLastSaveAndSliceDeleteShareTheirBound(t *testing.T) {
	b, _ := newAcmeBed(t)
	store := &hangingStore{}
	opts := b.options(store)
	opts.Client = hangingDelete{b.client}
	g := run(t, opts)
	require.Eventually(t, func() bool {
		return len(store.savedStates()) > 0 && !sliceGone(b.client, gatewaySlice)
	}, 2*time.Second, poll, "no save or no slice of the WireGuard Service")

	store.hang.Store(true)
	cancelled := time.Now()
	g.cancel()
	require.NoError(t, g.wait(8*time.Second))
	took := time.Since(cancelled)
	assert.GreaterOrEqual(t, took, 3*time.Second, "the last save did not hang; the test proves nothing")
	assert.Less(t, took, 4*time.Second)
	assert.False(t, sliceGone(b.client, gatewaySlice), "the delete did not hang; the test proves nothing")
}
