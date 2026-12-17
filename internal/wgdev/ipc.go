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
	"encoding/hex"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// PeerStats is the observable state of one WireGuard peer.
type PeerStats struct {
	PublicKey     Key
	Endpoint      string
	LastHandshake time.Time
	RxBytes       uint64
	TxBytes       uint64
}

// peerConfig adds a peer, or replaces the allowed IPs of an existing one.
func peerConfig(pub Key, allowed netip.Prefix) string {
	return "public_key=" + pub.Hex() + "\nreplace_allowed_ips=true\nallowed_ip=" + allowed.String() + "\n"
}

// removePeerConfig removes a peer.
func removePeerConfig(pub Key) string {
	return "public_key=" + pub.Hex() + "\nremove=true\n"
}

// resetPeerConfig removes a peer and creates it afresh with allowed. In one
// IpcSet the removal stops the peer's timers and zeroes its keys, and the new
// peer has no endpoint, no handshake time and zero counters.
func resetPeerConfig(pub Key, allowed netip.Prefix) string {
	return removePeerConfig(pub) + peerConfig(pub, allowed)
}

// endpointConfig sets the endpoint of an existing peer. update_only stops
// IpcSet from creating a peer that does not exist.
func endpointConfig(pub Key, endpoint string) string {
	return "public_key=" + pub.Hex() + "\nupdate_only=true\nendpoint=" + endpoint + "\n"
}

// parsePeers extracts the per-peer statistics from an IpcGet dump.
func parsePeers(ipc string) ([]PeerStats, error) {
	var peers []PeerStats
	var sec, nsec int64
	finish := func() {
		if n := len(peers); n > 0 && sec != 0 {
			peers[n-1].LastHandshake = time.Unix(sec, nsec)
		}
		sec, nsec = 0, 0
	}
	for line := range strings.SplitSeq(ipc, "\n") {
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("malformed line %q", line)
		}
		if key == "public_key" {
			finish()
			raw, err := hex.DecodeString(value)
			if err != nil || len(raw) != len(Key{}) {
				return nil, fmt.Errorf("malformed public_key %q", value)
			}
			peers = append(peers, PeerStats{})
			copy(peers[len(peers)-1].PublicKey[:], raw)
			continue
		}
		if len(peers) == 0 {
			continue // interface line
		}
		p := &peers[len(peers)-1]
		var err error
		switch key {
		case "endpoint":
			p.Endpoint = value
		case "last_handshake_time_sec":
			sec, err = strconv.ParseInt(value, 10, 64)
		case "last_handshake_time_nsec":
			nsec, err = strconv.ParseInt(value, 10, 64)
		case "rx_bytes":
			p.RxBytes, err = strconv.ParseUint(value, 10, 64)
		case "tx_bytes":
			p.TxBytes, err = strconv.ParseUint(value, 10, 64)
		}
		if err != nil {
			return nil, fmt.Errorf("parse %s=%q: %w", key, value, err)
		}
	}
	finish()
	return peers, nil
}
