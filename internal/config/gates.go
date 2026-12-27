package config

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

// ErrUnknownGate means a gate name that extra_gates does not define.
var ErrUnknownGate = errors.New("unknown extra gate")

// A name is a flag value and a status column, so it cannot hold spaces, commas or a leading dash.
var gateName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// GatePath requires the extra gate Gate for a task that changes a path under Paths.
type GatePath struct {
	Gate  string   `yaml:"gate"`
	Paths []string `yaml:"paths"`
}

// SelectGates returns the names of the extra gates that apply: the requested ones and the ones
// that gate_paths requires for the changed paths. The names are sorted and unique, so one set
// of gates always hashes to one green record.
func (c *Config) SelectGates(requested, changed []string) ([]string, error) {
	names := slices.Clone(requested)
	for _, n := range names {
		if _, ok := c.ExtraGates[n]; !ok {
			return nil, fmt.Errorf("%w %q: %s defines %s", ErrUnknownGate, n, FileName, c.definedGates())
		}
	}
	for _, r := range c.GatePaths {
		// Letter case is ignored: a rule must not be avoided on a case-insensitive file system.
		if slices.ContainsFunc(changed, func(p string) bool { return scope.AllowedFold(p, r.Paths) }) {
			names = append(names, r.Gate)
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// GatesFor returns the commands to run: gates, then the extra gates that SelectGates names.
func (c *Config) GatesFor(requested, changed []string) ([]string, error) {
	names, err := c.SelectGates(requested, changed)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(c.Gates)
	for _, n := range names {
		out = append(out, c.ExtraGates[n])
	}
	return out, nil
}

func (c *Config) definedGates() string {
	if len(c.ExtraGates) == 0 {
		return "no extra_gates"
	}
	return strings.Join(slices.Sorted(maps.Keys(c.ExtraGates)), ", ")
}

func (c *Config) validateExtraGates() error {
	for _, n := range slices.Sorted(maps.Keys(c.ExtraGates)) {
		if !gateName.MatchString(n) {
			return fmt.Errorf("parse %s: extra_gates: want a name such as bench, got %q", FileName, n)
		}
		if strings.TrimSpace(c.ExtraGates[n]) == "" {
			return fmt.Errorf("parse %s: extra_gates.%s: want a command", FileName, n)
		}
	}
	for i, r := range c.GatePaths {
		if _, ok := c.ExtraGates[r.Gate]; !ok {
			return fmt.Errorf("parse %s: gate_paths[%d].gate: %w %q", FileName, i, ErrUnknownGate, r.Gate)
		}
		if len(r.Paths) == 0 {
			return fmt.Errorf("parse %s: gate_paths[%d] needs at least one path", FileName, i)
		}
		if err := normalizeAll(fmt.Sprintf("gate_paths[%d].paths", i), r.Paths); err != nil {
			return err
		}
	}
	return nil
}
