package hook

import (
	"regexp"
	"slices"
	"strings"
)

const (
	heredocOp     = "<<"
	heredocStrip  = '-'
	hereStringEnd = '<'
	// literalTilde names a file called `~`.
	literalTilde = "./~"
)

var fdPrefix = regexp.MustCompile(`^([0-9]+|\{[A-Za-z_]\w*\})$`)

// The constructs that lexer.nest tracks.
const (
	subshell  = '('
	backquote = '`'
	parameter = '{'
)

// joint is what stands between the previous command and the next one.
type joint int

const (
	// jointList is the start of the line, `;`, a newline or `&`: the next command runs.
	jointList joint = iota
	jointAnd
	jointOr
	jointPipe
	// jointWord is `)` or a closing backquote: the next words can belong to the command before.
	jointWord
)

// compoundWords open or continue a construct that can skip or isolate the commands in it.
var compoundWords = []string{
	"{", "}", "if", "then", "elif", "else", "fi", "for", "while", "until", "do", "done",
	"case", "esac", "select", "function", "coproc",
}

type shellCommand struct {
	words []string
	// groups identifies the open subshells and substitutions, outermost first.
	groups []int
	// certain is true when the command line shows that the command runs in the current shell.
	certain bool
	// runs is certain within the innermost group.
	runs bool
	// chained is true when the command runs only if the one before it did, or is part of it.
	chained bool
	// afterOr is true when `||` stands before the command, which the shell can then skip and go on.
	afterOr bool
	// redirected is true when the command has a redirection, which can fail and stop it.
	redirected bool
}

// shellCommands splits a shell command line into simple commands.
// It honours quotes, backslashes, comments and heredocs, drops redirections with their targets, and expands
// nothing. It is a guard-rail parser, not a shell.
func shellCommands(src string) []shellCommand {
	l := &lexer{src: []rune(src)}
	for l.pos < len(l.src) {
		l.step()
	}
	l.endCommand()
	return l.commands
}

// Commands returns the words of each command of a shell script, from its program name on.
// Comments, quoted text and heredoc bodies are not commands.
func Commands(script string) [][]string {
	var out [][]string
	for _, c := range shellCommands(script) {
		if words := commandWords(c.words); len(words) > 0 {
			out = append(out, words)
		}
	}
	return out
}

type lexer struct {
	word     strings.Builder
	src      []rune
	words    []string
	commands []shellCommand
	heredocs []heredoc
	nest     []rune
	groups   []int
	opened   int
	pos      int
	// list is the index of the first command of the current and-or list.
	list int
	// arithmetic is the position where the open `((` ends; before it `<<` is a shift.
	arithmetic int
	before     joint
	inWord     bool
	compound   bool
	// escaped is true when a quote or a backslash wrote a part of the current word.
	escaped bool
	// redirected is true when the current command has a redirection.
	redirected bool
	// target is true when the next word is the target of a redirection.
	target bool
}

type heredoc struct {
	end   string
	strip bool
}

func (l *lexer) endWord() {
	if l.inWord && l.target {
		l.word.Reset()
		l.inWord, l.escaped, l.target = false, false, false
	}
	if l.inWord {
		word := l.word.String()
		// The shell keeps a quoted tilde as written, so it must not read as the home directory.
		if l.escaped && word == homeTilde {
			word = literalTilde
		}
		l.words = append(l.words, word)
		l.word.Reset()
		l.inWord, l.escaped = false, false
	}
}

// endCommand reports whether there were words to end.
func (l *lexer) endCommand() bool {
	l.endWord()
	redirected := l.redirected
	l.redirected, l.target = false, false
	if len(l.words) == 0 {
		return false
	}
	l.compound = l.compound || opensCompound(l.words)
	runs := !l.compound && l.before == jointList
	l.commands = append(l.commands, shellCommand{
		words:      l.words,
		groups:     slices.Clone(l.groups),
		certain:    runs && len(l.nest) == 0,
		runs:       runs,
		chained:    l.before == jointAnd || l.before == jointWord,
		afterOr:    l.before == jointOr,
		redirected: redirected,
	})
	l.words = nil
	return true
}

func opensCompound(words []string) bool {
	for _, w := range words {
		if w != "!" && w != "time" && w != "-p" {
			return slices.Contains(compoundWords, w)
		}
	}
	return false
}

// endList starts a new and-or list. Inside parentheses the outer list goes on.
func (l *lexer) endList() {
	// Inside `${...}` a separator is text, so what follows is not a command of its own.
	if l.top() == parameter {
		l.before = jointWord
		return
	}
	l.before = jointList
	if len(l.nest) == 0 {
		l.list = len(l.commands)
	}
}

