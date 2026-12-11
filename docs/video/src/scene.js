// hostctl launch video. render(t) returns the SVG markup of the frame at t
// seconds: a pure function of time, so every render is identical.
import {T, GATES, ROWS, rowTiming, R, A, U, CMD1, CMD2, typedChars, GRID, gridPos, rowPos,
  SWEEP_X0, SWEEP_X1, sweepCross} from "./timeline.js";

const P = {bg: "#0d1117", card: "#151b23", raised: "#1c2330", border: "#3d444d", text: "#e6edf3", muted: "#9198a1",
  dim: "#656c76", brand: "#39c5cf", green: "#3fb950", amber: "#d29922", red: "#f85149", blue: "#79c0ff"};
const SANS = "-apple-system, BlinkMacSystemFont, 'Segoe UI', Helvetica, Arial, sans-serif";
const MONO = "ui-monospace, SFMono-Regular, Menlo, monospace";

// ---------- math ----------
const clamp = (v, a = 0, b = 1) => Math.min(b, Math.max(a, v));
const prog = (t, a, b) => clamp((t - a) / (b - a));
const ease = x => x < .5 ? 4 * x * x * x : 1 - Math.pow(-2 * x + 2, 3) / 2;
const easeOut = x => 1 - Math.pow(1 - x, 3);
const easeBack = x => { const c = 1.7; return 1 + (c + 1) * Math.pow(x - 1, 3) + c * Math.pow(x - 1, 2); };
const lerp = (a, b, u) => a + (b - a) * u;
const esc = s => String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;");
const tw = (s, size, mono) => String(s).length * size * (mono ? 0.61 : 0.55);
const pop = (t, a, d = 0.25) => (t >= a && t < a + d) ? 1 - (t - a) / d : 0;
const win = (t, a, b, fi = 0.4, fo = 0.3) => Math.min(prog(t, a, a + fi), 1 - prog(t, b - fo, b));

// ---------- drawing ----------
let out; const add = s => out.push(s);
const g0 = (op = 1, tr = "") => add(`<g opacity="${clamp(op).toFixed(3)}"${tr ? ` transform="${tr}"` : ""}>`);
const g1 = () => add("</g>");
function rect(x, y, w, h, fill, stroke, o = {}) {
  add(`<rect x="${x}" y="${y}" width="${Math.max(0, w)}" height="${Math.max(0, h)}" rx="${o.rx ?? 12}" fill="${fill}" stroke="${stroke}" stroke-width="${o.sw ?? 1.5}" opacity="${o.op ?? 1}"${o.dash ? ` stroke-dasharray="${o.dash}"` : ""}${o.glow ? ' filter="url(#glow)"' : ""}/>`);
}
function text(x, y, s, size, fill, o = {}) {
  add(`<text x="${x}" y="${y}" xml:space="preserve" font-family="${o.mono ? MONO : SANS}" font-size="${size}" font-weight="${o.w ?? 400}" fill="${fill}" text-anchor="${o.a ?? "start"}" opacity="${o.op ?? 1}"${o.deco ? ` text-decoration="${o.deco}"` : ""}>${esc(s)}</text>`);
}
// text made of colored runs: [[str, color, weight?], ...]
function runs(x, y, parts, size, o = {}) {
  add(`<text x="${x}" y="${y}" xml:space="preserve" font-family="${o.mono === false ? SANS : MONO}" font-size="${size}" opacity="${o.op ?? 1}">` +
    parts.map(([s, c, w]) => `<tspan fill="${c}" font-weight="${w ?? 400}">${esc(s)}</tspan>`).join("") + "</text>");
}
function line(x1, y1, x2, y2, stroke, o = {}) {
  add(`<line x1="${x1}" y1="${y1}" x2="${x2}" y2="${y2}" stroke="${stroke}" stroke-width="${o.sw ?? 1.5}" opacity="${o.op ?? 1}" stroke-linecap="round"${o.dash ? ` stroke-dasharray="${o.dash}"` : ""}${o.glow ? ' filter="url(#glow)"' : ""}/>`);
}
function folder(x, y, color) {
  add(`<path d="M${x} ${y + 3} h6 l2 2.5 h10 v11.5 h-18 z" fill="none" stroke="${color}" stroke-width="1.6" stroke-linejoin="round"/>`);
}
function chip(x, y, label, color, o = {}) {   // centered at (x, y) unless o.left
  const size = o.size ?? 15, h = o.h ?? 32;
  const w = o.w ?? tw(label, size, o.mono) + 34;
  const cx = o.left ? x : x - w / 2, cy = y - h / 2;
  g0(o.op ?? 1, o.scale ? `translate(${cx + w / 2},${y}) scale(${o.scale}) translate(${-(cx + w / 2)},${-y})` : "");
  rect(cx, cy, w, h, o.fill ?? P.card, color, {rx: h / 2, sw: 1.6, glow: o.glow ?? false});
  add(`<circle cx="${cx + 15}" cy="${y}" r="4" fill="${color}"/>`);
  text(cx + 27, y + size * 0.35, label, size, o.textColor ?? P.text, {w: o.weight ?? 500, mono: o.mono});
  g1();
  return w;
}
function caption(title, sub, op) {
  if (op <= 0) return;
  const dy = (1 - easeOut(clamp(op))) * 8;
  g0(op, `translate(0,${dy})`);
  text(60, 70, title, 34, P.text, {w: 700});
  text(60, 104, sub, 18, P.muted);
  g1();
}
function captions(t, list) {
  for (const [a, b, title, sub] of list) caption(title, sub, win(t, a, b));
}

