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
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/gateway"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
	"github.com/bluedynamics/cloud-dialin/internal/wgtest"
)

func TestFreshStartIsReadyAtOnce(t *testing.T) {
	tb := newTestbed(t)
	store := &memStore{}
	logs := &logBuffer{}
	opts := tb.options(store)
	opts.Logger = logs.logger()
	g := run(t, opts)

	g.waitReady(t, 100*time.Millisecond)
	st := g.status()
	assert.Equal(t, 0, st.Takeover.Listed)
	assert.True(t, st.Takeover.Done)
	require.Len(t, st.Peers, 1)
	assert.Equal(t, tb.remotePub().String(), st.Peers[0].PublicKey)
	assert.Equal(t, remoteAddr.String(), st.Peers[0].Address)
	assert.False(t, st.Peers[0].ProbeOK)

	tb.startRemote(t)
	require.Eventually(t, func() bool { return g.status().Peers[0].ProbeOK }, wgtest.SessionTimeout, poll,
		"the probe never reached the remote")
	st = g.status()
	assert.Equal(t, remoteSource, st.Peers[0].Endpoint)
	assert.WithinDuration(t, time.Now(), st.Peers[0].ProbeAt, 2*loopInterval+time.Second)

	var saved addrstate.State
	require.Eventually(t, func() bool {
		for _, s := range store.savedStates() {
			if len(s.state.Peers) == 1 {
				saved = s.state
				return true
			}
		}
		return false
	}, 3*loopInterval, poll, "no Save held the peer")
	assert.Equal(t, nodeName, saved.Node)
	assert.Equal(t, tb.remotePub().String(), saved.Peers[0].PublicKey)
	assert.Equal(t, remoteSource, saved.Peers[0].Endpoint)
	assert.WithinDuration(t, time.Now(), saved.Peers[0].LastHandshake, wgtest.SessionTimeout)

	assert.Contains(t, logs.String(), "component=wireguard", "the device logs through the gateway's logger")
}

func TestRestartRecoversViaTakeover(t *testing.T) {
	tb := newTestbed(t)
	store := &memStore{}
	g1 := establish(t, tb, store)
	g1.stop(t)

	logs := &logBuffer{}
	opts := tb.options(store)
	opts.Logger = logs.logger()
	started := time.Now()
	g2 := run(t, opts)

	var st gateway.Status
	require.Eventually(t, func() bool {
		st = g2.status()
		return st.Takeover.Recovered == 1
	}, wgtest.SessionTimeout, 5*time.Millisecond, "the takeover did not recover the peer")
	recoveredAt := time.Now()
	assert.Equal(t, 1, st.Takeover.Listed)
	// C13: a recovery is a handshake and ProbeOK is the prober's state, so
	// ProbeOK follows within a prober tick, not at once.
	require.Eventually(t, func() bool { return g2.status().Peers[0].ProbeOK }, 2*time.Second, 5*time.Millisecond,
		"ProbeOK not set at recovery")
	// The next slice sync, within a second, writes that result and ends the
	// wait for it.
	g2.waitReady(t, 2*time.Second)
	assert.Less(t, time.Since(started), wgtest.SessionTimeout, "readiness must come from recovery, not the deadline")
	t.Logf("recovery visible %v after start", recoveredAt.Sub(started))

	require.Eventually(t, func() bool { return g2.status().Takeover.Done }, time.Second, poll)
	st = g2.status()
	require.Len(t, st.Takeover.Peers, 1)
	tp := st.Takeover.Peers[0]
	assert.Equal(t, tb.remotePub().String(), tp.PublicKey)
	assert.True(t, tp.SourceSeen)
	assert.True(t, tp.Recovered)
	assert.Positive(t, tp.AfterSeconds)
	assert.LessOrEqual(t, tp.SourceAfterSeconds, tp.AfterSeconds)
	assert.Equal(t, 1, strings.Count(logs.String(), "takeover result"), "each peer's final result is logged once")
}

