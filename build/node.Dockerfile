# Node plugin image, built by GoReleaser from the binaries it compiled (see .goreleaser.yaml).
# Debian rather than distroless: k8s.io/mount-utils runs mount, blkid, mkfs, and fsck from the image.
FROM debian:trixie-20261123-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0

RUN apt-get update \
 && apt-get install -y --no-install-recommends e2fsprogs xfsprogs util-linux mount \
 && rm -rf /var/lib/apt/lists/*

ARG TARGETPLATFORM
COPY $TARGETPLATFORM/csi-winsrv-iscsi /usr/local/bin/csi-winsrv-iscsi

ENTRYPOINT ["/usr/local/bin/csi-winsrv-iscsi"]
