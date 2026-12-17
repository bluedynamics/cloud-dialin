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

package takeover_test

import (
	"context"
	"fmt"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/conn/bindtest"
	"golang.zx2c4.com/wireguard/device"

	"github.com/bluedynamics/cloud-dialin/internal/takeover"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
	"github.com/bluedynamics/cloud-dialin/internal/wgtest"
)

var (
	gwAddr     = netip.MustParseAddr("10.33.0.1")
	remoteAddr = netip.MustParseAddr("10.33.0.5")
)

// remoteSource is how a gateway on binds[0] sees the remote on binds[1].
const remoteSource = "127.0.0.1:3"

// countingBind counts Send calls on the wrapped bind.
type countingBind struct {
	conn.Bind
	sends atomic.Int64
}

func (b *countingBind) Send(bufs [][]byte, ep conn.Endpoint) error {
	b.sends.Add(1)
	return b.Bind.Send(bufs, ep)
}

func newGateway(t *testing.T, key wgdev.PrivateKey, bind conn.Bind, watch ...string) *wgdev.Device {
	t.Helper()
	gw, err := wgdev.New(wgdev.Config{
		PrivateKey:     key,
		ListenPort:     51820,
		Address:        netip.PrefixFrom(gwAddr, 24),
		Bind:           bind,
		WatchEndpoints: watch,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = gw.Close() })
	return gw
}

// dialProbe probes through gw as the gateway does.
func dialProbe(gw *wgdev.Device) takeover.ProbeFunc {
	return func(ctx context.Context, a netip.AddrPort) error {
		c, err := gw.DialContext(ctx, a)
		if err == nil {
			_ = c.Close()
		}
		return err
	}
}

// newRemote starts a remote on bind that dials the gateway with public key
// gwPub and serves TCP on port 8080.
func newRemote(t *testing.T, bind conn.Bind, key wgdev.PrivateKey, gwPub wgdev.Key) *wgtest.Remote {
	t.Helper()
	remote := wgtest.NewRemote(t, bind, wgtest.RemoteConfig{
		Key:             key,
		GatewayKey:      gwPub,
		Address:         remoteAddr,
		GatewayAddress:  gwAddr,
		GatewayEndpoint: "127.0.0.1:2",
		Keepalive:       time.Second,
	})
	remote.Serve(t, 8080)
	return remote
}

// restartedGateway establishes a session between gateway G1 and a remote,
// closes G1 and returns G2 with the same key on the same bind, with the
// remote added as a peer without endpoint. The remote keeps sending
// keepalives on its old session.
func restartedGateway(t *testing.T) (*wgdev.Device, wgdev.Key) {
	t.Helper()
	binds := bindtest.NewChannelBinds()
	gwKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	remoteKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	remotePub := remoteKey.PublicKey()

	g1 := newGateway(t, gwKey, binds[0])
	require.NoError(t, g1.AddPeer(remotePub, netip.PrefixFrom(remoteAddr, 32)))
	newRemote(t, binds[1], remoteKey, gwKey.PublicKey())
	wgtest.WaitForSession(t, g1, remotePub)
	require.NoError(t, g1.Close())

	g2 := newGateway(t, gwKey, binds[0], remoteSource)
	require.NoError(t, g2.AddPeer(remotePub, netip.PrefixFrom(remoteAddr, 32)))
	return g2, remotePub
}

func TestTakeoverRecoversStaleSession(t *testing.T) {
	g2, remotePub := restartedGateway(t)

	tk := takeover.Start(context.Background(), g2, []takeover.Peer{{
		PublicKey: remotePub,
		Endpoint:  remoteSource,
		ProbeAddr: netip.AddrPortFrom(remoteAddr, 8080),
		Until:     time.Now().Add(10 * time.Second),
	}}, dialProbe(g2))

	require.Eventually(t, func() bool {
		r := tk.Results()[0]
		return r.Recovered && r.SourceSeen
	}, wgtest.SessionTimeout, 50*time.Millisecond, "takeover did not recover the session")
	requireDone(t, tk, time.Second)
	r := tk.Results()[0]
	t.Logf("SourceAfter=%v After=%v", r.SourceAfter, r.After)
	assert.LessOrEqual(t, r.SourceAfter, r.After)
	assert.NoError(t, r.Err)
}

