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
	"encoding/json"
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
	assert.Equal(t, "acme.gw-new", s.Name)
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
	assert.Equal(t, "acme.gw-a", Name("acme", "gw-a"))
}

func TestSyncCreatesUpdatesDeletes(t *testing.T) {
	client := newClient()
	w := NewWriter(testOptions(client))
	ctx := context.Background()

	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	s, err := getSlice(t, client, "acme.gw-new")
	require.NoError(t, err)
	assert.True(t, *s.Endpoints[0].Conditions.Ready)

	require.NoError(t, w.Sync(ctx, []Desired{acme(false)}))
	s, err = getSlice(t, client, "acme.gw-new")
	require.NoError(t, err)
	assert.False(t, *s.Endpoints[0].Conditions.Ready)

	client.ClearActions()
	require.NoError(t, w.Sync(ctx, []Desired{acme(false)}))
	assert.Empty(t, client.Actions(), "an unchanged slice makes no API call")

	require.NoError(t, w.Sync(ctx, nil))
	_, err = getSlice(t, client, "acme.gw-new")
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
	requireAddress(t, c, "acme.gw-2", "10.244.1.50")
	requireAddress(t, c, "x.gw-old", "10.244.1.99")
	requireAddress(t, c, "unmanaged.gw-old", "10.244.1.99")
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
	_, err := getSlice(t, client, "ghost.gw-old")
	assert.True(t, apierrors.IsNotFound(err))
	requireAddress(t, client, "acme.gw-new", "10.244.1.7")
	s, err := getSlice(t, client, "acme.gw-new")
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
	_, err := getSlice(t, client, "ghost.gw-old")
	assert.True(t, apierrors.IsNotFound(err))
	requireAddress(t, client, "acme.gw-new", "10.244.1.7")
	requireStrangers(t, client)
}

func TestResyncRestoresADeletedSlice(t *testing.T) {
	client := newClient()
	w := NewWriter(testOptions(client))
	ctx := context.Background()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	require.NoError(t, client.DiscoveryV1().EndpointSlices(testNS).Delete(ctx, "acme.gw-new", metav1.DeleteOptions{}))

	client.ClearActions()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	assert.Empty(t, client.Actions())

	w.Resync()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	_, err := getSlice(t, client, "acme.gw-new")
	require.NoError(t, err)
}

func TestUpdateOfAGoneSliceCreatesIt(t *testing.T) {
	client := newClient()
	w := NewWriter(testOptions(client))
	ctx := context.Background()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	require.NoError(t, client.DiscoveryV1().EndpointSlices(testNS).Delete(ctx, "acme.gw-new", metav1.DeleteOptions{}))

	require.NoError(t, w.Sync(ctx, []Desired{acme(false)}))
	s, err := getSlice(t, client, "acme.gw-new")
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
	for _, name := range []string{"ghost.gw-old", "beta.gw-old"} {
		_, err := getSlice(t, client, name)
		assert.True(t, apierrors.IsNotFound(err), name)
	}
	requireAddress(t, client, "acme.gw-new", "10.244.1.7")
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
	assert.Equal(t, "acme.gw-2", list.Items[0].Name)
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
	require.NoError(t, client.DiscoveryV1().EndpointSlices(testNS).Delete(ctx, "acme.gw-new", metav1.DeleteOptions{}))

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
		s, err := getSlice(t, client, "acme.gw-new")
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
			return true, nil, apierrors.NewConflict(sliceResource, "acme.gw-new", errors.New("the object was modified"))
		}
		return false, nil, nil
	})
	err := w.Sync(ctx, []Desired{acme(false)})
	require.Error(t, err)
	assert.True(t, apierrors.IsConflict(err))
	s, err := getSlice(t, client, "acme.gw-new")
	require.NoError(t, err)
	assert.True(t, *s.Endpoints[0].Conditions.Ready, "the conflicting update changed nothing")

	conflict = false
	client.ClearActions()
	require.NoError(t, w.Sync(ctx, []Desired{acme(false)}))
	assert.Equal(t, []string{"list", "update"}, verbs(client), "the Sync after a conflict reads first")
	s, err = getSlice(t, client, "acme.gw-new")
	require.NoError(t, err)
	assert.False(t, *s.Endpoints[0].Conditions.Ready)
}

