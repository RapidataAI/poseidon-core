# poseidon-platform: everything Poseidon ships into a vessel, as one tree that
# the pod mounts read-only at /opt/poseidon. The image root IS that tree.
ARG OS_IMAGE=poseidon-os:latest

# A deployment's own modules' packs, beside core's packs/modules: --build-context module-packs=<dir of <id>/ dirs>.
FROM scratch AS module-packs
# A deployment's own binaries for $P/bin, beside core's: --build-context extra-bin=<image or dir of executables>.
FROM scratch AS extra-bin
# A deployment's own harness directories, for $P/harnesses: --build-context harnesses=<dir of <id>/ dirs>.
FROM scratch AS harnesses

FROM golang:1.27-bookworm AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY pkg/ ./pkg/
COPY internal/ ./internal/
COPY cmd/poseidon-init/ ./cmd/poseidon-init/
COPY cmd/poseidon-runner/ ./cmd/poseidon-runner/
COPY cmd/poseidon-dind-net/ ./cmd/poseidon-dind-net/
RUN CGO_ENABLED=0 go build -trimpath -o /out/poseidon-init ./cmd/poseidon-init \
    && CGO_ENABLED=0 go build -trimpath -o /out/poseidon-runner ./cmd/poseidon-runner \
    && CGO_ENABLED=0 go build -trimpath -o /out/poseidon-dind-net ./cmd/poseidon-dind-net

FROM ${OS_IMAGE} AS assemble
USER root
ENV P=/opt/poseidon
RUN rm -rf "$P" && mkdir -p "$P/bin" "$P/share/LICENSES"

# The page gets vessel/poseidon-ttyd-reconnect.js, -clipboard.js and -bridge.js injected below; drop the clipboard one once a release ships @xterm/addon-clipboard.
# renovate: datasource=github-releases depName=tsl0922/ttyd
ARG TTYD_VERSION=1.7.7
RUN case "$(dpkg --print-architecture)" in \
         amd64) TTYD_ARCH="x86_64" ;; \
         arm64) TTYD_ARCH="aarch64" ;; \
         *) echo "unsupported architecture for ttyd" >&2; exit 1 ;; \
       esac \
    && curl -fsSL "https://github.com/tsl0922/ttyd/releases/download/${TTYD_VERSION}/ttyd.${TTYD_ARCH}" -o "$P/bin/ttyd" \
    && chmod 0755 "$P/bin/ttyd" \
    && "$P/bin/ttyd" --version \
    && mkdir -p "$P/share/ttyd" \
    && curl -fsSL "https://raw.githubusercontent.com/tsl0922/ttyd/${TTYD_VERSION}/src/html.h" \
        | perl -ne 'print pack("H*", join "", /0x([0-9a-f]{2})/g) if /index_html\[\]/ .. /};/' \
        | gunzip > "$P/share/ttyd/index.html" \
    && curl -fsSL "https://raw.githubusercontent.com/tsl0922/ttyd/${TTYD_VERSION}/LICENSE" \
        -o "$P/share/LICENSES/ttyd.LICENSE" \
    && grep -q 'window.term=' "$P/share/ttyd/index.html"

# The dashboard's default mono face, inlined into ttyd's page: the vessel's origin can't load the dashboard's copy.
# renovate: datasource=npm depName=@fontsource-variable/jetbrains-mono
ARG TTYD_FONT_VERSION=6.0.3
RUN curl -fsSL "https://cdn.jsdelivr.net/npm/@fontsource-variable/jetbrains-mono@${TTYD_FONT_VERSION}/files/jetbrains-mono-latin-wght-normal.woff2" \
        -o /tmp/ttyd-mono.woff2 \
    && printf '<style>@font-face{font-family:"JetBrains Mono Variable";font-style:normal;font-weight:100 800;font-display:swap;src:url(data:font/woff2;base64,%s) format("woff2")}</style>' \
        "$(base64 -w0 /tmp/ttyd-mono.woff2)" > /tmp/ttyd-mono.html \
    && perl -0pi -e 'BEGIN { local $/; open my $f, "<", shift @ARGV or die; $css = <$f> } s{</head>}{$css</head>} or die "no </head>\n"' \
        /tmp/ttyd-mono.html "$P/share/ttyd/index.html" \
    && curl -fsSL "https://cdn.jsdelivr.net/npm/@fontsource-variable/jetbrains-mono@${TTYD_FONT_VERSION}/LICENSE" \
        -o "$P/share/LICENSES/fontsource-jetbrains-mono.LICENSE" \
    && rm /tmp/ttyd-mono.woff2 /tmp/ttyd-mono.html

