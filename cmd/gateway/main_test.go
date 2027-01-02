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
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/envtestutil"
	"github.com/bluedynamics/cloud-dialin/internal/epslices"
	"github.com/bluedynamics/cloud-dialin/internal/gateway"
	"github.com/bluedynamics/cloud-dialin/internal/render"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/source"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// mainEnv set to 1 makes the test binary run the gateway's main instead of
// the tests, with the arguments it was started with.
const mainEnv = "CLOUD_DIALIN_GATEWAY_MAIN"

const (
	testGateway = "main"
	testNode    = "worker-1"
	testZone    = "zone-a"
	testPod     = "main-gateway-x7k2p"
	// testPodIP is for a pod that writes its slices. Nothing listens there, so
	// its gateway has no sites.
	testPodIP = "10.42.0.7"
)

// testAddress is this node's public address in the gateway's status.
var testAddress = netip.MustParseAddr("203.0.113.11")

var env *envtestutil.Env

func TestMain(m *testing.M) {
	if os.Getenv(mainEnv) == "1" {
		main()
		os.Exit(0)
	}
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

// Two starts of one pod, as after a container restart in place, have
// different identities that begin with the pod's name.
func TestNewIdentity(t *testing.T) {
	const pod = "main-gateway-x7k2p"
	first, second := newIdentity(pod), newIdentity(pod)
	assert.NotEqual(t, first, second)
	for _, id := range []string{first, second} {
		assert.Regexp(t, "^"+pod+"-[0-9a-f]{6}$", id)
	}

	long := strings.Repeat("p", 70)
	id := newIdentity(long)
	assert.Empty(t, validation.IsValidLabelValue(id), "%q", id)
	assert.True(t, strings.HasPrefix(id, long[:50]), "%q", id)
	assert.NotEqual(t, id, newIdentity(long))
}

// fixture is one test's namespace with the gateway main, its key Secret and
// its pods' Role, as the controller leaves them. The controller itself does
// not run.
type fixture struct {
	gw  *v1alpha1.DialinGateway
	key wgdev.PrivateKey
	// cfg acts as the gateway pods' ServiceAccount (R43): envtest's own user
	// may do everything and would hide a request the Role does not allow.
	cfg *rest.Config
}

// newFixture creates a fixture whose gateway has a Service of type
// LoadBalancer when lb is set, and whose Role allows the address-state
// ConfigMap stateConfigMap.
func newFixture(t *testing.T, lb bool, stateConfigMap string) *fixture {
	t.Helper()
	ctx := t.Context()
	ns := &corev1.Namespace{GenerateName: "gateway-"}
	require.NoError(t, env.Client.Create(ctx, ns))
	gw := &v1alpha1.DialinGateway{
		Namespace: ns.Name, Name: testGateway,
		Spec: v1alpha1.DialinGatewaySpec{
			NodeSelector:  map[string]string{"dialin": "true"},
			TunnelAddress: "10.33.0.1/24",
		},
	}
	if lb {
		gw.Spec.Service.Type = new(corev1.ServiceTypeLoadBalancer)
	}
	require.NoError(t, env.Client.Create(ctx, gw))
	key, err := wgdev.GeneratePrivateKey()
	require.NoError(t, err)
	require.NoError(t, env.Client.Create(ctx, render.KeySecret(gw, key)))
	require.NoError(t, env.Client.Create(ctx, render.Role(render.GatewayInputs{
		Gateway: gw, KeySecret: render.KeySecretName(gw.Name), StateConfigMaps: []string{stateConfigMap},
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
	return &fixture{gw: gw, key: key, cfg: cfg}
}

// args are the gateway's flags for the fixture, as the controller renders
// them, followed by extra.
func (f *fixture) args(extra ...string) []string {
	return append([]string{
		"--gateway-name=" + testGateway,
		"--namespace=" + f.gw.Namespace,
		"--node-name=" + testNode,
		"--pod-name=" + testPod,
		"--pod-ip=127.0.0.1",
		"--private-key-secret=" + render.KeySecretName(testGateway),
		"--tunnel-address=10.33.0.1/24",
	}, extra...)
}

func (f *fixture) config(t *testing.T, extra ...string) config {
	t.Helper()
	c, err := parseConfig(f.args(extra...))
	require.NoError(t, err)
	return c
}

// owner is the owner reference to the fixture's gateway, without
// blockOwnerDeletion (K3).
func (f *fixture) owner() *metav1.OwnerReference {
	return &metav1.OwnerReference{
		APIVersion: "dialin.bluedynamics.eu/v1alpha1", Kind: "DialinGateway", Name: testGateway, UID: f.gw.UID,
	}
}

// setEndpoints writes eps as the gateway's status.endpoints.
func (f *fixture) setEndpoints(t *testing.T, eps ...v1alpha1.GatewayEndpoint) {
	t.Helper()
	f.updateGatewayStatus(t, func(gw *v1alpha1.DialinGateway) { gw.Status.Endpoints = eps })
}

func (f *fixture) updateGatewayStatus(t *testing.T, change func(*v1alpha1.DialinGateway)) {
	t.Helper()
	require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var gw v1alpha1.DialinGateway
		if err := env.Client.Get(t.Context(), client.ObjectKeyFromObject(f.gw), &gw); err != nil {
			return err
		}
		change(&gw)
		return env.Client.Status().Update(t.Context(), &gw)
	}))
}

// createSite creates the site name of gateway main with the port http (80
// → 8080) and one peer at 10.33.0.<host>, accepted with the gateway port
// 20000 as the controller would have left it, and returns it.
func (f *fixture) createSite(t *testing.T, name string, host byte) *v1alpha1.DialinSite {
	t.Helper()
	site := &v1alpha1.DialinSite{
		Namespace: f.gw.Namespace, Name: name,
		Spec: v1alpha1.DialinSiteSpec{
			GatewayRef: v1alpha1.GatewayReference{Name: testGateway},
			Peers:      []v1alpha1.SitePeer{{PublicKey: peerKey(host), Address: fmt.Sprintf("10.33.0.%d", host)}},
			Ports:      []v1alpha1.SitePort{{Name: "http", Port: 80, TargetPort: 8080}},
		},
	}
	require.NoError(t, env.Client.Create(t.Context(), site))
	meta.SetStatusCondition(&site.Status.Conditions, metav1.Condition{
		Type: v1alpha1.ConditionAccepted, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonAccepted,
		Message: "test", ObservedGeneration: site.Generation,
	})
	site.Status.Ports = []v1alpha1.SitePortStatus{{Name: "http", GatewayPort: 20000}}
	site.Status.ServiceName = name
	require.NoError(t, env.Client.Status().Update(t.Context(), site))
	return site
}

// peerKey is a WireGuard public key of 32 bytes b.
func peerKey(b byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32))
}

