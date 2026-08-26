/* hestia web UI — vanilla JS, no build step, no dependencies.
   Server data is only ever put into the DOM via textContent (see el/text). */
'use strict';

const API = '/api/v1';
const LS = { token: 'hestia_token', name: 'hestia_name', session: 'hestia_last_session' };
const ROLES = ['be', 'fe', 'qa'];

const state = {
  token: localStorage.getItem(LS.token) || '',
  name: localStorage.getItem(LS.name) || '',
  sessionId: '',
  messages: [],
  nodes: new Map(),   // message id -> <article>
  repliedTo: new Set(),
  ws: null,
  wsTries: 0,
  wsTimer: 0,
  replyTo: null,
};

const $ = (sel) => document.querySelector(sel);
const gate = $('#gate'), app = $('#app'), messagesEl = $('#messages');

/* ------------------------------------------------------------- helpers -- */

function el(tag, attrs, children) {
  const n = document.createElement(tag);
  for (const k in attrs || {}) {
    const v = attrs[k];
    if (v === null || v === undefined || v === false) continue;
    if (k === 'class') n.className = v;
    else if (k === 'text') n.textContent = v;          // always escaped
    else if (k.startsWith('on')) n.addEventListener(k.slice(2), v);
    else n.setAttribute(k, v);
  }
  for (const c of children || []) if (c) n.appendChild(c);
  return n;
}

function clear(node) { while (node.firstChild) node.removeChild(node.firstChild); }

function fmtTime(iso) {
  const d = new Date(iso);
  return isNaN(d) ? '' : d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
}
function fmtWhen(iso) {
  const d = new Date(iso);
  if (isNaN(d) || d.getFullYear() < 2000) return 'never';
  const secs = (Date.now() - d.getTime()) / 1000;
  if (secs < 60) return 'just now';
  if (secs < 3600) return Math.floor(secs / 60) + 'm ago';
  if (secs < 86400) return Math.floor(secs / 3600) + 'h ago';
  return d.toLocaleDateString();
}
function fmtSize(n) {
  if (n < 1024) return n + ' B';
  if (n < 1048576) return (n / 1024).toFixed(1) + ' KB';
  return (n / 1048576).toFixed(1) + ' MB';
}

let toastTimer = 0;
function toast(msg, isError) {
  const t = $('#toast');
  t.textContent = msg;
  t.className = 'toast' + (isError ? ' error' : '');
  t.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { t.hidden = true; }, 4000);
}

/* ----------------------------------------------------------------- api -- */

class Unauthorized extends Error {}

async function api(path, opts) {
  const o = Object.assign({}, opts);
  o.headers = Object.assign({ Authorization: 'Bearer ' + state.token }, o.headers || {});
  const res = await fetch(API + path, o);
  if (res.status === 401) { showGate('That token was rejected by the hub. Paste the current one.'); throw new Unauthorized('401'); }
  if (!res.ok) {
    let detail = res.statusText;
    try { const j = await res.json(); if (j && j.error) detail = j.error; } catch (_) {}
    throw new Error(detail);
  }
  return res;
}
const apiJSON = (path, opts) => api(path, opts).then((r) => r.json());
const apiText = (path, opts) => api(path, opts).then((r) => r.text());

/* ---------------------------------------------------------------- gate -- */

function showGate(message) {
  closeSocket();
  app.hidden = true;
  gate.hidden = false;
  $('#gateToken').value = state.token;
  $('#gateName').value = state.name;
  const err = $('#gateError');
  err.textContent = message || '';
  err.hidden = !message;
  $('#gateToken').focus();
}

$('#gateForm').addEventListener('submit', async (e) => {
  e.preventDefault();
  const token = $('#gateToken').value.trim();
  if (!token) return;
  state.token = token;
  state.name = ($('#gateName').value.trim() || 'guest');
  try {
    await apiJSON('/sessions');           // proves the token before we store it
  } catch (err) {
    if (!(err instanceof Unauthorized)) $('#gateError').textContent = 'Could not reach the hub: ' + err.message;
    $('#gateError').hidden = false;
    return;
  }
  localStorage.setItem(LS.token, state.token);
  localStorage.setItem(LS.name, state.name);
  gate.hidden = true;
  app.hidden = false;
  boot();
});

