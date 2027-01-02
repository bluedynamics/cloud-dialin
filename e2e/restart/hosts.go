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
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"text/template"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

// wgQuickTemplate is the wg-quick configuration of one interface of a remote
// host, as the how-to shows it (C75); go test runs in the package directory.
const wgQuickTemplate = "../remote/wg-quick.conf.tmpl"

// wgQuickConfig fills wgQuickTemplate.
type wgQuickConfig struct {
	PrivateKey       string // the interface's key, base64
	Address          string // the interface's tunnel address, without a prefix length
	Table            string // the routing table of the replies from Address
	GatewayPublicKey string
	Endpoint         string // the gateway server's address and port the interface dials
	GatewayAddress   string // the gateway's tunnel address, without a prefix length
	Keepalive        string
}

// iface is one WireGuard interface of a remote host: its own key, tunnel
// address and routing table, and a peer that dials the NodePort of node.
type iface struct {
	name, node, address, table string
	key                        wgdev.PrivateKey
	pub                        wgdev.Key
}

func newIface(t *testing.T, name, node, address, table string) *iface {
	t.Helper()
	key := generateKey(t)
	return &iface{name: name, node: node, address: address, table: table, key: key, pub: key.PublicKey()}
}

// host is a NAT'd remote host with several WireGuard interfaces, a docker
// container on network kind that runs the remote image in its wg-quick mode.
// Each interface serves "<body> <interface>" on its address, port 8080; one
// server on the wildcard address serves body on port 8081 (C76).
type host struct {
	name, body string // the container's name and the body of its servers
	ifaces     []*iface
}

func newHost(name, body string, ifaces ...*iface) *host {
	return &host{name: name, body: body, ifaces: ifaces}
}

// ifaceBody is the body of the server on i's address, port 8080.
func (ho *host) ifaceBody(i *iface) string { return ho.body + " " + i.name }

// sitePeers returns a site's peers for the host's interfaces.
func (ho *host) sitePeers() []v1alpha1.SitePeer {
	peers := make([]v1alpha1.SitePeer, 0, len(ho.ifaces))
	for _, i := range ho.ifaces {
		peers = append(peers, v1alpha1.SitePeer{PublicKey: i.pub.String(), Address: i.address})
	}
	return peers
}

// pairSite is a site of addPairSites: its name, its port 80 as callers in
// the cluster reach it, and its one remote host.
type pairSite struct {
	name, url string
	host      *host
}

// addPairSites adds the three sites of C92: site pair-w<N> has one remote
// host whose interface wg0 dials worker-4 and whose wg1 dials worker-N. So
// worker-4 holds a peer of each, and each has a second server.
func (h *harness) addPairSites(t *testing.T) []pairSite {
	t.Helper()
	pairs := make([]pairSite, 0, 3)
	for n, p := range []struct{ letter, node, wg0, wg1 string }{
		{"g", h.worker1, "10.33.0.50", "10.33.0.51"},
		{"h", h.worker2, "10.33.0.60", "10.33.0.61"},
		{"i", h.worker3, "10.33.0.70", "10.33.0.71"},
	} {
		name := fmt.Sprintf("pair-w%d", n+1)
		ho := newHost("dialin-remote-"+p.letter, "remote-"+p.letter,
			newIface(t, "wg0", h.worker4, p.wg0, "120"),
			newIface(t, "wg1", p.node, p.wg1, "121"))
		h.addHostSite(t, name, ho)
		pairs = append(pairs, pairSite{name: name, url: "http://" + name + "/", host: ho})
	}
	return pairs
}

// hostsAnswerLimit is how long the interfaces of a site's hosts may take,
// from the hosts' start, until each has answered a call through the site's
// Service.
const hostsAnswerLimit = 60 * time.Second

// addHostSite creates the site with the peers of hosts and the harness's
// ports, waits until the controller has accepted it, starts the hosts, and
// waits up to 60 s until the site's status shows every peer connected on its
// interface's node. Then it waits until every interface has answered a call
// through the site's Service (waitInterfacesAnswer), so that a test starts
// its calls and its faults from interfaces that all carry calls.
func (h *harness) addHostSite(t *testing.T, site string, hosts ...*host) {
	t.Helper()
	var (
		peers  []v1alpha1.SitePeer
		checks []statusCheck
	)
	for _, ho := range hosts {
		peers = append(peers, ho.sitePeers()...)
		for _, i := range ho.ifaces {
			checks = append(checks, peerState(site, i.address, v1alpha1.PeerConnected), peerOn(site, i.address, i.node))
		}
	}
	h.create(t, newSite(site, peers, sitePorts))
	ports := h.waitSiteAccepted(t, site, sitePorts)
	for _, ho := range hosts {
		h.startHost(t, ho)
	}
	started := time.Now()
	if _, err := h.waitStatus(t.Context(), started, 60*time.Second, checks...); err != nil {
		h.logSite(t.Context(), t, site)
		for _, ho := range hosts {
			logHost(t.Context(), t, ho)
		}
		h.dumpDiagnostics(t)
		t.Fatalf("site %s: %v", site, err)
	}
	t.Logf("setup: site %s, gateway ports %v, every peer connected on its node %.1fs after the hosts started",
		site, ports, time.Since(started).Seconds())
	h.waitInterfacesAnswer(t, site, started, hosts)
}

