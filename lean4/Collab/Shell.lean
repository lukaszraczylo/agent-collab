import Mathlib

/-!
# Worktree hook: shell detection

Model of `internal/hook/shell.go` (`shellCommands`, `lexer.step`) and of `commandWords`, `dropLead` and
`worktreeAddDir` in `internal/hook/worktree.go`. The hook must see every `git worktree add`
without `--detach` that the shell would run as a simple command, and `shellVars` may trust an
assignment only when the command line shows that it runs.

Omitted: quotes, heredocs, the text of `((...))` (where `lexer.less` keeps `<` in the word), `cd`,
`pushd` and `popd` tracking and directory resolution, including the variable and tilde handling of
`internal/hook/shellvars.go`, and the groups and `runs`/`chained`/`afterOr` marks that only the
directory tracking reads. The model states which commands are certain, which is
what `shellVars.assign` reads. Also omitted: that a backslash makes a descriptor before `<` or `>` an argument,
and that `shellVars` trusts no assignment with a redirection.
-/

namespace Collab.Shell

/-- What stands between the previous command and the next one (`joint`). `cond` is both `&&` and
`||`: certainty does not tell them apart. -/
inductive Joint where
  | list | cond | pipe | word
  deriving DecidableEq

/-- `shellCommand`. `certain`: the command line shows that the command runs in the current shell. -/
structure Cmd where
  words : List String
  certain : Bool
  deriving DecidableEq

structure Lex where
  word : List Char := []
  inWord : Bool := false
  words : List String := []
  cmds : List Cmd := []
  /-- The open `(`, backquote and `${`, innermost first. -/
  nest : List Char := []
  /-- The index of the first command of the current and-or list. -/
  list : Nat := 0
  /-- The current command has a redirection. -/
  redirected : Bool := false
  /-- The next word is the target of a redirection. -/
  skip : Bool := false
  before : Joint := .list
  compound : Bool := false

def Lex.endWord (s : Lex) : Lex :=
  if s.inWord then
    if s.skip then { s with word := [], inWord := false, skip := false }
    else { s with words := s.words ++ [String.ofList s.word], word := [], inWord := false }
  else s

def compoundWords : List String :=
  ["{", "}", "if", "then", "elif", "else", "fi", "for", "while", "until", "do", "done",
    "case", "esac", "select", "function", "coproc"]

def opensCompound (ws : List String) : Bool :=
  match ws.dropWhile (fun w => w = "!" || w = "time" || w = "-p") with
  | w :: _ => compoundWords.contains w
  | [] => false

def Lex.endCommand (s : Lex) : Lex :=
  let s := { s.endWord with redirected := false, skip := false }
  if s.words.isEmpty then s
  else
    let compound := s.compound || opensCompound s.words
    let certain := !compound && s.nest.isEmpty && s.before == .list
    { s with cmds := s.cmds ++ [⟨s.words, certain⟩], words := [], compound := compound }

/-- `endCommand` has a command to end. -/
def Lex.pending (s : Lex) : Bool := !s.endWord.words.isEmpty

def Lex.endList (s : Lex) : Lex :=
  if s.nest.head? = some '{' then { s with before := .word }
  else { s with before := .list, list := if s.nest.isEmpty then s.cmds.length else s.list }

/-- `lexer.doubt`. -/
def Lex.doubt (s : Lex) (i : Nat) : Lex :=
  { s with cmds := s.cmds.take i ++ (s.cmds.drop i).map fun c => { c with certain := false } }

def Lex.put (s : Lex) (c : Char) : Lex := { s with word := s.word ++ [c], inWord := true }

def Lex.newline (s : Lex) : Lex :=
  let t := s.endCommand
  if s.pending || s.redirected || (t.before != .cond && t.before != .pipe) then t.endList else t

/-- `lexer.ampersand` for a single `&`. -/
def Lex.background (s : Lex) : Lex :=
  let t := s.endCommand
  if !s.pending && t.before == .pipe then t
  else
    let t := if t.compound then { t with list := 0 } else t
    (t.doubt t.list).endList

/-- `lexer.bar` for a single `|`. -/
def Lex.bar (s : Lex) : Lex :=
  let t := s.endCommand
  let t := if s.pending then t.doubt (t.cmds.length - 1) else t
  { t with before := .pipe }

