"use strict";

const audio = document.getElementById("audio");
const $ = (id) => document.getElementById(id);
const RATES = [1, 1.25, 1.5, 1.75, 2];

let cur = null;
let upgradeLater = false;
let lastSave = 0;

function load(key) { try { return localStorage.getItem(key); } catch { return null; } }
function store(key, value) { try { value === null ? localStorage.removeItem(key) : localStorage.setItem(key, value); } catch {} }

let rate = RATES.includes(parseFloat(load("rate"))) ? parseFloat(load("rate")) : 1;

function fmt(sec) {
  sec = Math.max(0, Math.round(sec || 0));
  const h = Math.floor(sec / 3600), m = Math.floor((sec % 3600) / 60), s = String(sec % 60).padStart(2, "0");
  return h ? `${h}:${String(m).padStart(2, "0")}:${s}` : `${m}:${s}`;
}

function play(id, pos, autoplay) {
  if (cur) cur.switching = true;
  htmx.ajax("POST", `/play/${id}`, { target: "#hero", swap: "outerHTML", values: { pos, autoplay: autoplay ? 1 : 0 } });
}
const playNext = () => htmx.ajax("POST", "/next", { target: "#hero", swap: "outerHTML" });

function savePos(pos = audio.currentTime) {
  if (!cur || cur.live) return;
  const body = new URLSearchParams({ pos: String(pos) });
  navigator.sendBeacon(`/position/${cur.id}`, body);
}

let heroElt = null;
function loadHero() {
  heroElt = $("hero");
  const d = heroElt.dataset;
  if (!d.id) {
    cur = null;
    audio.pause();
    audio.removeAttribute("src");
    audio.load();
    document.body.classList.remove("playing");
    return;
  }
  if (cur && cur.id !== d.id && audio.currentTime > 0 && !audio.ended) savePos();
  cur = { id: d.id, live: d.live === "true", duration: parseFloat(d.duration) || 0, startPos: parseFloat(d.pos) || 0 };
  upgradeLater = false;
  audio.defaultPlaybackRate = rate; // a new source resets playbackRate to this
  audio.src = d.src + (cur.live ? `?t=${Date.now()}` : "");
  if (!cur.live && cur.startPos > 0) {
    const pos = cur.startPos;
    audio.addEventListener("loadedmetadata", () => { audio.currentTime = pos; }, { once: true });
  }
  if ("mediaSession" in navigator) {
    navigator.mediaSession.metadata = new MediaMetadata({
      title: d.title, album: "vorleser",
      artwork: d.cover ? [{ src: new URL(d.cover, location.href).href, type: "image/jpeg" }] : [],
    });
  }
  showRate();
  updateTimes();
  if (d.autoplay === "true") audio.play().catch(() => {});
}

function updateTimes() {
  const seek = $("seek");
  if (!cur || !seek) return;
  const total = cur.live || !isFinite(audio.duration) ? cur.duration : audio.duration;
  const now = audio.readyState ? audio.currentTime : cur.startPos;
  if (!seek.matches(":active")) {
    seek.max = String(Math.max(1, total));
    seek.value = String(now);
  }
  seek.style.setProperty("--p", `${Math.min(100, (100 * seek.value) / seek.max)}%`);
  $("cur").textContent = fmt(now);
  const rem = $("rem");
  rem.className = cur.live ? "live" : "";
  rem.textContent = cur.live ? `● live · ${fmt(cur.duration)} generated` : `−${fmt(total - now)}`;
}

function toggle() {
  if (cur) audio.paused ? audio.play().catch(() => {}) : audio.pause();
}
function skip(s) {
  if (cur && !cur.live) audio.currentTime = Math.max(0, Math.min(audio.duration || Infinity, audio.currentTime + s));
}