/* ------------------------------------------------------------ sessions -- */

async function boot() {
  $('#whoami').textContent = state.name;
  try {
    const sessions = await loadSessions();
    if (!sessions.length) { renderEmptyChat('No sessions yet. Create one with the + button.'); return; }
    // The hub serves the app shell for /<session-id>, so a pasted deep link
    // wins over the remembered session.
    const deep = decodeURIComponent(location.pathname.slice(1));
    const want = sessions.some((s) => s.id === deep) ? deep : localStorage.getItem(LS.session);
    const pick = sessions.some((s) => s.id === want) ? want : sessions[0].id;
    $('#sessionSelect').value = pick;
    await openSession(pick);
  } catch (err) {
    if (!(err instanceof Unauthorized)) toast(err.message, true);
  }
}

async function loadSessions() {
  const sessions = await apiJSON('/sessions');
  const sel = $('#sessionSelect');
  const current = sel.value;
  clear(sel);
  for (const s of sessions) sel.appendChild(el('option', { value: s.id, text: s.name || s.id }));
  if (current) sel.value = current;
  return sessions;
}

$('#sessionSelect').addEventListener('change', (e) => openSession(e.target.value));

$('#newSessionBtn').addEventListener('click', async () => {
  const name = prompt('Name for the new session (e.g. checkout-flow):');
  if (!name) return;
  try {
    const s = await apiJSON('/sessions', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name: name }),
    });
    await loadSessions();
    $('#sessionSelect').value = s.id;
    await openSession(s.id);
  } catch (err) { if (!(err instanceof Unauthorized)) toast(err.message, true); }
});

async function openSession(id) {
  try { await loadSession(id); }
  catch (err) { if (!(err instanceof Unauthorized)) { renderEmptyChat('Could not open that session: ' + err.message); toast(err.message, true); } }
}

async function loadSession(id) {
  state.sessionId = id;
  localStorage.setItem(LS.session, id);
  history.replaceState(null, '', '/' + encodeURIComponent(id));
  state.messages = [];
  state.nodes.clear();
  state.repliedTo.clear();
  setReplyTo(null);
  clear(messagesEl);
  renderEmptyChat('Loading…');

  const session = await apiJSON('/sessions/' + encodeURIComponent(id));
  renderPresence(session.online || []);
  const msgs = await apiJSON('/sessions/' + encodeURIComponent(id) + '/chat');
  clear(messagesEl);
  if (!msgs.length) renderEmptyChat('Nothing said yet. You could break the ice.');
  msgs.forEach((m) => addMessage(m, false));
  scrollToBottom();
  refreshAttention();
  connectSocket();
  loadArtifacts();
  loadContext(session);
}

function renderEmptyChat(text) {
  clear(messagesEl);
  messagesEl.appendChild(el('p', { class: 'empty', text: text }));
}

function renderPresence(online) {
  const box = $('#presence');
  clear(box);
  for (const r of ROLES) {
    const on = online.indexOf(r) !== -1;
    box.appendChild(el('span', {
      class: 'role-dot' + (on ? ' online' : ''),
      style: '--role: var(--' + r + ')',
      title: r + (on ? ' is connected' : ' is not connected'),
    }, [el('i', {}), el('span', { text: r })]));
  }
}

/* ------------------------------------------------------------- message -- */

// Who is speaking: a role's own session, its delegate, or a human.
function speaker(from) {
  if (from.indexOf('human-') === 0) return { actor: 'human', role: '', label: from.slice(6) || 'human', initials: (from.slice(6) || 'hu').slice(0, 2) };
  const m = /^(be|fe|qa)(-delegate)?$/.exec(from);
  if (m) return { actor: m[2] ? 'delegate' : 'role', role: m[1], label: m[1], initials: m[1] };
  return { actor: 'system', role: '', label: from, initials: from.slice(0, 2) };
}

function addMessage(msg, live) {
  if (state.nodes.has(msg.id)) return;
  const stick = live ? atBottom() : false;
  state.messages.push(msg);
  if (msg.re) state.repliedTo.add(msg.re);

  const node = renderMessage(msg);
  state.nodes.set(msg.id, node);
  messagesEl.appendChild(node);

  if (msg.re && state.nodes.has(msg.re)) markResolved(msg.re);
  if (live) {
    if (msg.type === 'needs_real_session') refreshAttention();
    else if (msg.re) refreshAttention();
    if (stick) scrollToBottom(); else showJump();
  }
}

