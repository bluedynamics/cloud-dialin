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

package source

import (
	"fmt"
	"net/netip"
	"slices"

	"k8s.io/apimachinery/pkg/api/meta"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/validate"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// Skip is a site or, when Port is set, a port of a site that Translate
// leaves out, with the reason.
type Skip struct{ Site, Port, Reason string }

// Translate returns the sites of gw that are Accepted, in validate.Older
// order, each with the ports that have a gateway port in its status and the
// Service name in its status. It skips a site that fails validate.Site,
// conflicts with an older one already taken, has no Service name in its
// status or one an older site's status has, or has no port with a gateway
// port, and reports each skip with its reason. A port without a gateway port
// is left out of a site that is served and reported as a skip of its own: a
// port added to a site has none until the controller has seen the change,
// and until then the pods keep serving the site's other ports and its peers,
// so that its tunnels do not drop (R54).
//
// The controller checks all of this before it accepts a site, but a status
// can be stale, as when two sites were accepted before the controller saw
// their conflict: the checks here keep a pod from configuring a key, a
// tunnel address or a gateway port twice (C28, Review Focus 1). A site
// whose ports or peers the gateway itself would refuse is skipped too, so
// that one site never makes the whole configuration invalid. The Service
// name is the one the controller confirmed with the status, not the spec's:
// after a rename that raced the webhook, the spec may name a Service of
// another site while the stale Accepted still stands for the old name, and
// the pods' slices would add endpoints to that Service.
func Translate(gw *v1alpha1.DialinGateway, list []v1alpha1.DialinSite) (sites.Config, []Skip) {
	ordered := make([]*v1alpha1.DialinSite, 0, len(list))
	for i := range list {
		ordered = append(ordered, &list[i])
	}
	slices.SortStableFunc(ordered, func(a, b *v1alpha1.DialinSite) int {
		switch {
		case validate.Older(a, b):
			return -1
		case validate.Older(b, a):
			return 1
		}
		return 0
	})
	t := translation{gw: gw, usedPorts: map[uint16]string{}, usedServices: map[string]string{}}
	t.tunnel, _ = netip.ParsePrefix(gw.Spec.TunnelAddress) // invalid fails every site in sites.Validate
	var cfg sites.Config
	var skips []Skip
	for _, site := range ordered {
		s, portSkips, reason := t.site(site)
		if reason != "" {
			skips = append(skips, Skip{Site: site.Name, Reason: reason})
			continue
		}
		skips = append(skips, portSkips...)
		cfg.Sites = append(cfg.Sites, s)
		t.taken = append(t.taken, *site)
		for _, p := range s.Ports {
			t.usedPorts[p.GatewayPort] = s.Name
		}
		t.usedServices[s.ServiceName] = s.Name
	}
	return cfg, skips
}

// translation is the state of one Translate: the sites taken so far, their
// gateway ports and their Service names.
type translation struct {
	gw           *v1alpha1.DialinGateway
	tunnel       netip.Prefix
	taken        []v1alpha1.DialinSite
	usedPorts    map[uint16]string // gateway port → site
	usedServices map[string]string // Service name → site
}

// site returns site as the gateway serves it with the ports it leaves out,
// or the reason the site is left out.
func (t *translation) site(site *v1alpha1.DialinSite) (sites.Site, []Skip, string) {
	if site.Namespace != t.gw.Namespace || site.Spec.GatewayRef.Name != t.gw.Name {
		return sites.Site{}, nil, fmt.Sprintf("belongs to gateway %q", site.Spec.GatewayRef.Name)
	}
	if !meta.IsStatusConditionTrue(site.Status.Conditions, v1alpha1.ConditionAccepted) {
		return sites.Site{}, nil, "not accepted"
	}
	if errs := validate.Site(site, t.gw); len(errs) > 0 {
		return sites.Site{}, nil, "invalid: " + errs.ToAggregate().Error()
	}
	if errs := validate.Conflicts(site, t.taken); len(errs) > 0 {
		return sites.Site{}, nil, "conflicts with an older site: " + errs.ToAggregate().Error()
	}
	serviceName := site.Status.ServiceName
	if serviceName == "" {
		return sites.Site{}, nil, "no Service name in its status"
	}
	if other, used := t.usedServices[serviceName]; used {
		return sites.Site{}, nil, fmt.Sprintf("the Service name %q in its status is used by site %q", serviceName, other)
	}
	ports, skips, reason := t.ports(site)
	if reason != "" {
		return sites.Site{}, nil, reason
	}
	s := sites.Site{
		Name: site.Name, ServiceName: serviceName, UID: string(site.UID), Ports: ports,
	}
	if site.Spec.MaxConnections != nil {
		s.MaxConnections = int(*site.Spec.MaxConnections)
	}
	for i, p := range site.Spec.Peers {
		// validate.Site has checked both formats.
		key, keyErr := wgdev.ParseKey(p.PublicKey)
		addr, addrErr := netip.ParseAddr(p.Address)
		if keyErr != nil || addrErr != nil {
			return sites.Site{}, nil, fmt.Sprintf("invalid: spec.peers[%d]", i)
		}
		s.Peers = append(s.Peers, sites.Peer{PublicKey: key, Address: addr})
	}
	if err := (sites.Config{Sites: []sites.Site{s}}).Validate(t.tunnel); err != nil {
		return sites.Site{}, nil, "invalid: " + err.Error()
	}
	return s, skips, ""
}

// ports returns the site's ports that have a gateway port in its status, in
// spec order, and a skip for each port that has none. It returns a reason
// instead when no port has a gateway port, or when a site taken before uses
// one of the gateway ports.
func (t *translation) ports(site *v1alpha1.DialinSite) ([]sites.Port, []Skip, string) {
	allocated := make(map[string]int32, len(site.Status.Ports))
	for _, p := range site.Status.Ports {
		allocated[p.Name] = p.GatewayPort
	}
	ports := make([]sites.Port, 0, len(site.Spec.Ports))
	var skips []Skip
	for _, p := range site.Spec.Ports {
		gp := allocated[p.Name]
		if gp < 1 || gp > 65535 {
			skips = append(skips, Skip{Site: site.Name, Port: p.Name, Reason: "has no gateway port"})
			continue
		}
		if other, used := t.usedPorts[uint16(gp)]; used {
			return nil, nil, fmt.Sprintf("port %q: gateway port %d is already used by site %q", p.Name, gp, other)
		}
		ports = append(ports, sites.Port{Name: p.Name, GatewayPort: uint16(gp), TargetPort: uint16(p.TargetPort)})
	}
	if len(ports) == 0 {
		return nil, nil, "no port has a gateway port"
	}
	return ports, skips, ""
}
