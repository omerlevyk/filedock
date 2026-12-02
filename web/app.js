'use strict';

const $ = (s) => document.querySelector(s);
let cwd = '';

const joinPath = (dir, name) => (dir ? dir + '/' + name : name);
const q = encodeURIComponent;

function el(tag, props = {}, ...children) {
  const e = document.createElement(tag);
  Object.assign(e, props);
  e.append(...children);
  return e;
}

function button(text, onClick) {
  return el('button', { type: 'button', textContent: text, onclick: onClick });
}

function dirLink(text, dir) {
  return el('a', { href: '#' + q(dir), textContent: text });
}

function fmtSize(n) {
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  return (i ? n.toFixed(1) : n) + ' ' + units[i];
}

async function api(url, body) {
  const opts = body === undefined ? {} : {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  };
  const res = await fetch(url, opts);
  if (!res.ok) throw new Error((await res.text()).trim() || res.statusText);
  return res.status === 204 ? null : res.json();
}

async function refresh() {
  const dir = decodeURIComponent(location.hash.slice(1));
  try {
    const entries = await api('/api/list?path=' + q(dir));
    cwd = dir;
    renderCrumbs();
    renderList(entries);
  } catch (err) {
    alert(err.message);
    if (dir) location.hash = '';
  }
}

function renderCrumbs() {
  const nav = $('#crumbs');
  nav.replaceChildren(dirLink('Home', ''));
  let acc = '';
  for (const part of cwd ? cwd.split('/') : []) {
    acc = joinPath(acc, part);
    nav.append(' / ', dirLink(part, acc));
  }
}

function renderList(entries) {
  const tbody = $('#files');
  tbody.replaceChildren();
  if (!entries.length) {
    tbody.append(el('tr', {}, el('td', { colSpan: 4, className: 'empty', textContent: 'Empty folder' })));
  }
  for (const e of entries) {
    const full = joinPath(cwd, e.name);
    const name = e.isDir
      ? dirLink(e.name + '/', full)
      : el('a', { href: '/api/download?path=' + q(full), textContent: e.name });
    tbody.append(el('tr', {},
      el('td', {}, name),
      el('td', { textContent: e.isDir ? '' : fmtSize(e.size) }),
      el('td', { textContent: new Date(e.modTime).toLocaleString() }),
      el('td', { className: 'actions' },
        button('Rename', () => rename(e.name)),
        button('Move', () => move(e.name)),
        button('Delete', () => remove(e.name, e.isDir)))));
  }
}

async function run(action) {
  try { await action(); } catch (err) { alert(err.message); }
  refresh();
}

function mkdir() {
  const name = prompt('Folder name');
  if (name) run(() => api('/api/mkdir', { path: joinPath(cwd, name) }));
}

function rename(name) {
  const to = prompt('New name', name);
  if (to && to !== name) run(() => api('/api/move', { from: joinPath(cwd, name), to: joinPath(cwd, to) }));
}

function move(name) {
  const dir = prompt('Move to folder (empty = Home)', cwd);
  if (dir === null) return;
  const target = dir.replace(/^\/+|\/+$/g, '');
  run(() => api('/api/move', { from: joinPath(cwd, name), to: joinPath(target, name) }));
}

function remove(name, isDir) {
  const what = isDir ? `folder "${name}" and everything in it` : `"${name}"`;
  if (confirm(`Delete ${what}?`)) run(() => api('/api/delete', { path: joinPath(cwd, name) }));
}

// One request per file: smaller requests and a progress bar per file.
function uploadOne(file, dir, progress) {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    xhr.open('POST', '/api/upload?path=' + q(dir));
    xhr.upload.onprogress = (e) => { if (e.lengthComputable) progress.value = e.loaded / e.total; };
    xhr.onload = () => (xhr.status < 300 ? resolve() : reject(new Error(xhr.responseText.trim() || xhr.statusText)));
    xhr.onerror = () => reject(new Error('network error'));
    const form = new FormData();
    form.append('file', file);
    xhr.send(form);
  });
}

async function uploadFiles(files) {
  const dir = cwd;
  for (const file of files) {
    const progress = el('progress', { max: 1, value: 0 });
    const row = el('li', {}, file.name + ' ', progress);
    $('#uploads').append(row);
    try {
      await uploadOne(file, dir, progress);
      row.remove();
    } catch (err) {
      row.className = 'error';
      row.append(' ' + err.message);
    }
  }
  refresh();
}

$('#mkdir').addEventListener('click', mkdir);
$('#picker').addEventListener('change', (e) => {
  const files = [...e.target.files];
  e.target.value = '';
  uploadFiles(files);
});
document.addEventListener('dragover', (e) => {
  e.preventDefault();
  document.body.classList.add('dragging');
});
document.addEventListener('dragleave', (e) => {
  if (!e.relatedTarget) document.body.classList.remove('dragging');
});
document.addEventListener('drop', (e) => {
  e.preventDefault();
  document.body.classList.remove('dragging');
  uploadFiles([...e.dataTransfer.files]);
});
window.addEventListener('hashchange', refresh);
refresh();
