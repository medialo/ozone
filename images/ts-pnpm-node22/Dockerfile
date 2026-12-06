# o3 image: typescript on node 22 with pnpm, on Wolfi (minimal and glibc, required by GitHub
# `container:`). Node comes from the official linux tarball, built for glibc.
# Build context: the repository root.
ARG BASE_IMAGE=o3hub/o3-base:1
ARG NODE_VERSION=22.12.0
FROM ${BASE_IMAGE} AS o3

FROM cgr.dev/chainguard/wolfi-base:latest AS node
ARG NODE_VERSION
RUN apk add --no-cache curl xz \
 && case "$(uname -m)" in x86_64) a=x64 ;; aarch64) a=arm64 ;; *) exit 1 ;; esac \
 && curl -fsSL "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-$a.tar.xz" \
  | tar -xJ -C /opt \
 && mv /opt/node-v* /opt/node \
 && rm -rf /opt/node/include /opt/node/share

FROM cgr.dev/chainguard/wolfi-base:latest
RUN apk add --no-cache git curl libstdc++
COPY --from=node /opt/node /opt/node
# pnpm through npm, pinned: corepack verifies signatures with keys bundled in node and breaks when
# npm rotates them.
ARG PNPM_VERSION=10
ENV PATH=/opt/node/bin:$PATH
RUN npm install -g "pnpm@${PNPM_VERSION}" && npm cache clean --force && pnpm --version
COPY --from=o3 / /
COPY images/ts-pnpm-node22/phases/ /usr/local/lib/o3/phases/
# npm drops semver build metadata ("+sha"): use a prerelease suffix instead (1.4.2-ga1b2c3d).
ENV O3_PHASES_DIR=/usr/local/lib/o3/phases O3_IMAGE=ts-pnpm-node:22 O3_SUFFIX_SEP=-g
LABEL o3.contract="1"
