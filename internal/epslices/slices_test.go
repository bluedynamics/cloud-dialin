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

package epslices

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/bluedynamics/cloud-dialin/internal/k8stest"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
)

const testNS = "dialin-system"

var testPorts = []sites.Port{
	{Name: "http", GatewayPort: 20001, TargetPort: 8080},
	{Name: "alt", GatewayPort: 20002, TargetPort: 8081},
}

func testOptions(client *fake.Clientset) Options {
	return Options{
		Client:    client,
		Namespace: testNS,
		Gateway:   "main",
		Node:      "worker-1",
		Identity:  "gw-new",
		Zone:      "zone-a",
		PodIP:     netip.MustParseAddr("10.244.1.7"),
		Logger:    slog.New(slog.NewJSONHandler(io.Discard, nil)),
	}
}

func acme(ready bool) Desired {
	return Desired{Site: "acme", ServiceName: "acme", Ports: testPorts, Ready: ready}
}

func getSlice(t *testing.T, c *fake.Clientset, name string) (*discoveryv1.EndpointSlice, error) {
	t.Helper()
	return c.DiscoveryV1().EndpointSlices(testNS).Get(context.Background(), name, metav1.GetOptions{})
}

// newClient returns a fake API server that carries out DeleteCollection.
func newClient() *fake.Clientset {
	c := fake.NewSimpleClientset()
	k8stest.AddSliceDeleteCollection(c)
	return c
}

// podOptions returns testOptions for the pod named pod on node, with the
// pod IP ip.
func podOptions(c *fake.Clientset, node, pod, ip string) Options {
	o := testOptions(c)
	o.Node, o.Identity, o.PodIP = node, pod, netip.MustParseAddr(ip)
	return o
}

// seed creates the slice of site as the pod that o describes would have
// written it; an unmanaged one lacks the managed-by label.
func seed(t *testing.T, c *fake.Clientset, o Options, site string, managed bool) {
	t.Helper()
	s := Build(Desired{Site: site, ServiceName: site, Ports: testPorts, Ready: true}, o)
	if !managed {
		delete(s.Labels, labelManagedBy)
	}
	_, err := c.DiscoveryV1().EndpointSlices(testNS).Create(context.Background(), s, metav1.CreateOptions{})
	require.NoError(t, err)
}

// requireAddress requires that the slice name exists with the endpoint ip.
func requireAddress(t *testing.T, c *fake.Clientset, name, ip string) {
	t.Helper()
	s, err := getSlice(t, c, name)
	require.NoError(t, err, name)
	assert.Equal(t, []string{ip}, s.Endpoints[0].Addresses, name)
}

func TestBuild(t *testing.T) {
	s := Build(acme(true), testOptions(fake.NewSimpleClientset()))
	assert.Equal(t, "acme.worker-1", s.Name)
	assert.Equal(t, testNS, s.Namespace)
	assert.Equal(t, map[string]string{
		"kubernetes.io/service-name":             "acme",
		"endpointslice.kubernetes.io/managed-by": "dialin.bluedynamics.eu",
		"dialin.bluedynamics.eu/gateway":         "main",
		"dialin.bluedynamics.eu/site":            "acme",
		"dialin.bluedynamics.eu/node":            "worker-1",
		"dialin.bluedynamics.eu/pod":             "gw-new",
	}, s.Labels)
	assert.Equal(t, discoveryv1.AddressTypeIPv4, s.AddressType)
	require.Len(t, s.Endpoints, 1)
	e := s.Endpoints[0]
	assert.Equal(t, []string{"10.244.1.7"}, e.Addresses)
	require.NotNil(t, e.NodeName)
	assert.Equal(t, "worker-1", *e.NodeName)
	require.NotNil(t, e.Zone)
	assert.Equal(t, "zone-a", *e.Zone)
	require.NotNil(t, e.Conditions.Ready)
	require.NotNil(t, e.Conditions.Serving)
	require.NotNil(t, e.Conditions.Terminating)
	assert.True(t, *e.Conditions.Ready)
	assert.True(t, *e.Conditions.Serving)
	assert.False(t, *e.Conditions.Terminating)
	require.Len(t, s.Ports, 2)
	for i, want := range []struct {
		name string
		port int32
	}{{"http", 20001}, {"alt", 20002}} {
		p := s.Ports[i]
		require.NotNil(t, p.Name)
		require.NotNil(t, p.Port)
		require.NotNil(t, p.Protocol)
		assert.Equal(t, want.name, *p.Name)
		assert.Equal(t, want.port, *p.Port)
		assert.Equal(t, corev1.ProtocolTCP, *p.Protocol)
	}

	notReady := Build(acme(false), testOptions(fake.NewSimpleClientset()))
	assert.False(t, *notReady.Endpoints[0].Conditions.Ready)
	assert.False(t, *notReady.Endpoints[0].Conditions.Serving)

	o := testOptions(fake.NewSimpleClientset())
	o.Zone = ""
	assert.Nil(t, Build(acme(true), o).Endpoints[0].Zone)
}

