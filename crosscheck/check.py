#!/usr/bin/env python3
"""A second checker for Faultline's logs, written from DESIGN.md alone.

It was written without looking at the Go checker. If the two agree on every
write, the published numbers don't depend on one program being right.

    python3 check.py LOG...           one line of JSON per log
    python3 check.py --writes LOG...  one line per write of a valid run: w k n class
    python3 check.py --all LOG...     the JSON with every write in it, for the test

It needs Python 3.9 or newer and nothing else. A log can be plain or gzipped.
The numbered reasons below are the ones under "Invalid runs and stuck runs".
"Choice" marks a spot where the page doesn't say, and which way this went.
"""

import gzip
import json
import sys
import zlib

SECOND = 1_000_000_000  # every time in a log is in nanoseconds

# The numbers each kind of line must have, from the table on the page.
NUMBERS = {
    "start": ["t"], "send": ["t", "w", "k", "n"], "ok": ["t", "w", "k", "n"],
    "unknown": ["t", "w", "k", "n"], "crash": ["t"], "crashed": ["t"],
    "read": ["t", "p", "w", "k"], "beat": ["t"], "end": ["t"],
}
# The only fields that may be missing. They are text when they're there.
MAY_BE_MISSING = {"unknown": "err", "crashed": "note", "read": "v", "end": "err"}


class Invalid(Exception):
    """The run is invalid. The text starts with the number of the page's reason."""


# Reason 1: the log is damaged.


def once(pairs):
    """A JSON object from its fields. A name that's there twice is damage."""
    obj = dict(pairs)
    if len(obj) < len(pairs):
        raise ValueError("a name twice")
    return obj


def number(digits):
    """Numbers are digits only, so a minus sign makes it something else (a float,
    which no check accepts). Python refuses to read thousands of digits, and any
    number that long is as good as any other."""
    if digits.startswith("-"):
        return float(digits)
    return int(digits) if len(digits) < 40 else 10**40


def not_json(word):
    """Python's reader accepts NaN and Infinity, which aren't JSON."""
    raise ValueError(word)


def has(obj, field, kind):
    """Is the field there, with a value of this type?"""
    return type(obj.get(field)) is kind


def parse(raw):
    """Turn one line of the file into an object, or into None if it's damaged."""
    try:
        line = json.loads(raw.decode("utf-8"), object_pairs_hook=once,
                          parse_int=number, parse_constant=not_json)
        # Half a character such as \\ud800 can't be written as UTF-8. Writing the
        # whole line out again finds one anywhere, even in a skipped field.
        json.dumps(line, ensure_ascii=False).encode("utf-8")
    except (ValueError, RecursionError):
        return None
    if not isinstance(line, dict) or not has(line, "e", str):
        return None
    e = line["e"]
    # Choice: a line of a kind that gets skipped needs nothing but its `e`.
    if not all(has(line, field, int) for field in NUMBERS.get(e, [])):
        return None
    text = MAY_BE_MISSING.get(e)
    # null is the same as missing.
    if line.get(text) is not None and not has(line, text, str):
        return None
    if e == "start":
        if line["t"] != 0:  # the table says so
            return None
        run = line.get("run")
        if not has(line, "run", dict) or not has(run, "id", str) or not has(run, "settings", dict):
            return None
        if not has(run["settings"], "writers", int) or not has(run["settings"], "reread", int):
            return None
    # Choice: an `s` that isn't one of the three words counts as damage.
    if e == "end" and not (has(line, "s", str) and line["s"] in ("done", "stuck", "failed")):
        return None
    return line


