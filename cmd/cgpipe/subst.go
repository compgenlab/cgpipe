package main

import (
	"path/filepath"
	"strconv"
	"strings"

	"github.com/compgenlab/cgpipe/internal/shellquote"
)

// substInput expands `{}` placeholders in s against a single fan-out input file
// (idx is its 1-based position in the file list). The placeholder grammar:
//
//	{}  {^}     the full input path
//	{@}         the basename (directory stripped)
//	{^SUF}      the full path with a trailing SUF removed (if it ends with SUF)
//	{@SUF}      the basename with a trailing SUF removed (if it ends with SUF)
//	{#}         the 1-based fan-out index
//	{{}}        a literal {}
//
// Any other `{…}` is left verbatim, so braces that aren't placeholders pass
// through untouched.
func substInput(s, file string, idx int) string {
	return substWith(s, file, idx, func(v string) string { return v })
}

// substCommand is substInput for a word of the job's command. The command
// becomes the job body, which is rendered as a cgpipe template and then run by
// the shell, so a file name must reach the shell as one literal word: it is
// shell-quoted when it holds anything special (a plain name is left as is), and
// its $ and @ are escaped so render time can't treat a name like `x$(cmd).fq`
// as a $(…) command or a ${…} substitution.
func substCommand(s, file string, idx int) string {
	return substWith(s, file, idx, commandWord)
}

// commandWord quotes one substituted value for a job body (see substCommand).
func commandWord(v string) string {
	q := shellquote.Word(v)
	q = strings.ReplaceAll(q, "$", `\$`)
	return strings.ReplaceAll(q, "@", `\@`)
}

// substWith expands placeholders as substInput does, passing each expanded value
// through quote.
func substWith(s, file string, idx int, quote func(string) string) string {
	base := filepath.Base(file)
	var b strings.Builder
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], "{{}}") { // escaped literal `{}`
			b.WriteString("{}")
			i += 4
			continue
		}
		if s[i] != '{' {
			b.WriteByte(s[i])
			i++
			continue
		}
		end := strings.IndexByte(s[i:], '}')
		if end < 0 { // unterminated `{` — emit the rest verbatim
			b.WriteString(s[i:])
			break
		}
		inner := s[i+1 : i+end] // the text between { and }
		if repl, ok := expandPlaceholder(inner, file, base, idx); ok {
			b.WriteString(quote(repl))
		} else {
			b.WriteString(s[i : i+end+1]) // unrecognized: keep `{…}` verbatim
		}
		i += end + 1
	}
	return b.String()
}

// expandPlaceholder resolves the inside of a `{…}` placeholder. ok is false for
// anything that isn't a recognized placeholder (so the caller keeps it verbatim).
func expandPlaceholder(inner, file, base string, idx int) (string, bool) {
	switch {
	case inner == "" || inner == "^":
		return file, true
	case inner == "@":
		return base, true
	case inner == "#":
		return strconv.Itoa(idx), true
	case strings.HasPrefix(inner, "^"):
		// TrimSuffix is a no-op when the suffix isn't present — exactly the
		// "strip if it ends with SUF, else unchanged" semantics we want.
		return strings.TrimSuffix(file, inner[1:]), true
	case strings.HasPrefix(inner, "@"):
		return strings.TrimSuffix(base, inner[1:]), true
	}
	return "", false
}

// substAll applies substInput to every string in ss against the same file/index.
func substAll(ss []string, file string, idx int) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = substInput(s, file, idx)
	}
	return out
}

// commandLine expands the command's words against one fan-out file (with
// substCommand) and joins them into the job's command line.
func commandLine(cmdParts []string, file string, idx int) string {
	out := make([]string, len(cmdParts))
	for i, s := range cmdParts {
		out[i] = substCommand(s, file, idx)
	}
	return strings.Join(out, " ")
}
