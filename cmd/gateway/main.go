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

// Command gateway runs the userspace WireGuard gateway.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
	"github.com/bluedynamics/cloud-dialin/internal/addrstate"
	"github.com/bluedynamics/cloud-dialin/internal/epslices"
	"github.com/bluedynamics/cloud-dialin/internal/gateway"
	"github.com/bluedynamics/cloud-dialin/internal/netstack"
	"github.com/bluedynamics/cloud-dialin/internal/render"
	"github.com/bluedynamics/cloud-dialin/internal/sites"
	"github.com/bluedynamics/cloud-dialin/internal/source"
	"github.com/bluedynamics/cloud-dialin/internal/wgdev"
)

const (
	shutdownTimeout = 5 * time.Second
	// readHeaderTimeout bounds how long a client may take to send its request
	// headers to the status and the metrics server.
	readHeaderTimeout = 5 * time.Second
	// apiTimeout bounds every API request but the source's watches, also the
	// address-state saves, whose context has no deadline. It is also the
	// per-attempt load timeout, so a hung request costs one load attempt, not
	// the whole load budget.
	apiTimeout = 3 * time.Second
	// apiQPS and apiBurst lift client-go's default of 5 requests per second:
	// at that rate the slices of 500 sites would take 100 s to write.
	apiQPS   = 50
	apiBurst = 100
	// keyRetry is the pause between two attempts to read the key Secret.
	keyRetry = 2 * time.Second
	// waitWarnInterval is how often the start logs that it still waits for
	// this node's entry in the gateway's status.
	waitWarnInterval = 30 * time.Second
)

// applyRetry is the pause after a failed Apply before the next attempt
// (R26); tests shorten it.
var applyRetry = 5 * time.Second

func main() {
	cfg, err := parseConfig(os.Args[1:])
	switch {
	case errors.Is(err, flag.ErrHelp):
		os.Exit(0)
	case errors.Is(err, errBadFlags):
		os.Exit(2)
	case err != nil:
		fmt.Fprintln(os.Stderr, "gateway:", err)
		os.Exit(2)
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.logLevel}))
	netstack.SetLogger(log)
	// The source's cache runs on client-go, which logs through klog, and on
	// controller-runtime, which logs through logr: both go to the JSON log.
	klog.SetSlogLogger(log)
	ctrllog.SetLogger(klog.Background())

	signals, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-signals.Done()
		// Item 7: from the first signal on, a second one ends the process at
		// once. stop comes before the run sees the signal, so the second
		// signal cannot meet the handler.
		stop()
		cancel()
	}()
	restCfg, err := restConfig()
	if err != nil {
		log.Error("gateway failed", "error", err)
		os.Exit(1)
	}
	if err := run(ctx, cfg, restCfg, log); err != nil {
		log.Error("gateway failed", "error", err)
		os.Exit(1)
	}
}

// restConfig reaches the API server from the pod, or with the kubeconfig
// $KUBECONFIG names when it is set, as for a gateway run outside a cluster.
func restConfig() (*rest.Config, error) {
	if path := os.Getenv("KUBECONFIG"); path != "" {
		return clientcmd.BuildConfigFromFlags("", path)
	}
	return rest.InClusterConfig()
}

