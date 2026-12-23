//go:build restart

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

package restart

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
)

// statusCheck is a test of a site's and the gateway's status, with what it
// tests. ok gets the status of the site site names; an empty site means
// siteName.
type statusCheck struct {
	what string
	site string
	ok   func(*v1alpha1.DialinSite, *v1alpha1.DialinGateway) bool
}

// healthyChecks are what acme's and the gateway's status show before the
// outage: both remotes connected, acme neither degraded nor in one zone
// only, worker-1's endpoint ready, and the gateway not degraded.
func (h *harness) healthyChecks() []statusCheck {
	return []statusCheck{
		peerState(siteName, h.remoteA.address, v1alpha1.PeerConnected),
		peerState(siteName, h.remoteB.address, v1alpha1.PeerConnected),
		siteCondition(siteName, v1alpha1.ConditionDegraded, metav1.ConditionFalse, ""),
		siteCondition(siteName, v1alpha1.ConditionZoneRedundant, metav1.ConditionTrue, ""),
		h.worker1EndpointReady(true),
		gatewayCondition(v1alpha1.ConditionDegraded, metav1.ConditionFalse, ""),
	}
}

// outageChecks are what the controller must report while worker-1 is
// paused: remote A ServerDown, acme Degraded with PeerMissing and not
// zone-redundant, worker-1's endpoint not ready, and the gateway Degraded
// with MemberDown.
func (h *harness) outageChecks() []statusCheck {
	return []statusCheck{
		peerState(siteName, h.remoteA.address, v1alpha1.PeerServerDown),
		siteCondition(siteName, v1alpha1.ConditionDegraded, metav1.ConditionTrue, v1alpha1.ReasonPeerMissing),
		siteCondition(siteName, v1alpha1.ConditionZoneRedundant, metav1.ConditionFalse, ""),
		h.worker1EndpointReady(false),
		gatewayCondition(v1alpha1.ConditionDegraded, metav1.ConditionTrue, v1alpha1.ReasonMemberDown),
	}
}

// peerIs is the check that acme's status shows remote r, called name, in
// state.
func peerIs(r *remote, name, state string) statusCheck {
	is := func(site *v1alpha1.DialinSite, _ *v1alpha1.DialinGateway) bool {
		p := sitePeerStatus(site, r)
		return p != nil && p.State == state
	}
	return statusCheck{what: name + " " + state + " on " + siteName, ok: is}
}

// peerState is the check that site's status shows its peer with address in
// state.
func peerState(site, address, state string) statusCheck {
	is := func(s *v1alpha1.DialinSite, _ *v1alpha1.DialinGateway) bool {
		i := slices.IndexFunc(s.Status.Peers, func(p v1alpha1.SitePeerStatus) bool { return p.Address == address })
		return i >= 0 && s.Status.Peers[i].State == state
	}
	return statusCheck{what: "peer " + address + " " + state + " on " + site, site: site, ok: is}
}

// peerOn is the check that site's status shows its peer with address on
// node, the gateway server that holds it or held it last.
//
//nolint:unused // a shared check that no test of this package uses yet
func peerOn(site, address, node string) statusCheck {
	is := func(s *v1alpha1.DialinSite, _ *v1alpha1.DialinGateway) bool {
		i := slices.IndexFunc(s.Status.Peers, func(p v1alpha1.SitePeerStatus) bool { return p.Address == address })
		return i >= 0 && s.Status.Peers[i].Node == node
	}
	return statusCheck{what: "peer " + address + " of " + site + " on " + node, site: site, ok: is}
}

// siteCondition is the check that site's status has the condition typ with
// status and reason; an empty reason matches any.
func siteCondition(site, typ string, status metav1.ConditionStatus, reason string) statusCheck {
	is := func(s *v1alpha1.DialinSite, _ *v1alpha1.DialinGateway) bool {
		return hasCondition(s.Status.Conditions, typ, status, reason)
	}
	what := fmt.Sprintf("%s %s=%s", site, typ, status)
	if reason != "" {
		what += " (" + reason + ")"
	}
	return statusCheck{what: what, site: site, ok: is}
}

// gatewayCondition is the check that the gateway's status has the condition
// typ with status and reason; an empty reason matches any.
//
//nolint:unparam // a shared check; the tests so far check Degraded only
func gatewayCondition(typ string, status metav1.ConditionStatus, reason string) statusCheck {
	is := func(_ *v1alpha1.DialinSite, gw *v1alpha1.DialinGateway) bool {
		return hasCondition(gw.Status.Conditions, typ, status, reason)
	}
	what := fmt.Sprintf("gateway %s=%s", typ, status)
	if reason != "" {
		what += " (" + reason + ")"
	}
	return statusCheck{what: what, ok: is}
}

