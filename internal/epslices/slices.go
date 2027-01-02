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

// Package epslices writes the EndpointSlices that tell a site's Service which
// gateway pods hold the site, and removes the slices of dead or leaving pods.
// It also writes the one that names a pod in the gateway's WireGuard Service.
package epslices

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	typeddiscovery "k8s.io/client-go/kubernetes/typed/discovery/v1"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
)

const (
	// LabelGateway names the gateway a slice belongs to.
	LabelGateway = "dialin.bluedynamics.eu/gateway"
	// LabelSite names the site a slice serves; the slice of the WireGuard
	// Service has none.
	LabelSite = "dialin.bluedynamics.eu/site"
	// ManagedBy is the value of the managed-by label on every slice written here.
	ManagedBy = "dialin.bluedynamics.eu"
	// GatewayPortName is the name of the port of the WireGuard Service and of
	// the port in its slices: a data plane matches the two by name.
	GatewayPortName = "wireguard"

	labelServiceName = "kubernetes.io/service-name"
	labelManagedBy   = "endpointslice.kubernetes.io/managed-by"

	maxNameLength = 253
	hashLength    = 10
)

// Desired is the slice a pod wants for one site.
type Desired struct {
	Site, ServiceName string
	Ports             []sites.Port
	Ready             bool
	// SiteUID is the UID of the DialinSite; when set, the slice is owned by
	// the site, so deleting the site removes it (C34).
	SiteUID string
}

// Options configures a Writer and the helpers.
type Options struct {
	Client    kubernetes.Interface
	Namespace string
	Gateway   string
	Node      string
	Identity  string // the identity of this start of the pod, which its site slices carry in LabelPod
	Zone      string // "" when the node has no zone label
	PodIP     netip.Addr
	// GatewayPort is the UDP port of the pod's WireGuard device. With 0 the
	// writer keeps no slice of the WireGuard Service and takes nothing over.
	GatewayPort int32
	// Owner, when set, owns the slice of the WireGuard Service: the
	// DialinGateway, so that deleting it removes the slice (C34).
	Owner  *metav1.OwnerReference
	Logger *slog.Logger
}

// GatewayServiceName is the name of the gateway's WireGuard Service.
func GatewayServiceName(gateway string) string { return gateway + "-wireguard" }

// Name returns the slice name "<serviceName>.<writer>". A service name is a
// DNS-1035 label and cannot contain a dot, so two pairs never share a name.
//
// A site's slice has the identity of one start of a pod as its writer, so two
// starts of a pod on one node never share a name either, and a
// DeleteCollection that listed one start's slices cannot delete the next
// start's (K11). Such a name has at most 127 characters. The slice of the
// WireGuard Service has the node, so that the next start there finds it and
// takes it over in place. A name above 253 characters is cut and ends in a hash
// of the full name.
func Name(serviceName, writer string) string {
	full := serviceName + "." + writer
	if len(full) <= maxNameLength {
		return full
	}
	sum := sha256.Sum256([]byte(full))
	suffix := "-" + hex.EncodeToString(sum[:])[:hashLength]
	cut := strings.TrimRight(full[:maxNameLength-len(suffix)], "-.")
	return cut + suffix
}

