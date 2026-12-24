"use strict";
const $ = (id) => document.getElementById(id);

const DURATION = 10000; // durée de chaque mesure (ms)
const WARMUP = 2000;    // montée en régime, exclue du résultat
const STREAMS = 5;      // le navigateur en permet 6 par serveur : le 6e sert au ping
const HISTORY = "speedtest6";

let info = null;
let running = null; // AbortController du test en cours

/* ---------- Mise en forme ---------- */
const fmt = (v, d) => v.toLocaleString("fr-FR", { minimumFractionDigits: d, maximumFractionDigits: d });
const fmtMbps = (v) => fmt(v, v < 10 ? 2 : v < 1000 ? 1 : 0);
const fmtMs = (v) => fmt(v, v < 10 ? 1 : 0);
const median = (a) => {
  if (!a.length) return 0;
  const s = [...a].sort((x, y) => x - y), m = s.length >> 1;
  return s.length % 2 ? s[m] : (s[m - 1] + s[m]) / 2;
};
const jitter = (a) => a.length < 2 ? 0 :
  a.slice(1).reduce((t, v, i) => t + Math.abs(v - a[i]), 0) / (a.length - 1);

/* ---------- Jauge ---------- */
const SVG = "http://www.w3.org/2000/svg";
const SCALES = [[0, 5, 10, 50, 100, 250, 500, 1000], [0, 50, 100, 500, 1000, 2500, 5000, 10000]];
const FROM = -120, SWEEP = 240; // degrés, 0 = vertical
let scale = SCALES[0], shown = 0, target = 0, raf = 0;

const polar = (deg, r) => {
  const a = (deg - 90) * Math.PI / 180;
  return [200 + r * Math.cos(a), 200 + r * Math.sin(a)];
};
function arcPath() {
  const [x1, y1] = polar(FROM, 170), [x2, y2] = polar(FROM + SWEEP, 170);
  return `M${x1} ${y1}A170 170 0 1 1 ${x2} ${y2}`;
}
function position(v) { // valeur -> 0..1, graduations régulières
  const n = scale.length - 1;
  for (let i = 0; i < n; i++)
    if (v < scale[i + 1]) return (i + (v - scale[i]) / (scale[i + 1] - scale[i])) / n;
  return 1;
}
function drawTicks() {
  $("ticks").replaceChildren(...scale.map((v, i) => {
    const t = document.createElementNS(SVG, "text");
    const [x, y] = polar(FROM + SWEEP * i / (scale.length - 1), 134);
    t.setAttribute("x", x); t.setAttribute("y", y);
    t.textContent = v.toLocaleString("fr-FR");
    return t;
  }));
}
function drawGauge() {
  const p = position(shown);
  $("arc").style.strokeDasharray = `${p * 1000} 2000`;
  $("arc").style.visibility = p > 0.001 ? "visible" : "hidden";
  $("needle").style.transform = `rotate(${FROM + SWEEP * p}deg)`;
  [...$("ticks").children].forEach((t, i) => t.classList.toggle("on", shown > 0 && shown >= scale[i]));
}
function animate() {
  shown += (target - shown) * 0.14;
  if (Math.abs(target - shown) < 0.01) shown = target;
  drawGauge();
  raf = requestAnimationFrame(animate);
}
function setSpeed(v) {
  target = v;
  if (v > 1000 && scale === SCALES[0]) { scale = SCALES[1]; drawTicks(); }
  $("live").textContent = fmtMbps(v);
}
function setPhase(phase) {
  $("stage").dataset.phase = phase;
  cancelAnimationFrame(raf);
  target = shown = 0;
  scale = SCALES[0];
  drawTicks(); drawGauge();
  $("live").textContent = phase === "ping" ? "…" : fmtMbps(0);
  $("liveUnit").textContent = phase === "ping" ? "Mesure du ping" : "Mb/s";
  if (phase === "down" || phase === "up") raf = requestAnimationFrame(animate);
}

