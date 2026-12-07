'use strict';
const $ = (id) => document.getElementById(id);
let stream = null, recorded = null, recordedType = 'video/webm', challenge = null;

const secondsPerAction = 3;

// File names and server texts are only ever added as text, never as markup.
function el(tag, className, ...children) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  node.append(...children);
  return node;
}
const note = (text, className = '') => el('small', className, text);

$('images').addEventListener('change', () => {
  $('thumbs').replaceChildren();
  for (const file of $('images').files) {
    const img = document.createElement('img');
    img.src = URL.createObjectURL(file);
    $('thumbs').append(img);
  }
});

// --- challenge --------------------------------------------------------------

function renderActions(activeIndex = -1) {
  $('actionList').replaceChildren(...(challenge?.actions ?? []).map((item, index) => {
    const state = index < activeIndex ? 'done' : index === activeIndex ? 'active' : '';
    return el('li', state, el('span', 'pill', item.action), ` ${item.instruction}`);
  }));
}

// The key is remembered for this tab only. Storage rather than a cookie: nothing
// here should be sent with a request that did not mean to carry it.
const API_KEY_STORAGE = 'fsa-demo-api-key';

try {
  $('apiKey').value = sessionStorage.getItem(API_KEY_STORAGE) ?? '';
} catch {
  // Private windows and blocked site data: the field simply starts empty.
}

$('apiKey').addEventListener('change', (event) => {
  try {
    sessionStorage.setItem(API_KEY_STORAGE, event.target.value.trim());
  } catch {
    // Not being able to remember it is not a reason to refuse to use it.
  }
});

// One place, so no call site can forget the header.
function apiHeaders(extra = {}) {
  const key = $('apiKey').value.trim();
  return key ? { ...extra, 'X-API-Key': key } : extra;
}

$('getChallenge').addEventListener('click', async () => {
  const response = await fetch('/api/v1/liveness/challenge', {
    method: 'POST',
    headers: apiHeaders({ 'Content-Type': 'application/json' }),
    body: JSON.stringify({}),
  });
  const payload = await response.json();

  if (!response.ok) {
    challenge = null;
    return showError(payload);
  }

  challenge = payload;
  $('challengeState').replaceChildren(note(`tantangan aktif — berlaku ${challenge.ttl_seconds} detik`));
  $('clearChallenge').hidden = false;
  $('submitLiveness').disabled = false;
  renderActions();
});

$('clearChallenge').addEventListener('click', () => {
  challenge = null;
  $('actionList').replaceChildren();
  $('challengeState').replaceChildren(note('belum ada tantangan'));
  $('clearChallenge').hidden = true;
  $('submitLiveness').disabled = true;
});

// --- recording --------------------------------------------------------------

$('camera').addEventListener('click', async () => {
  try {
    stream = await navigator.mediaDevices.getUserMedia({ video: { width: 1280, facingMode: 'user' }, audio: false });
    $('preview').srcObject = stream;
    $('record').disabled = false;
  } catch (err) {
    alert('Tidak bisa mengakses kamera: ' + err.message);
  }
});

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

$('record').addEventListener('click', async () => {
  if (!stream) return;
  const mime = ['video/webm;codecs=vp9', 'video/webm;codecs=vp8', 'video/webm', 'video/mp4']
    .find((m) => MediaRecorder.isTypeSupported(m)) || '';
  const recorder = new MediaRecorder(stream, mime ? { mimeType: mime } : undefined);
  const chunks = [];
  recorder.ondataavailable = (e) => e.data.size && chunks.push(e.data);

  const finished = new Promise((resolve) => {
    recorder.onstop = () => {
      recordedType = (mime || 'video/webm').split(';')[0];
      recorded = new Blob(chunks, { type: recordedType });
      resolve();
    };
  });

  $('record').disabled = true;
  $('recState').replaceChildren(note('merekam…'));
  recorder.start();

  const actions = challenge?.actions ?? [];
  if (actions.length) {
    $('cue').textContent = 'Bersiap…';
    await sleep(1200);
    for (let index = 0; index < actions.length; index++) {
      renderActions(index);
      for (let left = secondsPerAction; left > 0; left--) {
        $('cue').textContent = `${actions[index].instruction} (${left})`;
        await sleep(1000);
      }
    }
    renderActions(actions.length);
    $('cue').textContent = 'Selesai — kembali menghadap kamera.';
    await sleep(1200);
  } else {
    $('cue').textContent = 'Menghadap kamera…';
    await sleep(5000);
  }

  recorder.stop();
  await finished;
  $('cue').textContent = '';
  $('recState').replaceChildren(note(`rekaman siap — ${(recorded.size / 1024 / 1024).toFixed(2)} MB`));
  $('record').disabled = false;
});

