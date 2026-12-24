# syntax=docker/dockerfile:1

# Stage 1: Build binaries (cross-compiled natively on the build host)
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder

ARG TARGETOS=linux
ARG TARGETARCH=amd64

WORKDIR /workspace

# Install system dependencies (certificates and timezone data)
RUN apk add --no-cache ca-certificates tzdata

# Copy only catalog and the shared/generated modules it depends on
COPY gen/go/ ./gen/go/
COPY shared/ ./shared/
COPY services/catalog/ ./services/catalog/

# Initialize a scoped workspace containing only catalog and its dependencies
RUN go work init \
    ./services/catalog \
    ./gen/go \
    ./shared/env \
    ./shared/logger \
    ./shared/nats \
    ./shared/telemetry

# Build the statically linked catalog, seed, and goose binaries for the target arch
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build \
    -trimpath \
    -ldflags="-w -s" \
    -o /bin/catalog \
    ./services/catalog/cmd/catalog \
    && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build \
    -trimpath \
    -ldflags="-w -s" \
    -o /bin/seed \
    ./services/catalog/cmd/seed \
    && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go install \
    -tags "no_clickhouse no_libsql no_mssql no_mysql no_sqlite3 no_vertica no_ydb" \
    -ldflags="-w -s" \
    github.com/pressly/goose/v3/cmd/goose@latest \
    && find "$(go env GOPATH)/bin" -name goose -type f -exec cp {} /bin/goose \;

# Stage 2: Minimal runtime image
FROM alpine:3.20 AS runner

WORKDIR /app

# Run as a non-privileged user for security
RUN addgroup -S appgroup && adduser -S appuser -G appgroup

COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=builder /usr/share/zoneinfo /usr/share/zoneinfo
COPY --from=builder /bin/catalog /usr/local/bin/catalog
COPY --from=builder /bin/seed /usr/local/bin/seed
COPY --from=builder /bin/goose /usr/local/bin/goose
COPY --from=builder /workspace/services/catalog/migrations /app/migrations

USER appuser

EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/catalog"]
