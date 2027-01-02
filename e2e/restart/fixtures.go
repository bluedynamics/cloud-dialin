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

// Package restart tests the gateway in a kind cluster: how fast a restarted
// gateway pod gets the tunnel of a NAT'd remote back (make test-restart), how
// callers reach the remotes' site through it (make test-dataplane), how the
// controller follows site changes, limits the callers and reports the
// tunnels (make test-controller), how a pod's EndpointSlice follows a
// restart of its container (make test-slices), and how sites get through a
// zone outage, a rollout and a dead remote host (make test-zones). Two
// measurements run on demand: how a tunnel settles after its remote moved or
// lost packets (make test-stickiness), and the controller's memory at the
// capacity target (make test-controller-memory). The tests set the gateway
// up through the API: the controller, deployed by make e2e-deploy, renders
// its pods and objects.
package restart

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

const (
	namespace     = "dialin-restart"
	gatewayName   = "main"
	keySecretName = "main-key"
	// daemonSetName and gatewayContainerName are the gateway's DaemonSet and
	// container as the controller renders them.
	daemonSetName        = "main-gateway"
	gatewayContainerName = "gateway"
	// callerName names the pod, on worker-2, from which the tests call the site.
	callerName = "caller"

	// The controller's Deployment, as make e2e-deploy installs it with the
	// chart and e2e/setup/chart-values.yaml (one replica), and the labels of
	// its pods.
	controllerNamespace = "cloud-dialin-system"
	controllerName      = "cloud-dialin-controller"
	controllerReplicas  = 1
	controllerSelector  = "app.kubernetes.io/name=cloud-dialin,app.kubernetes.io/component=controller"
	// controllerLeaseName names the Lease of the controller's leader election
	// (LeaderElectionID in cmd/controller).
	controllerLeaseName = "dialin.bluedynamics.eu"

	gatewayLabel = "dialin.bluedynamics.eu/gateway"
	gatewayNodes = 4
	// publicAddressAnnotation on a node is the address remotes dial to reach
	// it; kind's nodes have no ExternalIP the controller could use instead.
	publicAddressAnnotation = "dialin.bluedynamics.eu/public-address"

	wireguardPort = 51820
	nodePort      = 31820
	statusPort    = 8080
	metricsPort   = 9090

	// The second gateway of soloGateway, with a key and a NodePort of its own,
	// and its site.
	soloGatewayName   = "solo"
	soloKeySecretName = "solo-key"
	soloNodePort      = 31821
	soloSiteName      = "lone"

	gatewayTunnelAddress = "10.33.0.1"
	gatewayTunnelPrefix  = "/24"
	remoteKeepalive      = "15"
	// remotePathMTU is the path MTU between the remotes and the cluster, as
	// measured from a site behind a consumer internet line. The remotes'
	// WireGuard keeps its default MTU of 1420, so only the gateway's MSS
	// keeps their datagrams within it.
	remotePathMTU = "1452"
	// siteName names the site of remotes A and B, its Service and the prefix
	// of its EndpointSlices.
	siteName = "acme"
	// otherSiteName names the site of remote C and its Service.
	otherSiteName = "other"
	// isolationAllowedIPs are remote A's allowed IPs of the gateway peer: the
	// tunnel and kind's Service range, so that TestIsolation's packets to
	// them really enter the tunnel.
	isolationAllowedIPs = "10.33.0.0/24,10.96.0.0/12"
	// probeInterval is the gateway's probe interval. watchStable requires a
	// newer probe in every 5 s poll; at the default 5 s interval on the
	// prober's 1 s ticks some polls would see none. The webhook requires the
	// probe timeout, 2 s by default, to stay below the interval.
	probeInterval = 3 * time.Second
)

// sitePort is one port of the site: the port of its Service and the port at
// the remotes. The controller allocates its listener in the gateway pods
// (harness.gatewayPorts).
type sitePort struct {
	name                    string
	servicePort, targetPort int32
}

// sitePorts are the site's ports; the remote image serves both target ports.
var sitePorts = []sitePort{
	{name: "http", servicePort: 80, targetPort: 8080},
	{name: "alt", servicePort: 81, targetPort: 8081},
}

