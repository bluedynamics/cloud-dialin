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
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
)

// maxReceiveErrors is the number of errors in a row that wireguard-go's
// receive routine survives; the next one ends it (device/receive.go).
const maxReceiveErrors = 10

// health tracks whether the device's receive routines still run. wireguard-go
// ends a routine without telling anyone, so the wrapper applies the same rule
// to the errors the receive functions return.
type health struct {
	log      *slog.Logger
	failed   atomic.Bool
	failOnce sync.Once
}

func newHealth(log *slog.Logger) *health {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &health{log: log}
}

func (h *health) healthy() bool { return !h.failed.Load() }

// fail marks the device unhealthy for good and logs the first cause.
func (h *health) fail(err error) {
	h.failed.Store(true)
	h.failOnce.Do(func() {
		h.log.Error("device stopped receiving", "error", err)
	})
}

// watchReceive wraps a receive function. It applies wireguard-go's rule: a
// receive routine ends on net.ErrClosed, on a non-temporary net.Error and on
// the error after maxReceiveErrors in a row; a call without an error starts
// the count again. closed tells that wireguard-go closed the bind on purpose,
// in which case net.ErrClosed is the expected end of the routine.
func (h *health) watchReceive(fn conn.ReceiveFunc, closed *atomic.Bool) conn.ReceiveFunc {
	var inARow int
	return func(packets [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
		n, err := fn(packets, sizes, eps)
		if err == nil {
			inARow = 0
			return n, nil
		}
		switch {
		case errors.Is(err, net.ErrClosed):
			if !closed.Load() {
				h.fail(err)
			}
		default:
			if ne, ok := err.(net.Error); ok && !ne.Temporary() { //nolint:staticcheck // wireguard-go's own test
				h.fail(err)
			} else if inARow >= maxReceiveErrors {
				h.fail(err)
			}
			inARow++
		}
		return n, err
	}
}

// wrappedBind wraps the conn.Bind of every device. It reports datagram
// sources to the device's watcher, whether or not WireGuard can decrypt the
// datagrams, watches the errors of the receive functions, and leaves out the
// handshake initiations that mayInitiate refuses.
type wrappedBind struct {
	conn.Bind
	w *watcher
	h *health

	// mayInitiate decides whether a handshake initiation may go to its
	// destination; nil lets every one pass. blocked counts those it refused.
	mayInitiate func(dst netip.AddrPort) bool
	blocked     atomic.Uint64

	mu     sync.Mutex
	closed *atomic.Bool // set by Close, one per Open
}

// Send sends bufs to ep, without the handshake initiations mayInitiate
// refuses for ep. Every initiation passes here, those wireguard-go starts on
// its own timers and their retries included. When nothing is left to send,
// Send reports success: an error would make wireguard-go log a failed send
// on every retry, and it retries an unanswered initiation after 5 s anyway.
func (b *wrappedBind) Send(bufs [][]byte, ep conn.Endpoint) error {
	kept := b.gate(bufs, ep)
	if len(kept) == 0 && len(bufs) > 0 {
		return nil
	}
	return b.Bind.Send(kept, ep)
}

// gate returns bufs without the initiations mayInitiate refuses for ep, and
// counts those. A destination that does not parse is refused.
func (b *wrappedBind) gate(bufs [][]byte, ep conn.Endpoint) [][]byte {
	if b.mayInitiate == nil || !slices.ContainsFunc(bufs, isInitiation) {
		return bufs
	}
	dst := ep.DstToString()
	if ap, err := normalizeEndpoint(dst); err == nil && b.mayInitiate(ap) {
		return bufs
	}
	kept := make([][]byte, 0, len(bufs)-1)
	for _, buf := range bufs {
		if !isInitiation(buf) {
			kept = append(kept, buf)
		}
	}
	b.blocked.Add(uint64(len(bufs) - len(kept)))
	// Debug only: the device retries a refused initiation every 5 s.
	b.h.log.Debug("handshake initiation blocked", "endpoint", dst)
	return kept
}

// isInitiation reports whether a datagram is a handshake initiation: 148
// bytes that start with the message type 1 as a little-endian uint32.
// wireguard-go sends every initiation as a batch of its own.
func isInitiation(b []byte) bool {
	return len(b) == device.MessageInitiationSize &&
		binary.LittleEndian.Uint32(b[:4]) == device.MessageInitiationType
}

// Open opens the wrapped bind and wraps its receive functions. wireguard-go
// calls Open again whenever the listen port changes.
func (b *wrappedBind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	fns, actual, err := b.Bind.Open(port)
	if err != nil {
		return nil, 0, err
	}
	closed := new(atomic.Bool)
	b.mu.Lock()
	b.closed = closed
	b.mu.Unlock()
	wrapped := make([]conn.ReceiveFunc, len(fns))
	for i, fn := range fns {
		fn = b.h.watchReceive(fn, closed)
		wrapped[i] = func(packets [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
			n, err := fn(packets, sizes, eps)
			b.w.observe(eps, n)
			return n, err
		}
	}
	return wrapped, actual, nil
}

// Close closes the wrapped bind. wireguard-go closes the bind on Close and
// whenever the listen port changes; the receive functions of the closed bind
// then return net.ErrClosed, which is no failure.
func (b *wrappedBind) Close() error {
	b.mu.Lock()
	if b.closed != nil {
		b.closed.Store(true)
	}
	b.mu.Unlock()
	return b.Bind.Close()
}