# The Latin subset above lacks the arrows, ⌘ ⌥ ⇧ ⌃ and the shapes the agent draws; Linux has no font that matches them.
# renovate: datasource=github-releases depName=JetBrains/JetBrainsMono
ARG TTYD_SYMBOLS_FONT_VERSION=v2.304
RUN curl -fsSL "https://cdn.jsdelivr.net/gh/JetBrains/JetBrainsMono@${TTYD_SYMBOLS_FONT_VERSION}/fonts/webfonts/JetBrainsMono-Regular.woff2" \
        -o /tmp/ttyd-symbols.woff2 \
    && printf '<style>@font-face{font-family:"JetBrains Mono Variable";font-style:normal;font-weight:100 800;font-display:swap;unicode-range:U+2190-21FF,U+2300-23FF,U+25A0-25FF,U+2700-27BF;src:url(data:font/woff2;base64,%s) format("woff2")}</style>' \
        "$(base64 -w0 /tmp/ttyd-symbols.woff2)" > /tmp/ttyd-symbols.html \
    && perl -0pi -e 'BEGIN { local $/; open my $f, "<", shift @ARGV or die; $css = <$f> } s{</head>}{$css</head>} or die "no </head>\n"' \
        /tmp/ttyd-symbols.html "$P/share/ttyd/index.html" \
    && curl -fsSL "https://raw.githubusercontent.com/JetBrains/JetBrainsMono/${TTYD_SYMBOLS_FONT_VERSION}/OFL.txt" \
        -o "$P/share/LICENSES/JetBrainsMono.OFL.txt" \
    && rm /tmp/ttyd-symbols.woff2 /tmp/ttyd-symbols.html

# renovate: datasource=github-releases depName=BurntSushi/ripgrep
ARG RIPGREP_VERSION=16.0.0
RUN case "$(dpkg --print-architecture)" in \
         amd64) RG_TARGET="x86_64-unknown-linux-musl" ;; \
         arm64) RG_TARGET="aarch64-unknown-linux-gnu" ;; \
         *) echo "unsupported architecture for ripgrep" >&2; exit 1 ;; \
       esac \
    && BASE="https://github.com/BurntSushi/ripgrep/releases/download/${RIPGREP_VERSION}/ripgrep-${RIPGREP_VERSION}-${RG_TARGET}.tar.gz" \
    && curl -fsSL "$BASE" -o /tmp/rg.tgz \
    && echo "$(curl -fsSL "$BASE.sha256" | cut -d' ' -f1)  /tmp/rg.tgz" | sha256sum -c - \
    && tar xzf /tmp/rg.tgz -C /tmp \
    && install -m 0755 "/tmp/ripgrep-${RIPGREP_VERSION}-${RG_TARGET}/rg" "$P/bin/rg" \
    && cp "/tmp/ripgrep-${RIPGREP_VERSION}-${RG_TARGET}/UNLICENSE" "$P/share/LICENSES/ripgrep.UNLICENSE" \
    && rm -rf /tmp/rg.tgz "/tmp/ripgrep-${RIPGREP_VERSION}-${RG_TARGET}" \
    && "$P/bin/rg" --version