// otherSitePorts are the ports the setup gives the site other.
var otherSitePorts = sitePorts[:1:1]

// podLabels select the gateway pods the controller renders.
var podLabels = podLabelsOf(gatewayName)

// podLabelsOf returns the labels that select the pods of gateway.
func podLabelsOf(gateway string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":     "cloud-dialin-gateway",
		"app.kubernetes.io/instance": gateway,
	}
}

// setLoggerOnce gives controller-runtime its logger once per test binary.
var setLoggerOnce sync.Once

// harness is one test's view of the cluster, the gateway and the remotes.
type harness struct {
	cluster      string
	remoteImage  string // the image of the remotes and of the pods that call the site
	cs           kubernetes.Interface
	api          client.Client    // for the DialinGateway and the DialinSite
	gateway      string           // the gateway whose pods the tests restart
	gatewayPub   wgdev.Key        // the public key of the gateway, which the remotes' peer has
	gatewayPorts map[string]int32 // the site's gateway port per port name, from its status
	worker1      string           // the node whose gateway pod the tests restart
	worker1IP    netip.Addr       // its InternalIP: the gateway's public address and remote A's endpoint
	worker2      string           // the node of the caller pod
	worker3      string           // the node remote B dials, in the other zone
	worker4      string           // the node remote C dials, in worker-3's zone
	remoteA      *remote          // dials worker-1; the restart tests watch it
	remoteB      *remote          // dials worker-3
	remoteC      *remote          // dials worker-4, for the site other
	cilium       bool             // the cluster runs Cilium instead of kindnet and kube-proxy
	oldLog       *podLog          // the log of the gateway pod deleted last
}

// remote is one NAT'd remote of the site, a docker container on network kind.
type remote struct {
	name       string // the container's name
	node       string // the node it dials
	nodePort   int    // the gateway's NodePort it dials there
	address    string // its tunnel address
	body       string // the text its HTTP servers answer
	allowedIPs string // its allowed IPs of the gateway peer; "" for the image's default
	key        wgdev.PrivateKey
	pub        wgdev.Key
	ip         string // its address on docker network kind, once started
}

func newRemote(t *testing.T, name, node, address, body, allowedIPs string) *remote {
	t.Helper()
	key := generateKey(t)
	return &remote{
		name: name, node: node, nodePort: nodePort, address: address, body: body, allowedIPs: allowedIPs,
		key: key, pub: key.PublicKey(),
	}
}

// newHarness returns the test's view of the cluster without a change to it:
// the clients, the node names, worker-1's address and the CNI.
func newHarness(t *testing.T) *harness {
	t.Helper()
	cluster := requireEnv(t, "KIND_CLUSTER")
	remoteImage := requireEnv(t, "REMOTE_IMG")
	cs, api := newClients(t, cluster)
	h := &harness{
		cluster: cluster, remoteImage: remoteImage, cs: cs, api: api, gateway: gatewayName,
		worker1: cluster + "-worker", worker2: cluster + "-worker2", worker3: cluster + "-worker3",
		worker4: cluster + "-worker4",
	}
	h.worker1IP = h.nodeIP(t, h.worker1)
	h.cilium = h.hasCilium(t)
	return h
}

