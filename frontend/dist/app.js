import { draftsForUser, removeDraft, saveDraft } from './outbox.js';

const $ = id => document.getElementById(id);
const authForm = $('auth-form');
const composer = $('composer');
const peers = new Set();
const thumbnails = new Map();
let queued = [];
let flushing = false;
let activeDraft;
let activeStage;
let mediaDraft;
let draftURL;
let dialogURL;
let dialogRevision = 0;
let recording;
let replyDraft;
let receiptPending = new Set();
let receiptSending = false;
let register = false;
let session = null;
let channel = null;
let socket;
let reconnect;
let reconnectAttempts = 0;

async function api(path, method = 'GET', body) {
  const owner = session;
  const headers = {};
  if (owner) headers.Authorization = `Bearer ${owner.token}`;
  const binary = body instanceof Blob;
  if (body) headers['Content-Type'] = binary ? body.type : 'application/json';
  const response = await fetch(path, { method, headers, body: binary ? body : body && JSON.stringify(body) });
  const result = await response.json();
  if (!response.ok) {
    if (response.status === 401 && owner && owner === session && path !== '/api/login') endSession();
    const error = new Error(result.message || `请求失败（${response.status}）`);
    error.status = response.status;
    throw error;
  }
  return result.data ?? result;
}

function feedback(id, message = '') {
  $(id).textContent = message;
  $(id).hidden = !message;
}

function bindForm(form, handler, errorId = 'chat-error') {
  form.addEventListener('submit', async event => {
    event.preventDefault();
    const button = form.querySelector('button[type="submit"], button:not([type])');
    if (button.disabled) return;
    button.disabled = true;
    feedback(errorId);
    try { await handler(Object.fromEntries(new FormData(form))); }
    catch (error) { feedback(errorId, error.message); }
    finally { button.disabled = false; }
  });
}

function mode(wantsRegister) {
  register = wantsRegister;
  $('login-tab').setAttribute('aria-pressed', !register);
  $('register-tab').setAttribute('aria-pressed', register);
  $('email-row').hidden = !register;
  $('username-hint').hidden = !register;
  $('password-hint').hidden = !register;
  authForm.elements.email.disabled = !register;
  authForm.elements.email.required = register;
  authForm.elements.password.autocomplete = register ? 'new-password' : 'current-password';
  $('auth-submit').textContent = register ? '注册并登录' : '登录';
  clearAuthFeedback();
}

function clearAuthFeedback() {
  for (const field of authForm.querySelectorAll('[aria-invalid]')) {
    field.removeAttribute('aria-invalid');
  }
  feedback('auth-error');
}

function invalidAuthField(name, message) {
  const field = authForm.elements[name];
  field.setAttribute('aria-invalid', 'true');
  field.focus();
  throw new Error(message);
}

authForm.addEventListener('input', clearAuthFeedback);
$('login-tab').onclick = () => mode(false);
$('register-tab').onclick = () => mode(true);
bindForm(authForm, async ({ username, email, password }) => {
  clearAuthFeedback();
  username = username.trim();
  if (register) {
    if (!/^[A-Za-z0-9]{3,50}$/.test(username)) {
      invalidAuthField('username', '用户名须为 3–50 个英文字母或数字。');
    }
    email = email.trim();
    if (!email || authForm.elements.email.validity.typeMismatch || !email.split('@').at(-1).includes('.')) {
      invalidAuthField('email', '请输入有效的邮箱地址，例如 name@example.com。');
    }
    const bytes = new TextEncoder().encode(password).length;
    if (bytes < 8 || bytes > 72) {
      invalidAuthField('password', `密码须为 8–72 字节，当前为 ${bytes} 字节。`);
    }
    await api('/api/register', 'POST', { username, email, password });
    mode(false);
  } else {
    if (!username) invalidAuthField('username', '请输入用户名。');
    if (!password) invalidAuthField('password', '请输入密码。');
  }
  session = await api('/api/login', 'POST', { username, password });
  authForm.reset();
  $('auth').hidden = true;
  $('workspace').hidden = false;
  $('connection').hidden = false;
  $('username').textContent = session.user.username;
  $('initial').textContent = session.user.username.slice(0, 1).toUpperCase();
  $('user-id').textContent = `用户 ID · ${session.user.id}`;
  connect();
  syncQueue();
  refreshRooms().catch(error => feedback('chat-error', error.message));
  refreshCount().catch(error => feedback('chat-error', error.message));
}, 'auth-error');

