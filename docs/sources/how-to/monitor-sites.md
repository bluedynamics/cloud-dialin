---
myst:
  html_meta:
    "description": "Scrape the gateway pods and the controller, enable the alerts and recording rules, and install the two Grafana dashboards of cloud-dialin."
    "property=og:description": "Scrape the gateway pods and the controller, enable the alerts and recording rules, and install the two Grafana dashboards of cloud-dialin."
    "property=og:title": "Monitor sites"
    "keywords": "cloud-dialin, monitoring, Prometheus, Grafana, alerts, PodMonitor, ServiceMonitor"
---

# Monitor sites

This guide shows you how to watch your sites with Prometheus and Grafana.
You scrape the gateway pods and the controller, enable the alerts and the availability records, and install the dashboards.
The Helm chart ships these parts.
Each part is off by default.

You need a Prometheus Operator in the cluster for the `PodMonitor`, the `ServiceMonitor`, and the rules.
You need a Grafana with a dashboard sidecar for the dashboards.
The meaning of every series is in {doc}`/reference/metrics`.
Every chart value on this page is in {ref}`chart-values-monitoring`.

(monitor-sites-scrape-the-gateway-pods)=
## Scrape the gateway pods

The chart creates one `PodMonitor` for all gateway pods in all namespaces.
It scrapes the port `metrics` of each pod.
The `PodMonitor` gives every series the `namespace` of its target.
The pods export none.

Enable the `PodMonitor`, and set the labels that your Prometheus uses to select it:

```yaml
monitoring:
  podMonitor:
    enabled: true
    labels:
      release: prometheus
```

Replace `release: prometheus` with the labels of your Prometheus.
The `PodMonitor` scrapes every 30 seconds.
Change that with `monitoring.podMonitor.interval`.

The metrics port is open to every namespace until you set `spec.networkPolicy.metricsFrom` on the gateway.
If you set it, list the namespace of your Prometheus.
See {ref}`permissions-network-policies`.

(monitor-sites-scrape-the-controller)=
## Scrape the controller

The controller exports the series that describe a whole site, such as `dialin_site_ready` and `dialin_site_condition`.
It serves them over HTTPS on port 8443.
It accepts a scrape only from a ServiceAccount with a binding to the ClusterRole `cloud-dialin-metrics-reader`.

List the ServiceAccount of your Prometheus in `metrics.readerSubjects`, and enable the `ServiceMonitor`:

```yaml
metrics:
  enabled: true
  readerSubjects:
    - kind: ServiceAccount
      name: prometheus
      namespace: monitoring
monitoring:
  serviceMonitor:
    enabled: true
    labels:
      release: prometheus
```

Replace the name, the namespace, and the labels with those of your Prometheus.
The `ServiceMonitor` sends the ServiceAccount's token with each scrape.

Without the binding, the controller answers with 403.
To check the binding by hand, create a token for the ServiceAccount, and find the leader pod:

```shell
TOKEN=$(kubectl -n monitoring create token prometheus)
LEADER=$(kubectl -n cloud-dialin-system get lease dialin.bluedynamics.eu -o jsonpath='{.spec.holderIdentity}' | cut -d_ -f1)
```

Forward the leader's metrics port to your machine in the background:

```shell
kubectl -n cloud-dialin-system port-forward "pod/$LEADER" 8443:8443 >/dev/null &
```

Scrape the leader with the token:

```shell
curl -sk -w '%{http_code}\n' -H "Authorization: Bearer $TOKEN" https://localhost:8443/metrics
```

Without the binding, the answer names the ServiceAccount:

```text
Authorization denied for user system:serviceaccount:monitoring:prometheus
403
```

With the binding, the answer is the list of series, followed by `200`.
Stop the port-forward with `kill $!` afterward.

A scrape right after you add the binding can still get 403 for about a minute.
Wait and scrape again.

The `ServiceMonitor` sets `honorLabels: true`.
The series then keep their own `namespace`, which names the namespace of the gateway.
Without it, Prometheus replaces the label with the namespace of the controller.

Only the leader pod exports the site series.
A Prometheus that scrapes every controller pod gets them from the leader and none from the follower.
That is normal.
The leader holds the Lease `dialin.bluedynamics.eu` in the namespace of the chart.
If you scrape one pod by hand, scrape the leader.
The recording rules and the alerts fold the series with `max`.
A change of leader then leaves one series for each site.

(monitor-sites-alerts)=
## Alerts and availability records

The chart creates one `PrometheusRule` with the availability records and five example alerts.
Enable it:

```yaml
monitoring:
  prometheusRule:
    enabled: true
    labels:
      release: prometheus
```

Each alert has the values `enabled`, `for`, and `severity`.
Set them below `monitoring.prometheusRule.alerts`.
The defaults are:

