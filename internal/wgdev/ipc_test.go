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
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPeerConfig(t *testing.T) {
	priv, err := GeneratePrivateKey()
	require.NoError(t, err)
	k := priv.PublicKey()
	got := peerConfig(k, netip.MustParsePrefix("10.33.0.5/32"))
	require.Equal(t, "public_key="+k.Hex()+"\nreplace_allowed_ips=true\nallowed_ip=10.33.0.5/32\n", got)
	require.Equal(t, "public_key="+k.Hex()+"\nremove=true\n", removePeerConfig(k))
	ep := endpointConfig(k, "172.18.0.9:41234")
	assert.Contains(t, ep, "endpoint=172.18.0.9:41234\n")
	assert.Contains(t, ep, "update_only=true\n")
}

func TestParsePeers(t *testing.T) {
	k1, err := GeneratePrivateKey()
	require.NoError(t, err)
	k2, err := GeneratePrivateKey()
	require.NoError(t, err)
	dump := "private_key=" + k1.Hex() + "\nlisten_port=51820\n" +
		"public_key=" + k1.PublicKey().Hex() + "\nprotocol_version=1\nendpoint=172.18.0.9:41234\n" +
		"last_handshake_time_sec=1765370000\nlast_handshake_time_nsec=5\ntx_bytes=200\nrx_bytes=100\n" +
		"persistent_keepalive_interval=0\nallowed_ip=10.33.0.5/32\nsomething_new=1\n" +
		"public_key=" + k2.PublicKey().Hex() + "\nprotocol_version=1\n" +
		"last_handshake_time_sec=0\nlast_handshake_time_nsec=0\ntx_bytes=0\nrx_bytes=0\nallowed_ip=10.33.0.6/32\n"
	peers, err := parsePeers(dump)
	require.NoError(t, err)
	require.Len(t, peers, 2)
	assert.Equal(t, k1.PublicKey(), peers[0].PublicKey)
	assert.Equal(t, "172.18.0.9:41234", peers[0].Endpoint)
	assert.True(t, time.Unix(1765370000, 5).Equal(peers[0].LastHandshake))
	assert.Equal(t, uint64(100), peers[0].RxBytes)
	assert.Equal(t, uint64(200), peers[0].TxBytes)
	assert.Equal(t, k2.PublicKey(), peers[1].PublicKey)
	assert.Equal(t, "", peers[1].Endpoint)
	assert.True(t, peers[1].LastHandshake.IsZero())
}

func TestParsePeersErrors(t *testing.T) {
	for _, in := range []string{
		"public_key=zz\n",
		"public_key=00\n",
		"public_key=" + Key{}.Hex() + "\nrx_bytes=abc\n",
		"public_key=" + Key{}.Hex() + "\ntx_bytes=-1\n",
		"public_key=" + Key{}.Hex() + "\nlast_handshake_time_sec=x\n",
		"public_key=" + Key{}.Hex() + "\nnoequals\n",
	} {
		_, err := parsePeers(in)
		require.Error(t, err, "input %q", in)
	}
	peers, err := parsePeers("private_key=00\nlisten_port=1\n")
	require.NoError(t, err)
	require.Empty(t, peers)
}
