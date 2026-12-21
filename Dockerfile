FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /floox ./cmd/floox \
 && mkdir /data && chown 65532:65532 /data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /floox /usr/local/bin/floox
COPY --from=build --chown=65532:65532 /data /var/lib/floox
USER 65532
VOLUME ["/var/lib/floox"]
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=5s --start-period=10s CMD ["/usr/local/bin/floox", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/floox"]
CMD ["serve"]
