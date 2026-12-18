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

package source_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/envtestutil"
	"github.com/bluedynamics/cloud-dialin/internal/render"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/source"
)

const testNode = "worker-1"

var env *envtestutil.Env

func TestMain(m *testing.M) {
	var err error
	env, err = envtestutil.Start(envtestutil.Options{})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	if err := env.Stop(); err != nil {
		fmt.Fprintln(os.Stderr, "stop envtest:", err)
		code = max(code, 1)
	}
	os.Exit(code)
}

// setup creates a namespace with the gateway main and the gateway pods' Role
// and RoleBinding, and returns the gateway and a rest.Config that acts as the
// pods' ServiceAccount (R43): envtest's own user may do everything and would
// hide a request the Role does not allow.
func setup(t *testing.T) (*v1alpha1.DialinGateway, *rest.Config) {
	t.Helper()
	ctx := t.Context()
	ns := &corev1.Namespace{GenerateName: "source-"}
	require.NoError(t, env.Client.Create(ctx, ns))
	gw := testGateway(ns.Name)
	gw.UID = ""
	require.NoError(t, env.Client.Create(ctx, gw))
	require.NoError(t, env.Client.Create(ctx, render.Role(render.GatewayInputs{
		Gateway: gw, KeySecret: render.KeySecretName(gw.Name),
	})))
	binding := render.RoleBinding(gw)
	require.NoError(t, env.Client.Create(ctx, binding))
	cfg := rest.CopyConfig(env.Config)
	cfg.Impersonate = rest.ImpersonationConfig{
		UserName: fmt.Sprintf("system:serviceaccount:%s:%s", ns.Name, binding.Subjects[0].Name),
	}
	// The authorizer sees a new binding a moment later.
	pod, err := client.New(cfg, client.Options{Scheme: env.Scheme})
	require.NoError(t, err)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.NoError(c, pod.Get(ctx, client.ObjectKeyFromObject(gw), &v1alpha1.DialinGateway{}))
	}, 10*time.Second, 50*time.Millisecond)
	return gw, cfg
}

// start starts a source for gateway main on testNode as cfg, and fails the
// test when it has not synced within 15 s, as when a request is refused.
func start(t *testing.T, cfg *rest.Config, ns string, log *slog.Logger) *source.Source {
	t.Helper()
	src, err := source.New(source.Options{Config: cfg, Namespace: ns, Gateway: "main", Node: testNode, Logger: log})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	started := make(chan error, 1)
	go func() { started <- src.Start(ctx) }()
	select {
	case err := <-started:
		require.NoError(t, err)
	case <-time.After(15 * time.Second):
		t.Fatal("the source did not sync within 15 s; does the gateway's Role allow its requests?")
	}
	return src
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// createSite creates site with its status, as the controller would have
// written it.
func createSite(t *testing.T, site v1alpha1.DialinSite) {
	t.Helper()
	status := site.Status
	site.UID, site.CreationTimestamp = "", metav1.Time{}
	require.NoError(t, env.Client.Create(t.Context(), &site))
	site.Status = status
	require.NoError(t, env.Client.Status().Update(t.Context(), &site))
}

// updateStatus changes the status of the object key names, which obj
// receives, and writes it.
func updateStatus[T client.Object](t *testing.T, obj T, change func(T)) {
	t.Helper()
	require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := env.Client.Get(t.Context(), client.ObjectKeyFromObject(obj), obj); err != nil {
			return err
		}
		change(obj)
		return env.Client.Status().Update(t.Context(), obj)
	}))
}

// awaitChange waits for a value on changes after which cond holds.
func awaitChange(t *testing.T, changes <-chan struct{}, cond func() bool, msg string) {
	t.Helper()
	require.Eventually(t, func() bool {
		select {
		case <-changes:
			return cond()
		default:
			return false
		}
	}, 10*time.Second, 10*time.Millisecond, msg)
}

func has(cfg sites.Config, name string) bool {
	for _, s := range cfg.Sites {
		if s.Name == name {
			return true
		}
	}
	return false
}

