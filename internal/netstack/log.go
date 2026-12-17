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
	"context"
	"fmt"
	"log/slog"
	"time"

	gvisorlog "gvisor.dev/gvisor/pkg/log"
)

// SetLogger sends gVisor's log lines to l, with the attribute
// component=gvisor. gVisor formats debug lines only when l is enabled for
// debug. Call it before any netstack exists: gVisor's logger must not change
// while it logs.
func SetLogger(l *slog.Logger) {
	level := gvisorlog.Info
	if l.Enabled(context.Background(), slog.LevelDebug) {
		level = gvisorlog.Debug
	}
	// Not gvisorlog.SetTarget: it installs a new logger, while ipv4's
	// martian-packet logger and stack's raw-socket logger keep the one they
	// took at package init and would go on writing to stderr.
	gl := gvisorlog.Log()
	gl.Emitter = slogEmitter{l.With("component", "gvisor")}
	gl.SetLevel(level)
}

// slogEmitter is a gVisor log target that writes to slog.
type slogEmitter struct{ l *slog.Logger }

func (e slogEmitter) Emit(_ int, level gvisorlog.Level, _ time.Time, format string, v ...any) {
	e.l.Log(context.Background(), slogLevel(level), fmt.Sprintf(format, v...))
}

func slogLevel(level gvisorlog.Level) slog.Level {
	switch level {
	case gvisorlog.Warning:
		return slog.LevelWarn
	case gvisorlog.Info:
		return slog.LevelInfo
	default:
		return slog.LevelDebug
	}
}
