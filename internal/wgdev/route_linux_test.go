//go:build linux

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
	"net"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

func TestRouteMTUOfLoopbackIsTheLoopbackMTU(t *testing.T) {
	ifaces, err := net.Interfaces()
	require.NoError(t, err)
	loopback := 0
	for _, i := range ifaces {
		if i.Flags&net.FlagLoopback != 0 {
			loopback = i.MTU
		}
	}
	require.NotZero(t, loopback, "no loopback interface")

	got, err := wgdev.RouteMTU(netip.MustParseAddr("127.0.0.1"))
	require.NoError(t, err)
	// No IPv4 datagram is longer than 65535 bytes, whatever the interface's MTU.
	assert.Equal(t, min(loopback, 65535), got)
}
