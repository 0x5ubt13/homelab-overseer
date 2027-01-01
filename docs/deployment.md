# Deployment guide

The API speaks plain HTTP on port 8080 inside its container and has no TLS of its
own. The iOS app only connects over **HTTPS with a publicly trusted certificate**,
does not follow redirects and does not accept self-signed certificates, so
something in front of the API must terminate TLS. This guide covers three ways
to do that, from most to least recommended.

**Never expose the API without TLS.** The bearer token travels in every request.

## Before you start

1. Install Docker with the Compose plugin on the machine that will run the API.
2. Create a directory for the deployment and copy in
   [compose.example.yaml](../compose.example.yaml) (as `compose.yaml`),
   [config.example.json](../config.example.json) (as `config.json`) and
   [.env.example](../.env.example) (as `.env`).
3. Generate a token and store it in `.env`:

   ```sh
   printf 'HOMELAB_TOKEN=%s\n' "$(openssl rand -hex 32)" > .env
   chmod 600 .env
   ```

   Keep a copy in a password manager. Do not commit `.env` or paste the token
   into logs, issues or chats.
4. Describe your services in `config.json` (see the
   [configuration reference](configuration.md)).

### Reaching services from the container

The API probes services from inside its container:

- **Other containers** on a shared Docker network are reachable by service or
  container name, e.g. `http://prometheus:9090`. Add the API to that network in
  `compose.yaml`.
- **Services on the Docker host itself** (for example a DNS server or an app
  running under systemd) are reachable as `host.docker.internal`, which the
  example maps to the host with `extra_hosts: ["host.docker.internal:host-gateway"]`.
  The service must listen on an address the Docker bridge can reach, not only
  on `127.0.0.1`; check your host firewall too.
- **Other machines on your LAN** are reachable by IP address or by a name the
  container can resolve.

## Option A: LAN-only hostname with a real certificate, plus Tailscale (recommended)

This is how the author runs it. The API is only reachable from the home network,
yet it has a publicly trusted certificate, and remote access goes through a VPN.

```
iPhone ──HTTPS──▶ reverse proxy (TLS, LAN only) ──HTTP──▶ overseer-api:8080
   └── away from home: through a Tailscale subnet route to the same LAN address
```

You need a domain you control at a DNS provider with an API that your proxy
supports for ACME DNS-01 challenges (Cloudflare, deSEC, Route 53, OVH, etc.).

1. **Docker network.** Put the reverse proxy and the API on a shared network:

   ```sh
   docker network create proxy
   ```

   The example Compose file joins an external network called `proxy`; attach your
   proxy container to it as well.

2. **Start the API.**

   ```sh
   docker compose up -d
   docker compose logs overseer-api   # expect: homelab API … started; provider=live services=N
   ```

3. **DNS record.** Create a record such as `homelab.example.com` that resolves to
   the server's **LAN address** (for example `192.168.1.10`). Either:
   - a public DNS-only `A` record pointing at the private address (simple; it
     reveals only an internal IP address), or
   - split DNS: a local override on your router, Pi-hole, AdGuard Home or similar,
     with no public record at all.

   Give the server a fixed address (a DHCP reservation) so the record stays valid.

4. **Certificate with DNS-01.** Because the hostname is not reachable from the
   internet, use the DNS-01 challenge, which proves control of the domain through
   a TXT record instead of an inbound connection. Create an API token at your DNS
   provider limited to editing DNS for that zone.

