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
	"fmt"
	"net/netip"
	"sync"
	"sync/atomic"

	"golang.zx2c4.com/wireguard/conn"
)

// ErrNotWatched is returned by WaitForSource for an endpoint that is not
// watched, and for every endpoint once watching has stopped.
var ErrNotWatched = errors.New("endpoint not watched")

// sighting is the first-sight signal of one watched endpoint.
type sighting struct {
	seen chan struct{}
	once sync.Once
}

// watcher records which of a fixed set of endpoints a datagram has arrived
// from. The set is immutable after creation, so the receive path needs no
// lock, and nothing is allocated for unknown sources: senders on a public UDP
// port can spoof any source address.
type watcher struct {
	sightings map[netip.AddrPort]*sighting
	active    atomic.Bool
	stop      chan struct{}
	stopOnce  sync.Once
}

// normalizeEndpoint parses an endpoint and unmaps IPv4-in-IPv6 addresses, so
// both sides of a comparison use the same form.
func normalizeEndpoint(s string) (netip.AddrPort, error) {
	ap, err := netip.ParseAddrPort(s)
	if err != nil {
		return netip.AddrPort{}, err
	}
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()), nil
}

// endpointSource returns the normalized source of a datagram endpoint. The
// standard bind's endpoint carries its AddrPort, which avoids formatting and
// parsing a string for every datagram.
func endpointSource(ep conn.Endpoint) (netip.AddrPort, bool) {
	if std, ok := ep.(*conn.StdNetEndpoint); ok {
		return netip.AddrPortFrom(std.Addr().Unmap(), std.Port()), true
	}
	ap, err := normalizeEndpoint(ep.DstToString())
	return ap, err == nil
}

func newWatcher(endpoints []string) (*watcher, error) {
	w := &watcher{
		sightings: make(map[netip.AddrPort]*sighting, len(endpoints)),
		stop:      make(chan struct{}),
	}
	for _, e := range endpoints {
		ap, err := normalizeEndpoint(e)
		if err != nil {
			return nil, fmt.Errorf("watch endpoint %q: %w", e, err)
		}
		if _, ok := w.sightings[ap]; !ok {
			w.sightings[ap] = &sighting{seen: make(chan struct{})}
		}
	}
	w.active.Store(true)
	return w, nil
}

// observe records the sources of the first n endpoints of a receive call.
func (w *watcher) observe(eps []conn.Endpoint, n int) {
	if !w.active.Load() {
		return
	}
	for _, ep := range eps[:min(n, len(eps))] {
		if ep == nil {
			continue
		}
		ap, ok := endpointSource(ep)
		if !ok {
			continue
		}
		if s, ok := w.sightings[ap]; ok {
			s.once.Do(func() { close(s.seen) })
		}
	}
}

func (w *watcher) wait(ctx context.Context, endpoint string) error {
	ap, err := normalizeEndpoint(endpoint)
	if err != nil {
		return ErrNotWatched
	}
	s, ok := w.sightings[ap]
	if !ok || !w.active.Load() {
		return ErrNotWatched
	}
	select {
	case <-s.seen:
		return nil
	default:
	}
	select {
	case <-s.seen:
		return nil
	case <-w.stop:
		return ErrNotWatched
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *watcher) stopWatching() {
	w.stopOnce.Do(func() {
		w.active.Store(false)
		close(w.stop)
	})
}

// WaitForSource blocks until a datagram from endpoint has arrived since New,
// whether or not WireGuard can decrypt it. It returns ctx.Err() when ctx ends
// first, and ErrNotWatched when endpoint is not in Config.WatchEndpoints, does
// not parse, or watching has stopped.
func (d *Device) WaitForSource(ctx context.Context, endpoint string) error {
	return d.watch.wait(ctx, endpoint)
}

// StopWatching disarms the watcher. Blocked and later WaitForSource calls
// return ErrNotWatched; receiving costs one atomic load. It is safe to call
// more than once.
func (d *Device) StopWatching() {
	d.watch.stopWatching()
}