| Alert | Fires when | `for` | `severity` |
|---|---|---|---|
| `DialinSiteDown` | The `Ready` condition of a site is false. | `2m` | `critical` |
| `DialinSiteNotZoneRedundant` | The connected peers of a site sit in fewer than two zones. | `15m` | `warning` |
| `DialinGatewayServerGone` | A gateway server is dead. | `5m` | `warning` |
| `DialinDuplicateIdentity` | More than one pod holds the same peer. | `5m` | `warning` |
| `DialinControllerDown` | No controller pod is the leader. | `5m` | `critical` |

```{versionadded} 0.1.1
The alert `DialinControllerDown`.
```

`DialinSiteDown` fires once for each site and reason.
When the reason changes, the alert starts its `for` again.

On a cluster with one zone, `DialinSiteNotZoneRedundant` fires for every site.
Disable it there:

```yaml
monitoring:
  prometheusRule:
    alerts:
      siteNotZoneRedundant:
        enabled: false
```

`DialinControllerDown` reads the series of the controller.
The chart creates it only when you scrape the controller, as {ref}`monitor-sites-scrape-the-controller` shows.
Without a leader, the controller exports no site series.
The site alerts then cannot fire.

What to do for each alert:

- `DialinSiteDown`: read the `reason` label of the alert.
  {ref}`conditions-ready` lists each reason with its remedy.
- `DialinSiteNotZoneRedundant`: connect a peer through a gateway server in another zone.
  See {ref}`conditions-zoneredundant` and {doc}`spread-peers-over-zones`.
- `DialinGatewayServerGone`: check the pod and the node that the `node` label names.
  See {ref}`conditions-gateway-degraded`.
- `DialinDuplicateIdentity`: two remotes use one key.
  Give each remote its own key pair, and update the peer in the site.
  See {doc}`change-a-site`.
- `DialinControllerDown`: check the controller pods in the namespace of the chart, and the holder of the Lease `dialin.bluedynamics.eu`.
  Until a pod leads again, no site gets a new status.

The availability records are `dialin_site:availability:ratio_1d`, `ratio_7d`, and `ratio_30d`.
Each record is the share of time that a site was ready.
The rules average `dialin_site_ready` over 5 minutes first, and then over 1, 7, and 30 days.
A gap in the scrapes leaves a hole in the record.
The record does not count the gap as down.

(monitor-sites-dashboards)=
## Dashboards

The chart creates two dashboards, one ConfigMap each.
The ConfigMaps carry the label `grafana_dashboard: "1"` for the Grafana sidecar.
Enable them:

```yaml
monitoring:
  dashboards:
    enabled: true
```

Helm merges `monitoring.dashboards.labels` with the default label.
If your sidecar selects another label, add it and drop the default with `null`:

```yaml
monitoring:
  dashboards:
    enabled: true
    labels:
      grafana_dashboard: null
      my-sidecar-label: "true"
```

Replace `my-sidecar-label` with the label that your sidecar selects.

```{versionchanged} 0.1.1
The Sites table, the Gateway servers table, and the Peers table show one row for each site, server, and peer.
Earlier dashboards showed extra, partly empty rows.
The Peers table had a row for each peer on every gateway server, and one more row without a server.
```

The overview dashboard shows all sites and all gateway servers.
The Sites table has one row for each site.
It has the columns for ready, peers connected, peers, zones, the availability over 1, 7, and 30 days, and the reason of the `Ready` condition.
The table is wider than the screenshot.
Scroll to the right to see the later columns.
A site without a connected peer shows 0 in the column peers connected and its reason, for example `NoPeerConnected`.
The Gateway servers table has one row for each server with its state, the peers it holds, and its takeover time.

```{image} /_static/how-to/monitor-sites-overview.png
:alt: The overview dashboard with the Sites table, which lists the sites remote and offline with their ready state, peers, zones, and availability, and the Gateway servers table with one server.
:width: 740px
```

The site dashboard shows one site.
Select the namespace, the gateway, and the site at the top.
The panels show the ready state, the zones, the peers connected, and the availability.
The panels ready and peers connected show 0 in red and 1 or more in green.

```{versionchanged} 0.1.1
The panels ready and peers connected show 0 in red.
The panel peers connected counts a peer that two servers hold once.
```

Each row of the Peers table shows one peer by its tunnel address and the server that holds it.
A peer that no server holds keeps its row, with an empty server and 0 in the columns held here and pods holding.
A peer that two servers hold at once has a row for each server.
Its column pods holding then shows 2.
No series carries the zone of a peer.
The zone count is a panel of its own.
Further panels show the ports, the probe latency and failures, the calls and their results, and the traffic.
The last panels show the handshakes, the endpoint changes, and the reasons for releases.

```{image} /_static/how-to/monitor-sites-site.png
:alt: The site dashboard for the site remote with the panels ready, zones, peers connected, and availability, the Peers table with the peer 10.33.0.5 on its server, and the ports reachable.
:width: 740px
```