$('videoFile').addEventListener('change', () => {
  const file = $('videoFile').files[0];
  if (file) { recorded = file; recordedType = file.type; $('recState').replaceChildren(note(`pakai file: ${file.name}`)); }
});

// --- submit -----------------------------------------------------------------

function videoName() {
  return recorded.name || `recording.${recordedType.includes('mp4') ? 'mp4' : 'webm'}`;
}

function showError(data) {
  $('result').replaceChildren(
    el('div', 'verdict bad', data.error?.code ?? 'error'), note(data.error?.message ?? ''));
}

function livenessNodes(liveness) {
  if (!liveness) return [];
  const rows = liveness.actions.map((item) => el('div', '', note(
    `${item.performed ? '✓' : '✗'} ${item.action}${item.reason ? ` (${item.reason})` : ''}`,
    item.performed ? 'ok' : 'bad')));
  const box = el('div', '', el('span', `pill ${liveness.live ? 'ok' : 'bad'}`, `liveness: ${liveness.live ? 'LIVE' : 'GAGAL'}`), ...rows);
  box.style.marginTop = '10px';
  return [box];
}

const warningNodes = (warnings) => warnings.map((w) => el('div', '', note(`⚠ ${w}`, 'warn')));

$('submit').addEventListener('click', async () => {
  const images = $('images').files;
  if (!images.length) return alert('Pilih foto referensi dulu.');
  if (!recorded) return alert('Rekam atau unggah video dulu.');

  const body = new FormData();
  for (const file of images) body.append('images', file, file.name);
  body.append('video', recorded, videoName());
  if (challenge) body.append('challenge_token', challenge.token);

  $('result').replaceChildren(note('memproses…'));
  $('raw').hidden = true;

  const response = await fetch('/api/v1/face/verify', { method: 'POST', headers: apiHeaders(), body });
  const data = await response.json();

  $('raw').hidden = false;
  $('raw').textContent = JSON.stringify(data, null, 2);
  if (!response.ok) return showError(data);

  const tone = data.passed ? 'ok' : data.decision === 'no_match' ? 'bad' : 'warn';
  const fill = el('i', '');
  fill.style.width = `${Math.min(100, Number(data.score_percent) || 0)}%`;
  $('result').replaceChildren(
    el('div', `verdict ${tone}`, `${data.passed ? 'LULUS' : 'TIDAK LULUS'} — ${data.decision.toUpperCase()} ${data.score_percent}%`),
    el('div', 'bar', fill),
    note(`cosine ${data.score} (threshold ${data.thresholds.match_threshold}) · `
      + `confidence ${(data.confidence * 100).toFixed(1)}% · `
      + `frame cocok ${data.video.frames_matched}/${data.video.frames_with_face} · ${data.processing_ms} ms`),
    ...livenessNodes(data.liveness),
    ...warningNodes(data.warnings));
});

$('submitLiveness').addEventListener('click', async () => {
  if (!challenge) return alert('Ambil tantangan dulu.');
  if (!recorded) return alert('Rekam atau unggah video dulu.');

  const body = new FormData();
  body.append('token', challenge.token);
  body.append('video', recorded, videoName());

  $('result').replaceChildren(note('memproses…'));
  $('raw').hidden = true;

  const response = await fetch('/api/v1/liveness/verify', { method: 'POST', headers: apiHeaders(), body });
  const data = await response.json();

  $('raw').hidden = false;
  $('raw').textContent = JSON.stringify(data, null, 2);
  if (!response.ok) return showError(data);

  $('result').replaceChildren(
    el('div', `verdict ${data.live ? 'ok' : 'bad'}`, data.live ? 'LIVE' : 'TIDAK TERDETEKSI'),
    note(`frame berwajah ${data.frames_with_face}/${data.frames_sampled} · gerak ${data.movement_score} · ${data.processing_ms} ms`),
    ...livenessNodes(data),
    ...warningNodes(data.warnings));
});
