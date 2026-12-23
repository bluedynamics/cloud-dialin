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

// Package validate holds the rules for DialinGateway and DialinSite objects in
// one place. The CRD schema rejects the same format errors at the API server;
// the webhook, the controller and the gateway pod call this package again,
// because objects can exist from before the webhook, and because some rules
// need other objects.
package validate

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
)

// The defaults of the CRD. A field that is unset (the object did not pass
// through the API server's defaulting) is checked as its default.
const (
	defaultNodePort         = 31820
	defaultPortFrom         = 20000
	defaultPortTo           = 29999
	defaultPeerIdleTimeout  = 45 * time.Second
	defaultProbeInterval    = 5 * time.Second
	defaultProbeTimeout     = 2 * time.Second
	defaultFailureThreshold = 2
	defaultLeaseDuration    = 10 * time.Second
	defaultLeaseRenew       = 2 * time.Second

	// The gateway pod's own listen ports; no forward port may be one of them.
	statusPort  = 8080
	metricsPort = 9090

	// The longest a gateway name is: the longest derived name is
	// <gateway>-wireguard, which must stay a DNS-1035 label.
	maxGatewayNameLen = 53
	maxServiceNameLen = 63
	maxSiteNameLen    = 63 // a label value on the site's Service and slices
	maxPortNameLen    = 15
	maxPeers          = 16
	maxPorts          = 32
	maxAllowedFrom    = 32
	probeIntervals    = 3

	// minInterval is the floor of the probe and renew intervals (R59): the
	// prober looks for due probes once a second, and a shorter renew
	// interval would make the pods and the controller call the API server
	// back to back.
	minInterval = time.Second
)

var (
	dns1035   = regexp.MustCompile(`^[a-z]([-a-z0-9]*[a-z0-9])?$`)
	dns1123   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	portName  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	hasLetter = regexp.MustCompile(`[a-z]`)
	publicKey = regexp.MustCompile(`^[A-Za-z0-9+/]{42}[AEIMQUYcgkosw480]=$`)
)

func orDefault[T any](p *T, def T) T {
	if p == nil {
		return def
	}
	return *p
}

func orDefaultDuration(d *metav1.Duration, def time.Duration) time.Duration {
	if d == nil {
		return def
	}
	return d.Duration
}

// Gateway checks the rules of the schema again (for objects from before the webhook) and
// the cross-field ones: memberLease duration in whole seconds and at least 1 s, renew
// interval at least 1 s and at most a third of the duration (item 33, as cmd/gateway's
// checkLeaseFlags); probe interval at least 1 s and timeout below it; peerIdleTimeout
// at least 3 probe intervals; the tunnel address neither the network nor the broadcast
// address.
func Gateway(gw *v1alpha1.DialinGateway) field.ErrorList {
	var errs field.ErrorList
	if len(gw.Name) > maxGatewayNameLen || !dns1035.MatchString(gw.Name) {
		errs = append(errs, field.Invalid(field.NewPath("metadata", "name"), gw.Name,
			"must be a DNS-1035 label of at most 53 characters"))
	}
	spec, path := &gw.Spec, field.NewPath("spec")
	if len(spec.NodeSelector) == 0 {
		errs = append(errs, field.Required(path.Child("nodeSelector"), "at least one label"))
	}
	errs = append(errs, tunnelAddress(spec.TunnelAddress, path.Child("tunnelAddress"))...)
	errs = append(errs, gatewayService(spec.Service, path.Child("service"))...)
	errs = append(errs, forwardPortRange(spec.ForwardPortRange, path.Child("forwardPortRange"))...)
	errs = append(errs, timing(spec, path)...)
	return errs
}