// ---------- persistent: disk meter ----------
function diskLevel(t) {
  // fills during the hook, empties under the naive sweep, comes back on rewind,
  // eases down a little on apply and more once the timer takes over.
  const fill = lerp(0.58, 0.97, easeOut(prog(t, 0.35, 5.0)));
  if (t < T.sweep) return fill;
  if (t < T.freezeEnd) return lerp(0.97, 0.41, ease(prog(t, T.sweep, T.sweepEnd)));
  if (t < A.highlight) return lerp(0.41, 0.97, ease(prog(t, T.freezeEnd, T.rewindEnd)));
  if (t < U.night) return lerp(0.97, 0.86, ease(prog(t, A.highlight, A.highlight + 0.8)));
  return lerp(0.86, 0.66, ease(prog(t, U.night, U.night + 1.6)));
}
function diskMeter(t) {
  const op = Math.min(prog(t, 0.2, 0.6), 1 - prog(t, T.end - 0.4, T.end));
  if (op <= 0) return;
  const lv = diskLevel(t);
  const hot = lv > 0.9;
  let state = "filling", sc = P.muted;
  if (lv > 0.9) { state = "almost full"; sc = P.red; }
  if (t >= T.sweep + 0.6 && t < T.freezeEnd) { state = "space freed"; sc = P.amber; }
  if (t >= A.highlight) { state = "+1.15 GB back"; sc = P.green; }
  if (t >= U.night + 0.6) { state = "kept in check"; sc = P.green; }
  const x = 940, y = 34, w = 280, h = 62;
  const shake = hot && t < T.sweep ? Math.sin(t * 61) * 1.6 * prog(t, 4.0, 5.0) : 0;
  g0(op, `translate(${shake},0)`);
  rect(x, y, w, h, P.card, hot ? P.red : P.border, {rx: 12, glow: hot && t < T.sweep});
  text(x + 16, y + 24, "disk", 14, P.muted, {w: 600});
  text(x + w - 16, y + 24, state, 14, sc, {w: 600, a: "end"});
  rect(x + 16, y + 38, w - 32, 10, P.raised, P.border, {rx: 5, sw: 1});
  const barC = lv > 0.9 ? P.red : lv > 0.75 ? P.amber : P.green;
  rect(x + 16, y + 38, (w - 32) * lv, 10, barC, barC, {rx: 5, sw: 0});
  const bump = pop(t, A.highlight, 0.5);
  if (bump > 0) add(`<rect x="${x - 3}" y="${y - 3}" width="${w + 6}" height="${h + 6}" rx="14" fill="none" stroke="${P.green}" stroke-width="2" opacity="${bump}" filter="url(#glow)"/>`);
  g1();
}

// ---------- worktree card (grid + table) ----------
function wtCard(x, y, w, h, name, size, o = {}) {
  const stroke = o.stroke ?? P.border;
  g0(o.op ?? 1, o.tr ?? "");
  rect(x, y, w, h, o.fill ?? P.card, stroke, {rx: 10, sw: o.sw ?? 1.5, glow: o.glow, dash: o.dash});
  folder(x + 14, y + h / 2 - 10, o.icon ?? P.muted);
  text(x + 40, y + h / 2 + 5, name, 13.5, o.textColor ?? P.text, {mono: true, w: 500, deco: o.deco});
  text(x + w - 12, y + h / 2 + 5, size, 11.5, P.muted, {a: "end"});
  g1();
}