func TestRecoveryAfterReadySetsProbeOK(t *testing.T) {
	tb := newTestbed(t)
	store := &memStore{}
	g1 := establish(t, tb, store)
	g1.stop(t)

	opts := tb.options(store)
	opts.TakeoverDeadline = 300 * time.Millisecond
	// The only probe round runs at readiness, while the peer is still out:
	// ProbeOK can then come only from the takeover.
	opts.ProbeInterval = time.Hour
	path := gate(&opts)
	g2 := run(t, opts)
	g2.waitReady(t, time.Second)
	assert.False(t, g2.status().Peers[0].ProbeOK)

	path.pass()
	var st gateway.Status
	require.Eventually(t, func() bool {
		st = g2.status()
		return st.Takeover.Recovered == 1
	}, wgtest.SessionTimeout, 5*time.Millisecond, "the takeover did not recover the peer")
	// C13: a recovery is a handshake and ProbeOK is the prober's state, so
	// ProbeOK follows within a prober tick, not on the same snapshot.
	require.Eventually(t, func() bool {
		st = g2.status()
		return st.Peers[0].ProbeOK
	}, 2*time.Second, 5*time.Millisecond, "ProbeOK did not follow the recovery within 2 s")
	assert.WithinDuration(t, time.Now(), st.Peers[0].ProbeAt, time.Second)
}

func TestRestartWithoutTakeoverStaysDown(t *testing.T) {
	tb := newTestbed(t)
	store := &memStore{}
	g1 := establish(t, tb, store)
	g1.stop(t)

	opts := tb.options(store)
	opts.Takeover = false
	path := gate(&opts)
	path.pass()
	g2 := run(t, opts)

	g2.waitReady(t, 100*time.Millisecond)
	st := g2.status()
	assert.Equal(t, 1, st.Takeover.Listed)
	assert.True(t, st.Takeover.Done)
	assert.Equal(t, 0, st.Takeover.Recovered)
	assert.Never(t, func() bool { return g2.status().Peers[0].ProbeOK }, wgtest.SessionTimeout, 50*time.Millisecond,
		"control case recovered without takeover; the test cannot tell the mechanism apart")
	assert.Positive(t, path.passed.Load(), "the remote's datagrams must reach G2")
}

func TestNoStateWriteBeforeTheTakeoverEnds(t *testing.T) {
	tb := newTestbed(t)
	lastHandshake := time.Now().Add(-10 * time.Second)
	state := tb.pendingState(lastHandshake)
	// An unconfigured peer makes the first Save differ from the loaded state,
	// so a state loop that started early would write at once.
	state.Peers = append(state.Peers, addrstate.PeerState{
		PublicKey: newPublicKey(t).String(), Endpoint: "127.0.0.1:9", LastHandshake: lastHandshake,
	})
	store := &memStore{state: state}
	opts := tb.options(store)
	opts.TakeoverDeadline = 2 * time.Second
	started := time.Now()
	g := run(t, opts)

	assert.Never(t, func() bool { return len(store.savedStates()) > 0 }, 1500*time.Millisecond, poll,
		"Save before the takeover ended")
	assert.False(t, g.status().Takeover.Done)
	assert.Equal(t, 1, g.status().Takeover.Listed)

	// The listed peer's remote never sends: readiness comes at the deadline.
	g.waitReady(t, 1500*time.Millisecond)
	readyAfter := time.Since(started)
	assert.GreaterOrEqual(t, readyAfter, opts.TakeoverDeadline)
	assert.Equal(t, 0, g.status().Takeover.Recovered)

	require.Eventually(t, func() bool { return len(store.savedStates()) > 0 }, 3*loopInterval, poll,
		"no Save after the takeover ended")
	first := store.savedStates()[0]
	assert.GreaterOrEqual(t, first.at.Sub(started), opts.TakeoverDeadline)
	assert.Equal(t, nodeName, first.state.Node)
	require.Len(t, first.state.Peers, 1, "the pending peer stays, the unconfigured one goes")
	assert.True(t, samePeerState(state.Peers[0], first.state.Peers[0]), "the pending peer keeps its old state")
}