// A slice with the desired name (a rerun of the same start) that the writer does not manage is never
// overwritten; every Sync reports it.
func TestCreateAlreadyExists(t *testing.T) {
	client := newClient()
	seed(t, client, podOptions(client, "worker-1", "gw-new", "10.244.1.99"), "acme", false)
	w := NewWriter(testOptions(client))
	ctx := context.Background()

	for i := range 3 {
		err := w.Sync(ctx, []Desired{acme(true)})
		require.Error(t, err, "Sync %d", i)
		assert.True(t, apierrors.IsAlreadyExists(err), "Sync %d: %v", i, err)
		assert.ErrorContains(t, err, "acme.gw-new")
	}
	s, err := getSlice(t, client, "acme.gw-new")
	require.NoError(t, err)
	assert.Equal(t, []string{"10.244.1.99"}, s.Endpoints[0].Addresses, "the unmanaged slice is untouched")
}

func TestSyncJoinsPartialFailures(t *testing.T) {
	client := newClient()
	client.PrependReactor("create", "endpointslices", func(a k8stesting.Action) (bool, runtime.Object, error) {
		name := a.(k8stesting.CreateAction).GetObject().(*discoveryv1.EndpointSlice).Name
		if name == "beta.gw-new" {
			return false, nil, nil
		}
		return true, nil, fmt.Errorf("create %s: api refuses", name)
	})
	w := NewWriter(testOptions(client))
	gamma := Desired{Site: "gamma", ServiceName: "gamma", Ports: testPorts, Ready: true}

	err := w.Sync(context.Background(), []Desired{acme(true), beta(), gamma})
	require.Error(t, err)
	assert.ErrorContains(t, err, "acme.gw-new")
	assert.ErrorContains(t, err, "gamma.gw-new")
	assert.NotContains(t, err.Error(), "beta.gw-new")
	_, err = getSlice(t, client, "beta.gw-new")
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

func TestSliceNameCarriesTheIdentity(t *testing.T) {
	assert.Equal(t, "acme.gw-a-1f2e3d", Name("acme", "gw-a-1f2e3d"))

	svc, id := strings.Repeat("s", 63), strings.Repeat("i", 63)
	assert.Equal(t, svc+"."+id, Name(svc, id))
	assert.Len(t, Name(svc, id), 127)

	long := Name(strings.Repeat("s", 300), strings.Repeat("i", 300))
	assert.LessOrEqual(t, len(long), 253)
	assert.Empty(t, validation.IsDNS1123Subdomain(long))

	o := testOptions(fake.NewSimpleClientset())
	assert.Equal(t, "acme.gw-new", Build(acme(true), o).Name, "a slice is named by its start, not its node")
}

// The next start of a pod on the node creates its slice while a delete of the
// dead start's slices is between listing them and deleting them by name (K11).
// With names by start the late delete does not reach it.
func TestDeletePodSparesASuccessorsSlice(t *testing.T) {
	client := fake.NewSimpleClientset()
	gvr := discoveryv1.SchemeGroupVersion.WithResource("endpointslices")
	oldO := podOptions(client, "worker-1", "gw-a", "10.244.1.7")
	newO := podOptions(client, "worker-1", "gw-b", "10.244.1.8")
	seed(t, client, oldO, "acme", true)
	k8stest.AddSliceDeleteCollectionAfterList(client, func(tr k8stesting.ObjectTracker) {
		require.NoError(t, tr.Delete(gvr, testNS, Build(acme(true), oldO).Name))
		require.NoError(t, tr.Create(gvr, Build(acme(true), newO), testNS))
	})

	require.NoError(t, DeletePod(context.Background(), oldO, "gw-a"))

	s, err := getSlice(t, client, Build(acme(true), newO).Name)
	require.NoError(t, err, "the successor's slice is there")
	assert.Equal(t, "gw-b", s.Labels[LabelPod])
}

// seedOldNamed creates the slice an earlier version wrote: "<service>.<node>".
func seedOldNamed(t *testing.T, c *fake.Clientset, o Options, site string) {
	t.Helper()
	s := Build(Desired{Site: site, ServiceName: site, Ports: testPorts, Ready: true}, o)
	s.Name = site + "." + o.Node // the literal old name, on purpose
	_, err := c.DiscoveryV1().EndpointSlices(testNS).Create(context.Background(), s, metav1.CreateOptions{})
	require.NoError(t, err)
}

func TestFirstSyncRemovesOldNamedSlices(t *testing.T) {
	client := newClient()
	seedOldNamed(t, client, podOptions(client, "worker-1", "gw-old", "10.244.1.99"), "acme")

	w := NewWriter(testOptions(client))
	require.NoError(t, w.Sync(context.Background(), []Desired{acme(true)}))

	_, err := getSlice(t, client, "acme.worker-1")
	assert.True(t, apierrors.IsNotFound(err), "the old-named slice is gone")
	requireAddress(t, client, "acme.gw-new", "10.244.1.7")
}

func TestDeletePodRemovesOldNamedSlices(t *testing.T) {
	client := newClient()
	seedOldNamed(t, client, podOptions(client, "worker-1", "gw-old", "10.244.1.99"), "acme")

	require.NoError(t, DeletePod(context.Background(), testOptions(client), "gw-old"))

	_, err := getSlice(t, client, "acme.worker-1")
	assert.True(t, apierrors.IsNotFound(err))
}

// gatewaySlice is the name of the slice of the WireGuard Service that the
// writer of gatewayOptions keeps: the node's.
const gatewaySlice = "main-wireguard.worker-1"

// gatewayOptions is testOptions with a slice of the WireGuard Service.
func gatewayOptions(c *fake.Clientset) Options {
	o := testOptions(c)
	o.GatewayPort = 51820
	o.Owner = &metav1.OwnerReference{
		APIVersion: "dialin.bluedynamics.eu/v1alpha1", Kind: "DialinGateway", Name: "main", UID: "gateway-uid",
	}
	return o
}

// seedGateway creates the slice of the WireGuard Service as the pod that o
// describes would have written it, changed by change when it is not nil, and
// returns it.
func seedGateway(t *testing.T, c *fake.Clientset, o Options,
	change func(*discoveryv1.EndpointSlice)) *discoveryv1.EndpointSlice {
	t.Helper()
	o.GatewayPort = 51820
	s := BuildGateway(o)
	s.UID, s.ResourceVersion = "node-slice-uid", "7"
	if change != nil {
		change(s)
	}
	createSlice(t, c, s)
	return s
}

func createSlice(t *testing.T, c *fake.Clientset, s *discoveryv1.EndpointSlice) {
	t.Helper()
	_, err := c.DiscoveryV1().EndpointSlices(testNS).Create(context.Background(), s, metav1.CreateOptions{})
	require.NoError(t, err)
}

// foreignSlice is a slice of the Service service as the control plane writes
// it for a Service with a selector: one endpoint, which does not serve, per
// pair of a node and an address.
func foreignSlice(name, service string, endpoints ...[2]string) *discoveryv1.EndpointSlice {
	s := &discoveryv1.EndpointSlice{
		Name: name, Namespace: testNS, ResourceVersion: "7",
		Labels: map[string]string{
			labelServiceName: service, labelManagedBy: "endpointslice-controller.k8s.io", LabelGateway: "main",
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Ports: []discoveryv1.EndpointPort{{
			Name: new("wireguard"), Port: new(int32(51820)), Protocol: new(corev1.ProtocolUDP),
		}},
	}
	for _, e := range endpoints {
		s.Endpoints = append(s.Endpoints, discoveryv1.Endpoint{
			Addresses: []string{e[1]}, NodeName: new(e[0]),
			Conditions: discoveryv1.EndpointConditions{Ready: new(true), Serving: new(false), Terminating: new(false)},
		})
	}
	return s
}

// calls returns the API calls the fake saw, in order, each with the name of
// its slice when it has one.
func calls(c *fake.Clientset) []string {
	actions := c.Actions()
	out := make([]string, 0, len(actions))
	for _, a := range actions {
		call := a.GetVerb()
		switch a := a.(type) {
		case k8stesting.CreateAction: // an update too
			call += " " + a.GetObject().(*discoveryv1.EndpointSlice).Name
		case k8stesting.GetAction: // a delete too
			call += " " + a.GetName()
		}
		out = append(out, call)
	}
	return out
}

func TestBuildGateway(t *testing.T) {
	o := gatewayOptions(newClient())
	s := BuildGateway(o)
	assert.Equal(t, "main-wireguard.worker-1", s.Name, "named by the node, so the next start there finds it")
	assert.Equal(t, testNS, s.Namespace)
	// Without the pod label, which the deletes of a leaving or dead pod's
	// slices select, and without a site.
	assert.Equal(t, map[string]string{
		"kubernetes.io/service-name":             "main-wireguard",
		"endpointslice.kubernetes.io/managed-by": "dialin.bluedynamics.eu",
		"dialin.bluedynamics.eu/gateway":         "main",
		"dialin.bluedynamics.eu/node":            "worker-1",
	}, s.Labels)
	assert.Equal(t, []metav1.OwnerReference{*o.Owner}, s.OwnerReferences)
	assert.Equal(t, discoveryv1.AddressTypeIPv4, s.AddressType)
	assert.Equal(t, []discoveryv1.Endpoint{{
		Addresses:  []string{"10.244.1.7"},
		NodeName:   new("worker-1"),
		Zone:       new("zone-a"),
		Conditions: discoveryv1.EndpointConditions{Ready: new(true), Serving: new(true), Terminating: new(false)},
	}}, s.Endpoints)
	assert.Equal(t, []discoveryv1.EndpointPort{{
		Name: new("wireguard"), Port: new(int32(51820)), Protocol: new(corev1.ProtocolUDP),
	}}, s.Ports)

	o.Owner, o.Zone, o.Node = nil, "", strings.Repeat("n", 70)
	s = BuildGateway(o)
	assert.Empty(t, s.OwnerReferences)
	assert.Nil(t, s.Endpoints[0].Zone)
	assert.Equal(t, LabelValue(o.Node), s.Labels[LabelNode])
	assert.Equal(t, "main-wireguard."+o.Node, s.Name)
	assert.Equal(t, o.Node, *s.Endpoints[0].NodeName, "the endpoint keeps the full node name")
}

// The first Sync on a node without a slice of the WireGuard Service creates
// it, after it deleted the site slices an earlier start left and before it
// writes its own.
func TestFirstSyncWritesTheGatewaySliceFirst(t *testing.T) {
	client := newClient()
	seed(t, client, podOptions(client, "worker-1", "gw-old", "10.244.1.7"), "acme", true)
	seedStrangers(t, client)
	seedGateway(t, client, podOptions(client, "worker-2", "gw-2", "10.244.1.50"), nil)
	otherGateway := podOptions(client, "worker-1", "gw-old", "10.244.1.99")
	otherGateway.Gateway = "other"
	seedGateway(t, client, otherGateway, nil)
	client.ClearActions()

	w := NewWriter(gatewayOptions(client))
	require.NoError(t, w.Sync(context.Background(), []Desired{acme(true), beta()}))

	assert.Equal(t, []string{
		"delete-collection", "list", "get " + gatewaySlice,
		"create " + gatewaySlice, "create acme.gw-new", "create beta.gw-new",
	}, calls(client))
	_, err := getSlice(t, client, "acme.gw-old")
	assert.True(t, apierrors.IsNotFound(err))
	requireAddress(t, client, gatewaySlice, "10.244.1.7")
	requireStrangers(t, client)
	requireAddress(t, client, "main-wireguard.worker-2", "10.244.1.50")
	requireAddress(t, client, "other-wireguard.worker-1", "10.244.1.99")
}

// A container that restarts in place has the address of the start before it,
// and the remotes' datagrams reach it from its first moment. Its first Sync
// neither writes nor deletes the slice of the WireGuard Service it finds: were
// the endpoint away for a moment, kube-proxy could delete the flows.
func TestFirstSyncKeepsTheNodesGatewaySlice(t *testing.T) {
	client := newClient()
	old := gatewayOptions(client)
	old.Identity = "gw-old"
	found := seedGateway(t, client, old, nil)
	seed(t, client, old, "acme", true)
	seed(t, client, old, "ghost", true)
	client.ClearActions()

	w := NewWriter(gatewayOptions(client))
	require.NoError(t, w.Sync(context.Background(), []Desired{acme(true)}))

	assert.Equal(t, []string{"delete-collection", "list", "get " + gatewaySlice, "create acme.gw-new"}, calls(client))
	kept, err := getSlice(t, client, gatewaySlice)
	require.NoError(t, err)
	assert.Equal(t, found, kept)
	for _, name := range []string{"acme.gw-old", "ghost.gw-old"} {
		_, err := getSlice(t, client, name)
		assert.True(t, apierrors.IsNotFound(err), name)
	}
}

// A slice of the node that says something else, as the one of a crashed pod
// with another address does, becomes the pod's with one update of the version
// the writer read. It is never absent.
func TestFirstSyncUpdatesTheNodesGatewaySliceInPlace(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*discoveryv1.EndpointSlice)
	}{
		{"another address", func(s *discoveryv1.EndpointSlice) { s.Endpoints[0].Addresses = []string{"10.244.1.99"} }},
		{"another owner", func(s *discoveryv1.EndpointSlice) { s.OwnerReferences[0].UID = "former-uid" }},
		{"other labels", func(s *discoveryv1.EndpointSlice) { delete(s.Labels, LabelNode) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newClient()
			o := gatewayOptions(client)
			seedGateway(t, client, o, tc.change)
			client.ClearActions()

			require.NoError(t, NewWriter(o).Sync(context.Background(), []Desired{acme(true)}))

			assert.Equal(t, []string{
				"delete-collection", "list", "get " + gatewaySlice, "update " + gatewaySlice, "create acme.gw-new",
			}, calls(client))
			got, err := getSlice(t, client, gatewaySlice)
			require.NoError(t, err)
			want := BuildGateway(o)
			want.ResourceVersion = "7" // as sent: the fake keeps it
			assert.Equal(t, want, got)
		})
	}
}

