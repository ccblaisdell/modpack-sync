ARG BUILD_FROM

# Build stage: compiles the Go source copied in by `make addon-bundle`.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY src/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/packshare-server ./cmd/packshare-server

# Final stage: the Home Assistant base image for this architecture.
FROM ${BUILD_FROM}
COPY --from=build /out/packshare-server /usr/bin/packshare-server
CMD ["/usr/bin/packshare-server"]
