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

// Package docs_test ties the reference pages to the code they describe.
package docs_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bluedynamics/cloud-dialin/internal/controller"
	gwmetrics "github.com/bluedynamics/cloud-dialin/internal/metrics"
)

const (
	referenceDir     = "sources/reference/"
	conditionsSource = "../api/v1alpha1/conditions.go"
	schemaFile       = "../charts/cloud-dialin/values.schema.json"
)

var (
	metricRow = regexp.MustCompile("(?m)^\\| `(dialin_[a-z0-9_]+)` \\|")
	valuesRow = regexp.MustCompile("(?m)^\\| `([A-Za-z0-9_.]+)` \\|")
)

func readPage(t *testing.T, name string) string {
	t.Helper()
	page, err := os.ReadFile(referenceDir + name)
	require.NoError(t, err, "the page %s must exist", name)
	return string(page)
}

func firstColumn(page string, row *regexp.Regexp) []string {
	matches := row.FindAllStringSubmatch(page, -1)
	keys := make([]string, 0, len(matches))
	for _, m := range matches {
		keys = append(keys, m[1])
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func missingAndExtra(want, got []string) (missing, extra []string) {
	for _, w := range want {
		if !slices.Contains(got, w) {
			missing = append(missing, w)
		}
	}
	for _, g := range got {
		if !slices.Contains(want, g) {
			extra = append(extra, g)
		}
	}
	return missing, extra
}

// TestMetricsReferenceListsEveryMetric keeps metrics.md on the metrics the
// gateway pods and the controller export.
func TestMetricsReferenceListsEveryMetric(t *testing.T) {
	want := slices.Concat(gwmetrics.Names(), controller.MetricNames())
	slices.Sort(want)
	got := firstColumn(readPage(t, "metrics.md"), metricRow)
	missing, extra := missingAndExtra(want, got)
	assert.Empty(t, missing, "metrics the page lacks")
	assert.Empty(t, extra, "metrics the page lists that no component exports")
}

// TestConditionsReferenceListsEveryConditionAndReason keeps conditions.md on
// the condition types and reasons of the API package.
func TestConditionsReferenceListsEveryConditionAndReason(t *testing.T) {
	page := readPage(t, "conditions.md")
	file, err := parser.ParseFile(token.NewFileSet(), conditionsSource, nil, 0)
	require.NoError(t, err)
	var values []string
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if !strings.HasPrefix(name.Name, "Condition") && !strings.HasPrefix(name.Name, "Reason") {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				require.True(t, ok, "%s is a string literal", name.Name)
				value, err := strconv.Unquote(lit.Value)
				require.NoError(t, err)
				values = append(values, value)
			}
		}
	}
	require.NotEmpty(t, values)
	for _, v := range values {
		assert.Contains(t, page, "`"+v+"`", "conditions.md lacks %s", v)
	}
}

// schemaKeys returns the dotted leaf keys of a JSON schema object node.
func schemaKeys(root, node map[string]any, prefix string) []string {
	if ref, ok := node["$ref"].(string); ok {
		name := strings.TrimPrefix(ref, "#/definitions/")
		node = root["definitions"].(map[string]any)[name].(map[string]any)
	}
	props, ok := node["properties"].(map[string]any)
	if !ok {
		return []string{prefix}
	}
	var keys []string
	for name, child := range props {
		if prefix == "" && name == "global" {
			continue
		}
		key := name
		if prefix != "" {
			key = prefix + "." + name
		}
		keys = append(keys, schemaKeys(root, child.(map[string]any), key)...)
	}
	return keys
}

// TestChartValuesReferenceListsEverySchemaKey keeps chart-values.md on the
// keys that values.schema.json accepts.
func TestChartValuesReferenceListsEverySchemaKey(t *testing.T) {
	raw, err := os.ReadFile(schemaFile)
	require.NoError(t, err)
	var schema map[string]any
	require.NoError(t, json.Unmarshal(raw, &schema))
	want := schemaKeys(schema, schema, "")
	slices.Sort(want)
	got := firstColumn(readPage(t, "chart-values.md"), valuesRow)
	missing, extra := missingAndExtra(want, got)
	assert.Empty(t, missing, "schema keys the page lacks")
	assert.Empty(t, extra, "keys the page lists that the schema lacks")
}

// kubernetesAnchors are the anchors of the Kubernetes API reference that
// api.md may link, each checked on the page of kubernetesVersion.
// crd-ref-docs builds an anchor from the type's name, and the page may not
// have it: check a new anchor on the page before you add it here.
var kubernetesAnchors = []string{
	"condition-v1-meta",
	"localobjectreference-v1-core",
	"networkpolicypeer-v1-networking-k8s-io",
	"objectmeta-v1-meta",
	"resourcerequirements-v1-core",
	"time-v1-meta",
	"toleration-v1-core",
}

const kubernetesVersion = "v1.37"

var kubernetesLink = regexp.MustCompile(
	`https://kubernetes\.io/docs/reference/generated/kubernetes-api/(v[0-9.]+)/#([a-z0-9-]+)`)

// TestAPIReferenceLinksExistingKubernetesAnchors keeps api.md off anchors
// that the Kubernetes API reference does not have. The link check skips
// those anchors, because the page is 8 MB for each one.
func TestAPIReferenceLinksExistingKubernetesAnchors(t *testing.T) {
	page := readPage(t, "api.md")
	links := kubernetesLink.FindAllStringSubmatch(page, -1)
	require.NotEmpty(t, links)
	for _, m := range links {
		assert.Equal(t, kubernetesVersion, m[1],
			"the anchors were checked on %s: check them on the new version and update kubernetesAnchors", kubernetesVersion)
		assert.Contains(t, kubernetesAnchors, m[2], "api.md links an anchor that was not checked on the page")
	}
}

// TestAPIReferenceLinksStringTypesToGoDoc: the Kubernetes API reference has
// no anchor for these string types, so api.md links their Go documentation.
func TestAPIReferenceLinksStringTypesToGoDoc(t *testing.T) {
	page := readPage(t, "api.md")
	for _, link := range []string{
		"[Duration](https://pkg.go.dev/k8s.io/apimachinery/pkg/apis/meta/v1#Duration)",
		"[Protocol](https://pkg.go.dev/k8s.io/api/core/v1#Protocol)",
		"[ServiceType](https://pkg.go.dev/k8s.io/api/core/v1#ServiceType)",
	} {
		assert.Contains(t, page, link)
	}
}
