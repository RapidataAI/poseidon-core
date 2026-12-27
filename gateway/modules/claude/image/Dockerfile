# poseidon-module-claude: Claude Code's harness, mounted at /opt/poseidon-modules/claude while the claude module is on
# (docs/adr/0005). Never the CLI, which only an org image may ship. Built from the repository root.
FROM golang:1.27-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY pkg/ ./pkg/
COPY gateway/modules/claude/ ./gateway/modules/claude/
RUN cp -a gateway/modules/claude/image /module && rm /module/Dockerfile \
    && CGO_ENABLED=0 go build -trimpath -o /module/libexec/poseidon-claude ./gateway/modules/claude/cmd/poseidon-claude \
    && chmod 0755 /module/libexec/* && chown -R root:root /module && chmod -R a+rX,go-w /module

FROM scratch
COPY --from=build /module/ /
