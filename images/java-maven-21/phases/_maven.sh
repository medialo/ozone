# Shared by the maven phases. The local repository lives in the workspace so the CI cache
# (catalogue: cache.paths .m2/repository) can keep it between jobs.
. /usr/local/lib/o3/o3.sh
o3_mvn() { mvn -B -Dmaven.repo.local="$O3_ROOT/.m2/repository" "$@"; }
o3_mvn_eval() { o3_mvn -q help:evaluate -DforceStdout -Dexpression="$1"; }
