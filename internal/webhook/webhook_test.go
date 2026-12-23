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

package webhook_test

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	ctrlwebhook "sigs.k8s.io/controller-runtime/pkg/webhook"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/envtestutil"
	"github.com/bluedynamics/cloud-dialin/internal/webhook"
)

var env *envtestutil.Env

// TestMain starts the API server with both ValidatingWebhookConfigurations and
// a manager that serves the webhooks the way the controller binary will.
func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	var err error
	env, err = envtestutil.Start(envtestutil.Options{WebhookPaths: []string{"config/webhook/manifests.yaml"}})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() {
		if err := env.Stop(); err != nil {
			fmt.Fprintln(os.Stderr, "stop envtest:", err)
		}
	}()

	opts := env.WebhookInstallOptions
	mgr, err := ctrl.NewManager(env.Config, ctrl.Options{
		Scheme:  env.Scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
		WebhookServer: ctrlwebhook.NewServer(ctrlwebhook.Options{
			Host: opts.LocalServingHost, Port: opts.LocalServingPort, CertDir: opts.LocalServingCertDir,
		}),
	})
	if err == nil {
		err = webhook.Setup(mgr)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "set up webhooks:", err)
		return 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- mgr.Start(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			fmt.Fprintln(os.Stderr, "stop manager:", err)
		}
	}()
	if err := waitForServer(net.JoinHostPort(opts.LocalServingHost, fmt.Sprint(opts.LocalServingPort))); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}

