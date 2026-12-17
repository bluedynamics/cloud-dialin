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

package probe_test

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluedynamics/cloud-dialin/internal/hold"
	"github.com/bluedynamics/cloud-dialin/internal/probe"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
	"github.com/bluedynamics/cloud-dialin/internal/wgtest"
)

// TestNoSessionSendsNothing sets up one-way loss: the remote's handshake
// initiations reach the gateway, nothing the gateway sends reaches the remote.
// The tracker holds the peer but never lets the pod send, so the prober must
// count no-session failures and the device must send no datagram at all. A
// prober that dialed while CanSend is false would make the device send an
// initiation, and the Never below would fail.
func TestNoSessionSendsNothing(t *testing.T) {
	var (
		gwSource     = netip.MustParseAddrPort("192.0.2.1:51820")
		remoteSource = netip.MustParseAddrPort("198.51.100.5:4000")
		gwAddr       = netip.MustParseAddr("10.33.0.1")
		remoteAddr   = netip.MustParseAddr("10.33.0.5")
	)
	gwKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	remoteKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	pub := remoteKey.PublicKey()

	network := wgtest.NewNetwork()
	network.Drop(gwSource, remoteSource, true)
	gw, err := wgdev.New(wgdev.Config{
		PrivateKey: gwKey,
		ListenPort: int(gwSource.Port()),
		Address:    netip.PrefixFrom(gwAddr, 24),
		Bind:       network.Bind(gwSource),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = gw.Close() })
	require.NoError(t, gw.AddPeer(pub, netip.PrefixFrom(remoteAddr, 32)))

	tracker := hold.New([]hold.Peer{{PublicKey: pub, Allowed: netip.PrefixFrom(remoteAddr, 32)}},
		hold.Options{IdleTimeout: 8 * time.Second, PollInterval: 100 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tracker.Run(ctx, gw)
	}()

	cfg := sites.Config{Sites: []sites.Site{{
		Name: "acme", ServiceName: "acme",
		Ports: []sites.Port{{Name: "http", GatewayPort: 20001, TargetPort: 8080}},
		Peers: []sites.Peer{{PublicKey: pub, Address: remoteAddr}},
	}}}
	prober := probe.New(cfg, gw, tracker, probe.Options{Interval: time.Second})
	probeDone := make(chan struct{})
	go func() {
		defer close(probeDone)
		prober.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		<-probeDone
	})

	wgtest.NewRemote(t, network.Bind(remoteSource), wgtest.RemoteConfig{
		Key:             remoteKey,
		GatewayKey:      gwKey.PublicKey(),
		Address:         remoteAddr,
		GatewayAddress:  gwAddr,
		GatewayEndpoint: gwSource.String(),
		Keepalive:       time.Second,
	})

	require.Eventually(t, func() bool { return tracker.Held(pub) },
		wgtest.SessionTimeout, 50*time.Millisecond, "the remote's first handshake initiation did not hold the peer")
	require.Never(t, func() bool {
		sent := network.Sent(gwSource, remoteSource)
		if sent.Initiation != 0 || sent.Transport != 0 {
			t.Logf("the gateway sent %+v", sent)
			return true
		}
		return false
	}, 12*time.Second, 100*time.Millisecond, "the prober made the device send")

	snap := prober.Snapshot()
	require.Len(t, snap, 1)
	require.GreaterOrEqual(t, snap[0].Failures[probe.ReasonNoSession], uint64(5))
	require.False(t, snap[0].Passing)
}
