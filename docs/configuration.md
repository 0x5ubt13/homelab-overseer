# Configuration reference

The API is configured with environment variables and, for the `live` provider, a
JSON file describing the services to monitor.

## Environment variables

| Variable | Default | Description |
| --- | --- | --- |
| `HOMELAB_TOKEN` | *(required)* | Bearer token for the data endpoints. 32–256 characters, no whitespace. The iOS app additionally requires printable ASCII, so use something like `openssl rand -hex 32`. |
| `HOMELAB_PROVIDER` | `simulated` | `simulated` serves fixed sample data (labelled `"source": "simulated"`); `live` runs the probes in the configuration file. Any other value stops the server. |
| `HOMELAB_CONFIG` | `/config/overseer.json` | Path to the configuration file. Only read when `HOMELAB_PROVIDER=live`. |
| `HOMELAB_ADDR` | `127.0.0.1:8080` | Listen address. The container image sets `0.0.0.0:8080`. |
| `SSL_CERT_FILE`, `SSL_CERT_DIR` | *(system)* | Standard Go variables to trust a private CA for `https://` probe URLs and `tls` checks (mount the file into the container). |

The server refuses to start if the token or the configuration file is invalid,
and the error names the offending field without echoing its value.

## File format

The file is a single JSON object of at most 1 MiB. Unknown fields, wrong types
and trailing data are rejected.

```json
{
  "prometheus": "http://prometheus:9090",
  "services": [
    {
      "id": "nas",
      "name": "NAS",
      "host": "homeserver",
      "check": {"type": "tcp", "address": "192.168.1.10:445"},
      "metrics": {"cpu": "<PromQL>", "ram": "<PromQL>", "disk": "<PromQL>"},
      "events": [{"id": "nas-temp", "query": "<PromQL>", "format": "CPU: %.0f °C", "warnAbove": 80}]
    }
  ]
}
```

A complete example is in [config.example.json](../config.example.json).

### Top level

| Field | Type | Required | Rules |
| --- | --- | --- | --- |
| `prometheus` | string | Only if a service uses a `prometheus` check, `metrics` or `events` | `http` or `https` base URL; no credentials, query string or fragment; ≤ 512 characters. A path is allowed (e.g. behind a prefix); trailing slashes are removed. |
| `services` | array | Yes | 1–100 services. They are shown in this order. |

### Service