/* ---------- Courbes ---------- */
const curves = { down: [], up: [] };
function drawCurve(dir) {
  const pts = curves[dir], svg = $(dir === "down" ? "gDown" : "gUp");
  const [area, line] = svg.children;
  if (pts.length < 2) { area.removeAttribute("d"); line.removeAttribute("d"); return; }
  const max = Math.max(...pts.map((p) => p[1]), 0.001) * 1.05;
  const d = pts.map(([x, y], i) => `${i ? "L" : "M"}${(x * 200).toFixed(1)} ${(40 - 40 * y / max).toFixed(1)}`).join("");
  line.setAttribute("d", d);
  area.setAttribute("d", `${d}L${(pts.at(-1)[0] * 200).toFixed(1)} 40L${pts[0][0] * 200} 40Z`);
}
function progress(dir, mbps, at) {
  setSpeed(mbps);
  curves[dir].push([at, mbps]);
  drawCurve(dir);
}

/* ---------- Mesures depuis cet appareil ---------- */
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function pingOnce(signal) {
  const t = performance.now();
  const r = await fetch("api/ping", { cache: "no-store", signal });
  if (!r.ok) throw new Error("Le serveur ne répond pas.");
  return performance.now() - t;
}

async function measurePing(signal) {
  await pingOnce(signal); // ouvre la connexion, non compté
  const v = [];
  for (let i = 0; i < 15; i++) {
    v.push(await pingOnce(signal));
    showPing(median(v), jitter(v));
    await sleep(40);
  }
  return { ping: median(v), jitter: jitter(v) };
}

async function refusal(r) {
  return new Error((await r.text()).trim() || `Le serveur a répondu ${r.status}.`);
}

async function downStream(count, signal) {
  const r = await fetch("api/down", { cache: "no-store", signal });
  if (!r.ok) throw await refusal(r);
  const reader = r.body.getReader();
  for (;;) {
    const { done, value } = await reader.read();
    if (done) return;
    count(value.length);
  }
}

let blob = null;
function uploadBlob() {
  if (blob) return blob;
  const part = new Uint8Array(1 << 20);
  for (let i = 0; i < part.length; i += 65536) crypto.getRandomValues(part.subarray(i, i + 65536));
  return blob = new Blob(Array(48).fill(part));
}
function upStream(count, signal) {
  return new Promise((resolve, reject) => {
    const x = new XMLHttpRequest();
    let sent = 0;
    x.open("POST", "api/up");
    x.upload.onprogress = (e) => { count(e.loaded - sent); sent = e.loaded; };
    x.onload = () => x.status < 300 ? resolve() : reject(new Error(x.responseText.trim() || `Le serveur a répondu ${x.status}.`));
    x.onerror = () => reject(new Error("La connexion au serveur a été coupée."));
    x.onabort = () => reject(new DOMException("", "AbortError"));
    signal.addEventListener("abort", () => x.abort(), { once: true });
    x.send(uploadBlob());
  });
}

async function measureSpeed(dir, stream, signal) {
  const ctl = new AbortController();
  const cancel = () => ctl.abort();
  signal.addEventListener("abort", cancel, { once: true });
  let total = 0, failure = null;
  const count = (n) => { total += n; };
  const worker = async () => {
    try { while (!ctl.signal.aborted) await stream(count, ctl.signal); }
    catch (e) { if (!ctl.signal.aborted) { failure = e; ctl.abort(); } }
  };
  const loaded = [];
  const pinger = async () => {
    try {
      while (!ctl.signal.aborted) { loaded.push(await pingOnce(ctl.signal)); await sleep(300); }
    } catch { /* fin de la mesure */ }
  };

  const start = performance.now();
  const samples = [[0, 0]];
  const jobs = Array.from({ length: STREAMS }, worker);
  jobs.push(pinger());
  const rate = (a, b) => b[0] > a[0] ? (b[1] - a[1]) * 8 / 1000 / (b[0] - a[0]) : 0;
  while (!ctl.signal.aborted) {
    await sleep(100);
    const t = performance.now() - start;
    samples.push([t, total]);
    progress(dir, rate(samples[Math.max(0, samples.length - 11)], samples.at(-1)), Math.min(1, t / DURATION));
    if (t >= DURATION) break;
  }
  ctl.abort();
  signal.removeEventListener("abort", cancel);
  await Promise.allSettled(jobs);
  signal.throwIfAborted();
  if (failure) throw failure;
  const mbps = rate(samples.find((s) => s[0] >= WARMUP) || samples[0], samples.at(-1));
  if (!(mbps > 0)) throw new Error("Aucune donnée n'est passée. Vérifie le pare-feu entre cet appareil et le serveur.");
  return { mbps, ping: median(loaded) };
}