// worker1EndpointReady is the check that the gateway's status lists
// worker-1's endpoint with ready.
func (h *harness) worker1EndpointReady(ready bool) statusCheck {
	is := func(_ *v1alpha1.DialinSite, gw *v1alpha1.DialinGateway) bool {
		i := slices.IndexFunc(gw.Status.Endpoints, func(ep v1alpha1.GatewayEndpoint) bool { return ep.Node == h.worker1 })
		return i >= 0 && gw.Status.Endpoints[i].Ready == ready
	}
	return statusCheck{what: fmt.Sprintf("endpoint of %s ready: %t", h.worker1, ready), ok: is}
}

// startStatusWait runs waitStatus in a goroutine, so that it times the
// checks from since while the test goes on; result returns its result. The
// goroutine ends with ctx at the latest and never touches the test.
func (h *harness) startStatusWait(ctx context.Context, since time.Time, timeout time.Duration,
	checks ...statusCheck) (result func() ([]time.Time, error)) {
	type waited struct {
		first []time.Time
		err   error
	}
	done := make(chan waited, 1)
	go func() {
		first, err := h.waitStatus(ctx, since, timeout, checks...)
		done <- waited{first, err}
	}()
	return func() ([]time.Time, error) {
		r := <-done
		return r.first, r.err
	}
}

// waitStatus reads the gateway's status and that of every site its checks
// name every 250 ms until every check holds in one read, and returns when
// each check held first, zero for one that never did. After since plus
// timeout it returns an error with the checks that do not hold and the last
// status of each site and of the gateway.
func (h *harness) waitStatus(ctx context.Context, since time.Time, timeout time.Duration,
	checks ...statusCheck) ([]time.Time, error) {
	siteOf := func(c statusCheck) string {
		if c.site == "" {
			return siteName
		}
		return c.site
	}
	// Each site is read once per poll, however many checks name it.
	var names []string
	sites := map[string]*v1alpha1.DialinSite{}
	for _, c := range checks {
		if name := siteOf(c); sites[name] == nil {
			names = append(names, name)
			sites[name] = &v1alpha1.DialinSite{}
		}
	}
	first := make([]time.Time, len(checks))
	var (
		gw      v1alpha1.DialinGateway
		failing []string
		lastErr error
	)
	err := wait.PollUntilContextTimeout(ctx, 250*time.Millisecond, time.Until(since.Add(timeout)), true,
		func(ctx context.Context) (bool, error) {
			// A read decodes into the object; fields a new status omits must
			// not keep the values of the read before.
			errs := make([]error, 0, len(names)+1)
			for _, name := range names {
				*sites[name] = v1alpha1.DialinSite{}
				errs = append(errs, h.api.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, sites[name]))
			}
			gw = v1alpha1.DialinGateway{}
			errs = append(errs, h.api.Get(ctx, client.ObjectKey{Namespace: namespace, Name: gatewayName}, &gw))
			if lastErr = errors.Join(errs...); lastErr != nil {
				return false, nil
			}
			now := time.Now()
			failing = failing[:0]
			for i, c := range checks {
				if !c.ok(sites[siteOf(c)], &gw) {
					failing = append(failing, c.what)
				} else if first[i].IsZero() {
					first[i] = now
				}
			}
			return len(failing) == 0, nil
		})
	if err != nil {
		statuses := make([]string, 0, len(names)+1)
		for _, name := range names {
			statuses = append(statuses, "of "+name+" "+asJSON(sites[name].Status))
		}
		statuses = append(statuses, "of the gateway "+asJSON(gw.Status))
		return first, fmt.Errorf("not within %s: %s (last error %v; last status %s)",
			timeout, strings.Join(failing, ", "), lastErr, strings.Join(statuses, "; "))
	}
	return first, nil
}

// logStatusTimes logs, prefixed with phase, when each check held first,
// counted from since.
func logStatusTimes(t *testing.T, phase string, since time.Time, checks []statusCheck, first []time.Time) {
	t.Helper()
	for i, c := range checks {
		if first[i].IsZero() {
			t.Logf("%s: %s did not hold", phase, c.what)
			continue
		}
		t.Logf("%s: %s %.1fs after %s", phase, c.what, first[i].Sub(since).Seconds(), since.Format(time.TimeOnly))
	}
}

// sitePeerStatus returns r's entry in site's status, nil when it has none.
func sitePeerStatus(site *v1alpha1.DialinSite, r *remote) *v1alpha1.SitePeerStatus {
	i := slices.IndexFunc(site.Status.Peers, func(p v1alpha1.SitePeerStatus) bool { return p.PublicKey == r.pub.String() })
	if i < 0 {
		return nil
	}
	return &site.Status.Peers[i]
}

// hasCondition tells whether conditions have typ with status and reason; an
// empty reason matches any.
func hasCondition(conditions []metav1.Condition, typ string, status metav1.ConditionStatus, reason string) bool {
	c := meta.FindStatusCondition(conditions, typ)
	return c != nil && c.Status == status && (reason == "" || c.Reason == reason)
}
