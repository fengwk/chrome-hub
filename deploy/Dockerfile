# syntax=docker/dockerfile:1.7

FROM ubuntu:26.04 AS runtime-base

ENV DEBIAN_FRONTEND=noninteractive \
    LANG=C.UTF-8 \
    CHROME_USE_NO_UPDATE_CHECK=1 \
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
    chrome-use --version

# Enforce managed Chrome policy (blocks file:// even from scripts/batch).
RUN mkdir -p /etc/opt/chrome/policies/managed
COPY deploy/chrome-policy.json /etc/opt/chrome/policies/managed/chrome-policy.json

RUN useradd -m -s /bin/bash -u 10001 chromehub \
    && mkdir -p /data /run/chrome-hub \
    && chown -R chromehub:chromehub /data /run/chrome-hub

USER chromehub
WORKDIR /data
ENTRYPOINT ["/usr/bin/tini", "--"]