// Build returns the slice for one site: one IPv4 endpoint, the pod, with one
// TCP port per site port. With d.SiteUID set the site owns the slice; the
// reference does not block the site's deletion, which would need update
// permission on the site's finalizers (K3).
func Build(d Desired, o Options) *discoveryv1.EndpointSlice {
	ports := make([]discoveryv1.EndpointPort, 0, len(d.Ports))
	for _, p := range d.Ports {
		ports = append(ports, discoveryv1.EndpointPort{
			Name:     new(p.Name),
			Port:     new(int32(p.GatewayPort)),
			Protocol: new(corev1.ProtocolTCP),
		})
	}
	var owners []metav1.OwnerReference
	if d.SiteUID != "" {
		owners = []metav1.OwnerReference{{
			APIVersion: v1alpha1.GroupVersion.String(), Kind: "DialinSite", Name: d.Site, UID: types.UID(d.SiteUID),
		}}
	}
	return &discoveryv1.EndpointSlice{
		Name:            Name(d.ServiceName, o.Identity),
		Namespace:       o.Namespace,
		OwnerReferences: owners,
		Labels: map[string]string{
			labelServiceName: d.ServiceName,
			labelManagedBy:   ManagedBy,
			LabelGateway:     o.Gateway,
			LabelSite:        d.Site,
			LabelNode:        LabelValue(o.Node),
			LabelPod:         LabelValue(o.Identity),
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   []discoveryv1.Endpoint{o.endpoint(d.Ready)},
		Ports:       ports,
	}
}

// BuildGateway returns the pod's slice of the gateway's WireGuard Service: the
// pod with the device's UDP port, always ready and serving. kube-proxy deletes
// the UDP flows of an endpoint that does not serve, and with them the pod's
// tunnels, so the slice must not follow the pod's readiness. It is named by the
// node and has no LabelPod: it stays while the pod drains, when other pods
// judge the pod dead, whose node may come back with its tunnels, and when the
// next start on the node takes it over.
func BuildGateway(o Options) *discoveryv1.EndpointSlice {
	service := GatewayServiceName(o.Gateway)
	var owners []metav1.OwnerReference
	if o.Owner != nil {
		owners = []metav1.OwnerReference{*o.Owner}
	}
	return &discoveryv1.EndpointSlice{
		Name:            Name(service, o.Node),
		Namespace:       o.Namespace,
		OwnerReferences: owners,
		Labels: map[string]string{
			labelServiceName: service,
			labelManagedBy:   ManagedBy,
			LabelGateway:     o.Gateway,
			LabelNode:        LabelValue(o.Node),
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   []discoveryv1.Endpoint{o.endpoint(true)},
		Ports: []discoveryv1.EndpointPort{{
			Name:     new(GatewayPortName),
			Port:     new(o.GatewayPort),
			Protocol: new(corev1.ProtocolUDP),
		}},
	}
}

// endpoint returns the pod as an endpoint that serves when it is ready.
func (o Options) endpoint(ready bool) discoveryv1.Endpoint {
	ep := discoveryv1.Endpoint{
		Addresses: []string{o.PodIP.String()},
		NodeName:  new(o.Node),
		Conditions: discoveryv1.EndpointConditions{
			Ready:       new(ready),
			Serving:     new(ready),
			Terminating: new(false),
		},
	}
	if o.Zone != "" {
		ep.Zone = new(o.Zone)
	}
	return ep
}

// Writer keeps the pod's slices equal to what the pod holds, and its slice of
// the WireGuard Service. Sync must be called from one goroutine at a time;
// Resync may be called from any.
type Writer struct {
	opts   Options
	resync atomic.Bool

	// Only Sync, DeleteAll and DeleteGateway touch these.
	cleared    bool                                  // the node was made ready for the pod's slices once
	remembered map[string]*discoveryv1.EndpointSlice // by slice name; what the API last returned
}

// NewWriter returns a Writer. The first Sync deletes every site slice of the
// gateway labelled with this node, in one DeleteCollection, before it
// creates any: a crashed predecessor on the node may have left them. With a
// GatewayPort it then takes over the node's endpoint in the WireGuard Service
// from other writers, see takeOver, and the slice of it that an earlier start
// on the node left, see readGateway.
func NewWriter(o Options) *Writer {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &Writer{opts: o, remembered: map[string]*discoveryv1.EndpointSlice{}}
}

// Resync makes the next Sync read the API first, so a slice another pod removed
// or changed is written again.
func (w *Writer) Resync() { w.resync.Store(true) }

func (o Options) slices() typeddiscovery.EndpointSliceInterface {
	return o.Client.DiscoveryV1().EndpointSlices(o.Namespace)
}

// selector selects the gateway's managed slices whose label key has the
// label value of name.
func selector(o Options, key, name string) metav1.ListOptions {
	return metav1.ListOptions{LabelSelector: labels.Set{
		LabelGateway:   o.Gateway,
		labelManagedBy: ManagedBy,
		key:            LabelValue(name),
	}.String()}
}

// Sync makes the API match desired for this node, and the slice of the
// WireGuard Service first, when it has one. It returns the joined errors of the
// slices that failed; one failure does not stop the others. When a step before
// the first write fails it writes none, and the next Sync starts over. It
// never deletes the node's slice of the WireGuard Service.
func (w *Writer) Sync(ctx context.Context, desired []Desired) error {
	if !w.cleared {
		// The first Sync writes every slice afresh; a Resync asked for
		// before it has nothing left to do.
		w.resync.Store(false)
		if err := w.clearNode(ctx); err != nil {
			return err
		}
		if err := w.takeOver(ctx); err != nil {
			return err
		}
		if err := w.readGateway(ctx); err != nil {
			return err
		}
		w.cleared = true
	} else if w.resync.Swap(false) {
		if err := w.load(ctx); err != nil {
			w.Resync()
			return err
		}
	}
	var errs []error
	want := make(map[string]bool, len(desired)+1)
	put := func(s *discoveryv1.EndpointSlice) {
		want[s.Name] = true
		if err := w.write(ctx, s); err != nil {
			errs = append(errs, err)
		}
	}
	if w.opts.GatewayPort != 0 {
		put(BuildGateway(w.opts))
	}
	for _, d := range desired {
		put(Build(d, w.opts))
	}
	for name, old := range w.remembered {
		// A writer without a GatewayPort also meets the node's slice of the
		// WireGuard Service, among the slices load found.
		if _, ofSite := old.Labels[LabelSite]; want[name] || !ofSite {
			continue
		}
		if err := w.remove(ctx, old); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// clearNode deletes every slice of the gateway labelled with this node and with
// a site, in one call, and starts with nothing remembered. The node's slice of
// the WireGuard Service has no site and stays: were it away until the pod's
// first write, kube-proxy could delete the flows of the remotes that reach a
// container restarted in place at its old address.
func (w *Writer) clearNode(ctx context.Context) error {
	ofSites := selector(w.opts, LabelNode, w.opts.Node)
	ofSites.LabelSelector += "," + LabelSite
	if err := w.opts.slices().DeleteCollection(ctx, metav1.DeleteOptions{}, ofSites); err != nil {
		w.opts.Logger.Warn("delete the node's site endpoint slices failed", "node", w.opts.Node, "error", err)
		return err
	}
	w.remembered = map[string]*discoveryv1.EndpointSlice{}
	w.opts.Logger.Info("deleted the node's site endpoint slices before writing its own", "node", w.opts.Node)
	return nil
}

// takeOver removes the node's endpoints from the slices of the WireGuard
// Service that another writer manages, and deletes such a slice when it has no
// endpoint left. The control plane wrote them while the Service had a selector,
// and leaves them when the selector goes. No pod address may be in two slices
// of one Service: a data plane drops the address when one of them goes, or
// takes its conditions from either. The slice with the node's own name is no
// other writer's, whatever its managed-by label says: it stays, and the write
// that follows restores the label.
func (w *Writer) takeOver(ctx context.Context) error {
	if w.opts.GatewayPort == 0 {
		return nil
	}
	service, own := GatewayServiceName(w.opts.Gateway), BuildGateway(w.opts).Name
	log := w.opts.Logger.With("service", service, "node", w.opts.Node)
	list, err := w.opts.slices().List(ctx, metav1.ListOptions{
		LabelSelector: labelServiceName + "=" + service + "," + labelManagedBy + "!=" + ManagedBy,
	})
	if err != nil {
		log.Warn("list the endpoint slices of other writers failed", "error", err)
		return err
	}
	for i := range list.Items {
		s := &list.Items[i]
		if s.Name == own {
			continue
		}
		changed, err := w.removeNode(ctx, s)
		if err != nil {
			log.Warn("take over the node's endpoint failed", "slice", s.Name, "error", err)
			return err
		}
		switch {
		case !changed:
		case len(s.Endpoints) == 0:
			log.Info("deleted another writer's endpoint slice, which had no endpoint", "slice", s.Name)
		default:
			log.Info("took over the node's endpoint from another writer's endpoint slice", "slice", s.Name)
		}
	}
	return nil
}

// removeNode removes the node's endpoints from s, which another writer
// manages, or deletes s when it has no endpoint left, and reports whether it
// did one of the two. Both calls fail with a Conflict when s has changed since
// it was read: an endpoint of another node must not go with it, as nobody would
// write it again. A slice that is gone is no error.
func (w *Writer) removeNode(ctx context.Context, s *discoveryv1.EndpointSlice) (bool, error) {
	left := slices.DeleteFunc(slices.Clone(s.Endpoints), func(e discoveryv1.Endpoint) bool {
		return e.NodeName != nil && *e.NodeName == w.opts.Node
	})
	var err error
	switch {
	case len(left) == 0:
		err = w.opts.slices().Delete(ctx, s.Name, metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{ResourceVersion: &s.ResourceVersion},
		})
	case len(left) < len(s.Endpoints):
		s.Endpoints = left
		_, err = w.opts.slices().Update(ctx, s, metav1.UpdateOptions{})
	default:
		return false, nil
	}
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

// readGateway reads the node's slice of the WireGuard Service by its name and
// remembers it, so that the next write leaves it when it says what the pod
// would write, and updates it in place when it does not. There may be none.
func (w *Writer) readGateway(ctx context.Context) error {
	if w.opts.GatewayPort == 0 {
		return nil
	}
	own := BuildGateway(w.opts)
	s, err := w.opts.slices().Get(ctx, own.Name, metav1.GetOptions{})
	switch {
	case err == nil:
		w.remembered[s.Name] = s
	case !apierrors.IsNotFound(err):
		w.sliceLog(own).Warn("read endpoint slice failed", "error", err)
		return err
	}
	return nil
}

// load replaces the remembered state with the slices the API holds for this
// node, so that the next writes update or delete them.
func (w *Writer) load(ctx context.Context) error {
	list, err := w.opts.slices().List(ctx, selector(w.opts, LabelNode, w.opts.Node))
	if err != nil {
		w.opts.Logger.Warn("list endpoint slices failed", "node", w.opts.Node, "error", err)
		return err
	}
	w.remembered = make(map[string]*discoveryv1.EndpointSlice, len(list.Items))
	for i := range list.Items {
		w.remembered[list.Items[i].Name] = &list.Items[i]
	}
	if _, ok := w.remembered[BuildGateway(w.opts).Name]; !ok {
		// Gone, or without the labels that the list selects by.
		return w.readGateway(ctx)
	}
	return nil
}

func sameContent(a, b *discoveryv1.EndpointSlice) bool {
	return equality.Semantic.DeepEqual(a.Labels, b.Labels) &&
		equality.Semantic.DeepEqual(a.OwnerReferences, b.OwnerReferences) &&
		a.AddressType == b.AddressType &&
		equality.Semantic.DeepEqual(a.Endpoints, b.Endpoints) &&
		equality.Semantic.DeepEqual(a.Ports, b.Ports)
}

// sliceLog returns the logger for the calls on s, with its site, or its
// Service when it has no site, and the node.
func (w *Writer) sliceLog(s *discoveryv1.EndpointSlice) *slog.Logger {
	if site, ok := s.Labels[LabelSite]; ok {
		return w.opts.Logger.With("site", site, "node", w.opts.Node)
	}
	return w.opts.Logger.With("service", s.Labels[labelServiceName], "node", w.opts.Node)
}

func (w *Writer) write(ctx context.Context, s *discoveryv1.EndpointSlice) error {
	log := w.sliceLog(s)
	old, ok := w.remembered[s.Name]
	if ok && sameContent(old, s) {
		return nil
	}
	if ok {
		s.ResourceVersion = old.ResourceVersion
		got, err := w.opts.slices().Update(ctx, s, metav1.UpdateOptions{})
		switch {
		case err == nil:
			w.remembered[s.Name] = got
			log.Debug("updated endpoint slice")
			return nil
		case apierrors.IsNotFound(err):
			s.ResourceVersion = ""
		case apierrors.IsConflict(err):
			w.Resync()
			log.Warn("update endpoint slice failed", "error", err)
			return err
		default:
			log.Warn("update endpoint slice failed", "error", err)
			return err
		}
	}
	got, err := w.opts.slices().Create(ctx, s, metav1.CreateOptions{})
	if err != nil {
		if apierrors.IsAlreadyExists(err) {
			w.Resync()
		}
		log.Warn("create endpoint slice failed", "error", err)
		return err
	}
	w.remembered[s.Name] = got
	log.Info("created endpoint slice")
	return nil
}

// remove deletes the slice with the name of s. A slice that is already gone
// is not an error, and is not logged as deleted.
func (w *Writer) remove(ctx context.Context, s *discoveryv1.EndpointSlice) error {
	err := w.opts.slices().Delete(ctx, s.Name, metav1.DeleteOptions{})
	switch {
	case err == nil:
		w.sliceLog(s).Info("deleted endpoint slice")
	case !apierrors.IsNotFound(err):
		w.sliceLog(s).Warn("delete endpoint slice failed", "error", err)
		return err
	}
	delete(w.remembered, s.Name)
	return nil
}

// DeleteAll deletes the slices of this pod's sites, in one DeleteCollection,
// and forgets what the Writer remembered; the drain calls it. It leaves the
// slice of the WireGuard Service, which has no LabelPod, for DeleteGateway.
func (w *Writer) DeleteAll(ctx context.Context) error {
	err := DeletePod(ctx, w.opts, w.opts.Identity)
	w.remembered = map[string]*discoveryv1.EndpointSlice{}
	w.cleared = false
	return err
}

// DeleteGateway deletes the node's slice of the WireGuard Service while it
// names this pod's address. The drain calls it last, when the tunnels have
// served their last connection. A pod that ends late must not delete the slice
// of the pod that followed it on the node, so the delete names the version that
// was read. A slice that is gone or another pod's is no error.
func (w *Writer) DeleteGateway(ctx context.Context) error {
	if w.opts.GatewayPort == 0 {
		return nil
	}
	own := BuildGateway(w.opts)
	log := w.sliceLog(own)
	s, err := w.opts.slices().Get(ctx, own.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		log.Warn("read endpoint slice failed", "error", err)
		return err
	}
	if !slices.ContainsFunc(s.Endpoints, func(e discoveryv1.Endpoint) bool {
		return slices.Contains(e.Addresses, w.opts.PodIP.String())
	}) {
		log.Info("left the endpoint slice, which does not name this pod")
		return nil
	}
	err = w.opts.slices().Delete(ctx, s.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{ResourceVersion: &s.ResourceVersion},
	})
	switch {
	case err == nil:
		log.Info("deleted endpoint slice")
	case apierrors.IsConflict(err):
		log.Info("left the endpoint slice, which another start has written")
	case !apierrors.IsNotFound(err):
		log.Warn("delete endpoint slice failed", "error", err)
		return err
	}
	delete(w.remembered, s.Name)
	return nil
}

// DeletePod deletes the gateway's slices labelled with pod, in one DeleteCollection.
// Of o it uses Client, Namespace and Gateway. pod is the identity of one start
// of a pod; each start, also a container restart in place, has a new one, so
// the call never hits the slices of a later start on the node.
func DeletePod(ctx context.Context, o Options, pod string) error {
	return o.slices().DeleteCollection(ctx, metav1.DeleteOptions{}, selector(o, LabelPod, pod))
}