def Lex.closeParen (s : Lex) : Lex :=
  let t := s.endCommand
  { t with nest := if t.nest.head? = some '(' then t.nest.tail else t.nest, before := .word }

def Lex.backquoted (s : Lex) : Lex :=
  let t := s.endCommand
  if t.nest.contains '`' then { t with nest := (t.nest.dropWhile (· ≠ '`')).tail, before := .word }
  else
    let t := if s.pending then t.doubt (t.cmds.length - 1) else t
    { t with nest := '`' :: t.nest, before := .list }

/-- `lexer.skipComment`: the rest of the line, without the newline. `q`: inside backquotes, so the
comment also ends at a closing backquote that `escaped` does not mark. -/
def skipComment (q escaped : Bool) : List Char → List Char
  | [] => []
  | c :: rest =>
    if c = '\n' then c :: rest
    else if escaped then skipComment q false rest
    else if q ∧ c = '`' then c :: rest
    else skipComment q (q && c == '\\') rest

theorem skipComment_length (q escaped : Bool) (l : List Char) :
    (skipComment q escaped l).length ≤ l.length := by
  induction l generalizing escaped with
  | nil => simp [skipComment]
  | cons c rest ih =>
    unfold skipComment
    split
    · exact Nat.le_refl _
    split
    · exact Nat.le_succ_of_le (ih _)
    split
    · exact Nat.le_refl _
    · exact Nat.le_succ_of_le (ih _)

/-- `fdPrefix`: digits, or a name in braces. -/
def isFd : List Char → Bool
  | [] => false
  | '{' :: rest =>
    match rest.reverse with
    | '}' :: name =>
      match name.reverse with
      | c :: cs => (c = '_' || c.isAlpha) && cs.all (fun r => r = '_' || r.isAlphanum)
      | [] => false
    | _ => false
  | w => w.all (·.isDigit)

/-- The text after a redirection operator that starts with `c`. `&` stands for `&>` and `&>>`. -/
def opTail (c : Char) (rest : List Char) : List Char :=
  match c, rest with
  | '<', '<' :: '<' :: r => r
  | '<', '<' :: r => r
  | '<', '&' :: r => r
  | '<', '>' :: r => r
  | '>', '>' :: r => r
  | '>', '&' :: r => r
  | '>', '|' :: r => r
  | '&', '>' :: '>' :: r => r
  | '&', '>' :: r => r
  | _, r => r

theorem opTail_length (c : Char) (rest : List Char) : (opTail c rest).length ≤ rest.length := by
  unfold opTail
  split <;> simp <;> omega

/-- `lexer.operator` and `lexer.bothOutputs`. `fd`: a descriptor that touches the operator is part of it. -/
def Lex.operator (s : Lex) (fd : Bool) : Lex :=
  let s := if fd && s.inWord && isFd s.word then { s with word := [], inWord := false } else s.endWord
  { s with redirected := true }

/-- `lexer.expectTarget`. -/
def Lex.expectTarget (s : Lex) (rest : List Char) : Lex := { s with skip := rest.head? != some '(' }

/-- `lexer.step` without quotes and heredocs. A `#` that does not continue a word and is not inside
`${...}` starts a comment. -/
def lex : List Char → Lex → Lex
  | [], s => s
  | ['\\'], s => s
  | '\\' :: '\n' :: rest, s => lex rest s
  | '\\' :: c :: rest, s => lex rest (s.put c)
  | '&' :: '&' :: rest, s => lex rest { s.endCommand with before := .cond }
  | '|' :: '|' :: rest, s => lex rest { s.endCommand with before := .cond }
  | '$' :: '{' :: rest, s => lex rest { (s.put '$').put '{' with nest := '{' :: s.nest }
  | '$' :: '$' :: rest, s => lex rest ((s.put '$').put '$')
  | c :: rest, s =>
    if c = ' ' ∨ c = '\t' then lex rest s.endWord
    else if c = '\n' then lex rest s.newline
    else if c = ';' then lex rest s.endCommand.endList
    else if (c = '<' ∨ c = '>' ∨ (c = '&' ∧ rest.head? = some '>')) ∧ s.nest.head? ≠ some '{' then
      lex (opTail c rest) ((s.operator (c != '&')).expectTarget (opTail c rest))
    else if c = '&' then lex rest s.background
    else if c = '|' then lex rest s.bar
    else if c = '(' then lex rest { s.endCommand with nest := '(' :: s.nest }
    else if c = ')' then lex rest s.closeParen
    else if c = '`' then lex rest s.backquoted
    else if c = '}' then
      lex rest { s.put c with nest := if s.nest.head? = some '{' then s.nest.tail else s.nest }
    else if c = '#' ∧ s.inWord = false ∧ s.nest.head? ≠ some '{' then
      lex (skipComment (s.nest.contains '`') false rest) s
    else lex rest (s.put c)
  termination_by l => l.length
  decreasing_by
    all_goals simp_wf
    all_goals first
      | omega
      | exact opTail_length _ _
      | exact skipComment_length _ _ _

