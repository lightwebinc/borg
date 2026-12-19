#
# Two images from one build, each a single static binary on a distroless
# nonroot base:
#
#   docker build -t ghcr.io/lightwebinc/borg .                             # the command (default)
#   docker build --target devchain -t ghcr.io/lightwebinc/borg-devchain .  # the local chain
#
# The builder is pinned by digest at go.mod's Go release line (1.27), so
# scanning sees the standard library that ships.
#
# No ENV defaults are baked in. The hosts, the header source, the chain
# view and the node are addresses of somebody's deployment and have no
# default anywhere: a default would send an organization's records, or a
# member's questions, to a server nobody configured. Give them as global
# flags; borg init keeps them in the home's borg.json
# (docs/configuration.md).
#
# The command holds no key: the root key is the identity key of a BRC-100
# wallet, which answers on loopback only, so run the container on the
# network of the host the wallet runs on (--network host). The home holds
# the settings, the journal, the fee coins and the lease, under
# $BORG_HOME, ~/.borg by default, which is /home/nonroot/.borg here. The
# image carries that directory, empty, owned by nonroot and mode 0700, so
# a new named volume mounted there starts with the same owner and mode:
#
#   docker run --rm --network host -v borg-home:/home/nonroot/.borg \
#     ghcr.io/lightwebinc/borg -hosts URLS -header-url SPEC -chain SPEC \
#     -settle rpc:URL init
#
# A volume mounted on a path the image lacks is created root-owned, and
# every write to it is then refused. A bind mount keeps the host
# directory's owner instead: make it writable by uid 65532, or run with
# --user.

# The builder runs on the build machine's own platform and cross-compiles
# to the target's, so an arm64 image needs no emulation.
FROM --platform=$BUILDPLATFORM ghcr.io/lightwebinc/mirror/golang:1.27-alpine@sha256:cb67d552492e97d53bd3b48dd97f8dcb7c18db39fcc5d946c2e8e6524bc31253 AS builder
RUN apk add --no-cache git ca-certificates
WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    GOWORK=off go mod download

COPY . .
ARG VERSION=dev
# The platform BuildKit is building for. Declared without a value: a
# default here would replace BuildKit's value, and every platform's image
# would carry binaries for the default architecture.
ARG TARGETOS
ARG TARGETARCH
ARG TARGETPLATFORM
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    set -eux; \
    mkdir -p /out /state/.borg /state/devchain; \
    for cmd in borg devchain; do \
      GOWORK=off CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
        go build -trimpath -buildvcs=false \
          -ldflags "-s -w -X main.version=${VERSION}" \
          -o /out/$cmd ./cmd/$cmd; \
    done

# Refuse an image whose binaries are not for its platform: each one's ELF
# machine (bytes 18-19) must match TARGETPLATFORM, read apart from the
# TARGETARCH the build used.
RUN set -eu; \
    case "${TARGETPLATFORM}" in linux/amd64*) want='3e 00';; linux/arm64*) want='b7 00';; \
      *) echo "unsupported TARGETPLATFORM '${TARGETPLATFORM}'" >&2; exit 1;; esac; \
    for b in /out/*; do \
      got=$(od -An -tx1 -j18 -N2 "$b" | xargs); \
      [ "$got" = "$want" ] || { echo "$b: ELF machine '$got', want '$want' for ${TARGETPLATFORM}" >&2; exit 1; }; \
    done

# The local chain for trying borg without a node or coin: a node's RPC and
# asset API and a header source on port 8080. It has no proof of work and
# no peers, and nothing it mines is money. Its journal, which replays the
# chain after a restart, is kept in /var/lib/devchain; mount a volume there.
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS devchain
USER nonroot:nonroot
COPY --from=builder /out/devchain /usr/local/bin/devchain
COPY --from=builder --chown=65532:65532 --chmod=0700 /state/devchain /var/lib/devchain
COPY LICENSE NOTICE LICENSE-THIRD-PARTY /usr/share/doc/borg/
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/devchain", "-journal", "/var/lib/devchain/journal"]

# The command. Last, so a plain build produces it.
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS borg
USER nonroot:nonroot
COPY --from=builder /out/borg /usr/local/bin/borg
COPY --from=builder --chown=65532:65532 --chmod=0700 /state/.borg /home/nonroot/.borg

# The licences travel with the image. The binary statically contains
# go-sdk and the other modules LICENSE-THIRD-PARTY lists, whose licences
# require their text in any copy, and static linking leaves those files
# behind.
COPY LICENSE NOTICE LICENSE-THIRD-PARTY /usr/share/doc/borg/

# No EXPOSE: borg listens on nothing. It is a client of a wallet, overlay
# hosts, a header source, a chain view and a node.
ENTRYPOINT ["/usr/local/bin/borg"]
