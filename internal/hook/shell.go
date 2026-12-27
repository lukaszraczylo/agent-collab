package hook

import "strings"

const (
	heredocOp     = "<<"
	heredocStrip  = '-'
	hereStringEnd = '<'
)

// shellCommands splits a shell command line into simple commands, each a list of words.
// It honours quotes, backslashes, comments and heredocs, and expands nothing. It is a guard-rail parser, not a shell.
func shellCommands(src string) [][]string {
	l := &lexer{src: []rune(src)}
	for l.pos < len(l.src) {
		l.step()
	}
	l.endCommand()
	return l.commands
}

type lexer struct {
	word     strings.Builder
	src      []rune
	words    []string
	commands [][]string
	heredocs []heredoc
	pos      int
	inWord   bool
}

type heredoc struct {
	end   string
	strip bool
}

func (l *lexer) endWord() {
	if l.inWord {
		l.words = append(l.words, l.word.String())
		l.word.Reset()
		l.inWord = false
	}
}

func (l *lexer) endCommand() {
	l.endWord()
	if len(l.words) > 0 {
		l.commands = append(l.commands, l.words)
		l.words = nil
	}
}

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
			}
			l.pos++
		}
	case '\'', '"':
		l.quoted(r)
	case ' ', '\t':
		l.endWord()
	case '\n':
		l.endCommand()
		l.skipHeredocs()
	case ';', '&', '|', '(', ')', '`':
		l.endCommand()
	case '#':
		if l.inWord {
			l.put(r)
			return
		}
		for l.pos < len(l.src) && l.src[l.pos] != '\n' {
			l.pos++
		}
	case '<':
		if !l.heredocStart() {
			l.endWord()
		}
	default:
		l.put(r)
	}
}

// quoted consumes up to the closing quote. An unterminated quote swallows the rest of the input.
func (l *lexer) quoted(quote rune) {
	l.inWord = true
	for l.pos < len(l.src) {
		r := l.src[l.pos]
		l.pos++
		if r == quote {
			return
		}
		if r == '\\' && quote == '"' && l.pos < len(l.src) {
			r = l.src[l.pos]
			l.pos++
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
	l.endWord()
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