// ---------- scene 1-2: hook, naive sweep, freeze, rewind, morph ----------
function sweepTime(t) {
  // effective sweep clock: forward, hold on freeze, then run backwards on rewind
  if (t < T.freezeEnd) return t;
  return lerp(T.sweepEnd, T.sweep - 0.01, ease(prog(t, T.freezeEnd, T.rewindEnd)));
}
function sceneGrid(t) {
  captions(t, [
    [0.2, T.sweep, "Coding agents fill disks.", "Every task leaves a worktree, build output and caches behind."],
    [T.sweep, T.freeze, "The usual fix deletes whatever looks old.", "It works, until it removes work in progress."],
    [T.freeze + 0.1, T.freezeEnd + 0.1, "It just deleted work in progress.", "An agent was still in one. Another held a commit never pushed."],
    [T.freezeEnd + 0.2, T.gates + 2.4, "Put hostctl in between.", "Cleanup rules as reviewable data, checked again at the moment of deletion."],
  ]);
  const st = sweepTime(t);
  const freezeK = ease(prog(t, T.freeze, T.freeze + 0.4)) * (1 - ease(prog(t, T.freezeEnd - 0.3, T.freezeEnd)));
  const rewinding = t >= T.freezeEnd && t < T.rewindEnd;
  for (const c of GRID) {
    const gp = gridPos(c);
    const appear = easeBack(prog(t, c.appear, c.appear + 0.3));
    if (appear <= 0) continue;
    const cross = sweepCross(gp.x + gp.w / 2);
    const del = prog(st, cross, cross + 0.35);           // 0 alive .. 1 gone
    const redK = prog(st, cross - 0.05, cross + 0.1);
    let x = gp.x, y = gp.y, w = gp.w, h = gp.h, op = 1;
    if (c.focus >= 0 && t >= T.morphEnd) continue;   // the gates scene owns the rows now
    if (c.focus >= 0) {
      const rp = rowPos(c.focus);
      const mk = ease(prog(t, T.rewindEnd + c.focus * 0.07, T.morphEnd - 0.35 + c.focus * 0.07));   // staggered by row
      x = lerp(gp.x, rp.x, mk); y = lerp(gp.y, rp.y, mk); w = lerp(gp.w, rp.w, mk); h = lerp(gp.h, rp.h, mk);
    } else op = 1 - ease(prog(t, T.rewindEnd, T.rewindEnd + 0.5));
    if (op <= 0) continue;
    // ghost outline where a work-in-progress card used to be; faint outlines for everything else that went
    const wip = c.focus === 1 || c.focus === 2;
    if (!wip && del > 0.5 && t < T.freezeEnd + 0.2 && freezeK > 0)
      rect(gp.x, gp.y, gp.w, gp.h, "none", P.border, {rx: 10, dash: "4 6", op: 0.5 * freezeK});
    if (wip && del > 0.5 && t < T.freezeEnd + 0.2) {
      wtCard(gp.x, gp.y, gp.w, gp.h, c.name, "", {fill: "none", stroke: P.red, dash: "5 5", textColor: P.red, icon: P.red,
        deco: "line-through", op: 0.35 + 0.65 * freezeK, glow: freezeK > 0.5});
    }
    if (del >= 1) continue;
    const s = appear * (1 - 0.25 * del);
    const sy = 1 - del;
    const tr = `translate(${x + w / 2},${y + h / 2 + del * 18}) scale(${s},${s * sy}) translate(${-(x + w / 2)},${-(y + h / 2)})`;
    const dimOthers = c.focus >= 0 ? 1 : 1 - 0.5 * freezeK;
    wtCard(x, y, w, h, c.name, c.size, {tr, op: op * (1 - del) * dimOthers,
      stroke: redK > 0 && del < 1 ? P.red : P.border, icon: redK > 0 ? P.red : P.muted});
  }
  // sweep line
  const sx = lerp(SWEEP_X0, SWEEP_X1, prog(st, T.sweep, T.sweepEnd));
  const lineOp = (prog(st, T.sweep - 0.01, T.sweep + 0.1) * (1 - prog(st, T.sweepEnd - 0.1, T.sweepEnd))) *
    (rewinding ? 1 : 1);
  if (lineOp > 0 && t < T.rewindEnd) {
    const col = rewinding ? P.brand : P.red;
    line(sx, 136, sx, 676, col, {sw: 2.5, glow: true, op: lineOp});
    const label = rewinding ? "◀◀  rewind" : "find ~/code -mtime +14 -exec rm -rf {} +";
    const lw = tw(label, 14, true) + 30;
    const lx = clamp(sx - lw / 2, 40, 1240 - lw);
    g0(lineOp);
    rect(lx, 676, lw, 30, P.raised, col, {rx: 8, sw: 1.6});
    text(lx + 15, 696, label, 14, col, {mono: true, w: 600});
    g1();
  }
  // freeze callouts
  if (freezeK > 0) {
    const tags = [[1, "✗ 1 commit was never pushed"], [2, "✗ an agent was still working here"]];
    for (const [fi, label] of tags) {
      const c = GRID.find(g => g.focus === fi), gp = gridPos(c);
      const k = easeOut(prog(t, T.freeze + 0.2 + fi * 0.25, T.freeze + 0.6 + fi * 0.25)) * freezeK;
      const lw = tw(label, 15) + 34;
      const lx = Math.min(gp.x + 20, 1240 - lw);
      g0(k, `translate(0,${(1 - k) * 6})`);
      rect(lx, gp.y + gp.h + 6, lw, 32, P.raised, P.red, {rx: 16, sw: 1.8, glow: true});
      text(lx + 17, gp.y + gp.h + 27, label, 15, P.text, {w: 600});
      g1();
    }
  }
  // rewind tint
  if (rewinding) add(`<rect width="1280" height="720" fill="${P.brand}" opacity="${0.05 * Math.sin(prog(t, T.freezeEnd, T.rewindEnd) * Math.PI)}"/>`);
}