function setRate(r) {
  rate = r;
  audio.defaultPlaybackRate = r;
  audio.playbackRate = r;
  store("rate", r === 1 ? null : String(r));
  showRate();
}
function showRate() {
  for (const b of document.querySelectorAll("#speed [data-rate]")) b.classList.toggle("on", parseFloat(b.dataset.rate) === rate);
}

function checkRows() {
  if (!cur || cur.switching) return;
  const next = document.querySelector(`#list .job.done[data-replaces="${CSS.escape(cur.id)}"]`);
  if (next && cur.duration) {
    const pos = (audio.currentTime / cur.duration) * (parseFloat(next.dataset.duration) || 0);
    return play(next.id.replace(/^row-/, ""), pos, !audio.paused);
  }
  const row = $(`row-${cur.id}`);
  if (!row) {
    heroElt.outerHTML = '<section id="hero" hidden><button id="next" type="button" hidden></button></section>';
    return loadHero();
  }
  if (cur.live) {
    cur.duration = parseFloat(row.dataset.duration) || cur.duration;
    if (row.classList.contains("done")) {
      if (audio.paused) play(cur.id, audio.currentTime, false);
      else upgradeLater = true;
    }
    updateTimes();
  }
}

document.addEventListener("click", (e) => {
  const btn = e.target.closest("[data-player], [data-rate]");
  if (!btn) return;
  if (btn.dataset.rate) return setRate(parseFloat(btn.dataset.rate));
  ({ toggle, back: () => skip(-15), fwd: () => skip(15) })[btn.dataset.player]?.();
});

document.addEventListener("input", (e) => {
  if (e.target.id !== "seek") return;
  const seek = e.target;
  seek.style.setProperty("--p", `${(100 * seek.value) / seek.max}%`);
  $("cur").textContent = fmt(seek.value);
});
document.addEventListener("change", (e) => {
  if (e.target.id !== "seek" || !cur || cur.live) return;
  const t = parseFloat(e.target.value);
  if (audio.readyState) audio.currentTime = t;
  else { cur.startPos = t; savePos(t); }
});

document.addEventListener("keydown", (e) => {
  if (e.key !== " " || e.target.closest("input, select, button, a, textarea, dialog")) return;
  e.preventDefault();
  toggle();
});

document.addEventListener("htmx:before:request", (e) => {
  const elt = e.detail.ctx.sourceElement;
  if (cur && elt.classList.contains("hit") && elt.dataset.id === cur.id) {
    e.preventDefault();
    toggle();
  }
});
document.addEventListener("htmx:after:swap", () => {
  if ($("hero") !== heroElt) loadHero();
  checkRows();
});

audio.addEventListener("timeupdate", () => {
  updateTimes();
  if (Date.now() - lastSave > 5000 && !audio.paused) { lastSave = Date.now(); savePos(); }
});
audio.addEventListener("play", () => document.body.classList.add("playing"));
audio.addEventListener("pause", () => {
  document.body.classList.remove("playing");
  if (upgradeLater) play(cur.id, audio.currentTime, false);
  // a pause also fires when switching sources, with currentTime 0
  else if (!audio.ended && audio.currentTime > 0 && audio.currentTime < audio.duration - 0.5) savePos();
});
audio.addEventListener("ended", () => {
  savePos(0);
  playNext();
});
audio.addEventListener("ratechange", () => { if (audio.playbackRate !== rate) setRate(audio.playbackRate); });
addEventListener("pagehide", () => { if (!audio.paused) savePos(); });

if ("mediaSession" in navigator) {
  const ms = navigator.mediaSession;
  ms.setActionHandler("play", toggle);
  ms.setActionHandler("pause", toggle);
  ms.setActionHandler("seekbackward", () => skip(-15));
  ms.setActionHandler("seekforward", () => skip(15));
  ms.setActionHandler("nexttrack", playNext);
  try { ms.setActionHandler("seekto", (e) => { if (cur && !cur.live) audio.currentTime = e.seekTime; }); } catch {}
}

if (location.search) history.replaceState(null, "", location.pathname);
loadHero();
