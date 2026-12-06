# o3 image contract, shared shell library (POSIX sh). Sourced by every phase script.
#
# Inputs (environment, set by the generated CI or by `o3 run`):
#   O3_PROJECT O3_MODULE O3_MODULE_PATH O3_PHASE O3_ROOT O3_OUTPUT
#   O3_VERSIONING (suffix|strict|pr) O3_PR_NUMBER O3_WATCH O3_VERSION O3_VERSION_FROM
#   O3_ENVIRONMENT (per-environment phases)
#   O3_PUBLISH_TO / O3_PULL_FROM: registry ids; O3_REGISTRY_<ID>_{TYPE,URL,USER,TOKEN,...}
#   O3_SOURCE_* : files consumed from another module (decision Q53)
# Outputs: key=value lines appended to $O3_OUTPUT with o3_output.

O3_CONTRACT=1
: "${O3_PHASES_DIR:=/usr/local/lib/o3/phases}"
: "${O3_ROOT:=$PWD}"

o3_log() { printf 'o3: %s\n' "$*" >&2; }

# o3_fail CODE MESSAGE: standard error, standard exit codes:
#   64 unsupported phase, 65 missing input, 66 unavailable source, 70 internal error.
o3_fail() {
	code=$1
	shift
	printf 'o3: error: %s\n' "$*" >&2
	exit "$code"
}

o3_output() {
	[ -n "${O3_OUTPUT:-}" ] || o3_fail 70 "O3_OUTPUT is not set"
	printf '%s=%s\n' "$1" "$2" >>"$O3_OUTPUT"
	o3_log "output $1=$2"
}

o3_require() {
	for o3_v in "$@"; do
		eval "o3_val=\${$o3_v:-}"
		[ -n "$o3_val" ] || o3_fail 65 "$o3_v is required by phase ${O3_PHASE:-?}"
	done
}

# Phases are the files of $O3_PHASES_DIR; names starting with "_" are shared helpers.
o3_phases() { ls "$O3_PHASES_DIR" 2>/dev/null | grep -v '^_' | tr '\n' ' ' | sed 's/ $//'; }

o3_git() { git -c safe.directory='*' -C "$O3_ROOT" "$@"; }

# o3_upper api-gw -> API_GW (same rule as the generator's variable names).
o3_upper() { printf '%s' "$1" | tr 'a-z-' 'A-Z_'; }

# o3_reg ID FIELD: a registry setting, e.g. o3_reg dockerhub URL.
o3_reg() {
	eval "printf '%s' \"\${O3_REGISTRY_$(o3_upper "$1")_$2:-}\""
}

# o3_version BASE: the exact version of the module (decisions Q29, Q49, Q59).
#   O3_VERSION_FROM set -> inherited as is.
#   strict -> BASE; pr -> BASE-pr<N>.<sha>; suffix (default) -> BASE<sep><sha>
#   <sha> is the last commit touching the module's watched paths, so an unchanged module
#   keeps the version it was published with. <sep> is O3_SUFFIX_SEP, "+" by default.
o3_version() {
	if [ -n "${O3_VERSION_FROM:-}" ]; then
		printf '%s\n' "$O3_VERSION_FROM"
		return
	fi
	o3_base=$1
	# shellcheck disable=SC2086 # O3_WATCH is a space-separated path list
	o3_sha=$(o3_git log -1 --format=%h -- ${O3_WATCH:-.} 2>/dev/null || true)
	[ -n "$o3_sha" ] || o3_sha=$(o3_git rev-parse --short HEAD)
	case "${O3_VERSIONING:-suffix}" in
	strict) printf '%s\n' "$o3_base" ;;
	pr) printf '%s-pr%s.%s\n' "$o3_base" "${O3_PR_NUMBER:-0}" "$o3_sha" ;;
	*) printf '%s%s%s\n' "$o3_base" "${O3_SUFFIX_SEP:-+}" "$o3_sha" ;;
	esac
}

# o3_version_file: base version from the module's VERSION file (0.0.0 if absent).
o3_version_file() {
	if [ -f VERSION ]; then
		tr -d ' \n\r' <VERSION
	else
		printf '0.0.0'
	fi
}

# o3_tag VERSION: a docker-safe tag ("+" is not allowed in tags).
o3_tag() { printf '%s' "$1" | tr '+' '-'; }

# o3_curl ID ARGS...: curl with the registry's credentials: basic (USER+TOKEN), bearer (TOKEN),
# or none.
o3_curl() {
	o3_id=$1
	shift
	o3_u=$(o3_reg "$o3_id" USER)
	o3_t=$(o3_reg "$o3_id" TOKEN)
	if [ -n "$o3_u" ] && [ -n "$o3_t" ]; then
		curl -fsSL -u "$o3_u:$o3_t" "$@"
	elif [ -n "$o3_t" ]; then
		curl -fsSL -H "Authorization: Bearer $o3_t" "$@"
	else
		curl -fsSL "$@"
	fi
}

# o3_fetch_source: in registry mode, download the consumed files of the (single) source module
# into $O3_ROOT/$O3_SOURCE_DIR, where local mode would have put them (decision Q52).
o3_fetch_source() {
	[ -n "${O3_SOURCE_MODULE:-}" ] || return 0
	[ "${O3_SOURCE_MODE:-local}" = registry ] || return 0
	o3_dir="$O3_ROOT/$O3_SOURCE_DIR"
	mkdir -p "$o3_dir"
	case "${O3_SOURCE_REGISTRY_TYPE:-}" in
	maven)
		o3_require O3_SOURCE_ARTIFACT O3_SOURCE_REGISTRY_URL
		o3_g=${O3_SOURCE_ARTIFACT%%:*}
		o3_rest=${O3_SOURCE_ARTIFACT#*:}
		o3_a=${o3_rest%%:*}
		o3_ver=${o3_rest#*:}
		o3_path="$(printf '%s' "$o3_g" | tr . /)/$o3_a/$o3_ver/$o3_a-$o3_ver.jar"
		o3_log "fetching $O3_SOURCE_ARTIFACT from $O3_SOURCE_REGISTRY_URL"
		o3_curl "${O3_SOURCE_REGISTRY_ID:-}" -o "$o3_dir/$o3_a-$o3_ver.jar" \
			"${O3_SOURCE_REGISTRY_URL%/}/$o3_path" ||
			o3_fail 66 "cannot fetch $O3_SOURCE_ARTIFACT (add the registry to pull.from if it needs credentials)"
		;;
	docker)
		# A consumed image that was not rebuilt: FROM pulls the published one, nothing to fetch.
		rmdir "$o3_dir" 2>/dev/null || true
		;;
	generic)
		o3_fail 66 "fetching consumed files from a generic registry is not supported yet: let $O3_SOURCE_MODULE run in the pipeline"
		;;
	"")
		o3_fail 66 "the files of $O3_SOURCE_MODULE are not in this pipeline and it publishes to no registry"
		;;
	*)
		o3_fail 66 "fetching from a ${O3_SOURCE_REGISTRY_TYPE} registry is not supported yet"
		;;
	esac
}

o3_contract() {
	printf 'contract=%s\nimage=%s\nphases=%s\n' "$O3_CONTRACT" "${O3_IMAGE:-unknown}" "$(o3_phases)"
}