// run serves the status and the metrics endpoint next to the gateway until
// ctx ends, this node's entry in the gateway's status changes, or one of the
// servers or the gateway fails. The servers start first, so that /readyz
// answers 503 and /healthz 200 while the start waits for the API; they stop
// only after the gateway's Run returned, so that they answer while the
// gateway drains.
func run(ctx context.Context, cfg config, restCfg *rest.Config, log *slog.Logger) error {
	var status handlerSwitch
	status.set(startingHandler())
	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	metricsMux := http.NewServeMux()
	metricsMux.Handle("GET /metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
	servers := map[string]*http.Server{
		"status server":  {Addr: cfg.statusAddress, Handler: &status, ReadHeaderTimeout: readHeaderTimeout},
		"metrics server": {Addr: cfg.metricsAddress, Handler: metricsMux, ReadHeaderTimeout: readHeaderTimeout},
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	serveErrs := make(chan error, len(servers))
	for name, srv := range servers {
		go func() {
			err := srv.ListenAndServe()
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			} else {
				err = fmt.Errorf("%s: %w", name, err)
			}
			serveErrs <- err
			cancel()
		}()
	}

	runErr := serveGateway(ctx, cancel, cfg, restCfg, log, func(gw *gateway.Gateway) {
		registry.MustRegister(gw.Collector())
		status.set(gw.Handler())
	})
	cancel()
	sctx, scancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer scancel()
	for name, srv := range servers {
		if err := srv.Shutdown(sctx); err != nil {
			log.Warn("server shutdown", "server", name, "error", err)
		}
	}
	// A listen failure outranks the cancellation it caused in Run.
	var serveErr error
	for range servers {
		serveErr = errors.Join(serveErr, <-serveErrs)
	}
	if serveErr != nil {
		return serveErr
	}
	return runErr
}

// serveGateway runs the start sequence and then the gateway, until ctx ends.
// publish receives the gateway before it runs. Next to the gateway one
// goroutine applies the sites after every change of the source, and another
// calls end, which ends the run the way SIGTERM does, when this node's entry
// in the gateway's status changes (C30). A ctx that ends during the start
// returns nil: there is nothing to drain yet.
func serveGateway(ctx context.Context, end context.CancelFunc, cfg config, restCfg *rest.Config,
	log *slog.Logger, publish func(*gateway.Gateway)) error {
	st, err := start(ctx, cfg, restCfg, log)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	gw, err := gateway.New(st.opts)
	if err != nil {
		return err
	}
	publish(gw)
	var wg sync.WaitGroup
	wg.Go(func() { followSites(ctx, gw.Apply, st.src.Sites, st.opts.Sites, st.siteChanges, log) })
	wg.Go(func() { followEndpoint(ctx, st.src.Endpoint, st.endpointChanges, st.endpoint, end, cfg, log) })
	err = gw.Run(ctx)
	end()
	wg.Wait()
	return err
}

// started is what the start sequence hands to the run.
type started struct {
	opts     gateway.Options
	src      *source.Source
	endpoint source.Endpoint // this node's entry when the pod started
	// siteChanges and endpointChanges are the source's Changed channels of
	// the two goroutines next to the gateway. They were taken before the
	// start read the source, so no change after the read is lost.
	siteChanges, endpointChanges <-chan struct{}
}

// start does the start sequence up to gateway.New:
//
//  1. read the key Secret, retrying every keyRetry;
//  2. start the source and wait for its first sync;
//  3. wait for this node's entry in the gateway's status.endpoints and, with
//     --state-key=address, for its address (C30);
//  4. choose the address-state store (see chooseStore);
//
// and returns the gateway's options with the source's sites and the entry's
// zone. A pod whose entry exists starts so without the controller (Review
// Focus 3).
func start(ctx context.Context, cfg config, restCfg *rest.Config, log *slog.Logger) (*started, error) {
	mtu, err := tunnelMTU()
	if err != nil {
		return nil, err
	}
	apiCfg := rest.CopyConfig(restCfg)
	apiCfg.Timeout = apiTimeout
	apiCfg.QPS, apiCfg.Burst = apiQPS, apiBurst
	client, err := kubernetes.NewForConfig(apiCfg)
	if err != nil {
		return nil, fmt.Errorf("kubernetes client: %w", err)
	}
	key, err := readKey(ctx, client, cfg, log)
	if err != nil {
		return nil, err
	}
	// Without apiCfg's timeout, which would cut the cache's watches.
	src, err := source.New(source.Options{
		Config: restCfg, Namespace: cfg.namespace, Gateway: cfg.gatewayName, Node: cfg.nodeName, Logger: log,
	})
	if err != nil {
		return nil, err
	}
	if err := src.Start(ctx); err != nil {
		return nil, err
	}
	st := &started{src: src, siteChanges: src.Changed(), endpointChanges: src.Changed()}
	if st.endpoint, err = awaitEndpoint(ctx, src.Endpoint, st.endpointChanges, cfg, log); err != nil {
		return nil, err
	}
	owner := gatewayOwner(cfg.gatewayName, src.GatewayUID())
	store, takeover := chooseStore(cfg, client, st.endpoint, owner, log)
	identity := newIdentity(cfg.podName)
	log.Info("gateway starting", "pod", cfg.podName, "holder", identity, "node", cfg.nodeName, "zone", st.endpoint.Zone,
		"tunnelMTU", mtu)
	st.opts = options(cfg, key, client)
	st.opts.Device.MTU = mtu
	st.opts.Sites, st.opts.Zone, st.opts.Owner = src.Sites(), st.endpoint.Zone, owner
	st.opts.Store, st.opts.Takeover, st.opts.Identity = store, takeover, identity
	st.opts.Logger = log
	return st, nil
}

// tunnelMTU derives the tunnel MTU from the pod's route to the internet.
func tunnelMTU() (int, error) {
	route, err := wgdev.InternetRouteMTU(wgdev.RouteMTU)
	if err != nil {
		return 0, err
	}
	return wgdev.TunnelMTU(route)
}

// options are the gateway's options from the flags.
func options(cfg config, key wgdev.PrivateKey, client kubernetes.Interface) gateway.Options {
	return gateway.Options{
		Device:                wgdev.Config{PrivateKey: key, ListenPort: cfg.listenPort, Address: cfg.tunnelAddress},
		Client:                client,
		Gateway:               cfg.gatewayName,
		Namespace:             cfg.namespace,
		Node:                  cfg.nodeName,
		PodIP:                 cfg.podIP,
		TakeoverDeadline:      cfg.takeoverDeadline,
		PeerIdleTimeout:       cfg.peerIdleTimeout,
		ProbeInterval:         cfg.probeInterval,
		ProbeTimeout:          cfg.probeTimeout,
		ProbeFailureThreshold: cfg.probeFailureThreshold,
		LeaseDuration:         cfg.leaseDuration,
		LeaseRenewInterval:    cfg.leaseRenewInterval,
		ProxyDialTimeout:      cfg.proxyDialTimeout,
		MaxConnections:        cfg.maxConnections,
		StateInterval:         cfg.stateInterval,
		LoadAttemptTimeout:    apiTimeout,
		DrainDelay:            cfg.drainDelay,
		DrainTimeout:          cfg.drainTimeout,
		NoPeerMetrics:         cfg.noPeerMetrics,
	}
}

// readKey reads the private key from the key Secret, retrying every keyRetry
// until it succeeds or ctx ends: the controller may not have created the
// Secret or the pod's Role yet. The pod's Role allows only get on the
// Secret. No log line carries the key.
func readKey(ctx context.Context, client kubernetes.Interface, cfg config, log *slog.Logger) (wgdev.PrivateKey, error) {
	for {
		key, err := getKey(ctx, client, cfg.namespace, cfg.privateKeySecret)
		if err == nil {
			return key, nil
		}
		log.Warn("read the private key failed, retrying", "secret", cfg.privateKeySecret, "error", err)
		select {
		case <-ctx.Done():
			return wgdev.PrivateKey{}, ctx.Err()
		case <-time.After(keyRetry):
		}
	}
}

// getKey reads the private key from the Secret name once.
func getKey(ctx context.Context, client kubernetes.Interface, namespace, name string) (wgdev.PrivateKey, error) {
	secret, err := client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return wgdev.PrivateKey{}, err
	}
	data, ok := secret.Data[render.PrivateKeyData]
	if !ok {
		return wgdev.PrivateKey{}, fmt.Errorf("secret %s has no key %s", name, render.PrivateKeyData)
	}
	key, err := wgdev.ParsePrivateKey(string(data))
	if err != nil {
		// The error never contains the key.
		return wgdev.PrivateKey{}, fmt.Errorf("secret %s, key %s: %w", name, render.PrivateKeyData, err)
	}
	return key, nil
}

