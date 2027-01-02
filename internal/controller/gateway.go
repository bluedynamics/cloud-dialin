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

// Package controller holds the reconcilers of the dialin API.
package controller

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/member"
	"github.com/bluedynamics/cloud-dialin/internal/render"
	"github.com/bluedynamics/cloud-dialin/internal/validate"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// keyRetryInterval is how often a gateway without a valid key reads its key
// Secret again. Secrets are not watched: that would cache every Secret of
// the cluster.
const keyRetryInterval = 10 * time.Second

// MemberView tells which members of a gateway are alive.
type MemberView interface {
	Alive(namespace, gateway, node string) bool
}

// memberChanges tells when a gateway's members turn alive or dead. Members
// has it next to MemberView.
type memberChanges interface {
	Changes() <-chan event.GenericEvent
}

// memberObservation tells whether a MemberView has judged a gateway's
// members yet. Members has it next to MemberView.
type memberObservation interface {
	Observed(namespace, gateway string) bool
}

// memberAlive returns how a reconciler judges the members of gw. Once view
// has observed them it asks view. Before that, as after a start or a leader
// change, view knows nothing of them, and they count as alive as gw's stored
// endpoints say: so the reconcilers write what the status already says
// instead of reporting every member down and every site unavailable, and the
// first pass, sent on Changes, makes them run again. A nil view counts no
// member alive.
func memberAlive(view MemberView, gw *v1alpha1.DialinGateway) func(node string) bool {
	if view == nil {
		return func(string) bool { return false }
	}
	if o, ok := view.(memberObservation); ok && !o.Observed(gw.Namespace, gw.Name) {
		return sets.New(nodesWithReady(gw.Status.Endpoints, true)...).Has
	}
	return func(node string) bool { return view.Alive(gw.Namespace, gw.Name, node) }
}

// GatewayReconciler creates each DialinGateway's key Secret, RBAC, UDP
// Service and DaemonSet, and writes its status.
type GatewayReconciler struct {
	Client   client.Client
	Reader   client.Reader // uncached, for key Secrets and the WireGuard Services' Endpoints objects
	Scheme   *runtime.Scheme
	Image    string
	Members  MemberView           // nil: no member counts as alive; see memberAlive
	Recorder events.EventRecorder // nil: no Events
}

// The controller holds every permission the gateway's Role grants (K2).
// +kubebuilder:rbac:groups=dialin.bluedynamics.eu,resources=dialingateways,verbs=get;list;watch
// +kubebuilder:rbac:groups=dialin.bluedynamics.eu,resources=dialingateways/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=dialin.bluedynamics.eu,resources=dialingateways/finalizers,verbs=update
// +kubebuilder:rbac:groups=dialin.bluedynamics.eu,resources=dialinsites,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;create;update
// +kubebuilder:rbac:groups="",resources=serviceaccounts;services,verbs=get;list;watch;create;update
// +kubebuilder:rbac:groups="",resources=endpoints,verbs=get
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;create;update
// +kubebuilder:rbac:groups=apps,resources=daemonsets,verbs=get;list;watch;create;update
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings,verbs=get;list;watch;create;update
// +kubebuilder:rbac:groups=discovery.k8s.io,resources=endpointslices,verbs=get;list;create;update;delete;deletecollection
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get;list;create;update
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// SetupWithManager registers the reconciler with mgr. It watches the
// gateways, the objects they own, the Nodes and the sites, and, when Members
// also has memberChanges, the members that turn alive or dead.
func (r *GatewayReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr)
	if mc, ok := r.Members.(memberChanges); ok {
		b = b.WatchesRawSource(source.Channel(mc.Changes(), &handler.EnqueueRequestForObject{}))
	}
	return b.
		For(&v1alpha1.DialinGateway{}).
		Owns(&appsv1.DaemonSet{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.ServiceAccount{}).
		Owns(&rbacv1.Role{}).
		Owns(&rbacv1.RoleBinding{}).
		// The handler maps an update's old and new Node, so a node that
		// stops matching a gateway leaves its endpoints as well.
		Watches(&corev1.Node{}, handler.EnqueueRequestsFromMapFunc(r.gatewaysOfNode)).
		Watches(&v1alpha1.DialinSite{}, handler.EnqueueRequestsFromMapFunc(gatewayOfSite),
			builder.WithPredicates(acceptanceChanged)).
		Named("dialingateway").
		Complete(r)
}

