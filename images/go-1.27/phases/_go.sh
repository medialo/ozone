# Shared by the go phases. Module and build caches live in the workspace for the CI cache.
. /usr/local/lib/o3/o3.sh
export GOMODCACHE="$O3_ROOT/.go/pkg/mod" GOCACHE="$O3_ROOT/.cache/go-build" GOFLAGS="-buildvcs=false"