// served is the site createSite creates, as the gateway serves it.
func served(t *testing.T, site *v1alpha1.DialinSite, host byte) sites.Site {
	t.Helper()
	key, err := wgdev.ParseKey(peerKey(host))
	require.NoError(t, err)
	return sites.Site{
		Name: site.Name, ServiceName: site.Name, UID: string(site.UID),
		Ports:          []sites.Port{{Name: "http", GatewayPort: 20000, TargetPort: 8080}},
		Peers:          []sites.Peer{{PublicKey: key, Address: netip.AddrFrom4([4]byte{10, 33, 0, host})}},
		MaxConnections: 200, // the CRD's default
	}
}

// startResult is what start returned.
type startResult struct {
	st  *started
	err error
}

// startAsync runs start for the fixture until the test ends.
func startAsync(t *testing.T, f *fixture, c config, log *slog.Logger) <-chan startResult {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan startResult, 1)
	go func() {
		st, err := start(ctx, c, f.cfg, log)
		done <- startResult{st, err}
	}()
	return done
}

// mustStart runs start and requires that it returns without error within
// 15 s; a refused request makes it wait instead.
func mustStart(t *testing.T, f *fixture, c config, log *slog.Logger) *started {
	t.Helper()
	select {
	case r := <-startAsync(t, f, c, log):
		require.NoError(t, r.err)
		return r.st
	case <-time.After(15 * time.Second):
		t.Fatal("start did not return within 15 s; does the gateway's Role allow its requests?")
		return nil
	}
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// lockedBuffer is a bytes.Buffer that a logger may write to while the test
// reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func jsonLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, nil))
}

func TestStartBuildsOptionsFromTheAPI(t *testing.T) {
	for _, tc := range []struct {
		name, stateKey string
		lb             bool
		address        string // this node's entry
		store          string
	}{
		{"keyed by address", "address", false, "203.0.113.11:31820", addrstate.ConfigMapName(testGateway, testAddress)},
		// Behind a load balancer the entry may have no address yet; the
		// state is kept per node, so the start does not wait for one.
		{"keyed by node", "node", true, "", addrstate.NodeConfigMapName(testGateway, testNode)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, tc.lb, tc.store)
			f.setEndpoints(t, v1alpha1.GatewayEndpoint{Node: testNode, Address: tc.address, Zone: testZone})
			site := f.createSite(t, "acme", 5)

			log := discard()
			st := mustStart(t, f, f.config(t, "--state-key="+tc.stateKey, "--listen-port=51821"), log)
			o := st.opts
			assert.Same(t, log, o.Logger, "the gateway logs to the binary's logger")
			assert.Equal(t, f.key, o.Device.PrivateKey)
			assert.Equal(t, 51821, o.Device.ListenPort)
			assert.Equal(t, netip.MustParsePrefix("10.33.0.1/24"), o.Device.Address)
			assert.Equal(t, sites.Config{Sites: []sites.Site{served(t, site, 5)}}, o.Sites)
			assert.Equal(t, testZone, o.Zone)
			assert.Equal(t, testZone, st.endpoint.Zone)

			assert.Equal(t, f.owner(), o.Owner, "the member Lease's owner")
			store, ok := o.Store.(*addrstate.ConfigMapStore)
			require.True(t, ok, "%T", o.Store)
			assert.Equal(t, tc.store, store.Name)
			assert.Equal(t, f.gw.Namespace, store.Namespace)
			assert.Equal(t, testGateway, store.Gateway)
			assert.Equal(t, f.owner(), store.Owner, "the state ConfigMap's owner")
			assert.NotNil(t, store.Client)
			assert.True(t, o.Takeover)

			assert.NotNil(t, o.Client)
			assert.Equal(t, testGateway, o.Gateway)
			assert.Equal(t, f.gw.Namespace, o.Namespace)
			assert.Equal(t, testNode, o.Node)
			assert.Regexp(t, "^"+testPod+"-[0-9a-f]{6}$", o.Identity)
			assert.Equal(t, netip.MustParseAddr("127.0.0.1"), o.PodIP)
			assert.Equal(t, 5*time.Second, o.ProbeInterval, "the flags pass through")
		})
	}
}

