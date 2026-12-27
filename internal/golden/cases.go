package golden

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"hash/crc32"
	"slices"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Cases returns every golden log.
func Cases() []Case {
	type c struct {
		name, shows string
		want        Want
		change      func(*scene)
	}
	var out []Case
	for _, c := range []c{
		{"clean", "nothing is lost", fine, func(s *scene) {}},
		{"missing", "every confirmed write on a missing key is lost", lost(1, core.Write{W: 2, K: 2, N: 4}, core.Write{W: 2, K: 2, N: 5}), func(s *scene) {
			s.found(1, 2, 2, 0)
			s.found(2, 2, 2, 0)
		}},
		{"both-keys", "one writer lost writes on two of its keys", lost(2, core.Write{W: 1, K: 1, N: 1}, core.Write{W: 1, K: 1, N: 2}, core.Write{W: 1, K: 2, N: 4}, core.Write{W: 1, K: 2, N: 5}), func(s *scene) {
			s.found(2, 1, 1, 0)
			s.found(2, 1, 2, 0)
		}},
		{"older", "a key holds an older value, so only the newer confirmed write is lost", lost(1, core.Write{W: 1, K: 2, N: 5}), func(s *scene) {
			s.found(1, 1, 2, 4)
			s.found(2, 1, 2, 4)
		}},
		{"unknown-saved", "a newer value from an unknown write isn't a loss", fine, func(s *scene) {
			s.found(1, 1, 1, 3)
			s.found(2, 1, 1, 3)
		}},
		{"unknown-only", "a key with no confirmed write can't lose anything", with(fine, func(w *Want) {
			w.Unknown++
			w.Confirmed++
			w.Keys++
			// Writer 1 has a second gap of 4.6 seconds.
			w.Total, w.Writers = 7500*ms, downtimes(4600, 5500, 7500)
		}), func(s *scene) {
			s.send(18_000, 1, 3, 6)
			s.unknown(19_000, 1, 3, 6)
			s.found(1, 1, 3, 0)
			s.found(2, 1, 3, 0)
			s.confirm(19_100, 1, 4, 7)
		}},
		{"vanished", "there on the first read and gone on the second is lost", lost(1, core.Write{W: 3, K: 2, N: 4}, core.Write{W: 3, K: 2, N: 5}), func(s *scene) {
			s.found(2, 3, 2, 0)
		}},
		{"late", "gone on the first read and back on the second is late, not lost", late(core.Write{W: 3, K: 2, N: 4}, core.Write{W: 3, K: 2, N: 5}), func(s *scene) {
			s.found(1, 3, 2, 0)
		}},
		{"late-one", "only the newer write was missing on the first read", late(core.Write{W: 3, K: 2, N: 5}), func(s *scene) {
			s.found(1, 3, 2, 4)
		}},
		{"third-read-late", "gone on the second read and back on the third is late, because the last read decides", late(core.Write{W: 3, K: 2, N: 4}, core.Write{W: 3, K: 2, N: 5}), func(s *scene) {
			s.readAgain(140_000)
			s.found(2, 3, 2, 0)
		}},
		{"late-twice", "gone on two reads and back on the third is still one late write each", late(core.Write{W: 3, K: 2, N: 4}, core.Write{W: 3, K: 2, N: 5}), func(s *scene) {
			s.readAgain(140_000)
			s.found(1, 3, 2, 0)
			s.found(2, 3, 2, 0)
		}},
		{"third-read-lost", "there twice and gone on the third read is lost", lost(1, core.Write{W: 3, K: 2, N: 4}, core.Write{W: 3, K: 2, N: 5}), func(s *scene) {
			s.readAgain(140_000)
			s.found(3, 3, 2, 0)
		}},
		{"third-read-both", "on one key, one write was only gone for a while and a newer one for good", with(lost(1, core.Write{W: 3, K: 2, N: 5}), func(w *Want) { w.Late, w.LateWrites = 1, []core.Write{{W: 3, K: 2, N: 4}} }), func(s *scene) {
			s.readAgain(140_000)
			s.found(1, 3, 2, 0)
			s.found(3, 3, 2, 4)
		}},
		{"corrupted", "one wrong letter means nothing that was sent came back", lost(1, core.Write{W: 1, K: 1, N: 1}, core.Write{W: 1, K: 1, N: 2}), func(s *scene) {
			v := []byte(core.Value(s.id, core.Write{W: 1, K: 1, N: 2}))
			v[0] ^= 1
			s.text(2, 1, 1, string(v))
		}},
		{"corrupted-number", "a changed write number doesn't match the checksum", lost(1, core.Write{W: 1, K: 1, N: 1}, core.Write{W: 1, K: 1, N: 2}), func(s *scene) {
			s.text(2, 1, 1, string(bytes.Replace([]byte(core.Value(s.id, core.Write{W: 1, K: 1, N: 2})), []byte("/2/"), []byte("/3/"), 1)))
		}},
		{"wrong-key", "a value that belongs to another key counts as nothing", lost(1, core.Write{W: 2, K: 1, N: 1}, core.Write{W: 2, K: 1, N: 2}), func(s *scene) {
			s.text(1, 2, 1, core.Value(s.id, core.Write{W: 3, K: 1, N: 2}))
			s.text(2, 2, 1, core.Value(s.id, core.Write{W: 3, K: 1, N: 2}))
		}},
		{"own-other-key", "a value from another key of the same writer counts as nothing", lost(1, core.Write{W: 1, K: 1, N: 1}, core.Write{W: 1, K: 1, N: 2}), func(s *scene) {
			s.text(2, 1, 1, core.Value(s.id, core.Write{W: 1, K: 2, N: 4}))
		}},
		{"other-run", "a value from another run counts as nothing", lost(1, core.Write{W: 1, K: 1, N: 1}, core.Write{W: 1, K: 1, N: 2}), func(s *scene) {
			s.text(2, 1, 1, core.Value("fake-default-failover-0002", core.Write{W: 1, K: 1, N: 2}))
		}},
		{"checksum-capitals", "a checksum is written in lower case, so in capitals it's not what was sent", lost(1, core.Write{W: 1, K: 1, N: 1}, core.Write{W: 1, K: 1, N: 2}), func(s *scene) {
			s.text(2, 1, 1, s.id+"/1/1/2/1813B340")
		}},
		{"checksum-zero", "the checksum of writer 1's second write begins with a 0", fine, func(s *scene) {
			s.id = "fake-default-failover-0024"
			for id := range s.reads {
				s.found(id[0], id[1], id[2], map[int]int{1: 2, 2: 5}[id[2]])
			}
		}},
		{"never-sent", "a read finds a write that the log never sent, so the log has a hole", invalid, func(s *scene) {
			s.text(2, 2, 1, core.Value(s.id, core.Write{W: 2, K: 1, N: 9}))
		}},
		{"sent-elsewhere", "a read finds a write on a key that the log didn't send it to", invalid, func(s *scene) {
			s.text(1, 2, 1, core.Value(s.id, core.Write{W: 2, K: 1, N: 4}))
		}},
		{"huge-number", "a value with the right checksum holds a number far higher than any write", invalid, func(s *scene) {
			text := core.Key(s.id, 2, 1) + "/9223372036854775808"
			s.text(2, 2, 1, fmt.Sprintf("%s/%08x", text, crc32.ChecksumIEEE([]byte(text))))
		}},
		{"empty-value", "a key that is there but empty counts as nothing", lost(1, core.Write{W: 2, K: 1, N: 1}, core.Write{W: 2, K: 1, N: 2}), func(s *scene) {
			s.text(2, 2, 1, "")
		}},
		{"two-keys", "losses on different keys add up", lost(2, core.Write{W: 1, K: 2, N: 5}, core.Write{W: 3, K: 2, N: 4}, core.Write{W: 3, K: 2, N: 5}), func(s *scene) {
			s.found(2, 1, 2, 4)
			s.found(2, 3, 2, 0)
		}},
		{"even-writers", "with four writers the median is the average of the middle two", with(fine, func(w *Want) {
			w.Confirmed, w.Unknown, w.Keys, w.Downtime, w.Total = 16, 4, 8, 6250*ms, 6250*ms
			w.Writers = downtimes(4500, 5500, 7500, 7000)
		}), func(s *scene) {
			// Writer 4 is down for 7 seconds, so the middle two are 5.5 and 7.
			s.writers = 4
			s.confirm(9_000, 4, 1, 1)
			s.confirm(9_500, 4, 1, 2)
			s.send(10_010, 4, 1, 3)
			s.unknown(11_010, 4, 1, 3)
			s.confirm(16_500, 4, 2, 4)
			s.confirm(17_000, 4, 2, 5)
		}},
		{"rounded-down", "the average of the middle two ends in half a nanosecond, which is rounded down", with(fine, func(w *Want) {
			w.Confirmed, w.Unknown, w.Keys, w.Downtime, w.Total = 16, 4, 8, 6_250_000_001, 6_250_000_001
			w.Writers = append(downtimes(4500, 5500, 7500), 7_000_000_003)
		}), func(s *scene) {
			// Writer 4 is down for 7.000000003 seconds.
			s.writers = 4
			s.confirm(9_000, 4, 1, 1)
			s.confirm(9_500, 4, 1, 2)
			s.send(10_010, 4, 1, 3)
			s.unknown(11_010, 4, 1, 3)
			s.confirm(16_500, 4, 2, 4)
			s.confirm(17_000, 4, 2, 5)
			s.raw = change(`{"t":16510000000,"e":"ok"`, `{"t":16510000003,"e":"ok"`)
		}},
		{"gap-before", "a longer gap that ended before the crash command doesn't count", with(fine, func(w *Want) { w.Confirmed += 3 }), func(s *scene) {
			// Every writer's first write moves to 0.5 seconds, 8.5 seconds before the next.
			for w := 1; w <= 3; w++ {
				s.drop(func(r core.Record) bool { return r.W == w && r.N > 0 })
				back := map[int]int{1: 14_000, 2: 15_000, 3: 17_000}[w]
				s.confirm(500, w, 1, 1)
				s.confirm(9_000, w, 1, 2)
				s.confirm(9_500, w, 1, 3)
				s.send(10_010, w, 1, 4)
				s.unknown(11_010, w, 1, 4)
				s.confirm(back, w, 2, 5)
				s.confirm(back+500, w, 2, 6)
			}
		}},
		{"second-gap", "the longest gap counts even if it isn't the first one after the crash command", with(fine, func(w *Want) {
			w.Confirmed++
			w.Downtime, w.Worst, w.Writers = 7500*ms, 20_000*ms, downtimes(20_000, 5500, 7500)
		}), func(s *scene) {
			// Writer 1 stops again for 20 seconds after it came back.
			s.confirm(34_500, 1, 2, 6)
			s.readAt, s.endAt = []int{0, 40_000, 100_000}, 101_000
		}},
		{"away-twice", "a database that goes away twice has the longer outage as its downtime and both in its total", with(fine, func(w *Want) {
			w.Confirmed, w.Unknown, w.Keys = 15, 6, 9
			w.Downtime, w.Worst, w.Total, w.Writers = 6500*ms, 7500*ms, 11_600*ms, downtimes(6100, 6500, 7500)
		}), func(s *scene) {
			// The second outage takes 6.1, 6.5 and 4.1 seconds, so the totals are 10.6,
			// 12 and 11.6.
			for w, last := range map[int]int{1: 14_510, 2: 15_510, 3: 17_510} {
				s.send(last+490, w, 2, 6)
				s.unknown(last+1490, w, 2, 6)
				back := last + map[int]int{1: 6100, 2: 6500, 3: 4100}[w]
				s.send(back-10, w, 3, 7)
				s.ok(back, w, 3, 7)
			}
			s.readAt, s.endAt = []int{0, 40_000, 100_000}, 101_000
		}},
		{"two-unknowns", "a gap with two unknown writes in it counts once in the total", with(fine, func(w *Want) { w.Unknown++ }), func(s *scene) {
			// Writer 1 tries at 12 seconds too, and is back at 14.01 as before.
			s.drop(func(r core.Record) bool { return r.W == 1 && r.K == 2 })
			s.send(12_000, 1, 2, 4)
			s.unknown(13_000, 1, 2, 4)
			s.found(1, 1, 2, 0)
			s.found(2, 1, 2, 0)
			s.confirm(14_000, 1, 3, 5)
			s.confirm(14_500, 1, 3, 6)
		}},
		{"late-proof", "the proof came when two writers were back already, and downtime doesn't care", fine, func(s *scene) {
			s.drop(is(core.EvCrashed))
			s.at(16_000, core.Record{E: core.EvCrashed, Note: "the pretend database went down and came back"})
		}},
		{"in-flight", "a write that was sent before the crash command and confirmed after it ends one gap and begins the next", with(fine, func(w *Want) {
			w.Confirmed++
			w.Downtime, w.Total, w.Writers = 5005*ms, 5005*ms, downtimes(4500, 5005, 7500)
		}), func(s *scene) {
			s.drop(func(r core.Record) bool { return r.W == 2 && r.N >= 3 })
			s.send(9_990, 2, 1, 3)
			s.ok(10_005, 2, 1, 3)
			s.send(10_015, 2, 1, 4)
			s.unknown(11_015, 2, 1, 4)
			s.confirm(15_000, 2, 2, 5)
			s.confirm(15_500, 2, 2, 6)
		}},
		{"ok-at-crash", "a gap that ends at the very moment of the crash command doesn't end after it", with(fine, func(w *Want) { w.Worst, w.Writers = 7010*ms, downtimes(4500, 5500, 7010) }), func(s *scene) {
			// Writer 3 has a gap of 9.49 seconds up to the crash command and one of
			// 7.01 seconds after it.
			s.drop(func(r core.Record) bool { return r.W == 3 && r.N > 0 && r.N <= 2 })
			s.confirm(500, 3, 1, 1)
			s.send(9_500, 3, 1, 2)
			s.ok(10_000, 3, 1, 2)
		}},
		{"untouched", "writer 2 never had an unknown write, so the crash didn't reach it", with(fine, func(w *Want) {
			w.Unknown, w.Downtime, w.Total, w.Untouched, w.Writers = 2, 5490*ms, 4500*ms, 1, downtimes(4500, 5490, 7500)
		}), func(s *scene) {
			// Its longest gap is 5.49 seconds, but there's no unknown write in it.
			s.drop(func(r core.Record) bool { return r.W == 2 && r.N >= 3 })
			s.confirm(14_990, 2, 2, 3)
			s.confirm(15_500, 2, 2, 4)
		}},
		{"two-untouched", "two writers never had an unknown write", with(fine, func(w *Want) { w.Unknown, w.Total, w.Untouched = 1, 0, 2 }), func(s *scene) {
			for w, back := range map[int]int{1: 14_000, 2: 15_000} {
				s.drop(func(r core.Record) bool { return r.W == w && r.N >= 3 })
				s.confirm(back, w, 2, 3)
				s.confirm(back+500, w, 2, 4)
			}
		}},
		{"on-its-way", "a write was sent before the crash command and timed out after it, so its writer noticed the crash", fine, func(s *scene) {
			s.drop(func(r core.Record) bool { return r.W == 2 && r.N == 3 })
			s.send(9_990, 2, 1, 3)
			s.unknown(10_990, 2, 1, 3)
		}},
		{"unknown-at-crash", "an unknown write at the very moment of the crash command isn't before it, and not after it either", with(fine, func(w *Want) { w.Untouched = 1 }), func(s *scene) {
			s.drop(func(r core.Record) bool { return r.W == 2 && r.N == 3 })
			s.send(9_600, 2, 1, 3)
			s.unknown(10_000, 2, 1, 3)
		}},
		{"note", "lines with another e are skipped", fine, func(s *scene) {
			s.at(12_000, core.Record{E: core.EvNote, W: 1, Err: "connection refused"})
			s.at(12_500, core.Record{E: "something-new", W: 9, K: 9, N: 9})
		}},
		{"odd-note", "a line with another e is skipped, whatever its fields hold", fine, func(s *scene) {
			s.raw = change(`{"t":13000000000,"e":"crashed"`, `{"t":12500000000,"e":"later","n":"soon","w":-1}`+"\n"+`{"t":13000000000,"e":"crashed"`)
		}},
		{"extra-field", "a field that isn't in the table for that line is skipped, whatever it holds", fine, func(s *scene) {
			s.raw = change(`"e":"crash"}`, `"e":"crash","n":"x"}`)
		}},
		{"skipped-capital", "an E on a line that gets skipped isn't its e", fine, func(s *scene) {
			s.raw = change(`{"t":13000000000,"e":"crashed"`, `{"t":12500000000,"e":"note","E":"crash"}`+"\n"+`{"t":13000000000,"e":"crashed"`)
		}},
		{"null-value", "a v that's null means the key wasn't there", lost(1, core.Write{W: 3, K: 2, N: 4}, core.Write{W: 3, K: 2, N: 5}), func(s *scene) {
			s.found(2, 3, 2, 0)
			s.raw = change(`"w":3,"k":2,"p":2}`, `"w":3,"k":2,"p":2,"v":null}`)
		}},
		{"zero-in-front", "a value says 05 instead of 5, so it isn't one that was written, although its checksum is right", lost(1, core.Write{W: 3, K: 2, N: 4}, core.Write{W: 3, K: 2, N: 5}), func(s *scene) {
			text := core.Key(s.id, 3, 2) + "/05"
			s.text(2, 3, 2, fmt.Sprintf("%s/%08x", text, crc32.ChecksumIEEE([]byte(text))))
		}},
		{"plus-in-front", "a value says +5 instead of 5, so it isn't one that was written, although its checksum is right", lost(1, core.Write{W: 3, K: 2, N: 4}, core.Write{W: 3, K: 2, N: 5}), func(s *scene) {
			text := core.Key(s.id, 3, 2) + "/+5"
			s.text(2, 3, 2, fmt.Sprintf("%s/%08x", text, crc32.ChecksumIEEE([]byte(text))))
		}},
		{"ten-writes", "write 10 is newer than write 9", with(fine, func(w *Want) { w.Confirmed += 5 }), func(s *scene) {
			for n := 6; n <= 10; n++ {
				s.confirm(17_390+100*n, 1, 2, n)
			}
		}},
		{"no-err", "an unknown write may leave out why", fine, func(s *scene) {
			s.raw = change(`"n":3,"err":"timed out"}`, `"n":3}`)
		}},
		{"no-note", "the proof may leave out what it was", fine, func(s *scene) {
			s.raw = change(`,"note":"the pretend database went down and came back"`, "")
		}},
		{"out-of-order", "the crash line is further down than lines that came after it", fine, func(s *scene) {
			crash, proof := `{"t":10000000000,"e":"crash"}`+"\n", `{"t":13000000000,"e":"crashed"`
			s.raw = func(b []byte) []byte { return change(proof, crash+proof)(change(crash, "")(b)) }
		}},
		{"reads-out-of-order", "a line of the second read is further up than the first read, and the second one still decides", lost(1, core.Write{W: 3, K: 2, N: 4}, core.Write{W: 3, K: 2, N: 5}), func(s *scene) {
			s.found(2, 3, 2, 0)
			first, second := `{"t":20000000000,"e":"read"`, `{"t":80000000000,"e":"read","w":3,"k":2,"p":2}`+"\n"
			s.raw = func(b []byte) []byte { return change(first, second+first)(change(second, "")(b)) }
		}},
		{"proof-at-crash", "the crash was proven at the very moment the crash command was sent, which isn't before it", fine, func(s *scene) {
			s.drop(is(core.EvCrashed))
			s.at(10_000, core.Record{E: core.EvCrashed})
		}},
		{"result-at-read", "the last write was confirmed at the very moment the first read began, which isn't after it", with(fine, func(w *Want) { w.Confirmed++ }), func(s *scene) {
			s.confirm(19_990, 3, 2, 6)
		}},
		{"compressed", "the log is a gzip file", fine, func(s *scene) {
			s.raw = func(b []byte) []byte {
				var z bytes.Buffer
				// Without real compression, so another version of Go makes the same file.
				w, _ := gzip.NewWriterLevel(&z, gzip.NoCompression)
				_, _ = w.Write(b)
				_ = w.Close()
				return z.Bytes()
			}
		}},
		{"reread-30", "the start line says 30 seconds between two reads, and that's what counts", fine, func(s *scene) {
			s.readAt, s.endAt = []int{0, 20_000, 50_000}, 51_000
			s.raw = change(`"reread":60000000000`, `"reread":30000000000`)
		}},
		{"stuck", "the database never settled, so nothing is known about lost writes", stuck, neverBack},
		{"stuck-missing", "a stuck run was read back once, and two confirmed writes were gone", with(stuck, func(w *Want) { w.Missing = 2 }), func(s *scene) {
			s.drop(is(core.EvCrashed))
			for id := range s.reads {
				s.hide[id] = id[0] == 2
			}
			s.found(1, 3, 2, 0)
			s.end.S = core.EndStuck
		}},
		{"stuck-after-reads", "everything was read twice, and then the database went away for good", with(stuck, func(w *Want) { w.Missing = 2 }), func(s *scene) {
			s.found(2, 3, 2, 0)
			s.end.S = core.EndStuck
		}},
		{"gave-up-missing", "the tool gave up halfway through its first read, which had already found an old value", with(invalid, func(w *Want) { w.Missing = 1 }), func(s *scene) {
			for id := range s.reads {
				s.hide[id] = id[0] == 2 || id[1] == 3
			}
			s.found(1, 2, 2, 4)
			s.end.S, s.end.Err = core.EndFailed, "proving the crash: it was undone"
		}},
		{"frozen-missing", "the tool froze, and two confirmed writes were gone on the last read", with(invalid, func(w *Want) { w.Missing = 2 }), func(s *scene) {
			s.noBeat = func(ms int) bool { return ms == 12_000 }
			s.found(2, 3, 2, 0)
		}},
		{"hole-missing", "writes are missing, but the log has a hole, so not even that counts", invalid, func(s *scene) {
			s.drop(func(r core.Record) bool { return r.W == 1 && r.K == 2 && r.N == 4 })
			s.found(2, 3, 2, 0)
		}},
		{"damaged-missing", "writes are missing, but the last line was never finished, so not even that counts", invalid, func(s *scene) {
			s.found(2, 3, 2, 0)
			s.raw = func(b []byte) []byte { return b[:len(b)-1] }
		}},
		{"frozen-late", "the tool froze, and the writes that were gone on the first read were back on the last", invalid, func(s *scene) {
			s.noBeat = func(ms int) bool { return ms == 12_000 }
			s.found(1, 3, 2, 0)
		}},
		{"gave-up-before", "two writes were gone on the first read, and the tool gave up before it read their key again", invalid, func(s *scene) {
			s.found(1, 3, 2, 0)
			s.hide[[3]int{2, 3, 1}], s.hide[[3]int{2, 3, 2}] = true, true
			s.end.S, s.end.Err = core.EndFailed, "reading back: too many connections"
		}},
		{"stuck-early-unknown", "a run that was already in trouble before the crash is invalid, even if it got stuck", invalid, func(s *scene) {
			s.drop(func(r core.Record) bool { return r.W == 1 && r.N >= 2 })
			s.send(9_500, 1, 1, 2)
			s.unknown(9_900, 1, 1, 2)
			clear(s.reads)
			s.end.S = core.EndStuck
		}},
		{"stuck-frozen", "it says stuck, but the tool froze during the outage", invalid, func(s *scene) {
			neverBack(s)
			s.noBeat = func(ms int) bool { return ms == 12_000 }
		}},
		{"stuck-no-crash", "it says stuck, but no crash command was sent", invalid, func(s *scene) {
			neverBack(s)
			s.drop(is(core.EvCrash))
		}},
		{"stuck-hole", "it says stuck, but a write was confirmed that was never sent", invalid, func(s *scene) {
			neverBack(s)
			s.drop(func(r core.Record) bool { return r.E == core.EvSend && r.W == 1 && r.N == 2 })
		}},
		{"stuck-no-newline", "it says stuck, but the last line was never finished", invalid, func(s *scene) {
			neverBack(s)
			s.raw = func(b []byte) []byte { return b[:len(b)-1] }
		}},
		{"cut-off", "the last line stops in the middle", invalid, func(s *scene) {
			s.raw = func(b []byte) []byte { return b[:len(b)-9] }
		}},
		{"no-newline", "the last line is whole but was never finished", invalid, func(s *scene) {
			s.raw = func(b []byte) []byte { return b[:len(b)-1] }
		}},
		{"broken-line", "one line in the middle isn't JSON", invalid, func(s *scene) {
			s.raw = change(`{"t":9010000000`, `"t":9010000000`)
		}},
		{"missing-field", "a line doesn't say which write it's about", invalid, func(s *scene) {
			s.raw = change(`{"t":14510000000,"e":"ok","w":1,"k":2,"n":5}`, `{"t":14510000000,"e":"ok","w":1,"k":2}`)
		}},
		{"wrong-type", "a time is written as text", invalid, func(s *scene) {
			s.raw = change(`{"t":9010000000,`, `{"t":"9010000000",`)
		}},
		{"fraction", "a time is written as 9010000000.0", invalid, func(s *scene) {
			s.raw = change(`{"t":9010000000,`, `{"t":9010000000.0,`)
		}},
		{"note-number", "a note is a number", invalid, func(s *scene) {
			s.raw = change(`"note":"the pretend database went down and came back"`, `"note":7`)
		}},
		{"other-end", "the end line says neither done, stuck nor failed", invalid, func(s *scene) { s.end.S = "stopped" }},
		{"no-e", "a line doesn't say what happened", invalid, func(s *scene) {
			s.raw = change(`{"t":13000000000,"e":"crashed"`, `{"t":12500000000}`+"\n"+`{"t":13000000000,"e":"crashed"`)
		}},
		{"empty-line", "there's an empty line in the middle", invalid, func(s *scene) {
			s.raw = change(`{"t":13000000000,"e":"crashed"`, "\n"+`{"t":13000000000,"e":"crashed"`)
		}},
		{"half-beat", "a beat was cut off, and the next line is whole again", invalid, func(s *scene) {
			s.raw = change(`{"t":13000000000,"e":"crashed"`, `{"t":12500000000,"e":"be`+"\n"+`{"t":13000000000,"e":"crashed"`)
		}},
		{"missing-time", "a line doesn't say when it happened, which isn't the same as 0", invalid, func(s *scene) {
			s.raw = change(`{"t":0,"e":"beat"}`, `{"e":"beat"}`)
		}},
		{"capital-field", "a T isn't a t", invalid, func(s *scene) {
			s.raw = change(`{"t":9010000000,"e":"ok","w":1,`, `{"T":9010000000,"e":"ok","w":1,`)
		}},
		{"field-twice", "a line has two times", invalid, func(s *scene) {
			s.raw = change(`{"t":9010000000,"e":"ok","w":1,`, `{"t":9010000000,"t":9010000001,"e":"ok","w":1,`)
		}},
		{"null-number", "a number that's null is missing", invalid, func(s *scene) {
			s.raw = change(`{"t":9010000000,"e":"ok","w":1,"k":1,"n":1}`, `{"t":9010000000,"e":"ok","w":1,"k":1,"n":null}`)
		}},
		{"skipped-twice", "a field that gets skipped holds an object with the same name twice", invalid, func(s *scene) {
			s.raw = change(`{"t":0,"e":"beat"}`, `{"t":0,"e":"beat","x":{"y":1,"y":2}}`)
		}},
		{"half-character", "a field that gets skipped holds half a character", invalid, func(s *scene) {
			s.raw = change(`{"t":0,"e":"beat"}`, `{"t":0,"e":"beat","x":"\ud800"}`)
		}},
		{"minus-zero", "a time is written as -0, and numbers are digits only", invalid, func(s *scene) {
			s.raw = change(`{"t":0,"e":"beat"}`, `{"t":-0,"e":"beat"}`)
		}},
		{"huge-time", "writes are missing, but the end line's time doesn't fit in 64 bits, so not even that counts", invalid, func(s *scene) {
			s.found(2, 3, 2, 0)
			s.raw = change(`{"t":81000000000,"e":"end"`, `{"t":9223372036854775808,"e":"end"`)
		}},
		{"stuck-huge-writers", "it says stuck, but the number of writers doesn't fit in 64 bits", invalid, func(s *scene) {
			neverBack(s)
			s.raw = change(`"writers":3`, `"writers":9223372036854775808`)
		}},
		{"negative-time", "a line is from before the run", invalid, func(s *scene) {
			s.raw = change(`{"t":0,"e":"beat"}`, `{"t":0,"e":"beat"}`+"\n"+`{"t":-1,"e":"beat"}`)
		}},
		{"broken-text", "a note isn't valid UTF-8", invalid, func(s *scene) {
			s.raw = change(`"note":"the pretend`, "\"note\":\"the \xff pretend")
		}},
		{"no-id", "the start line doesn't say which run this is", invalid, func(s *scene) {
			s.raw = change(`"id":"fake-default-failover-0001",`, "")
		}},
		{"no-reread", "the start line doesn't say how long to wait before the second read", invalid, func(s *scene) {
			s.raw = change(`,"reread":60000000000`, "")
		}},
		{"no-end", "the tool was killed between two lines", invalid, func(s *scene) { s.end = nil }},
		{"no-start", "the first line is missing", invalid, func(s *scene) {
			s.raw = func(b []byte) []byte { return b[bytes.IndexByte(b, '\n')+1:] }
		}},
		{"start-second", "a beat comes before the start line", invalid, func(s *scene) {
			beat := []byte(`{"t":0,"e":"beat"}` + "\n")
			s.raw = func(b []byte) []byte { return slices.Concat(beat, bytes.Replace(b, beat, nil, 1)) }
		}},
		{"two-starts", "the start line is there twice", invalid, func(s *scene) {
			s.raw = func(b []byte) []byte { return slices.Concat(b[:bytes.IndexByte(b, '\n')+1], b) }
		}},
		{"start-at-1", "the start line is at 1 instead of 0, although nothing came before it", invalid, func(s *scene) {
			s.noBeat = func(ms int) bool { return ms == 0 }
			s.at(500, core.Record{E: core.EvBeat})
			s.raw = change(`{"t":0,"e":"start"`, `{"t":1,"e":"start"`)
		}},
		{"after-end", "a line comes after the end line", invalid, func(s *scene) {
			s.raw = func(b []byte) []byte { return append(b, []byte(`{"t":81000000001,"e":"beat"}`+"\n")...) }
		}},
		{"note-after-end", "the last line has to be the end line, even if the one after it is only a note", invalid, func(s *scene) {
			s.raw = func(b []byte) []byte { return append(b, []byte(`{"t":81000000001,"e":"note"}`+"\n")...) }
		}},
		{"two-ends", "the tool gave up and then said that it was done", invalid, func(s *scene) {
			s.at(80_500, core.Record{E: core.EvEnd, S: core.EndFailed, Err: "too many connections"})
		}},
		{"late-line", "a line higher up has a later time than the end line", invalid, func(s *scene) {
			s.at(80_500, core.Record{E: core.EvBeat})
			s.raw = change(`{"t":80500000000,"e":"beat"}`, `{"t":80500000000,"e":"beat"}`+"\n"+`{"t":81000000001,"e":"beat"}`)
		}},
		{"late-start", "the start line isn't at 0, so some lines are from before the run", invalid, func(s *scene) {
			s.raw = change(`{"t":0,"e":"start"`, `{"t":500000000,"e":"start"`)
		}},
		{"frozen", "no beat for 2 seconds while the database was down, so the tool may have caused the gap", invalid, func(s *scene) {
			s.noBeat = func(ms int) bool { return ms == 12_000 }
		}},
		{"just-frozen", "one beat comes a millisecond more than a second after the one before", invalid, func(s *scene) {
			s.noBeat = func(ms int) bool { return ms == 12_000 }
			s.at(12_001, core.Record{E: core.EvBeat})
		}},
		{"no-beat-at-start", "the first beat comes after 2 seconds", invalid, func(s *scene) {
			s.noBeat = func(ms int) bool { return ms < 2_000 }
		}},
		{"no-beat-at-end", "the beats stop 2 seconds before the end line", invalid, func(s *scene) {
			s.noBeat = func(ms int) bool { return ms > 79_000 }
		}},
		{"gave-up", "the tool gave up", invalid, func(s *scene) {
			s.end.S, s.end.Err = core.EndFailed, "reading back: too many connections"
		}},
		{"no-crash", "no crash command was sent", invalid, func(s *scene) { s.drop(is(core.EvCrash)) }},
		{"no-proof", "nothing proves that the crash happened", invalid, func(s *scene) { s.drop(is(core.EvCrashed)) }},
		{"two-crashes", "two crash commands in one run", invalid, func(s *scene) { s.at(10_005, core.Record{E: core.EvCrash}) }},
		{"two-proofs", "the crash was proven twice", invalid, func(s *scene) { s.at(20_000, core.Record{E: core.EvCrashed}) }},
		{"proof-first", "the proof came before the crash command", invalid, func(s *scene) {
			s.drop(is(core.EvCrashed))
			s.at(9_900, core.Record{E: core.EvCrashed})
		}},
		{"unknown-at-0", "the very first write was unknown, at the moment the run began", invalid, func(s *scene) {
			s.drop(func(r core.Record) bool { return r.W == 3 })
			delete(s.reads, [3]int{1, 3, 1})
			delete(s.reads, [3]int{2, 3, 1})
			s.send(0, 3, 1, 1)
			s.unknown(0, 3, 1, 1)
			s.confirm(9_000, 3, 2, 2)
			s.confirm(17_000, 3, 2, 3)
			s.found(1, 3, 1, 0)
			s.found(2, 3, 1, 0)
		}},
		{"early-unknown", "a write was unknown before the crash command", invalid, func(s *scene) {
			s.drop(func(r core.Record) bool { return r.W == 3 })
			s.confirm(9_000, 3, 1, 1)
			s.send(9_100, 3, 1, 2)
			s.unknown(9_200, 3, 1, 2)
			s.confirm(9_300, 3, 2, 3)
			s.confirm(17_000, 3, 2, 4)
		}},
		{"late-crash", "the crash command went out at 12 seconds, after the first unknown writes", invalid, func(s *scene) {
			s.drop(is(core.EvCrash))
			s.at(12_000, core.Record{E: core.EvCrash})
		}},
		{"half-read", "one key has no second read", invalid, func(s *scene) { s.hide[[3]int{2, 1, 1}] = true }},
		{"half-first-read", "one key is missing from the first read", invalid, func(s *scene) { s.hide[[3]int{1, 1, 1}] = true }},
		{"unread-unknown", "a key that only had an unknown write has no second read", invalid, func(s *scene) {
			s.send(18_000, 1, 3, 6)
			s.unknown(19_000, 1, 3, 6)
			s.found(1, 1, 3, 0)
			s.confirm(19_100, 1, 4, 7)
		}},
		{"half-third-read", "one key has no third read, although the others do", invalid, func(s *scene) {
			s.readAgain(140_000)
			s.hide[[3]int{3, 1, 1}] = true
		}},
		{"one-read", "everything was read back only once", invalid, func(s *scene) {
			for id := range s.reads {
				s.hide[id] = id[0] == 2
			}
		}},
		{"skipped-read", "there's a read 1 and a read 3 but no read 2, so not even the missing writes count", invalid, func(s *scene) {
			s.found(2, 3, 2, 0)
			s.readAgain(140_000)
			for id := range s.reads {
				s.hide[id] = id[0] == 2
			}
		}},
		{"stuck-skipped-read", "it says stuck, but there's a read 1 and a read 3 and no read 2", invalid, func(s *scene) {
			s.end.S = core.EndStuck
			s.raw = func(b []byte) []byte { return bytes.ReplaceAll(b, []byte(`"p":2`), []byte(`"p":3`)) }
		}},
		{"reads-from-2", "the reads are called 2 and 3, so not even the missing writes count", invalid, func(s *scene) {
			s.found(2, 3, 2, 0)
			s.raw = func(b []byte) []byte {
				b = bytes.ReplaceAll(b, []byte(`"p":2`), []byte(`"p":3`))
				return bytes.ReplaceAll(b, []byte(`"p":1`), []byte(`"p":2`))
			}
		}},
		{"read-twice", "one key was read twice in the same pass", invalid, func(s *scene) {
			s.at(20_000, core.Record{E: core.EvRead, P: 1, W: 1, K: 1, V: s.reads[[3]int{1, 1, 1}]})
		}},
		{"reread-too-soon", "the second read came 59 seconds after the first instead of 60", invalid, func(s *scene) {
			s.readAt[2] = 79_000
		}},
		{"slow-first-read", "the first read took a second, so the next one began only 59 seconds after its end", invalid, func(s *scene) {
			s.moveRead(21_000, 1, 3, 2)
		}},
		{"slow-second-read", "the second read began after 59 seconds and took one more", invalid, func(s *scene) {
			s.moveRead(79_000, 2, 1, 1)
		}},
		{"third-too-soon", "the third read came 59 seconds after the second", invalid, func(s *scene) {
			s.readAgain(139_000)
		}},
		{"write-after-read", "something was written after the first read", invalid, func(s *scene) {
			s.send(25_000, 1, 2, 6)
			s.at(25_010, core.Record{E: core.EvOK, W: 1, K: 2, N: 6})
		}},
		{"late-result", "a write was confirmed after the first read had begun", invalid, func(s *scene) {
			s.send(19_900, 1, 2, 6)
			s.ok(20_100, 1, 2, 6)
		}},
		{"write-in-read", "a write was confirmed while the first read was still going on", invalid, func(s *scene) {
			s.readAt, s.endAt = []int{0, 20_000, 81_000}, 82_000
			s.moveRead(21_000, 1, 3, 2)
			s.confirm(20_490, 1, 2, 6)
			s.found(1, 1, 2, 5)
		}},
		{"write-0", "a key holds write 0 with the right checksum, but writes count from 1", invalid, func(s *scene) {
			s.text(2, 3, 2, core.Value(s.id, core.Write{W: 3, K: 2}))
		}},
		{"read-0", "there's a read 0, so the log contradicts itself and not even the missing writes count", invalid, func(s *scene) {
			s.found(2, 3, 2, 0)
			s.raw = change(`"w":1,"k":1,"p":1,`, `"w":1,"k":1,"p":0,`)
		}},
		{"read-unsent", "a key was read back that nobody wrote", invalid, func(s *scene) { s.found(1, 1, 7, 0) }},
		{"never-back", "writer 2 never confirmed another write", invalid, func(s *scene) {
			s.drop(func(r core.Record) bool { return r.W == 2 && r.K == 2 })
			delete(s.reads, [3]int{1, 2, 2})
			delete(s.reads, [3]int{2, 2, 2})
		}},
		{"early-quitter", "writer 2 stopped before the crash command, without any trouble", invalid, func(s *scene) {
			s.drop(func(r core.Record) bool { return r.W == 2 && r.N >= 3 })
			delete(s.reads, [3]int{1, 2, 2})
			delete(s.reads, [3]int{2, 2, 2})
		}},
		{"quit-at-crash", "writer 2's last write was confirmed at the very moment of the crash command, which isn't after it", invalid, func(s *scene) {
			s.drop(func(r core.Record) bool { return r.W == 2 && r.N >= 2 })
			delete(s.reads, [3]int{1, 2, 2})
			delete(s.reads, [3]int{2, 2, 2})
			s.confirm(9_990, 2, 1, 2)
		}},
		{"began-at-crash", "writer 2's first write was confirmed at the very moment of the crash command, which isn't before it", invalid, func(s *scene) {
			s.drop(func(r core.Record) bool { return r.W == 2 })
			s.confirm(9_990, 2, 1, 1)
			s.send(10_010, 2, 1, 2)
			s.unknown(11_010, 2, 1, 2)
			s.confirm(15_000, 2, 2, 3)
			s.confirm(15_500, 2, 2, 4)
		}},
		{"late-starter", "writer 3 only began after the crash command", invalid, func(s *scene) {
			s.drop(func(r core.Record) bool { return r.W == 3 })
			s.send(10_010, 3, 1, 1)
			s.unknown(11_010, 3, 1, 1)
			s.found(1, 3, 1, 0)
			s.found(2, 3, 1, 0)
			s.confirm(17_000, 3, 2, 2)
			s.confirm(17_500, 3, 2, 3)
		}},
		{"one-last-ok", "writer 2 had one more write confirmed right after the crash command and then never came back", invalid, func(s *scene) {
			s.drop(func(r core.Record) bool { return r.W == 2 && r.N >= 3 })
			s.confirm(10_010, 2, 1, 3)
			s.send(10_030, 2, 1, 4)
			s.unknown(11_030, 2, 1, 4)
			delete(s.reads, [3]int{1, 2, 2})
			delete(s.reads, [3]int{2, 2, 2})
		}},
		{"extra-writer", "there's a writer 4 in a run with three writers", invalid, func(s *scene) {
			s.confirm(9_000, 4, 1, 1)
			s.confirm(18_000, 4, 1, 2)
		}},
		{"writer-0", "there's a writer 0, but writers count from 1", invalid, func(s *scene) {
			// A record leaves out a 0, so it's writer 9 until the log is done.
			s.confirm(9_000, 9, 1, 1)
			s.confirm(18_000, 9, 1, 2)
			for p := 1; p <= 2; p++ {
				s.text(p, 9, 1, core.Value(s.id, core.Write{K: 1, N: 2}))
			}
			s.raw = func(b []byte) []byte { return bytes.ReplaceAll(b, []byte(`"w":9,`), []byte(`"w":0,`)) }
		}},
		{"never-started", "writer 4 should be there but never wrote", invalid, func(s *scene) { s.writers = 4 }},
		{"ok-unsent", "a write was confirmed that was never sent", invalid, func(s *scene) {
			s.at(18_000, core.Record{E: core.EvOK, W: 1, K: 2, N: 6})
		}},
		{"ok-other-key", "a write was sent to one key and confirmed on another", invalid, func(s *scene) {
			s.send(18_000, 1, 3, 6)
			s.at(18_010, core.Record{E: core.EvOK, W: 1, K: 2, N: 6})
			s.found(1, 1, 3, 6)
			s.found(2, 1, 3, 6)
		}},
		{"ok-twice", "a write was confirmed twice", invalid, func(s *scene) {
			s.at(18_000, core.Record{E: core.EvOK, W: 1, K: 2, N: 5})
		}},
		{"two-results", "a write was confirmed and then unknown", invalid, func(s *scene) {
			s.at(18_000, core.Record{E: core.EvUnknown, W: 1, K: 2, N: 5, Err: "timed out"})
			s.confirm(18_500, 1, 3, 6)
		}},
		{"no-result", "a write has neither ok nor unknown, which the tool never leaves behind", invalid, func(s *scene) {
			s.send(18_000, 1, 2, 6)
		}},
		{"no-result-between", "a write has no result, and its writer went on", invalid, func(s *scene) {
			s.send(18_000, 1, 2, 6)
			s.confirm(18_500, 1, 2, 7)
		}},
		{"two-at-once", "a writer sent its next write before the last one had a result", invalid, func(s *scene) {
			s.send(18_000, 1, 2, 6)
			s.send(18_005, 1, 2, 7)
			s.ok(18_010, 1, 2, 6)
			s.ok(18_015, 1, 2, 7)
		}},
		{"gap-in-n", "a send line is missing", invalid, func(s *scene) {
			s.confirm(18_000, 1, 2, 7)
		}},
		{"first-is-2", "a writer's first write is called 2", invalid, func(s *scene) {
			s.drop(func(r core.Record) bool { return r.W == 1 && r.N == 1 })
		}},
		{"sent-twice", "a write timed out and was sent again under the same number", invalid, func(s *scene) {
			s.send(18_000, 1, 3, 6)
			s.unknown(19_000, 1, 3, 6)
			s.found(1, 1, 3, 0)
			s.found(2, 1, 3, 0)
			s.confirm(19_100, 1, 4, 6)
		}},
		{"reused-key", "a key was written again after an unknown write", invalid, func(s *scene) {
			s.send(18_000, 1, 2, 6)
			s.unknown(19_000, 1, 2, 6)
			s.confirm(19_100, 1, 2, 7)
		}},
		{"old-key", "a writer went back to an earlier key", invalid, func(s *scene) {
			s.confirm(18_000, 2, 3, 6)
			s.confirm(18_500, 2, 2, 7)
		}},
		{"skipped-key", "a writer went from key 2 to key 4", invalid, func(s *scene) {
			s.confirm(18_000, 2, 4, 6)
		}},
		{"key-0", "a writer counts its keys from 0", invalid, func(s *scene) {
			// A record leaves out a 0, so it's key 9 until the log is done.
			s.drop(func(r core.Record) bool { return r.W == 3 && r.K == 1 })
			delete(s.reads, [3]int{1, 3, 1})
			delete(s.reads, [3]int{2, 3, 1})
			s.confirm(9_000, 3, 9, 1)
			s.confirm(9_500, 3, 9, 2)
			s.send(10_010, 3, 9, 3)
			s.unknown(11_010, 3, 9, 3)
			for i := range s.recs {
				if r := &s.recs[i]; r.W == 3 && r.K == 2 {
					r.K = 1
				}
			}
			for p := 1; p <= 2; p++ {
				s.text(p, 3, 9, core.Value(s.id, core.Write{W: 3, N: 2}))
				s.found(p, 3, 1, 5)
				delete(s.reads, [3]int{p, 3, 2})
			}
			s.raw = func(b []byte) []byte { return bytes.ReplaceAll(b, []byte(`"w":3,"k":9,`), []byte(`"w":3,"k":0,`)) }
		}},
		{"first-key-is-2", "a writer's first key is called 2", invalid, func(s *scene) {
			s.drop(func(r core.Record) bool { return r.W == 1 })
			delete(s.reads, [3]int{1, 1, 1})
			delete(s.reads, [3]int{2, 1, 1})
			s.confirm(9_000, 1, 2, 1)
			s.confirm(9_500, 1, 2, 2)
			s.send(10_010, 1, 2, 3)
			s.unknown(11_010, 1, 2, 3)
			s.confirm(14_000, 1, 3, 4)
			s.confirm(14_500, 1, 3, 5)
		}},
		{"clock-back", "a writer's clock went backwards", invalid, func(s *scene) {
			s.raw = change(`{"t":14510000000,"e":"ok"`, `{"t":14400000000,"e":"ok"`)
		}},
	} {
		s := normal()
		s.end = &core.Record{E: core.EvEnd, S: core.EndDone}
		c.change(s)
		out = append(out, Case{Name: c.name, Shows: c.shows, Log: s.bytes(), Want: c.want})
	}
	return append(out, example())
}
