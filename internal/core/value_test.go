package core

import (
	"math"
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
		if n, ok := WriteOf(run, 1, 2, string(b)); n != 0 || ok {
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
	// Nobody sends write 0 or one with 30 digits, and the checker has to be able to say so.
	number := func(digits string) (int, bool) {
		text := Key(run, 1, 2) + "/" + digits
		return WriteOf(run, 1, 2, text+"/"+checksum(text))
	}
	for digits, want := range map[string]int{"0": 0, "4": 4, strings.Repeat("9", 30): math.MaxInt} {
		if n, ok := number(digits); n != want || !ok {
			t.Errorf("WriteOf of write %s = %d, %v, want %d, true", digits, n, ok, want)
		}
	}
	// These have the right checksum, but Value never writes a number like that.
	for _, digits := range []string{"", "04", "00", "+4", "-4", "4_0", "0x4", "4.0", "٤"} {
		if n, ok := number(digits); ok {
			t.Errorf("%q was read as write %d", digits, n)
		}
	}
}
