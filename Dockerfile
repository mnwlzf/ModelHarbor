# syntax=docker/dockerfile:1

# Multi-stage build for linux/amd64 and linux/arm64 (NFR-OPS-002).
# The Go build is pure Go (modernc.org/sqlite), so it cross-compiles from the
# build platform and needs no QEMU emulation for the compile step.

# ---------- frontend ----------
FROM --platform=$BUILDPLATFORM node:24-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# ---------- backend ----------
FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# The binary embeds web/dist (DEC-004).
COPY --from=web /src/web/dist ./web/dist
ENV CGO_ENABLED=0
RUN GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -trimpath -ldflags="-s -w" -o /out/harbormaster ./cmd/harbormaster

# ---------- runtime ----------
FROM alpine:3.20
# ca-certificates: upstream HTTPS; tzdata: MODELHARBOR_BUSINESS_ZONE.
RUN apk add --no-cache ca-certificates tzdata \
    && adduser -D -u 10001 app \
    && mkdir -p /data && chown -R app:app /data
WORKDIR /app
COPY --from=build /out/harbormaster /app/harbormaster

# MODELHARBOR_ADMIN_TOKEN (>= 24 chars) must be provided at run time.
ENV MODELHARBOR_ADDRESS=0.0.0.0:18080 \
    MODELHARBOR_DATA_DIR=/data
VOLUME ["/data"]
EXPOSE 18080
USER app
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -qO- http://127.0.0.1:18080/healthz || exit 1
ENTRYPOINT ["/app/harbormaster"]
