# syntax=docker/dockerfile:1
FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/hc ./cmd/hc \
 && mkdir -p /out/data && chown 65532:65532 /out/data && chmod 0700 /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/hc /hc
COPY --from=build --chown=65532:65532 /out/data /data
ENV HC_LISTEN=0.0.0.0:8080 \
    HC_DB=/data/hc.db \
    HC_IN_CONTAINER=1
VOLUME /data
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/hc"]
CMD ["serve"]