func TestName(t *testing.T) {
	assert.NotEqual(t, Name("acme-x", "y"), Name("acme", "x-y"))

	svc := strings.Repeat("s", 63)
	nodeA := strings.Repeat("n", 252) + "a"
	nodeB := strings.Repeat("n", 252) + "b"
	a := Name(svc, nodeA)
	assert.LessOrEqual(t, len(a), 253)
	assert.Equal(t, a, Name(svc, nodeA))
	assert.NotEqual(t, a, Name(svc, nodeB))
	assert.Equal(t, "acme.worker-1", Name("acme", "worker-1"))
}

func TestSyncCreatesUpdatesDeletes(t *testing.T) {
	client := newClient()
	w := NewWriter(testOptions(client))
	ctx := context.Background()

	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	s, err := getSlice(t, client, "acme.worker-1")
	require.NoError(t, err)
	assert.True(t, *s.Endpoints[0].Conditions.Ready)

	require.NoError(t, w.Sync(ctx, []Desired{acme(false)}))
	s, err = getSlice(t, client, "acme.worker-1")
	require.NoError(t, err)
	assert.False(t, *s.Endpoints[0].Conditions.Ready)

	client.ClearActions()
	require.NoError(t, w.Sync(ctx, []Desired{acme(false)}))
	assert.Empty(t, client.Actions(), "an unchanged slice makes no API call")

	require.NoError(t, w.Sync(ctx, nil))
	_, err = getSlice(t, client, "acme.worker-1")
	assert.True(t, apierrors.IsNotFound(err))
}

// seedStrangers seeds slices that are not the writer's: another node's,
// another gateway's on its node and an unmanaged one on its node.
func seedStrangers(t *testing.T, c *fake.Clientset) {
	t.Helper()
	seed(t, c, podOptions(c, "worker-2", "gw-2", "10.244.1.50"), "acme", true)
	otherGateway := podOptions(c, "worker-1", "gw-old", "10.244.1.99")
	otherGateway.Gateway = "other"
	seed(t, c, otherGateway, "x", true)
	seed(t, c, podOptions(c, "worker-1", "gw-old", "10.244.1.99"), "unmanaged", false)
}

// requireStrangers requires the slices of seedStrangers unchanged.
func requireStrangers(t *testing.T, c *fake.Clientset) {
	t.Helper()
	requireAddress(t, c, "acme.worker-2", "10.244.1.50")
	requireAddress(t, c, "x.worker-1", "10.244.1.99")
	requireAddress(t, c, "unmanaged.worker-1", "10.244.1.99")
}