// ---------- scene 3: gates ----------
const PX0 = 356, PW = 104, PG = 8, VX = 924, VW = 296;
function gateState(t, i, j) {
  const tm = rowTiming(i), r = ROWS[i];
  if (j >= tm.checks.length) return {k: 0, state: "skip"};
  const k = prog(t, tm.checks[j] - 0.06, tm.checks[j] + 0.12);
  return {k, state: k <= 0 ? "wait" : r.fail === j ? "fail" : "pass", at: tm.checks[j]};
}
function sceneGates(t) {
  captions(t, [
    [T.gates + 2.4, T.gates + 6.4, "Nothing is deleted from a guess.", "A worktree goes only if it is clean, pushed and not in use."],
    [T.gates + 6.4, T.review, "If it can't prove that, it keeps it.", "And it tells you which check failed."],
  ]);
  const inK = ease(prog(t, T.morphEnd - 0.4, T.morphEnd + 0.3));
  const outK = ease(prog(t, T.review, T.review + 0.6));
  if (inK <= 0 || outK >= 1) return;
  // header
  g0(inK * (1 - outK));
  runs(60, 152, [["hostctl", P.brand, 700], [" · linked-worktrees", P.muted]], 13);
  text(PX0, 152, "gates · all must pass", 13, P.muted, {w: 600});
  text(VX, 152, "verdict", 13, P.muted, {w: 600});
  g1();
  for (let i = 0; i < ROWS.length; i++) {
    const r = ROWS[i], rp = rowPos(i), tm = rowTiming(i), cy = rp.y + rp.h / 2;
    const keepRow = r.fail >= 0;
    const rowOut = 1 - outK;
    // reclaim rows are carried into the review sheet by sceneReview
    if (t >= T.morphEnd && !(t >= T.review && !keepRow)) {
      const active = t >= tm.start && t < tm.verdict + 0.4;
      const vk = easeOut(prog(t, tm.verdict, tm.verdict + 0.3));
      const stroke = vk > 0 ? (keepRow ? P.amber : P.green) : active ? P.brand : P.border;
      wtCard(rp.x, rp.y, rp.w, rp.h, r.name, r.size, {stroke, glow: active, op: keepRow ? rowOut : 1,
        icon: vk > 0 ? stroke : P.muted, sw: vk > 0 || active ? 2 : 1.5});
    }
    // pills
    for (let j = 0; j < GATES.length; j++) {
      const x = PX0 + j * (PW + PG);
      const gs = gateState(t, i, j);
      const appear = inK * rowOut;
      let stroke = P.border, fill = P.card, tc = P.dim, mark = "";
      if (gs.state === "pass") { stroke = P.green; tc = P.text; mark = "✓ "; }
      if (gs.state === "fail") { stroke = P.amber; fill = "#2b2111"; tc = P.amber; mark = "✗ "; }
      const skipDim = gs.state === "skip" && t > tm.verdict ? 0.35 : 1;
      const sc = 1 + 0.12 * pop(t, gs.at ?? -9, 0.25);
      g0(appear * skipDim, `translate(${x + PW / 2},${cy}) scale(${sc}) translate(${-(x + PW / 2)},${-cy})`);
      rect(x, cy - 15, PW, 30, fill, stroke, {rx: 15, sw: 1.5, glow: gs.state === "fail"});
      text(x + PW / 2, cy + 4.5, mark + GATES[j], 12.5, tc, {a: "middle", w: gs.state === "wait" || gs.state === "skip" ? 400 : 600});
      g1();
    }
    // scan beam
    if (t >= tm.start && t < tm.verdict) {
      const last = tm.checks[tm.checks.length - 1];
      const bx = lerp(PX0 - 10, PX0 + tm.checks.length * (PW + PG) - PG + 10, prog(t, tm.start, last + 0.1));
      line(bx, cy - 22, bx, cy + 22, P.brand, {sw: 2, glow: true, op: 0.9});
    }
    // verdict
    const vk = easeBack(prog(t, tm.verdict, tm.verdict + 0.3));
    if (vk > 0) {
      const c = keepRow ? P.amber : P.green;
      chip(VX, cy, r.verdict, c, {left: true, w: VW, op: Math.min(1, vk) * rowOut, scale: vk, size: 14.5,
        fill: keepRow ? P.card : "#12261a", glow: !keepRow});
    }
  }
  // counters
  const nRe = ROWS.filter((r, i) => r.fail < 0 && t >= rowTiming(i).verdict).length;
  const nKeep = ROWS.filter((r, i) => r.fail >= 0 && t >= rowTiming(i).verdict).length;
  const bytes = ROWS.reduce((s, r, i) => s + (r.fail < 0 && t >= rowTiming(i).verdict ? parseInt(r.size) : 0), 0);
  const ck = prog(t, T.gates, T.gates + 0.4) * (1 - outK);
  if (ck > 0) {
    g0(ck);
    const bs1 = 1 + 0.2 * Math.max(...ROWS.map((r, i) => r.fail < 0 ? pop(t, rowTiming(i).verdict, 0.3) : 0));
    const bs2 = 1 + 0.2 * Math.max(...ROWS.map((r, i) => r.fail >= 0 ? pop(t, rowTiming(i).verdict, 0.3) : 0));
    add(`<g transform="translate(470,652) scale(${bs1}) translate(-470,-652)">`);
    text(470, 660, `✓ ${nRe} to reclaim`, 24, P.green, {w: 700, a: "middle", mono: true}); g1();
    text(470, 686, bytes >= 1000 ? `${(bytes / 1000).toFixed(2)} GB` : `${bytes} MB`, 14, P.muted, {a: "middle"});
    add(`<g transform="translate(810,652) scale(${bs2}) translate(-810,-652)">`);
    text(810, 660, `● ${nKeep} kept`, 24, P.amber, {w: 700, a: "middle", mono: true}); g1();
    text(810, 686, "each with the failed check", 14, P.muted, {a: "middle"});
    g1();
  }
}

