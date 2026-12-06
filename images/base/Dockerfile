# o3-base: the o3 image contract and nothing else (decision Q23). FROM scratch so it imposes no
# OS: any image becomes an o3 image with one line,
#   COPY --from=o3hub/o3-base:1 / /
# provided it has sh, git and the usual utilities (busybox is enough), and glibc + libstdc++ when
# its jobs run as GitHub `container:` (GitHub injects its own node to run its JavaScript actions).
# Build context: the repository root.
FROM scratch
COPY --chmod=0644 images/base/lib/o3.sh /usr/local/lib/o3/o3.sh
COPY --chmod=0755 images/base/bin/o3 /usr/local/bin/o3
ENV O3_PHASES_DIR=/usr/local/lib/o3/phases
LABEL o3.contract="1"
