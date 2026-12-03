# Image of the controller and the node plugin (subcommands of the same binary).
FROM golang:1.26.11-trixie AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -o /out/csi-winsrv-iscsi ./cmd/csi-winsrv-iscsi

# Debian rather than distroless: the node plugin runs mount, blkid, mkfs, fsck, and chroot from the image.
FROM debian:trixie-20261123-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends e2fsprogs xfsprogs util-linux mount ca-certificates \
 && rm -rf /var/lib/apt/lists/*

COPY --from=build /out/csi-winsrv-iscsi /usr/local/bin/csi-winsrv-iscsi

ENTRYPOINT ["/usr/local/bin/csi-winsrv-iscsi"]
