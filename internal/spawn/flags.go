// Package spawn opens a new Claude Code session in a terminal pane.
package spawn

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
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

// restrictions narrow what a session can do. A copy without one, with the bypass flag, would
// give the new session more than the caller has.
var restrictions = []string{
	"--disallowedTools", "--disallowed-tools", "--tools", "--restricted", "--safe-mode", "--bare",
	"--strict-mcp-config", "--setting-sources", "--max-budget-usd",
}

// narrowing are copied flags that can restrict, so parsing must reach each of them.
var narrowing = []string{"--permission-mode", flagSettings}

// credentials must not reach the command line of a new session.
var credentials = []string{
	"CLAUDE_CODE_MESSAGING_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
}

// knownFlags are the flags of claude that can follow a path value. Any other token with a
// leading "-" can be the rest of a path with a space.
var knownFlags = strings.Fields(`
	-- -c -d -h -n -p -r -v -w --add-dir --agent --agents --all --allow-account-switch
	--allow-dangerously-skip-permissions --allowed-tools --allowedTools --append-system-prompt
	--autocompact --ax-screen-reader --background --bare --betas --bg --brief --chrome --cloud
	--continue --dangerously-skip-permissions --debug --debug-file --desktop
	--disable-slash-commands --disallowed-tools --disallowedTools --effort --environment
	--exclude-dynamic-system-prompt-sections --fallback-model --file --fork-session
	--forward-subagent-text --from-pr --help --ide --include-hook-events
	--include-partial-messages --input-format --json-schema --max-budget-usd --mcp-config --model
	--name --no-chrome --no-session-persistence --output-format --permission-mode
	--permission-prompt-tool --permission-prompts --plugin-dir --plugin-url --print
	--prompt-suggestions --remote-control --remote-control-session-name-prefix
	--replay-user-messages --restricted --resume --safe-mode --session-id --setting-sources
	--settings --strict-mcp-config --system-prompt --system-prompt-snapshot --teleport --tmux
	--tools --verbose --version --worktree`)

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
// that names a flag must not turn it on. A restriction anywhere refuses the copy.
func Flags(argv []string) ([]string, error) {
	start := min(programLen(argv), len(argv))
	if name, ok := firstNamed(argv[start:], restrictions); ok {
		return nil, fmt.Errorf("%w: a new session would not keep %s", ErrArgv, name)
	}
	var out []string
	i := start
	for ; i < len(argv); i++ {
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
	if name, ok := firstNamed(argv[min(i, len(argv)):], narrowing); ok {
		return nil, fmt.Errorf("%w: %s follows text that can be a prompt, so it cannot be read", ErrArgv, name)
	}
	return out, nil
}

// firstNamed returns the first of names that a token of argv sets.
func firstNamed(argv, names []string) (string, bool) {
	for _, a := range argv {
		if name, _, _ := strings.Cut(a, "="); slices.Contains(names, name) {
			return name, true
		}
	}
	return "", false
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
		if inline {
			if err := checkSettings(v); err != nil {
				return err
			}
			continue
		}
		if !filepath.IsAbs(v) {
			return fmt.Errorf("%w: %s needs absolute paths without spaces", ErrArgv, name)
		}
	}
	if len(rest) == 0 {
		return nil
	}
	if next, _, _ := strings.Cut(rest[0], "="); !slices.Contains(knownFlags, next) {
		return fmt.Errorf("%w: the value of %s can hold a space, which ps does not show", ErrArgv, name)
	}
	return nil
}

// checkSettings rejects inline settings that name a credential. It reads each decoded string,
// so an escape or a repeated key hides nothing. The error never quotes the value.
func checkSettings(value string) error {
	if !json.Valid([]byte(value)) {
		return fmt.Errorf("%w: the inline %s is not valid JSON", ErrArgv, flagSettings)
	}
	dec := json.NewDecoder(strings.NewReader(value))
	dec.UseNumber()
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: the inline %s cannot be read", ErrArgv, flagSettings)
		}
		s, ok := tok.(string)
		if !ok {
			continue
		}
		for _, name := range credentials {
			if strings.Contains(s, name) {
				return fmt.Errorf("%w: the inline %s names the credential %s", ErrArgv, flagSettings, name)
			}
		}
	}
}