// setup creates the namespace afresh with the gateway's key Secret, the
// DialinGateway, the DialinSites acme, of remotes A and B, and other, of
// remote C, and the caller pod; the controller renders the gateway's pods and
// objects from them. It waits until the controller has accepted both sites,
// acme first, so that acme's gateway ports are the first of the range, and
// until the DaemonSet runs on all gateway nodes. It starts the remotes, and
// waits until worker-1's gateway reports remote A with ProbeOK.
// The remotes are removed when the test ends; the namespace stays for
// inspection until the next run.
func setup(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.remoteA = newRemote(t, "dialin-remote", h.worker1, "10.33.0.5", "remote-a", isolationAllowedIPs)
	h.remoteB = newRemote(t, "dialin-remote-b", h.worker3, "10.33.0.6", "remote-b", "")
	h.remoteC = newRemote(t, "dialin-remote-c", h.worker4, "10.33.0.7", "remote-c", "")
	gatewayKey := generateKey(t)
	h.gatewayPub = gatewayKey.PublicKey()

	for _, r := range h.remotes() {
		// A leftover remote is from an earlier run.
		_, _ = docker(t.Context(), "rm", "-f", r.name)
	}
	// A run that go test ended at its timeout ran no cleanup and leaves the
	// nodes it paused frozen.
	for _, node := range h.workers() {
		if err := unpauseNode(t.Context(), node); err != nil {
			t.Fatal(err)
		}
	}
	// A control case that ended before its cleanup leaves the controller
	// scaled to 0.
	if err := h.scaleController(t.Context(), controllerReplicas); err != nil {
		t.Fatal(err)
	}
	h.recreateNamespace(t, namespace)
	h.createKeySecret(t, keySecretName, gatewayKey)
	h.annotateGatewayNodes(t)
	h.createGateway(t)
	h.create(t, newSite(siteName, remotePeers(h.remoteA, h.remoteB), sitePorts))
	h.createPod(t, namespace, callerName, nil, h.worker2)
	h.gatewayPorts = h.waitSiteAccepted(t, siteName, sitePorts)
	h.create(t, newSite(otherSiteName, remotePeers(h.remoteC), otherSitePorts))
	otherPorts := h.waitSiteAccepted(t, otherSiteName, otherSitePorts)
	if err := h.waitRollout(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, r := range h.remotes() {
		h.startRemote(t, r, h.gatewayPub)
	}
	h.waitPodRunning(t, namespace, callerName)
	p := h.waitProbeOK(t, 60*time.Second)
	t.Logf("setup: %s on %s (%s), gateway ports %v (other: %v), remote A at %s, "+
		"worker-1's gateway reports endpoint %s, probeOK",
		namespace, h.worker1, h.worker1IP, h.gatewayPorts, otherPorts, h.remoteA.ip, p.Endpoint)
	return h
}

// restarting returns a view of h in which node is the node whose gateway pod
// the test restarts, for the helpers of the restart tests and the
// diagnostics, which look at worker1. It is for these only: the view's
// workers no longer include worker-1.
func (h *harness) restarting(t *testing.T, node string) *harness {
	t.Helper()
	view := *h
	view.worker1, view.worker1IP = node, h.nodeIP(t, node)
	return &view
}

// soloGateway creates a second gateway whose nodeSelector matches worker-2
// alone, so that its WireGuard Service has one pod's endpoint and no other
// (K47). It has a key and a NodePort of its own and the site lone with one
// remote, which dials worker-2; no remote of the setup does. It returns the
// view of h in which the second gateway's pod is the one the test restarts
// and its remote is remote A, once that pod reports the remote with ProbeOK.
// The gateway and its site are removed when the test ends.
func (h *harness) soloGateway(t *testing.T) *harness {
	t.Helper()
	solo := h.restarting(t, h.worker2)
	solo.gateway = soloGatewayName
	key := generateKey(t)
	solo.gatewayPub = key.PublicKey()
	r := newRemote(t, "dialin-remote-j", h.worker2, "10.33.0.80", "remote-j", "")
	r.nodePort = soloNodePort
	solo.remoteA = r
	// A leftover remote is from an earlier run.
	_, _ = docker(t.Context(), "rm", "-f", r.name)

	gw := &v1alpha1.DialinGateway{
		Name:      soloGatewayName,
		Namespace: namespace,
		Spec: v1alpha1.DialinGatewaySpec{
			NodeSelector:        map[string]string{corev1.LabelHostname: h.worker2},
			TunnelAddress:       gatewayTunnelAddress + gatewayTunnelPrefix,
			Service:             v1alpha1.GatewayService{NodePort: new(int32(soloNodePort))},
			PrivateKeySecretRef: &corev1.LocalObjectReference{Name: soloKeySecretName},
			Probe:               v1alpha1.ProbeSpec{Interval: &metav1.Duration{Duration: probeInterval}},
		},
	}
	site := newSite(soloSiteName, remotePeers(r), sitePorts)
	site.Spec.GatewayRef.Name = soloGatewayName
	t.Cleanup(func() {
		// t.Context() has ended by now.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, obj := range []client.Object{site, gw} {
			if err := h.api.Delete(ctx, obj); client.IgnoreNotFound(err) != nil {
				t.Errorf("delete %T %s: %v", obj, obj.GetName(), err)
			}
		}
	})
	h.createKeySecret(t, soloKeySecretName, key)
	h.create(t, gw)
	h.create(t, site)
	ports := h.waitSiteAccepted(t, soloSiteName, sitePorts)
	pod := solo.waitNewRunningPod(t, h.worker2, "") // no pod has an empty UID
	h.startRemote(t, r, solo.gatewayPub)
	p := solo.waitProbeOK(t, 60*time.Second)
	t.Logf("setup: gateway %s has the one pod %s on %s, NodePort %d; gateway ports of %s: %v, remote at %s, "+
		"endpoint %s, probeOK", soloGatewayName, pod.Name, h.worker2, soloNodePort, soloSiteName, ports, r.ip, p.Endpoint)
	return solo
}