// ---------- scene 4: review sheet ----------
const SH = {x: 300, y: 150, w: 680, h: 470};
const SHROW = i => ({x: SH.x + 22, y: SH.y + 112 + i * 100, w: SH.w - 44, h: 88});
const GATES_PASSED = [
  "✓ worktree_registered  ✓ vcs_clean  ✓ untracked_absent  ✓ vcs_synced:origin",
  "✓ active_claim_absent  ✓ protect_marker_absent  ✓ min_age_hours:336",
];
function sceneReview(t) {
  captions(t, [[T.review + 0.3, T.apply, "A person signs off on the exact candidates.", "Bound to this host, these rules and each directory. Good for one day."]]);
  if (t < T.review || t >= T.apply + 0.8) return;
  const open = ease(prog(t, R.open, R.settle));
  const leave = ease(prog(t, T.apply, T.apply + 0.5));
  g0(1 - leave, `translate(${-60 * leave},0)`);
  // sheet frame grows from the table area
  const fx = lerp(60, SH.x, open), fy = lerp(150, SH.y, open), fw = lerp(1160, SH.w, open), fh = lerp(450, SH.h, open);
  rect(fx, fy, fw, fh, P.raised, P.brand, {rx: 16, sw: 2, op: open, glow: true});
  const c = prog(t, R.settle - 0.2, R.settle + 0.2);
  // the two reclaim rows travel into the sheet
  [0, 3].forEach((ri, k) => {
    const rp = rowPos(ri), sr = SHROW(k);
    const x = lerp(rp.x, sr.x, open), y = lerp(rp.y, sr.y, open), w = lerp(rp.w, sr.w, open), h = lerp(rp.h, sr.h, open);
    const checked = t >= (k === 0 ? R.check1 : R.check2);
    rect(x, y, w, h, P.card, checked ? P.green : P.border, {rx: 10, sw: checked ? 2 : 1.5});
    // header line of the row: checkbox, name, size
    const hy = lerp(y + h / 2 + 5, y + 30, open);
    const nameX = lerp(x + 42, x + 56, open);
    if (open < 0.6) folder(x + 14, y + h / 2 - 10, P.green);
    g0(c);
    rect(x + 18, y + 14, 22, 22, checked ? P.green : P.card, checked ? P.green : P.muted, {rx: 5, sw: 1.8});
    if (checked) text(x + 29, y + 31, "✓", 16, P.bg, {w: 800, a: "middle"});
    g1();
    text(nameX, hy, ROWS[ri].name, lerp(15, 18, open), P.text, {mono: true, w: 600});
    text(x + w - 16, hy, ROWS[ri].size, 14, P.muted, {a: "end"});
    g0(c);
    text(x + 56, y + 56, GATES_PASSED[0], 12, P.green, {mono: true});
    text(x + 56, y + 74, GATES_PASSED[1], 12, P.green, {mono: true});
    g1();
  });
  if (c > 0) {
    g0(c);
    text(SH.x + 22, SH.y + 42, "Review sheet", 24, P.text, {w: 700});
    text(SH.x + 22, SH.y + 68, "hostctl storage review --class linked-worktrees", 14, P.brand, {mono: true});
    text(SH.x + 22, SH.y + 92, "bound to this host · rules sha256:be65d4ab… · each directory's inode", 13, P.muted, {mono: true});
    chip(SH.x + SH.w - 22 - 150, SH.y + 36, "expires in 24 h", P.amber, {w: 150, size: 14, left: true});
    // acknowledged_by field
    const fy2 = SH.y + 332;
    text(SH.x + 22, fy2 + 23, "acknowledged_by", 15, P.muted, {mono: true});
    const focused = t >= R.field;
    rect(SH.x + 190, fy2, 200, 36, P.card, focused ? P.brand : P.border, {rx: 8, sw: focused ? 2 : 1.5});
    const typed = typedChars(t, "you", R.type0, R.type1);
    text(SH.x + 204, fy2 + 24, typed, 17, P.text, {mono: true, w: 600});
    if (focused && t < R.sign && Math.floor(t * 2.5) % 2 === 0)
      line(SH.x + 205 + tw(typed, 17, true), fy2 + 9, SH.x + 205 + tw(typed, 17, true), fy2 + 28, P.text, {sw: 1.6});
    // sign button
    const signed = t >= R.sign;
    const press = pop(t, R.sign, 0.2);
    const bx = SH.x + SH.w - 182, by = fy2 - 4;
    add(`<g transform="translate(${bx + 80},${by + 22}) scale(${1 - 0.06 * press}) translate(${-(bx + 80)},${-(by + 22)})">`);
    rect(bx, by, 160, 44, signed ? P.brand : P.card, P.brand, {rx: 10, glow: signed});
    text(bx + 80, by + 28, signed ? "✓ Signed" : "Sign sheet", 17, signed ? P.bg : P.brand, {w: 700, a: "middle"});
    g1();
    text(SH.x + 22, SH.y + 420, "Apply checks each one again. If it has gone dirty, unpushed or in use, it is kept.", 14, P.muted);
    const sk = prog(t, R.stamp, R.stamp + 0.3);
    if (sk > 0) text(SH.x + 22, SH.y + 392, "signed by you · bound to these two directories · good until tomorrow", 14, P.green, {w: 600, op: sk});
    const flash = pop(t, R.stamp, 0.6);
    if (flash > 0) add(`<rect x="${SH.x - 4}" y="${SH.y - 4}" width="${SH.w + 8}" height="${SH.h + 8}" rx="18" fill="none" stroke="${P.green}" stroke-width="3" opacity="${flash}" filter="url(#glow)"/>`);
    g1();
  }
  cursor(t);
  g1();
}
function cursor(t) {
  const cb = k => [SHROW(k).x + 29, SHROW(k).y + 25];
  const field = [SH.x + 300, SH.y + 350];
  const sign = [SH.x + SH.w - 102, SH.y + 350];
  const keys = [[R.cursorIn, [1180, 690]], [R.check1 - 0.2, cb(0)], [R.check1 + 0.2, cb(0)], [R.check2 - 0.2, cb(1)],
    [R.check2 + 0.15, cb(1)], [R.field - 0.15, field], [R.sign - 0.4, field], [R.sign - 0.1, sign], [R.sign + 0.4, sign],
    [R.cursorOut, [1250, 700]]];
  if (t < keys[0][0] || t > keys[keys.length - 1][0]) return;
  let pt = keys[0][1];
  for (let i = 0; i < keys.length - 1; i++) {
    const [ta, pa] = keys[i], [tb, pb] = keys[i + 1];
    if (t >= ta && t <= tb) { const u = ease(prog(t, ta, tb)); pt = [lerp(pa[0], pb[0], u), lerp(pa[1], pb[1], u)]; }
  }
  const op = Math.min(prog(t, keys[0][0], keys[0][0] + 0.3), 1 - prog(t, keys[keys.length - 1][0] - 0.3, keys[keys.length - 1][0]));
  for (const c of [R.check1, R.check2, R.field, R.sign]) {
    const r = prog(t, c, c + 0.45);
    if (r > 0 && r < 1) add(`<circle cx="${pt[0]}" cy="${pt[1]}" r="${8 + 26 * easeOut(r)}" fill="none" stroke="${P.text}" stroke-width="2" opacity="${0.7 * (1 - r)}"/>`);
  }
  const press = Math.max(...[R.check1, R.check2, R.field, R.sign].map(c => pop(t, c, 0.2)));
  add(`<g transform="translate(${pt[0]},${pt[1]}) scale(${1.15 - 0.12 * press})" opacity="${op}">` +
    `<path d="M0 0 L0 22 L6 17 L10 26 L14 24 L10 15.5 L18 15.5 Z" fill="#fff" stroke="#0d1117" stroke-width="1.6" stroke-linejoin="round"/></g>`);
}