function renderMessage(msg) {
  const who = speaker(msg.from);
  const classes = ['msg', 'actor-' + who.actor, 'kind-' + msg.type];
  if (who.role) classes.push('role-' + who.role);
  const flagged = msg.type === 'needs_real_session';
  if (flagged) classes.push('flagged');

  const node = el('article', { class: classes.join(' '), id: 'm-' + msg.id });

  if (msg.type === 'notice') {
    node.appendChild(el('div', { class: 'avatar', text: '·' }));
    node.appendChild(el('div', {}, [
      el('div', { class: 'notice-line', title: msg.time }, [
        el('b', { text: who.label + (who.actor === 'delegate' ? ' delegate' : '') }),
        el('span', { text: msg.body }),
        el('time', { text: fmtTime(msg.time) }),
      ]),
    ]));
    return node;
  }

  node.appendChild(el('div', { class: 'avatar', text: who.initials }));

  const meta = el('div', { class: 'msg-meta' }, [
    el('span', { class: 'author', text: who.label }),
    who.actor === 'delegate' ? el('span', { class: 'tag delegate', title: 'posted by the delegate on ' + who.label + "'s behalf", text: 'on behalf of ' + who.label }) : null,
    who.actor === 'human' ? el('span', { class: 'tag human', text: 'human' }) : null,
    msg.to && msg.to !== 'all' ? el('span', { class: 'tag to', text: '→ ' + msg.to }) : null,
    ['chat', 'human'].indexOf(msg.type) === -1 && !flagged ? el('span', { class: 'tag kind kind-' + msg.type, text: msg.type }) : null,
    msg.re ? el('a', { class: 're-link', href: '#m-' + msg.re, text: '↩ ' + msg.re, onclick: jumpTo(msg.re) }) : null,
    el('time', { text: fmtTime(msg.time), title: msg.time + ' · ' + msg.id }),
    el('span', { class: 'msg-actions' }, [
      el('button', { class: 'link-btn', type: 'button', text: 'reply', onclick: () => setReplyTo(msg) }),
    ]),
  ]);

  const main = el('div', {}, [
    flagged ? el('div', { class: 'flag-strip' }, [
      el('span', { text: '⚑ needs a real session' }),
      el('button', { class: 'link-btn', type: 'button', text: 'answer this', onclick: () => setReplyTo(msg) }),
    ]) : null,
    meta,
    el('pre', { class: 'body', text: msg.body }),
  ]);
  node.appendChild(main);

  if (flagged && state.repliedTo.has(msg.id)) markResolvedNode(node);
  return node;
}

function markResolved(id) { const n = state.nodes.get(id); if (n && n.classList.contains('flagged')) markResolvedNode(n); }
function markResolvedNode(node) {
  node.classList.add('resolved');
  const strip = node.querySelector('.flag-strip span');
  if (strip) strip.textContent = '✓ answered in chat';
}

function jumpTo(id) {
  return (e) => {
    e.preventDefault();
    const n = state.nodes.get(id);
    if (!n) { toast('That message is not loaded (it may have been compacted).'); return; }
    n.scrollIntoView({ block: 'center', behavior: 'smooth' });
    n.animate([{ background: 'color-mix(in srgb, var(--hearth) 30%, transparent)' }, { background: 'transparent' }], 1200);
  };
}

/* -------------------------------------------------------------- scroll -- */

function atBottom() { return messagesEl.scrollHeight - messagesEl.scrollTop - messagesEl.clientHeight < 80; }
function scrollToBottom() { messagesEl.scrollTop = messagesEl.scrollHeight; $('#jump').hidden = true; }
function showJump() { $('#jump').hidden = false; }

messagesEl.addEventListener('scroll', () => { if (atBottom()) $('#jump').hidden = true; });
$('#jump').addEventListener('click', scrollToBottom);

/* ------------------------------------------------------------ composer -- */

const textarea = $('#composerText');