// TestKeyWithATrailingNewline reads a key Secret made with `wg genkey` and
// `kubectl create secret generic --from-file`, which keeps wg's newline (R46).
func TestKeyWithATrailingNewline(t *testing.T) {
	f := newFixture(t, false, "unused")
	var secret corev1.Secret
	name := client.ObjectKey{Namespace: f.gw.Namespace, Name: render.KeySecretName(f.gw.Name)}
	require.NoError(t, env.Client.Get(t.Context(), name, &secret))
	secret.Data[render.PrivateKeyData] = []byte(f.key.Base64() + "\n")
	require.NoError(t, env.Client.Update(t.Context(), &secret))

	pod, err := kubernetes.NewForConfig(f.cfg)
	require.NoError(t, err)
	got, err := getKey(t.Context(), pod, name.Namespace, name.Name)
	require.NoError(t, err)
	assert.Equal(t, f.key, got)
}

// TestParsesTheRenderedFlags checks that the pod accepts the flags the
// controller renders for a gateway with the CRD's defaults, as the API server
// applied them. A flag the pod does not know makes parseConfig return an error,
// so the case fails alone.
func TestParsesTheRenderedFlags(t *testing.T) {
	for _, tc := range []struct {
		lb       bool
		stateKey string
	}{{false, stateKeyAddress}, {true, stateKeyNode}} {
		t.Run(fmt.Sprintf("load balancer %t", tc.lb), func(t *testing.T) {
			f := newFixture(t, tc.lb, "unused")
			ds := render.DaemonSet(render.GatewayInputs{Gateway: f.gw, KeySecret: render.KeySecretName(f.gw.Name)})
			downward := strings.NewReplacer("$(NODE_NAME)", testNode, "$(POD_NAME)", testPod, "$(POD_IP)", "10.42.0.7")
			rendered := ds.Spec.Template.Spec.Containers[0].Args
			args := make([]string, 0, len(rendered))
			for _, a := range rendered {
				args = append(args, downward.Replace(a))
			}
			c, err := parseConfig(args)
			require.NoError(t, err, "load balancer: %t", tc.lb)
			assert.Equal(t, tc.stateKey, c.stateKey)
			assert.Equal(t, render.KeySecretName(f.gw.Name), c.privateKeySecret)
			assert.Equal(t, f.gw.Namespace, c.namespace)
		})
	}
}

func TestStartWaitsForTheEndpoint(t *testing.T) {
	f := newFixture(t, false, addrstate.ConfigMapName(testGateway, testAddress))
	var logs lockedBuffer
	done := startAsync(t, f, f.config(t), jsonLogger(&logs))
	require.Eventually(t, func() bool { return strings.Contains(logs.String(), "waiting for this node's entry") },
		15*time.Second, 20*time.Millisecond, "the start reaches the wait")
	returned := func() bool { return len(done) > 0 }
	require.Never(t, returned, time.Second, 20*time.Millisecond, "no entry")

	f.setEndpoints(t, v1alpha1.GatewayEndpoint{Node: "worker-2", Address: "203.0.113.12:31820", Zone: testZone})
	require.Never(t, returned, time.Second, 20*time.Millisecond, "only another node's entry")
	f.setEndpoints(t, v1alpha1.GatewayEndpoint{Node: testNode, Zone: testZone})
	require.Never(t, returned, time.Second, 20*time.Millisecond, "this node's entry without an address")

	f.setEndpoints(t, v1alpha1.GatewayEndpoint{Node: testNode, Address: "203.0.113.11:31820", Zone: testZone})
	select {
	case r := <-done:
		require.NoError(t, r.err)
		assert.Equal(t, testAddress, r.st.endpoint.Address)
	case <-time.After(2 * time.Second):
		t.Fatal("the start did not go on within 2 s after this node's entry got its address")
	}
}

// Review Focus 3: the controller wrote the gateway's status and accepted the
// site, and then went away, as in a failed zone. The pod starts from what
// the API holds, without the controller.
func TestStartWithoutController(t *testing.T) {
	f := newFixture(t, false, addrstate.ConfigMapName(testGateway, testAddress))
	f.updateGatewayStatus(t, func(gw *v1alpha1.DialinGateway) {
		gw.Status.Endpoints = []v1alpha1.GatewayEndpoint{
			{Node: "worker-0", Address: "203.0.113.10:31820", Zone: "zone-b"},
			{Node: testNode, Address: "203.0.113.11:31820", Zone: testZone},
		}
		meta.SetStatusCondition(&gw.Status.Conditions, metav1.Condition{
			Type: v1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonNoMemberAlive,
			Message: "no member is alive",
		})
	})
	site := f.createSite(t, "acme", 5)

	st := mustStart(t, f, f.config(t), discard())
	assert.Equal(t, sites.Config{Sites: []sites.Site{served(t, site, 5)}}, st.opts.Sites)
	assert.Equal(t, f.key, st.opts.Device.PrivateKey)
	assert.Equal(t, machineTunnelMTU(t), st.opts.Device.MTU, "the tunnel MTU follows the pod's route to the internet")
	assert.Equal(t, testZone, st.opts.Zone)
	store, ok := st.opts.Store.(*addrstate.ConfigMapStore)
	require.True(t, ok, "%T", st.opts.Store)
	assert.Equal(t, addrstate.ConfigMapName(testGateway, testAddress), store.Name)
	assert.True(t, st.opts.Takeover)
}

