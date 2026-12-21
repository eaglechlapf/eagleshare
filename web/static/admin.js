const $ = (id) => document.getElementById(id);
const CHUNK = 8 * 1024 * 1024; // passes the request limits of common proxies
const HEADERS = { 'X-EagleShare': '1' };

let data = { files: [], shares: [], folders: [], baseUrl: '', maxFileSize: 0 };
const selected = new Set();
const openFolders = new Set();

// --- Helpers ---------------------------------------------------------------

class ApiError extends Error {
  constructor(status, body) {
    super(t(body.error || 'The server reported an error.'));
    this.status = status;
    this.body = body;
  }
}

function checkStatus(status, body) {
  if (status === 401) location.reload(); // shows the login
  if (status >= 400) throw new ApiError(status, body || {});
  return body;
}

async function api(method, path, body) {
  let res;
  try {
    res = await fetch(path, {
      method,
      headers: body ? { ...HEADERS, 'Content-Type': 'application/json' } : HEADERS,
      body: body && JSON.stringify(body),
    });
  } catch {
    throw new Error(t('The server cannot be reached.'));
  }
  return checkStatus(res.status, await res.json().catch(() => null));
}

function el(tag, props = {}, ...children) {
  const node = Object.assign(document.createElement(tag), props);
  node.append(...children);
  return node;
}

function button(label, onclick, accessibleName) {
  const b = el('button', { type: 'button', className: 'quiet', textContent: label, onclick });
  if (accessibleName) b.setAttribute('aria-label', accessibleName);
  return b;
}

function formatSize(n) {
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (n >= 1000 && i < units.length - 1) { n /= 1000; i++; }
  return `${n.toLocaleString(LOCALE, { minimumFractionDigits: i ? 1 : 0, maximumFractionDigits: 1 })}\u00a0${units[i]}`;
}
const formatDate = (iso) => new Date(iso).toLocaleString(LOCALE, { dateStyle: 'medium', timeStyle: 'short' });

function showProblem(err) {
  $('problem').textContent = err ? err.message : '';
  $('problem').hidden = !err;
}

async function copy(text) {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    // The clipboard API only exists on HTTPS and localhost.
    const area = el('textarea', { value: text });
    (document.querySelector('dialog[open]') || document.body).append(area);
    area.select();
    const ok = document.execCommand('copy');
    area.remove();
    return ok;
  }
}

async function copyWithFeedback(btn, url) {
  const label = btn.dataset.label || (btn.dataset.label = btn.textContent);
  btn.textContent = await copy(url) ? t('Copied') : t('Please copy it by hand');
  setTimeout(() => { btn.textContent = label; }, 2000);
}

function confirmDelete(title, text, action) {
  $('confirm-title').textContent = title;
  $('confirm-text').textContent = text;
  $('confirm-yes').textContent = action;
  const dialog = $('confirm');
  dialog.returnValue = '';
  dialog.showModal();
  return new Promise((resolve) => {
    dialog.addEventListener('close', () => resolve(dialog.returnValue === 'yes'), { once: true });
  });
}

// --- Lists -----------------------------------------------------------------

const shareUrl = (share) => `${data.baseUrl || location.origin}/s/${share.id}`;

async function refresh() {
  data = await api('GET', '/api/state');
  render();
}

function render() {
  const known = new Set(data.files.filter((f) => !f.missing).map((f) => f.id));
  for (const id of selected) if (!known.has(id)) selected.delete(id);

  $('limit').hidden = !data.maxFileSize;
  $('limit').textContent = t('Up to {size} per file', { size: formatSize(data.maxFileSize) });
  renderFiles();
  $('shares').replaceChildren(...data.shares.map(shareRow));
  $('shares-empty').hidden = data.shares.length > 0;
  renderSelection();
}

const byName = (a, b) => a.name.localeCompare(b.name, LOCALE);
// Ignores case and accents, like the search on the public page.
const searchKey = (text) => text.toLowerCase().normalize('NFD').replace(/\p{Mn}/gu, '').replaceAll('ß', 'ss');

