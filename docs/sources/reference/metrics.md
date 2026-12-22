---
myst:
  html_meta:
    "description": "The Prometheus metrics of the gateway pods and the controller, with their types, labels, and meaning."
    "property=og:description": "The Prometheus metrics of the gateway pods and the controller, with their types, labels, and meaning."
    "property=og:title": "Metrics"
    "keywords": "cloud-dialin, Prometheus, metrics"
---

# Metrics

This page lists every Prometheus metric that cloud-dialin exports, with its type, labels, and meaning.
The gateway pods export one set of metrics.
The controller exports another.

(metrics-gateway-pods)=
## Gateway pod metrics

Every gateway pod serves its metrics on the port named `metrics`, which is 9090.
Status and health use port 8080.
A network policy can open the metrics port alone.
Every series carries the constant labels `gateway` and `node`.
They name the gateway and the node of the pod.
The label `peer` holds the peer's tunnel address.
The label `site` holds the site name, and `port` holds the port name of the site.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `dialin_port_reachable` | gauge | `site`, `port` | 1 when some held peer passes the probe on the port. Otherwise 0. |
| `dialin_port_probe_success` | gauge | `site`, `port`, `peer` | 1 when the last probe succeeded, 0 when it failed. The series exists only while the pod probes the peer. |
| `dialin_port_probe_failures_total` | counter | `site`, `port`, `peer`, `reason` | Failed probes. The `reason` is `timeout`, `refused`, or `no-session`. |
| `dialin_port_probe_duration_seconds` | gauge | `site`, `port`, `peer` | Duration of the last successful probe. The series exists once a probe has taken time. |
| `dialin_peer_connected` | gauge | `site`, `peer` | 1 while the pod holds the peer. Otherwise 0. |
| `dialin_peer_handshake_age_seconds` | gauge | `site`, `peer` | Seconds since the peer's last handshake. The series exists after the first handshake. |
| `dialin_peer_transfer_bytes_total` | counter | `site`, `peer`, `direction` | Bytes received from the peer (`rx`) and sent to it (`tx`). The `tx` count includes handshake initiations that the {term}`gate <handshake initiation gate>` blocked. |
| `dialin_peer_endpoint_changes_total` | counter | `site`, `peer` | Endpoints of the peer that differed from the one before. |
| `dialin_peer_released_total` | counter | `site`, `peer`, `reason` | Times the pod let go of the peer. The `reason` is `idle`, `removed`, or `shutdown`. |
| `dialin_proxy_connections_total` | counter | `site`, `port`, `result` | Ended connections. The `result` is `ok`, `dial-error`, `no-peer`, or `limit`. A connection aborted while it dials counts as `dial-error`. |
| `dialin_proxy_active_connections` | gauge | `site`, `port` | Connections that are dialing or spliced. |
| `dialin_proxy_bytes_total` | counter | `site`, `port`, `direction` | Bytes spliced to the site (`to-site`) and from it (`from-site`). |
| `dialin_gateway_takeover_seconds` | gauge | none | Seconds from the pod's start until the pod became ready. The series exists once the pod is ready. |
| `dialin_gateway_peers` | gauge | none | Peers in the pod's configuration. |
| `dialin_gateway_blocked_initiations_total` | counter | none | Handshake initiations that the {term}`gate <handshake initiation gate>` blocked. The series exists only on a pod with a gate. |

Every series that has the label `peer` is a peer detail series.
The setting `spec.metrics.peerDetail: false` on the gateway turns them off.
The series `dialin_port_reachable`, the proxy series, and the gateway series remain.

(metrics-controller)=
## Controller metrics

The controller exports its series on its metrics endpoint, which the chart enables with `metrics.enabled`.
Every series carries the labels `namespace` and `gateway`.
The controller also exports the standard controller-runtime metrics.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `dialin_site_ready` | gauge | `site` | 1 when the site is ready: every port is reachable through some gateway pod. Otherwise 0. |
| `dialin_site_zones` | gauge | `site` | The number of distinct zones of the site's connected peers. |
| `dialin_site_condition` | gauge | `site`, `condition`, `reason` | 1 for a condition that is `True`, 0 for `False`. One series per condition, with its current reason. |
| `dialin_peer_held_pods` | gauge | `site`, `peer` | The number of live gateway members that hold the peer. A value above 1 means a duplicate identity. |
| `dialin_gateway_member_up` | gauge | `node` | 1 when the gateway's member on the node is alive, 0 when dead. The controller judges this from the member's lease. |

Only the leader pod exports the series in this table.
A follower pod serves none of them.
A Prometheus that scrapes every controller pod gets these series from the leader.
The leader holds the Lease `dialin.bluedynamics.eu` in the namespace of the chart.

When a condition changes its reason, the controller removes the series of the old reason.
It also removes the series of a deleted site and of a removed peer.

The conditions behind `dialin_site_condition` are in {doc}`conditions`.
The chart values that scrape these metrics are in {ref}`chart-values-monitoring`.
