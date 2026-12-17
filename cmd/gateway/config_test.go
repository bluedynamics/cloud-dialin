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

package main

import (
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseLogLevel(t *testing.T) {
	for in, want := range map[string]slog.Level{
		"debug": slog.LevelDebug,
		"info":  slog.LevelInfo,
		"warn":  slog.LevelWarn,
		"error": slog.LevelError,
	} {
		got, err := parseLogLevel(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, in := range []string{"trace", "", "INFO", "warning"} {
		_, err := parseLogLevel(in)
		assert.Error(t, err, "input %q", in)
	}
}

// requiredArgs are the required flags with valid values.
var requiredArgs = []string{
	"--gateway-name=gw", "--namespace=ns", "--node-name=n", "--pod-name=gw-0", "--pod-ip=10.42.0.7",
	"--private-key-secret=gw-key",
}

func TestParseConfigLogLevel(t *testing.T) {
	required := slices.Clone(requiredArgs)
	c, err := parseConfig(required)
	require.NoError(t, err)
	assert.Equal(t, slog.LevelInfo, c.logLevel)

	c, err = parseConfig(append(required, "--log-level=debug"))
	require.NoError(t, err)
	assert.Equal(t, slog.LevelDebug, c.logLevel)

	_, err = parseConfig(append(required, "--log-level=trace"))
	assert.ErrorContains(t, err, "--log-level")
}

func TestParseConfigPodFlags(t *testing.T) {
	c, err := parseConfig(requiredArgs)
	require.NoError(t, err)
	assert.Equal(t, "gw-0", c.podName)
	assert.Equal(t, "10.42.0.7", c.podIP.String())

	_, err = parseConfig(append(slices.Clone(requiredArgs), "--pod-ip=10.42.0"))
	assert.ErrorContains(t, err, "--pod-ip")
	for _, missing := range []string{"pod-name", "pod-ip", "private-key-secret"} {
		var args []string
		for _, a := range requiredArgs {
			if !strings.HasPrefix(a, "--"+missing+"=") {
				args = append(args, a)
			}
		}
		_, err := parseConfig(args)
		assert.ErrorContains(t, err, "--"+missing, missing)
	}
}

func TestParseConfigDrainFlags(t *testing.T) {
	c, err := parseConfig(requiredArgs)
	require.NoError(t, err)
	assert.Equal(t, 5*time.Second, c.drainDelay)
	assert.Equal(t, 20*time.Second, c.drainTimeout)

	c, err = parseConfig(append(slices.Clone(requiredArgs), "--drain-delay=2s", "--drain-timeout=1m"))
	require.NoError(t, err)
	assert.Equal(t, 2*time.Second, c.drainDelay)
	assert.Equal(t, time.Minute, c.drainTimeout)
}

func TestParseConfigLeaseFlags(t *testing.T) {
	c, err := parseConfig(requiredArgs)
	require.NoError(t, err)
	assert.Equal(t, 10*time.Second, c.leaseDuration)
	assert.Equal(t, 2*time.Second, c.leaseRenewInterval)

	c, err = parseConfig(append(slices.Clone(requiredArgs), "--lease-duration=3s", "--lease-renew-interval=1s"))
	require.NoError(t, err, "a renewal interval of exactly a third of the duration")
	assert.Equal(t, 3*time.Second, c.leaseDuration)
	assert.Equal(t, time.Second, c.leaseRenewInterval)

	for _, tc := range []struct {
		args []string
		flag string
	}{
		{[]string{"--lease-duration=500ms"}, "--lease-duration"},
		{[]string{"--lease-duration=0s"}, "--lease-duration"},
		{[]string{"--lease-duration=-10s"}, "--lease-duration"},
		{[]string{"--lease-duration=1500ms", "--lease-renew-interval=100ms"}, "--lease-duration"},
		{[]string{"--lease-renew-interval=3334ms"}, "--lease-renew-interval"},
		{[]string{"--lease-duration=3s", "--lease-renew-interval=2s"}, "--lease-renew-interval"},
	} {
		_, err := parseConfig(append(slices.Clone(requiredArgs), tc.args...))
		assert.ErrorContains(t, err, tc.flag, "%v", tc.args)
	}
}

// A renewal interval of 0 s or less is refused (carry-over item 32): the
// gateway would otherwise take the default and renew at another rate than
// the flag says. Below 1s it is refused too (R59), so that the pods do not
// call the API server back to back.
func TestRenewIntervalMustBeAtLeastASecond(t *testing.T) {
	for _, v := range []string{"0s", "-1s", "999ms", "2us"} {
		_, err := parseConfig(append(slices.Clone(requiredArgs), "--lease-renew-interval="+v))
		assert.ErrorContains(t, err, "--lease-renew-interval", v)
	}
}

func TestParseConfigKeyAndStateFlags(t *testing.T) {
	c, err := parseConfig(requiredArgs)
	require.NoError(t, err)
	assert.Equal(t, "gw-key", c.privateKeySecret)
	assert.Equal(t, stateKeyAddress, c.stateKey)

	c, err = parseConfig(append(slices.Clone(requiredArgs), "--state-key=node"))
	require.NoError(t, err)
	assert.Equal(t, stateKeyNode, c.stateKey)

	_, err = parseConfig(append(slices.Clone(requiredArgs), "--state-key=zone"))
	assert.ErrorContains(t, err, "--state-key")
}

func TestPeerDetailFlag(t *testing.T) {
	c, err := parseConfig(requiredArgs)
	require.NoError(t, err)
	assert.False(t, c.noPeerMetrics, "peer detail is on by default")

	c, err = parseConfig(append(slices.Clone(requiredArgs), "--metrics-peer-detail=false"))
	require.NoError(t, err)
	assert.True(t, c.noPeerMetrics)

	c, err = parseConfig(append(slices.Clone(requiredArgs), "--metrics-peer-detail=true"))
	require.NoError(t, err)
	assert.False(t, c.noPeerMetrics)
}
