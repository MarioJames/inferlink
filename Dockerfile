FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/

ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown

RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath \
      -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.buildDate=${BUILD_DATE}" \
      -o /out/inferlink ./cmd/inferlink && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" \
      -o /out/inferlink-relay ./cmd/inferlink-relay && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" \
      -o /out/inferlink-keygen ./cmd/inferlink-keygen

# Connector image: `docker build --target connector ...`
FROM alpine:3.21 AS connector
RUN apk add --no-cache ca-certificates tzdata && \
    adduser -D -H -u 10001 appuser && \
    mkdir -p /var/lib/inferlink && chown appuser:appuser /var/lib/inferlink
VOLUME /var/lib/inferlink
USER appuser
COPY --from=builder /out/inferlink /usr/local/bin/inferlink
ENTRYPOINT ["inferlink"]

# Default image: relay + keygen (`docker build ...` or `--target relay`)
FROM alpine:3.21 AS relay
RUN apk add --no-cache ca-certificates tzdata && \
    adduser -D -H -u 10001 appuser
USER appuser
EXPOSE 8443 9443 9444 9080
COPY --from=builder /out/inferlink-relay /usr/local/bin/inferlink-relay
COPY --from=builder /out/inferlink-keygen /usr/local/bin/inferlink-keygen
ENTRYPOINT ["inferlink-relay"]
