package core

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
)

const twoLines = `{"t":1,"e":"send","w":1,"k":1,"n":1}` + "\n" + `{"t":2,"e":"read","w":1,"k":1,"p":1,"v":""}` + "\n"

func TestReadLog(t *testing.T) {
	empty := ""
	want := []Record{{T: 1, E: EvSend, W: 1, K: 1, N: 1}, {T: 2, E: EvRead, W: 1, K: 1, P: 1, V: &empty}}
	got, err := ReadLog(strings.NewReader(twoLines))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v and %v", got, err)
	}

	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	zw.Write([]byte(twoLines))
	zw.Close()
	got, err = ReadLog(bytes.NewReader(zipped.Bytes()))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("compressed: got %+v and %v", got, err)
	}
	for cut := 1; cut < zipped.Len(); cut++ {
		if _, err := ReadLog(bytes.NewReader(zipped.Bytes()[:cut])); !errors.Is(err, ErrCut) {
			t.Errorf("a compressed log cut to %d of %d bytes gave %v", cut, zipped.Len(), err)
		}
	}

	// An empty value and a missing one are different: one is a corrupted key, the
	// other is a key that isn't there.
	got, _ = ReadLog(strings.NewReader(`{"t":2,"e":"read","w":1,"k":1,"p":1}` + "\n"))
	if len(got) != 1 || got[0].V != nil {
		t.Errorf("a read line with no v should have no value, got %+v", got)
	}

	for _, bad := range []string{twoLines[:len(twoLines)-1], twoLines + "{", twoLines + "\n", twoLines + "null x\n", twoLines + "[]\n", twoLines + "null\n", twoLines + "{}\n", twoLines + `{"e":"beat"}` + "\n"} {
		got, err := ReadLog(strings.NewReader(bad))
		if !errors.Is(err, ErrCut) {
			t.Errorf("%q gave %v, want ErrCut", bad, err)
		}
		if len(got) > 2 {
			t.Errorf("%q gave %d records", bad, len(got))
		}
	}
}

// TestWhyALogStops has logs with something else wrong than a line. The reason has to say
// what, or somebody goes looking for a broken line that isn't there.
func TestWhyALogStops(t *testing.T) {
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	zw.Write([]byte(twoLines))
	zw.Close()
	flip := func(at int) io.Reader {
		b := bytes.Clone(zipped.Bytes())
		b[at] ^= 0xff
		return bytes.NewReader(b)
	}
	// Stored as it is, so that one letter of a line can be changed in the file.
	var stored bytes.Buffer
	zw, _ = gzip.NewWriterLevel(&stored, gzip.NoCompression)
	zw.Write([]byte(twoLines))
	zw.Close()
	folder, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()
	for name, c := range map[string]struct {
		log     io.Reader
		damaged bool
		want    string
	}{
		"a line that's cut off":        {strings.NewReader(twoLines[:len(twoLines)-3]), true, "line 2 has no end"},
		"a wrong checksum":             {flip(zipped.Len() - 8), true, "its compression is broken after line 2"},
		"a wrong length":               {flip(zipped.Len() - 1), true, "its compression is broken after line 2"},
		"a wrong bit in the middle":    {flip(10), true, "its compression is broken after line 0"},
		"a wrong bit inside a line":    {bytes.NewReader(bytes.Replace(stored.Bytes(), []byte(`"p":1`), []byte(`"p";1`), 1)), true, "its compression is broken after line 1"},
		"compressed and then cut off":  {bytes.NewReader(zipped.Bytes()[:zipped.Len()-4]), true, "its compression is broken after line 2"},
		"something after the last one": {io.MultiReader(bytes.NewReader(zipped.Bytes()), strings.NewReader("\n")), true, "its compression is broken after line 2"},
		"a disk that fails":            {io.MultiReader(strings.NewReader(twoLines), iotest.ErrReader(&fs.PathError{Op: "read", Path: "/home/me/a.jsonl", Err: syscall.EIO})), false, "can't be read after line 2: " + syscall.EIO.Error()},
		"a folder":                     {folder, false, "can't be read after line 0: " + syscall.EISDIR.Error()},
	} {
		_, err := ReadLog(c.log)
		if err == nil || !strings.HasSuffix(err.Error(), c.want) || errors.Is(err, ErrCut) != c.damaged {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
}

// TestBrokenLines has lines that break the table in DESIGN.md. The golden logs have
// more of them.
func TestBrokenLines(t *testing.T) {
	for what, line := range map[string]string{
		"an end that doesn't say how":           `{"t":5,"e":"end"}`,
		"a reason that isn't text":              `{"t":5,"e":"end","s":"failed","err":7}`,
		"a time that isn't only digits":         `{"t":-0,"e":"beat"}`,
		"a start without the number of writers": `{"t":0,"e":"start","run":{"id":"x","settings":{"reread":60000000000}}}`,
		"a start that isn't at 0":               `{"t":1,"e":"start","run":{"id":"x","settings":{"writers":1,"reread":60000000000}}}`,
	} {
		if recs, err := ReadLog(strings.NewReader(line + "\n")); !errors.Is(err, ErrCut) || len(recs) > 0 {
			t.Errorf("%s was read as %+v with the error %v, want no line and ErrCut", what, recs, err)
		}
	}
}
