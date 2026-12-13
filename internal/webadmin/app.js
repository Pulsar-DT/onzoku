"use strict";

const $ = (id) => document.getElementById(id);
const enc = (o) =>
  Object.entries(o)
    .filter(([, v]) => v !== undefined && v !== null && v !== "")
    .map(([k, v]) => `${encodeURIComponent(k)}=${encodeURIComponent(v)}`)
    .join("&");

const CRED = {
  user: sessionStorage.getItem("onzoku-u") || "",
  pass: sessionStorage.getItem("onzoku-p") || "",
  key: sessionStorage.getItem("onzoku-k") || "",
};

let ADMIN = false; // set at login/boot (v1.44): hides the admin-only tabs

async function api(view, params = {}) {
  const auth = CRED.key ? { apiKey: CRED.key } : { u: CRED.user, p: CRED.pass };
  const path = view.startsWith("onzoku/") ? `/rest/${view}` : `/rest/${view}.view`;
  const bodyStr = enc({ v: "1.16.1", c: "onzoku-admin", f: "json", ...auth, ...params });
  const res = await fetch(path, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: bodyStr,
  });
  if (res.status === 404) return { error: { code: 404, message: "HTTP 404 — route not found" } };
  const body = await res.json().catch(() => null);
  if (!body || !body["subsonic-response"])
    return { error: { code: 500, message: "bad response" } };
  const r = body["subsonic-response"];
  if (r.status === "failed") return { error: r.error || { code: 50, message: "error" } };
  return r;
}

function toast(msg, isErr) {
  const t = $("toast");
  t.textContent = msg;
  t.className = isErr ? "toast error" : "toast";
  t.hidden = false;
  clearTimeout(t._h);
  t._h = setTimeout(() => (t.hidden = true), 3500);
}

function pill(text, cls) {
  return `<span class="pill ${cls || ""}">${esc(text)}</span>`;
}

function esc(s) {
  return String(s ?? "").replace(
    /[&<>"']/g,
    (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c])
  );
}

function dur(sec) {
  sec = Math.max(0, Math.floor(sec));
  const d = Math.floor(sec / 86400), h = Math.floor((sec % 86400) / 3600), m = Math.floor((sec % 3600) / 60);
  return (d ? d + "d " : "") + (h ? h + "h " : "") + (m ? m + "m" : sec % 60 + "s");
}

function bytes(n) {
  if (!n) return "0 B";
  const u = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return n.toFixed(n >= 100 || i === 0 ? 0 : 1) + " " + u[i];
}

async function withBusy(btn, fn) {
  if (btn) btn.disabled = true;
  try {
    return await fn();
  } finally {
    if (btn && btn.isConnected) btn.disabled = false;
  }
}

async function boot() {
  try {
    const res = await fetch("/rest/getOpenSubsonicExtensions.view?" + enc({ v: "1.16.1", c: "onzoku-admin", f: "json" }));
    const body = await res.json().catch(() => null);
    const exts = body?.["subsonic-response"]?.openSubsonicExtensions || [];
    const onzoku = exts.find((e) => e.name === "onzoku");
    if (onzoku?.serverVersion) {
      $("version-chip").textContent = onzoku.serverVersion;
      $("version-chip").hidden = false;
    }
  } catch {}
  if (CRED.key || CRED.user) {
    try {
      const p = await api("ping");
      if (!p.error) {
        ADMIN = (await api("getUsers")).error == null;
        return enterApp();
      }
    } catch {}
  }
  enterLogin();
}

function enterLogin() {
  stopPolling();
  $("main").hidden = true;
  $("main").innerHTML = "";
  $("tabs").hidden = true;
  $("exit").hidden = true;
  $("login").hidden = false;
}

function enterApp() {
  for (const a of document.querySelectorAll("#tabs a"))
    a.hidden = a.hasAttribute("data-admin") && !ADMIN;
  $("login").hidden = true;
  $("tabs").hidden = false;
  $("main").hidden = false;
  $("exit").hidden = false;
  if (!location.hash) location.hash = ADMIN ? "#/overview" : "#/upload";
  route();
}

$("login-form").onsubmit = async (e) => {
  e.preventDefault();
  const user = $("login-user").value.trim();
  const pass = $("login-pass").value;
  const key = $("login-key").value.trim();
  const errEl = $("login-err");
  const btn = $("login-btn");
  errEl.hidden = true;
  if (!key && !user) {
    errEl.hidden = false;
    errEl.textContent = "Enter a username or an API key.";
    return;
  }
  CRED.user = CRED.pass = CRED.key = "";
  if (key) {
    CRED.key = key;
  } else {
    CRED.user = user;
    CRED.pass = pass;
  }
  await withBusy(btn, async () => {
    try {
      const p = await api("ping");
      if (p.error?.code === 40 || p.error?.code === 44) {
        CRED.user = CRED.pass = CRED.key = "";
        errEl.hidden = false;
        errEl.textContent = "Wrong credentials.";
      } else if (p.error) {
        CRED.user = CRED.pass = CRED.key = "";
        errEl.hidden = false;
        errEl.textContent = p.error.message || "Sign-in failed.";
      } else {
        sessionStorage.clear();
        if (CRED.key) {
          sessionStorage.setItem("onzoku-k", CRED.key);
        } else {
          sessionStorage.setItem("onzoku-u", CRED.user);
          sessionStorage.setItem("onzoku-p", CRED.pass);
        }
        ADMIN = (await api("getUsers")).error == null;
        $("login-pass").value = "";
        $("login-key").value = "";
        enterApp();
      }
    } catch (err) {
      CRED.user = CRED.pass = CRED.key = "";
      errEl.hidden = false;
      errEl.textContent = err?.message || "Network error during sign-in.";
    }
  });
};

$("exit").onclick = () => {
  stopPolling();
  sessionStorage.clear();
  CRED.user = CRED.pass = CRED.key = "";
  ADMIN = false;
  users = null;
  logSeq = -1;
  logLines = [];
  logPaused = false;
  logLevel = "";
  logQuery = "";
  logsGen++;
  lyricsOpts = { id: "", enhanced: true, provider: false };
  lyricSrcRows = [];
  lyricAllowByModel = false;
  integrationsUser = "";
  taggerState = { filter: "all", selectedCand: {}, overrides: {}, editorOpen: {} };
  history.replaceState(null, "", location.pathname + location.search);
  enterLogin();
};

let users = null; // cached getUsers list (key form + override)
async function ensureUsers() {
  if (!users) {
    const r = await api("getUsers");
    users = r.users?.user || [];
  }
  return users;
}

const routes = {
  overview: renderOverview,
  scan: renderScan,
  transcode: renderTranscode,
  upload: renderUpload,
  tagger: renderTagger,
  lyrics: renderLyrics,
  integrations: renderIntegrations,
  users: renderUsers,
  keys: renderKeys,
  logs: renderLogs,
};

let pollTimer = null;
let pollGen = 0;
function stopPolling() {
  pollGen++;
  if (pollTimer) { clearTimeout(pollTimer); pollTimer = null; }
}

