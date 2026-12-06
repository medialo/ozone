# Shared by the pnpm phases. The store lives in the workspace for the CI cache (.pnpm-store).
. /usr/local/lib/o3/o3.sh
o3_pnpm_install() {
	pnpm config set store-dir "$O3_ROOT/.pnpm-store" >/dev/null
	pnpm install --frozen-lockfile
}
o3_pkg() { node -p "require('./package.json').$1"; }
