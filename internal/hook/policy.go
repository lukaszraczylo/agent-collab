package hook

import (
	"fmt"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/leftover"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

// policy answers, for one checkout, which repository paths may change.
type policy struct {
	cfg  *config.Config
	base string
	// own is the live task of an agent/<id> branch.
	own *registry.Task
	// branchDeny is set on the base branch while tasks are live; it blocks every path.
	branchDeny string
	live       []registry.Task
}

func newPolicy(branch, base string, cfg *config.Config, tasks []registry.Task) policy {
	p := policy{cfg: cfg, base: base}
	for _, t := range tasks {
		if t.State.Live() {
			p.live = append(p.live, t)
		}
	}
	if id, ok := registry.IDFromBranch(branch); ok {
		for i := range p.live {
			if p.live[i].ID == id {
				p.own = &p.live[i]
			}
		}
	}
	if p.own == nil && branch == base && (len(p.live) > 0 || cfg.Strict) {
		p.branchDeny = p.baseDenial()
	}
	return p
}

func (p policy) baseDenial() string {
	if p.cfg.Strict {
		reason := fmt.Sprintf(
			"this repository runs in strict mode: the base checkout (%s) is integration-only; start work with `collab start <id> --scope <prefix>` and use the task worktree",
			p.base)
		if len(p.live) > 0 {
			reason += fmt.Sprintf(" (active tasks: %s)", strings.Join(p.liveIDs(), ", "))
		}
		return reason
	}
	return fmt.Sprintf(
		"the base checkout (%s) is integration-only while tasks are active (%s); use `collab start` and work in a task worktree",
		p.base, strings.Join(p.liveIDs(), ", "))
}

func (p policy) liveIDs() []string {
	ids := make([]string, len(p.live))
	for i, t := range p.live {
		ids[i] = t.ID
	}
	return ids
}

// judge returns why rel may not change, or "" when it may.
func (p policy) judge(rel string) string {
	switch {
	case p.branchDeny != "":
		return p.branchDeny
	case p.own != nil:
		return p.judgeOwn(rel)
	default:
		return p.judgeOther(rel)
	}
}

func (p policy) sharedOrGenerated(rel string) bool {
	return scope.Allowed(rel, p.cfg.Shared, p.cfg.GeneratedPaths())
}

func (p policy) judgeOwn(rel string) string {
	if p.sharedOrGenerated(rel) {
		return ""
	}
	if scope.Allowed(rel, p.own.Scope) {
		if holder := p.holderOf(rel, p.own.ID); holder != nil {
			return fmt.Sprintf("task %q also holds it (scope: %s); %s",
				holder.ID, strings.Join(holder.Scope, ", "), leftover.OverlapCause(rel, p.cfg.Shared, p.cfg.GeneratedPaths()))
		}
		return ""
	}
	reason := fmt.Sprintf("outside the scope of task %q (scope: %s)", p.own.ID, strings.Join(p.own.Scope, ", "))
	if holder := p.holderOf(rel, p.own.ID); holder != nil {
		reason += fmt.Sprintf("; task %q holds it (scope: %s)", holder.ID, strings.Join(holder.Scope, ", "))
	}
	return reason + fmt.Sprintf("; run `collab scope add %s <prefix>`, or leave the file to its holder", p.own.ID)
}

func (p policy) judgeOther(rel string) string {
	if p.sharedOrGenerated(rel) {
		return ""
	}
	if holder := p.holderOf(rel, ""); holder != nil {
		return fmt.Sprintf("in the scope of task %q (scope: %s)", holder.ID, strings.Join(holder.Scope, ", "))
	}
	return ""
}

// holderOf returns the first live task other than skipID whose scope covers rel in any letter case.
func (p policy) holderOf(rel, skipID string) *registry.Task {
	for i := range p.live {
		if p.live[i].ID != skipID && scope.AllowedFold(rel, p.live[i].Scope) {
			return &p.live[i]
		}
	}
	return nil
}
