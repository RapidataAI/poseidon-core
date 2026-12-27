# Build the React dashboard first. Vite writes straight into the gateway's
# embed dir (gateway/internal/web/dist, per frontend/vite.config.ts), which the
# Go build below picks up via //go:embed. Kept inside the Dockerfile so CI
# (release.yml) needs no Node step of its own.
FROM node:26-alpine AS frontend
WORKDIR /workspace
COPY . .
WORKDIR /workspace/frontend
RUN npm ci && npm run build

# Build the Poseidon gateway binary
FROM golang:1.27 AS builder
ARG TARGETOS
ARG TARGETARCH

WORKDIR /workspace
COPY go.mod go.sum ./
RUN go mod download

COPY . .
# Bring in the built dashboard from the frontend stage (the local/CI build
# context excludes gateway/internal/web/dist via .dockerignore, so this is the
# authoritative copy the //go:embed all:dist directive embeds).
COPY --from=frontend /workspace/gateway/internal/web/dist ./gateway/internal/web/dist

RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} \
    go build -a -o poseidon-gateway ./gateway/cmd/
# A module image's skills and rules sit beside the baked module packs, so Settings lists them too.
RUN for p in gateway/modules/*/image/packs; do [ -d "$p" ] || continue; id="${p#gateway/modules/}"; \
        mkdir -p "packs/modules/${id%%/*}" && cp -a "$p/." "packs/modules/${id%%/*}/"; done

FROM gcr.io/distroless/static:nonroot
WORKDIR /
COPY --from=builder /workspace/poseidon-gateway .
# The packs the vessel image bakes, read by Settings → Packs and the session header.
COPY --from=builder /workspace/packs /packs
USER 65532:65532

ENTRYPOINT ["/poseidon-gateway"]