// newClients returns the clients for the context of the kind cluster: one
// for the built-in kinds and one for the DialinGateway and the DialinSite.
func newClients(t *testing.T, cluster string) (kubernetes.Interface, client.Client) {
	t.Helper()
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(),
		&clientcmd.ConfigOverrides{CurrentContext: "kind-" + cluster},
	).ClientConfig()
	if err != nil {
		t.Fatalf("kubeconfig for context kind-%s: %v", cluster, err)
	}
	// client-go's default of 5 requests per second would throttle the
	// 100 ms polls that time a slice's deletion.
	cfg.QPS, cfg.Burst = 50, 100
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatalf("kubernetes client: %v", err)
	}
	// Without a logger, controller-runtime's client prints a stack trace
	// 30 s after its first use.
	setLoggerOnce.Do(func() { ctrllog.SetLogger(zap.New(zap.WriteTo(os.Stderr))) })
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	api, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatalf("client for the dialin API: %v", err)
	}
	return cs, api
}

func (h *harness) remotes() []*remote { return []*remote{h.remoteA, h.remoteB, h.remoteC} }

// workers returns the gateway nodes, worker-1 first.
func (h *harness) workers() []string { return []string{h.worker1, h.worker2, h.worker3, h.worker4} }

// shortNode returns a gateway node's name as the logs and the measure: lines
// print it, "worker-1" to "worker-4". The nodes' own names carry the
// cluster's name, which differs from CNI to CNI. Another name stays as it
// is.
func (h *harness) shortNode(node string) string {
	if i := slices.Index(h.workers(), node); i >= 0 {
		return fmt.Sprintf("worker-%d", i+1)
	}
	return node
}

// shortNodes returns nodes, each named as shortNode names it.
func (h *harness) shortNodes(nodes []string) []string {
	short := make([]string, 0, len(nodes))
	for _, node := range nodes {
		short = append(short, h.shortNode(node))
	}
	return short
}

func requireEnv(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Fatalf("%s is not set; run the tests with make test-e2e, test-restart or test-dataplane", name)
	}
	return v
}

func generateKey(t *testing.T) wgdev.PrivateKey {
	t.Helper()
	k, err := wgdev.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// docker runs the docker CLI and returns its combined output.
func docker(ctx context.Context, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, "docker", args...).CombinedOutput()
}

func (h *harness) nodeIP(t *testing.T, node string) netip.Addr {
	t.Helper()
	n, err := h.cs.CoreV1().Nodes().Get(t.Context(), node, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get node %s: %v", node, err)
	}
	for _, a := range n.Status.Addresses {
		if a.Type == corev1.NodeInternalIP {
			ip, err := netip.ParseAddr(a.Address)
			if err != nil {
				t.Fatalf("node %s: InternalIP %q: %v", node, a.Address, err)
			}
			return ip
		}
	}
	t.Fatalf("node %s has no InternalIP", node)
	return netip.Addr{}
}

