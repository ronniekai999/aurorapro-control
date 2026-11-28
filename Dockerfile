# The Store's engine (and, from S2, its page). install.sh copies the binary
# out to /usr/local/sbin/aurora-store, where systemd runs it as root.
FROM golang:1.26.11-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY store ./store
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/aurora-store ./cmd/aurora-store

FROM scratch
COPY --from=build /out/aurora-store /aurora-store
ENTRYPOINT ["/aurora-store"]
