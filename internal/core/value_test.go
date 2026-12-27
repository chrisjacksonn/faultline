package core

import (
	"strings"
	"testing"
)

func TestValue(t *testing.T) {
	const run = "aurora-default-failover-0007"
	id := Write{W: 1, K: 2, N: 4}
	v := Value(run, id)
	if want := run + "/1/2/4/a25990f8"; v != want {
		t.Fatalf("Value = %q, want %q as in DESIGN.md", v, want)
	}
	if n, ok := WriteOf(run, 1, 2, v); n != 4 || !ok {
		t.Errorf("WriteOf = %d, %v, want 4, true", n, ok)
	}
	for i := range len(v) {
		b := []byte(v)
		b[i] ^= 1
		if n, ok := WriteOf(run, 1, 2, string(b)); ok {
			t.Errorf("changing byte %d still reads as write %d: %q", i, n, b)
		}
	}
	for _, bad := range []string{
		"", "/", run, Key(run, 1, 2), Key(run, 1, 2) + "/", v[:len(v)-1], v + "0", " " + v, v + "\n",
		strings.ToUpper(v), Value(run, Write{1, 2, -4}),
		Value(run, Write{1, 3, 4}), Value(run, Write{11, 2, 4}), Value("other", id),
	} {
		if n, ok := WriteOf(run, 1, 2, bad); ok {
			t.Errorf("WriteOf(%q) = %d, want nothing", bad, n)
		}
	}
	// Nobody sends write 0, and the checker has to be able to say so.
	if n, ok := WriteOf(run, 1, 2, Value(run, Write{1, 2, 0})); n != 0 || !ok {
		t.Errorf("WriteOf of write 0 = %d, %v, want 0, true", n, ok)
	}
	// The checksum is right here, but Value never writes a number with a zero in front.
	if _, ok := WriteOf(run, 1, 2, run+"/1/2/04/"+strings.Repeat("0", 8)); ok {
		t.Error("a number with a leading zero was accepted")
	}
}
