# syntax=docker/dockerfile:1
# Build context: the repository root. Only go.mod, go.sum and the non-test *.go files are
# needed (see .dockerignore).
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS=linux
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY *.go ./
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /server .

FROM scratch
ARG VERSION=dev
LABEL org.opencontainers.image.title="Homelab Overseer API" \
      org.opencontainers.image.description="Self-hosted, read-only homelab status API for the Homelab Overseer iOS app" \
      org.opencontainers.image.source="https://github.com/0x5ubt13/homelab-overseer" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.version="${VERSION}"
# Public CA roots, so http checks against https:// URLs can verify certificates.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /server /server
USER 65532:65532
ENV HOMELAB_ADDR=0.0.0.0:8080
EXPOSE 8080
ENTRYPOINT ["/server"]
