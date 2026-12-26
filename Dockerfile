# The base images, pinned by digest (multi-platform indexes). Whoever builds
# can pass others: --build-arg BUILD_IMAGE=… --build-arg RUNTIME_IMAGE=….
# There is no "# syntax=" line: the Dockerfile frontend built into the daemon
# is enough, and none has to be fetched.
ARG BUILD_IMAGE=golang:1.25@sha256:699337d620559a59b4a2bb298ad59611e535d2ee755a34cf2d2a98f37578dc80
ARG RUNTIME_IMAGE=gcr.io/distroless/static:nonroot@sha256:18f4cc26c9ffa7f20a359298be7deadac5c607c8e03a02b8119f1a5fc2f82c99

# ---- build stage ----
FROM ${BUILD_IMAGE} AS build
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
FROM ${RUNTIME_IMAGE}
COPY --from=build /out/mudflaps /usr/local/bin/mudflaps
# The docker backend's files (/.fly/api sockets, snapshots) live here. Owned by
# nonroot so that a fresh named volume mounted on it (MUDFLAPS_DATA_VOLUME) is
# writable too.
COPY --from=build --chown=nonroot:nonroot /out/data /var/lib/mudflaps
ENV MUDFLAPS_DATA_DIR=/var/lib/mudflaps
# Inside a container localhost cannot be published: listen on every interface,
# with any backend, and let the published port say who reaches it.
ENV MUDFLAPS_ADDR=:4280
EXPOSE 4280
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/mudflaps"]
