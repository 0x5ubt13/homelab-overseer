# Contributing

Thanks for your interest in Homelab Overseer. This is a small hobby project, so
contributions are very welcome but reviews may take a little while.

## Before you start

- **Bugs:** open an issue with the bug report template. Please redact tokens,
  hostnames and addresses you would rather keep private.
- **Security issues:** do not open a public issue. See [SECURITY.md](SECURITY.md).
- **Larger changes** (new check types, API changes, new configuration fields):
  please open an issue first so we can agree on the approach before you spend
  time on code. Small fixes and documentation improvements can go straight to a
  pull request.

## Ground rules

- **Standard library first.** The only third-party Go dependency is
  [`github.com/skip2/go-qrcode`](https://github.com/skip2/go-qrcode) (MIT), used
  solely by the `pair` command to draw QR codes. That is deliberate: it keeps the
  attack surface and the supply chain small. A new module dependency needs a clear
  justification in its issue (why the standard library is not enough, its licence,
  maintenance and transitive dependencies) and is the exception, not the rule.
- **Read-only.** The API observes; it never changes anything on the hosts or
  services it monitors, never executes commands and never needs the Docker socket.
- **Nothing from a request reaches a probe.** Probe targets come only from the
  administrator's configuration file.
- **Fail closed.** Invalid configuration stops the server at start-up; unknown or
  missing values are reported as `unknown` or `null`, never invented.
- **No secrets in output.** Error messages and logs name the offending field,
  never its value.

## Development

You need the Go version named in [go.mod](go.mod).

```sh
gofmt -l .          # must print nothing
go vet ./...
go test -race ./...
```

Run the server locally with sample data:

```sh
HOMELAB_TOKEN="$(openssl rand -hex 32)" go run .
```

or with your own configuration:

```sh
HOMELAB_TOKEN="$(openssl rand -hex 32)" HOMELAB_PROVIDER=live HOMELAB_CONFIG=./config.json go run .
```

If you change the JSON responses, update [docs/openapi.json](docs/openapi.json);
the contract test validates real responses against it. If you change the
configuration format, update [docs/configuration.md](docs/configuration.md) and
add tests for both valid and rejected input.

## Pull requests

- Keep each pull request small and focused on one change.
- Use a clear, imperative title, e.g. `Add expectStatus to tcp checks`.
- Add or update tests, and add an entry under `Unreleased` in
  [CHANGELOG.md](CHANGELOG.md) for user-visible changes.
- CI must pass (gofmt, vet and tests with the race detector).

A Developer Certificate of Origin sign-off is not required. By contributing, you
agree that your contribution is licensed under the [MIT Licence](LICENSE).

Please follow the [Code of Conduct](CODE_OF_CONDUCT.md).