function setReplyTo(msg) {
  state.replyTo = msg;
  const chip = $('#replyChip');
  if (!msg) { chip.hidden = true; return; }
  $('#replyChipLabel').textContent = '↩ ' + msg.id + ': ' + msg.body.slice(0, 60).replace(/\s+/g, ' ');
  chip.hidden = false;
  if (msg.to && msg.to !== 'all') $('#toSelect').value = 'all';
  const who = speaker(msg.from);
  if (who.role) $('#toSelect').value = who.role;
  textarea.focus();
}
$('#replyClear').addEventListener('click', () => setReplyTo(null));

textarea.addEventListener('input', () => {
  textarea.style.height = 'auto';
  textarea.style.height = Math.min(textarea.scrollHeight, window.innerHeight * 0.4) + 'px';
});
textarea.addEventListener('keydown', (e) => {
  if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
    e.preventDefault();
    $('#composer').requestSubmit();
  }
});

$('#composer').addEventListener('submit', async (e) => {
  e.preventDefault();
  const body = textarea.value;
  if (!body.trim() || !state.sessionId) return;
  const payload = {
    from: 'human-' + state.name,
    to: $('#toSelect').value,
    type: 'human',
    re: state.replyTo ? state.replyTo.id : '',
    body: body,
  };
  textarea.value = '';
  textarea.style.height = 'auto';
  setReplyTo(null);
  try {
    await apiJSON('/sessions/' + encodeURIComponent(state.sessionId) + '/chat', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    });
    scrollToBottom();   // the message itself arrives over the socket
  } catch (err) {
    if (!(err instanceof Unauthorized)) { toast('Could not send: ' + err.message, true); textarea.value = body; }
  }
});

/* ----------------------------------------------------------- attention -- */

function refreshAttention() {
  const flagged = state.messages.filter((m) => m.type === 'needs_real_session');
  const open = flagged.filter((m) => !state.repliedTo.has(m.id));

  const pill = $('#attnBtn');
  pill.hidden = open.length === 0;
  $('#attnPillN').textContent = '⚑ ' + open.length;
  $('#attnPillWords').textContent = ' need' + (open.length === 1 ? 's' : '') + ' a real session';
  pill.title = open.length + ' question' + (open.length === 1 ? '' : 's') + ' waiting on a real session';

  const count = $('#attnCount');
  count.hidden = open.length === 0;
  count.textContent = String(open.length);

  const list = $('#attnList');
  clear(list);
  if (!flagged.length) { list.appendChild(el('p', { class: 'empty', text: 'Nothing waiting on a human.' })); return; }
  for (const m of flagged.slice().reverse()) {
    const resolved = state.repliedTo.has(m.id);
    const who = speaker(m.from);
    list.appendChild(el('button', {
      class: 'attn-item' + (resolved ? ' resolved' : ''), type: 'button',
      onclick: (e) => { openSidebar(false); jumpTo(m.id)(e); },
    }, [
      el('div', { class: 'attn-head' }, [
        el('b', { text: resolved ? '✓ answered' : '⚑ open' }),
        el('span', { text: who.label + (who.actor === 'delegate' ? ' delegate' : '') }),
        el('span', { text: fmtWhen(m.time) }),
      ]),
      el('p', { text: m.body }),
    ]));
  }
}

$('#attnBtn').addEventListener('click', () => { showTab('attn'); openSidebar(true); });

/* ----------------------------------------------------------- artifacts -- */

async function loadArtifacts() {
  const list = $('#artifactList');
  try {
    const arts = await apiJSON('/sessions/' + encodeURIComponent(state.sessionId) + '/artifacts');
    clear(list);
    if (!arts.length) { list.appendChild(el('p', { class: 'empty', text: 'No artifacts shared yet.' })); return; }
    for (const a of arts) list.appendChild(renderArtifact(a));
  } catch (err) { if (!(err instanceof Unauthorized)) toast(err.message, true); }
}