function renderFiles() {
  const words = searchKey($('filter').value).split(/\s+/).filter(Boolean);
  const names = new Map(data.folders.map((f) => [f.id, f.name]));
  const matches = data.files.filter((f) => {
    const text = searchKey(`${f.name}\n${names.get(f.folderId) || ''}`);
    return words.every((word) => text.includes(word));
  });
  const folders = data.folders.toSorted(byName)
    .map((folder) => ({ folder, files: matches.filter((f) => f.folderId === folder.id) }))
    .filter(({ files }) => files.length || !words.length);
  $('filter').hidden = data.files.length === 0;
  $('folders').replaceChildren(...folders.map(({ folder, files }) => folderGroup(folder, files, words.length > 0)));
  $('files').replaceChildren(...matches.filter((f) => !names.has(f.folderId)).map(fileRow));
  $('files-empty').hidden = data.files.length > 0 && matches.length > 0;
  $('files-empty').textContent = data.files.length ? t('No file found.') : t('No files yet. Upload the first one above.');
}

function folderGroup(folder, files, searching) {
  const group = el('details', { className: 'folder', open: searching || openFolders.has(folder.id) });
  // While searching every match is unfolded, which is not the admin's choice.
  if (!searching) group.addEventListener('toggle', () => { if (group.open) openFolders.add(folder.id); else openFolders.delete(folder.id); });
  const actions = el('div', { className: 'buttons' },
    button(t('Rename folder'), () => askFolderName(t('Rename folder'), folder.name, (name) => api('PUT', `/api/folders/${folder.id}`, { name })), t('Rename folder {name}', { name: folder.name })),
    button(t('Delete folder'), async () => {
      if (await confirmDelete(t('Delete folder?'), t('The folder “{name}” will be removed. Its files are kept and will no longer be in a folder.', { name: folder.name }), t('Delete folder'))) {
        await run(() => api('DELETE', `/api/folders/${folder.id}`));
      }
    }, t('Delete folder {name}', { name: folder.name })));
  group.append(
    el('summary', {}, el('span', { className: 'name', textContent: folder.name }), el('span', { className: 'meta', textContent: count(files.length, '{n} file', '{n} files') })),
    el('ul', { className: 'rows' }, ...files.map(fileRow)), actions);
  return group;
}

function renderSelection() {
  $('selection').hidden = selected.size === 0;
  $('selection-text').textContent = count(selected.size, '{n} file selected', '{n} files selected');
}

function fileRow(file) {
  const box = el('input', { type: 'checkbox', id: `file-${file.id}`, checked: selected.has(file.id), disabled: file.missing });
  box.addEventListener('change', () => {
    if (box.checked) selected.add(file.id); else selected.delete(file.id);
    renderSelection();
  });
  const meta = file.missing ? t('Missing from the upload folder')
    : `${formatSize(file.size)} · ${formatDate(file.createdAt)}${file.public ? ` · ${t('public')}` : ''}`;
  const publish = button(file.public ? t('Unpublish') : t('Publish'), () => run(() => api('PUT', `/api/files/${file.id}`, { public: !file.public })),
    file.public ? t('Remove {name} from the start page', { name: file.name }) : t('Show {name} on the start page', { name: file.name }));
  publish.title = file.public ? t('Remove from the start page') : t('Show to everyone on the start page');
  const label = el('label', { className: 'main', htmlFor: box.id },
    el('span', { className: 'name', textContent: file.name }),
    el('span', { className: 'meta', textContent: file.diskName === file.name ? meta : `${meta} · ${t('stored as {name}', { name: file.diskName })}` }));
  const remove = button(t('Delete'), async () => {
    const links = data.shares.filter((s) => s.fileIds.includes(file.id)).length;
    const text = [t('“{name}” will be permanently deleted from the server.', { name: file.name })];
    if (links) text.push(count(links, 'It is part of {n} link and will no longer be available there.', 'It is part of {n} links and will no longer be available there.'));
    if (await confirmDelete(t('Delete file?'), text.join(' '), t('Delete file'))) await run(() => api('DELETE', `/api/files/${file.id}`));
  }, t('Delete {name}', { name: file.name }));
  return el('li', { className: file.missing ? 'off' : '' }, box, label, el('div', { className: 'buttons' }, ...(file.missing ? [] : [publish]), remove));
}

