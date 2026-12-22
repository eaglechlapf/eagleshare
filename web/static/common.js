// Shared by the admin page and the page behind an upload link.

const $ = (id) => document.getElementById(id);
const CHUNK = 8 * 1024 * 1024; // passes the request limits of common proxies
const HEADERS = { 'X-EagleShare': '1' };

// --- Helpers ---------------------------------------------------------------

class ApiError extends Error {
  constructor(status, body) {
    super(t(body.error || 'The server reported an error.'));
    this.status = status;
    this.body = body;
  }
}

function checkStatus(status, body) {
  if (status === 401) location.reload(); // shows the login or asks for the password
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

function showProblem(err) {
  $('problem').textContent = err ? err.message : '';
  $('problem').hidden = !err;
}

// --- Uploads ---------------------------------------------------------------

const queue = [];
let uploading = false;
let unfinished = ''; // address of the running upload
let receiver; // set by the page: { path, onDone(job, result) }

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
      const result = await upload(job);
      if (result) await receiver.onDone(job, result);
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
  const { id } = await api('POST', receiver.path, { name: file.name, size: file.size });
  const path = `${receiver.path}/${id}`;
  const discard = () => api('DELETE', path).catch(() => {});
  unfinished = path;
  progress(job, 0);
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
  } finally {
    unfinished = '';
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

// Without this, an upload would block a place until the server gives up on it.
addEventListener('pagehide', () => {
  if (unfinished) fetch(unfinished, { method: 'DELETE', headers: HEADERS, keepalive: true }).catch(() => {});
});
