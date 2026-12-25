# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM node:22-alpine AS spa
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
COPY skills/devpods-credit-booking/SKILL.md /src/skills/devpods-credit-booking/SKILL.md
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.26 AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=spa /src/web/dist ./web/dist
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -o /devpod-webui ./cmd/webui
# the dp program, for download from the console (/dp/download/<os>/<arch>):
# a CI pipeline's DevPod CLI, with a personal access token
ARG VERSION=dev
RUN for t in linux/amd64 linux/arm64 darwin/arm64 darwin/amd64; do \
      o=$(echo $t | tr / -); mkdir -p /dp/$o; \
      CGO_ENABLED=0 GOOS=${t%/*} GOARCH=${t#*/} go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /dp/$o/dp ./cmd/dp || exit 1; \
    done

FROM gcr.io/distroless/static
COPY --from=build /devpod-webui /usr/local/bin/devpod-webui
COPY --from=build /dp /usr/share/devpod/dp
ENTRYPOINT ["/usr/local/bin/devpod-webui"]