function shareRow(share) {
  const files = share.fileIds.map((id) => data.files.find((f) => f.id === id)).filter(Boolean);
  const name = share.title || (files.length === 1 ? files[0].name : t('{names} and {n} more', { names: files[0]?.name, n: files.length - 1 }));
  const meta = [
    count(files.length, '{n} file', '{n} files'),
    share.expired ? t('expired') : share.expiresAt ? t('until {date}', { date: formatDate(share.expiresAt) }) : t('never expires'),
    share.hasPassword && t('with password'),
    count(share.downloads, '{n} download', '{n} downloads'),
  ].filter(Boolean).join(' · ');
  const buttons = el('div', { className: 'buttons' });
  if (!share.expired) {
    const copyButton = button(t('Copy'), () => copyWithFeedback(copyButton, shareUrl(share)), t('Copy the link to {name}', { name }));
    buttons.append(copyButton, button(t('Open'), () => window.open(`/s/${share.id}`, '_blank', 'noopener'), t('Open the link to {name}', { name })));
  }
  buttons.append(button(t('Delete'), async () => {
    if (await confirmDelete(t('Delete link?'), t('The link to “{name}” will stop working. The files are kept.', { name }), t('Delete link'))) {
      await run(() => api('DELETE', `/api/shares/${share.id}`));
    }
  }, t('Delete the link to {name}', { name })));
  return el('li', { className: share.expired ? 'off' : '' },
    el('div', { className: 'main' }, el('span', { className: 'name', textContent: name }), el('span', { className: 'meta', textContent: meta })), buttons);
}

async function run(action) {
  try {
    showProblem(null);
    await action();
    await refresh();
  } catch (err) {
    showProblem(err);
  }
}

// --- Uploads ---------------------------------------------------------------

const queue = [];
let uploading = false;

function enqueue(files) {
  for (const file of files) {
    const job = { file, cancelled: false, xhr: null };
    job.bar = el('progress', { max: 1, value: 0 });
    job.bar.setAttribute('aria-label', t('Upload of {name}', { name: file.name }));
    job.meta = el('span', { className: 'meta', textContent: t('Waiting') });
    job.button = button(t('Cancel'), () => cancel(job), t('Cancel the upload of {name}', { name: file.name }));
    job.row = el('li', {}, el('div', { className: 'main' }, el('span', { className: 'name', textContent: file.name }), job.meta, job.bar), job.button);
    $('uploads').append(job.row);
    queue.push(job);
  }
  work();
}

function cancel(job) {
  job.cancelled = true;
  job.xhr?.abort();
  job.row.remove();
}

async function work() {
  if (uploading) return;
  uploading = true;
  while (queue.length) {
    const job = queue.shift();
    if (job.cancelled) continue;
    try {
      const file = await upload(job);
      if (file) {
        selected.add(file.id);
        job.row.remove();
        await refresh();
      }
    } catch (err) {
      job.bar.remove();
      job.meta.textContent = err.message;
      job.meta.className = 'meta error';
      job.button.textContent = t('Dismiss');
      job.button.removeAttribute('aria-label');
    }
  }
  uploading = false;
}

async function upload(job) {
  const { file } = job;
  const { id } = await api('POST', '/api/uploads', { name: file.name, size: file.size });
  const path = `/api/uploads/${id}`;
  const discard = () => retry(() => api('DELETE', path)).catch(() => {});
  try {
    let offset = 0;
    let failures = 0;
    while (offset < file.size && !job.cancelled) {
      try {
        const start = offset;
        const res = await sendChunk(job, `${path}?offset=${start}`, file.slice(start, start + CHUNK), (sent) => progress(job, start + sent));
        offset = res.offset;
        failures = 0;
      } catch (err) {
        if (job.cancelled) break;
        const temporary = !err.status || err.status === 409 || err.status === 400 || (err.status >= 502 && err.status <= 504);
        if (!temporary || ++failures > 8) throw err;
        job.meta.textContent = t('Connection lost, trying again …');
        await sleep(Math.min(1000 * 2 ** (failures - 1), 15000));
        try {
          offset = (await api('GET', path)).offset;
        } catch (statusError) {
          if (statusError.status === 404) throw statusError;
        }
      }
    }
    if (job.cancelled) {
      discard();
      return null;
    }
    job.meta.textContent = t('Saving');
    return await api('POST', `${path}/complete`);
  } catch (err) {
    discard();
    throw err;
  }
}