func (h *harness) hasCilium(t *testing.T) bool {
	t.Helper()
	_, err := h.cs.AppsV1().DaemonSets("kube-system").Get(t.Context(), "cilium", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false
	}
	if err != nil {
		t.Fatalf("look for the cilium DaemonSet: %v", err)
	}
	return true
}

// recreateNamespace deletes a leftover namespace name, waits until it is
// gone, and creates it.
func (h *harness) recreateNamespace(t *testing.T, name string) {
	t.Helper()
	ctx := t.Context()
	nss := h.cs.CoreV1().Namespaces()
	if err := nss.Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		t.Fatalf("delete namespace %s: %v", name, err)
	}
	err := wait.PollUntilContextTimeout(ctx, time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		_, err := nss.Get(ctx, name, metav1.GetOptions{})
		return apierrors.IsNotFound(err), nil
	})
	if err != nil {
		t.Fatalf("namespace %s not gone within 3 min: %v", name, err)
	}
	ns := &corev1.Namespace{Name: name}
	if _, err := nss.Create(ctx, ns, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create namespace %s: %v", name, err)
	}
}

// createKeySecret creates the Secret name that a DialinGateway refers to,
// with the gateway's private key as `wg genkey` prints it.
func (h *harness) createKeySecret(t *testing.T, name string, key wgdev.PrivateKey) {
	t.Helper()
	secret := &corev1.Secret{
		Name:       name,
		Namespace:  namespace,
		StringData: map[string]string{"privateKey": key.Base64()},
	}
	if _, err := h.cs.CoreV1().Secrets(namespace).Create(t.Context(), secret, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create key Secret %s: %v", name, err)
	}
}