// Two nodes share a public address: their pods would overwrite each other's
// address state, so neither keeps one, and neither takes over.
func TestDuplicateAddressDisablesTheState(t *testing.T) {
	f := newFixture(t, false, addrstate.ConfigMapName(testGateway, testAddress))
	f.setEndpoints(t,
		v1alpha1.GatewayEndpoint{Node: testNode, Address: "203.0.113.11:31820", Zone: testZone, DuplicateAddress: true},
		v1alpha1.GatewayEndpoint{Node: "worker-2", Address: "203.0.113.11:31820", Zone: testZone, DuplicateAddress: true})
	var logs lockedBuffer
	st := mustStart(t, f, f.config(t, "--takeover=true"), jsonLogger(&logs))
	assert.Equal(t, addrstate.Discard, st.opts.Store)
	assert.False(t, st.opts.Takeover)
	assert.Contains(t, logs.String(), `"level":"WARN"`)
	assert.Contains(t, logs.String(), `"publicAddress":"203.0.113.11"`)
}

func TestEndpointChanged(t *testing.T) {
	started := source.Endpoint{Address: testAddress, Zone: testZone}
	other := netip.MustParseAddr("203.0.113.12")
	for _, tc := range []struct {
		name     string
		stateKey string
		from     source.Endpoint
		now      source.Endpoint
		field    string // "" for no change
	}{
		{"equal", stateKeyAddress, started, started, ""},
		{"address", stateKeyAddress, started, source.Endpoint{Address: other, Zone: testZone}, "address"},
		{"address gone", stateKeyAddress, started, source.Endpoint{Zone: testZone}, "address"},
		{"address came", stateKeyAddress, source.Endpoint{Zone: testZone}, started, "address"},
		{"zone", stateKeyAddress, started, source.Endpoint{Address: testAddress, Zone: "zone-b"}, "zone"},
		{"duplicateAddress", stateKeyAddress, started,
			source.Endpoint{Address: testAddress, Zone: testZone, DuplicateAddress: true}, "duplicateAddress"},
		// Keyed by node, the address names no state store: a load
		// balancer's new or first IP drains no pod (R45).
		{"address, keyed by node", stateKeyNode, started, source.Endpoint{Address: other, Zone: testZone}, ""},
		{"address came, keyed by node", stateKeyNode, source.Endpoint{Zone: testZone}, started, ""},
		{"zone, keyed by node", stateKeyNode, started, source.Endpoint{Address: other, Zone: "zone-b"}, "zone"},
		{"duplicateAddress, keyed by node", stateKeyNode, started,
			source.Endpoint{Address: testAddress, Zone: testZone, DuplicateAddress: true}, "duplicateAddress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			field, changed := endpointChanged(tc.stateKey, tc.from, tc.now)
			assert.Equal(t, tc.field, field)
			assert.Equal(t, tc.field != "", changed)
		})
	}
}

// awaitValue waits up to 10 s for a value on ch.
func awaitValue(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal(msg)
	}
}

func TestEndpointChangeEndsTheRun(t *testing.T) {
	f := newFixture(t, false, addrstate.ConfigMapName(testGateway, testAddress))
	mine := v1alpha1.GatewayEndpoint{Node: testNode, Address: "203.0.113.11:31820", Zone: testZone}
	other := v1alpha1.GatewayEndpoint{Node: "worker-2", Address: "203.0.113.12:31820", Zone: testZone}
	f.setEndpoints(t, mine, other)
	st := mustStart(t, f, f.config(t), discard())

	runCtx, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	seen := st.src.Changed()
	var logs lockedBuffer
	go followEndpoint(runCtx, st.src.Endpoint, st.endpointChanges, st.endpoint, end, f.config(t), jsonLogger(&logs))
	ended := func() bool { return runCtx.Err() != nil }

	otherMoved := other
	otherMoved.Zone = "zone-b"
	mineReady := mine
	mineReady.Ready = true
	for _, step := range []struct {
		name string
		eps  []v1alpha1.GatewayEndpoint
	}{
		{"another node's zone changes", []v1alpha1.GatewayEndpoint{mine, otherMoved}},
		{"this node's entry is removed", []v1alpha1.GatewayEndpoint{otherMoved}},
		{"this node's entry comes back, ready", []v1alpha1.GatewayEndpoint{mineReady, otherMoved}},
	} {
		f.setEndpoints(t, step.eps...)
		awaitValue(t, seen, "the source sees the change: "+step.name)
		require.Never(t, ended, time.Second, 20*time.Millisecond, step.name)
	}

	mineMoved := mineReady
	mineMoved.Zone = "zone-b"
	f.setEndpoints(t, mineMoved, otherMoved)
	require.Eventually(t, ended, 2*time.Second, 10*time.Millisecond, "a change of this node's zone ends the run")
	assert.Contains(t, logs.String(), `"field":"zone"`)
	assert.Contains(t, logs.String(), `"level":"WARN"`)
}