func TestStateKeepsPendingPeer(t *testing.T) {
	// The recovery changes only the peer's handshake time; it is saved at
	// the next round instead of 30 s after the last save.
	gateway.SetHandshakeSaveInterval(t, loopInterval)
	tb := newTestbed(t)
	store := &memStore{}
	g1 := establish(t, tb, store)
	g1.stop(t)

	old := store.current()
	require.Len(t, old.Peers, 1)
	// The peer's Until, its last handshake plus 180 s, is 10 s ahead.
	old.Peers[0].LastHandshake = time.Now().Add(-170 * time.Second)
	pending := old.Peers[0]
	store2 := &memStore{state: old}
	opts := tb.options(store2)
	opts.TakeoverDeadline = 500 * time.Millisecond
	// The remote keeps sending on its old session; nothing reaches G2 yet.
	path := gate(&opts)
	started := time.Now()
	g2 := run(t, opts)

	g2.waitReady(t, 700*time.Millisecond)
	assert.Equal(t, 0, g2.status().Takeover.Recovered)
	time.Sleep(time.Until(started.Add(1500 * time.Millisecond)))
	before := store2.savedStates()
	require.NotEmpty(t, before, "the first Save after Ready must list the pending peer")
	for _, s := range before {
		require.Len(t, s.state.Peers, 1)
		assert.True(t, samePeerState(pending, s.state.Peers[0]), "a pending peer keeps its old state: %+v", s.state.Peers[0])
	}

	path.pass()
	// The probe loop and the takeover each see the recovery on their own
	// schedule, so wait for both on one snapshot.
	require.Eventually(t, func() bool {
		st := g2.status()
		return st.Takeover.Recovered == 1 && st.Peers[0].ProbeOK
	}, wgtest.SessionTimeout, poll, "the peer did not recover")
	require.Eventually(t, func() bool {
		saves := store2.savedStates()
		p := saves[len(saves)-1].state.Peers
		return len(p) == 1 && p[0].LastHandshake.After(pending.LastHandshake)
	}, 3*loopInterval, poll, "no Save with the newer handshake")
	for _, s := range store2.savedStates() {
		require.Len(t, s.state.Peers, 1, "every Save lists the peer")
		assert.Equal(t, pending.PublicKey, s.state.Peers[0].PublicKey)
		assert.Equal(t, remoteSource, s.state.Peers[0].Endpoint)
	}
}

func TestSecondRestartTakesOverPendingPeer(t *testing.T) {
	tb := newTestbed(t)
	store := &memStore{}
	g1 := establish(t, tb, store)
	g1.stop(t)
	pending := store.current().Peers[0]

	// The first restart never receives the remote's datagrams: it becomes
	// ready at the deadline and saves the peer as pending.
	opts := tb.options(store)
	first := opts
	first.TakeoverDeadline = 300 * time.Millisecond
	gate(&first)
	saves := len(store.savedStates())
	g2 := run(t, first)
	g2.waitReady(t, time.Second)
	require.Eventually(t, func() bool { return len(store.savedStates()) > saves }, 3*loopInterval, poll)
	g2.stop(t)
	st := store.current()
	require.Len(t, st.Peers, 1)
	assert.True(t, samePeerState(pending, st.Peers[0]), "the pending peer keeps its old state")

	g3 := run(t, opts)
	require.Eventually(t, func() bool { return g3.status().Takeover.Recovered == 1 }, wgtest.SessionTimeout, poll,
		"the second restart did not take over the peer")
	assert.Equal(t, 1, g3.status().Takeover.Listed)
	// The pod waits for the peer's first probe result, 3 s at most.
	g3.waitReady(t, 4*time.Second)
}

func TestExpiredOrUnconfiguredPeerNotListed(t *testing.T) {
	tb := newTestbed(t)
	unconfigured, third := newPublicKey(t), newPublicKey(t)
	now := time.Now()
	store := &memStore{state: addrstate.State{Node: nodeName, Peers: []addrstate.PeerState{
		{PublicKey: unconfigured.String(), Endpoint: "127.0.0.1:9", LastHandshake: now.Add(-10 * time.Second)},
		{PublicKey: tb.remotePub().String(), Endpoint: remoteSource, LastHandshake: now.Add(-200 * time.Second)},
		{PublicKey: third.String(), Endpoint: "not an endpoint", LastHandshake: now.Add(-10 * time.Second)},
	}}}
	logs := &logBuffer{}
	opts := tb.options(store)
	opts.Logger = logs.jsonLogger()
	opts.Sites.Sites[0].Peers = append(opts.Sites.Sites[0].Peers, sites.Peer{
		PublicKey: third, Address: netip.MustParseAddr("10.33.0.6"),
	})
	g := run(t, opts)

	g.waitReady(t, 100*time.Millisecond)
	st := g.status()
	assert.Equal(t, 0, st.Takeover.Listed)
	assert.True(t, st.Takeover.Done)
	require.Eventually(t, func() bool { return len(store.savedStates()) > 0 }, 3*loopInterval, poll)
	assert.Empty(t, store.savedStates()[0].state.Peers)
	ignored := logs.records(t, "ignoring a peer of the address state")
	require.Len(t, ignored, 1, "only the unconfigured peer is ignored as such")
	assert.Equal(t, unconfigured.String(), ignored[0]["peer"])
	assert.Equal(t, "not configured", ignored[0]["reason"])
}

