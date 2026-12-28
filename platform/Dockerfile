FROM alpine/k8s:1.38.0@sha256:458c9a0c7d1d2b41405b932f03a55d0564b303d29ef65b6e7fbfdd0c989b47a9
ARG TARGETARCH
ARG MULTI
LABEL org.opencontainers.image.source=https://github.com/vbrhino/ploceus
COPY ploceus-linux${MULTI:+-$TARGETARCH} /usr/local/bin/ploceus
USER 65534
ENTRYPOINT ["ploceus"]
