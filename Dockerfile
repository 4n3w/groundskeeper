# Builds for the platform it's asked for (docker buildx build --platform linux/arm64,linux/amd64) by cross-compiling
# on the builder's own: Go needs no emulation for that.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /groundskeeper ./cmd/groundskeeper

# Root, not distroless's nonroot: the agent chroots into the host's root (CAP_SYS_CHROOT, and nothing else: see
# deploy/agent.yaml).
FROM gcr.io/distroless/static-debian13
COPY --from=build /groundskeeper /groundskeeper
ENTRYPOINT ["/groundskeeper"]
