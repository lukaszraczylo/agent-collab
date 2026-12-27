package hook

import (
	"fmt"

	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

// protectedDenial returns why a task without --allow-protected may not change rel, or "".
func (p policy) protectedDenial(rel string) string {
	if p.own == nil || p.own.AllowProtected || !scope.AllowedFold(rel, p.cfg.ProtectedPaths()) {
		return ""
	}
	return fmt.Sprintf("protected path %s: needs coordinator approval: collab scope add %s --allow-protected", rel, p.own.ID)
}

// verdict returns why rel may not change, or "": protected paths first, then the scope rules.
func (p policy) verdict(rel string) string {
	if reason := p.protectedDenial(rel); reason != "" {
		return reason
	}
	return p.judge(rel)
}