function endSession() {
  session = null;
  channel = null;
  clearTimeout(reconnect);
  reconnectAttempts = 0;
  socket?.close();
  peers.clear();
  queued = [];
  renderQueue();
  receiptPending = new Set();
  closeTimeline();
  closePreview();
  for (const id of ['peers', 'rooms', 'messages']) $(id).replaceChildren();
  for (const id of ['direct', 'join', 'create', 'composer']) $(id).reset();
  $('notice-count').textContent = '0';
  $('workspace').hidden = true;
  $('connection').hidden = true;
  $('auth').hidden = false;
  feedback('chat-error');
  resetChannel();
}
$('logout').onclick = endSession;

function connect() {
  if (!session) return;
  $('connection').textContent = '实时连接中…';
  const client = new WebSocket(`ws://${location.host}/ws`, ['imchat', session.token]);
  socket = client;
  client.onopen = () => {
    if (client !== socket || !session) return;
    reconnectAttempts = 0;
    $('connection').textContent = '实时已连接';
    if (channel?.kind === 'notices') showNotices(channel);
    else if (channel) loadHistory(channel).catch(error => feedback('chat-error', error.message));
    refreshCount().catch(() => {});
    syncQueue();
  };
  client.onclose = () => {
    if (client !== socket || !session) return;
    $('connection').textContent = '实时连接断开，正在重试…';
    const ceiling = Math.min(30000, 5000 * 2 ** Math.min(reconnectAttempts, 3));
    reconnectAttempts++;
    const delay = 500 + Math.random() * (ceiling - 500);
    reconnect = setTimeout(connect, delay);
  };
  client.onmessage = ({ data }) => {
    if (client !== socket || !session) return;
    const event = JSON.parse(data);
    if (event.type !== 'message') return;
    const message = event.data;
    queueReceipt(message);
    const own = message.sender_id === session.user.id;
    const peer = own ? message.receiver_id : message.sender_id;
    if (!message.room_id && peer) rememberPeer(peer);
    if (channel && ((channel.kind === 'room' && channel.id === message.room_id) ||
        (channel.kind === 'direct' && !message.room_id && channel.id === peer))) {
      addMessage(channel, message);
    }
    if (event.notification_id) {
      refreshCount().catch(() => {});
      if (channel?.kind === 'notices') showNotices(channel);
    }
  };
}

function navButton(list, name, kind, id) {
  const button = document.createElement('button');
  button.textContent = name;
  button.dataset.key = `${kind}:${id}`;
  button.onclick = () => openChannel(kind, id, name);
  list.append(button);
}

function highlight() {
  const key = channel && `${channel.kind}:${channel.id}`;
  for (const button of document.querySelectorAll('[data-key]')) {
    button.setAttribute('aria-current', button.dataset.key === key ? 'true' : 'false');
  }
}

function rememberPeer(id) {
  if (peers.has(id)) return;
  peers.add(id);
  navButton($('peers'), `用户 #${id}`, 'direct', id);
  highlight();
}

async function refreshRooms() {
  const owner = session;
  const rooms = await api('/api/rooms');
  if (owner !== session) return;
  $('rooms').replaceChildren();
  for (const room of rooms) navButton($('rooms'), `${room.name} · #${room.id}`, 'room', room.id);
  highlight();
}

function parseID(value) {
  const id = Number(value);
  if (!Number.isSafeInteger(id) || id < 1) throw new Error('请输入有效的数字 ID');
  return id;
}

bindForm($('direct'), async ({ id }) => {
  const peer = parseID(id);
  if (peer === session.user.id) throw new Error('请输入另一个账号的用户 ID');
  rememberPeer(peer);
  openChannel('direct', peer, `用户 #${peer}`);
});

bindForm($('join'), async ({ id }) => {
  const owner = session;
  const roomID = parseID(id);
  await api(`/api/rooms/${roomID}/join`, 'POST');
  const room = await api(`/api/rooms/${roomID}`);
  $('join').reset();
  await refreshRooms();
  if (owner !== session) return;
  openChannel('room', room.id, `${room.name} · #${room.id}`);
});

