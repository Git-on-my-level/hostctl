// Writes public/launch-audio.wav: music and sound effects as one piece, from
// the same timeline the picture uses. Pure JS synthesis, no samples, no
// network. Key: D minor (hook, tension) resolving to F major (hostctl).
import fs from "node:fs";
import path from "node:path";
import {fileURLToPath} from "node:url";
import {T, events} from "../src/timeline.js";

const SR = 48000;
const N = Math.ceil(T.total * SR);
const music = [new Float32Array(N), new Float32Array(N)];
const sfx = [new Float32Array(N), new Float32Array(N)];
const send = [new Float32Array(N), new Float32Array(N)];   // reverb send

let seed = 7;
const rnd = () => (seed = (seed * 16807) % 2147483647) / 2147483647;
const noise = () => rnd() * 2 - 1;
const hz = m => 440 * Math.pow(2, (m - 69) / 12);          // midi -> Hz
const NOTE = {C: 0, D: 2, E: 4, F: 5, G: 7, A: 9, B: 11, Bb: 10};
const m = (name, oct) => 12 * (oct + 1) + NOTE[name];

// generic voice: additive harmonics with an envelope, written into a bus
function voice(bus, t0, dur, freq, amp, o = {}) {
  const a = o.attack ?? 0.005, r = o.release ?? 0.05, dec = o.decay ?? 0;   // dec: exp decay time constant
  const harm = o.harm ?? [1];
  const pan = o.pan ?? 0, gl = Math.cos((pan + 1) * Math.PI / 4), gr = Math.sin((pan + 1) * Math.PI / 4);
  const s0 = Math.max(0, Math.floor(t0 * SR)), s1 = Math.min(N, Math.floor((t0 + dur + r) * SR));
  const glide = o.glideTo;
  const ph = harm.map(() => rnd() * Math.PI * 2);
  let phase = 0;
  for (let s = s0; s < s1; s++) {
    const t = s / SR - t0;
    let env = t < a ? t / a : 1;
    if (dec) env *= Math.exp(-(t - Math.min(t, a)) / dec);
    if (t > dur) env *= Math.max(0, 1 - (t - dur) / r);
    const f = glide ? freq * Math.pow(glide / freq, Math.min(1, t / dur)) : freq;
    phase += 2 * Math.PI * f / SR;
    let v = 0;
    for (let h = 0; h < harm.length; h++) v += harm[h] * Math.sin(phase * (h + 1) + ph[h]);
    v *= amp * env;
    bus[0][s] += v * gl; bus[1][s] += v * gr;
    if (o.wet) { send[0][s] += v * gl * o.wet; send[1][s] += v * gr * o.wet; }
  }
}
// filtered noise burst; lp/hp are one-pole coefficients (0..1), env shape by attack/decay
function noiseHit(bus, t0, dur, amp, o = {}) {
  const s0 = Math.max(0, Math.floor(t0 * SR)), s1 = Math.min(N, Math.floor((t0 + dur) * SR));
  let lp = 0, lp2 = 0;
  const pan = o.pan ?? 0, gl = Math.cos((pan + 1) * Math.PI / 4), gr = Math.sin((pan + 1) * Math.PI / 4);
  for (let s = s0; s < s1; s++) {
    const u = (s - s0) / (s1 - s0);
    const k = o.lpFrom !== undefined ? o.lpFrom + (o.lpTo - o.lpFrom) * u : (o.lp ?? 0.2);
    lp += k * (noise() - lp);
    lp2 += (o.hp ?? 0) * (lp - lp2);
    let v = o.hp ? lp - lp2 : lp;
    const env = o.rise ? Math.pow(u, 2) * (1 - Math.pow(u, 12)) : (u < 0.02 ? u / 0.02 : Math.exp(-(u - 0.02) * (o.decay ?? 6)));
    v *= amp * env;
    bus[0][s] += v * gl; bus[1][s] += v * gr;
    if (o.wet) { send[0][s] += v * gl * o.wet; send[1][s] += v * gr * o.wet; }
  }
}

const PAD = [1, 0.5, 0.33, 0.22, 0.12, 0.07];
const PLUCK = [1, 0.35, 0.12, 0.05];
const BELL = [1, 0, 0.3, 0, 0.12];
function pad(t0, dur, notes, amp) {
  for (const n of notes) for (const det of [-0.06, 0.06])
    voice(music, t0, dur, hz(n + det), amp, {harm: PAD, attack: 0.7, release: 1.0, pan: det * 6, wet: 0.5});
}

