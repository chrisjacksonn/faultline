// Package core holds the types and interfaces that every part of Faultline
// shares. DESIGN.md explains what the words mean. If this code and DESIGN.md
// disagree, DESIGN.md is right and this code has a bug.
package core

import (
	"fmt"
	"hash/crc32"
	"strconv"
	"strings"
)

// Write names one write: writer W's Nth write, which went to that writer's Kth
// key. All three count from 1. A writer never uses the same N twice, and N goes
// up on every write, so on one key a higher N is always the newer value.
type Write struct {
	W int `json:"w"`
	K int `json:"k"`
	N int `json:"n"`
}

// Key is the database key for writer w's kth key. Every run has its own keys, so
// two runs on the same database can never mix.
func Key(run string, w, k int) string {
	return fmt.Sprintf("%s/%d/%d", run, w, k)
}

// Value is the text that a write puts in its key: the key, the write number, and
// a CRC-32 checksum of the text before it as eight hex digits.
func Value(run string, id Write) string {
	s := Key(run, id.W, id.K) + "/" + strconv.Itoa(id.N)
	return s + "/" + checksum(s)
}

// WriteOf returns the write number inside a value that was read back from writer
// w's kth key. It returns false if the text isn't exactly what Value makes for
// that key, which means the value is corrupted or belongs to another key. Write 0
// and a number too big for an int, which comes back as the biggest int, are fine
// here: nobody ever sends them, so finding one means a bug in the tool and not a loss.
func WriteOf(run string, w, k int, value string) (n int, ok bool) {
	rest, ok := strings.CutPrefix(value, Key(run, w, k)+"/")
	if !ok {
		return 0, false
	}
	num, sum, _ := strings.Cut(rest, "/")
	digits := num != "" && strings.Trim(num, "0123456789") == "" && (num[0] != '0' || num == "0")
	if !digits || sum != checksum(value[:len(value)-len(sum)-1]) {
		return 0, false
	}
	n, _ = strconv.Atoi(num)
	return n, true
}

func checksum(text string) string { return fmt.Sprintf("%08x", crc32.ChecksumIEEE([]byte(text))) }
