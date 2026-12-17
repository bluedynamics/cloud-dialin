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

package wgdev

import (
	"bytes"
	"net"
	"net/netip"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.zx2c4.com/wireguard/conn"
)

// recordingBind is a conn.Bind that records the datagrams sent through it
// and receives nothing.
type recordingBind struct {
	mu     sync.Mutex
	sent   [][]byte
	closed chan struct{} // of the current Open
}

func (b *recordingBind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	closed := make(chan struct{})
	b.mu.Lock()
	b.closed = closed
	b.mu.Unlock()
	return []conn.ReceiveFunc{func([][]byte, []int, []conn.Endpoint) (int, error) {
		<-closed
		return 0, net.ErrClosed
	}}, port, nil
}

func (b *recordingBind) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed != nil {
		close(b.closed)
		b.closed = nil
	}
	return nil
}

func (b *recordingBind) Send(bufs [][]byte, _ conn.Endpoint) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, buf := range bufs {
		b.sent = append(b.sent, bytes.Clone(buf))
	}
	return nil
}

// datagrams returns what was sent so far and forgets it.
func (b *recordingBind) datagrams() [][]byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.sent
	b.sent = nil
	return out
}

func (b *recordingBind) ParseEndpoint(s string) (conn.Endpoint, error) {
	ap, err := netip.ParseAddrPort(s)
	if err != nil {
		return nil, err
	}
	return &conn.StdNetEndpoint{AddrPort: ap}, nil
}

func (b *recordingBind) SetMark(uint32) error { return nil }

func (b *recordingBind) BatchSize() int { return 1 }

// gatedDevice returns a device on a recording bind whose gate asks
// mayInitiate.
func gatedDevice(t *testing.T, mayInitiate func(netip.AddrPort) bool) (*Device, *recordingBind) {
	t.Helper()
	key, err := GeneratePrivateKey()
	require.NoError(t, err)
	rec := &recordingBind{}
	d, err := New(Config{
		PrivateKey:  key,
		ListenPort:  51820,
		Address:     netip.MustParsePrefix("10.33.0.1/24"),
		Bind:        rec,
		MayInitiate: mayInitiate,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	return d, rec
}

// datagram returns a datagram of size bytes that starts with head and
// carries a pattern after it, so that a changed byte shows.
func datagram(size int, head ...byte) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(i * 7)
	}
	copy(b, head)
	return b
}

var remoteEndpoint = &conn.StdNetEndpoint{AddrPort: netip.MustParseAddrPort("198.51.100.5:4000")}

func TestGateDropsOnlyInitiations(t *testing.T) {
	initiation := datagram(148, 1, 0, 0, 0)
	d, rec := gatedDevice(t, func(netip.AddrPort) bool { return false })

	require.NoError(t, d.bind.Send([][]byte{initiation}, remoteEndpoint), "a blocked initiation counts as sent")
	assert.Empty(t, rec.datagrams(), "the initiation was forwarded")
	assert.Equal(t, uint64(1), d.BlockedInitiations())

	others := [][]byte{
		datagram(92, 2, 0, 0, 0),  // handshake response
		datagram(148, 4, 0, 0, 0), // transport data of an initiation's size
		datagram(32, 4, 0, 0, 0),  // keepalive
		datagram(64, 3, 0, 0, 0),  // cookie reply
		datagram(148, 1, 0, 0, 1), // type 1 in the first byte only
		datagram(92, 1, 0, 0, 0),  // type 1, not an initiation's size
	}
	for _, b := range others {
		require.NoError(t, d.bind.Send([][]byte{b}, remoteEndpoint))
	}
	assert.Equal(t, others, rec.datagrams(), "a datagram that is no initiation was dropped or changed")
	assert.Equal(t, uint64(1), d.BlockedInitiations())

	keepalive := datagram(32, 4, 0, 0, 0)
	require.NoError(t, d.bind.Send([][]byte{keepalive, initiation}, remoteEndpoint))
	assert.Equal(t, [][]byte{keepalive}, rec.datagrams(), "a batch keeps what is no initiation")
	assert.Equal(t, uint64(2), d.BlockedInitiations())

	t.Run("MayInitiate nil", func(t *testing.T) {
		d, rec := gatedDevice(t, nil)

		require.NoError(t, d.bind.Send([][]byte{initiation}, remoteEndpoint))
		assert.Equal(t, [][]byte{initiation}, rec.datagrams())
		assert.Zero(t, d.BlockedInitiations())
	})
}

func TestGateAsksForTheDestination(t *testing.T) {
	initiation := datagram(148, 1, 0, 0, 0)
	var asked []netip.AddrPort
	d, rec := gatedDevice(t, func(dst netip.AddrPort) bool {
		asked = append(asked, dst)
		return true
	})

	mapped := &conn.StdNetEndpoint{AddrPort: netip.MustParseAddrPort("[::ffff:198.51.100.5]:4000")}
	require.NoError(t, d.bind.Send([][]byte{initiation}, mapped))
	assert.Equal(t, [][]byte{initiation}, rec.datagrams(), "an allowed initiation was not forwarded")
	assert.Equal(t, []netip.AddrPort{netip.MustParseAddrPort("198.51.100.5:4000")}, asked,
		"the gate asks for the destination with the IPv4 address unmapped")

	keepalive := datagram(32, 4, 0, 0, 0)
	require.NoError(t, d.bind.Send([][]byte{keepalive}, remoteEndpoint))
	assert.Equal(t, [][]byte{keepalive}, rec.datagrams())
	assert.Len(t, asked, 1, "the gate asked for a datagram that is no initiation")

	require.NoError(t, d.bind.Send([][]byte{initiation}, stringEndpoint{dst: "not an endpoint"}))
	assert.Empty(t, rec.datagrams(), "an initiation to a destination that does not parse was forwarded")
	assert.Equal(t, uint64(1), d.BlockedInitiations())
	assert.Len(t, asked, 1, "the gate asked for a destination that does not parse")
}