bindForm($('create'), async ({ name }) => {
  const owner = session;
  if (!name.trim()) throw new Error('请输入房间名称');
  const room = await api('/api/rooms', 'POST', { name: name.trim() });
  $('create').reset();
  await refreshRooms();
  if (owner !== session) return;
  openChannel('room', room.id, `${room.name} · #${room.id}`);
});

$('leave').onclick = async () => {
  const target = channel;
  $('leave').disabled = true;
  try {
    await api(`/api/rooms/${target.id}/leave`, 'DELETE');
    if (channel === target) resetChannel();
    await refreshRooms();
  } catch (error) { feedback('chat-error', error.message); }
  finally { $('leave').disabled = false; }
};

function resetChannel() {
  resetMedia();
  setReply();
  channel = null;
  $('channel-type').textContent = '会话';
  $('channel-title').textContent = '选择一个会话';
  $('empty').textContent = '输入对方的用户 ID 开始私聊，或创建一个聊天室。';
  $('empty').hidden = false;
  $('messages').replaceChildren();
  $('older').hidden = true;
  $('leave').hidden = true;
  composer.hidden = true;
  composer.reset();
  highlight();
}

function openChannel(kind, id, name) {
  resetMedia();
  setReply();
  const target = { kind, id, items: new Map(), before: null, historyLoaded: false, loading: false, revision: 0 };
  channel = target;
  $('channel-type').textContent = { room: '聊天室', direct: '私聊', notices: '通知' }[kind];
  $('channel-title').textContent = name;
  $('empty').textContent = '加载中…';
  $('empty').hidden = false;
  $('messages').replaceChildren();
  $('older').hidden = true;
  $('leave').hidden = kind !== 'room';
  composer.reset();
  composer.hidden = kind === 'notices';
  feedback('chat-error');
  highlight();
  if (kind === 'notices') showNotices(target);
  else loadHistory(target).catch(error => channelError(target, error));
}

function channelError(target, error) {
  if (target !== channel) return;
  if (!$('empty').hidden) $('empty').textContent = '无法加载内容';
  feedback('chat-error', error.message);
}

function renderMessages(target, stickToBottom = true) {
  const stream = $('stream');
  const priorHeight = stream.scrollHeight;
  const priorTop = stream.scrollTop;
  const list = $('messages');
  list.replaceChildren();
  for (const message of [...target.items.values()].sort((a, b) => a.id - b.id)) {
    const own = message.sender_id === session.user.id;
    const item = document.createElement('li');
    item.className = own ? 'message own' : 'message';
    item.dataset.messageId = message.id;
    if (message.type === 'room_leave') {
      item.className = 'room-system-message';
      item.textContent = message.content;
      item.title = new Date(message.created_at).toLocaleString();
      list.append(item);
      continue;
    }
    const info = document.createElement('small');
    const time = new Date(message.created_at).toLocaleString();
    info.textContent = `${own ? '我' : '用户 #' + message.sender_id} · ${time}`;
    item.append(info);
    if (message.quote) {
      const quote = document.createElement('button');
      quote.className = 'quote-button quiet';
      quote.textContent = `引用 · ${replyLabel(message.quote, message.reply_at_ms)}`;
      quote.onclick = () => followQuote(message).catch(error => feedback('chat-error', error.message));
      item.append(quote);
    }
    if (message.attachment) item.append(attachmentButton(message));
    if (message.content) {
      const bubble = document.createElement('p');
      bubble.textContent = message.content;
      item.append(bubble);
    }
    const actions = document.createElement('div');
    actions.className = 'message-actions';
    const reply = document.createElement('button');
    reply.className = 'quiet';
    reply.textContent = '引用回复';
    reply.onclick = () => setReply(message);
    actions.append(reply);
    if (own) {
      const timeline = document.createElement('button');
      timeline.className = 'quiet';
      timeline.textContent = '投递详情';
      timeline.onclick = () => openTimeline(message.id);
      actions.append(timeline);
    }
    item.append(actions);
    list.append(item);
  }
  $('empty').textContent = '还没有消息，发送一条试试。';
  $('empty').hidden = list.childElementCount > 0;
  $('older').hidden = !target.before;
  stream.scrollTop = stickToBottom ? stream.scrollHeight : priorTop + stream.scrollHeight - priorHeight;
}

