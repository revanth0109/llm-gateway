package api

import (
	"net/http"
)

// ui serves the built-in web console. It has no build step and calls only
// the gateway's own endpoints.
func (a *API) ui(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(uiHTML))
}

const uiHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>LLM Gateway Console</title>
<style>
  :root { color-scheme: light dark; font-family: system-ui, sans-serif; }
  * { box-sizing: border-box; }
  body { margin: 0 auto; max-width: 1080px; padding: 20px; line-height: 1.45; }
  header { display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap; margin-bottom: 10px; }
  h1 { margin: 0; font-size: 1.5rem; }
  .keys { display: flex; gap: 8px; flex-wrap: wrap; margin-bottom: 14px; }
  nav { display: flex; gap: 6px; flex-wrap: wrap; margin-bottom: 16px; }
  nav button { border: 1px solid #8886; background: transparent; padding: 6px 12px; border-radius: 999px; cursor: pointer; font: inherit; }
  nav button.active { background: #3b82f6; border-color: #3b82f6; color: #fff; }
  section.panel { display: none; }
  section.panel.active { display: block; }
  .bar { display: flex; gap: 8px; flex-wrap: wrap; margin-bottom: 14px; align-items: center; }
  input, button, select, textarea { font: inherit; padding: 7px 10px; border-radius: 6px; border: 1px solid #8886; background: transparent; color: inherit; }
  button { cursor: pointer; }
  button.primary { background: #3b82f6; border-color: #3b82f6; color: #fff; }
  button.danger { color: #d33; }
  input, select { flex: 1 1 160px; min-width: 120px; }
  textarea { width: 100%; min-height: 84px; margin-bottom: 8px; }
  table { width: 100%; border-collapse: collapse; font-size: .9rem; }
  th, td { text-align: left; padding: 6px 8px; border-bottom: 1px solid #8884; vertical-align: top; }
  th { opacity: .7; font-weight: 600; }
  .err { color: #d33; white-space: pre-wrap; }
  .ok { color: #2a8a3a; }
  .muted { opacity: .7; font-size: .9rem; }
  code { font-size: .86rem; word-break: break-all; }
  .card { border: 1px solid #8884; border-radius: 8px; padding: 12px; margin-bottom: 14px; }
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); gap: 8px; margin-bottom: 10px; }
  pre { white-space: pre-wrap; background: #8881; padding: 10px; border-radius: 6px; }
</style>
</head>
<body>
<header>
  <h1>LLM Gateway</h1>
  <div id="identity" class="muted"></div>
</header>
<div class="keys">
  <input id="gw-key" type="password" placeholder="Gateway key (e.g. sk-gw-dev-0001)" autocomplete="off">
  <input id="admin-key" type="password" placeholder="Admin key (for Keys, Teams, Cluster)" autocomplete="off">
</div>
<nav id="tabs"></nav>

<section class="panel" id="p-chat">
  <div class="card">
    <div class="bar">
      <select id="chat-model"></select>
      <button class="primary" onclick="sendChat()">Send</button>
    </div>
    <textarea id="chat-msg" placeholder="Write a message..."></textarea>
    <pre id="chat-out" class="muted">Enter a gateway key, then test a chat request.</pre>
  </div>
</section>

<section class="panel" id="p-usage">
  <div class="bar"><button class="primary" onclick="loadUsage()">Refresh</button></div>
  <div id="health"></div>
  <div id="usage" class="muted">No data yet.</div>
</section>

<section class="panel" id="p-logs">
  <div class="bar">
    <input id="logs-limit" type="number" value="25" min="1" max="100" style="max-width:110px">
    <button class="primary" onclick="loadLogs()">Load logs</button>
  </div>
  <div id="logs" class="muted">No data yet.</div>
</section>

<section class="panel" id="p-keys">
  <div class="card">
    <h3>Create key</h3>
    <div class="grid">
      <input id="k-name" placeholder="Name">
      <input id="k-value" placeholder="Value (blank = generate)">
      <select id="k-team"></select>
      <input id="k-budget" type="number" placeholder="Daily budget USD">
      <input id="k-rpm" type="number" placeholder="Rate limit per minute">
      <input id="k-routes" placeholder="Allowed routes (comma list)">
    </div>
    <button class="primary" onclick="createKey()">Create key</button>
    <span id="k-msg" class="muted"></span>
  </div>
  <div id="keys" class="muted">Enter the admin key to load keys.</div>
</section>

<section class="panel" id="p-teams">
  <div class="card">
    <h3>Create team</h3>
    <div class="grid">
      <input id="t-name" placeholder="Team name">
      <input id="t-budget" type="number" placeholder="Daily budget USD">
      <input id="t-rpm" type="number" placeholder="Rate limit per minute">
    </div>
    <button class="primary" onclick="createTeam()">Create team</button>
  </div>
  <div id="teams" class="muted">No teams loaded.</div>
</section>

<section class="panel" id="p-cluster">
  <div class="bar"><button class="primary" onclick="loadCluster()">Refresh</button></div>
  <div id="cluster" class="muted">No cluster data.</div>
  <h3>MCP</h3>
  <div id="mcp" class="muted">No MCP data.</div>
  <h3>Plugins</h3>
  <div id="plugins" class="muted">No plugin data.</div>
</section>

<section class="panel" id="p-system">
  <div class="bar"><button class="primary" onclick="loadInfo()">Refresh</button></div>
  <pre id="info" class="muted">Loading...</pre>
</section>

<script>
const $ = id => document.getElementById(id);
const tabs = ['chat','usage','logs','keys','teams','cluster','system'];
let INFO = {};
let cachedKeys = {};

for (const id of ['gw-key','admin-key']) {
  const saved = localStorage.getItem('gw_' + id);
  if (saved) $(id).value = saved;
  $(id).onchange = e => localStorage.setItem('gw_' + id, e.target.value.trim());
}

function esc(v) {
  return String(v ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
}
function money(v) { return '$' + Number(v || 0).toFixed(4); }
function table(headers, rows) {
  if (!rows.length) return '<p class="muted">No rows.</p>';
  const h = headers.map(x => '<th>' + esc(x) + '</th>').join('');
  const b = rows.map(r => '<tr>' + r.map(c => '<td>' + c + '</td>').join('') + '</tr>').join('');
  return '<table><thead><tr>' + h + '</tr></thead><tbody>' + b + '</tbody></table>';
}

async function request(path, opts = {}, admin = false) {
  const headers = Object.assign({}, opts.headers || {});
  if (opts.body) headers['Content-Type'] = 'application/json';
  if (admin) {
    const ak = $('admin-key').value.trim();
    if (ak) headers['Authorization'] = 'Bearer ' + ak;
  } else {
    headers['Authorization'] = 'Bearer ' + $('gw-key').value.trim();
  }
  const res = await fetch(path, Object.assign({}, opts, { headers }));
  const text = await res.text();
  let body;
  try { body = JSON.parse(text); } catch { body = text; }
  if (!res.ok) throw new Error(res.status + ': ' + (body && body.error ? body.error.message : text));
  return { body, headers: res.headers };
}

for (const t of tabs) {
  const b = document.createElement('button');
  b.textContent = t[0].toUpperCase() + t.slice(1);
  b.dataset.tab = t;
  b.onclick = () => show(t);
  $('tabs').appendChild(b);
}

function show(tab) {
  for (const t of tabs) {
    $('p-' + t).classList.toggle('active', t === tab);
    document.querySelector('nav button[data-tab="' + tab + '"]').classList.toggle('active', t === tab);
  }
  if (tab === 'chat') loadModels();
  if (tab === 'usage') loadUsage();
  if (tab === 'logs') loadLogs();
  if (tab === 'keys') loadKeys();
  if (tab === 'teams') { loadTeams(); fillTeams(); }
  if (tab === 'cluster') loadCluster();
  if (tab === 'system') loadInfo();
}

async function loadInfo() {
  try {
    INFO = (await request('/api/info')).body;
    $('info').textContent = JSON.stringify(INFO, null, 2);
    $('identity').innerHTML = '';
    if (INFO.oidc) {
      try {
        const me = (await request('/auth/me')).body;
        $('identity').innerHTML = 'Signed in as ' + esc(me.email || me.sub) +
          (me.admin ? ' (admin)' : '') + ' · <a href="/auth/logout">Sign out</a>';
      } catch {
        $('identity').innerHTML = '<a href="/auth/login">Sign in with SSO</a>';
      }
    }
  } catch (e) {
    $('identity').innerHTML = INFO.oidc ? '<a href="/auth/login">Sign in with SSO</a>' : '';
  }
}

async function loadModels() {
  try {
    const m = (await request('/v1/models')).body;
    $('chat-model').innerHTML = (m.data || []).map(x =>
      '<option value="' + esc(x.id) + '">' + esc(x.id) + (x.description ? ' — ' + esc(x.description) : '') + '</option>').join('');
  } catch (e) {
    $('chat-out').textContent = 'Cannot load models: ' + e.message;
  }
}

async function sendChat() {
  $('chat-out').textContent = 'Waiting...';
  try {
    const res = await fetch('/v1/chat/completions', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'Authorization': 'Bearer ' + $('gw-key').value.trim() },
      body: JSON.stringify({
        model: $('chat-model').value || 'auto',
        messages: [{ role: 'user', content: $('chat-msg').value }]
      })
    });
    const text = await res.text();
    let body;
    try { body = JSON.parse(text); } catch { body = text; }
    if (!res.ok) throw new Error(res.status + ': ' + (body.error ? body.error.message : text));
    const reply = body.choices && body.choices[0] && body.choices[0].message ? body.choices[0].message.content : JSON.stringify(body);
    $('chat-out').textContent = reply + '\n\nmodel: ' + body.model +
      '  cost: ' + (res.headers.get('X-Gateway-Cost-USD') || '?') +
      '  cache: ' + (res.headers.get('X-Gateway-Cache') || '?');
  } catch (e) {
    $('chat-out').textContent = 'Error: ' + e.message;
  }
}

async function loadUsage() {
  try {
    const health = await (await fetch('/healthz')).json();
    $('health').innerHTML = '<p class="ok">Status: ' + esc(health.status) + '</p>';
    const usage = (await request('/v1/usage?days=7')).body;
    let html = '<p>Key <b>' + esc(usage.key) + '</b> · spent today ' + money(usage.spent_today) +
      (usage.budget_usd > 0 ? ' of ' + money(usage.budget_usd) : ' (no budget)') +
      ' · total ' + money(usage.total_cost_usd) + ' · ' + usage.total_requests + ' requests</p>';
    if (usage.days && usage.days.length) {
      html += table(['Day', 'Requests', 'Cache hits', 'Errors', 'Tokens', 'Cost'],
        usage.days.map(d => [esc(d.day), d.requests, d.cache_hits, d.errors, d.prompt_tokens + d.completion_tokens, money(d.cost_usd)]));
    }
    $('usage').innerHTML = html;
  } catch (e) {
    $('usage').innerHTML = '<p class="err">' + esc(e.message) + '</p>';
  }
}

async function loadLogs() {
  try {
    const logs = (await request('/v1/logs?limit=' + ($('logs-limit').value || 25))).body;
    $('logs').innerHTML = table(
      ['Time', 'Request', 'Route', 'Model', 'Provider', 'Cache', 'Status', 'Tokens', 'Cost', 'Latency'],
      (logs.data || []).map(r => [
        esc(r.at), esc(r.request_id || ''), esc(r.route), esc(r.model), esc(r.provider), esc(r.cache),
        r.status, r.prompt_tokens + r.completion_tokens, money(r.cost_usd), r.latency_ms + ' ms'
      ]));
  } catch (e) {
    $('logs').innerHTML = '<p class="err">' + esc(e.message) + '</p>';
  }
}

async function fillTeams() {
  try {
    const teams = (await request('/admin/v1/teams', {}, true)).body;
    const names = (teams.data || []).map(t => t.name);
    const select = $('k-team');
    const cur = select.value;
    select.innerHTML = '<option value="">(no team)</option>' + names.map(n => '<option>' + esc(n) + '</option>').join('');
    select.value = cur;
  } catch (e) { /* team list needs admin access */ }
}

async function loadKeys() {
  try {
    const keys = (await request('/admin/v1/keys', {}, true)).body.data || [];
    cachedKeys = {};
    const rows = keys.map(k => {
      cachedKeys[k.name] = k;
      return [
        '<code>' + esc(k.name) + '</code>',
        '<code>' + esc(k.value) + '</code>',
        esc(k.team || ''),
        k.budget_usd ? money(k.budget_usd) : '—',
        k.rate_limit_rpm || '—',
        (k.allowed_routes || []).map(esc).join(', ') || '*',
        k.disabled ? 'disabled' : 'active',
        '<button onclick="toggleKey(\'' + esc(k.name) + '\')">' + (k.disabled ? 'Enable' : 'Disable') + '</button> ' +
        '<button class="danger" onclick="deleteKey(\'' + esc(k.name) + '\')">Delete</button>'
      ];
    });
    $('keys').innerHTML = table(['Name', 'Value', 'Team', 'Budget', 'RPM', 'Routes', 'State', ''], rows);
    fillTeams();
  } catch (e) {
    $('keys').innerHTML = '<p class="err">' + esc(e.message) + '</p>';
  }
}

async function createKey() {
  const body = {
    name: $('k-name').value.trim(),
    value: $('k-value').value.trim(),
    team: $('k-team').value,
    budget_usd: Number($('k-budget').value || 0),
    rate_limit_rpm: Number($('k-rpm').value || 0),
    allowed_routes: $('k-routes').value.split(',').map(s => s.trim()).filter(Boolean)
  };
  try {
    await request('/admin/v1/keys', { method: 'POST', body: JSON.stringify(body) }, true);
    $('k-msg').textContent = 'Key created.';
    $('k-name').value = ''; $('k-value').value = '';
    loadKeys();
  } catch (e) {
    $('k-msg').textContent = e.message;
  }
}

async function toggleKey(name) {
  const k = Object.assign({}, cachedKeys[name]);
  if (!k.name) return;
  k.disabled = !k.disabled;
  try {
    await request('/admin/v1/keys/' + encodeURIComponent(name), { method: 'PUT', body: JSON.stringify(k) }, true);
    loadKeys();
  } catch (e) { $('keys').innerHTML = '<p class="err">' + esc(e.message) + '</p>'; }
}

async function deleteKey(name) {
  try {
    await request('/admin/v1/keys/' + encodeURIComponent(name), { method: 'DELETE' }, true);
    loadKeys();
  } catch (e) { $('keys').innerHTML = '<p class="err">' + esc(e.message) + '</p>'; }
}

async function loadTeams() {
  try {
    const res = (await request('/admin/v1/teams', {}, true)).body;
    const rows = (res.data || []).map(t => [
      '<code>' + esc(t.name) + '</code>', t.budget_usd ? money(t.budget_usd) : '—', t.rate_limit_rpm || '—',
      '<button class="danger" onclick="deleteTeam(\'' + esc(t.name) + '\')">Delete</button>'
    ]);
    $('teams').innerHTML = table(['Team', 'Daily budget', 'RPM', ''], rows);
  } catch (e) {
    $('teams').innerHTML = '<p class="err">' + esc(e.message) + '</p>';
  }
}

async function createTeam() {
  const body = {
    name: $('t-name').value.trim(),
    budget_usd: Number($('t-budget').value || 0),
    rate_limit_rpm: Number($('t-rpm').value || 0)
  };
  try {
    await request('/admin/v1/teams', { method: 'POST', body: JSON.stringify(body) }, true);
    $('t-name').value = '';
    loadTeams();
  } catch (e) { $('teams').innerHTML = '<p class="err">' + esc(e.message) + '</p>'; }
}

async function deleteTeam(name) {
  try {
    await request('/admin/v1/teams/' + encodeURIComponent(name), { method: 'DELETE' }, true);
    loadTeams();
  } catch (e) { $('teams').innerHTML = '<p class="err">' + esc(e.message) + '</p>'; }
}

async function loadCluster() {
  try {
    const c = (await request('/admin/v1/cluster', {}, true)).body;
    $('cluster').innerHTML = table(
      ['Node', 'Address', 'Version', 'Started', 'Last seen'],
      (c.nodes || []).map(n => [esc(n.id), esc(n.addr), esc(n.version), esc(n.started_at), esc(n.last_seen)]));
    const m = (await request('/admin/v1/mcp', {}, true)).body;
    $('mcp').innerHTML = m.enabled
      ? '<p>Servers: ' + (m.servers || []).map(esc).join(', ') + '</p>' +
        table(['Tool', 'Description'], (m.tools || []).map(t => ['<code>' + esc(t.name) + '</code>', esc(t.description || '')]))
      : 'MCP is not enabled.';
    const p = (await request('/admin/v1/plugins', {}, true)).body;
    $('plugins').textContent = (p.plugins || []).length ? p.plugins.join(', ') : 'No plugins configured.';
  } catch (e) {
    $('cluster').innerHTML = '<p class="err">' + esc(e.message) + '</p>';
  }
}

show('chat');
loadInfo();
</script>
</body>
</html>
`
