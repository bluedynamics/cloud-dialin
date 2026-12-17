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
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

func TestGatewayImageIsRequired(t *testing.T) {
	err := validateFlags("")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--gateway-image")

	assert.NoError(t, validateFlags("ghcr.io/bluedynamics/cloud-dialin-gateway:dev"))
}

// checks records the health checks added to it.
type checks struct{ healthz, readyz map[string]healthz.Checker }

func (c *checks) AddHealthzCheck(name string, check healthz.Checker) error {
	c.healthz[name] = check
	return nil
}

func (c *checks) AddReadyzCheck(name string, check healthz.Checker) error {
	c.readyz[name] = check
	return nil
}

// The controller is not ready before its webhook server serves: an API
// server that calls the webhooks of a pod that is not serving refuses every
// write of the gateways and sites (failurePolicy Fail).
func TestNotReadyBeforeTheWebhookServerStarted(t *testing.T) {
	c := &checks{healthz: map[string]healthz.Checker{}, readyz: map[string]healthz.Checker{}}
	require.NoError(t, addHealthChecks(c, webhook.NewServer(webhook.Options{})))
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	var failing []string
	for name, check := range c.readyz {
		if check(req) != nil {
			failing = append(failing, name)
		}
	}
	assert.NotEmpty(t, failing, "a ready check fails before the webhook server started")
	for name, check := range c.healthz {
		assert.NoError(t, check(req), "the health check %s", name)
	}
}

// The controller logs in production mode by default: JSON lines, and an odd
// list of key/value arguments is logged as an error, where development mode
// panics.
func TestLogsInProductionMode(t *testing.T) {
	opts := logOptions()
	var out bytes.Buffer
	log := zap.New(zap.UseFlagOptions(&opts), zap.WriteTo(&out))
	require.NotPanics(t, func() { log.Info("an odd list", "key") })
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.NotEmpty(t, lines)
	for _, line := range lines {
		var entry map[string]any
		assert.NoError(t, json.Unmarshal([]byte(line), &entry), "a JSON line: %s", line)
	}
}
