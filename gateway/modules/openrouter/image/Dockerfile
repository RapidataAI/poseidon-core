# poseidon-module-openrouter: the OpenCode harness and CLI, mounted at /opt/poseidon-modules/openrouter
# while the openrouter module is on (docs/adr/0005). Built from the repository root; the image root is the module.
ARG OS_IMAGE=poseidon-os:latest
FROM ${OS_IMAGE} AS build
USER root
ENV M=/module
SHELL ["/bin/bash", "-o", "pipefail", "-c"]

# OpenCode (MIT) for the openrouter module: re-verify docs/design/opencode-harness.md's delivery path on bump.
# renovate: datasource=github-releases depName=sst/opencode extractVersion=^v(?<version>.+)$
ARG OPENCODE_VERSION=2.6.7
RUN case "$(dpkg --print-architecture)" in \
         amd64) OC_ARCH="x64" ;; \
         arm64) OC_ARCH="arm64" ;; \
         *) echo "unsupported architecture for opencode" >&2; exit 1 ;; \
       esac \
    && BASE="https://github.com/sst/opencode/releases/download/v${OPENCODE_VERSION}" \
    && FILE="opencode-linux-${OC_ARCH}.tar.gz" \
    && curl -fsSL "${BASE}/${FILE}" -o "/tmp/${FILE}" \
    && SUM="$(curl -fsSL "${BASE}/SHA256SUMS" | awk -v f="$FILE" '$2 == f {print $1}')" \
    && [ -n "$SUM" ] \
    && echo "${SUM}  /tmp/${FILE}" | sha256sum -c - \
    && mkdir -p "$M/bin" "$M/share/LICENSES" \
    && tar -xzf "/tmp/${FILE}" -C /tmp opencode \
    && install -m 0755 /tmp/opencode "$M/bin/opencode" \
    && curl -fsSL "https://raw.githubusercontent.com/sst/opencode/v${OPENCODE_VERSION}/LICENSE" \
        -o "$M/share/LICENSES/opencode.LICENSE" \
    && rm -f "/tmp/${FILE}" /tmp/opencode \
    && "$M/bin/opencode" --version

COPY gateway/modules/openrouter/image/ /tmp/module/
RUN cp -a /tmp/module/. "$M/" && rm -rf /tmp/module "$M/Dockerfile" \
    && chown -R root:root "$M" && chmod -R a+rX,go-w "$M"

FROM scratch
COPY --from=build /module/ /
