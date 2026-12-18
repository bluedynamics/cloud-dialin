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

package main

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/netip"
	"time"
)

// The values of --state-key: the address state is kept per public address,
// or per node behind a load balancer, where all nodes share one address.
const (
	stateKeyAddress = "address"
	stateKeyNode    = "node"
)

// config holds the parsed command line of the gateway.
type config struct {
	gatewayName           string
	namespace             string
	nodeName              string
	podName               string
	podIP                 netip.Addr
	privateKeySecret      string
	stateKey              string
	tunnelAddress         netip.Prefix
	listenPort            int
	statusAddress         string
	metricsAddress        string
	takeover              bool
	takeoverDeadline      time.Duration
	peerIdleTimeout       time.Duration
	probeInterval         time.Duration
	probeTimeout          time.Duration
	probeFailureThreshold int
	leaseDuration         time.Duration
	leaseRenewInterval    time.Duration
	proxyDialTimeout      time.Duration
	maxConnections        int
	stateInterval         time.Duration
	drainDelay            time.Duration
	drainTimeout          time.Duration
	noPeerMetrics         bool
	logLevel              slog.Level
}

// errBadFlags marks an error of the flag parser. The FlagSet has already
// written it and the usage to stderr, so main must not print it again.
var errBadFlags = errors.New("bad flags")

// parseConfig parses args (without the program name). It returns the parser's
// errors instead of exiting, so a test of a bad flag fails alone and does not
// end the test binary, which would leave envtest's processes behind. --help
// returns flag.ErrHelp, a bad flag an error that matches errBadFlags; the
// FlagSet has printed both. A missing required flag or an invalid value is
// returned as an error naming the flag, unprinted.
func parseConfig(args []string) (config, error) {
	var (
		c          config
		podIP      string
		logLevel   string
		peerDetail bool
	)
	fs := flag.NewFlagSet("gateway", flag.ContinueOnError)
	fs.StringVar(&c.gatewayName, "gateway-name", "", "Name of the DialinGateway the pod serves (required).")
	fs.StringVar(&c.namespace, "namespace", "", "Namespace of the gateway and its sites (required).")
	fs.StringVar(&c.nodeName, "node-name", "", "Name of the node this gateway runs on (required).")
	fs.StringVar(&c.podName, "pod-name", "",
		"Name of this pod; with a random suffix per start, the holder of its member Lease (required).")
	fs.StringVar(&podIP, "pod-ip", "", "IP address of this pod; the site ports listen on it (required).")
	fs.StringVar(&c.privateKeySecret, "private-key-secret", "",
		"Secret whose key privateKey holds the base64 WireGuard private key (required).")
	fs.StringVar(&c.stateKey, "state-key", stateKeyAddress,
		"Keep the address state per public address (address) or per node (node).")
	tunnelAddress := fs.String("tunnel-address", "10.33.0.1/24", "Gateway address in the tunnel, with the tunnel prefix.")
	fs.IntVar(&c.listenPort, "listen-port", 51820, "UDP port of the WireGuard device.")
	fs.StringVar(&c.statusAddress, "status-address", ":8080", "Listen address of the status HTTP server.")
	fs.StringVar(&c.metricsAddress, "metrics-address", ":9090", "Listen address of the metrics HTTP server.")
	fs.BoolVar(&c.takeover, "takeover", true, "Take over the peers recorded in the address state after a restart.")
	fs.DurationVar(&c.takeoverDeadline, "takeover-deadline", 30*time.Second,
		"Wait for the listed peers before becoming ready.")
	fs.DurationVar(&c.peerIdleTimeout, "peer-idle-timeout", 45*time.Second,
		"Time a held peer may send nothing before the pod lets go of it.")
	fs.DurationVar(&c.probeInterval, "probe-interval", 5*time.Second, "Time between two probes of a port at a peer.")
	fs.DurationVar(&c.probeTimeout, "probe-timeout", 2*time.Second, "Timeout of one probe.")
	fs.IntVar(&c.probeFailureThreshold, "probe-failure-threshold", 2,
		"Failed probes in a row after which a port stops passing.")
	fs.DurationVar(&c.leaseDuration, "lease-duration", 10*time.Second,
		"Duration of the member Lease; whole seconds, at least 1s.")
	fs.DurationVar(&c.leaseRenewInterval, "lease-renew-interval", 2*time.Second,
		"Time between two renewals of the member Lease; at least 1s and at most a third of --lease-duration.")
	fs.DurationVar(&c.proxyDialTimeout, "proxy-dial-timeout", 5*time.Second,
		"Timeout of the proxy's dial through the tunnel.")
	fs.IntVar(&c.maxConnections, "max-connections", 2000, "Most proxied connections over all sites.")
	fs.DurationVar(&c.stateInterval, "state-interval", 5*time.Second, "Time between two writes of the address state.")
	fs.DurationVar(&c.drainDelay, "drain-delay", 5*time.Second,
		"Time after the shutdown signal during which the site ports still take connections.")
	fs.DurationVar(&c.drainTimeout, "drain-timeout", 20*time.Second,
		"Time running connections get once the site ports have closed; the rest are closed then.")
	fs.BoolVar(&peerDetail, "metrics-peer-detail", true,
		"Export the metrics that carry a peer label; false drops them to keep the series count down.")
	fs.StringVar(&logLevel, "log-level", "info", "Log level: debug, info, warn or error.")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return config{}, err
		}
		return config{}, fmt.Errorf("%w: %w", errBadFlags, err)
	}

	for _, r := range []struct{ flag, value string }{
		{"gateway-name", c.gatewayName},
		{"namespace", c.namespace},
		{"node-name", c.nodeName},
		{"pod-name", c.podName},
		{"pod-ip", podIP},
		{"private-key-secret", c.privateKeySecret},
	} {
		if r.value == "" {
			return config{}, fmt.Errorf("missing required flag --%s", r.flag)
		}
	}
	c.noPeerMetrics = !peerDetail
	var err error
	if c.podIP, err = netip.ParseAddr(podIP); err != nil {
		return config{}, fmt.Errorf("invalid --pod-ip: %w", err)
	}
	if c.tunnelAddress, err = netip.ParsePrefix(*tunnelAddress); err != nil {
		return config{}, fmt.Errorf("invalid --tunnel-address: %w", err)
	}
	if c.logLevel, err = parseLogLevel(logLevel); err != nil {
		return config{}, fmt.Errorf("invalid --log-level: %w", err)
	}
	if c.listenPort < 1 || c.listenPort > 65535 {
		return config{}, errors.New("invalid --listen-port: must be 1-65535")
	}
	if c.stateKey != stateKeyAddress && c.stateKey != stateKeyNode {
		return config{}, fmt.Errorf("invalid --state-key %q: must be %s or %s", c.stateKey, stateKeyAddress, stateKeyNode)
	}
	if err := checkLeaseFlags(c.leaseDuration, c.leaseRenewInterval); err != nil {
		return config{}, err
	}
	if err := checkProbeFlags(c.probeInterval, c.probeTimeout); err != nil {
		return config{}, err
	}
	return c, nil
}

