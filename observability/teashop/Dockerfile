# syntax=docker/dockerfile:1
# The teashop: one static Go binary, /teashop, on distroless static. The build stage runs on the
# build machine and cross-compiles, so the final stage holds only COPY and a two-platform build needs
# no emulation. The tests run before the build: an image whose tests fail cannot be built.
ARG GO_DIGEST=sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a
ARG STATIC_DIGEST=sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27.5@$GO_DIGEST AS build
ENV GOTOOLCHAIN=local CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN go vet . && go test .
ARG TARGETOS TARGETARCH VERSION=dev
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /out/teashop .

FROM gcr.io/distroless/static-debian13:nonroot@$STATIC_DIGEST
ARG VERSION=dev
LABEL org.opencontainers.image.version="$VERSION"
COPY --from=build /out/teashop /teashop
USER 65532:65532
ENTRYPOINT ["/teashop"]
