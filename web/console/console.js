// p2pdrive operator console — native ESM, talks only to same-origin /api/*.
// Token: opened as /console/?token=<adminToken> (a cookie is planted by the api
// for sub-resources); when present the token is also sent as Authorization.

const TOKEN = new URLSearchParams(location.search).get('token') || '';

async function api(path, opts = {}) {
  const headers = { ...(opts.headers || {}) };
  if (TOKEN) headers.Authorization = `Bearer ${TOKEN}`;
  let body = opts.body;
  if (opts.json !== undefined) {
    headers['Content-Type'] = 'application/json';
    body = JSON.stringify(opts.json);
  }
  const res = await fetch(path, { method: opts.method || 'GET', headers, body });
  if (res.status === 204) return null;
  const text = await res.text();
  let data = null;
  if (text) {
    try { data = JSON.parse(text); } catch { data = null; }
  }
  if (!res.ok) {
    const e = data && data.error ? data.error : { code: String(res.status), msg: text || res.statusText };
    throw new Error(`${e.code}: ${e.msg}`);
  }
  return data;
}

// ---- small helpers ----

const toastEl = document.getElementById('toast');
let toastTimer = 0;

function toast(msg, isError = false) {
  toastEl.textContent = msg;
  toastEl.classList.toggle('error', isError);
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { toastEl.textContent = ''; }, 4000);
}

function fail(err) {
  toast(err && err.message ? err.message : String(err), true);
}

function esc(s) {
  return String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}

function fmtBytes(n) {
  if (!Number.isFinite(n)) return String(n);
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
  let v = n;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i += 1; }
  return `${i === 0 ? v : v.toFixed(1)} ${units[i]}`;
}

// ---- tabs ----

const tabs = [...document.querySelectorAll('#tabs button')];

function showTab(name) {
  for (const b of tabs) b.classList.toggle('active', b.dataset.tab === name);
  for (const sec of document.querySelectorAll('.screen')) sec.classList.toggle('active', sec.id === `screen-${name}`);
  if (name === 'collections') loadCollections();
  if (name === 'share') loadShare();
  if (name === 'transfers') loadTransfers();
  if (name === 'node') loadNode();
}

for (const b of tabs) b.addEventListener('click', () => showTab(b.dataset.tab));
document.querySelectorAll('button[data-refresh]').forEach((b) => {
  b.addEventListener('click', () => showTab(b.dataset.refresh));
});

// ---- screen 1: collections ----

const colList = document.getElementById('collections-list');
let collections = [];

async function loadCollections() {
  try {
    const data = await api('/api/collections');
    collections = (data && data.collections) || [];
    renderCollections();
  } catch (err) { fail(err); }
}

function renderCollections() {
  if (!collections.length) {
    colList.innerHTML = '<p class="muted">还没有合集。上传一个文件开始。</p>';
    return;
  }
  colList.innerHTML = collections.map((c) => {
    const entries = c.entries || [];
    const rows = entries.map((e) => `<tr>
        <td>${esc(e.path)}</td>
        <td>${fmtBytes(e.size)}</td>
        <td class="mono" title="${esc(e.sha)}">${esc(String(e.sha).slice(0, 12))}…</td>
      </tr>`).join('');
    return `<article class="card">
      <header class="card-head">
        <strong>${esc(c.name)}</strong>
        <span class="muted">${entries.length} 个文件</span>
        <button type="button" class="danger" data-del-col="${esc(c.name)}">删除合集</button>
      </header>
      <table>
        <thead><tr><th>路径</th><th>大小</th><th>sha256</th></tr></thead>
        <tbody>${rows || '<tr><td colspan="3" class="muted">空合集</td></tr>'}</tbody>
      </table>
    </article>`;
  }).join('');
}

colList.addEventListener('click', async (ev) => {
  const btn = ev.target.closest('button[data-del-col]');
  if (!btn) return;
  const name = btn.dataset.delCol;
  if (!confirm(`删除合集 ${name}？`)) return;
  try {
    await api(`/api/collections/${encodeURIComponent(name)}`, { method: 'DELETE' });
    toast(`已删除 ${name}`);
    await loadCollections();
  } catch (err) { fail(err); }
});

document.getElementById('upload-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const file = document.getElementById('upload-file').files[0];
  const collection = document.getElementById('upload-collection').value.trim();
  let path = document.getElementById('upload-path').value.trim();
  if (!file) { toast('先选一个文件', true); return; }
  if (!collection) { toast('填合集名', true); return; }
  if (!path) path = file.name;
  const qs = new URLSearchParams({ collection, path });
  try {
    toast(`上传 ${file.name} …`);
    // application/octet-stream = raw-body ingest mode (not the JSON control form).
    const data = await api(`/api/ingest?${qs}`, {
      method: 'POST',
      body: file,
      headers: { 'Content-Type': 'application/octet-stream' },
    });
    toast(`已入库 ${String(data.sha).slice(0, 12)}… (${fmtBytes(data.size)})`);
    ev.target.reset();
    await loadCollections();
  } catch (err) { fail(err); }
});

// ---- screen 2: share ----

const shareRoots = document.getElementById('share-roots');
const shareSnapshot = document.getElementById('share-snapshot');

async function loadShare() {
  try {
    const data = await api('/api/share');
    shareRoots.value = ((data && data.roots) || []).join('\n');
  } catch (err) { fail(err); }
}