async function loadHistory(target, older = false) {
  if (target.loading || (older && !target.before)) return;
  target.loading = true;
  const before = older ? target.before : 0;
  const key = target.kind === 'room' ? 'room_id' : 'target_id';
  try {
    const result = await api(`/api/messages?${key}=${target.id}&before_id=${before}&page_size=30`);
    if (target !== channel) return;
    if (older || !target.historyLoaded || !target.before) {
      target.before = result.next_before_id;
    }
    target.historyLoaded = true;
    for (const message of result.items) {
      target.items.set(message.id, message);
      queueReceipt(message);
    }
    renderMessages(target, !older);
  } finally { target.loading = false; }
}
$('older').onclick = () => {
  const target = channel;
  loadHistory(target, true).catch(error => channelError(target, error));
};

function addMessage(target, message) {
  if (target.items.has(message.id)) return;
  target.items.set(message.id, message);
  renderMessages(target);
}

function replyLabel(message, anchor) {
  const label = message.type === 'voice' ? '语音' : message.type === 'image' ? '图片' : message.type === 'file' ? '文件' : '';
  const excerpt = (message.excerpt ?? message.content ?? '').trim().slice(0, 100);
  const description = [label, excerpt].filter(Boolean).join(' · ') || '原消息';
  return anchor === undefined || anchor === null ? description : `${description} · ${anchorLabel(anchor)}`;
}

function setReply(message, anchor) {
  replyDraft = message ? {id: message.id, anchor} : undefined;
  $('reply-draft').hidden = !message;
  $('reply-summary').textContent = message ? `回复 · ${replyLabel(message, anchor)}` : '';
  if (message) composer.elements.content.focus();
}

$('cancel-reply').onclick = () => setReply();

async function followQuote(reply) {
  const target = channel;
  const original = target.items.get(reply.quote.id) ?? await api(`/api/messages/${reply.quote.id}`);
  if (target !== channel) return;
  if (reply.reply_at_ms !== undefined && original.attachment?.kind === 'voice') {
    await showPreview(original, reply.reply_at_ms);
    return;
  }
  addMessage(target, original);
  const element = $('messages').querySelector(`[data-message-id="${original.id}"]`);
  element?.scrollIntoView({block: 'center'});
  element?.classList.add('referenced');
  setTimeout(() => element?.classList.remove('referenced'), 1800);
}

function queueReceipt(message) {
  if (session && message.type !== 'room_leave' && message.sender_id !== session.user.id) receiptPending.add(message.id);
}

async function sendReceipts() {
  if (!session || receiptSending || !receiptPending.size || !navigator.onLine) return;
  const pending = receiptPending;
  const ids = [...pending].slice(0, 50);
  receiptSending = true;
  try {
    await api('/api/messages/receipts', 'POST', {message_ids: ids});
    for (const id of ids) pending.delete(id);
  } catch {
    // A failed request leaves the same IDs queued for an idempotent retry.
  } finally {
    receiptSending = false;
  }
}

setInterval(sendReceipts, 1000);
window.addEventListener('online', sendReceipts);

let timelineRevision = 0;
let timelineTimer;
const timelineDialog = $('timeline-dialog');
const timelineTime = value => value ? new Date(value).toLocaleTimeString('zh-CN', {
  hour: '2-digit', minute: '2-digit', second: '2-digit', fractionalSecondDigits: 3,
}) : '';

function paintTimeline(rows) {
  $('timeline-steps').replaceChildren(...rows.map(([label, detail]) => {
    const row = document.createElement('li');
    const title = document.createElement('strong');
    const info = document.createElement('span');
    title.textContent = label;
    info.textContent = detail;
    row.append(title, info);
    return row;
  }));
}

