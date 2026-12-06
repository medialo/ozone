# Shared by the docker phases. The image name and tag are a pure function of the inputs, so
# every phase (and the version phase's "image" output) computes the same reference:
#   <url of the first registry of publish.to>/<O3_IMAGE_NAME>:<version, "+" -> "-">
# or o3-local/<name>:<tag> when the module publishes nowhere.
. /usr/local/lib/o3/o3.sh

o3_image_ref() {
	o3_name=${O3_IMAGE_NAME:-$O3_MODULE}
	o3_t=$(o3_tag "$1")
	for o3_id in ${O3_PUBLISH_TO:-}; do
		if [ "$(o3_reg "$o3_id" TYPE)" = docker ]; then
			printf '%s/%s:%s' "$(o3_reg "$o3_id" URL)" "$o3_name" "$o3_t"
			return
		fi
	done
	printf 'o3-local/%s:%s' "$o3_name" "$o3_t"
}

# The repository URL, for the OCI source label.
o3_repo_url() {
	if [ -n "${CI_PROJECT_URL:-}" ]; then
		printf '%s' "$CI_PROJECT_URL"
	elif [ -n "${GITHUB_REPOSITORY:-}" ]; then
		printf '%s/%s' "${GITHUB_SERVER_URL:-https://github.com}" "$GITHUB_REPOSITORY"
	fi
}