function progress(job, sent) {
  job.bar.value = sent / job.file.size;
  job.meta.textContent = t('{sent} of {total}', { sent: formatSize(sent), total: formatSize(job.file.size) });
}

// XMLHttpRequest, because fetch cannot report upload progress.
function sendChunk(job, url, blob, onprogress) {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    job.xhr = xhr;
    xhr.open('PUT', url);
    xhr.setRequestHeader('X-EagleShare', '1');
    xhr.upload.onprogress = (e) => onprogress(e.loaded);
    xhr.onload = () => {
      let body = null;
      try { body = JSON.parse(xhr.responseText); } catch { /* an error page of a proxy */ }
      try { resolve(checkStatus(xhr.status, body)); } catch (err) { reject(err); }
    };
    xhr.onerror = xhr.onabort = () => reject(new Error(t('The connection was lost or the file cannot be read.')));
    xhr.send(blob);
  });
}

const sleep = (ms) => new Promise((resolve) => { setTimeout(resolve, ms); });

// An aborted chunk may keep the upload busy on the server for a moment.
async function retry(action) {
  for (let i = 0; ; i++) {
    try { return await action(); } catch (err) {
      if (err.status !== 409 || i >= 4) throw err;
      await sleep(500);
    }
  }
}

$('picker').addEventListener('change', () => {
  enqueue($('picker').files);
  $('picker').value = '';
});
addEventListener('dragover', (e) => {
  if (![...e.dataTransfer.types].includes('Files')) return;
  e.preventDefault();
  $('drop').classList.add('over');
});
addEventListener('dragleave', (e) => { if (!e.relatedTarget) $('drop').classList.remove('over'); });
addEventListener('drop', (e) => {
  if (![...e.dataTransfer.types].includes('Files')) return;
  e.preventDefault();
  $('drop').classList.remove('over');
  const items = [...e.dataTransfer.items].filter((i) => i.kind === 'file');
  const folders = items.filter((i) => i.webkitGetAsEntry?.()?.isDirectory);
  showProblem(folders.length ? new Error(t('Folders cannot be uploaded. Select the files inside or pack the folder first.')) : null);
  enqueue(items.filter((i) => !folders.includes(i)).map((i) => i.getAsFile()).filter(Boolean));
});
addEventListener('beforeunload', (e) => { if (uploading) e.preventDefault(); });

// --- Creating links --------------------------------------------------------

const form = $('share-form');

$('selection-clear').addEventListener('click', () => { selected.clear(); render(); });
$('selection-share').addEventListener('click', () => {
  form.reset();
  form.hidden = false;
  $('share-result').hidden = true;
  $('custom-expiry').hidden = true;
  form.querySelector('.error').hidden = true;
  const names = data.files.filter((f) => selected.has(f.id)).map((f) => f.name);
  $('share-files').textContent = names.length > 3 ? t('{names} and {n} more', { names: names.slice(0, 2).join(', '), n: names.length - 2 }) : names.join(', ');
  $('share-dialog').showModal();
});
for (const b of document.querySelectorAll('[data-close]')) b.addEventListener('click', () => b.closest('dialog').close());

form.expiry.addEventListener('change', () => {
  const custom = form.expiry.value === 'custom';
  $('custom-expiry').hidden = !custom;
  form.date.required = custom;
});