// acceptanceChanged passes the site events that can change a gateway's
// count of accepted sites, and not the frequent writes of a site's peers.
var acceptanceChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		old, okOld := e.ObjectOld.(*v1alpha1.DialinSite)
		site, okNew := e.ObjectNew.(*v1alpha1.DialinSite)
		return !okOld || !okNew || old.Spec.GatewayRef != site.Spec.GatewayRef ||
			meta.IsStatusConditionTrue(old.Status.Conditions, v1alpha1.ConditionAccepted) !=
				meta.IsStatusConditionTrue(site.Status.Conditions, v1alpha1.ConditionAccepted)
	},
}

// gatewaysOfNode returns a request for every gateway whose nodeSelector
// matches node.
func (r *GatewayReconciler) gatewaysOfNode(ctx context.Context, node client.Object) []reconcile.Request {
	var list v1alpha1.DialinGatewayList
	if err := r.Client.List(ctx, &list); err != nil {
		logf.FromContext(ctx).Error(err, "list gateways for a node", "node", node.GetName())
		return nil
	}
	var reqs []reconcile.Request
	for _, gw := range list.Items {
		if labels.SelectorFromSet(gw.Spec.NodeSelector).Matches(labels.Set(node.GetLabels())) {
			reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&gw)})
		}
	}
	return reqs
}

// Reconcile brings one gateway's objects and status up to date:
//  1. It checks the spec with validate.Gateway; an invalid spec gives
//     Ready=False (InvalidSpec) and changes no object.
//  2. It reads the referenced key Secret, or generates <gateway>-key when
//     that does not exist. Without a valid key it sets KeyReady=False and
//     Ready=False (KeyNotReady), creates no DaemonSet and retries.
//  3. It creates or updates the UDP Service, ServiceAccount, Role,
//     RoleBinding and DaemonSet, all controlled by the gateway. While the
//     Service of an earlier version has to keep its selector, it updates
//     only the Service and comes back, see applyWireGuardService.
//  4. It writes the public key, the endpoints, KeyReady, Ready and
//     Degraded.
//
// In every case it counts the accepted sites into status.sites, and emits an
// Event for each condition the status write changed.
func (r *GatewayReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var gw v1alpha1.DialinGateway
	if err := r.Client.Get(ctx, req.NamespacedName, &gw); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !gw.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	ctx = logf.IntoContext(ctx, logf.FromContext(ctx).WithValues("gateway", gw.Name, "namespace", gw.Namespace))
	before := gw.DeepCopy()
	result, err := r.reconcile(ctx, &gw)
	if err != nil {
		return ctrl.Result{}, err
	}
	if gw.Status.Sites, err = r.acceptedSites(ctx, &gw); err != nil {
		return ctrl.Result{}, err
	}
	gw.Status.ObservedGeneration = gw.Generation
	if !equality.Semantic.DeepEqual(before.Status, gw.Status) {
		written, conflict, err := patchStatus(ctx, r.Client, &gw, before)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("write status: %w", err)
		}
		if conflict {
			if result.RequeueAfter == 0 || result.RequeueAfter > statusConflictRetry {
				result.RequeueAfter = statusConflictRetry
			}
		}
		if written {
			recordEvents(r.Recorder, &gw, before.Status.Conditions, gw.Status.Conditions)
		}
	}
	return result, nil
}

