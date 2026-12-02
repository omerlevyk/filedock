'use strict';

// Left pane: choose files/folders and upload them in chunks. Right pane: browse, download,
// create, rename, move and delete. Uploads always go to the folder open in the browser.

const $ = (id) => document.getElementById(id);
const enc = encodeURIComponent;
const RETRIES = 3;
const NAME_RULE = "Names cannot start with '.', '-' or a space, end with '.' or a space, or contain / \\ or control characters.";

const state = {
  cwd: '',           // open folder, '' = Home
  entries: [],       // its contents
  free: null,        // free bytes on the storage (null = unknown)
  picked: new Set(), // names ticked in the open folder
  queue: [],         // chosen for upload: { file, dir } (dir = folder inside a chosen folder)
  busy: false,       // an upload is running
};

// ---------- helpers ----------

function el(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  Object.assign(node, props);
  node.append(...children);
  return node;
}

const join = (a, b) => (a ? `${a}/${b}` : b);
const parentOf = (p) => p.slice(0, Math.max(p.lastIndexOf('/'), 0));
const note = (text) => el('div', { className: 'note', textContent: text });

function fmtSize(n) {
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  return `${i ? n.toFixed(1) : Math.round(n)} ${units[i]}`;
}

function fmtDate(s) {
  const d = new Date(s);
  return isNaN(d) ? '' : d.toLocaleString(undefined, { dateStyle: 'short', timeStyle: 'short' });
}

// Same rule as validName in main.go (the server enforces it too).
function validName(n) {
  return n.length > 0
    && new TextEncoder().encode(n).length <= 255
    && !/^[.\- ]/.test(n)
    && !/[. ]$/.test(n)
    && !/[\u0000-\u001f\u007f/\\]/.test(n);
}

async function call(url, body) {
  const opts = body === undefined ? {} : {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  };
  const res = await fetch(url, opts);
  if (!res.ok) throw new Error((await res.text()).trim() || `HTTP ${res.status}`);
  return res.status === 204 ? null : res.json();
}

function setStatus(msg, kind = 'info') {
  const s = $('status');
  s.textContent = msg;
  s.title = msg;
  s.className = `status ${kind}`;
  s.hidden = !msg;
}

// ---------- browser ----------

function hashDir() {
  try { return decodeURIComponent(location.hash.slice(1)); } catch { return ''; }
}

function navigate(dir) {
  if (dir === hashDir()) openDir(dir);
  else location.hash = enc(dir);
}

async function openDir(dir) {
  state.cwd = dir;
  state.picked.clear();
  renderTools();
  renderCrumbs();
  renderQueue();
  $('list').replaceChildren(note('Loading...'));
  try {
    const data = await call('/api/list?path=' + enc(dir));
    if (dir !== state.cwd) return; // navigated away meanwhile
    state.entries = data.entries;
    state.free = data.freeBytes ?? null;
    renderList();
    renderQueue();
  } catch (err) {
    $('list').replaceChildren(note(err.message));
  }
}

function renderCrumbs() {
  const nav = $('crumbs');
  nav.replaceChildren();
  const parts = state.cwd ? state.cwd.split('/') : [];
  const crumbs = [['Home', ''], ...parts.map((p, i) => [p, parts.slice(0, i + 1).join('/')])];
  crumbs.forEach(([text, dir], i) => {
    if (i) nav.append(el('span', { className: 'sep', textContent: '›' }));
    nav.append(i === crumbs.length - 1
      ? el('span', { className: 'here', textContent: text })
      : el('a', { href: '#' + enc(dir), textContent: text }));
  });
}

function renderList() {
  const tbody = el('tbody');
  if (state.cwd) tbody.append(dirRow({ name: '..' }, parentOf(state.cwd), false));
  for (const e of state.entries) {
    tbody.append(e.isDir ? dirRow(e, join(state.cwd, e.name), true) : fileRow(e));
  }
  const head = el('tr', {},
    el('th', { className: 'check' }),
    el('th', { textContent: 'Name' }),
    el('th', { textContent: 'Size' }),
    el('th', { textContent: 'Modified' }));
  $('list').replaceChildren(el('table', {}, el('thead', {}, head), tbody));
  if (!state.entries.length) $('list').append(note('This folder is empty'));
}

