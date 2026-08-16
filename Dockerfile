# syntax=docker/dockerfile:1.7

# ---- build stage ----
FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS builder
ARG TARGETOS=linux
ARG TARGETARCH=amd64
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/microgrid-duty ./cmd/server

# ---- verify stage ----
# Runs the same checks the project runs on a workstation, inside the build image.
FROM builder AS verify
ENV GOTOOLCHAIN=local \
    CGO_ENABLED=0 \
    TZ=UTC
RUN test -z "$(gofmt -l .)"
RUN go vet ./...
RUN go test -timeout=120s -count=1 ./...

# ---- runtime stage ----
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/microgrid-duty /microgrid-duty
COPY config/config.json /config/config.json
ENV MICROGRID_CONFIG=/config/config.json
EXPOSE 59537
USER nonroot:nonroot
ENTRYPOINT ["/microgrid-duty"]