func TestZonedEndpointNotListed(t *testing.T) {
	tb := newTestbed(t)
	// A zone may hold any byte, a newline too, and the endpoint is written
	// into the device's line-based configuration text.
	endpoint := "[fe80::1%eth0\nendpoint=127.0.0.1:9]:51820"
	_, err := netip.ParseAddrPort(endpoint)
	require.NoError(t, err, "the endpoint must parse, or the test does not reach the zone")
	store := &memStore{state: addrstate.State{Node: nodeName, Peers: []addrstate.PeerState{
		{PublicKey: tb.remotePub().String(), Endpoint: endpoint, LastHandshake: time.Now().Add(-10 * time.Second)},
	}}}
	logs := &logBuffer{}
	opts := tb.options(store)
	opts.Logger = logs.logger()
	g := run(t, opts)

	g.waitReady(t, 100*time.Millisecond)
	assert.Equal(t, 0, g.status().Takeover.Listed)
	assert.Contains(t, logs.String(), "ignoring peer with an unparseable endpoint in the address state")
}

// failedLoadLog is the start of the error a gateway logs when it could not
// load the address state.
const failedLoadLog = "load address state failed: the takeover is off for this start"

func TestLoadRetriedUntilItSucceeds(t *testing.T) {
	tb := newTestbed(t)
	store := &memStore{}
	g1 := establish(t, tb, store)
	g1.stop(t)
	store.failNextLoads(2)
	loadsBefore := store.loadCount()

	logs := &logBuffer{}
	opts := tb.options(store)
	opts.Logger = logs.logger()
	g2 := run(t, opts)

	require.Eventually(t, func() bool { return g2.status().Takeover.Recovered == 1 }, wgtest.SessionTimeout, poll,
		"the takeover did not recover the peer from the state of the third Load")
	assert.Equal(t, 1, g2.status().Takeover.Listed)
	assert.Equal(t, 3, store.loadCount()-loadsBefore, "two failed attempts, then the one that loaded")
	assert.Equal(t, 2, strings.Count(logs.String(), "injected load failure"), "each failed attempt is logged")
	assert.NotContains(t, logs.String(), failedLoadLog)
}

func TestLoadAttemptTimesOut(t *testing.T) {
	tb := newTestbed(t)
	store := &memStore{state: tb.pendingState(time.Now())}
	store.blockNextLoads(1)
	opts := tb.options(store)
	opts.LoadAttemptTimeout = 300 * time.Millisecond
	started := time.Now()
	g := run(t, opts)

	require.Eventually(t, func() bool { return g.status().Takeover.Listed == 1 }, 3*time.Second, poll,
		"a blocked Load was not cut off and retried")
	assert.GreaterOrEqual(t, time.Since(started), opts.LoadAttemptTimeout)
	assert.Equal(t, 2, store.loadCount())
}

func TestFailedLoadKeepsStoredState(t *testing.T) {
	tb := newTestbed(t)
	pending := tb.pendingState(time.Now().Add(-10 * time.Second))
	store := &memStore{loadErr: errors.New("injected load failure"), state: pending}
	logs := &logBuffer{}
	opts := tb.options(store)
	opts.Logger = logs.logger()
	opts.LoadTimeout = time.Second
	g := run(t, opts)

	g.waitReady(t, opts.LoadTimeout+500*time.Millisecond)
	st := g.status()
	assert.Equal(t, 0, st.Takeover.Listed, "no takeover without a loaded state")
	assert.True(t, st.Takeover.Done)
	assert.Greater(t, store.loadCount(), 1, "the load was retried")
	// Ten state rounds: the stored peer's session can still be live, and a
	// later start could take it over.
	assert.Never(t, func() bool { return len(store.savedStates()) > 0 }, 10*loopInterval, poll,
		"Save within 180 s after a failed load")
	kept := store.current()
	require.Len(t, kept.Peers, 1)
	assert.True(t, samePeerState(pending.Peers[0], kept.Peers[0]), "the stored state is kept")
	assert.Contains(t, logs.String(), failedLoadLog)
	assert.Contains(t, logs.String(), "injected load failure")
}