// The node's slice stays the writer's own when somebody removed or changed its
// managed-by label by hand, which makes it look like another writer's: the
// first Sync restores the label with one update and never deletes the slice,
// as a container that restarts in place would lose its flows with it.
func TestTakeOverLeavesTheNodesOwnSlice(t *testing.T) {
	restored := []string{"get " + gatewaySlice, "update " + gatewaySlice}
	for _, tc := range []struct {
		name   string
		change func(*discoveryv1.EndpointSlice)
		calls  []string // on the slice
	}{
		{"the label removed", func(s *discoveryv1.EndpointSlice) { delete(s.Labels, labelManagedBy) }, restored},
		{"the label changed", func(s *discoveryv1.EndpointSlice) { s.Labels[labelManagedBy] = "somebody" }, restored},
		{"the label kept", nil, restored[:1]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newClient()
			o := gatewayOptions(client)
			found := seedGateway(t, client, o, tc.change)
			createSlice(t, client, foreignSlice("main-wireguard-abcde", "main-wireguard", [2]string{"worker-1", "10.244.1.7"}))
			client.ClearActions()

			require.NoError(t, NewWriter(o).Sync(context.Background(), []Desired{acme(true)}))

			want := append([]string{"delete-collection", "list", "delete main-wireguard-abcde"}, tc.calls...)
			assert.Equal(t, append(want, "create acme.gw-new"), calls(client))
			got, err := getSlice(t, client, gatewaySlice)
			require.NoError(t, err)
			assert.Equal(t, BuildGateway(o).Labels, got.Labels)
			assert.Equal(t, found.Endpoints, got.Endpoints)
		})
	}
}

