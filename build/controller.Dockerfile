# Controller image, built by GoReleaser from the binaries it compiled (see .goreleaser.yaml).
# distroless/static: the controller only needs CA certificates and runs as the nonroot user (65532).
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

ARG TARGETPLATFORM
COPY $TARGETPLATFORM/csi-winsrv-iscsi /usr/local/bin/csi-winsrv-iscsi

ENTRYPOINT ["/usr/local/bin/csi-winsrv-iscsi"]
