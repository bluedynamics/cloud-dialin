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

package wgdev_test

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.zx2c4.com/wireguard/conn/bindtest"

	"github.com/bluedynamics/cloud-dialin/internal/netstack"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
	"github.com/bluedynamics/cloud-dialin/internal/wgtest"
)

var (
	gwAddr     = netip.MustParseAddr("10.33.0.1")
	remoteAddr = netip.MustParseAddr("10.33.0.5")
)

// startTunnel brings up a gateway device and a remote that dials it.
func startTunnel(t *testing.T) (*wgdev.Device, wgdev.Key) {
	t.Helper()
	binds := bindtest.NewChannelBinds()
	gwKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	remoteKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)

	gw, err := wgdev.New(wgdev.Config{
		PrivateKey: gwKey,
		ListenPort: 51820,
		Address:    netip.PrefixFrom(gwAddr, 24),
		Bind:       binds[0],
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = gw.Close() })
	require.NoError(t, gw.AddPeer(remoteKey.PublicKey(), netip.PrefixFrom(remoteAddr, 32)))

	remote := wgtest.NewRemote(t, binds[1], wgtest.RemoteConfig{
		Key:             remoteKey,
		GatewayKey:      gwKey.PublicKey(),
		Address:         remoteAddr,
		GatewayAddress:  gwAddr,
		GatewayEndpoint: "127.0.0.1:2",
		Keepalive:       time.Second,
	})
	remote.Serve(t, 8080)
	return gw, remoteKey.PublicKey()
}

func dial(gw *wgdev.Device, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	c, err := gw.DialContext(ctx, netip.AddrPortFrom(remoteAddr, 8080))
	if err != nil {
		return err
	}
	return c.Close()
}

// requireDial waits for a confirmed session with the remote and then until a
// dial through the tunnel succeeds.
func requireDial(t *testing.T, gw *wgdev.Device, remote wgdev.Key) {
	t.Helper()
	wgtest.WaitForSession(t, gw, remote)
	require.Eventually(t, func() bool { return dial(gw, time.Second) == nil },
		wgtest.SessionTimeout, 100*time.Millisecond)
}

func TestDialThroughTunnel(t *testing.T) {
	gw, pub := startTunnel(t)

	requireDial(t, gw, pub)

	peers, err := gw.Peers()
	require.NoError(t, err)
	require.Len(t, peers, 1)
	assert.Equal(t, pub, peers[0].PublicKey)
	assert.Equal(t, "127.0.0.1:3", peers[0].Endpoint)
	assert.False(t, peers[0].LastHandshake.IsZero())
}

func TestRemovePeerStopsTraffic(t *testing.T) {
	gw, pub := startTunnel(t)
	requireDial(t, gw, pub)

	require.NoError(t, gw.RemovePeer(pub))

	assert.Error(t, dial(gw, 2*time.Second))
	peers, err := gw.Peers()
	require.NoError(t, err)
	assert.Empty(t, peers)
}

func TestDialErrorsAreTyped(t *testing.T) {
	gw, pub := startTunnel(t)
	requireDial(t, gw, pub)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := gw.DialContext(ctx, netip.AddrPortFrom(remoteAddr, 8081))
	require.ErrorIs(t, err, netstack.ErrRefused, "the remote serves 8080 only")

	ctx, cancel = context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_, err = gw.DialContext(ctx, netip.MustParseAddrPort("10.33.0.77:8080"))
	require.ErrorIs(t, err, context.DeadlineExceeded, "no peer has 10.33.0.77")
}

func TestCloseTwice(t *testing.T) {
	gw, _ := startTunnel(t)
	require.NoError(t, gw.Close())
	require.NoError(t, gw.Close())
}

func TestEndpoint(t *testing.T) {
	binds := bindtest.NewChannelBinds()
	gwKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	gw, err := wgdev.New(wgdev.Config{
		PrivateKey: gwKey,
		ListenPort: 51820,
		Address:    netip.PrefixFrom(gwAddr, 24),
		Bind:       binds[0],
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = gw.Close() })
	peerKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	pub := peerKey.PublicKey()
	require.NoError(t, gw.AddPeer(pub, netip.PrefixFrom(remoteAddr, 32)))

	ep, err := gw.Endpoint(pub)
	require.NoError(t, err)
	assert.Empty(t, ep, "a new peer has no endpoint")

	require.NoError(t, gw.SetEndpoint(pub, "127.0.0.1:3"))
	ep, err = gw.Endpoint(pub)
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:3", ep)

	unknown, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	_, err = gw.Endpoint(unknown.PublicKey())
	assert.ErrorContains(t, err, "not configured")
}

func TestCloseKeepsDeviceHealthy(t *testing.T) {
	gw, _ := startTunnel(t)
	require.True(t, gw.Healthy())
	require.NoError(t, gw.Close())
	assert.True(t, gw.Healthy(), "the closed bind's net.ErrClosed is no failure")
}

func TestResetPeerDropsSessionAndEndpoint(t *testing.T) {
	n := wgtest.NewNetwork()
	gwKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	gw, err := wgdev.New(wgdev.Config{
		PrivateKey: gwKey,
		ListenPort: int(gwSource.Port()),
		Address:    netip.PrefixFrom(gwAddr, 24),
		Bind:       n.Bind(gwSource),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = gw.Close() })
	remoteKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	pub := remoteKey.PublicKey()
	allowed := netip.MustParsePrefix("10.33.0.5/32")
	require.NoError(t, gw.AddPeer(pub, allowed))
	cfg := wgtest.RemoteConfig{
		Key:             remoteKey,
		GatewayKey:      gwKey.PublicKey(),
		Address:         remoteAddr,
		GatewayAddress:  gwAddr,
		GatewayEndpoint: gwSource.String(),
		Keepalive:       time.Second,
	}
	remote := wgtest.NewRemote(t, n.Bind(sourceA), cfg)
	remote.Serve(t, 8080)
	requireDial(t, gw, pub)

	require.NoError(t, gw.ResetPeer(pub, allowed))

	peers, err := gw.Peers()
	require.NoError(t, err)
	require.Len(t, peers, 1, "the reset removed the peer")
	assert.Equal(t, pub, peers[0].PublicKey)
	assert.Empty(t, peers[0].Endpoint)
	assert.True(t, peers[0].LastHandshake.IsZero(), "handshake time %v", peers[0].LastHandshake)
	assert.Zero(t, peers[0].RxBytes)

	// Without an endpoint the device has nowhere to send the handshake
	// initiation that a dial without a session starts.
	initiations := n.Sent(gwSource, sourceA).Initiation
	require.Error(t, dial(gw, time.Second), "a dial through the reset peer succeeded")
	stop := wgtest.DialEvery(gw, netip.AddrPortFrom(remoteAddr, 8080), 200*time.Millisecond, nil)
	t.Cleanup(stop)
	require.Never(t, func() bool { return n.Sent(gwSource, sourceA).Initiation > initiations },
		7*time.Second, 100*time.Millisecond, "the device started a handshake with the reset peer")
	stop()

	// The peer keeps its key and its allowed IPs: a restarted remote gets a
	// session and answers a dial to its address.
	remote.Close()
	wgtest.NewRemote(t, n.Bind(sourceA), cfg).Serve(t, 8080)
	requireDial(t, gw, pub)
}
