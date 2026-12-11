// Shared timeline for the hostctl launch video. Both the picture (scene.js) and
// the soundtrack (audio/make-audio.mjs) read this file, so every sound lands on
// the frame it belongs to. Times are seconds.

export const FPS = 30;

export const T = {
  hook: 0,
  sweep: 6.4, sweepEnd: 8.6,          // naive cleaner sweeps the grid
  freeze: 8.8, freezeEnd: 12.6,       // freeze on the damage
  rewindEnd: 13.6,                    // time runs backwards, everything comes back
  morphEnd: 14.6,                     // grid collapses to the six real worktrees
  gates: 15.0,                        // gate checks start
  review: 25.6,                       // review sheet
  apply: 33.0,                        // terminal: plan + apply
  unattended: 39.8,                   // rules diff + timers
  end: 46.4,                          // end card
  total: 51.5,
};

export const GATES = ["clean", "pushed", "not in use", "no KEEP file", "idle 14 days"];

// The six worktrees from the recorded sandbox run (outputs/inventory-m.json).
// fail = index into GATES of the first failing gate, -1 = passes every gate.
export const ROWS = [
  {name: "agent-fix-login", size: "350 MB", fail: -1, verdict: "reclaim · 350 MB"},
  {name: "agent-billing-retry", size: "400 MB", fail: 1, verdict: "keep · HEAD not on any remote"},
  {name: "agent-perf-trace", size: "600 MB", fail: 2, verdict: "keep · in use by pid 9575"},
  {name: "agent-search-index", size: "800 MB", fail: -1, verdict: "reclaim · 800 MB"},
  {name: "agent-onboarding-copy", size: "200 MB", fail: 0, verdict: "keep · untracked files"},
  {name: "release-notes", size: "100 MB", fail: 3, verdict: "keep · DISK_SPACE_KEEP file"},
];

// Row i: when its scan starts, when each gate resolves, when its verdict lands.
export function rowTiming(i) {
  const teach = i < 3;
  const start = teach ? T.gates + i * 1.7 : T.gates + 5.1 + (i - 3) * 0.85;
  const step = teach ? 0.22 : 0.11;
  const n = ROWS[i].fail < 0 ? GATES.length : ROWS[i].fail + 1;
  const checks = [...Array(n).keys()].map(j => start + 0.18 + j * step);
  const verdict = checks[checks.length - 1] + (teach ? 0.3 : 0.18);
  return {start, checks, verdict};
}

// Review sheet beats.
export const R = {
  open: T.review + 0.1, settle: T.review + 0.8,
  cursorIn: T.review + 0.8, check1: T.review + 1.8, check2: T.review + 2.5,
  field: T.review + 3.2, type0: T.review + 3.35, type1: T.review + 3.85,
  sign: T.review + 4.5, stamp: T.review + 4.6, cursorOut: T.review + 5.4,
};

// Terminal beats.
export const CMD1 = "hostctl storage plan --acknowledgement sheet.json | jq .result > plan.json";
export const CMD2 = "hostctl storage apply --plan plan.json";
export const A = {
  open: T.apply + 0.2,
  type1: T.apply + 0.7, type1End: T.apply + 1.9,
  type2: T.apply + 2.3, type2End: T.apply + 2.9,
  out: T.apply + 3.1, outStep: 0.07,
  highlight: T.apply + 4.3,
};
export const typedChars = (t, s, a, b) => s.slice(0, Math.max(0, Math.min(s.length, Math.floor((t - a) / (b - a) * s.length))));

// Unattended beats.
export const U = {
  diff: T.unattended + 0.3, diffStep: 0.12,
  mac: T.unattended + 2.0, linux: T.unattended + 2.5, night: T.unattended + 3.2,
};

