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

package netstack

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gvisorlog "gvisor.dev/gvisor/pkg/log"
)

// restoreGVisorLog puts gVisor's emitter and level back when the test ends.
// No test in this package runs in parallel, so no other test logs meanwhile.
func restoreGVisorLog(t *testing.T) {
	t.Helper()
	l := gvisorlog.Log()
	emitter := l.Emitter
	level := gvisorlog.Warning
	for _, lv := range []gvisorlog.Level{gvisorlog.Info, gvisorlog.Debug} {
		if l.IsLogging(lv) {
			level = lv
		}
	}
	t.Cleanup(func() {
		l.Emitter = emitter
		l.SetLevel(level)
	})
}

type record struct {
	Level, Msg, Component string
}

// records parses the JSON lines in buf.
func records(t *testing.T, buf *bytes.Buffer) []record {
	t.Helper()
	var out []record
	dec := json.NewDecoder(buf)
	for dec.More() {
		var r record
		require.NoError(t, dec.Decode(&r))
		out = append(out, r)
	}
	return out
}

func TestSetLoggerSendsGVisorLinesToSlog(t *testing.T) {
	restoreGVisorLog(t)
	// ipv4's martian-packet logger and stack's raw-socket logger take
	// gVisor's logger at package init, long before SetLogger runs.
	heldSinceInit := gvisorlog.Log()
	var buf bytes.Buffer

	SetLogger(slog.New(slog.NewJSONHandler(&buf, nil)))
	gvisorlog.Infof("info %d", 1)
	gvisorlog.Warningf("warning %s", "two")
	gvisorlog.Debugf("debug %d", 3)
	heldSinceInit.Infof("held %d", 4)

	assert.Equal(t, []record{
		{Level: "INFO", Msg: "info 1", Component: "gvisor"},
		{Level: "WARN", Msg: "warning two", Component: "gvisor"},
		{Level: "INFO", Msg: "held 4", Component: "gvisor"},
	}, records(t, &buf))
	assert.False(t, gvisorlog.IsLogging(gvisorlog.Debug), "gVisor formats debug lines that slog drops")
}

func TestSetLoggerFollowsDebug(t *testing.T) {
	restoreGVisorLog(t)
	var buf bytes.Buffer

	SetLogger(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	gvisorlog.Debugf("debug %d", 3)

	assert.Equal(t, []record{{Level: "DEBUG", Msg: "debug 3", Component: "gvisor"}}, records(t, &buf))
}
