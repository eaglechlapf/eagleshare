FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod *.go ./
COPY web ./web
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/eagleshare .
RUN mkdir -p /out/data /out/config

# Nothing but the program: no shell, no package manager, no other tools.
FROM scratch
COPY --from=build /out/eagleshare /eagleshare
COPY --from=build --chown=1000:1000 /out/data /data
COPY --from=build --chown=1000:1000 /out/config /config
USER 1000:1000
EXPOSE 28200
VOLUME ["/config"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s CMD ["/eagleshare", "healthcheck"]
ENTRYPOINT ["/eagleshare"]