/-- `shellCommands`. -/
def commands (src : String) : List Cmd := (lex src.toList {}).endCommand.cmds

/-- Which commands of `src` run for certain. -/
def certainty (src : String) : List Bool := (commands src).map (·.certain)

def lead : List String :=
  ["{", "!", "if", "elif", "while", "until", "then", "do", "else", "time", "command", "exec"]

/-- `isAssignment`: `name=value` or `name+=value`. -/
def isAssignment (w : String) : Bool :=
  match w.toList.splitOn '=' with
  | name :: _ :: _ =>
    match (if name.getLast? = some '+' then name.dropLast else name) with
    | [] => false
    | c :: cs => (c = '_' || c.isAlpha) && cs.all (fun r => r = '_' || r.isAlphanum)
  | _ => false

def wrappers : List String :=
  ["env", "nice", "nohup", "sudo", "timeout", "gtimeout", "xargs", "setsid", "stdbuf", "ionice", "caffeinate"]

/-- `filepath.Base` for a word that names a program: the last non-empty `/` component. -/
def basename (w : String) : String :=
  String.ofList (((w.toList.splitOn '/').filter (· ≠ [])).getLast?.getD [])

/-- `isGit`. -/
def isGit (w : String) : Bool := basename w == "git"

/-- `dropLead`. -/
def dropLead : List String → List String
  | [] => []
  | "coproc" :: n :: k :: ks => if k ∈ compoundWords then dropLead (k :: ks) else dropLead (n :: k :: ks)
  | w :: "-p" :: ws =>
    if w = "time" || w = "command" then dropLead ws
    else if w ∈ lead || isAssignment w then dropLead ("-p" :: ws)
    else w :: "-p" :: ws
  | w :: ws =>
    if w = "coproc" then dropLead ws
    else if w = "builtin" && (ws.head? == some "command" || ws.head? == some "exec") then dropLead ws
    else if w ∈ lead || isAssignment w then dropLead ws
    else w :: ws

def execActions : List String := ["-exec", "-execdir", "-ok", "-okdir"]

/-- The words from the git word of the first `-exec` that runs git. -/
def afterExec : List String → Option (List String)
  | a :: g :: rest => if a ∈ execActions && isGit g then some (g :: rest) else afterExec (g :: rest)
  | _ => none

/-- `commandWords`: after a wrapper program the command starts at the first `git` word, after `find`
at the `git` word of an `-exec`. -/
def commandWords (ws : List String) : List String :=
  match dropLead ws with
  | w :: rest =>
    if basename w ∈ wrappers then
      match rest.dropWhile (fun x => !isGit x) with
      | [] => w :: rest
      | g => g
    else if basename w = "find" then (afterExec rest).getD (w :: rest)
    else w :: rest
  | [] => []

def valued : List String := ["--git-dir", "--work-tree", "--namespace", "--super-prefix", "--config-env", "-c", "-C"]

/-- `addsBranchTree`: the arguments of `worktree add` neither detach nor ask for help. `skip` marks the
value of the option before. In a short-flag cluster, the first letter after `f` and `q` decides. -/
def addsBranchTree (skip : Bool) : List String → Bool
  | [] => true
  | a :: args =>
    if skip then addsBranchTree false args
    else if a = "--" then true
    else if a = "--detach" || a = "--help" then false
    else if a = "--reason" then addsBranchTree true args
    else if a.startsWith "-" && !a.startsWith "--" then
      match (a.toList.drop 1).dropWhile (fun c => c = 'f' || c = 'q') with
      | [] => addsBranchTree false args
      | c :: cs =>
        if c = 'd' || c = 'h' then false
        else addsBranchTree (cs.isEmpty && (c = 'b' || c = 'B')) args
    else addsBranchTree false args