// startedSites is a site configuration the gateway started with, for the tests of
// followSites.
var startedSites = sites.Config{Sites: []sites.Site{{Name: "started"}}}

// TestAddressChangeKeyedByNodeKeepsTheRun checks that with --state-key=node
// an address change of this node's entry, such as a load balancer's new IP,
// does not end the run, while a zone change still does (R45).
func TestAddressChangeKeyedByNodeKeepsTheRun(t *testing.T) {
	f := newFixture(t, true, addrstate.NodeConfigMapName(testGateway, testNode))
	mine := v1alpha1.GatewayEndpoint{Node: testNode, Address: "203.0.113.11:31820", Zone: testZone}
	f.setEndpoints(t, mine)
	c := f.config(t, "--state-key=node")
	st := mustStart(t, f, c, discard())

	runCtx, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	seen := st.src.Changed()
	go followEndpoint(runCtx, st.src.Endpoint, st.endpointChanges, st.endpoint, end, c, discard())
	ended := func() bool { return runCtx.Err() != nil }

	moved := mine
	moved.Address = "198.51.100.7:31820"
	f.setEndpoints(t, moved)
	awaitValue(t, seen, "the source sees the new address")
	require.Never(t, ended, time.Second, 20*time.Millisecond, "an address change keyed by node")

	moved.Zone = "zone-b"
	f.setEndpoints(t, moved)
	require.Eventually(t, ended, 2*time.Second, 10*time.Millisecond, "a zone change still ends the run")
}

// R26: a failed Apply is tried again every applyRetry, also when nothing
// changes; after a success only a change applies again.
func TestFailedApplyIsRetried(t *testing.T) {
	defer func(d time.Duration) { applyRetry = d }(applyRetry)
	applyRetry = 50 * time.Millisecond
	var logs lockedBuffer
	calls := make(chan struct{}, 16)
	var failures atomic.Int32
	failures.Store(2)
	apply := func(sites.Config) error {
		calls <- struct{}{}
		if failures.Add(-1) >= 0 {
			return errors.New("injected")
		}
		return nil
	}
	var current atomic.Pointer[sites.Config]
	current.Store(&sites.Config{})
	changes := make(chan struct{}, 1)
	changes <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		followSites(ctx, apply, func() sites.Config { return *current.Load() }, startedSites, changes,
			jsonLogger(&logs))
	}()

	for i := range 3 {
		awaitValue(t, calls, fmt.Sprintf("Apply %d", i+1))
	}
	require.Never(t, func() bool { return len(calls) > 0 }, 10*applyRetry, 10*time.Millisecond,
		"no Apply after a success without a change")
	assert.Equal(t, 2, strings.Count(logs.String(), `"level":"ERROR"`), logs.String())
	current.Store(&startedSites)
	changes <- struct{}{}
	awaitValue(t, calls, "a change applies again")
	cancel()
	awaitClosed(t, done)
}

// followed runs followSites through a fake Apply whose result the test
// gives, one call at a time.
type followed struct {
	t       *testing.T
	current atomic.Pointer[sites.Config]
	calls   chan sites.Config // the configurations Apply was called with
	results chan error        // the result of the Apply that waits
	changes chan struct{}
}

// configA, configB and configC are site configurations for the tests of
// followSites.
var (
	configA = sites.Config{Sites: []sites.Site{{Name: "a"}}}
	configB = sites.Config{Sites: []sites.Site{{Name: "b"}}}
	configC = sites.Config{Sites: []sites.Site{{Name: "c"}}}
)