// awaitEndpoint returns this node's entry in the gateway's status.endpoints
// once it exists and, with --state-key=address, has an address. It reads the
// entry after every value of changes, and logs a warning every
// waitWarnInterval while it waits.
func awaitEndpoint(ctx context.Context, endpoint func() (source.Endpoint, bool), changes <-chan struct{},
	cfg config, log *slog.Logger) (source.Endpoint, error) {
	needAddress := cfg.stateKey == stateKeyAddress
	warn := time.NewTicker(waitWarnInterval)
	defer warn.Stop()
	logged := false
	for {
		ep, ok := endpoint()
		reason := "no entry for the node"
		switch {
		case ok && (!needAddress || ep.Address.IsValid()):
			return ep, nil
		case ok:
			reason = "the node's entry has no address"
		}
		if !logged {
			log.Info("waiting for this node's entry in the gateway's status", "node", cfg.nodeName, "reason", reason)
			logged = true
		}
		select {
		case <-ctx.Done():
			return source.Endpoint{}, ctx.Err()
		case <-changes:
		case <-warn.C:
			log.Warn("still waiting for this node's entry in the gateway's status", "node", cfg.nodeName,
				"reason", reason)
		}
	}
}

// gatewayOwner is the owner reference to the gateway that the Lease, the
// address-state ConfigMap and the slice of the WireGuard Service get, nil
// without a UID. It does not block the gateway's deletion, which would need
// update permission on the gateway's finalizers (K3).
func gatewayOwner(name string, uid types.UID) *metav1.OwnerReference {
	if uid == "" {
		return nil
	}
	return &metav1.OwnerReference{
		APIVersion: v1alpha1.GroupVersion.String(), Kind: "DialinGateway", Name: name, UID: uid,
	}
}

