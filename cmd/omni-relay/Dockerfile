# syntax=docker/dockerfile:1
#
# omni-relay as a container: a static binary on a distroless base, running as a
# user that isn't root, with no shell. Build from the repository root:
#
#   docker build -f cmd/omni-relay/Dockerfile -t omni-relay .
#
# or `make relay-image`. See docs/site, "Self-hosted relay", for running it.

FROM golang:1.26.5 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG COMMIT=none
ARG DATE=unknown
RUN CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}" \
      -o /out/omni-relay ./cmd/omni-relay \
 && mkdir -p /out/data && chmod 0700 /out/data \
 && go run ./scripts/notices -out /out/THIRD_PARTY_NOTICES.md ./cmd/omni-relay

# static-debian12:nonroot has CA roots and a nonroot user (65532), and no shell.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/omni-relay /omni-relay
COPY --from=build /out/THIRD_PARTY_NOTICES.md /src/LICENSE /
# The relay refuses a data directory anyone but its user can read.
COPY --from=build --chown=65532:65532 /out/data /var/lib/omni-relay
USER 65532:65532
VOLUME ["/var/lib/omni-relay"]
EXPOSE 8443
ENTRYPOINT ["/omni-relay", "-listen", ":8443", "-data-dir", "/var/lib/omni-relay"]