func TestSourceFollowsSites(t *testing.T) {
	gw, cfg := setup(t)
	src := start(t, cfg, gw.Namespace, discard())
	changes := src.Changed()
	assert.Empty(t, src.Sites().Sites)

	site := testSite(gw.Namespace, "acme", 0, 5)
	createSite(t, site)
	awaitChange(t, changes, func() bool { return has(src.Sites(), "acme") }, "the accepted site is served")
	stored := &v1alpha1.DialinSite{Namespace: gw.Namespace, Name: "acme"}
	require.NoError(t, env.Client.Get(t.Context(), client.ObjectKeyFromObject(stored), stored))
	assert.Equal(t, string(stored.UID), src.Sites().Sites[0].UID)

	updateStatus(t, stored, func(s *v1alpha1.DialinSite) {
		meta.SetStatusCondition(&s.Status.Conditions, metav1.Condition{
			Type: v1alpha1.ConditionAccepted, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonConflict,
			Message: "test",
		})
	})
	awaitChange(t, changes, func() bool { return !has(src.Sites(), "acme") }, "the site no longer accepted is left out")
}

func TestSourceEndpoint(t *testing.T) {
	gw, cfg := setup(t)
	src := start(t, cfg, gw.Namespace, discard())
	changes := src.Changed()
	_, ok := src.Endpoint()
	assert.False(t, ok, "no entry yet")
	stored := &v1alpha1.DialinGateway{}
	require.NoError(t, env.Client.Get(t.Context(), client.ObjectKeyFromObject(gw), stored))
	assert.Equal(t, stored.UID, src.GatewayUID())

	updateStatus(t, stored, func(g *v1alpha1.DialinGateway) {
		g.Status.Endpoints = []v1alpha1.GatewayEndpoint{
			{Node: "worker-0", Address: "203.0.113.10:31820", Zone: "zone-b"},
			{Node: testNode, Address: "203.0.113.11:31820", Zone: "zone-a", DuplicateAddress: true},
		}
	})
	want := source.Endpoint{Address: netip.MustParseAddr("203.0.113.11"), Zone: "zone-a", DuplicateAddress: true}
	awaitChange(t, changes, func() bool {
		ep, ok := src.Endpoint()
		return ok && ep == want
	}, "this node's entry")

	updateStatus(t, stored, func(g *v1alpha1.DialinGateway) {
		g.Status.Endpoints = []v1alpha1.GatewayEndpoint{{Node: testNode, Zone: "zone-a"}}
	})
	awaitChange(t, changes, func() bool {
		ep, ok := src.Endpoint()
		return ok && !ep.Address.IsValid() && ep.Zone == "zone-a"
	}, "an entry without address")
}

// A skipped port or site is logged once per reason, not at every read.
func TestSourceLogsASkipOnce(t *testing.T) {
	gw, cfg := setup(t)
	site := testSite(gw.Namespace, "acme", 0, 5)
	site.Status.Ports = site.Status.Ports[:1]
	createSite(t, site)
	var logs bytes.Buffer
	src := start(t, cfg, gw.Namespace, slog.New(slog.NewJSONHandler(&logs, nil)))
	changes := src.Changed()

	for range 3 {
		assert.Equal(t, []string{"acme"}, names(src.Sites()), "served without its port alt")
	}
	assert.Equal(t, 1, strings.Count(logs.String(), `"level":"WARN"`), logs.String())
	assert.Contains(t, logs.String(), `"msg":"leaving out a port of a site","site":"acme","port":"alt"`)
	assert.Contains(t, logs.String(), `has no gateway port`)

	stored := &v1alpha1.DialinSite{Namespace: gw.Namespace, Name: "acme"}
	updateStatus(t, stored, func(s *v1alpha1.DialinSite) { s.Status.Conditions = nil })
	awaitChange(t, changes, func() bool {
		src.Sites()
		return strings.Contains(logs.String(), "not accepted")
	}, "a new reason is logged")
	src.Sites()
	assert.Equal(t, 2, strings.Count(logs.String(), `"level":"WARN"`), logs.String())
}

