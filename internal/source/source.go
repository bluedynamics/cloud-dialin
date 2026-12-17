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

// Package source gives a gateway pod what it serves from the API: the sites
// of its DialinGateway, and its node's entry in the gateway's
// status.endpoints.
package source

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
)

// Options configures a Source.
type Options struct {
	// Config reaches the API server. Its Timeout must be zero: it would cut
	// the cache's watches.
	Config *rest.Config
	// Namespace holds the gateway Gateway and its sites; Node is the node
	// the pod runs on.
	Namespace, Gateway string
	Node               string
	// Logger receives the skipped sites and ports; nil discards them.
	Logger *slog.Logger
}

// Endpoint is the pod's node's entry in the gateway's status.endpoints.
type Endpoint struct {
	Address          netip.Addr // invalid while the status has none
	Zone             string
	DuplicateAddress bool
}

// Source is a controller-runtime cache of the namespace's DialinSites and,
// by the field selector metadata.name (K1), of the one DialinGateway. The
// gateway pods' Role allows a list and a watch of the gateway only with that
// selector.
type Source struct {
	opts  Options
	log   *slog.Logger
	cache cache.Cache

	mu      sync.Mutex
	changed []chan struct{} // one per Changed call
	skipped map[Skip]bool   // the skips Sites logged last
	last    sites.Config    // what Sites returned last
}

// New returns a Source. It registers the cache's informers, which looks up
// the API's resources; nothing is listed until Start.
func New(opts Options) (*Source, error) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	c, err := cache.New(opts.Config, cache.Options{
		Scheme:            scheme,
		DefaultNamespaces: map[string]cache.Config{opts.Namespace: {}},
		ByObject: map[client.Object]cache.ByObject{
			&v1alpha1.DialinGateway{}: {Field: fields.OneTermEqualSelector("metadata.name", opts.Gateway)},
		},
		// A read of another type must fail rather than start an informer
		// the Role does not allow.
		ReaderFailOnMissingInformer: true,
	})
	if err != nil {
		return nil, fmt.Errorf("source cache: %w", err)
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &Source{opts: opts, log: log, cache: c}
	// relevant tells whether an object the informer hands over is one whose
	// change Changed reports; updated tells the same for an update.
	for obj, handlers := range map[client.Object]struct {
		relevant func(any) bool
		updated  func(old, o any) bool
	}{
		&v1alpha1.DialinGateway{}: {
			relevant: func(any) bool { return true },
			updated:  func(any, any) bool { return true },
		},
		&v1alpha1.DialinSite{}: {relevant: s.ofGateway, updated: s.siteUpdated},
	} {
		informer, err := c.GetInformer(context.Background(), obj)
		if err != nil {
			return nil, fmt.Errorf("source informer for %T: %w", obj, err)
		}
		onChange := func(o any) {
			if handlers.relevant(o) {
				s.notify()
			}
		}
		if _, err := informer.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
			AddFunc: onChange,
			UpdateFunc: func(old, o any) {
				if (handlers.relevant(old) || handlers.relevant(o)) && handlers.updated(old, o) {
					s.notify()
				}
			},
			DeleteFunc: onChange,
		}); err != nil {
			return nil, fmt.Errorf("source event handler for %T: %w", obj, err)
		}
	}
	return s, nil
}

