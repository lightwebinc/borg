# One person of the quickstart: a BRC-100 wallet (bfinger's walletd, the
# wallet toolbox) and the borg command beside it, in one container.
# The wallet answers on loopback only and carries no authentication, so the
# commands that use it, and `devchain fund` that pays it, run in the same
# container (`docker compose exec <person> ...`). compose.yaml builds it.
#
# walletd has no release or image of its own yet: it is built from a pinned
# bfinger commit on main, after v0.13.1, whose wallet wire refuses calls a
# web page could send and bounds each call's body (bfinger #65).
#
# The wallet needs cgo and glibc (go-sqlite3, and the BSV script engine's
# prebuilt library), so it is built on Debian and runs on Debian.
FROM golang:1.27-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS walletd
ARG BFINGER_COMMIT=a2607a20ed05f4335a7b6c410c3e75954c2edbf1
WORKDIR /src
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    set -eux; \
    git init -q .; \
    git fetch -q --depth 1 https://github.com/lightwebinc/bfinger.git "$BFINGER_COMMIT"; \
    git checkout -q FETCH_HEAD; \
    cd tools/walletd; \
    GOWORK=off CGO_ENABLED=1 go build -trimpath -buildvcs=false -ldflags "-s -w" -o /out/walletd .

# The borg command and the chain's own `fund`, from this checkout.
FROM ghcr.io/lightwebinc/mirror/golang:1.27-alpine@sha256:cb67d552492e97d53bd3b48dd97f8dcb7c18db39fcc5d946c2e8e6524bc31253 AS borg
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod GOWORK=off go mod download
COPY . .
ARG VERSION=quickstart
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    set -eux; \
    for cmd in borg devchain; do \
      GOWORK=off CGO_ENABLED=0 go build -trimpath -buildvcs=false \
        -ldflags "-s -w -X main.version=${VERSION}" -o /out/$cmd ./cmd/$cmd; \
    done

FROM ghcr.io/lightwebinc/mirror/debian:bookworm-slim@sha256:0528e9640ee71b9bc2d4f67de7d6bee57b07ac83528010da9f92c582d76f5c7f
RUN useradd -u 65532 -U -m -d /home/nonroot -s /usr/sbin/nologin nonroot
COPY --from=walletd /out/walletd /usr/local/bin/walletd
COPY --from=borg /out/borg /out/devchain /usr/local/bin/
COPY LICENSE NOTICE LICENSE-THIRD-PARTY /usr/share/doc/borg/
COPY --from=walletd /src/LICENSE /src/NOTICE /usr/share/doc/walletd/
USER nonroot:nonroot
WORKDIR /home/nonroot
# The wallet's key and storage, and the borg home, on the member's volume.
ENV BORG_HOME=/home/nonroot/.borg
# Healthy once the wallet answers on the wallet wire.
HEALTHCHECK --interval=2s --timeout=3s --retries=60 CMD ["bash", "-c", "exec 3<>/dev/tcp/127.0.0.1/3301"]
ENTRYPOINT ["/usr/local/bin/walletd", "-dir", "/home/nonroot/wallet", "-listen", "127.0.0.1:3301", "-network", "tstn"]
CMD ["-arcade", "http://chain:8080/arcade"]
