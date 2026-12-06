// Package limits holds the documented platform limits that generated CI must respect.
// Sources (checked 2026-12):
//   - https://docs.gitlab.com/administration/cicd/limits/
//   - https://docs.gitlab.com/user/gitlab_com/
//   - https://docs.github.com/en/actions/reference/limits
//   - https://docs.github.com/en/actions/reference/workflows-and-actions/reusing-workflow-configurations
//
// A zero value means "no documented limit".
package limits

import (
	"fmt"
	"sort"
)

type Profile struct {
	Name                 string `yaml:"-"`
	MaxFileBytes         int    `yaml:"maxFileBytes"`
	MaxIncludes          int    `yaml:"maxIncludes"`          // GitLab include files, nested ones included
	MaxReusableWorkflows int    `yaml:"maxReusableWorkflows"` // GitHub unique reusable workflows per caller tree
	MaxJobs              int    `yaml:"maxJobs"`              // jobs created in one pipeline
	MaxNeeds             int    `yaml:"maxNeeds"`             // needs per job
	MaxDotenvVars        int    `yaml:"maxDotenvVars"`        // GitLab dotenv report variables
}

var profiles = map[string]Profile{
	"github.com": {MaxFileBytes: 500 * 1024, MaxReusableWorkflows: 50},

	"gitlab.com-free":     {MaxFileBytes: 2 << 20, MaxIncludes: 150, MaxJobs: 500, MaxNeeds: 50, MaxDotenvVars: 50},
	"gitlab.com-premium":  {MaxFileBytes: 2 << 20, MaxIncludes: 150, MaxJobs: 1500, MaxNeeds: 50, MaxDotenvVars: 100},
	"gitlab.com-ultimate": {MaxFileBytes: 2 << 20, MaxIncludes: 150, MaxJobs: 2000, MaxNeeds: 50, MaxDotenvVars: 150},
	// Self-managed defaults: jobs unlimited unless the admin sets a value, dotenv 20 vars.
	"gitlab-self-managed-default": {MaxFileBytes: 2 << 20, MaxIncludes: 150, MaxJobs: 0, MaxNeeds: 50, MaxDotenvVars: 20},
}

// Default profile per target: the strictest known values for that platform.
var defaults = map[string]string{
	"github": "github.com",
	"gitlab": "gitlab-strictest",
}

func init() {
	// gitlab-strictest = field-wise minimum of every gitlab profile (0 = unlimited is the loosest).
	var s Profile
	for name, p := range profiles {
		if len(name) >= 6 && name[:6] == "gitlab" {
			s = strictest(s, p)
		}
	}
	profiles["gitlab-strictest"] = s
}

func strictest(a, b Profile) Profile {
	m := func(x, y int) int {
		switch {
		case x == 0:
			return y
		case y == 0:
			return x
		default:
			return min(x, y)
		}
	}
	return Profile{
		MaxFileBytes:         m(a.MaxFileBytes, b.MaxFileBytes),
		MaxIncludes:          m(a.MaxIncludes, b.MaxIncludes),
		MaxReusableWorkflows: m(a.MaxReusableWorkflows, b.MaxReusableWorkflows),
		MaxJobs:              m(a.MaxJobs, b.MaxJobs),
		MaxNeeds:             m(a.MaxNeeds, b.MaxNeeds),
		MaxDotenvVars:        m(a.MaxDotenvVars, b.MaxDotenvVars),
	}
}

// Overrides replaces individual values of a profile (nil = keep).
type Overrides struct {
	MaxFileBytes         *int `yaml:"maxFileBytes"`
	MaxIncludes          *int `yaml:"maxIncludes"`
	MaxReusableWorkflows *int `yaml:"maxReusableWorkflows"`
	MaxJobs              *int `yaml:"maxJobs"`
	MaxNeeds             *int `yaml:"maxNeeds"`
	MaxDotenvVars        *int `yaml:"maxDotenvVars"`
}

// For returns the profile for a target: the named one, or the target's strictest default.
func For(target, name string, o Overrides) (Profile, error) {
	if name == "" {
		name = defaults[target]
	}
	p, ok := profiles[name]
	if !ok {
		return Profile{}, fmt.Errorf("unknown limits profile %q (known: %v)", name, Names())
	}
	p.Name = name
	set := func(dst *int, v *int) {
		if v != nil {
			*dst = *v
		}
	}
	set(&p.MaxFileBytes, o.MaxFileBytes)
	set(&p.MaxIncludes, o.MaxIncludes)
	set(&p.MaxReusableWorkflows, o.MaxReusableWorkflows)
	set(&p.MaxJobs, o.MaxJobs)
	set(&p.MaxNeeds, o.MaxNeeds)
	set(&p.MaxDotenvVars, o.MaxDotenvVars)
	return p, nil
}

func Names() []string {
	var n []string
	for k := range profiles {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}
