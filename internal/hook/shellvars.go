package hook

import (
	"os"
	"regexp"
	"slices"
	"strings"
)

const homeVar = "HOME"

var varRef = regexp.MustCompile(`\$(\{[A-Za-z_]\w*\}|[A-Za-z_]\w*)`)

// shellVars holds the variables of a command line whose value the text alone decides.
type shellVars struct {
	values map[string]string
	// set marks the variables whose latest assignment has certainly run.
	set map[string]bool
	// seen marks the variables that the command line has assigned by now, run or not.
	seen map[string]bool
}

// literalVars returns each variable that one plain assignment command gives a literal value
// and that nothing else in the command line changes.
func literalVars(commands []shellCommand) map[string]string {
	values := map[string]string{}
	changed := map[string]int{}
	for _, command := range commands {
		words := command.words
		for i, word := range words {
			name, value, _ := strings.Cut(word, "=")
			switch {
			case isAssignment(word):
				changed[name]++
				if onlyAssignments(words) && !strings.Contains(value, "$") {
					values[name] = value
				}
			case i > 0 && slices.Contains([]string{"for", "read", "unset"}, words[0]):
				changed[word]++
			}
		}
	}
	for name := range values {
		if changed[name] > 1 {
			delete(values, name)
		}
	}
	return values
}

func onlyAssignments(words []string) bool {
	return !slices.ContainsFunc(words, func(w string) bool { return !isAssignment(w) })
}

func (v shellVars) assign(command shellCommand) {
	if !onlyAssignments(command.words) {
		return
	}
	for _, word := range command.words {
		name, _, _ := strings.Cut(word, "=")
		v.seen[name] = true
		v.set[name] = command.certain
	}
}

// expand replaces $name and ${name} where the value is known, and keeps every other one as written.
func (v shellVars) expand(word string) string {
	return varRef.ReplaceAllStringFunc(word, func(ref string) string {
		name := strings.Trim(ref, "${}")
		if value, ok := v.values[name]; ok && v.set[name] {
			return value
		}
		if name == homeVar && !v.seen[name] {
			if home, err := os.UserHomeDir(); err == nil {
				return home
			}
		}
		return ref
	})
}
