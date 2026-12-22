# omni-relay as a container: a static binary on a distroless base, running as a
# user that isn't root, with no shell. Build from the repository root:
#
#   docker build -f cmd/omni-relay/Dockerfile -t omni-relay .
#
# or `make relay-image`. See docs/site, "Self-hosted relay", for running it.
#
# The base images are named by digest, so a release's image is built only from what
# was looked at here, and there is no syntax line, which would fetch a build program
# by a tag that moves. To move one on, see `docker buildx imagetools inspect <tag>`.

# The compiler runs on the building machine and compiles for the image's platform, so
# an image for another processor needs no emulation.
FROM --platform=$BUILDPLATFORM golang:1.26.5@sha256:705e964a93a2fd2e75c7d59bb7d781b57e30f12293ffde5175c69229e18fb678 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG COMMIT=none
ARG DATE=unknown
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}" \
      -o /out/omni-relay ./cmd/omni-relay \
 && mkdir -p /out/data && chmod 0700 /out/data \
 && go run ./scripts/notices -platforms "$TARGETOS/$TARGETARCH" -out /out/THIRD_PARTY_NOTICES.md ./cmd/omni-relay

# static-debian12:nonroot has CA roots and a nonroot user (65532), and no shell.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
# The registry shows the image beside this repository by the source label.
LABEL org.opencontainers.image.source=https://github.com/ergonlabs-io/omni \
      org.opencontainers.image.licenses=MIT
COPY --from=build /out/omni-relay /omni-relay
COPY --from=build /out/THIRD_PARTY_NOTICES.md /src/LICENSE /
# The relay refuses a data directory anyone but its user can read, and a copy makes the
# directory it copies to open to all unless it is told the mode.
COPY --from=build --chown=65532:65532 --chmod=0700 /out/data /var/lib/omni-relay
USER 65532:65532
VOLUME ["/var/lib/omni-relay"]
EXPOSE 8443
ENTRYPOINT ["/omni-relay", "-listen", ":8443", "-data-dir", "/var/lib/omni-relay"]