function route() {
  if ($("main").hidden) return;
  const fallback = ADMIN ? "overview" : "upload";
  const raw = (location.hash.replace(/^#\//, "") || fallback).split("?")[0];
  const name = Object.hasOwn(routes, raw) ? raw : fallback;
  for (const a of document.querySelectorAll("#tabs a")) {
    const active = a.dataset.route === name;
    a.classList.toggle("active", active);
    if (active) a.setAttribute("aria-current", "page");
    else a.removeAttribute("aria-current");
  }
  stopPolling();
  const guard = document.querySelector(`#tabs a[data-route="${name}"]`);
  if (guard && guard.hasAttribute("data-admin") && !ADMIN) {
    $("main").innerHTML = `<div class="card muted">Admin only — sign in with an admin account to open this tab.</div>`;
    return;
  }
  const gen = pollGen;
  const fn = routes[name];
  $("main").innerHTML = `<div class="card muted">Loading…</div>`;
  fn(gen).catch((e) => {
    if (gen !== pollGen) return;
    const msg = e instanceof Error ? e.message
      : (e && typeof e === "object") ? (e.message || `error ${e.code ?? "unknown"}`)
      : String(e);
    $("main").innerHTML = `<div class="card error">${esc(msg)}</div>`;
  });
}

window.addEventListener("hashchange", route);
window.addEventListener("beforeunload", stopPolling);

async function renderOverview(gen) {
  const [sv, lib] = await Promise.all([api("onzoku/server"), api("onzoku/library", { action: "list" })]);
  if (gen !== pollGen) return;
  if (sv.error) throw sv.error;
  if (lib.error) throw lib.error;
  const s = sv.onzokuServerInfo;
  const stats = [
    ["Version", `${esc(s.version)} <span class="muted">${esc(s.gitCommit || "")}</span>`],
    ["Uptime", dur(s.uptimeSec)],
    ["Database", `${esc(s.db.engine)} · ${bytes(s.db.sizeBytes)} · FTS ${s.db.ftsHealthy ? "ok" : "drift"}`],
    ["FFmpeg", s.ffmpeg.present ? esc((s.ffmpeg.version || "ok").split(/\s+/).slice(0, 2).join(" ")) : "not found"],
    ["Libraries", `${s.libraries.count}`],
    ["Tracks", String(s.libraries.songs)],
    ["Albums", String(s.libraries.albums)],
    ["Artists", String(s.libraries.artists)],
    ["Library size", bytes(s.libraries.sizeBytes)],
  ];
  const libs = lib.onzokuLibraries?.onzokuLibrary || [];
  const libRows = libs
    .map((l) => `<tr><td>${esc(l.name)}</td><td>${l.owner ? esc(l.owner) : "shared"}</td><td class="wrap"><code>${esc(l.path)}</code></td><td>${l.songs || 0}</td><td>${l.albums || 0}</td><td>${l.lastScan || "never"}</td></tr>`)
    .join("");
  document.querySelector("#main").innerHTML = `
    <div class="grid">${stats.map(([k, v]) => `<div class="stat"><div class="v">${v}</div><div class="k">${k}</div></div>`).join("")}</div>
    <h2>Libraries</h2>
    <div class="card"><div class="table-wrap"><table><thead><tr><th scope="col">Name</th><th scope="col">Owner</th><th scope="col">Path</th><th scope="col">Songs</th><th scope="col">Albums</th><th scope="col">Last scan</th></tr></thead><tbody>${libRows || `<tr><td colspan="6" class="muted">No libraries registered.</td></tr>`}</tbody></table></div></div>`;
}

function scanAggHtml(s) {
  const state = s.scanning
    ? pill("scanning", "accent")
    : s.paused
    ? pill("paused", "warn")
    : pill("idle");
  return `Aggregate: ${state}${s.scanning || s.paused ? ` <span class="muted">${s.processed || 0}/${s.total || 0}</span>` : ""}`;
}

function scanStateHtml(l) {
  const stateCls = l.state === "scanning" ? "accent" : l.state === "paused" ? "warn" : "";
  return pill(l.state, stateCls);
}

function scanProgressHtml(l) {
  const progress =
    l.state === "scanning" || l.state === "paused"
      ? ` ${l.processed || 0}/${l.total || 0}${l.phase ? ` (${esc(l.phase)})` : ""}`
      : "";
  const errs = (l.errors || []).map((e) => `<div class="error wrap">${esc(e)}</div>`).join("");
  return `${progress}${errs ? `<span class="wrap">${errs}</span>` : ""}`;
}

function scanBtnsHtml(l) {
  return (
    (l.state !== "scanning" ? `<button type="button" class="ghost" data-scan="trigger" data-lib="${l.libraryId}" aria-label="Trigger scan for ${esc(l.name)}">Trigger</button>` : "") +
    (l.state === "scanning" ? `<button type="button" class="ghost" data-scan="pause" data-lib="${l.libraryId}" aria-label="Pause scan for ${esc(l.name)}">Pause</button>` : "") +
    `<button type="button" class="ghost" data-scan="force" data-lib="${l.libraryId}" aria-label="Force rescan for ${esc(l.name)}">Force</button>`
  );
}

function scanRowHtml(l) {
  return `<tr data-scan-row="${l.libraryId}" data-state="${esc(l.state)}"><td>${esc(l.name)}</td><td class="wrap"><code>${esc(l.path)}</code></td><td data-scan-col="state">${scanStateHtml(l)}</td><td data-scan-col="progress">${scanProgressHtml(l)}</td><td data-scan-col="lastScan">${esc(l.lastScan || "never")}</td><td class="wrap" data-scan-col="actions">${scanBtnsHtml(l)}</td></tr>`;
}

function bindScanButtons(root, gen) {
  for (const b of root.querySelectorAll("[data-scan]")) {
    b.onclick = async () => {
      if (b.dataset.scan === "force" && !confirm("Force a full rescan of this library?")) return;
      await withBusy(b, async () => {
        const r = await api("onzoku/scan", { action: b.dataset.scan, libraryId: b.dataset.lib });
        if (r.error) {
          toast(r.error.message || b.dataset.scan + " failed", true);
        } else {
          toast(b.dataset.scan + " ok");
          await patchScanStatus(gen);
        }
      });
    };
  }
}

async function patchScanStatus(gen) {
  if (gen !== pollGen) return;
  let r;
  try {
    r = await api("onzoku/scan", { action: "status" });
  } catch {
    return;
  }
  if (gen !== pollGen || r.error || !r.onzokuScan) return;
  const s = r.onzokuScan;
  const agg = $("scan-agg");
  const tbody = $("scan-tbody");
  if (!agg || !tbody) return;
  agg.innerHTML = scanAggHtml(s);
  const libs = s.onzokuLibraryScan || [];
  const existing = [...tbody.querySelectorAll("tr[data-scan-row]")];
  const sameLibs =
    existing.length === libs.length &&
    libs.every((l, i) => existing[i].dataset.scanRow === String(l.libraryId));
  if (!sameLibs) {
    tbody.innerHTML = libs.map(scanRowHtml).join("") || `<tr><td colspan="6" class="muted">No libraries registered.</td></tr>`;
    bindScanButtons(tbody, gen);
    return;
  }
  for (let i = 0; i < libs.length; i++) {
    const l = libs[i];
    const tr = existing[i];
    const stCell = tr.querySelector('[data-scan-col="state"]');
    const prCell = tr.querySelector('[data-scan-col="progress"]');
    const lsCell = tr.querySelector('[data-scan-col="lastScan"]');
    if (stCell) stCell.innerHTML = scanStateHtml(l);
    if (prCell) prCell.innerHTML = scanProgressHtml(l);
    if (lsCell) lsCell.textContent = l.lastScan || "never";
    if (tr.dataset.state !== l.state) {
      tr.dataset.state = l.state;
      const actCell = tr.querySelector('[data-scan-col="actions"]');
      if (actCell) {
        actCell.innerHTML = scanBtnsHtml(l);
        bindScanButtons(actCell, gen);
      }
    }
  }
}

async function pollScan(gen) {
  if (gen !== pollGen) return;
  await patchScanStatus(gen);
  if (gen === pollGen) {
    pollTimer = setTimeout(() => pollScan(gen), 2000);
  }
}

async function renderScan(gen) {
  const r = await api("onzoku/scan", { action: "status" });
  if (gen !== pollGen) return;
  if (r.error) throw r.error;
  const s = r.onzokuScan;
  const libs = s.onzokuLibraryScan || [];
  const rows = libs.map(scanRowHtml).join("");
  document.querySelector("#main").innerHTML = `
    <div class="card" id="scan-agg">${scanAggHtml(s)}</div>
    <div class="card"><div class="table-wrap"><table><thead><tr><th scope="col">Library</th><th scope="col">Path</th><th scope="col">State</th><th scope="col">Progress</th><th scope="col">Last scan</th><th scope="col">Actions</th></tr></thead><tbody id="scan-tbody">${rows || `<tr><td colspan="6" class="muted">No libraries registered.</td></tr>`}</tbody></table></div></div>`;
  bindScanButtons($("scan-tbody"), gen);
  if (gen === pollGen) {
    pollTimer = setTimeout(() => pollScan(gen), 2000);
  }
}

function mb(n) {
  const v = (Number(n) || 0) / (1024 * 1024);
  return (v >= 100 ? v.toFixed(0) : v.toFixed(1)) + " MB";
}

function transcodeStatsHtml(r) {
  const ffmpegBadge = r.ffmpegReady ? pill("Ready", "ok") : pill("Missing", "error");
  const usage = `${mb(r.sizeBytes)} / ${r.maxBytes ? mb(r.maxBytes) : "unlimited"}`;
  const stats = [
    ["FFmpeg status", ffmpegBadge],
    ["Cached files", String(r.fileCount || 0)],
    ["Cache usage", esc(usage)],
    ["Max concurrent", String(r.maxConcurrent || 0)],
  ];
  return `
    <div class="grid">${stats.map(([k, v]) => `<div class="stat"><div class="v">${v}</div><div class="k">${k}</div></div>`).join("")}</div>
    <h2>Transcode cache</h2>
    <div class="card">
      <div class="table-wrap"><table>
        <thead><tr><th scope="col">Setting</th><th scope="col">Value</th></tr></thead>
        <tbody>
          <tr><td>FFmpeg binary</td><td class="wrap"><code>${esc(r.ffmpegPath || "—")}</code></td></tr>
          <tr><td>Cache directory</td><td class="wrap"><code>${esc(r.cacheDir || "—")}</code></td></tr>
          <tr><td>Cached files</td><td>${esc(String(r.fileCount || 0))}</td></tr>
          <tr><td>Cache usage</td><td>${esc(usage)}</td></tr>
          <tr><td>Max concurrent</td><td>${esc(String(r.maxConcurrent || 0))}</td></tr>
        </tbody>
      </table></div>
      <div class="row" style="margin-top:12px">
        <button type="button" id="tc-clear" class="ghost danger">Clear transcode cache</button>
      </div>
    </div>`;
}

function bindTranscodeActions() {
  const btn = $("tc-clear");
  if (!btn) return;
  btn.onclick = async () => {
    if (!confirm("Clear all cached transcode files?")) return;
    await withBusy(btn, async () => {
      const r = await api("onzoku/transcodeClear");
      if (r.error) {
        toast(r.error.message || "Clear cache failed", true);
        return;
      }
      toast(`Cleared ${r.onzokuTranscodeClear?.removed || 0} cached file(s).`);
      await refreshTranscodeStats();
    });
  };
}

async function refreshTranscodeStats() {
  const box = $("tc-body");
  if (!box) return;
  const r = await api("onzoku/transcodeStats");
  if (r.error || !r.onzokuTranscodeStats || !box.isConnected) return;
  box.innerHTML = transcodeStatsHtml(r.onzokuTranscodeStats);
  bindTranscodeActions();
}

async function renderTranscode(gen) {
  const r = await api("onzoku/transcodeStats");
  if (gen !== pollGen) return;
  if (r.error) throw r.error;
  document.querySelector("#main").innerHTML = `<div id="tc-body">${transcodeStatsHtml(r.onzokuTranscodeStats || {})}</div>`;
  bindTranscodeActions();
}

function apiUpload(file, opts, onProgress) {
  const auth = CRED.key ? { apiKey: CRED.key } : { u: CRED.user, p: CRED.pass };
  const qs = new URLSearchParams();
  for (const [k, v] of Object.entries({
    v: "1.16.1",
    c: "onzoku-admin",
    f: "json",
    ...auth,
    sid: opts?.sid,
    relativePath: opts?.relativePath,
    batchId: opts?.batchId,
    batchComplete: opts?.batchComplete,
  })) {
    if (v !== undefined && v !== null && v !== "") qs.set(k, String(v));
  }
  const xhr = new XMLHttpRequest();
  const promise = new Promise((resolve, reject) => {
    const fd = new FormData();
    fd.append("file", file);
    xhr.open("POST", "/rest/upload.view?" + qs.toString());
    xhr.upload.onprogress = (e) => onProgress(e.loaded, e.total);
    xhr.upload.onload = () => onProgress(-1, 0);
    xhr.onload = () => {
      let body = null;
      try { body = JSON.parse(xhr.responseText); } catch {}
      const r = body?.["subsonic-response"];
      if (!r) return reject(new Error("bad response"));
      if (r.status === "failed")
        return reject(new Error(r.error?.message || `error ${r.error?.code ?? "unknown"}`));
      resolve(r.upload);
    };
    xhr.onerror = () => reject(new Error("network error"));
    xhr.onabort = () => {
      const err = new Error("cancelled");
      err.cancelled = true;
      reject(err);
    };
    xhr.send(fd);
  });
  return { promise, abort: () => xhr.abort() };
}

async function collectDroppedItems(dataTransfer) {
  const out = [];
  const items = [...(dataTransfer?.items || [])];
  const walkEntry = (entry, prefix) =>
    new Promise((resolve) => {
      if (entry.isFile) {
        entry.file(
          (file) => {
            const rel = prefix ? `${prefix}/${file.name}` : file.name;
            out.push({ file, relativePath: prefix ? rel : "" });
            resolve();
          },
          () => resolve()
        );
      } else if (entry.isDirectory) {
        const reader = entry.createReader();
        const nextPrefix = prefix ? `${prefix}/${entry.name}` : entry.name;
        const readBatch = () => {
          reader.readEntries(
            async (entries) => {
              if (!entries.length) { resolve(); return; }
              for (const child of entries) await walkEntry(child, nextPrefix);
              readBatch();
            },
            () => resolve()
          );
        };
        readBatch();
      } else {
        resolve();
      }
    });
  if (items.length && typeof items[0].webkitGetAsEntry === "function") {
    for (const item of items) {
      const entry = item.webkitGetAsEntry();
      if (entry) await walkEntry(entry, "");
    }
    return out;
  }
  for (const file of [...(dataTransfer?.files || [])]) {
    out.push({ file, relativePath: file.webkitRelativePath || "" });
  }
  return out;
}

async function fetchTargetLibraries() {
  try {
    const r = await api("getMusicFolders");
    if (r.error) return [];
    return r.musicFolders?.musicFolder || [];
  } catch {
    return [];
  }
}

async function fetchUploadLibs() {
  if (ADMIN) {
    const lib = await api("onzoku/library", { action: "list" });
    if (lib.error) throw lib.error;
    return (lib.onzokuLibraries?.onzokuLibrary || []).filter((l) => l.owner);
  }
  const r = await api("onzoku/uploadLibrary");
  if (r.error) throw r.error;
  return r.onzokuUploadLibrary ? [r.onzokuUploadLibrary] : [];
}

function uploadLibRowsHtml(rows) {
  return (
    rows
      .map(
        (l) =>
          `<tr><td>${esc(l.name)}</td><td>${esc(l.owner)}</td><td class="wrap"><code>${esc(l.path)}</code></td><td>${l.songs || 0}</td><td class="wrap"><button type="button" class="ghost" data-uplib="scan" data-lib="${l.id}" aria-label="Scan ${esc(l.name)}">Scan</button> <button type="button" class="ghost" data-uplib="share" data-lib="${l.id}" aria-label="Make ${esc(l.name)} visible to all">Visible to all</button> <button type="button" class="ghost" data-uplib="private" data-lib="${l.id}" aria-label="Make ${esc(l.name)} private">Private</button>${ADMIN ? ` <button type="button" class="ghost danger" data-uplib="remove" data-lib="${l.id}" aria-label="Remove ${esc(l.name)}">Remove</button>` : ""}</td></tr>`
      )
      .join("") || `<tr><td colspan="5" class="muted">None.</td></tr>`
  );
}

function bindUploadLibButtons(tbody) {
  if (!tbody) return;
  for (const b of tbody.querySelectorAll("[data-uplib]")) {
    b.onclick = async () => {
      const a = b.dataset.uplib;
      if (a === "remove" && !confirm("Remove this upload library from Onzoku? Files on disk are not deleted.")) return;
      if (a === "scan" && !confirm("Force a full rescan of this library?")) return;
      await withBusy(b, async () => {
        const r = a === "scan"
          ? await api("onzoku/scan", { action: "force", libraryId: b.dataset.lib })
          : a === "remove"
            ? await api("onzoku/library", { action: "remove", id: b.dataset.lib })
            : ADMIN
              ? await api("onzoku/library", { action: a === "share" ? "share" : "unshare", id: b.dataset.lib })
              : await api("onzoku/uploadLibrary", { action: a === "share" ? "share" : "unshare" });
        if (r.error) {
          toast(r.error.message || (a + " failed"), true);
        } else {
          toast(a === "scan" ? "scan started"
            : a === "remove" ? "library removed"
            : a === "share" ? "visible to all users"
            : "private — owner only");
          await refreshUploadLibs();
        }
      });
    };
  }
}

async function refreshUploadLibs() {
  const tbody = $("uplib-tbody");
  if (!tbody) return;
  try {
    const rows = await fetchUploadLibs();
    if (!tbody.isConnected) return;
    tbody.innerHTML = uploadLibRowsHtml(rows);
    bindUploadLibButtons(tbody);
  } catch {}
}

async function renderUpload(gen) {
  const [rows, libs] = await Promise.all([fetchUploadLibs(), fetchTargetLibraries()]);
  if (gen !== pollGen) return;
  const libOpts = [`<option value="">Auto (first writable library)</option>`]
    .concat(libs.map((l) => `<option value="${esc(l.id)}">${esc(l.name)}</option>`))
    .join("");
  document.querySelector("#main").innerHTML = `
    <div class="card">
      <p class="muted">Files land in the target library's upload folder (<code>ONZOKU_UPLOAD_FOLDER</code>, default <code>Uploads</code>), preserving dropped folder structure and companion files (<code>.jpg .png .webp .lrc .txt</code>). When Beets auto-tagging is enabled, multi-file selections are batched for album identification and automatically organized into the library. Otherwise files are ingested immediately — re-uploading a matched track replaces it in place, while unrelated filename collisions become <code>name (1).ext</code>. Per-file cap: <code>ONZOKU_UPLOAD_MAX_MB</code> (default 500 MB). Archives (<code>.zip .tar .tar.gz .tgz .tar.bz2 .tbz2</code>) unpack with folder structure preserved; unpacked-size cap: <code>ONZOKU_UPLOAD_MAX_UNPACKED_MB</code> (default 4096 MB).</p>
      <form id="up-form">
        <label>Target library <select id="up-lib">${libOpts}</select></label>
        <div id="up-drop" style="border:2px dashed var(--border, #555);border-radius:8px;padding:24px;text-align:center;margin:12px 0;cursor:pointer;">
          <div style="font-weight:600">Drop audio files, folders, or archives here</div>
          <div class="muted" style="margin-top:4px">or click to choose files</div>
        </div>
        <label>Files <input id="up-files" type="file" multiple accept=".flac,.mp3,.ogg,.opus,.m4a,.aac,.wav,.aiff,.ape,.wv,.dsf,.zip,.tar,.tar.gz,.tgz,.tar.bz2,.tbz2,.jpg,.jpeg,.png,.webp,.lrc,.txt,audio/*"></label>
        <div style="display:flex;gap:8px;align-items:center;margin-top:8px">
          <button id="up-btn" type="submit">Upload</button>
          <button id="up-cancel" type="button" class="ghost danger" style="display:none">Cancel</button>
        </div>
      </form>
      <div id="up-status"></div>
    </div>
    ${rows.length ? `<h2>${ADMIN ? "Legacy per-user upload libraries" : "Your upload library"}</h2>
    <div class="card"><div class="table-wrap"><table><thead><tr><th scope="col">Name</th><th scope="col">Owner</th><th scope="col">Path</th><th scope="col">Songs</th><th scope="col">Actions</th></tr></thead><tbody id="uplib-tbody">${uploadLibRowsHtml(rows)}</tbody></table></div></div>` : ""}`;
  bindUploadLibButtons($("uplib-tbody"));

  let uploading = false;
  let cancelled = false;
  let activeAbort = null;

  const startBatchUpload = async (items) => {
    if (uploading) { toast("An upload is already in progress.", true); return; }
    if (!items.length) { toast("Pick at least one file.", true); return; }
    uploading = true;
    cancelled = false;
    activeAbort = null;
    const btn = $("up-btn");
    const cancelBtn = $("up-cancel");
    const sid = $("up-lib")?.value || "";
    if (btn) btn.disabled = true;
    if (cancelBtn) { cancelBtn.style.display = ""; cancelBtn.disabled = false; }

    $("up-status").innerHTML = items
      .map((it, i) => `<div class="card" id="up-row-${i}"><b>${esc(it.relativePath || it.file.name)}</b> <span class="muted">${bytes(it.file.size)}</span> — <span class="pill accent" id="up-state-${i}">queued</span></div>`)
      .join("");

    const batchId = items.length > 1
      ? (typeof crypto !== "undefined" && crypto.randomUUID
          ? crypto.randomUUID()
          : `batch-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`)
      : "";

    let ok = 0;
    let lastTaggerStatus = "";
    let lastQueueId = "";
    for (let i = 0; i < items.length; i++) {
      const row = $("up-row-" + i), state = $("up-state-" + i);
      if (cancelled) {
        if (state && state.isConnected) {
          state.textContent = "cancelled";
          state.className = "pill warn";
        }
        continue;
      }
      const opts = {
        sid,
        relativePath: items[i].relativePath || "",
        batchId,
        batchComplete: batchId ? (i === items.length - 1 ? "true" : "false") : "",
      };
      try {
        const req = apiUpload(items[i].file, opts, (loaded, total) => {
          if (state && state.isConnected) {
            state.textContent = loaded === -1
              ? "processing…"
              : total ? `uploading ${Math.round((100 * loaded) / total)}%` : "uploading…";
          }
        });
        activeAbort = req.abort;
        const up = await req.promise;
        activeAbort = null;
        ok++;
        if (up?.taggerStatus) lastTaggerStatus = up.taggerStatus;
        if (up?.taggerQueueId) lastQueueId = up.taggerQueueId;
        if (state && state.isConnected) {
          if (up?.taggerStatus === "batching") {
            state.textContent = "staged for tagger";
            state.className = "pill accent";
          } else if (up?.taggerStatus === "queued") {
            state.textContent = "queued for tagger";
            state.className = "pill accent";
          } else {
            state.textContent = "done";
            state.className = "pill";
          }
        }
        if (row && row.isConnected) {
          const entries = up?.upload || [];
          const skipped = up?.skipped || [];
          const bitsFor = (e) => [
            e.title ? `${esc(e.artist || "unknown artist")} — ${esc(e.title)}` : "",
            e.album ? `album: ${esc(e.album)}` : "",
            e.genre ? `genre: ${esc(e.genre)}` : "",
            e.year ? String(e.year) : "",
            e.suffix ? esc(e.suffix) : "",
            bytes(e.size),
          ].filter(Boolean).join(" · ");
          const taggerNote = up?.taggerStatus === "queued"
            ? `<div class="muted wrap">Beets tagger queued${up.taggerQueueId ? ` (<code>${esc(up.taggerQueueId)}</code>)` : ""}${ADMIN ? ` — <a href="#/tagger">open Tagger</a>` : ""}</div>`
            : "";
          row.innerHTML +=
            taggerNote +
            entries
              .map((e) => `<div class="muted wrap">${e.id ? `track <code>${esc(e.id)}</code> — ` : ""}${bitsFor(e) || "no id3 tags"}</div>`)
              .join("") +
            (skipped.length
              ? `<div class="table-wrap"><table><thead><tr><th scope="col">skipped</th><th scope="col">reason</th></tr></thead><tbody>${skipped
                  .map((s) => `<tr><td class="wrap"><code>${esc(s.name)}</code></td><td class="muted wrap">${esc(s.reason || "")}</td></tr>`)
                  .join("")}</tbody></table></div>`
              : "");
        }
      } catch (e) {
        activeAbort = null;
        if (state && state.isConnected) {
          state.textContent = e?.cancelled ? "cancelled" : "failed";
          state.className = "pill warn";
        }
        if (row && row.isConnected && !e?.cancelled) {
          row.innerHTML += `<div class="error wrap">${esc(e.message || e)}</div>`;
        }
      }
    }

    if (cancelled) {
      toast(`Upload cancelled (${ok}/${items.length} completed).`, true);
    } else if (lastTaggerStatus === "queued") {
      toast(`Uploaded ${ok}/${items.length} file(s) — queued for Beets tagger${lastQueueId ? ` (${lastQueueId})` : ""}.`);
    } else {
      toast(`Uploaded ${ok}/${items.length} file(s).`, ok < items.length);
    }
    uploading = false;
    activeAbort = null;
    if ($("up-btn")) $("up-btn").disabled = false;
    if ($("up-cancel")) $("up-cancel").style.display = "none";
    if ($("up-files")) $("up-files").value = "";
    if (ok > 0) await refreshUploadLibs();
  };

  const drop = $("up-drop");
  if (drop) {
    drop.onclick = () => $("up-files")?.click();
    drop.ondragover = (e) => { e.preventDefault(); drop.style.borderColor = "var(--accent, #58a6ff)"; };
    drop.ondragleave = () => { drop.style.borderColor = "var(--border, #555)"; };
    drop.ondrop = async (e) => {
      e.preventDefault();
      drop.style.borderColor = "var(--border, #555)";
      const items = await collectDroppedItems(e.dataTransfer);
      await startBatchUpload(items);
    };
  }
  const cancelBtn = $("up-cancel");
  if (cancelBtn) {
    cancelBtn.onclick = () => {
      cancelled = true;
      cancelBtn.disabled = true;
      if (activeAbort) activeAbort();
    };
  }
  $("up-form").onsubmit = async (e) => {
    e.preventDefault();
    const files = [...$("up-files").files].map((file) => ({
      file,
      relativePath: file.webkitRelativePath || "",
    }));
    await startBatchUpload(files);
  };
}

function linkStatus(s) {
  if (!s?.linked) return pill("not linked");
  return pill(s.username ? "linked as " + s.username : "linked", "accent");
}

function syncPill(s) {
  if (s.syncing) return ` ${pill("syncing…", "accent")}`;
  if (s.lastSynced) {
    const paused = s.nextOffset ? ` · paused at offset ${s.nextOffset}` : "";
    return ` ${pill("synced " + s.lastSynced + " · " + (s.total || 0) + " loved" + paused)}`;
  }
  return ` ${pill("never synced")}`;
}

function artistInfoPill(s) {
  const pending = s.total - s.enriched - s.missing;
  if (s.running) return pill(`enriching… (${s.enriched}/${s.total} settled)`, "accent");
  if (pending > 0) return pill(`${s.enriched}/${s.total} enriched · ${pending} pending`);
  return pill(`${s.enriched}/${s.total} enriched`);
}

function albumInfoPill(s) {
  const pending = s.total - s.enriched - s.missing;
  if (s.running) return pill(`enriching… (${s.enriched}/${s.total} settled)`, "accent");
  if (pending > 0) return pill(`${s.enriched}/${s.total} enriched · ${pending} pending`);
  return pill(`${s.enriched}/${s.total} enriched`);
}

let integrationsUser = "";

async function renderIntegrations(gen) {
  const [us, r] = await Promise.all([
    ADMIN ? ensureUsers() : Promise.resolve(null),
    api("onzoku/integrations", ADMIN && integrationsUser ? { user: integrationsUser } : {}),
  ]);
  if (gen !== pollGen) return;
  if (r.error) throw r.error;
  const ai = r.integrations?.artistInfo;
  const abi = r.integrations?.albumInfo;
  const lb = r.integrations?.listenBrainz || { linked: false };
  const lbs = r.integrations?.listenBrainzSync;
  const am = r.integrations?.audioMuse || { linked: false };
  const userOpts =
    `<option value="">current user</option>` +
    (us || [])
      .map((u) => `<option value="${esc(u.username)}"${u.username === integrationsUser ? " selected" : ""}>${esc(u.username)}</option>`)
      .join("");
  document.querySelector("#main").innerHTML = `
    <div class="card">
      <p class="muted">Scrobbling &amp; metadata via MusicBrainz, Cover Art Archive, and ListenBrainz. ListenBrainz takes a per-user token from <a href="https://listenbrainz.org/manager/token" target="_blank" rel="noopener noreferrer">listenbrainz.org/manager/token</a>.</p>
      ${ADMIN ? `<label>User <select id="it-user">${userOpts}</select></label>` : ""}
      <div class="table-wrap"><table>
        <thead><tr><th scope="col">Service</th><th scope="col">Status</th><th scope="col">Actions</th></tr></thead>
        <tbody>
          <tr>
            <td>ListenBrainz</td>
            <td>${linkStatus(lb)}${lb.linked && lbs?.linked ? syncPill(lbs) : ""}</td>
            <td class="wrap">${lb.linked
              ? `<button type="button" class="ghost danger" id="lb-unlink">Unlink</button> <button type="button" id="lb-sync">Sync loved tracks</button>`
              : `<form id="lb-form"><label>Token <input id="lb-token" type="password" autocomplete="off" spellcheck="false"></label> <button id="lb-link" type="submit">Link</button></form>`}</td>
          </tr>
          <tr>
            <td>Artist info (MusicBrainz)</td>
            <td>${ai?.enabled ? artistInfoPill(ai) : pill("disabled")}</td>
            <td class="wrap">${ai?.enabled && ADMIN ? `<button type="button" id="ai-sync">Enrich artists</button>` : (ai?.enabled ? `<span class="muted">library-wide (admin)</span>` : "")}</td>
          </tr>
          <tr>
            <td>Album info (MusicBrainz)</td>
            <td>${abi?.enabled ? albumInfoPill(abi) : pill("disabled")}</td>
            <td class="wrap">${abi?.enabled && ADMIN ? `<button type="button" id="abi-sync">Enrich albums</button>` : (abi?.enabled ? `<span class="muted">library-wide (admin)</span>` : "")}</td>
          </tr>
        </tbody>
      </table></div>
    </div>
    <div class="card">
      <h2>AudioMuse</h2>
      <p class="muted">Sonic similarity (server-level link — one endpoint for the whole server; also usable via <code>ONZOKU_AUDIOMUSE_URL</code> / <code>ONZOKU_AUDIOMUSE_API_TOKEN</code>). While linked, <code>getSonicSimilarTracks</code> + <code>findSonicPath</code> are live and track moods are enriched from AudioMuse.</p>
      <div class="table-wrap"><table>
        <thead><tr><th scope="col">Service</th><th scope="col">Status</th><th scope="col">Actions</th></tr></thead>
        <tbody>
          <tr>
            <td>AudioMuse</td>
            <td>${linkStatus(am)}</td>
            <td class="wrap">${!ADMIN
              ? `<span class="muted">server-level (admin)</span>`
              : am.linked
                ? `<button type="button" class="ghost danger" id="am-unlink">Unlink</button>`
                : `<form id="am-form"><label>URL <input id="am-url" type="url" placeholder="http://media-server:8000"></label>
                   <label>Token <input id="am-token" type="password" autocomplete="off" spellcheck="false"></label>
                   <button id="am-link" type="submit">Link</button></form>`}</td>
          </tr>
        </tbody>
      </table></div>
    </div>`;
  if ($("it-user")) {
    $("it-user").value = integrationsUser;
    $("it-user").onchange = () => {
      integrationsUser = $("it-user").value;
      route();
    };
  }
  const userParam = () => (ADMIN && integrationsUser ? integrationsUser : undefined);
  const bind = (id, fn) => {
    const el = $(id);
    if (el) el.onclick = () => withBusy(el, fn);
  };
  bind("ai-sync", async () => {
    const r = await api("onzoku/integrations/musicBrainz/artistInfo", { user: userParam() });
    if (r.error) { toast(r.error.message || "enrichment trigger failed", true); return; }
    toast("Artist-info enrichment started.");
    route();
  });
  bind("abi-sync", async () => {
    const r = await api("onzoku/integrations/musicBrainz/albumInfo", { user: userParam() });
    if (r.error) { toast(r.error.message || "enrichment trigger failed", true); return; }
    toast("Album-info enrichment started.");
    route();
  });
  if ($("lb-form")) {
    $("lb-form").onsubmit = async (e) => {
      e.preventDefault();
      const token = $("lb-token").value.trim();
      if (!token) { toast("Paste a ListenBrainz token.", true); return; }
      await withBusy($("lb-link"), async () => {
        const r = await api("onzoku/integrations/listenBrainz/link", { user: userParam(), token });
        if (r.error) { toast(r.error.message || "token rejected", true); return; }
        toast("ListenBrainz linked as " + (r.listenBrainzLink?.username || "?"));
        route();
      });
    };
  }
  bind("lb-unlink", async () => {
    if (!confirm("Unlink ListenBrainz for this user?")) return;
    const r = await api("onzoku/integrations/listenBrainz/unlink", { user: userParam() });
    if (r.error) { toast(r.error.message || "unlink failed", true); return; }
    toast("ListenBrainz unlinked.");
    route();
  });
  bind("lb-sync", async () => {
    const r = await api("onzoku/integrations/listenBrainz/sync", { user: userParam() });
    if (r.error) { toast(r.error.message || "sync trigger failed", true); return; }
    toast("Loved-track sync started.");
    route();
  });
  if ($("am-form")) {
    $("am-form").onsubmit = async (e) => {
      e.preventDefault();
      const url = $("am-url").value.trim();
      if (!url) { toast("Paste the AudioMuse URL.", true); return; }
      await withBusy($("am-link"), async () => {
        const r = await api("onzoku/integrations/audiomuse/link", { url, apiToken: $("am-token").value.trim() || undefined });
        if (r.error) { toast(r.error.message || "AudioMuse link failed (endpoint reachable?)", true); return; }
        toast("AudioMuse linked.");
        route();
      });
    };
  }
  bind("am-unlink", async () => {
    if (!confirm("Unlink AudioMuse for the entire server?")) return;
    const r = await api("onzoku/integrations/audiomuse/unlink");
    if (r.error) { toast(r.error.message || "unlink failed", true); return; }
    toast("AudioMuse unlinked.");
    route();
  });
}

async function renderUsers(gen) {
  const [us, lib] = await Promise.all([ensureUsers(), api("onzoku/library", { action: "list" })]);
  if (gen !== pollGen) return;
  if (us && !Array.isArray(us)) throw new Error(String(us));
  if (lib.error) throw lib.error;
  const libs = lib.onzokuLibraries?.onzokuLibrary || [];
  const roleDefs = [
    ["adminRole", "admin"],
    ["settingsRole", "settings"],
    ["streamRole", "stream"],
    ["downloadRole", "download"],
    ["uploadRole", "upload"],
    ["playlistRole", "playlist"],
    ["coverArtRole", "coverArt"],
    ["commentRole", "comment"],
    ["podcastRole", "podcast"],
    ["shareRole", "share"],
    ["jukeboxRole", "jukebox"],
    ["videoConversionRole", "videoConv"],
  ];
  const rows = us
    .map((u, i) => {
      const granted = new Set(u.folder || []);
      const libBoxes = libs
        .map((l) => `<label class="chk"><input type="checkbox" data-lib="${l.id}" ${granted.has(l.id) ? "checked" : ""}> ${esc(l.name)}${l.owner ? ` <span class="muted">(${esc(l.owner)})</span>` : ""}</label>`)
        .join("<br>");
      const roleBoxes = roleDefs
        .map(([key, label]) => `<label class="chk"><input type="checkbox" data-role="${key}" ${u[key] ? "checked" : ""}> ${label}</label>`)
        .join("<br>");
      return `<tr><td>${esc(u.username)}</td><td>${esc(u.email || "")}</td><td class="wrap"><div class="roles">${roleBoxes}</div></td><td>${u.lastLoggedIn ? new Date(u.lastLoggedIn).toLocaleString() : "never"}</td><td class="wrap"><div class="libs">${libBoxes}</div></td><td class="wrap"><button type="button" class="ghost" data-saveuser="${i}" aria-label="Save user ${esc(u.username)}">Save</button></td></tr>`;
    })
    .join("");
  document.querySelector("#main").innerHTML = `
    <div class="card"><div class="table-wrap"><table><thead><tr><th scope="col">User</th><th scope="col">Email</th><th scope="col">Roles</th><th scope="col">Last login</th><th scope="col">Libraries</th><th scope="col">Actions</th></tr></thead><tbody>${rows}</tbody></table></div></div>
    <h2>New user</h2>
    <div class="card">
      <form id="nu-form">
        <div class="row grow">
          <div class="grow"><label>Username <input id="nu-user" type="text" autocomplete="off"></label></div>
          <div class="grow"><label>Password <input id="nu-pass" type="password" autocomplete="new-password"></label></div>
          <div class="grow"><label>Email (optional) <input id="nu-email" type="email" autocomplete="off"></label></div>
        </div>
        <button id="nu-create" type="submit">Create user</button>
      </form>
      <p class="muted" style="margin-top:10px">Grants stream + settings roles and access to every <em>shared</em> library; private upload libraries stay private until you check them (or the user flips their own).</p>
    </div>`;
  const save = async (btn) => {
    const uname = us[+btn.dataset.saveuser].username;
    const row = btn.closest("tr");
    const ids = [...row.querySelectorAll("input[data-lib]:checked")].map((c) => c.dataset.lib);
    if (!ids.length) { toast("Keep at least one library checked (the API cannot express “no access”).", true); return; }
    await withBusy(btn, async () => {
      const params = { v: "1.16.1", c: "onzoku-admin", f: "json", ...(CRED.key ? { apiKey: CRED.key } : { u: CRED.user, p: CRED.pass }), username: uname };
      for (const c of row.querySelectorAll("input[data-role]")) params[c.dataset.role] = c.checked ? "true" : "false";
      const q = enc(params) + ids.map((id) => `&id=${encodeURIComponent(id)}`).join("");
      const res = await fetch("/rest/updateUser.view", {
        method: "POST",
        headers: { "Content-Type": "application/x-www-form-urlencoded" },
        body: q,
      });
      const body = await res.json().catch(() => null);
      const r = body?.["subsonic-response"];
      if (!r || r.status === "failed") { toast(r?.error?.message || "save failed", true); return; }
      users = null; // drop the getUsers cache — roles or access changed
      toast(`saved ${uname}`);
      route();
    });
  };
  for (const b of document.querySelectorAll("[data-saveuser]")) b.onclick = () => save(b);
  $("nu-form").onsubmit = async (e) => {
    e.preventDefault();
    const username = $("nu-user").value.trim();
    const password = $("nu-pass").value;
    const email = $("nu-email").value.trim();
    if (!username || !password) { toast("Username and password are required.", true); return; }
    await withBusy($("nu-create"), async () => {
      const r = await api("createUser", { username, password, ...(email ? { email } : {}) });
      if (r.error) { toast(r.error.message || "create failed", true); return; }
      users = null; // drop the getUsers cache
      toast(`user ${username} created`);
      route();
    });
  };
}

function keyRowsHtml(list) {
  return (
    list
      .map((k) => `<tr><td><code>${esc(k.name)}</code></td><td>${esc(k.user || k.userId || "")}</td><td>${esc(k.createdAt)}</td><td>${esc(k.expiresAt || "never")}</td><td><button type="button" class="ghost danger" data-revoke="${esc(k.id)}" data-key-name="${esc(k.name)}" aria-label="Revoke API key ${esc(k.name)}">Revoke</button></td></tr>`)
      .join("") || `<tr><td colspan="5" class="muted">No API keys.</td></tr>`
  );
}

function bindRevokeButtons(tbody) {
  if (!tbody) return;
  for (const b of tbody.querySelectorAll("[data-revoke]")) {
    b.onclick = async () => {
      const label = b.dataset.keyName || b.dataset.revoke;
      if (!confirm(`Revoke API key "${label}"?`)) return;
      await withBusy(b, async () => {
        const r = await api("onzoku/apiKey", { action: "revoke", id: b.dataset.revoke });
        if (r.error) toast(r.error.message || "revoke failed", true);
        else {
          toast("key revoked");
          await refreshKeysTable();
        }
      });
    };
  }
}

async function refreshKeysTable() {
  const tbody = $("keys-tbody");
  if (!tbody) return;
  const keys = await api("onzoku/apiKey", { action: "list" });
  if (keys.error || !tbody.isConnected) return;
  tbody.innerHTML = keyRowsHtml(keys.onzokuApiKeys?.onzokuApiKey || []);
  bindRevokeButtons(tbody);
}

async function renderKeys(gen) {
  const [keys, us] = await Promise.all([api("onzoku/apiKey", { action: "list" }), ensureUsers()]);
  if (gen !== pollGen) return;
  if (keys.error) throw keys.error;
  const list = keys.onzokuApiKeys?.onzokuApiKey || [];
  const userOpts = us.map((u) => `<option value="${esc(u.username)}">${esc(u.username)}</option>`).join("");
  document.querySelector("#main").innerHTML = `
    <div class="card"><div class="table-wrap"><table><thead><tr><th scope="col">Name</th><th scope="col">User</th><th scope="col">Created</th><th scope="col">Expires</th><th scope="col">Actions</th></tr></thead><tbody id="keys-tbody">${keyRowsHtml(list)}</tbody></table></div></div>
    <h2>New key</h2>
    <div class="card">
      <form id="key-form">
        <div class="row grow">
          <div class="grow"><label>Name <input id="key-name" type="text"></label></div>
          <div class="grow"><label>User <select id="key-user">${userOpts}</select></label></div>
          <div class="grow"><label>Expires (optional) <input id="key-exp" type="datetime-local"></label></div>
        </div>
        <button id="key-create" type="submit">Create key</button>
      </form>
      <div id="key-out" class="muted" style="margin-top:10px" hidden></div>
    </div>`;
  bindRevokeButtons($("keys-tbody"));
  $("key-form").onsubmit = async (e) => {
    e.preventDefault();
    const out = $("key-out");
    const name = $("key-name").value.trim();
    if (!name) { toast("Key name is required.", true); return; }
    const p = {
      action: "create",
      name,
      user: $("key-user").value,
    };
    if ($("key-exp").value) p.expires = new Date($("key-exp").value).toISOString();
    await withBusy($("key-create"), async () => {
      const r = await api("onzoku/apiKey", p);
      if (r.error) { toast(r.error.message || "create failed", true); return; }
      const k = (r.onzokuApiKeys?.onzokuApiKey || [])[0];
      if (!k) {
        toast("API key created, but key details were not returned.", true);
        await refreshKeysTable();
        return;
      }
      out.hidden = false;
      out.innerHTML = `Key created — copy it now, it is shown once: <div class="row" style="margin-top:6px"><code style="font-size:13px" id="key-val">${esc(k.key)}</code><button type="button" class="ghost" id="key-copy">Copy</button></div>`;
      $("key-copy").onclick = async () => {
        try {
          await navigator.clipboard.writeText(k.key);
          toast("Key copied to clipboard.");
        } catch {
          toast("Copy failed — select the key manually.", true);
        }
      };
      $("key-name").value = "";
      $("key-exp").value = "";
      toast("API key created.");
      await refreshKeysTable();
    });
  };
}

let lyricsOpts = { id: "", enhanced: true, provider: false };

async function renderLyrics(gen) {
  const o = lyricsOpts;
  document.querySelector("#main").innerHTML = `
    <div class="card">
      <form id="lyrics-form">
        <div class="row grow">
          <div class="grow"><label>Track ID <input id="lyrics-id" type="text" value="${esc(o.id)}" placeholder="paste a track id, or pick one below"></label></div>
          <label class="chk"><input id="lyrics-enh" type="checkbox" ${o.enhanced ? "checked" : ""}> enhanced</label>
          <label class="chk"><input id="lyrics-prov" type="checkbox" ${o.provider ? "checked" : ""}> provider only</label>
        </div>
        ${ADMIN
          ? `<button id="lyrics-go" type="submit">Trace resolution</button>`
          : `<span class="muted">Trace (the provider chain) is admin-only.</span>`}
      </form>
    </div>
    <h2>Find a track</h2>
    <div class="card row grow"><div class="grow"><label>Song <input id="lyrics-search" type="text" placeholder="artist / title…"></label></div></div>
    <div id="lyrics-hits"></div>
    <h2>Source preference (this account)</h2>
    <div class="card muted" id="lyrics-srcs">Loading…</div>
    <div id="lyrics-out"></div>`;
  loadLyricProviders(gen);
  $("lyrics-form").onsubmit = (e) => {
    e.preventDefault();
    if (!ADMIN) return;
    lyricsOpts.id = $("lyrics-id").value.trim();
    lyricsOpts.enhanced = $("lyrics-enh").checked;
    lyricsOpts.provider = $("lyrics-prov").checked;
    if (lyricsOpts.id) runLyricsTrace();
  };
  let deb = null;
  $("lyrics-search").oninput = (e) => {
    clearTimeout(deb);
    deb = setTimeout(() => lyricsSearch(e.target.value.trim()), 350);
  };
  if (o.id && ADMIN) runLyricsTrace();
}

let lyricSrcRows = [];
let lyricAllowByModel = false;

async function loadLyricProviders(gen) {
  const box = $("lyrics-srcs");
  if (!box) return;
  const r = await api("getLyricProviders");
  if ((gen !== undefined && gen !== pollGen) || !box.isConnected) return;
  if (r.error) { box.innerHTML = `<div class="error">${esc(r.error.message)}</div>`; return; }
  const lp = r.onzokuLyricProviders || {};
  lyricSrcRows = lp.provider || [];
  lyricAllowByModel = !!lp.allowByModel;
  renderLyricProviders();
}

function lyricSrcSpec() {
  return lyricSrcRows.map((p) => (p.enabled ? "" : "off:") + p.provider + (p.quality ? ":" + p.quality : "")).join(",");
}

function renderLyricProviders() {
  const box = $("lyrics-srcs");
  if (!box) return;
  const rows = lyricSrcRows
    .map((p, i) => `<tr>
      <td>${pill(p.provider)}</td>
      <td>${pill(p.quality, "accent")}</td>
      <td><input type="checkbox" data-src-en="${i}" aria-label="Enable ${esc(p.provider)} ${esc(p.quality || "")}" ${p.enabled ? "checked" : ""}></td>
      <td>${
        i > 0 ? `<button type="button" class="ghost" data-src-up="${i}" aria-label="Move ${esc(p.provider)} ${esc(p.quality || "")} up">↑</button>` : ""
      }${
        i < lyricSrcRows.length - 1 ? `<button type="button" class="ghost" data-src-dn="${i}" aria-label="Move ${esc(p.provider)} ${esc(p.quality || "")} down">↓</button>` : ""
      }</td>
    </tr>`)
    .join("");
  box.innerHTML = `
    <div class="muted" style="margin:0 0 8px">walk order — the first enabled source with lyrics wins · embedded audio tags and external providers follow this order</div>
    <div class="table-wrap"><table><thead><tr><th scope="col">Source</th><th scope="col">Timing</th><th scope="col">On</th><th scope="col">Order</th></tr></thead><tbody>${rows}</tbody></table></div>
    <label class="chk" style="margin-top:10px">
      <input type="checkbox" id="lyrics-allow-bymodel" ${lyricAllowByModel ? "checked" : ""}>
      <span>Allow lrc.red model-generated (<code>byModel</code>) lyrics</span>
    </label>
    <div class="row grow" style="margin-top:8px">
      <button type="button" id="lyrics-src-save">Save order</button>
      <button type="button" id="lyrics-src-reset" class="ghost">Reset to default</button>
    </div>`;
  box.querySelectorAll("[data-src-en]").forEach((cb) =>
    (cb.onchange = () => (lyricSrcRows[+cb.dataset.srcEn].enabled = cb.checked)));
  $("lyrics-allow-bymodel").onchange = (e) => (lyricAllowByModel = e.target.checked);
  box.querySelectorAll("[data-src-up]").forEach((b) =>
    (b.onclick = () => {
      const i = +b.dataset.srcUp;
      const t = lyricSrcRows[i];
      lyricSrcRows.splice(i, 1);
      lyricSrcRows.splice(i - 1, 0, t);
      renderLyricProviders();
    }));
  box.querySelectorAll("[data-src-dn]").forEach((b) =>
    (b.onclick = () => {
      const i = +b.dataset.srcDn;
      const t = lyricSrcRows[i];
      lyricSrcRows.splice(i, 1);
      lyricSrcRows.splice(i + 1, 0, t);
      renderLyricProviders();
    }));
  $("lyrics-src-save").onclick = () => withBusy($("lyrics-src-save"), saveLyricProviders);
  $("lyrics-src-reset").onclick = () =>
    withBusy($("lyrics-src-reset"), async () => {
      const def = [
        "lrclib:word", "lrc.red:word", "netease:word",
        "embedded:line", "lrclib:line", "lrc.red:line", "netease:line",
        "embedded:plain", "lrclib:plain",
      ];
      const key = (p) => `${p.provider}:${p.quality || ""}`;
      lyricSrcRows.sort((a, b) => def.indexOf(key(a)) - def.indexOf(key(b)));
      lyricSrcRows.forEach((p) => (p.enabled = true));
      lyricAllowByModel = false;
      await saveLyricProviders();
    });
}

async function saveLyricProviders() {
  const r = await api("setLyricProviders", {
    providers: lyricSrcSpec(),
    allowByModel: lyricAllowByModel ? "true" : "false",
  });
  if (r.error) {
    toast(r.error.message || "Failed to save lyric preferences.", true);
    const box = $("lyrics-srcs");
    if (box) box.insertAdjacentHTML("beforeend", `<div class="error" style="margin-top:8px">${esc(r.error.message)}</div>`);
    return;
  }
  toast("Lyric source preferences saved.");
  await loadLyricProviders(pollGen);
}

async function lyricsSearch(q) {
  const box = $("lyrics-hits");
  if (!box) return;
  if (!q) { box.innerHTML = ""; return; }
  const r = await api("search2", { q, songCount: 10 });
  if (r.error) { box.innerHTML = `<div class="card error">${esc(r.error.message)}</div>`; return; }
  const songs = r.searchResult2?.song || [];
  box.innerHTML = songs.length
    ? `<div class="card"><div class="table-wrap"><table><thead><tr><th scope="col">Title</th><th scope="col">Artist</th><th scope="col">Album</th><th scope="col">Actions</th></tr></thead><tbody>` +
      songs.map((s) => `<tr><td>${esc(s.title)}</td><td>${esc(s.artist)}</td><td>${esc(s.album)}</td><td>${ADMIN ? `<button type="button" class="ghost" data-trace="${esc(s.id)}" aria-label="Trace lyrics for ${esc(s.title)}">Trace</button>` : `<span class="muted">admin only</span>`}</td></tr>`).join("") + `</tbody></table></div></div>`
    : `<div class="card muted">No songs matched.</div>`;
  for (const b of box.querySelectorAll("[data-trace]"))
    b.onclick = () => {
      lyricsOpts.id = b.dataset.trace;
      const idIn = $("lyrics-id");
      if (idIn) idIn.value = b.dataset.trace;
      runLyricsTrace();
    };
}

async function runLyricsTrace() {
  const out = $("lyrics-out");
  if (!out) return;
  await withBusy($("lyrics-go"), async () => {
    out.innerHTML = `<div class="card muted">Re-running the resolution for ${esc(lyricsOpts.id)}…</div>`;
    const p = { id: lyricsOpts.id };
    if (lyricsOpts.enhanced) p.enhanced = "true";
    if (lyricsOpts.provider) p.enhancedSource = "provider";
    const r = await api("onzoku/lyricsTrace", p);
    if (!out.isConnected) return;
    if (r.error) { out.innerHTML = `<div class="card error">${esc(r.error.message)}</div>`; return; }
    const t = r.onzokuLyricsTrace;
    if (!t) { out.innerHTML = `<div class="card muted">No trace returned.</div>`; return; }
    const rows = (t.step || [])
      .map((s) => `<tr>
        <td>${pill(s.provider)}</td>
        <td>${s.consulted ? "yes" : `<span class="muted">skipped</span>`}</td>
        <td>${s.consulted ? (s.outcome === "hit" ? pill(s.outcome, "accent") : pill(s.outcome, "warn")) : "—"}</td>
        <td>${s.rank ? pill(s.rank) : "—"}</td>
        <td class="wrap muted">${esc(s.detail || "")}</td>
      </tr>`)
      .join("");
    let ref = "";
    if (t.ref) {
      try {
        const u = new URL(t.ref);
        if (u.protocol === "http:" || u.protocol === "https:") {
          ref = ` · <a href="${esc(u.href)}" target="_blank" rel="noopener noreferrer">source page</a>`;
        }
      } catch {}
    }
    out.innerHTML = `
      <div class="card">
        <div><strong>${esc(t.title)}</strong> — ${esc(t.artist)} <span class="muted">(${esc(t.id)})</span></div>
        <div class="muted" style="margin:4px 0 10px">winner: <strong>${esc(t.winner)}</strong>${t.timing ? ` · ${esc(t.timing)}-synced` : ""}${t.cached ? " · disk cache" : ""}${ref}</div>
        <div class="table-wrap"><table><thead><tr><th scope="col">Rung</th><th scope="col">Consulted</th><th scope="col">Outcome</th><th scope="col">Rank</th><th scope="col">What actually happened</th></tr></thead><tbody>${rows || `<tr><td colspan="5" class="muted">No rungs recorded.</td></tr>`}</tbody></table></div>
      </div>`;
  });
}

let logSeq = -1; // tail cursor (m7: after = highest seq seen)
let logLines = [];
let logPaused = false;
let logLevel = "";
let logQuery = "";
let logsGen = 0;

function logLevelClass(lvl) {
  const s = String(lvl || "").toLowerCase();
  return s === "error" || s === "warn" || s === "info" || s === "debug" ? s : "";
}

function logLineHtml(e) {
  return `<div class="log-line ${logLevelClass(e.level)}"><span class="t">${esc(e.time)}</span> <span class="muted">${esc(e.level)}</span> <span class="l">${esc(e.line)}</span></div>`;
}

function updateLogMeta() {
  const meta = $("log-meta");
  if (meta) meta.textContent = `buffer ${logLines.length} lines · tail cursor ${logSeq}`;
}

async function fetchInitialLogs(gen, lgen) {
  const params = { limit: 200 };
  if (logLevel) params.level = logLevel;
  if (logQuery) params.q = logQuery;
  const r = await api("onzoku/logs", params);
  if (gen !== pollGen || lgen !== logsGen) return null;
  if (r.error) throw r.error;
  logLines = r.onzokuLogEntries?.onzokuLogEntry || [];
  logSeq = r.onzokuLogEntries?.next ?? -1;
  return logLines;
}

function populateLogView() {
  const view = $("log-view");
  if (!view) return;
  view.innerHTML = logLines.length
    ? logLines.map(logLineHtml).join("")
    : `<span class="muted log-empty">No log lines yet.</span>`;
  view.scrollTop = view.scrollHeight;
  updateLogMeta();
}

async function pollLogs(gen, lgen) {
  if (gen !== pollGen || lgen !== logsGen || logPaused) return;
  const view = $("log-view");
  if (!view) return;
  const params = logSeq >= 0 ? { after: logSeq, limit: 1000 } : { limit: 200 };
  if (logLevel) params.level = logLevel;
  if (logQuery) params.q = logQuery;
  try {
    const r = await api("onzoku/logs", params);
    if (gen !== pollGen || lgen !== logsGen || logPaused) return;
    if (!r.error && r.onzokuLogEntries) {
      const fresh = r.onzokuLogEntries.onzokuLogEntry || [];
      if (typeof r.onzokuLogEntries.next === "number" && r.onzokuLogEntries.next > logSeq) {
        logSeq = r.onzokuLogEntries.next;
      }
      if (fresh.length) {
        const nearBottom = view.scrollHeight - view.scrollTop - view.clientHeight < 48;
        const empty = view.querySelector(".log-empty");
        if (empty) empty.remove();
        view.insertAdjacentHTML("beforeend", fresh.map(logLineHtml).join(""));
        logLines = logLines.concat(fresh).slice(-2000);
        while (view.children.length > 2000) {
          view.firstElementChild.remove();
        }
        if (nearBottom) view.scrollTop = view.scrollHeight;
      }
      updateLogMeta();
    }
  } catch {}
  if (gen === pollGen && lgen === logsGen && !logPaused) {
    pollTimer = setTimeout(() => pollLogs(gen, lgen), 2000);
  }
}

async function renderLogs(gen) {
  const initLgen = ++logsGen;
  if (!logLines.length) {
    const res = await fetchInitialLogs(gen, initLgen);
    if (res === null || gen !== pollGen || initLgen !== logsGen) return;
  }
  const lvlOpts = [
    ["", "All levels"],
    ["info", "Info+"],
    ["warn", "Warn+"],
    ["error", "Error"],
  ]
    .map(([v, label]) => `<option value="${v}"${v === logLevel ? " selected" : ""}>${label}</option>`)
    .join("");
  document.querySelector("#main").innerHTML = `
    <div class="card row log-controls">
      <select id="log-level" aria-label="Filter by log level">${lvlOpts}</select>
      <input id="log-q" type="search" placeholder="Filter logs…" aria-label="Filter logs" value="${esc(logQuery)}">
      <button type="button" id="log-pause" class="ghost">${logPaused ? "Resume" : "Pause"}</button>
      <button type="button" id="log-clear" class="ghost">Reset</button>
      <span id="log-meta" class="muted"></span>
      <a id="log-dl" href="#" class="muted" style="margin-left:auto" download="onzoku.log">Download onzoku.log</a>
    </div>
    <div id="log-view" tabindex="0"></div>`;
  populateLogView();

  const reloadFiltered = async () => {
    const lgen = ++logsGen;
    if (pollTimer) { clearTimeout(pollTimer); pollTimer = null; }
    logSeq = -1;
    logLines = [];
    try {
      const res = await fetchInitialLogs(gen, lgen);
      if (res === null || gen !== pollGen || lgen !== logsGen) return;
      populateLogView();
    } catch (err) {
      if (gen !== pollGen || lgen !== logsGen) return;
      toast(err?.message || "Failed to load logs", true);
    }
    if (gen === pollGen && lgen === logsGen && !logPaused) {
      pollTimer = setTimeout(() => pollLogs(gen, lgen), 2000);
    }
  };

  $("log-level").onchange = () => {
    logLevel = $("log-level").value;
    reloadFiltered();
  };
  let qDeb = null;
  $("log-q").oninput = (e) => {
    clearTimeout(qDeb);
    qDeb = setTimeout(() => {
      if (gen !== pollGen) return;
      logQuery = e.target.value.trim();
      reloadFiltered();
    }, 250);
  };
  $("log-pause").onclick = () => {
    logPaused = !logPaused;
    $("log-pause").textContent = logPaused ? "Resume" : "Pause";
    if (pollTimer) { clearTimeout(pollTimer); pollTimer = null; }
    if (!logPaused && gen === pollGen) {
      pollLogs(gen, logsGen);
    }
  };
  $("log-clear").onclick = () => {
    clearTimeout(qDeb);
    logLevel = "";
    logQuery = "";
    $("log-level").value = "";
    $("log-q").value = "";
    reloadFiltered();
  };
  const dl = $("log-dl");
  dl.onclick = async (e) => {
    e.preventDefault();
    const auth = CRED.key ? { apiKey: CRED.key } : { u: CRED.user, p: CRED.pass };
    const bodyStr = enc({ v: "1.16.1", c: "onzoku-admin", ...auth });
    try {
      const res = await fetch("/rest/onzoku/logs/download", {
        method: "POST",
        headers: { "Content-Type": "application/x-www-form-urlencoded" },
        body: bodyStr,
      });
      if (!res.ok) {
        toast("Log download failed (" + res.status + ")", true);
        return;
      }
      const blob = await res.blob();
      const objUrl = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = objUrl;
      a.download = "onzoku.log";
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(objUrl), 1000);
    } catch (err) {
      toast(err?.message || "Log download failed", true);
    }
  };
  if (gen === pollGen && initLgen === logsGen && !logPaused) {
    pollTimer = setTimeout(() => pollLogs(gen, initLgen), 2000);
  }
}

// ── Beets Tagger ───────────────────────────────────────────────

function el(tag, attrs, ...children) {
  const node = document.createElement(tag);
  if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v === undefined || v === null || v === false) continue;
      if (k === "className") node.className = v;
      else if (k === "textContent") node.textContent = v;
      else if (k === "style" && typeof v === "object") Object.assign(node.style, v);
      else if (k === "dataset" && typeof v === "object") Object.assign(node.dataset, v);
      else if (k.startsWith("on") && typeof v === "function") node[k.toLowerCase()] = v;
      else if (k in node && k !== "list" && k !== "type" && k !== "role") node[k] = v;
      else node.setAttribute(k, v === true ? "" : String(v));
    }
  }
  for (const ch of children.flat(Infinity)) {
    if (ch === undefined || ch === null || ch === false) continue;
    node.appendChild(typeof ch === "string" || typeof ch === "number" ? document.createTextNode(String(ch)) : ch);
  }
  return node;
}