// The slice stays as it was written while the sites come and go.
func TestGatewaySliceIsWrittenOnce(t *testing.T) {
	client := newClient()
	w := NewWriter(gatewayOptions(client))
	ctx := context.Background()
	require.NoError(t, w.Sync(ctx, nil))
	requireAddress(t, client, gatewaySlice, "10.244.1.7")

	client.ClearActions()
	require.NoError(t, w.Sync(ctx, nil))
	assert.Empty(t, calls(client), "an unchanged state makes no API call")

	require.NoError(t, w.Sync(ctx, []Desired{acme(false)}))
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	require.NoError(t, w.Sync(ctx, nil))
	assert.Equal(t, []string{"create acme.gw-new", "update acme.gw-new", "delete acme.gw-new"}, calls(client))
}

func TestResyncRestoresTheGatewaySlice(t *testing.T) {
	client := newClient()
	w := NewWriter(gatewayOptions(client))
	ctx := context.Background()
	require.NoError(t, w.Sync(ctx, nil))

	client.ClearActions()
	w.Resync()
	require.NoError(t, w.Sync(ctx, nil))
	assert.Equal(t, []string{"list"}, calls(client), "the slice is there and needs no write")

	require.NoError(t, client.DiscoveryV1().EndpointSlices(testNS).Delete(ctx, gatewaySlice, metav1.DeleteOptions{}))
	w.Resync()
	require.NoError(t, w.Sync(ctx, nil))
	requireAddress(t, client, gatewaySlice, "10.244.1.7")

	// Without its node label the list does not find the slice, but it is there.
	s, err := getSlice(t, client, gatewaySlice)
	require.NoError(t, err)
	delete(s.Labels, LabelNode)
	_, err = client.DiscoveryV1().EndpointSlices(testNS).Update(ctx, s, metav1.UpdateOptions{})
	require.NoError(t, err)
	client.ClearActions()
	w.Resync()
	require.NoError(t, w.Sync(ctx, nil))
	assert.Equal(t, []string{"list", "get " + gatewaySlice, "update " + gatewaySlice}, calls(client))
}

