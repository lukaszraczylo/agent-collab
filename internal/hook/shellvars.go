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
			if isAssignment(word) {
				name, value, appends := assigned(word)
				changed[name]++
				if !appends && !command.redirected && onlyAssignments(words) && !strings.Contains(value, "$") {
					values[name] = value
				}
				continue
			}
			// commandWords finds the builtin after a keyword or an assignment, as in `while IFS= read`.
			if program := commandWords(words); i > 0 && len(program) > 0 &&
				slices.Contains([]string{"for", "read", "unset"}, program[0]) {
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

// assigned splits an assignment word. appends is true for `name+=value`.
func assigned(word string) (name, value string, appends bool) {
	name, value, _ = strings.Cut(word, "=")
	name, appends = strings.CutSuffix(name, "+")
	return name, value, appends
}

func onlyAssignments(words []string) bool {
	return !slices.ContainsFunc(words, func(w string) bool { return !isAssignment(w) })
}

func (v shellVars) assign(command shellCommand) {
	// A redirection can fail, and then the assignment does not happen.
	if command.redirected || !onlyAssignments(command.words) {
		return
	}
	for _, word := range command.words {
		name, _, _ := assigned(word)
		v.seen[name] = true
		v.set[name] = command.certain
	}
}

// expand replaces $name and ${name} where the value is known, and keeps every other one as written.
func (v shellVars) expand(word string) string {
	expanded := varRef.ReplaceAllStringFunc(word, func(ref string) string {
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
	// The shell does not expand a tilde that comes from a variable.
	if expanded == homeTilde && word != homeTilde {
		return literalTilde
	}
	return expanded
}
