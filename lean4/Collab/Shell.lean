import Mathlib

/-!
# Worktree hook: shell detection

Model of `internal/hook/shell.go` (`shellCommands`, `lexer.step`) and of `commandWords` and
`worktreeAddDir` in `internal/hook/worktree.go`. The hook must see every `git worktree add`
without `--detach` that the shell would run as a simple command. It does not: see the `*_missed`
theorems.

Omitted: quotes, heredocs, `<` handling, `cd` tracking and directory resolution, including the
variable expansion of `internal/hook/shellvars.go` (it changes the directory only, never the answer
of `detects`).
-/

namespace Collab.Shell

structure Lex where
  word : List Char := []
  inWord : Bool := false
  words : List String := []
  cmds : List (List String) := []

def Lex.endWord (s : Lex) : Lex :=
  if s.inWord then { s with words := s.words ++ [String.ofList s.word], word := [], inWord := false } else s

def Lex.endCommand (s : Lex) : Lex :=
  let s := s.endWord
  if s.words.isEmpty then s else { s with cmds := s.cmds ++ [s.words], words := [] }

def Lex.put (s : Lex) (c : Char) : Lex := { s with word := s.word ++ [c], inWord := true }

def separators : List Char := [';', '&', '|', '(', ')', '`']

/-- `l.step` in its comment case: the rest of the line, without the newline. -/
def skipLine (l : List Char) : List Char := l.dropWhile (· ≠ '\n')

theorem skipLine_length (l : List Char) : (skipLine l).length ≤ l.length :=
  (List.dropWhile_sublist _).length_le

/-- `lexer.step` without quotes and heredocs. A `#` that does not continue a word starts a comment. -/
def lex : List Char → Lex → Lex
  | [], s => s
  | ['\\'], s => s
  | '\\' :: '\n' :: rest, s => lex rest s
  | '\\' :: c :: rest, s => lex rest (s.put c)
  | c :: rest, s =>
    if c = ' ' ∨ c = '\t' then lex rest s.endWord
    else if c = '\n' ∨ c ∈ separators then lex rest s.endCommand
    else if c = '#' ∧ s.inWord = false then lex (skipLine rest) s
    else lex rest (s.put c)
  termination_by l => l.length
  decreasing_by
    all_goals simp_wf
    exact skipLine_length _

/-- `shellCommands`. -/
def commands (src : String) : List (List String) := (lex src.toList {}).endCommand.cmds

def lead : List String :=
  ["{", "!", "if", "elif", "while", "until", "then", "do", "else", "time", "command", "exec"]

/-- `isAssignment`. -/
def isAssignment (w : String) : Bool :=
  match w.toList.splitOn '=' with
  | name :: _ :: _ =>
    match name with
    | [] => false
    | c :: cs => (c = '_' || c.isAlpha) && cs.all (fun r => r = '_' || r.isAlphanum)
  | _ => false

def wrappers : List String := ["env", "nice", "nohup", "sudo", "timeout", "gtimeout", "xargs"]

/-- `filepath.Base` for a word that names a program: the last non-empty `/` component. -/
def basename (w : String) : String :=
  String.ofList (((w.toList.splitOn '/').filter (· ≠ [])).getLast?.getD [])

/-- `isGit`. -/
def isGit (w : String) : Bool := basename w == "git"

/-- `commandWords` before the wrapper step. -/
def dropLead : List String → List String
  | [] => []
  | w :: ws => if w ∈ lead || isAssignment w then dropLead ws else w :: ws

/-- `commandWords`: after a wrapper program the command starts at the first `git` word. -/
def commandWords (ws : List String) : List String :=
  match dropLead ws with
  | w :: rest =>
    if basename w ∈ wrappers then
      match rest.dropWhile (fun x => !isGit x) with
      | [] => w :: rest
      | g => g
    else w :: rest
  | [] => []

def valued : List String := ["--git-dir", "--work-tree", "--namespace", "--super-prefix", "--config-env", "-c", "-C"]

/-- `worktreeAddDir` as a yes/no answer: skip global options, then `worktree add` without a detach flag. -/
def worktreeAdd : List String → Bool
  | [] => false
  | w :: ws =>
    if w.startsWith "-" then
      if w ∈ valued then worktreeAdd ws.tail else worktreeAdd ws
    else
      match w, ws with
      | "worktree", "add" :: args => !(args.takeWhile (· ≠ "--")).any (fun a => a = "--detach" || a = "-d")
      | _, _ => false
  termination_by l => l.length
  decreasing_by all_goals simp_wf

/-- `WorktreeAddDirs` returns at least one directory. It first looks for the text `worktree` in
the raw command line. -/
def detects (src : String) : Bool :=
  decide ("worktree".toList <:+: src.toList) &&
  (commands src).any fun ws =>
    match commandWords ws with
    | w :: rest => isGit w && worktreeAdd rest
    | [] => false

/-! Each case below is a command that bash runs as `git worktree add`. The first four were
missed before the continuation, backquote and wrapper rules (see `lean4/FINDINGS.md`). -/

theorem plain_detected : detects "git worktree add ../x" = true := by decide +kernel

theorem continuation_detected : detects "git worktree \\\nadd ../x" = true := by decide +kernel

theorem env_detected : detects "env GIT_TRACE=1 git worktree add ../x" = true := by decide +kernel

theorem nohup_detected : detects "nohup git worktree add ../x" = true := by decide +kernel

theorem backquote_detected : detects "echo `git worktree add ../x`" = true := by decide +kernel

theorem nice_detected : detects "nice -n 5 git worktree add ../x" = true := by decide +kernel

theorem detach_allowed : detects "git worktree add --detach ../x" = false := by decide +kernel

theorem wrapped_other_program_allowed : detects "env git status; nohup echo worktree" = false := by decide +kernel

theorem condition_detected : detects "if git worktree add ../x; then :; fi" = true := by
  decide +kernel

theorem full_git_path_detected : detects "/usr/bin/git worktree add ../x" = true := by decide +kernel

theorem full_wrapper_path_detected : detects "/usr/bin/env git worktree add ../x" = true := by
  decide +kernel

theorem comment_allowed : detects "git status # git worktree add ../x" = false := by decide +kernel

theorem hash_in_word_is_no_comment : detects "echo a#; git worktree add ../x" = true := by
  decide +kernel

/-! ### Commands that bash runs as `git worktree add` but the detector passes

Open findings (see `lean4/FINDINGS.md`). A fix must flip each of these to `true`. -/

/-- A comment inside backquotes ends at the closing backquote; the lexer drops the whole line. -/
theorem backquote_comment_missed :
    detects "echo `true # note`; git worktree add ../x" = false := by decide +kernel

/-- `#` inside `${...}` is not a comment. -/
theorem parameter_hash_missed : detects "echo ${v:- #}; git worktree add ../x" = false := by
  decide +kernel

/-- The raw-text test runs before the lexer joins a continued word. -/
theorem split_word_missed : detects "git work\\\ntree add ../x" = false := by decide +kernel

/-- The lexer keeps no operator: a command after `&&` looks like one after `;`. So `shellVars.assign`
(`internal/hook/shellvars.go`) takes an assignment that bash skips as one that ran. -/
theorem operators_are_lost : commands "false && D=/x" = commands "false; D=/x" := by decide +kernel

end Collab.Shell
