# Use only a verified local Linux amd64 package as the build context.
FROM debian:bookworm-slim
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
