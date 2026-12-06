# o3 image: terraform 1.9, on Wolfi (minimal and glibc, required by GitHub `container:`).
# Wolfi only ships terraform 1.5 (the last MPL release): the binary comes from HashiCorp.
# Build context: the repository root.
ARG BASE_IMAGE=o3hub/o3-base:1
ARG TERRAFORM_VERSION=1.9.8
FROM ${BASE_IMAGE} AS o3

FROM cgr.dev/chainguard/wolfi-base:latest AS tf
ARG TERRAFORM_VERSION
RUN apk add --no-cache curl \
 && case "$(uname -m)" in x86_64) a=amd64 ;; aarch64) a=arm64 ;; *) exit 1 ;; esac \
 && curl -fsSL -o /tmp/tf.zip "https://releases.hashicorp.com/terraform/${TERRAFORM_VERSION}/terraform_${TERRAFORM_VERSION}_linux_$a.zip" \
 && unzip /tmp/tf.zip -d /tmp terraform

FROM cgr.dev/chainguard/wolfi-base:latest
RUN apk add --no-cache git curl libstdc++
COPY --from=tf /tmp/terraform /usr/local/bin/terraform
COPY --from=o3 / /
COPY images/terraform-1.9/phases/ /usr/local/lib/o3/phases/
ENV O3_PHASES_DIR=/usr/local/lib/o3/phases O3_IMAGE=terraform:1.9 TF_IN_AUTOMATION=1 TF_INPUT=0
LABEL o3.contract="1"