func TestSavesResumeAfterFailedLoad(t *testing.T) {
	tb := newTestbed(t)
	store := &memStore{loadErr: errors.New("injected load failure"), state: tb.pendingState(time.Now())}
	opts := tb.options(store)
	opts.LoadTimeout = 300 * time.Millisecond
	g := newGateway(t, opts)
	// Stands in for the 180 s a session counts as alive.
	hold := 1500 * time.Millisecond
	g.SetSaveHold(hold)
	started := time.Now()
	runGateway(t, g)

	require.Eventually(t, func() bool { return len(store.savedStates()) > 0 }, hold+time.Second, poll,
		"no Save after the hold")
	first := store.savedStates()[0]
	assert.GreaterOrEqual(t, first.at.Sub(started), hold, "Save before the hold ended")
	assert.Empty(t, first.state.Peers, "after the hold the gateway saves its own state")
}

func TestUnparseableStateIsNotRetried(t *testing.T) {
	tb := newTestbed(t)
	store := &memStore{
		loadErr: fmt.Errorf("parse state.json: %w", addrstate.ErrInvalidState),
		state:   tb.pendingState(time.Now()),
	}
	logs := &logBuffer{}
	opts := tb.options(store)
	opts.Logger = logs.logger()
	g := run(t, opts)

	g.waitReady(t, 100*time.Millisecond)
	assert.Equal(t, 1, store.loadCount())
	assert.Equal(t, 0, g.status().Takeover.Listed)
	assert.Never(t, func() bool { return len(store.savedStates()) > 0 }, 5*loopInterval, poll,
		"Save within 180 s after a failed load")
	assert.Contains(t, logs.String(), failedLoadLog)
}

func TestStopWhileLoadRetries(t *testing.T) {
	tb := newTestbed(t)
	store := &memStore{loadErr: errors.New("injected load failure")}
	logs := &logBuffer{}
	opts := tb.options(store)
	opts.Logger = logs.logger()
	g := run(t, opts)

	require.Eventually(t, func() bool { return store.loadCount() > 0 }, time.Second, poll)
	stopped := time.Now()
	g.stop(t)
	assert.Less(t, time.Since(stopped), time.Second, "Run kept retrying after cancellation")
	assert.False(t, g.status().Ready)
	assert.NotContains(t, logs.String(), failedLoadLog, "a shutdown is no failed load")
}

func TestSaveErrorIsRetried(t *testing.T) {
	tb := newTestbed(t)
	store := &memStore{failNext: 2}
	logs := &logBuffer{}
	opts := tb.options(store)
	opts.Logger = logs.logger()
	g := run(t, opts)

	require.Eventually(t, func() bool { return len(store.savedStates()) == 1 }, 5*loopInterval, poll,
		"no Save after two failures")
	assert.Equal(t, 2, store.failedSaves())
	assert.Equal(t, 2, strings.Count(logs.String(), "injected save failure"))
	g.stop(t)
}

