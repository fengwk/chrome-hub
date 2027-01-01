# syntax=docker/dockerfile:1.7

FROM ubuntu:26.04 AS runtime-base

ENV DEBIAN_FRONTEND=noninteractive \
    LANG=C.UTF-8 \
    AGENT_BROWSER_SESSION_GC_TTL_SECS=600 \
    CHROME_USE_NO_UPDATE_CHECK=1 \
    USE_NO_AUTOUPDATE=1 \
    CHROME_USE_AUTO_UPGRADE=0 \
    AGENT_BROWSER_SITES_NO_AUTO_UPDATE=1

COPY deploy/artifacts.lock.env /opt/chrome-hub/artifacts.lock.env

RUN set -eu; \
    . /opt/chrome-hub/artifacts.lock.env; \
    test -n "$CHROME_DEB_URL" && test -n "$CHROME_DEB_SHA256"; \
    test -n "$CHROME_USE_URL" && test -n "$CHROME_USE_SHA256"; \
    apt-get -o Acquire::Retries=5 update; \
    apt-get -o Acquire::Retries=5 install -y --no-install-recommends \
        ca-certificates curl tini \
        xvfb x11vnc openbox procps jq python3 \
        fonts-liberation fonts-noto-cjk; \
    curl --retry 5 --retry-all-errors --connect-timeout 15 -fsSL \
        -o /tmp/google-chrome-stable.deb "$CHROME_DEB_URL"; \
    echo "${CHROME_DEB_SHA256}  /tmp/google-chrome-stable.deb" | sha256sum -c -; \
    apt-get -o Acquire::Retries=5 install -y --no-install-recommends /tmp/google-chrome-stable.deb; \
    rm -f /tmp/google-chrome-stable.deb; \
    curl --retry 5 --retry-all-errors --connect-timeout 15 -fsSL \
        -o /tmp/chrome-use.tar.gz "$CHROME_USE_URL"; \
    echo "${CHROME_USE_SHA256}  /tmp/chrome-use.tar.gz" | sha256sum -c -; \
    mkdir -p /tmp/chrome-use-extract; \
    tar -xzf /tmp/chrome-use.tar.gz -C /tmp/chrome-use-extract; \
    CHROME_USE_BIN="$(find /tmp/chrome-use-extract -maxdepth 2 -type f -name 'chrome-use' | head -n 1)"; \
    test -n "$CHROME_USE_BIN"; \
    install -m 0755 "$CHROME_USE_BIN" /usr/local/bin/chrome-use; \
    rm -rf /tmp/chrome-use.tar.gz /tmp/chrome-use-extract; \
    apt-get clean; \
    rm -rf /var/lib/apt/lists/*; \
    google-chrome-stable --version; \
    version="$(chrome-use --version)"; \
    printf '%s\n' "$version"; \
    printf '%s\n' "$version" | grep -Fx "chrome-use ${CHROME_USE_VERSION#v}"; \
    chrome-use network --help | grep -F 'ws <start|read|stop>'; \
    chrome-use network --help | grep -F 'sse <start|read|stop>'; \
    chrome-use upload --help | grep -F -- '--expect-origin'

# Enforce managed Chrome policy (blocks file:// even from scripts/batch).
RUN mkdir -p /etc/opt/chrome/policies/managed
COPY deploy/chrome-policy.json /etc/opt/chrome/policies/managed/chrome-policy.json

RUN useradd -m -s /bin/bash -u 10001 chromehub \
    && mkdir -p /data /run/chrome-hub \
    && chown -R chromehub:chromehub /data /run/chrome-hub \
    && chmod 1777 /run/chrome-hub

USER chromehub
WORKDIR /data
ENTRYPOINT ["/usr/bin/tini", "--"]

FROM golang:1.27-bookworm AS go-build

ARG GOPROXY=https://proxy.golang.org,direct
ARG VERSION=dev
ARG COMMIT=none
ARG BUILT_AT=unknown

ENV GOPROXY=${GOPROXY} \
    CGO_ENABLED=0 \
    GOOS=linux

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/

RUN go build -trimpath \
    -ldflags "-s -w -X github.com/fengwk/chrome-hub/internal/buildinfo.Version=${VERSION} -X github.com/fengwk/chrome-hub/internal/buildinfo.Commit=${COMMIT} -X github.com/fengwk/chrome-hub/internal/buildinfo.BuiltAt=${BUILT_AT}" \
    -o /out/chrome-hub-server ./cmd/chrome-hub-server

FROM runtime-base AS runtime

COPY --from=go-build /out/chrome-hub-server /usr/local/bin/chrome-hub-server

EXPOSE 8080
ENV CHROME_HUB_LISTEN_ADDR=0.0.0.0:8080 \
    CHROME_HUB_DATA_DIR=/data \
    CHROME_HUB_SOCKET_DIR=/run/chrome-hub

CMD ["/usr/local/bin/chrome-hub-server"]