// patchStatus writes obj's status as a merge patch from before, which
// applies only to the version before was read at, and reports whether it
// wrote. The lock is there for the Events: a plain merge patch from a stale
// cache read also succeeds, and the Events computed against that read
// repeat changes that an earlier write already reported. With the lock, the
// conditions of before are those the write replaced. A conflict means the
// cache held an older version: it is no error but is reported, logged at
// V(1), and the caller requeues, because a site's status-only updates no
// longer bring the newer version's event. An object that is gone is dropped
// without either.
func patchStatus(ctx context.Context, c client.Client, obj, before client.Object) (written, conflict bool, err error) {
	err = c.Status().Patch(ctx, obj, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
	switch {
	case apierrors.IsConflict(err):
		logf.FromContext(ctx).V(1).Info("status write conflicted; retrying later",
			"kind", fmt.Sprintf("%T", obj), "name", obj.GetName(), "after", statusConflictRetry)
		return false, true, nil
	case apierrors.IsNotFound(err):
		return false, false, nil
	case err != nil:
		return false, false, err
	}
	return true, false, nil
}

// statusConflictRetry is how long a reconciler waits before it tries again
// after a status write met a conflict.
const statusConflictRetry = time.Second

// acceptedSites returns the number of the gateway's sites that are accepted.
func (r *GatewayReconciler) acceptedSites(ctx context.Context, gw *v1alpha1.DialinGateway) (int32, error) {
	var list v1alpha1.DialinSiteList
	if err := r.Client.List(ctx, &list, client.InNamespace(gw.Namespace)); err != nil {
		return 0, fmt.Errorf("list sites: %w", err)
	}
	var n int32
	for i := range list.Items {
		site := &list.Items[i]
		if site.Spec.GatewayRef.Name == gw.Name && meta.IsStatusConditionTrue(site.Status.Conditions, v1alpha1.ConditionAccepted) {
			n++
		}
	}
	return n, nil
}

// reconcile does the steps of Reconcile on gw and leaves the status in it.
func (r *GatewayReconciler) reconcile(ctx context.Context, gw *v1alpha1.DialinGateway) (ctrl.Result, error) {
	if errs := validate.Gateway(gw); len(errs) > 0 {
		setCondition(gw, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonInvalidSpec, errs.ToAggregate().Error())
		return ctrl.Result{}, nil
	}
	secret, key, ok, err := r.key(ctx, gw)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !ok {
		keyReady := meta.FindStatusCondition(gw.Status.Conditions, v1alpha1.ConditionKeyReady)
		setCondition(gw, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonKeyNotReady, keyReady.Message)
		return ctrl.Result{RequeueAfter: keyRetryInterval}, nil
	}

	svc, wait, err := r.applyWireGuardService(ctx, gw)
	if err != nil {
		return ctrl.Result{}, err
	}
	if wait {
		return ctrl.Result{RequeueAfter: skipMirrorRetry}, nil
	}
	var nodes corev1.NodeList
	if err := r.Client.List(ctx, &nodes, client.MatchingLabels(gw.Spec.NodeSelector)); err != nil {
		return ctrl.Result{}, fmt.Errorf("list nodes: %w", err)
	}
	alive := memberAlive(r.Members, gw) // before the status takes the new endpoints
	endpoints := render.Endpoints(gw, nodes.Items, svc)
	for i := range endpoints {
		endpoints[i].Ready = alive(endpoints[i].Node)
	}
	in := render.GatewayInputs{
		Gateway:         gw,
		Image:           r.Image,
		KeySecret:       secret,
		PublicKey:       key.PublicKey().String(),
		StateConfigMaps: stateConfigMaps(gw, endpoints),
		MemberLeases:    memberLeases(gw, endpoints),
	}
	if err := r.applyPodObjects(ctx, in); err != nil {
		return ctrl.Result{}, err
	}

	gw.Status.PublicKey = in.PublicKey
	gw.Status.Endpoints = endpoints
	status, reason, message := degraded(gw, endpoints)
	setCondition(gw, v1alpha1.ConditionDegraded, status, reason, message)
	if alive := nodesWithReady(endpoints, true); len(alive) > 0 {
		setCondition(gw, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonServing,
			fmt.Sprintf("the key is ready and the members on nodes %s are alive", strings.Join(alive, ", ")))
	} else {
		setCondition(gw, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNoMemberAlive,
			"no member of the gateway is alive")
	}
	return ctrl.Result{}, nil
}

// skipMirrorRetry is how long a reconcile waits before it looks again whether
// the control plane has labelled the Endpoints object of a WireGuard Service,
// see applyWireGuardService. Endpoints are not watched: that would cache those
// of every Service of the cluster.
const skipMirrorRetry = time.Second

// applyWireGuardService creates or updates the gateway's WireGuard Service and
// returns it. The Service has no selector. One of an earlier version has, and
// loses it in two steps, because the control plane keeps an Endpoints object
// for a Service with a selector, leaves it when the selector goes, and then
// mirrors it into an EndpointSlice: that slice would name the pods a second
// time and keep their addresses when they are gone. It mirrors no object that
// has the label which the rendered Service has, and copies the Service's labels
// to the object while the selector is there. So the first step writes the
// label, and the Service keeps its selector until it has the label and no
// object lacks it, see mayBeMirrored. Until then wait is true: the DaemonSet
// must wait as well, as the pods of this version write slices of their own next
// to those that the control plane writes for a selector.
func (r *GatewayReconciler) applyWireGuardService(ctx context.Context,
	gw *v1alpha1.DialinGateway) (svc *corev1.Service, wait bool, err error) {
	want, svc := render.WireGuardService(gw), &corev1.Service{}
	if wait, err = r.mayBeMirrored(ctx, client.ObjectKeyFromObject(want)); err != nil {
		return nil, false, err
	}
	if err := r.apply(ctx, gw, want, svc, func() {
		svc.Spec.Type = want.Spec.Type
		svc.Spec.ExternalTrafficPolicy = want.Spec.ExternalTrafficPolicy
		svc.Spec.Ports = want.Spec.Ports
		if !wait {
			svc.Spec.Selector = want.Spec.Selector
			svc.Spec.PublishNotReadyAddresses = want.Spec.PublishNotReadyAddresses
		}
	}); err != nil {
		return nil, false, err
	}
	if wait {
		logf.FromContext(ctx).Info("the WireGuard Service keeps its selector, and the gateway pods their version, "+
			"until the control plane has copied the Service's label to its Endpoints object",
			"service", want.Name, "label", discoveryv1.LabelSkipMirror)
	}
	return svc, wait, nil
}

// mayBeMirrored reports whether the control plane may mirror the Endpoints
// object of a Service with a selector once the selector goes: when the object
// lacks the label, and when the Service itself lacks it, whether there is an
// object or not. The control plane may then be writing one, for a young Service
// or after somebody deleted it, and it copies no label to the object of a
// Service without a selector.
func (r *GatewayReconciler) mayBeMirrored(ctx context.Context, service client.ObjectKey) (bool, error) {
	var svc corev1.Service
	if err := r.Client.Get(ctx, service, &svc); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	if len(svc.Spec.Selector) == 0 {
		return false, nil
	}
	if svc.Labels[discoveryv1.LabelSkipMirror] != "true" {
		return true, nil
	}
	// The labels are all that counts, and the type corev1.Endpoints is
	// deprecated.
	var endpoints metav1.PartialObjectMetadata
	endpoints.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Endpoints"))
	err := r.Reader.Get(ctx, service, &endpoints)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read Endpoints %s: %w", service.Name, err)
	}
	return endpoints.Labels[discoveryv1.LabelSkipMirror] != "true", nil
}