func TestReadyzBeforeAndAfter(t *testing.T) {
	tb := newTestbed(t)
	store := &memStore{}
	g1 := establish(t, tb, store)
	g1.stop(t)
	opts := tb.options(store)
	// The remote keeps sending on its old session; nothing reaches G2 yet.
	path := gate(&opts)
	g := newGateway(t, opts)
	h := g.Handler()
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}

	assert.Equal(t, http.StatusServiceUnavailable, get("/readyz").Code, "before Run")
	assert.Equal(t, http.StatusServiceUnavailable, get("/healthz").Code, "before Run")
	rec := get("/status")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	r := runGateway(t, g)
	require.Eventually(t, func() bool { return g.Status().Takeover.Listed == 1 }, time.Second, poll)
	assert.Equal(t, http.StatusOK, get("/healthz").Code)
	assert.Never(t, func() bool { return get("/readyz").Code != http.StatusServiceUnavailable }, time.Second, poll,
		"ready while the listed peer is still out")

	path.pass()
	require.Eventually(t, func() bool { return get("/readyz").Code == http.StatusOK }, wgtest.SessionTimeout, poll,
		"not ready after recovery")
	assert.Equal(t, 1, g.Status().Takeover.Recovered, "readiness came from recovery, not the 20 s deadline")

	var doc map[string]any
	require.NoError(t, json.Unmarshal(get("/status").Body.Bytes(), &doc))
	assert.Equal(t, true, doc["ready"])
	tk, ok := doc["takeover"].(map[string]any)
	require.True(t, ok)
	for _, k := range []string{"done", "listed", "recovered", "peers"} {
		assert.Contains(t, tk, k)
	}
	tkPeers, ok := tk["peers"].([]any)
	require.True(t, ok)
	require.Len(t, tkPeers, 1)
	for _, k := range []string{"publicKey", "sourceSeen", "sourceAfterSeconds", "recovered", "afterSeconds"} {
		assert.Contains(t, tkPeers[0], k)
	}
	peers, ok := doc["peers"].([]any)
	require.True(t, ok)
	require.Len(t, peers, 1)
	for _, k := range []string{"publicKey", "address", "endpoint", "lastHandshake", "probeOK", "probeAt"} {
		assert.Contains(t, peers[0], k)
	}

	r.stop(t)
	assert.Equal(t, http.StatusServiceUnavailable, get("/healthz").Code, "after Run")
}

func TestRunFailsWhenDeviceCannotStart(t *testing.T) {
	tb := newTestbed(t)
	opts := tb.options(&memStore{})
	opts.Device.Bind = failingBind{Bind: tb.binds[0]}
	g := newGateway(t, opts)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := g.Run(ctx)
	require.ErrorContains(t, err, "injected open failure")
	assert.NotErrorIs(t, err, context.DeadlineExceeded)
	assert.False(t, g.Status().Ready)
}

func TestReadyWhenTakeoverEndsEarly(t *testing.T) {
	tb := newTestbed(t)
	// The remote never sends, so the takeover ends when the window does.
	store := &memStore{state: tb.expiringState()}
	logs := &logBuffer{}
	opts := tb.options(store)
	opts.Logger = logs.jsonLogger()
	opts.TakeoverDeadline = 30 * time.Second
	g := newGateway(t, opts)
	h := g.Handler()
	runGateway(t, g)

	require.Eventually(t, func() bool {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return rec.Code == http.StatusOK
	}, 1500*time.Millisecond, poll, "not ready although the takeover has ended")
	// setReady unlocks before it logs, so /readyz can turn 200 first.
	require.Eventually(t, func() bool { return len(logs.records(t, "gateway ready")) > 0 },
		time.Second, poll, "the gateway did not log that it is ready")
	ready := logs.records(t, "gateway ready")
	require.Len(t, ready, 1)
	assert.Equal(t, "takeover ended", ready[0]["reason"])
	assert.Equal(t, 0, g.Status().Takeover.Recovered)
}

func TestFutureHandshakeIsClamped(t *testing.T) {
	tb := newTestbed(t)
	g := newGateway(t, tb.options(&memStore{}))
	now := time.Now()

	until := g.ListedUntil(tb.pendingState(now.Add(time.Hour)), now)
	require.Len(t, until, 1, "a peer with a future handshake is still listed")
	assert.False(t, until[0].After(now.Add(180*time.Second)),
		"the window ends %v from now", until[0].Sub(now))
}

func TestNewRejectsNilStore(t *testing.T) {
	g, err := gateway.New(gateway.Options{})
	require.ErrorContains(t, err, "Store")
	assert.Nil(t, g)
}

func TestNewRejectsBadOptions(t *testing.T) {
	tb := newTestbed(t)
	for _, c := range []struct {
		name   string
		change func(*gateway.Options)
		want   string
	}{
		{"no client", func(o *gateway.Options) { o.Client = nil }, "Client"},
		{"no pod IP", func(o *gateway.Options) { o.PodIP = netip.Addr{} }, "PodIP"},
		{"a peer outside the tunnel", func(o *gateway.Options) {
			o.Sites.Sites[0].Peers[0].Address = netip.MustParseAddr("10.34.0.5")
		}, `site "acme": peers[0].address`},
		{"an initiation reach of 15 s", func(o *gateway.Options) {
			o.InitiationWindow = 14 * time.Second
			o.HoldPollInterval = 500 * time.Millisecond
		}, "15s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			opts := tb.options(&memStore{})
			c.change(&opts)
			g, err := gateway.New(opts)
			require.ErrorContains(t, err, c.want)
			assert.Nil(t, g)
		})
	}
}