// doubt withdraws certainty from the commands from index i on.
func (l *lexer) doubt(i int) {
	for ; i < len(l.commands); i++ {
		l.commands[i].certain = false
		l.commands[i].runs = false
	}
}

func (l *lexer) top() rune {
	if len(l.nest) == 0 {
		return 0
	}
	return l.nest[len(l.nest)-1]
}

// open starts a subshell or a substitution.
func (l *lexer) open(r rune) {
	l.nest = append(l.nest, r)
	l.opened++
	l.groups = append(l.groups, l.opened)
}

// closeFrom ends the construct at nest index i and every construct inside it.
func (l *lexer) closeFrom(i int) {
	for _, r := range l.nest[i:] {
		if r != parameter {
			l.groups = l.groups[:len(l.groups)-1]
		}
	}
	l.nest = l.nest[:i]
}

func (l *lexer) next(r rune) bool { return l.pos < len(l.src) && l.src[l.pos] == r }

func (l *lexer) put(r rune) {
	l.word.WriteRune(r)
	l.inWord = true
}

func (l *lexer) step() {
	r := l.src[l.pos]
	l.pos++
	switch r {
	case '\\':
		if l.pos < len(l.src) {
			if l.src[l.pos] != '\n' { // backslash-newline is a line continuation
				l.put(l.src[l.pos])
				l.escaped = true
			}
			l.pos++
		}
	case '\'', '"':
		l.quoted(r)
	case ' ', '\t':
		l.endWord()
	case '\n':
		// A line that ends in an operator goes on in the next line.
		// A redirection alone is a command too.
		redirected := l.redirected
		if l.endCommand() || redirected || (l.before != jointAnd && l.before != jointOr && l.before != jointPipe) {
			l.endList()
		}
		l.skipHeredocs()
	case ';':
		l.endCommand()
		l.endList()
	case '&':
		l.ampersand()
	case '|':
		l.bar()
	case '(':
		// The first command inside keeps the operator before the parenthesis.
		l.endCommand()
		l.open(subshell)
		if l.next('(') {
			l.arithmetic = max(l.arithmetic, arithmeticEnd(l.src, l.pos+1))
		}
	case ')':
		l.endCommand()
		if l.top() == subshell {
			l.closeFrom(len(l.nest) - 1)
		}
		l.before = jointWord
	case '`':
		l.backquoted()
	case '$':
		l.dollar()
	case '}':
		l.closeBrace()
	case '#':
		l.hash()
	case '<':
		l.less()
	case '>':
		l.greater()
	default:
		l.put(r)
	}
}

func (l *lexer) closeBrace() {
	l.put('}')
	if l.top() == parameter {
		l.closeFrom(len(l.nest) - 1)
	}
}

// text reports a position where '<' and '>' are no redirection operators.
func (l *lexer) text() bool { return l.top() == parameter || l.pos <= l.arithmetic }

// less runs after one '<'.
func (l *lexer) less() {
	if l.text() {
		l.put('<')
		return
	}
	l.operator()
	if l.heredocStart() {
		return
	}
	if l.next('&') || l.next('>') {
		l.pos++
	}
	l.expectTarget()
}

// greater runs after one '>'.
func (l *lexer) greater() {
	if l.text() {
		l.put('>')
		return
	}
	l.operator()
	if l.next('>') || l.next('&') || l.next('|') {
		l.pos++
	}
	l.expectTarget()
}

// bothOutputs runs after the '&' of `&>` and `&>>`. A number before it is an argument.
func (l *lexer) bothOutputs() {
	l.endWord()
	l.redirected = true
	l.pos++
	if l.next('>') {
		l.pos++
	}
	l.expectTarget()
}

// operator ends the word before '<' or '>'. A `2` or `{fd}` that touches the operator is part of it.
func (l *lexer) operator() {
	if l.inWord && !l.escaped && fdPrefix.MatchString(l.word.String()) {
		l.word.Reset()
		l.inWord = false
	}
	l.endWord()
	l.redirected = true
}

// expectTarget drops the next word. `<(` and `>(` start a process substitution, whose commands stay.
func (l *lexer) expectTarget() { l.target = !l.next(subshell) }

// arithmeticEnd returns the position of the `))` that closes the `((` before start. It returns 0 when
// the text can be two subshells, or holds a quote, a comment or a command substitution.
func arithmeticEnd(src []rune, start int) int {
	depth := 0
	for i := start; i < len(src); i++ {
		switch src[i] {
		case '\'', '"', '`', '\\':
			return 0
		case '#':
			if i == start || strings.ContainsRune(" \t\n", src[i-1]) {
				return 0
			}
		case '(':
			if i > start && src[i-1] == '$' && (i+1 >= len(src) || src[i+1] != '(') {
				return 0
			}
			depth++
		case ')':
			if depth > 0 {
				depth--
			} else if i+1 < len(src) && src[i+1] == ')' {
				return i
			} else {
				return 0
			}
		}
	}
	return 0
}