function openTimeline(id) {
  const revision = ++timelineRevision;
  const owner = session;
  $('timeline-title').textContent = `投递时间线 · #${id}`;
  paintTimeline([['加载中', '正在读取投递记录']]);
  if (!timelineDialog.open) timelineDialog.showModal();
  const refresh = async () => {
    try {
      const item = await api(`/api/messages/${id}/timeline`);
      if (revision !== timelineRevision || session !== owner) return;
      const count = (n, date) => `${n}/${item.recipient_count}${date ? ' · ' + timelineTime(date) : ''}`;
      paintTimeline([
        ['已保存', timelineTime(item.saved_at)],
        ['已分发', item.dispatched ? timelineTime(item.dispatched_at) || '历史记录无时间' : '等待分发'],
        ['已送达', count(item.delivered_count, item.first_delivered_at)],
        ['已读', count(item.read_count, item.first_read_at)],
      ]);
    } catch (error) {
      if (revision === timelineRevision) paintTimeline([['暂不可用', error.message]]);
    }
    if (revision === timelineRevision && session === owner) timelineTimer = setTimeout(refresh, 1200);
  };
  refresh();
}

function stopTimeline() {
  timelineRevision++;
  clearTimeout(timelineTimer);
}

function closeTimeline() {
  stopTimeline();
  if (timelineDialog.open) timelineDialog.close();
}

$('close-timeline').onclick = closeTimeline;
timelineDialog.addEventListener('close', stopTimeline);

bindForm(composer, async ({ content }) => {
  if (recording) throw new Error('请先停止录音');
  if (!content.trim() && !mediaDraft) throw new Error('请输入消息或添加附件');
  const target = channel;
  const owner = session;
  const media = mediaDraft;
  const quote = replyDraft;
  await saveDraft({
    id: crypto.randomUUID(), owner: owner.user.id, createdAt: Date.now(),
    kind: target.kind, target: target.id, content, type: media?.kind ?? 'text',
    blob: media?.blob, duration: media?.duration,
    replyTo: quote?.id, replyAt: quote?.anchor,
  });
  if (owner !== session) return;
  if (channel === target) {
    if (mediaDraft === media) clearDraftMedia();
    if (replyDraft === quote) setReply();
    if (composer.elements.content.value === content) composer.reset();
    composer.elements.content.focus();
  }
  syncQueue();
});

function renderQueue() {
  const list = $('pending-drafts');
  list.replaceChildren();
  list.hidden = queued.length === 0;
  for (const draft of queued) {
    const item = document.createElement('li');
    const label = document.createElement('span');
    const name = draft.type === 'image' ? '图片' : draft.type === 'voice' ? '语音' : draft.content.slice(0, 28);
    const current = draft.id === activeDraft;
    const status = current ? activeStage : draft.error ? `发送失败 · ${draft.error}` : navigator.onLine ? '待发送' : '离线待发送';
    label.textContent = `${name} · ${status}`;
    const actions = document.createElement('div');
    if (draft.error) {
      const retry = document.createElement('button');
      retry.className = 'quiet';
      retry.textContent = '重试';
      retry.onclick = async () => {
        try { await saveDraft({...draft, error: null}); syncQueue(); }
        catch (error) { feedback('chat-error', error.message); }
      };
      actions.append(retry);
    }
    const discard = document.createElement('button');
    discard.className = 'quiet';
    discard.textContent = '移出队列';
    discard.disabled = current;
    discard.onclick = async () => {
      try {
        if (draft.id === activeDraft) return;
        await removeDraft(draft.id);
        syncQueue();
      } catch (error) { feedback('chat-error', error.message); }
    };
    actions.append(discard);
    item.append(label, actions);
    list.append(item);
  }
}

async function refreshQueue(owner) {
  const drafts = await draftsForUser(owner.user.id);
  if (session === owner) {
    queued = drafts;
    renderQueue();
  }
  return drafts;
}

function syncQueue() {
  flushQueue().catch(error => feedback('chat-error', `待发队列：${error.message}`));
}

