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
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluedynamics/cloud-dialin/internal/hold"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
	"github.com/bluedynamics/cloud-dialin/internal/wgtest"
)

var (
	gwSource     = netip.MustParseAddrPort("192.0.2.1:51820")
	remoteSource = netip.MustParseAddrPort("198.51.100.5:4000")
	gwAddr       = netip.MustParseAddr("10.33.0.1")
	remoteAddr   = netip.MustParseAddr("10.33.0.5")
)

// tunnel is a gateway on a wgtest.Network with one peer at 10.33.0.5/32,
// and the configuration of that peer's remote, which the test starts itself.
// The remote sends a keepalive every second. gw is the gateway device
// startGateway started last.
type tunnel struct {
	net    *wgtest.Network
	key    wgdev.PrivateKey // the gateway's
	gw     *wgdev.Device
	pub    wgdev.Key
	remote wgtest.RemoteConfig
}

// newTunnel returns a tunnel with its gateway device started, without gate.
func newTunnel(t *testing.T) *tunnel {
	t.Helper()
	tn := newTunnelKeys(t)
	tn.startGateway(t, wgdev.Config{})
	return tn
}

// newTunnelKeys returns a tunnel whose gateway device is not started yet.
func newTunnelKeys(t *testing.T) *tunnel {
	t.Helper()
	gwKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	remoteKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	return &tunnel{net: wgtest.NewNetwork(), key: gwKey, pub: remoteKey.PublicKey(), remote: wgtest.RemoteConfig{
		Key:             remoteKey,
		GatewayKey:      gwKey.PublicKey(),
		Address:         remoteAddr,
		GatewayAddress:  gwAddr,
		GatewayEndpoint: gwSource.String(),
		Keepalive:       time.Second,
	}}
}

// startGateway starts a gateway device with the tunnel's key at gwSource,
// configured beyond that by cfg, with the remote as its peer, and makes it
// tn.gw. The device closes when the test ends.
func (tn *tunnel) startGateway(t *testing.T, cfg wgdev.Config) {
	t.Helper()
	cfg.PrivateKey = tn.key
	cfg.ListenPort = int(gwSource.Port())
	cfg.Address = netip.PrefixFrom(gwAddr, 24)
	cfg.Bind = tn.net.Bind(gwSource)
	gw, err := wgdev.New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = gw.Close() })
	require.NoError(t, gw.AddPeer(tn.pub, netip.PrefixFrom(remoteAddr, 32)))
	tn.gw = gw
}

// peers returns the tunnel's remote as the tracker's peer list.
func (tn *tunnel) peers() []hold.Peer {
	return []hold.Peer{{PublicKey: tn.pub, Allowed: netip.PrefixFrom(remoteAddr, 32)}}
}

// track starts a tracker for the tunnel's peer that polls tn.gw every
// 100 ms.
func (tn *tunnel) track(t *testing.T, opts hold.Options) *hold.Tracker {
	t.Helper()
	opts.PollInterval = 100 * time.Millisecond
	tr := hold.New(tn.peers(), opts)
	run(t, tr, tn.gw)
	return tr
}

// run runs tr on dev until the test ends. It stops tr before a device
// started earlier in the test closes.
func run(t *testing.T, tr *hold.Tracker, dev *wgdev.Device) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tr.Run(ctx, dev)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func TestLetGoStopsEverySend(t *testing.T) {
	tn := newTunnel(t)
	type release struct {
		pub    wgdev.Key
		reason string
		sent   wgtest.Counts // the gateway's datagrams to the remote when OnRelease ran
	}
	var (
		mu       sync.Mutex
		releases []release
	)
	tr := tn.track(t, hold.Options{
		IdleTimeout: 3 * time.Second,
		OnRelease: func(pub wgdev.Key, reason string) {
			sent := tn.net.Sent(gwSource, remoteSource)
			mu.Lock()
			defer mu.Unlock()
			releases = append(releases, release{pub, reason, sent})
		},
	})
	wgtest.NewRemote(t, tn.net.Bind(remoteSource), tn.remote).Serve(t, 8080)
	wgtest.WaitForSession(t, tn.gw, tn.pub)
	require.Eventually(t, func() bool { return tr.CanSend(tn.pub) },
		wgtest.SessionTimeout, 50*time.Millisecond, "the tracker saw no transport data from the remote")

	sentAtDrop := tn.net.Sent(gwSource, remoteSource)
	tn.net.Drop(gwSource, remoteSource, true)
	tn.net.Drop(remoteSource, gwSource, true)
	stop := wgtest.DialEvery(tn.gw, netip.AddrPortFrom(remoteAddr, 8080), 200*time.Millisecond, nil)
	t.Cleanup(stop)

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(releases) > 0
	}, 5*time.Second, 50*time.Millisecond, "the tracker did not let go of the silent peer")
	mu.Lock()
	first := releases[0]
	mu.Unlock()
	assert.Equal(t, tn.pub, first.pub)
	assert.Equal(t, "idle", first.reason)
	require.Greater(t, first.sent.Transport, sentAtDrop.Transport,
		"the dials before the let-go sent nothing, so the test proves nothing")

	require.Never(t, func() bool {
		now := tn.net.Sent(gwSource, remoteSource)
		if now != first.sent {
			t.Logf("sent at the release %+v, now %+v", first.sent, now)
			return true
		}
		return false
	}, 7*time.Second, 100*time.Millisecond, "the device sent to the peer after the tracker let go of it")
}

func TestOneWayLossHoldsWithoutSending(t *testing.T) {
	tn := newTunnel(t)
	tn.net.Drop(gwSource, remoteSource, true)
	tr := tn.track(t, hold.Options{IdleTimeout: 8 * time.Second})

	wgtest.NewRemote(t, tn.net.Bind(remoteSource), tn.remote)

	require.Eventually(t, func() bool { return tr.Held(tn.pub) },
		wgtest.SessionTimeout, 50*time.Millisecond, "the remote's first handshake initiation did not hold the peer")
	require.Never(t, func() bool {
		if !tr.Held(tn.pub) {
			t.Log("the peer is not held")
			return true
		}
		if tr.CanSend(tn.pub) {
			t.Log("CanSend is true")
			return true
		}
		peers, err := tn.gw.Peers()
		if err != nil || len(peers) != 1 || !peers[0].LastHandshake.IsZero() {
			t.Logf("device peers %+v, error %v", peers, err)
			return true
		}
		return false
	}, 12*time.Second, 100*time.Millisecond, "the hold of a peer that only sends initiations broke")
}
