package backend

import "o3/internal/model"

// BranchRun says a job runs on pushes to a tracked branch, automatically or as a promotion.
type BranchRun struct {
	Branch model.Branch
	Manual bool
}

// Runs is where a job runs: merge/pull requests and/or tracked branches.
type Runs struct {
	MR       bool
	Branches []BranchRun
}

func (r Runs) Empty() bool { return !r.MR && len(r.Branches) == 0 }

// PhaseRuns applies the V1 trigger rules (decision Q22/Q44):
//   - merge requests: every phase except publish; per-environment phases only for the first
//     one of the lifecycle (the dry run: plan), on every environment;
//   - tracked branches: every phase; per-environment phases on the environments the branch
//     deploys to, the first one (plan) automatic, the following ones (apply) manual on promotions.
func PhaseRuns(p *model.Plan, m *model.Module, ph *model.Phase, env *model.Environment) Runs {
	var r Runs
	if !ph.PerEnvironment {
		r.MR = ph.Name != "publish"
		for _, b := range p.Branches {
			r.Branches = append(r.Branches, BranchRun{Branch: b})
		}
		return r
	}
	first := FirstPerEnv(m) == ph
	r.MR = first
	for _, b := range p.Branches {
		for _, er := range ApplyEnvs(p, b) {
			if er.Env.Name == env.Name {
				r.Branches = append(r.Branches, BranchRun{Branch: b, Manual: er.Manual && !first})
			}
		}
	}
	return r
}

// FirstPerEnv is the first per-environment phase of a module (its dry run), if any.
func FirstPerEnv(m *model.Module) *model.Phase {
	for _, ph := range m.Phases {
		if ph.PerEnvironment {
			return ph
		}
	}
	return nil
}
