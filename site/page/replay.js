// Draws the replay from window.replay, which data.js sets. Times are in
// milliseconds since the run started.
"use strict";
(function () {
  const run = window.replay;
  const canvas = document.getElementById("chart");
  const slider = document.getElementById("time");
  const button = document.getElementById("play");
  const now = document.getElementById("now");
  // Each writer's downtime, from the table under the picture.
  const downtimes = Array.from(document.querySelectorAll(".writers tbody tr"), function (row) {
    return row.lastElementChild.textContent;
  });
  const judged = downtimes.length > 0 && downtimes[0] !== "not judged";
  const stillPlease = window.matchMedia("(prefers-reduced-motion: reduce)");

  function triples(list, make) {
    const out = [];
    for (let i = 0; i < list.length; i += 3) out.push(make(list[i], list[i + 1], list[i + 2]));
    return out;
  }
  const lanes = run.lanes.map(function (lane) {
    const stretch = function (from, to, count) { return { from: from, to: to, count: count }; };
    // Lost writes are stored as steps from the one before, so add them up. If there
    // are too many for that, they're stretches like the others.
    const lost = triples(lane.lostSpans || [], stretch);
    let n = 0, t = 0;
    for (let i = 0; i < lane.lost.length; i += 2) {
      n += lane.lost[i];
      t += lane.lost[i + 1];
      lost.push({ n: n, from: t, to: t, count: 1 });
    }
    return {
      spans: triples(lane.spans, stretch),
      unknown: triples(lane.unknown, function (n, from, to) { return { n: n, from: from, to: to }; }),
      lost: lost,
      fine: lane.fine,
    };
  });

  const laneHeight = 16, top = 22, bottom = 24, left = 26, right = 48;
  // Rounded up to a step of the slider, so that the slider can reach the end.
  const end = Math.max(Math.ceil(run.end / 100) * 100, 100);
  let at = end; // the playhead. The whole run shows until somebody presses play.
  let frame = null; // set while it's playing

  function seconds(ms) { return (ms / 1000).toFixed(1) + " s"; }
  function xOf(t, width) { return left + (t / end) * (width - left - right); }

  function draw() {
    const width = canvas.clientWidth;
    const height = top + lanes.length * laneHeight + bottom;
    const scale = window.devicePixelRatio || 1;
    canvas.width = width * scale;
    canvas.height = height * scale;
    canvas.style.height = height + "px";
    const c = canvas.getContext("2d");
    c.scale(scale, scale);

    const style = getComputedStyle(document.documentElement);
    const colour = function (name) { return style.getPropertyValue(name).trim(); };
    const ink = colour("--ink"), quiet = colour("--quiet"), rule = colour("--rule");
    const confirmed = colour("--confirmed"), accent = colour("--accent");
    c.font = "11px system-ui, sans-serif";
    c.textBaseline = "middle";

    // Seconds along the bottom, at a step that leaves room between the labels.
    const room = Math.max(1, Math.floor((width - left - right) / 60));
    const step = [1, 2, 5, 10, 15, 30, 60, 120, 300, 600].find(function (s) {
      return end / 1000 / s <= room;
    }) || 1800;
    c.textAlign = "center";
    for (let s = 0; s * 1000 <= end; s += step) {
      const x = xOf(s * 1000, width);
      c.fillStyle = rule;
      c.fillRect(x, top, 1, height - top - bottom);
      c.fillStyle = quiet;
      c.fillText(s + " s", x, height - bottom / 2);
    }

    // Each writer's number on the left and its downtime on the right.
    c.textAlign = "right";
    lanes.forEach(function (lane, i) {
      const y = top + i * laneHeight + laneHeight / 2;
      c.fillStyle = quiet;
      c.fillText(i + 1, left - 8, y);
      if (judged) c.fillText(downtimes[i], width, y);
    });

    // Everything after the playhead hasn't happened yet.
    function upToNow(paint) {
      c.save();
      c.beginPath();
      c.rect(left - 1, 0, xOf(at, width) - left + 3, height);
      c.clip();
      lanes.forEach(function (lane, i) { paint(lane, top + i * laneHeight + laneHeight / 2); });
      c.restore();
    }
    upToNow(function (lane, y) {
      c.fillStyle = confirmed;
      lane.spans.forEach(function (s) {
        const x = xOf(s.from, width);
        c.fillRect(x, y - 3, Math.max(1, xOf(s.to, width) - x), 6);
      });
      c.strokeStyle = ink;
      c.lineWidth = 1;
      lane.unknown.forEach(function (u) {
        const x = xOf(u.from, width);
        c.strokeRect(x + 0.5, y - 4.5, Math.max(2, xOf(u.to, width) - x - 1), 9);
      });
    });

    // Each line has its name at the top, on the side where it fits.
    let taken = left; // how far to the right the last name reaches
    function marker(t, label, dashed) {
      if (t < 0 || t > at) return;
      const x = xOf(t, width);
      c.strokeStyle = c.fillStyle = dashed ? quiet : ink;
      c.lineWidth = 2;
      c.setLineDash(dashed ? [4, 3] : []);
      c.beginPath();
      c.moveTo(x, top - 6);
      c.lineTo(x, height - bottom);
      c.stroke();
      c.setLineDash([]);
      const wide = c.measureText(label).width + 4;
      const from = dashed || x - wide < 0 ? x + 4 : x - wide;
      // A name that would sit on the other one is left to the legend.
      if (from < taken) return;
      c.textAlign = "left";
      c.fillText(label, from, 8);
      taken = from + wide;
    }
    marker(run.crash, "crash command", false);
    marker(run.crashed, "proven", true);

    // Lost writes come last. Most were confirmed right before the crash command, and its
    // line would hide them.
    upToNow(function (lane, y) {
      c.fillStyle = accent;
      lane.lost.forEach(function (l) {
        const x = xOf(l.from, width);
        c.fillRect(x - 1, y - 7, xOf(l.to, width) - x + 2, 14);
      });
    });

    if (at < end) {
      c.fillStyle = accent;
      c.fillRect(xOf(at, width), top - 6, 1, height - top - bottom + 6);
    }
  }

  // Says in words what the picture shows at the playhead.
  function describe() {
    let writing = 0, unknown = 0, lost = 0;
    const here = function (s) { return s.from <= at && s.to >= at - run.pause; };
    lanes.forEach(function (lane) {
      if (lane.spans.some(here) || lane.lost.some(here) || at >= run.end && lane.fine) writing++;
      unknown += lane.unknown.filter(function (u) { return u.to <= at; }).length;
    });
    for (let i = 0, t = 0; i < run.lostSteps.length; i += 2) {
      t += run.lostSteps[i] * slider.step;
      if (t > at) break;
      lost += run.lostSteps[i + 1];
    }
    let text = "At " + seconds(at);
    if (run.crash >= 0) {
      text += at < run.crash ?
        ", " + seconds(run.crash - at) + " before the crash command" :
        ", " + seconds(at - run.crash) + " after the crash command";
    }
    text += ": " + writing + " of " + lanes.length + " writers are getting writes confirmed. " +
      "So far " + unknown + " unknown" + (judged ? " and " + lost + " later found lost." : ".");
    now.textContent = text;
    slider.setAttribute("aria-valuetext", text);
  }

  function show(t) {
    at = Math.min(Math.max(t, 0), end);
    slider.value = at;
    draw();
    describe();
  }

  function stop() {
    cancelAnimationFrame(frame);
    frame = null;
    button.textContent = "Play";
  }

  function play() {
    // From the end it starts just before the crash, which is the part to see.
    if (at >= end) show(Math.max(0, run.crash - 3000));
    const began = performance.now() - at;
    button.textContent = "Pause";
    frame = requestAnimationFrame(function step(time) {
      show(time - began);
      if (at >= end) stop();
      else frame = requestAnimationFrame(step);
    });
  }

  // Dragging moves the playhead. Pointing says what is under the pointer.
  let finger = null; // where one came down, until it's clear that it isn't scrolling the page
  function point(event) {
    const box = canvas.getBoundingClientRect();
    const each = end / (box.width - left - right); // milliseconds in one pixel
    const t = (event.clientX - box.left - left) * each;
    if (event.buttons & 1) {
      if (finger) {
        const across = Math.abs(event.clientX - finger.x);
        if (across < 8 || across < Math.abs(event.clientY - finger.y)) return;
        finger = null;
      }
      stop();
      show(t);
      return;
    }
    const i = Math.floor((event.clientY - box.top - top) / laneHeight);
    const lane = lanes[i];
    if (!lane || t < 0 || t > end) {
      canvas.title = "";
      return;
    }
    const near = 3 * each;
    const under = function (s) { return t >= s.from - near && t <= s.to + near; };
    const lost = lane.lost.find(under);
    const unknown = lane.unknown.find(under);
    const span = lane.spans.find(under);
    let text = "no confirmed write here";
    if (lost && lost.n) text = "lost write " + lost.n + ", confirmed at " + seconds(lost.to);
    else if (lost) text = lost.count + " lost, confirmed from " + seconds(lost.from) + " to " + seconds(lost.to);
    else if (unknown) text = "unknown write " + unknown.n + ", sent at " + seconds(unknown.from) + ", failed at " + seconds(unknown.to);
    else if (span) text = span.count + " confirmed from " + seconds(span.from) + " to " + seconds(span.to);
    canvas.title = "Writer " + (i + 1) + ": " + text;
  }

  document.getElementById("player").hidden = false;
  slider.max = end;
  button.addEventListener("click", function () { if (frame) stop(); else play(); });
  slider.addEventListener("input", function () { stop(); show(Number(slider.value)); });
  canvas.addEventListener("pointerdown", function (event) {
    canvas.setPointerCapture(event.pointerId);
    finger = event.pointerType === "touch" || event.pointerType === "pen" ? { x: event.clientX, y: event.clientY } : null;
    point(event);
  });
  canvas.addEventListener("pointermove", point);
  // A tap. The browser doesn't call it one if the finger scrolled.
  canvas.addEventListener("click", function (event) {
    const box = canvas.getBoundingClientRect();
    stop();
    show((event.clientX - box.left - left) * end / (box.width - left - right));
  });

  // Nothing moves for people who have asked their system for less motion. They
  // still have the slider.
  function motion() {
    button.hidden = stillPlease.matches;
    if (stillPlease.matches) stop();
  }
  stillPlease.addEventListener("change", motion);
  motion();
  window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", draw);
  window.addEventListener("resize", draw);
  show(end);
})();