// TestStatusOnlyUpdatesDoNotNotify: the peers' status writes, which come at
// every rekey, never reach Translate and so never reach Changed.
func TestStatusOnlyUpdatesDoNotNotify(t *testing.T) {
	gw, cfg := setup(t)
	createSite(t, testSite(gw.Namespace, "acme", 0, 5))
	src := start(t, cfg, gw.Namespace, discard())
	changes := src.Changed()
	require.Equal(t, []string{"acme"}, names(src.Sites()))
	drain(changes)

	stored := &v1alpha1.DialinSite{Namespace: gw.Namespace, Name: "acme"}
	for i := range 20 {
		updateStatus(t, stored, func(s *v1alpha1.DialinSite) {
			handshake := metav1.NewTime(created.Add(time.Duration(i+1) * time.Second))
			s.Status.Peers = []v1alpha1.SitePeerStatus{{
				PublicKey: peerKey(5), Address: "10.33.0.5", State: v1alpha1.PeerConnected, LastHandshake: &handshake,
			}}
			s.Status.ReadyPeers = int32(i % 2)
		})
	}
	require.Never(t, func() bool {
		select {
		case <-changes:
			return true
		default:
			return false
		}
	}, 2*time.Second, 20*time.Millisecond, "a status-only update reached Changed")
}

// drain empties changes.
func drain(changes <-chan struct{}) {
	for {
		select {
		case <-changes:
		default:
			return
		}
	}
}

func TestServedUpdatesNotify(t *testing.T) {
	for _, tc := range []struct {
		name  string
		serve func(t *testing.T, stored *v1alpha1.DialinSite)
		check func(cfg sites.Config) bool
	}{
		{"max connections", func(t *testing.T, stored *v1alpha1.DialinSite) {
			require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
				if err := env.Client.Get(t.Context(), client.ObjectKeyFromObject(stored), stored); err != nil {
					return err
				}
				stored.Spec.MaxConnections = new(int32(7))
				return env.Client.Update(t.Context(), stored)
			}))
		}, func(cfg sites.Config) bool { return len(cfg.Sites) == 1 && cfg.Sites[0].MaxConnections == 7 }},
		{"accepted false", func(t *testing.T, stored *v1alpha1.DialinSite) {
			updateStatus(t, stored, func(s *v1alpha1.DialinSite) {
				meta.SetStatusCondition(&s.Status.Conditions, metav1.Condition{
					Type: v1alpha1.ConditionAccepted, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonConflict,
				})
			})
		}, func(cfg sites.Config) bool { return len(cfg.Sites) == 0 }},
		{"service name", func(t *testing.T, stored *v1alpha1.DialinSite) {
			updateStatus(t, stored, func(s *v1alpha1.DialinSite) { s.Status.ServiceName = "acme-svc" })
		}, func(cfg sites.Config) bool { return len(cfg.Sites) == 1 && cfg.Sites[0].ServiceName == "acme-svc" }},
		{"gateway port", func(t *testing.T, stored *v1alpha1.DialinSite) {
			updateStatus(t, stored, func(s *v1alpha1.DialinSite) { s.Status.Ports[0].GatewayPort = 20002 })
		}, func(cfg sites.Config) bool {
			return len(cfg.Sites) == 1 && cfg.Sites[0].Ports[0].GatewayPort == 20002
		}},
		{"deletion held by a finalizer", func(t *testing.T, stored *v1alpha1.DialinSite) {
			require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
				if err := env.Client.Get(t.Context(), client.ObjectKeyFromObject(stored), stored); err != nil {
					return err
				}
				stored.Finalizers = []string{"test.example/hold"}
				return env.Client.Update(t.Context(), stored)
			}))
			require.NoError(t, env.Client.Delete(t.Context(), stored))
		}, func(sites.Config) bool { return true }}, // Translate does not read the deletion, but the pods need the event
	} {
		t.Run(tc.name, func(t *testing.T) {
			gw, cfg := setup(t)
			createSite(t, testSite(gw.Namespace, "acme", 0, 5))
			src := start(t, cfg, gw.Namespace, discard())
			changes := src.Changed()
			require.Equal(t, []string{"acme"}, names(src.Sites()))
			drain(changes)

			stored := &v1alpha1.DialinSite{Namespace: gw.Namespace, Name: "acme"}
			tc.serve(t, stored)
			require.Eventually(t, func() bool {
				select {
				case <-changes:
					return tc.check(src.Sites())
				default:
					return false
				}
			}, 2*time.Second, 10*time.Millisecond)
		})
	}
}
