# syntax=docker/dockerfile:1

# --- build: Tailwind (standalone CLI, no Node) and the static Go binary -----
FROM golang:1.26-bookworm AS build
ARG TARGETARCH
ARG TAILWIND_VERSION=v3.4.17
# The release the image is built from; ci passes the tag ("v0.1.0").
ARG VERSION=dev
WORKDIR /src

RUN arch=$([ "$TARGETARCH" = "arm64" ] && echo arm64 || echo x64) \
 && curl -fsSL -o /usr/local/bin/tailwindcss \
      "https://github.com/tailwindlabs/tailwindcss/releases/download/${TAILWIND_VERSION}/tailwindcss-linux-${arch}" \
 && chmod +x /usr/local/bin/tailwindcss

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN tailwindcss -c web/tailwind.config.js -i web/input.css -o web/static/app.css --minify
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/opensi ./cmd/opensi

# --- run: distroless, static binary only ------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/opensi /app/opensi
# The catalog, cost profiles, templates and assets are embedded in the binary.
# Mount a directory and set CONFIG_DIR to override catalog/*.yaml or cost.yaml.
EXPOSE 8000 2121
USER nonroot:nonroot
ENTRYPOINT ["/app/opensi"]
