# The same dex image as in deploy/compose and deploy/helm (a test checks).
ARG DEX_IMAGE=ghcr.io/dexidp/dex:v2.46.1-distroless@sha256:db30f7d5bcc837e8b903209a3783c751f38f480309833ec906010918ff6c4002

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# Which companion app the pairing pages link to: release (the version's, or the latest
# release when empty) or nightly.
ARG COMPANION_CHANNEL=release
ARG COMPANION_VERSION=
ARG COMPANION_CODE=
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags="-s -w -X github.com/depau/floox/internal/companion.Channel=$COMPANION_CHANNEL -X github.com/depau/floox/internal/companion.Version=$COMPANION_VERSION -X github.com/depau/floox/internal/companion.Code=$COMPANION_CODE" \
    -o /floox ./cmd/floox \
 && mkdir /data && chown 65532:65532 /data
# The licences of everything compiled in.
RUN mkdir /licenses && cp LICENSE NOTICE /licenses/ \
 && go list -deps -f '{{with .Module}}{{.Path}} {{.Dir}}{{end}}' ./cmd/floox | sort -u | while read -r mod dir; do \
      for f in "$dir"/LICEN[CS]E* "$dir"/COPYING* "$dir"/NOTICE*; do \
        [ "$dir" = /src ] || [ ! -f "$f" ] || install -Dm644 "$f" "/licenses/$mod/$(basename "$f")"; \
      done; \
    done

FROM $DEX_IMAGE AS dex
FROM --platform=$BUILDPLATFORM $DEX_IMAGE AS dex-build

# The licences of dex and of everything compiled into it, which its binary lists.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS dex-licenses
COPY --from=dex-build /usr/local/bin/dex /dex
COPY deploy/aio/musl-COPYRIGHT /licenses/musl/COPYRIGHT
RUN set -o pipefail; install -Dm644 /usr/local/go/LICENSE /licenses/go/LICENSE \
 && go version -m /dex | awk '$1 == "mod" || $1 == "dep" {print $2 "@" $3}' | xargs go mod download -json \
  | awk -F'"' '$2 == "Path" {path = $4} $2 == "Dir" {print path, $4}' | while read -r mod dir; do \
      for f in "$dir"/LICEN[CS]E* "$dir"/COPYING* "$dir"/NOTICE*; do \
        [ ! -f "$f" ] || install -Dm644 "$f" "/licenses/$mod/$(basename "$f")"; \
      done; \
    done

FROM gcr.io/distroless/static-debian12:nonroot AS floox
COPY --from=build /floox /usr/local/bin/floox
COPY --from=build /licenses /licenses
COPY --from=build --chown=65532:65532 /data /var/lib/floox
USER 65532
VOLUME ["/var/lib/floox"]
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=5s --start-period=10s CMD ["/usr/local/bin/floox", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/floox"]
CMD ["serve"]

# Floox and dex in one container: docker build --target aio
FROM floox AS aio
COPY --from=dex /usr/local/bin/dex /usr/local/bin/dex
COPY --from=dex-licenses /licenses /licenses/dex
COPY deploy/helm/floox/files/dex-web /srv/dex/web
ENV FLOOX_ALL_IN_ONE=true

# The regular image stays the default target.
FROM floox
