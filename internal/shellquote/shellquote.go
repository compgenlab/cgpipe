// Package shellquote quotes values for a POSIX shell command line.
package shellquote

import "strings"

// Word returns s as one shell word. A value made only of characters that are
// never special to the shell is returned unchanged, so ordinary paths and
// names read exactly as before. Anything else (spaces, quotes, $, ;, |, …) is
// wrapped in single quotes, which the shell takes literally.
func Word(s string) string {
	if s != "" && strings.Trim(s, safe) == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// safe lists the characters that need no quoting anywhere in a shell word.
const safe = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./-+=:,%@^"