// nodesWithReady returns the nodes of the endpoints whose ready flag, which
// says whether the node's member is alive, equals ready.
func nodesWithReady(endpoints []v1alpha1.GatewayEndpoint, ready bool) []string {
	var nodes []string
	for _, ep := range endpoints {
		if ep.Ready == ready {
			nodes = append(nodes, ep.Node)
		}
	}
	return nodes
}

// applyPodObjects creates or updates the ServiceAccount, Role, RoleBinding
// and DaemonSet of in.Gateway.
func (r *GatewayReconciler) applyPodObjects(ctx context.Context, in render.GatewayInputs) error {
	gw := in.Gateway
	if err := r.apply(ctx, gw, render.ServiceAccount(gw), &corev1.ServiceAccount{}, func() {}); err != nil {
		return err
	}
	wantRole, role := render.Role(in), &rbacv1.Role{}
	if err := r.apply(ctx, gw, wantRole, role, func() { role.Rules = wantRole.Rules }); err != nil {
		return err
	}
	wantRB, rb := render.RoleBinding(gw), &rbacv1.RoleBinding{}
	if err := r.apply(ctx, gw, wantRB, rb, func() {
		rb.Subjects = wantRB.Subjects
		rb.RoleRef = wantRB.RoleRef
	}); err != nil {
		return err
	}
	wantDS, ds := render.DaemonSet(in), &appsv1.DaemonSet{}
	return r.apply(ctx, gw, wantDS, ds, func() {
		ds.Spec.Selector = wantDS.Spec.Selector
		ds.Spec.UpdateStrategy = wantDS.Spec.UpdateStrategy
		// The template is replaced whole, which undoes changes made by hand.
		// The API server fills in the same defaults again, so an unchanged
		// template leaves the DaemonSet's generation alone. Template
		// annotations set by others, such as kubectl rollout restart's, stay;
		// the DaemonSet records which ones the controller set.
		annotations, applied := mergeApplied(ds.Spec.Template.Annotations, wantDS.Spec.Template.Annotations,
			ds.Annotations[appliedTemplateAnnotations])
		ds.Spec.Template = wantDS.Spec.Template
		ds.Spec.Template.Annotations = annotations
		ds.SetAnnotations(withRecord(ds.GetAnnotations(), appliedTemplateAnnotations, applied))
	})
}

