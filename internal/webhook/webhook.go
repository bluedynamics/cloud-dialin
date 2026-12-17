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

// Package webhook has the validating admission webhooks of DialinGateway and
// DialinSite. They call internal/validate for the rules, and for a site add
// those that need other objects: the gateway, the other sites of the gateway
// and the Services of the namespace. Deletes are not checked, and neither is
// an update of an object that is being deleted.
package webhook

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/validate"
)

// The match condition skips an object that is being deleted (see deleting)
// at the API server already, so a webhook that is down does not block the
// deletion either.
// +kubebuilder:webhook:path=/validate-dialin-bluedynamics-eu-v1alpha1-dialingateway,mutating=false,failurePolicy=fail,sideEffects=None,groups=dialin.bluedynamics.eu,resources=dialingateways,verbs=create;update,versions=v1alpha1,name=vdialingateway-v1alpha1.kb.io,admissionReviewVersions=v1,timeoutSeconds=10,patch=`{"matchConditions":[{"name":"not-deleting","expression":"!has(object.metadata.deletionTimestamp)"}]}`
// +kubebuilder:webhook:path=/validate-dialin-bluedynamics-eu-v1alpha1-dialinsite,mutating=false,failurePolicy=fail,sideEffects=None,groups=dialin.bluedynamics.eu,resources=dialinsites,verbs=create;update,versions=v1alpha1,name=vdialinsite-v1alpha1.kb.io,admissionReviewVersions=v1,timeoutSeconds=10,patch=`{"matchConditions":[{"name":"not-deleting","expression":"!has(object.metadata.deletionTimestamp)"}]}`

// Setup registers the validators of both kinds with the manager's webhook
// server. The site validator reads through the manager's API reader, not its
// cache: a conflict check on a stale cache would let two sites that are
// created together both pass.
func Setup(mgr ctrl.Manager) error {
	if err := ctrl.NewWebhookManagedBy(mgr, &v1alpha1.DialinGateway{}).
		WithValidator(&GatewayValidator{}).Complete(); err != nil {
		return fmt.Errorf("register the DialinGateway webhook: %w", err)
	}
	if err := ctrl.NewWebhookManagedBy(mgr, &v1alpha1.DialinSite{}).
		WithValidator(&SiteValidator{Client: mgr.GetAPIReader()}).Complete(); err != nil {
		return fmt.Errorf("register the DialinSite webhook: %w", err)
	}
	return nil
}

// GatewayValidator validates a DialinGateway on create and update.
type GatewayValidator struct{}

var _ admission.Validator[*v1alpha1.DialinGateway] = &GatewayValidator{}

// ValidateCreate implements admission.Validator.
func (v *GatewayValidator) ValidateCreate(_ context.Context, gw *v1alpha1.DialinGateway) (admission.Warnings, error) {
	return nil, invalid("DialinGateway", gw.Name, validate.Gateway(gw))
}

// ValidateUpdate implements admission.Validator. Besides the rules of a
// create, it refuses a change of an immutable field. It lets an object that
// is being deleted through; see deleting.
func (v *GatewayValidator) ValidateUpdate(_ context.Context, old, gw *v1alpha1.DialinGateway) (admission.Warnings, error) {
	if deleting(gw) {
		return nil, nil
	}
	return nil, invalid("DialinGateway", gw.Name, append(validate.Gateway(gw), validate.GatewayUpdate(old, gw)...))
}

// ValidateDelete implements admission.Validator; a delete is never refused.
func (v *GatewayValidator) ValidateDelete(context.Context, *v1alpha1.DialinGateway) (admission.Warnings, error) {
	return nil, nil
}

// SiteValidator validates a DialinSite on create and update against its
// gateway, the other sites of the gateway and the Services of the namespace.
type SiteValidator struct {
	Client client.Reader
}

var _ admission.Validator[*v1alpha1.DialinSite] = &SiteValidator{}