// GatewayUpdate checks an update of old to gw against the CRD's transition
// rules: tunnelAddress and service.type are immutable, an unset type
// counting as NodePort. The gateway pods take both as flags at start, so no
// change of either reaches them in place. The webhook calls it next to
// Gateway; the controller's later checks have no old object and need none.
func GatewayUpdate(old, gw *v1alpha1.DialinGateway) field.ErrorList {
	var errs field.ErrorList
	path := field.NewPath("spec")
	// The same words as the CRD's messages: a generated key is lost unless
	// its Secret is restored before the create.
	const recreate = "is immutable; to change it, delete the gateway and create it again. " +
		"To keep a generated key, restore its Secret from a backup before the create."
	if gw.Spec.TunnelAddress != old.Spec.TunnelAddress {
		errs = append(errs, field.Forbidden(path.Child("tunnelAddress"), "tunnelAddress "+recreate))
	}
	if serviceType(gw.Spec.Service) != serviceType(old.Spec.Service) {
		errs = append(errs, field.Forbidden(path.Child("service", "type"), "service.type "+recreate))
	}
	return errs
}

func serviceType(svc v1alpha1.GatewayService) corev1.ServiceType {
	return orDefault(svc.Type, corev1.ServiceTypeNodePort)
}

// tunnelAddress checks the gateway's address in CIDR notation: IPv4, a prefix
// of at most 30 so that the subnet has peer addresses, and a host address.
func tunnelAddress(value string, path *field.Path) field.ErrorList {
	prefix, err := netip.ParsePrefix(value)
	if err != nil || !prefix.Addr().Is4() || prefix.Bits() > 30 {
		return field.ErrorList{field.Invalid(path, value,
			"must be an IPv4 CIDR with a prefix length of at most 30, for example 10.33.0.1/24")}
	}
	if prefix.Addr() == prefix.Masked().Addr() || prefix.Addr() == broadcast(prefix) {
		return field.ErrorList{field.Invalid(path, value,
			"must be a host address, neither the network nor the broadcast address of the subnet")}
	}
	return nil
}

func gatewayService(svc v1alpha1.GatewayService, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	if t := orDefault(svc.Type, corev1.ServiceTypeNodePort); t != corev1.ServiceTypeNodePort && t != corev1.ServiceTypeLoadBalancer {
		errs = append(errs, field.NotSupported(path.Child("type"), t,
			[]corev1.ServiceType{corev1.ServiceTypeNodePort, corev1.ServiceTypeLoadBalancer}))
	}
	if p := orDefault(svc.NodePort, defaultNodePort); p < 1 || p > 65535 {
		errs = append(errs, field.Invalid(path.Child("nodePort"), p, "must be between 1 and 65535"))
	}
	return errs
}

// forwardPortRange checks the range of the ports the gateway pods listen on
// for sites (carry-over item 31): the pod runs non-root, so it cannot bind a
// port below 1024.
func forwardPortRange(r v1alpha1.PortRange, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	from, to := orDefault(r.From, defaultPortFrom), orDefault(r.To, defaultPortTo)
	for _, end := range []struct {
		name string
		port int32
	}{{"from", from}, {"to", to}} {
		if end.port < 1024 || end.port > 65535 {
			errs = append(errs, field.Invalid(path.Child(end.name), end.port, "must be between 1024 and 65535"))
		}
	}
	if len(errs) > 0 {
		return errs
	}
	if from > to {
		return append(errs, field.Invalid(path, fmt.Sprintf("%d-%d", from, to), "from must not be greater than to"))
	}
	for _, own := range []int32{statusPort, metricsPort} {
		if from <= own && own <= to {
			return append(errs, field.Invalid(path, fmt.Sprintf("%d-%d", from, to),
				fmt.Sprintf("must contain neither %d nor %d, the gateway pods' own ports", statusPort, metricsPort)))
		}
	}
	return errs
}

