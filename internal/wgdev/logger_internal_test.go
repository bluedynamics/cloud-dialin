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

package wgdev

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// logRecorder is a slog.Handler that keeps the level and the message of
// every record, at every level.
type logRecorder struct {
	mu      sync.Mutex
	records []logRecord
}

type logRecord struct {
	level slog.Level
	msg   string
}

func (r *logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *logRecorder) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, logRecord{level: rec.Level, msg: rec.Message})
	return nil
}

func (r *logRecorder) WithAttrs([]slog.Attr) slog.Handler { return r }

func (r *logRecorder) WithGroup(string) slog.Handler { return r }

// containing returns the records whose message contains text.
func (r *logRecorder) containing(text string) []logRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []logRecord
	for _, rec := range r.records {
		if strings.Contains(rec.msg, text) {
			out = append(out, rec)
		}
	}
	return out
}

const noEndpointText = "no known endpoint for peer"

func TestSendWithoutEndpointLogsAtDebug(t *testing.T) {
	rec := &logRecorder{}
	key, err := GeneratePrivateKey()
	require.NoError(t, err)
	d, err := New(Config{
		PrivateKey: key,
		ListenPort: 51820,
		Address:    netip.MustParsePrefix("10.33.0.1/24"),
		Bind:       &recordingBind{},
		Logger:     slog.New(rec),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	peerKey, err := GeneratePrivateKey()
	require.NoError(t, err)
	require.NoError(t, d.AddPeer(peerKey.PublicKey(), netip.MustParsePrefix("10.33.0.5/32")))

	// A send without a session starts a handshake (W6); the peer has no
	// endpoint to send it to.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err = d.DialContext(ctx, netip.MustParseAddrPort("10.33.0.5:8080"))
	require.Error(t, err)

	require.Eventually(t, func() bool { return len(rec.containing(noEndpointText)) > 0 },
		5*time.Second, 20*time.Millisecond, "wireguard-go logged no send without endpoint")
	for _, r := range rec.containing(noEndpointText) {
		assert.Equal(t, slog.LevelDebug, r.level, "%q", r.msg)
	}
}

func TestDeviceLoggerKeepsOtherErrorsAtError(t *testing.T) {
	rec := &logRecorder{}
	log := deviceLogger(slog.New(rec))

	log.Errorf("%v - Failed to send handshake initiation: %v", "peer(AAAA…AAAA)", errors.New(noEndpointText))
	log.Errorf("Failed to write packets to TUN device: %v", errors.New("closed"))
	log.Errorf("%v - Failed to send data packets: %v", "peer(AAAA…AAAA)", errors.New(noEndpointText+" here"))
	log.Verbosef("%v - Sending handshake initiation", "peer(AAAA…AAAA)")

	assert.Equal(t, []logRecord{
		{level: slog.LevelDebug, msg: "peer(AAAA…AAAA) - Failed to send handshake initiation: " + noEndpointText},
		{level: slog.LevelError, msg: "Failed to write packets to TUN device: closed"},
		{level: slog.LevelError, msg: "peer(AAAA…AAAA) - Failed to send data packets: " + noEndpointText + " here"},
		{level: slog.LevelDebug, msg: "peer(AAAA…AAAA) - Sending handshake initiation"},
	}, rec.records)
}