// ---------- music ----------
const Dm = [m("D", 3), m("F", 3), m("A", 3), m("D", 4)];
const F = [m("F", 3), m("A", 3), m("C", 4), m("F", 4)];
const C = [m("C", 3), m("G", 3), m("C", 4), m("E", 4)];
const Bb = [m("Bb", 2), m("F", 3), m("Bb", 3), m("D", 4)];
const BEAT = 0.625;   // 96 bpm

// hook: D minor pad and a pulsing sub that builds until the sweep
pad(0, T.sweep - 0.2, Dm, 0.018);
for (let t = 0.3; t < T.sweepEnd; t += BEAT / 2) {
  const k = Math.min(1, t / T.sweep);
  voice(music, t, 0.18, hz(m("D", 2)), 0.05 + 0.09 * k, {harm: [1, 0.3], attack: 0.004, decay: 0.12, release: 0.05});
}
for (let i = 0, t = 1.25; t < T.sweep; i++, t += BEAT) {
  const seq = [m("A", 4), m("D", 5), m("F", 5), m("E", 5)];
  voice(music, t, 0.2, hz(seq[i % 4]), 0.03, {harm: PLUCK, decay: 0.25, release: 0.2, pan: (i % 2 ? 0.3 : -0.3), wet: 0.4});
}
pad(T.sweep, T.sweepEnd - T.sweep, [m("D", 3), m("Bb", 3), m("D", 4)], 0.016);
// freeze: tape stop into a quiet low drone
voice(music, T.freeze, 0.5, hz(m("D", 2)), 0.12, {harm: [1, 0.4], glideTo: hz(m("D", 1)), release: 0.1});
voice(music, T.freeze + 0.3, T.freezeEnd - T.freeze - 0.3, hz(m("D", 2)), 0.03, {harm: [1, 0.2], attack: 0.8, release: 0.4, wet: 0.3});
voice(music, T.freeze + 0.3, T.freezeEnd - T.freeze - 0.3, hz(m("A", 2)), 0.018, {harm: [1, 0.2], attack: 1.2, release: 0.4, wet: 0.3});

// groove from the reveal to the end card: F  C  Dm  Bb, one chord per bar
const g0 = T.rewindEnd, BAR = BEAT * 4;
const prog = [F, C, Dm, Bb];
for (let b = 0, t = g0; t < T.end - 0.1; b++, t += BAR) {
  const ch = prog[b % 4], len = Math.min(BAR, T.end - t);
  pad(t, len, ch, 0.016);
  voice(music, t, len * 0.9, hz(ch[0] - 12), 0.05, {harm: [1, 0.25], attack: 0.02, release: 0.3});
  // plucked arpeggio in eighths, quieter while the terminal types
  const arp = [ch[1] + 12, ch[2] + 12, ch[3] + 12, ch[2] + 12];
  for (let e = 0; e < 8; e++) {
    const te = t + e * BEAT / 2;
    if (te > T.end - 0.1) break;
    const quiet = te > T.apply && te < T.apply + 4 ? 0.5 : 1;
    voice(music, te, 0.15, hz(arp[e % 4]), 0.022 * quiet, {harm: PLUCK, decay: 0.18, release: 0.15, pan: e % 2 ? 0.35 : -0.35, wet: 0.45});
  }
  // soft kick on beats 1 and 3 once the gates start
  if (t >= T.gates - 0.1) for (const kb of [0, 2]) {
    const tk = t + kb * BEAT;
    if (tk < T.end - 0.1) voice(music, tk, 0.16, 110, 0.085, {harm: [1], glideTo: 42, release: 0.04});
  }
}
// end: F add9 swell and a bell arpeggio
pad(T.end - 0.2, T.total - T.end - 0.6, [m("F", 2), m("C", 3), m("F", 3), m("A", 3), m("G", 4), m("C", 5)], 0.02);
voice(music, T.end, T.total - T.end - 0.8, hz(m("F", 1)), 0.09, {harm: [1, 0.3], attack: 0.05, release: 0.8});
[m("F", 5), m("A", 5), m("C", 6), m("F", 6)].forEach((n, i) =>
  voice(music, T.end + 0.4 + i * 0.12, 0.6, hz(n), 0.035, {harm: BELL, decay: 0.9, release: 0.6, wet: 0.7}));