def load(path):
    """Read a log. Returns its lines, or raises Invalid if the file is damaged."""
    try:
        with open(path, "rb") as file:
            data = file.read()
        if data.startswith(b"\x1f\x8b"):  # every gzipped file begins like this
            data = gzip.decompress(data)
    except (OSError, EOFError, zlib.error) as error:
        raise Invalid(f"1: the file can't be read to its end: {error}")
    if not data.endswith(b"\n"):
        raise Invalid("1: the last line has no newline")
    lines = []
    for count, raw in enumerate(data[:-1].split(b"\n"), 1):
        line = parse(raw)
        if line is None:
            raise Invalid(f"1: line {count} isn't a JSON object with the right fields")
        lines.append(line)
    if lines[0]["e"] != "start":
        raise Invalid("1: the first line isn't `start`")
    if lines[-1]["e"] != "end":
        raise Invalid("1: the last line isn't `end`")
    return lines


# Reason 2: the lines contradict each other.


def value_number(run_id, w, k, value):
    """The n in a value of the form id/w/k/n/c with that key and the right
    checksum, or None if the value isn't one."""
    prefix = f"{run_id}/{w}/{k}/"
    if value is None or not value.startswith(prefix):
        return None
    n, _, checksum = value[len(prefix):].partition("/")
    # Numbers are written as in the log, so "05" or "+5" isn't an n.
    if not n or n.strip("0123456789") or (n[0] == "0" and n != "0"):
        return None
    crc = zlib.crc32((prefix + n).encode("utf-8"))
    return number(n) if checksum == f"{crc:08x}" else None


class Writer:
    """What one writer did, filled in from its lines in the order they were written."""

    def __init__(self):
        self.t = self.k = self.n = 0
        self.waiting = None  # the k and n of a send that has no result yet
        self.unknown_keys = set()
        self.last_unknown = False

    def take(self, line):
        t, e, k, n = line["t"], line["e"], line["k"], line["n"]
        if t < self.t:
            raise Invalid("2: a writer's `t` goes down")
        self.t = t
        if e == "send":
            if self.waiting:
                raise Invalid("2: a send has no result before the next one")
            if n != self.n + 1:
                raise Invalid("2: a writer's `n` doesn't go 1, 2, 3")
            if k != self.k + 1 and (k != self.k or k == 0):
                raise Invalid("2: a writer's `k` skips a number or goes back")
            if k in self.unknown_keys:
                raise Invalid("2: a key was used again after an unknown write")
            self.k, self.n, self.waiting = k, n, (k, n)
        else:
            if self.waiting != (k, n):
                raise Invalid("2: a result for a write that isn't waiting for one")
            self.waiting = None
            self.last_unknown = e == "unknown"
            if self.last_unknown:
                self.unknown_keys.add(k)


