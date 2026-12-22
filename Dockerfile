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
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags="-s -w -X github.com/depau/floox/internal/companion.Channel=$COMPANION_CHANNEL -X github.com/depau/floox/internal/companion.Version=$COMPANION_VERSION" \
    -o /floox ./cmd/floox \
 && mkdir /data && chown 65532:65532 /data
# The licences of everything compiled in.
RUN mkdir /licenses && cp LICENSE NOTICE /licenses/ \
 && go list -deps -f '{{with .Module}}{{.Path}} {{.Dir}}{{end}}' ./cmd/floox | sort -u | while read -r mod dir; do \
      for f in "$dir"/LICEN[CS]E* "$dir"/COPYING* "$dir"/NOTICE*; do \
        [ "$dir" = /src ] || [ ! -f "$f" ] || install -Dm644 "$f" "/licenses/$mod/$(basename "$f")"; \
      done; \
    done

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /floox /usr/local/bin/floox
COPY --from=build /licenses /licenses
COPY --from=build --chown=65532:65532 /data /var/lib/floox
USER 65532
VOLUME ["/var/lib/floox"]
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=5s --start-period=10s CMD ["/usr/local/bin/floox", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/floox"]
CMD ["serve"]
