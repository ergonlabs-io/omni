# Base image of the browser tasks: the document eval's image (Python document
# libraries, bubblewrap, ripgrep) plus the Chrome for Testing that omni pins in
# internal/mcp/firstparty/driver/pins.json, at /opt/google/chrome/chrome, where the
# browser driver looks for Chrome on Linux, with the libraries and fonts it needs.
# Chrome won't run as root with its sandbox on, and omni won't turn it off, so omni
# runs as the user bench (BrowserNative); the site and the harness stay root.
# Built with network, from the pinned URL, and checked against the pinned hash; every
# run is --network none. The README has the command, which reads both from pins.json.
ARG BASE_IMAGE=omni-docbench-base:arm64
FROM ${BASE_IMAGE}
USER root
ARG CFT_URL
ARG CFT_SHA256
RUN test -n "$CFT_URL" && test -n "$CFT_SHA256" \
    && apt-get update && apt-get install -y --no-install-recommends ca-certificates curl unzip \
       libnss3 libnspr4 libatk1.0-0 libatk-bridge2.0-0 libcups2 libdrm2 libdbus-1-3 libxkbcommon0 \
       libxcomposite1 libxdamage1 libxfixes3 libxrandr2 libgbm1 libasound2 libpango-1.0-0 libcairo2 \
       libx11-6 libxcb1 libxext6 libexpat1 libglib2.0-0 fonts-liberation fonts-dejavu-core \
    && curl -fsSL -o /tmp/cft.zip "$CFT_URL" \
    && echo "$CFT_SHA256  /tmp/cft.zip" | sha256sum -c - \
    && mkdir -p /opt/google && unzip -q /tmp/cft.zip -d /opt/google \
    && mv /opt/google/chrome-linux* /opt/google/chrome \
    && rm -f /tmp/cft.zip \
    && apt-get purge -y curl unzip && apt-get autoremove -y && rm -rf /var/lib/apt/lists/* \
    && /opt/google/chrome/chrome --version \
    && /usr/sbin/useradd --create-home --uid 1001 --user-group --shell /bin/bash bench
WORKDIR /root
