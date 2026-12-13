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

function apiUpload(file, onProgress) {
  const auth = CRED.key ? { apiKey: CRED.key } : { u: CRED.user, p: CRED.pass };
  return new Promise((resolve, reject) => {
    const fd = new FormData();
    for (const [k, v] of Object.entries({ v: "1.16.1", c: "onzoku-admin", f: "json", ...auth })) {
      if (v !== undefined && v !== null && v !== "") fd.append(k, v);
    }
    fd.append("file", file);
    const xhr = new XMLHttpRequest();
    xhr.open("POST", "/rest/upload.view");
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
    xhr.send(fd);
  });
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
      .join("") || `<tr><td colspan="5" class="muted">None yet — a user's first upload creates theirs.</td></tr>`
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
  const rows = await fetchUploadLibs();
  if (gen !== pollGen) return;
  document.querySelector("#main").innerHTML = `
    <div class="card">
      <p class="muted">Files are uploaded to your own <b>private upload library</b> (created on first upload, invisible to other users until shared using the visibility buttons below or from the Users tab) and ingested immediately — parsed, tagged, and searchable. Per-file cap: <code>ONZOKU_UPLOAD_MAX_MB</code> (default 500 MB). Never overwrites: duplicates become <code>name (1).ext</code>. Archives (<code>.zip .tar .tgz .tbz2</code>) unpack into the same target with their folder structure preserved — audio is ingested per file, art and <code>.lrc</code> sidecars are kept, everything else is reported skipped — and are deleted only on full success. Unpacked-size cap: <code>ONZOKU_UPLOAD_MAX_UNPACKED_MB</code> (default 4096 MB).</p>
      <form id="up-form">
        <label>Files <input id="up-files" type="file" multiple accept=".flac,.mp3,.ogg,.opus,.m4a,.aac,.wav,.aiff,.ape,.wv,.dsf,.zip,.tar,.tgz,.tbz2,audio/*"></label>
        <button id="up-btn" type="submit">Upload</button>
      </form>
      <div id="up-status"></div>
    </div>
    <h2>${ADMIN ? "Per-user upload libraries" : "Your upload library"}</h2>
    <div class="card"><div class="table-wrap"><table><thead><tr><th scope="col">Name</th><th scope="col">Owner</th><th scope="col">Path</th><th scope="col">Songs</th><th scope="col">Actions</th></tr></thead><tbody id="uplib-tbody">${uploadLibRowsHtml(rows)}</tbody></table></div></div>`;
  bindUploadLibButtons($("uplib-tbody"));
  $("up-form").onsubmit = async (e) => {
    e.preventDefault();
    const files = [...$("up-files").files];
    if (!files.length) { toast("Pick at least one audio file.", true); return; }
    $("up-btn").disabled = true;
    $("up-status").innerHTML = files
      .map((f, i) => `<div class="card" id="up-row-${i}"><b>${esc(f.name)}</b> <span class="muted">${bytes(f.size)}</span> — <span class="pill accent" id="up-state-${i}">queued</span></div>`)
      .join("");
    let ok = 0;
    for (let i = 0; i < files.length; i++) {
      const row = $("up-row-" + i), state = $("up-state-" + i);
      try {
        const up = await apiUpload(files[i], (loaded, total) => {
          if (state && state.isConnected) {
            state.textContent = loaded === -1
              ? "ingesting…"
              : total ? `uploading ${Math.round((100 * loaded) / total)}%` : "uploading…";
          }
        });
        ok++;
        if (state && state.isConnected) {
          state.textContent = "done";
          state.className = "pill";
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
          row.innerHTML +=
            entries
              .map((e) => `<div class="muted wrap">track <code>${esc(e.id)}</code> — ${bitsFor(e) || "no id3 tags"}</div>`)
              .join("") +
            (skipped.length
              ? `<div class="table-wrap"><table><thead><tr><th scope="col">skipped</th><th scope="col">reason</th></tr></thead><tbody>${skipped
                  .map((s) => `<tr><td class="wrap"><code>${esc(s.name)}</code></td><td class="muted wrap">${esc(s.reason || "")}</td></tr>`)
                  .join("")}</tbody></table></div>`
              : "");
        }
      } catch (e) {
        if (state && state.isConnected) {
          state.textContent = "failed";
          state.className = "pill warn";
        }
        if (row && row.isConnected) {
          row.innerHTML += `<div class="error wrap">${esc(e.message || e)}</div>`;
        }
      }
    }
    toast(`Uploaded ${ok}/${files.length} file(s).`, ok < files.length);
    if ($("up-btn")) $("up-btn").disabled = false;
    if ($("up-files")) $("up-files").value = "";
    if (ok > 0) await refreshUploadLibs();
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

boot();
