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

// Package charts_test checks the Grafana dashboards that the chart ships.
// It lives outside the chart directory, so helm package leaves it out.
package charts_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type dashboard struct {
	Panels []panel `json:"panels"`
}

type panel struct {
	Title       string `json:"title"`
	Type        string `json:"type"`
	FieldConfig struct {
		Defaults struct {
			Color struct {
				Mode string `json:"mode"`
			} `json:"color"`
			Thresholds struct {
				Mode  string `json:"mode"`
				Steps []struct {
					Color string   `json:"color"`
					Value *float64 `json:"value"`
				} `json:"steps"`
			} `json:"thresholds"`
		} `json:"defaults"`
	} `json:"fieldConfig"`
	Targets []struct {
		Expr string `json:"expr"`
	} `json:"targets"`
}

func readDashboard(t *testing.T, path string) dashboard {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var d dashboard
	require.NoError(t, json.Unmarshal(raw, &d))
	return d
}

func panelTitled(t *testing.T, d dashboard, title string) panel {
	t.Helper()
	for _, p := range d.Panels {
		if p.Title == title {
			return p
		}
	}
	require.Failf(t, "no panel", "the dashboard has no panel %q", title)
	return panel{}
}

// An offline site must not look healthy: the stat panels "Ready" and "Peers
// connected" of the site dashboard show 0 in red and 1 or more in green.
func TestSiteStatPanelsShowZeroInRed(t *testing.T) {
	d := readDashboard(t, "cloud-dialin/dashboards/site.json")
	for _, title := range []string{"Ready", "Peers connected"} {
		p := panelTitled(t, d, title)
		assert.Equal(t, "stat", p.Type, title)
		assert.Equal(t, "thresholds", p.FieldConfig.Defaults.Color.Mode, title)
		assert.Equal(t, "absolute", p.FieldConfig.Defaults.Thresholds.Mode, title)
		steps := p.FieldConfig.Defaults.Thresholds.Steps
		if assert.Len(t, steps, 2, title) {
			assert.Equal(t, "red", steps[0].Color, title)
			assert.Nil(t, steps[0].Value, "%s: the base step has no value", title)
			assert.Equal(t, "green", steps[1].Color, title)
			if assert.NotNil(t, steps[1].Value, title) {
				assert.InDelta(t, 1.0, *steps[1].Value, 0, title)
			}
		}
	}
}

// "Peers connected" counts peers: a peer that two pods hold, which the alert
// DialinDuplicateIdentity reports, counts once.
func TestPeersConnectedCountsEachPeerOnce(t *testing.T) {
	p := panelTitled(t, readDashboard(t, "cloud-dialin/dashboards/site.json"), "Peers connected")
	require.Len(t, p.Targets, 1)
	assert.Contains(t, p.Targets[0].Expr, "count(max by (namespace, gateway, site, peer) (dialin_peer_held_pods{")
}