// chooseStore returns the address-state store and whether the takeover is
// on. A node whose public address another node of the gateway shares keeps
// no state and takes nothing over: the two pods would overwrite each other's
// state and dial each other's peers. Otherwise the state lives in the
// ConfigMap of the public address or, with --state-key=node, of the node,
// owned by the gateway.
func chooseStore(cfg config, client kubernetes.Interface, ep source.Endpoint, owner *metav1.OwnerReference,
	log *slog.Logger) (addrstate.Store, bool) {
	if ep.DuplicateAddress {
		log.Warn("another node of the gateway has this node's public address: starting without address state "+
			"and without takeover", "node", cfg.nodeName, "publicAddress", ep.Address)
		return addrstate.Discard, false
	}
	name := addrstate.ConfigMapName(cfg.gatewayName, ep.Address)
	if cfg.stateKey == stateKeyNode {
		name = addrstate.NodeConfigMapName(cfg.gatewayName, cfg.nodeName)
	}
	return &addrstate.ConfigMapStore{
		Client: client, Namespace: cfg.namespace, Gateway: cfg.gatewayName, Name: name, Owner: owner,
	}, cfg.takeover
}

// followSites applies the source's sites after every value of changes, until
// ctx ends or the gateway stops. applied is the configuration the gateway
// started with. Most changes, such as another node's entry or a site's
// status, leave the sites as Translate gives them; a configuration equal to
// the one applied last without error is not applied again (R47). A failed
// Apply is logged and tried again every applyRetry until one succeeds, also
// without a change (R26). After a failure the gateway's state is unknown, so
// the next configuration is applied even when it equals the one applied
// last. A change whose configuration equals the one that just failed waits
// for the retry, so that a stream of changes that leave it as it is, such as
// status writes, does not become a stream of failing Applies and Error lines.
func followSites(ctx context.Context, apply func(sites.Config) error, read func() sites.Config,
	applied sites.Config, changes <-chan struct{}, log *slog.Logger) {
	var retry <-chan time.Time
	known := true            // the gateway serves applied
	var failed *sites.Config // the configuration whose Apply failed last, until one succeeds
	for {
		retrying := false
		select {
		case <-ctx.Done():
			return
		case <-changes:
		case <-retry:
			retrying = true
		}
		cfg := read()
		if known && reflect.DeepEqual(cfg, applied) {
			continue
		}
		if !retrying && failed != nil && reflect.DeepEqual(cfg, *failed) {
			continue
		}
		err := apply(cfg)
		switch {
		case errors.Is(err, gateway.ErrStopped):
			return
		case err != nil:
			log.Error("apply the sites failed, retrying", "error", err)
			retry, known, failed = time.After(applyRetry), false, &cfg
		default:
			retry, known, failed, applied = nil, true, nil, cfg
		}
	}
}

// followEndpoint reads this node's entry after every value of changes and
// compares it with started, the entry the pod started with. When it differs
// (see endpointChanged), it logs the field and calls end, which drains the
// gateway; the process then exits with code 0 and the kubelet starts it again
// with the new values (C30). A missing entry is no change: the DaemonSet
// removes the pod when its node leaves the gateway.
func followEndpoint(ctx context.Context, endpoint func() (source.Endpoint, bool), changes <-chan struct{},
	started source.Endpoint, end func(), cfg config, log *slog.Logger) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-changes:
		}
		now, ok := endpoint()
		if !ok {
			continue
		}
		if field, changed := endpointChanged(cfg.stateKey, started, now); changed {
			log.Warn("this node's entry in the gateway's status changed: draining, to start again with it",
				"node", cfg.nodeName, "field", field)
			end()
			return
		}
	}
}

// endpointChanged returns the first of address, zone and duplicateAddress
// that differs between started and now. The address counts only with
// --state-key=address, where it names the state store (C30): with
// --state-key=node a load balancer's new or first IP would drain every pod
// at once for nothing (R45).
func endpointChanged(stateKey string, started, now source.Endpoint) (field string, changed bool) {
	switch {
	case stateKey == stateKeyAddress && started.Address != now.Address:
		return "address", true
	case started.Zone != now.Zone:
		return "zone", true
	case started.DuplicateAddress != now.DuplicateAddress:
		return "duplicateAddress", true
	}
	return "", false
}

// handlerSwitch serves with the handler set last.
type handlerSwitch struct{ h atomic.Pointer[http.Handler] }

func (s *handlerSwitch) set(h http.Handler) { s.h.Store(&h) }

func (s *handlerSwitch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	(*s.h.Load()).ServeHTTP(w, r)
}

// startingHandler answers until the gateway exists: alive, so that the
// kubelet does not restart a pod that waits for the API, and not ready.
func startingHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "starting", http.StatusServiceUnavailable)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("starting\n"))
	})
	return mux
}

// newIdentity returns the identity of this start of the pod: its name, "-"
// and six random hex digits, passed through epslices.LabelValue. A container
// that restarts in place keeps the pod's name, so only the suffix keeps the
// other pods' deletes for its previous start off its fresh slices (C20).
func newIdentity(pod string) string {
	suffix := make([]byte, 3)
	_, _ = rand.Read(suffix) // never fails: crypto/rand crashes the program instead
	return epslices.LabelValue(pod + "-" + hex.EncodeToString(suffix))
}
