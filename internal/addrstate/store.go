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

// Package addrstate persists, per public address, which peers a gateway pod
// held, from which endpoint and when they last handshook, so a restarted pod
// knows which endpoints to listen for.
package addrstate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
)

const (
	stateKey      = "state.json"
	gatewayLabel  = "dialin.bluedynamics.eu/gateway"
	managedByKey  = "app.kubernetes.io/managed-by"
	managedByName = "cloud-dialin"
)

// ErrInvalidState marks a stored address state that cannot be parsed. Unlike
// a failed read, loading it again reads the same content.
var ErrInvalidState = errors.New("invalid address state")

// PeerState is what a gateway knows about one peer on one address.
type PeerState struct {
	PublicKey     string    `json:"publicKey"` // base64
	Endpoint      string    `json:"endpoint"`
	LastHandshake time.Time `json:"lastHandshake"`
	// Site is the peer's site in the configuration the pod serves.
	Site string `json:"site,omitempty"`
	// Held is whether this pod holds the peer, as against listing it for a
	// takeover that has not recovered it.
	Held bool `json:"held"`
	// Ports maps each port name of the site to whether it passes through
	// this pod. It is empty for a peer the pod does not hold.
	Ports map[string]bool `json:"ports,omitempty"`
}

// State is the address state of one public address.
type State struct {
	Node  string      `json:"node"`
	Peers []PeerState `json:"peers"`
}

// Store loads and saves the address state. Load returns an error wrapping
// ErrInvalidState when the stored state cannot be parsed.
type Store interface {
	Load(ctx context.Context) (State, error)
	Save(ctx context.Context, s State) error
}

// ConfigMapName returns the ConfigMap name for a gateway and public address.
// IPv4-mapped IPv6 addresses are unmapped first. IPv6 addresses are written
// expanded with "-" for ":", so the name is a valid DNS subdomain and never
// ends in "-".
func ConfigMapName(gateway string, addr netip.Addr) string {
	addr = addr.Unmap()
	enc := addr.String()
	if addr.Is6() {
		enc = strings.ReplaceAll(addr.StringExpanded(), ":", "-")
	}
	return gateway + "-addr-" + enc
}

const (
	maxNameLength  = 253
	nameHashLength = 12
)

// NodeConfigMapName returns the name of the ConfigMap with the state of one
// node's pod: "<gateway>-node-<node>". When that is longer than a ConfigMap
// name may be, the node part is cut to fit, trailing "-" and "." are trimmed,
// and "-" and the first 12 hex digits of the SHA-256 of the node name follow,
// so two long node names with the same start give different names.
func NodeConfigMapName(gateway, node string) string {
	prefix := gateway + "-node-"
	if len(prefix)+len(node) <= maxNameLength {
		return prefix + node
	}
	sum := sha256.Sum256([]byte(node))
	room := max(maxNameLength-len(prefix)-1-nameHashLength, 0)
	cut := strings.TrimRight(node[:min(len(node), room)], "-.")
	return prefix + cut + "-" + hex.EncodeToString(sum[:])[:nameHashLength]
}

// ConfigMapStore keeps the address state in a ConfigMap.
type ConfigMapStore struct {
	Client    kubernetes.Interface
	Namespace string
	Gateway   string
	Name      string // from ConfigMapName or NodeConfigMapName
	// Owner, when set, is the ConfigMap's only owner reference: the gateway,
	// so that deleting it removes the state (C34). It must not block the
	// owner's deletion (K3).
	Owner *metav1.OwnerReference
}

var _ Store = (*ConfigMapStore)(nil)

// Discard keeps no state: Load returns an empty state and Save does nothing.
// A pod whose public address another node of the gateway shares uses it,
// since the two pods would overwrite each other's state.
var Discard Store = discard{}

type discard struct{}

func (discard) Load(context.Context) (State, error) { return State{}, nil }
func (discard) Save(context.Context, State) error   { return nil }

// Load returns the stored state. A missing ConfigMap or a missing state key is
// an empty state, not an error; unparseable content is an error wrapping
// ErrInvalidState.
func (c *ConfigMapStore) Load(ctx context.Context) (State, error) {
	cm, err := c.Client.CoreV1().ConfigMaps(c.Namespace).Get(ctx, c.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return State{}, nil
	}
	if err != nil {
		return State{}, fmt.Errorf("get ConfigMap %s/%s: %w", c.Namespace, c.Name, err)
	}
	return FromConfigMap(cm)
}

// FromConfigMap returns the state stored in cm. A missing state key is an
// empty state, not an error; unparseable content is an error wrapping
// ErrInvalidState.
func FromConfigMap(cm *corev1.ConfigMap) (State, error) {
	raw, ok := cm.Data[stateKey]
	if !ok {
		return State{}, nil
	}
	var s State
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return State{}, fmt.Errorf("parse %s in ConfigMap %s/%s: %w: %w",
			stateKey, cm.Namespace, cm.Name, ErrInvalidState, err)
	}
	return s, nil
}

// Save writes the state, creating the ConfigMap if needed. It retries on
// update conflicts and on a concurrent create between its get and create.
func (c *ConfigMapStore) Save(ctx context.Context, s State) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("encode address state: %w", err)
	}
	retriable := func(err error) bool { return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err) }
	cms := c.Client.CoreV1().ConfigMaps(c.Namespace)
	return retry.OnError(retry.DefaultRetry, retriable, func() error {
		cm, err := cms.Get(ctx, c.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = cms.Create(ctx, &corev1.ConfigMap{
				Name:            c.Name,
				Namespace:       c.Namespace,
				Labels:          map[string]string{gatewayLabel: c.Gateway, managedByKey: managedByName},
				OwnerReferences: c.owners(),
				Data:            map[string]string{stateKey: string(raw)},
			}, metav1.CreateOptions{})
			return err
		}
		if err != nil {
			return err
		}
		if cm.Labels == nil {
			cm.Labels = map[string]string{}
		}
		cm.Labels[gatewayLabel] = c.Gateway
		cm.Labels[managedByKey] = managedByName
		if c.Owner != nil {
			cm.OwnerReferences = c.owners()
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[stateKey] = string(raw)
		_, err = cms.Update(ctx, cm, metav1.UpdateOptions{})
		return err
	})
}

// owners is the owner reference list of c.Owner; nil for none.
func (c *ConfigMapStore) owners() []metav1.OwnerReference {
	if c.Owner == nil {
		return nil
	}
	return []metav1.OwnerReference{*c.Owner}
}
