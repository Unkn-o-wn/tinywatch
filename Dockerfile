# syntax=docker/dockerfile:1
FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/hc ./cmd/hc \
 && mkdir -p /out/root/data && chown 65532:65532 /out/root/data && chmod 0700 /out/root/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/hc /hc
# Copy the parent so /data itself keeps its 0700 mode and nonroot owner.
COPY --from=build /out/root/ /
ENV HC_LISTEN=0.0.0.0:8080 \
    HC_DB=/data/hc.db \
    HC_IN_CONTAINER=1
VOLUME /data
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/hc"]
CMD ["serve"]
