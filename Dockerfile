# syntax=docker/dockerfile:1

# --- build: Tailwind (standalone CLI, no Node) and the static Go binary -----
# It runs on the builder's own machine and cross-compiles, so an arm64 image
# needs no emulation.
FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS build
ARG BUILDARCH
ARG TARGETOS
ARG TARGETARCH
ARG TAILWIND_VERSION=v3.4.17
# The release the image is built from; ci passes the tag ("v0.1.0"). A build
# without one (a platform that builds main) takes the newest release heading
# of CHANGELOG.md, which is the release main is at.
ARG VERSION=
WORKDIR /src

RUN arch=$([ "$BUILDARCH" = "arm64" ] && echo arm64 || echo x64) \
 && curl -fsSL -o /usr/local/bin/tailwindcss \
      "https://github.com/tailwindlabs/tailwindcss/releases/download/${TAILWIND_VERSION}/tailwindcss-linux-${arch}" \
 && chmod +x /usr/local/bin/tailwindcss

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN tailwindcss -c web/tailwind.config.js -i web/input.css -o web/static/app.css --minify
RUN v="${VERSION}"; \
    if [ -z "$v" ] || [ "$v" = dev ]; then v="$(sh scripts/version.sh)"; fi; \
    CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" go build -trimpath -ldflags "-s -w -X main.version=${v}" -o /out/opensi ./cmd/opensi

# --- run: distroless, static binary only ------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/opensi /app/opensi
# The catalog, cost profiles, templates and assets are embedded in the binary.
# Mount a directory and set CONFIG_DIR to override catalog/*.yaml or cost.yaml.
EXPOSE 8000 2121
USER nonroot:nonroot
ENTRYPOINT ["/app/opensi"]
