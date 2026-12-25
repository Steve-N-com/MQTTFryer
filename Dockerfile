FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS build
ENV GOTOOLCHAIN=local
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY . .
ARG TARGETOS TARGETARCH TARGETVARIANT
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} go build -mod=readonly -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /mqttfryer ./cmd/mqttfryer
FROM alpine:3.25.1
ARG VERSION=dev
LABEL org.opencontainers.image.version=$VERSION
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates && addgroup -S app && adduser -S -u 10001 -G app app && mkdir -p /config && chown app:app /config
COPY --from=build /mqttfryer /usr/local/bin/mqttfryer
COPY LICENSE THIRD_PARTY_NOTICES.md /usr/share/doc/mqttfryer/
USER app
VOLUME ["/config"]
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/mqttfryer"]