function renderArtifact(a) {
  return el('div', { class: 'artifact' }, [
    el('div', { class: 'a-top' }, [
      el('span', { class: 'a-name', text: a.name }),
      el('span', { class: 'tag', text: 'v' + a.version }),
      a.has_summary ? el('span', { class: 'tag kind-artifact', title: 'a distilled summary exists', text: 'summary' }) : null,
    ]),
    a.description ? el('p', { class: 'a-desc', text: a.description }) : null,
    el('div', { class: 'a-foot' }, [
      el('span', { text: fmtSize(a.size) }),
      el('span', { text: '·' }),
      el('span', { text: (a.uploaded_by || 'unknown') + ' · ' + fmtWhen(a.uploaded_at), title: a.uploaded_at }),
      el('span', { class: 'spacer' }),
      a.has_summary ? el('button', { class: 'btn ghost', type: 'button', text: 'summary', onclick: () => download(a.name, false) }) : null,
      el('button', { class: 'btn ghost', type: 'button', text: 'download', onclick: () => download(a.name, true) }),
    ]),
  ]);
}

// A plain <a href> cannot carry the bearer header, so fetch then save a blob.
async function download(name, full) {
  try {
    const res = await api('/sessions/' + encodeURIComponent(state.sessionId) + '/artifacts/' + encodeURIComponent(name) + (full ? '?full=true' : ''));
    const blob = await res.blob();
    const url = URL.createObjectURL(blob);
    const a = el('a', { href: url, download: full ? name : name + '.summary.md' });
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 10000);
  } catch (err) { if (!(err instanceof Unauthorized)) toast('Download failed: ' + err.message, true); }
}

$('#uploadForm').addEventListener('submit', async (e) => {
  e.preventDefault();
  const file = $('#uploadFile').files[0];
  if (!file || !state.sessionId) return;
  const fd = new FormData();
  fd.append('file', file);
  fd.append('name', $('#uploadName').value.trim() || file.name);
  fd.append('description', $('#uploadDesc').value.trim());
  fd.append('uploaded_by', 'human-' + state.name);
  try {
    await apiJSON('/sessions/' + encodeURIComponent(state.sessionId) + '/artifacts', { method: 'POST', body: fd });
    e.target.reset();
    toast('Uploaded.');
    loadArtifacts();
  } catch (err) { if (!(err instanceof Unauthorized)) toast('Upload failed: ' + err.message, true); }
});

/* ------------------------------------------------------------- context -- */

async function loadContext(session) {
  const box = $('#contextDocs');
  const sess = session || await apiJSON('/sessions/' + encodeURIComponent(state.sessionId));
  const id = encodeURIComponent(state.sessionId);
  const seen = sess.roles_seen || {};

  const parts = [['context.md', '', '/sessions/' + id + '/context']];
  for (const r of ROLES) parts.push([r + '.md', r, '/sessions/' + id + '/roles/' + r]);

  const docs = await Promise.all(parts.map(async ([title, role, path]) => {
    let body = '';
    try { body = await apiText(path); } catch (err) {
      if (err instanceof Unauthorized) throw err;
      body = '(not available: ' + err.message + ')';
    }
    const info = seen[role] || {};
    const sync = role
      ? (info.last_sync ? 'synced ' + fmtWhen(info.last_sync) : (info.joined_at ? 'joined, never synced' : 'never joined'))
      : '';
    return el('details', { class: 'doc' + (role ? ' role-' + role : ''), open: role ? null : '' }, [
      el('summary', {}, [
        el('span', { text: title }),
        info.name ? el('span', { class: 'tag', text: info.name }) : null,
        el('span', { class: 'sync', text: sync, title: info.last_sync || '' }),
      ]),
      el('pre', { text: body.trim() || '(empty)' }),
    ]);
  }));

  clear(box);
  docs.forEach((d) => box.appendChild(d));
}

/* ----------------------------------------------------------------- ws -- */

function socketURL() {
  const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
  const q = new URLSearchParams({ viewer: '1', name: state.name, token: state.token });
  return proto + '//' + location.host + API + '/sessions/' + encodeURIComponent(state.sessionId) + '/ws?' + q.toString();
}

function setConn(kind, text) {
  $('#conn').className = 'conn ' + kind;
  $('#connText').textContent = text;
}

function closeSocket() {
  clearTimeout(state.wsTimer);
  if (state.ws) { state.ws.onclose = null; state.ws.close(); state.ws = null; }
}

