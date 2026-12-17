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

package v1alpha1

// The condition types. A gateway has Ready, KeyReady and Degraded; a site
// has Accepted, Ready, Degraded and ZoneRedundant.
const (
	ConditionReady         = "Ready"
	ConditionKeyReady      = "KeyReady"
	ConditionDegraded      = "Degraded"
	ConditionAccepted      = "Accepted"
	ConditionZoneRedundant = "ZoneRedundant"
)

// The reasons of a gateway's conditions.
const (
	// Ready True: the key is ready and at least one member is alive.
	ReasonServing = "Serving"
	// Ready False; also the site's Accepted False.
	ReasonInvalidSpec = "InvalidSpec"
	// Ready False.
	ReasonKeyNotReady = "KeyNotReady"
	// Ready False.
	ReasonNoMemberAlive = "NoMemberAlive"

	// KeyReady True.
	ReasonKeyReady = "KeyReady"
	// KeyReady False.
	ReasonSecretNotFound = "SecretNotFound"
	// KeyReady False.
	ReasonInvalidKey = "InvalidKey"
	// KeyReady False: <gateway>-key is gone after a key was generated.
	ReasonGeneratedKeyMissing = "GeneratedKeyMissing"
	// KeyReady False: <gateway>-key is controlled by another object.
	ReasonSecretNotOwned = "SecretNotOwned"
	// KeyReady False: <gateway>-key holds another key than status.publicKey.
	ReasonGeneratedKeyChanged = "GeneratedKeyChanged"

	// Degraded True: two nodes of the gateway have the same public address.
	ReasonDuplicateAddress = "DuplicateAddress"
	// Degraded True: a node of the gateway lacks the zone label.
	ReasonZoneLabelMissing = "ZoneLabelMissing"
	// Degraded True: a member of the gateway is down.
	ReasonMemberDown = "MemberDown"
	// Degraded False.
	ReasonAsExpected = "AsExpected"
)

// The reasons of a site's conditions.
const (
	// Accepted True.
	ReasonAccepted = "Accepted"
	// Accepted False: a key, address or Service name conflicts with an
	// older site of the same gateway.
	ReasonConflict = "Conflict"
	// Accepted False: a Service the operator does not own has the site's
	// Service name.
	ReasonServiceNameConflict = "ServiceNameConflict"
	// Accepted False: the gateway's forwardPortRange has no free port left.
	ReasonPortRangeExhausted = "PortRangeExhausted"
	// Accepted False.
	ReasonGatewayNotFound = "GatewayNotFound"
	// Accepted False.
	ReasonGatewayInvalid = "GatewayInvalid"

	// Ready True.
	ReasonAllPortsReachable = "AllPortsReachable"
	// Ready False.
	ReasonGatewayUnavailable = "GatewayUnavailable"
	// Ready False; also Degraded False.
	ReasonNoPeerConnected = "NoPeerConnected"
	// Ready False.
	ReasonPortUnreachable = "PortUnreachable"
	// Ready False.
	ReasonNotAccepted = "NotAccepted"

	// Degraded True: some but not all peers are connected.
	ReasonPeerMissing = "PeerMissing"
	// Degraded False.
	ReasonAllPeersConnected = "AllPeersConnected"

	// ZoneRedundant True: the connected peers span two zones or more.
	ReasonMultipleZones = "MultipleZones"
	// ZoneRedundant False: the connected peers span fewer than two zones.
	ReasonSingleZone = "SingleZone"
)
