# Homelab Overseer API

[![CI](https://github.com/0x5ubt13/homelab-overseer/actions/workflows/ci.yml/badge.svg)](https://github.com/0x5ubt13/homelab-overseer/actions/workflows/ci.yml)
[![Licence: MIT](https://img.shields.io/badge/licence-MIT-blue.svg)](LICENSE)
[![Go version](https://img.shields.io/github/go-mod/go-version/0x5ubt13/homelab-overseer)](go.mod)

A small, self-hosted, read-only status API for your homelab, and the server half
of **Homelab Overseer**, a free iPhone app (App Store: coming soon).

It runs in Docker next to your services, checks them on demand (Prometheus
queries, HTTP, DNS, TCP and TLS certificates), applies a few deterministic alert
rules and serves a JSON snapshot to the app over HTTPS. That's all it does: no
agents, no database, no Docker socket, no commands on your hosts, and one small
Go dependency, for QR codes.

> This is a hobby project. It works for me, it is tested, and I have tried to
> make it safe by default, but please read [SECURITY.md](SECURITY.md) before
> putting it on a network.

## How it fits together

```
iPhone app ──HTTPS + bearer token──▶ your reverse proxy ──HTTP──▶ this API ──▶ Prometheus, HTTP, DNS, TCP, TLS
```

- You pair the app once by scanning a QR code containing your server's URL and
  token. The app keeps the token in the iOS Keychain.
- The app only connects over **HTTPS with a publicly trusted certificate** and
  refuses redirects.
- Alert explanations in the app are generated **on the iPhone**. This server
  sends nothing to any cloud service; it only talks to the targets in your
  configuration file.

## Features

- **Checks:** `prometheus` (instant query, `1` = healthy, `0` = down), `http`
  (status code, JSON body assertions and "degraded if" conditions), `dns`
  (resolve a name through a specific server), `tcp` (connect) and `tls`
  (certificate validity and expiry: degraded when it expires within a
  configurable number of days).
- **Metrics:** optional CPU, RAM and disk percentages per service from Prometheus,
  plus up to five custom events (temperatures, queue lengths…) with warning
  thresholds.
- **Alert rules** on the server: disk ≥ 85 %, CPU ≥ 90 %, RAM ≥ 90 %, service down.
- **Honest data:** a value that could not be measured is `null`, never `0`; if
  Prometheus is down, services that depend on it are `unknown`, not `down`.
- **Bounded:** one shared 2-second deadline for all probes, size limits
  everywhere, strict configuration validation at start-up.
- **Small:** a static binary in a `scratch` image for `linux/amd64` and
  `linux/arm64` (a Raspberry Pi is plenty), running as a non-root user.
- **Pairing:** `/server pair` prints the app's pairing QR code in your terminal.
- A `simulated` mode with clearly labelled sample data, for trying things out.

## Quick start

You need Docker with Compose, and some way to serve HTTPS with a trusted
certificate (see [Access and TLS](#access-and-tls)).

```sh
mkdir homelab-overseer && cd homelab-overseer
base=https://raw.githubusercontent.com/0x5ubt13/homelab-overseer/main
curl -fsSLo compose.yaml "$base/compose.example.yaml"
curl -fsSLo config.json  "$base/config.example.json"

# A random token, readable only by you
printf 'HOMELAB_TOKEN=%s\n' "$(openssl rand -hex 32)" > .env
chmod 600 .env

# Describe your own services
$EDITOR config.json

# The example joins an external Docker network shared with your reverse proxy
docker network create proxy 2>/dev/null || true
docker compose up -d
docker compose logs overseer-api
```

Then point your reverse proxy at `http://overseer-api:8080` and check
`https://<your-hostname>/healthz` returns `{"status":"ok"}`.

### Pair the app

Print the pairing QR code in your terminal and scan it with the app
(**Pair with QR Code**):

```sh
docker exec overseer-api /server pair --url https://<your-hostname>
```

The container already has the token, so you never type it. The code *is* the
credential: clear the screen (and the terminal's scrollback) once the app is
paired. See [Pairing the app](#pairing-the-app) for details.

To try it locally first, uncomment the `127.0.0.1:8080:8080` port in
`compose.yaml` (and set `HOMELAB_PROVIDER: simulated` if you just want sample
data), then run:

```sh
curl http://127.0.0.1:8080/healthz
curl -H "Authorization: Bearer $(sed -n 's/^HOMELAB_TOKEN=//p' .env)" http://127.0.0.1:8080/api/v1/services
```

The app itself will not connect over plain HTTP.

## Configuration

Environment variables:

| Variable | Default | Purpose |
| --- | --- | --- |
| `HOMELAB_TOKEN` | *(required)* | Bearer token, 32–256 characters without whitespace |
| `HOMELAB_PROVIDER` | `simulated` | `live` to run your checks, `simulated` for sample data |
| `HOMELAB_CONFIG` | `/config/overseer.json` | Path to the configuration file |
| `HOMELAB_ADDR` | `0.0.0.0:8080` in the image | Listen address |

The configuration file lists the services to monitor:

```json
{
  "prometheus": "http://prometheus:9090",
  "services": [
    {
      "id": "homeserver",
      "name": "Home server",
      "host": "homeserver",
      "check": {"type": "prometheus", "query": "up{job=\"node\"}"},
      "metrics": {
        "cpu": "100*(1-avg(rate(node_cpu_seconds_total{mode=\"idle\"}[5m])))",
        "ram": "100*(1-node_memory_MemAvailable_bytes/node_memory_MemTotal_bytes)"
      }
    },
    {
      "id": "web-app",
      "name": "Web app",
      "host": "homeserver",
      "check": {"type": "http", "url": "http://host.docker.internal:8000/health", "json": [{"field": "status", "equals": "ok"}]}
    },
    {"id": "dns", "name": "Local DNS", "host": "router", "check": {"type": "dns", "server": "192.168.1.1:53", "name": "router.lan"}},
    {"id": "ssh", "name": "SSH", "host": "homeserver", "check": {"type": "tcp", "address": "192.168.1.10:22"}}
  ]
}
```

Unknown fields are rejected and every value is validated at start-up; if
anything is wrong the server exits and the log names the field. The full
reference, including assertions, events and what happens when Prometheus is
unavailable, is in [docs/configuration.md](docs/configuration.md). A fuller
example is in [config.example.json](config.example.json).

## Access and TLS

The API serves plain HTTP inside its container; put something in front of it
that terminates TLS with a publicly trusted certificate. In order of preference:

1. **LAN-only hostname + Tailscale** (what I use): a reverse proxy (Nginx Proxy
   Manager, Caddy, Traefik) with a Let's Encrypt certificate obtained through a
   DNS-01 challenge, a DNS record pointing at the server's LAN address, and a
   Tailscale subnet route for access away from home.
2. **Tailscale Serve** with an automatic `*.ts.net` certificate: no domain or
   proxy needed, reachable only from your tailnet.
3. **A public reverse proxy or tunnel:** possible, but discouraged, because the
   token becomes the only barrier.

Never expose the API without TLS. Step-by-step instructions, token rotation and
upgrades are in [docs/deployment.md](docs/deployment.md).

## Pairing the app

The app pairs by scanning a QR code whose content is this JSON:

```json
{"kind":"homelab-overseer","version":1,"backendURL":"https://homelab.example.com","token":"<your token>"}
```

- `backendURL` must be an `https://` origin: a host and optional port, with no
  path, query, fragment or credentials.
- `token` must be 32–256 printable ASCII characters (the hex output of
  `openssl rand -hex 32` is ideal: it also needs no JSON escaping).
- The app shows the host and asks you to confirm before saving the token.

Generate the code **locally**; never paste the token into an online QR
generator. The easiest way is the built-in `pair` command, which reads
`HOMELAB_TOKEN` from the environment, validates the URL and token exactly as the
app does and prints the code with half-block characters (error correction level
M, with a quiet zone):

```sh
docker exec overseer-api /server pair --url https://homelab.example.com
```

The warning it prints goes to standard error and never contains the token. To
write a PNG instead (mode `0600`; an existing file or symlink is never
overwritten), run the binary outside the container, where it can write a file
(the container's file system is read-only):

```sh
set -a; . ./.env; set +a     # loads HOMELAB_TOKEN without typing it
go run github.com/0x5ubt13/homelab-overseer@latest pair --url https://homelab.example.com --png pairing.png
```

Delete the file once you have scanned it.

Alternatively, with [`qrencode`](https://fukuchi.org/works/qrencode/) (packaged as
`qrencode` on Debian/Ubuntu, Fedora, Arch, Alpine and Homebrew):

```sh
set -a; . ./.env; set +a     # loads HOMELAB_TOKEN without typing it
printf '{"kind":"homelab-overseer","version":1,"backendURL":"%s","token":"%s"}' \
  "https://homelab.example.com" "$HOMELAB_TOKEN" | qrencode -t ANSIUTF8
```

This prints the code in the terminal, so no image is written to disk (`printf`
is a shell built-in, so the token does not appear in the process list). To
write a PNG instead, use `qrencode -o pairing.png` after `umask 077`, and delete
the file once you have scanned it. Anyone with the code has the token.

You can also enter the URL and token by hand in the app's settings.

## API

| Endpoint | Auth | Description |
| --- | --- | --- |
| `GET /healthz` | None | Liveness of the API process only: `{"status":"ok"}` |
| `GET /api/v1/services?limit=N` | Bearer | Snapshot of all services. `limit` is 1–100 (default 100); if more services are configured than `limit`, the API answers `422` instead of truncating. |
| `GET /api/v1/services/{id}` | Bearer | The same snapshot, containing only that service |

Each snapshot has a `source` (`live` or `simulated`), an `observedAt` time and a
list of services with `status` (`healthy`, `degraded`, `down` or `unknown`),
`metrics` (`cpu`, `ram`, `disk` as 0–100 or `null`), `alerts`, `events` and
`updatedAt`. Errors are JSON, e.g. `{"error":"unauthorized"}`. The contract is
[docs/openapi.json](docs/openapi.json) (OpenAPI 3.0.3), and the tests check real
responses against it.

## Security

In short: SHA-256 token digest compared in constant time, a global rate limit of
120 requests per minute, `GET` only with strict size and time limits, read-only
probes with a shared deadline, capped response bodies, no redirects or proxies,
strict configuration validation, no secrets in logs, and a non-root container
from `scratch`. The example Compose file adds a read-only root filesystem,
`cap_drop: ALL`, `no-new-privileges` and resource limits, and publishes no ports.

Read [SECURITY.md](SECURITY.md) for the threat model, deployment guidance and how
to report a vulnerability privately.

## Development

Requires the Go version in [go.mod](go.mod). Standard library only, apart from
[`github.com/skip2/go-qrcode`](https://github.com/skip2/go-qrcode) (MIT) for the
`pair` command.

```sh
gofmt -l .                  # should print nothing
go vet ./...
go test -race ./...

# Run with sample data on 127.0.0.1:8080
HOMELAB_TOKEN="$(openssl rand -hex 32)" go run .

# Build the image
docker build --build-arg VERSION=dev -t homelab-overseer .
```

See [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request.

## Licence

[MIT](LICENSE) © 2026 0x5ubt13