// follow starts followSites with started as both the configuration the
// gateway started with and the source's, and stops it when the test ends.
// A test that sets applyRetry restores it in a Cleanup registered before
// follow's, which so runs after followSites has stopped.
func follow(t *testing.T, started sites.Config) *followed {
	f := &followed{t: t, calls: make(chan sites.Config, 16), results: make(chan error),
		changes: make(chan struct{}, 1)}
	f.current.Store(&started)
	ctx, cancel := context.WithCancel(context.Background())
	apply := func(cfg sites.Config) error {
		f.calls <- cfg
		select {
		case err := <-f.results:
			return err
		case <-ctx.Done(): // a failed test returns before it gives the result
			return ctx.Err()
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		followSites(ctx, apply, func() sites.Config { return *f.current.Load() }, started, f.changes, discard())
	}()
	t.Cleanup(func() {
		cancel()
		awaitClosed(t, done)
	})
	return f
}

// set makes cfg the source's configuration, without a change event.
func (f *followed) set(cfg sites.Config) { f.current.Store(&cfg) }

// change sends a change event.
func (f *followed) change() { f.changes <- struct{}{} }

// none checks that Apply is not called for d.
func (f *followed) none(d time.Duration, msg string) {
	f.t.Helper()
	require.Never(f.t, func() bool { return len(f.calls) > 0 }, d, 10*time.Millisecond, msg)
}

// next waits for the next Apply and checks its configuration.
func (f *followed) next(want sites.Config, msg string) {
	f.t.Helper()
	select {
	case got := <-f.calls:
		require.Equal(f.t, want, got, msg)
	case <-time.After(10 * time.Second):
		f.t.Fatal(msg)
	}
}

// TestUnchangedSitesAreNotApplied drives followSites through a fake Apply
// whose result the test gives, one call at a time (R47).
func TestUnchangedSitesAreNotApplied(t *testing.T) {
	saved := applyRetry
	t.Cleanup(func() { applyRetry = saved })
	applyRetry = 50 * time.Millisecond
	a, b, c := configA, configB, configC
	f := follow(t, a)
	none := func(msg string) {
		t.Helper()
		f.none(10*applyRetry, msg)
	}
	injected := errors.New("injected")

	f.change()
	none("the configuration the gateway started with")

	f.set(b)
	f.change()
	f.next(b, "a changed configuration")
	f.results <- nil
	f.change()
	none("the configuration applied last")

	// A failed Apply leaves the gateway's state unknown, so the retry applies
	// even the configuration that was applied last.
	f.set(a)
	f.change()
	f.next(a, "a changed configuration, failing")
	f.set(b)
	f.results <- injected
	f.next(b, "the retry, with the configuration applied last")
	f.results <- nil
	none("after the retry succeeded")

	// A change after a failure is applied.
	f.set(a)
	f.change()
	f.next(a, "a changed configuration, failing")
	f.set(c)
	f.results <- injected
	f.change()
	f.next(c, "the change after the failure")
	f.results <- nil
	none("after the change succeeded")
}

// After a failed Apply, a change whose configuration equals the one that
// just failed waits for the retry timer instead of an Apply, and an Error
// line, of its own: a stream of status writes must not turn into a stream of
// failing Applies (R26). A different configuration is applied at once.
func TestFailedSitesWaitForTheRetry(t *testing.T) {
	saved := applyRetry
	t.Cleanup(func() { applyRetry = saved })
	applyRetry = time.Hour // the timer does not fire in the test
	f := follow(t, configA)
	injected := errors.New("injected")

	f.set(configB)
	f.change()
	f.next(configB, "a changed configuration, failing")
	f.results <- injected
	f.change()
	f.none(500*time.Millisecond, "the configuration that just failed, before the retry timer")

	f.set(configC)
	f.change()
	f.next(configC, "a different configuration after the failure")
	f.results <- injected
	f.set(configB)
	f.change()
	f.next(configB, "the configuration that failed before the last one")
	f.results <- nil
}

// TestStatusOnlyChangesApplyNothing checks with the API that a write that
// leaves the sites as the gateway serves them, such as another node's entry
// or a site's status, makes no Apply (R47).
func TestStatusOnlyChangesApplyNothing(t *testing.T) {
	f := newFixture(t, false, addrstate.ConfigMapName(testGateway, testAddress))
	mine := v1alpha1.GatewayEndpoint{Node: testNode, Address: "203.0.113.11:31820", Zone: testZone}
	f.setEndpoints(t, mine)
	site := f.createSite(t, "acme", 5)
	st := mustStart(t, f, f.config(t), discard())

	applied := make(chan sites.Config, 16)
	apply := func(cfg sites.Config) error {
		applied <- cfg
		return nil
	}
	seen := st.src.Changed()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		followSites(ctx, apply, st.src.Sites, st.opts.Sites, st.siteChanges, discard())
	}()
	defer func() {
		cancel()
		awaitClosed(t, done)
	}()

	f.setEndpoints(t, mine, v1alpha1.GatewayEndpoint{Node: "worker-2", Address: "203.0.113.12:31820", Zone: testZone})
	awaitValue(t, seen, "the source sees another node's entry")
	updateSite(t, site, func(s *v1alpha1.DialinSite) error {
		s.Status.ReadyPeers = 1
		return env.Client.Status().Update(t.Context(), s)
	})
	// The source no longer even notices a site's status-only write.
	require.Never(t, func() bool {
		select {
		case <-seen:
			return true
		default:
			return len(applied) > 0
		}
	}, time.Second, 10*time.Millisecond, "no notification and no Apply after a site's status-only write")

	updateSite(t, site, func(s *v1alpha1.DialinSite) error {
		s.Spec.Ports[0].TargetPort = 8081
		return env.Client.Update(t.Context(), s)
	})
	select {
	case cfg := <-applied:
		require.Len(t, cfg.Sites, 1)
		assert.Equal(t, uint16(8081), cfg.Sites[0].Ports[0].TargetPort)
	case <-time.After(10 * time.Second):
		t.Fatal("a change of the site's spec is applied")
	}
}

// updateSite gets site afresh, changes it and writes it with write, retrying
// on a conflict.
func updateSite(t *testing.T, site *v1alpha1.DialinSite, write func(*v1alpha1.DialinSite) error) {
	t.Helper()
	require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var s v1alpha1.DialinSite
		if err := env.Client.Get(t.Context(), client.ObjectKeyFromObject(site), &s); err != nil {
			return err
		}
		return write(&s)
	}))
}

