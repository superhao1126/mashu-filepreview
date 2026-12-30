# Runtime image for mashu-filepreview with bundled headless LibreOffice, Poppler, LibreDWG (dwg2dxf), and CJK fonts.
# Build via: ./deploy/build-offline-image.sh linux-amd64
# Optional build args for mainland China networks:
#   --build-arg BASE_IMAGE=debian:bookworm-slim
#   --build-arg APT_MIRROR=mirrors.tencentyun.com
#   --build-arg LIBREDWG_SRC_URL=https://github.com/LibreDWG/libredwg/releases/download/0.15/libredwg-0.15.tar.xz
ARG BASE_IMAGE=debian:bookworm-slim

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
    LC_ALL=C.UTF-8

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

COPY --chown=preview:preview file-preview /app/file-preview
COPY --chown=preview:preview pdfjs/ /app/pdfjs/
COPY --chown=preview:preview config.json /app/config.json
COPY --chown=preview:preview LICENSE /app/LICENSE
COPY --chown=preview:preview THIRD_PARTY_NOTICES.txt /app/THIRD_PARTY_NOTICES.txt
COPY --from=cad-builder --chown=preview:preview /opt/cad/ /app/cad/

RUN chmod 0755 /app/file-preview /app/cad/bin/dwg2dxf \
    && /app/cad/bin/dwg2dxf --version

USER preview
EXPOSE 7788
VOLUME ["/app/data"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["/app/file-preview", "-healthcheck", "-config", "/app/config.json"]

ENTRYPOINT ["/app/file-preview"]
CMD ["-config", "/app/config.json"]
