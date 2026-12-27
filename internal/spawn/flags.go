// Package spawn opens a new Claude Code session in a terminal pane.
package spawn

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// ErrArgv means the flags of the caller cannot be copied from the output of ps.
var ErrArgv = errors.New("cannot copy the flags of this session")

// flagKind tells how Flags treats a flag and the tokens after it.
type flagKind int

const (
	kindUnknown  flagKind = iota // takes no value that Flags knows of
	kindSwitch                   // copied, no value
	kindWord                     // copied, one value without spaces
	kindPath                     // copied, one absolute path or inline JSON
	kindPaths                    // copied, one or more absolute paths
	kindSkip                     // not copied, one optional value without spaces
	kindFreeText                 // value can hold any text, so nothing after it is trusted
)

const (
	flagSettings = "--settings"
	nodeBinary   = "node"
)

var flagKinds = map[string]flagKind{
	"--dangerously-skip-permissions":       kindSwitch,
	"--allow-dangerously-skip-permissions": kindSwitch,
	"--permission-mode":                    kindWord,
	"--model":                              kindWord,
	"--effort":                             kindWord,
	flagSettings:                           kindPath,
	"--add-dir":                            kindPaths,
	"--resume":                             kindSkip,
	"-r":                                   kindSkip,
	"--session-id":                         kindSkip,
	"--system-prompt":                      kindFreeText,
	"--append-system-prompt":               kindFreeText,
	"--allowedTools":                       kindFreeText,
	"--allowed-tools":                      kindFreeText,
	"--disallowedTools":                    kindFreeText,
	"--disallowed-tools":                   kindFreeText,
	"--mcp-config":                         kindFreeText,
	"--agents":                             kindFreeText,
}

// Flags returns the flags of a claude command line that a spawned session gets. argv comes from
// ps split at spaces, so parsing stops at the first token that can be prompt text: a prompt
// that names a flag must not turn it on.
func Flags(argv []string) ([]string, error) {
	var out []string
	for i := programLen(argv); i < len(argv); i++ {
		name, value, joined := strings.Cut(argv[i], "=")
		if !strings.HasPrefix(name, "-") || name == "--" {
			break
		}
		var values []string
		kind := flagKinds[name]
		if kind == kindFreeText {
			break
		}
		if !joined && kind != kindUnknown && kind != kindSwitch {
			for i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "-") {
				i++
				values = append(values, argv[i])
				if kind != kindPaths {
					break
				}
			}
		}
		if joined {
			values = []string{value}
		}
		switch kind {
		case kindSwitch:
			out = append(out, argv[i])
		case kindWord, kindPath, kindPaths:
			if len(values) == 0 {
				continue
			}
			if err := checkValues(name, kind, values, argv[i+1:]); err != nil {
				return nil, err
			}
			if joined {
				out = append(out, argv[i])
			} else {
				out = append(append(out, name), values...)
			}
		case kindUnknown, kindSkip, kindFreeText:
		}
	}
	return out, nil
}

// programLen counts the tokens that name the program.
func programLen(argv []string) int {
	if len(argv) > 1 && filepath.Base(argv[0]) == nodeBinary {
		return 2
	}
	return 1
}

// checkValues rejects a path value that ps can have split at a space, or that depends on the
// directory of the caller.
func checkValues(name string, kind flagKind, values, rest []string) error {
	if kind == kindWord {
		return nil
	}
	for _, v := range values {
		inline := name == flagSettings && strings.HasPrefix(v, "{") && strings.HasSuffix(v, "}")
		if !inline && !filepath.IsAbs(v) {
			return fmt.Errorf("%w: %s needs absolute paths without spaces", ErrArgv, name)
		}
	}
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		return fmt.Errorf("%w: the value of %s can hold a space, which ps does not show", ErrArgv, name)
	}
	return nil
}
