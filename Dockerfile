# Multi-stage Dockerfile for building mashu-filepreview directly from source.
# Usage:
#   docker build -t mashu-filepreview .
#   docker run --rm -p 127.0.0.1:7788:7788 \
#     -e PREVIEW_LISTEN=0.0.0.0:7788 \
#     -e PREVIEW_APP_KEY=fp_demo \
#     -e PREVIEW_APP_SECRET=change_me_to_a_long_random_secret \
#     mashu-filepreview

ARG BASE_IMAGE=debian:bookworm-slim
ARG GO_IMAGE=golang:1.26-bookworm
ARG NODE_IMAGE=node:24-bookworm-slim
ARG PREVIEW_VERSION=dev

FROM ${GO_IMAGE} AS go-builder

ARG PREVIEW_VERSION
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY backend/ backend/
COPY docs/ docs/
COPY frontend/ frontend/

RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X main.buildVersion=${PREVIEW_VERSION} -X main.packagedBuild=true" \
    -o /out/file-preview ./backend/cmd/file-preview

FROM ${NODE_IMAGE} AS pdfjs-builder

WORKDIR /src/frontend
COPY frontend/package.json frontend/pnpm-lock.yaml ./
RUN corepack enable && corepack prepare pnpm@12.23.0 --activate \
    && pnpm install --frozen-lockfile --no-optional --ignore-scripts \
    && mkdir -p /out/pdfjs \
    && cp node_modules/pdfjs-dist/LICENSE /out/pdfjs/LICENSE \
    && for sub in build cmaps iccs standard_fonts wasm web; do \
         cp -R "node_modules/pdfjs-dist/$sub" "/out/pdfjs/$sub"; \
       done

FROM ${BASE_IMAGE} AS cad-builder

ARG APT_MIRROR=
ARG LIBREDWG_VERSION=0.15
ARG LIBREDWG_SRC_URL=

ENV DEBIAN_FRONTEND=noninteractive

RUN if [ -n "$APT_MIRROR" ]; then \
      mirror="${APT_MIRROR#http://}"; \
      mirror="${mirror#https://}"; \
      mirror="${mirror%/}"; \
      if [ -f /etc/apt/sources.list.d/debian.sources ]; then \
        sed -i "s|deb\.debian\.org|${mirror}|g" /etc/apt/sources.list.d/debian.sources; \
      fi; \
      if [ -f /etc/apt/sources.list ]; then \
        sed -i "s|deb\.debian\.org|${mirror}|g" /etc/apt/sources.list; \
      fi; \
    fi \
    && apt-get update && apt-get install -y --no-install-recommends \
      build-essential \
      ca-certificates \
      curl \
      pkg-config \
      xz-utils \
    && rm -rf /var/lib/apt/lists/*

RUN set -eu; \
    url="${LIBREDWG_SRC_URL:-https://github.com/LibreDWG/libredwg/releases/download/${LIBREDWG_VERSION}/libredwg-${LIBREDWG_VERSION}.tar.xz}"; \
    mkdir -p /tmp/libredwg /opt/cad/bin; \
    curl -fsSL "$url" -o /tmp/libredwg.tar.xz; \
    tar -xf /tmp/libredwg.tar.xz -C /tmp/libredwg --strip-components=1; \
    cd /tmp/libredwg; \
    CFLAGS="-O2" ./configure \
      --disable-bindings \
      --disable-python \
      --disable-shared \
      --enable-static \
      --disable-docs \
      --without-pcre2 \
      --disable-debug \
      --disable-werror; \
    make -j"$(nproc)" -C src; \
    make -j"$(nproc)" -C programs dwg2dxf; \
    strip programs/dwg2dxf; \
    install -m 0755 programs/dwg2dxf /opt/cad/bin/dwg2dxf; \
    if [ -f COPYING ]; then cp COPYING /opt/cad/COPYING; fi; \
    printf 'GNU LibreDWG %s (dwg2dxf)\nLicense: GNU General Public License v3.0 or later (see COPYING)\nCorresponding Source Tarball: %s\nSee also /app/THIRD_PARTY_NOTICES.txt for the written source code offer.\n' "${LIBREDWG_VERSION}" "$url" > /opt/cad/SOURCE_OFFER.txt; \
    /opt/cad/bin/dwg2dxf --version; \
    rm -rf /tmp/libredwg /tmp/libredwg.tar.xz

FROM ${BASE_IMAGE}

ARG APT_MIRROR=

ENV DEBIAN_FRONTEND=noninteractive \
    LANG=C.UTF-8 \
    LC_ALL=C.UTF-8 \
    PREVIEW_LISTEN=0.0.0.0:7788

RUN if [ -n "$APT_MIRROR" ]; then \
      mirror="${APT_MIRROR#http://}"; \
      mirror="${mirror#https://}"; \
      mirror="${mirror%/}"; \
      if [ -f /etc/apt/sources.list.d/debian.sources ]; then \
        sed -i "s|deb\.debian\.org|${mirror}|g" /etc/apt/sources.list.d/debian.sources; \
      fi; \
      if [ -f /etc/apt/sources.list ]; then \
        sed -i "s|deb\.debian\.org|${mirror}|g" /etc/apt/sources.list; \
      fi; \
    fi \
    && apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates \
      fontconfig \
      fonts-noto-cjk \
      fonts-wqy-zenhei \
      libreoffice-writer \
      libreoffice-calc \
      libreoffice-impress \
      poppler-utils \
      poppler-data \
      qpdf \
    && fc-cache -fv \
    && rm -rf /var/lib/apt/lists/*

RUN useradd --system --home-dir /app --shell /usr/sbin/nologin preview \
    && mkdir -p /app/data /app/pdfjs /app/cad \
    && chown -R preview:preview /app

WORKDIR /app

COPY --from=go-builder --chown=preview:preview /out/file-preview /app/file-preview
COPY --from=pdfjs-builder --chown=preview:preview /out/pdfjs/ /app/pdfjs/
COPY --from=cad-builder --chown=preview:preview /opt/cad/ /app/cad/
COPY --chown=preview:preview scripts/release/config.json /app/config.json
COPY --chown=preview:preview LICENSE /app/LICENSE
COPY --chown=preview:preview scripts/release/THIRD_PARTY_NOTICES.txt /app/THIRD_PARTY_NOTICES.txt

RUN chmod 0755 /app/file-preview /app/cad/bin/dwg2dxf \
    && /app/cad/bin/dwg2dxf --version

USER preview
EXPOSE 7788
VOLUME ["/app/data"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["/app/file-preview", "-healthcheck", "-config", "/app/config.json"]

ENTRYPOINT ["/app/file-preview"]
CMD ["-config", "/app/config.json"]
