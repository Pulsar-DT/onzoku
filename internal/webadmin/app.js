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
  const url = path + "?" +
    enc({ v: "1.16.1", c: "onzoku-admin", f: "json", ...auth, ...params });
  const res = await fetch(url);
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

async function boot() {
  const res = await fetch("/rest/getOpenSubsonicExtensions.view?" + enc({ v: "1.16.1", c: "onzoku-admin", f: "json" }));
  const body = await res.json().catch(() => null);
  const exts = body?.["subsonic-response"]?.openSubsonicExtensions || [];
  const onzoku = exts.find((e) => e.name === "onzoku");
  if (onzoku?.serverVersion) {
    $("version-chip").textContent = onzoku.serverVersion;
    $("version-chip").hidden = false;
  }
  if (CRED.key || CRED.user) {
    const p = await api("ping");
    if (!p.error) {
      ADMIN = (await api("getUsers")).error == null;
      return enterApp();
    }
  }
  enterLogin();
}

function enterLogin() {
  $("main").hidden = true;
  $("tabs").hidden = true;
  $("login").hidden = false;
}

function enterApp() {
  for (const a of document.querySelectorAll("#tabs a"))
    a.hidden = a.hasAttribute("data-admin") && !ADMIN;
  $("login").hidden = true;
  $("tabs").hidden = false;
  $("main").hidden = false;
  if (!location.hash) location.hash = ADMIN ? "#/overview" : "#/upload";
  route();
}

$("login-btn").onclick = async () => {
  const user = $("login-user").value.trim();
  const pass = $("login-pass").value;
  const key = $("login-key").value.trim();
  const errEl = $("login-err");
  errEl.hidden = true;
  sessionStorage.clear();
  if (key) {
    CRED.key = key;
    sessionStorage.setItem("onzoku-k", key);
  } else if (user) {
    CRED.user = user;
    CRED.pass = pass;
    sessionStorage.setItem("onzoku-u", user);
    sessionStorage.setItem("onzoku-p", pass);
  } else {
    errEl.hidden = false;
    errEl.textContent = "Enter a username or an API key.";
    return;
  }
  const p = await api("ping");
  if (p.error?.code === 40 || p.error?.code === 44) {
    errEl.hidden = false;
    errEl.textContent = "Wrong credentials.";
  } else if (p.error) {
    errEl.hidden = false;
    errEl.textContent = p.error.message || "Sign-in failed.";
  } else {
    ADMIN = (await api("getUsers")).error == null;
    enterApp();
  }
};

$("exit").onclick = () => {
  sessionStorage.clear();
  CRED.user = CRED.pass = CRED.key = "";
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
  upload: renderUpload,
  lyrics: renderLyrics,
  integrations: renderIntegrations,
  users: renderUsers,
  keys: renderKeys,
  logs: renderLogs,
};

