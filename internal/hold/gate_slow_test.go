//go:build slow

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

package hold_test

import (
	"context"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluedynamics/cloud-dialin/internal/hold"
	"github.com/bluedynamics/cloud-dialin/internal/takeover"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
	"github.com/bluedynamics/cloud-dialin/internal/wgtest"
)

// The tests in this file wait for wireguard-go's own timers, with the
// tracker's default timings: idle timeout 45 s, a poll every second and an
// initiation window of 12 s. They run for minutes, in make test-slow.

// silentRemote returns a tunnel whose remote went silent after a session:
// the network drops both directions, and one dial from the gateway went
// unanswered, so the device starts a handshake 15 s later (W5). The gateway
// runs a tracker with the default timings. gated gives the device the
// tracker's MayInitiate; otherwise the device has none.
func silentRemote(t *testing.T, gated bool) *tunnel {
	t.Helper()
	tn := newTunnelKeys(t)
	tr := hold.New(tn.peers(), hold.Options{})
	var cfg wgdev.Config
	if gated {
		cfg.MayInitiate = tr.MayInitiate
	}
	tn.startGateway(t, cfg)
	run(t, tr, tn.gw)
	wgtest.NewRemote(t, tn.net.Bind(remoteSource), tn.remote).Serve(t, 8080)
	wgtest.WaitForSession(t, tn.gw, tn.pub)
	require.Eventually(t, func() bool { return tr.MayInitiate(remoteSource) },
		wgtest.SessionTimeout, 50*time.Millisecond,
		"the tracker saw no transport data from the remote, so the gate would refuse anyway")
	require.Zero(t, tn.net.Sent(gwSource, remoteSource).Initiation, "the gateway initiated during the session")

	tn.net.Drop(gwSource, remoteSource, true)
	tn.net.Drop(remoteSource, gwSource, true)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := tn.gw.DialContext(ctx, netip.AddrPortFrom(remoteAddr, 8080))
	require.Error(t, err, "the dial to the silent remote was answered")
	return tn
}

// TestSilentRemoteGetsNoInitiation lets the device start its own handshake
// with a remote that went silent, while the tracker still holds the remote.
// The tracker saw the remote's last transport data before the drop, so the
// gate refuses from 14 s on (window plus two polls), before the device's
// first initiation at 15 s and its retries every 5 s.
func TestSilentRemoteGetsNoInitiation(t *testing.T) {
	t.Parallel()
	tn := silentRemote(t, true)
	initiated := func() bool {
		if n := tn.net.Sent(gwSource, remoteSource).Initiation; n > 0 {
			t.Logf("%d initiations left, %d were blocked", n, tn.gw.BlockedInitiations())
			return true
		}
		return false
	}

	require.Never(t, initiated, 20*time.Second, 100*time.Millisecond,
		"a handshake initiation left for the silent remote")
	require.GreaterOrEqual(t, tn.gw.BlockedInitiations(), uint64(1),
		"the device started no handshake, so the gate decided nothing")
	require.Never(t, initiated, 20*time.Second, 100*time.Millisecond,
		"a handshake initiation left for the silent remote")
	t.Logf("%d initiations blocked in 40 s", tn.gw.BlockedInitiations())
}

// TestSilentRemoteGetsInitiationsWithoutGate is TestSilentRemoteGetsNoInitiation
// with MayInitiate nil: the device's own handshake then leaves, which shows
// that the test with the gate can fail.
func TestSilentRemoteGetsInitiationsWithoutGate(t *testing.T) {
	t.Parallel()
	tn := silentRemote(t, false)

	require.Eventually(t, func() bool { return tn.net.Sent(gwSource, remoteSource).Initiation >= 1 },
		20*time.Second, 100*time.Millisecond, "the device sent no initiation to the silent remote")
	assert.Zero(t, tn.gw.BlockedInitiations())
}

// TestRekeyAfterTakeoverPassesTheGate checks that the gate lets the pod's own
// handshakes pass. A restarted gateway takes the session over with a
// handshake to the endpoint the takeover expects. It is then the session's
// initiator and rekeys when it sends 120 s later (W6), which passes on the
// transport data the dials bring. The remote, the responder, never rekeys,
// so a handshake under 60 s old at the end comes from the gateway's rekey.
func TestRekeyAfterTakeoverPassesTheGate(t *testing.T) {
	t.Parallel()
	tn := newTunnelKeys(t)
	tn.remote.Keepalive = 15 * time.Second
	tn.startGateway(t, wgdev.Config{})
	wgtest.NewRemote(t, tn.net.Bind(remoteSource), tn.remote).Serve(t, 8080)
	wgtest.WaitForSession(t, tn.gw, tn.pub)
	require.NoError(t, tn.gw.Close())

	tr := hold.New(tn.peers(), hold.Options{})
	tn.startGateway(t, wgdev.Config{MayInitiate: tr.MayInitiate, WatchEndpoints: []string{remoteSource.String()}})
	g2 := tn.gw
	run(t, tr, g2)
	probeAddr := netip.AddrPortFrom(remoteAddr, 8080)
	until := time.Now().Add(30 * time.Second)
	tr.ExpectTakeover(tn.pub, remoteSource, until)
	tk := takeover.Start(t.Context(), g2, []takeover.Peer{{
		PublicKey: tn.pub,
		Endpoint:  remoteSource.String(),
		ProbeAddr: probeAddr,
		Until:     until,
	}}, func(ctx context.Context, addr netip.AddrPort) error {
		c, err := g2.DialContext(ctx, addr)
		if err == nil {
			_ = c.Close()
		}
		return err
	})
	require.Eventually(t, func() bool { return tk.Results()[0].Recovered },
		30*time.Second, 50*time.Millisecond, "the takeover did not recover the session")
	recovered := time.Now()
	r := tk.Results()[0]
	t.Logf("recovered %v after the start, first datagram after %v", r.After, r.SourceAfter)

	var succeeded, failed atomic.Int64
	stop := wgtest.DialEvery(g2, probeAddr, 5*time.Second, func(err error) {
		if err != nil {
			failed.Add(1)
			t.Logf("dial %v after the recovery failed: %v", time.Since(recovered), err)
			return
		}
		succeeded.Add(1)
	})
	t.Cleanup(stop)
	require.Never(t, func() bool { return failed.Load() > 0 }, 135*time.Second, 100*time.Millisecond,
		"a dial through the recovered session failed")
	stop()
	require.GreaterOrEqual(t, succeeded.Load(), int64(27), "the dials did not run every 5 s")

	peers, err := g2.Peers()
	require.NoError(t, err)
	require.Len(t, peers, 1)
	age := time.Since(peers[0].LastHandshake)
	t.Logf("handshake %v old, %d initiations blocked", age, g2.BlockedInitiations())
	assert.Less(t, age, 60*time.Second, "the gateway's rekey at 120 s did not complete")
}