// waitInterfacesAnswer calls site's first port from the caller pod every
// 100 ms until the server of every interface of hosts has answered once, at
// most hostsAnswerLimit after started, and logs when each answered first.
// The status is not the data path: a peer shows as connected before its
// server's endpoint is among the backends of the caller's node, so only an
// answer shows that an interface carries calls. After this wait a slice of
// the site that a later wait never sees was deleted, not missing from the
// start. On a timeout it logs the bodies still missing, the site's slices,
// status and backends, and the hosts, and fails the test.
func (h *harness) waitInterfacesAnswer(t *testing.T, site string, started time.Time, hosts []*host) {
	t.Helper()
	url := "http://" + site + "/"
	var bodies []string
	for _, ho := range hosts {
		for _, i := range ho.ifaces {
			bodies = append(bodies, ho.ifaceBody(i))
		}
	}
	ctx, cancel := context.WithDeadline(t.Context(), started.Add(hostsAnswerLimit))
	defer cancel()
	first := map[string]time.Time{} // when each body answered first
	misses := map[string]int{}      // the calls that answered no interface's body, by description
	calls := 0
	for len(first) < len(bodies) {
		body, err := h.call(ctx, url)
		if ctx.Err() != nil {
			break
		}
		calls++
		switch {
		case err != nil || !slices.Contains(bodies, body):
			misses[fmt.Sprintf("body %q, error %v", body, err)]++
		case first[body].IsZero():
			first[body] = time.Now()
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	var (
		answered, missing []string
		last              time.Time
	)
	for _, body := range bodies {
		at, ok := first[body]
		if !ok {
			missing = append(missing, body)
			continue
		}
		answered = append(answered, fmt.Sprintf("%q after %.1fs", body, at.Sub(started).Seconds()))
		if at.After(last) {
			last = at
		}
	}
	missed := "none"
	if len(misses) > 0 {
		list := make([]string, 0, len(misses))
		for _, what := range slices.Sorted(maps.Keys(misses)) {
			list = append(list, fmt.Sprintf("%d times %s", misses[what], what))
		}
		missed = strings.Join(list, "; ")
	}
	if len(missing) > 0 {
		// ctx has ended; the test's context is still live.
		h.logSite(t.Context(), t, site)
		for _, ho := range hosts {
			logHost(t.Context(), t, ho)
		}
		h.dumpDiagnostics(t)
		t.Fatalf("site %s: no call to %s answered %q within %s of the hosts' start; %d calls, answered: %s; "+
			"the calls that answered no interface: %s", site, url, missing, hostsAnswerLimit, calls,
			cmp.Or(strings.Join(answered, ", "), "none"), missed)
	}
	t.Logf("setup: site %s: every interface answered a call to %s %.1fs after the hosts started: %s (%d calls)",
		site, url, last.Sub(started).Seconds(), strings.Join(answered, ", "), calls)
	if len(misses) > 0 {
		t.Logf("setup: site %s: the calls that answered no interface: %s", site, missed)
	}
}

// startHost starts the remote host ho on docker network kind, each of its
// interfaces dialling the NodePort of the interface's node, and removes it
// when the test ends. The interfaces' configurations are wgQuickTemplate
// rendered into a directory that the container mounts at /etc/wireguard,
// where wg-quick finds them by the interface's name.
func (h *harness) startHost(t *testing.T, ho *host) {
	t.Helper()
	ctx := t.Context()
	// A leftover host is from an earlier run.
	_, _ = docker(ctx, "rm", "-f", ho.name)
	// The cleanups run last in, first out: the container goes before the
	// directory it mounts.
	dir := t.TempDir()
	t.Cleanup(func() {
		// t.Context() has ended by now.
		if out, err := docker(context.Background(), "rm", "-f", ho.name); err != nil {
			t.Logf("remove host %s: %v: %s", ho.name, err, out)
		}
	})
	tmpl, err := template.ParseFiles(wgQuickTemplate)
	if err != nil {
		t.Fatal(err)
	}
	dials := make([]string, 0, len(ho.ifaces))
	for _, i := range ho.ifaces {
		endpoint := netip.AddrPortFrom(h.nodeIP(t, i.node), nodePort).String()
		var conf bytes.Buffer
		err := tmpl.Execute(&conf, wgQuickConfig{
			PrivateKey:       i.key.Base64(),
			Address:          i.address,
			Table:            i.table,
			GatewayPublicKey: h.gatewayPub.String(),
			Endpoint:         endpoint,
			GatewayAddress:   gatewayTunnelAddress,
			Keepalive:        remoteKeepalive,
		})
		if err != nil {
			t.Fatalf("render %s for %s of host %s: %v", wgQuickTemplate, i.name, ho.name, err)
		}
		if err := os.WriteFile(filepath.Join(dir, i.name+".conf"), conf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		dials = append(dials, fmt.Sprintf("%s (%s) dials %s", i.name, i.address, endpoint))
	}
	out, err := docker(ctx, "run", "-d", "--name", ho.name, "--privileged", "--network", "kind",
		"-v", dir+":/etc/wireguard:ro",
		"-e", "SITE_BODY="+ho.body,
		"-e", "PATH_MTU="+remotePathMTU,
		h.remoteImage)
	if err != nil {
		t.Fatalf("start host %s: %v: %s", ho.name, err, out)
	}
	err = wait.PollUntilContextTimeout(ctx, time.Second, 30*time.Second, true, func(ctx context.Context) (bool, error) {
		_, err := docker(ctx, "exec", ho.name, "test", "-f", "/tmp/ready")
		return err == nil, nil
	})
	if err != nil {
		logs, _ := docker(ctx, "logs", ho.name)
		t.Fatalf("host %s not ready within 30 s: %v\n%s", ho.name, err, logs)
	}
	out, err = docker(ctx, "inspect", "-f", "{{.NetworkSettings.Networks.kind.IPAddress}}", ho.name)
	if err != nil {
		t.Fatalf("inspect host %s: %v: %s", ho.name, err, out)
	}
	t.Logf("setup: host %s at %s: %s", ho.name, strings.TrimSpace(string(out)), strings.Join(dials, ", "))
}

// logHost logs the host's view of its tunnels and its policy routing: wg
// show, the rules and the routes of every table in netns site. It is best
// effort.
func logHost(ctx context.Context, t *testing.T, ho *host) {
	t.Helper()
	for _, command := range [][]string{{"wg", "show"}, {"ip", "rule"}, {"ip", "route", "show", "table", "all"}} {
		out, err := siteExec(ctx, ho.name, command...)
		logSection(t, fmt.Sprintf("host %s: %s (netns site)", ho.name, strings.Join(command, " ")), string(out), err)
	}
}

// killContainer kills the container name with docker kill, which simulates a
// dead host (C77): a paused container's kernel would keep its tunnels alive
// (K27). The container stays until the cleanup of startHost removes it.
func killContainer(t *testing.T, name string) {
	t.Helper()
	if out, err := docker(t.Context(), "kill", name); err != nil {
		t.Fatalf("docker kill %s: %v: %s", name, err, out)
	}
}

// dropBetween drops the UDP datagrams between the remote r and r's NodePort
// on node, both ways, until heal is called: two rules at the top of the
// FORWARD chain of r's container, which routes between its netns site and
// eth0 (C80). heal logs the rules' packet counters and deletes the rules;
// called again, it does nothing. A cleanup calls it.
func (h *harness) dropBetween(t *testing.T, r *remote, node string) (heal func()) {
	t.Helper()
	ip := h.nodeIP(t, node).String()
	port := strconv.Itoa(r.nodePort)
	rules := [][]string{
		{"-p", "udp", "-d", ip, "--dport", port, "-j", "DROP"},
		{"-p", "udp", "-s", ip, "--sport", port, "-j", "DROP"},
	}
	var once sync.Once
	inserted := make([][]string, 0, len(rules))
	heal = func() {
		once.Do(func() {
			if len(inserted) == 0 {
				return
			}
			// heal also runs as a cleanup, when t.Context() has ended.
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			out, err := iptables(ctx, r.name, "-L", "FORWARD", "-v", "-n", "-x")
			// Two header lines, then the rules, the inserted ones first.
			lines := strings.SplitAfterN(string(out), "\n", 5)
			logSection(t, fmt.Sprintf("drop: %s: the top of the FORWARD chain before the heal", r.name),
				strings.Join(lines[:min(len(lines), 4)], ""), err)
			for _, rule := range inserted {
				out, err := iptables(ctx, r.name, append([]string{"-D", "FORWARD"}, rule...)...)
				if err != nil {
					t.Errorf("heal: delete the rule %q in %s: %v: %s", strings.Join(rule, " "), r.name, err, out)
				}
			}
		})
	}
	t.Cleanup(heal)
	for _, rule := range rules {
		out, err := iptables(t.Context(), r.name, append([]string{"-I", "FORWARD", "1"}, rule...)...)
		if err != nil {
			t.Fatalf("drop: insert the rule %q in %s: %v: %s", strings.Join(rule, " "), r.name, err, out)
		}
		inserted = append(inserted, rule)
	}
	return heal
}

// iptables runs iptables with args in the container's own network namespace,
// not in its netns site.
func iptables(ctx context.Context, container string, args ...string) ([]byte, error) {
	return docker(ctx, append([]string{"exec", container, "iptables"}, args...)...)
}
