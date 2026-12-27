ARG BUILDPLATFORM
FROM --platform=$BUILDPLATFORM node:24-alpine@sha256:deb5d6677935319519001805859a80efb24b45a7e9e291f574809f3b938eba6f AS frontend
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=frontend /src/internal/ui/dist ./internal/ui/dist
ARG RELEASE_TAG
# Limit compiler memory on small Docker hosts. These settings apply only to
# the build stage and can be overridden with --build-arg on larger builders.
ARG GOFLAGS=-p=1
ARG GOMEMLIMIT=512MiB
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -tags=ts_omit_logtail,ts_omit_webclient -trimpath -ldflags="-s -w -X ts-egress/internal/ui.releaseTag=$RELEASE_TAG" -o /ts-egress ./cmd/ts-egress

FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates && addgroup -g 10001 egress && adduser -D -u 10001 -G egress egress && mkdir -m 0700 /data && chown egress:egress /data
COPY --from=build /ts-egress /usr/local/bin/ts-egress
COPY LICENSE THIRD_PARTY_NOTICES.txt /usr/share/doc/ts-egress/
USER 10001:10001
VOLUME ["/data"]
# Keep the setup console out of automatic port publication (docker run -P).
EXPOSE 80 443
ENTRYPOINT ["ts-egress"]
CMD ["-state-dir", "/data", "-setup", "0.0.0.0:8080"]