function row(e, cells, checkable) {
  const box = el('td', { className: 'check' });
  if (checkable) {
    const cb = el('input', { type: 'checkbox', title: 'Select', checked: state.picked.has(e.name) });
    cb.addEventListener('click', (ev) => ev.stopPropagation()); // don't open the folder
    cb.addEventListener('change', () => {
      if (cb.checked) state.picked.add(e.name); else state.picked.delete(e.name);
      renderTools();
    });
    box.append(cb);
  }
  return el('tr', {}, box, ...cells);
}

function dirRow(e, target, checkable) {
  const tr = row(e, [
    el('td', { className: 'name', title: e.name }, `📁 ${e.name}`),
    el('td'),
    el('td', { textContent: e.modTime ? fmtDate(e.modTime) : '' }),
  ], checkable);
  tr.className = 'dir';
  tr.addEventListener('click', () => navigate(target));
  tr.addEventListener('dragover', (ev) => { ev.preventDefault(); ev.stopPropagation(); tr.classList.add('target'); });
  tr.addEventListener('dragleave', () => tr.classList.remove('target'));
  tr.addEventListener('drop', (ev) => {
    ev.preventDefault();
    ev.stopPropagation();
    tr.classList.remove('target');
    $('list').classList.remove('dragging');
    takeDrop(ev.dataTransfer);
    navigate(target);
  });
  return tr;
}

function fileRow(e) {
  const link = el('a', { href: '/api/download?path=' + enc(join(state.cwd, e.name)), textContent: e.name });
  return row(e, [
    el('td', { className: 'name', title: e.name }, '📄 ', link),
    el('td', { textContent: fmtSize(e.size) }),
    el('td', { textContent: fmtDate(e.modTime) }),
  ], true);
}

function renderTools() {
  const n = state.picked.size;
  $('renameBtn').disabled = n !== 1;
  $('moveBtn').disabled = n === 0;
  $('deleteBtn').disabled = n === 0;
  $('deleteBtn').textContent = n ? `Delete (${n})` : 'Delete';
}

// Runs a change, reports the result and reloads the open folder.
async function act(work, done) {
  try {
    await work();
    setStatus(done, 'success');
  } catch (err) {
    setStatus(err.message, 'error');
  }
  openDir(state.cwd);
}

function makeFolder() {
  const name = (prompt(`New folder in /${state.cwd}`) || '').trim();
  if (!name) return;
  if (!validName(name)) { setStatus(`Invalid name "${name}". ${NAME_RULE}`, 'error'); return; }
  act(() => call('/api/mkdir', { path: join(state.cwd, name) }), `Created folder ${name}`);
}

function renamePicked() {
  const [name] = state.picked;
  const to = (prompt('New name', name) || '').trim();
  if (!to || to === name) return;
  if (!validName(to)) { setStatus(`Invalid name "${to}". ${NAME_RULE}`, 'error'); return; }
  act(() => call('/api/move', { from: join(state.cwd, name), to: join(state.cwd, to) }), `Renamed ${name} to ${to}`);
}

function movePicked() {
  const names = [...state.picked];
  const from = state.cwd;
  const answer = prompt(`Move ${names.length} item(s) to which folder? Path from Home, empty = Home.`, from);
  if (answer === null) return;
  const to = answer.split('/').filter(Boolean).join('/');
  if (to === from) return;
  act(async () => {
    for (const n of names) await call('/api/move', { from: join(from, n), to: join(to, n) });
  }, `Moved ${names.length} item(s) to /${to}`);
}

function deletePicked() {
  const dir = state.cwd;
  const items = state.entries.filter((e) => state.picked.has(e.name));
  const lines = items.slice(0, 10).map((e) => (e.isDir
    ? `  [folder] /${join(dir, e.name)}  - and everything inside it`
    : `  /${join(dir, e.name)}  (${fmtSize(e.size)})`));
  if (items.length > 10) lines.push(`  ... and ${items.length - 10} more`);
  const ok = confirm(`PERMANENTLY delete ${items.length} item(s)? There is no recycle bin and no undo.\n\n${lines.join('\n')}`);
  if (!ok) return;
  act(async () => {
    for (const e of items) await call('/api/delete', { path: join(dir, e.name) });
  }, `Deleted ${items.length} item(s) from /${dir}`);
}

