# Build the manager binary
# Red Hat Hardened Images (Project Hummingbird) via the anonymous access
# endpoint - registry.redhat.com itself requires a Red Hat login, which CI
# workflows do not carry.
FROM --platform=$BUILDPLATFORM registry.access.redhat.com/hi/go:1.27 AS builder
ARG TARGETOS
ARG TARGETARCH

WORKDIR /workspace
# Copy the Go Modules manifests
COPY go.mod go.mod
COPY go.sum go.sum
# cache deps before building and copying source so that we don't need to re-download as much
# and so that source changes don't invalidate our downloaded layer
RUN go mod download

# Copy the Go source (relies on .dockerignore to filter)
COPY cmd/ cmd/
COPY api/ api/
COPY internal/ internal/

# Build natively on BUILDPLATFORM and cross-compile to TARGETOS/TARGETARCH.
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o manager ./cmd

# Use the Red Hat Hardened Images static base to package the manager binary.
# It carries no shell and no glibc - only CA certs and tzdata - which is all a
# static CGO_ENABLED=0 binary needs. See https://images.redhat.com/ for the
# Hardened Images catalog. Pulled anonymously from registry.access.redhat.com.
FROM registry.access.redhat.com/hi/static:latest

LABEL maintainer="Stephen Cuppett <scuppett@redhat.com>" \
      org.opencontainers.image.title="ack-service-operator" \
      org.opencontainers.image.description="Umbrella operator for managing independent upstream AWS Controllers for Kubernetes (ACK) service controllers" \
      org.opencontainers.image.source="https://github.com/cuppett/ack-service-operator"

WORKDIR /
COPY --from=builder /workspace/manager .
USER 65532:65532

ENTRYPOINT ["/manager"]
