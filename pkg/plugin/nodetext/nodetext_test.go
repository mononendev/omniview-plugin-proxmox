package nodetext

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTextFromANodeIsCleanedAndBounded(t *testing.T) {
	for in, want := range map[string]string{
		"kvm":                    "kvm",
		"red\x1b[31mtext\x07":    "red[31mtext",
		"evil\u202egnp.exe":      "evilgnp.exe",
		"a\u2066b\u2069c\u200fd": "abcd",
		"tab\tand\nline":         "tab and line",
		"bad\xffutf8":            "bad\ufffdutf8",
		"C1\u0085\u009bcontrol":  "C1control",
	} {
		if got := Clean(in, 100); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
	long := Clean(strings.Repeat("é", 50), 10)
	if utf8.RuneCountInString(long) != 10 || !strings.HasSuffix(long, "…") {
		t.Fatalf("bounded = %q", long)
	}
}