// apply creates or updates an object of gw, with gw as its controller; see
// applier.apply.
func (r *GatewayReconciler) apply(ctx context.Context, gw *v1alpha1.DialinGateway, want, obj client.Object,
	update func()) error {
	return applier{client: r.Client, scheme: r.Scheme}.apply(ctx, gw, want, obj, update)
}

// applier creates and updates the objects a reconciler owns.
type applier struct {
	client client.Client
	scheme *runtime.Scheme
}

// apply creates want, or updates the existing object. obj is an empty
// object of want's type; it receives the existing object, update copies the
// fields the controller owns from want into it, and it ends up as the
// object the API server holds. The labels and annotations of want are set
// as setOwnedMetadata says. owner becomes the object's controller.
func (a applier) apply(ctx context.Context, owner, want, obj client.Object, update func()) error {
	obj.SetNamespace(want.GetNamespace())
	obj.SetName(want.GetName())
	op, err := controllerutil.CreateOrUpdate(ctx, a.client, obj, func() error {
		setOwnedMetadata(obj, want)
		update()
		return controllerutil.SetControllerReference(owner, obj, a.scheme)
	})
	kind := reflect.TypeOf(want).Elem().Name()
	if err != nil {
		return fmt.Errorf("apply %s %s: %w", kind, want.GetName(), err)
	}
	if op == controllerutil.OperationResultCreated {
		logf.FromContext(ctx).Info("created", "kind", kind, "name", want.GetName())
	}
	return nil
}

// The annotations that record which keys of a map the controller set, as
// sorted, comma-separated lists (a label or annotation key holds no comma).
// The next apply removes a recorded key that is no longer wanted and leaves
// every other key alone, so labels and annotations of people and other
// controllers stay.
const (
	appliedLabels              = "dialin.bluedynamics.eu/applied-labels"
	appliedAnnotations         = "dialin.bluedynamics.eu/applied-annotations"
	appliedTemplateAnnotations = "dialin.bluedynamics.eu/applied-template-annotations"
)

// setOwnedMetadata gives obj the labels and annotations of want, removes
// those the controller set before that want no longer has, keeps all others,
// and records the keys it set in obj's annotations.
func setOwnedMetadata(obj, want client.Object) {
	annotations := obj.GetAnnotations()
	objLabels, labelKeys := mergeApplied(obj.GetLabels(), want.GetLabels(), annotations[appliedLabels])
	annotations, annotationKeys := mergeApplied(annotations, want.GetAnnotations(), annotations[appliedAnnotations])
	annotations = withRecord(annotations, appliedLabels, labelKeys)
	obj.SetLabels(objLabels)
	obj.SetAnnotations(withRecord(annotations, appliedAnnotations, annotationKeys))
}

