// Throwaway spike gateway: userspace WireGuard (wireguard-go + gVisor netstack),
// no TUN device, no capabilities. Dials a TCP target through the tunnel.
//
// Modes:
//
//	active         wait for the client to connect, report its endpoint, keep serving
//	standby-early  take over: set the client's last endpoint at once and dial
//	standby-wait   take over: wait until a datagram from that endpoint arrives,
//	               then set the endpoint and dial
package main

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

// watchBind reports when the first datagram from a given source arrives,
// whether or not WireGuard can decrypt it.
type watchBind struct {
	conn.Bind
	want string
	seen chan struct{}
	once sync.Once
}

func (b *watchBind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	fns, actual, err := b.Bind.Open(port)
	if err != nil {
		return nil, 0, err
	}
	wrapped := make([]conn.ReceiveFunc, len(fns))
	for i, fn := range fns {
		fn := fn
		wrapped[i] = func(packets [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
			n, err := fn(packets, sizes, eps)
			for j := 0; j < n; j++ {
				if b.want != "" && eps[j] != nil && eps[j].DstToString() == b.want {
					b.once.Do(func() { close(b.seen) })
				}
			}
			return n, err
		}
	}
	return wrapped, actual, nil
}

func keyHex(b64 string) string {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil || len(raw) != 32 {
		fmt.Fprintf(os.Stderr, "bad key: %v\n", err)
		os.Exit(2)
	}
	return hex.EncodeToString(raw)
}

func main() {
	mode := flag.String("mode", "active", "active | standby-early | standby-wait")
	keyFile := flag.String("key", "", "private key file (base64)")
	peer := flag.String("peer", "", "client public key (base64)")
	allowed := flag.String("allowed", "10.99.0.2/32", "client allowed IP")
	addr := flag.String("addr", "10.99.0.1", "gateway tunnel address")
	port := flag.Int("port", 51820, "UDP listen port")
	endpoint := flag.String("endpoint", "", "client's last known endpoint (standby modes)")
	epFile := flag.String("epfile", "", "active: write the observed client endpoint here")
	target := flag.String("target", "10.99.0.2:8080", "TCP target through the tunnel")
	t0f := flag.Float64("t0", 0, "switch time (unix seconds)")
	capS := flag.Float64("cap", 60, "give up after this many seconds")
	flag.Parse()

	t0 := time.Now()
	if *t0f > 0 {
		t0 = time.Unix(0, int64(*t0f*1e9))
	}
	since := func() string { return fmt.Sprintf("%.1fs", time.Since(t0).Seconds()) }

	priv, err := os.ReadFile(*keyFile)
	if err != nil {
		panic(err)
	}
	tun, tnet, err := netstack.CreateNetTUN([]netip.Addr{netip.MustParseAddr(*addr)}, nil, 1420)
	if err != nil {
		panic(err)
	}
	bind := &watchBind{Bind: conn.NewStdNetBind(), want: *endpoint, seen: make(chan struct{})}
	dev := device.NewDevice(tun, bind, device.NewLogger(device.LogLevelError, "wg: "))
	cfg := fmt.Sprintf("private_key=%s\nlisten_port=%d\npublic_key=%s\nallowed_ip=%s\n",
		keyHex(string(priv)), *port, keyHex(*peer), *allowed)
	if err := dev.IpcSet(cfg); err != nil {
		panic(err)
	}
	if err := dev.Up(); err != nil {
		panic(err)
	}

	setEndpoint := func() {
		if err := dev.IpcSet(fmt.Sprintf("public_key=%s\nendpoint=%s\n", keyHex(*peer), *endpoint)); err != nil {
			panic(err)
		}
	}

	switch *mode {
	case "standby-early":
		setEndpoint()
	case "standby-wait":
		select {
		case <-bind.seen:
			fmt.Printf("first datagram from %s after %s\n", *endpoint, since())
		case <-time.After(time.Duration(*capS * float64(time.Second))):
			fmt.Printf("FAIL: no datagram from %s within %.0fs\n", *endpoint, *capS)
			os.Exit(1)
		}
		setEndpoint()
	}

	for {
		if time.Since(t0).Seconds() > *capS {
			fmt.Printf("FAIL: no success within %.0fs\n", *capS)
			os.Exit(1)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		c, err := tnet.DialContext(ctx, "tcp", *target)
		cancel()
		if err == nil {
			c.Close()
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	fmt.Printf("OK: traffic flows %s after the switch\n", since())

	if *mode == "active" {
		state, _ := dev.IpcGet()
		for _, line := range strings.Split(state, "\n") {
			if strings.HasPrefix(line, "endpoint=") && *epFile != "" {
				_ = os.WriteFile(*epFile, []byte(strings.TrimPrefix(line, "endpoint=")), 0o644)
			}
		}
		select {}
	}
}
