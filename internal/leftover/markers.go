package leftover

import (
	"context"
	"fmt"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/diffx"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
)

// MarkersName is the Check.Name of the conflict-marker check.
const MarkersName = "conflict-markers"

var markerPrefixes = []string{"<<<<<<< ", ">>>>>>> "}

type markers struct {
	git gitx.Runner
}

// Markers returns the check that rejects conflict markers the task added.
func Markers(git gitx.Runner) check.Check {
	return markers{git: git}
}

// Name implements check.Check.
func (markers) Name() string { return MarkersName }

// Run implements check.Check. It reports the first added marker line of each file.
func (m markers) Run(ctx context.Context, in check.Input) ([]check.Finding, error) {
	files, err := diffx.Diff(ctx, m.git, in.Dir, in.BaseTip, in.Head)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", MarkersName, err)
	}
	var findings []check.Finding
	for _, f := range files {
		if f.Binary || f.Deleted {
			continue
		}
		if line, marker, ok := firstMarker(f); ok {
			findings = append(findings, check.Finding{
				Check:  MarkersName,
				Path:   f.Path,
				Line:   line,
				Detail: fmt.Sprintf("added conflict marker %q", strings.TrimSpace(marker)),
			})
		}
	}
	return findings, nil
}

func firstMarker(f diffx.File) (line int, marker string, ok bool) {
	for _, h := range f.Hunks {
		for i, text := range h.Added {
			for _, p := range markerPrefixes {
				if strings.HasPrefix(text, p) {
					return h.NewStart + i, p, true
				}
			}
		}
	}
	return 0, "", false
}
