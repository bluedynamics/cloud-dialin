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
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"

	"github.com/bluedynamics/cloud-dialin/internal/render"
)

// covers reports whether rule grants, for every group, resource and verb of
// want, what RBAC checks when a client writes a Role: the group, the resource
// and the verb are listed or "*", and the names are unrestricted or list
// every name of want.
func covers(rule, want rbacv1.PolicyRule) bool {
	has := func(have, need []string) bool {
		return slices.Contains(have, "*") || (len(need) > 0 && !slices.ContainsFunc(need, func(n string) bool { return !slices.Contains(have, n) }))
	}
	namesOK := len(rule.ResourceNames) == 0 ||
		(len(want.ResourceNames) > 0 && !slices.ContainsFunc(want.ResourceNames, func(n string) bool { return !slices.Contains(rule.ResourceNames, n) }))
	return has(rule.APIGroups, want.APIGroups) && has(rule.Resources, want.Resources) && has(rule.Verbs, want.Verbs) && namesOK
}

// controllerRole returns the controller's ClusterRole, which the markers
// generate.
func controllerRole(t *testing.T) rbacv1.ClusterRole {
	t.Helper()
	raw, err := os.ReadFile("../../config/rbac/role.yaml")
	require.NoError(t, err)
	var cr rbacv1.ClusterRole
	require.NoError(t, yaml.Unmarshal(raw, &cr))
	return cr
}

// The controller reads the Endpoints object of a WireGuard Service by its name
// and does nothing else with any.
func TestControllerOnlyGetsEndpoints(t *testing.T) {
	var verbs []string
	for _, r := range controllerRole(t).Rules {
		if slices.Contains(r.APIGroups, "") && slices.Contains(r.Resources, "endpoints") {
			verbs = append(verbs, r.Verbs...)
		}
	}
	assert.Equal(t, []string{"get"}, verbs)
}

// TestControllerHoldsWhatItGrants checks K2: the API server refuses a Role
// whose writer lacks one of its permissions, so the ClusterRole the markers
// generate must hold every permission of the gateway's Role.
func TestControllerHoldsWhatItGrants(t *testing.T) {
	cr := controllerRole(t)

	gw := newGateway("default", 30000)
	role := render.Role(render.GatewayInputs{
		Gateway:         gw,
		KeySecret:       render.KeySecretName(gw.Name),
		StateConfigMaps: []string{"main-state-a", "main-state-b"},
		MemberLeases:    []string{"main-member-a", "main-member-b"},
	})
	require.NotEmpty(t, role.Rules)
	for _, want := range role.Rules {
		for _, group := range want.APIGroups {
			for _, resource := range want.Resources {
				for _, verb := range want.Verbs {
					single := rbacv1.PolicyRule{
						APIGroups: []string{group}, Resources: []string{resource},
						ResourceNames: want.ResourceNames, Verbs: []string{verb},
					}
					assert.True(t, slices.ContainsFunc(cr.Rules, func(r rbacv1.PolicyRule) bool { return covers(r, single) }),
						"the controller lacks %s %s/%s (names %v), which it grants the gateway", verb, group, resource, want.ResourceNames)
				}
			}
		}
	}
}