// TestTakeoverWithRestartedRemote restarts the remote together with the
// gateway, so the remote's first datagram is a handshake initiation. An
// initiation from the takeover would cross it and cost a retry after
// RekeyTimeout (5 s); the 3 s bound asserts that none crossed.
func TestTakeoverWithRestartedRemote(t *testing.T) {
	for run := range 5 {
		t.Run(fmt.Sprintf("run%d", run), func(t *testing.T) {
			binds := bindtest.NewChannelBinds()
			gwKey, err := wgdev.GeneratePrivateKey()
			require.NoError(t, err)
			remoteKey, err := wgdev.GeneratePrivateKey()
			require.NoError(t, err)
			remotePub := remoteKey.PublicKey()

			g1 := newGateway(t, gwKey, binds[0])
			require.NoError(t, g1.AddPeer(remotePub, netip.PrefixFrom(remoteAddr, 32)))
			r1 := newRemote(t, binds[1], remoteKey, gwKey.PublicKey())
			wgtest.WaitForSession(t, g1, remotePub)
			r1.Close()
			require.NoError(t, g1.Close())

			g2 := newGateway(t, gwKey, binds[0], remoteSource)
			require.NoError(t, g2.AddPeer(remotePub, netip.PrefixFrom(remoteAddr, 32)))
			tk := takeover.Start(context.Background(), g2, []takeover.Peer{{
				PublicKey: remotePub,
				Endpoint:  remoteSource,
				ProbeAddr: netip.AddrPortFrom(remoteAddr, 8080),
				Until:     time.Now().Add(30 * time.Second),
			}}, dialProbe(g2))
			newRemote(t, binds[1], remoteKey, gwKey.PublicKey())

			require.Eventually(t, func() bool { return tk.Results()[0].Recovered }, 3*time.Second, 10*time.Millisecond,
				"no recovery within 3 s: the takeover's handshake initiation crossed the remote's")
			r := tk.Results()[0]
			t.Logf("SourceAfter=%v After=%v", r.SourceAfter, r.After)
			assert.True(t, r.SourceSeen)
			assert.NoError(t, r.Err)
		})
	}
}

// TestRestartWithReinitiatingRemote restarts the gateway and the remote, so
// the remote returns with a handshake initiation of its own. The device
// answers it and takes the remote's endpoint from it; the session must then
// carry traffic from the gateway side.
func TestRestartWithReinitiatingRemote(t *testing.T) {
	binds := bindtest.NewChannelBinds()
	gwKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	remoteKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	remotePub := remoteKey.PublicKey()

	g1 := newGateway(t, gwKey, binds[0])
	require.NoError(t, g1.AddPeer(remotePub, netip.PrefixFrom(remoteAddr, 32)))
	r := newRemote(t, binds[1], remoteKey, gwKey.PublicKey())
	wgtest.WaitForSession(t, g1, remotePub)
	r.Close()
	require.NoError(t, g1.Close())

	g2 := newGateway(t, gwKey, binds[0], remoteSource)
	require.NoError(t, g2.AddPeer(remotePub, netip.PrefixFrom(remoteAddr, 32)))
	addr := netip.AddrPortFrom(remoteAddr, 8080)
	tk := takeover.Start(context.Background(), g2, []takeover.Peer{{
		PublicKey: remotePub,
		Endpoint:  remoteSource,
		ProbeAddr: addr,
		Until:     time.Now().Add(30 * time.Second),
	}}, dialProbe(g2))
	newRemote(t, binds[1], remoteKey, gwKey.PublicKey())

	require.Eventually(t, func() bool { return tk.Results()[0].Recovered }, 3*time.Second, 10*time.Millisecond,
		"no recovery within 3 s from a remote that re-initiates")
	r2 := tk.Results()[0]
	t.Logf("SourceAfter=%v After=%v", r2.SourceAfter, r2.After)
	assert.NoError(t, r2.Err)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, dialProbe(g2)(ctx, addr), "a dial through G2 must reach the remote")
}

func TestNoTakeoverNoRecovery(t *testing.T) {
	g2, _ := restartedGateway(t)
	ctx, cancel := context.WithTimeout(context.Background(), wgtest.SessionTimeout)
	defer cancel()
	require.NoError(t, g2.WaitForSource(ctx, remoteSource), "the remote's datagrams must reach G2")

	probe := dialProbe(g2)
	addr := netip.AddrPortFrom(remoteAddr, 8080)
	attempts := 0
	for deadline := time.Now().Add(wgtest.SessionTimeout); time.Now().Before(deadline); attempts++ {
		dialCtx, dialCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		err := probe(dialCtx, addr)
		dialCancel()
		require.Error(t, err, "control case recovered without takeover; the test cannot tell the mechanism apart")
	}
	assert.GreaterOrEqual(t, attempts, 10)
}