document.getElementById('share-save').addEventListener('click', async () => {
  const roots = shareRoots.value.split(/[\n,]+/).map((s) => s.trim()).filter(Boolean);
  try {
    const data = await api('/api/share', { method: 'PUT', json: { roots } });
    const snap = (data && data.snapshot) || {};
    const names = ((snap.collections) || []).map((c) => `${c.name}(${(c.entries || []).length})`).join(', ');
    shareSnapshot.textContent = `version ${snap.version || '-'} · ${names || '空'}`;
    toast('共享范围已保存');
  } catch (err) { fail(err); }
});

document.getElementById('token-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const scope = document.getElementById('token-scope').value.trim() || 'all';
  const ttlSec = Number(document.getElementById('token-ttl').value.trim() || '0');
  try {
    const data = await api('/api/share/token', { method: 'POST', json: { scope, ttlSec } });
    document.getElementById('token-out').value = data.token || '';
    document.getElementById('token-uri').value = data.uri || '';
    toast('已签发 token');
  } catch (err) { fail(err); }
});

// ---- screen 3: transfers ----

const jobsBody = document.getElementById('jobs-body');
let jobs = new Map();

async function loadTransfers() {
  try {
    const data = await api('/api/transfers');
    jobs = new Map(((data && data.jobs) || []).map((j) => [j.id, j]));
    renderJobs();
  } catch (err) { fail(err); }
}

function jobRow(j) {
  const pct = j.size > 0 ? Math.min(100, Math.round((j.done / j.size) * 100)) : (j.state === 'done' ? 100 : 0);
  const active = j.state === 'queued' || j.state === 'running';
  return `<tr data-job="${esc(j.id)}">
    <td class="mono">${esc(j.id)}</td>
    <td>${esc(j.path)}</td>
    <td><span class="state state-${esc(j.state)}">${esc(j.state)}</span>${j.err ? `<div class="err">${esc(j.err)}</div>` : ''}</td>
    <td><progress max="100" value="${pct}"></progress> ${pct}% <span class="muted">${fmtBytes(j.done || 0)} / ${fmtBytes(j.size || 0)}</span></td>
    <td class="mono small">${esc(j.dst || '')}</td>
    <td>${active ? `<button type="button" class="danger" data-cancel="${esc(j.id)}">取消</button>` : ''}</td>
  </tr>`;
}

function renderJobs() {
  if (!jobs.size) {
    jobsBody.innerHTML = '<tr><td colspan="6" class="muted">暂无传输任务</td></tr>';
    return;
  }
  jobsBody.innerHTML = [...jobs.values()].map(jobRow).join('');
}

jobsBody.addEventListener('click', async (ev) => {
  const btn = ev.target.closest('button[data-cancel]');
  if (!btn) return;
  try {
    await api(`/api/transfers/${encodeURIComponent(btn.dataset.cancel)}`, { method: 'DELETE' });
    toast('已取消');
    await loadTransfers();
  } catch (err) { fail(err); }
});

document.getElementById('transfer-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const uri = document.getElementById('transfer-uri').value.trim();
  const path = document.getElementById('transfer-path').value.trim();
  const out = document.getElementById('transfer-out').value.trim();
  try {
    const data = await api('/api/transfers', { method: 'POST', json: { uri, path, out } });
    toast(`已创建任务 ${data.id}`);
    await loadTransfers();
  } catch (err) { fail(err); }
});

function connectEvents() {
  if (!window.EventSource) return;
  const url = '/api/events' + (TOKEN ? `?token=${encodeURIComponent(TOKEN)}` : '');
  const es = new EventSource(url);
  es.onmessage = (ev) => {
    let msg;
    try { msg = JSON.parse(ev.data); } catch { return; }
    if (msg && msg.job && msg.job.id) {
      jobs.set(msg.job.id, { ...(jobs.get(msg.job.id) || {}), ...msg.job });
      if (document.getElementById('screen-transfers').classList.contains('active')) renderJobs();
    }
  };
  // EventSource reconnects automatically on error.
}

// ---- screen 4: node ----

async function loadNode() {
  try {
    const n = await api('/api/node');
    document.getElementById('node-id').textContent = n.nodeId || '(未配置)';
    document.getElementById('node-proto').textContent = n.proto || '-';
    document.getElementById('node-caps').textContent = (n.caps || []).join(', ') || '-';
    document.getElementById('node-signal').textContent = n.signal || '(无)';
    document.getElementById('node-direct').textContent = n.directAddr || '(自动)';
    document.getElementById('node-secret').textContent = n.secretSet ? '已设置' : '未设置';
    document.getElementById('node-roots').textContent = ((n.share && n.share.roots) || []).join(', ') || '(未共享)';
    document.getElementById('node-invite').value = n.invite || '';
  } catch (err) { fail(err); }
}

// ---- copy buttons ----

document.addEventListener('click', async (ev) => {
  const btn = ev.target.closest('button[data-copy]');
  if (!btn) return;
  const src = document.getElementById(btn.dataset.copy);
  if (!src || !src.value) return;
  try {
    await navigator.clipboard.writeText(src.value);
    toast('已复制');
  } catch {
    src.select();
    toast('请手动复制');
  }
});

// ---- boot ----

showTab('collections');
connectEvents();