// timing checks the durations of the probe, the idle timeout and the member
// Lease.
func timing(spec *v1alpha1.DialinGatewaySpec, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	positive := func(p *field.Path, d time.Duration) bool {
		if d <= 0 {
			errs = append(errs, field.Invalid(p, d.String(), "must be a positive duration"))
		}
		return d > 0
	}
	idle := orDefaultDuration(spec.PeerIdleTimeout, defaultPeerIdleTimeout)
	interval := orDefaultDuration(spec.Probe.Interval, defaultProbeInterval)
	timeout := orDefaultDuration(spec.Probe.Timeout, defaultProbeTimeout)
	idleOK := positive(path.Child("peerIdleTimeout"), idle)
	intervalOK := interval >= minInterval
	if !intervalOK {
		errs = append(errs, field.Invalid(path.Child("probe", "interval"), interval.String(),
			fmt.Sprintf("must be at least %s", minInterval)))
	}
	timeoutOK := positive(path.Child("probe", "timeout"), timeout)
	if threshold := orDefault(spec.Probe.FailureThreshold, defaultFailureThreshold); threshold < 1 {
		errs = append(errs, field.Invalid(path.Child("probe", "failureThreshold"), threshold, "must be at least 1"))
	}
	if intervalOK && timeoutOK && timeout >= interval {
		errs = append(errs, field.Invalid(path.Child("probe", "timeout"), timeout.String(),
			fmt.Sprintf("must be below the probe interval %s", interval)))
	}
	if idleOK && intervalOK && idle < probeIntervals*interval {
		errs = append(errs, field.Invalid(path.Child("peerIdleTimeout"), idle.String(),
			fmt.Sprintf("must be at least %d probe intervals (%s)", probeIntervals, probeIntervals*interval)))
	}
	return append(errs, memberLease(spec.MemberLease, path.Child("memberLease"))...)
}

// memberLease applies the rules of cmd/gateway's checkLeaseFlags to the
// fields, so the controller never renders flags the gateway refuses at start.
// The Lease stores its duration in whole seconds, so a shorter duration would
// be written as 0 and the other pods would judge the member dead at once. A
// renew interval of at most a third of the duration leaves room for two
// renewals before that; together with its floor of 1 s, the duration is in
// effect at least 3 s.
func memberLease(l v1alpha1.MemberLeaseSpec, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	duration := orDefaultDuration(l.Duration, defaultLeaseDuration)
	renew := orDefaultDuration(l.RenewInterval, defaultLeaseRenew)
	if duration < time.Second || duration%time.Second != 0 {
		errs = append(errs, field.Invalid(path.Child("duration"), duration.String(),
			"must be at least 1s and whole seconds"))
	}
	if renew < minInterval {
		errs = append(errs, field.Invalid(path.Child("renewInterval"), renew.String(),
			fmt.Sprintf("must be at least %s", minInterval)))
	} else if duration > 0 && renew > duration/3 {
		errs = append(errs, field.Invalid(path.Child("renewInterval"), renew.String(),
			fmt.Sprintf("must be at most a third of the duration %s", duration)))
	}
	return errs
}