function elPill(text, cls) {
  return el("span", { className: cls ? `pill ${cls}` : "pill" }, text);
}

function safeHttpUrl(raw) {
  if (!raw || typeof raw !== "string") return "";
  try {
    const u = new URL(raw);
    return u.protocol === "http:" || u.protocol === "https:" ? u.href : "";
  } catch {
    return "";
  }
}

async function taggerApi(endpoint, opts = {}) {
  const method = opts.method || "GET";
  const auth = CRED.key ? { apiKey: CRED.key } : { u: CRED.user, p: CRED.pass };
  const qs = enc({ v: "1.16.1", c: "onzoku-admin", f: "json", ...auth });
  const url = `/rest/onzoku/tagger/${endpoint}?${qs}`;
  const fetchOpts = { method };
  if (opts.body !== undefined) {
    fetchOpts.headers = { "Content-Type": "application/json" };
    fetchOpts.body = JSON.stringify(opts.body);
  }
  const res = await fetch(url, fetchOpts);
  if (res.status === 404) return { error: { code: 404, message: "HTTP 404 — tagger route not found" } };
  const body = await res.json().catch(() => null);
  if (body && body["subsonic-response"]) {
    const sr = body["subsonic-response"];
    if (sr.status === "failed") return { error: sr.error || { code: 50, message: "error" } };
    return sr;
  }
  if (!res.ok) {
    const msg =
      (body && typeof body.error === "string" && body.error) ||
      (body && body.error && body.error.message) ||
      (body && body.message) ||
      `HTTP ${res.status}`;
    return { error: { code: res.status, message: msg } };
  }
  if (body && body.error) {
    return { error: typeof body.error === "string" ? { code: 500, message: body.error } : body.error };
  }
  return body || {};
}

