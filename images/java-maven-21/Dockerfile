# o3 image: java 21 + maven 3.9, on Wolfi (minimal and glibc, required by GitHub `container:`).
# BASE_IMAGE is the exact o3-base built by the same pipeline (${base.image}, decision Q47).
# Build context: the repository root.
ARG BASE_IMAGE=o3hub/o3-base:1
FROM ${BASE_IMAGE} AS o3

FROM cgr.dev/chainguard/wolfi-base:latest
RUN apk add --no-cache git curl libstdc++ openjdk-21-default-jdk maven-3.9
COPY --from=o3 / /
COPY images/java-maven-21/phases/ /usr/local/lib/o3/phases/
ENV O3_PHASES_DIR=/usr/local/lib/o3/phases O3_IMAGE=java-maven:21 JAVA_HOME=/usr/lib/jvm/default-jvm
LABEL o3.contract="1"
