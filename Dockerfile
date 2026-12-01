# FRP Manager : un binaire Go, sans dépendance, dans une petite image Alpine.
#
#   docker buildx build --platform linux/amd64,linux/arm64,linux/arm/v7 --build-arg PANEL_VERSION=0.0.60 .
#
# La compilation tourne sur l'architecture du constructeur (compilation croisée
# de Go, sans émulation) ; seule l'image finale est propre à chaque architecture.
# --target binaries exporte les binaires des trois architectures (archive de release) :
#   docker buildx build --target binaries --output type=local,dest=dist/bin .

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS source
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY panel/ panel/
ARG PANEL_VERSION=unknown
ENV CGO_ENABLED=0 LDFLAGS="-s -w -X main.buildVersion=${PANEL_VERSION}"

# Tests (ci.yml et release.yml les lancent avant toute publication) :
# docker buildx build --target test .
# ./panel/... : le panel et ses sous-paquets (panel/netaddr).
# Tests (ci.yml and release.yml run them before any publication):
# docker buildx build --target test .
# ./panel/...: the panel and its sub-packages (panel/netaddr).
FROM source AS test
RUN go vet ./panel/... && go test -count=1 ./panel/...

# Le test de l'interface (panel/toml.test.mjs) vérifie le toml.js que le
# navigateur exécute tel quel : nodejs suffit, sans dépendance ni build. Il ne
# pèse que sur l'image de test, pas sur l'image finale.
# The interface test (panel/toml.test.mjs) checks the toml.js the browser runs as
# is: nodejs is enough, without any dependency or build. It only weighs on the
# test image, not on the final one.
RUN apk add --no-cache nodejs && node panel/toml.test.mjs

# Binaire de l'architecture de l'image
FROM source AS build
ARG TARGETOS TARGETARCH TARGETVARIANT
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -trimpath -ldflags "$LDFLAGS" -o /out/frp-manager ./panel

# Binaires des trois architectures, pour l'archive frp-manager.zip et les paquets
FROM source AS all-binaries
RUN GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o /out/frp-manager-linux-amd64 ./panel \
 && GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$LDFLAGS" -o /out/frp-manager-linux-arm64 ./panel \
 && GOOS=linux GOARCH=arm GOARM=7 go build -trimpath -ldflags "$LDFLAGS" -o /out/frp-manager-linux-armv7 ./panel

FROM scratch AS binaries
COPY --from=all-binaries /out/ /

# frps et frpc embarqués (mode autonome) : archive officielle de fatedier/frp,
# dans sa dernière version stable au moment de la construction, vérifiée avec la
# somme SHA-256 publiée avec la release. --build-arg FRP_VERSION=0.72.0 fige
# une version précise au lieu de suivre la dernière.
# Embedded frps and frpc (standalone mode): official fatedier/frp archive at its
# latest stable version when the image is built, checked against the SHA-256
# published with the release. --build-arg FRP_VERSION=0.72.0 pins an exact
# version instead of following the latest one. release.yml and dev.yml bypass
# the cache of this stage (--no-cache-filter frp), otherwise Docker would keep
# the version resolved by an earlier build.
FROM --platform=$BUILDPLATFORM alpine:3.22 AS frp
ARG FRP_VERSION=latest
ARG TARGETARCH
RUN set -eu; \
    if [ "$FRP_VERSION" = "latest" ]; then \
      FRP_VERSION=$(wget -qO- https://api.github.com/repos/fatedier/frp/releases/latest \
        | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"v\([^"]*\)".*/\1/p' | head -n1); \
      [ -n "$FRP_VERSION" ] || { echo "version frp introuvable (API GitHub) / frp version not found (GitHub API)" >&2; exit 1; }; \
    fi; \
    echo "frp ${FRP_VERSION}"; \
    case "$TARGETARCH" in \
      amd64|arm64) arch="$TARGETARCH" ;; \
      arm) arch=arm ;; \
      *) echo "architecture non prise en charge / unsupported architecture: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    name="frp_${FRP_VERSION}_linux_${arch}"; \
    url="https://github.com/fatedier/frp/releases/download/v${FRP_VERSION}"; \
    cd /tmp; \
    wget -q -O "$name.tar.gz" "$url/$name.tar.gz"; \
    wget -q -O sums.txt "$url/frp_sha256_checksums.txt"; \
    sum=$(awk -v f="$name.tar.gz" '$2 == f { print $1 }' sums.txt); \
    [ -n "$sum" ] || { echo "pas de somme SHA-256 pour / no SHA-256 for $name.tar.gz" >&2; exit 1; }; \
    echo "$sum  $name.tar.gz" | sha256sum -c -; \
    tar -xzf "$name.tar.gz"; \
    mkdir -p /out; \
    install -m 0755 "$name/frps" "$name/frpc" /out/

# ── Image ───────────────────────────────────────────────────────────────────
# Deux modes (voir frp-manager.org/docs/installation/) :
# - autonome (docker-compose.yml) : le panel lance frps et frpc de l'image ;
#   nftables (pare-feu, capacité NET_ADMIN) et ss (ports écoutés) servent dans
#   le conteneur ;
# - hôte (FRP_MANAGER_MODE=host, anciennes stacks seulement) : nsenter
#   (util-linux-misc) lance les commandes sur l'hôte (systemd, journal,
#   nftables) avec pid: host + privileged.
# Two modes (see frp-manager.org/docs/installation/):
# - standalone (docker-compose.yml): the panel runs the image's frps and frpc;
#   nftables (firewall, NET_ADMIN capability) and ss (listening ports) are used
#   inside the container;
# - host (FRP_MANAGER_MODE=host, old stacks only): nsenter (util-linux-misc)
#   runs the commands on the host (systemd, journal, nftables) with
#   pid: host + privileged.
FROM alpine:3.22
RUN apk add --no-cache ca-certificates util-linux-misc tzdata nftables iproute2-ss
COPY --from=build /out/frp-manager /usr/local/bin/frp-manager
COPY --from=frp /out/ /opt/frp-manager/bin/
ARG PANEL_VERSION=unknown
ENV PANEL_DOCKER_VERSION=${PANEL_VERSION} DOCKER_MODE=true
# source : GitHub relie le package ghcr.io au dépôt (onglet Packages du dépôt) ;
# les workflows posent les mêmes annotations sur l'index multi-architecture.
LABEL org.opencontainers.image.source="https://github.com/Gogowwww/frp-manager" \
      org.opencontainers.image.url="https://frp-manager.org" \
      org.opencontainers.image.documentation="https://frp-manager.org/docs/" \
      org.opencontainers.image.title="FRP Manager" \
      org.opencontainers.image.description="Web panel to manage frp (frps and frpc): ports, firewall, logs, updates" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.version="${PANEL_VERSION}"
EXPOSE 8765
ENTRYPOINT ["/usr/local/bin/frp-manager"]
