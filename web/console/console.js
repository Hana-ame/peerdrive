// p2pdrive management console — native ESM, same-origin /api/*.
//
// The UI is served at / on the same listener as /api/*. When the node runs
// with --admin-token, the UI loads first and asks for the token once; the API
// plants an HttpOnly pd_admin cookie so later fetches and SSE authenticate
// without keeping the token in the URL or in page state.

const state = {
  activeTab: 'collections',
  collections: [],
  jobs: new Map(),
  es: null,
  protectedMode: false,
};

const $ = (id) => document.getElementById(id);
const tabs = [...document.querySelectorAll('#tabs button')];
const toastEl = $('toast');
let toastTimer = 0;

function toast(msg, isError = false) {
  toastEl.textContent = msg;
  toastEl.classList.toggle('error', isError);
  toastEl.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { toastEl.hidden = true; }, 4000);
}

function fail(err) {
  if (err && err.status === 401) {
    showLogin('登录已失效，请重新输入 admin token');
    return;
  }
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

function fmtTime(s) {
  const d = new Date(s);
  return Number.isNaN(d.getTime()) ? String(s) : d.toLocaleString();
}

function setConnBadge(text, kind) {
  const el = $('conn-badge');
  el.textContent = text;
  el.className = `badge badge-${kind}`;
}

// ---- transport helpers ----

async function fetchJSON(path, opts = {}) {
  const headers = { ...(opts.headers || {}) };
  let body = opts.body;
  if (opts.json !== undefined) {
    headers['Content-Type'] = 'application/json';
    body = JSON.stringify(opts.json);
  }
  let res;
  try {
    res = await fetch(path, {
      method: opts.method || 'GET',
      headers,
      body,
      credentials: 'same-origin',
    });
  } catch (err) {
    const netErr = new Error(`网络错误: ${err && err.message ? err.message : err}`);
    netErr.status = 0;
    throw netErr;
  }
  const text = await res.text();
  let data = null;
  if (text) {
    try { data = JSON.parse(text); } catch { data = null; }
  }
  if (!res.ok) {
    const e = data && data.error ? data.error : { code: String(res.status), msg: text || res.statusText };
    const err = new Error(`${e.code}: ${e.msg}`);
    err.status = res.status;
    err.code = e.code;
    throw err;
  }
  return data;
}

async function api(path, opts = {}) {
  try {
    const data = await fetchJSON(path, opts);
    setConnBadge('节点在线', 'ok');
    return data;
  } catch (err) {
    if (err.status === 401) {
      showLogin('登录已失效，请重新输入 admin token');
    } else if (!err.status || err.status >= 500) {
      setConnBadge('节点离线', 'warn');
    }
    throw err;
  }
}

// ---- login ----

function showLogin(message = '') {
  $('login-overlay').hidden = false;
  $('login-error').textContent = message;
  $('login-token').value = '';
  setTimeout(() => $('login-token').focus(), 0);
}

function hideLogin() {
  $('login-overlay').hidden = true;
  $('login-error').textContent = '';
}

$('login-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const token = $('login-token').value;
  if (!token) return;
  const btn = $('login-submit');
  btn.disabled = true;
  $('login-error').textContent = '';
  try {
    await fetchJSON('/__web/login', { method: 'POST', json: { token } });
    $('login-token').value = '';
    hideLogin();
    await startApp();
  } catch (err) {
    $('login-error').textContent = err && err.message ? err.message : '登录失败';
  } finally {
    btn.disabled = false;
  }
});

$('logout-btn').addEventListener('click', async () => {
  try { await fetchJSON('/__web/logout', { method: 'POST' }); } catch { /* ignore */ }
  if (state.es) {
    state.es.close();
    state.es = null;
  }
  if (state.protectedMode) showLogin('已退出登录');
});

// ---- tabs ----

function showTab(name) {
  state.activeTab = name;
  for (const b of tabs) {
    const active = b.dataset.tab === name;
    b.classList.toggle('active', active);
    b.setAttribute('aria-selected', active ? 'true' : 'false');
  }
  for (const sec of document.querySelectorAll('.screen')) {
    sec.hidden = sec.id !== `screen-${name}`;
  }
  try {
    history.replaceState(null, '', `${location.pathname}${location.search}#${name}`);
  } catch { /* ignore */ }
  if (name === 'collections') loadCollections();
  else if (name === 'share') {
    if (!state.collections.length) loadCollections();
  } else if (name === 'transfers') loadTransfers();
  else if (name === 'node') loadNode();
}

for (const b of tabs) {
  b.addEventListener('click', () => showTab(b.dataset.tab));
}

