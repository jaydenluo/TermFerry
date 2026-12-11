FROM --platform=$BUILDPLATFORM golang:1.26 AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/container-collector ./cmd/container-collector
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /collector ./cmd/container-collector

FROM scratch
LABEL org.opencontainers.image.source="https://github.com/jaydenluo/TermFerry"
LABEL io.termferry.container-collector="1"
COPY --from=build /collector /collector
WORKDIR /data
ENTRYPOINT ["/collector"]
