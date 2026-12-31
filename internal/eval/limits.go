package eval

import (
	"fmt"
	"strings"
)

// Resource limits. A pipeline is a small program run on a shared login node, so
// an expression that would allocate gigabytes (a typo'd repeat count, a huge
// range) or recurse forever (a snippet that invokes itself) must fail with an
// error instead of exhausting memory: Go's out-of-memory is fatal, and the
// kernel's OOM killer may take other processes with it.
const (
	// maxItems bounds the number of values in one list: a range, a list repeat,
	// or the strings produced by @{…} expansion.
	maxItems = 10_000_000
	// maxStringBytes bounds the length of a string built by repetition.
	maxStringBytes = 256 << 20
	// maxNesting bounds nested expansion: snippets invoking snippets, `eval`
	// running `eval`, and ${{…}} expanding to another ${{…}}.
	maxNesting = 64
)

// checkItems returns an error when a value of n items would exceed maxItems.
func checkItems(what string, n int64) error {
	if n > maxItems {
		return fmt.Errorf("%s would have %d items (limit %d)", what, n, maxItems)
	}
	return nil
}

// repeatString implements `s * n`. A zero or negative count gives "".
func repeatString(s string, n int64) (StrVal, error) {
	if n <= 0 || s == "" {
		return "", nil
	}
	if n > maxStringBytes/int64(len(s)) {
		return "", fmt.Errorf("string repeat would be %d bytes long (limit %d)", mulSaturating(int64(len(s)), n), maxStringBytes)
	}
	return StrVal(strings.Repeat(s, int(n))), nil
}

// repeatList implements `l * n`. A zero or negative count gives [].
func repeatList(l ListVal, n int64) (ListVal, error) {
	if n <= 0 || len(l) == 0 {
		return ListVal{}, nil
	}
	if n > maxItems/int64(len(l)) {
		return nil, checkItems("list repeat", mulSaturating(int64(len(l)), n))
	}
	out := make(ListVal, 0, len(l)*int(n))
	for i := int64(0); i < n; i++ {
		out = append(out, l...)
	}
	return out, nil
}

// mulSaturating multiplies two non-negative ints, capping at the int64 maximum
// instead of wrapping, for reporting sizes in error messages.
func mulSaturating(a, b int64) int64 {
	if a != 0 && b > (1<<63-1)/a {
		return 1<<63 - 1
	}
	return a * b
}

// nest enters one level of nested expansion (what names it in the error) and
// returns the function that leaves it. Past maxNesting it returns an error.
func (ip *interp) nest(what string) (func(), error) {
	if ip.nesting >= maxNesting {
		return nil, fmt.Errorf("%s nested more than %d levels deep (does it expand to itself?)", what, maxNesting)
	}
	ip.nesting++
	return func() { ip.nesting-- }, nil
}
