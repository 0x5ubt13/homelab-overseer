# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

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
[0.1.0]: https://github.com/0x5ubt13/homelab-overseer/releases/tag/v0.1.0