// Hook grid: 36 cards, six of which are the real worktrees above.
export const GRID = (() => {
  const names = ["agent-auth-refactor", "agent-flaky-ci", "agent-ios-build", "agent-docs-sweep", "agent-dep-bump",
    "agent-cache-warm", "agent-i18n-pass", "agent-api-v2", "agent-retry-queue", "agent-schema-mig", "agent-lint-fix",
    "agent-webhooks", "agent-rate-limit", "agent-pdf-export", "agent-dark-mode", "agent-telemetry", "agent-sso-login",
    "agent-csv-import", "agent-push-notif", "agent-search-ui", "agent-ci-matrix", "agent-error-pages", "agent-db-pool",
    "agent-img-resize", "agent-feature-flag", "agent-audit-log", "agent-billing-ui", "agent-mobile-nav", "agent-cron-jobs",
    "agent-oauth-fix"];
  const sizes = ["1.2 GB", "640 MB", "2.4 GB", "310 MB", "880 MB", "1.6 GB", "420 MB", "3.1 GB", "760 MB", "990 MB"];
  const focusSlot = {9: 0, 17: 1, 14: 2, 23: 3, 25: 4, 34: 5};   // grid slot -> ROWS index
  let s = 11; const rnd = () => (s = (s * 16807) % 2147483647) / 2147483647;
  const order = [...Array(36).keys()].sort(() => rnd() - 0.5);
  const cards = []; let k = 0;
  for (let slot = 0; slot < 36; slot++) {
    const r = Math.floor(slot / 4), c = slot % 4;
    const fi = focusSlot[slot];
    cards.push({slot, r, c, focus: fi ?? -1,
      name: fi !== undefined ? ROWS[fi].name : names[k % names.length],
      size: fi !== undefined ? ROWS[fi].size : sizes[(k * 7) % sizes.length]});
    if (fi === undefined) k++;
  }
  const n = cards.length;
  // the first eight land inside a second so the opening frame is already busy, then it accelerates
  order.forEach((slot, i) => { cards[slot].appear = i < 8 ? 0.15 + i * 0.09 : 0.9 + 3.9 * Math.pow((i - 8) / (n - 8), 0.8); });
  return cards;
})();
export const gridPos = c => ({x: 60 + c.c * 293, y: 150 + c.r * 58, w: 280, h: 46});
export const rowPos = i => ({x: 60, y: 172 + i * 74, w: 280, h: 52});

// Sweep line x at time t (forward), and the time the line crosses x.
export const SWEEP_X0 = 30, SWEEP_X1 = 1250;
export const sweepCross = x => T.sweep + (x - SWEEP_X0) / (SWEEP_X1 - SWEEP_X0) * (T.sweepEnd - T.sweep);

// Sound events for the soundtrack.
export function events() {
  const ev = [];
  for (const c of GRID) ev.push({t: c.appear, kind: "pop", v: 0.25 + 0.5 * (c.appear / 5)});
  for (const c of GRID) { const p = gridPos(c); ev.push({t: sweepCross(p.x + p.w / 2), kind: "crunch"}); }
  ev.push({t: T.sweep, kind: "sweep"});
  ev.push({t: T.freeze, kind: "freeze"});
  ev.push({t: T.freezeEnd, kind: "rewind"});
  ev.push({t: T.rewindEnd + 0.2, kind: "whoosh"});
  ROWS.forEach((r, i) => {
    const tm = rowTiming(i);
    tm.checks.forEach((tc, j) => ev.push({t: tc, kind: r.fail === j ? "fail" : "tick", n: j}));
    ev.push({t: tm.verdict, kind: r.fail < 0 ? "reclaim" : "keep"});
  });
  ev.push({t: T.review + 0.1, kind: "whoosh"});
  for (const k of ["check1", "check2", "field", "sign"]) ev.push({t: R[k], kind: "click"});
  for (let i = 0; i < 3; i++) ev.push({t: R.type0 + i * (R.type1 - R.type0) / 3, kind: "key"});
  ev.push({t: R.stamp, kind: "stamp"});
  ev.push({t: T.apply, kind: "whoosh"});
  for (const [a, b, s] of [[A.type1, A.type1End, CMD1], [A.type2, A.type2End, CMD2]])
    for (let i = 0; i < s.length; i += 2) ev.push({t: a + (b - a) * i / s.length, kind: "key"});
  ev.push({t: A.type1End + 0.1, kind: "enter"}, {t: A.type2End + 0.1, kind: "enter"});
  ev.push({t: A.highlight, kind: "success"});
  ev.push({t: T.unattended, kind: "whoosh"});
  for (const i of [2, 6, 11]) ev.push({t: U.diff + i * U.diffStep, kind: "tick", n: 4});
  ev.push({t: U.mac, kind: "pop", v: 0.6}, {t: U.linux, kind: "pop", v: 0.6}, {t: U.night, kind: "chime"});
  ev.push({t: T.end, kind: "end"});
  return ev.sort((a, b) => a.t - b.t);
}