// Site checks the schema's rules and, when gw is not nil, that every peer address lies
// in the gateway's subnet and is neither the gateway's address nor the network or
// broadcast address.
func Site(site *v1alpha1.DialinSite, gw *v1alpha1.DialinGateway) field.ErrorList {
	spec, path := &site.Spec, field.NewPath("spec")
	var errs field.ErrorList
	switch name := field.NewPath("metadata", "name"); {
	case len(site.Name) > maxSiteNameLen || !dns1123.MatchString(site.Name):
		// The name is a label value on the site's Service and slices, and the
		// gateway pods take only a DNS-1123 label as a site's name.
		errs = append(errs, field.Invalid(name, site.Name, "must be a DNS-1123 label of at most 63 characters"))
	case spec.Service.Name == "" && !dns1035.MatchString(site.Name):
		errs = append(errs, field.Invalid(name, site.Name, "must be a DNS-1035 label when spec.service.name is empty"))
	}
	if spec.GatewayRef.Name == "" {
		errs = append(errs, field.Required(path.Child("gatewayRef", "name"), ""))
	}
	if n := spec.Service.Name; n != "" && (len(n) > maxServiceNameLen || !dns1035.MatchString(n)) {
		errs = append(errs, field.Invalid(path.Child("service", "name"), n,
			"must be a DNS-1035 label of at most 63 characters"))
	}
	if spec.MaxConnections != nil && *spec.MaxConnections < 1 {
		errs = append(errs, field.Invalid(path.Child("maxConnections"), *spec.MaxConnections, "must be at least 1"))
	}
	if spec.AllowedFrom != nil && len(spec.AllowedFrom) == 0 {
		errs = append(errs, field.Required(path.Child("allowedFrom"), "at least one entry when present"))
	}
	if len(spec.AllowedFrom) > maxAllowedFrom {
		errs = append(errs, field.TooMany(path.Child("allowedFrom"), len(spec.AllowedFrom), maxAllowedFrom))
	}
	errs = append(errs, peers(spec.Peers, gw, path.Child("peers"))...)
	return append(errs, ports(spec.Ports, path.Child("ports"))...)
}

func peers(list []v1alpha1.SitePeer, gw *v1alpha1.DialinGateway, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	switch {
	case len(list) == 0:
		errs = append(errs, field.Required(path, "at least one peer"))
	case len(list) > maxPeers:
		errs = append(errs, field.TooMany(path, len(list), maxPeers))
	}
	subnet, gwAddr, haveSubnet := tunnelSubnet(gw)
	keys, addrs := sets.New[string](), sets.New[string]()
	for i, p := range list {
		at := path.Index(i)
		switch {
		case !publicKey.MatchString(p.PublicKey):
			errs = append(errs, field.Invalid(at.Child("publicKey"), p.PublicKey, "must be a base64 WireGuard public key"))
		case keys.Has(p.PublicKey):
			errs = append(errs, field.Duplicate(at.Child("publicKey"), p.PublicKey))
		}
		keys.Insert(p.PublicKey)
		addr, err := netip.ParseAddr(p.Address)
		switch {
		case err != nil || !addr.Is4():
			errs = append(errs, field.Invalid(at.Child("address"), p.Address, "must be an IPv4 address"))
		case addrs.Has(p.Address):
			errs = append(errs, field.Duplicate(at.Child("address"), p.Address))
		case haveSubnet:
			if msg := outsideHosts(addr, subnet, gwAddr); msg != "" {
				errs = append(errs, field.Invalid(at.Child("address"), p.Address, msg))
			}
		}
		addrs.Insert(p.Address)
	}
	return errs
}

// tunnelSubnet returns the gateway's subnet and address. ok is false when gw
// is nil or its address is unusable; Gateway reports the latter.
func tunnelSubnet(gw *v1alpha1.DialinGateway) (subnet netip.Prefix, addr netip.Addr, ok bool) {
	if gw == nil {
		return netip.Prefix{}, netip.Addr{}, false
	}
	prefix, err := netip.ParsePrefix(gw.Spec.TunnelAddress)
	if err != nil || !prefix.Addr().Is4() {
		return netip.Prefix{}, netip.Addr{}, false
	}
	return prefix.Masked(), prefix.Addr(), true
}

// outsideHosts says why addr is no peer address in subnet, or returns "".
func outsideHosts(addr netip.Addr, subnet netip.Prefix, gwAddr netip.Addr) string {
	switch {
	case !subnet.Contains(addr):
		return fmt.Sprintf("must lie in the gateway's tunnel subnet %s", subnet)
	case addr == gwAddr:
		return "must not be the gateway's own tunnel address"
	case addr == subnet.Addr() || addr == broadcast(subnet):
		return fmt.Sprintf("must not be the network or the broadcast address of %s", subnet)
	}
	return ""
}

