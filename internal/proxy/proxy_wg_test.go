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

package proxy_test

import (
	"fmt"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluedynamics/cloud-dialin/internal/proxy"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
	"github.com/bluedynamics/cloud-dialin/internal/wgtest"
)

// always makes every peer usable.
type always struct{}

func (always) Usable(wgdev.Key, string) bool { return true }

// tunnelBed is a gateway device with one session to a remote at addrA, whose
// netstack serves targetPort through serve. It returns the gateway device and
// the remote's public key, once the session stands.
func tunnelBed(t *testing.T, serve func(*wgtest.Remote)) (*wgdev.Device, wgdev.Key) {
	t.Helper()
	var (
		gwSource     = netip.MustParseAddrPort("192.0.2.1:51820")
		remoteSource = netip.MustParseAddrPort("198.51.100.5:4000")
		gwAddr       = netip.MustParseAddr("10.33.0.1")
	)
	gwKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	remoteKey, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	pub := remoteKey.PublicKey()

	network := wgtest.NewNetwork()
	gw, err := wgdev.New(wgdev.Config{
		PrivateKey: gwKey,
		ListenPort: int(gwSource.Port()),
		Address:    netip.PrefixFrom(gwAddr, 24),
		Bind:       network.Bind(gwSource),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = gw.Close() })
	require.NoError(t, gw.AddPeer(pub, netip.PrefixFrom(addrA, 32)))
	remote := wgtest.NewRemote(t, network.Bind(remoteSource), wgtest.RemoteConfig{
		Key:             remoteKey,
		GatewayKey:      gwKey.PublicKey(),
		Address:         addrA,
		GatewayAddress:  gwAddr,
		GatewayEndpoint: gwSource.String(),
		Keepalive:       time.Second,
	})
	serve(remote)
	wgtest.WaitForSession(t, gw, pub)
	return gw, pub
}

func TestProxyThroughTheTunnel(t *testing.T) {
	gw, pub := tunnelBed(t, func(r *wgtest.Remote) { r.ServeEcho(t, targetPort) })

	p := startProxy(t, config(sites.Peer{PublicKey: pub, Address: addrA}), gw, always{}, proxy.Options{})
	c := dialProxy(t, p)
	echoThrough(t, c, pattern(1<<20))

	require.NoError(t, c.Close())
	require.Eventually(t, func() bool {
		s := stats(p)
		return s.Active == 0 && s.Connections[proxy.ResultOK] == 1
	}, 5*time.Second, 10*time.Millisecond, "the connection did not end as ok")
	s := stats(p)
	require.Equal(t, uint64(1<<20), s.BytesToSite)
	require.Equal(t, uint64(1<<20), s.BytesFromSite)
}

// The caller closes its write side while the site's end is a gonet
// connection: the remote reads to EOF and then answers, and the caller still
// receives the answer.
func TestHalfCloseIsForwarded(t *testing.T) {
	gw, pub := tunnelBed(t, func(r *wgtest.Remote) {
		r.ServeFunc(t, targetPort, func(c net.Conn) {
			got, _ := io.ReadAll(c) // returns only at the caller's EOF
			_, _ = fmt.Fprintf(c, "answer after %d bytes", len(got))
		})
	})
	p := startProxy(t, config(sites.Peer{PublicKey: pub, Address: addrA}), gw, always{}, proxy.Options{})

	c := dialProxy(t, p)
	require.NoError(t, c.SetDeadline(time.Now().Add(30*time.Second)))
	data := pattern(256 << 10)
	written := make(chan error, 1)
	go func() {
		_, err := c.Write(data)
		if err == nil {
			err = c.CloseWrite()
		}
		written <- err
	}()
	got, err := io.ReadAll(c)
	require.NoError(t, err)
	require.NoError(t, <-written)
	assert.Equal(t, fmt.Sprintf("answer after %d bytes", len(data)), string(got))
	require.Eventually(t, func() bool {
		s := stats(p)
		return s.Active == 0 && s.Connections[proxy.ResultOK] == 1
	}, 5*time.Second, 10*time.Millisecond, "the connection did not end as ok")
}
