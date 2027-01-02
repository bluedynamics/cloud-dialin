---
myst:
  html_meta:
    "description": "Every value of the cloud-dialin Helm chart, with its type, default, and meaning."
    "property=og:description": "Every value of the cloud-dialin Helm chart, with its type, default, and meaning."
    "property=og:title": "Chart values"
    "keywords": "cloud-dialin, Helm, chart, values"
---

# Chart values

This page lists every value of the Helm chart that installs cloud-dialin with its type, default, and meaning.
The chart is `oci://ghcr.io/bluedynamics/charts/cloud-dialin`.
It needs Kubernetes 1.31 or later.
The file `values.schema.json` refuses every key that this page does not list, except `global`.

(chart-values-controller)=
## Controller

The chart installs the controller.
You must install cert-manager in the cluster.
The chart does not install it.
See {ref}`install-cert-manager` and {ref}`install-chart`.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `replicaCount` | integer | `2` | Controller replicas. One is active through leader election. |
| `image.controller.repository` | string | `ghcr.io/bluedynamics/cloud-dialin-controller` | Image of the controller. |
| `image.controller.tag` | string | `""` | Image tag. An empty tag selects the chart's `appVersion`. The tag must name the same version as `image.gateway.tag`. |
| `image.controller.pullPolicy` | string | `IfNotPresent` | Pull policy. One of `Always`, `IfNotPresent`, or `Never`. |
| `image.gateway.repository` | string | `ghcr.io/bluedynamics/cloud-dialin-gateway` | Image of the gateway pods that the controller creates. |
| `image.gateway.tag` | string | `""` | Image tag. An empty tag selects the chart's `appVersion`. The tag must name the same version as `image.controller.tag`. See the warning in {ref}`install-upgrade`. |
| `imagePullSecrets` | array | `[]` | Pull secrets of the controller pods. |
| `nameOverride` | string | `""` | Replaces the chart name in resource names. |
| `fullnameOverride` | string | `""` | Replaces the full resource name. |
| `resources` | object | requests 10m CPU and 96Mi memory, limits 500m CPU and 192Mi memory | Resource requests and limits of the controller. |
| `nodeSelector` | object | `{}` | Node selector of the controller pods. |
| `tolerations` | array | `[]` | Tolerations of the controller pods. |
| `affinity` | object | `{}` | Affinity of the controller pods. |
| `priorityClassName` | string | `""` | Priority class of the controller pods. |
| `podAnnotations` | object | `{}` | Annotations of the controller pods. |
| `podLabels` | object | `{}` | Labels of the controller pods. |

(chart-values-spreading)=
## Spreading and disruption

With more than one replica, the chart spreads the controller pods over nodes.
The constraint uses `kubernetes.io/hostname`, `maxSkew: 1`, `DoNotSchedule`, and `nodeTaintsPolicy: Honor`.
A cordoned node holds no replica back, and a cluster with one node still runs both replicas.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `topologySpreadConstraints` | array | `[]` | Replaces the default spread constraint when set. |
| `spreadOverZones` | boolean | `false` | Adds a preference to spread over `topology.kubernetes.io/zone`, with `ScheduleAnyway`. |
| `podDisruptionBudget.minAvailable` | integer or string | `1` | Replicas that must stay available. The chart renders the budget only with more than one replica. |

(chart-values-certificates)=
## Certificates

The chart requests the serving certificate of the webhook from cert-manager.
Without `certManager.issuerRef`, the chart creates a self-signed issuer for it.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `certManager.issuerRef.name` | string | unset | Name of an existing issuer. |
| `certManager.issuerRef.kind` | string | unset | Kind of the issuer, for example `ClusterIssuer`. |
| `certManager.issuerRef.group` | string | unset | API group of the issuer. |

(chart-values-metrics)=
## Controller metrics endpoint

| Key | Type | Default | Meaning |
|---|---|---|---|
| `metrics.enabled` | boolean | `true` | Serves the controller's metrics over HTTPS on port 8443. TokenReview and SubjectAccessReview protect the endpoint. |
| `metrics.readerSubjects` | array | `[]` | Subjects bound to the ClusterRole `cloud-dialin-metrics-reader`, for example the ServiceAccount of Prometheus. |

(chart-values-monitoring)=
## Monitoring