func TestTakeoverSendsNothingBeforeFirstDatagram(t *testing.T) {
	binds := bindtest.NewChannelBinds()
	gwKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	remoteKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	remotePub := remoteKey.PublicKey()
	counter := &countingBind{Bind: binds[0]}
	g2 := newGateway(t, gwKey, counter, remoteSource)
	require.NoError(t, g2.AddPeer(remotePub, netip.PrefixFrom(remoteAddr, 32)))
	addr := netip.AddrPortFrom(remoteAddr, 8080)

	tk := takeover.Start(context.Background(), g2, []takeover.Peer{{
		PublicKey: remotePub,
		Endpoint:  remoteSource,
		ProbeAddr: addr,
		Until:     time.Now().Add(time.Second),
	}}, dialProbe(g2))
	requireDone(t, tk, 2*time.Second)

	assert.Zero(t, counter.sends.Load())
	assert.False(t, tk.Results()[0].SourceSeen)
	assert.ErrorIs(t, tk.Results()[0].Err, takeover.ErrUntilPassed)

	// Control: the counter does see this device's sends once it has an endpoint.
	require.NoError(t, g2.SetEndpoint(remotePub, remoteSource))
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_ = dialProbe(g2)(ctx, addr)
	assert.Eventually(t, func() bool { return counter.sends.Load() > 0 }, time.Second, 10*time.Millisecond,
		"the counter must see sends once an endpoint is set")
}

// firstByteBind records the first byte of the first datagram it receives.
type firstByteBind struct {
	conn.Bind
	first atomic.Int32
}

func newFirstByteBind(b conn.Bind) *firstByteBind {
	r := &firstByteBind{Bind: b}
	r.first.Store(-1)
	return r
}

func (b *firstByteBind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	fns, actual, err := b.Bind.Open(port)
	if err != nil {
		return nil, 0, err
	}
	wrapped := make([]conn.ReceiveFunc, len(fns))
	for i, fn := range fns {
		wrapped[i] = func(packets [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
			n, err := fn(packets, sizes, eps)
			if n > 0 && sizes[0] > 0 {
				b.first.CompareAndSwap(-1, int32(packets[0][0]))
			}
			return n, err
		}
	}
	return wrapped, actual, nil
}

// TestTakeoverAfterSpoofedInitiation lets a spoofed handshake initiation from
// the remote's address reach the restarted gateway first. The device cannot
// answer it, so nothing keeps the device from initiating itself once the
// takeover has set the endpoint; the remote, which keeps its old session,
// answers that initiation.
func TestTakeoverAfterSpoofedInitiation(t *testing.T) {
	binds := bindtest.NewChannelBinds()
	gwKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	remoteKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	remotePub := remoteKey.PublicKey()

	g1 := newGateway(t, gwKey, binds[0])
	require.NoError(t, g1.AddPeer(remotePub, netip.PrefixFrom(remoteAddr, 32)))
	newRemote(t, binds[1], remoteKey, gwKey.PublicKey())
	wgtest.WaitForSession(t, g1, remotePub)
	require.NoError(t, g1.Close())

	// A raw datagram on the remote's bind arrives from the remote's address.
	// It waits in the channel until G2 opens binds[0].
	spoofed := make([]byte, device.MessageInitiationSize)
	spoofed[0] = device.MessageInitiationType
	gwEndpoint, err := binds[1].ParseEndpoint("127.0.0.1:2")
	require.NoError(t, err)
	require.NoError(t, binds[1].Send([][]byte{spoofed}, gwEndpoint))

	recorder := newFirstByteBind(binds[0])
	g2 := newGateway(t, gwKey, recorder, remoteSource)
	require.NoError(t, g2.AddPeer(remotePub, netip.PrefixFrom(remoteAddr, 32)))
	tk := takeover.Start(context.Background(), g2, []takeover.Peer{{
		PublicKey: remotePub,
		Endpoint:  remoteSource,
		ProbeAddr: netip.AddrPortFrom(remoteAddr, 8080),
		Until:     time.Now().Add(30 * time.Second),
	}}, dialProbe(g2))

	require.Eventually(t, func() bool { return tk.Results()[0].Recovered }, 3*time.Second, 10*time.Millisecond,
		"no recovery within 3 s after a spoofed initiation")
	r := tk.Results()[0]
	t.Logf("SourceAfter=%v After=%v", r.SourceAfter, r.After)
	assert.EqualValues(t, device.MessageInitiationType, recorder.first.Load(),
		"the spoofed initiation must be G2's first datagram")
	peers, err := g2.Peers()
	require.NoError(t, err)
	require.Len(t, peers, 1)
	assert.Equal(t, remoteSource, peers[0].Endpoint)
	assert.NoError(t, r.Err)
}
