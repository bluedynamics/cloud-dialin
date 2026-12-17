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

	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
	"github.com/bluedynamics/cloud-dialin/internal/wgtest"
)

// watchSetup starts a gateway watching the given endpoints, without a peer,
// and returns a function that starts a remote dialling it.
func watchSetup(t *testing.T, watch ...string) (gw *wgdev.Device, remoteKey wgdev.PrivateKey, startRemote func()) {
	t.Helper()
	binds := bindtest.NewChannelBinds()
	gwKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	remoteKey, err = wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	gw, err = wgdev.New(wgdev.Config{
		PrivateKey:     gwKey,
		ListenPort:     51820,
		Address:        netip.PrefixFrom(gwAddr, 24),
		Bind:           binds[0],
		WatchEndpoints: watch,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = gw.Close() })
	startRemote = func() {
		remote := wgtest.NewRemote(t, binds[1], wgtest.RemoteConfig{
			Key:             remoteKey,
			GatewayKey:      gwKey.PublicKey(),
			Address:         remoteAddr,
			GatewayAddress:  gwAddr,
			GatewayEndpoint: "127.0.0.1:2",
			Keepalive:       time.Second,
		})
		remote.Serve(t, 8080)
	}
	return gw, remoteKey, startRemote
}

func TestWaitForSourceSeesUndecryptable(t *testing.T) {
	gw, _, startRemote := watchSetup(t, "127.0.0.1:3")
	startRemote()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, gw.WaitForSource(ctx, "127.0.0.1:3"))
}

func TestWaitForSourceRemembersEarlierDatagrams(t *testing.T) {
	gw, _, startRemote := watchSetup(t, "127.0.0.1:3")
	startRemote()
	time.Sleep(1500 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	require.NoError(t, gw.WaitForSource(ctx, "127.0.0.1:3"))
}

func TestWaitForSourceTimesOut(t *testing.T) {
	gw, _, _ := watchSetup(t, "127.0.0.1:3")

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	assert.ErrorIs(t, gw.WaitForSource(ctx, "127.0.0.1:3"), context.DeadlineExceeded)
}

func TestWaitForSourceUnwatched(t *testing.T) {
	gw, _, _ := watchSetup(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	assert.ErrorIs(t, gw.WaitForSource(ctx, "127.0.0.1:3"), wgdev.ErrNotWatched)
	assert.Less(t, time.Since(start), time.Second)
}

func TestWaitForSourceUnparsableArgument(t *testing.T) {
	gw, _, _ := watchSetup(t, "127.0.0.1:3")
	assert.ErrorIs(t, gw.WaitForSource(context.Background(), "not-an-endpoint"), wgdev.ErrNotWatched)
}

func TestNewRejectsUnparsableWatchEndpoint(t *testing.T) {
	key, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	_, err = wgdev.New(wgdev.Config{
		PrivateKey:     key,
		ListenPort:     51820,
		Address:        netip.PrefixFrom(gwAddr, 24),
		Bind:           bindtest.NewChannelBinds()[0],
		WatchEndpoints: []string{"bogus"},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bogus")
}

func TestStopWatchingReleasesWaiters(t *testing.T) {
	gw, _, _ := watchSetup(t, "127.0.0.1:3")
	errc := make(chan error, 1)
	go func() { errc <- gw.WaitForSource(context.Background(), "127.0.0.1:3") }()
	time.Sleep(100 * time.Millisecond)

	gw.StopWatching()
	gw.StopWatching()

	select {
	case err := <-errc:
		assert.ErrorIs(t, err, wgdev.ErrNotWatched)
	case <-time.After(2 * time.Second):
		t.Fatal("waiter not released")
	}
}

func TestStopWatching(t *testing.T) {
	gw, remoteKey, startRemote := watchSetup(t, "127.0.0.1:3")
	require.NoError(t, gw.AddPeer(remoteKey.PublicKey(), netip.PrefixFrom(remoteAddr, 32)))
	startRemote()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, gw.WaitForSource(ctx, "127.0.0.1:3"))

	gw.StopWatching()

	assert.ErrorIs(t, gw.WaitForSource(context.Background(), "127.0.0.1:3"), wgdev.ErrNotWatched)
	requireDial(t, gw, remoteKey.PublicKey())
}

func TestWaitForSourceIgnoresUnlistedSource(t *testing.T) {
	gw, _, startRemote := watchSetup(t, "127.0.0.1:9")
	startRemote()

	// A cancelled context makes WaitForSource report a sighting without waiting.
	seen := func() bool {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return gw.WaitForSource(ctx, "127.0.0.1:9") == nil
	}
	require.Never(t, seen, 2*time.Second, 50*time.Millisecond, "a datagram from 127.0.0.1:3 counted for 127.0.0.1:9")
	assert.ErrorIs(t, gw.WaitForSource(context.Background(), "127.0.0.1:3"), wgdev.ErrNotWatched)
}
