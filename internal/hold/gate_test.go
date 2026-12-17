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
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// Endpoints of the remotes in the gate tests.
var (
	epE = netip.MustParseAddrPort("198.51.100.5:4000")
	epF = netip.MustParseAddrPort("198.51.100.6:4000")
	epG = netip.MustParseAddrPort("198.51.100.7:4000")
	epH = netip.MustParseAddrPort("198.51.100.8:4000")
)

// mapped returns ap with its IPv4 address mapped into IPv6.
func mapped(ap netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(netip.AddrFrom16(ap.Addr().As16()), ap.Port())
}

// sendFrom makes the device report endpoint ep for peer i and adds rx bytes.
func (f *fixture) sendFrom(i int, ep netip.AddrPort, rx uint64) {
	f.dev.update(f.keys[i], func(p *wgdev.PeerStats) {
		p.Endpoint = ep.String()
		p.RxBytes += rx
	})
}

func TestMayInitiate(t *testing.T) {
	t.Run("transport data within the window", func(t *testing.T) {
		f := newFixture(t, 1)
		assert.False(t, f.tr.MayInitiate(epE), "before the first poll")

		f.sendFrom(0, epE, 180)
		for poll := 1; poll <= 20; poll++ {
			f.poll()
			require.Equal(t, poll <= 13, f.tr.MayInitiate(epE), "poll %d, transport data at poll 1", poll)
			if poll == 1 {
				assert.True(t, f.tr.MayInitiate(mapped(epE)), "the endpoint with its address mapped into IPv6")
				assert.False(t, f.tr.MayInitiate(epF), "an unknown destination")
				assert.False(t, f.tr.MayInitiate(netip.AddrPort{}), "no destination")
			}
		}
	})

	t.Run("the endpoint the device reports last", func(t *testing.T) {
		f := newFixture(t, 1)
		f.sendFrom(0, epE, 180)
		f.poll()
		f.sendFrom(0, epG, 32)
		f.poll()

		assert.False(t, f.tr.MayInitiate(epE), "the endpoint the peer roamed away from")
		assert.True(t, f.tr.MayInitiate(epG))
	})

	t.Run("handshake initiations are no transport data", func(t *testing.T) {
		f := newFixture(t, 1)
		f.sendFrom(0, epE, 148)
		f.poll()

		assert.True(t, f.tr.Held(f.keys[0]))
		assert.False(t, f.tr.MayInitiate(epE))
	})

	t.Run("takeover until transport data", func(t *testing.T) {
		f := newFixture(t, 2)
		q := f.keys[1]
		f.tr.ExpectTakeover(q, epF, f.clock.Now().Add(60*time.Second))
		assert.True(t, f.tr.MayInitiate(epF), "before the first poll")
		assert.True(t, f.tr.MayInitiate(mapped(epF)), "the expected endpoint with its address mapped into IPv6")
		assert.False(t, f.tr.MayInitiate(epG))

		f.sendFrom(1, epF, 148)
		f.sendFrom(0, epE, 180)
		f.poll()
		assert.True(t, f.tr.MayInitiate(epF),
			"a handshake initiation from Q, or transport data from another peer, ended Q's expectation")

		f.sendFrom(1, epG, 180)
		f.poll()
		assert.True(t, f.tr.MayInitiate(epG), "the endpoint Q sent transport data from")
		assert.False(t, f.tr.MayInitiate(epF), "the expectation outlived Q's transport data")
		assert.True(t, f.tr.MayInitiate(epE), "the other peer's endpoint")
	})

	t.Run("a second expectation replaces the first", func(t *testing.T) {
		f := newFixture(t, 1)
		f.tr.ExpectTakeover(f.keys[0], epF, f.clock.Now().Add(60*time.Second))
		f.tr.ExpectTakeover(f.keys[0], epG, f.clock.Now().Add(60*time.Second))

		assert.False(t, f.tr.MayInitiate(epF))
		assert.True(t, f.tr.MayInitiate(epG))
	})

	t.Run("takeover until it expires", func(t *testing.T) {
		f := newFixture(t, 3)
		f.tr.ExpectTakeover(f.keys[1], epF, f.clock.Now().Add(60*time.Second))
		f.tr.ExpectTakeover(f.keys[2], epH, f.clock.Now().Add(2*time.Second))

		for at := range 5 {
			require.Equal(t, at < 2, f.tr.MayInitiate(epH), "%d s after ExpectTakeover with 2 s", at)
			require.True(t, f.tr.MayInitiate(epF), "%d s after ExpectTakeover with 60 s", at)
			f.clock.Advance(time.Second)
		}
	})

	t.Run("unknown peer", func(t *testing.T) {
		f := newFixture(t, 1)
		f.tr.ExpectTakeover(newKey(t), epF, f.clock.Now().Add(60*time.Second))

		assert.False(t, f.tr.MayInitiate(epF))
	})
}