// The deletes by the pod's identity, the drain's own and the one of another
// pod that judged this one dead, leave the slice of the WireGuard Service.
func TestDeletesByPodLeaveTheGatewaySlice(t *testing.T) {
	client := newClient()
	o := gatewayOptions(client)
	w := NewWriter(o)
	ctx := context.Background()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))

	require.NoError(t, DeletePod(ctx, o, o.Identity))
	_, err := getSlice(t, client, "acme.gw-new")
	require.True(t, apierrors.IsNotFound(err), "the delete did not run; the test proves nothing")
	requireAddress(t, client, gatewaySlice, "10.244.1.7")

	require.NoError(t, w.DeleteAll(ctx))
	requireAddress(t, client, gatewaySlice, "10.244.1.7")
}

// The writer deletes the slice it wrote, in the version it read: the pod that
// follows on the node may write the slice between the two calls.
func TestDeleteGateway(t *testing.T) {
	client := newClient()
	w := NewWriter(gatewayOptions(client))
	ctx := context.Background()
	require.NoError(t, w.DeleteGateway(ctx), "before the first Sync there is none")
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	require.NoError(t, w.DeleteAll(ctx))
	s, err := getSlice(t, client, gatewaySlice)
	require.NoError(t, err)
	s.ResourceVersion = "8"
	_, err = client.DiscoveryV1().EndpointSlices(testNS).Update(ctx, s, metav1.UpdateOptions{})
	require.NoError(t, err)

	client.ClearActions()
	require.NoError(t, w.DeleteGateway(ctx))
	require.Equal(t, []string{"get " + gatewaySlice, "delete " + gatewaySlice}, calls(client))
	sent := client.Actions()[1].(k8stesting.DeleteAction).GetDeleteOptions().Preconditions
	require.NotNil(t, sent)
	assert.Equal(t, new("8"), sent.ResourceVersion)
	_, err = getSlice(t, client, gatewaySlice)
	assert.True(t, apierrors.IsNotFound(err))
	require.NoError(t, w.DeleteGateway(ctx), "one that is gone is no error")
}

