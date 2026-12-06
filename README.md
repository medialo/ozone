# o3

o3 generates a complete CI/CD for a monorepo from one file, `o3.yaml`. A module declares
**what** it is (a path and a tech). The catalogue knows **how** to build, test, publish and
deploy that tech, through small specialised images. The generated CI is static: it is committed
and runs without o3.

Targets: GitHub Actions and GitLab CI. Jenkins, Argo, Tekton and CircleCI come later.

```
o3 validate   check o3.yaml with every config layer
o3 plan       show modules, dependencies, affected paths, phases and jobs
o3 generate   write the CI files and O3-REPORT.md   (-check: fail if they are out of date)
```

## o3.yaml

```yaml
project: { name: acme }
targets: [github, gitlab]

branches:
  main:      { versioning: suffix, deploy: [dev] }      # tracked by the o3/previous pointer
  release/*: { versioning: strict, deploy: [staging] }  # always a full build

environments:                     # ordered; later ones are manual promotions
  - { name: dev }
  - { name: staging, approval: true }
  - { name: prod,    approval: true }

secretSources:                    # referenced as ${secret:<source>:<key>}
  gh:    { type: native }
  vault: { type: vault, url: https://vault.acme.io, role: ci }

registries:                       # typed by protocol: docker, npm, maven, pypi, generic
  dockerhub: { type: docker, url: docker.io/acme, auth: { user: "${secret:gh:DH_USER}", token: "${secret:gh:DH_TOKEN}" } }

policies: { requiredPhases: [test], protectedEnvironments: [prod] }

modules:
  api:
    path: services/api
    tech: { lang: java, tool: maven, version: "21" }
    containerize: { publish: { to: [dockerhub] } }   # adds a virtual docker module: ${api.image}
    env: { DB_PASSWORD: "${secret:vault:db/api#password}" }
  web:
    path: apps/web
    tech: { lang: ts }                                # defaults: pnpm, node 22
    env: { API_VERSION: "${api.version}" }            # exact value; web runs when api changes
  infra:
    path: infra
    tech: { lang: terraform }
    env: { TF_VAR_api_image: "${api.image}" }
```

A module can `skip` inherited phases, `override` one by name, `add` its own (`after:` a phase),
`consumes` files declared in another module's `produces`, inherit a version (`version.from`),
and publish (`publish.to`) or pull (`pull.from`) through registries.

## Running by hand

- **Chosen modules**: run the `o3` workflow with the input `modules: api,web` (GitLab: a pipeline
  with `O3_MODULES=api,web`). The named modules run as if their code had changed, so what depends
  on them runs too. `o3/previous` does not move: a partial run proves nothing about the commit.
- **Bootstrap**: when your CI's jobs run on images the same CI builds, those images cannot build
  themselves the first time. Mark them:

  ```yaml
  modules:
    my-base-image:
      path: images/base
      tech: { lang: docker }
      publish: { to: [dockerhub] }
      bootstrap: { tags: ["1"] }      # the tags your jobs pull
  ```

  o3 then generates a manual run (`o3 · bootstrap` on GitHub, a pipeline with
  `O3_BOOTSTRAP=true` on GitLab). It builds and pushes those images with docker alone, in
  dependency order. In that run, `${my-base-image.image}` is the image it has just pushed. Run it
  once before the first pipeline, and again to repair a broken image.

## How it works

```
o3.yaml ─┐
config ──┼─> descriptor ─> planner ─> neutral model ─┬─> github backend ─> .github/workflows/
catalogue┘   (validate)    (graph,                    ├─> gitlab backend ─> .gitlab-ci.yml, .o3/gitlab/
                            closure,                  └─> (V1.5) o3 run: local execution with docker
                            policies)
```

- **Configuration layers**: official catalogue < `~/.o3/config.yaml` < `--config`/`$O3_CONFIG`
  < `o3.yaml`. The generated files list every layer with its fingerprint.
- **Phases**: one phase is one job. The `version` phase always runs and gives the module's
  exact identity (`version`, `artifact`, `image`), so values exist even when a module is skipped.
- **Affected modules**: a module runs when its paths or its transitive dependencies' paths
  changed. Pull requests compare to the merge base. The main branch compares to `o3/previous`,
  the last commit with a green pipeline, moved by the CI itself. Release branches build everything.
- **Budgets**: files, bytes, includes, reusable workflows, jobs and needs are checked against the
  platform's limits profile. When the generated CI would break a limit, o3 fails instead of
  writing it.

## Images

Every image implements the same contract: a dispatcher `o3 <phase>`, a shell library
(`o3_output`, `o3_version`, standard errors) and one script per phase in
`/usr/local/lib/o3/phases`. The generated CI only calls `o3 <phase>`, so moving from one tech
to another changes the image, never the YAML.

`o3-base` is `FROM scratch`: it holds the contract and no OS. Any image becomes an o3 image with

```dockerfile
COPY --from=o3hub/o3-base:1 / /
COPY my-phases/ /usr/local/lib/o3/phases/
```

as long as it has `sh`, `git` and the usual utilities (busybox is enough). On GitHub it also needs
glibc and libstdc++: jobs run inside the image, and GitHub runs its actions there with its own node.

| Image | Phases |
|---|---|
| `o3hub/o3-base:1` | contract only |
| `o3hub/java-maven:21` | version, lint, build, test, publish (maven) |
| `o3hub/ts-pnpm-node:22` | version, lint, build, test, publish (npm) |
| `o3hub/go:1.27` | version, lint, build, test, publish (generic) |
| `o3hub/terraform:1.9` | version, lint, plan, apply (per environment) |
| `o3hub/docker-buildx:27` | version, build, test, publish (docker) |

The catalogue images are built on [Wolfi](https://github.com/wolfi-dev) (`wolfi-base`): minimal,
and glibc. On GitHub, jobs run inside the image (`container:`), and GitHub's JavaScript actions
(checkout, cache, artifacts) run there too with a node built for glibc, so musl images (Alpine)
cannot be used.

## Repository

```
cli/          the Go CLI (official catalogue and limits profiles embedded)
images/       o3-base and the catalogue images
testdata/     a sample monorepo and the golden files of both backends
o3.yaml       o3 builds itself
```

`cd cli && go test ./...` runs every test. `go test ./internal/backend/... -update` accepts new
golden files.