/-- An `add` with no option is never let through, whatever its operands are. -/
theorem operands_add_branch (args : List String) (h : ∀ a ∈ args, a.startsWith "-" = false) :
    addsBranchTree false args = true := by
  induction args with
  | nil => rfl
  | cons a args ih =>
    have ha : a.startsWith "-" = false := h a (by simp)
    have h1 : a ≠ "--" := by rintro rfl; revert ha; decide +kernel
    have h2 : a ≠ "--detach" := by rintro rfl; revert ha; decide +kernel
    have h3 : a ≠ "--help" := by rintro rfl; revert ha; decide +kernel
    have h4 : a ≠ "--reason" := by rintro rfl; revert ha; decide +kernel
    simpa [addsBranchTree, h1, h2, h3, h4, ha] using ih fun b hb => h b (by simp [hb])

/-- `worktreeAddDir` as a yes/no answer: skip global options, then `worktree add` that `addsBranchTree`. -/
def worktreeAdd : List String → Bool
  | [] => false
  | w :: ws =>
    if w.startsWith "-" then
      if w ∈ valued then worktreeAdd ws.tail else worktreeAdd ws
    else
      match w, ws with
      | "worktree", "add" :: args => addsBranchTree false args
      | _, _ => false
  termination_by l => l.length
  decreasing_by all_goals simp_wf

/-- The words of one command add a branch worktree. -/
def detectsWords (ws : List String) : Bool :=
  match commandWords ws with
  | w :: rest => isGit w && worktreeAdd rest
  | [] => false

/-- `WorktreeAddDirs` returns at least one directory. -/
def detects (src : String) : Bool := (commands src).any fun c => detectsWords c.words

/-! Detector cases: commands that bash runs as `git worktree add` are detected, look-alikes are not. -/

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

/-! ### Flags of `worktree add` -/

theorem short_detach_allowed : detects "git worktree add -d ../x" = false := by decide +kernel

theorem clustered_detach_allowed : detects "git worktree add -fd ../x" = false := by decide +kernel

theorem help_allowed :
    detects "git worktree add --help" = false ∧ detects "git worktree add -h" = false := by
  decide +kernel

/-- `-d` after `--reason` or `-b` is the value of that option, so the command adds a branch tree. -/
theorem option_value_is_no_detach :
    detects "git worktree add --reason --detach ../x" = true ∧
    detects "git worktree add -b -d ../x" = true ∧
    detects "git worktree add -fb -d ../x" = true := by
  decide +kernel

/-- `-bd` names the branch `d`. -/
theorem attached_branch_name_is_no_detach : detects "git worktree add -bd ../x" = true := by
  decide +kernel

theorem detach_after_end_is_operand : detects "git worktree add -- --detach" = true := by
  decide +kernel

/-! ### Comment, `${...}`, continuation and prefix cases that bash runs as `git worktree add` -/

/-- A comment inside backquotes ends at the closing backquote. -/
theorem backquote_comment_detected :
    detects "echo `true # note`; git worktree add ../x" = true := by decide +kernel

/-- `#` inside `${...}` is not a comment. -/
theorem parameter_hash_detected : detects "echo ${v:- #}; git worktree add ../x" = true := by
  decide +kernel

/-- The lexer joins a continued word before any test of it. -/
theorem split_word_detected : detects "git work\\\ntree add ../x" = true := by decide +kernel

theorem appending_prefix_detected : detects "D+=x git worktree add ../x" = true := by
  decide +kernel

theorem parameter_heredoc_operator_detected :
    detects "echo ${v:-<<x}\ngit worktree add ../x" = true := by decide +kernel

/-! ### Which assignments `shellVars` may trust -/

theorem operators_are_kept : commands "false && D=/x" ≠ commands "false; D=/x" := by decide +kernel

theorem first_and_listed_certain : certainty "D=/x && cd y; D=/z" = [true, false, true] := by
  decide +kernel

theorem redirection_is_no_background : certainty "D=/x && make 2>&1" = [true, false] := by
  decide +kernel

theorem and_or_untrusted : certainty "false && D=/x || D=/y" = [true, false, false] := by
  decide +kernel

theorem and_newline_untrusted : certainty "false &&\nD=/x" = [true, false] := by decide +kernel

