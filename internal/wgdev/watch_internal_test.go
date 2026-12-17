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
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.zx2c4.com/wireguard/conn"
)

// stringEndpoint is a conn.Endpoint that is not a *conn.StdNetEndpoint, so it
// takes the DstToString path.
type stringEndpoint struct {
	conn.Endpoint
	dst string
}

func (e stringEndpoint) DstToString() string { return e.dst }

func TestMappedAndPlainAddressesMatch(t *testing.T) {
	const plain = "203.0.113.7:4000"
	const mapped = "[::ffff:203.0.113.7]:4000"
	a, err := normalizeEndpoint(plain)
	require.NoError(t, err)
	b, err := normalizeEndpoint(mapped)
	require.NoError(t, err)
	assert.Equal(t, a, b)

	for _, tc := range []struct {
		name  string
		watch string
		ep    conn.Endpoint
	}{
		{"watch plain, std endpoint mapped", plain,
			&conn.StdNetEndpoint{AddrPort: netip.MustParseAddrPort(mapped)}},
		{"watch mapped, std endpoint plain", mapped,
			&conn.StdNetEndpoint{AddrPort: netip.MustParseAddrPort(plain)}},
		{"watch plain, string endpoint mapped", plain, stringEndpoint{dst: mapped}},
		{"watch mapped, string endpoint plain", mapped, stringEndpoint{dst: plain}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, err := newWatcher([]string{tc.watch})
			require.NoError(t, err)
			w.observe([]conn.Endpoint{tc.ep}, 1)
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			assert.NoError(t, w.wait(ctx, tc.watch))
		})
	}
}

// The receive path runs observe for every datagram, and a sender on the
// public port chooses the source, so a listed and an unlisted source both
// must cost no allocation.
func TestObserveDoesNotAllocate(t *testing.T) {
	w, err := newWatcher([]string{"203.0.113.7:4000"})
	require.NoError(t, err)
	eps := []conn.Endpoint{
		&conn.StdNetEndpoint{AddrPort: netip.MustParseAddrPort("203.0.113.7:4000")},
		&conn.StdNetEndpoint{AddrPort: netip.MustParseAddrPort("198.51.100.1:4000")},
	}

	allocs := testing.AllocsPerRun(100, func() { w.observe(eps, len(eps)) })

	assert.Zero(t, allocs)
}

// tempError is a net.Error that is or is not temporary.
type tempError struct{ temporary bool }

func (e tempError) Error() string   { return "scripted receive error" }
func (e tempError) Timeout() bool   { return false }
func (e tempError) Temporary() bool { return e.temporary }

// scriptedBind is a conn.Bind whose receive function returns the scripted
// errors in order, then nil.
type scriptedBind struct {
	conn.Bind
	errs []error
}

func (b *scriptedBind) Close() error { return nil }

func (b *scriptedBind) Open(uint16) ([]conn.ReceiveFunc, uint16, error) {
	return []conn.ReceiveFunc{func([][]byte, []int, []conn.Endpoint) (int, error) {
		if len(b.errs) == 0 {
			return 0, nil
		}
		err := b.errs[0]
		b.errs = b.errs[1:]
		return 0, err
	}}, 0, nil
}

func TestReceiveErrorsEndHealth(t *testing.T) {
	temporary := tempError{temporary: true}
	repeat := func(err error, n int) []error {
		out := make([]error, n)
		for i := range out {
			out[i] = err
		}
		return out
	}
	// receive runs the scripted errors through the wrapped receive function
	// and reports whether the device is healthy afterwards.
	receive := func(t *testing.T, closeBefore bool, errs ...error) bool {
		t.Helper()
		h := newHealth(nil)
		b := &wrappedBind{Bind: &scriptedBind{errs: errs}, w: mustWatcher(t), h: h}
		fns, _, err := b.Open(0)
		require.NoError(t, err)
		if closeBefore {
			require.NoError(t, b.Close())
		}
		for range errs {
			_, _ = fns[0](nil, nil, nil)
		}
		return h.healthy()
	}

	t.Run("ten in a row, one success, ten in a row", func(t *testing.T) {
		errs := append(repeat(error(temporary), 10), nil)
		errs = append(errs, repeat(error(temporary), 10)...)
		assert.True(t, receive(t, false, errs...))
	})
	t.Run("the eleventh in a row", func(t *testing.T) {
		assert.True(t, receive(t, false, repeat(error(temporary), 10)...))
		assert.False(t, receive(t, false, repeat(error(temporary), 11)...))
	})
	t.Run("a non-temporary net error", func(t *testing.T) {
		assert.False(t, receive(t, false, tempError{}))
	})
	t.Run("net.ErrClosed before Close", func(t *testing.T) {
		assert.False(t, receive(t, false, net.ErrClosed))
	})
	t.Run("net.ErrClosed after Close", func(t *testing.T) {
		assert.True(t, receive(t, true, net.ErrClosed))
	})
	t.Run("an error that is no net.Error counts as temporary", func(t *testing.T) {
		assert.True(t, receive(t, false, repeat(errors.New("plain"), 10)...))
		assert.False(t, receive(t, false, repeat(errors.New("plain"), 11)...))
	})
	t.Run("unhealthy for good", func(t *testing.T) {
		h := newHealth(nil)
		b := &wrappedBind{Bind: &scriptedBind{errs: []error{tempError{}}}, w: mustWatcher(t), h: h}
		fns, _, err := b.Open(0)
		require.NoError(t, err)
		_, _ = fns[0](nil, nil, nil)
		_, _ = fns[0](nil, nil, nil) // a success
		assert.False(t, h.healthy())
	})
}

func mustWatcher(t *testing.T) *watcher {
	t.Helper()
	w, err := newWatcher(nil)
	require.NoError(t, err)
	return w
}