// ---------- sound effects ----------
const PENTA = [m("F", 5), m("G", 5), m("A", 5), m("C", 6), m("D", 6)];
for (const e of events()) {
  const t = e.t;
  switch (e.kind) {
    case "pop": voice(sfx, t, 0.05, hz(PENTA[Math.floor(rnd() * 5)] + 12 * (rnd() < 0.3)), 0.025 + 0.03 * (e.v ?? 0.5),
      {harm: [1, 0.2], decay: 0.06, release: 0.05, pan: rnd() * 1.2 - 0.6, wet: 0.35}); break;
    case "crunch": noiseHit(sfx, t, 0.12, 0.06, {lp: 0.25, decay: 9, pan: rnd() - 0.5});
      voice(sfx, t, 0.08, 95, 0.05, {harm: [1], glideTo: 50, release: 0.04}); break;
    case "sweep": noiseHit(sfx, t, T.sweepEnd - T.sweep, 0.07, {lpFrom: 0.02, lpTo: 0.35, rise: true, wet: 0.3}); break;
    case "freeze": voice(sfx, t, 0.7, 62, 0.35, {harm: [1, 0.3], glideTo: 38, decay: 0.35, release: 0.2});
      noiseHit(sfx, t, 0.35, 0.12, {lp: 0.12, decay: 7, wet: 0.6}); break;
    case "rewind": voice(sfx, t, T.rewindEnd - T.freezeEnd, 180, 0.05, {harm: [1, 0.4, 0.2], glideTo: 900, attack: 0.3, release: 0.1, wet: 0.4});
      noiseHit(sfx, t, T.rewindEnd - T.freezeEnd, 0.08, {lpFrom: 0.03, lpTo: 0.4, rise: true, wet: 0.4}); break;
    case "whoosh": noiseHit(sfx, t - 0.15, 0.5, 0.06, {lpFrom: 0.05, lpTo: 0.3, rise: true, wet: 0.4}); break;
    case "tick": voice(sfx, t, 0.06, hz(PENTA[e.n % 5]), 0.07, {harm: PLUCK, decay: 0.09, release: 0.06, wet: 0.3, pan: -0.2 + 0.1 * e.n}); break;
    case "fail": voice(sfx, t, 0.2, hz(m("D", 3)), 0.14, {harm: [1, 0.5, 0.2], decay: 0.12, release: 0.08, wet: 0.2});
      noiseHit(sfx, t, 0.08, 0.04, {lp: 0.1, decay: 10}); break;
    case "reclaim": voice(sfx, t, 0.3, hz(m("C", 6)), 0.06, {harm: BELL, decay: 0.3, release: 0.2, wet: 0.5});
      voice(sfx, t + 0.07, 0.4, hz(m("F", 6)), 0.06, {harm: BELL, decay: 0.35, release: 0.25, wet: 0.5}); break;
    case "keep": voice(sfx, t, 0.22, hz(m("A", 3)), 0.09, {harm: [1, 0.3], decay: 0.12, release: 0.08, wet: 0.25}); break;
    case "click": noiseHit(sfx, t, 0.02, 0.12, {lp: 0.6, hp: 0.3, decay: 4});
      voice(sfx, t, 0.02, 1800, 0.02, {decay: 0.01, release: 0.01}); break;
    case "key": noiseHit(sfx, t, 0.018, 0.025 + 0.02 * rnd(), {lp: 0.4, hp: 0.25, decay: 5, pan: rnd() * 0.4 - 0.2}); break;
    case "enter": noiseHit(sfx, t, 0.03, 0.09, {lp: 0.5, hp: 0.2, decay: 4}); break;
    case "stamp": voice(sfx, t, 0.15, hz(m("A", 5)), 0.06, {harm: BELL, decay: 0.2, release: 0.1, wet: 0.4});
      voice(sfx, t + 0.1, 0.4, hz(m("D", 6)), 0.06, {harm: BELL, decay: 0.35, release: 0.2, wet: 0.5}); break;
    case "success": [m("F", 5), m("A", 5), m("C", 6), m("F", 6)].forEach((n, i) =>
      voice(sfx, t + i * 0.07, 0.4, hz(n), 0.05, {harm: BELL, decay: 0.45, release: 0.3, wet: 0.55})); break;
    case "chime": voice(sfx, t, 1.2, hz(m("C", 6)), 0.045, {harm: BELL, decay: 1.0, release: 0.6, wet: 0.7});
      voice(sfx, t + 0.15, 1.2, hz(m("G", 6)), 0.035, {harm: BELL, decay: 1.0, release: 0.6, wet: 0.7}); break;
    case "end": voice(sfx, t, 1.2, 70, 0.22, {harm: [1, 0.3], glideTo: 40, decay: 0.6, release: 0.3});
      noiseHit(sfx, t, 0.8, 0.05, {lp: 0.08, decay: 4, wet: 0.8}); break;
  }
}