// annotateGatewayNodes sets the public address of every gateway node to its
// InternalIP, which the remotes on docker network kind dial. The value stays
// the same from run to run, so a running gateway pod never sees it change.
func (h *harness) annotateGatewayNodes(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	nodes, err := h.cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{LabelSelector: gatewayLabel + "=" + gatewayName})
	if err != nil {
		t.Fatalf("list the gateway nodes: %v", err)
	}
	if len(nodes.Items) != gatewayNodes {
		t.Fatalf("%d nodes have the label %s=%s, want %d", len(nodes.Items), gatewayLabel, gatewayName, gatewayNodes)
	}
	for _, n := range nodes.Items {
		patch, err := json.Marshal(map[string]any{"metadata": map[string]any{
			"annotations": map[string]string{publicAddressAnnotation: h.nodeIP(t, n.Name).String()},
		}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = h.cs.CoreV1().Nodes().Patch(ctx, n.Name, types.MergePatchType, patch, metav1.PatchOptions{})
		if err != nil {
			t.Fatalf("annotate node %s: %v", n.Name, err)
		}
	}
}

// createGateway creates the DialinGateway on the gateway nodes with the key
// Secret.
func (h *harness) createGateway(t *testing.T) {
	t.Helper()
	h.create(t, &v1alpha1.DialinGateway{
		Name:      gatewayName,
		Namespace: namespace,
		Spec: v1alpha1.DialinGatewaySpec{
			NodeSelector:        map[string]string{gatewayLabel: gatewayName},
			TunnelAddress:       gatewayTunnelAddress + gatewayTunnelPrefix,
			PrivateKeySecretRef: &corev1.LocalObjectReference{Name: keySecretName},
			Probe:               v1alpha1.ProbeSpec{Interval: &metav1.Duration{Duration: probeInterval}},
		},
	})
}

// sitePeer returns r's peer in a DialinSite.
func (r *remote) sitePeer() v1alpha1.SitePeer {
	return v1alpha1.SitePeer{PublicKey: r.pub.String(), Address: r.address}
}

// remotePeers returns a site's peers for the remotes rs.
func remotePeers(rs ...*remote) []v1alpha1.SitePeer {
	peers := make([]v1alpha1.SitePeer, 0, len(rs))
	for _, r := range rs {
		peers = append(peers, r.sitePeer())
	}
	return peers
}

// newSite returns the DialinSite name of the gateway with the peers and the
// ports.
func newSite(name string, peers []v1alpha1.SitePeer, ports []sitePort) *v1alpha1.DialinSite {
	specPorts := make([]v1alpha1.SitePort, 0, len(ports))
	for _, p := range ports {
		specPorts = append(specPorts, v1alpha1.SitePort{Name: p.name, Port: p.servicePort, TargetPort: p.targetPort})
	}
	return &v1alpha1.DialinSite{
		Name:      name,
		Namespace: namespace,
		Spec: v1alpha1.DialinSiteSpec{
			GatewayRef: v1alpha1.GatewayReference{Name: gatewayName},
			Peers:      peers,
			Ports:      specPorts,
		},
	}
}

// create creates obj. Right after the controller has started, its webhook
// may not answer yet, and the API server fails the call with an internal
// error, ServiceUnavailable or a timeout, depending on its version; such a
// call is retried for up to 2 min.
func (h *harness) create(t *testing.T, obj client.Object) {
	t.Helper()
	var lastErr error
	err := wait.PollUntilContextTimeout(t.Context(), 2*time.Second, 2*time.Minute, true,
		func(ctx context.Context) (bool, error) {
			lastErr = h.api.Create(ctx, obj)
			if apierrors.IsInternalError(lastErr) || apierrors.IsServiceUnavailable(lastErr) ||
				apierrors.IsTimeout(lastErr) || apierrors.IsServerTimeout(lastErr) {
				return false, nil
			}
			return true, lastErr
		})
	if err != nil {
		t.Fatalf("create %T %s: %v (last error %v)", obj, obj.GetName(), err, lastErr)
	}
}

// waitSiteAccepted waits until the controller has accepted the site name
// with a gateway port for each of ports, and returns the site's gateway port
// per port name.
func (h *harness) waitSiteAccepted(t *testing.T, name string, ports []sitePort) map[string]int32 {
	t.Helper()
	var (
		last     v1alpha1.DialinSiteStatus
		lastErr  error
		accepted map[string]int32
	)
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, 2*time.Minute, true,
		func(ctx context.Context) (bool, error) {
			site := &v1alpha1.DialinSite{}
			if lastErr = h.api.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, site); lastErr != nil {
				return false, nil
			}
			last = site.Status
			if !meta.IsStatusConditionTrue(site.Status.Conditions, v1alpha1.ConditionAccepted) {
				return false, nil
			}
			allocated := map[string]int32{}
			for _, p := range site.Status.Ports {
				allocated[p.Name] = p.GatewayPort
			}
			for _, p := range ports {
				if allocated[p.name] == 0 {
					return false, nil
				}
			}
			accepted = allocated
			return true, nil
		})
	if err != nil {
		h.logController(t.Context(), t)
		t.Fatalf("site %s not accepted with a gateway port per port within 2 min: %v (last status %+v, last error %v)",
			name, err, last, lastErr)
	}
	return accepted
}

// waitRollout waits until the DaemonSet runs its current template, ready, on
// every gateway node.
func (h *harness) waitRollout(ctx context.Context) error {
	var (
		last    appsv1.DaemonSetStatus
		lastErr error
	)
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 5*time.Minute, true, func(ctx context.Context) (bool, error) {
		ds, err := h.cs.AppsV1().DaemonSets(namespace).Get(ctx, daemonSetName, metav1.GetOptions{})
		if err != nil {
			lastErr = err
			return false, nil
		}
		s := ds.Status
		last, lastErr = s, nil
		return s.ObservedGeneration >= ds.Generation && s.DesiredNumberScheduled == gatewayNodes &&
			s.UpdatedNumberScheduled == gatewayNodes && s.NumberReady == gatewayNodes &&
			s.NumberAvailable == gatewayNodes, nil
	})
	if err != nil {
		return fmt.Errorf("DaemonSet %s not rolled out on %d nodes within 5 min: %w (last status %+v, last error %v)",
			daemonSetName, gatewayNodes, err, last, lastErr)
	}
	return nil
}