async function testClient(signal) {
  setPhase("ping");
  const p = await measurePing(signal);
  setPhase("down");
  const down = await measureSpeed("down", downStream, signal);
  showSpeed("Down", down.mbps, down.ping);
  setPhase("up");
  const up = await measureSpeed("up", upStream, signal);
  showSpeed("Up", up.mbps, up.ping);
  return { ping: p.ping, jitter: p.jitter, down: down.mbps, up: up.mbps };
}

/* ---------- Mesure du serveur vers Internet ---------- */
async function testWAN(signal) {
  setPhase("ping");
  const r = await fetch("api/wan", { method: "POST", signal });
  if (!r.ok) throw await refusal(r);
  const reader = r.body.pipeThrough(new TextDecoderStream()).getReader();
  let buf = "", phase = "ping", last = 0, result = null;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    buf += value;
    const lines = buf.split("\n");
    buf = lines.pop();
    for (const e of lines.map((l) => JSON.parse(l))) {
      if (e.error) throw new Error(`Test du serveur impossible : ${e.error}`);
      if (e.result) { result = e.result; continue; }
      if (e.phase !== phase) {
        if (phase === "down") showSpeed("Down", last, 0);
        phase = e.phase;
        setPhase(phase);
      }
      if (phase === "ping") { if (e.ping) showPing(e.ping, e.jitter || 0); }
      else { last = e.mbps; progress(phase, e.mbps, e.progress); }
    }
  }
  if (!result) throw new Error("Le test du serveur s'est interrompu.");
  showSpeed("Down", result.down, result.downPing);
  showSpeed("Up", result.up, result.upPing);
  if (result.ip) showAddress(expand(result.ip), "Adresse du serveur sur Internet");
  return result;
}

/* ---------- Affichage ---------- */
function showPing(ping, jit) {
  $("vPing").textContent = fmtMs(ping);
  $("sPing").textContent = `Gigue ${fmtMs(jit)} ms`;
}
function showSpeed(id, mbps, loadedPing) {
  $("v" + id).textContent = fmtMbps(mbps);
  $("s" + id).textContent = loadedPing ? `Ping en charge ${fmtMs(loadedPing)} ms` : "";
}
function resetTiles() {
  for (const id of ["Ping", "Down", "Up"]) { $("v" + id).textContent = "–"; $("s" + id).textContent = ""; }
  for (const d of ["down", "up"]) { curves[d] = []; drawCurve(d); }
}
function message(content, bad) {
  $("msg").className = bad ? "bad" : "";
  $("msg").replaceChildren(...[].concat(content || []));
}
function expand(ip) {
  if (!ip.includes(":")) return ip;
  const [a, b] = ip.split("::");
  const l = a ? a.split(":") : [], r = b ? b.split(":") : [];
  const mid = b === undefined ? [] : Array(8 - l.length - r.length).fill("0");
  return [...l, ...mid, ...r].map((g) => g.padStart(4, "0")).join(":");
}
function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text) e.textContent = text;
  return e;
}
// L'adresse est montrée en 8 groupes : les 4 premiers désignent le réseau, les 4 autres la machine.
function showAddress(ip, label) {
  const box = $("address");
  box.setAttribute("aria-label", `${label} : ${ip}`);
  if (!ip.includes(":")) {
    const h = el("div", "half");
    h.append(el("div", "", ip), el("span", "cap", `${label} (IPv4)`));
    box.replaceChildren(h);
    return;
  }
  const g = ip.split(":");
  const half = (cls, part, cap) => {
    const h = el("div", "half " + cls), line = el("div");
    part.forEach((x, i) => {
      if (i) line.append(el("em", "", ":"));
      const lead = x.match(/^0{0,3}/)[0];
      if (lead) line.append(el("span", "zero", lead));
      line.append(x.slice(lead.length));
    });
    h.append(line, el("span", "cap", cap));
    return h;
  };
  box.replaceChildren(half("net", g.slice(0, 4), `${label} : le réseau`), half("host", g.slice(4), "La machine"));
}