// ValidateCreate implements admission.Validator.
func (v *SiteValidator) ValidateCreate(ctx context.Context, site *v1alpha1.DialinSite) (admission.Warnings, error) {
	return v.validate(ctx, site)
}

// ValidateUpdate implements admission.Validator. It lets an object that is
// being deleted through; see deleting.
func (v *SiteValidator) ValidateUpdate(ctx context.Context, _, site *v1alpha1.DialinSite) (admission.Warnings, error) {
	if deleting(site) {
		return nil, nil
	}
	return v.validate(ctx, site)
}

// ValidateDelete implements admission.Validator; a delete is never refused.
func (v *SiteValidator) ValidateDelete(context.Context, *v1alpha1.DialinSite) (admission.Warnings, error) {
	return nil, nil
}

func (v *SiteValidator) validate(ctx context.Context, site *v1alpha1.DialinSite) (admission.Warnings, error) {
	var warnings admission.Warnings
	gw := &v1alpha1.DialinGateway{}
	err := v.Client.Get(ctx, client.ObjectKey{Namespace: site.Namespace, Name: site.Spec.GatewayRef.Name}, gw)
	switch {
	case apierrors.IsNotFound(err):
		// Creation order must not matter: the controller accepts the site once
		// the gateway exists.
		gw = nil
		warnings = append(warnings, fmt.Sprintf("gateway %q does not exist; the site is accepted once it does",
			site.Spec.GatewayRef.Name))
	case err != nil:
		return nil, fmt.Errorf("get gateway %q: %w", site.Spec.GatewayRef.Name, err)
	}
	errs := validate.Site(site, gw)

	var sites v1alpha1.DialinSiteList
	if err := v.Client.List(ctx, &sites, client.InNamespace(site.Namespace)); err != nil {
		return nil, fmt.Errorf("list sites: %w", err)
	}
	errs = append(errs, validate.Conflicts(site, sites.Items)...)

	svcErr, err := v.foreignService(ctx, site)
	if err != nil {
		return nil, err
	}
	if svcErr != nil {
		errs = append(errs, svcErr)
	}
	return warnings, invalid("DialinSite", site.Name, errs)
}

// foreignService returns an error when a Service of the site's Service name
// exists that the site does not control: the controller would take it over.
func (v *SiteValidator) foreignService(ctx context.Context, site *v1alpha1.DialinSite) (*field.Error, error) {
	name := validate.ServiceName(site)
	svc := &corev1.Service{}
	if err := v.Client.Get(ctx, client.ObjectKey{Namespace: site.Namespace, Name: name}, svc); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get Service %q: %w", name, err)
	}
	if ownedBySite(svc, site) {
		return nil, nil
	}
	return field.Invalid(field.NewPath("spec", "service", "name"), name,
		fmt.Sprintf("Service %q exists and is not controlled by this site", name)), nil
}

// ownedBySite reports whether the controller owner of svc is a DialinSite of
// the site's name.
func ownedBySite(svc *corev1.Service, site *v1alpha1.DialinSite) bool {
	owner := metav1.GetControllerOf(svc)
	return owner != nil && owner.Kind == "DialinSite" && owner.Name == site.Name &&
		owner.APIVersion == v1alpha1.GroupVersion.String()
}

// deleting reports whether obj is being deleted. Its updates are not
// checked: removing the last finalizer is an update, and an object stored
// from before, which the current rules refuse, must still finish its
// deletion, as a foreground deletion such as ArgoCD's waits for it.
func deleting(obj client.Object) bool {
	return obj.GetDeletionTimestamp() != nil
}

// invalid wraps errs into the API server's Invalid error, or returns nil.
func invalid(kind, name string, errs field.ErrorList) error {
	if len(errs) == 0 {
		return nil
	}
	return apierrors.NewInvalid(v1alpha1.GroupVersion.WithKind(kind).GroupKind(), name, errs)
}
