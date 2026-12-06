# Shared by the terraform phases. One terraform workspace per o3 environment.
# Backend configuration comes from the module's env (e.g. TF_CLI_ARGS_init).
. /usr/local/lib/o3/o3.sh
export TF_PLUGIN_CACHE_DIR="$O3_ROOT/.terraform.d/plugin-cache" TF_VAR_o3_version="${O3_VERSION:-}"
mkdir -p "$TF_PLUGIN_CACHE_DIR"
o3_tf_env() {
	o3_require O3_ENVIRONMENT
	terraform init
	terraform workspace select -or-create "$O3_ENVIRONMENT"
}
