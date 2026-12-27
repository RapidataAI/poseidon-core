# poseidon-module-browser: browser automation's vessel image, mounted at /opt/poseidon-modules/browser while the
# browser module is on (docs/adr/0005). Built from the repository root; the image root is the module.
ARG OS_IMAGE=poseidon-os:latest
FROM ${OS_IMAGE} AS build
USER root
ENV M=/module
SHELL ["/bin/bash", "-o", "pipefail", "-c"]

# Playwright's browser extraction deadlocks under node 24, so it runs on a throwaway node 22. Only the Chromium
# playwright-mcp launches (--executable-path), never the headless shell, which nothing here runs.
# renovate: datasource=npm depName=@playwright/mcp
ARG PLAYWRIGHT_MCP_VERSION=0.0.88
RUN case "$(dpkg --print-architecture)" in \
         amd64) NODE_ARCH="x64" ;; \
         arm64) NODE_ARCH="arm64" ;; \
         *) echo "unsupported architecture for node 22" >&2; exit 1 ;; \
       esac \
    && export npm_config_cache=/tmp/npm-cache PLAYWRIGHT_BROWSERS_PATH="$M/ms-playwright" \
    && npm install -g --prefix "$M/playwright" "@playwright/mcp@${PLAYWRIGHT_MCP_VERSION}" \
    && curl -fsSL "https://nodejs.org/dist/v22.23.3/node-v22.23.3-linux-${NODE_ARCH}.tar.xz" | tar -xJ -C /tmp \
    && cd "$M/playwright/lib/node_modules/@playwright/mcp" \
    && "/tmp/node-v22.23.3-linux-${NODE_ARCH}/bin/node" node_modules/.bin/playwright install --with-deps --no-shell chromium \
    && chrome="$(NODE_PATH="$PWD/node_modules" node -e "process.stdout.write(require('playwright-core').chromium.executablePath())")" \
    && test -x "$chrome" && ln -s "${chrome#"$M"/}" "$M/chromium" \
    && compgen -G "$M/ms-playwright/ffmpeg-*/ffmpeg-linux" \
    && rm -rf "/tmp/node-v22.23.3-linux-${NODE_ARCH}" /tmp/npm-cache
# An image volume carries no packages, so Chromium's libraries ship here, NSS's crypto modules beside libnss3 and
# every library's own dependencies too; glibc, the loader and the compiler runtime come from the os image.
RUN mkdir -p "$M/lib" \
    && dpkg -L libnss3 | grep -E '/lib(freebl|freeblpriv|nssckbi|nssdbm|softokn)3?\.so$' | xargs cp -L -t "$M/lib/" \
    && for _ in 1 2 3; do \
        ldd "$M/chromium" "$M"/lib/*.so* | awk '/=> \// {print $3}' | sort -u \
            | grep -vE '/(libc|libm|libdl|libpthread|librt|libresolv|libutil|libgcc_s|libstdc\+\+)\.so|/ld-linux' \
            | while read -r f; do [ -e "$M/lib/$(basename "$f")" ] || cp -L "$f" "$M/lib/"; done; \
    done \
    && ! env LD_LIBRARY_PATH="$M/lib" ldd "$M/chromium" "$M"/lib/*.so* | grep 'not found' \
    && echo "bundled $(find "$M/lib" -name '*.so*' | wc -l) libraries, $(du -sh "$M/lib" | cut -f1)"

# Fonts too, found by share/fontconfig/fonts.conf relative to itself (FONTCONFIG_FILE in mcp/playwright.yaml).
RUN apt-get update && apt-get install -y --no-install-recommends fonts-noto-core && rm -rf /var/lib/apt/lists/* \
    && mkdir -p "$M/share" && cp -a /usr/share/fonts "$M/share/fonts"

COPY gateway/modules/browser/image/ /tmp/module/
RUN cp -a /tmp/module/. "$M/" && rm -rf /tmp/module "$M/Dockerfile" \
    && chown -R root:root "$M" && chmod -R a+rX,go-w "$M"

FROM scratch
COPY --from=build /module/ /
