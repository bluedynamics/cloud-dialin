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

package wgtest

import (
	"context"
	"net/netip"
	"sync"
	"time"

	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// DialEvery dials target through dev every interval, each dial with a
// timeout of 1 s, until the returned stop is called. Stop waits for the dials
// still running. onDial, when not nil, gets the result of every dial that
// stop did not cut short, in the dial's goroutine.
func DialEvery(dev *wgdev.Device, target netip.AddrPort, interval time.Duration, onDial func(error)) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() {
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for {
			wg.Go(func() {
				dctx, dcancel := context.WithTimeout(ctx, time.Second)
				defer dcancel()
				c, err := dev.DialContext(dctx, target)
				if err == nil {
					_ = c.Close()
				}
				if onDial != nil && ctx.Err() == nil {
					onDial(err)
				}
			})
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	})
	return func() {
		cancel()
		wg.Wait()
	}
}
