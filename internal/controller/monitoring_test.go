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

package controller_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/bluedynamics/cloud-dialin/internal/controller"
	gwmetrics "github.com/bluedynamics/cloud-dialin/internal/metrics"
)

const chartDir = "../../charts/cloud-dialin"

var (
	metricToken = regexp.MustCompile(`dialin_[a-z0-9_:]+`)
	// recordName matches the record names of the rule file.
	recordName = regexp.MustCompile(`(?m)^\s*(?:-\s*)?record:\s*(dialin_[a-z0-9_:]+)`)
)

// TestMonitoringUsesExportedMetrics keeps the chart's rules and dashboards on
// metrics the components export, so a renamed metric breaks a test, not an
// alert that never fires.
func TestMonitoringUsesExportedMetrics(t *testing.T) {
	rules, err := os.ReadFile(filepath.Join(chartDir, "templates", "prometheusrule.yaml"))
	require.NoError(t, err)
	dashboards, err := filepath.Glob(filepath.Join(chartDir, "dashboards", "*.json"))
	require.NoError(t, err)
	require.Len(t, dashboards, 2)

	records := map[string]bool{}
	for _, m := range recordName.FindAllStringSubmatch(string(rules), -1) {
		records[m[1]] = true
	}
	known := map[string]bool{}
	for _, n := range slices.Concat(gwmetrics.Names(), controller.MetricNames()) {
		known[n] = true
	}
	for n := range records {
		known[n] = true
	}

	check := func(file string, content []byte) {
		tokens := metricToken.FindAllString(string(content), -1)
		assert.NotEmpty(t, tokens, "%s names no metric", file)
		for _, tok := range tokens {
			assert.True(t, known[tok], "%s uses %s, which no component exports", file, tok)
		}
	}
	check("prometheusrule.yaml", rules)
	var allDashboards strings.Builder
	for _, f := range dashboards {
		content, err := os.ReadFile(f)
		require.NoError(t, err)
		assert.True(t, json.Valid(content), "%s is valid JSON", f)
		check(filepath.Base(f), content)
		allDashboards.Write(content)
	}
	for _, window := range []string{"1d", "7d", "30d"} {
		assert.Contains(t, allDashboards.String(), "dialin_site:availability:ratio_"+window,
			"a dashboard shows the %s availability", window)
	}
}

// TestMetricNamesAreExported checks that MetricNames lists what the
// controller really exports.
func TestMetricNamesAreExported(t *testing.T) {
	s := connectAcme(t)
	assert.Len(t, controller.MetricNames(), 5)
	eventually(t, func(c *assert.CollectT) {
		renewLease(c, s.ns, s.lease)
		families, err := metrics.Registry.Gather()
		if !assert.NoError(c, err) {
			return
		}
		have := map[string]bool{}
		for _, f := range families {
			if len(f.GetMetric()) > 0 {
				have[f.GetName()] = true
			}
		}
		for _, name := range controller.MetricNames() {
			assert.True(c, have[name], "%s has a series", name)
		}
	})
}