Every monitoring object is off by default.
The custom resources of the Prometheus Operator and a Grafana sidecar belong to the cluster.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `monitoring.podMonitor.enabled` | boolean | `false` | Creates a `PodMonitor` for the gateway pods' port `metrics` in every namespace. |
| `monitoring.podMonitor.interval` | string | `30s` | Scrape interval. |
| `monitoring.podMonitor.labels` | object | `{}` | Labels that your Prometheus uses to select monitors. |
| `monitoring.serviceMonitor.enabled` | boolean | `false` | Creates a `ServiceMonitor` for the controller's `dialin_site_*` series. It needs `metrics.enabled`. |
| `monitoring.serviceMonitor.interval` | string | `30s` | Scrape interval. |
| `monitoring.serviceMonitor.labels` | object | `{}` | Labels that your Prometheus uses to select monitors. |
| `monitoring.prometheusRule.enabled` | boolean | `false` | Creates a `PrometheusRule` with the availability recording rules and five example alerts. |
| `monitoring.prometheusRule.labels` | object | `{}` | Labels that your Prometheus uses to select rules. |
| `monitoring.prometheusRule.alerts.siteDown.enabled` | boolean | `true` | Enables the alert `DialinSiteDown`. |
| `monitoring.prometheusRule.alerts.siteDown.for` | string | `2m` | How long the condition must hold before the alert fires. |
| `monitoring.prometheusRule.alerts.siteDown.severity` | string | `critical` | The `severity` label of the alert. |
| `monitoring.prometheusRule.alerts.siteNotZoneRedundant.enabled` | boolean | `true` | Enables the alert `DialinSiteNotZoneRedundant`. |
| `monitoring.prometheusRule.alerts.siteNotZoneRedundant.for` | string | `15m` | How long the condition must hold before the alert fires. |
| `monitoring.prometheusRule.alerts.siteNotZoneRedundant.severity` | string | `warning` | The `severity` label of the alert. |
| `monitoring.prometheusRule.alerts.gatewayServerGone.enabled` | boolean | `true` | Enables the alert `DialinGatewayServerGone`. |
| `monitoring.prometheusRule.alerts.gatewayServerGone.for` | string | `5m` | How long the condition must hold before the alert fires. |
| `monitoring.prometheusRule.alerts.gatewayServerGone.severity` | string | `warning` | The `severity` label of the alert. |
| `monitoring.prometheusRule.alerts.duplicateIdentity.enabled` | boolean | `true` | Enables the alert `DialinDuplicateIdentity`. |
| `monitoring.prometheusRule.alerts.duplicateIdentity.for` | string | `5m` | How long the condition must hold before the alert fires. |
| `monitoring.prometheusRule.alerts.duplicateIdentity.severity` | string | `warning` | The `severity` label of the alert. |
| `monitoring.prometheusRule.alerts.controllerDown.enabled` | boolean | `true` | Enables the alert `DialinControllerDown`. |
| `monitoring.prometheusRule.alerts.controllerDown.for` | string | `5m` | How long the condition must hold before the alert fires. |
| `monitoring.prometheusRule.alerts.controllerDown.severity` | string | `critical` | The `severity` label of the alert. |
| `monitoring.dashboards.enabled` | boolean | `false` | Creates two dashboards, one ConfigMap each, for the Grafana sidecar. |
| `monitoring.dashboards.labels` | object | `{grafana_dashboard: "1"}` | Labels of the dashboard ConfigMaps. Helm merges them with the default. |
| `monitoring.dashboards.annotations` | object | `{}` | Annotations of the dashboard ConfigMaps. |

The `ServiceMonitor` scrapes over HTTPS with the token of the scraping service account.
The controller accepts that token only from a subject bound to the ClusterRole `cloud-dialin-metrics-reader`.
With another release name or `fullnameOverride`, the chart's full name replaces `cloud-dialin` in that name.
List the service account in `metrics.readerSubjects`, or the scrape gets a 403 response.
The `ServiceMonitor` sets `honorLabels: true`.
The controller's series keep the gateway's `namespace` label.

The recording rules average `dialin_site_ready` over 5 minutes first.
They then average that over 1, 7, and 30 days.
A gap in the scrape counts as unknown.
The records and the alerts combine the series over the identity labels with `max`.
A controller rollout then leaves one series per site.

The alert `siteDown` fires once per site and reason.
A changed reason starts its `for` period again.
The alert `siteNotZoneRedundant` fires for every site on a cluster with one zone.
Disable it there.
The alert `controllerDown` needs `monitoring.serviceMonitor.enabled` and `metrics.enabled`.
Without them, the chart leaves it out.

A Grafana sidecar that selects another label needs `grafana_dashboard: null` to drop the default label.
The site dashboard shows each peer's server.
It shows no zone for a peer, because no metric carries a peer's zone.
The zone count of a site comes from `dialin_site_zones`.

The metrics themselves are in {doc}`metrics`.