COPY --from=go-builder /out/ /tmp/go-out/
COPY --from=extra-bin / /tmp/extra-bin/
COPY vessel/ /tmp/vessel/
COPY gateway/modules/claude/platform/ /tmp/claude/
COPY --from=harnesses / /tmp/harnesses/
COPY packs/platform/ /tmp/packs-platform/
COPY packs/modules/ /tmp/packs-modules/
COPY --from=module-packs / /tmp/packs-modules/
RUN install -m 0755 /tmp/go-out/* "$P/bin/" \
    && cd /tmp/vessel \
    && for f in poseidon-*.sh entrypoint.sh; do install -m 0755 "$f" "$P/bin/$f"; done \
    && install -m 0644 poseidon-env.sh "$P/bin/" \
    && mv "$P/bin/poseidon-api.sh" "$P/bin/poseidon-api" \
    && mv "$P/bin/poseidon-event.sh" "$P/bin/poseidon-event" \
    && mv "$P/bin/poseidon-secret.sh" "$P/bin/poseidon-secret" \
    && mv "$P/bin/poseidon-launch-mark.sh" "$P/bin/poseidon-launch-mark" \
    && mv "$P/bin/poseidon-git-credential.sh" "$P/bin/poseidon-git-credential" \
    && mv "$P/bin/poseidon-gh.sh" "$P/bin/gh" \
    && for b in poseidon-claude poseidon-cli-claude.sh poseidon-chat-stream.sh poseidon-dialog-relay.sh poseidon-memory-hook.sh \
        poseidon-pane-register-hook.sh poseidon-prompt-watchdog.sh poseidon-statusline.sh; do \
        install -m 0755 /tmp/claude/command.sh "$P/bin/$b"; done \
    && mkdir -p "$P/harnesses" \
    && for d in /tmp/harnesses/*/; do [ -d "$d" ] || continue; id=$(basename "$d"); \
        for f in "$d"bin/*; do [ -e "$f" ] || continue; b=$(basename "$f"); \
            [ ! -e "$P/bin/$b" ] || { echo "harness $id shadows $P/bin/$b" >&2; exit 1; }; \
            case "$b" in *.js) m=0644 ;; *) m=0755 ;; esac; install -m "$m" "$f" "$P/bin/$b"; done; \
        rm -rf "${d}bin" && cp -a "${d%/}" "$P/harnesses/$id"; done \
    && for f in /tmp/extra-bin/*; do [ -e "$f" ] || continue; b=$(basename "$f"); \
        [ ! -e "$P/bin/$b" ] || { echo "extra-bin shadows core binary $b" >&2; exit 1; }; install -m 0755 "$f" "$P/bin/$b"; done \
    && for js in poseidon-ttyd-reconnect.js poseidon-ttyd-clipboard.js poseidon-ttyd-bridge.js; do \
        perl -0pi -e 'BEGIN { local $/; open my $f, "<", shift @ARGV or die; $js = <$f> } s{</head>}{<script>$js</script></head>} or die "no </head>\n"' \
            "$js" "$P/share/ttyd/index.html"; \
    done \
    && cp -a git-hooks "$P/share/githooks" && chmod 0755 "$P"/share/githooks/* \
    && mkdir -p "$P/share/packs" && cp -a /tmp/packs-platform "$P/share/packs/platform" \
    && cp -a /tmp/packs-modules "$P/share/packs/modules" \
    && rm -rf /tmp/go-out /tmp/extra-bin /tmp/vessel /tmp/claude /tmp/harnesses /tmp/packs-platform /tmp/packs-modules

# Image volumes carry no ENV, so the entrypoint sources this file instead.
RUN printf '%s\n' \
        "POSEIDON_PLATFORM_ROOT=$P" \
        "POSEIDON_BIN=$P/bin" \
        "POSEIDON_PACKS_DIR=$P/share/packs" \
        "POSEIDON_HARNESSES_DIR=$P/harnesses" \
        > "$P/share/platform.env" \
    && chown -R root:root "$P" \
    && chmod -R a+rX,go-w "$P"

FROM scratch
COPY --from=assemble /opt/poseidon/ /