// ---------- reverb (Schroeder: 4 combs + 2 allpasses per side) ----------
function reverb(x, combs, aps, fb = 0.78, damp = 0.35) {
  const y = new Float32Array(N);
  for (const d of combs) {
    const buf = new Float32Array(d); let i = 0, lp = 0;
    for (let s = 0; s < N; s++) {
      const o = buf[i]; lp = o * (1 - damp) + lp * damp;
      buf[i] = x[s] + lp * fb; y[s] += o / combs.length; i = (i + 1) % d;
    }
  }
  for (const d of aps) {
    const buf = new Float32Array(d); let i = 0;
    for (let s = 0; s < N; s++) { const b = buf[i]; const v = -y[s] + b; buf[i] = y[s] + b * 0.5; y[s] = v; i = (i + 1) % d; }
  }
  return y;
}
const revL = reverb(send[0], [1557, 1617, 1491, 1422].map(d => Math.round(d * SR / 44100)), [225, 556]);
const revR = reverb(send[1], [1580, 1640, 1514, 1445].map(d => Math.round(d * SR / 44100)), [248, 579]);

// ---------- mix ----------
const L = new Float32Array(N), Rr = new Float32Array(N);
for (let s = 0; s < N; s++) {
  const t = s / SR;
  const fade = Math.min(1, t / 0.15) * Math.min(1, (T.total - t) / 0.6);
  L[s] = (music[0][s] * 1.0 + sfx[0][s] * 0.9 + revL[s] * 0.35) * fade;
  Rr[s] = (music[1][s] * 1.0 + sfx[1][s] * 0.9 + revR[s] * 0.35) * fade;
}
// high-pass at ~35 Hz to clear sub rumble
for (const ch of [L, Rr]) { let lp = 0; const k = 2 * Math.PI * 35 / SR; for (let s = 0; s < N; s++) { lp += k * (ch[s] - lp); ch[s] -= lp; } }
let peak = 0;
for (let s = 0; s < N; s++) peak = Math.max(peak, Math.abs(L[s]), Math.abs(Rr[s]));
const gain = 0.89 / peak;   // -1 dBFS; loudness is set at mux time
const buf = Buffer.alloc(44 + N * 4);
buf.write("RIFF", 0); buf.writeUInt32LE(36 + N * 4, 4); buf.write("WAVE", 8); buf.write("fmt ", 12);
buf.writeUInt32LE(16, 16); buf.writeUInt16LE(1, 20); buf.writeUInt16LE(2, 22); buf.writeUInt32LE(SR, 24);
buf.writeUInt32LE(SR * 4, 28); buf.writeUInt16LE(4, 32); buf.writeUInt16LE(16, 34); buf.write("data", 36); buf.writeUInt32LE(N * 4, 40);
for (let s = 0; s < N; s++) {
  const l = Math.tanh(L[s] * gain * 1.1) / Math.tanh(1.1), r = Math.tanh(Rr[s] * gain * 1.1) / Math.tanh(1.1);
  buf.writeInt16LE(Math.round(Math.max(-1, Math.min(1, l)) * 32767), 44 + s * 4);
  buf.writeInt16LE(Math.round(Math.max(-1, Math.min(1, r)) * 32767), 46 + s * 4);
}
const outPath = path.join(path.dirname(fileURLToPath(import.meta.url)), "..", "public", "launch-audio.wav");
fs.writeFileSync(outPath, buf);
console.log(`wrote ${outPath} (${T.total}s, peak gain ${gain.toFixed(2)})`);