// hash runs after one '#'.
func (l *lexer) hash() {
	if l.inWord || l.top() == parameter {
		l.put('#')
		return
	}
	l.skipComment()
}

// ampersand runs after one '&'.
func (l *lexer) ampersand() {
	if l.next('>') && l.top() != parameter {
		l.bothOutputs()
		return
	}
	ended := l.endCommand()
	switch {
	case l.next('&'):
		l.pos++
		l.before = jointAnd
	case !ended && l.before == jointPipe: // `|&`
	default:
		// `&` runs the whole list before it in a subshell.
		if l.compound {
			l.list = 0
		}
		l.doubt(l.list)
		l.endList()
	}
}

// bar runs after one '|'.
func (l *lexer) bar() {
	ended := l.endCommand()
	switch {
	case l.next('|'):
		l.pos++
		l.before = jointOr
	default:
		if ended {
			l.doubt(len(l.commands) - 1)
		}
		l.before = jointPipe
	}
}

func (l *lexer) backquoted() {
	if i := slices.Index(l.nest, backquote); i >= 0 {
		l.endCommand()
		l.closeFrom(i)
		l.before = jointWord
		return
	}
	// The substitution can be part of the command that it cuts.
	if l.endCommand() {
		l.doubt(len(l.commands) - 1)
	}
	l.open(backquote)
}

// dollar runs after one '$'. It opens `${`, where '#' starts no comment.
func (l *lexer) dollar() {
	l.put('$')
	switch {
	case l.next(parameter):
		l.put(parameter)
		l.pos++
		l.nest = append(l.nest, parameter)
	case l.next('$'):
		l.put('$')
		l.pos++
	}
}

// skipComment drops the rest of the line. Inside backquotes the comment ends at the closing one.
func (l *lexer) skipComment() {
	quoted := slices.Contains(l.nest, backquote)
	for l.pos < len(l.src) && l.src[l.pos] != '\n' {
		if quoted && l.src[l.pos] == backquote {
			return
		}
		if quoted && l.src[l.pos] == '\\' && l.pos+1 < len(l.src) && l.src[l.pos+1] != '\n' {
			l.pos++
		}
		l.pos++
	}
}

// quoted consumes up to the closing quote. An unterminated quote swallows the rest of the input.
func (l *lexer) quoted(quote rune) {
	l.inWord, l.escaped = true, true
	for l.pos < len(l.src) {
		r := l.src[l.pos]
		l.pos++
		if r == quote {
			return
		}
		if r == '\\' && quote == '"' && l.pos < len(l.src) {
			r = l.src[l.pos]
			l.pos++
			if r == '\n' {
				continue
			}
		}
		l.word.WriteRune(r)
	}
}

// heredocStart runs after one '<'. It records the delimiter of `<<word` or `<<-word`; `<<<` is a here-string.
func (l *lexer) heredocStart() bool {
	if l.pos >= len(l.src) || l.src[l.pos] != '<' {
		return false
	}
	l.pos++
	if l.pos < len(l.src) && l.src[l.pos] == hereStringEnd {
		l.pos++
		return false
	}
	doc := heredoc{}
	if l.pos < len(l.src) && l.src[l.pos] == heredocStrip {
		doc.strip = true
		l.pos++
	}
	for l.pos < len(l.src) && (l.src[l.pos] == ' ' || l.src[l.pos] == '\t') {
		l.pos++
	}
	start := l.pos
	for l.pos < len(l.src) && !strings.ContainsRune(" \t\n;&|()<>", l.src[l.pos]) {
		l.pos++
	}
	doc.end = strings.NewReplacer(`'`, "", `"`, "", `\`, "").Replace(string(l.src[start:l.pos]))
	if doc.end != "" {
		l.heredocs = append(l.heredocs, doc)
	}
	return true
}

// skipHeredocs runs after a newline and drops the body of each pending heredoc.
func (l *lexer) skipHeredocs() {
	for _, doc := range l.heredocs {
		for l.pos < len(l.src) {
			end := l.pos
			for end < len(l.src) && l.src[end] != '\n' {
				end++
			}
			line := string(l.src[l.pos:end])
			l.pos = min(end+1, len(l.src))
			if doc.strip {
				line = strings.TrimLeft(line, "\t")
			}
			if line == doc.end {
				break
			}
		}
	}
	l.heredocs = nil
}
