# The smallest org image: poseidon-os plus Claude Code, which no public Poseidon image may carry.
# Add an org's toolchain below, and boot steps as executable /opt/org/init.d/*.sh (vessel/poseidon-org-init.sh).
ARG OS_IMAGE=poseidon-os:latest
FROM ${OS_IMAGE}

USER root
# renovate: datasource=npm depName=@anthropic-ai/claude-code
ARG CLAUDE_CODE_VERSION=2.1.358
RUN BASE=https://downloads.claude.ai/claude-code-releases \
    && case "$(dpkg --print-architecture)" in \
         amd64) CPLAT="linux-x64" ;; \
         arm64) CPLAT="linux-arm64" ;; \
         *) echo "unsupported architecture for claude" >&2; exit 1 ;; \
       esac \
    && SUM="$(curl -fsSL "$BASE/$CLAUDE_CODE_VERSION/manifest.json" | jq -r ".platforms[\"$CPLAT\"].checksum")" \
    && curl -fsSL "$BASE/$CLAUDE_CODE_VERSION/$CPLAT/claude" -o /usr/local/bin/claude \
    && echo "$SUM  /usr/local/bin/claude" | sha256sum -c - \
    && chmod 0755 /usr/local/bin/claude \
    && HOME=/tmp/claude-home claude --version \
    && rm -rf /tmp/claude-home
# Another harness's CLI goes in /usr/local/bin here; its module documents the install.
# /etc/poseidon/org.env (KEY=value, sourced last) overrides any platform or module variable, PATH included:
# COPY org.env /etc/poseidon/org.env
USER agent