// waitForServer waits until the webhook server accepts TLS connections.
func waitForServer(addr string) error {
	deadline := time.Now().Add(10 * time.Second)
	for {
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", addr, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // the test's own server
		if err == nil {
			return conn.Close()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("webhook server on %s: %w", addr, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// warnings collects the warnings the API server returns.
type warnings struct {
	mu   sync.Mutex
	list []string
}

func (w *warnings) HandleWarningHeader(_ int, _ string, text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.list = append(w.list, text)
}

func (w *warnings) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	l := w.list
	w.list = nil
	return l
}

// newClient is a client of the API server that records warnings.
func newClient(t *testing.T) (client.Client, *warnings) {
	t.Helper()
	w := &warnings{}
	cfg := rest.CopyConfig(env.Config)
	cfg.WarningHandler = w
	c, err := client.New(cfg, client.Options{Scheme: env.Scheme})
	require.NoError(t, err)
	return c, w
}

func namespace(t *testing.T) string {
	t.Helper()
	ns := &corev1.Namespace{GenerateName: "webhook-"}
	require.NoError(t, env.Client.Create(t.Context(), ns))
	return ns.Name
}

func key(i int) string {
	b := make([]byte, 32)
	b[0] = byte(i)
	return base64.StdEncoding.EncodeToString(b)
}

func newGateway(ns, name string) *v1alpha1.DialinGateway {
	return &v1alpha1.DialinGateway{
		Namespace: ns, Name: name,
		Spec: v1alpha1.DialinGatewaySpec{
			NodeSelector:  map[string]string{"role": "gateway"},
			TunnelAddress: "10.33.0.1/24",
		},
	}
}

func newSite(ns, name, gateway string, keyIndex int, address string) *v1alpha1.DialinSite {
	return &v1alpha1.DialinSite{
		Namespace: ns, Name: name,
		Spec: v1alpha1.DialinSiteSpec{
			GatewayRef: v1alpha1.GatewayReference{Name: gateway},
			Peers:      []v1alpha1.SitePeer{{PublicKey: key(keyIndex), Address: address}},
			Ports:      []v1alpha1.SitePort{{Name: "http", Port: 80, TargetPort: 8080}},
		},
	}
}

func service(ns, name string, owner *metav1.OwnerReference) *corev1.Service {
	svc := &corev1.Service{
		Namespace: ns, Name: name,
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}},
	}
	if owner != nil {
		svc.OwnerReferences = []metav1.OwnerReference{*owner}
	}
	return svc
}

func TestGatewayWebhook(t *testing.T) {
	c, w := newClient(t)
	ns := namespace(t)

	t.Run("the defaults are accepted", func(t *testing.T) {
		require.NoError(t, c.Create(t.Context(), newGateway(ns, "defaults")))
		assert.Empty(t, w.take())
	})

	t.Run("a renew interval above a third of the duration is rejected", func(t *testing.T) {
		gw := newGateway(ns, "bad-lease")
		gw.Spec.MemberLease = v1alpha1.MemberLeaseSpec{
			Duration:      &metav1.Duration{Duration: 10 * time.Second},
			RenewInterval: &metav1.Duration{Duration: 4 * time.Second},
		}
		err := c.Create(t.Context(), gw)
		require.Error(t, err)
		assert.True(t, apierrors.IsInvalid(err), "%v", err)
		assert.Contains(t, err.Error(), "spec.memberLease.renewInterval")
	})

	t.Run("an update to an invalid spec is rejected", func(t *testing.T) {
		gw := newGateway(ns, "update")
		require.NoError(t, c.Create(t.Context(), gw))
		gw.Spec.Probe.Timeout = &metav1.Duration{Duration: 10 * time.Second}
		err := c.Update(t.Context(), gw)
		require.Error(t, err)
		assert.True(t, apierrors.IsInvalid(err), "%v", err)
		assert.Contains(t, err.Error(), "spec.probe.timeout")
	})

	t.Run("a delete is not checked", func(t *testing.T) {
		gw := newGateway(ns, "delete")
		require.NoError(t, c.Create(t.Context(), gw))
		require.NoError(t, c.Delete(t.Context(), gw))
	})
}

// The CRD's transition rules refuse a changed tunnelAddress or service.type
// before the webhook sees the update, so the validator is called directly:
// it compares the old object with the new one the same way.
func TestGatewayValidatorRefusesImmutableChanges(t *testing.T) {
	v := &webhook.GatewayValidator{}
	old := newGateway("ns", "main")
	for _, tc := range []struct {
		name   string
		change func(*v1alpha1.DialinGateway)
		field  string
	}{
		{"tunnelAddress", func(g *v1alpha1.DialinGateway) { g.Spec.TunnelAddress = "10.34.0.1/24" }, "spec.tunnelAddress"},
		{"service.type", func(g *v1alpha1.DialinGateway) {
			g.Spec.Service.Type = new(corev1.ServiceTypeLoadBalancer)
		}, "spec.service.type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gw := old.DeepCopy()
			tc.change(gw)
			_, err := v.ValidateUpdate(t.Context(), old, gw)
			require.Error(t, err)
			assert.True(t, apierrors.IsInvalid(err), "%v", err)
			assert.Contains(t, err.Error(), tc.field)
			assert.Contains(t, err.Error(), "immutable")
			assert.Contains(t, err.Error(), "To keep a generated key, restore its Secret from a backup before the create.")
		})
	}

	gw := old.DeepCopy()
	gw.Spec.Service.NodePort = new(int32(31821))
	_, err := v.ValidateUpdate(t.Context(), old, gw)
	assert.NoError(t, err, "a change of another field")
}

