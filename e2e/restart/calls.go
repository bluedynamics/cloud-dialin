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
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// callLoop is the shell loop of startCallsTo; $1 is its directory, $2 the URL.
// It calls the URL every 100 ms until the file stop appears, appends
// "ok <body>" or "fail <epoch seconds>" per call to the file log, and creates the file done
// when it ends. It runs detached, so no kubectl exec has to stay open.
const callLoop = `dir=$1 url=$2
mkdir -p "$dir"
(
  while [ ! -e "$dir/stop" ]; do
    if body=$(wget -q -T 2 -O - "$url" 2>/dev/null); then
      echo "ok $body"
    else
      echo "fail $(date +%s)"
    fi >> "$dir/log"
    sleep 0.1
  done
  touch "$dir/done"
) </dev/null >/dev/null 2>&1 &
`

// stopCallLoop stops the loop in directory $1, waits for its end, and prints
// its log. The running call ends within wget's 2 s timeout.
const stopCallLoop = `dir=$1
touch "$dir/stop"
i=0
until [ -e "$dir/done" ]; do
  i=$((i + 1))
  if [ "$i" -gt 50 ]; then
    echo "the call loop did not end within 5 s" >&2
    exit 1
  fi
  sleep 0.1
done
cat "$dir/log"
`

// kubectl runs kubectl against the test's cluster and returns its standard
// output; on failure the error carries its standard error.
func (h *harness) kubectl(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "kubectl", append([]string{"--context", "kind-" + h.cluster}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return string(out), fmt.Errorf("kubectl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// inCaller runs a command in the caller pod.
func (h *harness) inCaller(ctx context.Context, command ...string) (string, error) {
	return h.kubectl(ctx, append([]string{"-n", namespace, "exec", callerName, "--"}, command...)...)
}

// call makes one HTTP GET of url from the caller pod, with wget's 2 s
// timeout, and returns the body without its trailing newline.
func (h *harness) call(ctx context.Context, url string) (string, error) {
	out, err := h.inCaller(ctx, "wget", "-q", "-T", "2", "-O", "-", url)
	if err != nil {
		return "", fmt.Errorf("call %s: %w", url, err)
	}
	return strings.TrimSpace(out), nil
}

// callsSettle is callsSettleIn with the one body want.
//
//nolint:unparam // n is part of the settle's bound (C73); every call site states it
func (h *harness) callsSettle(ctx context.Context, url, want string, n int,
	deadline time.Time) (time.Time, []string, error) {
	return h.callsSettleIn(ctx, url, []string{want}, n, deadline)
}

// callsSettleIn calls url from the caller pod until n calls in a row answer
// one of want. It returns the time the last of those calls ended, together
// with the descriptions of the earlier calls that did not answer one of
// want. At the deadline it gives up, cancelling a call in flight, and returns
// an error that lists the calls that did not answer one of want.
func (h *harness) callsSettleIn(ctx context.Context, url string, want []string, n int,
	deadline time.Time) (time.Time, []string, error) {
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	wanted := fmt.Sprintf("one of %q", want)
	if len(want) == 1 {
		wanted = fmt.Sprintf("%q", want[0])
	}
	var misses []string
	for inARow := 0; ; {
		body, err := h.call(ctx, url)
		switch {
		case err == nil && slices.Contains(want, body):
			inARow++
			if inARow == n {
				return time.Now(), misses, nil
			}
		case ctx.Err() != nil:
			return time.Time{}, misses, fmt.Errorf("no %d calls in a row answered %s by the deadline; "+
				"the calls that did not: %s", n, wanted, strings.Join(misses, "; "))
		default:
			inARow = 0
			misses = append(misses, fmt.Sprintf("body %q, error %v", body, err))
		}
	}
}

// startCalls is startCallsTo with siteURL.
func (h *harness) startCalls(t *testing.T) (stop func() (ok, failed int, bodies map[string]int)) {
	t.Helper()
	return h.startCallsTo(t, siteURL)
}

// startCallsTo starts a loop in the caller pod that calls url every 100 ms.
// stop ends it after its running call and returns the calls that succeeded,
// those that failed, and the successful calls per body. A test that ends
// before it calls stop ends the loop in its cleanup.
func (h *harness) startCallsTo(t *testing.T, url string) (stop func() (ok, failed int, bodies map[string]int)) {
	t.Helper()
	dir := fmt.Sprintf("/tmp/calls-%d", time.Now().UnixNano())
	if _, err := h.inCaller(t.Context(), "sh", "-c", callLoop, "sh", dir, url); err != nil {
		t.Fatalf("start the calls to %s: %v", url, err)
	}
	stopped := false
	t.Cleanup(func() {
		if stopped {
			return
		}
		// t.Context() has ended by now.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := h.inCaller(ctx, "touch", dir+"/stop"); err != nil {
			t.Logf("stop the calls to %s: %v", url, err)
		}
	})
	return func() (int, int, map[string]int) {
		t.Helper()
		stopped = true
		log, err := h.inCaller(t.Context(), "sh", "-c", stopCallLoop, "sh", dir)
		if err != nil {
			t.Fatalf("stop the calls to %s: %v", url, err)
		}
		ok, failed, bodies := 0, 0, map[string]int{}
		// trace draws the calls in order, one character per call: "x" for a
		// failed call, else the letter of its body; the bodies get letters
		// in the order they first appear.
		var trace, legend strings.Builder
		var failTimes []time.Time
		letters := map[string]byte{}
		for line := range strings.Lines(log) {
			line = strings.TrimSuffix(line, "\n")
			if stamp, isFail := strings.CutPrefix(line, "fail "); isFail {
				failed++
				trace.WriteByte('x')
				if sec, err := strconv.ParseInt(stamp, 10, 64); err == nil {
					failTimes = append(failTimes, time.Unix(sec, 0))
				}
				continue
			}
			body, found := strings.CutPrefix(line, "ok ")
			if !found {
				t.Fatalf("calls to %s: unexpected line %q in the log", url, line)
			}
			ok++
			bodies[body]++
			letter, seen := letters[body]
			if !seen {
				letter = byte('a' + len(letters))
				letters[body] = letter
				fmt.Fprintf(&legend, "%c = %q, ", letter, body)
			}
			trace.WriteByte(letter)
		}
		t.Logf("calls to %s: %d ok, %d failed; in order (%sx = failed):\n%s",
			url, ok, failed, legend.String(), trace.String())
		if len(failTimes) > 0 {
			first, last := failTimes[0], failTimes[len(failTimes)-1]
			t.Logf("calls to %s: the failed calls span %s to %s, %d s (whole seconds)", url,
				clock(first), clock(last), int(last.Sub(first).Seconds()))
		}
		return ok, failed, bodies
	}
}
