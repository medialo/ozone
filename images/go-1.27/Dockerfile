# o3 image: go 1.27, on Wolfi (minimal and glibc, required by GitHub `container:`).
# Build context: the repository root.
ARG BASE_IMAGE=o3hub/o3-base:1
FROM ${BASE_IMAGE} AS o3

FROM cgr.dev/chainguard/wolfi-base:latest
RUN apk add --no-cache git curl libstdc++ go-1.27
COPY --from=o3 / /
COPY images/go-1.27/phases/ /usr/local/lib/o3/phases/
ENV O3_PHASES_DIR=/usr/local/lib/o3/phases O3_IMAGE=go:1.27 CGO_ENABLED=0
LABEL o3.contract="1"