async function flushQueue() {
  const owner = session;
  if (!owner || flushing) return;
  flushing = true;
  try {
    const drafts = await refreshQueue(owner);
    for (const draft of drafts) {
      if (session !== owner || !navigator.onLine) break;
      if (draft.error) continue;
      activeDraft = draft.id;
      const targetKey = draft.kind === 'room' ? 'room_id' : 'receiver_id';
      const body = { [targetKey]: draft.target, content: draft.content, type: draft.type, client_msg_id: draft.id };
      if (draft.replyTo) {
        body.reply_to_id = draft.replyTo;
        if (draft.replyAt !== undefined) body.reply_at_ms = draft.replyAt;
      }
      try {
        if (draft.blob) {
          activeStage = '上传中';
          renderQueue();
          const suffix = draft.type === 'voice' ? `&duration_ms=${draft.duration}` : '';
          const uploaded = await api(`/api/attachments/${draft.id}?kind=${draft.type}${suffix}`, 'PUT', draft.blob);
          if (session !== owner) break;
          body.attachment_id = uploaded.id;
        }
        activeStage = '发送中';
        renderQueue();
        const message = await api('/api/messages', 'POST', body);
        await removeDraft(draft.id);
        if (session === owner && channel?.kind === draft.kind && channel.id === draft.target) addMessage(channel, message);
      } catch (error) {
        if (session !== owner) break;
        if (error.status >= 400 && error.status < 500 && error.status !== 429) {
          await saveDraft({...draft, error: error.message});
        } else {
          break;
        }
      }
      await refreshQueue(owner);
    }
  } finally {
    activeDraft = undefined;
    flushing = false;
    if (session === owner) await refreshQueue(owner);
  }
}

window.addEventListener('online', syncQueue);
window.addEventListener('offline', renderQueue);
setInterval(syncQueue, 5000);