function connectSocket() {
  closeSocket();
  setConn('connecting', 'connecting');
  const sessionAtOpen = state.sessionId;
  let ws;
  try { ws = new WebSocket(socketURL()); } catch (err) { scheduleReconnect(); return; }
  state.ws = ws;

  ws.onopen = () => { state.wsTries = 0; setConn('live', 'live'); catchUp(); };
  ws.onmessage = (ev) => {
    let frame;
    try { frame = JSON.parse(ev.data); } catch (_) { return; }
    if (state.sessionId !== sessionAtOpen) return;
    handleEvent(frame.event, frame.data);
  };
  ws.onclose = () => {
    if (state.ws !== ws) return;
    setConn('down', 'reconnecting');
    scheduleReconnect();
  };
}

function scheduleReconnect() {
  if (!state.sessionId) return;
  const wait = Math.min(1000 * Math.pow(2, state.wsTries++), 15000);
  clearTimeout(state.wsTimer);
  state.wsTimer = setTimeout(connectSocket, wait);
}

function handleEvent(event, data) {
  switch (event) {
    case 'hello':
    case 'presence':
      renderPresence((data && data.roles) || []);
      break;
    case 'message':
      addMessage(data, true);
      break;
    case 'artifact':
      loadArtifacts();
      toast('Artifact updated: ' + (data && data.name));
      break;
    case 'context':
    case 'role':
      loadContext().catch(() => {});
      break;
    case 'compaction_pending':
      toast('Chat is long enough to compact — a delegate will fold it soon.');
      break;
  }
}

// After a reconnect, pull anything the socket missed.
async function catchUp() {
  const last = state.messages.length ? state.messages[state.messages.length - 1].id : '';
  try {
    const msgs = await apiJSON('/sessions/' + encodeURIComponent(state.sessionId) + '/chat' + (last ? '?after=' + encodeURIComponent(last) : ''));
    if (!msgs.length) return;
    const empty = messagesEl.querySelector('.empty');
    if (empty) empty.remove();
    msgs.forEach((m) => addMessage(m, true));
    refreshAttention();
  } catch (err) { if (!(err instanceof Unauthorized)) toast(err.message, true); }
}

/* --------------------------------------------------------------- tabs -- */

function showTab(name) {
  document.querySelectorAll('.tab').forEach((t) => t.classList.toggle('is-active', t.dataset.tab === name));
  document.querySelectorAll('.panel').forEach((p) => { p.hidden = p.dataset.panel !== name; });
}
document.querySelectorAll('.tab').forEach((t) => t.addEventListener('click', () => { showTab(t.dataset.tab); openSidebar(true); }));

function openSidebar(open) { $('#sidebar').classList.toggle('open', open); }
$('#panelsBtn').addEventListener('click', () => $('#sidebar').classList.toggle('open'));

/* ----------------------------------------------------------- settings -- */

$('#settingsBtn').addEventListener('click', () => {
  $('#setName').value = state.name;
  $('#setToken').value = state.token;
  $('#settings').showModal();
});
$('#cancelSettings').addEventListener('click', () => $('#settings').close());
$('#forgetBtn').addEventListener('click', () => {
  localStorage.removeItem(LS.token);
  state.token = '';
  $('#settings').close();
  showGate('Token cleared. Paste the one the hub printed to come back in.');
});
$('#settingsForm').addEventListener('submit', () => {
  const name = $('#setName').value.trim() || 'guest';
  const token = $('#setToken').value.trim();
  const tokenChanged = token && token !== state.token;
  state.name = name;
  state.token = token || state.token;
  localStorage.setItem(LS.name, state.name);
  localStorage.setItem(LS.token, state.token);
  $('#whoami').textContent = state.name;
  if (tokenChanged) boot();
  if (state.sessionId) connectSocket();   // the name and token ride in the URL
});

/* ---------------------------------------------------------------- init -- */

// The hub prints a link with ?token=… so the operator can just click it. The
// token is moved into localStorage and stripped from the URL immediately, so
// it does not linger in the address bar, history entry, or any link shared
// from this tab.
(function adoptTokenFromURL() {
  const q = new URLSearchParams(location.search);
  const token = q.get('token');
  const name = q.get('name');
  if (!token && !name) return;
  if (token) { state.token = token; localStorage.setItem(LS.token, token); }
  if (name) { state.name = name; localStorage.setItem(LS.name, name); }
  history.replaceState(null, '', location.pathname);
})();

showTab('context');
if (state.token) {
  app.hidden = false;
  boot();
} else {
  showGate('');
}
