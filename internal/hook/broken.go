package hook

import (
	"errors"
	"fmt"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/config"
)

// EnvFailOpen set to "1" makes the hook commands allow a change when the base config is broken.
const EnvFailOpen = "COLLAB_HOOK_FAIL_OPEN"

// brokenConfigError means the base tip has a .collab.yaml that does not parse.
type brokenConfigError struct {
	err  error
	base string
	top  string
}

func (e *brokenConfigError) Error() string {
	return fmt.Sprintf("load config from %s: %v", e.base, e.err)
}

func (e *brokenConfigError) Unwrap() error { return e.err }

// loadError wraps a config load failure; a *config.ParseError becomes a brokenConfigError.
func loadError(top, base string, err error) error {
	var pe *config.ParseError
	if errors.As(err, &pe) {
		return &brokenConfigError{base: base, top: top, err: err}
	}
	return fmt.Errorf("load config from %s: %w", base, err)
}

func asBroken(err error) (*brokenConfigError, bool) {
	var be *brokenConfigError
	return be, errors.As(err, &be)
}

// decide denies action, unless every touched path is the config file, which the agent must be able to fix.
func (e *brokenConfigError) decide(action string, touched ...string) Decision {
	if len(touched) > 0 && onlyConfigFile(touched) {
		return allow()
	}
	d := deny(fmt.Sprintf(
		"%s denied: %s on %s does not parse, so scope rules cannot be checked: %v; "+
			"fix %s and commit it to %s (a change to only %s is allowed), "+
			"or set %s=1 to turn the checks off until it is fixed",
		action, config.FileName, e.base, e.err, config.FileName, e.base, config.FileName, EnvFailOpen))
	d.Broken = true
	return d
}

func onlyConfigFile(paths []string) bool {
	for _, p := range paths {
		if strings.TrimPrefix(p, "./") != config.FileName {
			return false
		}
	}
	return true
}

// withWarnings attaches the unknown-key warnings of the loaded config.
func (d Decision) withWarnings(p policy) Decision {
	if p.cfg != nil {
		d.Warnings = p.cfg.Warnings
	}
	return d
}
