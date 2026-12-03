FROM --platform=$BUILDPLATFORM node:22-alpine AS frontend
WORKDIR /build/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS backend
ARG TARGETOS
ARG TARGETARCH
WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=frontend /build/web/dist ./web/dist
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -o /modelharbor ./cmd/modelharbor

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata && addgroup -g 10001 app && adduser -D -u 10001 -G app app && mkdir /data && chown app:app /data
COPY --from=backend /modelharbor /usr/local/bin/modelharbor
USER app
ENV MODELHARBOR_ADDRESS=0.0.0.0:18080 MODELHARBOR_DATA_DIR=/data
VOLUME /data
EXPOSE 18080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s CMD wget -q -O /dev/null http://127.0.0.1:18080/healthz || exit 1
ENTRYPOINT ["modelharbor"]
