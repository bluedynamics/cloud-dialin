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

package docs_test

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"text/template"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	zonesHowTo = "sources/how-to/spread-peers-over-zones.md"
	// wgQuickTemplate is the configuration the end-to-end tests give each
	// interface of their remote hosts.
	wgQuickTemplate = "../e2e/remote/wg-quick.conf.tmpl"
)

// remoteConfig fills wgQuickTemplate.
type remoteConfig struct {
	PrivateKey       string
	Address          string
	Table            string
	GatewayPublicKey string
	Endpoint         string
	GatewayAddress   string
	Keepalive        string
}

// interfaceBlocks returns the text code blocks of page whose first line is
// [Interface]: each block's lines joined with newlines, plus a final newline,
// as wg-quick reads the file.
func interfaceBlocks(page string) []string {
	var blocks []string
	lines := strings.Split(page, "\n")
	start := -1 // the first line of the open text block; -1 outside one
	for i, line := range lines {
		switch {
		case start < 0 && line == "```text":
			start = i + 1
		case start >= 0 && line == "```":
			if i > start && lines[start] == "[Interface]" {
				blocks = append(blocks, strings.Join(lines[start:i], "\n")+"\n")
			}
			start = -1
		}
	}
	return blocks
}

// TestZonesHowToConfigMatchesTheTemplate keeps the wg-quick files of the
// zones how-to equal to the template the end-to-end tests run, so the page
// shows a configuration that was tested.
func TestZonesHowToConfigMatchesTheTemplate(t *testing.T) {
	tmpl, err := template.ParseFiles(wgQuickTemplate)
	require.NoError(t, err)
	page, err := os.ReadFile(zonesHowTo)
	require.NoError(t, err, "the page %s must exist", zonesHowTo)

	first := remoteConfig{PrivateKey: "WG0_PRIVATE_KEY", Address: "10.33.0.20", Table: "120",
		GatewayPublicKey: "GATEWAY_PUBLIC_KEY", Endpoint: "ADDRESS_IN_ZONE_A", GatewayAddress: "10.33.0.1", Keepalive: "25"}
	second := remoteConfig{PrivateKey: "WG1_PRIVATE_KEY", Address: "10.33.0.21", Table: "121",
		GatewayPublicKey: "GATEWAY_PUBLIC_KEY", Endpoint: "ADDRESS_IN_ZONE_B", GatewayAddress: "10.33.0.1", Keepalive: "25"}

	blocks := interfaceBlocks(string(page))
	require.Len(t, blocks, 2,
		"the page shows the files of wg0 and wg1 in code blocks fenced exactly by the lines ```text and ```, "+
			"with [Interface] as their first line; another fence or an indented block is not found")
	for i, config := range []remoteConfig{first, second} {
		var want bytes.Buffer
		require.NoError(t, tmpl.Execute(&want, config))
		assert.Equal(t, want.String(), blocks[i], "block %d of the page differs from %s", i+1, wgQuickTemplate)
	}
}
