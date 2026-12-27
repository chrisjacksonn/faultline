package crosscheck

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"hash/crc32"
	"io"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A damaged log starts as a valid one and gets one to three of these changes.
// Most keep every line readable, because a log that simply isn't JSON any more
// only tests the first of the checkers' rules.
var damages = []struct {
	name string
	do   func(*rand.Rand, []string) []string
}{
	{"drop a line", func(r *rand.Rand, l []string) []string {
		i := r.IntN(len(l))
		return slices.Delete(l, i, i+1)
	}},
	{"repeat a line", func(r *rand.Rand, l []string) []string {
		i := r.IntN(len(l))
		return slices.Insert(l, r.IntN(len(l)+1), l[i])
	}},
	{"swap neighbours", func(r *rand.Rand, l []string) []string {
		if i := r.IntN(len(l)); i+1 < len(l) {
			l[i], l[i+1] = l[i+1], l[i]
		}
		return l
	}},
	{"swap two lines", func(r *rand.Rand, l []string) []string {
		i, j := r.IntN(len(l)), r.IntN(len(l))
		l[i], l[j] = l[j], l[i]
		return l
	}},
	{"change a number", func(r *rand.Rand, l []string) []string {
		return onLine(r, l, numberField, func(line string) string {
			return replaceOne(r, line, numberField, func(m []string) string {
				old, _ := strconv.ParseInt(m[2], 10, 64)
				n := strconv.FormatInt(old, 10)
				return `"` + m[1] + `":` + pick(r, strconv.FormatInt(old+1, 10), strconv.FormatInt(max(old-1, 0), 10), "0", "1", "3", "4",
					"1000000000000000", "-"+n, "-0", n+".0", n+"e0", `"`+n+`"`, "0"+n, "null", "true")
			})
		})
	}},
	{"move a time", func(r *rand.Rand, l []string) []string {
		return onLine(r, l, timeField, func(line string) string {
			old, _ := strconv.ParseInt(timeField.FindStringSubmatch(line)[1], 10, 64)
			other := timeField.FindStringSubmatch(l[r.IntN(len(l))])
			// The rules are about 1 second and the reread time, so go right up to them.
			by := pick[int64](r, 1, 1_000_000, 500_000_000, 999_999_999, 1_000_000_000, 1_000_000_001, 60_000_000_000)
			to := pick(r, old+by, old-by)
			if other != nil && r.IntN(2) == 0 {
				to, _ = strconv.ParseInt(other[1], 10, 64)
				to += pick[int64](r, -1, 0, 1)
			}
			return timeField.ReplaceAllString(line, `"t":`+strconv.FormatInt(max(to, 0), 10))
		})
	}},
	{"change what was read", func(r *rand.Rand, l []string) []string {
		return onLine(r, l, valueField, func(line string) string {
			parts := strings.Split(valueField.FindStringSubmatch(line)[1], "/")
			if len(parts) != 5 {
				return valueField.ReplaceAllString(line, pick(r, ``, `,"v":""`, `,"v":"x"`))
			}
			id, w, k, c := parts[0], parts[1], parts[2], parts[4]
			n, _ := strconv.Atoi(parts[3])
			older := signed(id, w, k, strconv.Itoa(max(n-1-r.IntN(4), 1)))
			return valueField.ReplaceAllLiteralString(line, pick(r,
				``,
				`,"v":""`,
				`,"v":7`,
				`,"v":"`+older+`"`,
				`,"v":"`+older+`"`,
				`,"v":"`+signed(id, w, k, strconv.Itoa(n+1+r.IntN(3)))+`"`,
				`,"v":"`+signed(id, w, k, "0"+parts[3])+`"`,
				`,"v":"`+signed(id, w, k, "0")+`"`,
				`,"v":null`,
				`,"v":"`+signed(id, "2", k, parts[3])+`"`,
				`,"v":"`+signed("other-run", w, k, parts[3])+`"`,
				`,"v":"`+strings.Join([]string{id, w, k, parts[3], strings.ToUpper(c)}, "/")+`"`,
				`,"v":"`+strings.Join([]string{id, w, k, parts[3], c}, "/")+`/"`,
				`,"v":"`+strings.Join([]string{id, w, k, parts[3], "00000000"}, "/")+`"`,
			))
		})
	}},
	{"remove a field", func(r *rand.Rand, l []string) []string {
		return onLine(r, l, anyField, func(line string) string {
			return replaceOne(r, line, anyField, func([]string) string { return "" })
		})
	}},
	{"repeat a field", func(r *rand.Rand, l []string) []string {
		return onLine(r, l, anyField, func(line string) string {
			return replaceOne(r, line, anyField, func(m []string) string { return m[0] + m[0] })
		})
	}},
	{"rename a field", func(r *rand.Rand, l []string) []string {
		return onLine(r, l, fieldName, func(line string) string {
			return replaceOne(r, line, fieldName, func(m []string) string { return `"` + strings.ToUpper(m[1]) + `":` })
		})
	}},
	{"add a field", func(r *rand.Rand, l []string) []string {
		i := r.IntN(len(l))
		if rest, ok := strings.CutSuffix(l[i], "}"); ok {
			l[i] = rest + pick(r, `,"x":1`, `,"x":{"t":-1,"t":2}`, `,"T":5`, `,"W":9`, `,"V":"x"`, `,"E":"end"`, `,"E":"crash"`, `,"S":"failed"`, `,"x":[1,{"e":2}]`, `,"x":`+strings.Repeat("[", 2000)+strings.Repeat("]", 2000), `,"w":9`, `,"n":"soon"`, `,"v":5`, `,"err":5`, `,"err":"x"`,
				`,"err":null`, `,"note":null`, `,"v":null`, `,"x":null`, `,"\udc00":1`, `,"x":"\ud83d\ude00"`,
				`,"s":"done"`, `,"run":null`, `,"e":"beat"`, `,"x":NaN`, `,"x":1e400`, `,"x":"\ud800"`, `,`) + "}"
		}
		return l
	}},
	{"change what happened", func(r *rand.Rand, l []string) []string {
		i := r.IntN(len(l))
		to := pick(r, "start", "send", "ok", "unknown", "crash", "crashed", "read", "beat", "end", "note", "OK", "")
		l[i] = kindField.ReplaceAllString(l[i], `"e":"`+to+`"`)
		return l
	}},
	{"change how it ended", func(r *rand.Rand, l []string) []string {
		return onLine(r, l, endField, func(line string) string {
			return endField.ReplaceAllString(line, pick(r, `"s":"stuck"`, `"s":"failed"`, `"s":"done"`, `"s":"gone"`, `"s":1`))
		})
	}},
	{"add a line", func(r *rand.Rand, l []string) []string {
		t := "0"
		if m := timeField.FindStringSubmatch(l[r.IntN(len(l))]); m != nil {
			t = m[1]
		}
		return slices.Insert(l, r.IntN(len(l)+1), pick(r,
			`{"t":`+t+`,"e":"note","err":"x"}`, `{"e":"later"}`, `{"t":99000000000000,"e":"later"}`,
			`{"t":`+t+`,"e":"beat"}`, `{"t":`+t+`,"e":"crash"}`, `{"t":`+t+`,"e":"crashed"}`,
			`{"t":`+t+`,"e":"end","s":"done"}`, ``, ` `, `{}`, `[]`, `null`, "\xff", `{"t":`+t+`,"e":"beat"} {}`))
	}},
	{"add space or odd bytes", func(r *rand.Rand, l []string) []string {
		i := r.IntN(len(l))
		at := r.IntN(len(l[i]) + 1)
		l[i] = pick(r, " "+l[i], l[i]+" ", l[i]+"\r", "\ufeff"+l[i], l[i]+"x", l[i][:at]+pick(r, "\x00", "\t", "\xff", "\xed\xa0\x80", `\`, `"`, " ")+l[i][at:])
		return l
	}},
	{"drop everything like a line", func(r *rand.Rand, l []string) []string {
		// Every line of one writer, key, read or kind.
		m := groupField.FindAllString(l[r.IntN(len(l))], -1)
		if len(m) == 0 {
			return l
		}
		like := m[r.IntN(len(m))]
		return slices.DeleteFunc(l, func(line string) bool {
			return strings.Contains(line, like+",") || strings.Contains(line, like+"}")
		})
	}},
	{"drop a stretch", func(r *rand.Rand, l []string) []string {
		i := r.IntN(len(l))
		return slices.Delete(l, i, min(i+1+r.IntN(30), len(l)))
	}},
	{"take a writer out", func(r *rand.Rand, l []string) []string {
		// With one writer fewer the run can still be valid, and the median changes.
		m := writersField.FindStringSubmatch(l[0])
		if m == nil {
			return l
		}
		writers, _ := strconv.Atoi(m[1])
		last := `"w":` + strconv.Itoa(writers)
		l = slices.DeleteFunc(l, func(line string) bool {
			return strings.Contains(line, last+",") || strings.Contains(line, last+"}")
		})
		l[0] = strings.Replace(l[0], m[0], `"writers":`+strconv.Itoa(writers-1), 1)
		return l
	}},
	{"call the run something else", func(r *rand.Rand, l []string) []string {
		// The values have the run's id in them, so their checksums change too.
		m := idField.FindStringSubmatch(l[0])
		if m == nil {
			return l
		}
		old, id := m[1], pick(r, "a/b", "\u00e9", "é", "", "1", "a b", "run/1/1/1")
		spelled := id
		if id == "\u00e9" {
			spelled = "é" // the same letter, written two ways in the file
		}
		l[0] = strings.Replace(l[0], m[0], `"id":"`+id+`"`, 1)
		for i, line := range l {
			if v := valueField.FindStringSubmatch(line); v != nil {
				parts := strings.Split(v[1], "/")
				if len(parts) == 5 && parts[0] == old {
					l[i] = strings.Replace(line, v[1], signed(spelled, parts[1], parts[2], parts[3]), 1)
				}
			}
		}
		return l
	}},
	{"spell a letter as an escape", func(r *rand.Rand, l []string) []string {
		i := r.IntN(len(l))
		var at []int
		for j := range len(l[i]) - 1 {
			if l[i][j] == '"' && l[i][j+1] >= 'a' && l[i][j+1] <= 'z' {
				at = append(at, j+1)
			}
		}
		if len(at) > 0 {
			j := at[r.IntN(len(at))]
			l[i] = fmt.Sprintf(`%s\u%04x%s`, l[i][:j], l[i][j], l[i][j+1:])
		}
		return l
	}},
	{"end lines the Windows way", func(r *rand.Rand, l []string) []string {
		for i := range l {
			l[i] += "\r"
		}
		return l
	}},
	{"read once more", func(r *rand.Rand, l []string) []string {
		// A third read, usually late enough and sometimes finding less.
		last := len(l) - 1
		m := timeField.FindStringSubmatch(l[last])
		if m == nil {
			return l
		}
		end, _ := strconv.ParseInt(m[1], 10, 64)
		at := end + pick[int64](r, 60_000_000_000, 60_000_000_000, 0)
		p := pick(r, "3", "3", "3", "4")
		var again []string
		for _, line := range l {
			if strings.Contains(line, `"p":2,`) {
				line = timeField.ReplaceAllString(line, `"t":`+strconv.FormatInt(at, 10))
				line = strings.Replace(line, `"p":2,`, `"p":`+p+`,`, 1)
				if r.IntN(8) == 0 {
					line = valueField.ReplaceAllString(line, "")
				}
				again = append(again, line)
			}
		}
		// Beats all the way, or the run counts as frozen.
		for t := end; t < at; t += 1_000_000_000 {
			again = append(again, `{"t":`+strconv.FormatInt(t, 10)+`,"e":"beat"}`)
		}
		l[last] = timeField.ReplaceAllString(l[last], `"t":`+strconv.FormatInt(at, 10))
		return slices.Insert(l, last, again...)
	}},
}

var (
	numberField  = regexp.MustCompile(`"(t|w|k|n|p|writers|reread)":(\d+)`)
	timeField    = regexp.MustCompile(`"t":(\d+)`)
	valueField   = regexp.MustCompile(`,"v":"([^"]*)"`)
	anyField     = regexp.MustCompile(`"(t|e|w|k|n|p|v|s|id|err|note|writers|reread)":("[^"]*"|\d+),?`)
	fieldName    = regexp.MustCompile(`"(t|e|w|k|n|p|v|s|id|run|settings|writers|reread)":`)
	kindField    = regexp.MustCompile(`"e":"[^"]*"`)
	endField     = regexp.MustCompile(`"s":"[^"]*"`)
	writersField = regexp.MustCompile(`"writers":(\d+)`)
	idField      = regexp.MustCompile(`"id":"([^"]*)"`)
	groupField   = regexp.MustCompile(`"(e":"[a-z]+"|w":\d+|k":\d+|p":\d+)`)
)

func pick[T any](r *rand.Rand, from ...T) T { return from[r.IntN(len(from))] }

// signed is a value with the right checksum, whatever it says.
func signed(id, w, k, n string) string {
	text := id + "/" + w + "/" + k + "/" + n
	return fmt.Sprintf("%s/%08x", text, crc32.ChecksumIEEE([]byte(text)))
}

// onLine changes one random line among those that match. Picking any line would
// nearly always hit a send or a beat.
func onLine(r *rand.Rand, l []string, match *regexp.Regexp, change func(string) string) []string {
	var found []int
	for i, line := range l {
		if match.MatchString(line) {
			found = append(found, i)
		}
	}
	if len(found) > 0 {
		i := found[r.IntN(len(found))]
		l[i] = change(l[i])
	}
	return l
}

// replaceOne changes one random match in a line.
func replaceOne(r *rand.Rand, line string, match *regexp.Regexp, to func([]string) string) string {
	all := match.FindAllStringSubmatchIndex(line, -1)
	at := all[r.IntN(len(all))]
	groups := make([]string, len(at)/2)
	for i := range groups {
		groups[i] = line[at[2*i]:at[2*i+1]]
	}
	return line[:at[0]] + to(groups) + line[at[1]:]
}

// damage returns a damaged copy of a valid log, and what was done to it.
func damage(r *rand.Rand, log []byte) ([]byte, string) {
	lines := strings.Split(strings.TrimSuffix(string(log), "\n"), "\n")
	var did []string
	for range pick(r, 1, 1, 1, 1, 2, 2, 3) {
		d := damages[r.IntN(len(damages))]
		if len(lines) > 0 {
			lines = d.do(r, lines)
			did = append(did, d.name)
		}
	}
	out := []byte(strings.Join(lines, "\n") + "\n")
	if r.IntN(20) == 0 {
		out = out[:r.IntN(len(out))]
		did = append(did, "cut")
	}
	if r.IntN(5) == 0 {
		// Now and then in two parts, which gzip allows.
		at := 0
		if r.IntN(10) == 0 {
			at = r.IntN(len(out) + 1)
		}
		if at > 0 {
			out = append(packed(out[:at]), packed(out[at:])...)
		} else {
			out = packed(out)
		}
		did = append(did, "compress")
		// Only cut or change it. Junk after the end of a gzip file is a difference
		// between the two languages' libraries, not between the checkers.
		switch r.IntN(10) {
		case 0:
			out = out[:r.IntN(len(out))]
			did = append(did, "cut")
		case 1:
			out[r.IntN(len(out))] ^= 1 << r.IntN(8)
			did = append(did, "flip a bit")
		}
	}
	return out, strings.Join(did, ", ")
}

func packed(data []byte) []byte {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	z.Write(data) // writing to memory can't fail
	z.Close()
	return b.Bytes()
}

func unpacked(t *testing.T, path string) []byte {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	z, err := gzip.NewReader(bytes.NewReader(data))
	if err == nil {
		data, err = io.ReadAll(z)
	}
	if err != nil {
		t.Fatal(err)
	}
	return data
}
