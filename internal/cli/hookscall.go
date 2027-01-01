package cli

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/hook"
)

const collabProgram = "collab"

// collabCalls returns the arguments of each collab command that the script runs.
func collabCalls(script string) [][]string {
	var calls [][]string
	wrappers := []string{"env", "nice", "nohup", "sudo", "timeout", "gtimeout"}
	for _, words := range hook.Commands(script) {
		if slices.Contains(wrappers, filepath.Base(words[0])) {
			i := slices.IndexFunc(words, func(w string) bool { return filepath.Base(w) == collabProgram })
			words = words[max(i, 0):]
		}
		if filepath.Base(words[0]) != collabProgram {
			continue
		}
		args := slices.Clone(words[1:])
		for i, arg := range args {
			// A redirection can stick to the argument before it.
			if j := strings.IndexAny(arg, "<>"); j >= 0 {
				args[i] = arg[:j]
			}
		}
		calls = append(calls, args)
	}
	return calls
}
