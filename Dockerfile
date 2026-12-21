# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG TARGETOS=linux
ARG TARGETARCH
ARG VERSION=dev

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath \
    -ldflags "-s -w -X github.com/motherlodelab/magpie/cli.Version=${VERSION}" \
    -o /out/magpie ./cmd/magpie

FROM debian:bookworm-slim AS browser

LABEL org.opencontainers.image.title="magpie (browser)" \
      org.opencontainers.image.description="Fast, single-binary web scraper with headless Chromium for JS rendering" \
      org.opencontainers.image.source="https://github.com/motherlodelab/magpie" \
      org.opencontainers.image.licenses="AGPL-3.0-or-later"

RUN apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      ca-certificates \
      chromium \
      fonts-liberation \
      fonts-noto-color-emoji && \
    rm -rf /var/lib/apt/lists/* && \
    useradd -m -u 10001 -s /usr/sbin/nologin magpie && \
    install -d -o magpie -g magpie \
      /home/magpie/.config/magpie \
      /home/magpie/.local/share/magpie \
      /home/magpie/.cache/magpie

COPY --from=builder /out/magpie /usr/local/bin/magpie

ENV HOME=/home/magpie \
    XDG_CONFIG_HOME=/home/magpie/.config \
    XDG_DATA_HOME=/home/magpie/.local/share \
    XDG_CACHE_HOME=/home/magpie/.cache \
    MAGPIE_CHROME_NO_SANDBOX=1

USER magpie
WORKDIR /home/magpie

ENTRYPOINT ["magpie"]
CMD ["--help"]

FROM alpine:3.21 AS minimal

LABEL org.opencontainers.image.title="magpie" \
      org.opencontainers.image.description="Fast, single-binary web scraper for humans and agents" \
      org.opencontainers.image.source="https://github.com/motherlodelab/magpie" \
      org.opencontainers.image.licenses="AGPL-3.0-or-later"

RUN apk add --no-cache ca-certificates && \
    adduser -D -u 10001 -h /home/magpie magpie && \
    install -d -o magpie -g magpie \
      /home/magpie/.config/magpie \
      /home/magpie/.local/share/magpie \
      /home/magpie/.cache/magpie

COPY --from=builder /out/magpie /usr/local/bin/magpie

ENV HOME=/home/magpie \
    XDG_CONFIG_HOME=/home/magpie/.config \
    XDG_DATA_HOME=/home/magpie/.local/share \
    XDG_CACHE_HOME=/home/magpie/.cache

USER magpie
WORKDIR /home/magpie

ENTRYPOINT ["magpie"]
CMD ["--help"]