class Run:
    """A log that doesn't contradict itself, sorted into what the rest needs.
    A write is (w, k, n) and a key is (w, k)."""

    def __init__(self, lines):
        kinds = {kind: [] for kind in NUMBERS}
        for line in lines:
            if line["e"] in kinds:
                kinds[line["e"]].append(line)

        if len(kinds["start"]) != 1 or len(kinds["end"]) != 1:
            raise Invalid("2: there isn't exactly one `start` and one `end`")
        start, self.end = kinds["start"][0], kinds["end"][0]
        # "before and after always mean a lower or a higher t"
        # Choice: skipped lines don't count.
        if any(not start["t"] <= line["t"] <= self.end["t"] for found in kinds.values() for line in found):
            raise Invalid("2: a line comes before `start` or after `end`")
        if len(kinds["crash"]) > 1 or len(kinds["crashed"]) > 1:
            raise Invalid("2: more than one `crash` or `crashed` line")
        self.crash = kinds["crash"][0]["t"] if kinds["crash"] else None
        self.crashed = bool(kinds["crashed"])
        if self.crash is not None and self.crashed and kinds["crashed"][0]["t"] < self.crash:
            raise Invalid("2: `crashed` comes before `crash`")

        self.id = start["run"]["id"]
        self.settings = start["run"]["settings"]
        self.beats = [line["t"] for line in kinds["beat"]]
        self.unknowns = [line["t"] for line in kinds["unknown"]]
        self.writers = {}  # w -> Writer
        self.sent = []  # every write, in file order
        self.ok = set()  # the writes that were confirmed
        self.ok_times = {}  # w -> the t of its `ok` lines
        self.keys = {}  # key -> the n of every write sent to it
        self.take_writes(lines, kinds["read"])
        self.reads = {}  # p -> key -> (t, the n that was found, or 0)
        self.take_reads(kinds["read"])

    def writer(self, w):
        if not 1 <= w <= self.settings["writers"]:
            raise Invalid("2: a writer number outside 1 to `settings.writers`")
        return self.writers.setdefault(w, Writer())

    def take_writes(self, lines, reads):
        first_read = min((line["t"] for line in reads), default=None)
        for line in lines:
            if line["e"] not in ("send", "ok", "unknown"):
                continue
            if first_read is not None and line["t"] > first_read:
                raise Invalid("2: writing goes on after the first `read`")
            self.writer(line["w"]).take(line)
            write = line["w"], line["k"], line["n"]
            if line["e"] == "send":
                self.sent.append(write)
                self.keys.setdefault(write[:2], set()).add(write[2])
            elif line["e"] == "ok":
                self.ok.add(write)
                self.ok_times.setdefault(line["w"], []).append(line["t"])
        if any(writer.waiting for writer in self.writers.values()):
            raise Invalid("2: a send never got a result")

    def take_reads(self, reads):
        for line in reads:
            w, k = line["w"], line["k"]
            self.writer(w)
            if line["p"] < 1:
                raise Invalid("2: reads don't count from 1")
            if (w, k) not in self.keys:
                raise Invalid("2: a key was read that was never written")
            read = self.reads.setdefault(line["p"], {})
            if (w, k) in read:
                raise Invalid("2: a key was read twice in one read")
            n = value_number(self.id, w, k, line.get("v"))
            if n is not None and n not in self.keys[w, k]:
                raise Invalid("2: a read found a write that was never sent to that key")
            read[w, k] = line["t"], n or 0


# Reasons 3 to 8, and telling a stuck run apart.


def outcome(run):
    """Returns "valid" or "stuck", or raises Invalid with the first reason that applies."""
    beats = [0, *sorted(run.beats), run.end["t"]]
    if any(after - before > SECOND for before, after in zip(beats, beats[1:])):
        raise Invalid("3: more than 1 second passed without a `beat`")
    if run.end["s"] == "failed":
        raise Invalid("4: the tool gave up")
    if run.crash is None:
        raise Invalid("5: there's no `crash` line")
    if any(t < run.crash for t in run.unknowns):
        raise Invalid("5: a write was unknown before the crash command")
    if run.end["s"] == "stuck":
        return "stuck"
    if not run.crashed:
        raise Invalid("6: there's no `crashed` line")

    if len(run.reads) < 2:
        raise Invalid("7: there are fewer than 2 reads")
    # `p` counts the reads, so the reads there should be are 1, 2 and so on.
    reads = [run.reads.get(p, {}) for p in range(1, len(run.reads) + 1)]
    if any(len(read) < len(run.keys) for read in reads):
        raise Invalid("7: a key is missing from a read")
    for before, after in zip(reads, reads[1:]):
        # A run without any key has no reads, so neither list is empty.
        if min(t for t, _ in after.values()) - max(t for t, _ in before.values()) < run.settings["reread"]:
            raise Invalid("7: a read began too soon after the one before")

    # Choice: a run without writers can't be judged.
    if not run.writers or len(run.writers) < run.settings["writers"]:
        raise Invalid("8: a writer never wrote anything")
    for w, writer in run.writers.items():
        times = run.ok_times.get(w, [])
        if not any(t < run.crash for t in times):
            raise Invalid("8: a writer has no `ok` before the crash")
        if not any(t > run.crash for t in times):
            raise Invalid("8: a writer has no `ok` after the crash")
        if writer.last_unknown:
            raise Invalid("8: a writer's last write is unknown")
    return "valid"