// Once the gateway has stopped, Apply returns ErrStopped for good: the loop
// must end instead of retrying it every applyRetry, or the process never
// exits after a shutdown.
func TestStoppedGatewayEndsTheApplies(t *testing.T) {
	changes := make(chan struct{}, 1)
	changes <- struct{}{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		followSites(context.Background(), func(sites.Config) error { return gateway.ErrStopped },
			func() sites.Config { return sites.Config{} }, startedSites, changes, discard())
	}()
	awaitClosed(t, done)
}

func awaitClosed(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("the goroutine did not end")
	}
}

// While the start waits for the API, the pod is alive but not ready: the
// kubelet must not restart a pod that waits for its gateway's status.
func TestStatusWhileStarting(t *testing.T) {
	var h handlerSwitch
	h.set(startingHandler())
	get := func(path string) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code
	}
	assert.Equal(t, http.StatusServiceUnavailable, get("/readyz"))
	assert.Equal(t, http.StatusOK, get("/healthz"))

	h.set(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	assert.Equal(t, http.StatusNoContent, get("/readyz"), "the gateway's handler takes over")
}

// The pod keeps the node's slice of the WireGuard Service while it runs, with
// the device's port and the gateway as the owner. It writes its address into
// the slice that a crashed pod left, and takes its endpoint over from the
// control plane's slice. The API server checks the slice and the pod's Role.
func TestRunKeepsTheGatewaySlice(t *testing.T) {
	f := newFixture(t, false, addrstate.ConfigMapName(testGateway, testAddress))
	f.setEndpoints(t, v1alpha1.GatewayEndpoint{Node: testNode, Address: "203.0.113.11:31820", Zone: testZone})
	port := freeUDPPort(t)
	endpoint := func(node, ip string) discoveryv1.Endpoint {
		return discoveryv1.Endpoint{
			Addresses: []string{ip}, NodeName: &node,
			Conditions: discoveryv1.EndpointConditions{Ready: new(true), Serving: new(false), Terminating: new(false)},
		}
	}
	controlPlanes := &discoveryv1.EndpointSlice{
		Namespace: f.gw.Namespace, Name: "main-wireguard-abcde",
		Labels: map[string]string{
			discoveryv1.LabelServiceName: "main-wireguard", discoveryv1.LabelManagedBy: "endpointslice-controller.k8s.io",
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   []discoveryv1.Endpoint{endpoint(testNode, testPodIP), endpoint("worker-2", "10.42.1.7")},
		Ports: []discoveryv1.EndpointPort{{
			Name: new("wireguard"), Port: new(int32(port)), Protocol: new(corev1.ProtocolUDP),
		}},
	}
	require.NoError(t, env.Client.Create(t.Context(), controlPlanes))
	crashed := epslices.BuildGateway(epslices.Options{
		Namespace: f.gw.Namespace, Gateway: testGateway, Node: testNode, Identity: "main-gateway-crashed",
		PodIP: netip.MustParseAddr("10.42.0.6"), GatewayPort: int32(port),
	})
	require.NoError(t, env.Client.Create(t.Context(), crashed))
	// written returns the slices that the gateway's pods manage.
	written := func() []discoveryv1.EndpointSlice {
		var list discoveryv1.EndpointSliceList
		assert.NoError(t, env.Client.List(t.Context(), &list, client.InNamespace(f.gw.Namespace),
			client.MatchingLabels{discoveryv1.LabelManagedBy: epslices.ManagedBy}))
		return list.Items
	}

	cfg := f.config(t, "--pod-ip="+testPodIP, "--listen-port="+strconv.Itoa(port), "--drain-delay=100ms",
		"--status-address="+freeTCPAddr(t), "--metrics-address="+freeTCPAddr(t))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = run(ctx, cfg, f.cfg, discard())
	}()
	stop := func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)

	require.Eventually(t, func() bool {
		all := written()
		return len(all) == 1 && len(all[0].Endpoints) == 1 && all[0].Endpoints[0].Addresses[0] == testPodIP
	}, 15*time.Second, 50*time.Millisecond, "the node's slice of the WireGuard Service does not name the pod")
	s := written()[0]
	assert.Equal(t, "main-wireguard."+testNode, s.Name)
	assert.Equal(t, crashed.UID, s.UID, "the slice was deleted and created")
	assert.Equal(t, "main-wireguard", s.Labels[discoveryv1.LabelServiceName])
	assert.Equal(t, []metav1.OwnerReference{*f.owner()}, s.OwnerReferences)
	assert.Equal(t, new(testZone), s.Endpoints[0].Zone)
	require.Len(t, s.Ports, 1)
	assert.Equal(t, new(int32(port)), s.Ports[0].Port)
	require.NoError(t, env.Client.Get(t.Context(), client.ObjectKeyFromObject(controlPlanes), controlPlanes))
	assert.Equal(t, []discoveryv1.Endpoint{endpoint("worker-2", "10.42.1.7")}, controlPlanes.Endpoints)

	stop()
	require.NoError(t, runErr)
	assert.Empty(t, written(), "the slice outlived the run")
}