// Start runs the cache until ctx ends. It returns after the cache's first
// sync, or with ctx's error, or with the cache's when it stops before.
func (s *Source) Start(ctx context.Context) error {
	syncCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopped := make(chan error, 1)
	go func() {
		stopped <- s.cache.Start(ctx)
		cancel()
	}()
	if s.cache.WaitForCacheSync(syncCtx) {
		return nil
	}
	select {
	case err := <-stopped:
		if err != nil {
			return fmt.Errorf("source cache: %w", err)
		}
	default:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New("source cache stopped before its first sync")
}

// Endpoint returns this node's entry of the gateway's status.endpoints, and
// false while there is none.
func (s *Source) Endpoint() (Endpoint, bool) {
	gw, err := s.gateway()
	if err != nil || gw == nil {
		return Endpoint{}, false
	}
	for _, ep := range gw.Status.Endpoints {
		if ep.Node != s.opts.Node {
			continue
		}
		out := Endpoint{Zone: ep.Zone, DuplicateAddress: ep.DuplicateAddress}
		if ap, err := netip.ParseAddrPort(ep.Address); err == nil {
			out.Address = ap.Addr()
		}
		return out, true
	}
	return Endpoint{}, false
}

// GatewayUID returns the gateway's UID; "" while the cache has no gateway.
func (s *Source) GatewayUID() types.UID {
	gw, err := s.gateway()
	if err != nil || gw == nil {
		return ""
	}
	return gw.UID
}

// Sites returns Translate over the cache: the gateway's accepted sites. It
// logs each skipped site or port at Warn, once until its reason changes.
// Without a gateway it returns no site. A failed read of the cache, which a
// synced cache does not have, returns the configuration of the last call.
func (s *Source) Sites() sites.Config {
	cfg, skips, err := s.translate()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.log.Error("read the sites from the cache failed, keeping the last ones", "error", err)
		return s.last
	}
	now := make(map[Skip]bool, len(skips))
	for _, sk := range skips {
		now[sk] = true
		switch {
		case s.skipped[sk]:
		case sk.Port != "":
			s.log.Warn("leaving out a port of a site", "site", sk.Site, "port", sk.Port, "reason", sk.Reason)
		default:
			s.log.Warn("leaving out a site", "site", sk.Site, "reason", sk.Reason)
		}
	}
	s.skipped, s.last = now, cfg
	return cfg
}

// Changed returns a channel of its own on each call. It receives a value
// after a change of a site of this gateway or of the gateway, from the call
// on; values of changes it has not taken yet coalesce into one.
func (s *Source) Changed() <-chan struct{} {
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	s.changed = append(s.changed, ch)
	s.mu.Unlock()
	return ch
}

func (s *Source) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ch := range s.changed {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// ofGateway tells whether obj, as an informer hands it over, is a site of
// the gateway.
func (s *Source) ofGateway(obj any) bool {
	if gone, ok := obj.(toolscache.DeletedFinalStateUnknown); ok {
		obj = gone.Obj
	}
	site, ok := obj.(*v1alpha1.DialinSite)
	return ok && site.Spec.GatewayRef.Name == s.opts.Gateway
}

// siteUpdated tells whether an update of a site changes what Translate makes
// of the gateway's sites. Status writes of the peers, which come at every
// rekey, do not; an object of an unexpected type counts as changed.
func (s *Source) siteUpdated(old, o any) bool {
	oldSite, okOld := old.(*v1alpha1.DialinSite)
	site, okNew := o.(*v1alpha1.DialinSite)
	return !okOld || !okNew || ServedChanged(oldSite, site)
}

// gateway returns the gateway from the cache, nil when it has none.
func (s *Source) gateway() (*v1alpha1.DialinGateway, error) {
	var gw v1alpha1.DialinGateway
	err := s.cache.Get(context.Background(), types.NamespacedName{Namespace: s.opts.Namespace, Name: s.opts.Gateway}, &gw)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &gw, nil
}

// translate runs Translate over the gateway's sites in the cache.
func (s *Source) translate() (sites.Config, []Skip, error) {
	gw, err := s.gateway()
	if err != nil || gw == nil {
		return sites.Config{}, nil, err
	}
	var list v1alpha1.DialinSiteList
	if err := s.cache.List(context.Background(), &list, client.InNamespace(s.opts.Namespace)); err != nil {
		return sites.Config{}, nil, err
	}
	// Sites of the namespace's other gateways are no skip of this one.
	own := slices.DeleteFunc(list.Items, func(site v1alpha1.DialinSite) bool {
		return site.Spec.GatewayRef.Name != gw.Name
	})
	cfg, skips := Translate(gw, own)
	return cfg, skips, nil
}
