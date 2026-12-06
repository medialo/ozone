// Package descriptor loads and validates o3.yaml, the single source of truth of a monorepo.
package descriptor

// Descriptor is the root of o3.yaml.
type Descriptor struct {
	Project       Project                 `yaml:"project"`
	Targets       []string                `yaml:"targets"`
	Catalogs      []string                `yaml:"catalogs"`
	Branches      map[string]Branch       `yaml:"branches"`
	Environments  []Environment           `yaml:"environments"`
	SecretSources map[string]SecretSource `yaml:"secretSources"`
	Registries    map[string]Registry     `yaml:"registries"`
	Env           EnvBlock                `yaml:"env"`
	Policies      Policies                `yaml:"policies"`
	Modules       map[string]Module       `yaml:"modules"`

	// Lines maps a YAML path (e.g. "modules.api.path") to its line in the source file.
	Lines map[string]int `yaml:"-"`
	File  string         `yaml:"-"`
}

type Project struct {
	Name string `yaml:"name"`
	// MainBranch is tracked by the o3/previous pointer. Defaults to "main".
	MainBranch string `yaml:"mainBranch"`
	// Watch lists root files whose change makes every module affected.
	Watch []string `yaml:"watch"`
}

// Branch is a tracked branch: pushes to it run the full pipeline (publish, deploy).
type Branch struct {
	Versioning string   `yaml:"versioning"` // suffix (default) | strict
	Deploy     []string `yaml:"deploy"`     // environments applied automatically
}

type Environment struct {
	Name     string `yaml:"name"`
	Approval bool   `yaml:"approval"`
}

type SecretSource struct {
	Type   string            `yaml:"type"` // native | vault | aws-secrets-manager | gcp-secret-manager | azure-key-vault
	Params map[string]string `yaml:",inline"`
}

type Registry struct {
	Type string            `yaml:"type"` // docker | npm | maven | pypi | generic (a protocol, not a product)
	URL  string            `yaml:"url"`
	Auth map[string]string `yaml:"auth"`
}

type EnvBlock struct {
	Project      map[string]string            `yaml:"project"`
	Environments map[string]map[string]string `yaml:"environments"`
}

type Policies struct {
	RequiredPhases        []string `yaml:"requiredPhases"`
	AllowedRegistries     []string `yaml:"allowedRegistries"`
	ProtectedEnvironments []string `yaml:"protectedEnvironments"`
}

// Tech is matched exactly, field by field, against catalogue entries.
type Tech struct {
	Lang    string `yaml:"lang"`
	Tool    string `yaml:"tool"`
	Runtime string `yaml:"runtime"`
	Version string `yaml:"version"`
}

type Module struct {
	Path         string            `yaml:"path"`
	Tech         Tech              `yaml:"tech"`
	Image        string            `yaml:"image"` // forces the image of the resolved profile
	Watch        []string          `yaml:"watch"`
	DependsOn    []string          `yaml:"dependsOn"`
	Version      VersionSpec       `yaml:"version"`
	Env          map[string]string `yaml:"env"`
	Add          []Phase           `yaml:"add"`      // extra phases, positioned with After
	Skip         []string          `yaml:"skip"`     // inherited phases to drop
	Override     []Phase           `yaml:"override"` // inherited phases redefined by name
	Consumes     []Consume         `yaml:"consumes"`
	Containerize *Containerize     `yaml:"containerize"`
	Publish      Publish           `yaml:"publish"`
	Pull         Pull              `yaml:"pull"`
	Bootstrap    *Bootstrap        `yaml:"bootstrap"` // docker modules: built by the bootstrap run
}

// Bootstrap puts a docker module in the bootstrap run: a manual run that builds and pushes the
// image with docker alone, for images the CI's own jobs run on (they cannot build themselves
// the first time).
type Bootstrap struct {
	Tags []string `yaml:"tags"` // tags pushed, the ones the jobs reference (e.g. "1" for o3-base:1)
}

type VersionSpec struct {
	From string `yaml:"from"` // inherit the exact version of another module
	Mode string `yaml:"mode"` // suffix | strict; overrides the branch setting
}

// Phase is one job of a module's lifecycle. It is shared by catalogue entries and modules.
type Phase struct {
	Name           string   `yaml:"name"`
	After          string   `yaml:"after"` // only meaningful in Module.Add
	Image          string   `yaml:"image"`
	Steps          []Step   `yaml:"steps"` // default: a single `o3 <name>` step
	Produces       []string `yaml:"produces"`
	Outputs        []string `yaml:"outputs"` // keys the phase writes to $O3_OUTPUT
	PerEnvironment bool     `yaml:"perEnvironment"`
}

type Step struct {
	Name string `yaml:"name"`
	Run  string `yaml:"run"`
}

type Consume struct {
	From  string   `yaml:"from"`
	Phase string   `yaml:"phase"`
	Files []string `yaml:"files"`
}

type Containerize struct {
	Dockerfile string  `yaml:"dockerfile"` // empty: template from the tech's catalogue entry
	Publish    Publish `yaml:"publish"`
}

type Publish struct {
	To []string `yaml:"to"`
}

type Pull struct {
	From []string `yaml:"from"`
}
