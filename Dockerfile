# syntax=docker/dockerfile:1

# ---- build stage ----
FROM golang:1.25 AS build
WORKDIR /src

# Cache module downloads first (there are none today, but this keeps the layer
# stable if dependencies are ever added).
COPY go.mod ./
RUN go mod download

COPY . .

ARG VERSION=dev
# CGO disabled for a fully static binary that runs on distroless.
RUN CGO_ENABLED=0 go build \
    -trimpath \
    -ldflags "-s -w -X main.version=${VERSION}" \
    -o /out/mudflaps ./cmd/mudflaps \
    && mkdir -p /out/data

# ---- final stage ----
FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/mudflaps /usr/local/bin/mudflaps
# The docker backend's files (/.fly/api sockets, snapshots) live here. Owned by
# nonroot so that a fresh named volume mounted on it (MUDFLAPS_DATA_VOLUME) is
# writable too.
COPY --from=build --chown=nonroot:nonroot /out/data /var/lib/mudflaps
ENV MUDFLAPS_DATA_DIR=/var/lib/mudflaps
EXPOSE 4280
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/mudflaps"]
