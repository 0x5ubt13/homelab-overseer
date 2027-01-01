# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.2.0] - 2027-01-01

### Added

- `pair` command (`/server pair --url https://host[:port]`, also runnable with
  `docker exec`) that prints the app's pairing QR code to the terminal, or writes it
  to a new PNG file with `--png`. It validates the URL and token as the app does and
  warns that the code contains a reusable credential.
- `tls` check type: verifies the certificate chain and name of a TLS endpoint and
  reports its expiry date; `degraded` when it expires within `warnDays` (default 14),
  `down` when it is expired, not yet valid, untrusted, for another name or
  unreachable. Private certificate authorities are trusted through `SSL_CERT_FILE`.

### Changed

- The module now has one third-party dependency, `github.com/skip2/go-qrcode` (MIT),
  used only by the `pair` command; `go.sum` is committed and the Docker build
  downloads and verifies modules.

## [0.1.0] - 2026-12-31

First public release.

### Added

- Read-only JSON API: `GET /healthz`, `GET /api/v1/services` and `GET /api/v1/services/{id}`,
  described by an OpenAPI 3.0.3 contract in `docs/openapi.json` that the test suite checks.
- Bearer-token authentication (SHA-256 digest, constant-time comparison), a global rate
  limit of 120 requests per minute, and strict request size and time limits.
- `simulated` provider with fixed, clearly labelled sample data.
- `live` provider driven by a strictly validated JSON configuration file:
  - `prometheus`, `http`, `dns` and `tcp` checks;
  - JSON body assertions (`json`) and degraded conditions (`degradedIf`) for HTTP checks;
  - optional CPU, RAM and disk percentages and custom events from Prometheus queries;
  - all probes share a two-second deadline per snapshot, with bounded response bodies
    and no redirects or proxies.
- Deterministic server-side alert rules for disk (≥ 85 %), CPU (≥ 90 %), RAM (≥ 90 %)
  and down services.
- Multi-architecture (`linux/amd64`, `linux/arm64`) container image built from `scratch`,
  running as a non-root user, with a version string set at build time.
- Example Docker Compose file, configuration reference and deployment guide.

[Unreleased]: https://github.com/0x5ubt13/homelab-overseer/compare/v0.1.0...HEAD
[0.2.0]: https://github.com/0x5ubt13/homelab-overseer/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/0x5ubt13/homelab-overseer/releases/tag/v0.1.0
