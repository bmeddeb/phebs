# Use only a verified local Linux amd64 package as the build context.
FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates git \
 && rm -rf /var/lib/apt/lists/* \
 && mkdir -p /data /etc/phebs \
 && chown 10001:10001 /data
COPY runtime/ /opt/phebs/runtime/
COPY packs/ /opt/phebs/packs/
ENV HOME=/tmp
USER 10001:10001
RUN test -x /opt/phebs/runtime/phebs && test -r /opt/phebs/runtime/release-manifest.json \
 && test -x /opt/phebs/packs/selection && test -x /opt/phebs/packs/artifacts
EXPOSE 3070
ENTRYPOINT ["/opt/phebs/runtime/phebs", "serve"]
CMD ["-config", "/etc/phebs/phebs.yaml"]
