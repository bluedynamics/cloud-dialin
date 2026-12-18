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
	"errors"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

func TestTunnelMTUFitsTheInternetAndThePodRoute(t *testing.T) {
	for _, c := range []struct{ route, want int }{
		{1500, 1280},
		{1360, 1280},
		{1305, 1225},
		{1255, 1175},
		{656, 576},
	} {
		got, err := wgdev.TunnelMTU(c.route)
		require.NoError(t, err, "route MTU %d", c.route)
		assert.Equal(t, c.want, got, "route MTU %d", c.route)
	}
}

func TestTunnelMTURefusesARouteTooSmallForIPv4(t *testing.T) {
	for _, route := range []int{655, 0} {
		_, err := wgdev.TunnelMTU(route)
		assert.Error(t, err, "route MTU %d", route)
	}
}

func TestInternetRouteMTUIsTheSmallerFamily(t *testing.T) {
	got, err := wgdev.InternetRouteMTU(func(a netip.Addr) (int, error) {
		if a.Is4() {
			return 1500, nil
		}
		return 1400, nil
	})
	require.NoError(t, err)
	assert.Equal(t, 1400, got)
}

func TestInternetRouteMTULeavesOutAFamilyWithoutARoute(t *testing.T) {
	got, err := wgdev.InternetRouteMTU(func(a netip.Addr) (int, error) {
		if a.Is4() {
			return 1305, nil
		}
		return 0, errors.New("network is unreachable")
	})
	require.NoError(t, err)
	assert.Equal(t, 1305, got)
}

func TestInternetRouteMTUNeedsARoute(t *testing.T) {
	_, err := wgdev.InternetRouteMTU(func(netip.Addr) (int, error) {
		return 0, errors.New("network is unreachable")
	})
	assert.ErrorContains(t, err, "network is unreachable")
}