| Field | Type | Required | Rules |
| --- | --- | --- | --- |
| `id` | string | Yes | `^[a-z0-9][a-z0-9-]{0,63}$`, unique. Used in URLs (`/api/v1/services/{id}`) and as the prefix of alert and event IDs. |
| `name` | string | Yes | Display name, ≤ 128 characters, no control characters. |
| `host` | string | Yes | Display text for the machine the service runs on (the metrics describe this host), ≤ 128 characters, no control characters. It is not contacted. |
| `check` | object | Yes | Decides the service status. See [Checks](#checks). |
| `metrics` | object | No | CPU, RAM and disk percentages. See [Metrics](#metrics). |
| `events` | array | No | Up to 5 values to show as events. See [Events](#events). |

Text fields must be valid UTF-8 and free of control characters, including line breaks.

## Checks

Each check has a `type` and only the fields listed for that type; any other
field is rejected. The resulting status is one of `healthy`, `degraded`, `down`
or `unknown`.

### `prometheus`

| Field | Rules |
| --- | --- |
| `query` | Required. A single-line PromQL instant query, ≤ 1,024 characters. |

The query must return a vector with exactly one series:

| Result | Status | Event ID |
| --- | --- | --- |
| `1` | `healthy` | – |
| `0` | `down` | – |
| any other number | `unknown` | `<id>-value` |
| no series, several series, or a non-finite value | `unknown` | `<id>-nodata` |
| query rejected or failed | `unknown` | `<id>-query` |
| Prometheus not responding | `unknown` | `<id>-prometheus` |

`up{job="..."}` is a common choice; remember that `up` means "the scrape
succeeded", which is not always the same as "the application is healthy".

```json
{"type": "prometheus", "query": "up{job=\"node\"}"}
```

### `http`

| Field | Rules |
| --- | --- |
| `url` | Required. `http` or `https` URL, ≤ 512 characters, no credentials or fragment. A query string is allowed. |
| `hostHeader` | Optional `host[:port]` sent as the `Host` header, for services with a hostname allow-list. |
| `expectStatus` | Optional, 100–599. Default: any `2xx`. |
| `json` | Optional, up to 10 [assertions](#assertions). Every one must hold, otherwise the service is `down`. |
| `degradedIf` | Optional, up to 10 [assertions](#assertions). Each one that holds marks the service `degraded` and adds an event `<id>-degraded-N` (N is its 1-based position). |

The probe sends a `GET` and:

- does **not** follow redirects: a `3xx` is a failure unless it equals `expectStatus`;
- ignores `HTTP_PROXY`/`HTTPS_PROXY`;
- verifies TLS certificates against the system CA roots (there is no option to
  skip verification; see `SSL_CERT_FILE` above for private CAs);
- reads at most 1 MiB of body; if `json` or `degradedIf` is set, the body must be
  valid JSON.

Failures make the service `down` with an event `<id>-probe`, for example
`HTTP probe failed: HTTP 503.`, `… timeout.`, `… unreachable.` or
`… invalid response.`

```json
{
  "type": "http",
  "url": "http://host.docker.internal:8000/health",
  "hostHeader": "localhost:8000",
  "expectStatus": 200,
  "json": [{"field": "status", "equals": "ok"}],
  "degradedIf": [
    {"field": "checks.database", "notEquals": "ok", "message": "The database check is failing."},
    {"field": "warnings", "empty": false}
  ]
}
```

### `dns`

| Field | Rules |
| --- | --- |
| `server` | Required `host:port` of the DNS server to ask, e.g. `192.168.1.1:53`. |
| `name` | Required DNS name to resolve (not an IP address). |

The lookup goes only to `server` (never the container's resolver) and uses the
fully qualified name, so search domains do not apply. Any A or AAAA answer is
`healthy`; an error or an empty answer is `down` with an event `<id>-probe`.

```json
{"type": "dns", "server": "192.168.1.1:53", "name": "router.lan"}
```

### `tcp`

| Field | Rules |
| --- | --- |
| `address` | Required `host:port`, port 1–65535. |

The probe opens a TCP connection and closes it immediately. A failure is `down`
with an event `<id>-probe`.

```json
{"type": "tcp", "address": "192.168.1.10:22"}
```

### `tls`

| Field | Rules |
| --- | --- |
| `address` | Required `host:port`, port 1–65535. |
| `serverName` | Optional DNS name (not an IP address) sent as SNI and checked against the certificate. Default: the host of `address`. Set it when `address` is an internal name or IP, e.g. `host.docker.internal:443` behind a reverse proxy. |
| `warnDays` | Optional, 1–365, default 14. A valid certificate that expires within this many days makes the service `degraded`. |

The probe performs a TLS handshake within the shared deadline, sends no
application data and closes the connection. The certificate chain is verified
as for `https://` URLs: against the system CA roots, and the certificate must
cover the server name and be within its validity period. There is deliberately
no option to skip verification; if you use a private CA, mount its certificate
and set `SSL_CERT_FILE` (see [Environment variables](#environment-variables)).

| Result | Status | Events |
| --- | --- | --- |
| valid, expires in more than `warnDays` | `healthy` | `<id>-cert`: `Certificate valid until 2027-03-30.` |
| valid, expires within `warnDays` | `degraded` | `<id>-cert`: `Certificate expires in 9 days (2027-03-30).` |
| expired, not yet valid, untrusted or for another name | `down` | `<id>-probe`: `TLS check failed: certificate expired.` (or `certificate not yet valid`, `untrusted certificate`, `name mismatch`), and `<id>-cert` with the expiry date |
| no certificate obtained | `down` | `<id>-probe`: `TLS check failed: connection failed.` (or `timeout`, `handshake failed`) |

Dates are in UTC. Messages are fixed texts: raw errors are never reported.

```json
{"type": "tls", "address": "host.docker.internal:443", "serverName": "homelab.example.com", "warnDays": 21}
```

### Assertions

Used by `json` and `degradedIf` in `http` checks.

```json
{"field": "a.b.0.c", "equals": "ok", "message": "Optional event text"}
```

| Field | Rules |
| --- | --- |
| `field` | Dotted path into the JSON body: 1–8 segments of `[A-Za-z0-9_-]` (≤ 64 characters each). Numeric segments index arrays (`items.0.name`). |
| `equals` | The value must exist and equal this string, number, boolean or `null`. |
| `notEquals` | Holds when the value is missing or differs. |
| `empty` | `true` holds for a missing value, `null`, `""`, `[]` and `{}`; `false` holds otherwise. |
| `message` | Optional event text, ≤ 200 characters. A generic message is used otherwise. |

Exactly one of `equals`, `notEquals` and `empty` is required. Comparisons are
strict about type: `"3"` does not equal `3`. A missing field never equals anything.

## Metrics

```json
"metrics": {
  "cpu": "100*(1-avg(rate(node_cpu_seconds_total{mode=\"idle\"}[5m])))",
  "ram": "100*(1-node_memory_MemAvailable_bytes/node_memory_MemTotal_bytes)",
  "disk": "100*(1-node_filesystem_avail_bytes{mountpoint=\"/\"}/node_filesystem_size_bytes{mountpoint=\"/\"})"
}
```

Each of `cpu`, `ram` and `disk` is an optional single-line PromQL query
(≤ 1,024 characters) that returns one series with a **percentage**; at least one
must be set. Values are rounded to one decimal place; values slightly outside
0–100 (down to −1 and up to 101) are clamped, anything further out is treated
as unknown. A metric that is not configured, not answered or not a single
finite value is sent as `null`, never `0`.

Metrics feed the built-in alert rules:

| Rule | Condition |
| --- | --- |
| `disk_percent_gte_85` | disk ≥ 85 |
| `cpu_percent_gte_90` | CPU ≥ 90 |
| `ram_percent_gte_90` | RAM ≥ 90 |
| `service_down` | status is `down` |

A `healthy` service with any alert is reported as `degraded`.

The queries above assume [node-exporter](https://github.com/prometheus/node_exporter).
If you monitor several hosts, add a label selector such as `{instance="nas:9100"}`
so that each query returns exactly one series.

## Events

```json
"events": [
  {"id": "nas-temp", "query": "max(node_hwmon_temp_celsius)", "format": "CPU temperature: %.0f °C", "warnAbove": 80}
]
```

| Field | Rules |
| --- | --- |
| `id` | Required, same pattern as service IDs, unique within the service. IDs reserved for probe events are rejected: `<service id>-probe`, `-prometheus`, `-query`, `-nodata`, `-value`, `-cert` and `-degraded-…`. |
| `query` | Required single-line PromQL query (≤ 1,024 characters) returning one series. |
| `format` | Required, ≤ 128 characters, with exactly one value verb: `%v`, `%f` or `%.Nf` (N = 0–9). Write `%%` for a literal percent sign. |
| `warnAbove` | Optional number. When the value is at or above it, ` (warning: at or above <n>)` is appended. |

Events whose query returns no single finite value are omitted. Events are
informational: they do not change the status or raise alerts.

## When Prometheus is unavailable

If none of the Prometheus queries in a snapshot gets a valid answer, Prometheus
is considered unreachable:

- services with a `prometheus` check report `unknown` (never `down`), with an
  event `<id>-prometheus`;
- services with another check type keep their own status; their metrics are
  `null` and they get an event `<id>-prometheus` saying metrics are unavailable;
- configured events are omitted.

## Timing

All probes and queries in a snapshot run concurrently (at most 16 at a time) and
share a single 2-second deadline, however many services are configured.
Identical PromQL queries are sent once per snapshot. Each event is stamped with
the time its probe or query finished, and each service's `updatedAt` is the
latest of those times.
