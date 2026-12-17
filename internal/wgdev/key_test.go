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
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mustHexBytes(t *testing.T, s string) [32]byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	require.NoError(t, err)
	require.Len(t, b, 32)
	var k [32]byte
	copy(k[:], b)
	return k
}

func TestPublicKeyRFC7748(t *testing.T) {
	// RFC 7748 section 6.1, Alice.
	priv := PrivateKey(mustHexBytes(t, "77076d0a7318a57d3c16c17251b26645df4c2f87ebc0992ab177fba51db92c2a"))
	want := Key(mustHexBytes(t, "8520f0098930a754748b7ddcb43ef75a0dbf3a0d26381af4eba4a98eaa9b4e6a"))
	require.Equal(t, want, priv.PublicKey())
}

func TestPrivateKeyRoundTrip(t *testing.T) {
	k, err := GeneratePrivateKey()
	require.NoError(t, err)
	require.Equal(t, byte(0), k[0]&7)
	require.Equal(t, byte(64), k[31]&192)
	got, err := ParsePrivateKey(k.Base64())
	require.NoError(t, err)
	require.Equal(t, k, got)
	require.Len(t, k.Hex(), 64)

	priv := PrivateKey(mustHexBytes(t, "77076d0a7318a57d3c16c17251b26645df4c2f87ebc0992ab177fba51db92c2a"))
	got, err = ParsePrivateKey(priv.Base64())
	require.NoError(t, err)
	require.Equal(t, priv.PublicKey(), got.PublicKey())
}

// TestParsePrivateKeyTrimsWhitespace reads a key as `wg genkey` prints it,
// with a trailing newline, which `kubectl create secret generic --from-file`
// keeps (R46).
func TestParsePrivateKeyTrimsWhitespace(t *testing.T) {
	// RFC 7748's test key, so that a failure may print the input.
	k := PrivateKey(mustHexBytes(t, "77076d0a7318a57d3c16c17251b26645df4c2f87ebc0992ab177fba51db92c2a"))
	for _, in := range []string{k.Base64() + "\n", k.Base64() + "\r\n", " \t" + k.Base64() + " \n"} {
		got, err := ParsePrivateKey(in)
		require.NoError(t, err, "input %q", in)
		require.Equal(t, k, got)
	}
}

func TestParsePrivateKeyRejects(t *testing.T) {
	for _, in := range []string{"", "\n", "abc", base64.StdEncoding.EncodeToString(make([]byte, 31))} {
		_, err := ParsePrivateKey(in)
		require.Error(t, err, "input %q", in)
	}
}

func TestPrivateKeyNeverPrints(t *testing.T) {
	k, err := GeneratePrivateKey()
	require.NoError(t, err)
	type holder struct{ Key PrivateKey }
	const redacted = "wgdev.PrivateKey(redacted)"
	secrets := []string{k.Base64(), k.Hex(), strings.ToUpper(k.Hex()),
		fmt.Sprintf("%v", k[:]), strings.TrimSuffix(strings.TrimPrefix(fmt.Sprintf("%v", k[:]), "["), "]")}

	values := map[string]any{"value": k, "pointer": &k, "struct": holder{Key: k}, "struct pointer": &holder{Key: k}}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%10v", "%-40s", "%08x", "% x", "%#x", "%t"} {
		for name, v := range values {
			out := fmt.Sprintf(verb, v)
			for _, secret := range secrets {
				assert.NotContains(t, out, secret, "verb %s on %s", verb, name)
			}
		}
	}
	assert.Equal(t, redacted, fmt.Sprint(k))
	assert.Equal(t, redacted, fmt.Sprint(&k))

	raw, err := json.Marshal(holder{Key: k})
	require.NoError(t, err)
	assert.Equal(t, `{"Key":"`+redacted+`"}`, string(raw))

	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("m", slog.Any("key", k))
	for _, secret := range secrets {
		assert.NotContains(t, buf.String(), secret)
	}
	assert.Contains(t, buf.String(), redacted)
}
func TestParseKeyRejects(t *testing.T) {
	for _, in := range []string{"", "abc", base64.StdEncoding.EncodeToString(make([]byte, 31))} {
		_, err := ParseKey(in)
		require.Error(t, err, "input %q", in)
	}
}
