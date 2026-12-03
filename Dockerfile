# syntax=docker/dockerfile:1.7

# Stage 1: Build embedded Admin / Probe / User Portal Web UI
FROM --platform=$BUILDPLATFORM node:22-alpine AS web-builder
WORKDIR /src/web
COPY web/package.json web/package-lock.json* ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# Stage 2: Build stripped static Go binary for target architecture
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS go-builder
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=docker
ARG COMMIT=none
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY pkg/ ./pkg/
COPY scripts/ ./scripts/
COPY --from=web-builder /src/internal/master/webui/dist ./internal/master/webui/dist
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath \
    -ldflags="-s -w -X w-ui/pkg/version.Version=${VERSION} -X w-ui/pkg/version.Commit=${COMMIT}" \
    -o /out/w-ui-master ./cmd/w-ui-master

# Stage 3: Minimal production runtime
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
WORKDIR /app
COPY --from=go-builder /out/w-ui-master /usr/local/bin/w-ui-master
VOLUME ["/var/lib/w-ui"]
EXPOSE 12889 80 443
ENTRYPOINT ["/usr/local/bin/w-ui-master"]
CMD ["--data-dir", "/var/lib/w-ui", "--listen", ":12889"]
