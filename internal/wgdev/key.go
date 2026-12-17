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

// Package wgdev wraps a userspace WireGuard device and its configuration protocol.
package wgdev

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"golang.org/x/crypto/curve25519"
)

// Key is a 32-byte Curve25519 public key.
type Key [32]byte

// ParseKey decodes a base64 key as printed by `wg genkey`.
func ParseKey(b64 string) (Key, error) {
	var k Key
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return k, fmt.Errorf("decode key: %w", err)
	}
	if len(b) != len(k) {
		return k, fmt.Errorf("key has %d bytes, want %d", len(b), len(k))
	}
	copy(k[:], b)
	return k, nil
}

// PrivateKey is a 32-byte Curve25519 private key. It prints as
// "wgdev.PrivateKey(redacted)" in every fmt verb, in JSON and in slog; Base64
// and Hex are the only ways to the key text. The redaction works through
// methods, so a key in an unexported struct field of another package still
// prints as bytes: keep private keys in exported fields or behind accessors.
type PrivateKey [32]byte

const redactedPrivateKey = "wgdev.PrivateKey(redacted)"

// ParsePrivateKey decodes a base64 private key as printed by `wg genkey`,
// with or without surrounding whitespace: a key Secret made from wg's output
// by hand may carry it (R46). The error never contains the input.
func ParsePrivateKey(b64 string) (PrivateKey, error) {
	var k PrivateKey
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return k, errors.New("decode private key: not valid base64")
	}
	if len(b) != len(k) {
		return k, fmt.Errorf("private key has %d bytes, want %d", len(b), len(k))
	}
	copy(k[:], b)
	return k, nil
}

// GeneratePrivateKey returns a new clamped private key, like `wg genkey`.
func GeneratePrivateKey() (PrivateKey, error) {
	var k PrivateKey
	if _, err := rand.Read(k[:]); err != nil {
		return k, fmt.Errorf("read random bytes: %w", err)
	}
	k[0] &= 248
	k[31] = (k[31] & 127) | 64
	return k, nil
}

// PublicKey derives the public key.
func (k PrivateKey) PublicKey() Key {
	pub, err := curve25519.X25519(k[:], curve25519.Basepoint)
	if err != nil {
		// Only a low-order input fails, and the basepoint is not one.
		panic(fmt.Sprintf("wgdev: derive public key: %v", err))
	}
	var out Key
	copy(out[:], pub)
	return out
}

// Base64 returns the key as `wg genkey` prints it.
func (k PrivateKey) Base64() string {
	return base64.StdEncoding.EncodeToString(k[:])
}

// Hex returns the lowercase hex form that the UAPI configuration protocol uses.
func (k PrivateKey) Hex() string {
	return hex.EncodeToString(k[:])
}

// Format prints the redaction for every verb and flag, which also covers the
// %x, %d and %#v forms that would otherwise show the bytes.
func (k PrivateKey) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, redactedPrivateKey)
}

// LogValue keeps the key out of slog output.
func (k PrivateKey) LogValue() slog.Value {
	return slog.StringValue(redactedPrivateKey)
}

// MarshalText keeps the key out of JSON and other text encodings.
func (k PrivateKey) MarshalText() ([]byte, error) {
	return []byte(redactedPrivateKey), nil
}

// String returns the base64 form of the key.
func (k Key) String() string {
	return base64.StdEncoding.EncodeToString(k[:])
}

// Hex returns the lowercase hex form that the UAPI configuration protocol uses.
func (k Key) Hex() string {
	return hex.EncodeToString(k[:])
}