// startRemote starts the NAT'd remote r on docker network kind, dialling
// r's NodePort on r's node, and removes it when the test ends.
func (h *harness) startRemote(t *testing.T, r *remote, gatewayPub wgdev.Key) {
	t.Helper()
	t.Cleanup(func() {
		// t.Context() has ended by now.
		if out, err := docker(context.Background(), "rm", "-f", r.name); err != nil {
			t.Logf("remove remote %s: %v: %s", r.name, err, out)
		}
	})
	ctx := t.Context()
	endpoint := netip.AddrPortFrom(h.nodeIP(t, r.node), uint16(r.nodePort)).String()
	args := []string{"run", "-d", "--name", r.name, "--privileged", "--network", "kind",
		"-e", "REMOTE_PRIVATE_KEY=" + r.key.Base64(),
		"-e", "GATEWAY_PUBLIC_KEY=" + gatewayPub.String(),
		"-e", "GATEWAY_ENDPOINT=" + endpoint,
		"-e", "TUNNEL_ADDRESS=" + r.address + "/24",
		"-e", "GATEWAY_TUNNEL_ADDRESS=" + gatewayTunnelAddress,
		"-e", "KEEPALIVE=" + remoteKeepalive,
		"-e", "SITE_BODY=" + r.body,
		"-e", "PATH_MTU=" + remotePathMTU,
	}
	if r.allowedIPs != "" {
		args = append(args, "-e", "ALLOWED_IPS="+r.allowedIPs)
	}
	out, err := docker(ctx, append(args, h.remoteImage)...)
	if err != nil {
		t.Fatalf("start remote %s: %v: %s", r.name, err, out)
	}
	err = wait.PollUntilContextTimeout(ctx, time.Second, 30*time.Second, true, func(ctx context.Context) (bool, error) {
		_, err := docker(ctx, "exec", r.name, "test", "-f", "/tmp/ready")
		return err == nil, nil
	})
	if err != nil {
		logs, _ := docker(ctx, "logs", r.name)
		t.Fatalf("remote %s not ready within 30 s: %v\n%s", r.name, err, logs)
	}
	out, err = docker(ctx, "inspect", "-f", "{{.NetworkSettings.Networks.kind.IPAddress}}", r.name)
	if err != nil {
		t.Fatalf("inspect remote %s: %v: %s", r.name, err, out)
	}
	r.ip = strings.TrimSpace(string(out))
	t.Logf("setup: remote %s (%s) at %s dials %s", r.name, r.address, r.ip, endpoint)
}

// createPod creates the pod name with labels in namespace ns on node. It
// runs the remote image idle, so that the tests can call the site from it
// with its tools. The caller pod is in the gateway's namespace, whose pods
// the gateway's NetworkPolicy admits to the site's ports when the site sets
// no allowedFrom.
func (h *harness) createPod(t *testing.T, ns, name string, labels map[string]string, node string) {
	t.Helper()
	pod := &corev1.Pod{
		Name:      name,
		Namespace: ns,
		Labels:    labels,
		Spec: corev1.PodSpec{
			NodeName: node,
			// sleep ignores SIGTERM, so the default grace period would only
			// delay the next run's namespace delete.
			TerminationGracePeriodSeconds: new(int64(0)),
			Containers: []corev1.Container{{
				Name:            name,
				Image:           h.remoteImage,
				ImagePullPolicy: corev1.PullIfNotPresent,
				Command:         []string{"sleep", "infinity"},
			}},
		},
	}
	if _, err := h.cs.CoreV1().Pods(ns).Create(t.Context(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create pod %s/%s: %v", ns, name, err)
	}
}

// waitPodRunning waits until the pod name in namespace ns runs.
func (h *harness) waitPodRunning(t *testing.T, ns, name string) {
	t.Helper()
	var (
		last    corev1.PodStatus
		lastErr error
	)
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, 2*time.Minute, true,
		func(ctx context.Context) (bool, error) {
			p, err := h.cs.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				lastErr = err
				return false, nil
			}
			last, lastErr = p.Status, nil
			return p.Status.Phase == corev1.PodRunning, nil
		})
	if err != nil {
		t.Fatalf("pod %s/%s not running within 2 min: %v (last status %+v, last error %v)", ns, name, err, last, lastErr)
	}
}
