# syntax=docker/dockerfile:1
# Field Guide 11's lab-actor: one static Go binary, /lab-actor, on distroless static. The build stage runs on the
# build machine and cross-compiles, so the final stage holds only COPY and a two-platform build needs no
# emulation. The tests run in the build stage, before the build: an image whose tests fail cannot be
# built, so it cannot be published.
ARG GO_DIGEST=sha256:5e8afd493a7124a8586e134d9b532731161d4b9becf9dee5a5956b107426f93d
ARG STATIC_DIGEST=sha256:aafe993665bf6200db38a02c11a9351e782a84b6a45e7f33b6695638c88e3931
FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27.4@$GO_DIGEST AS build
ENV GOTOOLCHAIN=local CGO_ENABLED=0
WORKDIR /src
COPY go.mod ./
COPY *.go ./
RUN go vet ./... && go test ./...
ARG TARGETOS TARGETARCH TAG=dev
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=$TAG" -o /out/lab-actor . \
    && mkdir /out/data /out/state

FROM gcr.io/distroless/static-debian13:nonroot@$STATIC_DIGEST
ARG TAG=dev
ARG SOURCE=https://github.com/liskl/k8s-notes-examples
LABEL org.opencontainers.image.source="$SOURCE" \
      org.opencontainers.image.version="$TAG"
COPY --from=build /out/lab-actor /lab-actor
# The durable directory a template mounts here must belong to the user.
COPY --from=build --chown=65532:65532 /out/data /data
# The root filesystem's counter. Not /tmp: gVisor mounts a tmpfs of its own there, which no snapshot of the
# root filesystem holds.
COPY --from=build --chown=65532:65532 /out/state /state
USER 65532:65532
ENTRYPOINT ["/lab-actor"]
