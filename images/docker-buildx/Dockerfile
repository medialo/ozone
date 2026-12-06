# o3 image: docker CLI 27 + buildx, on Wolfi (minimal and glibc, required by GitHub `container:`).
# Both binaries are static. The daemon comes from the CI: docker:dind on GitLab, the runner's
# socket on GitHub. Build context: the repository root.
ARG BASE_IMAGE=o3hub/o3-base:1
FROM ${BASE_IMAGE} AS o3
FROM docker:27-cli AS docker
FROM docker/buildx-bin:latest AS buildx

FROM cgr.dev/chainguard/wolfi-base:latest
RUN apk add --no-cache git curl libstdc++
COPY --from=docker /usr/local/bin/docker /usr/local/bin/docker
COPY --from=buildx /buildx /usr/libexec/docker/cli-plugins/docker-buildx
COPY --from=o3 / /
COPY images/docker-buildx/phases/ /usr/local/lib/o3/phases/
ENV O3_PHASES_DIR=/usr/local/lib/o3/phases O3_IMAGE=docker-buildx:27
LABEL o3.contract="1"
