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

package addrstate

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const testNS = "dialin-system"

var cmResource = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

func newStore(c *fake.Clientset) *ConfigMapStore {
	addr := netip.MustParseAddr("203.0.113.11")
	return &ConfigMapStore{Client: c, Namespace: testNS, Gateway: "main", Name: ConfigMapName("main", addr)}
}

func TestConfigMapName(t *testing.T) {
	cases := []struct{ addr, want string }{
		{"203.0.113.11", "main-addr-203.0.113.11"},
		{"::ffff:203.0.113.11", "main-addr-203.0.113.11"},
		{"2001:db8::1", "main-addr-2001-0db8-0000-0000-0000-0000-0000-0001"},
		{"2001:db8::", "main-addr-2001-0db8-0000-0000-0000-0000-0000-0000"},
	}
	for _, tc := range cases {
		t.Run(tc.addr, func(t *testing.T) {
			got := ConfigMapName("main", netip.MustParseAddr(tc.addr))
			assert.Equal(t, tc.want, got)
			assert.Empty(t, validation.IsDNS1123Subdomain(got))
		})
	}
}

func TestLoadMissingIsEmpty(t *testing.T) {
	s, err := newStore(fake.NewSimpleClientset()).Load(context.Background())
	require.NoError(t, err)
	assert.Equal(t, State{}, s)
}

func TestLoadWithoutKeyIsEmpty(t *testing.T) {
	st := newStore(fake.NewSimpleClientset())
	_, err := st.Client.CoreV1().ConfigMaps(testNS).Create(context.Background(),
		&corev1.ConfigMap{Name: st.Name, Namespace: testNS}, metav1.CreateOptions{})
	require.NoError(t, err)
	s, err := st.Load(context.Background())
	require.NoError(t, err)
	assert.Equal(t, State{}, s)
}

func TestLoadUnparseableFails(t *testing.T) {
	st := newStore(fake.NewSimpleClientset())
	_, err := st.Client.CoreV1().ConfigMaps(testNS).Create(context.Background(),
		&corev1.ConfigMap{
			Name: st.Name, Namespace: testNS,
			Data: map[string]string{"state.json": "{not json"},
		}, metav1.CreateOptions{})
	require.NoError(t, err)
	_, err = st.Load(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), st.Name)
	assert.ErrorIs(t, err, ErrInvalidState, "a reader can tell bad content from a failed read")
}

func TestLoadGetErrorIsNotInvalidState(t *testing.T) {
	c := fake.NewSimpleClientset()
	st := newStore(c)
	c.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewServiceUnavailable("injected")
	})
	_, err := st.Load(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), st.Name)
	assert.NotErrorIs(t, err, ErrInvalidState, "a failed read may succeed on the next attempt")
}

func TestSaveCreatesThenUpdates(t *testing.T) {
	ctx := context.Background()
	st := newStore(fake.NewSimpleClientset())
	first := State{Node: "n1", Peers: []PeerState{{PublicKey: "a", Endpoint: "1.2.3.4:1", LastHandshake: time.Now()}}}
	second := State{Node: "n1", Peers: []PeerState{{PublicKey: "b", Endpoint: "5.6.7.8:2", LastHandshake: time.Now()}}}
	require.NoError(t, st.Save(ctx, first))
	require.NoError(t, st.Save(ctx, second))

	cm, err := st.Client.CoreV1().ConfigMaps(testNS).Get(ctx, st.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "main", cm.Labels["dialin.bluedynamics.eu/gateway"])
	assert.Equal(t, "cloud-dialin", cm.Labels["app.kubernetes.io/managed-by"])
	assert.Contains(t, cm.Data["state.json"], `"b"`)
	assert.NotContains(t, cm.Data["state.json"], `"a"`)
}

func TestSaveKeepsForeignMetadata(t *testing.T) {
	ctx := context.Background()
	st := newStore(fake.NewSimpleClientset())
	_, err := st.Client.CoreV1().ConfigMaps(testNS).Create(ctx, &corev1.ConfigMap{
		Name: st.Name, Namespace: testNS,
		Labels:      map[string]string{"other": "label"},
		Annotations: map[string]string{"note": "keep"}}, metav1.CreateOptions{})
	require.NoError(t, err)
	require.NoError(t, st.Save(ctx, State{Node: "n"}))
	cm, err := st.Client.CoreV1().ConfigMaps(testNS).Get(ctx, st.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "label", cm.Labels["other"])
	assert.Equal(t, "keep", cm.Annotations["note"])
	assert.Equal(t, "main", cm.Labels["dialin.bluedynamics.eu/gateway"])
	assert.Equal(t, "cloud-dialin", cm.Labels["app.kubernetes.io/managed-by"])
}

// With Owner set the ConfigMap is owned by the gateway, also one from before
// that had no owner (C34).
func TestSaveSetsTheOwner(t *testing.T) {
	ctx := context.Background()
	owner := &metav1.OwnerReference{
		APIVersion: "dialin.bluedynamics.eu/v1alpha1", Kind: "DialinGateway", Name: "main", UID: "gateway-uid",
	}
	owned := func(st *ConfigMapStore) []metav1.OwnerReference {
		cm, err := st.Client.CoreV1().ConfigMaps(testNS).Get(ctx, st.Name, metav1.GetOptions{})
		require.NoError(t, err)
		return cm.OwnerReferences
	}

	st := newStore(fake.NewSimpleClientset())
	st.Owner = owner
	require.NoError(t, st.Save(ctx, State{Node: "n"}))
	assert.Equal(t, []metav1.OwnerReference{*owner}, owned(st), "created")

	st = newStore(fake.NewSimpleClientset(&corev1.ConfigMap{Name: newStore(nil).Name, Namespace: testNS}))
	st.Owner = owner
	require.NoError(t, st.Save(ctx, State{Node: "n"}))
	assert.Equal(t, []metav1.OwnerReference{*owner}, owned(st), "updated")

	st = newStore(fake.NewSimpleClientset())
	require.NoError(t, st.Save(ctx, State{Node: "n"}))
	assert.Empty(t, owned(st), "without Owner")
}