// A pod that ends late leaves the slice of the pod that followed it on the
// node.
func TestDeleteGatewayLeavesAnotherPodsSlice(t *testing.T) {
	client := newClient()
	w := NewWriter(gatewayOptions(client))
	ctx := context.Background()
	require.NoError(t, w.Sync(ctx, nil))
	require.NoError(t, client.DiscoveryV1().EndpointSlices(testNS).Delete(ctx, gatewaySlice, metav1.DeleteOptions{}))
	theirs := seedGateway(t, client, podOptions(client, "worker-1", "gw-next", "10.244.1.8"), nil)

	client.ClearActions()
	require.NoError(t, w.DeleteGateway(ctx))
	assert.Equal(t, []string{"get " + gatewaySlice}, calls(client))
	got, err := getSlice(t, client, gatewaySlice)
	require.NoError(t, err)
	assert.Equal(t, theirs, got)
}

func TestDeleteGatewayErrors(t *testing.T) {
	refused := errors.New("api refuses")
	for _, tc := range []struct {
		name, verb string // the call that fails
		err, want  error
		log        string
	}{
		{"the slice changed since the read", "delete", apierrors.NewConflict(sliceResource, gatewaySlice, refused), nil,
			`"level":"INFO","msg":"left the endpoint slice, which another start has written"`},
		{"the slice went since the read", "delete", apierrors.NewNotFound(sliceResource, gatewaySlice), nil, ""},
		{"the delete fails", "delete", refused, refused, `"level":"WARN"`},
		{"the read fails", "get", refused, refused, `"level":"WARN"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newClient()
			o := gatewayOptions(client)
			var logs bytes.Buffer
			o.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
			w := NewWriter(o)
			require.NoError(t, w.Sync(context.Background(), nil))
			client.PrependReactor(tc.verb, "endpointslices", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, tc.err
			})

			logs.Reset()
			require.ErrorIs(t, w.DeleteGateway(context.Background()), tc.want)
			if tc.log == "" {
				assert.Empty(t, logs.String())
			} else {
				assert.Contains(t, logs.String(), tc.log)
			}
		})
	}
}

// Without a port the writer neither writes nor deletes a slice of the
// WireGuard Service, also not one that it reads with the node's other slices,
// and leaves the slices of others.
func TestNoGatewayPortNoGatewaySlice(t *testing.T) {
	client := newClient()
	foreign := foreignSlice("main-wireguard-abcde", "main-wireguard", [2]string{"worker-1", "10.244.1.7"})
	createSlice(t, client, foreign)
	o := gatewayOptions(client)
	nodes := seedGateway(t, client, o, nil)
	o.GatewayPort = 0
	w := NewWriter(o)
	ctx := context.Background()

	client.ClearActions()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	w.Resync()
	require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
	require.NoError(t, w.DeleteGateway(ctx))
	assert.Equal(t, []string{"delete-collection", "create acme.gw-new", "list"}, calls(client))
	for _, want := range []*discoveryv1.EndpointSlice{foreign, nodes} {
		got, err := getSlice(t, client, want.Name)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
}

// The control plane's slices of the WireGuard Service name the node's pod
// too, from before the Service lost its selector. The first Sync removes the
// node's endpoints from them before it writes its own slice, so no address is
// in two slices of the Service, and leaves the other nodes' endpoints.
func TestFirstSyncTakesTheNodesEndpointOver(t *testing.T) {
	client := newClient()
	shared := foreignSlice("main-wireguard-shared", "main-wireguard",
		[2]string{"worker-2", "10.244.2.5"}, [2]string{"worker-1", "10.244.1.7"}, [2]string{"worker-3", "10.244.3.5"})
	noNode := foreignSlice("main-wireguard-nonode", "main-wireguard", [2]string{"", "10.244.9.9"})
	noNode.Endpoints[0].NodeName = nil
	// Without the node's label, so only its managed-by value spares it.
	managed := foreignSlice("main-wireguard-managed", "main-wireguard", [2]string{"worker-1", "10.244.1.97"})
	managed.Labels[labelManagedBy] = ManagedBy
	untouched := []*discoveryv1.EndpointSlice{
		noNode, managed,
		foreignSlice("main-wireguard-others", "main-wireguard", [2]string{"worker-2", "10.244.2.6"}),
		foreignSlice("main-metrics-abcde", "main-metrics", [2]string{"worker-1", "10.244.1.7"}),
	}
	mine := foreignSlice("main-wireguard-mine", "main-wireguard", [2]string{"worker-1", "10.244.1.99"})
	unlabelled := foreignSlice("main-wireguard-unlabelled", "main-wireguard", [2]string{"worker-1", "10.244.1.98"})
	delete(unlabelled.Labels, labelManagedBy)
	empty := foreignSlice("main-wireguard-empty", "main-wireguard")
	for _, s := range append([]*discoveryv1.EndpointSlice{shared, mine, unlabelled, empty}, untouched...) {
		createSlice(t, client, s)
	}
	seedGateway(t, client, podOptions(client, "worker-2", "gw-2", "10.244.1.50"), nil)
	client.ClearActions()

	w := NewWriter(gatewayOptions(client))
	require.NoError(t, w.Sync(context.Background(), []Desired{acme(true)}))

	got := calls(client)
	require.Len(t, got, 9)
	assert.Equal(t, []string{"delete-collection", "list"}, got[:2])
	assert.ElementsMatch(t, []string{
		"update main-wireguard-shared", "delete main-wireguard-mine", "delete main-wireguard-unlabelled",
		"delete main-wireguard-empty",
	}, got[2:6])
	assert.Equal(t, []string{"get " + gatewaySlice, "create " + gatewaySlice, "create acme.gw-new"}, got[6:])

	left, err := getSlice(t, client, shared.Name)
	require.NoError(t, err)
	want := shared.DeepCopy()
	want.Endpoints = []discoveryv1.Endpoint{shared.Endpoints[0], shared.Endpoints[2]}
	assert.Equal(t, want, left, "only the node's endpoint is gone")
	for _, s := range []*discoveryv1.EndpointSlice{mine, unlabelled, empty} {
		_, err := getSlice(t, client, s.Name)
		assert.True(t, apierrors.IsNotFound(err), s.Name)
	}
	for _, s := range untouched {
		got, err := getSlice(t, client, s.Name)
		require.NoError(t, err, s.Name)
		assert.Equal(t, s, got)
	}
	requireAddress(t, client, "main-wireguard.worker-2", "10.244.1.50")
}

// While a step before the first write fails, the writer writes nothing, and
// the next Sync starts over. A Conflict on the slice of another writer is such
// a failure: the slice changed since the writer read it.
func TestFailedTakeOverWritesNothing(t *testing.T) {
	conflict := apierrors.NewConflict(sliceResource, "main-wireguard-abcde", errors.New("the object was modified"))
	shared := [][2]string{{"worker-1", "10.244.1.7"}, {"worker-2", "10.244.2.5"}}
	for _, tc := range []struct {
		name      string
		verb      string // the call that fails
		err       error
		endpoints [][2]string // of the other writer's slice
		failed    []string    // the calls of the Sync that fails
		retried   []string    // the calls of the next one
	}{
		{"the delete of the node's slices", "delete-collection", errors.New("api refuses"), shared,
			[]string{"delete-collection"},
			[]string{"delete-collection", "list", "update main-wireguard-abcde"}},
		{"the list", "list", errors.New("api refuses"), shared,
			[]string{"delete-collection", "list"},
			[]string{"delete-collection", "list", "update main-wireguard-abcde"}},
		{"the update", "update", conflict, shared,
			[]string{"delete-collection", "list", "update main-wireguard-abcde"},
			[]string{"delete-collection", "list", "update main-wireguard-abcde"}},
		{"the delete", "delete", conflict, shared[:1],
			[]string{"delete-collection", "list", "delete main-wireguard-abcde"},
			[]string{"delete-collection", "list", "delete main-wireguard-abcde"}},
		{"the read of the node's slice", "get", errors.New("api refuses"), nil,
			[]string{"delete-collection", "list", "delete main-wireguard-abcde", "get " + gatewaySlice},
			[]string{"delete-collection", "list"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newClient()
			createSlice(t, client, foreignSlice("main-wireguard-abcde", "main-wireguard", tc.endpoints...))
			failing := true
			client.PrependReactor(tc.verb, "endpointslices", func(k8stesting.Action) (bool, runtime.Object, error) {
				return failing, nil, tc.err
			})
			w := NewWriter(gatewayOptions(client))
			ctx := context.Background()

			client.ClearActions()
			require.ErrorIs(t, w.Sync(ctx, []Desired{acme(true)}), tc.err)
			assert.Equal(t, tc.failed, calls(client))

			failing = false
			client.ClearActions()
			require.NoError(t, w.Sync(ctx, []Desired{acme(true)}))
			assert.Equal(t, append(tc.retried, "get "+gatewaySlice, "create "+gatewaySlice, "create acme.gw-new"),
				calls(client))
		})
	}
}

// The log says what became of another writer's slice: a slice without an
// endpoint is deleted, and nothing is taken over from it.
func TestTakeOverLogsWhatItDid(t *testing.T) {
	const (
		tookOver = "took over the node's endpoint from another writer's endpoint slice"
		deleted  = "deleted another writer's endpoint slice, which had no endpoint"
	)
	for _, tc := range []struct {
		name      string
		endpoints [][2]string
		gone      bool // when the writer changes it
		want      []string
	}{
		{"the node's endpoint beside another's", [][2]string{{"worker-1", "10.244.1.7"}, {"worker-2", "10.244.2.5"}},
			false, []string{tookOver}},
		{"the node's endpoint alone", [][2]string{{"worker-1", "10.244.1.7"}}, false, []string{tookOver}},
		{"no endpoint", nil, false, []string{deleted}},
		{"no endpoint, and gone", nil, true, nil},
		{"another node's endpoint", [][2]string{{"worker-2", "10.244.2.5"}}, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newClient()
			createSlice(t, client, foreignSlice("main-wireguard-abcde", "main-wireguard", tc.endpoints...))
			client.PrependReactor("delete", "endpointslices", func(k8stesting.Action) (bool, runtime.Object, error) {
				return tc.gone, nil, apierrors.NewNotFound(sliceResource, "main-wireguard-abcde")
			})
			var logs bytes.Buffer
			o := gatewayOptions(client)
			o.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
			require.NoError(t, NewWriter(o).Sync(context.Background(), nil))

			var got []string
			for line := range strings.Lines(logs.String()) {
				var fields struct{ Msg, Slice string }
				require.NoError(t, json.Unmarshal([]byte(line), &fields))
				if fields.Slice == "main-wireguard-abcde" {
					got = append(got, fields.Msg)
				}
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

// The delete of another writer's slice names the version the writer read: an
// endpoint of another node that was added since must not go with it.
func TestTakeOverDeletesTheVersionItRead(t *testing.T) {
	client := newClient()
	createSlice(t, client, foreignSlice("main-wireguard-abcde", "main-wireguard", [2]string{"worker-1", "10.244.1.7"}))
	client.ClearActions()
	require.NoError(t, NewWriter(gatewayOptions(client)).Sync(context.Background(), nil))

	for _, a := range client.Actions() {
		if d, ok := a.(k8stesting.DeleteAction); ok {
			require.NotNil(t, d.GetDeleteOptions().Preconditions)
			assert.Equal(t, new("7"), d.GetDeleteOptions().Preconditions.ResourceVersion)
			return
		}
	}
	t.Fatal("no delete")
}

// Another writer's slice that goes between the read and the change no longer
// names the pod, which is all the writer wants of it.
func TestTakeOverOfAGoneSliceIsNoError(t *testing.T) {
	for _, tc := range []struct {
		verb      string
		endpoints [][2]string
	}{
		{"update", [][2]string{{"worker-1", "10.244.1.7"}, {"worker-2", "10.244.2.5"}}},
		{"delete", [][2]string{{"worker-1", "10.244.1.7"}}},
	} {
		t.Run(tc.verb, func(t *testing.T) {
			client := newClient()
			createSlice(t, client, foreignSlice("main-wireguard-abcde", "main-wireguard", tc.endpoints...))
			client.PrependReactor(tc.verb, "endpointslices", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewNotFound(sliceResource, "main-wireguard-abcde")
			})
			require.NoError(t, NewWriter(gatewayOptions(client)).Sync(context.Background(), nil))
			requireAddress(t, client, gatewaySlice, "10.244.1.7")
		})
	}
}
