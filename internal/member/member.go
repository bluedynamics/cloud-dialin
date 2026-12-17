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

// Package member keeps one coordination Lease per gateway pod and judges, from
// the Leases of the other pods, which members are dead.
package member

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	// AnnotationNode names the node a member Lease belongs to.
	AnnotationNode = "dialin.bluedynamics.eu/node"

	gatewayLabel  = "dialin.bluedynamics.eu/gateway"
	managedByKey  = "app.kubernetes.io/managed-by"
	managedByName = "cloud-dialin"

	defaultDuration = 10 * time.Second
	maxNameLength   = 253
	hashLength      = 10
)

// LeaseName returns the member Lease name for a gateway and node. A name above
// 253 characters is cut and ends in a hash of the full name, so two long node
// names that differ late stay distinct.
func LeaseName(gateway, node string) string {
	full := gateway + "-member-" + node
	if len(full) <= maxNameLength {
		return full
	}
	sum := sha256.Sum256([]byte(full))
	suffix := "-" + hex.EncodeToString(sum[:])[:hashLength]
	cut := strings.TrimRight(full[:maxNameLength-len(suffix)], "-.")
	return cut + suffix
}

// Options configures a Membership.
type Options struct {
	Client    kubernetes.Interface
	Namespace string
	Gateway   string
	Node      string
	Identity  string        // this start of the pod: the Lease's holder
	Duration  time.Duration // 10 s when zero
	// Owner, when set, is the Lease's only owner reference: the gateway, so
	// that deleting it removes the Lease (C34). It must not block the
	// owner's deletion (K3).
	Owner  *metav1.OwnerReference
	Now    func() time.Time
	Logger *slog.Logger
}

// Membership renews the pod's own Lease and judges the other members.
type Membership struct {
	opts     Options
	observer *Observer

	mu        sync.Mutex
	lastRenew time.Time // last successful renewal; zero before the first
}

// New returns a Membership. Nothing happens until Step is called.
func New(opts Options) *Membership {
	if opts.Duration == 0 {
		opts.Duration = defaultDuration
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Membership{opts: opts, observer: NewObserver(opts.Duration)}
}

// Step renews the own Lease and then reads the gateway's Leases once. It
// attempts both even if the renewal failed. recovered is true when the renewal
// succeeded and the previous successful one lies at least half the duration
// back: other pods may have removed this pod's slices meanwhile.
func (m *Membership) Step(ctx context.Context) (recovered bool, err error) {
	now := m.opts.Now()
	renewErr := m.renew(ctx, now)
	readErr := m.read(ctx, now)

	m.mu.Lock()
	defer m.mu.Unlock()
	if renewErr == nil {
		recovered = !m.lastRenew.IsZero() && now.Sub(m.lastRenew) >= m.opts.Duration/2
		m.lastRenew = now
		if recovered {
			m.opts.Logger.Info("member lease renewed after a lapse", "node", m.opts.Node)
		}
	} else {
		m.opts.Logger.Warn("member lease renewal failed", "node", m.opts.Node, "error", renewErr)
	}
	return recovered, errors.Join(renewErr, readErr)
}

// Dead returns the members judged dead, sorted by node and holder: one entry
// per (node, holder), each at most once, also when several Leases name them.
func (m *Membership) Dead() []Member {
	return m.observer.Dead()
}

func (m *Membership) renew(ctx context.Context, now time.Time) error {
	leases := m.opts.Client.CoordinationV1().Leases(m.opts.Namespace)
	name := LeaseName(m.opts.Gateway, m.opts.Node)
	renew := metav1.NewMicroTime(now)
	seconds := int32(m.opts.Duration / time.Second)
	holder := m.opts.Identity

	lease, err := leases.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		transitions := int32(0)
		_, err = leases.Create(ctx, &coordinationv1.Lease{
			Name:            name,
			Namespace:       m.opts.Namespace,
			Labels:          map[string]string{gatewayLabel: m.opts.Gateway, managedByKey: managedByName},
			Annotations:     map[string]string{AnnotationNode: m.opts.Node},
			OwnerReferences: owners(m.opts.Owner),
			Spec: coordinationv1.LeaseSpec{
				HolderIdentity:       &holder,
				LeaseDurationSeconds: &seconds,
				AcquireTime:          &renew,
				RenewTime:            &renew,
				LeaseTransitions:     &transitions,
			},
		}, metav1.CreateOptions{})
		if err != nil {
			return fmt.Errorf("create Lease %s/%s: %w", m.opts.Namespace, name, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("get Lease %s/%s: %w", m.opts.Namespace, name, err)
	}

	if lease.Labels == nil {
		lease.Labels = map[string]string{}
	}
	lease.Labels[gatewayLabel] = m.opts.Gateway
	lease.Labels[managedByKey] = managedByName
	if lease.Annotations == nil {
		lease.Annotations = map[string]string{}
	}
	lease.Annotations[AnnotationNode] = m.opts.Node
	if m.opts.Owner != nil {
		lease.OwnerReferences = owners(m.opts.Owner)
	}
	if lease.Spec.HolderIdentity == nil || *lease.Spec.HolderIdentity != holder {
		transitions := int32(0)
		if lease.Spec.LeaseTransitions != nil {
			transitions = *lease.Spec.LeaseTransitions
		}
		transitions++
		lease.Spec.AcquireTime = &renew
		lease.Spec.LeaseTransitions = &transitions
	}
	lease.Spec.HolderIdentity = &holder
	lease.Spec.LeaseDurationSeconds = &seconds
	lease.Spec.RenewTime = &renew
	if _, err := leases.Update(ctx, lease, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update Lease %s/%s: %w", m.opts.Namespace, name, err)
	}
	return nil
}

// owners is the owner reference list of owner; nil for none.
func owners(owner *metav1.OwnerReference) []metav1.OwnerReference {
	if owner == nil {
		return nil
	}
	return []metav1.OwnerReference{*owner}
}

func (m *Membership) read(ctx context.Context, now time.Time) error {
	list, err := m.opts.Client.CoordinationV1().Leases(m.opts.Namespace).List(ctx,
		metav1.ListOptions{LabelSelector: gatewayLabel + "=" + m.opts.Gateway})
	if err != nil {
		m.opts.Logger.Warn("listing member leases failed", "error", err)
		return fmt.Errorf("list Leases in %s: %w", m.opts.Namespace, err)
	}
	own := LeaseName(m.opts.Gateway, m.opts.Node)
	others := slices.DeleteFunc(list.Items, func(l coordinationv1.Lease) bool {
		return l.Name == own || l.Annotations[AnnotationNode] == m.opts.Node
	})
	before := m.observer.Dead()
	m.observer.Observe(now, others)
	for _, mem := range m.observer.Dead() {
		if !slices.Contains(before, mem) {
			m.opts.Logger.Warn("member judged dead", "node", mem.Node, "holder", mem.Holder)
		}
	}
	return nil
}
