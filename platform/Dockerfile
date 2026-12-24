FROM alpine/k8s:1.34.1@sha256:ec714df3813b5405292860f8a1c55c5727bf8c33c88992f1e981efad8065547f
ARG TARGETARCH
ARG MULTI
LABEL org.opencontainers.image.source=https://github.com/vbrhino/ploceus
COPY ploceus-linux${MULTI:+-$TARGETARCH} /usr/local/bin/ploceus
USER 65534
ENTRYPOINT ["ploceus"]
