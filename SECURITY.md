# Security policy

## Supported versions

Only the latest release (and the `latest` image tag) receives security fixes.
Please upgrade before reporting, if you can.

| Version | Supported |
| --- | --- |
| Latest release | Yes |
| Older releases, `edge` | No |

## Reporting a vulnerability

Please **do not** open a public issue for security problems.

Report privately through GitHub: go to the repository's **Security** tab and choose
**Report a vulnerability**
([direct link](https://github.com/0x5ubt13/homelab-overseer/security/advisories/new)).
Include the version, the configuration involved (redacted) and the steps to
reproduce.

This is a hobby project maintained on a best-effort basis. I aim to acknowledge
reports within 7 days and to agree a fix and disclosure timeline with you after
that. Credit is given in the advisory unless you prefer otherwise.

### Scope

In scope:

- the Go API in this repository and the container image published at
  `ghcr.io/0x5ubt13/homelab-overseer`;
- the example deployment files (`compose.example.yaml`, `Dockerfile`) and the
  security claims made in this document.

Out of scope:

- the iOS app (report through the app's own channels);
- vulnerabilities in the services you monitor, your reverse proxy, Prometheus,
  Tailscale or Docker itself;
- deployments that ignore the guidance below, for example exposing the API
  without TLS;
- denial of service through the global rate limit (documented below), and
  findings that require the token or control of the configuration file.

## Threat model

The API is designed for a single user monitoring their own homelab. It assumes:

- the **host and the Docker administrator are trusted**: anyone who can read the
  container's environment or the configuration file can read the token and the
  probe targets;
- the **configuration file is trusted**: it is written by the administrator and
  defines every address the API will ever contact;
- the **network between the phone and the API is not trusted**, so TLS is
  required (the iOS app refuses plain HTTP and redirects);
- **anyone who can reach the API may try to guess the token**, so the token is
  the security boundary for all data endpoints.

What the API does to keep that boundary small (each point reflects the code):

- **Authentication:** every endpoint except `/healthz` requires
  `Authorization: Bearer <token>`. The server keeps only the SHA-256 digest of
  the token and compares digests with `crypto/subtle.ConstantTimeCompare`. The
  token must be 32–256 non-whitespace characters or the server will not start.
- **Rate limiting:** a single global budget of 120 requests per minute,
  counted before authentication and without trusting proxy headers; excess
  requests get `429` with `Retry-After: 60`. Because the budget is global, a
  client that can reach the API can exhaust it and lock out the phone for up to
  a minute; keep the API on a private network.
- **Request limits:** only `GET`; any request body is rejected (`413`); request
  URIs over 2,048 bytes are rejected (`414`); headers are limited to 8 KiB;
  unknown query parameters are rejected. Server timeouts: 3 s to read headers,
  5 s to read the request, 8 s to write the response, 30 s idle.
- **Bounded responses:** each request gets a 3-second budget to collect a
  snapshot; responses larger than 256 KiB are replaced with an error. Snapshots
  are validated (identifiers, statuses, 0–100 percentages, event counts) before
  they are sent. Responses carry `Cache-Control: no-store` and
  `X-Content-Type-Options: nosniff`.
- **Read-only probes:** probes are limited to Prometheus instant queries, HTTP
  `GET`, DNS lookups, TCP connects and TLS handshakes (no application data is
  sent). Targets come only from the configuration
  file; nothing from an incoming request reaches a probe.
- **Probe limits:** all probes in a snapshot share a 2-second deadline and at
  most 16 run at once. HTTP probes never follow redirects, ignore proxy
  environment variables, read at most 1 MiB of body and 64 KiB of headers, and
  verify TLS certificates; `tls` checks verify the chain and name the same way
  (there is no option to skip verification anywhere). DNS checks
  query only the configured server, using a fully qualified name.
- **No host access:** no Docker socket, no command execution, no writes. The
  files the API reads are its configuration and the CA certificates used to
  verify TLS.
- **Strict configuration:** the configuration file (at most 1 MiB) is decoded
  with unknown fields rejected and fully validated at start-up; an invalid file
  stops the server.
- **No secrets in logs:** the API does not log requests. It logs one start-up
  line (version, provider and service count) and fatal errors. Configuration
  errors name the offending field, never its value, and probe failures are
  reported as fixed phrases (`timeout`, `unreachable`, `HTTP 503`…) rather than
  raw errors that might contain URLs.
- **Container:** the image is built from `scratch` with a static binary
  (`CGO_ENABLED=0`, `-trimpath`) and runs as the unprivileged user `65532`.
  `compose.example.yaml` adds `read_only: true`, `cap_drop: [ALL]`,
  `no-new-privileges`, process and memory limits, and publishes no ports.
- **Dependencies:** the only third-party Go module is
  `github.com/skip2/go-qrcode`, used solely to draw pairing QR codes; its checksum
  is pinned in `go.sum` and verified at build time.

Not provided by the API itself: TLS (terminate it at a reverse proxy or
Tailscale), per-client tokens or scopes, and audit logging.

## Deployment guidance

- **Never expose the API without TLS.** Terminate HTTPS with a publicly trusted
  certificate at a reverse proxy or with Tailscale Serve. See
  [docs/deployment.md](docs/deployment.md).
- **Keep it private.** Prefer a LAN-only hostname plus a VPN such as Tailscale
  for remote access. Exposing it to the internet makes the token the only
  barrier and the global rate limit easy to exhaust.
- **Use a strong, random token**, e.g. `openssl rand -hex 32`, stored in a `.env`
  file with mode `0600` that is never committed. Store a copy in a password
  manager.
- **Treat the pairing QR code as the token.** Generate it locally (for example
  with `docker exec overseer-api /server pair --url …`), scan it, then clear the
  screen and scrollback or delete the image. The `pair` command never logs the
  token, and its PNG output is created with mode `0600` and never overwrites an
  existing file.
- **Keep the container on a private Docker network** shared only with the
  reverse proxy. Other containers on that network can reach the API; network
  membership is not authentication.
- **Keep the image up to date**, and pin a version tag if you prefer to upgrade
  deliberately.

### Rotating the token

Rotate it if it may have leaked (for example, a shared screenshot of the QR
code) and from time to time otherwise:

1. Generate a new token: `openssl rand -hex 32`.
2. Replace `HOMELAB_TOKEN` in your `.env` file.
3. Recreate the container: `docker compose up -d --force-recreate overseer-api`.
   The old token stops working as soon as the new process starts.
4. Generate a new pairing QR code
   (`docker exec overseer-api /server pair --url https://<your-hostname>`) and
   scan it in the app (or paste the new token in the app's settings). Clear the
   screen and scrollback, or delete the QR image, afterwards.