func TestFirstSyncClearsTheNode(t *testing.T) {
	client := newClient()
	old := podOptions(client, "worker-1", "gw-old", "10.244.1.99")
	seed(t, client, old, "ghost", true)
	seed(t, client, old, "acme", true)
	seedStrangers(t, client)
	client.ClearActions()

	w := NewWriter(testOptions(client))
	require.NoError(t, w.Sync(context.Background(), []Desired{acme(true)}))

	assert.Equal(t, []string{"delete-collection", "create"}, verbs(client),
		"the node's slices go in one call before the writer creates its own")
	_, err := getSlice(t, client, "ghost.worker-1")
	assert.True(t, apierrors.IsNotFound(err))
	requireAddress(t, client, "acme.worker-1", "10.244.1.7")
	s, err := getSlice(t, client, "acme.worker-1")
	require.NoError(t, err)
	assert.Equal(t, "gw-new", s.Labels[LabelPod])
	requireStrangers(t, client)
}

// After a Resync the writer reads the slices labelled with its node and
// deletes those it does not want.
func TestResyncTakesOverTheNode(t *testing.T) {
	client := newClient()
	w := NewWriter(testOptions(client))
	ctx := context.Background()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	seed(t, client, podOptions(client, "worker-1", "gw-old", "10.244.1.99"), "ghost", true)
	seedStrangers(t, client)
	client.ClearActions()

	w.Resync()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	assert.Equal(t, []string{"list", "delete"}, verbs(client))
	_, err := getSlice(t, client, "ghost.worker-1")
	assert.True(t, apierrors.IsNotFound(err))
	requireAddress(t, client, "acme.worker-1", "10.244.1.7")
	requireStrangers(t, client)
}

func TestResyncRestoresADeletedSlice(t *testing.T) {
	client := newClient()
	w := NewWriter(testOptions(client))
	ctx := context.Background()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	require.NoError(t, client.DiscoveryV1().EndpointSlices(testNS).Delete(ctx, "acme.worker-1", metav1.DeleteOptions{}))

	client.ClearActions()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	assert.Empty(t, client.Actions())

	w.Resync()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	_, err := getSlice(t, client, "acme.worker-1")
	require.NoError(t, err)
}

func TestUpdateOfAGoneSliceCreatesIt(t *testing.T) {
	client := newClient()
	w := NewWriter(testOptions(client))
	ctx := context.Background()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	require.NoError(t, client.DiscoveryV1().EndpointSlices(testNS).Delete(ctx, "acme.worker-1", metav1.DeleteOptions{}))

	require.NoError(t, w.Sync(ctx, []Desired{acme(false)}))
	s, err := getSlice(t, client, "acme.worker-1")
	require.NoError(t, err)
	assert.False(t, *s.Endpoints[0].Conditions.Ready)
}

func TestSlicesNameNodeAndPod(t *testing.T) {
	o := testOptions(newClient())
	s := Build(acme(true), o)
	assert.Equal(t, "worker-1", s.Labels[LabelNode])
	assert.Equal(t, "gw-new", s.Labels[LabelPod])

	o.Node = strings.Repeat("n", 70)
	o.Identity = strings.Repeat("p", 70)
	s = Build(acme(true), o)
	assert.Equal(t, LabelValue(o.Node), s.Labels[LabelNode])
	assert.Equal(t, LabelValue(o.Identity), s.Labels[LabelPod])
	for _, key := range []string{LabelNode, LabelPod} {
		assert.Empty(t, validation.IsValidLabelValue(s.Labels[key]), key)
	}
	assert.Equal(t, o.Node, *s.Endpoints[0].NodeName, "the endpoint keeps the full node name")
}

func TestDeletePodSparesOtherPods(t *testing.T) {
	client := newClient()
	old := podOptions(client, "worker-1", "gw-old", "10.244.1.99")
	seed(t, client, old, "ghost", true)
	seed(t, client, old, "beta", true)
	seed(t, client, podOptions(client, "worker-1", "gw-new", "10.244.1.7"), "acme", true)
	client.ClearActions()

	require.NoError(t, DeletePod(context.Background(), testOptions(client), "gw-old"))
	assert.Equal(t, []string{"delete-collection"}, verbs(client), "one call")
	for _, name := range []string{"ghost.worker-1", "beta.worker-1"} {
		_, err := getSlice(t, client, name)
		assert.True(t, apierrors.IsNotFound(err), name)
	}
	requireAddress(t, client, "acme.worker-1", "10.244.1.7")
}

