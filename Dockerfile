# Builder Image
# ---------------------------------------------------
FROM golang:1.26-alpine AS go-builder

ARG VERSION=dev
ARG COMMIT=none

ENV GOTOOLCHAIN=local

WORKDIR /usr/src/app

COPY . ./

RUN go mod download \
    && CGO_ENABLED=0 \
        GOOS=linux \
        GOAMD64=v1 \
        go build \
          -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" \
          -trimpath -a -tags nomsgpack -o main ./cmd/rllmx

RUN mkdir -p \
      /out/storage/app \
      /out/storage/logs


# Final Image
# ---------------------------------------------------
FROM cgr.dev/chainguard/static:latest
LABEL maintainer="Dimas Restu H <drh.dimasrestu@gmail.com>"

ARG SERVICE_NAME="rllmx"

ENV PATH=/usr/local/${SERVICE_NAME}:${PATH} \
    DATA_DIR=/usr/local/${SERVICE_NAME}/storage/app \
    APP_ENV=production \
    APP_HOST=0.0.0.0 \
    APP_PORT=20128

WORKDIR /usr/local/${SERVICE_NAME}

COPY --from=go-builder --chown=1000:1000 /out/storage ./storage
COPY --from=go-builder --chown=0:0 --chmod=0755 /usr/src/app/main ./rllmx
COPY --from=go-builder --chown=0:0 --chmod=0644 /usr/src/app/.env.example ./.env
COPY --from=go-builder --chown=0:0 --chmod=0644 /usr/src/app/LICENSE ./LICENSE
COPY --from=go-builder --chown=0:0 --chmod=0644 /usr/src/app/README.md ./README.md

USER 1000:1000

EXPOSE 20128

VOLUME ["/usr/local/rllmx/storage"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
  CMD ["/usr/local/rllmx/rllmx", "health"]

CMD ["/usr/local/rllmx/rllmx"]
