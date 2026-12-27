package queue

import (
	"context"
	"fmt"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/diffx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

// holdProtected finds the protected paths that the task changes. Without approval the task is
// held: it stays queued, no gate runs and the run goes on. With approval the paths go to the
// landing record.
func (l *lander) holdProtected(ctx context.Context, wt string, t registry.Task, cfg *config.Config, baseTip, head string) (*verdict, error) {
	names, err := diffx.Names(ctx, l.o.Git, wt, baseTip, head)
	if err != nil {
		return nil, err
	}
	protected := cfg.ProtectedPaths()
	var touched []string
	for _, p := range names {
		if scope.AllowedFold(p, protected) {
			touched = append(touched, p)
		}
	}
	switch {
	case len(touched) == 0:
		return nil, nil
	case t.AllowProtected:
		l.protected = touched
		return nil, nil
	}
	list := strings.Join(touched, pathSep)
	return &verdict{
		state: registry.StateQueued, event: EventProtectedHeld,
		detail: fmt.Sprintf(heldFormat, list, t.ID),
		fields: map[string]string{FieldPaths: list},
	}, nil
}
