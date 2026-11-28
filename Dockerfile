# Build stage
FROM golang:1.26.11-alpine AS builder

WORKDIR /build

# Install dependencies
RUN apk add --no-cache git ca-certificates

# Copy go.mod and go.sum
COPY go.mod go.sum ./

# Download dependencies
RUN go mod download

# Copy source code
COPY cmd ./cmd
COPY kv ./kv
COPY metrics ./metrics
COPY raft ./raft
COPY rpc ./rpc

# Build the application.
#
# Build the package, not the single file: cmd/node also contains api.go, and
# `go build ./cmd/node/main.go` compiles only the named file, so the build
# failed with "undefined: newAPI".
RUN CGO_ENABLED=0 GOOS=linux go build -o raft-node ./cmd/node

# Final stage
FROM alpine:latest

WORKDIR /app

# Install runtime dependencies
RUN apk add --no-cache ca-certificates tzdata

# Copy binary from builder
COPY --from=builder /build/raft-node .

# Create data directory for BoltDB
RUN addgroup -g 10001 raft && adduser -D -u 10001 -G raft raft && mkdir -p /app/data && chown raft:raft /app/data
USER raft

# Expose ports
# 8000: HTTP API (configurable per node)
# 9000: Raft gRPC (configurable per node)
EXPOSE 8000 9000

# Health check
HEALTHCHECK --interval=10s --timeout=5s --start-period=5s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:8000/health || exit 1

# Read by cmd/node/main.go as the default for -data_dir. docker-compose mounts
# a named volume here so bbolt state survives a container restart, which is
# what makes the "node recovery" scenario recover rather than start empty.
ENV DATA_DIR=/app/data

# Defaults for a single container run. docker-compose overrides all of these,
# including the node id: it must be node1/node2/node3 to match the ids the
# dashboard and the peer tables use.
ENTRYPOINT ["./raft-node"]
CMD ["-id", "node1", "-http_addr", ":8000", "-raft_addr", ":9000", "-advertise_addr", "node1:9000"]