// ---------- scene 5: terminal ----------
const TERM = {x: 150, y: 140, w: 980, h: 486};
const K = P.blue, S = P.text, N = "#ffa657", G = P.green, M = P.muted;
const OUTPUT = [
  [["{", M]],
  [["  ", M], ['"command"', K], [": ", M], ['"storage.apply"', S], [", ", M], ['"ok"', K], [": ", M], ["true", N], [",", M]],
  [["  ", M], ['"side_effect_class"', K], [": ", M], ['"local_operational_write"', S], [",", M]],
  [["  ", M], ['"result"', K], [": {", M], ['"actions"', K], [": [", M]],
  [["    {", M], ['"path"', K], [": ", M], ['"~/code/wt/agent-fix-login"', S], [", ", M], ['"result"', K], [": ", M], ['"applied"', G, 700], [",", M]],
  [["     ", M], ['"reason"', K], [": ", M], ['"delivered tree removed without force; HEAD retained at refs/hostctl/reclaimed/7782…"', S], ["},", M]],
  [["    {", M], ['"path"', K], [": ", M], ['"~/code/wt/agent-search-index"', S], [", ", M], ['"result"', K], [": ", M], ['"applied"', G, 700], [", …},", M]],
  [["    …", M]],
  [["  ], ", M], ['"summary"', K], [": {", M], ['"applied"', K], [": ", M], ["2", N], [", ", M], ['"skipped_in_use"', K], [": ", M], ["0", N], [", ", M], ['"failed"', K], [": ", M], ["0", N], [",", M]],
  [["    ", M], ['"measured_reclaimed_bytes"', K], [": ", M], ["1150000277", N, 700], ["}}", M]],
  [["}", M]],
];
function sceneTerminal(t) {
  captions(t, [[T.apply + 0.3, T.unattended, "Apply checks every target again.", "Removed by git worktree remove, never forced. Each HEAD is kept as a ref."]]);
  const open = easeOut(prog(t, A.open - 0.2, A.open + 0.3));
  const leave = ease(prog(t, T.unattended, T.unattended + 0.5));
  if (open <= 0 || leave >= 1) return;
  g0(open * (1 - leave), `translate(0,${(1 - open) * 16 - leave * 16})`);
  rect(TERM.x, TERM.y, TERM.w, TERM.h, "#0a0d12", P.border, {rx: 12});
  add(`<path d="M${TERM.x} ${TERM.y + 34} h${TERM.w}" stroke="${P.border}" stroke-width="1"/>`);
  ["#ff5f57", "#febc2e", "#28c840"].forEach((c, i) => add(`<circle cx="${TERM.x + 20 + i * 20}" cy="${TERM.y + 17}" r="6" fill="${c}" opacity="0.85"/>`));
  text(TERM.x + TERM.w / 2, TERM.y + 22, "~/code — zsh", 13, P.muted, {a: "middle"});
  const lx = TERM.x + 24, ly = TERM.y + 70, LH = 26, FS = 15;
  const t1 = typedChars(t, CMD1, A.type1, A.type1End), t2 = typedChars(t, CMD2, A.type2, A.type2End);
  runs(lx, ly, [["$ ", P.green, 700], [t1, P.text]], FS);
  if (t >= A.type2 - 0.2) runs(lx, ly + LH, [["$ ", P.green, 700], [t2, P.text]], FS);
  const caretLine = t < A.type2 - 0.2 ? 0 : 1, caretStr = caretLine ? t2 : t1;
  if (t < A.out && Math.floor(t * 2.5) % 2 === 0) {
    const cx = lx + tw("$ " + caretStr, FS, true);
    rect(cx + 1, ly + caretLine * LH - 14, 9, 18, P.text, P.text, {rx: 1, sw: 0});
  }
  OUTPUT.forEach((parts, i) => {
    const a = A.out + i * A.outStep;
    if (t < a) return;
    const y = ly + (i + 2) * LH + 8;
    const hl = (i === 5 || i === 9) ? easeOut(prog(t, A.highlight + (i === 9 ? 0.25 : 0), A.highlight + 0.5 + (i === 9 ? 0.25 : 0))) : 0;
    if (hl > 0) rect(lx - 10, y - 18, TERM.w - 28, 25, "#12261a", P.green, {rx: 6, sw: 1.2, op: hl});
    runs(lx, y, parts, FS - 0.5, {op: prog(t, a, a + 0.08)});
  });
  // reclaimed callout under the terminal
  const ck = easeBack(prog(t, A.highlight + 0.4, A.highlight + 0.8));
  if (ck > 0) chip(640, TERM.y + TERM.h + 30, "1.15 GB back · 2 applied · 0 failed · 4 worktrees untouched", P.green,
    {scale: ck, op: Math.min(1, ck), size: 15, glow: true, fill: "#12261a"});
  g1();
}