// ---------- choosing files ----------

const queuedBytes = () => state.queue.reduce((sum, it) => sum + it.file.size, 0);
const noSpace = () => state.free !== null && queuedBytes() > state.free;
const relPath = (it) => join(it.dir, it.file.name);
const itemOk = (it) => validName(it.file.name) && (!it.dir || it.dir.split('/').every(validName));

// Files from <input type=file>; files picked through a folder carry webkitRelativePath "Folder/sub/name".
function fromFileList(files) {
  return Array.from(files, (file) => {
    const rel = file.webkitRelativePath || '';
    return { file, dir: rel.includes('/') ? rel.slice(0, rel.lastIndexOf('/')) : '' };
  });
}

async function walk(entry, dir, out) {
  if (entry.isFile) {
    out.push({ file: await new Promise((ok, fail) => entry.file(ok, fail)), dir });
  } else if (entry.isDirectory) {
    const sub = join(dir, entry.name);
    const reader = entry.createReader();
    let batch;
    do { // readEntries returns the folder in batches
      batch = await new Promise((ok, fail) => reader.readEntries(ok, fail));
      for (const e of batch) await walk(e, sub, out);
    } while (batch.length);
  }
}

// Dropped items must be read synchronously, before the drop event returns.
function takeDrop(dt) {
  const entries = Array.from(dt.items || [], (i) => i.webkitGetAsEntry?.()).filter(Boolean);
  const files = Array.from(dt.files);
  const read = entries.length
    ? (async () => { const out = []; for (const e of entries) await walk(e, '', out); return out; })()
    : Promise.resolve(fromFileList(files));
  read.then(choose, (err) => setStatus(`Cannot read the dropped items: ${err.message}`, 'error'));
}

function choose(items) {
  if (state.busy) return;
  const bad = items.filter((it) => !itemOk(it));
  state.queue = items.filter(itemOk);
  renderQueue();
  if (bad.length) {
    const names = bad.slice(0, 5).map((it) => `"${relPath(it)}"`).join(', ') + (bad.length > 5 ? ` and ${bad.length - 5} more` : '');
    setStatus(`Skipped ${bad.length} file(s) with an invalid name: ${names}. ${NAME_RULE}`, 'error');
  } else if (noSpace()) {
    setStatus(`Not enough space: the files need ${fmtSize(queuedBytes())}, only ${fmtSize(state.free)} is free.`, 'error');
  } else {
    setStatus('');
  }
}

function renderQueue() {
  const dest = $('dest');
  dest.replaceChildren(el('strong', { textContent: 'Home' }), ` /${state.cwd}`);
  if (state.free !== null) {
    dest.append(el('span', { className: noSpace() ? 'free low' : 'free', textContent: ` · ${fmtSize(state.free)} free` }));
  }

  const ul = $('queue');
  ul.replaceChildren(...state.queue.slice(0, 5).map((it) =>
    el('li', { title: relPath(it), textContent: `${relPath(it)} (${fmtSize(it.file.size)})` })));
  if (state.queue.length > 5) ul.append(el('li', { className: 'more', textContent: `and ${state.queue.length - 5} more` }));
  ul.hidden = !state.queue.length;

  const btn = $('uploadBtn');
  btn.disabled = state.busy || !state.queue.length || noSpace();
  btn.textContent = state.busy ? 'Uploading...'
    : !state.queue.length ? 'Choose files to upload'
    : noSpace() ? `Not enough space: ${fmtSize(queuedBytes())} needed`
    : `Upload ${state.queue.length} file(s), ${fmtSize(queuedBytes())}, to /${state.cwd}`;
}

// ---------- uploading ----------

function sendChunk(url, blob, onSent) {
  return new Promise((ok, fail) => {
    const xhr = new XMLHttpRequest(); // XHR, not fetch, for upload progress
    xhr.open('POST', url);
    xhr.upload.onprogress = (e) => onSent(e.loaded);
    xhr.onload = () => (xhr.status < 300 ? ok()
      : fail(Object.assign(new Error(xhr.responseText.trim() || `HTTP ${xhr.status}`), { status: xhr.status })));
    xhr.onerror = () => fail(Object.assign(new Error('network error'), { status: 0 }));
    xhr.send(blob);
  });
}