let taggerState = {
  filter: "all",
  selectedCand: {},
  overrides: {},
  editorOpen: {},
};

function taggerPathBase(p) {
  if (!p) return "(unknown)";
  const parts = String(p).replace(/[/\\]+$/, "").split(/[/\\]/);
  return parts[parts.length - 1] || p;
}

function taggerFmtTime(ts) {
  if (!ts) return "";
  try {
    const d = new Date(ts);
    if (Number.isNaN(d.getTime())) return String(ts);
    return d.toLocaleString();
  } catch {
    return String(ts);
  }
}

function taggerStatusPill(st) {
  switch (st) {
    case "identifying":
      return elPill("Identifying…", "accent");
    case "pending_review":
      return elPill("Pending Review", "warn");
    case "applied":
      return elPill("Applied", "ok");
    case "skipped":
      return elPill("Skipped");
    case "error":
      return elPill("Error", "error");
    default:
      return elPill(st || "unknown");
  }
}

function taggerConfClass(conf) {
  const n = Number(conf) || 0;
  if (n >= 90) return "conf-high";
  if (n >= 70) return "conf-mid";
  return "conf-low";
}

function taggerBaseTracksForItem(item, cand) {
  if (cand && Array.isArray(cand.tracks) && cand.tracks.length) {
    return cand.tracks.map((tm) => {
      const a = tm.after || {};
      const src = tm.sourcePath || a.path || (tm.before && tm.before.path) || "";
      return {
        path: src,
        filename: a.filename || (tm.before && tm.before.filename) || taggerPathBase(src),
        title: a.title || "",
        artist: a.artist || "",
        album: a.album || "",
        albumArtist: a.albumArtist || "",
        genre: a.genre || "",
        year: Number(a.year) || 0,
        track: Number(a.track) || 0,
        trackTotal: Number(a.trackTotal) || 0,
        disc: Number(a.disc) || 0,
        discTotal: Number(a.discTotal) || 0,
      };
    });
  }
  if (Array.isArray(item.currentTags) && item.currentTags.length) {
    return item.currentTags.map((t) => ({
      path: t.path || "",
      filename: t.filename || taggerPathBase(t.path || ""),
      title: t.title || "",
      artist: t.artist || "",
      album: t.album || "",
      albumArtist: t.albumArtist || "",
      genre: t.genre || "",
      year: Number(t.year) || 0,
      track: Number(t.track) || 0,
      trackTotal: Number(t.trackTotal) || 0,
      disc: Number(t.disc) || 0,
      discTotal: Number(t.discTotal) || 0,
    }));
  }
  return (item.files || []).map((f) => ({
    path: f,
    filename: taggerPathBase(f),
    title: "",
    artist: "",
    album: "",
    albumArtist: "",
    genre: "",
    year: 0,
    track: 0,
    trackTotal: 0,
    disc: 0,
    discTotal: 0,
  }));
}