func TestSiteWebhook(t *testing.T) {
	c, w := newClient(t)
	ns := namespace(t)
	require.NoError(t, c.Create(t.Context(), newGateway(ns, "gw")))
	require.NoError(t, c.Create(t.Context(), newSite(ns, "first", "gw", 1, "10.33.0.5")))
	assert.Empty(t, w.take(), "a site of an existing gateway has no warning")

	t.Run("a key, an address and a Service name of another site are rejected", func(t *testing.T) {
		clash := newSite(ns, "second", "gw", 1, "10.33.0.5")
		clash.Spec.Service.Name = "first"
		err := c.Create(t.Context(), clash)
		require.Error(t, err)
		assert.True(t, apierrors.IsInvalid(err), "%v", err)
		for _, want := range []string{"spec.peers[0].publicKey", "spec.peers[0].address", "spec.service.name", `site "first"`} {
			assert.Contains(t, err.Error(), want)
		}
	})

	t.Run("the same key at another gateway is accepted", func(t *testing.T) {
		require.NoError(t, c.Create(t.Context(), newGateway(ns, "gw2")))
		require.NoError(t, c.Create(t.Context(), newSite(ns, "elsewhere", "gw2", 1, "10.33.0.5")))
	})

	t.Run("an address outside the gateway's subnet is rejected", func(t *testing.T) {
		err := c.Create(t.Context(), newSite(ns, "outside", "gw", 3, "10.34.0.5"))
		require.Error(t, err)
		assert.True(t, apierrors.IsInvalid(err), "%v", err)
		assert.Contains(t, err.Error(), "spec.peers[0].address")
	})

	t.Run("a Service that the operator does not own is rejected", func(t *testing.T) {
		require.NoError(t, c.Create(t.Context(), service(ns, "foreign", nil)))
		err := c.Create(t.Context(), newSite(ns, "foreign", "gw", 4, "10.33.0.7"))
		require.Error(t, err)
		assert.True(t, apierrors.IsInvalid(err), "%v", err)
		assert.Contains(t, err.Error(), "spec.service.name")
		assert.Contains(t, err.Error(), `Service "foreign"`)
	})

	t.Run("a Service of another controller is rejected", func(t *testing.T) {
		owner := metav1.OwnerReference{
			APIVersion: "apps/v1", Kind: "Deployment", Name: "owned", UID: "1", Controller: new(true),
		}
		require.NoError(t, c.Create(t.Context(), service(ns, "other-owner", &owner)))
		err := c.Create(t.Context(), newSite(ns, "other-owner", "gw", 5, "10.33.0.8"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "spec.service.name")
	})

	t.Run("a Service the site's own controller owns is accepted", func(t *testing.T) {
		owner := metav1.OwnerReference{
			APIVersion: v1alpha1.GroupVersion.String(), Kind: "DialinSite", Name: "mine", UID: "2", Controller: new(true),
		}
		require.NoError(t, c.Create(t.Context(), service(ns, "mine", &owner)))
		require.NoError(t, c.Create(t.Context(), newSite(ns, "mine", "gw", 6, "10.33.0.9")))
	})

	t.Run("a missing gateway is a warning", func(t *testing.T) {
		w.take()
		require.NoError(t, c.Create(t.Context(), newSite(ns, "early", "later", 7, "10.33.0.10")))
		assert.Equal(t, []string{`gateway "later" does not exist; the site is accepted once it does`}, w.take())
	})

	t.Run("an update is checked like a create", func(t *testing.T) {
		site := &v1alpha1.DialinSite{}
		require.NoError(t, c.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: "mine"}, site))
		site.Spec.Peers[0].Address = "10.33.0.5"
		err := c.Update(t.Context(), site)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "spec.peers[0].address")
	})

	t.Run("a delete is not checked", func(t *testing.T) {
		require.NoError(t, c.Delete(t.Context(), newSite(ns, "elsewhere", "gw2", 1, "10.33.0.5")))
	})
}