func TestDeleteAllIsOneCall(t *testing.T) {
	client := newClient()
	seed(t, client, podOptions(client, "worker-2", "gw-2", "10.244.1.50"), "acme", true)
	w := NewWriter(testOptions(client))
	ctx := context.Background()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true), beta()}))

	client.ClearActions()
	require.NoError(t, w.DeleteAll(ctx))
	assert.Equal(t, []string{"delete-collection"}, verbs(client))
	list, err := client.DiscoveryV1().EndpointSlices(testNS).List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, list.Items, 1, "only the other pod's slice is left")
	assert.Equal(t, "acme.worker-2", list.Items[0].Name)
}

// A slice that is already gone when the writer removes it is no error, and
// the writer does not log that it deleted it.
func TestRemoveOfAGoneSliceIsNotLogged(t *testing.T) {
	client := newClient()
	var logs bytes.Buffer
	o := testOptions(client)
	o.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	w := NewWriter(o)
	ctx := context.Background()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	require.NoError(t, client.DiscoveryV1().EndpointSlices(testNS).Delete(ctx, "acme.worker-1", metav1.DeleteOptions{}))

	logs.Reset()
	require.NoError(t, w.Sync(ctx, nil))
	assert.NotContains(t, logs.String(), "deleted endpoint slice")

	client.ClearActions()
	require.NoError(t, w.Sync(ctx, nil))
	assert.Empty(t, client.Actions(), "the writer forgot the slice")
}

// A slice with a site UID is owned by its DialinSite (C34); a new UID, as
// after the site was deleted and created again, is written at the next Sync.
func TestSliceOwnedBySite(t *testing.T) {
	assert.Empty(t, Build(acme(true), testOptions(fake.NewSimpleClientset())).OwnerReferences, "no UID, no owner")

	client := newClient()
	w := NewWriter(testOptions(client))
	ctx := context.Background()
	d := acme(true)
	for _, uid := range []string{"acme-uid", "acme-uid-2"} {
		d.SiteUID = uid
		require.NoError(t, w.Sync(ctx, []Desired{d}))
		s, err := getSlice(t, client, "acme.worker-1")
		require.NoError(t, err)
		assert.Equal(t, []metav1.OwnerReference{{
			APIVersion: "dialin.bluedynamics.eu/v1alpha1", Kind: "DialinSite", Name: "acme", UID: types.UID(uid),
		}}, s.OwnerReferences)
	}
}

var sliceResource = schema.GroupResource{Group: "discovery.k8s.io", Resource: "endpointslices"}

// verbs returns the verbs of the API calls the fake saw, in order.
func verbs(c *fake.Clientset) []string {
	actions := c.Actions()
	out := make([]string, 0, len(actions))
	for _, a := range actions {
		out = append(out, a.GetVerb())
	}
	return out
}

func beta() Desired { return Desired{Site: "beta", ServiceName: "beta", Ports: testPorts, Ready: true} }

// A Conflict on update makes the writer read the API again at its next Sync,
// which then writes the slice.
func TestUpdateConflictRetriesAtNextSync(t *testing.T) {
	client := newClient()
	w := NewWriter(testOptions(client))
	ctx := context.Background()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))

	conflict := true
	client.PrependReactor("update", "endpointslices", func(k8stesting.Action) (bool, runtime.Object, error) {
		if conflict {
			return true, nil, apierrors.NewConflict(sliceResource, "acme.worker-1", errors.New("the object was modified"))
		}
		return false, nil, nil
	})
	err := w.Sync(ctx, []Desired{acme(false)})
	require.Error(t, err)
	assert.True(t, apierrors.IsConflict(err))
	s, err := getSlice(t, client, "acme.worker-1")
	require.NoError(t, err)
	assert.True(t, *s.Endpoints[0].Conditions.Ready, "the conflicting update changed nothing")

	conflict = false
	client.ClearActions()
	require.NoError(t, w.Sync(ctx, []Desired{acme(false)}))
	assert.Equal(t, []string{"list", "update"}, verbs(client), "the Sync after a conflict reads first")
	s, err = getSlice(t, client, "acme.worker-1")
	require.NoError(t, err)
	assert.False(t, *s.Endpoints[0].Conditions.Ready)
}

