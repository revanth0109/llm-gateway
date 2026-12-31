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
<link rel="preconnect" href="https://fonts.googleapis.com">
<link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
<link href="https://fonts.googleapis.com/css2?family=Inter:wght@400;500;600;700&family=Spline+Sans+Mono:wght@400;500&display=swap" rel="stylesheet">
<script>
try {
  var savedTheme = localStorage.getItem('gw_theme');
  if (savedTheme) document.documentElement.dataset.theme = savedTheme;
} catch (e) {}
</script>
<style>
  :root {
    --font-sans: "Inter", ui-sans-serif, system-ui, -apple-system, "Segoe UI", Roboto, sans-serif;
    --mono: "Spline Sans Mono", ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
    --bg: #f8fafc;
    --surface: #ffffff;
    --surface-2: #f8fafc;
    --surface-3: #f1f5f9;
    --border: #e2e8f0;
    --text: #0f172a;
    --muted: #64748b;
    --accent: #4f46e5;
    --accent-solid: #4f46e5;
    --accent-hover: #4338ca;
    --accent-on: #ffffff;
    --accent-soft: #eef2ff;
    --accent-text: #3730a3;
    --good: #166534;
    --good-bg: #dcfce7;
    --warn: #92400e;
    --warn-bg: #fef3c7;
    --bad: #991b1b;
    --bad-bg: #fee2e2;
    --sidebar: #0f172a;
    --sidebar-text: #f8fafc;
    --sidebar-muted: #94a3b8;
    --sidebar-active: #1e293b;
    --sidebar-border: #1e293b;
    --shadow: 0 1px 2px rgba(15, 23, 42, 0.05);
    --chart-a: #4f46e5;
    --chart-b: #06b6d4;
  }
  html[data-theme="dark"] {
    --bg: #0b1120;
    --surface: #111827;
    --surface-2: #0f172a;
    --surface-3: #1e293b;
    --border: #1e293b;
    --text: #f8fafc;
    --muted: #94a3b8;
    --accent: #818cf8;
    --accent-solid: #818cf8;
    --accent-hover: #a5b4fc;
    --accent-on: #1e1b4b;
    --accent-soft: #312e81;
    --accent-text: #e0e7ff;
    --good: #4ade80;
    --good-bg: rgba(34, 197, 94, 0.16);
    --warn: #fbbf24;
    --warn-bg: rgba(245, 158, 11, 0.15);
    --bad: #f87171;
    --bad-bg: rgba(239, 68, 68, 0.15);
    --sidebar: #0f172a;
    --sidebar-text: #f8fafc;
    --sidebar-muted: #94a3b8;
    --sidebar-active: #1e293b;
    --sidebar-border: #1e293b;
    --shadow: 0 1px 2px rgba(0, 0, 0, 0.35);
  }
  @media (prefers-color-scheme: dark) {
    html:not([data-theme="light"]) {
      --bg: #0b1120;
      --surface: #111827;
      --surface-2: #0f172a;
      --surface-3: #1e293b;
      --border: #1e293b;
      --text: #f8fafc;
      --muted: #94a3b8;
      --accent: #818cf8;
      --accent-solid: #818cf8;
      --accent-hover: #a5b4fc;
      --accent-on: #1e1b4b;
      --accent-soft: #312e81;
      --accent-text: #e0e7ff;
      --good: #4ade80;
      --good-bg: rgba(34, 197, 94, 0.16);
      --warn: #fbbf24;
      --warn-bg: rgba(245, 158, 11, 0.15);
      --bad: #f87171;
      --bad-bg: rgba(239, 68, 68, 0.15);
      --sidebar: #0f172a;
      --sidebar-text: #f8fafc;
      --sidebar-muted: #94a3b8;
      --sidebar-active: #1e293b;
      --sidebar-border: #1e293b;
      --shadow: 0 1px 2px rgba(0, 0, 0, 0.35);
    }
  }
  * { box-sizing: border-box; }
  [hidden] { display: none !important; }
  html, body { margin: 0; padding: 0; }
  body {
    font-family: var(--font-sans);
    background: var(--bg);
    color: var(--text);
    font-size: 13px;
    line-height: 1.5;
    -webkit-font-smoothing: antialiased;
  }
  h1, h2, h3 { margin: 0; letter-spacing: -0.015em; }
  h1 { font-size: 20px; line-height: 26px; font-weight: 600; letter-spacing: -0.3px; }
  h3 { font-size: 15px; line-height: 20px; font-weight: 600; }
  code, .mono { font-family: var(--mono); font-size: 12px; word-break: break-all; }
  a { color: var(--accent-text); text-decoration: none; }
  a:hover { text-decoration: underline; }
  .app { display: flex; min-height: 100vh; }
  .sidebar {
    width: 240px;
    flex: none;
    background: var(--sidebar);
    color: var(--sidebar-text);
    padding: 0;
    display: flex;
    flex-direction: column;
    position: sticky;
    top: 0;
    height: 100vh;
    overflow-y: auto;
    border-right: 1px solid var(--sidebar-border);
  }
  .brand { display: flex; align-items: center; gap: 12px; padding: 18px 20px; border-bottom: 1px solid var(--sidebar-border); }
  .brand-mark {
    width: 32px; height: 32px; border-radius: 8px;
    background: #4f46e5;
    color: #fff; display: grid; place-items: center; flex: none;
    box-shadow: 0 1px 2px rgba(0, 0, 0, 0.25);
  }
  .brand-mark svg { width: 18px; height: 18px; }
  .brand-name { color: var(--sidebar-text); font-weight: 600; font-size: 13px; line-height: 1.2; }
  .brand-sub { color: var(--sidebar-muted); font-size: 12px; line-height: 1.2; }
  .nav { display: flex; flex-direction: column; gap: 2px; margin-top: 0; padding: 16px 12px; flex: 1; }
  .nav-label {
    color: var(--sidebar-muted); font-size: 11px; font-weight: 600;
    letter-spacing: 0.4px; text-transform: uppercase; padding: 18px 12px 4px;
  }
  .nav-item {
    display: flex; align-items: center; gap: 12px; width: 100%;
    border: 0; background: transparent; color: var(--sidebar-muted);
    font: inherit; font-size: 13px; line-height: 18px; font-weight: 500;
    padding: 8px 12px; border-radius: 8px; cursor: pointer; text-align: left;
    transition: background 0.12s ease, color 0.12s ease;
  }
  .nav-item svg { width: 18px; height: 18px; flex: none; opacity: 1; }
  .nav-item:hover { background: var(--sidebar-active); color: var(--sidebar-text); }
  .nav-item.active { background: var(--sidebar-active); color: var(--sidebar-text); }
  .nav-item.active svg { opacity: 1; color: var(--sidebar-text); }
  .sidebar-foot {
    margin-top: auto; padding: 16px 20px;
    border-top: 1px solid var(--sidebar-border);
    display: flex; flex-direction: column; gap: 12px;
  }
  .conn { display: flex; align-items: center; gap: 12px; padding: 0; }
  .dot {
    width: 8px; height: 8px; border-radius: 50%; flex: none;
    background: #16a34a; box-shadow: 0 0 0 3px rgba(22, 163, 74, 0.14);
  }
  .dot.off { background: #f59e0b; box-shadow: 0 0 0 3px rgba(245, 158, 11, 0.16); }
  .dot.bad { background: #f87171; box-shadow: 0 0 0 3px rgba(248, 113, 113, 0.16); }
  .conn-title { color: var(--sidebar-text); font-size: 12px; line-height: 1.2; font-weight: 500; }
  .conn-sub { color: var(--sidebar-muted); font-size: 12px; line-height: 1.2; }
  .identity { padding: 0; font-size: 12px; }
  .identity a { color: #a5b4fc; }
  .user-box { display: flex; align-items: center; gap: 9px; }
  .user-avatar {
    width: 30px; height: 30px; border-radius: 50%; flex: none;
    background: rgba(99, 102, 241, 0.35); color: #e0e7ff;
    display: grid; place-items: center; font-weight: 700; font-size: 0.78rem;
  }
  .user-name { color: #e2e8f0; font-weight: 600; font-size: 0.76rem; max-width: 160px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .user-sub { color: var(--sidebar-muted); font-size: 0.7rem; }
  .main { flex: 1; min-width: 0; display: flex; flex-direction: column; }
  .topbar {
    display: flex; align-items: center; justify-content: space-between;
    gap: 16px; padding: 16px 24px; flex-wrap: wrap;
    background: var(--surface); border-bottom: 1px solid var(--border);
  }
  .sub { margin: 4px 0 0; color: var(--muted); font-size: 13px; line-height: 20px; }
  .top-actions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .content { padding: 24px; max-width: 1400px; width: 100%; }
  .page { display: none; }
  .page.active { display: block; animation: fade 0.18s ease; }
  @keyframes fade { from { opacity: 0.35; transform: translateY(2px); } to { opacity: 1; transform: none; } }
  .btn {
    display: inline-flex; align-items: center; justify-content: center; gap: 8px;
    border: 1px solid var(--border); background: var(--surface); color: var(--text);
    border-radius: 8px; padding: 8px 12px; font: inherit; font-size: 13px; line-height: 18px;
    font-weight: 500; cursor: pointer; white-space: nowrap; box-shadow: 0 1px 2px rgba(15, 23, 42, 0.05);
    transition: border-color 0.12s ease, color 0.12s ease, background 0.12s ease;
  }
  .btn svg { width: 16px; height: 16px; }
  .btn:hover { background: var(--surface-2); border-color: var(--border); color: var(--text); }
  .btn.primary { background: var(--accent-solid); border-color: var(--accent-solid); color: var(--accent-on); }
  .btn.primary:hover { background: var(--accent-hover); border-color: var(--accent-hover); color: var(--accent-on); }
  .btn.ghost { background: transparent; box-shadow: none; }
  .btn.ghost:hover { background: var(--surface-2); }
  .btn.danger { color: var(--bad); }
  .btn.danger:hover { border-color: var(--bad); color: var(--bad); }
  .btn.sm { padding: 5px 9px; font-size: 12px; border-radius: 7px; box-shadow: none; }
  .btn:disabled { opacity: 0.6; cursor: not-allowed; }
  .link-btn { border: 0; background: none; color: var(--accent-text); font: inherit; font-size: 12px; font-weight: 500; cursor: pointer; padding: 0; white-space: nowrap; }
  .link-btn:hover { text-decoration: underline; }
  .icon-btn {
    width: 36px; height: 36px; display: grid; place-items: center;
    border: 1px solid var(--border); background: var(--surface); color: var(--muted);
    border-radius: 8px; cursor: pointer; box-shadow: 0 1px 2px rgba(15, 23, 42, 0.05);
  }
  .icon-btn:hover { background: var(--surface-2); color: var(--text); border-color: var(--border); }
  .icon-btn svg { width: 18px; height: 18px; }
  .icon-sun { display: none; }
  html[data-theme="dark"] .icon-sun { display: block; }
  html[data-theme="dark"] .icon-moon { display: none; }
  @media (prefers-color-scheme: dark) {
    html:not([data-theme="light"]) .icon-sun { display: block; }
    html:not([data-theme="light"]) .icon-moon { display: none; }
  }
  .card {
    background: var(--surface); border: 1px solid var(--border);
    border-radius: 14px; box-shadow: var(--shadow); padding: 20px;
  }
  .card.flush { padding: 0; overflow: hidden; }
  .card-head {
    display: flex; align-items: center; justify-content: space-between; gap: 12px;
    padding: 16px 20px; border-bottom: 1px solid var(--border);
  }
  .card-head h3 { font-size: 15px; line-height: 20px; }
  .card-title { display: flex; flex-direction: column; gap: 4px; min-width: 0; }
  .card-title h3 { font-size: 15px; line-height: 20px; font-weight: 600; }
  .card-title p { margin: 0; font-size: 12px; line-height: 16px; color: var(--muted); }
  .card-head-inline { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; margin-bottom: 16px; }
  .card + .card { margin-top: 0; }
  .stats { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 16px; margin-bottom: 20px; }
  .stat { padding: 20px; display: flex; flex-direction: column; gap: 12px; }
  .stat-top { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; margin-bottom: 0; }
  .stat-label { color: var(--muted); font-size: 12px; line-height: 16px; font-weight: 500; text-transform: none; letter-spacing: 0; }
  .stat-icon {
    width: 36px; height: 36px; border-radius: 8px;
    background: var(--accent-soft); color: var(--accent-text);
    display: grid; place-items: center; flex: none;
  }
  .stat-icon.good { background: var(--good-bg); color: var(--good); }
  .stat-icon svg { width: 18px; height: 18px; }
  .stat-value { font-size: 28px; line-height: 34px; font-weight: 600; letter-spacing: -0.5px; font-variant-numeric: tabular-nums; }
  .stat-hint { color: var(--muted); font-size: 12px; line-height: 16px; margin-top: 0; }
  .grid-2 { display: grid; grid-template-columns: minmax(0, 1.15fr) minmax(0, 0.85fr); gap: 20px; align-items: start; }
  .grid-traffic { display: grid; grid-template-columns: minmax(0, 2fr) minmax(0, 1fr); gap: 20px; align-items: start; }
  .grid-meta { display: grid; grid-template-columns: minmax(0, 1.35fr) minmax(0, 1fr); gap: 20px; align-items: start; }
  .grid-2 > .card + .card, .grid-traffic > .card + .card, .grid-meta > .card + .card { margin-top: 0; }
  .notice {
    display: flex; align-items: center; justify-content: space-between; gap: 14px; flex-wrap: wrap;
    background: var(--accent-soft); border: 1px solid rgba(99, 102, 241, 0.25);
    color: var(--text); border-radius: 12px; padding: 12px 16px; margin-bottom: 20px; font-size: 13px;
  }
  .notice strong { color: var(--accent-text); margin-right: 6px; }
  .toolbar { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; margin-bottom: 16px; }
  .field { display: flex; flex-direction: column; gap: 6px; font-size: 12px; font-weight: 500; color: var(--muted); }
  .field.inline { flex-direction: row; align-items: center; gap: 8px; }
  .field.inline select { width: auto; }
  .form-row { display: flex; gap: 12px; align-items: flex-end; flex-wrap: wrap; }
  .form-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; align-items: end; }
  .between { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
  input, select, textarea {
    font: inherit; width: 100%; color: var(--text); background: var(--surface);
    border: 1px solid var(--border); border-radius: 8px; padding: 8px 12px;
  }
  .field input, .field select, .field textarea { font-size: 13px; font-weight: 400; }
  textarea { resize: vertical; min-height: 120px; line-height: 1.5; }
  input::placeholder, textarea::placeholder { color: var(--muted); opacity: 0.75; }
  input:focus-visible, select:focus-visible, textarea:focus-visible, button:focus-visible { outline: 2px solid var(--accent); outline-offset: 1px; }
  .table-wrap { overflow-x: auto; }
  table { width: 100%; border-collapse: collapse; font-size: 13px; }
  th {
    text-align: left; padding: 10px 12px; color: var(--muted);
    font-size: 12px; font-weight: 500; text-transform: none; letter-spacing: 0;
    background: var(--surface-2); border-bottom: 1px solid var(--border); white-space: nowrap;
  }
  td { padding: 12px; border-bottom: 1px solid var(--border); vertical-align: middle; white-space: nowrap; }
  tbody tr:last-child td { border-bottom: 0; }
  tbody tr:hover { background: var(--surface-2); }
  .badge {
    display: inline-flex; align-items: center; gap: 5px;
    padding: 2px 8px; border-radius: 999px; font-size: 12px; line-height: 16px; font-weight: 600; white-space: nowrap;
  }
  .badge.mono-badge { font-family: var(--mono); font-weight: 500; }
  .badge.good { background: var(--good-bg); color: var(--good); }
  .badge.warn { background: var(--warn-bg); color: var(--warn); }
  .badge.bad { background: var(--bad-bg); color: var(--bad); }
  .badge.neutral { background: var(--surface-3); color: var(--text); border: 0; }
  .badge.accent { background: var(--accent-soft); color: var(--accent-text); }
  .tag {
    display: inline-flex; align-items: center; padding: 2px 8px; border-radius: 6px;
    background: var(--surface-3); color: var(--text); font-family: var(--mono); font-size: 12px; line-height: 16px;
  }
  .t-mono { font-family: var(--mono); font-size: 12px; line-height: 16px; }
  .pill-dot { width: 8px; height: 8px; border-radius: 50%; background: #16a34a; display: inline-block; flex: none; }
  #ov-recent th:nth-child(6), #ov-recent th:nth-child(7), #ov-recent td:nth-child(6), #ov-recent td:nth-child(7),
  #logs th:nth-child(9), #logs th:nth-child(10), #logs td:nth-child(9), #logs td:nth-child(10),
  #u-days th:last-child, #u-days td:last-child { text-align: right; }
  #keys td { white-space: normal; }
  #keys td, #keys th { padding-left: 10px; padding-right: 10px; }
  #keys td:first-child { min-width: 170px; }
  #keys td:nth-child(2), #keys td:nth-child(3), #keys td:nth-child(4), #keys td:nth-child(5),
  #keys td:nth-child(6), #keys td:nth-child(8), #keys td:nth-child(9) { white-space: nowrap; }
  #budget-requests td { white-space: normal; }
  #budget-requests td:nth-child(2), #budget-requests td:nth-child(3), #budget-requests td:nth-child(5), #budget-requests td:nth-child(6) { white-space: nowrap; }
  #my-budget-requests td { white-space: normal; }
  #my-budget-requests td:nth-child(1), #my-budget-requests td:nth-child(2), #my-budget-requests td:nth-child(3), #my-budget-requests td:nth-child(5), #my-budget-requests td:nth-child(6) { white-space: nowrap; }
  #keys .row-actions { flex-wrap: nowrap; }
  #audit td { white-space: normal; }
  #audit td:nth-child(1), #audit td:nth-child(2), #audit td:nth-child(3), #audit td:nth-child(4) { white-space: nowrap; }
  .empty-state { padding: 28px 18px; text-align: center; color: var(--muted); font-size: 13px; }
  .empty-state.err, .err-box { color: var(--bad); }
  .muted { color: var(--muted); }
  .small { font-size: 12px; }
  .nowrap { white-space: nowrap; }
  .meta { color: var(--muted); font-size: 12px; text-align: right; }
  .text-ok { color: var(--good); }
  .text-err { color: var(--bad); }
  .row-actions { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .key-value { display: flex; align-items: center; gap: 6px; }
  .key-value code { white-space: nowrap; }
  .response { min-height: 230px; white-space: pre-wrap; word-break: break-word; line-height: 1.55; font-size: 0.92rem; }
  .response.muted { color: var(--muted); }
  .chart { padding: 0; }
  .bars { display: flex; align-items: flex-end; gap: 12px; height: 200px; padding-top: 4px; border-bottom: 1px solid var(--border); overflow-x: auto; }
  .bar-col { display: flex; flex-direction: column; align-items: center; justify-content: flex-end; gap: 5px; flex: 1; min-width: 24px; height: 100%; }
  .bar-val { font-family: var(--mono); font-size: 12px; line-height: 14px; color: var(--muted); font-variant-numeric: tabular-nums; }
  .bar-track { flex: 1; width: 100%; max-width: 32px; display: flex; align-items: flex-end; }
  .bar-fill { width: 100%; background: linear-gradient(180deg, var(--chart-b) 0%, var(--chart-a) 100%); border-radius: 6px 6px 0 0; min-height: 3px; }
  .bar-axis { display: flex; gap: 12px; padding-top: 8px; }
  .bar-axis span { flex: 1; min-width: 24px; text-align: center; font-size: 12px; color: var(--muted); white-space: nowrap; }
  .facts-list { display: flex; flex-direction: column; }
  .fact-row { display: flex; align-items: center; justify-content: space-between; gap: 12px; padding: 9px 0; border-bottom: 1px solid var(--border); font-size: 13px; }
  .fact-row:last-child { border-bottom: 0; }
  .card.flush .fact-row { padding: 12px 20px; }
  .node-list { display: flex; flex-direction: column; }
  .node-row { display: flex; align-items: center; justify-content: space-between; gap: 16px; padding: 12px 20px; border-bottom: 1px solid var(--border); flex-wrap: wrap; }
  .node-row:last-child { border-bottom: 0; }
  .node-left { display: flex; align-items: center; gap: 12px; min-width: 0; }
  .node-main { min-width: 0; }
  .node-meta { display: flex; align-items: center; gap: 16px; flex-wrap: wrap; justify-content: flex-end; }
  .facts { margin: 8px 0 0; padding-left: 18px; color: var(--muted); font-size: 13px; }
  .facts li { margin-bottom: 5px; }
  .chip-list { display: flex; gap: 6px; flex-wrap: wrap; }
  .codeblock {
    margin: 0; padding: 16px 20px; background: var(--surface-2); font-family: var(--mono);
    font-size: 12px; white-space: pre-wrap; word-break: break-word; color: var(--text);
  }
  .modal-backdrop {
    position: fixed; inset: 0; background: rgba(2, 6, 23, 0.55); backdrop-filter: blur(2px);
    display: flex; align-items: center; justify-content: center; padding: 18px; z-index: 50;
  }
  .modal {
    width: 100%; max-width: 460px; background: var(--surface); border: 1px solid var(--border);
    border-radius: 14px; padding: 20px; box-shadow: 0 24px 64px rgba(0, 0, 0, 0.35);
  }
  .modal-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; margin-bottom: 6px; }
  .modal p { margin: 0 0 14px; font-size: 0.82rem; }
  .modal .field { margin-bottom: 12px; }
  .modal-foot { display: flex; justify-content: flex-end; gap: 8px; margin-top: 16px; }
  .toast {
    position: fixed; right: 20px; bottom: 20px; z-index: 60;
    background: #0f172a; color: #f8fafc; border: 1px solid rgba(148, 163, 184, 0.25);
    padding: 10px 14px; border-radius: 10px; font-size: 0.82rem; box-shadow: 0 12px 32px rgba(0, 0, 0, 0.3);
  }
  @media (max-width: 1000px) {
    .stats { grid-template-columns: repeat(2, minmax(0, 1fr)); }
    .grid-2, .grid-traffic, .grid-meta { grid-template-columns: minmax(0, 1fr); }
    .form-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  }
  @media (max-width: 780px) {
    .app { flex-direction: column; }
    .sidebar { width: 100%; height: auto; position: static; padding: 0; border-right: 0; border-bottom: 1px solid var(--sidebar-border); }
    .brand { padding: 12px 14px; border-bottom: 0; }
    .nav { flex-direction: row; overflow-x: auto; margin-top: 0; padding: 8px 12px; }
    .nav-label { display: none; }
    .nav-item { width: auto; white-space: nowrap; }
    .sidebar-foot { margin-top: 0; padding: 10px 14px; flex-direction: row; align-items: center; justify-content: space-between; flex-wrap: wrap; }
    .topbar { padding: 14px 16px; }
    .content { padding: 16px 16px 36px; }
    .stats { grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); }
    .form-grid { grid-template-columns: minmax(0, 1fr); }
  }
</style>
</head>
<body>
<div class="app">
  <aside class="sidebar">
    <div class="brand">
      <div class="brand-mark">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
          <circle cx="12" cy="12" r="2.4"/><circle cx="5" cy="5" r="1.6"/><circle cx="19" cy="5" r="1.6"/><circle cx="5" cy="19" r="1.6"/><circle cx="19" cy="19" r="1.6"/><path d="m6.2 6.2 3.7 3.7m7.9-3.7-3.7 3.7m-7.9 7.9 3.7-3.7m7.9 3.7-3.7-3.7"/>
        </svg>
      </div>
      <div>
        <div class="brand-name">LLM Gateway</div>
        <div class="brand-sub">Console</div>
      </div>
    </div>
    <nav class="nav" aria-label="Main">
      <button class="nav-item active" data-page="overview" onclick="show('overview')">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="3" width="7" height="7" rx="1.6"/><rect x="14" y="3" width="7" height="7" rx="1.6"/><rect x="3" y="14" width="7" height="7" rx="1.6"/><rect x="14" y="14" width="7" height="7" rx="1.6"/></svg>
        Overview
      </button>
      <div class="nav-label">Operate</div>
      <button class="nav-item" data-page="playground" onclick="show('playground')">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M4 17l6-5-6-5M12 19h8"/></svg>
        Playground
      </button>
      <button class="nav-item" data-page="usage" onclick="show('usage')">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M4 20h16M7 20v-7M12 20V6M17 20v-4"/></svg>
        Usage
      </button>
      <button class="nav-item" data-page="logs" onclick="show('logs')">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01"/></svg>
        Logs
      </button>
      <div class="nav-label">Manage</div>
      <button class="nav-item" data-page="keys" onclick="show('keys')">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="7.5" cy="15.5" r="4.5"/><path d="M10.7 12.3 21 2m-4 4 3 3m-6 0 2 2"/></svg>
        Keys
      </button>
      <button class="nav-item" data-page="teams" onclick="show('teams')">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><path d="M22 21v-2a4 4 0 0 0-3-3.87M16 3.13a4 4 0 0 1 0 7.75"/></svg>
        Teams
      </button>
      <button class="nav-item" data-page="cluster" onclick="show('cluster')">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.01M7 16.5h.01"/></svg>
        Cluster and Tools
      </button>
      <button class="nav-item" data-page="system" onclick="show('system')">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33h.01a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82v.01a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z"/></svg>
        System
      </button>
    </nav>
    <div class="sidebar-foot">
      <div class="conn">
        <span class="dot" id="conn-dot"></span>
        <div>
          <div class="conn-title" id="conn-title">Gateway</div>
          <div class="conn-sub" id="conn-sub">Checking...</div>
        </div>
      </div>
      <div id="identity" class="identity"></div>
    </div>
  </aside>

  <main class="main">
    <header class="topbar">
      <div>
        <h1 id="page-title">Overview</h1>
        <p class="sub" id="page-sub">Traffic, spend and cluster status at a glance.</p>
      </div>
      <div class="top-actions">
        <button class="btn ghost" onclick="refresh(CURRENT)" title="Reload this page">
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12a9 9 0 1 1-2.64-6.36"/><path d="M21 3v6h-6"/></svg>
          Refresh
        </button>
        <button class="btn" onclick="openConn()" title="Set gateway and admin keys">
          <span class="pill-dot"></span>
          Connection
        </button>
        <button class="icon-btn" onclick="toggleTheme()" title="Switch light or dark theme" aria-label="Switch theme">
          <svg class="icon-moon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12.8A9 9 0 1 1 11.2 3a7 7 0 0 0 9.8 9.8z"/></svg>
          <svg class="icon-sun" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/></svg>
        </button>
      </div>
    </header>

    <div class="content">
      <section class="page active" id="page-overview">
        <div class="notice" id="ov-notice" hidden>
          <div><strong>Connect to get started.</strong>Add a gateway key to load traffic, and the admin key to manage keys, teams and cluster nodes.</div>
          <button class="btn sm primary" onclick="openConn()">Open connection</button>
        </div>
        <div class="stats">
          <div class="card stat">
            <div class="stat-top">
              <span class="stat-label">Requests</span>
              <span class="stat-icon"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M13 2 3 14h9l-1 8 10-12h-9l1-8z"/></svg></span>
            </div>
            <div class="stat-value" id="ov-requests">—</div>
            <div class="stat-hint" id="ov-requests-hint">Last 7 days</div>
          </div>
          <div class="card stat">
            <div class="stat-top">
              <span class="stat-label">Spend today</span>
              <span class="stat-icon"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="2" y="5" width="20" height="14" rx="2"/><path d="M2 10h20"/></svg></span>
            </div>
            <div class="stat-value" id="ov-spend">—</div>
            <div class="stat-hint" id="ov-spend-hint">Daily budget</div>
          </div>
          <div class="card stat">
            <div class="stat-top">
              <span class="stat-label">Cache hit rate</span>
              <span class="stat-icon"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="6" y="6" width="12" height="12" rx="2"/><path d="M9 9h6v6H9zM9 2v4M15 2v4M9 18v4M15 18v4M2 9h4M2 15h4M18 9h4M18 15h4"/></svg></span>
            </div>
            <div class="stat-value" id="ov-cache">—</div>
            <div class="stat-hint" id="ov-cache-hint">Exact and semantic hits</div>
          </div>
          <div class="card stat">
            <div class="stat-top">
              <span class="stat-label">Cluster nodes</span>
              <span class="stat-icon good"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.01M7 16.5h.01"/></svg></span>
            </div>
            <div class="stat-value" id="ov-nodes">—</div>
            <div class="stat-hint" id="ov-nodes-hint">Shared registry</div>
          </div>
        </div>
        <div class="grid-traffic">
          <div class="card flush">
            <div class="card-head">
              <div class="card-title">
                <h3>Recent requests</h3>
                <p>Live inference traces across active provider routes</p>
              </div>
              <button class="link-btn" onclick="show('logs')">View all logs</button>
            </div>
            <div id="ov-recent" class="empty-state">Loading...</div>
          </div>
          <div class="card">
            <div class="card-head-inline">
              <div class="card-title">
                <h3>Requests by day</h3>
                <p>Last 7 days volume</p>
              </div>
              <span class="muted small" id="ov-chart-total"></span>
            </div>
            <div class="chart" id="ov-chart"></div>
          </div>
        </div>
        <div class="grid-meta" style="margin-top:20px">
          <div class="card flush">
            <div class="card-head">
              <div class="card-title">
                <h3>Cluster</h3>
                <p>Nodes sharing gateway state</p>
              </div>
              <span class="muted small" id="ov-cluster-hint"></span>
            </div>
            <div id="ov-cluster"><div class="empty-state">Loading...</div></div>
          </div>
          <div class="card flush">
            <div class="card-head">
              <div class="card-title">
                <h3>Gateway features</h3>
                <p>Active runtime capabilities</p>
              </div>
            </div>
            <div id="ov-info"><div class="empty-state">Loading...</div></div>
          </div>
        </div>
      </section>

      <section class="page" id="page-playground">
        <div class="grid-2">
          <div class="card">
            <div class="form-row">
              <label class="field" style="flex:1; min-width:200px">
                Model
                <select id="chat-model"></select>
              </label>
              <label class="field" style="width:130px">
                Temperature
                <input id="chat-temp" type="number" min="0" max="2" step="0.1" value="0.7">
              </label>
            </div>
            <label class="field" style="margin-top:14px">
              Message
              <textarea id="chat-msg" placeholder="Write a message to test a route..."></textarea>
            </label>
            <div class="between" style="margin-top:12px">
              <span class="muted small" id="chat-hint">Enter a gateway key to load models.</span>
              <div class="row-actions">
                <button class="btn ghost" onclick="clearChat()">Clear</button>
                <button class="btn primary" id="send-btn" onclick="sendChat()">Send request</button>
              </div>
            </div>
          </div>
          <div class="card">
            <div class="card-head-inline">
              <h3>Response</h3>
              <span class="meta" id="chat-meta"></span>
            </div>
            <div class="response muted" id="chat-out">The model reply will show here.</div>
          </div>
        </div>
      </section>

      <section class="page" id="page-usage">
        <div class="toolbar">
          <label class="field inline">
            Range
            <select id="usage-days" onchange="loadUsage()">
              <option value="7">Last 7 days</option>
              <option value="14">Last 14 days</option>
              <option value="30">Last 30 days</option>
            </select>
          </label>
          <span class="muted small" id="u-range"></span>
        </div>
        <div class="stats">
          <div class="card stat">
            <div class="stat-top"><span class="stat-label">Requests</span></div>
            <div class="stat-value" id="u-requests">—</div>
            <div class="stat-hint" id="u-requests-hint">Selected range</div>
          </div>
          <div class="card stat">
            <div class="stat-top"><span class="stat-label">Spend today</span></div>
            <div class="stat-value" id="u-spend">—</div>
            <div class="stat-hint" id="u-spend-hint">Daily budget</div>
          </div>
          <div class="card stat">
            <div class="stat-top"><span class="stat-label">Total cost</span></div>
            <div class="stat-value" id="u-total">—</div>
            <div class="stat-hint" id="u-total-hint">All recorded usage</div>
          </div>
          <div class="card stat">
            <div class="stat-top"><span class="stat-label">Cache hit rate</span></div>
            <div class="stat-value" id="u-cache">—</div>
            <div class="stat-hint" id="u-cache-hint">Exact and semantic hits</div>
          </div>
        </div>
        <div class="grid-2">
          <div class="card">
            <div class="card-head-inline">
              <div class="card-title">
                <h3>Requests by day</h3>
                <p>Selected range volume</p>
              </div>
              <span class="muted small" id="u-chart-total"></span>
            </div>
            <div class="chart" id="u-chart"></div>
          </div>
          <div class="card flush">
            <div class="card-head">
              <div class="card-title">
                <h3>Daily breakdown</h3>
                <p>Requests, tokens and cost by day</p>
              </div>
            </div>
            <div id="u-days" class="empty-state">Loading...</div>
          </div>
        </div>
        <div class="card" style="margin-top:20px">
          <div class="card-head-inline">
            <div class="card-title">
              <h3>Request a budget increase</h3>
              <p>Ask an admin to raise the daily or monthly budget of your key or team. Give a clear reason.</p>
            </div>
            <span class="muted small" id="br-msg"></span>
          </div>
          <div class="form-grid">
            <label class="field">Apply to<select id="br-scope"><option value="key">My key</option><option value="team" hidden>My team</option></select></label>
            <label class="field">New daily budget (USD)<input id="br-daily" type="number" min="0" step="0.01" placeholder="Blank = no change"></label>
            <label class="field">New monthly budget (USD)<input id="br-monthly" type="number" min="0" step="0.01" placeholder="Blank = no change"></label>
            <label class="field">Reason<input id="br-reason" placeholder="Why do you need a higher budget?"></label>
          </div>
          <div style="margin-top:14px">
            <button class="btn primary" onclick="createBudgetRequest()">Send request</button>
          </div>
          <div id="my-budget-requests" style="margin-top:18px" class="empty-state">No budget requests yet.</div>
        </div>
      </section>

      <section class="page" id="page-logs">
        <div class="toolbar">
          <label class="field inline">
            Rows
            <select id="logs-limit" onchange="loadLogs()">
              <option value="25">25</option>
              <option value="50">50</option>
              <option value="100">100</option>
            </select>
          </label>
        </div>
        <div class="card flush">
          <div class="card-head">
            <div class="card-title">
              <h3>Request log</h3>
              <p>Newest requests first</p>
            </div>
            <span class="muted small" id="logs-count"></span>
          </div>
          <div id="logs" class="empty-state">Loading...</div>
        </div>
      </section>

      <section class="page" id="page-keys">
        <div class="card" style="margin-bottom:20px">
          <div class="card-head-inline">
            <h3>Create key</h3>
            <span class="muted small" id="k-msg"></span>
          </div>
          <div class="form-grid">
            <label class="field">Name<input id="k-name" placeholder="e.g. mobile-app"></label>
            <label class="field">Key value<input id="k-value" placeholder="Leave blank to generate"></label>
            <label class="field">Team<select id="k-team"></select></label>
            <label class="field">Daily budget (USD)<input id="k-budget" type="number" min="0" step="0.01" placeholder="0 = none"></label>
            <label class="field">Monthly budget (USD)<input id="k-monthly" type="number" min="0" step="0.01" placeholder="0 = none"></label>
            <label class="field">Rate limit (RPM)<input id="k-rpm" type="number" min="0" placeholder="0 = none"></label>
            <label class="field">Allowed routes<input id="k-routes" placeholder="fast, smart (blank = all)"></label>
            <label class="field">Expires at (optional)<input id="k-expires" placeholder="e.g. 2027-01-31T00:00:00Z"></label>
          </div>
          <div style="margin-top:14px">
            <button class="btn primary" onclick="createKey()">Create key</button>
          </div>
        </div>
        <div class="card flush">
          <div class="card-head">
            <div class="card-title">
              <h3>Virtual keys</h3>
              <p>Stored as SHA-256 hashes. Copy a new key at creation; it is not shown again.</p>
            </div>
            <span class="muted small" id="keys-count"></span>
          </div>
          <div id="keys" class="empty-state">Loading...</div>
        </div>
        <div class="card flush" style="margin-top:20px">
          <div class="card-head">
            <div class="card-title">
              <h3>Budget increase requests</h3>
              <p>Keys and teams ask for a higher daily or monthly budget with a reason. A pending request needs an admin decision.</p>
            </div>
            <button class="btn sm ghost" onclick="loadBudgetRequests()">Refresh</button>
          </div>
          <div id="budget-requests" class="empty-state">Loading...</div>
        </div>
      </section>

      <section class="page" id="page-teams">
        <div class="card" style="margin-bottom:20px">
          <div class="card-head-inline">
            <h3>Create team</h3>
            <span class="muted small" id="t-msg"></span>
          </div>
          <div class="form-grid">
            <label class="field">Team name<input id="t-name" placeholder="e.g. platform"></label>
            <label class="field">Daily budget (USD)<input id="t-budget" type="number" min="0" step="0.01" placeholder="0 = none"></label>
            <label class="field">Monthly budget (USD)<input id="t-monthly" type="number" min="0" step="0.01" placeholder="0 = none"></label>
            <label class="field">Rate limit (RPM)<input id="t-rpm" type="number" min="0" placeholder="0 = none"></label>
          </div>
          <div style="margin-top:14px">
            <button class="btn primary" onclick="createTeam()">Create team</button>
          </div>
        </div>
        <div class="card flush">
          <div class="card-head">
            <div class="card-title">
              <h3>Teams</h3>
              <p>Shared budgets and rate limits</p>
            </div>
            <span class="muted small" id="teams-count"></span>
          </div>
          <div id="teams" class="empty-state">Loading...</div>
        </div>
      </section>

      <section class="page" id="page-cluster">
        <div class="card flush" style="margin-bottom:20px">
          <div class="card-head">
            <div class="card-title">
              <h3>Cluster nodes</h3>
              <p>Nodes sharing gateway state</p>
            </div>
            <span class="muted small" id="cluster-hint"></span>
          </div>
          <div id="cluster" class="empty-state">Loading...</div>
        </div>
        <div class="grid-2">
          <div class="card">
            <div class="card-head-inline"><h3>MCP servers</h3></div>
            <div id="mcp" class="muted">Loading...</div>
          </div>
          <div class="card">
            <div class="card-head-inline"><h3>Plugins</h3></div>
            <div id="plugins" class="muted">Loading...</div>
          </div>
        </div>
      </section>

      <section class="page" id="page-system">
        <div class="grid-2">
          <div class="card">
            <div class="card-head-inline"><h3>Feature status</h3></div>
            <div id="sys-features" class="empty-state">Loading...</div>
          </div>
          <div class="card">
            <h3>About this console</h3>
            <p class="muted">The gateway serves this console at <code>/ui</code>. It calls only the gateway endpoints and keeps your connection keys in this browser.</p>
            <ul class="facts">
              <li>Gateway key: Playground, Usage, Logs and Overview traffic cards.</li>
              <li>Admin key: Keys, Teams and Cluster.</li>
              <li>With OIDC enabled, an admin session can replace the admin key.</li>
            </ul>
          </div>
        </div>
        <div class="card flush" style="margin-top:20px">
          <div class="card-head">
            <div class="card-title">
              <h3>Admin audit</h3>
              <p>Recent key, team and config changes</p>
            </div>
            <button class="btn sm ghost" onclick="loadAudit()">Refresh</button>
          </div>
          <div id="audit" class="empty-state">Loading...</div>
        </div>
        <div class="card flush" style="margin-top:20px">
          <div class="card-head">
            <h3>Raw system info</h3>
            <button class="btn sm ghost" onclick="loadInfo()">Refresh</button>
          </div>
          <pre id="info" class="codeblock">Loading...</pre>
        </div>
      </section>
    </div>
  </main>
</div>

<div class="modal-backdrop" id="conn-modal" hidden onclick="if (event.target === this) closeConn()">
  <div class="modal" role="dialog" aria-modal="true" aria-labelledby="conn-title">
    <div class="modal-head">
      <h2 id="conn-title" style="font-size:1.05rem">Connection</h2>
      <button class="icon-btn" onclick="closeConn()" aria-label="Close" style="width:30px;height:30px">×</button>
    </div>
    <p class="muted">Keys stay in this browser only. The gateway key is used for models, usage and logs. The admin key is used for keys, teams and cluster data.</p>
    <label class="field">
      Gateway key
      <input id="gw-key" type="password" placeholder="sk-gw-..." autocomplete="off">
    </label>
    <label class="field">
      Admin key
      <input id="admin-key" type="password" placeholder="Admin key" autocomplete="off">
    </label>
    <div class="modal-foot">
      <button class="btn ghost" onclick="clearConn()">Clear</button>
      <button class="btn primary" onclick="saveConn()">Save and refresh</button>
    </div>
  </div>
</div>
<div id="toast" class="toast" hidden></div>

<script>
const $ = id => document.getElementById(id);
const PAGES = {
  overview: ['Overview', 'Traffic, spend and cluster status at a glance.'],
  playground: ['Playground', 'Send a test request through a gateway route.'],
  usage: ['Usage', 'Requests, tokens, cache hits and cost for the selected range.'],
  logs: ['Logs', 'Recent requests handled by this gateway.'],
  keys: ['Keys', 'Create and manage virtual gateway keys.'],
  teams: ['Teams', 'Group keys and set shared budgets and limits.'],
  cluster: ['Cluster and Tools', 'Nodes sharing this Redis, MCP servers and webhook plugins.'],
  system: ['System', 'Feature status and gateway information.']
};
let CURRENT = 'overview';
let INFO = {};
let HEALTH = null;
let cachedKeys = {};
let MY_TEAM = '';
let toastTimer = null;

for (const id of ['gw-key', 'admin-key']) {
  const saved = localStorage.getItem('gw_' + id);
  if (saved) $(id).value = saved;
}

function esc(v) {
  return String(v ?? '').replace(/[&<>"']/g, c => ({'&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'}[c]));
}
function money(v) { return '$' + Number(v || 0).toFixed(4); }
function fmtTime(at) {
  if (!at) return '—';
  const d = new Date(at);
  if (isNaN(d.getTime())) return String(at);
  return d.toLocaleTimeString([], {hour: '2-digit', minute: '2-digit', second: '2-digit'});
}
function fmtDateTime(at) {
  if (!at) return '—';
  const d = new Date(at);
  if (isNaN(d.getTime())) return String(at);
  const p = n => String(n).padStart(2, '0');
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':' + p(d.getMinutes());
}
function errorText(e) { return String(e && e.message ? e.message : e); }

function toast(msg) {
  const el = $('toast');
  el.textContent = msg;
  el.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { el.hidden = true; }, 2200);
}

function table(headers, rows) {
  if (!rows.length) return '<div class="empty-state">No rows.</div>';
  const h = headers.map(x => '<th>' + esc(x) + '</th>').join('');
  const b = rows.map(r => '<tr>' + r.map(c => '<td>' + c + '</td>').join('') + '</tr>').join('');
  return '<div class="table-wrap"><table><thead><tr>' + h + '</tr></thead><tbody>' + b + '</tbody></table></div>';
}

function cacheBadge(c) {
  if (c === 'hit' || c === 'semantic') return '<span class="badge accent">' + esc(c) + '</span>';
  if (c === 'miss') return '<span class="badge neutral">miss</span>';
  return '<span class="badge neutral">' + esc(c || '—') + '</span>';
}
function statusBadge(status) {
  const code = Number(status || 0);
  const cls = code >= 400 ? 'bad' : (code >= 200 && code < 300 ? 'good' : 'neutral');
  return '<span class="badge mono-badge ' + cls + '">' + esc(status) + '</span>';
}
function bindActions(root, actions) {
  for (const b of root.querySelectorAll('button[data-action]')) {
    const fn = actions[b.dataset.action];
    if (fn) b.onclick = () => fn(b.dataset.name);
  }
}
function needKey(msg) {
  return '<div class="empty-state">' + esc(msg) + '<br><button class="btn sm" style="margin-top:10px" onclick="openConn()">Open connection</button></div>';
}
function errorBlock(e, admin) {
  const m = errorText(e);
  if (m.indexOf('401') === 0) {
    return needKey(admin ? 'Set the admin key in Connection to manage this.' : 'Set your gateway key in Connection to load this data.');
  }
  return '<div class="empty-state err">' + esc(m) + '</div>';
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
  if (!res.ok) {
    const msg = body && body.error ? body.error.message : (typeof body === 'string' && body ? body : res.statusText);
    throw new Error(res.status + ': ' + msg);
  }
  return { body, headers: res.headers };
}

function openConn() {
  $('conn-modal').hidden = false;
  $('gw-key').focus();
}
function closeConn() { $('conn-modal').hidden = true; }
function saveConn() {
  for (const id of ['gw-key', 'admin-key']) {
    const v = $(id).value.trim();
    $(id).value = v;
    if (v) localStorage.setItem('gw_' + id, v); else localStorage.removeItem('gw_' + id);
  }
  closeConn();
  updateConnUI();
  toast('Connection saved');
  refresh(CURRENT);
}
function clearConn() {
  for (const id of ['gw-key', 'admin-key']) {
    $(id).value = '';
    localStorage.removeItem('gw_' + id);
  }
  closeConn();
  updateConnUI();
  toast('Connection cleared');
  refresh(CURRENT);
}
function updateConnUI() {
  const hasGw = !!$('gw-key').value.trim();
  const hasAdm = !!$('admin-key').value.trim();
  const dot = $('conn-dot');
  dot.className = 'dot' + (HEALTH === false ? ' bad' : (hasGw && hasAdm ? '' : ' off'));
  $('conn-title').textContent = HEALTH === false ? 'Gateway Offline' : 'Gateway Online';
  if (HEALTH === false) $('conn-sub').textContent = 'check the gateway';
  else if (HEALTH === true) $('conn-sub').textContent = hasGw ? (hasAdm ? 'admin ready' : 'gateway key set') : 'no gateway key';
  else $('conn-sub').textContent = hasGw ? 'keys saved' : 'no key set';
}
async function loadHealth() {
  try {
    const r = await fetch('/healthz');
    const h = await r.json();
    HEALTH = r.ok && h.status === 'ok';
  } catch (e) {
    HEALTH = false;
  }
  updateConnUI();
}
function toggleTheme() {
  const root = document.documentElement;
  const dark = root.dataset.theme ? root.dataset.theme === 'dark' : (window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches);
  const next = dark ? 'light' : 'dark';
  root.dataset.theme = next;
  try { localStorage.setItem('gw_theme', next); } catch (e) {}
}

function show(page) {
  if (!PAGES[page]) page = 'overview';
  CURRENT = page;
  for (const key of Object.keys(PAGES)) {
    $('page-' + key).classList.toggle('active', key === page);
    document.querySelector('nav button[data-page="' + key + '"]').classList.toggle('active', key === page);
  }
  $('page-title').textContent = PAGES[page][0];
  $('page-sub').textContent = PAGES[page][1];
  refresh(page);
}
function refresh(page) {
  if (page === 'overview') { loadHealth(); loadOverview(); loadInfo(); }
  if (page === 'playground') loadModels();
  if (page === 'usage') { loadUsage(); loadMyBudgetRequests(); }
  if (page === 'logs') loadLogs();
  if (page === 'keys') loadKeys();
  if (page === 'teams') { loadTeams(); fillTeams(); }
  if (page === 'cluster') loadCluster();
  if (page === 'system') { loadInfo(); loadAudit(); }
}
function setStat(id, value, hint) {
  $(id).textContent = value;
  $(id + '-hint').textContent = hint;
}

function dayLabel(day) {
  const d = new Date(String(day) + 'T00:00:00');
  if (!isNaN(d.getTime())) return d.toLocaleDateString([], {weekday: 'short'});
  return String(day).slice(5);
}
function renderChart(el, days) {
  const list = (days || []).slice().sort((a, b) => a.day < b.day ? -1 : 1);
  const totals = list.reduce((s, d) => s + (d.requests || 0), 0);
  if (!list.length || !totals) {
    el.innerHTML = '<div class="empty-state">No traffic in this range yet.</div>';
    return;
  }
  const max = Math.max(1, ...list.map(d => d.requests || 0));
  el.innerHTML = '<div class="bars">' + list.map(d => {
    const h = d.requests ? Math.max(6, Math.round(d.requests / max * 100)) : 2;
    return '<div class="bar-col" title="' + esc(d.day) + ': ' + (d.requests || 0) + ' requests">' +
      '<div class="bar-val">' + (d.requests || 0) + '</div>' +
      '<div class="bar-track"><div class="bar-fill" style="height:' + h + '%"></div></div>' +
      '</div>';
  }).join('') + '</div>' +
  '<div class="bar-axis">' + list.map(d => '<span>' + esc(dayLabel(d.day)) + '</span>').join('') + '</div>';
}

function nodeRows(nodes) {
  return '<div class="node-list">' + nodes.map(n =>
    '<div class="node-row"><div class="node-left"><span class="dot"></span>' +
    '<div class="node-main"><div class="t-mono">' + esc(n.id) + '</div>' +
    '<div class="t-mono muted">' + esc(n.addr) + '</div></div></div>' +
    '<div class="node-meta"><span class="tag">' + esc(n.version || 'dev') + '</span>' +
    '<span class="muted small">last seen ' + esc(fmtTime(n.last_seen)) + '</span></div></div>').join('') + '</div>';
}

function factRow(label, value, cls, tag) {
  const right = tag ? '<span class="tag">' + esc(value) + '</span>' : '<span class="badge ' + cls + '">' + esc(value) + '</span>';
  return '<div class="fact-row"><span>' + esc(label) + '</span>' + right + '</div>';
}
function featureRows(info) {
  const plugins = info.plugins || [];
  return '<div class="facts-list">' +
    factRow('Auth required', info.auth ? 'Enabled' : 'Open', info.auth ? 'good' : 'neutral', false) +
    factRow('Admin API', info.admin ? 'Enabled' : 'Not configured', info.admin ? 'good' : 'warn', false) +
    factRow('OIDC sign-in', info.oidc ? 'Active' : 'Off', info.oidc ? 'accent' : 'neutral', false) +
    factRow('MCP tools', info.mcp ? 'Active' : 'Off', info.mcp ? 'accent' : 'neutral', false) +
    factRow('Cluster sharing', info.cluster ? 'On' : 'Off', info.cluster ? 'good' : 'neutral', false) +
    factRow('Webhook plugins', plugins.length ? plugins.join(', ') : 'None', 'neutral', plugins.length > 0) +
    '</div>';
}
function overviewInfoRows(info) {
  const plugins = info.plugins || [];
  return '<div class="facts-list">' +
    factRow('Auth required', info.auth ? 'Enabled' : 'Open', info.auth ? 'good' : 'neutral', false) +
    factRow('Admin API', info.admin ? 'Enabled' : 'Not configured', info.admin ? 'good' : 'warn', false) +
    factRow('OIDC sign-in', info.oidc ? 'Active' : 'Off', info.oidc ? 'accent' : 'neutral', false) +
    factRow('MCP tools', info.mcp ? 'Active' : 'Off', info.mcp ? 'accent' : 'neutral', false) +
    factRow('Webhook plugins', plugins.length ? plugins.join(', ') : 'None', 'neutral', plugins.length > 0) +
    '</div>';
}

async function loadInfo() {
  try {
    INFO = (await request('/api/info')).body;
    $('info').textContent = JSON.stringify(INFO, null, 2);
    $('sys-features').className = '';
    $('sys-features').innerHTML = featureRows(INFO);
    $('ov-info').innerHTML = overviewInfoRows(INFO);
  } catch (e) {
    INFO = {};
    $('info').textContent = errorText(e);
    $('sys-features').className = '';
    $('sys-features').innerHTML = errorBlock(e, false);
    $('ov-info').innerHTML = '<div class="empty-state err">' + esc(errorText(e)) + '</div>';
  }
  const idEl = $('identity');
  if (INFO.oidc) {
    try {
      const me = (await request('/auth/me')).body;
      const label = me.email || me.sub || 'Signed in';
      idEl.innerHTML = '<div class="user-box"><div class="user-avatar">' + esc(label.slice(0, 1).toUpperCase()) + '</div>' +
        '<div><div class="user-name">' + esc(label) + '</div><div class="user-sub">' +
        (me.admin ? 'Admin session' : 'Signed in') + ' · <a href="/auth/logout">Sign out</a></div></div></div>';
    } catch (e) {
      idEl.innerHTML = '<a href="/auth/login">Sign in with SSO</a>';
    }
  } else {
    idEl.innerHTML = '';
  }
}

async function loadOverview() {
  const hasGw = !!$('gw-key').value.trim();
  const hasAdm = !!$('admin-key').value.trim();
  $('ov-notice').hidden = hasGw;
  const [usageR, logsR, clusterR] = await Promise.allSettled([
    hasGw ? request('/v1/usage?days=7') : Promise.reject(new Error('no gateway key')),
    hasGw ? request('/v1/logs?limit=8') : Promise.reject(new Error('no gateway key')),
    hasAdm ? request('/admin/v1/cluster', {}, true) : Promise.reject(new Error('no admin key'))
  ]);
  if (usageR.status === 'fulfilled') {
    const u = usageR.value.body;
    const days = u.days || [];
    const hits = days.reduce((s, d) => s + (d.cache_hits || 0), 0);
    const tokens = days.reduce((s, d) => s + (d.prompt_tokens || 0) + (d.completion_tokens || 0), 0);
    const reqs = u.total_requests || 0;
    setStat('ov-requests', reqs, 'Last 7 days · ' + tokens + ' tokens');
    const ovMonth = u.monthly_budget_usd > 0 ? ' · month ' + money(u.spent_month) + ' of ' + money(u.monthly_budget_usd) : '';
    setStat('ov-spend', money(u.spent_today), (u.budget_usd > 0 ? 'of ' + money(u.budget_usd) + ' daily budget' : 'No daily budget') + ovMonth);
    setStat('ov-cache', (reqs ? Math.round(hits / reqs * 100) : 0) + '%', hits + ' cache hits');
    $('ov-chart-total').textContent = reqs.toLocaleString() + ' total';
    renderChart($('ov-chart'), days);
  } else {
    const hint = hasGw ? 'Unavailable' : 'Set your gateway key';
    setStat('ov-requests', '—', hint);
    setStat('ov-spend', '—', hint);
    setStat('ov-cache', '—', hint);
    $('ov-chart-total').textContent = '';
    $('ov-chart').innerHTML = errorBlock(usageR.reason, false);
  }
  const recent = $('ov-recent');
  recent.className = '';
  if (logsR.status === 'fulfilled') {
    const rows = logsR.value.body.data || [];
    recent.innerHTML = rows.length ? table(
      ['Time', 'Route', 'Model', 'Cache', 'Status', 'Cost', 'Latency'],
      rows.map(r => [
        '<span class="t-mono">' + esc(fmtTime(r.at)) + '</span>',
        '<span class="t-mono">' + esc(r.route || '—') + '</span>',
        '<span class="t-mono">' + esc(r.model || '—') + '</span>',
        cacheBadge(r.cache), statusBadge(r.status),
        '<span class="t-mono">' + money(r.cost_usd) + '</span>',
        '<span class="t-mono">' + (r.latency_ms || 0) + ' ms</span>'
      ])
    ) : '<div class="empty-state">No requests yet. Send one from the Playground.</div>';
  } else {
    recent.innerHTML = hasGw ? errorBlock(logsR.reason, false) : needKey('Set your gateway key to see recent requests.');
  }
  const clusterEl = $('ov-cluster');
  if (clusterR.status === 'fulfilled') {
    const c = clusterR.value.body;
    const nodes = c.nodes || [];
    setStat('ov-nodes', nodes.length, c.enabled ? 'Nodes sharing this deployment' : 'Cluster sharing is off');
    $('ov-cluster-hint').innerHTML = c.enabled && nodes.length
      ? '<span class="badge good"><span class="pill-dot"></span>All healthy</span>'
      : '<span class="muted small">' + (c.enabled ? 'No nodes yet' : 'Cluster sharing off') + '</span>';
    clusterEl.innerHTML = nodes.length ? nodeRows(nodes) :
      '<div class="empty-state">' + (c.enabled ? 'No nodes registered yet.' : 'Cluster sharing is off in the gateway config.') + '</div>';
  } else {
    setStat('ov-nodes', '—', hasAdm ? 'Unavailable' : 'Set your admin key');
    $('ov-cluster-hint').innerHTML = '';
    clusterEl.innerHTML = hasAdm ? errorBlock(clusterR.reason, true) : needKey('Set the admin key in Connection to see cluster nodes.');
  }
}

async function loadModels() {
  const key = $('gw-key').value.trim();
  if (!key) {
    $('chat-model').innerHTML = '';
    $('chat-hint').textContent = 'Enter a gateway key to load models.';
    return;
  }
  try {
    const m = (await request('/v1/models')).body;
    const items = m.data || [];
    $('chat-model').innerHTML = items.map(x =>
      '<option value="' + esc(x.id) + '">' + esc(x.id) + (x.description ? ' — ' + esc(x.description) : '') + '</option>').join('');
    $('chat-hint').textContent = items.length + ' route' + (items.length === 1 ? '' : 's') + ' available';
  } catch (e) {
    $('chat-model').innerHTML = '';
    $('chat-hint').textContent = 'Cannot load models: ' + errorText(e);
  }
}
function clearChat() {
  $('chat-msg').value = '';
  $('chat-out').className = 'response muted';
  $('chat-out').textContent = 'The model reply will show here.';
  $('chat-meta').textContent = '';
  $('chat-msg').focus();
}
async function sendChat() {
  const msg = $('chat-msg').value.trim();
  if (!msg) { $('chat-msg').focus(); return; }
  const out = $('chat-out');
  out.className = 'response';
  out.textContent = 'Waiting for the reply...';
  $('chat-meta').textContent = '';
  $('send-btn').disabled = true;
  const started = performance.now();
  try {
    const temp = Number($('chat-temp').value);
    const body = {
      model: $('chat-model').value || 'auto',
      messages: [{ role: 'user', content: msg }]
    };
    if (!isNaN(temp)) body.temperature = temp;
    const res = await fetch('/v1/chat/completions', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'Authorization': 'Bearer ' + $('gw-key').value.trim() },
      body: JSON.stringify(body)
    });
    const text = await res.text();
    let data;
    try { data = JSON.parse(text); } catch { data = text; }
    if (!res.ok) throw new Error(res.status + ': ' + (data && data.error ? data.error.message : text));
    const reply = data.choices && data.choices[0] && data.choices[0].message ? data.choices[0].message.content : JSON.stringify(data);
    const ms = Math.round(performance.now() - started);
    out.textContent = reply;
    const parts = [];
    if (data.model) parts.push(data.model);
    parts.push(res.headers.get('X-Gateway-Cache') || 'no cache');
    parts.push('cost ' + (res.headers.get('X-Gateway-Cost-USD') || '?'));
    parts.push(ms + ' ms');
    $('chat-meta').textContent = parts.join(' · ');
  } catch (e) {
    out.className = 'response err-box';
    out.textContent = errorText(e);
  } finally {
    $('send-btn').disabled = false;
  }
}

async function loadUsage() {
  const days = $('usage-days').value;
  try {
    const u = (await request('/v1/usage?days=' + encodeURIComponent(days))).body;
    MY_TEAM = u.team || '';
    updateBudgetScope();
    const list = u.days || [];
    const hits = list.reduce((s, d) => s + (d.cache_hits || 0), 0);
    const reqs = u.total_requests || 0;
    setStat('u-requests', reqs, 'Last ' + days + ' days');
    const monthHint = u.monthly_budget_usd > 0 ? ' · month ' + money(u.spent_month) + ' of ' + money(u.monthly_budget_usd) : '';
    setStat('u-spend', money(u.spent_today), (u.budget_usd > 0 ? 'of ' + money(u.budget_usd) + ' daily budget' : 'No daily budget') + monthHint);
    setStat('u-total', money(u.total_cost_usd), 'Across ' + list.length + (list.length === 1 ? ' day' : ' days'));
    setStat('u-cache', (reqs ? Math.round(hits / reqs * 100) : 0) + '%', hits + ' cache hits');
    $('u-chart-total').textContent = reqs.toLocaleString() + ' total';
    renderChart($('u-chart'), list);
    $('u-range').textContent = 'Last ' + days + ' days';
    $('u-days').className = '';
    const sorted = list.slice().sort((a, b) => a.day < b.day ? -1 : 1);
    $('u-days').innerHTML = sorted.length ? table(
      ['Day', 'Requests', 'Cache hits', 'Errors', 'Tokens', 'Cost'],
      sorted.map(d => [esc(d.day), d.requests || 0, d.cache_hits || 0, d.errors || 0, (d.prompt_tokens || 0) + (d.completion_tokens || 0), money(d.cost_usd)])
    ) : '<div class="empty-state">No usage in this range.</div>';
  } catch (e) {
    const hint = $('gw-key').value.trim() ? '' : 'Set your gateway key';
    setStat('u-requests', '—', hint);
    setStat('u-spend', '—', hint);
    setStat('u-total', '—', hint);
    setStat('u-cache', '—', hint);
    $('u-chart').innerHTML = '';
    $('u-chart-total').textContent = '';
    $('u-range').textContent = '';
    $('u-days').className = '';
    $('u-days').innerHTML = errorBlock(e, false);
  }
}

async function loadLogs() {
  const limit = $('logs-limit').value;
  const el = $('logs');
  try {
    const logs = (await request('/v1/logs?limit=' + encodeURIComponent(limit))).body;
    const rows = logs.data || [];
    $('logs-count').textContent = rows.length + ' shown';
    el.className = '';
    el.innerHTML = rows.length ? table(
      ['Time', 'Request', 'Route', 'Model', 'Provider', 'Cache', 'Status', 'Tokens', 'Cost', 'Latency'],
      rows.map(r => [
        '<span class="t-mono">' + esc(fmtTime(r.at)) + '</span>',
        '<span class="t-mono">' + esc(r.request_id || '—') + '</span>',
        '<span class="t-mono">' + esc(r.route || '—') + '</span>',
        '<span class="t-mono">' + esc(r.model || '—') + '</span>',
        '<span class="t-mono muted">' + esc(r.provider || '—') + '</span>',
        cacheBadge(r.cache), statusBadge(r.status),
        '<span class="t-mono">' + ((r.prompt_tokens || 0) + (r.completion_tokens || 0)) + '</span>',
        '<span class="t-mono">' + money(r.cost_usd) + '</span>',
        '<span class="t-mono">' + (r.latency_ms || 0) + ' ms</span>'
      ])
    ) : '<div class="empty-state">No requests logged yet.</div>';
  } catch (e) {
    $('logs-count').textContent = '';
    el.className = '';
    el.innerHTML = errorBlock(e, false);
  }
}

async function loadAudit() {
  const el = $('audit');
  if (!el) return;
  try {
    const entries = (await request('/admin/v1/audit?limit=50', {}, true)).body.data || [];
    el.className = '';
    el.innerHTML = entries.length ? table(
      ['Time', 'Actor', 'Action', 'Kind', 'Name', 'Detail'],
      entries.map(e => [
        '<span class="t-mono">' + esc(fmtTime(e.time)) + '</span>',
        esc(e.actor || '—'),
        '<span class="badge accent">' + esc(e.action || '') + '</span>',
        esc(e.kind || '—'),
        '<code>' + esc(e.name || '—') + '</code>',
        esc(e.detail || '—')
      ])
    ) : '<div class="empty-state">No admin changes yet.</div>';
  } catch (e) {
    el.className = '';
    const m = errorText(e);
    el.innerHTML = m.indexOf('401') === 0 ? needKey('Set the admin key in Connection to read the audit log.') : '<div class="empty-state err">' + esc(m) + '</div>';
  }
}

async function fillTeams() {
  try {
    const teams = (await request('/admin/v1/teams', {}, true)).body;
    const names = (teams.data || []).map(t => t.name);
    const select = $('k-team');
    const cur = select.value;
    select.innerHTML = '<option value="">(no team)</option>' + names.map(n => '<option value="' + esc(n) + '">' + esc(n) + '</option>').join('');
    select.value = cur;
  } catch (e) { /* team list needs admin access */ }
}

async function loadKeys() {
  const el = $('keys');
  try {
    const keys = (await request('/admin/v1/keys', {}, true)).body.data || [];
    cachedKeys = {};
    const rows = keys.map(k => {
      cachedKeys[k.name] = k;
      const expired = k.expires_at && new Date(k.expires_at).getTime() <= Date.now();
      const state = expired
        ? '<span class="badge bad">Expired</span>'
        : '<span class="badge ' + (k.disabled ? 'bad' : 'good') + '">' + (k.disabled ? 'Disabled' : 'Active') + '</span>';
      return [
        '<code>' + esc(k.name) + '</code>',
        '<div class="key-value"><code title="' + esc(k.value_hash || '') + '">sha256:' + esc((k.value_hash || '').slice(0, 12)) + '…</code></div>',
        esc(k.team || '—'),
        k.budget_usd ? money(k.budget_usd) : '—',
        k.monthly_budget_usd ? money(k.monthly_budget_usd) : '—',
        k.rate_limit_rpm || '—',
        (k.allowed_routes || []).map(esc).join(', ') || 'All',
        k.expires_at ? '<span class="t-mono">' + esc(fmtDateTime(k.expires_at)) + '</span>' : 'Never',
        state,
        '<div class="row-actions"><button class="btn sm" data-action="toggle" data-name="' + esc(k.name) + '">' + (k.disabled ? 'Enable' : 'Disable') + '</button><button class="btn sm danger" data-action="delete" data-name="' + esc(k.name) + '">Delete</button></div>'
      ];
    });
    $('keys-count').textContent = keys.length + ' key' + (keys.length === 1 ? '' : 's');
    el.className = '';
    el.innerHTML = rows.length ? table(['Name', 'Fingerprint', 'Team', 'Daily budget', 'Monthly budget', 'RPM', 'Routes', 'Expires', 'State', 'Actions'], rows) : '<div class="empty-state">No virtual keys yet. Create one above.</div>';
    bindActions(el, { toggle: toggleKey, delete: deleteKey });
    fillTeams();
    loadBudgetRequests();
  } catch (e) {
    $('keys-count').textContent = '';
    el.className = '';
    const m = errorText(e);
    el.innerHTML = m.indexOf('401') === 0 ? needKey('Set the admin key in Connection to manage keys.') : '<div class="empty-state err">' + esc(m) + '</div>';
  }
}
async function createKey() {
  const msg = $('k-msg');
  const body = {
    name: $('k-name').value.trim(),
    value: $('k-value').value.trim(),
    team: $('k-team').value,
    budget_usd: Number($('k-budget').value || 0),
    monthly_budget_usd: Number($('k-monthly').value || 0),
    rate_limit_rpm: Number($('k-rpm').value || 0),
    allowed_routes: $('k-routes').value.split(',').map(s => s.trim()).filter(Boolean)
  };
  const expiresRaw = $('k-expires').value.trim();
  if (expiresRaw) {
    const when = new Date(expiresRaw);
    if (isNaN(when.getTime())) {
      msg.className = 'muted small text-err';
      msg.textContent = 'Expires at is not a valid date.';
      return;
    }
    body.expires_at = when.toISOString();
  }
  if (!body.name) {
    msg.className = 'muted small text-err';
    msg.textContent = 'Name is required.';
    return;
  }
  try {
    const created = (await request('/admin/v1/keys', { method: 'POST', body: JSON.stringify(body) }, true)).body;
    msg.className = 'muted small text-ok';
    msg.textContent = 'Key created. Copy it now: ' + ((created && created.value) || body.value);
    $('k-name').value = ''; $('k-value').value = ''; $('k-budget').value = ''; $('k-monthly').value = ''; $('k-rpm').value = ''; $('k-routes').value = ''; $('k-expires').value = '';
    toast('Key created');
    loadKeys();
  } catch (e) {
    msg.className = 'muted small text-err';
    msg.textContent = errorText(e);
  }
}
async function toggleKey(name) {
  const k = Object.assign({}, cachedKeys[name]);
  if (!k.name) return;
  k.disabled = !k.disabled;
  try {
    await request('/admin/v1/keys/' + encodeURIComponent(name), { method: 'PUT', body: JSON.stringify(k) }, true);
    toast(k.disabled ? 'Key disabled' : 'Key enabled');
    loadKeys();
  } catch (e) { toast(errorText(e)); }
}
async function deleteKey(name) {
  try {
    await request('/admin/v1/keys/' + encodeURIComponent(name), { method: 'DELETE' }, true);
    toast('Key deleted');
    loadKeys();
  } catch (e) { toast(errorText(e)); }
}
async function loadBudgetRequests() {
  const el = $('budget-requests');
  if (!el) return;
  try {
    const list = (await request('/admin/v1/budget-requests', {}, true)).body.data || [];
    const diff = (cur, want) => want > 0 ? money(cur) + ' → ' + money(want) : (cur > 0 ? money(cur) : '—');
    const rows = list.map(b => {
      const target = b.team ? '<code>team: ' + esc(b.team) + '</code>' : '<code>' + esc(b.key) + '</code>';
      const status = b.status === 'approved' ? '<span class="badge good">approved</span>'
        : (b.status === 'rejected' ? '<span class="badge bad">rejected</span>' : '<span class="badge warn">pending</span>');
      const decision = b.status === 'pending'
        ? '<div class="row-actions"><button class="btn sm primary" data-action="approveReq" data-name="' + esc(b.id) + '">Approve</button><button class="btn sm danger" data-action="rejectReq" data-name="' + esc(b.id) + '">Reject</button></div>'
        : '<span class="muted small">' + esc(b.reviewed_by || '') + (b.review_note ? ' · ' + esc(b.review_note) : '') + '</span>';
      return [
        target,
        diff(b.current_daily_budget_usd, b.daily_budget_usd),
        diff(b.current_monthly_budget_usd, b.monthly_budget_usd),
        esc(b.reason),
        '<span class="t-mono">' + esc(fmtDateTime(b.requested_at)) + '</span>',
        status,
        decision
      ];
    });
    el.className = '';
    el.innerHTML = rows.length ? table(['Key / team', 'Daily budget', 'Monthly budget', 'Reason', 'Requested', 'Status', 'Decision'], rows) : '<div class="empty-state">No budget increase requests yet.</div>';
    bindActions(el, { approveReq: approveBudgetRequest, rejectReq: rejectBudgetRequest });
  } catch (e) {
    el.className = '';
    el.innerHTML = errorBlock(e, true);
  }
}
async function approveBudgetRequest(id) {
  try {
    await request('/admin/v1/budget-requests/' + encodeURIComponent(id) + '/approve', { method: 'POST' }, true);
    toast('Budget increased');
    loadKeys();
  } catch (e) { toast(errorText(e)); }
}
async function rejectBudgetRequest(id) {
  const note = prompt('Reason for rejection (optional):');
  if (note === null) return;
  try {
    await request('/admin/v1/budget-requests/' + encodeURIComponent(id) + '/reject', { method: 'POST', body: JSON.stringify({ note: note.trim() }) }, true);
    toast('Budget request rejected');
    loadBudgetRequests();
  } catch (e) { toast(errorText(e)); }
}
function updateBudgetScope() {
  const sel = $('br-scope');
  if (!sel) return;
  const teamOpt = sel.querySelector('option[value="team"]');
  teamOpt.hidden = !MY_TEAM;
  teamOpt.textContent = MY_TEAM ? 'My team (' + MY_TEAM + ')' : 'My team';
  if (!MY_TEAM && sel.value === 'team') sel.value = 'key';
}
async function createBudgetRequest() {
  const msg = $('br-msg');
  const body = {
    daily_budget_usd: Number($('br-daily').value || 0),
    monthly_budget_usd: Number($('br-monthly').value || 0),
    reason: $('br-reason').value.trim()
  };
  if (MY_TEAM && $('br-scope').value === 'team') body.team = MY_TEAM;
  if (!body.daily_budget_usd && !body.monthly_budget_usd) {
    msg.className = 'muted small text-err';
    msg.textContent = 'Enter a higher daily or monthly budget.';
    return;
  }
  if (body.reason.length < 10) {
    msg.className = 'muted small text-err';
    msg.textContent = 'Give a reason of at least 10 characters.';
    return;
  }
  try {
    await request('/v1/budget-requests', { method: 'POST', body: JSON.stringify(body) });
    msg.className = 'muted small text-ok';
    msg.textContent = 'Request sent. An admin will review it.';
    $('br-daily').value = ''; $('br-monthly').value = ''; $('br-reason').value = '';
    $('br-scope').value = 'key';
    toast('Budget request sent');
    loadMyBudgetRequests();
  } catch (e) {
    msg.className = 'muted small text-err';
    msg.textContent = errorText(e);
  }
}
async function loadMyBudgetRequests() {
  const el = $('my-budget-requests');
  if (!el) return;
  try {
    const list = (await request('/v1/budget-requests')).body.data || [];
    el.className = '';
    el.innerHTML = list.length ? table(
      ['Target', 'Daily budget', 'Monthly budget', 'Reason', 'Status', 'Requested', 'Decision'],
      list.map(b => [
        b.team ? '<code>team: ' + esc(b.team) + '</code>' : '<code>' + esc(b.key) + '</code>',
        b.daily_budget_usd ? money(b.daily_budget_usd) : '—',
        b.monthly_budget_usd ? money(b.monthly_budget_usd) : '—',
        esc(b.reason),
        '<span class="badge ' + (b.status === 'approved' ? 'good' : b.status === 'rejected' ? 'bad' : 'warn') + '">' + esc(b.status) + '</span>',
        '<span class="t-mono">' + esc(fmtDateTime(b.requested_at)) + '</span>',
        b.review_note ? esc(b.review_note) : (b.reviewed_by ? esc(b.reviewed_by) : '—')
      ])
    ) : '<div class="empty-state">No budget requests yet.</div>';
  } catch (e) {
    el.className = '';
    el.innerHTML = errorBlock(e, false);
  }
}
async function loadTeams() {
  const el = $('teams');
  try {
    const teams = (await request('/admin/v1/teams', {}, true)).body.data || [];
    const rows = teams.map(t => [
      '<code>' + esc(t.name) + '</code>',
      t.budget_usd ? money(t.budget_usd) : '—',
      t.monthly_budget_usd ? money(t.monthly_budget_usd) : '—',
      t.rate_limit_rpm || '—',
      '<button class="btn sm danger" data-action="delete" data-name="' + esc(t.name) + '">Delete</button>'
    ]);
    $('teams-count').textContent = teams.length + ' team' + (teams.length === 1 ? '' : 's');
    el.className = '';
    el.innerHTML = rows.length ? table(['Team', 'Daily budget', 'Monthly budget', 'RPM', 'Actions'], rows) : '<div class="empty-state">No teams yet. Create one above.</div>';
    bindActions(el, { delete: deleteTeam });
  } catch (e) {
    $('teams-count').textContent = '';
    el.className = '';
    const m = errorText(e);
    el.innerHTML = m.indexOf('401') === 0 ? needKey('Set the admin key in Connection to manage teams.') : '<div class="empty-state err">' + esc(m) + '</div>';
  }
}
async function createTeam() {
  const msg = $('t-msg');
  const body = {
    name: $('t-name').value.trim(),
    budget_usd: Number($('t-budget').value || 0),
    monthly_budget_usd: Number($('t-monthly').value || 0),
    rate_limit_rpm: Number($('t-rpm').value || 0)
  };
  if (!body.name) {
    msg.className = 'muted small text-err';
    msg.textContent = 'Name is required.';
    return;
  }
  try {
    await request('/admin/v1/teams', { method: 'POST', body: JSON.stringify(body) }, true);
    $('t-name').value = ''; $('t-budget').value = ''; $('t-monthly').value = ''; $('t-rpm').value = '';
    msg.className = 'muted small text-ok';
    msg.textContent = 'Team created.';
    toast('Team created');
    loadTeams();
    fillTeams();
  } catch (e) {
    msg.className = 'muted small text-err';
    msg.textContent = errorText(e);
  }
}
async function deleteTeam(name) {
  try {
    await request('/admin/v1/teams/' + encodeURIComponent(name), { method: 'DELETE' }, true);
    toast('Team deleted');
    loadTeams();
    fillTeams();
  } catch (e) { toast(errorText(e)); }
}

async function loadCluster() {
  const cEl = $('cluster');
  try {
    const c = (await request('/admin/v1/cluster', {}, true)).body;
    const nodes = c.nodes || [];
    $('cluster-hint').textContent = c.enabled ? nodes.length + ' node' + (nodes.length === 1 ? '' : 's') + ' online' : 'Cluster sharing is off';
    cEl.className = '';
    cEl.innerHTML = nodes.length ? nodeRows(nodes) :
      '<div class="empty-state">' + (c.enabled ? 'No nodes registered yet.' : 'Cluster sharing is off in the gateway config.') + '</div>';
  } catch (e) {
    $('cluster-hint').textContent = '';
    cEl.className = '';
    const m = errorText(e);
    cEl.innerHTML = m.indexOf('401') === 0 ? needKey('Set the admin key in Connection to manage the cluster view.') : '<div class="empty-state err">' + esc(m) + '</div>';
  }
  const mcpEl = $('mcp');
  mcpEl.className = '';
  try {
    const m = (await request('/admin/v1/mcp', {}, true)).body;
    mcpEl.innerHTML = m.enabled
      ? '<p class="muted small">Servers: ' + (m.servers || []).map(esc).join(', ') + '</p>' +
        table(['Tool', 'Description'], (m.tools || []).map(t => ['<code>' + esc(t.name) + '</code>', esc(t.description || '')]))
      : '<div class="empty-state">MCP is not enabled.</div>';
  } catch (e) {
    mcpEl.innerHTML = errorBlock(e, true);
  }
  const pluginsEl = $('plugins');
  pluginsEl.className = '';
  try {
    const p = (await request('/admin/v1/plugins', {}, true)).body;
    const names = p.plugins || [];
    pluginsEl.innerHTML = names.length
      ? '<div class="chip-list">' + names.map(n => '<span class="badge accent">' + esc(n) + '</span>').join('') + '</div>'
      : '<div class="empty-state">No webhook plugins configured.</div>';
  } catch (e) {
    pluginsEl.innerHTML = errorBlock(e, true);
  }
}

$('conn-modal').addEventListener('keydown', e => {
  if (e.key === 'Enter') { e.preventDefault(); saveConn(); }
});
document.addEventListener('keydown', e => {
  if (e.key === 'Escape') closeConn();
});

updateConnUI();
show('overview');
</script>
</body>
</html>
`