const mediaDialog = $('media-dialog');
const durationLabel = ms => {
  const seconds = Math.floor(ms / 1000);
  return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}`;
};
const anchorLabel = ms => {
  const fraction = String(ms % 1000).padStart(3, '0').replace(/0+$/, '');
  return durationLabel(ms) + (fraction ? '.' + fraction : '');
};

function mediaElement(kind, source, label) {
  const element = document.createElement(kind === 'image' ? 'img' : 'audio');
  if (kind === 'image') element.alt = label;
  else element.controls = true;
  element.src = source;
  return element;
}

function clearDraftMedia() {
  mediaDraft = undefined;
  $('draft-preview').replaceChildren();
  $('media-draft').hidden = true;
  if (draftURL) URL.revokeObjectURL(draftURL);
  draftURL = undefined;
}

function setDraftMedia(kind, blob, duration) {
  const max = (kind === 'image' ? 8 : 5) * 1024 * 1024;
  if (blob.size > max) throw new Error(kind === 'image' ? '图片最大 8 MiB' : '语音最大 5 MiB');
  if (!blob.size) throw new Error('附件是空的');
  clearDraftMedia();
  mediaDraft = { kind, blob, duration };
  draftURL = URL.createObjectURL(blob);
  $('draft-preview').replaceChildren(mediaElement(kind, draftURL, '待发送图片'));
  $('media-draft').hidden = false;
  feedback('chat-error');
}

function pickImage(file) {
  if (!file || !channel || composer.hidden || recording) return;
  try {
    if (!['image/jpeg', 'image/png'].includes(file.type)) throw new Error('请使用 JPEG 或 PNG 图片');
    setDraftMedia('image', file);
  } catch (error) { feedback('chat-error', error.message); }
}

$('select-image').onclick = () => $('pick-image').click();
$('pick-image').onchange = event => {
  pickImage(event.target.files[0]);
  event.target.value = '';
};
$('remove-media').onclick = clearDraftMedia;
composer.addEventListener('dragover', event => {
  if (event.dataTransfer.types.includes('Files')) event.preventDefault();
});
composer.addEventListener('drop', event => {
  if (!event.dataTransfer.files.length) return;
  event.preventDefault();
  pickImage(event.dataTransfer.files[0]);
});
composer.addEventListener('paste', event => {
  const picture = [...event.clipboardData.files].find(file => file.type.startsWith('image/'));
  if (!picture) return;
  event.preventDefault();
  pickImage(picture);
});

function releaseRecording(state) {
  clearInterval(state.ticker);
  state.stream?.getTracks().forEach(track => track.stop());
  if (recording !== state) return;
  recording = undefined;
  $('record-voice').disabled = false;
  $('record-voice').textContent = '录音';
  $('cancel-recording').hidden = true;
  $('record-time').textContent = '';
}

function stopRecording(discard = false) {
  const state = recording;
  if (!state) return;
  if (discard) {
    state.discard = true;
    if (state.recorder?.state === 'recording') state.recorder.stop();
    releaseRecording(state);
    return;
  }
  if (state.recorder?.state === 'recording') {
    state.duration = Math.min(60000, Math.max(1, Math.round(performance.now() - state.started)));
    $('record-voice').disabled = true;
    state.recorder.stop();
  }
}

async function startRecording() {
  if (!navigator.mediaDevices?.getUserMedia || typeof MediaRecorder === 'undefined') {
    throw new Error('当前浏览器无法录音，请在本机页面使用支持录音的浏览器');
  }
  const mime = ['audio/webm;codecs=opus', 'audio/ogg;codecs=opus', 'audio/mp4']
    .find(type => MediaRecorder.isTypeSupported(type));
  if (!mime) throw new Error('浏览器未提供支持的录音格式');
  const state = { target: channel, chunks: [] };
  recording = state;
  $('record-voice').disabled = true;
  $('cancel-recording').hidden = false;
  $('record-time').textContent = '等待麦克风授权…';
  try {
    state.stream = await navigator.mediaDevices.getUserMedia({audio: true});
    if (recording !== state || channel !== state.target) {
      releaseRecording(state);
      return;
    }
    state.recorder = new MediaRecorder(state.stream, {mimeType: mime});
    state.recorder.ondataavailable = event => {
      if (event.data.size) state.chunks.push(event.data);
    };
    state.recorder.onstop = () => {
      releaseRecording(state);
      if (state.discard || channel !== state.target) return;
      try {
        const type = state.recorder.mimeType.split(';')[0];
        setDraftMedia('voice', new Blob(state.chunks, {type}), state.duration);
      } catch (error) { feedback('chat-error', error.message); }
    };
    state.recorder.onerror = () => {
      state.discard = true;
      releaseRecording(state);
      feedback('chat-error', '录音失败，请检查麦克风后重试');
    };
    state.recorder.start();
    state.started = performance.now();
    $('record-voice').textContent = '停止录音';
    $('record-voice').disabled = false;
    $('record-time').textContent = '录音中 0:00';
    state.ticker = setInterval(() => {
      const elapsed = performance.now() - state.started;
      $('record-time').textContent = `录音中 ${durationLabel(elapsed)}`;
      if (elapsed >= 59800) stopRecording();
    }, 100);
  } catch (error) {
    const cancelled = state.discard;
    releaseRecording(state);
    if (!cancelled) throw new Error(error.name === 'NotAllowedError' ? '需要允许麦克风访问才能录音' : '无法打开麦克风');
  }
}

$('record-voice').onclick = () => {
  if (recording) stopRecording();
  else startRecording().catch(error => feedback('chat-error', error.message));
};
$('cancel-recording').onclick = () => stopRecording(true);

async function fetchAttachment(id, owner, thumb = false) {
  const response = await fetch(`/api/attachments/${id}${thumb ? '/thumbnail' : ''}`, {
    headers: {Authorization: `Bearer ${owner.token}`},
  });
  if (!response.ok) throw new Error('附件暂时无法打开');
  return response.blob();
}

function attachmentButton(message) {
  const attachment = message.attachment;
  const button = document.createElement('button');
  button.className = 'attachment-button';
  const isPicture = attachment.kind === 'image';
  const label = isPicture ? '查看原图' : `播放语音 · ${durationLabel(attachment.duration_ms)}`;
  button.textContent = label;
  button.onclick = () => showPreview(message);
  if (isPicture) {
    const owner = session;
    const target = channel;
    let entry = thumbnails.get(attachment.id);
    if (!entry) {
      entry = {};
      thumbnails.set(attachment.id, entry);
      entry.pending = fetchAttachment(attachment.id, owner, true).then(blob => {
        if (owner !== session || target !== channel) return;
        entry.url = URL.createObjectURL(blob);
        return entry.url;
      }).catch(() => {
        if (thumbnails.get(attachment.id) === entry) thumbnails.delete(attachment.id);
      });
    }
    entry.pending.then(url => {
      if (url && owner === session && target === channel) {
        button.replaceChildren(mediaElement('image', url, label));
      }
    });
  }
  return button;
}

async function showPreview(message, anchor) {
  if (!session) return;
  const attachment = message.attachment;
  const voice = attachment.kind === 'voice';
  const label = voice ? `语音 · ${anchor === undefined ? durationLabel(attachment.duration_ms) : anchorLabel(anchor)}` : '查看原图';
  const owner = session;
  const target = channel;
  const revision = ++dialogRevision;
  $('media-title').textContent = label;
  $('media-content').textContent = '正在加载…';
  mediaDialog.showModal();
  try {
    const blob = await fetchAttachment(attachment.id, owner);
    if (revision !== dialogRevision || owner !== session) return;
    dialogURL = URL.createObjectURL(blob);
    const element = mediaElement(attachment.kind, dialogURL, label);
    if (voice) {
      const seek = () => {
        if (anchor !== undefined && Number.isFinite(anchor)) element.currentTime = anchor / 1000;
      };
      if (element.readyState >= 1) seek();
      else element.addEventListener('loadedmetadata', seek, {once: true});
      const replyAt = $('reply-at-time');
      replyAt.hidden = false;
      replyAt.onclick = () => {
        if (target !== channel || owner !== session) return;
        const ms = Math.max(0, Math.min(attachment.duration_ms - 1, Math.round(element.currentTime * 1000)));
        closePreview();
        setReply(message, ms);
      };
    }
    $('media-content').replaceChildren(element);
  } catch (error) {
    if (revision === dialogRevision) $('media-content').textContent = error.message;
  }
}

function releasePreview() {
  dialogRevision++;
  $('media-content').replaceChildren();
  $('reply-at-time').hidden = true;
  $('reply-at-time').onclick = null;
  if (dialogURL) URL.revokeObjectURL(dialogURL);
  dialogURL = undefined;
}

function closePreview() {
  if (mediaDialog.open) mediaDialog.close();
  releasePreview();
}

$('close-media').onclick = closePreview;
mediaDialog.addEventListener('close', releasePreview);

function resetMedia() {
  stopRecording(true);
  clearDraftMedia();
  closePreview();
  for (const entry of thumbnails.values()) {
    if (entry.url) URL.revokeObjectURL(entry.url);
  }
  thumbnails.clear();
}

async function refreshCount() {
  const owner = session;
  const data = await api('/api/notifications/unread');
  if (owner === session) $('notice-count').textContent = data.count;
}

async function showNotices(target, page = 1) {
  const revision = ++target.revision;
  try {
    const data = await api(`/api/notifications?page=${page}&page_size=30`);
    if (channel !== target || target.revision !== revision) return;
    const list = $('messages');
    list.replaceChildren();
    $('empty').textContent = '还没有通知。';
    $('empty').hidden = data.items.length > 0;
    for (const notice of data.items) {
      const item = document.createElement('li');
      item.className = 'notice';
      const title = document.createElement('strong');
      title.textContent = notice.title;
      const summary = document.createElement('p');
      const body = notice.data;
      const description = body?.attachment ? (body.attachment.kind === 'voice' ? '语音' : '图片') : body?.content;
      summary.textContent = body ? `用户 #${body.sender_id} · ${description}` : `消息 #${notice.message_id}`;
      const mark = document.createElement('button');
      mark.textContent = notice.read_at ? '已读' : '标记已读';
      mark.disabled = Boolean(notice.read_at);
      mark.onclick = async () => {
        mark.disabled = true;
        try {
          await api(`/api/notifications/${notice.id}/read`, 'PATCH');
          await refreshCount();
          if (target === channel) await showNotices(target, page);
        } catch (error) {
          mark.disabled = false;
          feedback('chat-error', error.message);
        }
      };
      item.append(title, summary, mark);
      list.append(item);
    }
    const pages = Math.ceil(data.total / 30);
    if (pages > 1) {
      const navigation = document.createElement('li');
      navigation.className = 'pagination';
      for (const [label, next] of [['上一页', page - 1], ['下一页', page + 1]]) {
        const button = document.createElement('button');
        button.textContent = label;
        button.disabled = next < 1 || next > pages;
        button.onclick = () => showNotices(target, next);
        navigation.append(button);
      }
      list.append(navigation);
    }
  } catch (error) { channelError(target, error); }
}
$('notices').onclick = () => openChannel('notices', 0, '消息通知');

async function health() {
  try {
    const data = await api('/health');
    $('health').textContent = data.status === 'ok' ? '后端正常' : '后端异常';
    $('health').dataset.ready = data.status === 'ok';
  } catch {
    $('health').textContent = '后端不可用';
    $('health').dataset.ready = 'false';
  }
}
health();
setInterval(health, 15000);