// mergeApplied returns a copy of current with the entries of want set and
// without the keys of applied, the record of the last apply, that want no
// longer has. It also returns the record of this apply: want's keys.
func mergeApplied(current, want map[string]string, applied string) (map[string]string, string) {
	out := maps.Clone(current)
	if out == nil {
		out = make(map[string]string, len(want))
	}
	for k := range strings.SplitSeq(applied, ",") {
		if _, ok := want[k]; !ok {
			delete(out, k)
		}
	}
	maps.Copy(out, want)
	if len(out) == 0 {
		out = nil
	}
	return out, strings.Join(slices.Sorted(maps.Keys(want)), ",")
}

// withRecord returns annotations with key set to record, or without key when
// record is empty.
func withRecord(annotations map[string]string, key, record string) map[string]string {
	out := maps.Clone(annotations)
	if record == "" {
		delete(out, key)
	} else {
		if out == nil {
			out = map[string]string{}
		}
		out[key] = record
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// key reads the gateway's private key and sets KeyReady. It returns the name
// of the key's Secret, and the key with ok true when the key is valid. A
// referenced Secret is never written; without a reference the key is
// generated into <gateway>-key when that Secret does not exist.
func (r *GatewayReconciler) key(ctx context.Context, gw *v1alpha1.DialinGateway) (string, wgdev.PrivateKey, bool, error) {
	var none wgdev.PrivateKey
	generated := gw.Spec.PrivateKeySecretRef == nil
	name := render.KeySecretName(gw.Name)
	if !generated {
		name = gw.Spec.PrivateKeySecretRef.Name
	}
	remembered, rerr := r.remembersGeneratedKey(ctx, gw)
	if rerr != nil {
		return name, none, false, rerr
	}
	var s corev1.Secret
	err := r.Reader.Get(ctx, types.NamespacedName{Namespace: gw.Namespace, Name: name}, &s)
	switch {
	case apierrors.IsNotFound(err) && remembered:
		// status.publicKey is the memory that a key existed: a new key would
		// break every remote's config (C47).
		setCondition(gw, v1alpha1.ConditionKeyReady, metav1.ConditionFalse, v1alpha1.ReasonGeneratedKeyMissing,
			fmt.Sprintf("Secret %s is missing. The gateway's key, public key %s, was generated into it. "+
				"Restore the Secret from a backup, or delete the gateway and create it again for a new key, "+
				"which changes every remote config.", name, gw.Status.PublicKey))
		return name, none, false, nil
	case apierrors.IsNotFound(err) && generated:
		key, err := r.generateKey(ctx, gw)
		if err != nil {
			return name, none, false, err
		}
		setKeyReady(gw, name)
		return name, key, true, nil
	case apierrors.IsNotFound(err):
		setCondition(gw, v1alpha1.ConditionKeyReady, metav1.ConditionFalse, v1alpha1.ReasonSecretNotFound,
			fmt.Sprintf("Secret %s not found", name))
		return name, none, false, nil
	case err != nil:
		return name, none, false, fmt.Errorf("read key Secret %s: %w", name, err)
	}
	data, found := s.Data[render.PrivateKeyData]
	if !found {
		setCondition(gw, v1alpha1.ConditionKeyReady, metav1.ConditionFalse, v1alpha1.ReasonInvalidKey,
			fmt.Sprintf("Secret %s has no key %s", name, render.PrivateKeyData))
		return name, none, false, nil
	}
	key, err := wgdev.ParsePrivateKey(string(data))
	if err != nil {
		// The error never contains the key.
		setCondition(gw, v1alpha1.ConditionKeyReady, metav1.ConditionFalse, v1alpha1.ReasonInvalidKey,
			fmt.Sprintf("Secret %s, key %s: %v", name, render.PrivateKeyData, err))
		return name, none, false, nil
	}
	if generated {
		return r.guardGeneratedKey(ctx, gw, &s, key, remembered)
	}
	setKeyReady(gw, name)
	return name, key, true, nil
}

// remembersGeneratedKey reports whether status.publicKey is the public key of
// a key generated into <gateway>-key: it is when the gateway's pods read that
// Secret, or when there are no pods yet. After privateKeySecretRef is removed
// the pods still name the referenced Secret, and status.publicKey is the
// referenced key's: the generated path then behaves as without a guard.
func (r *GatewayReconciler) remembersGeneratedKey(ctx context.Context, gw *v1alpha1.DialinGateway) (bool, error) {
	if gw.Spec.PrivateKeySecretRef != nil || gw.Status.PublicKey == "" {
		return false, nil
	}
	var ds appsv1.DaemonSet
	err := r.Client.Get(ctx, types.NamespacedName{Namespace: gw.Namespace, Name: render.DaemonSetName(gw.Name)}, &ds)
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read DaemonSet: %w", err)
	}
	used := render.KeySecretOf(&ds)
	return used == "" || used == render.KeySecretName(gw.Name), nil
}

// afterForeignSecret tells what follows once the garbage collector deletes a
// generated Secret that another object controls. A gateway that remembers its
// key reports the Secret missing. A gateway without one, such as a gateway
// created again while its old Secret still existed, generates a new key at
// once, which breaks every remote; its old key survives only if the Secret is
// restored before the gateway is created.
func afterForeignSecret(gw *v1alpha1.DialinGateway, remembered bool) string {
	if remembered {
		return fmt.Sprintf("If that owner was deleted, the garbage collector deletes the Secret. "+
			"Then restore the Secret with the gateway's key, public key %s, from a backup.", gw.Status.PublicKey)
	}
	return "If that owner was deleted, the garbage collector deletes the Secret, and this gateway then generates " +
		"a new key, which changes every remote config. To keep the key of the Secret, delete this gateway, " +
		"wait until the Secret is gone, restore it from a backup, and create the gateway again."
}

// guardGeneratedKey decides whether the generated Secret s, which holds key,
// is the gateway's key (C47): it is not when another object controls it or
// when its public key differs from status.publicKey. A Secret without a
// controller, restored from a backup, is adopted.
func (r *GatewayReconciler) guardGeneratedKey(ctx context.Context, gw *v1alpha1.DialinGateway, s *corev1.Secret,
	key wgdev.PrivateKey, remembered bool) (string, wgdev.PrivateKey, bool, error) {
	var none wgdev.PrivateKey
	name := s.Name
	owner := metav1.GetControllerOf(s)
	if owner != nil && owner.UID != gw.UID {
		setCondition(gw, v1alpha1.ConditionKeyReady, metav1.ConditionFalse, v1alpha1.ReasonSecretNotOwned,
			fmt.Sprintf("Secret %s is controlled by %s %s, UID %s, not by this gateway, which does not use it. %s",
				name, owner.Kind, owner.Name, owner.UID, afterForeignSecret(gw, remembered)))
		return name, none, false, nil
	}
	public := key.PublicKey().String()
	if want := gw.Status.PublicKey; remembered && want != public {
		setCondition(gw, v1alpha1.ConditionKeyReady, metav1.ConditionFalse, v1alpha1.ReasonGeneratedKeyChanged,
			fmt.Sprintf("Secret %s holds the key with public key %s, but the gateway's key has public key %s. "+
				"Restore the Secret with the key of %s, or delete the gateway and create it again for a new key, "+
				"which changes every remote config.", name, public, want, want))
		return name, none, false, nil
	}
	if owner == nil {
		if err := controllerutil.SetControllerReference(gw, s, r.Scheme); err != nil {
			return name, none, false, err
		}
		if err := r.Client.Update(ctx, s); err != nil {
			return name, none, false, fmt.Errorf("adopt key Secret %s: %w", name, err)
		}
		logf.FromContext(ctx).Info("adopted the gateway's key Secret", "secret", name, "publicKey", public)
	}
	setKeyReady(gw, name)
	return name, key, true, nil
}

func setKeyReady(gw *v1alpha1.DialinGateway, secret string) {
	setCondition(gw, v1alpha1.ConditionKeyReady, metav1.ConditionTrue, v1alpha1.ReasonKeyReady,
		fmt.Sprintf("the key is in Secret %s", secret))
}

// generateKey generates a private key into the Secret <gateway>-key.
func (r *GatewayReconciler) generateKey(ctx context.Context, gw *v1alpha1.DialinGateway) (wgdev.PrivateKey, error) {
	var none wgdev.PrivateKey
	key, err := wgdev.GeneratePrivateKey()
	if err != nil {
		return none, err
	}
	s := render.KeySecret(gw, key)
	if err := controllerutil.SetControllerReference(gw, s, r.Scheme); err != nil {
		return none, err
	}
	if err := r.Client.Create(ctx, s); err != nil {
		return none, fmt.Errorf("create key Secret %s: %w", s.Name, err)
	}
	logf.FromContext(ctx).Info("generated the gateway's key", "secret", s.Name, "publicKey", key.PublicKey().String())
	return key, nil
}

// stateConfigMaps returns the sorted names of the address-state ConfigMaps
// the gateway's pods keep: one per public address with NodePort, one per
// node behind a LoadBalancer, where all nodes share the address.
func stateConfigMaps(gw *v1alpha1.DialinGateway, endpoints []v1alpha1.GatewayEndpoint) []string {
	lb := gw.Spec.Service.Type != nil && *gw.Spec.Service.Type == corev1.ServiceTypeLoadBalancer
	names := sets.New[string]()
	for _, ep := range endpoints {
		if lb {
			names.Insert(addrstate.NodeConfigMapName(gw.Name, ep.Node))
			continue
		}
		if ap, err := netip.ParseAddrPort(ep.Address); err == nil {
			names.Insert(addrstate.ConfigMapName(gw.Name, ap.Addr()))
		}
	}
	return sets.List(names)
}

// memberLeases returns the sorted names of the member Leases of the nodes in
// endpoints, which the gateway's pods update.
func memberLeases(gw *v1alpha1.DialinGateway, endpoints []v1alpha1.GatewayEndpoint) []string {
	names := make([]string, 0, len(endpoints))
	for _, ep := range endpoints {
		names = append(names, member.LeaseName(gw.Name, ep.Node))
	}
	slices.Sort(names)
	return names
}

// degraded returns the Degraded condition for the endpoints: DuplicateAddress
// before ZoneLabelMissing before MemberDown, the message naming the nodes of
// each. MemberDown names every node whose member is not alive, also when
// none is.
func degraded(gw *v1alpha1.DialinGateway, endpoints []v1alpha1.GatewayEndpoint) (metav1.ConditionStatus, string, string) {
	shared := map[string][]string{}
	var noZone []string
	for _, ep := range endpoints {
		if ep.DuplicateAddress {
			shared[ep.Address] = append(shared[ep.Address], ep.Node)
		}
		if ep.Zone == "" {
			noZone = append(noZone, ep.Node)
		}
	}
	var reasons, problems []string
	for _, addr := range slices.Sorted(maps.Keys(shared)) {
		reasons = append(reasons, v1alpha1.ReasonDuplicateAddress)
		problems = append(problems, fmt.Sprintf("nodes %s share the address %s", strings.Join(shared[addr], ", "), addr))
	}
	if len(noZone) > 0 {
		reasons = append(reasons, v1alpha1.ReasonZoneLabelMissing)
		zoneLabel := ""
		if gw.Spec.ZoneLabel != nil {
			zoneLabel = *gw.Spec.ZoneLabel
		}
		problems = append(problems, fmt.Sprintf("nodes %s lack the zone label %s", strings.Join(noZone, ", "), zoneLabel))
	}
	if down := nodesWithReady(endpoints, false); len(down) > 0 {
		reasons = append(reasons, v1alpha1.ReasonMemberDown)
		problems = append(problems, fmt.Sprintf("the members on nodes %s are down", strings.Join(down, ", ")))
	}
	if len(reasons) == 0 {
		return metav1.ConditionFalse, v1alpha1.ReasonAsExpected, "every node has its own address and a zone"
	}
	return metav1.ConditionTrue, reasons[0], strings.Join(problems, "; ")
}

func setCondition(gw *v1alpha1.DialinGateway, typ string, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&gw.Status.Conditions, metav1.Condition{
		Type:               typ,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: gw.Generation,
	})
}