// ---------- scene 6: unattended ----------
const DIFF = [
  [" ", '"worktree-build-output": {'],
  ["-", '  "eligibility": "review",'],
  ["+", '  "eligibility": "auto",'],
  [" ", '  …'],
  [" ", '"tool-caches": {'],
  ["-", '  "eligibility": "review",'],
  ["+", '  "eligibility": "auto",'],
  [" ", '  …'],
  [" ", '"linked-worktrees": {'],
  [" ", '  "eligibility": "review",', "← stays on review"],
  [" ", '  …'],
  ["+", '"supervisor": {"schedule": {"hour": 4, "minute": 15}}'],
];
function sceneUnattended(t) {
  captions(t, [[T.unattended + 0.3, T.end, "Then let it run while you sleep.", "Opting in is a diff you review. One binary, on macOS and Linux. No daemon."]]);
  const open = easeOut(prog(t, T.unattended, T.unattended + 0.5));
  const leave = ease(prog(t, T.end - 0.5, T.end));
  if (open <= 0 || leave >= 1) return;
  g0(open * (1 - leave));
  // diff card
  const D = {x: 60, y: 150, w: 580, h: 400};
  rect(D.x, D.y, D.w, D.h, "#0a0d12", P.border, {rx: 12});
  add(`<path d="M${D.x} ${D.y + 34} h${D.w}" stroke="${P.border}" stroke-width="1"/>`);
  text(D.x + 18, D.y + 22, "storage/ephemeral.json", 13, P.muted, {mono: true, w: 600});
  text(D.x + D.w - 18, D.y + 22, "your rules repo · reviewed as a PR", 13, P.muted, {a: "end"});
  DIFF.forEach(([sign, s, note], i) => {
    const a = U.diff + i * U.diffStep;
    const k = prog(t, a, a + 0.15);
    if (k <= 0) return;
    const y = D.y + 66 + i * 28;
    const c = sign === "+" ? P.green : sign === "-" ? P.red : P.text;
    if (sign !== " ") rect(D.x + 8, y - 18, D.w - 16, 25, sign === "+" ? "#12261a" : "#2a1215", "none", {rx: 4, sw: 0, op: k});
    runs(D.x + 18, y, [[sign + " ", c, 700], [s, sign === " " ? P.muted : c]], 14.5, {op: k});
    if (note) text(D.x + D.w - 18, y, note, 13, P.amber, {a: "end", op: k, w: 600});
  });
  // OS cards
  const osCard = (y, at, os, kind, unit) => {
    const k = easeOut(prog(t, at, at + 0.4));
    if (k <= 0) return;
    g0(k, `translate(${(1 - k) * 24},0)`);
    rect(680, y, 540, 112, P.card, P.border, {rx: 12});
    text(704, y + 38, os, 22, P.text, {w: 700});
    text(704, y + 64, kind, 15, P.muted);
    text(704, y + 92, unit, 16, P.brand, {mono: true, w: 600});
    chip(1220 - 20 - 250, y + 38, "derived · repaired · removable", P.brand, {w: 250, size: 13, h: 28, left: true});
    g1();
  };
  osCard(150, U.mac, "macOS", "LaunchAgent in the user domain", "dev.hostctl.storage-auto");
  osCard(282, U.linux, "Linux", "systemd user timer + one-shot service", "hostctl-storage-auto.timer");
  // night run
  const nk = easeOut(prog(t, U.night, U.night + 0.5));
  if (nk > 0) {
    g0(nk, `translate(0,${(1 - nk) * 10})`);
    rect(680, 414, 540, 156, P.card, P.brand, {rx: 12, glow: true});
    add(`<path d="M720 452 a22 22 0 1 0 22 30 a17 17 0 1 1 -22 -30 z" fill="${P.amber}" opacity="0.9"/>`);
    text(770, 478, "04:15", 40, P.text, {mono: true, w: 700});
    text(900, 470, "every night", 16, P.text, {w: 600});
    text(900, 492, "storage auto · plan + apply in one", 14, P.muted);
    text(704, 532, "Bounded by item and byte ceilings in the rules.", 14, P.muted);
    text(704, 554, "Stops and says why when it cannot tell.", 14, P.muted);
    g1();
  }
  g1();
}

