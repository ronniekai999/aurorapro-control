# The Store's engine and its page. install.sh copies both binaries out, to
# /usr/local/sbin/aurora-store (systemd runs it as root) and
# /usr/local/sbin/aurora-store-page (systemd runs it as its own user).
FROM golang:1.26.11-alpine AS build
WORKDIR /src
# Its one outside module, golang.org/x/crypto (bcrypt, for Dozzle's login
# file), is fetched here and checked against go.sum.
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY cmd ./cmd
COPY store ./store
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/aurora-store ./cmd/aurora-store \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/aurora-store-page ./cmd/aurora-store-page

FROM scratch
COPY --from=build /out/aurora-store /aurora-store
COPY --from=build /out/aurora-store-page /aurora-store-page
ENTRYPOINT ["/aurora-store"]