# What a valid run says about the database.


def classify(run):
    """The class of every write: confirmed, unknown, lost or late."""
    reads = [run.reads[p] for p in sorted(run.reads)]
    classes = {}
    for write in run.sent:
        w, k, n = write
        if write not in run.ok:
            classes[write] = "unknown"
            continue
        gone = [n > read[w, k][1] for read in reads]
        classes[write] = "lost" if gone[-1] else "late" if any(gone) else "confirmed"
    return classes


def missing(run):
    """How many confirmed writes are gone in an invalid or stuck run, so that
    somebody looks into it."""
    # Only as far as the last read got: a key it never reached could be anything.
    last = run.reads[max(run.reads)] if run.reads else {}
    return sum((w, k) in last and n > last[w, k][1] for w, k, n in run.ok)


def median(values):
    """With an even number, the average of the middle two, rounded down."""
    values = sorted(values)
    return (values[(len(values) - 1) // 2] + values[len(values) // 2]) // 2


def downtimes(run, lines):
    """Downtime, the longest one, total and the number of untouched writers."""
    last_ok = {}  # w -> t of its `ok` before this one
    had_unknown = set()  # writers with an unknown write since that `ok`
    longest = {w: 0 for w in run.writers}
    total = {w: 0 for w in run.writers}
    touched = set()
    for line in lines:
        if line["e"] == "unknown":
            had_unknown.add(line["w"])
            if line["t"] > run.crash:
                touched.add(line["w"])
        elif line["e"] == "ok":
            w, t = line["w"], line["t"]
            if w in last_ok and t > run.crash:
                gap = t - last_ok[w]
                longest[w] = max(longest[w], gap)
                if w in had_unknown:
                    total[w] += gap
            last_ok[w] = t
            had_unknown.discard(w)
    return {"downtime": median(longest.values()), "worst": max(longest.values()),
            "total": median(total.values()), "untouched": len(run.writers) - len(touched),
            "writers": [longest[w] for w in sorted(longest)]}


def judge(path):
    """Judge one log. Returns the result and, for a valid run, the class of every write."""
    try:
        lines = load(path)
        run = Run(lines)
    except Invalid as reason:  # reason 1 or 2: nothing in the log can be trusted
        return {"outcome": "invalid", "reason": str(reason), "missing": 0}, {}

    result = {
        "sent": len(run.sent), "confirmed": len(run.ok), "unknown": len(run.unknowns),
        # Each key with a confirmed write is one check.
        "keys": len({(w, k) for w, k, _ in run.ok}),
    }
    try:
        result["outcome"] = outcome(run)
    except Invalid as reason:
        result.update(outcome="invalid", reason=str(reason))
    if result["outcome"] != "valid":
        result["missing"] = missing(run)
        return result, {}

    classes = classify(run)
    lost = [write for write, found in classes.items() if found == "lost"]
    result.update(missing=0, lost=len(lost), lost_keys=len({(w, k) for w, k, _ in lost}),
                  late=list(classes.values()).count("late"))
    result.update(downtimes(run, lines))
    return result, classes


def main(args):
    # A skipped field may hold anything, and Python gives up on deep nesting long
    # before JSON does. Go's own limit is 10,000.
    sys.setrecursionlimit(20_000)
    flag = args[0] if args[:1] in (["--writes"], ["--all"]) else None
    logs = args[1:] if flag else args
    if not logs:
        sys.exit(__doc__)
    for path in logs:
        result, classes = judge(path)
        found = [(*write, classes[write]) for write in sorted(classes)]
        if flag == "--writes":
            for write in found:
                print(*write)
            continue
        if flag == "--all":
            result["writes"] = found
        print(json.dumps({"log": path, **result}))


if __name__ == "__main__":
    main(sys.argv[1:])