theorem subshell_assignment_untrusted : certainty "(true; D=/x)" = [false, false] := by
  decide +kernel

theorem pipeline_untrusted : certainty "D=/x | D=/y" = [false, false] := by decide +kernel

theorem background_list_untrusted : certainty "D=/x && true & D=/y" = [false, false, true] := by
  decide +kernel

theorem conditional_untrusted : certainty "if false; then D=/x; fi" = [false, false, false] := by
  decide +kernel

theorem substitution_fragment_untrusted : certainty "echo `true` D=/x" = [false, false, false] := by
  decide +kernel

theorem parameter_text_untrusted : certainty "echo ${v:-;D=/x}" = [false, false] := by decide +kernel

/-! ### Redirections -/

/-- The words that a lexer that keeps redirections gives for `>log git …`, `<in git …`,
`&>log git …` and `git 2>&1 worktree add`: none of these commands is detected. -/
theorem unstripped_redirection_is_missed :
    detectsWords [">log", "git", "worktree", "add", "../x"] = false ∧
    detectsWords ["in", "git", "worktree", "add", "../x"] = false ∧
    detectsWords [">log", "git", "worktree", "add", "../x"] = detectsWords [">log"] ∧
    detectsWords ["git", "2>"] = false ∧ detectsWords ["1", "worktree", "add", "../x"] = false := by
  decide +kernel

theorem leading_redirection_detected :
    detects "2>/dev/null git worktree add ../x" = true ∧
    detects ">log git worktree add ../x" = true ∧
    detects "> log git worktree add ../x" = true ∧
    detects ">>log git worktree add ../x" = true ∧
    detects "<in git worktree add ../x" = true ∧
    detects "< in git worktree add ../x" = true ∧
    detects "<<<s git worktree add ../x" = true ∧
    detects "<>f git worktree add ../x" = true ∧
    detects ">|log git worktree add ../x" = true ∧
    detects "{fd}>log git worktree add ../x" = true := by
  decide +kernel

theorem both_outputs_detected :
    detects "&>log git worktree add ../x" = true ∧
    detects "&>>log git worktree add ../x" = true ∧
    detects "git &>log worktree add ../x" = true := by
  decide +kernel

theorem duplication_detected :
    detects "2>&1 git worktree add ../x" = true ∧
    detects ">&2 git worktree add ../x" = true ∧
    detects "git 2>&1 worktree add ../x" = true := by
  decide +kernel

theorem inner_redirection_detected :
    detects "git>log worktree add ../x" = true ∧
    detects "git worktree>log add ../x" = true ∧
    detects "> >(tee log) git worktree add ../x" = true := by
  decide +kernel

/-- The target of a redirection is no flag and no command word. -/
theorem target_is_no_word :
    detects "git worktree add <--detach ../x" = true ∧
    detects "git worktree add >--detach ../x" = true ∧
    detects "git status >git worktree add" = false := by
  decide +kernel

theorem redirected_detach_allowed :
    detects "git worktree add 2>/dev/null --detach ../x" = false ∧
    detects "2>/dev/null git worktree add --detach ../x" = false := by
  decide +kernel

/-! ### Wrappers -/

theorem new_wrappers_detected :
    detects "setsid git worktree add ../x" = true ∧
    detects "stdbuf -oL git worktree add ../x" = true ∧
    detects "ionice -c3 git worktree add ../x" = true ∧
    detects "caffeinate -i git worktree add ../x" = true := by
  decide +kernel

theorem builtin_and_option_leads_detected :
    detects "builtin command git worktree add ../x" = true ∧
    detects "command -p git worktree add ../x" = true ∧
    detects "time -p git worktree add ../x" = true ∧
    detects "command -v git worktree add" = false := by
  decide +kernel

theorem coproc_detected :
    detects "coproc git worktree add ../x" = true ∧
    detects "coproc W { git worktree add ../x; }" = true := by
  decide +kernel

theorem find_exec_detected :
    detects "find . -exec git worktree add ../x \\;" = true ∧
    detects "find . -execdir git worktree add ../x \\;" = true ∧
    detects "find . -exec echo git worktree add ../x \\;" = false := by
  decide +kernel

/-- Only the first `-exec` that runs git is read. -/
theorem second_exec_is_missed :
    detects "find . -exec git status \\; -exec git worktree add ../x \\;" = false := by
  decide +kernel

end Collab.Shell