// Retries a chunk on network errors and server errors (not on "disk full").
async function withRetry(send) {
  for (let i = 0; ; i++) {
    try {
      return await send();
    } catch (err) {
      const retryable = err.status === 0 || (err.status >= 500 && err.status !== 507);
      if (!retryable || i >= RETRIES) throw err;
      setStatus(`${err.message} - retrying (${i + 1}/${RETRIES})...`);
      await new Promise((r) => setTimeout(r, 2000 * 2 ** i));
    }
  }
}

async function uploadOne(it, dir, onBytes) {
  const { id, chunkSize } = await call('/api/upload/init', { dir, subdir: it.dir, name: it.file.name, size: it.file.size });
  try {
    for (let start = 0, n = 0; start < it.file.size; start += chunkSize, n++) {
      const blob = it.file.slice(start, Math.min(start + chunkSize, it.file.size));
      await withRetry(() => sendChunk(`/api/upload/chunk?id=${enc(id)}&n=${n}`, blob, (sent) => onBytes(start + sent)));
      onBytes(start + blob.size);
    }
    await call('/api/upload/complete', { id });
  } catch (err) {
    call('/api/upload/abort', { id }).catch(() => {});
    throw err;
  }
}

function showProgress(sent, total, started) {
  const secs = (Date.now() - started) / 1000;
  $('fill').style.width = `${total ? (100 * sent) / total : 100}%`;
  $('ptext').textContent = `${fmtSize(sent)} / ${fmtSize(total)} · ${fmtSize(secs > 0 ? sent / secs : 0)}/s`;
}

async function startUpload() {
  const dir = state.cwd;
  const items = state.queue;
  const total = queuedBytes();
  const started = Date.now();
  let before = 0;
  let done = 0;
  state.busy = true;
  renderQueue();
  $('progress').hidden = false;
  showProgress(0, total, started);

  for (const [i, it] of items.entries()) {
    setStatus(`Uploading ${relPath(it)} (${i + 1}/${items.length}) to /${dir}`);
    try {
      await uploadOne(it, dir, (sent) => showProgress(before + sent, total, started));
    } catch (err) {
      setStatus(`Upload failed for ${relPath(it)}: ${err.message}`, 'error');
      break;
    }
    before += it.file.size;
    done++;
  }

  state.busy = false;
  state.queue = items.slice(done); // what is left can be uploaded again
  renderQueue();
  if (done === items.length) setStatus(`Uploaded ${done} file(s) to /${dir}`, 'success');
  if (dir === state.cwd) openDir(dir);
}

// ---------- wiring ----------

const drop = $('drop');
drop.addEventListener('click', () => $('pickFiles').click());
drop.addEventListener('keydown', (e) => {
  if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); $('pickFiles').click(); }
});
for (const zone of [drop, $('list')]) {
  zone.addEventListener('dragover', (e) => { e.preventDefault(); zone.classList.add('dragging'); });
  zone.addEventListener('dragleave', (e) => { if (!zone.contains(e.relatedTarget)) zone.classList.remove('dragging'); });
  zone.addEventListener('drop', (e) => { e.preventDefault(); zone.classList.remove('dragging'); takeDrop(e.dataTransfer); });
}
// Don't let the browser open files dropped elsewhere on the page.
window.addEventListener('dragover', (e) => e.preventDefault());
window.addEventListener('drop', (e) => e.preventDefault());
window.addEventListener('beforeunload', (e) => { if (state.busy) e.preventDefault(); });

for (const id of ['pickFiles', 'pickFolder']) {
  $(id).addEventListener('change', (e) => { choose(fromFileList(e.target.files)); e.target.value = ''; });
}
$('folderBtn').addEventListener('click', () => $('pickFolder').click());
$('uploadBtn').addEventListener('click', startUpload);
$('mkdirBtn').addEventListener('click', makeFolder);
$('renameBtn').addEventListener('click', renamePicked);
$('moveBtn').addEventListener('click', movePicked);
$('deleteBtn').addEventListener('click', deletePicked);
$('refreshBtn').addEventListener('click', () => openDir(state.cwd));
window.addEventListener('hashchange', () => openDir(hashDir()));

openDir(hashDir());