// broadcast is the last address of prefix.
func broadcast(prefix netip.Prefix) netip.Addr {
	a := prefix.Masked().Addr().As4()
	hostBits := 32 - prefix.Bits()
	for i := 3; i >= 0 && hostBits > 0; i-- {
		n := min(hostBits, 8)
		a[i] |= byte(1<<n - 1)
		hostBits -= n
	}
	return netip.AddrFrom4(a)
}

func ports(list []v1alpha1.SitePort, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	switch {
	case len(list) == 0:
		errs = append(errs, field.Required(path, "at least one port"))
	case len(list) > maxPorts:
		errs = append(errs, field.TooMany(path, len(list), maxPorts))
	}
	names, svcPorts := sets.New[string](), sets.New[int32]()
	for i, p := range list {
		at := path.Index(i)
		switch {
		case len(p.Name) > maxPortNameLen || !portName.MatchString(p.Name) ||
			!hasLetter.MatchString(p.Name) || strings.Contains(p.Name, "--"):
			errs = append(errs, field.Invalid(at.Child("name"), p.Name,
				"must be at most 15 lower case letters, digits and '-', with a letter, no '--', not starting or ending with '-'"))
		case names.Has(p.Name):
			errs = append(errs, field.Duplicate(at.Child("name"), p.Name))
		}
		names.Insert(p.Name)
		if p.Port < 1 || p.Port > 65535 {
			errs = append(errs, field.Invalid(at.Child("port"), p.Port, "must be between 1 and 65535"))
		} else if svcPorts.Has(p.Port) {
			errs = append(errs, field.Duplicate(at.Child("port"), p.Port))
		}
		svcPorts.Insert(p.Port)
		if p.TargetPort < 1 || p.TargetPort > 65535 {
			errs = append(errs, field.Invalid(at.Child("targetPort"), p.TargetPort, "must be between 1 and 65535"))
		}
		if p.Protocol != nil && *p.Protocol != corev1.ProtocolTCP {
			errs = append(errs, field.NotSupported(at.Child("protocol"), *p.Protocol, []corev1.Protocol{corev1.ProtocolTCP}))
		}
	}
	return errs
}

// Conflicts names every key, address and Service name of site that another site of the
// same gateway in others already uses.
func Conflicts(site *v1alpha1.DialinSite, others []v1alpha1.DialinSite) field.ErrorList {
	var errs field.ErrorList
	path := field.NewPath("spec")
	for i := range others {
		other := &others[i]
		if other.Namespace != site.Namespace || other.Name == site.Name ||
			other.Spec.GatewayRef.Name != site.Spec.GatewayRef.Name {
			continue
		}
		used := fmt.Sprintf("already used by site %q", other.Name)
		for pi, p := range site.Spec.Peers {
			for _, op := range other.Spec.Peers {
				if p.PublicKey == op.PublicKey {
					errs = append(errs, field.Invalid(path.Child("peers").Index(pi).Child("publicKey"), p.PublicKey, used))
				}
				if p.Address == op.Address {
					errs = append(errs, field.Invalid(path.Child("peers").Index(pi).Child("address"), p.Address, used))
				}
			}
		}
		if ServiceName(site) == ServiceName(other) {
			errs = append(errs, field.Invalid(path.Child("service", "name"), ServiceName(site),
				fmt.Sprintf("the Service name is already used by site %q", other.Name)))
		}
	}
	return errs
}

// Older orders sites by creation time, then by name; the older one wins a conflict.
func Older(a, b *v1alpha1.DialinSite) bool {
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		return a.CreationTimestamp.Before(&b.CreationTimestamp)
	}
	return a.Name < b.Name
}

// ServiceName returns spec.service.name, or the site's name when it is empty.
func ServiceName(site *v1alpha1.DialinSite) string {
	if site.Spec.Service.Name != "" {
		return site.Spec.Service.Name
	}
	return site.Name
}