const mode = () => document.querySelector("[name=mode]:checked").value;

function refresh() {
  if (!info) return;
  message();
  const wan = mode() === "wan";
  $("go").disabled = !wan && !info.allowed;
  if (wan) {
    $("route").textContent = "Mesure la connexion IPv6 du serveur vers Internet (serveurs de Cloudflare).";
    const pub = info.addrs[0];
    if (pub) showAddress(expand(pub), "Adresse du serveur");
    else $("address").replaceChildren();
    return;
  }
  $("route").textContent = info.sameNet || info.scope !== "global"
    ? "Mesure la liaison entre cet appareil et le serveur, sur le réseau local."
    : "Mesure la liaison entre cet appareil et le serveur.";
  showAddress(info.client, "Ton adresse");
  if (info.ipv6) return;
  const links = info.addrs.map((a) => {
    const url = `http://[${a}]:${location.port || 80}/`;
    const link = el("a", "", url);
    link.href = url;
    return link;
  });
  if (!links.length) message("Le serveur n'a pas d'adresse IPv6. Vérifie la configuration réseau de son conteneur.", true);
  else message([info.allowed ? "Tu es connecté en IPv4. Pour mesurer l'IPv6, ouvre " : "Tu es connecté en IPv4. Pour lancer le test, ouvre ", links[0]]);
}

/* ---------- Historique (reste dans ce navigateur) ---------- */
function loadHistory() {
  try { return JSON.parse(localStorage.getItem(HISTORY)) || []; } catch { return []; }
}
function saveHistory(list) {
  try { localStorage.setItem(HISTORY, JSON.stringify(list)); } catch { /* stockage indisponible */ }
  drawHistory(list);
}
function drawHistory(list) {
  $("history").hidden = !list.length;
  document.querySelector("#history tbody").replaceChildren(...list.map((h) => {
    const tr = el("tr");
    const when = new Date(h.at).toLocaleString("fr-FR", { day: "2-digit", month: "2-digit", hour: "2-digit", minute: "2-digit" });
    const who = h.mode === "wan" ? "Serveur vers Internet" : h.ipv6 ? "Cet appareil" : "Cet appareil (IPv4)";
    for (const c of [when, who, `${fmtMs(h.ping)} ms`, `${fmtMbps(h.down)} Mb/s`, `${fmtMbps(h.up)} Mb/s`]) tr.append(el("td", "", c));
    return tr;
  }));
}

/* ---------- Déroulé ---------- */
async function run() {
  if (running) return;
  running = new AbortController();
  const signal = running.signal, m = mode();
  $("modes").disabled = true;
  $("stop").hidden = false;
  resetTiles();
  message();
  try {
    const r = await (m === "wan" ? testWAN(signal) : testClient(signal));
    saveHistory([{ at: Date.now(), mode: m, ipv6: m === "wan" || info.ipv6, ping: r.ping, down: r.down, up: r.up }, ...loadHistory()].slice(0, 20));
  } catch (e) {
    resetTiles();
    if (signal.aborted) message("Test arrêté.");
    else message(e instanceof TypeError ? "La connexion au serveur a été coupée. Vérifie qu'il est démarré, puis relance le test." : e.message, true);
  } finally {
    running = null;
    setPhase("idle");
    $("modes").disabled = false;
    $("stop").hidden = true;
  }
}

$("track").setAttribute("d", arcPath());
$("arc").setAttribute("d", arcPath());
$("arc").setAttribute("pathLength", 1000);
setPhase("idle");
drawHistory(loadHistory());
$("go").disabled = true;
$("go").addEventListener("click", run);
$("stop").addEventListener("click", () => running && running.abort());
$("clear").addEventListener("click", () => saveHistory([]));
document.querySelectorAll("[name=mode]").forEach((r) => r.addEventListener("change", () => { resetTiles(); refresh(); }));

fetch("api/info", { cache: "no-store" }).then((r) => r.json()).then((i) => {
  info = i;
  $("wanMode").hidden = !i.wan;
  refresh();
}).catch(() => message("Le serveur ne répond pas. Vérifie qu'il est démarré, puis recharge la page.", true));