func TestRecoveredMeansHeld(t *testing.T) {
	b, acme := newAcmeBed(t)
	store := &memStore{}
	g1 := run(t, b.options(store))
	b.startRemote(t, acme) // serves no port: every dial to it is refused
	require.Eventually(t, func() bool {
		p := store.current().Peers
		return len(p) == 1 && p[0].Endpoint == acme.source.String()
	}, wgtest.SessionTimeout, poll, "the store never held the peer")
	g1.stop(t)

	// The remote keeps sending on its session with g1; none of it reaches
	// g2 until the test lets it.
	b.net.Drop(acme.source, gwSource, true)
	g2 := run(t, b.options(store))
	require.Eventually(t, func() bool { return g2.status().Takeover.Listed == 1 }, time.Second, poll)
	released := time.Now()
	b.net.Drop(acme.source, gwSource, false)

	// Up to 1 s until the remote's next keepalive starts the recovery, and up
	// to 2.3 s for the first probe's result.
	g2.waitReady(t, 5*time.Second)
	t.Logf("ready %v after the remote's datagrams were let through", time.Since(released))
	st := g2.status()
	assert.Equal(t, 1, st.Takeover.Listed)
	assert.Equal(t, 1, st.Takeover.Recovered, "readiness came from the recovery, not the 20 s deadline")
	assert.True(t, st.Peers[0].Held, "a recovered peer is held")
	assert.False(t, st.Peers[0].ProbeOK, "the remote serves no port")
}

func TestUnrecoveredListedPeerIsReset(t *testing.T) {
	b, acme := newAcmeBed(t)
	started := time.Now()
	store := &memStore{state: addrstate.State{Node: workerNode, Peers: []addrstate.PeerState{{
		PublicKey: acme.pub().String(), Endpoint: acme.source.String(),
		// The window ends 3 s after the start.
		LastHandshake: started.Add(-177 * time.Second),
	}}}}
	g := run(t, b.options(store))
	require.Eventually(t, func() bool { return g.g.ProxyAddr("acme", "http") != nil }, time.Second, poll,
		"the device did not open")
	// A remote with another key at the listed endpoint: its datagrams
	// arrive, but no handshake with the listed peer can complete. It starts
	// after the device, whose bind would lose its first initiation.
	impostorKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	b.startRemote(t, siteRemote{key: impostorKey, addr: acme.addr, source: acme.source})

	require.Eventually(t, func() bool { return g.status().Takeover.Done }, 5*time.Second, poll,
		"the takeover did not end with the window")
	st := g.status()
	require.Equal(t, 1, st.Takeover.Listed)
	require.True(t, st.Takeover.Peers[0].SourceSeen, "no datagram from the listed endpoint, so no endpoint was set")
	assert.Equal(t, 0, st.Takeover.Recovered)
	assert.Empty(t, st.Peers[0].Endpoint, "the endpoint the takeover set outlived it")
	sent := b.net.Sent(gwSource, acme.source)
	require.Positive(t, sent.Initiation, "the takeover sent no initiation, so the test proves nothing")
	require.Never(t, func() bool { return b.net.Sent(gwSource, acme.source).Initiation != sent.Initiation },
		7*time.Second, 100*time.Millisecond, "the device went on initiating to the listed endpoint")
}

func TestTakeoverProbesShareOneDeviceRead(t *testing.T) {
	const probes = 20
	var reads atomic.Int64
	read := func() ([]wgdev.PeerStats, error) {
		reads.Add(1)
		return nil, nil
	}
	// Every dial hangs until its attempt ends, as through a tunnel whose
	// handshake never completes: each probe looks for a handshake all along.
	dial := func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	keys := make(map[netip.Addr]wgdev.Key, probes)
	addrs := make([]netip.AddrPort, 0, probes)
	for i := range probes {
		addr := netip.AddrFrom4([4]byte{10, 33, 0, byte(10 + i)})
		keys[addr] = newPublicKey(t)
		addrs = append(addrs, netip.AddrPortFrom(addr, 8080))
	}
	probe := gateway.RecoveryProbe(dial, read, keys, time.Now())

	const window = time.Second
	ctx, cancel := context.WithTimeout(t.Context(), window)
	defer cancel()
	var wg sync.WaitGroup
	for _, addr := range addrs {
		wg.Go(func() { assert.Error(t, probe(ctx, addr)) })
	}
	wg.Wait()
	// One read per 50 ms serves every probe: about 20 in the second, where
	// one read per probe and check would be about 400.
	got := reads.Load()
	t.Logf("%d device reads by %d probes in %v", got, probes, window)
	assert.Positive(t, got)
	assert.LessOrEqual(t, got, int64(window/(50*time.Millisecond))+5, "the probes do not share the device reads")
}

