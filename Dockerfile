# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.26-alpine@sha256:30b1e546a9c7fa3b747c2bdba3a0c7bdf3a02ebb4c5b8405d2f948d7e8aac4ec AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /out/kenshoo ./cmd/kenshoo

FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
# Bring every installed package to its fixed version, so a CVE fixed in the Alpine repo is
# taken at build time even when the pinned base digest is older. A no-op once the base catches up.
RUN apk upgrade --no-cache \
&& apk add --no-cache ca-certificates postgresql16-client \
 && pg_restore --version | grep -q "(PostgreSQL) 16" \
 && adduser -D -H -u 65532 kenshoo
COPY --from=build /out/kenshoo /usr/local/bin/kenshoo
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/kenshoo"]
CMD ["--config", "/etc/kenshoo/kenshoo.yaml"]