5. **Proxy host.** Forward `homelab.example.com` to `http://overseer-api:8080`:

   - **Nginx Proxy Manager:** add a proxy host with scheme `http`, forward host
     `overseer-api`, port `8080`. On the SSL tab, request a Let's Encrypt
     certificate with "Use a DNS Challenge", choose your provider and paste the
     API token; enable "Force SSL".
   - **Caddy** (built with your DNS provider's module):

     ```caddyfile
     homelab.example.com {
         tls {
             dns cloudflare {env.CLOUDFLARE_API_TOKEN}
         }
         reverse_proxy overseer-api:8080
     }
     ```

   - **Traefik:** configure a certificate resolver with `dnsChallenge` for your
     provider, then add labels to the API service in `compose.yaml`:

     ```yaml
     labels:
       traefik.enable: "true"
       traefik.http.routers.overseer.rule: Host(`homelab.example.com`)
       traefik.http.routers.overseer.entrypoints: websecure
       traefik.http.routers.overseer.tls.certresolver: dns
       traefik.http.services.overseer.loadbalancer.server.port: "8080"
     ```

   Make sure the proxy's HTTPS listener is not forwarded from your router to the
   internet, and that it does not answer the hostname on a public tunnel or a
   catch-all route.

6. **Test from the LAN.**

   ```sh
   curl https://homelab.example.com/healthz
   # {"status":"ok"}
   curl -H "Authorization: Bearer $HOMELAB_TOKEN" https://homelab.example.com/api/v1/services
   ```

7. **Remote access with a Tailscale subnet route.** Install Tailscale on the
   server (or any always-on machine on the same LAN) and advertise the server's
   address as a route:

   ```sh
   sudo tailscale up --advertise-routes=192.168.1.10/32
   ```

   Approve the route in the Tailscale admin console and install Tailscale on the
   iPhone. With Tailscale connected, the same hostname and certificate work from
   anywhere. If you use split DNS rather than a public record, also make the name
   resolvable over Tailscale (for example with Tailscale's split DNS settings
   pointing at your local DNS server).

## Option B: Tailscale Serve with a `*.ts.net` certificate

No domain and no reverse proxy are needed; the API is only reachable from your
tailnet. Enable MagicDNS and HTTPS certificates in the Tailscale admin console
first.

The simplest set-up runs Tailscale on the Docker host and serves the API through
a loopback port:

1. In `compose.yaml`, publish the port on loopback only and remove the external
   network if you do not need it:

   ```yaml
   ports:
     - "127.0.0.1:8080:8080"
   ```

2. Serve it over HTTPS on the tailnet:

   ```sh
   sudo tailscale serve --bg http://127.0.0.1:8080
   tailscale serve status
   ```

3. Pair the app with `https://<machine-name>.<tailnet-name>.ts.net`. The iPhone
   must be connected to Tailscale to reach it, at home as well as away.

Alternatively, run a Tailscale container as a sidecar with its own node name
and use its `serve` configuration to proxy to `http://overseer-api:8080`.

Do **not** use Tailscale Funnel: it publishes the service to the internet.

## Option C: public reverse proxy or tunnel (discouraged)

You can publish the API through a reverse proxy with an open port, or through a
tunnel such as Cloudflare Tunnel, with a normal public certificate. It works, but:

- the token becomes the only barrier between the internet and your homelab
  status, service names and internal hostnames;
- anyone can exhaust the global rate limit (120 requests per minute) and lock
  the app out.

If you choose this route, at least add an access layer in front of it that the
app can pass (for example an IP allow-list), use a long random token, rotate it
regularly and watch the proxy's logs.

## Pairing the app

Once `https://<your-hostname>/healthz` answers from the phone's network, pair the
app by scanning a QR code that contains the URL and the token. The container
prints one in your terminal:

```sh
docker exec overseer-api /server pair --url https://<your-hostname>
```

Clear the screen and the terminal's scrollback once the app is paired: anyone
with the code has the token. See [Pairing](../README.md#pairing-the-app) in the
README for the payload format and other ways to generate the code locally.

## Rotating the token

1. `printf 'HOMELAB_TOKEN=%s\n' "$(openssl rand -hex 32)" > .env`
2. `docker compose up -d --force-recreate overseer-api` — the old token stops
   working immediately.
3. Re-pair the app: run
   `docker exec overseer-api /server pair --url https://<your-hostname>`, scan the
   new code (or paste the new token into the app's settings), then clear the
   screen and scrollback (or delete the QR image if you wrote one).

## Upgrading

Images are published at `ghcr.io/0x5ubt13/homelab-overseer`:

| Tag | Meaning |
| --- | --- |
| `latest` | Latest release |
| `X.Y.Z`, `X.Y` | A specific release or minor series |
| `edge` | Latest commit on `main` (may be unstable) |

To upgrade:

```sh
docker compose pull
docker compose up -d
docker compose logs overseer-api   # check the version in the start-up line
```

Read the [changelog](../CHANGELOG.md) first: configuration changes are listed
there, and an invalid configuration stops the server at start-up rather than
running with surprises. If you build from source instead, use `build: .` in
`compose.yaml` and run `docker compose up -d --build`.

Auto-updaters such as Watchtower work, but pinning a version and upgrading
deliberately is safer for something that holds a credential.

## Troubleshooting

| Symptom | Likely cause |
| --- | --- |
| Container exits at start-up | Token missing, too short or containing whitespace, or the configuration file is missing or invalid. `docker compose logs overseer-api` names the field. |
| `401 unauthorized` | Wrong token, or a proxy stripped the `Authorization` header. |
| `429 rate_limited` | More than 120 requests in a minute from all clients combined. |
| `422 limit_too_small` | The client asked for fewer services than are configured (`?limit=`). |
| A service is `down` with `unreachable` | The container cannot reach the target: check the network, `host.docker.internal` and host firewall. |
| `https://` probe fails although the site works | The certificate is not trusted by the public CA roots; mount your CA and set `SSL_CERT_FILE`. |
| A `tls` check reports `untrusted certificate` | As above: the certificate was issued by a private CA. Mount it and set `SSL_CERT_FILE`. |
| A `tls` check reports `name mismatch` | The certificate does not cover the name checked: set `serverName` to the public hostname when `address` is an internal name or IP. |
| `pair` says the URL is invalid | Use the bare origin, `https://host` or `https://host:port`, without a path, query, fragment or credentials. |
| All Prometheus-based services are `unknown` | Prometheus is not reachable from the container at the configured `prometheus` URL. |
| The app refuses to connect | The URL is not HTTPS, the certificate is not publicly trusted, or the proxy answers with a redirect. |