document.querySelectorAll('[data-refresh]').forEach((btn) => {
  btn.addEventListener('click', () => {
    const target = btn.dataset.refresh;
    if (target === 'collections') loadCollections();
    else if (target === 'transfers') loadTransfers();
    else if (target === 'node') loadNode();
  });
});

// ---- collections ----

const colList = $('collections-list');

async function loadCollections() {
  try {
    const data = await api('/api/collections');
    state.collections = (data && data.collections) || [];
    renderCollections();
    renderScopeList();
  } catch (err) {
    fail(err);
  }
}

function renderScopeList() {
  const list = $('scope-list');
  const names = state.collections.map((c) => c.name);
  list.innerHTML = '<option value="all"></option>' + names.map((n) => `<option value="${esc(n)}"></option>`).join('');
}

function renderCollections() {
  if (!state.collections.length) {
    colList.innerHTML = '<div class="card empty">还没有合集。上传或登记一个文件开始。</div>';
    return;
  }
  colList.innerHTML = state.collections.map((c) => {
    const entries = c.entries || [];
    const rows = entries.length ? entries.map((e) => {
      const downloadURL = `/api/collections/${encodeURIComponent(c.name)}/download?path=${encodeURIComponent(e.path)}`;
      return `<tr>
      <td class="path-cell">${esc(e.path)}</td>
      <td class="nowrap">${fmtBytes(e.size)}</td>
      <td class="sha-cell">
        <code class="mono sha-full copyable" data-copy-text="${esc(e.sha)}" title="点击复制完整 sha">${esc(e.sha)}</code>
        <button type="button" class="btn btn-ghost btn-sm" data-copy-text="${esc(e.sha)}">复制</button>
      </td>
      <td class="nowrap"><a class="btn btn-ghost btn-sm btn-link" href="${esc(downloadURL)}" download>下载</a></td>
    </tr>`;
    }).join('') : '<tr><td colspan="4" class="empty-cell">空合集</td></tr>';
    const updated = c.updatedAt ? ` · 更新于 ${esc(fmtTime(c.updatedAt))}` : '';
    return `<article class="card">
      <header class="card-head">
        <div class="title-group">
          <h3>${esc(c.name)}</h3>
          <span class="hint">${entries.length} 个文件${updated}</span>
        </div>
        <button type="button" class="btn btn-danger btn-sm" data-del-col="${esc(c.name)}">删除合集</button>
      </header>
      <div class="table-wrap">
        <table>
          <thead><tr><th>路径</th><th>大小</th><th>sha256（整段显示，点击复制）</th><th>操作</th></tr></thead>
          <tbody>${rows}</tbody>
        </table>
      </div>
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
  } catch (err) {
    fail(err);
  }
});

$('upload-form').addEventListener('submit', (ev) => {
  ev.preventDefault();
  const file = $('upload-file').files[0];
  const collection = $('upload-collection').value.trim();
  const path = $('upload-path').value.trim() || (file ? file.name : '');
  if (!file) { toast('先选一个文件', true); return; }
  if (!collection) { toast('填合集名', true); return; }
  const qs = new URLSearchParams({ collection, path });
  const btn = $('upload-submit');
  const progress = $('upload-progress');
  const status = $('upload-status');
  btn.disabled = true;
  progress.hidden = false;
  progress.value = 0;
  status.textContent = `上传 ${file.name} …`;

  const xhr = new XMLHttpRequest();
  xhr.open('POST', `/api/ingest?${qs}`);
  xhr.setRequestHeader('Content-Type', 'application/octet-stream');
  xhr.upload.onprogress = (e) => {
    if (!e.lengthComputable) return;
    const pct = Math.round((e.loaded / e.total) * 100);
    progress.value = pct;
    status.textContent = `上传中 ${pct}%`;
  };
  xhr.onload = async () => {
    btn.disabled = false;
    let data = null;
    try { data = JSON.parse(xhr.responseText); } catch { data = null; }
    if (xhr.status >= 200 && xhr.status < 300) {
      progress.value = 100;
      status.textContent = '';
      toast(`已入库 sha=${data.sha} (${fmtBytes(data.size)})`);
      $('upload-form').reset();
      await loadCollections();
      setTimeout(() => { progress.hidden = true; }, 800);
    } else {
      progress.hidden = true;
      status.textContent = '';
      if (xhr.status === 401) {
        showLogin('登录已失效，请重新输入 admin token');
      } else {
        const e = data && data.error ? data.error : { code: String(xhr.status), msg: xhr.responseText || '上传失败' };
        toast(`${e.code}: ${e.msg}`, true);
      }
    }
  };
  xhr.onerror = () => {
    btn.disabled = false;
    progress.hidden = true;
    status.textContent = '';
    setConnBadge('节点离线', 'warn');
    toast('上传失败：网络错误', true);
  };
  xhr.send(file);
});

$('ref-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const localPath = $('ref-local-path').value.trim();
  const collection = $('ref-collection').value.trim();
  const path = $('ref-path').value.trim();
  if (!localPath) { toast('填节点本机文件路径', true); return; }
  if (!collection) { toast('填合集名', true); return; }
  const btn = $('ref-submit');
  const status = $('ref-status');
  btn.disabled = true;
  status.textContent = '计算哈希并登记…';
  try {
    const payload = { localPath, collection };
    if (path) payload.path = path;
    const data = await api('/api/ingest', { method: 'POST', json: payload });
    toast(`已登记引用 sha=${data.sha} (${fmtBytes(data.size)})`);
    $('ref-form').reset();
    await loadCollections();
  } catch (err) {
    fail(err);
  } finally {
    btn.disabled = false;
    status.textContent = '';
  }
});

// ---- share ----

$('token-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const scope = $('token-scope').value.trim();
  const ttlSec = Math.trunc(Number($('token-ttl').value.trim() || '0'));
  if (!scope) {
    fail(new Error('scope 必填'));
    return;
  }
  if (!(ttlSec >= 1)) {
    fail(new Error('有效期必须 ≥ 1 秒'));
    return;
  }
  const btn = $('token-submit');
  btn.disabled = true;
  try {
    const data = await api('/api/share/token', { method: 'POST', json: { scope, ttlSec } });
    $('token-out').value = data.token || '';
    $('token-uri').value = data.uri || '';
    $('token-result').hidden = false;
    toast('已签发 token');
  } catch (err) {
    fail(err);
  } finally {
    btn.disabled = false;
  }
});

// ---- transfers ----

async function loadTransfers() {
  try {
    const data = await api('/api/transfers');
    state.jobs = new Map(((data && data.jobs) || []).map((j) => [j.id, j]));
    renderJobs();
  } catch (err) {
    fail(err);
  }
}

function jobRow(j) {
  const done = Number(j.done) || 0;
  const size = Number(j.size) || 0;
  const pct = size > 0 ? Math.min(100, Math.round((done / size) * 100)) : (j.state === 'done' ? 100 : 0);
  const active = j.state === 'queued' || j.state === 'running';
  const id = String(j.id || '');
  const action = active
    ? `<button type="button" class="btn btn-danger btn-sm" data-cancel="${esc(id)}">取消</button>`
    : (j.state === 'done' ? `<a class="btn btn-ghost btn-sm btn-link" href="/api/transfers/${encodeURIComponent(id)}/download" download>下载</a>` : '');
  return `<tr>
    <td>
      <span class="state state-${esc(j.state)}">${esc(j.state)}</span>
      ${j.err ? `<div class="err">${esc(j.err)}</div>` : ''}
    </td>
    <td>
      <div class="path-cell">${esc(j.path)}</div>
      <div class="mono small muted" title="${esc(id)}">${esc(id.slice(0, 8))}</div>
    </td>
    <td class="progress-cell">
      <div><progress max="100" value="${pct}"></progress> <span>${pct}%</span></div>
      <div class="hint">${fmtBytes(done)} / ${fmtBytes(size)}</div>
    </td>
    <td class="mono small path-cell">${esc(j.dst || '')}</td>
    <td>${action}</td>
  </tr>`;
}

function renderJobs() {
  const body = $('jobs-body');
  if (!state.jobs.size) {
    body.innerHTML = '<tr><td colspan="5" class="empty-cell">暂无传输任务</td></tr>';
    return;
  }
  body.innerHTML = [...state.jobs.values()].map(jobRow).join('');
}

$('jobs-body').addEventListener('click', async (ev) => {
  const btn = ev.target.closest('button[data-cancel]');
  if (!btn) return;
  try {
    await api(`/api/transfers/${encodeURIComponent(btn.dataset.cancel)}`, { method: 'DELETE' });
    toast('已取消');
    await loadTransfers();
  } catch (err) {
    fail(err);
  }
});

$('transfer-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const uri = $('transfer-uri').value.trim();
  const path = $('transfer-path').value.trim();
  const out = $('transfer-out').value.trim();
  const btn = $('transfer-submit');
  btn.disabled = true;
  try {
    const data = await api('/api/transfers', { method: 'POST', json: { uri, path, out } });
    toast(`已创建任务 ${data.id}`);
    await loadTransfers();
  } catch (err) {
    fail(err);
  } finally {
    btn.disabled = false;
  }
});

function connectEvents() {
  if (!window.EventSource) return;
  if (state.es) state.es.close();
  const es = new EventSource('/api/events');
  state.es = es;
  es.onopen = () => {
    setConnBadge('节点在线', 'ok');
  };
  es.onerror = () => {
    if ($('login-overlay').hidden) setConnBadge('实时连接中断', 'warn');
  };
  es.onmessage = (ev) => {
    let msg;
    try { msg = JSON.parse(ev.data); } catch { return; }
    if (msg && msg.job && msg.job.id) {
      state.jobs.set(msg.job.id, { ...(state.jobs.get(msg.job.id) || {}), ...msg.job });
      if (state.activeTab === 'transfers' && !$('screen-transfers').hidden) renderJobs();
    }
  };
}

// ---- node ----

async function loadNode() {
  try {
    const n = await api('/api/node');
    const caps = Array.isArray(n.caps) ? n.caps.join(', ') : '';
    const rows = [
      ['nodeId', n.nodeId || '(未配置)', true],
      ['proto', n.proto || '-', false],
      ['caps', caps || '-', false],
      ['signal', n.signal || '(无)', false],
      ['directAddr', n.directAddr || '(自动)', false],
      ['secret', n.secretSet ? '已设置' : '未设置', false],
    ];
    $('node-info').innerHTML = rows.map(([k, v, mono]) => `
      <dt>${esc(k)}</dt>
      <dd class="${mono ? 'mono path-cell' : ''}">${esc(v)}</dd>
    `).join('');
    $('node-invite').value = n.invite || '';
  } catch (err) {
    fail(err);
  }
}

// ---- copy buttons (delegated; dynamic content included) ----

async function copyText(text) {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
      toast('已复制');
      return;
    }
  } catch { /* fall through */ }
  const ta = document.createElement('textarea');
  ta.value = text;
  ta.className = 'clipboard-proxy';
  ta.setAttribute('readonly', '');
  document.body.appendChild(ta);
  ta.select();
  let ok = false;
  try { ok = document.execCommand('copy'); } catch { ok = false; }
  ta.remove();
  toast(ok ? '已复制' : '复制失败，请手动复制', !ok);
}

document.addEventListener('click', async (ev) => {
  const target = ev.target.closest('[data-copy-text], button[data-copy-target]');
  if (!target) return;
  let text = '';
  if (target.dataset.copyText !== undefined) {
    text = target.dataset.copyText;
  } else if (target.dataset.copyTarget) {
    const src = $(target.dataset.copyTarget);
    text = src ? (src.value || src.textContent || '') : '';
  }
  if (!text) { toast('没有可复制内容', true); return; }
  await copyText(text);
});

// ---- boot ----

async function startApp() {
  connectEvents();
  const hash = location.hash.replace(/^#/, '');
  const allowed = ['collections', 'share', 'transfers', 'node'];
  const initial = allowed.includes(hash) ? hash : (allowed.includes(state.activeTab) ? state.activeTab : 'collections');
  await showTab(initial);
}

// takeURLToken reads a one-shot login token from the URL fragment
// (/ #token=<adminToken>) or the legacy ?token= query, then removes it from
// the address bar before any network request. A fragment never reaches the
// server in the request line or Referer, so it is the preferred form.
function takeURLToken() {
  let token = '';
  const rawHash = location.hash.replace(/^#/, '');
  if (rawHash) {
    const hp = new URLSearchParams(rawHash);
    if (hp.has('token')) {
      token = hp.get('token') || '';
      hp.delete('token');
      const rest = hp.toString();
      history.replaceState(null, '', `${location.pathname}${location.search}${rest ? `#${rest}` : ''}`);
    }
  }
  const params = new URLSearchParams(location.search);
  if (params.has('token')) {
    if (!token) token = params.get('token') || '';
    params.delete('token');
    const q = params.toString();
    history.replaceState(null, '', `${location.pathname}${q ? `?${q}` : ''}${location.hash}`);
  }
  return token;
}

async function boot() {
  const urlToken = takeURLToken();
  let loginError = '';
  if (urlToken) {
    try {
      await fetchJSON('/__web/login', { method: 'POST', json: { token: urlToken } });
    } catch (err) {
      loginError = 'URL 中的 token 无效或已失效';
    }
  }

  let sess = { protected: false, authenticated: true };
  try {
    sess = await fetchJSON('/__web/session');
  } catch (err) {
    setConnBadge('节点离线', 'warn');
    toast(err && err.message ? err.message : '无法连接节点', true);
  }
  state.protectedMode = !!(sess && sess.protected);
  $('logout-btn').hidden = !state.protectedMode;

  if (state.protectedMode && !(sess && sess.authenticated)) {
    showLogin(loginError);
    return;
  }
  hideLogin();
  await startApp();
}

boot().catch((err) => {
  fail(err);
});