// A slice with the desired name that the writer does not manage is never
// overwritten; every Sync reports it.
func TestCreateAlreadyExists(t *testing.T) {
	client := newClient()
	seed(t, client, podOptions(client, "worker-1", "gw-old", "10.244.1.99"), "acme", false)
	w := NewWriter(testOptions(client))
	ctx := context.Background()

	for i := range 3 {
		err := w.Sync(ctx, []Desired{acme(true)})
		require.Error(t, err, "Sync %d", i)
		assert.True(t, apierrors.IsAlreadyExists(err), "Sync %d: %v", i, err)
		assert.ErrorContains(t, err, "acme.worker-1")
	}
	s, err := getSlice(t, client, "acme.worker-1")
	require.NoError(t, err)
	assert.Equal(t, []string{"10.244.1.99"}, s.Endpoints[0].Addresses, "the unmanaged slice is untouched")
}

func TestSyncJoinsPartialFailures(t *testing.T) {
	client := newClient()
	client.PrependReactor("create", "endpointslices", func(a k8stesting.Action) (bool, runtime.Object, error) {
		name := a.(k8stesting.CreateAction).GetObject().(*discoveryv1.EndpointSlice).Name
		if name == "beta.worker-1" {
			return false, nil, nil
		}
		return true, nil, fmt.Errorf("create %s: api refuses", name)
	})
	w := NewWriter(testOptions(client))
	gamma := Desired{Site: "gamma", ServiceName: "gamma", Ports: testPorts, Ready: true}

	err := w.Sync(context.Background(), []Desired{acme(true), beta(), gamma})
	require.Error(t, err)
	assert.ErrorContains(t, err, "acme.worker-1")
	assert.ErrorContains(t, err, "gamma.worker-1")
	assert.NotContains(t, err.Error(), "beta.worker-1")
	_, err = getSlice(t, client, "beta.worker-1")
	assert.NoError(t, err, "the slice that could be written exists")
}

// The writer sends the resourceVersion the API returned last, whether from a
// create or an update.
func TestUpdateSendsRememberedResourceVersion(t *testing.T) {
	client := newClient()
	var sent []string
	version := 0
	stamp := func(a k8stesting.Action) (bool, runtime.Object, error) {
		s := a.(interface{ GetObject() runtime.Object }).GetObject().(*discoveryv1.EndpointSlice).DeepCopy()
		if a.GetVerb() == "update" {
			sent = append(sent, s.ResourceVersion)
		}
		version++
		s.ResourceVersion = fmt.Sprint(version)
		return true, s, nil
	}
	client.PrependReactor("create", "endpointslices", stamp)
	client.PrependReactor("update", "endpointslices", stamp)
	w := NewWriter(testOptions(client))
	ctx := context.Background()

	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	require.NoError(t, w.Sync(ctx, []Desired{acme(false)}))
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	assert.Equal(t, []string{"1", "2"}, sent, "each update carries the version the previous write returned")
}

func TestUpdateStepVerbs(t *testing.T) {
	client := newClient()
	w := NewWriter(testOptions(client))
	ctx := context.Background()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))

	client.ClearActions()
	require.NoError(t, w.Sync(ctx, []Desired{acme(false)}))
	assert.Equal(t, []string{"update"}, verbs(client), "a changed slice is written with one update, no get")
}

func TestSyncAfterResyncReadsFirst(t *testing.T) {
	client := newClient()
	w := NewWriter(testOptions(client))
	ctx := context.Background()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))

	client.ClearActions()
	w.Resync()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	assert.Equal(t, []string{"list"}, verbs(client), "the Sync after Resync reads, and the slice needs no write")

	client.ClearActions()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	assert.Empty(t, client.Actions(), "one Resync makes one read")
}