// ---------- end card ----------
function sceneEnd(t) {
  const k = ease(prog(t, T.end - 0.3, T.end + 0.5));
  if (k <= 0) return;
  g0(k);
  const s = 0.94 + 0.06 * easeOut(prog(t, T.end, T.end + 0.8));
  add(`<g transform="translate(640,300) scale(${s}) translate(-640,-300)">`);
  text(640, 312, "hostctl", 84, P.brand, {w: 700, a: "middle", mono: true});
  g1();
  const a = easeOut(prog(t, T.end + 0.4, T.end + 0.9));
  g0(a, `translate(0,${(1 - a) * 8})`);
  text(640, 366, "Reclaims disk on agent machines", 28, P.text, {a: "middle", w: 600});
  text(640, 402, "without deleting work in progress.", 28, P.text, {a: "middle", w: 600});
  g1();
  const u = easeOut(prog(t, T.end + 1.1, T.end + 1.6));
  g0(u);
  rect(340, 446, 600, 58, P.card, P.border, {rx: 10});
  text(640, 483, "github.com/Git-on-my-level/hostctl", 22, P.text, {a: "middle", mono: true});
  text(640, 548, "macOS + Linux · one binary · MIT · safe to leave unattended", 17, P.muted, {a: "middle"});
  g1();
  g1();
}

export function render(t) {
  out = [];
  add(`<defs><filter id="glow" x="-40%" y="-40%" width="180%" height="180%"><feGaussianBlur stdDeviation="3.2" result="b"/><feMerge><feMergeNode in="b"/><feMergeNode in="SourceGraphic"/></feMerge></filter>` +
    `<radialGradient id="vig" cx="50%" cy="50%" r="75%"><stop offset="60%" stop-color="#000" stop-opacity="0"/><stop offset="100%" stop-color="#000" stop-opacity="0.45"/></radialGradient></defs>`);
  add(`<rect width="1280" height="720" fill="${P.bg}"/>`);
  if (t < T.review + 0.8) sceneGrid(t);
  if (t >= T.morphEnd - 0.5 && t < T.review + 0.8) sceneGates(t);
  if (t >= T.review - 0.1 && t < T.apply + 0.8) sceneReview(t);
  if (t >= T.apply - 0.1 && t < T.unattended + 0.6) sceneTerminal(t);
  if (t >= T.unattended - 0.1 && t < T.end + 0.1) sceneUnattended(t);
  diskMeter(t);
  if (t >= T.end - 0.4) sceneEnd(t);
  const fadeIn = 1 - prog(t, 0, 0.25), fadeOut = prog(t, T.total - 0.6, T.total);
  if (fadeIn > 0 || fadeOut > 0) add(`<rect width="1280" height="720" fill="#000" opacity="${Math.max(fadeIn, fadeOut)}"/>`);
  add(`<rect width="1280" height="720" fill="url(#vig)"/>`);
  return out.join("");
}

export const DURATION = T.total;