// Item 7: after the first SIGTERM the gateway drains; a second one ends the
// process at once. The test runs the gateway's main as a process of its own
// against envtest's API server, acting as the gateway's ServiceAccount.
func TestSecondSignalEndsTheDrain(t *testing.T) {
	f := newFixture(t, false, addrstate.ConfigMapName(testGateway, testAddress))
	f.setEndpoints(t, v1alpha1.GatewayEndpoint{Node: testNode, Address: "203.0.113.11:31820", Zone: testZone})
	statusAddr := freeTCPAddr(t)
	cmd := exec.Command(os.Args[0], f.args(
		// The API server refuses a slice with a loopback address, and without
		// its slice of the WireGuard Service the pod does not turn ready.
		"--pod-ip="+testPodIP,
		"--listen-port="+strconv.Itoa(freeUDPPort(t)),
		"--status-address="+statusAddr,
		"--metrics-address="+freeTCPAddr(t),
		"--drain-delay=30s",
	)...)
	cmd.Env = append(os.Environ(), mainEnv+"=1", "KUBECONFIG="+writeKubeconfig(t, f.cfg))
	var stderr lockedBuffer
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Start())
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		_ = cmd.Wait()
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
	})

	readyz := "http://" + statusAddr + "/readyz"
	require.Eventually(t, func() bool { return httpStatus(readyz) == http.StatusOK }, 30*time.Second,
		100*time.Millisecond, "the gateway becomes ready")
	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
	require.Eventually(t, func() bool { return httpStatus(readyz) == http.StatusServiceUnavailable }, 5*time.Second,
		20*time.Millisecond, "the gateway drains")
	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatalf("the second SIGTERM did not end the drain within 1 s; log:\n%s", stderr.String())
	}
	status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	require.True(t, ok)
	assert.True(t, status.Signaled() && status.Signal() == syscall.SIGTERM,
		"the signal's default action ended the process: %v", cmd.ProcessState)
}

// writeKubeconfig writes a kubeconfig for cfg, with its impersonation, and
// returns its path.
func writeKubeconfig(t *testing.T, cfg *rest.Config) string {
	t.Helper()
	host, err := url.Parse(cfg.Host)
	require.NoError(t, err)
	kc := clientcmdapi.NewConfig()
	kc.Clusters["envtest"] = &clientcmdapi.Cluster{
		Server:                   (&url.URL{Scheme: "https", Host: host.Host, Path: cfg.APIPath}).String(),
		CertificateAuthorityData: cfg.CAData,
	}
	kc.AuthInfos["gateway"] = &clientcmdapi.AuthInfo{
		ClientCertificateData: cfg.CertData,
		ClientKeyData:         cfg.KeyData,
		Token:                 cfg.BearerToken,
		Impersonate:           cfg.Impersonate.UserName,
	}
	kc.Contexts["envtest"] = &clientcmdapi.Context{Cluster: "envtest", AuthInfo: "gateway"}
	kc.CurrentContext = "envtest"
	path := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, clientcmd.WriteToFile(*kc, path))
	return path
}

func freeTCPAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().String()
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	c, err := net.ListenPacket("udp", ":0")
	require.NoError(t, err)
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

// httpStatus returns the status code of a GET of u, or 0 when it fails.
func httpStatus(u string) int {
	c := http.Client{Timeout: time.Second}
	resp, err := c.Get(u)
	if err != nil {
		return 0
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// TestProbeFlagsAreChecked checks that the gateway refuses the probe flags the
// API refuses, so a pod started by hand fails the way the spec would.
func TestProbeFlagsAreChecked(t *testing.T) {
	required := []string{
		"--gateway-name=gw", "--namespace=ns", "--node-name=n", "--pod-name=p",
		"--pod-ip=10.42.0.7", "--private-key-secret=key",
	}
	for _, tc := range []struct {
		name    string
		flags   []string
		wantErr string
	}{
		{"interval below 1s", []string{"--probe-interval=500ms"}, "invalid --probe-interval 500ms"},
		{"zero timeout", []string{"--probe-timeout=0s"}, "invalid --probe-timeout 0s"},
		{"timeout equal to the interval", []string{"--probe-interval=2s", "--probe-timeout=2s"},
			"invalid --probe-timeout 2s"},
		{"timeout above the interval", []string{"--probe-interval=2s", "--probe-timeout=3s"}, "invalid --probe-timeout 3s"},
		{"the defaults", []string{"--probe-interval=5s", "--probe-timeout=2s"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseConfig(append(slices.Clone(required), tc.flags...))
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

// main exits 0 on --help and prints no second line for an error the FlagSet
// has already written; both depend on the class of the error parseConfig
// returns.
func TestParseConfigErrorClasses(t *testing.T) {
	tests := []struct {
		name         string
		args         []string
		help, badFlg bool
	}{
		{"help", []string{"--help"}, true, false},
		{"unknown flag", []string{"--no-such-flag"}, false, true},
		{"unparsable value", []string{"--probe-interval=abc"}, false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseConfig(tc.args)
			require.Error(t, err)
			assert.Equal(t, tc.help, errors.Is(err, flag.ErrHelp))
			assert.Equal(t, tc.badFlg, errors.Is(err, errBadFlags))
		})
	}
}

// machineTunnelMTU is the tunnel MTU the gateway derives from the routes of
// the machine the test runs on.
func machineTunnelMTU(t *testing.T) int {
	t.Helper()
	route, err := wgdev.InternetRouteMTU(wgdev.RouteMTU)
	require.NoError(t, err)
	mtu, err := wgdev.TunnelMTU(route)
	require.NoError(t, err)
	return mtu
}
