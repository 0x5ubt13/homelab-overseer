---
title: Support
permalink: /support/
---

# Homelab Overseer support

Homelab Overseer is a hobby project by one developer. Help is best-effort, but every
report is read.

## Getting started

1. Run the [Homelab Overseer API](https://github.com/0x5ubt13/homelab-overseer#quick-start)
   on your server with Docker.
2. Make it reachable over HTTPS with a publicly trusted certificate (see
   [deployment options](https://github.com/0x5ubt13/homelab-overseer/blob/main/docs/deployment.md)).
3. Generate a pairing QR code and scan it from the app (**Pair with QR Code**).

No server yet? Tap **Try the Demo** in the app to see how it works with sample data.

## Common problems

- **"The connection failed" or a certificate error:** the app only accepts HTTPS with
  a certificate iOS trusts. Self-signed certificates are not supported yet.
- **Works at home but not away:** if your server is only on your local network, you
  need a VPN such as Tailscale to reach it remotely.
- **"Unauthorised" (HTTP 401):** the token changed on the server. Generate a new QR
  code and pair again.
- **Local network scans find nothing:** allow **Local Network** for Homelab Overseer
  in the iOS Settings app.

## Contact

- Bugs and questions: [open an issue](https://github.com/0x5ubt13/homelab-overseer/issues/new/choose).
- Security problems: please report them privately, as described in the
  [security policy](https://github.com/0x5ubt13/homelab-overseer/security/policy).

See also the [privacy policy](../privacy/).
