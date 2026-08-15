# syntax=docker/dockerfile:1
# Multi-stage build for the clinic follow-up API.
# Produces a static, distroless image supporting linux/amd64 and linux/arm64.

# ---------- build stage ----------
FROM golang:1.26-alpine AS builder

# Build-time target platform args injected by buildx.
ARG TARGETOS=linux
ARG TARGETARCH=amd64

WORKDIR /src

# Cache dependencies first.
COPY go.mod go.sum ./
RUN go mod download

# Copy the rest of the source.
COPY . .

# Build a static binary. CGO is disabled so the binary is fully static and
# portable across base images and architectures.
ENV CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH}
RUN go build -trimpath -ldflags="-s -w" -o /out/clinic-followup-api .

# ---------- runtime stage ----------
FROM gcr.io/distroless/static-debian12:nonroot

# The service listens on 8102.
EXPOSE 8102

# Database connection parameters are supplied at runtime via env vars.
# See README.md for the full list.
ENV HTTP_ADDR=":8102" \
    AUTO_MIGRATE="true"

COPY --from=builder /out/clinic-followup-api /clinic-followup-api

# Embed the migrations directory for reference (also embedded in the binary).
COPY migrations/ /migrations/

USER nonroot:nonroot

ENTRYPOINT ["/clinic-followup-api"]