func TestDiscard(t *testing.T) {
	ctx := context.Background()
	require.NoError(t, Discard.Save(ctx, State{Node: "n", Peers: []PeerState{{PublicKey: "a"}}}))
	s, err := Discard.Load(ctx)
	require.NoError(t, err)
	assert.Equal(t, State{}, s)
}

func TestLoadAfterSave(t *testing.T) {
	ctx := context.Background()
	st := newStore(fake.NewSimpleClientset())
	want := State{Node: "n1", Peers: []PeerState{
		{PublicKey: "a", Endpoint: "1.2.3.4:1", LastHandshake: time.Now().UTC()},
		{PublicKey: "b", Endpoint: "[2001:db8::1]:2", LastHandshake: time.Now().Add(-time.Minute).UTC()},
	}}
	require.NoError(t, st.Save(ctx, want))
	got, err := st.Load(ctx)
	require.NoError(t, err)
	assert.Equal(t, want.Node, got.Node)
	require.Len(t, got.Peers, len(want.Peers))
	for i := range want.Peers {
		assert.Equal(t, want.Peers[i].PublicKey, got.Peers[i].PublicKey)
		assert.Equal(t, want.Peers[i].Endpoint, got.Peers[i].Endpoint)
		assert.True(t, want.Peers[i].LastHandshake.Equal(got.Peers[i].LastHandshake))
	}
}

func TestSaveRetriesOnConflict(t *testing.T) {
	ctx := context.Background()
	c := fake.NewSimpleClientset()
	st := newStore(c)
	require.NoError(t, st.Save(ctx, State{Node: "n1"}))

	conflicts := 0
	c.PrependReactor("update", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		if conflicts == 0 {
			conflicts++
			return true, nil, apierrors.NewConflict(cmResource.GroupResource(), st.Name, nil)
		}
		return false, nil, nil
	})
	require.NoError(t, st.Save(ctx, State{Node: "n2"}))
	assert.Equal(t, 1, conflicts)
	got, err := st.Load(ctx)
	require.NoError(t, err)
	assert.Equal(t, "n2", got.Node)
}

func TestSaveRetriesOnAlreadyExists(t *testing.T) {
	ctx := context.Background()
	c := fake.NewSimpleClientset()
	st := newStore(c)

	raced := 0
	c.PrependReactor("create", "configmaps", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if raced == 0 {
			raced++
			// A concurrent writer creates the object between our get and create.
			obj := a.(k8stesting.CreateAction).GetObject().DeepCopyObject().(*corev1.ConfigMap)
			require.NoError(t, c.Tracker().Create(cmResource, obj, testNS))
			return true, nil, apierrors.NewAlreadyExists(cmResource.GroupResource(), st.Name)
		}
		return false, nil, nil
	})
	require.NoError(t, st.Save(ctx, State{Node: "n1"}))
	assert.Equal(t, 1, raced)
	got, err := st.Load(ctx)
	require.NoError(t, err)
	assert.Equal(t, "n1", got.Node)
}

func TestOldStateParses(t *testing.T) {
	c := fake.NewSimpleClientset(&corev1.ConfigMap{
		Name: "main-addr-203.0.113.11", Namespace: testNS,
		Data: map[string]string{stateKey: `{"node":"worker-1","peers":[` +
			`{"publicKey":"k","endpoint":"192.0.2.1:4000","lastHandshake":"2026-12-01T10:00:00Z"}]}`},
	})
	s, err := newStore(c).Load(context.Background())
	require.NoError(t, err)
	require.Len(t, s.Peers, 1)
	assert.Equal(t, "k", s.Peers[0].PublicKey)
	assert.Empty(t, s.Peers[0].Site)
	assert.False(t, s.Peers[0].Held)
	assert.Nil(t, s.Peers[0].Ports)
}

func TestNodeConfigMapName(t *testing.T) {
	assert.Equal(t, "main-node-worker-1", NodeConfigMapName("main", "worker-1"))

	long := strings.Repeat("a", 250)
	a, b := NodeConfigMapName("main", long+"x"), NodeConfigMapName("main", long+"y")
	for _, got := range []string{a, b} {
		assert.LessOrEqual(t, len(got), 253)
		assert.Empty(t, validation.IsDNS1123Subdomain(got), got)
	}
	assert.NotEqual(t, a, b, "node names with the same first 250 characters")
	assert.Equal(t, a, NodeConfigMapName("main", long+"x"), "stable")

	// A cut that ends in "." or "-" is trimmed so the name stays valid.
	dotted := strings.Repeat("a", 230) + "." + strings.Repeat("b", 30)
	got := NodeConfigMapName("main", dotted)
	assert.LessOrEqual(t, len(got), 253)
	assert.Empty(t, validation.IsDNS1123Subdomain(got), got)
}