func TestSaveDue(t *testing.T) {
	now := time.Now()
	handshake := now.Add(-time.Minute)
	pubA, pubB := newPublicKey(t).String(), newPublicKey(t).String()
	state := func(peers ...addrstate.PeerState) addrstate.State {
		return addrstate.State{Node: nodeName, Peers: peers}
	}
	a := addrstate.PeerState{PublicKey: pubA, Endpoint: "192.0.2.10:4000", LastHandshake: handshake}
	saved := state(a)
	movedA := a
	movedA.Endpoint = "192.0.2.10:4001"
	rekeyedA := a
	rekeyedA.LastHandshake = handshake.Add(time.Second)
	b := addrstate.PeerState{PublicKey: pubB, Endpoint: "192.0.2.11:4000", LastHandshake: handshake}

	for _, c := range []struct {
		name      string
		current   addrstate.State
		sinceSave time.Duration
		want      bool
	}{
		{"equal states", state(a), time.Hour, false},
		{"another peer set", state(a, b), 0, true},
		{"no peer left", state(), 0, true},
		{"another endpoint", state(movedA), 0, true},
		{"only handshake times, 29 s after the last save", state(rekeyedA), 29 * time.Second, false},
		{"only handshake times, 30 s after the last save", state(rekeyedA), 30 * time.Second, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, gateway.SaveDue(saved, c.current, now.Add(-c.sinceSave), now))
		})
	}
}

func TestUnrecoveredPeerIsLogged(t *testing.T) {
	tb := newTestbed(t)
	// The remote never sends, so the peer's window passes.
	store := &memStore{state: tb.expiringState()}
	logs := &logBuffer{}
	opts := tb.options(store)
	opts.Logger = logs.jsonLogger()
	run(t, opts)

	require.Eventually(t, func() bool { return strings.Contains(logs.String(), `"msg":"takeover result"`) },
		3*time.Second, poll, "no takeover result logged")
	results := logs.records(t, "takeover result")
	require.Len(t, results, 1)
	assert.Equal(t, tb.remotePub().String(), results[0]["peer"])
	errText, ok := results[0]["error"].(string)
	require.True(t, ok, "the record carries no error: %v", results[0])
	assert.Contains(t, errText, "takeover window passed")
}

func TestHealthzFollowsTheDevice(t *testing.T) {
	tb := newTestbed(t)
	opts := tb.options(&memStore{})
	opts.Device.Bind = deadReceiveBind{Bind: tb.binds[0]}
	g := newGateway(t, opts)
	h := g.Handler()
	healthz := func() int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		return rec.Code
	}

	r := runGateway(t, g)
	require.Eventually(t, func() bool { return healthz() == http.StatusServiceUnavailable }, 2*time.Second, poll,
		"healthz stays up although the device stopped receiving")
	r.stop(t)
}

// /healthz does not wait while a status read holds the device for reading:
// that read can last as long as the device takes to dump every peer.
func TestHealthzDoesNotWaitForADeviceRead(t *testing.T) {
	tb := newTestbed(t)
	g := newGateway(t, tb.options(&memStore{}))
	h := g.Handler()
	healthz := func() int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		return rec.Code
	}
	runGateway(t, g)
	require.Eventually(t, func() bool { return healthz() == http.StatusOK }, time.Second, poll,
		"the device did not open")

	// Released before the runner stops, whose closeDevice takes the write lock.
	unlock := sync.OnceFunc(g.LockDeviceForReading())
	t.Cleanup(unlock)
	code := make(chan int, 1)
	go func() { code <- healthz() }()
	select {
	case c := <-code:
		assert.Equal(t, http.StatusOK, c)
	case <-time.After(time.Second):
		t.Error("/healthz waited for a read of the device")
	}
	unlock()
}