async function renderTagger(gen) {
  const [stRes, qRes] = await Promise.all([
    taggerApi("status"),
    taggerApi("queue"),
  ]);
  if (gen !== pollGen) return;
  if (stRes.error) throw stRes.error;
  if (qRes.error) throw qRes.error;

  let status = stRes.status || {};
  const presets = Array.isArray(stRes.presets) ? stRes.presets : [];
  const libraries = Array.isArray(stRes.libraries) ? stRes.libraries : [];
  let queueItems = Array.isArray(qRes.items) ? qRes.items : [];
  let cfg = Object.assign(
    {
      enabled: false,
      autoApplyThreshold: 0.9,
      reviewAll: false,
      pathTemplate: "$albumartist/$album ($year)/$track - $title",
      singletonTemplate: "$artist/$title",
      fetchArt: true,
      useAcoustID: true,
      acoustIDKey: "",
      organizeFiles: true,
    },
    status.config || {}
  );

  const main = $("main");
  const backendCard = el("div", { className: "card" });
  const configCard = el("div", { className: "card" });
  const identifyCard = el("div", { className: "card" });
  const queueSection = el("div");
  main.replaceChildren(backendCard, configCard, identifyCard, queueSection);

  let identifyBtnRef = null;
  let previewDebounce = null;
  let previewSeq = 0;

  function scheduleTaggerPoll() {
    if (gen !== pollGen) return;
    if (pollTimer) {
      clearTimeout(pollTimer);
      pollTimer = null;
    }
    const needsInstallPoll = !!status.installing;
    const needsQueuePoll = queueItems.some((it) => it.status === "identifying");
    if (!needsInstallPoll && !needsQueuePoll) return;
    pollTimer = setTimeout(async () => {
      if (gen !== pollGen) return;
      try {
        if (needsInstallPoll) {
          const r = await taggerApi("status");
          if (gen !== pollGen) return;
          if (!r.error && r.status) {
            const wasInstalling = !!status.installing;
            status = r.status;
            renderBackendCard();
            updateIdentifyBtnState();
            if (wasInstalling && !status.installing) {
              if (status.installed) toast("Beets installed successfully.");
              else if (status.lastError) toast("Beets install failed: " + status.lastError, true);
            }
          }
        }
        if (needsQueuePoll) {
          const qr = await taggerApi("queue");
          if (gen !== pollGen) return;
          if (!qr.error && Array.isArray(qr.items)) {
            queueItems = qr.items;
            renderQueueSection();
          }
        }
      } catch {}
      scheduleTaggerPoll();
    }, 2000);
  }

  function updateIdentifyBtnState() {
    if (identifyBtnRef) {
      identifyBtnRef.disabled = !status.installed || libraries.length === 0;
    }
  }

  // ── 1. Beets Backend Card ───────────────────────────────────
  function renderBackendCard() {
    const pyPill = status.pythonAvailable
      ? elPill("Python 3: Available", "ok")
      : elPill("Python 3: Missing", "error");
    const fpPill = status.fpcalcAvailable
      ? elPill("fpcalc (AcoustID): Available", "ok")
      : elPill("fpcalc (AcoustID): Missing", "warn");
    const beetsPill = status.installing
      ? elPill("Beets: Installing…", "accent")
      : status.installed
      ? elPill(`Beets: ${status.beetsVersion || "Installed"}`, "ok")
      : elPill("Beets: Not installed");

    const actionWrap = el("div", { className: "row" });
    if (status.installing) {
      actionWrap.appendChild(
        el("button", { type: "button", disabled: true, style: { marginTop: "0" } }, "Installing…")
      );
    } else if (status.installed) {
      const unBtn = el(
        "button",
        {
          type: "button",
          className: "ghost danger",
          onclick: async () => {
            if (!confirm("Uninstall the managed Beets virtualenv? Your music files and settings will not be deleted.")) {
              return;
            }
            await withBusy(unBtn, async () => {
              const r = await taggerApi("uninstall", { method: "POST" });
              if (r.error) {
                toast(r.error.message || "Uninstall failed", true);
                return;
              }
              if (r.status) status = r.status;
              else status.installed = false;
              toast("Beets uninstalled.");
              renderBackendCard();
              updateIdentifyBtnState();
            });
          },
        },
        "Uninstall Beets"
      );
      actionWrap.appendChild(unBtn);
    } else {
      const inBtn = el(
        "button",
        {
          type: "button",
          disabled: !status.pythonAvailable,
          style: { marginTop: "0" },
          onclick: async () => {
            await withBusy(inBtn, async () => {
              const r = await taggerApi("install", { method: "POST" });
              if (r.error) {
                toast(r.error.message || "Install failed to start", true);
                return;
              }
              if (r.status) status = r.status;
              else status.installing = true;
              toast("Beets installation started…");
              renderBackendCard();
              updateIdentifyBtnState();
              scheduleTaggerPoll();
            });
          },
        },
        "Install Beets"
      );
      actionWrap.appendChild(inBtn);
    }

    const children = [
      el(
        "div",
        { className: "tagger-header" },
        el("h2", null, "Beets Backend"),
        actionWrap
      ),
      el("div", { className: "tagger-chips" }, pyPill, fpPill, beetsPill),
    ];

    if (status.venvPath) {
      children.push(
        el(
          "div",
          { className: "muted", style: { fontSize: "12px", marginTop: "8px" } },
          "Venv: ",
          el("code", null, status.venvPath)
        )
      );
    }
    if (status.lastError) {
      children.push(
        el("div", { className: "error", style: { marginTop: "8px", fontSize: "13px" } }, status.lastError)
      );
    }
    if (status.installing || status.installLog) {
      const logPre = el("pre", { className: "tagger-install-log" }, status.installLog || "Starting installation…");
      children.push(logPre);
      requestAnimationFrame(() => {
        if (logPre.isConnected) logPre.scrollTop = logPre.scrollHeight;
      });
    }

    backendCard.replaceChildren(...children);
  }

  // ── 2. Configuration & Path Template Card ───────────────────
  function renderConfigCard() {
    const mkToggle = (key, labelText) => {
      const cb = el("input", { type: "checkbox", checked: !!cfg[key] });
      cb.onchange = () => {
        cfg[key] = cb.checked;
        if (key === "reviewAll") {
          slider.disabled = cb.checked;
        }
      };
      return {
        input: cb,
        node: el("label", { className: "chk" }, cb, el("span", null, labelText)),
      };
    };

    const tEnabled = mkToggle("enabled", "Auto-tag new uploads");
    const tReviewAll = mkToggle("reviewAll", "Always hold for manual review");
    const tOrganize = mkToggle("organizeFiles", "Organize / rename files on apply");
    const tFetchArt = mkToggle("fetchArt", "Fetch & embed cover art");
    const tAcoustID = mkToggle("useAcoustID", "Use AcoustID fingerprinting");

    const initPct = Math.min(100, Math.max(50, Math.round((Number(cfg.autoApplyThreshold) || 0.9) * 100)));
    const sliderVal = el("span", { className: "tagger-slider-val" }, `${initPct}%`);
    const slider = el("input", {
      type: "range",
      min: "50",
      max: "100",
      step: "1",
      value: String(initPct),
      disabled: !!cfg.reviewAll,
      ariaLabel: "Auto-apply confidence threshold",
    });
    slider.oninput = () => {
      sliderVal.textContent = `${slider.value}%`;
      cfg.autoApplyThreshold = Number(slider.value) / 100;
    };

    const tplInput = el("input", {
      type: "text",
      value: cfg.pathTemplate || "",
      spellcheck: false,
      placeholder: "$albumartist/$album ($year)/$track - $title",
    });

    const previewBox = el("div", { className: "tagger-preview" }, el("span", { className: "muted" }, "Loading preview…"));

    const presetButtons = [];
    const syncPresetHighlight = () => {
      const cur = tplInput.value.trim();
      for (const { btn, tpl } of presetButtons) {
        btn.classList.toggle("active", cur === tpl);
      }
    };

    const runPreview = async (templateStr) => {
      const seq = ++previewSeq;
      const r = await taggerApi("previewPath", { method: "POST", body: { template: templateStr } });
      if (gen !== pollGen || seq !== previewSeq || !previewBox.isConnected) return;
      if (r.error) {
        previewBox.replaceChildren(el("span", { className: "error" }, r.error.message || "Preview failed"));
        return;
      }
      const samples = Array.isArray(r.samples) ? r.samples : [];
      if (!samples.length) {
        previewBox.replaceChildren(el("span", { className: "muted" }, "No preview samples returned."));
        return;
      }
      previewBox.replaceChildren(...samples.map((s) => el("div", { className: "tagger-preview-line" }, s)));
    };

    const schedulePreview = () => {
      clearTimeout(previewDebounce);
      previewDebounce = setTimeout(() => {
        if (gen !== pollGen) return;
        runPreview(tplInput.value);
      }, 250);
    };

    tplInput.oninput = () => {
      cfg.pathTemplate = tplInput.value;
      syncPresetHighlight();
      schedulePreview();
    };

    const presetsRow = el("div", { className: "tagger-presets" });
    for (const p of presets) {
      const b = el(
        "button",
        {
          type: "button",
          className: "tagger-preset-chip",
          title: p.description || p.template,
          onclick: () => {
            tplInput.value = p.template;
            cfg.pathTemplate = p.template;
            syncPresetHighlight();
            clearTimeout(previewDebounce);
            runPreview(p.template);
          },
        },
        p.name
      );
      presetButtons.push({ btn: b, tpl: p.template });
      presetsRow.appendChild(b);
    }
    syncPresetHighlight();

    const acoustKeyInput = el("input", {
      type: "password",
      autocomplete: "off",
      spellcheck: false,
      value: cfg.acoustIDKey || "",
      placeholder: "Optional — uses default key if blank",
    });
    acoustKeyInput.oninput = () => {
      cfg.acoustIDKey = acoustKeyInput.value.trim();
    };

    const saveBtn = el(
      "button",
      {
        type: "submit",
      },
      "Save Settings"
    );

    const form = el(
      "form",
      {
        onsubmit: async (e) => {
          e.preventDefault();
          const payload = {
            enabled: tEnabled.input.checked,
            reviewAll: tReviewAll.input.checked,
            organizeFiles: tOrganize.input.checked,
            fetchArt: tFetchArt.input.checked,
            useAcoustID: tAcoustID.input.checked,
            autoApplyThreshold: Number(slider.value) / 100,
            pathTemplate: tplInput.value.trim(),
            singletonTemplate: cfg.singletonTemplate || "$artist/$title",
            acoustIDKey: acoustKeyInput.value.trim(),
          };
          await withBusy(saveBtn, async () => {
            const r = await taggerApi("config", { method: "POST", body: payload });
            if (r.error) {
              toast(r.error.message || "Failed to save settings", true);
              return;
            }
            if (r.config) cfg = Object.assign(cfg, r.config);
            if (r.status) status = r.status;
            toast("Tagger settings saved.");
          });
        },
      },
      el("h2", { style: { marginTop: "0" } }, "Configuration & Path Template"),
      el(
        "div",
        { className: "tagger-toggles" },
        tEnabled.node,
        tReviewAll.node,
        tOrganize.node,
        tFetchArt.node,
        tAcoustID.node
      ),
      el(
        "div",
        { className: "tagger-slider-row" },
        el("span", { className: "muted", style: { fontSize: "13px" } }, "Auto-apply confidence threshold:"),
        slider,
        sliderVal
      ),
      el("label", null, "Path Template", tplInput),
      presets.length ? presetsRow : null,
      el("div", { className: "muted", style: { fontSize: "12px", marginTop: "6px" } }, "Live Path Preview"),
      previewBox,
      el("label", { style: { marginTop: "12px" } }, "AcoustID API Key (optional)", acoustKeyInput),
      saveBtn
    );

    configCard.replaceChildren(form);
    runPreview(tplInput.value);
  }

  // ── 3. Manual Identify Card ─────────────────────────────────
  function renderIdentifyCard() {
    const libSelect = el("select");
    if (!libraries.length) {
      libSelect.appendChild(el("option", { value: "" }, "No libraries configured"));
    } else {
      for (const lib of libraries) {
        libSelect.appendChild(
          el("option", { value: String(lib.id) }, `${lib.name} (${lib.path})`)
        );
      }
    }

    const dirInput = el("input", {
      type: "text",
      placeholder: "Optional relative subfolder (e.g. Artist/Album)",
      spellcheck: false,
    });

    const idBtn = el(
      "button",
      {
        type: "submit",
        disabled: !status.installed || libraries.length === 0,
      },
      "Identify Now"
    );
    identifyBtnRef = idBtn;

    const form = el(
      "form",
      {
        onsubmit: async (e) => {
          e.preventDefault();
          if (!status.installed) {
            toast("Install Beets first.", true);
            return;
          }
          const libId = Number(libSelect.value);
          if (!libId) {
            toast("Select a library.", true);
            return;
          }
          await withBusy(idBtn, async () => {
            const r = await taggerApi("identify", {
              method: "POST",
              body: { libraryId: libId, dir: dirInput.value.trim() },
            });
            if (r.error) {
              toast(r.error.message || "Identify failed", true);
              return;
            }
            toast("Folder queued for identification.");
            dirInput.value = "";
            await refreshQueue();
          });
        },
      },
      el("h2", { style: { marginTop: "0" } }, "Manual Identify"),
      el(
        "div",
        { className: "row" },
        el("div", { className: "grow" }, el("label", null, "Library", libSelect)),
        el("div", { className: "grow" }, el("label", null, "Subfolder (optional)", dirInput))
      ),
      idBtn
    );

    identifyCard.replaceChildren(form);
  }

  // ── 4. Visual Review Queue ──────────────────────────────────
  async function refreshQueue() {
    const qr = await taggerApi("queue");
    if (gen !== pollGen) return;
    if (qr.error) {
      toast(qr.error.message || "Failed to refresh queue", true);
      return;
    }
    queueItems = Array.isArray(qr.items) ? qr.items : [];
    renderQueueSection();
    scheduleTaggerPoll();
  }

  function renderDiffCell(beforeVal, afterVal) {
    const bStr = beforeVal === undefined || beforeVal === null || beforeVal === 0 ? "" : String(beforeVal);
    const aStr = afterVal === undefined || afterVal === null || afterVal === 0 ? "" : String(afterVal);
    if (bStr === aStr) {
      return el("td", { className: "wrap" }, aStr || "—");
    }
    const parts = [];
    if (bStr) {
      parts.push(el("span", { className: "diff-old" }, bStr));
      parts.push(el("span", { className: "diff-arrow" }, "→"));
    }
    parts.push(el("span", { className: "diff-new" }, aStr || "—"));
    return el("td", { className: "wrap diff-changed" }, ...parts);
  }

  function renderQueueItemCard(item) {
    const card = el("div", { className: "card" });
    const cands = Array.isArray(item.candidates) ? item.candidates : [];

    // Resolve selected candidate for this item
    let selCandId = taggerState.selectedCand[item.id];
    if (cands.length) {
      if (!selCandId || !cands.some((c) => c.id === selCandId)) {
        selCandId =
          (item.selectedCandidateId && cands.some((c) => c.id === item.selectedCandidateId)
            ? item.selectedCandidateId
            : cands[0].id);
        taggerState.selectedCand[item.id] = selCandId;
      }
    } else {
      selCandId = "";
    }
    const selectedCand = cands.find((c) => c.id === selCandId) || null;

    const trackCount =
      (selectedCand && selectedCand.tracks && selectedCand.tracks.length) ||
      (item.files && item.files.length) ||
      (item.currentTags && item.currentTags.length) ||
      0;

    // Header
    const head = el(
      "div",
      { className: "tagger-item-head" },
      el(
        "div",
        null,
        el("div", { className: "tagger-item-title", title: item.sourceDir || "" }, taggerPathBase(item.sourceDir)),
        el(
          "div",
          { className: "tagger-item-meta" },
          el("span", null, `${trackCount} track${trackCount === 1 ? "" : "s"}`),
          item.sourceDir ? el("code", null, item.sourceDir) : null,
          item.updatedAt || item.createdAt ? el("span", null, taggerFmtTime(item.updatedAt || item.createdAt)) : null
        )
      ),
      el("div", { className: "row" }, taggerStatusPill(item.status))
    );

    const bodyNodes = [head];

    if (item.error) {
      bodyNodes.push(
        el("div", { className: "error", style: { marginBottom: "10px", fontSize: "13px" } }, item.error)
      );
    }

    if (item.status === "applied" && Array.isArray(item.appliedPaths) && item.appliedPaths.length) {
      bodyNodes.push(
        el(
          "div",
          { className: "muted", style: { fontSize: "12px", marginBottom: "10px" } },
          `Applied to ${item.appliedPaths.length} file(s).`
        )
      );
    }

    // Candidate selector strip
    if (cands.length) {
      const strip = el("div", { className: "tagger-candidates" });
      for (const c of cands) {
        const isSel = c.id === selCandId;
        const safeUrl = safeHttpUrl(c.coverUrl);
        let artNode;
        if (safeUrl) {
          const img = el("img", {
            className: "tagger-cover",
            src: safeUrl,
            alt: c.album || "Cover art",
            loading: "lazy",
          });
          img.onerror = () => {
            const ph = el("div", { className: "tagger-cover-ph", ariaHidden: "true" }, "♪");
            img.replaceWith(ph);
          };
          artNode = img;
        } else {
          artNode = el("div", { className: "tagger-cover-ph", ariaHidden: "true" }, "♪");
        }

        const confPct = Math.round(Number(c.confidence) || 0);
        const pills = [elPill(`${confPct}%`, taggerConfClass(confPct))];
        if (c.year) pills.push(elPill(String(c.year)));
        if (c.country) pills.push(elPill(c.country));
        if (c.media) pills.push(elPill(c.media));
        if (c.dataSource) pills.push(elPill(c.dataSource, "accent"));
        if (c.trackCount) pills.push(elPill(`${c.trackCount} trk`));

        const candBtn = el(
          "button",
          {
            type: "button",
            className: isSel ? "tagger-cand selected" : "tagger-cand",
            onclick: () => {
              if (taggerState.selectedCand[item.id] === c.id) return;
              taggerState.selectedCand[item.id] = c.id;
              delete taggerState.overrides[item.id];
              renderQueueSection();
            },
          },
          artNode,
          el(
            "div",
            { className: "tagger-cand-body" },
            el("div", { className: "tagger-cand-album", title: c.album || "" }, c.album || "(Unknown Album)"),
            el("div", { className: "tagger-cand-artist", title: c.artist || "" }, c.artist || "(Unknown Artist)"),
            el("div", { className: "tagger-cand-pills" }, ...pills)
          )
        );
        strip.appendChild(candBtn);
      }
      bodyNodes.push(strip);
    } else if (item.status === "pending_review") {
      bodyNodes.push(
        el(
          "div",
          { className: "muted", style: { fontSize: "13px", marginBottom: "10px" } },
          "No MusicBrainz match found — you can edit tags manually below and apply, or skip."
        )
      );
    }

    // Track-by-Track Before -> After Diff Table
    const activeOverrides = taggerState.overrides[item.id];
    const diffRows = [];
    if (selectedCand && Array.isArray(selectedCand.tracks) && selectedCand.tracks.length) {
      selectedCand.tracks.forEach((tm, idx) => {
        const b = tm.before || {};
        const a = (activeOverrides && activeOverrides[idx]) || tm.after || {};
        const dest = tm.destPath || tm.sourcePath || a.path || "";
        diffRows.push(
          el(
            "tr",
            null,
            renderDiffCell(b.track || "", a.track || ""),
            renderDiffCell(b.title || b.filename || "", a.title || ""),
            renderDiffCell(b.artist || "", a.artist || ""),
            renderDiffCell(b.album || "", a.album || ""),
            renderDiffCell(b.year || "", a.year || ""),
            el("td", { className: "diff-dest" }, dest || "—")
          )
        );
      });
    } else {
      const baseTracks = taggerBaseTracksForItem(item, null);
      baseTracks.forEach((b, idx) => {
        const a = (activeOverrides && activeOverrides[idx]) || b;
        diffRows.push(
          el(
            "tr",
            null,
            renderDiffCell(b.track || "", a.track || ""),
            renderDiffCell(b.title || b.filename || "", a.title || ""),
            renderDiffCell(b.artist || "", a.artist || ""),
            renderDiffCell(b.album || "", a.album || ""),
            renderDiffCell(b.year || "", a.year || ""),
            el("td", { className: "diff-dest" }, b.path || b.filename || "—")
          )
        );
      });
    }

    if (diffRows.length) {
      const diffTable = el(
        "div",
        { className: "table-wrap" },
        el(
          "table",
          { className: "tagger-diff-table" },
          el(
            "thead",
            null,
            el(
              "tr",
              null,
              el("th", { scope: "col" }, "Track #"),
              el("th", { scope: "col" }, "Title"),
              el("th", { scope: "col" }, "Artist"),
              el("th", { scope: "col" }, "Album"),
              el("th", { scope: "col" }, "Year"),
              el("th", { scope: "col" }, "Destination Path")
            )
          ),
          el("tbody", null, ...diffRows)
        )
      );
      bodyNodes.push(diffTable);
    }

    // Inline Manual Override Editor (collapsible)
    const isEditorOpen = !!taggerState.editorOpen[item.id];
    const editorToggleBtn = el(
      "button",
      {
        type: "button",
        className: "ghost",
        style: { marginTop: "10px" },
        onclick: () => {
          taggerState.editorOpen[item.id] = !taggerState.editorOpen[item.id];
          if (taggerState.editorOpen[item.id] && !taggerState.overrides[item.id]) {
            taggerState.overrides[item.id] = taggerBaseTracksForItem(item, selectedCand);
          }
          renderQueueSection();
        },
      },
      isEditorOpen ? "Hide manual tag editor" : "Edit tags manually"
    );
    bodyNodes.push(editorToggleBtn);

    if (isEditorOpen) {
      if (!taggerState.overrides[item.id]) {
        taggerState.overrides[item.id] = taggerBaseTracksForItem(item, selectedCand);
      }
      const ovList = taggerState.overrides[item.id];
      const edRows = ovList.map((t) => {
        const mkIn = (field, isNum) => {
          const inp = el("input", {
            type: isNum ? "number" : "text",
            className: isNum ? "num-in" : "",
            value: isNum ? (t[field] ? String(t[field]) : "") : t[field] || "",
          });
          inp.oninput = () => {
            t[field] = isNum ? parseInt(inp.value, 10) || 0 : inp.value;
          };
          return el("td", null, inp);
        };
        return el(
          "tr",
          null,
          mkIn("track", true),
          mkIn("title", false),
          mkIn("artist", false),
          mkIn("album", false),
          mkIn("albumArtist", false),
          mkIn("year", true),
          mkIn("genre", false)
        );
      });

      const editorBox = el(
        "div",
        { className: "tagger-override-box" },
        el(
          "div",
          { className: "table-wrap" },
          el(
            "table",
            { className: "tagger-override-table" },
            el(
              "thead",
              null,
              el(
                "tr",
                null,
                el("th", { scope: "col" }, "Track #"),
                el("th", { scope: "col" }, "Title"),
                el("th", { scope: "col" }, "Artist"),
                el("th", { scope: "col" }, "Album"),
                el("th", { scope: "col" }, "Album Artist"),
                el("th", { scope: "col" }, "Year"),
                el("th", { scope: "col" }, "Genre")
              )
            ),
            el("tbody", null, ...edRows)
          )
        )
      );
      bodyNodes.push(editorBox);
    }

    // Action bar
    const actions = el("div", { className: "tagger-actions" });
    if (item.status !== "identifying") {
      const applyBtn = el(
        "button",
        {
          type: "button",
          disabled: !status.installed,
          onclick: async () => {
            await withBusy(applyBtn, async () => {
              const payload = {
                queueId: item.id,
                candidateId: selCandId || "",
                organizeFiles: !!cfg.organizeFiles,
                fetchArt: !!cfg.fetchArt,
                pathTemplate: cfg.pathTemplate || "",
              };
              if (taggerState.overrides[item.id] && taggerState.overrides[item.id].length) {
                payload.overrides = taggerState.overrides[item.id];
              }
              const r = await taggerApi("apply", { method: "POST", body: payload });
              if (r.error) {
                toast(r.error.message || "Apply failed", true);
                return;
              }
              delete taggerState.overrides[item.id];
              delete taggerState.editorOpen[item.id];
              toast("Tags applied.");
              await refreshQueue();
            });
          },
        },
        cfg.organizeFiles ? "Apply & Organize" : "Apply Tags"
      );
      actions.appendChild(applyBtn);

      if (item.status !== "skipped" && item.status !== "applied") {
        const skipBtn = el(
          "button",
          {
            type: "button",
            className: "ghost",
            onclick: async () => {
              await withBusy(skipBtn, async () => {
                const r = await taggerApi("skip", { method: "POST", body: { id: item.id } });
                if (r.error) {
                  toast(r.error.message || "Skip failed", true);
                  return;
                }
                toast("Item skipped (kept as-is).");
                await refreshQueue();
              });
            },
          },
          "Skip (Keep As-Is)"
        );
        actions.appendChild(skipBtn);
      }
    }

    const delBtn = el(
      "button",
      {
        type: "button",
        className: "ghost danger",
        onclick: async () => {
          await withBusy(delBtn, async () => {
            const r = await taggerApi("delete", { method: "POST", body: { id: item.id } });
            if (r.error) {
              toast(r.error.message || "Remove failed", true);
              return;
            }
            delete taggerState.selectedCand[item.id];
            delete taggerState.overrides[item.id];
            delete taggerState.editorOpen[item.id];
            toast("Removed from queue.");
            await refreshQueue();
          });
        },
      },
      "Remove from Queue"
    );
    actions.appendChild(delBtn);
    bodyNodes.push(actions);

    card.replaceChildren(...bodyNodes);
    return card;
  }

  function renderQueueSection() {
    const filters = [
      { id: "all", label: "All", match: () => true },
      { id: "pending_review", label: "Pending Review", match: (it) => it.status === "pending_review" || it.status === "identifying" },
      { id: "applied", label: "Applied", match: (it) => it.status === "applied" },
      { id: "skipped", label: "Skipped", match: (it) => it.status === "skipped" },
      { id: "error", label: "Errors", match: (it) => it.status === "error" },
    ];

    const filterBar = el("div", { className: "tagger-filter-bar" });
    for (const f of filters) {
      const count = queueItems.filter(f.match).length;
      const btn = el(
        "button",
        {
          type: "button",
          className: taggerState.filter === f.id ? "tagger-filter-btn active" : "tagger-filter-btn",
          onclick: () => {
            taggerState.filter = f.id;
            renderQueueSection();
          },
        },
        `${f.label} (${count})`
      );
      filterBar.appendChild(btn);
    }

    const refreshBtn = el(
      "button",
      {
        type: "button",
        className: "ghost",
        style: { marginLeft: "auto" },
        onclick: () => withBusy(refreshBtn, refreshQueue),
      },
      "Refresh"
    );
    filterBar.appendChild(refreshBtn);

    const activeFilter = filters.find((f) => f.id === taggerState.filter) || filters[0];
    const filtered = queueItems.filter(activeFilter.match);

    const nodes = [el("h2", null, "Review Queue"), filterBar];
    if (!filtered.length) {
      nodes.push(
        el(
          "div",
          { className: "card muted" },
          queueItems.length
            ? "No queue items match this filter."
            : "Review queue is empty. Upload music or use Manual Identify above."
        )
      );
    } else {
      for (const item of filtered) {
        nodes.push(renderQueueItemCard(item));
      }
    }

    queueSection.replaceChildren(...nodes);
  }

  renderBackendCard();
  renderConfigCard();
  renderIdentifyCard();
  renderQueueSection();
  scheduleTaggerPoll();
}

boot();