form.addEventListener('submit', async (e) => {
  e.preventDefault();
  const error = form.querySelector('.error');
  const submit = form.querySelector('.primary');
  let expiresAt = null;
  if (form.expiry.value === 'custom') expiresAt = new Date(form.date.value).toISOString();
  else if (form.expiry.value) expiresAt = new Date(Date.now() + form.expiry.value * 86400000).toISOString();
  submit.disabled = true;
  error.hidden = true;
  try {
    const share = await api('POST', '/api/shares', {
      title: form.title.value, password: form.password.value, expiresAt, fileIds: [...selected],
    });
    selected.clear();
    await refresh();
    const url = shareUrl(share);
    $('share-url').value = url;
    const local = ['localhost', '127.0.0.1', '[::1]'].includes(new URL(url).hostname);
    const hints = [];
    if (local) hints.push(t('This link only works on this computer. Set BASE_URL to the address at which others can reach the server.'));
    if (share.hasPassword) hints.push(t('The password is not part of the link. It is best to send it another way.'));
    $('share-hint').textContent = hints.join(' ');
    $('share-hint').hidden = hints.length === 0;
    form.hidden = true;
    $('share-result').hidden = false;
    $('share-copy').focus();
  } catch (err) {
    error.textContent = err.message;
    error.hidden = false;
  }
  submit.disabled = false;
});
$('share-copy').addEventListener('click', () => copyWithFeedback($('share-copy'), $('share-url').value));
$('share-url').addEventListener('focus', () => $('share-url').select());

// --- Folders ---------------------------------------------------------------

$('filter').addEventListener('input', renderFiles);

// Runs the action of a dialog and closes it, or shows there what went wrong.
async function submitDialog(dialogForm, action) {
  const error = dialogForm.querySelector('.error');
  const submit = dialogForm.querySelector('.primary');
  submit.disabled = true;
  error.hidden = true;
  try {
    await action();
    await refresh();
    dialogForm.closest('dialog').close();
  } catch (err) {
    error.textContent = err.message;
    error.hidden = false;
  }
  submit.disabled = false;
}

const nameForm = $('name-form');
let saveFolderName;

function askFolderName(title, current, save) {
  saveFolderName = save;
  $('name-heading').textContent = title;
  nameForm.querySelector('.error').hidden = true;
  nameForm.folderName.value = current;
  $('name-dialog').showModal();
  nameForm.folderName.select();
}
$('folder-new').addEventListener('click', () => askFolderName(t('New folder'), '', async (name) => {
  openFolders.add((await api('POST', '/api/folders', { name })).id);
}));
nameForm.addEventListener('submit', (e) => {
  e.preventDefault();
  submitDialog(nameForm, () => saveFolderName(nameForm.folderName.value));
});

const moveForm = $('move-form');
const NEW_FOLDER = 'new';

function updateMoveForm() {
  const isNew = moveForm.folder.value === NEW_FOLDER;
  $('move-new').hidden = !isNew;
  moveForm.newFolder.required = isNew;
}
moveForm.folder.addEventListener('change', updateMoveForm);
$('selection-move').addEventListener('click', () => {
  const files = data.files.filter((f) => selected.has(f.id));
  moveForm.reset();
  moveForm.querySelector('.error').hidden = true;
  const option = (value, textContent) => el('option', { value, textContent });
  moveForm.folder.replaceChildren(...data.folders.toSorted(byName).map((f) => option(f.id, f.name)), option(NEW_FOLDER, t('New folder …')));
  if (files.some((f) => f.folderId)) moveForm.folder.append(option('', t('No folder')));
  $('move-files').textContent = files.length === 1 ? files[0].name : count(files.length, '{n} file', '{n} files');
  $('move-publish').hidden = files.every((f) => f.public);
  updateMoveForm();
  $('move-dialog').showModal();
});
moveForm.addEventListener('submit', (e) => {
  e.preventDefault();
  submitDialog(moveForm, async () => {
    const isNew = moveForm.folder.value === NEW_FOLDER;
    const { folderId } = await api('POST', '/api/files/move', {
      fileIds: [...selected],
      folderId: isNew ? '' : moveForm.folder.value,
      newFolder: isNew ? moveForm.newFolder.value : null,
      publish: moveForm.publish.checked,
    });
    if (folderId) openFolders.add(folderId);
    selected.clear();
  });
});

$('logout').addEventListener('click', async () => {
  try {
    await api('POST', '/api/logout');
    location.reload();
  } catch (err) {
    showProblem(err);
  }
});

refresh().catch(showProblem);