function route() {
  const name = (location.hash.replace(/^#\//, "") || "overview").split("?")[0];
  for (const a of document.querySelectorAll("#tabs a"))
    a.classList.toggle("active", a.dataset.route === name);
  stopPolling();
  const guard = document.querySelector(`#tabs a[data-route="${name}"]`);
  if (guard && guard.hasAttribute("data-admin") && !ADMIN) {
    $("main").innerHTML = `<div class="card muted">Admin only — sign in with an admin account to open this tab.</div>`;
    return;
  }
  const fn = routes[name] || renderOverview;
  $("main").innerHTML = `<div class="card muted">Loading…</div>`;
  fn().then(renderPoll).catch((e) => {
    const msg = e instanceof Error ? e.message
      : (e && typeof e === "object") ? (e.message || `error ${e.code ?? "unknown"}`)
      : String(e);
    $("main").innerHTML = `<div class="card error">${esc(msg)}</div>`;
  });
}

let pollTimer = null;
function stopPolling() {
  if (pollTimer) { clearInterval(pollTimer); pollTimer = null; }
}
function renderPoll(err) {
  stopPolling();
  if (err) return;
  if (location.hash.includes("/scan") || location.hash.includes("/logs")) {
    pollTimer = setInterval(route, 2000);
  }
}
window.addEventListener("hashchange", route);
window.addEventListener("beforeunload", stopPolling);

async function renderOverview() {
  const [sv, lib] = await Promise.all([api("onzoku/server"), api("onzoku/library", { action: "list" })]);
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
    <div class="card"><table><tr><th>Name</th><th>Owner</th><th>Path</th><th>Songs</th><th>Albums</th><th>Last scan</th></tr>${libRows || `<tr><td colspan="6" class="muted">No libraries registered.</td></tr>`}</table></div>`;
}

let scanPoll = null;
async function renderScan() {
  const r = await api("onzoku/scan", { action: "status" });
  if (r.error) throw r.error;
  const s = r.onzokuScan;
  const libs = s.onzokuLibraryScan || [];
  const rows = libs
    .map((l) => {
      const stateCls = l.state === "scanning" ? "accent" : l.state === "paused" ? "warn" : "";
      const btns =
        (l.state !== "scanning" ? `<button class="ghost" data-scan="trigger" data-lib="${l.libraryId}">Trigger</button>` : "") +
        (l.state === "scanning" ? `<button class="ghost" data-scan="pause" data-lib="${l.libraryId}">Pause</button>` : "") +
        `<button class="ghost" data-scan="force" data-lib="${l.libraryId}">Force</button>`;
      const progress =
        l.state === "scanning" || l.state === "paused"
          ? ` ${l.processed || 0}/${l.total || 0}${l.phase ? ` (${esc(l.phase)})` : ""}`
          : "";
      const errs = (l.errors || []).map((e) => `<div class="error wrap">${esc(e)}</div>`).join("");
      return `<tr><td>${esc(l.name)}</td><td class="wrap"><code>${esc(l.path)}</code></td><td>${pill(l.state, stateCls)}</td><td>${progress}${errs ? `<span class="wrap">${errs}</span>` : ""}</td><td>${l.lastScan || "never"}</td><td class="wrap">${btns}</td></tr>`;
    })
    .join("");
  const state = s.scanning
    ? pill("scanning", "accent")
    : s.paused
    ? pill("paused", "warn")
    : pill("idle");
  document.querySelector("#main").innerHTML = `
    <div class="card">Aggregate: ${state}${s.scanning || s.paused ? ` <span class="muted">${s.processed || 0}/${s.total || 0}</span>` : ""}</div>
    <div class="card"><table><tr><th>Library</th><th>Path</th><th>State</th><th>Progress</th><th>Last scan</th><th></th></tr>${rows || `<tr><td colspan="6" class="muted">No libraries registered.</td></tr>`}</table></div>`;
  for (const b of document.querySelectorAll("[data-scan]"))
    b.onclick = async () => {
      b.disabled = true;
      const r = await api("onzoku/scan", { action: b.dataset.scan, libraryId: b.dataset.lib });
      if (r.error) {
        toast(r.error.message || b.dataset.scan + " failed", true);
        b.disabled = false;
      } else {
        toast(b.dataset.scan + " ok");
        route();
      }
    };
}

function apiUpload(file, onProgress) {
  const auth = CRED.key ? { apiKey: CRED.key } : { u: CRED.user, p: CRED.pass };
  const url = "/rest/upload.view?" + enc({ v: "1.16.1", c: "onzoku-admin", f: "json", ...auth });
  return new Promise((resolve, reject) => {
    const fd = new FormData();
    fd.append("file", file);
    const xhr = new XMLHttpRequest();
    xhr.open("POST", url);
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

async function renderUpload() {
  let rows = [];
  if (ADMIN) {
    const lib = await api("onzoku/library", { action: "list" });
    if (lib.error) throw lib.error;
    rows = (lib.onzokuLibraries?.onzokuLibrary || []).filter((l) => l.owner);
  } else {
    const r = await api("onzoku/uploadLibrary");
    if (r.error) throw r.error;
    rows = r.onzokuUploadLibrary ? [r.onzokuUploadLibrary] : [];
  }
  const ownedRows = rows
    .map((l) => `<tr><td>${esc(l.name)}</td><td>${esc(l.owner)}</td><td class="wrap"><code>${esc(l.path)}</code></td><td>${l.songs || 0}</td><td class="wrap"><button class="ghost" data-uplib="scan" data-lib="${l.id}">Scan</button> <button class="ghost" data-uplib="share" data-lib="${l.id}">Visible to all</button> <button class="ghost" data-uplib="private" data-lib="${l.id}">Private</button>${ADMIN ? ` <button class="ghost" data-uplib="remove" data-lib="${l.id}">Remove</button>` : ""}</td></tr>`)
    .join("");
  document.querySelector("#main").innerHTML = `
    <div class="card">
      <p class="muted">Files are uploaded to your own <b>private upload library</b> (created on first upload, invisible to other users until shared from the Users tab) and ingested immediately — parsed, tagged, and searchable. Per-file cap: <code>ONZOKU_UPLOAD_MAX_MB</code> (default 500 MB). Never overwrites: duplicates become <code>name (1).ext</code>. Archives (<code>.zip .tar .tgz .tbz2</code>) unpack into the same target with their folder structure preserved — audio is ingested per file, art and <code>.lrc</code> sidecars are kept, everything else is reported skipped — and are deleted only on full success. Unpacked-size cap: <code>ONZOKU_UPLOAD_MAX_UNPACKED_MB</code> (default 4096 MB).</p>
      <label>Files <input id="up-files" type="file" multiple accept=".flac,.mp3,.ogg,.opus,.m4a,.aac,.wav,.aiff,.ape,.wv,.dsf,.zip,.tar,.tgz,.tbz2,.txz,audio/*"></label>
      <button id="up-btn">Upload</button>
      <div id="up-status"></div>
    </div>
    <h2>${ADMIN ? "Per-user upload libraries" : "Your upload library"}</h2>
    <div class="card"><table><tr><th>Name</th><th>Owner</th><th>Path</th><th>Songs</th><th></th></tr>${ownedRows || `<tr><td colspan="5" class="muted">None yet — a user's first upload creates theirs.</td></tr>`}</table></div>`;
  for (const b of document.querySelectorAll("[data-uplib]"))
    b.onclick = async () => {
      b.disabled = true;
      const a = b.dataset.uplib;
      const r = a === "scan"
        ? await api("onzoku/scan", { action: "force", libraryId: b.dataset.lib })
        : a === "remove"
          ? await api("onzoku/library", { action: "remove", id: b.dataset.lib })
          : ADMIN
            ? await api("onzoku/library", { action: a === "share" ? "share" : "unshare", id: b.dataset.lib })
            : await api("onzoku/uploadLibrary", { action: a === "share" ? "share" : "unshare" });
      if (r.error) {
        toast(r.error.message || (a + " failed"), true);
        b.disabled = false;
      } else {
        toast(a === "scan" ? "scan started"
          : a === "remove" ? "library removed"
          : a === "share" ? "visible to all users"
          : "private — owner only");
        route();
      }
    };
  $("up-btn").onclick = async () => {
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
          state.textContent = loaded === -1
            ? "ingesting…"
            : total ? `uploading ${Math.round((100 * loaded) / total)}%` : "uploading…";
        });
        ok++;
        state.textContent = "done";
        state.className = "pill";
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
            ? `<table><tr><th>skipped</th><th>reason</th></tr>${skipped
                .map((s) => `<tr><td class="wrap"><code>${esc(s.name)}</code></td><td class="muted wrap">${esc(s.reason || "")}</td></tr>`)
                .join("")}</table>`
            : "");
      } catch (e) {
        state.textContent = "failed";
        state.className = "pill warn";
        row.innerHTML += `<div class="error wrap">${esc(e.message || e)}</div>`;
      }
    }
    toast(`Uploaded ${ok}/${files.length} file(s).`, ok < files.length);
    $("up-btn").disabled = false;
    $("up-files").value = "";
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

async function renderIntegrations() {
  const [us, r] = await Promise.all([
    ADMIN ? ensureUsers() : Promise.resolve(null),
    api("onzoku/integrations"),
  ]);
  if (r.error) throw r.error;
  const ai = r.integrations?.artistInfo;
  const abi = r.integrations?.albumInfo;
  const lb = r.integrations?.listenBrainz || { linked: false };
  const lbs = r.integrations?.listenBrainzSync;
  const am = r.integrations?.audioMuse || { linked: false };
  const userOpts =
    `<option value="">current user</option>` +
    (us || []).map((u) => `<option value="${esc(u.username)}">${esc(u.username)}</option>`).join("");
  document.querySelector("#main").innerHTML = `
    <div class="card">
      <p class="muted">Scrobbling &amp; metadata via MusicBrainz, Cover Art Archive, and ListenBrainz. ListenBrainz takes a per-user token from <a href="https://listenbrainz.org/manager/token" target="_blank" rel="noopener">listenbrainz.org/manager/token</a>.</p>
      <label>User <select id="it-user">${userOpts}</select></label>
      <table>
        <tr><th>Service</th><th>Status</th><th></th></tr>
        <tr>
          <td>ListenBrainz</td>
          <td>${linkStatus(lb)}${lb.linked && lbs?.linked ? syncPill(lbs) : ""}</td>
          <td class="wrap">${lb.linked
            ? `<button class="ghost" id="lb-unlink">Unlink</button> <button id="lb-sync">Sync loved tracks</button>`
            : `<label>Token <input id="lb-token" type="password" autocomplete="off" spellcheck="false"></label> <button id="lb-link">Link</button>`}</td>
        </tr>
        <tr>
          <td>Artist info (MusicBrainz)</td>
          <td>${ai?.enabled ? artistInfoPill(ai) : pill("disabled")}</td>
          <td class="wrap">${ai?.enabled && ADMIN ? `<button id="ai-sync">Enrich artists</button>` : (ai?.enabled ? `<span class="muted">library-wide (admin)</span>` : "")}</td>
        </tr>
        <tr>
          <td>Album info (MusicBrainz)</td>
          <td>${abi?.enabled ? albumInfoPill(abi) : pill("disabled")}</td>
          <td class="wrap">${abi?.enabled && ADMIN ? `<button id="abi-sync">Enrich albums</button>` : (abi?.enabled ? `<span class="muted">library-wide (admin)</span>` : "")}</td>
        </tr>
      </table>
    </div>
    <div class="card">
      <h2>AudioMuse</h2>
      <p class="muted">Sonic similarity (server-level link — one endpoint for the whole server; also usable via <code>ONZOKU_AUDIOMUSE_URL</code> / <code>ONZOKU_AUDIOMUSE_API_TOKEN</code>). While linked, <code>getSonicSimilarTracks</code> + <code>findSonicPath</code> are live and track moods are enriched from AudioMuse.</p>
      <table>
        <tr><th>Service</th><th>Status</th><th></th></tr>
        <tr>
          <td>AudioMuse</td>
          <td>${linkStatus(am)}</td>
          <td class="wrap">${!ADMIN
            ? `<span class="muted">server-level (admin)</span>`
            : am.linked
              ? `<button class="ghost" id="am-unlink">Unlink</button>`
              : `<label>URL <input id="am-url" type="url" placeholder="http://media-server:8000"></label>
                 <label>Token <input id="am-token" type="password" autocomplete="off" spellcheck="false"></label>
                 <button id="am-link">Link</button>`}</td>
        </tr>
      </table>
    </div>`;
  const userParam = () => $("it-user").value || undefined;
  const bind = (id, fn) => { const el = $(id); if (el) el.onclick = fn; };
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
  bind("lb-link", async () => {
    const token = $("lb-token").value.trim();
    if (!token) { toast("Paste a ListenBrainz token.", true); return; }
    const r = await api("onzoku/integrations/listenBrainz/link", { user: userParam(), token });
    if (r.error) { toast(r.error.message || "token rejected", true); return; }
    toast("ListenBrainz linked as " + (r.listenBrainzLink?.username || "?"));
    route();
  });
  bind("lb-unlink", async () => {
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
  bind("am-link", async () => {
    const url = $("am-url").value.trim();
    if (!url) { toast("Paste the AudioMuse URL.", true); return; }
    const r = await api("onzoku/integrations/audiomuse/link", { url, apiToken: $("am-token").value.trim() || undefined });
    if (r.error) { toast(r.error.message || "AudioMuse link failed (endpoint reachable?)", true); return; }
    toast("AudioMuse linked.");
    route();
  });
  bind("am-unlink", async () => {
    const r = await api("onzoku/integrations/audiomuse/unlink");
    if (r.error) { toast(r.error.message || "unlink failed", true); return; }
    toast("AudioMuse unlinked.");
    route();
  });
}

async function renderUsers() {
  const [us, lib] = await Promise.all([ensureUsers(), api("onzoku/library", { action: "list" })]);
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
      return `<tr><td>${esc(u.username)}</td><td>${esc(u.email || "")}</td><td class="wrap"><div class="roles">${roleBoxes}</div></td><td>${u.lastLoggedIn ? new Date(u.lastLoggedIn).toLocaleString() : "never"}</td><td class="wrap"><div class="libs">${libBoxes}</div></td><td class="wrap"><button class="ghost" data-saveuser="${i}">Save</button></td></tr>`;
    })
    .join("");
  document.querySelector("#main").innerHTML = `
    <div class="card"><table><tr><th>User</th><th>Email</th><th>Roles</th><th>Last login</th><th>Libraries</th><th></th></tr>${rows}</table></div>
    <h2>New user</h2>
    <div class="card">
      <div class="row grow">
        <div class="grow"><label>Username</label><input id="nu-user" type="text" autocomplete="off"></div>
        <div class="grow"><label>Password</label><input id="nu-pass" type="password" autocomplete="new-password"></div>
        <div class="grow"><label>Email (optional)</label><input id="nu-email" type="email" autocomplete="off"></div>
      </div>
      <button id="nu-create">Create user</button>
      <p class="muted" style="margin-top:10px">Grants stream + settings roles and access to every <em>shared</em> library; private upload libraries stay private until you check them (or the user flips their own).</p>
    </div>`;
  const save = async (btn) => {
    const uname = us[+btn.dataset.saveuser].username;
    const row = btn.closest("tr");
    const ids = [...row.querySelectorAll("input[data-lib]:checked")].map((c) => c.dataset.lib);
    if (!ids.length) { toast("Keep at least one library checked (the API cannot express “no access”).", true); return; }
    btn.disabled = true;
    const params = { v: "1.16.1", c: "onzoku-admin", f: "json", ...(CRED.key ? { apiKey: CRED.key } : { u: CRED.user, p: CRED.pass }), username: uname };
    for (const c of row.querySelectorAll("input[data-role]")) params[c.dataset.role] = c.checked ? "true" : "false";
    const q = enc(params) + ids.map((id) => `&id=${encodeURIComponent(id)}`).join("");
    const res = await fetch(`/rest/updateUser.view?${q}`);
    const body = await res.json().catch(() => null);
    const r = body?.["subsonic-response"];
    if (!r || r.status === "failed") { toast(r?.error?.message || "save failed", true); btn.disabled = false; return; }
    users = null; // drop the getUsers cache — roles or access changed
    toast(`saved ${uname}`);
    route();
  };
  for (const b of document.querySelectorAll("[data-saveuser]")) b.onclick = () => save(b);
  $("nu-create").onclick = async () => {
    const username = $("nu-user").value.trim();
    const password = $("nu-pass").value;
    const email = $("nu-email").value.trim();
    if (!username || !password) { toast("Username and password are required.", true); return; }
    const btn = $("nu-create");
    btn.disabled = true;
    const r = await api("createUser", { username, password, ...(email ? { email } : {}) });
    btn.disabled = false;
    if (r.error) { toast(r.error.message || "create failed", true); return; }
    users = null; // drop the getUsers cache
    toast(`user ${username} created`);
    route();
  };
}

async function renderKeys() {
  const [keys, us] = await Promise.all([api("onzoku/apiKey", { action: "list" }), ensureUsers()]);
  if (keys.error) throw keys.error;
  const list = keys.onzokuApiKey || [];
  const rows = list
    .map((k) => `<tr><td><code>${esc(k.name)}</code></td><td>${esc(k.user || k.userId || "")}</td><td>${k.createdAt}</td><td>${k.expiresAt || "never"}</td><td><button class="ghost danger" data-revoke="${esc(k.id)}">Revoke</button></td></tr>`)
    .join("");
  const userOpts = us.map((u) => `<option value="${esc(u.username)}">${esc(u.username)}</option>`).join("");
  document.querySelector("#main").innerHTML = `
    <div class="card"><table><tr><th>Name</th><th>User</th><th>Created</th><th>Expires</th><th></th></tr>${rows || `<tr><td colspan="5" class="muted">No API keys.</td></tr>`}</table></div>
    <h2>New key</h2>
    <div class="card">
      <div class="row grow">
        <div class="grow"><label>Name</label><input id="key-name" type="text"></div>
        <div class="grow"><label>User</label><select id="key-user">${userOpts}</select></div>
        <div class="grow"><label>Expires (optional)</label><input id="key-exp" type="datetime-local"></div>
      </div>
      <button id="key-create">Create key</button>
      <div id="key-out" class="muted" style="margin-top:10px" hidden></div>
    </div>`;
  for (const b of document.querySelectorAll("[data-revoke]"))
    b.onclick = async () => {
      const r = await api("onzoku/apiKey", { action: "revoke", id: b.dataset.revoke });
      if (r.error) toast(r.error.message || "revoke failed", true);
      else { toast("key revoked"); route(); }
    };
  $("key-create").onclick = async () => {
    const out = $("key-out");
    const p = {
      action: "create",
      name: $("key-name").value.trim(),
      user: $("key-user").value,
    };
    if ($("key-exp").value) p.expires = new Date($("key-exp").value).toISOString();
    const r = await api("onzoku/apiKey", p);
    if (r.error) { toast(r.error.message || "create failed", true); return; }
    const k = (r.onzokuApiKey || [])[0];
    out.hidden = false;
    out.innerHTML = `Key created — copy it now, it is shown once: <br><code style="font-size:13px">${esc(k.key)}</code>`;
  };
}

let lyricsOpts = { id: "", enhanced: true, provider: false };

async function renderLyrics() {
  const o = lyricsOpts;
  document.querySelector("#main").innerHTML = `
    <div class="card">
      <div class="row grow">
        <div class="grow"><label>Track ID</label><input id="lyrics-id" type="text" value="${esc(o.id)}" placeholder="paste a track id, or pick one below"></div>
        <div><span class="muted">enhanced</span> <input id="lyrics-enh" type="checkbox" ${o.enhanced ? "checked" : ""}></div>
        <div><span class="muted">provider only</span> <input id="lyrics-prov" type="checkbox" ${o.provider ? "checked" : ""}></div>
      </div>
      ${ADMIN
        ? `<button id="lyrics-go">Trace resolution</button>`
        : `<span class="muted">Trace (the provider chain) is admin-only.</span>`}
    </div>
    <h2>Find a track</h2>
    <div class="card row grow"><div class="grow"><label>Song</label><input id="lyrics-search" type="text" placeholder="artist / title…"></div></div>
    <div id="lyrics-hits"></div>
    <h2>Source preference (this account)</h2>
    <div class="card muted" id="lyrics-srcs">Loading…</div>
    <div id="lyrics-out"></div>`;
  loadLyricProviders();
  if ($("lyrics-go"))
    $("lyrics-go").onclick = () => {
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

async function loadLyricProviders() {
  const box = $("lyrics-srcs");
  if (!box) return;
  const r = await api("getLyricProviders");
  if (r.error) { box.innerHTML = `<div class="error">${esc(r.error.message)}</div>`; return; }
  lyricSrcRows = (r.onzokuLyricProviders && r.onzokuLyricProviders.provider) || [];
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
      <td><input type="checkbox" data-src-en="${i}" ${p.enabled ? "checked" : ""}></td>
      <td>${
        i > 0 ? `<button class="ghost" data-src-up="${i}">↑</button>` : ""
      }${
        i < lyricSrcRows.length - 1 ? `<button class="ghost" data-src-dn="${i}">↓</button>` : ""
      }</td>
    </tr>`)
    .join("");
  box.innerHTML = `
    <div class="muted" style="margin:0 0 8px">walk order — the first enabled source with lyrics wins · stored lyrics are always first (not a row)</div>
    <table><tr><th>Source</th><th>Timing</th><th>On</th><th></th></tr>${rows}</table>
    <div class="row grow" style="margin-top:8px">
      <button id="lyrics-src-save">Save order</button>
      <button id="lyrics-src-reset" class="ghost">Reset to default</button>
    </div>`;
  box.querySelectorAll("[data-src-en]").forEach((cb) =>
    (cb.onchange = () => (lyricSrcRows[+cb.dataset.srcEn].enabled = cb.checked)));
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
  $("lyrics-src-save").onclick = saveLyricProviders;
  $("lyrics-src-reset").onclick = async () => {
    const def = [
      "lrclib:word", "lrc.red:word", "netease:word",
      "embedded:line", "lrclib:line", "lrc.red:line", "netease:line",
      "embedded:plain", "lrclib:plain",
    ];
    const key = (p) => `${p.provider}:${p.quality || ""}`;
    lyricSrcRows.sort((a, b) => def.indexOf(key(a)) - def.indexOf(key(b)));
    lyricSrcRows.forEach((p) => (p.enabled = true));
    await saveLyricProviders();
  };
}

async function saveLyricProviders() {
  const r = await api("setLyricProviders", { providers: lyricSrcSpec() });
  if (r.error) {
    const box = $("lyrics-srcs");
    if (box) box.insertAdjacentHTML("beforeend", `<div class="error" style="margin-top:8px">${esc(r.error.message)}</div>`);
    return;
  }
  loadLyricProviders();
}

async function lyricsSearch(q) {
  const box = $("lyrics-hits");
  if (!box) return;
  if (!q) { box.innerHTML = ""; return; }
  const r = await api("search2", { q, songCount: 10 });
  if (r.error) { box.innerHTML = `<div class="card error">${esc(r.error.message)}</div>`; return; }
  const songs = r.searchResult2?.song || [];
  box.innerHTML = songs.length
    ? `<div class="card"><table><tr><th>Title</th><th>Artist</th><th>Album</th><th></th></tr>` +
      songs.map((s) => `<tr><td>${esc(s.title)}</td><td>${esc(s.artist)}</td><td>${esc(s.album)}</td><td>${ADMIN ? `<button class="ghost" data-trace="${esc(s.id)}">Trace</button>` : `<span class="muted">admin only</span>`}</td></tr>`).join("") + `</table></div>`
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
  out.innerHTML = `<div class="card muted">Re-running the resolution for ${esc(lyricsOpts.id)}…</div>`;
  const p = { id: lyricsOpts.id };
  if (lyricsOpts.enhanced) p.enhanced = "true";
  if (lyricsOpts.provider) p.enhancedSource = "provider";
  const r = await api("onzoku/lyricsTrace", p);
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
  const ref = t.ref ? ` · <a href="${esc(t.ref)}" target="_blank" rel="noreferrer">source page</a>` : "";
  out.innerHTML = `
    <div class="card">
      <div><strong>${esc(t.title)}</strong> — ${esc(t.artist)} <span class="muted">(${esc(t.id)})</span></div>
      <div class="muted" style="margin:4px 0 10px">winner: <strong>${esc(t.winner)}</strong>${t.timing ? ` · ${esc(t.timing)}-synced` : ""}${t.cached ? " · disk cache" : ""}${ref}</div>
      <table><tr><th>Rung</th><th>Consulted</th><th>Outcome</th><th>Rank</th><th>What actually happened</th></tr>${rows || `<tr><td colspan="5" class="muted">No rungs recorded.</td></tr>`}</table>
    </div>`;
}

let logSeq = -1; // tail cursor (m7: after = highest seq seen)
let logLines = [];
async function renderLogs() {
  if (!logLines.length) {
    const r = await api("onzoku/logs", { limit: 200 });
    if (r.error) throw r.error;
    logLines = r.onzokuLogEntries?.onzokuLogEntry || [];
    logSeq = r.onzokuLogEntries?.next ?? -1;
  } else {
    const r = await api("onzoku/logs", { after: logSeq, limit: 1000 });
    if (r.error) throw r.error;
    const fresh = r.onzokuLogEntries?.onzokuLogEntry || [];
    if (fresh.length) logLines = logLines.concat(fresh).slice(-2000);
    if (typeof r.onzokuLogEntries?.next === "number" && r.onzokuLogEntries.next > logSeq) logSeq = r.onzokuLogEntries.next;
  }
  const lines = logLines
    .map((e) => `<div class="log-line ${e.level}"><span class="t">${esc(e.time)}</span> <span class="muted">${esc(e.level)}</span> <span class="l">${esc(e.line)}</span></div>`)
    .join("");
  const cap = logLines.length;
  document.querySelector("#main").innerHTML = `
    <div class="card row grow">
      <span class="muted">buffer ${cap} lines · tail cursor ${logSeq}</span>
      <a href="#" id="log-clear" class="muted">reset</a>
      <a id="log-dl" class="muted" style="margin-left:auto" download>Download onzoku.log</a>
    </div>
    <div id="log-view">${lines || `<span class="muted">No log lines yet.</span>`}</div>`;
  const view = $("log-view");
  view.scrollTop = view.scrollHeight;
  $("log-clear").onclick = (e) => { e.preventDefault(); logSeq = -1; logLines = []; route(); };
  const dl = $("log-dl");
  dl.href = `/rest/onzoku/logs/download?${enc(CRED.key ? { v: "1.16.1", c: "onzoku-admin", apiKey: CRED.key } : { v: "1.16.1", c: "onzoku-admin", u: CRED.user, p: CRED.pass })}`;
}

boot();