// checkLeaseFlags returns an error naming the flag when the member Lease's
// duration or renewal interval is unusable. The Lease stores its duration in
// whole seconds, so a duration below 1 s would be written as 0, and the other
// pods would judge this one dead at once. A renewal interval of at most a
// third of the duration leaves room for two renewals before the others judge
// the pod dead, so one failed renewal costs nothing. A renewal interval
// below 1 s is refused (R59): the pod would call the API server back to
// back, and one of 0 s or less would otherwise be replaced by the gateway's
// default.
func checkLeaseFlags(duration, renewInterval time.Duration) error {
	if duration < time.Second || duration%time.Second != 0 {
		return fmt.Errorf("invalid --lease-duration %s: must be at least 1s and whole seconds", duration)
	}
	if renewInterval < time.Second {
		return fmt.Errorf("invalid --lease-renew-interval %s: must be at least 1s", renewInterval)
	}
	if renewInterval > duration/3 {
		return fmt.Errorf("invalid --lease-renew-interval %s: must be at most a third of --lease-duration %s",
			renewInterval, duration)
	}
	return nil
}

// checkProbeFlags applies internal/validate's timing rules to the probe flags,
// so a pod started by hand fails the way the API would refuse the spec. An
// interval below 1 s would have the pod probe back to back; a timeout of 0 s
// or less would fail every probe at once, and one that is not below the
// interval lets probes of a port overlap.
func checkProbeFlags(interval, timeout time.Duration) error {
	if interval < time.Second {
		return fmt.Errorf("invalid --probe-interval %s: must be at least 1s", interval)
	}
	if timeout <= 0 {
		return fmt.Errorf("invalid --probe-timeout %s: must be a positive duration", timeout)
	}
	if timeout >= interval {
		return fmt.Errorf("invalid --probe-timeout %s: must be below --probe-interval %s", timeout, interval)
	}
	return nil
}

// parseLogLevel maps the --log-level value to a slog level.
func parseLogLevel(s string) (slog.Level, error) {
	switch s {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("%q is not one of debug, info, warn, error", s)
}