// Removing the last finalizer of a site that is being deleted is an update.
// A site stored from before, which the current rules refuse, must still be
// able to finish its deletion, as a foreground deletion needs. Here
// the site was created before its gateway, whose subnet does not hold its
// peer.
func TestDeletingSiteIsNotChecked(t *testing.T) {
	c, _ := newClient(t)
	ns := namespace(t)
	site := newSite(ns, "stale", "late", 1, "10.34.0.5")
	site.Finalizers = []string{"example.com/hold"}
	require.NoError(t, c.Create(t.Context(), site))
	require.NoError(t, c.Create(t.Context(), newGateway(ns, "late")))

	key := client.ObjectKeyFromObject(site)
	require.NoError(t, c.Get(t.Context(), key, site))
	site.Labels = map[string]string{"touched": "true"}
	err := c.Update(t.Context(), site)
	require.Error(t, err, "the stored site breaks the current rules")
	assert.Contains(t, err.Error(), "spec.peers[0].address")

	require.NoError(t, c.Delete(t.Context(), site))
	require.NoError(t, c.Get(t.Context(), key, site))
	site.Finalizers = nil
	require.NoError(t, c.Update(t.Context(), site), "the finalizer of a deleting site comes off")
	require.Eventually(t, func() bool {
		return apierrors.IsNotFound(c.Get(t.Context(), key, &v1alpha1.DialinSite{}))
	}, 10*time.Second, 50*time.Millisecond, "the site is gone")
}

// noReads refuses every read.
type noReads struct{}

func (noReads) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return errors.New("read refused")
}

func (noReads) List(context.Context, client.ObjectList, ...client.ListOption) error {
	return errors.New("read refused")
}

// Both validators skip an update of an object that is being deleted only when
// its spec is unchanged, as when a finalizer comes off. The stored spec may
// break a current rule; a changed spec is validated.
func TestValidatorsSkipOnlyUnchangedDeletingSpecs(t *testing.T) {
	deleting := metav1.Now()

	gw := newGateway("ns", "main")
	gw.Spec.TunnelAddress = "not-a-cidr" // stored from before, refused today
	gw.DeletionTimestamp = &deleting
	unchangedGw := gw.DeepCopy()
	unchangedGw.Finalizers = nil
	_, err := (&webhook.GatewayValidator{}).ValidateUpdate(t.Context(), gw, unchangedGw)
	assert.NoError(t, err, "a deleting gateway with the same spec")
	changedGw := gw.DeepCopy()
	changedGw.Spec.MemberLease.RenewInterval = &metav1.Duration{Duration: time.Hour}
	_, err = (&webhook.GatewayValidator{}).ValidateUpdate(t.Context(), gw, changedGw)
	// The stored TunnelAddress is invalid too, so any error would do; the edit's
	// own rule must be the one that is reported.
	assert.ErrorContains(t, err, "spec.memberLease",
		"a deleting gateway with a changed spec is validated for its edit")

	site := newSite("ns", "acme", "main", 1, "10.34.0.5")
	site.DeletionTimestamp = &deleting
	unchanged := site.DeepCopy()
	unchanged.Finalizers = nil
	_, err = (&webhook.SiteValidator{Client: noReads{}}).ValidateUpdate(t.Context(), site, unchanged)
	assert.NoError(t, err, "a deleting site with the same spec, without reading anything")
	changed := site.DeepCopy()
	changed.Spec.Peers[0].Address = "10.34.0.6"
	_, err = (&webhook.SiteValidator{Client: noReads{}}).ValidateUpdate(t.Context(), site, changed)
	assert.ErrorContains(t, err, "read refused", "a deleting site with a changed spec is validated")
}

// A site held by a finalizer must not take another site's peer key through a
// spec update; the API server evaluates the real match condition here.
func TestDeletingSiteSpecChangeIsChecked(t *testing.T) {
	c, _ := newClient(t)
	ns := namespace(t)
	require.NoError(t, c.Create(t.Context(), newGateway(ns, "gw")))
	require.NoError(t, c.Create(t.Context(), newSite(ns, "acme", "gw", 1, "10.33.0.5")))
	other := newSite(ns, "other", "gw", 2, "10.33.0.6")
	other.Finalizers = []string{"example.com/hold"}
	require.NoError(t, c.Create(t.Context(), other))
	okey := client.ObjectKeyFromObject(other)
	require.NoError(t, c.Delete(t.Context(), other))
	require.NoError(t, c.Get(t.Context(), okey, other))

	taken := other.DeepCopy()
	taken.Spec.Peers[0].PublicKey = key(1)
	err := c.Update(t.Context(), taken)
	require.Error(t, err, "the spec change of the deleting site is checked")
	assert.Contains(t, err.Error(), "already used by site \"acme\"")

	other.Finalizers = nil
	require.NoError(t, c.Update(t.Context(), other), "the finalizer comes off, the spec unchanged")
	require.Eventually(t, func() bool {
		return apierrors.IsNotFound(c.Get(t.Context(), okey, &v1alpha1.DialinSite{}))
	}, 10*time.Second, 50*time.Millisecond, "the site is gone")
}

