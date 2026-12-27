# poseidon-os: the base every vessel image builds FROM. Only what the platform
# itself calls belongs here; an org's toolchain goes in its own image.
FROM debian:bookworm-slim

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl gnupg \
    && curl -fsSL https://download.docker.com/linux/debian/gpg \
        | gpg --dearmor -o /usr/share/keyrings/docker-keyring.gpg \
    && echo "deb [signed-by=/usr/share/keyrings/docker-keyring.gpg] https://download.docker.com/linux/debian bookworm stable" \
        > /etc/apt/sources.list.d/docker.list \
    && rm -rf /var/lib/apt/lists/*

# docker-ce-cli/compose/buildx drive the DinD sidecar;
# poppler-utils gives the Read tool pdftoppm for PDF pages.
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        bash \
        git \
        openssh-client \
        tmux \
        jq \
        libatomic1 \
        unzip \
        xz-utils \
        procps \
        iproute2 \
        rsync \
        poppler-utils \
        inotify-tools \
        tzdata \
        docker-ce-cli \
        docker-compose-plugin \
        docker-buildx-plugin \
    && rm -rf /var/lib/apt/lists/*

# renovate: datasource=github-releases depName=cli/cli extractVersion=^v(?<version>.+)$
RUN GH_VERSION="2.108.0" \
    && ARCH="$(dpkg --print-architecture)" \
    && curl -fsSL "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_${ARCH}.tar.gz" \
        | tar -xz -C /tmp \
    && mv "/tmp/gh_${GH_VERSION}_linux_${ARCH}/bin/gh" /usr/local/bin/gh \
    && rm -rf /tmp/gh_* \
    && gh --version

# The operator's vesselRBAC and every org's skills drive the cluster through it.
# renovate: datasource=github-releases depName=kubernetes/kubernetes
RUN KUBECTL_VERSION="v1.38.0" \
    && ARCH="$(dpkg --print-architecture)" \
    && curl -fsSL "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/${ARCH}/kubectl" -o /tmp/kubectl \
    && echo "$(curl -fsSL "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/${ARCH}/kubectl.sha256")  /tmp/kubectl" \
        | sha256sum --check --strict \
    && install -m 0755 /tmp/kubectl /usr/local/bin/kubectl \
    && rm /tmp/kubectl \
    && kubectl version --client

# renovate: datasource=node-version depName=node
RUN NODE_VERSION="26.15.1" \
    && case "$(dpkg --print-architecture)" in \
         amd64) NARCH="x64" ;; \
         arm64) NARCH="arm64" ;; \
         *) echo "unsupported arch for node" >&2; exit 1 ;; \
       esac \
    && curl -fsSL "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-${NARCH}.tar.xz" \
        | tar -xJ -C /usr/local --strip-components=1 --exclude=README.md --exclude=CHANGELOG.md \
    && node --version

# renovate: datasource=github-releases depName=astral-sh/uv
RUN UV_VERSION="0.14.0" \
    && case "$(dpkg --print-architecture)" in \
         amd64) UARCH="x86_64" ;; \
         arm64) UARCH="aarch64" ;; \
         *) echo "unsupported arch for uv" >&2; exit 1 ;; \
       esac \
    && curl -fsSL "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-${UARCH}-unknown-linux-gnu.tar.gz" \
        | tar -xz -C /usr/local/bin --strip-components=1 \
    && uv --version

# Debian's python3 is 3.11, below the org-image contract, so take a uv-managed build.
RUN UV_PYTHON_INSTALL_DIR=/opt/python UV_PYTHON_BIN_DIR=/usr/local/bin \
        uv python install 3.14.8 --default --preview-features python-install-default \
    && chmod -R a+rX /opt/python \
    && python3 --version

# Shared libraries for the browsers repositories' own Playwright installs; the browser module bundles its own.
# renovate: datasource=npm depName=playwright
RUN PLAYWRIGHT_VERSION="1.66.1" \
    && npm_config_cache=/tmp/npm-cache npx --yes "playwright@${PLAYWRIGHT_VERSION}" install-deps chromium firefox webkit \
    && rm -rf /tmp/npm-cache /var/lib/apt/lists/*

# Debian's /etc/profile resets PATH for login shells (tmux panes, bash -l), so they take the image layers anew.
RUN printf '%s\n' \
        'PATH="/opt/poseidon/bin:/home/agent/.local/bin:$PATH"' \
        'export PATH' \
        'export HUSKY=0' \
        'export POSEIDON_BIN=/opt/poseidon/bin' \
        'POSEIDON_ENV_LAYERS=' \
        'if [ -r /opt/poseidon/bin/poseidon-env.sh ]; then . /opt/poseidon/bin/poseidon-env.sh; fi' \
        > /etc/profile.d/poseidon-path.sh

RUN useradd -m -u 1000 -s /bin/bash agent \
    && install -d -o agent -g agent -m 0700 /run/poseidon \
    && install -d -o agent -g agent -m 0755 /opt/poseidon

ENV PATH="/opt/poseidon/bin:/home/agent/.local/bin:$PATH" \
    HUSKY=0 \
    POSEIDON_BIN=/opt/poseidon/bin
USER agent
WORKDIR /home/agent

# GitHub's published host keys (api.github.com/meta); CI egress to fetch them at build is unreliable.
RUN mkdir -p ~/.ssh ~/data/workspace && chmod 700 ~/.ssh && \
    printf '%s\n' \
      'github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl' \
      'github.com ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBEmKSENjQEezOmxkZMy7opKgwFB9nkt5YRrYMjNuG5N87uRgg6CLrbo5wAdT/y6v0mKV0U2w0WZ2YB/++Tpockg=' \
      'github.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQCj7ndNxQowgcQnjshcLrqPEiiphnt+VTTvDP6mHBL9j1aNUkY4Ue1gvwnGLVlOhGeYrnZaMgRK6+PKCUXaDbC7qtbW8gIkhL7aGCsOr/C56SJMy/BCZfxd1nWzAOxSDPgVsmerOBYfNqltV9/hWCqBywINIR+5dIg6JTJ72pcEpEjcYgXkE2YEFXV1JHnsKgbLWNlhScqb2UmyRkQyytRLtL+38TGxkxCflmO+5Z8CSSNY7GidjMIZ7Q4zMjA2n1nGrlTDkzwDCsw+wqFPGQA179cnfGWOWRVruj16z6XyvxvjJwbz0wQZ75XK5tKSb7FNyeIEs4TT4jk+S4dhPeAUC5y+bDYirYgM4GC7uEnztnZyaVWQ7B381AK4Qdrwt51ZqExKbQpTUNn+EjqoTwvqNj4kqx5QUCI0ThS/YkOxJCXmPUWZbhjpCg56i+2aB6CmK2JGhn57K5mj0MNdBXA4/WnwH6XoPWJzK5Nyu2zB3nAZp+S5hpQs+p1vN1/wsjk=' \
      > ~/.ssh/known_hosts && \
    chmod 600 ~/.ssh/known_hosts

EXPOSE 7681
ENTRYPOINT ["/opt/poseidon/bin/entrypoint.sh"]
