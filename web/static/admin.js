let data = { files: [], shares: [], uploadLinks: [], folders: [], baseUrl: '', maxFileSize: 0 };
const selected = new Set();
let chosen = []; // the files of the open dialog, while an upload may select more
const openFolders = new Set();

// --- Helpers ---------------------------------------------------------------

const formatDate = (iso) => new Date(iso).toLocaleString(LOCALE, { dateStyle: 'medium', timeStyle: 'short' });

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

function confirmAction(title, text, action) {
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

const linkUrl = (path) => `${data.baseUrl || location.origin}${path}`;

let requested = 0;
let shown = 0;

async function refresh() {
  await load();
}

// For changes that do not come from a click: rows must not move while somebody
// is about to click, or the click would hit another file.
async function refreshQuietly() {
  await load(pointerAway);
}

async function load(ready) {
  const number = ++requested;
  const state = await api('GET', '/api/state');
  await ready?.();
  if (number < shown) return; // a later request was faster
  shown = number;
  // A folder opens for files that have just arrived through an upload link.
  const old = new Set(data.files.map((f) => f.id));
  if (data.version !== undefined) for (const f of state.files) if (f.linkId && f.folderId && !old.has(f.id)) openFolders.add(f.folderId);
  data = state;
  show();
}

function show() {
  const order = () => [...document.querySelectorAll('main [data-id]')].map((row) => row.dataset.id).join();
  const before = order();
  keepFocus(render);
  if (before && order() !== before) ignoreClicks();
}

// Those who aimed at a row before it moved get a moment to look again. A mouse
// that has not moved since then still aims at the old row, however late it is.
let mouse = null; // where it is
let restingAt = null; // where it was when the rows moved, until it leaves
let ignoreUntil = 0;

function ignoreClicks() {
  ignoreUntil = performance.now() + 500;
  restingAt = mouse;
}
addEventListener('pointermove', (e) => {
  if (e.pointerType !== 'mouse') return;
  mouse = { x: e.clientX, y: e.clientY };
  if (restingAt && Math.hypot(mouse.x - restingAt.x, mouse.y - restingAt.y) > 5) restingAt = null;
}, true);
addEventListener('click', (e) => {
  // The keyboard (detail 0) is safe, because the focus moves with its row.
  if (e.detail === 0 || !e.target.closest('main [data-id], #uploads li')) return;
  if (performance.now() > ignoreUntil && !(restingAt && e.pointerType !== 'touch')) return;
  e.preventDefault();
  e.stopPropagation();
}, true);

// Rendering replaces the rows, but whoever uses the keyboard stays in place.
function keepFocus(action) {
  const controls = 'a, button, input, summary';
  const active = document.activeElement;
  const place = active?.closest('main [data-id]');
  const index = place && [...place.querySelectorAll(controls)].indexOf(active);
  action();
  if (place) document.querySelector(`main [data-id="${place.dataset.id}"]`)?.querySelectorAll(controls)[index]?.focus({ preventScroll: true });
}

// Shows changes as soon as they happen, for example files from visitors.
async function follow() {
  for (;;) {
    try {
      while (document.hidden) await new Promise((resolve) => { document.addEventListener('visibilitychange', resolve, { once: true }); });
      const { version } = await api('GET', `/api/changes?version=${data.version}`);
      if (data.version >= version) continue; // already shown, it was a change from this page
      await refreshQuietly();
      await sleep(1000); // many files at once need no more than this
    } catch {
      await sleep(5000);
    }
  }
}

// Gives a pointer that is on a button a few seconds to click or to leave.
async function pointerAway() {
  for (let i = 0; i < 25 && document.querySelector('main .rows .button:hover, main .rows button:hover, main .folder button:hover'); i++) await sleep(200);
}

function render() {
  const known = new Set(data.files.filter((f) => !f.missing).map((f) => f.id));
  for (const id of selected) if (!known.has(id)) selected.delete(id);

  renderFiles();
  $('shares').replaceChildren(...data.shares.map(shareRow));
  $('shares-empty').hidden = data.shares.length > 0;
  $('receive').replaceChildren(...data.uploadLinks.map(uploadLinkRow));
  $('receive-empty').hidden = data.uploadLinks.length > 0;
  renderSelection();
}

const byName = (a, b) => a.name.localeCompare(b.name, LOCALE);
// Ignores case and accents, like the search on the public page.
const searchKey = (text) => text.toLowerCase().normalize('NFD').replace(/\p{Mn}/gu, '').replaceAll('ß', 'ss');

const searchWords = (query) => searchKey(query).split(/\s+/).filter(Boolean);

function fileFilter(query) {
  const words = searchWords(query);
  const names = new Map(data.folders.map((f) => [f.id, f.name]));
  return (f) => {
    const text = searchKey(`${f.name}\n${names.get(f.folderId) || ''}`);
    return words.every((word) => text.includes(word));
  };
}

function renderFiles() {
  const searching = searchWords($('filter').value).length > 0;
  const known = new Set(data.folders.map((f) => f.id));
  const matches = listed();
  const folders = data.folders.toSorted(byName)
    .map((folder) => ({ folder, files: matches.filter((f) => f.folderId === folder.id) }))
    .filter(({ files }) => files.length || !searching);
  $('filter').hidden = data.files.length === 0;
  $('folders').replaceChildren(...folders.map(({ folder, files }) => folderGroup(folder, files, searching)));
  $('files').replaceChildren(...matches.filter((f) => !known.has(f.folderId)).map(fileRow));
  $('files-empty').hidden = data.files.length > 0 && matches.length > 0;
  $('files-empty').textContent = data.files.length ? t('No file found.') : t('No files yet. Upload the first one above.');
}

function folderGroup(folder, files, searching) {
  const group = el('details', { className: 'folder', open: searching || openFolders.has(folder.id) });
  group.dataset.id = folder.id;
  // While searching every match is unfolded, which is not the admin's choice.
  if (!searching) group.addEventListener('toggle', () => { if (group.open) openFolders.add(folder.id); else openFolders.delete(folder.id); });
  const actions = el('div', { className: 'buttons' },
    selects(button(''), t('Select all'), () => files, folder.name),
    button(t('Rename folder'), () => askFolderName(t('Rename folder'), folder.name, (name) => api('PUT', `/api/folders/${folder.id}`, { name })), t('Rename folder {name}', { name: folder.name })),
    button(t('Delete folder'), async () => {
      if (await confirmAction(t('Delete folder?'), t('The folder “{name}” will be removed. Its files are kept and will no longer be in a folder.', { name: folder.name }), t('Delete folder'))) {
        await run(() => api('DELETE', `/api/folders/${folder.id}`));
      }
    }, t('Delete folder {name}', { name: folder.name })));
  group.append(
    el('summary', {}, el('span', { className: 'name', textContent: folder.name }), el('span', { className: 'meta', textContent: count(files.length, '{n} file', '{n} files') })),
    actions, el('ul', { className: 'rows' }, ...files.map(fileRow)));
  return group;
}

const unselect = (ids) => ids.forEach((id) => selected.delete(id));

// The files that the list shows with the current search, also in closed folders.
const listed = () => data.files.filter(fileFilter($('filter').value));

const selectable = (files) => files.filter((f) => !f.missing && !deleting.has(f.id)).map((f) => f.id);

// Turns a button into one that selects a group of files, or none of them if all
// are selected already.
function selects(b, label, files, name) {
  b.classList.add('selects');
  b.addEventListener('click', () => {
    const ids = selectable(files());
    if (ids.every((id) => selected.has(id))) unselect(ids);
    else for (const id of ids) selected.add(id);
    render();
  });
  b.update = () => {
    const ids = selectable(files());
    b.hidden = ids.length === 0;
    b.textContent = ids.every((id) => selected.has(id)) ? t('Select none') : label;
    if (name) b.setAttribute('aria-label', `${b.textContent}: ${name}`);
  };
  return b;
}

function renderSelection() {
  for (const b of document.querySelectorAll('.selects')) b.update();
  $('selection').hidden = selected.size === 0;
  $('selection-text').textContent = count(selected.size, '{n} file selected', '{n} files selected');
}

function row(id, off, ...content) {
  const li = el('li', { className: off ? 'off' : '' }, ...content);
  li.dataset.id = id;
  return li;
}

const downloadUrl = (id) => `/api/files/${id}/download`;

function fileRow(file) {
  const box = el('input', { type: 'checkbox', id: `file-${file.id}`, checked: selected.has(file.id), disabled: file.missing });
  box.addEventListener('change', () => {
    if (box.checked) selected.add(file.id); else selected.delete(file.id);
    renderSelection();
  });
  const busy = deleting.has(file.id);
  const meta = busy ? t('Deleting …') : [
    file.undeleted && t('Could not be deleted, see the container log'),
    ...(file.missing ? [t('Missing from the upload folder')] : [formatSize(file.size), formatDate(file.createdAt), file.public && t('public')]),
    file.linkId && (file.linkTitle ? t('received via “{title}”', { title: file.linkTitle }) : t('received via upload link')),
    file.diskName !== file.name && t('stored as {name}', { name: file.diskName }),
  ].filter(Boolean).join(' · ');
  const publish = button(file.public ? t('Unpublish') : t('Publish'), async () => {
    // Strangers must not get on the start page through a slip of the mouse.
    if (!file.public && file.linkId && !await confirmAction(t('Publish file?'), t('“{name}” was sent by a visitor. Everyone will see it on the start page.', { name: file.name }), t('Publish'))) return;
    await run(() => api('PUT', `/api/files/${file.id}`, { public: !file.public }));
  },
    file.public ? t('Remove {name} from the start page', { name: file.name }) : t('Show {name} on the start page', { name: file.name }));
  publish.title = file.public ? t('Remove from the start page') : t('Show to everyone on the start page');
  const label = el('label', { className: 'main', htmlFor: box.id },
    el('span', { className: 'name', textContent: file.name }),
    el('span', { className: 'meta', textContent: meta }));
  const remove = button(t('Delete'), () => deleteFiles([file.id]), t('Delete {name}', { name: file.name }));
  const download = el('a', { className: 'button quiet', href: downloadUrl(file.id), download: '', textContent: t('Download') });
  download.setAttribute('aria-label', t('Download {name}', { name: file.name }));
  const li = row(file.id, file.missing || busy, box, label, el('div', { className: 'buttons' }, ...(file.missing ? [] : [download, publish]), remove));
  li.inert = busy;
  return li;
}

const deleting = new Set(); // files the server is deleting right now

async function deleteFiles(ids) {
  const files = data.files.filter((f) => ids.includes(f.id));
  if (!files.length) return;
  const links = data.shares.filter((s) => s.fileIds.some((id) => ids.includes(id))).length;
  // The selection may contain files that a search or a closed folder hides.
  const names = files.slice(0, 8).map((f) => f.name).join('\n');
  const text = files.length === 1
    ? [t('“{name}” will be permanently deleted from the server.', { name: files[0].name })]
    : [t('These files will be permanently deleted from the server:'), files.length > 8 ? t('{names} and {n} more', { names, n: files.length - 8 }) : names];
  if (links && files.length === 1) text.push(count(links, 'It is part of {n} link and will no longer be available there.', 'It is part of {n} links and will no longer be available there.'));
  else if (links) text.push(count(links, '{n} link contains some of these files and will no longer offer them.', '{n} links contain some of these files and will no longer offer them.'));
  const title = files.length === 1 ? t('Delete file?') : t('Delete {n} files?', { n: files.length });
  if (!await confirmAction(title, text.join(files.length === 1 ? ' ' : '\n\n'), files.length === 1 ? t('Delete file') : t('Delete files'))) return;

  await run(async () => {
    ids = files.map((f) => f.id);
    for (const id of ids) deleting.add(id);
    unselect(ids);
    show();
    try {
      await api('POST', '/api/files/delete', { fileIds: ids });
      // They disappear at once, however long the next answer takes. Answers
      // from before the deletion must not bring them back.
      shown = ++requested;
      data.files = data.files.filter((f) => !ids.includes(f.id));
    } finally {
      for (const id of ids) deleting.delete(id);
      show();
    }
  });
}

function shareRow(share) {
  const files = share.fileIds.map((id) => data.files.find((f) => f.id === id)).filter(Boolean);
  const name = share.title || (files.length === 1 ? files[0].name : t('{names} and {n} more', { names: files[0]?.name, n: files.length - 1 }));
  const meta = [
    count(files.length, '{n} file', '{n} files'),
    expiryText(share),
    share.hasPassword && t('with password'),
    count(share.downloads, '{n} download', '{n} downloads'),
  ].filter(Boolean).join(' · ');
  return linkRow(name, meta, `/s/${share.id}`, share.expired, t('The link to “{name}” will stop working. The files are kept.', { name }), `/api/shares/${share.id}`, () => {
    openLinkForm(shareForm, share);
    openPicker(share); // after the form was reset
  });
}

function uploadLinkRow(link) {
  const name = link.title || t('Upload link');
  const meta = [
    link.maxFiles ? t('{n} of {max} files received', { n: link.received, max: link.maxFiles }) : count(link.received, '{n} file received', '{n} files received'),
    link.maxFileSize && t('up to {size} each', { size: formatSize(link.maxFileSize) }),
    expiryText(link),
    link.hasPassword && t('with password'),
  ].filter(Boolean).join(' · ');
  return linkRow(name, meta, `/u/${link.id}`, link.expired, t('Nobody can send files through “{name}” any more. The files that have arrived are kept.', { name }), `/api/upload-links/${link.id}`, () => openLinkForm(receiveForm, link),
    selects(button(''), t('Select files'), () => data.files.filter((f) => f.linkId === link.id), name));
}

const expiryText = (link) => (link.expired ? t('expired') : link.expiresAt ? t('until {date}', { date: formatDate(link.expiresAt) }) : t('never expires'));

function linkRow(name, meta, path, expired, warning, apiPath, edit, ...more) {
  const buttons = el('div', { className: 'buttons' });
  if (!expired) {
    const copyButton = button(t('Copy'), () => copyWithFeedback(copyButton, linkUrl(path)), t('Copy the link to {name}', { name }));
    buttons.append(copyButton, button(t('Open'), () => window.open(path, '_blank', 'noopener'), t('Open the link to {name}', { name })));
  }
  buttons.append(...more, button(t('Edit'), edit, t('Edit the link to {name}', { name })), button(t('Delete'), async () => {
    if (await confirmAction(t('Delete link?'), warning, t('Delete link'))) await run(() => api('DELETE', apiPath));
  }, t('Delete the link to {name}', { name })));
  return row(path, expired,
    el('div', { className: 'main' }, el('span', { className: 'name', textContent: name }), el('span', { className: 'meta', textContent: meta })), buttons);
}

// Shows the current state after a failure as well: the server may have done
// what it was asked to, and only the answer got lost.
async function run(action) {
  let problem = null;
  showProblem(null);
  try {
    await action();
  } catch (err) {
    problem = err;
  }
  try {
    await refresh();
  } catch (err) {
    problem ??= err;
  }
  showProblem(problem);
}

// --- Uploads ---------------------------------------------------------------

receiver = {
  path: '/api/uploads',
  onDone(job, file) {
    selected.add(file.id);
    job.row.remove();
    ignoreClicks();
    refreshQuietly().catch(showProblem); // the next upload need not wait for this
  },
};

// --- Creating and changing links --------------------------------------------------------

for (const b of document.querySelectorAll('[data-close]')) b.addEventListener('click', () => b.closest('dialog').close());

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

let editing = null; // the link that the open dialog changes, null for a new one

// The value for a date field, which has no time zone and no seconds.
function localTime(iso) {
  const date = new Date(iso);
  return new Date(date - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
}

// Opens a dialog with the fields that both kinds of links have.
function openLinkForm(form, link = null) {
  editing = link;
  form.reset();
  if (link) {
    form.title.value = link.title;
    if (link.expiresAt) {
      form.expiry.value = 'custom';
      form.date.value = localTime(link.expiresAt);
    }
    if (form === receiveForm) {
      const unit = link.maxFileSize >= 1e9 ? 1e9 : 1e6;
      form.unit.value = unit;
      form.size.value = link.maxFileSize ? link.maxFileSize / unit : '';
      form.number.value = link.maxFiles || '';
    }
  }
  form.querySelector('h2').textContent = link ? t('Edit link') : form === shareForm ? t('Create link') : t('New upload link');
  form.querySelector('.primary').textContent = link ? t('Save') : t('Create link');
  form.querySelector('.password-hint').textContent = link?.hasPassword ? t('leave empty to keep the current one') : t('optional');
  form.querySelector('.remove-password').hidden = !link?.hasPassword;
  form.password.disabled = false;
  updateExpiry(form);
  form.querySelector('.error').hidden = true;
  form.closest('dialog').showModal();
}

function updateExpiry(form) {
  const custom = form.expiry.value === 'custom';
  form.querySelector('.custom-expiry').hidden = !custom;
  form.date.required = custom;
}

function linkOptions(form) {
  let expiresAt = null;
  if (form.expiry.value === 'custom') {
    const unchanged = editing?.expiresAt && localTime(editing.expiresAt) === form.date.value;
    expiresAt = unchanged ? editing.expiresAt : new Date(form.date.value).toISOString();
  } else if (form.expiry.value) expiresAt = new Date(Date.now() + form.expiry.value * 86400000).toISOString();
  const removePassword = form.removePassword.checked;
  return { title: form.title.value, password: removePassword ? '' : form.password.value, removePassword, expiresAt };
}

function showResult(link, path) {
  const url = linkUrl(path);
  $('result-url').value = url;
  const hints = [];
  if (['localhost', '127.0.0.1', '[::1]'].includes(new URL(url).hostname)) hints.push(t('This link only works on this computer. Set BASE_URL to the address at which others can reach the server.'));
  if (link.hasPassword) hints.push(t('The password is not part of the link. It is best to send it another way.'));
  $('result-hint').textContent = hints.join(' ');
  $('result-hint').hidden = hints.length === 0;
  $('result-dialog').showModal();
  $('result-copy').focus();
}
$('result-copy').addEventListener('click', () => copyWithFeedback($('result-copy'), $('result-url').value));
$('result-url').addEventListener('focus', () => $('result-url').select());

const shareForm = $('share-form');
const receiveForm = $('receive-form');
for (const form of [shareForm, receiveForm]) {
  form.expiry.addEventListener('change', () => updateExpiry(form));
  form.removePassword.addEventListener('change', () => { form.password.disabled = form.removePassword.checked; });
}

// The files of a link that is being changed.
const picked = new Set();
let pickerFiles = [];

function openPicker(share) {
  picked.clear();
  for (const id of share.fileIds) picked.add(id);
  // Those in the link come first. A missing file can be removed, but not added.
  pickerFiles = [...data.files.filter((f) => picked.has(f.id)), ...data.files.filter((f) => !picked.has(f.id) && !f.missing)];
  $('picker-filter').value = '';
  $('picker-filter').hidden = pickerFiles.length < 8;
  $('share-files').hidden = true;
  $('share-picker').hidden = false;
  renderPicker();
}

function renderPicker() {
  const matches = pickerFiles.filter(fileFilter($('picker-filter').value));
  $('picker-files').replaceChildren(...matches.map(pickerRow));
  $('picker-empty').hidden = matches.length > 0;
  renderPickerCount();
}

function renderPickerCount() {
  $('picker-count').textContent = count(picked.size, '{n} file selected', '{n} files selected');
}

function pickerRow(file) {
  const box = el('input', { type: 'checkbox', checked: picked.has(file.id) });
  box.addEventListener('change', () => {
    if (box.checked) picked.add(file.id); else picked.delete(file.id);
    renderPickerCount();
  });
  const folder = data.folders.find((f) => f.id === file.folderId)?.name;
  const meta = [file.missing ? t('Missing from the upload folder') : formatSize(file.size), folder].filter(Boolean).join(' · ');
  return el('li', {}, el('label', { className: 'check' }, box, el('span', {}, file.name, el('small', { textContent: meta }))));
}

$('picker-filter').addEventListener('input', renderPicker);
$('picker-filter').addEventListener('keydown', (e) => { if (e.key === 'Enter') e.preventDefault(); }); // would save the link

$('selection-download').addEventListener('click', async () => {
  try {
    showProblem(null);
    const ids = [...selected];
    const href = ids.length === 1 ? downloadUrl(ids[0]) : `/api/zips/${(await api('POST', '/api/zips', { fileIds: ids })).id}`;
    el('a', { href, download: '' }).click();
  } catch (err) {
    showProblem(err);
  }
});
selects($('select-all'), t('Select all'), listed);
$('selection-delete').addEventListener('click', () => deleteFiles([...selected]));
$('selection-clear').addEventListener('click', () => { selected.clear(); render(); });
$('selection-share').addEventListener('click', () => {
  chosen = [...selected];
  const names = data.files.filter((f) => selected.has(f.id)).map((f) => f.name);
  $('share-files').textContent = names.length > 3 ? t('{names} and {n} more', { names: names.slice(0, 2).join(', '), n: names.length - 2 }) : names.join(', ');
  $('share-files').hidden = false;
  $('share-picker').hidden = true;
  openLinkForm(shareForm);
});
shareForm.addEventListener('submit', async (e) => {
  e.preventDefault();
  let share;
  await submitDialog(shareForm, async () => {
    if (editing) {
      await api('PUT', `/api/shares/${editing.id}`, { ...linkOptions(shareForm), fileIds: [...picked] });
      return;
    }
    share = await api('POST', '/api/shares', { ...linkOptions(shareForm), fileIds: chosen });
    unselect(chosen);
  });
  if (share) showResult(share, `/s/${share.id}`);
});

$('receive-new').addEventListener('click', () => openLinkForm(receiveForm));
receiveForm.addEventListener('submit', async (e) => {
  e.preventDefault();
  let link;
  await submitDialog(receiveForm, async () => {
    const options = {
      ...linkOptions(receiveForm),
      maxFileSize: Math.round(receiveForm.size.value * receiveForm.unit.value),
      maxFiles: Number(receiveForm.number.value),
    };
    if (editing) await api('PUT', `/api/upload-links/${editing.id}`, options);
    else link = await api('POST', '/api/upload-links', options);
  });
  if (link) showResult(link, `/u/${link.id}`);
});

// Files may have been removed from the folder on the host, which nothing reports.
document.addEventListener('visibilitychange', () => {
  if (!document.hidden) refreshQuietly().catch(() => {});
});

// --- Folders ---------------------------------------------------------------

$('filter').addEventListener('input', () => { renderFiles(); renderSelection(); });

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
  chosen = [...selected];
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
      fileIds: chosen,
      folderId: isNew ? '' : moveForm.folder.value,
      newFolder: isNew ? moveForm.newFolder.value : null,
      publish: moveForm.publish.checked,
    });
    if (folderId) openFolders.add(folderId);
    unselect(chosen);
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

refresh().catch(showProblem).then(follow);
