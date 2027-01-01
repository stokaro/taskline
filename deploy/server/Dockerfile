# Build with only the static Linux binary and the CA bundle in the context.
FROM scratch
COPY --chmod=0555 taskline-server /taskline-server
COPY --chmod=0444 ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
ENV TMPDIR=/data SQLITE_TMPDIR=/data
USER 65532:65532
EXPOSE 8443
ENTRYPOINT ["/taskline-server"]