// Both webhooks skip a deleting object at the API server only while its spec
// is unchanged.
func TestMatchConditionChecksSpecChanges(t *testing.T) {
	const expression = "!has(object.metadata.deletionTimestamp) || object.spec != oldObject.spec"
	require.NotEmpty(t, env.WebhookInstallOptions.ValidatingWebhooks)
	var names []string
	for _, cfg := range env.WebhookInstallOptions.ValidatingWebhooks {
		for _, wh := range cfg.Webhooks {
			names = append(names, wh.Name)
			require.Len(t, wh.MatchConditions, 1, wh.Name)
			assert.Equal(t, "not-deleting", wh.MatchConditions[0].Name, wh.Name)
			assert.Equal(t, expression, wh.MatchConditions[0].Expression, wh.Name)
		}
	}
	assert.ElementsMatch(t, []string{"vdialingateway-v1alpha1.kb.io", "vdialinsite-v1alpha1.kb.io"}, names)
}

// The webhook configurations skip objects that are being deleted with a
// match condition, so a webhook that is down does not block a deletion. A
// second configuration of the same webhooks, which nobody serves, refuses
// every other write meanwhile.
func TestWebhookDownDoesNotBlockDeletion(t *testing.T) {
	c, _ := newClient(t)
	ns := namespace(t)
	require.NoError(t, c.Create(t.Context(), newGateway(ns, "gw")))
	site := newSite(ns, "held", "gw", 1, "10.33.0.5")
	site.Finalizers = []string{"example.com/hold"}
	require.NoError(t, c.Create(t.Context(), site))
	key := client.ObjectKeyFromObject(site)

	require.Len(t, env.WebhookInstallOptions.ValidatingWebhooks, 1)
	down := env.WebhookInstallOptions.ValidatingWebhooks[0].DeepCopy()
	down.ObjectMeta = metav1.ObjectMeta{Name: "down-" + ns}
	for i := range down.Webhooks {
		require.NotNil(t, down.Webhooks[i].ClientConfig.URL, "envtest serves the webhooks by URL")
		u, err := url.Parse(*down.Webhooks[i].ClientConfig.URL)
		require.NoError(t, err)
		u.Host = "127.0.0.1:1" // nothing listens there
		down.Webhooks[i].ClientConfig.URL = new(u.String())
	}
	require.NoError(t, env.Client.Create(t.Context(), down))
	touch := func() error {
		var s v1alpha1.DialinSite
		if err := c.Get(context.Background(), key, &s); err != nil {
			return err
		}
		s.Labels = map[string]string{"touched": time.Now().Format(time.RFC3339Nano)}
		return c.Update(context.Background(), &s)
	}
	t.Cleanup(func() {
		require.NoError(t, client.IgnoreNotFound(env.Client.Delete(context.Background(), down)))
		require.Eventually(t, func() bool {
			return c.Create(context.Background(), newGateway(ns, "probe"), client.DryRunAll) == nil
		}, 10*time.Second, 50*time.Millisecond, "the webhooks that nobody serves are gone")
	})
	require.Eventually(t, func() bool { return touch() != nil }, 10*time.Second, 50*time.Millisecond,
		"the webhooks that nobody serves refuse an update")

	require.NoError(t, c.Delete(t.Context(), site))
	require.NoError(t, c.Get(t.Context(), key, site))
	site.Finalizers = nil
	require.NoError(t, c.Update(t.Context(), site), "the finalizer of a deleting site comes off")
}
