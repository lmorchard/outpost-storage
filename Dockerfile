# syntax=docker/dockerfile:1

FROM golang:1.23-alpine AS build
WORKDIR /src

# Dependencies are fetched on their own layer so source edits do not invalidate
# them. go.sum is copied with go.mod: without it, `go mod download` cannot verify
# checksums and the build fails on the first module that has one.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build \
      -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o /outpost-storage ./cmd/outpost-storage

FROM gcr.io/distroless/static:nonroot
COPY --from=build /outpost-storage /outpost-storage

# State lives in /data; the service writes only there.
#
# distroless has no shell, so the container healthcheck cannot be a shell one-liner.
# `version` is used rather than a curl against /healthz because the image ships no
# HTTP client and no shell: `version` proves the binary loads and prints, which is
# the most this base image can check from inside. Liveness beyond that is
# Prometheus's job, scraping /healthz from the host.
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["/outpost-storage", "version"]

VOLUME ["/data"]
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/outpost-storage"]
CMD ["serve"]
