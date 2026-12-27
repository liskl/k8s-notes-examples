# syntax=docker/dockerfile:1
# Field Guide 13's night shift: one static Go binary, /night-shift, on distroless static. The build stage runs on the
# build machine and cross-compiles, so the final stage holds only COPY and a two-platform build needs no
# emulation. The tests run in the build stage, before the build: an image whose tests fail cannot be
# built, so it cannot be published.
ARG GO_DIGEST=sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a
ARG STATIC_DIGEST=sha256:aafe993665bf6200db38a02c11a9351e782a84b6a45e7f33b6695638c88e3931
FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27.5@$GO_DIGEST AS build
ENV GOTOOLCHAIN=local CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN go vet ./... && go test ./...
ARG TARGETOS TARGETARCH TAG=dev
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=$TAG" -o /out/night-shift .

FROM gcr.io/distroless/static-debian13:nonroot@$STATIC_DIGEST
ARG TAG=dev
ARG SOURCE=https://github.com/liskl/k8s-notes-examples
LABEL org.opencontainers.image.source="$SOURCE" \
      org.opencontainers.image.version="$TAG"
COPY --from=build /out/night-shift /night-shift
EXPOSE 3000
USER 65532:65532
ENTRYPOINT ["/night-shift"]
