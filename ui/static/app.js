'use strict';
// GoServerPanel — SPA без внешних зависимостей. Весь вывод строится через DOM-API (без innerHTML для данных) — защита от XSS.

const $app = document.getElementById('app');
let ME = null;
let cleanups = [];

// ---------- утилиты ----------
function h(tag, attrs, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else if (k === 'class') e.className = v;
    else if (k === 'value') e.value = v ?? '';
    else if (['checked', 'disabled', 'selected', 'readOnly'].includes(k)) e[k] = !!v;
    else if (v !== false && v != null) e.setAttribute(k, v);
  }
  for (const c of kids.flat(Infinity)) {
    if (c == null || c === false) continue;
    e.append(c.nodeType ? c : document.createTextNode(String(c)));
  }
  return e;
}
const fmtBytes = n => { if (!n) return '0 Б'; const u = ['Б', 'КБ', 'МБ', 'ГБ', 'ТБ']; let i = 0; while (n >= 1024 && i < 4) { n /= 1024; i++; } return n.toFixed(i ? 1 : 0) + ' ' + u[i]; };
const fmtDate = s => s ? new Date(s).toLocaleString('ru-RU') : '';
const fmtUptime = s => { const d = Math.floor(s / 86400), hh = Math.floor(s % 86400 / 3600), m = Math.floor(s % 3600 / 60); return (d ? d + ' д ' : '') + hh + ' ч ' + m + ' мин'; };

async function api(method, path, body) {
  const opt = { method, headers: { 'X-Requested-With': 'gsp' }, credentials: 'same-origin' };
  if (body !== undefined) { opt.headers['Content-Type'] = 'application/json'; opt.body = JSON.stringify(body); }
  const r = await fetch('/api' + path, opt);
  let data = null;
  try { data = await r.json(); } catch (e) { /* не JSON */ }
  if (r.status === 401 && path !== '/login') { ME = null; renderLogin(); throw new Error('требуется вход'); }
  if (r.status === 403 && data && data.need_elevate && await askElevate(data)) return api(method, path, body);
  if (!r.ok) { const err = new Error((data && data.error) || ('HTTP ' + r.status)); err.data = data; throw err; }
  return data;
}

function askElevate(data) {
  return new Promise(resolve => {
    const pass = h('input', { type: 'password', autocomplete: 'current-password', 'aria-label': 'Пароль' });
    const code = h('input', { inputmode: 'numeric', autocomplete: 'one-time-code', 'aria-label': 'Код 2FA' });
    let done = false;
    const m = modal('Подтверждение паролем', h('div', {}, h('p', { class: 'wrap' }, data.error), field('Ваш пароль', pass), data.need_totp ? field('Код 2FA', code) : null),
      [{ label: 'Отмена' }, { label: 'Подтвердить', primary: true, onclick: async () => { await api('POST', '/elevate', { password: pass.value, totp: code.value }); done = true; resolve(true); } }]);
    const remove = m.el.remove.bind(m.el);
    m.el.remove = () => { remove(); if (!done) resolve(false); };
  });
}

function toast(msg, isErr) {
  const t = h('div', { class: 'toast' + (isErr ? ' err' : ''), role: 'status' }, msg);
  let box = document.querySelector('.toasts');
  if (!box) { box = h('div', { class: 'toasts' }); document.body.append(box); }
  box.append(t);
  setTimeout(() => t.remove(), isErr ? 7000 : 2500);
}
const guard = fn => async (...a) => { try { return await fn(...a); } catch (e) { toast(e.message, true); } };

function modal(title, body, buttons, wide) {
  const err = h('div', { class: 'err-box', style: 'display:none' });
  const sticky = !!(buttons && buttons.some(x => x.sticky));
  const foot = h('div', { class: 'foot' }, (buttons || [{ label: 'Закрыть' }]).map(b =>
    h('button', {
      class: b.primary ? 'primary' : '', onclick: async ev => {
        if (!b.onclick) return close();
        ev.target.disabled = true; err.style.display = 'none';
        try { const keep = await b.onclick(); if (keep !== false) close(); }
        catch (e) { err.textContent = e.message; err.style.display = 'block'; }
        finally { ev.target.disabled = false; }
      }
    }, b.label)));
  const ov = h('div', { class: 'overlay' }, h('div', { class: 'modal' + (wide ? ' wide' : ''), role: 'dialog' }, h('h2', {}, title), err, body, foot));
  const close = () => ov.remove();
  ov.addEventListener('mousedown', e => { if (e.target === ov && !sticky) close(); });
  ov.addEventListener('keydown', e => { if (e.key === 'Escape' && !sticky) close(); });
  const unfit = fitViewport(ov);
  new MutationObserver((_, o) => { if (!ov.isConnected) { unfit(); o.disconnect(); } }).observe(document.body, { childList: true });
  document.body.append(ov);
  const first = ov.querySelector('input:not([type=checkbox]):not([type=file]), textarea, select');
  if (first) first.focus(); else foot.lastElementChild.focus();
  return { close, el: ov };
}

function field(label, input, hint) { return h('label', { class: 'f' }, h('span', {}, label), input, hint ? h('small', { class: 'muted' }, hint) : null); }
function check(label, checked) { const i = h('input', { type: 'checkbox', checked }); return { el: h('label', { class: 'c' }, i, label), get: () => i.checked, input: i }; }
function confirmBox(text, onYes, label = 'Удалить') {
  modal('Подтвердите действие', h('p', {}, text), [{ label: 'Отмена' }, { label, primary: true, onclick: onYes }]);
}
const badge = (text, kind, title) => h('span', { class: 'badge' + (kind ? ' ' + kind : ''), title }, text);
const pageHead = (title, sub, ...actions) => h('div', { class: 'page-h' },
  h('div', {}, h('h1', {}, title), sub ? h('div', { class: 'muted' }, sub) : null),
  h('div', { class: 'row' }, actions));
const empty = (ic, title, text, ...actions) => h('div', { class: 'card empty' }, icon(ic, 36), h('h2', {}, title), h('p', { class: 'muted' }, text), h('div', { class: 'row center' }, actions));
// переключатель вкладок: items = [[ключ, подпись, счётчик?]]
// Полоса вкладок на узком экране прокручивается: выбранная вкладка должна быть видна сразу после отрисовки.
function revealTab(strip, sel) {
  requestAnimationFrame(() => {
    const on = strip.querySelector(sel);
    if (!on || strip.scrollWidth <= strip.clientWidth) return;
    const a = on.getBoundingClientRect(), b = strip.getBoundingClientRect();
    strip.scrollLeft += a.left + a.width / 2 - b.left - b.width / 2;
  });
  return strip;
}
function segmented(items, active, onPick, cls = '') {
  return revealTab(h('div', { class: 'seg ' + cls }, items.map(([k, l, n]) => h('button', { class: k === active ? 'on' : '', 'data-key': k, onclick: () => onPick(k) }, l, n ? h('span', { class: 'count' }, n) : null))), '.on');
}
const actionsCell = (...btns) => h('td', { class: 'actions' }, h('div', { class: 'row end' }, btns));
function table(head, rows, emptyText) {
  return h('div', { class: 'table-wrap' }, h('table', {},
    head ? h('thead', {}, h('tr', {}, head.map(x => Array.isArray(x) ? h('th', { class: x[1] }, x[0]) : h('th', {}, x)))) : null,
    h('tbody', {}, rows.length ? rows : h('tr', {}, h('td', { colspan: head ? head.length : 4, class: 'muted' }, emptyText || 'Пусто')))));
}
// Редактор конфигурации: табуляция = 4 пробела, Ctrl+S — сохранить, результат nginx -t под полем.
function confEditor(text, { tall, onSave, onCheck, extra, name }) {
  const openInclude = guard(async path => {
    const rel = path.replace(/^\/etc\/nginx\//, '');
    const files = (await api('GET', '/nginx/files')).files.map(f => f.name);
    const mask = new RegExp('^' + rel.replace(/[.+^$()|[\]\\]/g, '\\$&').replace(/\*/g, '[^/]*') + '$');
    const list = files.filter(f => mask.test(f));
    if (!list.length) return toast('Этот файл в редакторе не открывается: посмотрите его в «Инструментах» → «Действующая конфигурация»', true);
    const body = h('div');
    const open = async f => { const c = await api('GET', '/nginx/file?name=' + encodeURIComponent(f)); body.replaceChildren(h('p', { class: 'mono small' }, f), h('pre', { class: 'log' }, c.content)); };
    modal(path, h('div', {}, list.length > 1 ? h('div', { class: 'row' }, list.map(f => h('button', { class: 'sm', onclick: () => open(f) }, f))) : null, body), [{ label: 'Закрыть' }], true);
    await open(list[0]);
  });
  const code = codeEditor(text, { tall, draftKey: name && 'gsp-edit:' + name, onInclude: openInclude });
  const res = h('div');
  const dirty = h('span', { class: 'muted small' });
  const mark = () => { dirty.textContent = code.dirty() ? '● есть несохранённые изменения' : ''; };
  code.onChange(mark);
  const show = (ok, msg) => res.replaceChildren(ok == null ? '' : h('pre', { class: 'log ' + (ok ? 'okbox' : 'errbox') }, msg));
  const run = async fn => {
    show(null); code.markError(0);
    try { await fn(code.get()); } catch (e) {
      show(false, e.message);
      // «in /etc/nginx/conf.d/a.conf:12» или номер строки из разбора панели
      const m = (name && new RegExp(name.split('/').pop().replace(/[.]/g, '[.]') + ':(\\d+)').exec(e.message)) || /строка (\d+)/.exec(e.message);
      if (m) code.markError(+m[1]);
    }
  };
  const check = onCheck ? () => run(async v => { await onCheck(v); show(true, 'nginx -t: конфигурация корректна'); }) : null;
  const save = () => run(async v => { await onSave(v); code.markSaved(); mark(); show(true, 'Сохранено, nginx -t пройден, nginx перезагружен'); checkPending(); });
  code.ta.addEventListener('keydown', e => { if ((e.ctrlKey || e.metaKey) && e.code === 'KeyS') { e.preventDefault(); save(); } });
  const bar = h('div', { class: 'row gap-t' },
    check ? h('button', { onclick: check }, 'Проверить') : null,
    h('button', { class: 'primary', onclick: save }, 'Сохранить и применить'),
    name && isAdmin() ? h('button', { title: 'Отложить: несколько файлов применятся разом', onclick: () => run(async v => { await api('PUT', '/nginx/draft', { name, content: v }); code.markSaved(); mark(); toast('Добавлено в черновик'); draftBar(); }) }, 'В черновик') : null,
    extra, dirty);
  return { el: h('div', {}, code.el, bar, res), ta: code.ta, set: v => { code.set(v); mark(); }, get: code.get, markSaved: () => { code.markSaved(); mark(); } };
}

// Полоса внизу, пока есть черновик: несколько правок применяются одной транзакцией.
async function draftBar() {
  document.querySelector('.draft-bar')?.remove();
  if (!isAdmin() || !location.hash.startsWith('#webserver')) return;
  let d;
  try { d = await api('GET', '/nginx/draft'); } catch (e) { return; }
  if (!d.files.length || !location.hash.startsWith('#webserver')) return;
  const res = () => h('div', {}, d.conflicts.length ? h('p', { class: 'warn' }, 'Изменены после начала правки: ' + d.conflicts.join(', ') + '. Эти файлы надо убрать из черновика и поправить заново.') : null,
    d.diff.map((f, i) => h('div', {}, h('div', { class: 'row sp' }, h('h3', { class: 'mono' }, f.path), h('button', { class: 'sm danger', onclick: guard(async () => { await api('DELETE', '/nginx/draft?name=' + encodeURIComponent(d.files[i].name)); document.querySelector('.overlay:not(.pending)')?.remove(); draftBar(); }) }, 'Убрать')), diffLines(f.lines))));
  const send = check_ => guard(async () => {
    await api('POST', '/nginx/draft/apply' + (check_ ? '?check=1' : ''));
    toast(check_ ? 'nginx -t: черновик корректен' : 'Черновик применён');
    if (!check_) { await renderShell(); checkPending(); }
  });
  document.querySelector('.draft-bar')?.remove();
  document.body.append(h('div', { class: 'draft-bar card' }, h('b', {}, 'Черновик: ' + d.files.length + ' ф.'),
    h('button', { class: 'sm', onclick: () => modal('Черновик', res(), [{ label: 'Закрыть' }], true) }, 'Показать diff'),
    h('button', { class: 'sm', onclick: send(true) }, 'Проверить'),
    h('button', { class: 'sm danger', onclick: () => confirmBox('Выбросить черновик целиком?', async () => { await api('DELETE', '/nginx/draft'); draftBar(); }, 'Выбросить') }, 'Отменить'),
    h('button', { class: 'sm primary', onclick: send(false) }, 'Применить')));
}
window.addEventListener('hashchange', () => setTimeout(draftBar, 100));

async function overviewTab(body) {
  const o = await api('GET', '/nginx/overview');
  const caps = o.capabilities;
  const m = /Active connections: (\d+)\s+server accepts handled requests\s+(\d+) (\d+) (\d+)\s+Reading: (\d+) Writing: (\d+) Waiting: (\d+)/.exec(o.status || '');
  const toggle = guard(async () => {
    const g = (await api('GET', '/nginx/global')).config;
    g.status = !o.status_enabled;
    await api('PUT', '/nginx/global', g);
    checkPending(); body.replaceChildren(); await overviewTab(body);
  });
  body.append(h('div', { class: 'grid' },
    h('div', { class: 'card' }, h('h2', {}, 'Состояние'), h('p', {}, badge(o.ok ? 'конфигурация корректна' : 'ошибка конфигурации', o.ok ? 'ok' : 'err')), h('p', { class: 'small muted' }, caps.version + ' · доменов: ' + o.sites + (o.draft ? ' · в черновике файлов: ' + o.draft : '')), o.ok ? null : h('pre', { class: 'log errbox' }, o.test)),
    h('div', { class: 'card' }, h('h2', {}, 'Соединения'), m ? h('table', { class: 'kv' }, h('tbody', {}, [['Активных', m[1]], ['Читают / пишут / ждут', `${m[5]} / ${m[6]} / ${m[7]}`], ['Принято с запуска', m[2]], ['Запросов с запуска', m[4]]].map(([k, v]) => h('tr', {}, h('td', {}, k), h('td', {}, v))))) : h('p', { class: 'muted small' }, o.status_enabled ? 'Страница счётчиков не отвечает.' : 'Счётчики берутся из stub_status на локальном адресе 127.0.0.1:18089.'),
      h('button', { class: 'sm', onclick: toggle }, o.status_enabled ? 'Выключить счётчики' : 'Включить счётчики')),
    h('div', { class: 'card' }, h('h2', {}, 'Модули сборки'), h('div', { class: 'row badges' }, caps.modules.map(x => badge(x.replace(/^http_|_module$/g, '')))))),
    h('div', { class: 'card' }, h('h2', {}, 'Последние записи error.log'), h('pre', { class: 'log' }, o.errors || '(пусто)')));
}

async function toolsTab(body) {
  const sites = await api('GET', '/sites');
  const pick = h('select', { 'aria-label': 'Домен' }, sites.map(s => h('option', { value: s.id }, s.domain)));
  const tester = h('div');
  const drawTester = () => {
    const s = sites.find(x => x.id === pick.value);
    tester.replaceChildren(s ? urlTester(async () => (await api('GET', `/sites/${s.id}/config`)).config, 'http://' + s.domain + '/') : h('p', { class: 'muted' }, 'Сайтов пока нет'));
  };
  pick.addEventListener('change', drawTester); drawTester();
  let dump = '';
  const q = h('input', { type: 'search', class: 'filter', placeholder: 'Найти директиву, например client_max_body_size', 'aria-label': 'Поиск директивы' });
  const out = h('pre', { class: 'log tall' });
  const draw = () => {
    const needle = q.value.trim().toLowerCase();
    if (!needle) { out.textContent = dump; return; }
    let file = '', line = 0;
    const hits = [];
    for (const l of dump.split('\n')) {
      const m = /^# configuration file (.+):$/.exec(l);
      if (m) { file = m[1]; line = 0; continue; }
      line++;
      if (l.toLowerCase().includes(needle)) hits.push(`${file}:${line}  ${l.trim()}`);
    }
    out.textContent = hits.join('\n') || 'Не найдено';
  };
  q.addEventListener('input', () => { if (dump) draw(); });
  const load = guard(async () => { out.textContent = 'Читаю…'; dump = (await api('GET', '/nginx/effective')).content; draw(); });
  body.append(h('div', { class: 'card' }, h('h2', {}, 'Проверка адреса'), h('p', { class: 'muted small' }, 'Какой server и location обработают запрос.'), pick, tester),
    h('div', { class: 'card' }, h('h2', {}, 'Действующая конфигурация'), h('p', { class: 'muted small' }, 'Всё, что читает nginx (nginx -T), только для просмотра. Поиск показывает файл и строку.'), h('div', { class: 'row' }, q, h('button', { onclick: load }, 'Показать')), out));
}
const wsURL = p => (location.protocol === 'https:' ? 'wss://' : 'ws://') + location.host + p;

// Лог фоновой задачи (WebSocket с запасным опросом)
function jobModal(jobId, title, onDone) {
  const pre = h('pre', { class: 'log' }, 'Подключение…\n');
  const status = h('span', { class: 'badge warn' }, 'выполняется');
  const m = modal(title, h('div', {}, h('div', { class: 'row', style: 'margin-bottom:8px' }, status), pre), [{ label: 'Закрыть' }], true);
  let finished = false, closed = false, first = true;
  const done = () => { if (finished) return; finished = true; if (onDone) onDone(); };
  const show = j => {
    status.textContent = j.status === 'done' ? 'готово' : j.status === 'failed' ? 'ошибка' : 'выполняется';
    status.className = 'badge ' + (j.status === 'done' ? 'ok' : j.status === 'failed' ? 'err' : 'warn');
    pre.textContent = j.output; pre.scrollTop = pre.scrollHeight;
  };
  // Запасной опрос: обрыв WebSocket не означает, что задача завершилась
  let polling = false;
  const poll = async () => {
    if (finished || closed) return;
    try {
      const j = await api('GET', '/jobs/' + jobId);
      show(j);
      if (j.status !== 'running') return done();
    } catch (e) {
      if (e.message === 'задача не найдена' || e.message === 'требуется вход') return done();
    }
    setTimeout(poll, 1500);
  };
  const startPoll = () => { if (!polling) { polling = true; poll(); } };
  const ws = new WebSocket((location.protocol === 'https:' ? 'wss://' : 'ws://') + location.host + '/api/jobs/' + jobId + '/ws');
  ws.onmessage = ev => { if (first) { pre.textContent = ''; first = false; } pre.append(ev.data); pre.scrollTop = pre.scrollHeight; };
  ws.onclose = startPoll; ws.onerror = startPoll;
  const origRemove = m.el.remove.bind(m.el);
  m.el.remove = () => { closed = true; try { ws.close(); } catch (e) { /* */ } origRemove(); done(); };
}

// Рискованное изменение nginx (порты, TLS, доступ) откатывается, если его не подтвердить.
let pendingShown = false;
async function checkPending() {
  if (pendingShown || !ME || ME.user.role === 'viewer') return;
  let r;
  try { r = await api('GET', '/nginx/pending'); } catch (e) { return; }
  if (!r.pending || pendingShown) return;
  pendingShown = true;
  let left = r.seconds;
  const num = h('b', {}, String(left));
  const close = () => { clearInterval(t); pendingShown = false; ov.remove(); };
  const answer = (path, msg) => guard(async () => { await api('POST', '/nginx/pending/' + path); close(); toast(msg); if (path === 'revert') renderShell(); });
  const ov = h('div', { class: 'overlay pending' }, h('div', { class: 'modal', role: 'alertdialog' }, h('h2', {}, 'Оставить изменения nginx?'),
    h('p', {}, 'Изменение «' + r.pending.what + '» затрагивает порты, TLS или доступ. Проверьте, что сайты открываются.'),
    h('p', { class: 'muted' }, 'Без подтверждения оно отменится через ', num, ' с.'),
    h('div', { class: 'foot' }, h('button', { onclick: answer('revert', 'Изменение отменено') }, 'Отменить сейчас'), h('button', { class: 'primary', onclick: answer('confirm', 'Изменение оставлено') }, 'Оставить'))));
  const t = setInterval(() => {
    num.textContent = String(Math.max(0, --left));
    if (left <= -2) { close(); toast('Время вышло: изменение отменено', true); renderShell(); }
  }, 1000);
  document.body.append(ov);
}

// ---------- каркас и навигация ----------
// Разделы — в верхней строке (на телефоне — в нижней), подразделы — вкладками внутри раздела.
const NAV = [
  { id: 'dashboard', label: 'Обзор', icon: 'dashboard', tabs: [['dashboard', 'Обзор', pageDashboard], ['processes', 'Процессы', pageProcesses, true]] },
  { id: 'sites', label: 'Сайты', icon: 'globe', tabs: [['sites', 'Мои сайты', pageSites], ['cms', 'Установить CMS', pageCMS], ['webserver', 'Веб-сервер', pageWebServer, true]] },
  { id: 'php', label: 'PHP', icon: 'code', tabs: [['php', 'PHP', pagePHP]] },
  { id: 'db', label: 'Базы', icon: 'database', tabs: [['db', 'Базы данных', pageDB]] },
  { id: 'pki', label: 'SSL', icon: 'shield', tabs: [['pki', 'SSL / PKI', pagePKI]] },
  { id: 'files', label: 'Файлы', icon: 'folder', admin: true, tabs: [['files', 'Файлы', pageFiles]] },
  { id: 'terminal', label: 'Терминал', icon: 'terminal', admin: true, tabs: [['terminal', 'Терминал', pageTerminal]] },
  { id: 'settings', label: 'Настройки', icon: 'sliders', tabs: [['settings', 'Настройки', pageSettings]] },
];
const SETTINGS = [['profile', 'Профиль'], ['updates', 'Обновления', true], ['gate', 'Аккаунты сайтов', true], ['users', 'Пользователи', true], ['audit', 'Журнал', true]];

// Иконки (статические SVG-пути, 24×24, stroke)
const ICONS = {
  dashboard: '<rect x="3" y="3" width="7" height="9" rx="1.5"/><rect x="14" y="3" width="7" height="5" rx="1.5"/><rect x="14" y="12" width="7" height="9" rx="1.5"/><rect x="3" y="16" width="7" height="5" rx="1.5"/>',
  globe: '<circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3c3 3.5 3 14.5 0 18M12 3c-3 3.5-3 14.5 0 18"/>',
  package: '<path d="M21 8l-9-5-9 5v8l9 5 9-5z"/><path d="M3 8l9 5 9-5M12 13v8"/>',
  code: '<path d="M8 8l-5 4 5 4M16 8l5 4-5 4M14 5l-4 14"/>',
  database: '<ellipse cx="12" cy="5" rx="8" ry="3"/><path d="M4 5v14c0 1.7 3.6 3 8 3s8-1.3 8-3V5M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3"/>',
  shield: '<path d="M12 3l8 3v6c0 5-3.5 8-8 9-4.5-1-8-4-8-9V6z"/><path d="M9 12l2 2 4-4"/>',
  terminal: '<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M7 9l3 3-3 3M13 15h4"/>',
  folder: '<path d="M3 7a2 2 0 012-2h4l2 2h8a2 2 0 012 2v8a2 2 0 01-2 2H5a2 2 0 01-2-2z"/>',
  sliders: '<path d="M4 6h8M18 6h2M4 12h2M12 12h8M4 18h10M20 18h0"/><circle cx="15" cy="6" r="2"/><circle cx="9" cy="12" r="2"/><circle cx="17" cy="18" r="2"/>',
  moon: '<path d="M21 12.8A9 9 0 1111.2 3a7 7 0 009.8 9.8z"/>',
  logout: '<path d="M9 21H5a2 2 0 01-2-2V5a2 2 0 012-2h4M16 17l5-5-5-5M21 12H9"/>',
  server: '<rect x="3" y="3" width="18" height="7" rx="2"/><rect x="3" y="14" width="18" height="7" rx="2"/><path d="M7 6.5h.01M7 17.5h.01"/>',
  search: '<circle cx="11" cy="11" r="7"/><path d="M20 20l-3.5-3.5"/>',
};
function icon(name, size = 18) {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('viewBox', '0 0 24 24'); svg.setAttribute('width', size); svg.setAttribute('height', size);
  svg.setAttribute('fill', 'none'); svg.setAttribute('stroke', 'currentColor');
  svg.setAttribute('stroke-width', '1.8'); svg.setAttribute('stroke-linecap', 'round'); svg.setAttribute('stroke-linejoin', 'round');
  svg.innerHTML = ICONS[name] || '';
  return svg;
}

function theme() {
  const t = localStorage.getItem('theme');
  document.documentElement.dataset.theme = t || (matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light');
}
theme();
// Пока открыто окно или поиск, страница под ним не прокручивается; окно подстраивается под видимую область (экранная клавиатура).
new MutationObserver(() => document.body.classList.toggle('noscroll', !!document.querySelector('.overlay'))).observe(document.body, { childList: true });
function fitViewport(ov) {
  const vv = window.visualViewport; if (!vv) return () => { };
  const fit = () => { ov.style.top = vv.offsetTop + 'px'; ov.style.height = vv.height + 'px'; ov.style.bottom = 'auto'; };
  vv.addEventListener('resize', fit); vv.addEventListener('scroll', fit); fit();
  return () => { vv.removeEventListener('resize', fit); vv.removeEventListener('scroll', fit); };
}

const isAdmin = () => ME.user.role === 'admin';
const route = () => { const [page, sub] = (location.hash.slice(1) || 'dashboard').split('/'); return { page, sub }; };
const goTo = hash => { if (location.hash === '#' + hash) renderShell(); else location.hash = hash; };

function renderShell() {
  const { page: cur, sub } = route();
  const visible = NAV.filter(s => !s.admin || isAdmin()).map(s => ({ ...s, tabs: s.tabs.filter(t => !t[3] || isAdmin()) }));
  const section = visible.find(s => s.tabs.some(t => t[0] === cur)) || visible[0];
  const tab = section.tabs.find(t => t[0] === cur) || section.tabs[0];
  const main = h('main', { class: 'main' });
  const toggleTheme = () => { localStorage.setItem('theme', document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark'); theme(); };
  const logout = async () => { try { await api('POST', '/logout'); } catch (e) { /* */ } ME = null; renderLogin(); };
  const link = (s, cls) => h('a', { href: '#' + s.tabs[0][0], class: cls + (s === section ? ' active' : ''), 'data-nav': s.id }, icon(s.icon), h('span', {}, s.label));
  cleanups.forEach(f => { try { f(); } catch (e) { /* */ } }); cleanups = [];
  document.querySelectorAll('.overlay.palette').forEach(e => e.remove());
  $app.replaceChildren(
    h('header', { class: 'top' },
      h('a', { class: 'brand', href: '#dashboard', title: ME.version ? 'GoServerPanel v' + ME.version : '' }, h('span', { class: 'logo' }, icon('server', 17)), h('span', { class: 'brand-name' }, 'Go', h('b', {}, 'ServerPanel'))),
      h('nav', { class: 'topnav' }, visible.filter(s => s.id !== 'settings').map(s => link(s, 'item'))),
      h('div', { class: 'tools' },
        ME.dry_run ? badge('dry-run', 'warn') : null,
        h('button', { class: 'search', title: 'Быстрый переход (Ctrl+K)', onclick: openPalette }, icon('search', 15), h('span', {}, 'Поиск'), h('kbd', {}, 'Ctrl K')),
        h('a', { class: 'iconbtn' + (section.id === 'settings' ? ' active' : ''), href: '#settings', title: 'Настройки' }, icon('sliders', 17)),
        h('button', { class: 'iconbtn', title: 'Сменить тему', onclick: toggleTheme }, icon('moon', 17)),
        h('button', { class: 'iconbtn', title: 'Выйти (' + ME.user.username + ')', onclick: logout }, icon('logout', 17)))),
    section.tabs.length > 1 ? revealTab(h('div', { class: 'subnav' }, section.tabs.map(t => h('a', { href: '#' + t[0], class: t === tab ? 'active' : '' }, t[1]))), '.active') : '',
    main,
    h('nav', { class: 'bottomnav' }, visible.filter(s => s.id !== 'settings').map(s => link(s, 'item'))));
  document.title = tab[1] + ' — GoServerPanel';
  Promise.resolve(tab[2](main, sub)).catch(e => { main.replaceChildren(h('div', { class: 'err-box' }, e.message)); });
}
window.addEventListener('hashchange', () => { if (ME) { document.querySelectorAll('.overlay:not(.pending)').forEach(e => e.remove()); renderShell(); } });

// Быстрый переход: страницы, сайты и частые действия
async function openPalette() {
  if (!ME || document.querySelector('.overlay.palette')) return;
  const items = [];
  const add = (label, hint, run) => items.push({ label, hint, run });
  if (isAdmin()) add('Добавить сайт', 'действие', () => siteForm(null, () => goTo('sites')));
  for (const s of NAV) if (!s.admin || isAdmin()) for (const t of s.tabs) if (!t[3] || isAdmin()) add(t[1], 'раздел', () => goTo(t[0]));
  if (isAdmin()) { add('Веб-сервер: настройки nginx', 'раздел', () => goTo('webserver')); add('Веб-сервер: nginx.conf', 'раздел', () => goTo('webserver/conf')); add('Веб-сервер: файлы conf.d и snippets', 'раздел', () => goTo('webserver/files')); }
  for (const [k, l, adm] of SETTINGS) if (!adm || isAdmin()) add('Настройки: ' + l, 'раздел', () => goTo('settings/' + k));
  const input = h('input', { placeholder: 'Куда перейти? Раздел, сайт или действие…', 'aria-label': 'Быстрый переход' });
  const list = h('div', { class: 'palette-list' });
  let found = [], sel = 0;
  const ov = h('div', { class: 'overlay palette' }, h('div', { class: 'modal' }, input, list));
  const pick = i => { if (!found[i]) return; ov.remove(); found[i].run(); };
  const draw = () => {
    const q = input.value.trim().toLowerCase();
    found = items.filter(x => (x.label + ' ' + x.hint).toLowerCase().includes(q)).slice(0, 40);
    sel = Math.min(sel, Math.max(0, found.length - 1));
    list.replaceChildren(...found.map((x, i) => h('button', { class: i === sel ? 'on' : '', onclick: () => pick(i) }, h('span', {}, x.label), h('span', { class: 'muted small' }, x.hint))));
    list.querySelector('.on')?.scrollIntoView({ block: 'nearest' });
    if (!found.length) list.replaceChildren(h('div', { class: 'muted pad' }, 'Ничего не найдено'));
  };
  input.addEventListener('input', () => { sel = 0; draw(); });
  ov.addEventListener('keydown', e => {
    if (e.key === 'Escape') ov.remove();
    else if (e.key === 'ArrowDown') { e.preventDefault(); sel = (sel + 1) % Math.max(1, found.length); draw(); }
    else if (e.key === 'ArrowUp') { e.preventDefault(); sel = (sel - 1 + found.length) % Math.max(1, found.length); draw(); }
    else if (e.key === 'Enter') { e.preventDefault(); pick(sel); }
  });
  ov.addEventListener('mousedown', e => { if (e.target === ov) ov.remove(); });
  const unfit = fitViewport(ov);
  new MutationObserver((_, o) => { if (!ov.isConnected) { unfit(); o.disconnect(); } }).observe(document.body, { childList: true });
  document.body.append(ov); draw(); input.focus();
  try {
    for (const s of await api('GET', '/sites')) {
      if (isAdmin()) add('Изменить ' + s.domain, 'сайт', () => siteForm(s, () => goTo('sites')));
      if (isAdmin()) add('nginx-конфиг ' + s.domain, 'сайт', () => siteConfig(s));
      add('Логи ' + s.domain, 'сайт', () => siteLogs(s));
      add('Открыть ' + s.domain, 'в новой вкладке', () => window.open(siteURL(s), '_blank', 'noopener'));
    }
    draw();
  } catch (e) { /* без списка сайтов поиск всё равно работает */ }
}
document.addEventListener('keydown', e => {
  const inTerm = e.target.closest && e.target.closest('.term, .xterm');
  if ((e.ctrlKey || e.metaKey) && e.code === 'KeyK' && !inTerm && ME) { e.preventDefault(); openPalette(); }
});

function renderLogin(needTotp) {
  cleanups.forEach(f => f()); cleanups = [];
  document.querySelectorAll('.overlay').forEach(e => e.remove());
  const err = h('div', { class: 'err-box', style: 'display:none' });
  const u = h('input', { autocomplete: 'username', autofocus: true });
  const p = h('input', { type: 'password', autocomplete: 'current-password' });
  const t = h('input', { inputmode: 'numeric', autocomplete: 'one-time-code', maxlength: 6 });
  const tf = field('Код 2FA', t); tf.style.display = needTotp ? '' : 'none';
  const go = async () => {
    err.style.display = 'none';
    try {
      await api('POST', '/login', { username: u.value, password: p.value, totp: t.value });
      await boot();
    } catch (e) {
      if (e.data && e.data.need_totp) { tf.style.display = ''; t.focus(); return; }
      err.textContent = e.message; err.style.display = 'block';
    }
  };
  $app.replaceChildren(h('div', { class: 'card login' }, h('span', { class: 'logo big-logo' }, icon('server', 24)), h('h1', {}, 'GoServerPanel'), err,
    field('Логин', u), field('Пароль', p), tf,
    h('button', { class: 'primary wide-btn', onclick: go }, 'Войти')));
  for (const i of [u, p, t]) i.addEventListener('keydown', e => { if (e.key === 'Enter') go(); });
}

async function boot() {
  try { ME = await api('GET', '/me'); } catch (e) { return renderLogin(); }
  renderShell();
  checkPending();
}

// ---------- Обновления панели ----------
// После перезапуска панель недоступна несколько секунд: ждём, пока /api/me снова ответит, и перезагружаем страницу.
function waitRestart() {
  const box = h('div', { class: 'overlay' }, h('div', { class: 'modal' }, h('h2', {}, 'Перезапуск панели…'), h('p', { class: 'muted' }, 'Страница обновится автоматически.')));
  document.body.append(box);
  let n = 0;
  const tick = async () => {
    n++;
    try { const r = await fetch('/api/me', { credentials: 'same-origin' }); if (r.status < 500 && n > 2) return location.reload(); } catch (e) { /* ещё не поднялась */ }
    if (n > 60) { box.remove(); toast('Панель не ответила за минуту — проверьте systemctl status goserverpanel', true); return; }
    setTimeout(tick, 1000);
  };
  setTimeout(tick, 2500);
}

function startUpdate(info) {
  confirmBox('Обновить панель ' + info.current + ' → ' + info.latest + '? Панель перезапустится, текущая версия сохранится для отката.', async () => {
    const r = await api('POST', '/update/apply');
    jobModal(r.job, 'Обновление панели до ' + info.latest, async () => {
      try { const j = await api('GET', '/jobs/' + r.job); if (j.status === 'done' && !ME.dry_run) waitRestart(); } catch (e) { /* */ }
    });
  }, 'Обновить');
}

function updateCard(main) {
  const card = h('div', { class: 'card' });
  const draw = i => {
    const rows = [h('div', { class: 'row sp' }, h('h2', {}, 'Обновления'),
      h('button', { class: 'sm', onclick: guard(async () => { draw(await api('POST', '/update/check')); }) }, 'Проверить сейчас'))];
    rows.push(h('p', {}, 'Установлена версия: ', h('b', {}, i.current),
      i.latest ? [' · последняя: ', h('b', {}, i.latest)] : null, ' ',
      i.available ? h('span', { class: 'badge warn' }, 'доступно обновление') : (i.latest && !i.error ? h('span', { class: 'badge ok' }, 'актуальная') : null)));
    if (i.error) rows.push(h('div', { class: 'err-box' }, i.error));
    if (i.available && i.notes) rows.push(h('pre', { class: 'log', style: 'max-height:200px' }, i.notes));
    if (i.available && !i.can_apply && i.reason) rows.push(h('p', { class: 'muted small' }, i.reason));
    if (i.checked_at && new Date(i.checked_at).getFullYear() > 2000) rows.push(h('p', { class: 'muted small' }, 'Проверено: ' + fmtDate(i.checked_at)));
    const btns = [];
    if (i.available) btns.push(h('button', { class: 'primary', disabled: !i.can_apply, onclick: () => startUpdate(i) }, 'Обновить до ' + i.latest));
    if (i.url) btns.push(h('a', { class: 'btn', href: i.url, target: '_blank', rel: 'noopener noreferrer' }, 'Страница релиза'));
    if (i.has_backup) btns.push(h('button', { class: 'danger', onclick: () => confirmBox('Вернуться к предыдущей версии? Панель перезапустится.', async () => { await api('POST', '/update/rollback'); waitRestart(); }, 'Откатить') }, 'Откатить на предыдущую'));
    if (btns.length) rows.push(h('div', { class: 'row' }, btns));
    card.replaceChildren(...rows);
  };
  api('GET', '/update').then(draw).catch(e => card.replaceChildren(h('div', { class: 'err-box' }, e.message)));
  main.append(card);
}

// Баннер на дашборде (только админ, из кэша, без обращения к GitHub, если проверка ещё не выполнялась)
async function updateBanner(holder) {
  if (ME.user.role !== 'admin') return;
  try {
    const i = await api('GET', '/update');
    if (!i.available) return;
    holder.replaceChildren(h('div', { class: 'banner' }, h('div', {}, h('b', {}, 'Доступна новая версия ' + i.latest), h('span', { class: 'muted' }, ' (у вас ' + i.current + ')')),
      h('div', { class: 'row' }, h('button', { class: 'primary sm', disabled: !i.can_apply, onclick: () => startUpdate(i) }, 'Обновить'), h('a', { class: 'btn sm', href: '#settings/updates' }, 'Подробнее'))));
  } catch (e) { /* не критично */ }
}

// ---------- Обзор ----------
async function pageDashboard(main) {
  const stats = h('div', { class: 'grid stats' }), info = h('span', { class: 'muted small' });
  const svc = h('div'), ubar = h('div');
  updateBanner(ubar);
  main.append(pageHead('Обзор', null,
    isAdmin() ? h('button', { class: 'primary', onclick: () => siteForm(null, () => goTo('sites')) }, '+ Добавить сайт') : null,
    h('a', { class: 'btn', href: '#cms' }, 'Установить CMS')), ubar, stats,
    h('div', { class: 'card' }, h('div', { class: 'row sp' }, h('h2', {}, 'Службы'), info), svc));
  const meter = (title, pct, big, note) => h('div', { class: 'card' }, h('h2', {}, title), h('div', { class: 'big' }, big),
    h('div', { class: 'bar' }, h('i', { class: pct > 90 ? 'crit' : pct > 75 ? 'hi' : '', style: 'width:' + Math.min(100, pct).toFixed(0) + '%' })), h('div', { class: 'muted small' }, note));
  const draw = s => {
    const mp = s.mem_total ? s.mem_used / s.mem_total * 100 : 0;
    stats.replaceChildren(
      meter('Процессор', s.cpu, s.cpu.toFixed(0) + ' %', 'Нагрузка: ' + s.load.map(x => x.toFixed(2)).join(' / ')),
      meter('Память', mp, mp.toFixed(0) + ' %', fmtBytes(s.mem_used) + ' из ' + fmtBytes(s.mem_total) + (s.swap_total ? ' · swap ' + fmtBytes(s.swap_used) : '')),
      ...(s.disks || []).map(d => { const p = d.total ? d.used / d.total * 100 : 0; return meter('Диск ' + d.path, p, p.toFixed(0) + ' %', fmtBytes(d.used) + ' из ' + fmtBytes(d.total)); }));
    info.textContent = s.hostname + ' · работает ' + fmtUptime(s.uptime);
  };
  const ws = new WebSocket(wsURL('/api/ws/stats'));
  ws.onmessage = e => draw(JSON.parse(e.data));
  cleanups.push(() => ws.close());
  const act = (s, a) => guard(async () => { await api('POST', `/services/${s.name}/${a}`); toast(s.name + ': готово'); await loadSvc(); });
  const loadSvc = async () => {
    const list = await api('GET', '/services');
    svc.replaceChildren(table(null, list.map(s => {
      const on = s.active === 'active';
      return h('tr', {}, h('td', {}, h('span', { class: 'dot ' + (on ? 'ok' : 'err') }), h('span', { class: 'mono' }, s.name)), h('td', { class: 'muted' }, on ? 'работает' : s.active),
        isAdmin() ? actionsCell(
          on ? h('button', { class: 'sm', onclick: act(s, 'restart') }, 'Перезапустить') : null,
          on ? h('button', { class: 'sm', title: 'Перечитать конфигурацию без остановки', onclick: act(s, 'reload') }, 'Перечитать конфиг') : null,
          on ? h('button', { class: 'sm danger', onclick: () => confirmBox('Остановить службу ' + s.name + '?', act(s, 'stop'), 'Остановить') }, 'Остановить')
            : h('button', { class: 'sm primary', onclick: act(s, 'start') }, 'Запустить')) : h('td'));
    }), 'Службы systemd не обнаружены'));
  };
  loadSvc().catch(() => { });
  const t = setInterval(() => loadSvc().catch(() => { }), 10000); cleanups.push(() => clearInterval(t));
}

// ---------- Сайты ----------
const siteURL = s => (s.cert_id ? 'https://' : 'http://') + s.domain + '/';

async function pageSites(main) {
  const banner = h('div'), grid = h('div', { class: 'grid sites' });
  const search = h('input', { type: 'search', class: 'filter', placeholder: 'Найти сайт…', 'aria-label': 'Найти сайт' });
  let sites = [], certs = {};
  const expiry = s => { const c = certs[s.cert_id]; if (!c) return null; const days = Math.floor((new Date(c.not_after) - Date.now()) / 86400000); return days > 30 ? null : badge(days < 0 ? 'сертификат истёк' : `сертификат: ${days} дн.`, days < 0 ? 'err' : 'warn'); };
  api('GET', '/nginx').then(n => {
    if (n.installed) return;
    banner.replaceChildren(h('div', { class: 'banner' }, h('div', {}, h('b', {}, 'nginx не установлен'), h('div', { class: 'muted small' }, 'Без него сайты не будут обслуживаться. Установка займёт около минуты.')),
      h('button', { class: 'primary', onclick: guard(async () => { const r = await api('POST', '/nginx/install'); jobModal(r.job, 'Установка nginx', () => renderShell()); }) }, 'Установить nginx')));
  }).catch(() => { });
  main.append(banner, pageHead('Сайты', null, search,
    h('button', { onclick: guard(async () => { const r = await api('POST', '/nginx/test'); modal('nginx -t', h('pre', { class: 'log' }, r.output || '(пусто)')); }) }, 'Проверить nginx'),
    isAdmin() ? importSite(() => load()) : null,
    isAdmin() ? h('button', { class: 'primary', onclick: () => siteForm(null, load) }, '+ Добавить сайт') : null), grid);
  function confirmSiteDelete(s) {
    const purge = check('Также удалить файлы сайта', false);
    modal('Удалить ' + s.domain + '?', h('div', {}, h('p', {}, 'Конфигурация nginx будет удалена.'), purge.el),
      [{ label: 'Отмена' }, { label: 'Удалить', primary: true, onclick: async () => { const r = await api('DELETE', '/sites/' + s.id + (purge.get() ? '?purge=1' : '')); if (r.warning) toast(r.warning, true); load(); } }]);
  }
  const draw = () => {
    const q = search.value.trim().toLowerCase();
    const list = sites.filter(s => [s.domain, ...(s.aliases || [])].join(' ').toLowerCase().includes(q));
    grid.replaceChildren(...list.map(s => h('div', { class: 'card site', 'data-domain': s.domain },
      h('div', {}, h('a', { class: 'site-name', href: siteURL(s), target: '_blank', rel: 'noopener noreferrer', title: 'Открыть сайт' }, s.domain, ' ↗'),
        h('div', { class: 'muted small ellipsis' }, (s.aliases || []).join(', ') || s.root || 'reverse proxy')),
      h('div', { class: 'row badges' },
        s.php_version ? badge('PHP ' + s.php_version) : null,
        s.proxies?.length ? badge('proxy') : null,
        s.cert_id ? badge(s.force_https ? 'только HTTPS' : 'HTTPS', 'ok') : badge('HTTP'),
        expiry(s), s.options?.client_ca ? badge('mTLS', 'warn') : null,
        s.protected ? badge('🔒 вход', 'warn', 'Доступ только после входа') : null,
        s.raw_config ? badge('ручной конфиг', 'warn') : null,
        s.cms ? badge(s.cms) : null),
      h('div', { class: 'row' },
        isAdmin() ? h('button', { class: 'sm primary', onclick: () => siteForm(s, load) }, 'Изменить') : null,
        h('button', { class: 'sm', onclick: guard(() => siteConfig(s, load)) }, 'Конфиг'),
        isAdmin() ? h('button', { class: 'sm', onclick: () => siteLogs(s) }, 'Логи') : null,
        isAdmin() && !s.raw_config ? h('button', { class: 'sm', title: 'Новый сайт с такими же настройками', onclick: () => siteForm(siteTemplate(s), load) }, 'Клонировать') : null,
        isAdmin() && !s.raw_config ? h('button', { class: 'sm', title: 'Сохранить настройки в файл', onclick: () => exportSite(s) }, 'Экспорт') : null,
        isAdmin() ? h('button', { class: 'sm danger push', onclick: () => confirmSiteDelete(s) }, 'Удалить') : null))));
    if (!list.length) grid.replaceChildren(sites.length ? h('div', { class: 'muted' }, 'Ничего не найдено') : empty('globe', 'Сайтов пока нет', 'Добавьте домен или установите CMS.'));
  };
  const load = async () => { sites = await api('GET', '/sites'); try { certs = Object.fromEntries((await api('GET', '/pki')).certs.map(c => [c.serial, c])); } catch (e) { /* сроки не критичны */ } draw(); };
  search.addEventListener('input', draw);
  await load();
}

// Поля расширенных настроек домена. Возвращает вкладки формы и функцию, собирающую значения.
function siteOptions(o) {
  const area = (v, ph) => { const t = h('textarea', { class: 'code tiny', placeholder: ph, spellcheck: 'false' }); t.value = (v || []).join('\n'); return t; };
  const lines = t => t.value.split(/[\s,]+/).filter(Boolean);
  const num = (v, ph) => h('input', { type: 'number', min: 0, value: v || '', placeholder: ph });
  const ipv6 = check('Слушать и по IPv6', o.ipv6), def = check('Сервер по умолчанию (отвечает на неизвестные домены и IP)', o.default_server);
  const canon = check('Алиасы перенаправлять на основной домен (301)', o.canonical_host);
  const maint = check('Режим обслуживания (посетители получают 503)', o.maintenance), maintAllow = area(o.maintenance_allow, '192.168.1.10 — кому сайт доступен как обычно');
  const hsts = h('select', {}, [[0, 'выключен'], [300, '5 минут (проверка)'], [604800, '1 неделя'], [31536000, '1 год'], ...(o.hsts && ![300, 604800, 31536000].includes(o.hsts) ? [[o.hsts, o.hsts + ' с']] : [])].map(([v, l]) => h('option', { value: v, selected: v === (o.hsts || 0) }, l)));
  const hstsSub = check('HSTS и для поддоменов', o.hsts_subdomains);
  const tryf = h('select', {}, [['', 'обычный (с PHP — фронт-контроллер)'], ['static', 'статика: нет файла — 404'], ['spa', 'SPA: всё на /index.html'], ['front', 'фронт-контроллер: всё на /index.php']].map(([v, l]) => h('option', { value: v, selected: v === (o.try_files || '') }, l)));
  const index = h('input', { value: (o.index || []).join(' '), placeholder: 'index.php index.html index.htm' });
  const autoindex = check('Показывать список файлов в каталогах без индекса', o.autoindex);
  const p404 = h('input', { value: o.page_404 || '', placeholder: '/404.html' }), p50 = h('input', { value: o.page_50x || '', placeholder: '/50x.html' });
  const allow = area(o.allow, 'пусто — доступ всем\n10.0.0.0/8'), deny = area(o.deny, '203.0.113.5');
  const users = JSON.parse(JSON.stringify(o.auth_users || [])), uBox = h('div');
  const drawU = () => uBox.replaceChildren(...users.map((u, i) => h('div', { class: 'row gap-b auth-user' },
    h('input', { value: u.name, class: 'w-m', placeholder: 'имя', autocomplete: 'off', oninput: e => u.name = e.target.value.trim() }),
    h('input', { type: 'password', class: 'grow', autocomplete: 'new-password', placeholder: u.saved === false ? 'пароль (от 8 символов)' : 'пусто — не менять', oninput: e => u.password = e.target.value }),
    h('button', { class: 'sm danger', onclick: () => { users.splice(i, 1); drawU(); } }, '✕'))));
  drawU();
  const rate = num(o.rate_limit, 'без лимита'), burst = num(o.rate_burst, 'вдвое больше лимита'), conn = num(o.conn_limit, 'без лимита');
  const sec = check('Защитные заголовки (nosniff, X-Frame-Options, Referrer-Policy)', o.security_headers);
  const headers = JSON.parse(JSON.stringify(o.headers || [])), hBox = h('div');
  const drawH = () => hBox.replaceChildren(...headers.map((x, i) => h('div', { class: 'row gap-b' },
    h('input', { value: x.name, class: 'w-m', placeholder: 'X-Name', oninput: e => x.name = e.target.value }),
    h('input', { value: x.value, class: 'grow', placeholder: 'значение', oninput: e => x.value = e.target.value }),
    h('button', { class: 'sm danger', onclick: () => { headers.splice(i, 1); drawH(); } }, '✕'))));
  drawH();
  const cors = area(o.cors_origins, 'https://app.example.com или *');
  const logFmt = h('select', {}, [['', 'обычный (combined)'], ['json', 'JSON'], ['off', 'не вести'], ...((o.access_log || '').startsWith('format:') ? [[o.access_log, 'свой: ' + o.access_log.slice(7)]] : [])].map(([v, l]) => h('option', { value: v, selected: v === (o.access_log || '') }, l)));
  const logBuf = check('Писать журнал порциями (меньше нагрузки на диск)', o.log_buffer);
  const p = o.php_pool || {};
  const own = check('Отдельный пул PHP-FPM для этого домена', p.enabled), errs = check('Показывать ошибки PHP посетителям', p.display_errors);
  const children = num(p.max_children, '5'), memory = h('input', { value: p.memory_limit || '', placeholder: 'как в php.ini, например 256M' }),
    exec = num(p.max_execution, 'как в php.ini'), upload = h('input', { value: p.upload_max || '', placeholder: 'как в php.ini, например 64M' });
  const fc = o.fcgi_cache || {};
  const zoneSel = h('select', { 'aria-label': 'Кэш PHP' }, h('option', { value: '' }, 'выключен'), fc.zone ? h('option', { value: fc.zone, selected: true }, fc.zone) : null);
  const zoneValid = h('input', { value: fc.valid || '', placeholder: '10m' });
  const skipCookies = area(fc.skip_cookies, 'wordpress_logged_in\nPHPSESSID'), skipPaths = area(fc.skip_paths, '/admin\n/cart');
  const logSel = () => logFmt;
  api('GET', '/nginx/global').then(r => {
    for (const c of r.config.caches || []) if (c.kind === 'fastcgi' && c.name !== fc.zone) zoneSel.append(h('option', { value: c.name }, c.name));
    for (const f of r.config.log_formats || []) if (o.access_log !== 'format:' + f.name) logSel().append(h('option', { value: 'format:' + f.name }, 'свой: ' + f.name));
  }).catch(() => { });
  const tls13 = check('Только TLS 1.3 (старые клиенты не подключатся)', o.tls13_only), http3 = check('HTTP/3 (нужна сборка nginx с модулем http_v3 и открытый UDP-порт 443)', o.http3);
  const clientCA = h('select', { 'aria-label': 'Вход по сертификату' }, h('option', { value: '' }, 'не требуется'), o.client_ca ? h('option', { value: o.client_ca, selected: true }, 'CA ' + o.client_ca) : null);
  api('GET', '/pki').then(d => { for (const c of d.cas) { const old = [...clientCA.options].find(x => x.value === c.id); if (old) old.textContent = c.name; else clientCA.append(h('option', { value: c.id }, c.name)); } }).catch(() => { });
  const clientOpt = check('Сертификат необязателен (проверять в своих директивах через $ssl_client_verify)', o.client_optional);
  const noLinks = check('Не следовать по символическим ссылкам на чужие файлы', o.no_symlinks);
  const methodBoxes = ['GET', 'HEAD', 'POST', 'PUT', 'PATCH', 'DELETE', 'OPTIONS'].map(m => [m, check(m, (o.methods || []).includes(m))]);
  const hot = check('Не отдавать картинки и видео чужим сайтам (хотлинки)', o.hotlink_protect), hotAllow = area(o.hotlink_allow, '*.example.org — кому всё же можно');
  const csp = h('input', { value: o.csp || '', placeholder: "default-src 'self'; img-src 'self' data:", 'aria-label': 'Content-Security-Policy' });
  const cspRO = check('Только сообщать о нарушениях (Report-Only), ничего не блокировать', o.csp_report_only);
  const rules = JSON.parse(JSON.stringify(o.static_rules || [])), ruleBox = h('div');
  const drawRules = () => ruleBox.replaceChildren(...rules.map((x, i) => h('div', { class: 'row gap-b' },
    h('input', { value: x.ext, class: 'grow', placeholder: 'jpg png webp', 'aria-label': 'Расширения', oninput: e => x.ext = e.target.value }),
    h('input', { value: x.expires, class: 'w-s', placeholder: '30d', 'aria-label': 'Срок', oninput: e => x.expires = e.target.value.trim() }),
    h('button', { class: 'sm danger', onclick: () => { rules.splice(i, 1); drawRules(); } }, '✕'))));
  drawRules();
  const fcgiTime = num(o.fcgi_timeout, '60'), bigBuf = check('Большие буферы ответов PHP (при «upstream sent too big header»)', o.fcgi_big_buffers);
  const poolBox = h('div', {}, field('Процессов PHP не больше', children), field('Память на запрос', memory), field('Время выполнения, с', exec), field('Размер загружаемого файла', upload), errs.el);
  const syncPool = () => { poolBox.style.display = own.get() ? '' : 'none'; };
  own.input.addEventListener('change', syncPool); syncPool();
  return {
    php: h('div', {}, h('p', { class: 'muted small' }, 'По умолчанию все сайты одной версии PHP используют общий пул. Отдельный пул даёт сайту свои лимиты, свой каталог сессий и запрещает скриптам читать чужие сайты (open_basedir). Процессы запускаются только при запросах и работают от того же пользователя веб-сервера.'), own.el, poolBox,
      h('h3', {}, 'Кэш ответов PHP'), h('p', { class: 'muted small' }, 'Зоны кэша создаются в «Веб-сервер → Upstream, кэш, зоны». POST-запросы и запросы с Authorization не кэшируются никогда.'), field('Зона', zoneSel), field('Хранить', zoneValid), field('Не кэшировать при cookie', skipCookies), field('Не кэшировать пути', skipPaths),
      h('h3', {}, 'Долгие запросы и большие ответы'), field('Сколько ждать ответа PHP, с', fcgiTime), bigBuf.el),
    main: h('div', {}, ipv6.el, def.el, canon.el, maint.el, field('Адреса без режима обслуживания', maintAllow), field('Журнал запросов', logFmt), logBuf.el),
    secure: h('div', {}, field('HSTS', hsts, 'Браузер запомнит, что сайт доступен только по HTTPS, на весь срок. Отменить это на стороне посетителя нельзя.'), hstsSub.el, tls13.el, http3.el,
      h('h3', {}, 'Вход по клиентскому сертификату (mTLS)'), field('Пускать только с сертификатом от', clientCA, 'Сертификаты посетителей выпускаются в разделе «SSL». Нужны сертификат сайта и перенаправление на HTTPS.'), clientOpt.el),
    files: h('div', {}, field('Обработка адресов (try_files)', tryf), field('Индексные файлы', index), autoindex.el,
      h('h3', {}, 'Кэш в браузере по типам файлов'), h('p', { class: 'muted small' }, 'Свои сроки для отдельных расширений; остальная статика следует галочке «Кэшировать статику».'), ruleBox, h('button', { class: 'sm gap-b', onclick: () => { rules.push({ ext: '', expires: '30d' }); drawRules(); } }, '+ правило кэша'), noLinks.el, field('Страница 404', p404, 'Путь внутри сайта'), field('Страница ошибок 500/502/504', p50)),
    access: h('div', {}, field('Разрешить только этим адресам', allow), field('Запретить адресам', deny),
      h('h3', {}, 'Вход по паролю (Basic Auth)'), uBox, h('button', { class: 'sm', onclick: () => { users.push({ name: '', saved: false }); drawU(); } }, '+ пользователь'),
      h('h3', {}, 'Разрешённые методы'), h('p', { class: 'muted small' }, 'Ничего не отмечено — разрешены все.'), h('div', { class: 'row' }, methodBoxes.map(x => x[1].el)),
      h('h3', {}, 'Хотлинки'), hot.el, field('Разрешённые домены', hotAllow),
      h('h3', {}, 'Лимиты с одного IP'), field('Запросов в секунду', rate), field('Всплеск запросов', burst), field('Одновременных соединений', conn)),
    headers: h('div', {}, sec.el, h('h3', {}, 'Свои заголовки'), hBox, h('button', { class: 'sm', onclick: () => { headers.push({ name: '', value: '' }); drawH(); } }, '+ заголовок'), field('CORS: каким сайтам разрешены запросы', cors), h('h3', {}, 'Content-Security-Policy'), field('Политика', csp), cspRO.el),
    values: () => ({ access_log: logFmt.value, log_buffer: logBuf.get(), ipv6: ipv6.get(), default_server: def.get(), canonical_host: canon.get(), maintenance: maint.get(), maintenance_allow: lines(maintAllow),
      hsts: +hsts.value, hsts_subdomains: hstsSub.get(), try_files: tryf.value, index: lines(index), autoindex: autoindex.get(), page_404: p404.value.trim(), page_50x: p50.value.trim(),
      allow: lines(allow), deny: lines(deny), auth_users: users.map(u => ({ name: u.name, password: u.password || '' })), rate_limit: +rate.value || 0, rate_burst: +burst.value || 0, conn_limit: +conn.value || 0,
      security_headers: sec.get(), headers, cors_origins: lines(cors),
      tls13_only: tls13.get(), http3: http3.get(), client_ca: clientCA.value, client_optional: clientOpt.get(), no_symlinks: noLinks.get(),
      methods: methodBoxes.filter(x => x[1].get()).map(x => x[0]), hotlink_protect: hot.get(), hotlink_allow: lines(hotAllow), csp: csp.value.trim(), csp_report_only: cspRO.get(),
      static_rules: rules.filter(x => x.ext.trim()), fcgi_timeout: +fcgiTime.value || 0, fcgi_big_buffers: bigBuf.get(),
      fcgi_cache: { zone: zoneSel.value, valid: zoneValid.value.trim(), skip_cookies: lines(skipCookies), skip_paths: lines(skipPaths) },
      php_pool: { enabled: own.get(), max_children: +children.value || 0, memory_limit: memory.value.trim(), max_execution: +exec.value || 0, upload_max: upload.value.trim(), display_errors: errs.get() } }),
  };
}

function proxyRule(p, remove) {
  p.headers = p.headers || [];
  const num = (k, ph) => h('input', { type: 'number', min: 0, value: p[k] || '', placeholder: ph, oninput: e => p[k] = +e.target.value || 0 });
  const flag = (k, label) => h('label', { class: 'c' }, h('input', { type: 'checkbox', checked: p[k], onchange: e => p[k] = e.target.checked }), label);
  const out = h('span', { class: 'small' });
  const ping = guard(async () => {
    out.textContent = 'проверяю…'; out.className = 'small muted';
    const lines = [];
    for (const u of p.upstreams || []) { const r = await api('POST', '/nginx/upstream-check', { upstream: u }); lines.push(h('div', { class: r.ok ? 'ok-text' : 'warn' }, u.split(' ')[0] + ': ' + r.message)); }
    out.className = 'small'; out.replaceChildren(...lines);
  });
  const hBox = h('div');
  const drawH = () => hBox.replaceChildren(...p.headers.map((x, i) => h('div', { class: 'row gap-b' },
    h('input', { value: x.name, class: 'w-m', placeholder: 'Заголовок', oninput: e => x.name = e.target.value }),
    h('input', { value: x.value, class: 'grow', placeholder: 'значение, можно $remote_addr', oninput: e => x.value = e.target.value }),
    h('button', { class: 'sm danger', onclick: () => { p.headers.splice(i, 1); drawH(); } }, '✕'))));
  drawH();
  return h('div', { class: 'sub proxy-rule' },
    h('div', { class: 'row' }, h('input', { value: p.path, class: 'w-s', placeholder: '/', 'aria-label': 'Путь', oninput: e => p.path = e.target.value }),
      h('input', { value: (p.upstreams || []).join(', '), class: 'grow', placeholder: 'http://127.0.0.1:3000', 'aria-label': 'Upstream', oninput: e => p.upstreams = e.target.value.split(',').map(x => x.trim()).filter(Boolean) }),
      h('button', { class: 'sm danger', title: 'Убрать правило', onclick: remove }, '✕')),
    h('div', { class: 'row' }, flag('websocket', 'WebSocket'),
      h('select', { class: 'w-m', 'aria-label': 'Балансировка', onchange: e => p.balance = e.target.value }, ['round_robin', 'least_conn', 'ip_hash'].map(b => h('option', { value: b, selected: b === (p.balance || 'round_robin') }, b))),
      h('button', { class: 'sm', onclick: ping }, 'Проверить upstream')), out,
    h('details', { class: 'section' }, h('summary', {}, 'Дополнительно'),
      flag('strip_prefix', 'Убирать путь правила из адреса (/api/x → /x)'), flag('no_buffering', 'Без буферизации (SSE, потоковые ответы)'), flag('verify_tls', 'Проверять сертификат upstream (https)'),
      h('div', { class: 'grid' }, field('Соединение, с', num('connect_timeout', '60')), field('Чтение, с', num('read_timeout', '60')), field('Отправка, с', num('send_timeout', '60')), field('Keepalive-соединений', num('keepalive', 'выключено')),
        h('label', { class: 'c' }, h('input', { type: 'checkbox', checked: p.retry, onchange: e => p.retry = e.target.checked }), 'При 502–504 пробовать следующий сервер'),
        field('Зона кэша (proxy)', h('input', { value: p.cache_zone || '', placeholder: 'без кэша', oninput: e => p.cache_zone = e.target.value.trim() })), field('Хранить в кэше', h('input', { value: p.cache_valid || '', placeholder: '10m', oninput: e => p.cache_valid = e.target.value.trim() }))),
      h('h3', {}, 'Заголовки к upstream'), h('p', { class: 'muted small' }, 'Host, X-Real-IP и X-Forwarded-* передаются сами; заголовок с тем же именем заменяет стандартный.'), hBox,
      h('button', { class: 'sm', onclick: () => { p.headers.push({ name: '', value: '' }); drawH(); } }, '+ заголовок')));
}

// Редактор location. Порядок имеет значение только для регулярных выражений.
function locationEditor(list) {
  const box = h('div');
  const text = (l, k, ph, cls) => h('input', { value: l[k] || '', class: cls || 'grow', placeholder: ph, autocapitalize: 'none', spellcheck: false, oninput: e => l[k] = e.target.value });
  const pick = (l, k, options, onpick, label) => h('select', { 'aria-label': label, class: 'w-m', onchange: e => { l[k] = typeof options[0][0] === 'number' ? +e.target.value : e.target.value; if (onpick) onpick(); } }, options.map(([v, t]) => h('option', { value: v, selected: v === (l[k] ?? options[0][0]) }, t)));
  const fields = l => {
    if (l.action === 'files') return [text(l, 'alias', 'свой каталог (пусто — внутри корня сайта)'),
      h('div', { class: 'row' }, pick(l, 'try_files', [['', 'нет файла — 404'], ['spa', 'SPA']], null, 'try_files'), text(l, 'expires', 'кэш: 30d', 'w-s'),
        h('label', { class: 'c' }, h('input', { type: 'checkbox', checked: l.autoindex, onchange: e => l.autoindex = e.target.checked }), 'список файлов')),
      h('p', { class: 'muted small' }, 'PHP здесь не выполняется и не отдаётся исходником. Свой каталог требует типа ^~ и пути с / на конце.')];
    if (l.action === 'redirect') { l.code = [301, 302, 307, 308].includes(l.code) ? l.code : 301; return [h('div', { class: 'row' }, text(l, 'target', 'https://… или /new'), pick(l, 'code', [[301, '301'], [302, '302'], [307, '307'], [308, '308']], null, 'Код'))]; }
    if (l.action === 'status') { l.code = [200, 204, 403, 404, 410, 444, 503].includes(l.code) ? l.code : 404; return [pick(l, 'code', [200, 204, 403, 404, 410, 444, 503].map(c => [c, String(c)]), null, 'Код ответа')]; }
    return [];
  };
  const draw = () => box.replaceChildren(...list.map((l, i) => {
    const extra = h('textarea', { class: 'code tiny', spellcheck: 'false', placeholder: 'свои директивы этого location', oninput: e => l.extra = e.target.value });
    extra.value = l.extra || '';
    const move = d => () => { list.splice(i + d, 0, list.splice(i, 1)[0]); draw(); };
    return h('div', { class: 'sub location' },
      h('div', { class: 'row' }, pick(l, 'match', [['', 'префикс'], ['=', '= точно'], ['^~', '^~ префикс без regex'], ['~', '~ regex'], ['~*', '~* без регистра']], null, 'Тип'), text(l, 'path', '/path/'),
        h('button', { class: 'sm', title: 'Выше', disabled: i === 0, onclick: move(-1) }, '↑'), h('button', { class: 'sm', title: 'Ниже', disabled: i === list.length - 1, onclick: move(1) }, '↓'),
        h('button', { class: 'sm danger', title: 'Убрать маршрут', onclick: () => { list.splice(i, 1); draw(); } }, '✕')),
      pick(l, 'action', [['files', 'отдавать файлы'], ['redirect', 'перенаправить'], ['status', 'ответить кодом'], ['deny', 'запретить'], ['custom', 'только свои директивы']], draw, 'Действие'),
      fields(l), extra);
  }));
  draw();
  return h('div', {}, h('p', { class: 'muted small' }, 'nginx выбирает: точное совпадение, затем самый длинный префикс; если он не ^~, побеждает первое подходящее regex. Для запретов и перенаправлений «префикс» записывается как ^~, чтобы их нельзя было обойти.'),
    box, h('button', { class: 'sm', onclick: () => { list.push({ match: '', path: '', action: 'files' }); draw(); } }, '+ маршрут'));
}

// «Какой location сработает для адреса» — по конфигу, который получится из формы.
function urlTester(getConfig, initial) {
  const input = h('input', { class: 'grow', value: initial, 'aria-label': 'Адрес для проверки', autocapitalize: 'none', spellcheck: false }), out = h('div');
  const run = guard(async () => {
    out.replaceChildren(h('p', { class: 'muted small' }, 'Считаю…'));
    try {
      const r = await api('POST', '/nginx/simulate', { config: await getConfig(), url: input.value });
      out.replaceChildren(h('div', { class: 'sub sim' }, h('div', { class: 'mono small' }, r.server || '—'), h('h3', { class: 'mono' }, r.location || 'location не выбран'),
        r.directives.length ? h('pre', { class: 'log' }, r.directives.join('\n')) : null, r.notes.map(n => h('p', { class: 'warn small' }, n))));
    } catch (e) { out.replaceChildren(h('pre', { class: 'log errbox' }, e.message)); }
  });
  input.addEventListener('keydown', e => { if (e.key === 'Enter') run(); });
  return h('div', { class: 'gap-t url-tester' }, h('div', { class: 'row' }, input, h('button', { class: 'sm', onclick: run }, 'Проверить URL')), out);
}

// «/old /new 301» по строке на редирект.
function redirectImport(list, redraw) {
  const t = h('textarea', { class: 'code tiny', spellcheck: 'false', placeholder: '/old /new\n/shop https://shop.example.com 302' });
  const add = () => {
    const bad = [], add = [];
    for (const line of t.value.split('\n').map(x => x.trim()).filter(x => x && !x.startsWith('#'))) {
      const [from, to, code = '301'] = line.split(/\s+/);
      if (from?.startsWith('/') && to && [301, 302, 307, 308].includes(+code)) add.push({ from, to, code: +code });
      else bad.push(line);
    }
    list.push(...add); redraw(); t.value = bad.join('\n');
    toast('Добавлено редиректов: ' + add.length + (bad.length ? ', не разобрано строк: ' + bad.length : ''), bad.length > 0);
  };
  return h('details', { class: 'section redirect-import' }, h('summary', {}, 'Импорт списком'), t, h('button', { class: 'sm', onclick: add }, 'Добавить из списка'), h('p', { class: 'muted small' }, 'Строка: откуда куда [код]. Циклы и повторы проверяются при сохранении.'));
}

// Копия настроек для нового домена: всё, что привязано к старому, убирается.
function siteTemplate(s) {
  const { id, created, cms, enabled, raw_config, version, ...rest } = JSON.parse(JSON.stringify(s));
  const options = rest.options || {};
  delete options.default_server; delete options.auth_users; delete options.canonical_host;
  return { ...rest, domain: '', aliases: [], root: '', cert_id: '', force_https: false, options: { ...options, hsts: 0, client_ca: '' } };
}

function exportSite(s) {
  const a = h('a', { href: URL.createObjectURL(new Blob([JSON.stringify(s, null, 2)], { type: 'application/json' })), download: s.domain + '.json' });
  a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 1000);
}

function importSite(done) {
  const input = h('input', { type: 'file', accept: '.json,application/json', class: 'hidden', 'aria-label': 'Файл настроек сайта' });
  input.addEventListener('change', guard(async () => {
    let s;
    try { s = JSON.parse(await input.files[0].text()); } catch { return toast('Это не JSON-файл настроек сайта', true); }
    if (!s || typeof s.domain !== 'string') return toast('Это не JSON-файл настроек сайта', true);
    // домен из файла оставляем, привязки к серверу-источнику — нет
    siteForm({ ...siteTemplate(s), domain: s.domain, aliases: s.aliases || [] }, done);
  }));
  return h('span', {}, h('button', { onclick: () => input.click() }, 'Импорт'), input);
}

// Готовые настройки для распространённых приложений: заполняют форму, всё можно поправить.
const deny = (match, path) => ({ match, path, action: 'deny' });
const APP_TEMPLATES = {
  wordpress: { label: 'WordPress', php: true, max_body: '64m', options: { try_files: 'front', locations: [deny('=', '/xmlrpc.php'), deny('~*', '/(uploads|files)/.*[.]php$')], fcgi_cache: { skip_cookies: ['wordpress_logged_in', 'comment_author', 'woocommerce_items_in_cart'], skip_paths: ['/wp-admin', '/wp-login.php', '/cart', '/checkout'] } } },
  laravel: { label: 'Laravel', php: true, max_body: '64m', root: '/public', options: { try_files: 'front' } },
  bitrix: { label: '1С-Битрикс', php: true, max_body: '256m', options: { fcgi_timeout: 300, fcgi_big_buffers: true, index: ['index.php', 'index.html'], locations: [{ match: '', path: '/', action: 'custom', extra: 'try_files $uri $uri/ /bitrix/urlrewrite.php$is_args$args;' }, deny('^~', '/bitrix/modules'), deny('^~', '/bitrix/php_interface'), deny('~*', '^/upload/.*[.]php$')] } },
  spa: { label: 'Одностраничное приложение (SPA)', options: { try_files: 'spa' } },
};

function appTemplate(current, done) {
  const sel = h('select', { 'aria-label': 'Шаблон приложения' }, h('option', { value: '' }, 'без шаблона'), Object.entries(APP_TEMPLATES).map(([k, t]) => h('option', { value: k }, t.label)));
  sel.addEventListener('change', guard(async () => {
    const t = APP_TEMPLATES[sel.value];
    if (!t) return;
    const s = current();
    let php = s.php_version;
    if (t.php && !php) php = (await api('GET', '/php')).filter(v => v.installed).map(v => v.version).pop() || '';
    if (t.root && !s.domain.trim()) { sel.value = ''; return toast('Сначала укажите домен', true); }
    const root = t.root && !s.root ? `/var/www/${s.domain.trim()}/public_html${t.root}` : s.root;
    done({ ...s, php_version: php, root, max_body: t.max_body || s.max_body, options: { ...s.options, ...JSON.parse(JSON.stringify(t.options)) } });
  }));
  return field('Шаблон приложения', sel, 'Заполняет настройки формы. Сохраняется только после кнопки «Сохранить».');
}

async function siteForm(s, done, startTab) {
  const isNew = !s || !s.id;
  s = s || { domain: '', aliases: [], root: '', php_version: '', force_https: false, cert_id: '', proxies: [], redirects: [], cache: true, max_body: '64m' };
  let php, pki;
  try { [php, pki] = await Promise.all([api('GET', '/php'), api('GET', '/pki')]); } catch (e) { return toast(e.message, true); }
  const domain = h('input', { value: s.domain, placeholder: 'example.com', name: 'domain' });
  const aliases = h('input', { value: (s.aliases || []).join(', '), placeholder: 'www.example.com, …', name: 'aliases' });
  const root = h('input', { value: s.root, placeholder: 'пусто = /var/www/<домен>/public_html', name: 'root' });
  const phpSel = h('select', { name: 'php' }, h('option', { value: '' }, 'без PHP'), php.filter(v => v.installed || v.version === s.php_version).map(v => h('option', { value: v.version, selected: v.version === s.php_version }, 'PHP ' + v.version + (v.installed ? '' : ' (не установлен)'))));
  const certs = (pki.certs || []).filter(c => !c.revoked && c.kind !== 'client');
  const certSel = h('select', { name: 'cert' }, h('option', { value: '' }, 'без HTTPS'), certs.map(c => h('option', { value: c.serial, selected: c.serial === s.cert_id }, c.domain + ' (до ' + new Date(c.not_after).toLocaleDateString('ru-RU') + ')')));
  const force = check('Перенаправлять HTTP → HTTPS', s.force_https);
  const cache = check('Кэшировать статику (30 дней)', s.cache);
  const prot = check('Защитить входом (общие аккаунты)', s.protected);
  const protNote = h('div', { class: 'muted small indent' }, 'Посетитель увидит страницу входа. Аккаунты: Настройки → «Аккаунты сайтов».');
  api('GET', '/siteusers').then(l => { if (!l.length) protNote.textContent = '⚠ Пока нет ни одного аккаунта — после включения защиты на сайт никто не войдёт. Создайте их в Настройках → «Аккаунты сайтов».'; }).catch(() => { });
  const maxBody = h('input', { value: s.max_body || '64m', name: 'max_body' });
  const proxies = JSON.parse(JSON.stringify(s.proxies || [])), redirects = JSON.parse(JSON.stringify(s.redirects || []));
  const pBox = h('div'), rBox = h('div');
  const drawP = () => pBox.replaceChildren(...proxies.map((p, i) => proxyRule(p, () => { proxies.splice(i, 1); drawP(); })));
  const locations = JSON.parse(JSON.stringify((s.options || {}).locations || []));
  const locBox = locationEditor(locations);
  const drawR = () => rBox.replaceChildren(...redirects.map((r, i) => h('div', { class: 'row gap-b' },
    h('input', { value: r.from, class: 'w-s', placeholder: '/old', oninput: e => r.from = e.target.value }),
    h('input', { value: r.to, class: 'grow', placeholder: 'https://… или /new', oninput: e => r.to = e.target.value }),
    h('select', { class: 'w-xs', onchange: e => r.code = +e.target.value }, [301, 302, 307, 308].map(c => h('option', { value: c, selected: c === (r.code || 301) }, c))),
    h('button', { class: 'sm danger', onclick: () => { redirects.splice(i, 1); drawR(); } }, '✕'))));
  drawP(); drawR();
  const extra = h('textarea', { spellcheck: 'false', class: 'code short', placeholder: '# например:\nadd_header X-Frame-Options SAMEORIGIN;\nlocation /api/ {\n    proxy_pass http://127.0.0.1:3000;\n}' }); extra.value = s.extra || '';
  extra.addEventListener('keydown', e => { if (e.key === 'Tab' && !e.ctrlKey) { e.preventDefault(); extra.setRangeText('    ', extra.selectionStart, extra.selectionEnd, 'end'); } });
  const SNIPPETS = [
    ['Заголовки безопасности', 'add_header X-Frame-Options SAMEORIGIN always;\nadd_header X-Content-Type-Options nosniff always;\nadd_header Referrer-Policy strict-origin-when-cross-origin always;'],
    ['CORS для всех', 'add_header Access-Control-Allow-Origin * always;\nadd_header Access-Control-Allow-Methods "GET, POST, OPTIONS" always;'],
    ['Сжатие gzip', 'gzip on;\ngzip_types text/plain text/css application/json application/javascript text/xml application/xml image/svg+xml;'],
    ['Доступ только из локальной сети', 'allow 10.0.0.0/8;\nallow 192.168.0.0/16;\nallow 127.0.0.1;\ndeny all;'],
    ['Таймауты для долгих запросов', 'proxy_read_timeout 300s;\nfastcgi_read_timeout 300s;\nsend_timeout 300s;'],
  ];
  const opt = siteOptions(s.options || {});
  const panes = {
    php: opt.php, files: opt.files, access: opt.access, headers: opt.headers,
    nginx: h('div', {}, h('p', { class: 'muted small' }, 'Директивы вставляются в server-блок сайта (и в HTTP-, и в HTTPS-вариант), остальные настройки сохраняются. Перед применением выполняется nginx -t; при ошибке ничего не меняется.'),
      h('div', { class: 'row gap-b' }, SNIPPETS.map(([l, t]) => h('button', { class: 'sm', title: 'Добавить в конец', onclick: () => { extra.value = (extra.value.trim() ? extra.value.replace(/\s*$/, '\n\n') : '') + t + '\n'; extra.focus(); } }, '+ ' + l))),
      extra, h('div', { class: 'row gap-t' }, h('button', { class: 'sm', onclick: () => { if (s.id) siteConfig(s, done); else toast('Сначала сохраните сайт', true); }, title: 'Полный конфиг файлом' }, 'Открыть полный конфиг…'))),
    main: h('div', {}, isNew ? appTemplate(() => collect(), next => reopen(next)) : null, field('Домен', domain), field('Алиасы', aliases), field('Корневая директория', root),
      field('Версия PHP', phpSel, 'Показаны установленные версии. Другие — в разделе «PHP».'), field('Максимальный размер запроса', maxBody), cache.el, opt.main),
    secure: h('div', {}, field('Сертификат', certSel, 'Выпускаются в разделе «SSL».'), force.el, opt.secure, prot.el, protNote),
    routes: h('div', {}, h('h3', {}, 'Reverse proxy'), h('p', { class: 'muted small' }, 'Несколько адресов через запятую — балансировка. После адреса можно указать параметры: http://10.0.0.1:80 weight=3, http://10.0.0.2:80 backup.'), pBox, h('button', { class: 'sm', onclick: () => { proxies.push({ path: '/', upstreams: [], websocket: false, balance: 'round_robin' }); drawP(); } }, '+ правило прокси'),
      h('h3', {}, 'Редиректы'), rBox, h('button', { class: 'sm', onclick: () => { redirects.push({ from: '', to: '', code: 301 }); drawR(); } }, '+ редирект'), redirectImport(redirects, () => drawR()), h('h3', {}, 'Маршруты (location)'), locBox),
  };
  const tabs = h('div'), body = h('div', { class: 'tab-body' });
  const show = k => {
    tabs.replaceChildren(segmented([['main', 'Основное'], ['secure', 'HTTPS'], ['php', 'PHP'], ['files', 'Файлы'], ['access', 'Доступ'], ['headers', 'Заголовки'], ['routes', 'Маршруты', proxies.length + redirects.length + locations.length], ['nginx', 'Nginx', extra.value.trim() ? '•' : '']], k, show));
    body.replaceChildren(panes[k]);
  };
  show(startTab || 'main');
  const collect = () => ({ ...s, domain: domain.value, aliases: aliases.value.split(',').map(x => x.trim()).filter(Boolean), root: root.value.trim(), php_version: phpSel.value, cert_id: certSel.value, force_https: force.get(), cache: cache.get(), protected: prot.get(), max_body: maxBody.value, proxies, redirects, extra: extra.value, options: { ...opt.values(), locations } });
  const preview = h('div');
  const checkBtn = isNew ? null : h('div', { class: 'gap-t' }, h('button', { class: 'sm', onclick: guard(async () => {
    preview.replaceChildren(h('p', { class: 'muted small' }, 'Проверяю…'));
    try {
      const r = await api('PUT', '/sites/' + s.id + '?check=1', collect());
      preview.replaceChildren(h('pre', { class: 'log ' + (r.ok ? 'okbox' : 'errbox') }, r.ok ? 'nginx -t: конфигурация корректна, ничего не сохранено' : r.error),
        r.diff.length ? diffLines(r.diff) : h('p', { class: 'muted small' }, 'Конфиг сайта не изменится.'));
    } catch (e) { preview.replaceChildren(h('pre', { class: 'log errbox' }, e.message)); }
  }) }, 'Проверить и показать изменения'), preview, urlTester(() => api('PUT', '/sites/' + s.id + '?check=1', collect()).then(r => r.config), (s.cert_id ? 'https://' : 'http://') + s.domain + '/'));
  const m = modal(isNew ? 'Новый сайт' : 'Сайт ' + s.domain, h('div', {},
    s.raw_config ? h('div', { class: 'banner' }, 'У сайта ручной конфиг nginx: настройки из этой формы не изменят его. Вернуть генерируемый можно через «Конфиг».') : null, tabs, body, checkBtn),
    [{ label: 'Отмена' }, {
      label: 'Сохранить', primary: true, onclick: async () => {
        const data = collect();
        await (isNew ? api('POST', '/sites', data) : api('PUT', '/sites/' + s.id, data));
        toast('Сайт сохранён');
        if (done) done();
        checkPending();
      }
    }], true);
  function reopen(next) { m.el.remove(); siteForm(next, done, 'main'); }
}

async function siteConfig(s, done) {
  const c = await api('GET', `/sites/${s.id}/config`);
  const put = (config, check) => api('PUT', `/sites/${s.id}/config` + (check ? '?check=1' : ''), { config });
  const ed = confEditor(c.config, { tall: true, onCheck: v => put(v, true), onSave: async v => { await put(v, false); if (done) done(); },
    extra: [h('button', { title: 'Показать конфиг, который панель сгенерирует по настройкам сайта', onclick: () => ed.set(c.generated) }, 'Подставить сгенерированный'),
      c.raw ? h('button', { class: 'danger', onclick: guard(async () => { await put('', false); toast('Возвращён генерируемый конфиг'); m.close(); if (done) done(); checkPending(); }) }, 'Сбросить ручные правки') : null] });
  const m = modal('nginx-конфиг: ' + s.domain, h('div', {},
    h('p', { class: 'muted small' }, c.raw ? 'Сейчас используется ВРУЧНУЮ изменённый конфиг: настройки из формы сайта на него не влияют.' : 'Показан сгенерированный конфиг. После сохранения он станет ручным и перестанет обновляться при изменении настроек сайта. Если нужно лишь добавить пару директив — проще «Свои директивы» в форме сайта (вкладка «Nginx»).'),
    isAdmin() ? ed.el : h('pre', { class: 'log' }, c.config)), [{ label: 'Закрыть' }], true);
}

// Разбор строки журнала доступа: обычный (combined) или JSON.
function parseLogLine(line) {
  if (line[0] === '{') { try { const j = JSON.parse(line); return { ip: j.ip || j.remote_addr, uri: j.uri || j.request_uri || (j.request || '').split(' ')[1], status: +j.status }; } catch (e) { return null; } }
  const m = /^(\S+) \S+ \S+ \[[^\]]*\] "(?:\S+ )?([^" ]*)[^"]*" (\d{3}) /.exec(line);
  return m ? { ip: m[1], uri: m[2], status: +m[3] } : null;
}

function logSummary(lines) {
  const count = { status: new Map(), uri: new Map(), ip: new Map() };
  let parsed = 0;
  for (const l of lines) {
    const e = parseLogLine(l);
    if (!e) continue;
    parsed++;
    for (const [k, v] of [['status', e.status], ['uri', (e.uri || '').split('?')[0]], ['ip', e.ip]]) if (v) count[k].set(v, (count[k].get(v) || 0) + 1);
  }
  const top = (title, map) => h('div', {}, h('h3', {}, title), h('table', { class: 'kv' }, h('tbody', {}, [...map].sort((a, b) => b[1] - a[1]).slice(0, 10).map(([k, n]) => h('tr', {}, h('td', { class: 'mono wrap' }, String(k)), h('td', {}, String(n)))))));
  return parsed ? h('div', {}, h('p', { class: 'muted small' }, `Разобрано строк: ${parsed}`), h('div', { class: 'grid' }, top('Коды ответа', count.status), top('Адреса страниц', count.uri), top('Посетители (IP)', count.ip)))
    : h('p', { class: 'muted' }, 'Нет строк в обычном или JSON-формате.');
}

async function siteLogs(s) {
  let kind = 'access', view = 'lines', lines = [], timer;
  const pre = h('pre', { class: 'log' }), sum = h('div'), tabs = h('div'), views = h('div');
  const filter = h('input', { type: 'search', class: 'filter', placeholder: 'Фильтр: часть строки, например 404 или /api', 'aria-label': 'Фильтр журнала' });
  const auto = check('Обновлять каждые 3 с', false);
  const draw = () => {
    const q = filter.value.toLowerCase(), list = q ? lines.filter(l => l.toLowerCase().includes(q)) : lines;
    pre.style.display = view === 'lines' ? '' : 'none';
    sum.replaceChildren(view === 'lines' ? '' : logSummary(list));
    if (view !== 'lines') return;
    const bottom = pre.scrollHeight - pre.scrollTop - pre.clientHeight < 40;
    pre.textContent = list.slice(-500).join('\n') || '(пусто)';
    if (bottom) pre.scrollTop = pre.scrollHeight;
  };
  const refresh = guard(async () => { const r = await api('GET', `/sites/${s.id}/logs?kind=${kind}&n=5000`); lines = r.log ? r.log.split('\n') : []; draw(); });
  const pick = k => { kind = k; if (k === 'error') pickView('lines'); tabs.replaceChildren(segmented([['access', 'access.log'], ['error', 'error.log']], k, pick)); refresh().then(() => { pre.scrollTop = pre.scrollHeight; }); };
  const pickView = v => { view = v; views.replaceChildren(segmented([['lines', 'Строки'], ['top', 'Сводка']], v, pickView)); draw(); };
  filter.addEventListener('input', draw);
  auto.input.addEventListener('change', () => { clearInterval(timer); if (auto.get()) timer = setInterval(() => { if (!pre.isConnected) return clearInterval(timer); if (!document.hidden) refresh(); }, 3000); });
  modal('Логи: ' + s.domain, h('div', {}, h('div', { class: 'row sp gap-b' }, tabs, views, h('button', { class: 'sm', onclick: refresh }, 'Обновить')), filter, auto.el, sum, pre), [{ label: 'Закрыть' }], true);
  pickView('lines');
  pick('access');
}

// ---------- CMS ----------
async function pageCMS(main) {
  const [cat, php] = await Promise.all([api('GET', '/cms'), api('GET', '/php')]);
  main.append(pageHead('Установить CMS', 'Создаётся база и пользователь, скачивается архив, настраиваются права и виртуальный хост.'),
    h('div', { class: 'grid' }, cat.map(a => h('div', { class: 'card cms' }, h('h2', {}, a.name), h('div', { class: 'muted' }, a.description),
      h('div', {}, a.auto_config ? badge('конфиг создаётся сам', 'ok') : badge('через мастер CMS')),
      isAdmin() ? h('button', { class: 'primary', onclick: () => install(a) }, 'Установить') : null))));
  function install(a) {
    const installed = php.filter(v => v.installed);
    const domain = h('input', { placeholder: 'example.com' }), aliases = h('input', { placeholder: 'www.example.com' });
    const phpSel = h('select', {}, installed.length ? installed.slice().reverse().map(v => h('option', { value: v.version }, 'PHP ' + v.version)) : h('option', { value: '' }, 'сначала установите PHP'));
    const eng = h('select', {}, h('option', { value: 'mysql' }, 'MySQL / MariaDB'), h('option', { value: 'postgres' }, 'PostgreSQL'));
    modal('Установка ' + a.name, h('div', {}, field('Домен', domain), field('Алиасы (через запятую)', aliases), field('Версия PHP', phpSel), a.id === 'laravel' ? null : field('СУБД', eng)),
      [{ label: 'Отмена' }, {
        label: 'Установить', primary: true, onclick: async () => {
          const r = await api('POST', '/cms/install', { cms: a.id, domain: domain.value, aliases: aliases.value.split(',').map(x => x.trim()).filter(Boolean), php_version: phpSel.value, db_engine: eng.value });
          jobModal(r.job, 'Установка ' + a.name);
        }
      }]);
  }
}

// ---------- PHP ----------
function moduleState(m) {
  if (!m.installed) return badge('не установлен');
  if (!m.extensions.length) return badge('установлен', 'ok');
  if (m.loaded) return badge('загружен', 'ok');
  if (m.enabled) return badge('не загружается', 'err', 'Включён, но PHP-FPM его не загружает — смотрите journalctl');
  return badge('выключен', 'warn');
}

async function pagePHP(main, sub) {
  const versions = await api('GET', '/php');
  const ver = (versions.find(v => v.version === sub) || [...versions].reverse().find(v => v.installed) || versions[versions.length - 1]).version;
  const cur = versions.find(v => v.version === ver);
  const body = h('div');
  main.append(pageHead('PHP', 'Версии, модули и настройки PHP-FPM'),
    revealTab(h('div', { class: 'seg versions' }, versions.map(v => h('button', { class: v.version === ver ? 'on' : '', 'data-key': v.version, onclick: () => goTo('php/' + v.version) }, h('span', { class: 'dot' + (v.installed ? ' ok' : '') }), v.version))), '.on'), body);
  if (!cur.installed) {
    body.append(empty('code', 'PHP ' + ver + ' не установлен', 'Будут установлены php' + ver + '-fpm, cli и common. Модули можно добавить после этого.',
      isAdmin() ? h('button', { class: 'primary', onclick: guard(async () => { const r = await api('POST', `/php/${ver}/install`); jobModal(r.job, 'Установка PHP ' + ver, () => renderShell()); }) }, 'Установить PHP ' + ver) : null));
    return;
  }
  let tab = 'modules', filter = 'all', mods = [];
  const tabs = h('div', { class: 'row sp' }), pane = h('div');
  const search = h('input', { type: 'search', class: 'filter', placeholder: 'Найти модуль…', 'aria-label': 'Найти модуль' });
  const chips = h('div'), list = h('div');
  const run = (m, a) => guard(async () => { const r = await api('POST', `/php/${ver}/modules/${m.name}/${a}`); jobModal(r.job, `PHP ${ver}: ${{ install: 'установка', remove: 'удаление', enable: 'включение', disable: 'выключение' }[a]} ${m.name}`, () => loadMods()); });
  const upgrade = guard(async () => { const r = await api('POST', `/php/${ver}/upgrade`); jobModal(r.job, 'Обновление пакетов PHP ' + ver, () => loadMods()); });
  const drawTabs = () => {
    const n = mods.filter(m => m.upgradable).length;
    tabs.replaceChildren(segmented([['modules', 'Модули'], ['ini', 'Настройки php.ini']], tab, k => { tab = k; drawTabs(); drawPane(); }),
      isAdmin() ? h('button', { class: n ? 'primary' : '', onclick: upgrade }, n ? `Обновить пакеты (${n})` : 'Проверить и обновить пакеты') : h('span'));
  };
  const drawList = () => {
    const q = search.value.trim().toLowerCase();
    const tests = { all: () => true, installed: m => m.installed, available: m => !m.installed, updates: m => m.upgradable };
    chips.replaceChildren(segmented([['all', 'Все'], ['installed', 'Установленные', mods.filter(tests.installed).length], ['available', 'Доступные'], ['updates', 'Обновления', mods.filter(tests.updates).length]], filter, k => { filter = k; drawList(); }));
    const shown = mods.filter(m => tests[filter](m) && (m.name + ' ' + m.extensions.join(' ')).toLowerCase().includes(q))
      .sort((a, b) => (b.installed - a.installed) || a.name.localeCompare(b.name));
    list.replaceChildren(table(['Модуль', 'Состояние', ['Версия', 'hide-s'], ''], shown.map(m => h('tr', { 'data-module': m.name },
      h('td', {}, h('b', {}, m.name), m.extensions.length > 1 || (m.extensions.length === 1 && m.extensions[0] !== m.name) ? h('div', { class: 'muted small' }, m.extensions.join(', ')) : null),
      h('td', {}, moduleState(m), m.required ? h('span', { class: 'gap-l' }, badge('обязательный', '', 'От пакета зависит сам PHP-FPM: его нельзя удалить')) : null),
      h('td', { class: 'small muted mono hide-s', title: m.upgradable ? 'Доступна ' + m.candidate : '' }, (m.version || m.candidate || '').replace(/\+.*$/, '').replace(/^\d+:/, ''), m.upgradable ? h('span', { class: 'gap-l' }, badge('есть обновление', 'warn')) : null),
      isAdmin() ? actionsCell(
        !m.installed ? h('button', { class: 'sm primary', onclick: run(m, 'install') }, 'Установить') : null,
        m.installed && m.extensions.length ? h('label', { class: 'switch', title: m.enabled ? 'Выключить' : 'Включить' },
          h('input', { type: 'checkbox', checked: m.enabled, 'aria-label': 'Включить ' + m.name, onchange: e => { e.target.checked = m.enabled; run(m, m.enabled ? 'disable' : 'enable')(); } }), h('i')) : null,
        m.installed && !m.required ? h('button', { class: 'sm danger', onclick: () => confirmBox('Удалить пакет php' + ver + '-' + m.name + '?', run(m, 'remove')) }, 'Удалить') : null) : h('td'))), 'Ничего не найдено'));
  };
  const loadMods = async () => {
    try { mods = await api('GET', `/php/${ver}/modules`); } catch (e) { return toast(e.message, true); }
    drawTabs(); drawList();
  };
  const drawPane = guard(async () => {
    if (tab === 'modules') { pane.replaceChildren(h('div', { class: 'card' }, h('div', { class: 'row sp gap-b' }, chips, search), list)); drawList(); return; }
    const ini = await api('GET', `/php/${ver}/ini`), inputs = {};
    pane.replaceChildren(h('div', { class: 'card' }, h('p', { class: 'muted small' }, 'Пустое поле — значение по умолчанию. После сохранения PHP-FPM ' + ver + ' перезапустится.'),
      h('div', { class: 'grid' }, ini.keys.map(k => { inputs[k] = h('input', { value: ini.values[k] || '', placeholder: 'по умолчанию', name: k }); return field(k, inputs[k]); })),
      isAdmin() ? h('button', { class: 'primary', onclick: guard(async () => { const v = {}; for (const k of ini.keys) v[k] = inputs[k].value; await api('PUT', `/php/${ver}/ini`, { values: v }); toast('Сохранено, PHP-FPM перезапущен'); }) }, 'Сохранить и перезапустить') : null));
  });
  search.addEventListener('input', drawList);
  body.append(tabs, pane);
  list.append(h('div', { class: 'muted' }, 'Загружаю список пакетов…'));
  drawTabs(); await drawPane(); await loadMods();
}

// ---------- Базы данных ----------
async function pageDB(main, sub) {
  const st = await api('GET', '/db');
  const eng = sub === 'postgres' ? 'postgres' : 'mysql';
  const body = h('div');
  main.append(pageHead('Базы данных'), h('div', { class: 'seg versions' }, [['mysql', 'MySQL / MariaDB'], ['postgres', 'PostgreSQL']].map(([k, l]) =>
    h('button', { class: eng === k ? 'on' : '', 'data-key': k, onclick: () => goTo('db/' + k) }, h('span', { class: 'dot' + (st[k]?.installed ? ' ok' : '') }), l))), body);
  if (!st[eng]?.installed) {
    const name = eng === 'mysql' ? 'MariaDB' : 'PostgreSQL';
    body.append(empty('database', 'Сервер СУБД не установлен', 'Панель установит ' + name + ' через apt и включит автозапуск.',
      isAdmin() ? h('button', { class: 'primary', onclick: guard(async () => { const r = await api('POST', `/db/${eng}/install`); jobModal(r.job, 'Установка ' + name, () => renderShell()); }) }, 'Установить ' + name) : null));
    return;
  }
  const showCreds = (title, o) => modal(title, h('div', {}, h('p', { class: 'muted' }, 'Сохраните пароль — повторно он показан не будет.'), h('pre', { class: 'log' }, Object.entries(o).map(([k, v]) => k + ': ' + v).join('\n'))));
  let tab = 'dbs', dbs = [], users = [], backups = [];
  const tabs = h('div', { class: 'row sp' }), pane = h('div', { class: 'card' });
  const draw = () => {
    tabs.replaceChildren(segmented([['dbs', 'Базы', dbs.length], ['users', 'Пользователи', users.length], ['backups', 'Копии', backups.length]], tab, k => { tab = k; draw(); }),
      !isAdmin() ? h('span') : tab === 'users' ? h('button', { class: 'primary', onclick: createUser }, '+ Пользователь') : tab === 'dbs' ? h('button', { class: 'primary', onclick: createDB }, '+ База') : h('span'));
    if (tab === 'dbs') pane.replaceChildren(table(['База', ''], dbs.map(d => h('tr', {}, h('td', { class: 'mono' }, d), isAdmin() ? actionsCell(
      h('button', { class: 'sm', onclick: guard(async () => { const r = await api('POST', `/db/${eng}/databases/${d}/backup`); jobModal(r.job, 'Бэкап ' + d, load); }) }, 'Бэкап'),
      h('button', { class: 'sm', onclick: () => grant(d) }, 'Права'),
      h('button', { class: 'sm danger', onclick: () => confirmBox('Удалить базу ' + d + '? Данные будут потеряны.', async () => { await api('DELETE', `/db/${eng}/databases/${d}`); load(); }) }, 'Удалить')) : h('td'))), 'Баз пока нет'));
    else if (tab === 'users') pane.replaceChildren(table(['Пользователь', ''], users.map(u => h('tr', {}, h('td', { class: 'mono' }, u.name + (u.host ? '@' + u.host : '')), isAdmin() ? actionsCell(
      h('button', { class: 'sm danger', onclick: () => confirmBox('Удалить пользователя ' + u.name + '?', async () => { await api('DELETE', `/db/${eng}/users/${u.name}`); load(); }) }, 'Удалить')) : h('td'))), 'Пользователей пока нет'));
    else pane.replaceChildren(table(['Файл', 'Размер и дата', ''], backups.map(b => h('tr', {}, h('td', { class: 'mono' }, b.file), h('td', { class: 'muted' }, fmtBytes(b.size) + ' · ' + fmtDate(b.time)), actionsCell(
      h('a', { class: 'btn sm', href: '/api/dbbackups/' + b.file }, 'Скачать'),
      h('button', { class: 'sm', onclick: () => restore(b) }, 'Восстановить')))), 'Копий пока нет'));
  };
  const load = async () => {
    [dbs, users, backups] = await Promise.all([api('GET', `/db/${eng}/databases`), api('GET', `/db/${eng}/users`), isAdmin() ? api('GET', '/dbbackups') : []]);
    backups = backups.filter(b => b.file.startsWith(eng + '_'));
    draw();
  };
  function createDB() {
    const name = h('input', { placeholder: 'mydb', name: 'db' }), user = h('input', { placeholder: 'пусто — без пользователя', name: 'user' }), pass = h('input', { placeholder: 'пусто — сгенерировать', name: 'pass' });
    const coll = h('select', {}, ['utf8mb4_unicode_ci', 'utf8mb4_general_ci', 'utf8mb4_0900_ai_ci', 'utf8mb4_bin', 'utf8_general_ci', 'latin1_swedish_ci'].map(c => h('option', { value: c }, c)));
    modal('Новая база данных', h('div', {}, field('Имя', name), eng === 'mysql' ? field('Кодировка', coll) : null, field('Создать пользователя (владельца)', user), field('Пароль', pass)),
      [{ label: 'Отмена' }, { label: 'Создать', primary: true, onclick: async () => { const r = await api('POST', `/db/${eng}/databases`, { name: name.value, collation: coll.value, user: user.value, password: pass.value }); load(); if (r.user) showCreds('Данные доступа', { 'БД': r.name, 'Пользователь': r.user, 'Пароль': r.password }); } }]);
  }
  function createUser() {
    const name = h('input', { name: 'user' }), pass = h('input', { placeholder: 'пусто — сгенерировать' });
    modal('Новый пользователь', h('div', {}, field('Имя', name), field('Пароль', pass)),
      [{ label: 'Отмена' }, { label: 'Создать', primary: true, onclick: async () => { const r = await api('POST', `/db/${eng}/users`, { name: name.value, password: pass.value }); load(); showCreds('Данные доступа', { 'Пользователь': r.name, 'Пароль': r.password }); } }]);
  }
  function grant(d) {
    const sel = h('select', {}, users.map(u => h('option', { value: u.name }, u.name)));
    modal('Права на ' + d, field('Выдать ALL PRIVILEGES пользователю', sel), [{ label: 'Отмена' }, { label: 'Выдать', primary: true, onclick: async () => { await api('POST', `/db/${eng}/grant`, { db: d, user: sel.value }); toast('Права выданы'); } }]);
  }
  function restore(b) {
    const sel = h('select', {}, dbs.map(d => h('option', { value: d }, d)));
    modal('Восстановление ' + b.file, h('div', {}, h('p', { class: 'muted' }, 'Дамп будет загружен в выбранную существующую базу.'), field('База', sel)),
      [{ label: 'Отмена' }, { label: 'Восстановить', primary: true, onclick: async () => { const r = await api('POST', `/db/${eng}/databases/${sel.value}/restore`, { file: b.file }); jobModal(r.job, 'Восстановление'); } }]);
  }
  body.append(tabs, pane);
  await load();
}

// ---------- PKI ----------
async function pagePKI(main) {
  const body = h('div');
  main.append(body);
  const dl = (href, label) => h('a', { class: 'btn sm', href }, label);
  let cas = [];
  async function load() {
    const d = await api('GET', '/pki');
    cas = d.cas;
    const caName = id => id === 'external' ? 'загружен' : (d.cas.find(c => c.id === id) || { name: id }).name;
    const head = pageHead('SSL / PKI', 'Свои корневые сертификаты и сертификаты для сайтов',
      isAdmin() ? h('button', { onclick: importCA }, 'Загрузить свой CA') : null,
      isAdmin() ? h('button', { onclick: importCert }, 'Загрузить сертификат') : null,
      isAdmin() && d.cas.length ? h('button', { onclick: issueClient }, '+ Клиентский') : null,
      isAdmin() ? h('button', { onclick: createCA }, '+ Создать CA') : null,
      isAdmin() && d.cas.length ? h('button', { class: 'primary', onclick: issue }, '+ Выпустить сертификат') : null);
    const caCards = d.cas.length ?
      h('div', { class: 'grid' }, d.cas.map(c => h('div', { class: 'card', 'data-ca': c.name },
        h('div', { class: 'row sp' }, h('h2', {}, c.name), badge(c.expired ? 'истёк' : (c.imported ? 'импортирован' : 'создан панелью'), c.expired ? 'err' : '')),
        h('div', { class: 'small wrap' }, c.subject),
        h('div', { class: 'muted small' }, c.key_type + ' · до ' + new Date(c.not_after).toLocaleDateString('ru-RU')),
        h('details', { class: 'small muted' }, h('summary', {}, 'Отпечаток SHA-256'), h('div', { class: 'mono wrap' }, c.fingerprint)),
        h('div', { class: 'row gap-t' }, dl('/api/pki/cas/' + c.id + '/ca.crt', 'Скачать ca.crt'), dl('/api/pki/cas/' + c.id + '/crl', 'CRL'),
          isAdmin() ? h('button', { class: 'sm danger push', onclick: () => confirmBox('Удалить CA «' + c.name + '» вместе с его закрытым ключом? Это действие необратимо.', async () => { await api('DELETE', '/pki/cas/' + c.id); load(); }) }, 'Удалить') : null)))) :
      empty('shield', 'Корневых сертификатов пока нет', 'Создайте новый Root CA или загрузите свой, чтобы выпускать сертификаты для локальной сети.',
        isAdmin() ? h('button', { class: 'primary', onclick: createCA }, 'Создать Root CA') : null);
    const certs = h('div', { class: 'card' }, h('h2', {}, 'Выпущенные сертификаты'),
      table(['Домен', 'SAN', 'CA', 'До', 'Статус', ''], d.certs.map(c => h('tr', {},
        h('td', {}, h('b', {}, c.domain), c.kind === 'client' ? h('div', { class: 'muted small' }, 'клиентский') : null), h('td', { class: 'small muted' }, (c.sans || []).join(', ')), h('td', { class: 'small' }, caName(c.ca_id)), h('td', {}, new Date(c.not_after).toLocaleDateString('ru-RU')),
        h('td', {}, c.revoked ? badge('отозван', 'err') : certBadge(c)),
        actionsCell(dl(`/api/pki/certs/${c.serial}/download`, 'PEM'),
          c.kind === 'client' && !c.revoked && isAdmin() ? h('button', { class: 'sm', onclick: () => bundle(c) }, 'С ключом…') : null,
          c.revoked || c.ca_id === 'external' || !isAdmin() ? null : h('button', { class: 'sm', onclick: () => confirmBox('Отозвать сертификат ' + c.domain + '? Он будет снят с сайтов.', async () => { await api('POST', `/pki/certs/${c.serial}/revoke`); load(); }, 'Отозвать') }, 'Отозвать'),
          isAdmin() ? h('button', { class: 'sm danger', onclick: () => confirmBox('Удалить сертификат ' + c.domain + '?', async () => { await api('DELETE', `/pki/certs/${c.serial}`); load(); }) }, 'Удалить') : null))), 'Сертификатов нет'));
    body.replaceChildren(head, caCards, d.cas.length ? certs : '');
  }
  function importCert() {
    const cert = h('textarea', { spellcheck: 'false', placeholder: '-----BEGIN CERTIFICATE-----', class: 'short', 'aria-label': 'Сертификат' });
    const key = h('textarea', { spellcheck: 'false', placeholder: '-----BEGIN PRIVATE KEY-----', class: 'short', 'aria-label': 'Ключ' });
    const pick = target => h('input', { type: 'file', accept: '.pem,.crt,.cer,.key', onchange: async e => { const f = e.target.files[0]; if (f) target.value = await f.text(); } });
    modal('Загрузка готового сертификата', h('div', {}, h('p', { class: 'muted small' }, 'Сертификат сайта вместе с промежуточными (fullchain) и его ключ без пароля, в формате PEM. Продлевать загруженный сертификат панель не умеет — только напомнит о сроке.'),
      h('label', { class: 'f' }, h('span', {}, 'Сертификат и цепочка'), cert, pick(cert)), h('label', { class: 'f' }, h('span', {}, 'Закрытый ключ'), key, pick(key))),
      [{ label: 'Отмена' }, { label: 'Загрузить', primary: true, onclick: async () => { await api('POST', '/pki/import', { cert: cert.value, key: key.value }); load(); toast('Сертификат добавлен'); } }], true);
  }
  function issueClient() {
    const ca = h('select', {}, cas.filter(c => !c.expired).map(c => h('option', { value: c.id }, c.name)));
    const name = h('input', { placeholder: 'Иван Петров, ноутбук', name: 'owner' }), days = h('input', { value: '365', type: 'number' });
    modal('Клиентский сертификат', h('div', {}, h('p', { class: 'muted small' }, 'С ним посетитель входит на сайты, где включён mTLS для этого CA.'), field('Корневой сертификат (CA)', ca), field('Кому выдаётся', name), field('Срок, дней', days)),
      [{ label: 'Отмена' }, { label: 'Выпустить', primary: true, onclick: async () => { await api('POST', '/pki/client', { ca_id: ca.value, name: name.value, days: +days.value }); load(); toast('Выпущен. Скачайте его кнопкой «С ключом…».'); } }]);
  }
  function bundle(c) {
    const pass = h('input', { type: 'password', autocomplete: 'new-password', 'aria-label': 'Пароль файла' });
    const get = format => async () => {
      const r = await api('POST', `/pki/certs/${c.serial}/bundle`, { password: pass.value, format });
      const bytes = Uint8Array.from(atob(r.data), x => x.charCodeAt(0));
      const a = h('a', { href: URL.createObjectURL(new Blob([bytes])), download: c.serial.slice(0, 12) + (format === 'pem' ? '.pem' : '.p12') });
      a.click(); setTimeout(() => URL.revokeObjectURL(a.href), 1000);
    };
    modal('Сертификат с ключом: ' + c.domain, h('div', {}, h('p', { class: 'muted small' }, 'Этот файл даёт вход на сайт: передавайте его только владельцу. Для браузера и телефона нужен .p12 с паролем.'), field('Пароль для .p12', pass)),
      [{ label: 'Отмена' }, { label: 'PEM без пароля', onclick: get('pem') }, { label: 'Скачать .p12', primary: true, onclick: get('p12') }]);
  }
  function createCA() {
    const name = h('input', { value: 'Root CA', name: 'name' }), cn = h('input', { placeholder: 'пусто — как название' }), org = h('input', { placeholder: 'Организация' }), years = h('input', { value: '10', type: 'number' });
    modal('Создание Root CA', h('div', {}, field('Название (для списка)', name), field('Common Name', cn), field('Организация', org), field('Срок, лет', years), h('p', { class: 'muted small' }, 'Генерация RSA-4096 может занять несколько секунд.')),
      [{ label: 'Отмена' }, { label: 'Создать', primary: true, onclick: async () => { await api('POST', '/pki/cas', { name: name.value, cn: cn.value, org: org.value, years: +years.value }); load(); } }]);
  }
  function importCA() {
    const name = h('input', { placeholder: 'Например: Корпоративный CA' });
    const cert = h('textarea', { spellcheck: 'false', placeholder: '-----BEGIN CERTIFICATE-----', class: 'short' });
    const key = h('textarea', { spellcheck: 'false', placeholder: '-----BEGIN PRIVATE KEY-----', class: 'short' });
    const pick = target => h('input', { type: 'file', accept: '.pem,.crt,.cer,.key', onchange: async e => { const f = e.target.files[0]; if (f) target.value = await f.text(); } });
    modal('Загрузка своего корневого сертификата', h('div', {},
      h('p', { class: 'muted small' }, 'Нужны сертификат CA и его закрытый ключ в формате PEM (RSA, ECDSA или Ed25519; ключ без пароля). Закрытый ключ сохраняется на сервере с правами 0600 — панель подписывает им выпускаемые сертификаты.'),
      field('Название', name),
      h('label', { class: 'f' }, h('span', {}, 'Сертификат CA (PEM) — вставьте текст или выберите файл'), cert, pick(cert)),
      h('label', { class: 'f' }, h('span', {}, 'Закрытый ключ (PEM)'), key, pick(key))),
      [{ label: 'Отмена' }, { label: 'Загрузить', primary: true, onclick: async () => { await api('POST', '/pki/cas/import', { name: name.value, cert: cert.value, key: key.value }); load(); toast('Корневой сертификат добавлен'); } }], true);
  }
  function issue() {
    const ca = h('select', {}, cas.filter(c => !c.expired).map(c => h('option', { value: c.id }, c.name + ' (' + c.key_type + ')')));
    const dom = h('input', { placeholder: 'dev.local', name: 'domain' }), sans = h('input', { placeholder: 'www.dev.local, 192.168.1.10', name: 'sans' }), days = h('input', { value: '397', type: 'number' });
    modal('Выпуск сертификата', h('div', {}, field('Корневой сертификат (CA)', ca), field('Домен', dom), field('Дополнительные SAN (через запятую)', sans), field('Срок, дней (до 825; не дольше срока CA)', days)),
      [{ label: 'Отмена' }, { label: 'Выпустить', primary: true, onclick: async () => { await api('POST', '/pki/certs', { ca_id: ca.value, domain: dom.value, sans: sans.value.split(',').map(x => x.trim()).filter(Boolean), days: +days.value }); load(); toast('Выпущен. Назначьте его сайту: Сайты → Изменить → «HTTPS и доступ».'); } }]);
  }
  await load();
}

// certBadge показывает, сколько сертификату осталось.
function certBadge(c) {
  const days = Math.floor((new Date(c.not_after) - Date.now()) / 86400000);
  return days < 0 ? badge('истёк', 'err') : days <= 30 ? badge(`осталось ${days} дн.`, 'warn') : badge('действует', 'ok');
}

// ---------- Терминал ----------
function loadScript(src) { return new Promise((res, rej) => { const s = document.createElement('script'); s.src = src; s.onload = res; s.onerror = rej; document.head.append(s); }); }
function loadCSS(href) { document.head.append(h('link', { rel: 'stylesheet', href })); }

async function pageTerminal(main) {
  if (!ME.terminal_enabled) { main.append(pageHead('Терминал'), h('div', { class: 'card muted' }, 'Терминал отключён в конфигурации.')); return; }
  const box = h('div');
  main.append(pageHead('Терминал', 'Сессия root на сервере'), box);
  const pass = h('input', { type: 'password', autocomplete: 'current-password' }), totp = h('input', { inputmode: 'numeric', maxlength: 6, placeholder: 'если включена 2FA' });
  const err = h('div', { class: 'err-box', style: 'display:none' });
  const go = async () => {
    try {
      const r = await api('POST', '/terminal/token', { password: pass.value, totp: totp.value });
      pass.value = ''; startTerm(box, r.token);
    } catch (e) { err.textContent = e.message; err.style.display = 'block'; }
  };
  pass.addEventListener('keydown', e => { if (e.key === 'Enter') go(); });
  box.append(h('div', { class: 'card narrow' }, h('h2', {}, 'Подтвердите личность'), h('p', { class: 'muted small' }, 'Доступ к терминалу даёт полный контроль над сервером (root). Подтвердите пароль для открытия сессии.'), err, field('Пароль', pass), field('Код 2FA', totp), h('button', { class: 'primary', onclick: go }, 'Открыть терминал')));
}

async function startTerm(box, token) {
  const url = (location.protocol === 'https:' ? 'wss://' : 'ws://') + location.host + '/api/terminal/ws?token=' + encodeURIComponent(token);
  const status = h('span', { class: 'badge warn' }, 'подключение');
  const holder = h('div');
  box.replaceChildren(h('div', { class: 'row', style: 'margin-bottom:8px' }, status, h('button', { class: 'sm', onclick: () => renderShell() }, 'Новая сессия')), holder);
  const enc = new TextEncoder(), dec = new TextDecoder();
  const ws = new WebSocket(url); ws.binaryType = 'arraybuffer';
  cleanups.push(() => { try { ws.close(); } catch (e) { /* */ } });
  const send = s => { if (ws.readyState === 1) ws.send(enc.encode(s)); };
  const sendResize = (cols, rows) => { if (ws.readyState === 1) ws.send(JSON.stringify({ type: 'resize', cols, rows })); };
  let write, size;

  // Предпочитаем xterm.js, если положен в ui/static/vendor/
  let useX = false;
  if (ME.xterm) { try { await loadScript('/vendor/xterm.js'); loadCSS('/vendor/xterm.css'); useX = typeof window.Terminal === 'function'; } catch (e) { /* запасной эмулятор */ } }
  if (useX) {
    const term = new window.Terminal({ cursorBlink: true, fontSize: 14, theme: { background: '#0d1117' } });
    let fit = null;
    try { await loadScript('/vendor/xterm-addon-fit.js'); fit = new window.FitAddon.FitAddon(); term.loadAddon(fit); } catch (e) { /* без fit */ }
    const el = h('div', { style: 'height:62vh' }); holder.append(el); term.open(el); if (fit) fit.fit();
    term.onData(send); term.onResize(s => sendResize(s.cols, s.rows));
    write = data => term.write(data); size = () => ({ cols: term.cols, rows: term.rows });
    term.focus();
  } else {
    const t = simpleTerm(holder, send);
    write = t.write; size = t.size;
  }
  ws.onopen = () => { status.textContent = 'подключено'; status.className = 'badge ok'; const s = size(); sendResize(s.cols, s.rows); };
  ws.onmessage = ev => { if (typeof ev.data === 'string') write(ev.data); else write(new Uint8Array(ev.data)); };
  ws.onclose = () => { status.textContent = 'сессия закрыта'; status.className = 'badge err'; };
  const onResize = () => { const s = size(); sendResize(s.cols, s.rows); };
  window.addEventListener('resize', onResize); cleanups.push(() => window.removeEventListener('resize', onResize));
}

// Запасной мини-эмулятор терминала (SGR-цвета, \r \n \b, стирание, перемещение курсора).
// Полноэкранные программы (vim, htop) отображаются неточно — для них положите xterm.js в ui/static/vendor/.
function simpleTerm(holder, send) {
  const el = h('div', { class: 'term', tabindex: 0 });
  holder.append(el);
  const dec = new TextDecoder('utf-8');
  let lines = [[]], row = 0, col = 0, cls = '', esc = null, scheduled = false;
  const MAX = 3000;
  const ensure = () => { while (lines.length <= row) lines.push([]); };
  const put = ch => { ensure(); const l = lines[row]; while (l.length < col) l.push([' ', '']); l[col] = [ch, cls]; col++; };
  const newline = () => { row++; ensure(); if (lines.length > MAX) { lines.shift(); row--; } };
  const sgr = params => {
    const ps = params === '' ? [0] : params.split(';').map(Number);
    for (const p of ps) {
      if (p === 0) cls = ''; else if (p === 1) cls += ' b'; else if (p === 4) cls += ' u';
      else if ((p >= 30 && p <= 37) || (p >= 90 && p <= 97)) cls = cls.replace(/ ?c\d+/g, '') + ' c' + p;
      else if (p === 39) cls = cls.replace(/ ?c\d+/g, '');
    }
  };
  const csi = (params, fin) => {
    const n = parseInt(params, 10) || 1;
    switch (fin) {
      case 'm': sgr(params); break;
      case 'K': ensure(); if (params === '2') lines[row] = []; else if (params === '1') { for (let i = 0; i <= col; i++) if (lines[row][i]) lines[row][i] = [' ', '']; } else lines[row].length = Math.min(lines[row].length, col); break;
      case 'J': if (params === '2' || params === '3') { lines = [[]]; row = 0; col = 0; } else if (params === '' || params === '0') { ensure(); lines[row].length = Math.min(lines[row].length, col); lines.length = row + 1; } break;
      case 'H': case 'f': { const [r, c] = params.split(';').map(x => parseInt(x, 10) || 1); if (!params) { /* домой */ } row = Math.max(0, Math.min(lines.length - 1 + 100, r - 1 + (lines.length > 40 ? lines.length - 40 : 0))); col = c - 1; ensure(); break; }
      case 'A': row = Math.max(0, row - n); break;
      case 'B': row += n; ensure(); break;
      case 'C': col += n; break;
      case 'D': col = Math.max(0, col - n); break;
      case 'G': col = n - 1; break;
      case 'P': ensure(); lines[row].splice(col, n); break;
      case '@': ensure(); for (let i = 0; i < n; i++) lines[row].splice(col, 0, [' ', '']); break;
      default: break; // прочие CSI игнорируем
    }
  };
  const feed = str => {
    for (const ch of str) {
      if (esc !== null) {
        esc += ch;
        if (esc === '\x1b') continue;
        if (esc[1] === '[') { if (/[@-~]/.test(ch) && esc.length > 2) { const m = /^\x1b\[[?>]?([0-9;]*)(.)$/.exec(esc); if (m && !/[?>]/.test(esc[2])) csi(m[1], m[2]); esc = null; } }
        else if (esc[1] === ']') { if (ch === '\x07' || esc.endsWith('\x1b\\')) esc = null; }
        else esc = null;
        continue;
      }
      switch (ch) {
        case '\x1b': esc = '\x1b'; break;
        case '\r': col = 0; break;
        case '\n': newline(); break;
        case '\b': col = Math.max(0, col - 1); break;
        case '\x07': break;
        case '\t': { const n = 8 - (col % 8); for (let i = 0; i < n; i++) put(' '); break; }
        default: if (ch >= ' ') put(ch);
      }
    }
    if (!scheduled) { scheduled = true; requestAnimationFrame(render); }
  };
  const render = () => {
    scheduled = false;
    const frag = document.createDocumentFragment();
    lines.forEach((l, r) => {
      let run = '', rc = null;
      const flush = () => { if (run) { frag.append(rc ? h('span', { class: rc.trim() }, run) : document.createTextNode(run)); run = ''; } };
      const len = r === row ? Math.max(l.length, col + 1) : l.length;
      for (let i = 0; i < len; i++) {
        const cell = l[i] || [' ', ''];
        if (r === row && i === col) { flush(); frag.append(h('span', { class: 'cur' }, cell[0])); rc = null; continue; }
        if (cell[1] !== rc) { flush(); rc = cell[1]; }
        run += cell[0];
      }
      flush(); frag.append('\n');
    });
    el.replaceChildren(frag);
    el.scrollTop = el.scrollHeight;
  };
  const keymap = { Enter: '\r', Backspace: '\x7f', Tab: '\t', Escape: '\x1b', ArrowUp: '\x1b[A', ArrowDown: '\x1b[B', ArrowRight: '\x1b[C', ArrowLeft: '\x1b[D', Home: '\x1b[H', End: '\x1b[F', Delete: '\x1b[3~', PageUp: '\x1b[5~', PageDown: '\x1b[6~' };
  el.addEventListener('keydown', e => {
    if (e.metaKey) return;
    // вставка: не перехватываем, чтобы браузер прислал событие paste
    if ((e.ctrlKey && !e.altKey && e.key.toLowerCase() === 'v') || (e.shiftKey && e.key === 'Insert')) return;
    if (e.ctrlKey && e.shiftKey && e.key.toLowerCase() === 'c') { e.preventDefault(); navigator.clipboard.writeText(String(getSelection())).catch(() => { }); return; }
    let s = null;
    if (e.ctrlKey && !e.altKey && e.key.length === 1) {
      const c = e.key.toLowerCase().charCodeAt(0);
      if (c >= 97 && c <= 122) s = String.fromCharCode(c - 96);
    } else if (keymap[e.key]) s = keymap[e.key];
    else if (e.key.length === 1 && !e.ctrlKey) s = (e.altKey ? '\x1b' : '') + e.key;
    if (s !== null) { e.preventDefault(); send(s); }
  });
  el.addEventListener('paste', e => { e.preventDefault(); send(e.clipboardData.getData('text')); });
  el.focus(); render();
  return {
    write: data => feed(typeof data === 'string' ? data : dec.decode(data, { stream: true })),
    size: () => {
      const probe = h('span', { style: 'position:absolute;visibility:hidden;font:inherit' }, 'W'.repeat(20)); el.append(probe);
      const cw = probe.getBoundingClientRect().width / 20 || 8; probe.remove();
      const lh = parseFloat(getComputedStyle(el).lineHeight) || 16;
      return { cols: Math.max(20, Math.floor((el.clientWidth - 16) / cw)), rows: Math.max(5, Math.floor((el.clientHeight - 16) / lh)) };
    },
  };
}

// ---------- Веб-сервер (nginx) ----------
function diffLines(lines) {
  return h('pre', { class: 'log diff' }, (lines || []).map(l => h('div', { class: l.op === '+' ? 'add' : l.op === '-' ? 'del' : l.op === '@' ? 'skip' : '' }, (l.op === '@' ? '' : l.op + ' ') + l.text)));
}

// Форма общих настроек строится по реестру директив, который присылает сервер.
async function settingsTab(body) {
  const r = await api('GET', '/nginx/settings'), cur = r.values, inputs = {}, rows = {};
  const card = h('div', { class: 'card' }), res = h('div'), warn = h('p', { class: 'warn small' });
  const values = () => Object.fromEntries(r.fields.map(f => [f.key, inputs[f.key].value.trim()]));
  const changedKeys = () => r.fields.filter(f => inputs[f.key].value.trim() !== (cur[f.key] || '')).map(f => f.key);
  const counter = h('span', { class: 'muted small' });
  const mark = () => {
    for (const f of r.fields) {
      const v = inputs[f.key].value.trim(), dirty = v !== (cur[f.key] || ''), o = rows[f.key].querySelector('.origin');
      rows[f.key].classList.toggle('dirty', dirty);
      o.textContent = r.external[f.key] ? 'задано в ' + r.external[f.key] : dirty ? (v ? 'изменено' : 'будет убрано') : v ? 'задано в nginx.conf' : 'по умолчанию' + (f.default ? ': ' + f.default : '');
      o.className = 'origin' + (dirty ? ' new' : v || r.external[f.key] ? ' set' : '');
    }
    const n = changedKeys().length;
    counter.textContent = n ? 'Изменено настроек: ' + n : 'Изменений нет';
    const conns = +inputs.worker_connections.value || 768, limit = +inputs.worker_rlimit_nofile.value;
    warn.textContent = conns > 1024 && !limit ? 'Соединений больше 1024, а «Лимит открытых файлов» не задан: системный лимит обычно 1024.'
      : limit && limit < conns ? 'Лимит открытых файлов меньше числа соединений на процесс.' : '';
  };
  const control = f => {
    const v = cur[f.key] || '';
    if (f.options) return h('select', { name: f.key, onchange: mark }, ['', ...new Set([...f.options, ...(v ? [v] : [])])].map(o => h('option', { value: o, selected: o === v }, o === '' ? 'не задано' : o === 'on' ? 'включено' : o === 'off' ? 'выключено' : o)));
    return h('input', { name: f.key, value: v, placeholder: f.default ? 'по умолчанию: ' + f.default : 'не задано', oninput: mark, autocapitalize: 'none', spellcheck: false });
  };
  const sections = [...new Set(r.fields.map(f => f.section))].map((name, i) => {
    const grid = h('div', { class: 'grid' }, r.fields.filter(f => f.section === name).map(f => {
      inputs[f.key] = control(f);
      if (r.external[f.key]) inputs[f.key].disabled = true;
      return rows[f.key] = h('div', { class: 'setting', 'data-key': f.key }, field(f.title, inputs[f.key], f.help), h('div', { class: 'small mono muted' }, f.key, ' · ', h('span', { class: 'origin' })));
    }));
    return h('details', { class: 'section', open: i === 0 }, h('summary', {}, name), grid);
  });
  const search = h('input', { class: 'wide-filter', placeholder: 'Найти настройку: gzip, таймаут, TLS…', oninput: () => {
    const q = search.value.trim().toLowerCase();
    for (const d of sections) {
      let any = false;
      for (const el of d.querySelectorAll('.setting')) { const hit = !q || (el.textContent + ' ' + d.firstChild.textContent).toLowerCase().includes(q); el.style.display = hit ? '' : 'none'; any = any || hit; }
      d.style.display = any ? '' : 'none';
      if (q) d.open = any;
    }
  } });
  const preset = p => () => {
    let n = 0;
    for (const [k, v] of Object.entries(p.values)) if (inputs[k] && !inputs[k].disabled && inputs[k].value !== v) { inputs[k].value = v; n++; }
    mark();
    for (const d of sections) if (d.querySelector('.setting.dirty')) d.open = true;
    res.replaceChildren(h('p', { class: 'small' }, n ? `Пресет «${p.title}» заполнил ${n} полей. ${p.help} Ничего не применено: нажмите «Проверить», чтобы увидеть изменения в файле.` : 'Значения уже совпадают с пресетом.'));
  };
  const send = check => guard(async () => {
    res.replaceChildren();
    try {
      const out = await api('PUT', '/nginx/settings', { values: values(), check });
      const d = out.diff.length ? diffLines(out.diff) : h('p', { class: 'muted small' }, 'Файл не меняется.');
      if (check) { res.replaceChildren(h('pre', { class: 'log okbox' }, 'nginx -t: конфигурация корректна, файл не менялся'), d); return; }
      toast('Применено: nginx -t пройден, nginx перезагружен');
      await settingsTab(body);
      checkPending();
    } catch (e) { res.replaceChildren(h('pre', { class: 'log errbox' }, e.message)); }
  });
  card.append(h('p', { class: 'muted small' }, 'Настройки из nginx.conf. Пустое поле — директивы нет и действует значение nginx. Каждое сохранение попадает в «Историю».'),
    h('div', { class: 'chips' }, h('span', { class: 'muted small' }, 'Пресет:'), r.presets.map(p => h('button', { class: 'sm', title: p.help, onclick: preset(p) }, p.title))),
    search, ...sections, warn,
    h('div', { class: 'row actions-bar' }, counter, h('button', { onclick: send(true) }, 'Проверить'), h('button', { title: 'Отложить и применить вместе с другими правками', onclick: guard(async () => { await api('PUT', '/nginx/settings', { values: values(), draft: true }); toast('Добавлено в черновик'); draftBar(); }) }, 'В черновик'), h('button', { class: 'primary', onclick: send(false) }, 'Сохранить и применить')), res);
  body.replaceChildren(card);
  mark();
}

async function pageWebServer(main, sub) {
  const tab = ['conf', 'files', 'sites', 'history', 'objects', 'overview', 'tools'].includes(sub) ? sub : 'settings';
  const body = h('div');
  const nginxTest = guard(async () => { const r = await api('POST', '/nginx/test'); modal('nginx -t', h('pre', { class: 'log ' + (r.ok ? 'okbox' : 'errbox') }, r.output || (r.ok ? 'Конфигурация корректна' : '(пусто)'))); });
  const reload = guard(async () => { await api('POST', '/nginx/reload'); toast('nginx перезагружен'); });
  main.append(pageHead('Веб-сервер', 'Конфигурация nginx: общие настройки, файлы и отдельные домены', h('button', { onclick: nginxTest }, 'Проверить конфигурацию'), h('button', { class: 'primary', onclick: reload }, 'Перезагрузить nginx')),
    segmented([['settings', 'Основные настройки'], ['overview', 'Обзор'], ['tools', 'Инструменты'], ['objects', 'Upstream, кэш, зоны'], ['conf', 'nginx.conf'], ['files', 'conf.d и snippets'], ['sites', 'Домены'], ['history', 'История']], tab, k => goTo(k === 'settings' ? 'webserver' : 'webserver/' + k), 'versions'), body);
  const n = await api('GET', '/nginx');
  if (!n.installed) { body.append(empty('server', 'nginx не установлен', 'Установите его на странице «Мои сайты».', h('a', { class: 'btn primary', href: '#sites' }, 'К сайтам'))); return; }
  draftBar();
  if (tab === 'overview') {
    await overviewTab(body);
  } else if (tab === 'tools') {
    await toolsTab(body);
  } else if (tab === 'settings') {
    const box = h('div');
    body.append(box);
    await settingsTab(box);
  } else if (tab === 'conf') {
    const c = await api('GET', '/nginx/file?name=nginx.conf');
    const files = (await api('GET', '/nginx/files')).files, hasBak = (files.find(f => f.name === 'nginx.conf') || {}).has_backup;
    const put = (v, check) => api('PUT', '/nginx/file', { name: 'nginx.conf', content: v, check });
    const ed = confEditor(c.content, { tall: true, name: 'nginx.conf', onCheck: v => put(v, true), onSave: v => put(v, false),
      extra: hasBak ? h('button', { title: 'Загрузить в редактор версию до последнего сохранения (сам файл не меняется, пока не нажмёте «Сохранить»)', onclick: guard(async () => { ed.set((await api('GET', '/nginx/file?name=nginx.conf&backup=1')).content); toast('Загружена предыдущая версия — нажмите «Сохранить», чтобы вернуть её'); }) }, 'Вернуть предыдущую') : null });
    body.append(h('div', { class: 'card' }, h('p', { class: 'muted small' }, 'Главный файл /etc/nginx/nginx.conf. Перед применением проверяется nginx -t; при ошибке прежний файл остаётся на месте. Ctrl+S — сохранить.'), ed.el));
  } else if (tab === 'files') {
    const card = h('div', { class: 'card' });
    const load = async () => {
      const list = (await api('GET', '/nginx/files')).files.filter(f => f.group !== 'main');
      const grp = g => list.filter(f => f.group === g);
      const section = (g, title, note) => [h('h3', {}, title), h('p', { class: 'muted small' }, note), table(null, grp(g).map(f => h('tr', { 'data-file': f.name },
        h('td', { class: 'mono' }, f.name.split('/')[1]), h('td', { class: 'muted small' }, fmtBytes(f.size)),
        actionsCell(h('button', { class: 'sm primary', onclick: () => editFile(f.name) }, 'Изменить'),
          h('button', { class: 'sm danger', onclick: () => confirmBox('Удалить ' + f.name + '? Копия сохранится рядом как .gsp-bak.', async () => { await api('DELETE', '/nginx/file?name=' + encodeURIComponent(f.name)); load(); }) }, 'Удалить')))), 'Файлов нет')];
      card.replaceChildren(h('div', { class: 'row sp' }, h('h2', {}, 'Дополнительные файлы конфигурации'), h('button', { class: 'primary', onclick: createFile }, '+ Новый файл')),
        ...section('conf.d', 'conf.d', 'Подключаются автоматически (*.conf) на уровне http: подходят для общих настроек, upstream, limit_req_zone, map.'),
        ...section('snippets', 'snippets', 'Не подключаются сами — вставляйте в конфиг сайта строкой include snippets/имя;'));
    };
    const editFile = async name => {
      const c = await api('GET', '/nginx/file?name=' + encodeURIComponent(name)), put = (v, check) => api('PUT', '/nginx/file', { name, content: v, check });
      modal(name, confEditor(c.content, { tall: true, name, onCheck: v => put(v, true), onSave: async v => { await put(v, false); load(); } }).el, [{ label: 'Закрыть' }], true);
    };
    const createFile = () => {
      const g = h('select', {}, h('option', { value: 'conf.d' }, 'conf.d (подключается автоматически)'), h('option', { value: 'snippets' }, 'snippets (подключать через include)'));
      const nm = h('input', { placeholder: 'например: tuning' });
      modal('Новый файл конфигурации', h('div', {}, field('Каталог', g), field('Имя', nm, 'Для conf.d расширение .conf добавится само')),
        [{ label: 'Отмена' }, { label: 'Создать', primary: true, onclick: async () => {
          let name = nm.value.trim(); if (g.value === 'conf.d' && !name.endsWith('.conf')) name += '.conf';
          const full = g.value + '/' + name;
          await api('PUT', '/nginx/file', { name: full, content: '# ' + name + '\n', check: false }); load(); editFile(full);
        } }]);
    };
    body.append(card); await load();
  } else if (tab === 'objects') {
    const box = h('div');
    body.append(box);
    await objectsTab(box);
  } else if (tab === 'history') {
    await historyTab(body);
  } else {
    const sites = await api('GET', '/sites');
    const foreignBox = h('div');
    if (isAdmin()) foreignSites(foreignBox).catch(e => toast(e.message, true));
    body.append(h('div', { class: 'card' }, h('h2', {}, 'Конфигурация доменов'), h('p', { class: 'muted small' }, 'Каждый домен — отдельный файл. «Свои директивы» добавляют строки к сгенерированному конфигу, «Полный конфиг» — правка файла целиком.'),
      table(['Домен', 'Режим', ''], sites.map(s => h('tr', { 'data-domain': s.domain }, h('td', {}, h('b', {}, s.domain)),
        h('td', {}, s.raw_config ? badge('ручной конфиг', 'warn') : s.extra ? badge('свои директивы', 'ok') : badge('генерируется')),
        actionsCell(h('button', { class: 'sm', disabled: !!s.raw_config, title: s.raw_config ? 'У сайта ручной конфиг — правьте его целиком' : '', onclick: () => siteForm(s, () => renderShell(), 'nginx') }, 'Свои директивы'),
          h('button', { class: 'sm primary', onclick: guard(() => siteConfig(s, () => renderShell())) }, 'Полный конфиг')))), 'Сайтов пока нет')));
    body.append(foreignBox);
  }
}

async function historyTab(body) {
  const card = h('div', { class: 'card' });
  body.append(card);
  const diffView = (files, restore) => h('div', {}, files.length ? files.map(f => h('div', {}, h('div', { class: 'row sp' }, h('h3', { class: 'mono' }, f.path),
    restore ? h('button', { class: 'sm', onclick: () => confirmBox(`Вернуть только ${f.path} к версии ${restore}?`, async () => { await api('POST', `/nginx/history/${restore}/restore-file`, { path: f.path }); toast('Файл восстановлен'); document.querySelectorAll('.overlay:not(.pending)').forEach(x => x.remove()); load(); checkPending(); }, 'Вернуть') }, 'Вернуть этот файл') : null),
    diffLines(f.lines))) : h('p', { class: 'muted' }, 'Различий нет'));
  const show = (rev, current) => guard(async () => {
    const d = await api('GET', `/nginx/history/${rev.id}/diff` + (current ? '?current=1' : ''));
    modal(current ? `Что изменилось после версии ${rev.id}` : `Версия ${rev.id}: ${rev.what}`, diffView(d.files, current ? rev.id : 0), [{ label: 'Закрыть' }], true);
  });
  const load = async () => {
    const r = await api('GET', '/nginx/history');
    const opts = sel => r.revisions.map((v, i) => h('option', { value: v.id, selected: i === sel }, `${v.id}: ${v.what}`));
    const from = h('select', { 'aria-label': 'Сравнить версию', class: 'w-m' }, opts(1)), to = h('select', { 'aria-label': 'С версией', class: 'w-m' }, opts(0));
    const compare = r.revisions.length > 1 ? h('div', { class: 'row gap-b' }, h('span', { class: 'small' }, 'Сравнить'), from, h('span', { class: 'small' }, 'с'), to,
      h('button', { class: 'sm', onclick: guard(async () => { const d = await api('GET', `/nginx/history/compare?from=${from.value}&to=${to.value}`); modal(`Версии ${from.value} → ${to.value}`, diffView(d.files), [{ label: 'Закрыть' }], true); }) }, 'Показать')) : null;
    card.replaceChildren(h('h2', {}, 'История конфигурации'), h('p', { class: 'muted small' }, 'Снимок всех файлов nginx после каждого изменения, хранятся последние 100. Правки по SSH появляются как «изменения в обход панели». Возврат к версии проходит те же проверки, что и любое изменение.'), compare || '',
      table(['№', 'Когда', 'Кто', 'Что', ['Файлы', 'hide-s'], ''], r.revisions.map((v, i) => h('tr', { 'data-rev': v.id }, h('td', {}, v.id), h('td', { class: 'small' }, fmtDate(v.time)), h('td', {}, v.who), h('td', {}, v.what),
        h('td', { class: 'small muted mono hide-s wrap' }, (v.files || []).map(f => f.replace('/etc/nginx/', '')).join(', ')),
        actionsCell(h('button', { class: 'sm', onclick: show(v, false) }, 'Изменения'),
          i === 0 ? badge('текущая', 'ok') : [h('button', { class: 'sm', onclick: show(v, true) }, 'Сравнить'),
            h('button', { class: 'sm', onclick: () => confirmBox(`Вернуть конфигурацию nginx к версии ${v.id}? Настройки сайтов в панели не меняются: при следующем сохранении сайта его файл будет создан заново.`, async () => { await api('POST', `/nginx/history/${v.id}/restore`); toast('Версия восстановлена'); load(); checkPending(); }, 'Вернуть') }, 'Вернуть')]))), 'История пуста'));
  };
  await load();
}

async function foreignSites(box) {
  const list = await api('GET', '/nginx/foreign');
  const join = v => v.length ? v.join(', ') : '—';
  const view = f => () => modal(f.path, h('div', {}, h('p', { class: 'muted small' }, 'Только чтение.'), h('pre', { class: 'log' }, f.content),
    f.names.length ? urlTester(async () => f.content, (f.tls ? 'https://' : 'http://') + (f.names.find(n => /^[a-z0-9.-]+$/i.test(n)) || 'localhost') + '/') : null), [{ label: 'Закрыть' }], true);
  box.replaceChildren(h('div', { class: 'card' }, h('h2', {}, 'Конфиги, созданные не панелью'),
    h('p', { class: 'muted small' }, 'Панель их показывает и не меняет, пока вы не возьмёте сайт под управление.'),
    table(['Домены', ['Слушает', 'hide-s'], ['Корень / прокси', 'hide-s'], 'Состояние', ''], list.map(f => h('tr', { 'data-foreign': f.path },
      h('td', { class: 'wrap' }, h('div', {}, join(f.names)), h('div', { class: 'small muted mono' }, f.path)),
      h('td', { class: 'small mono hide-s' }, join(f.listen)),
      h('td', { class: 'small mono hide-s wrap' }, join([...f.roots, ...f.proxies, ...f.php])),
      h('td', {}, badge(f.enabled ? 'включён' : 'выключен', f.enabled ? 'ok' : ''), f.error ? badge('не разбирается', 'err', f.error) : null),
      actionsCell(h('button', { class: 'sm', onclick: view(f) }, 'Открыть'),
        h('button', { class: 'sm', disabled: !!f.blocked, title: f.blocked || '', onclick: () => confirmBox(`Взять ${join(f.names)} под управление панели? Конфиг переедет в файл gsp-….conf без изменений (режим «ручной конфиг»), исходный отключится, но останется в sites-available.`, async () => { await api('POST', '/nginx/foreign/adopt', { path: f.path }); toast('Сайт взят под управление'); renderShell(); }, 'Взять под управление') }, 'Под управление')))), 'Таких конфигов нет')));
}

// Список однотипных объектов с полями: общий редактор для вкладки «Upstream, кэш, зоны».
function objectList(list, fields, blank, title, note, extra) {
  const box = h('div');
  const input = (o, [key, label, kind, opt]) => {
    if (kind === 'bool') return h('label', { class: 'c' }, h('input', { type: 'checkbox', name: key, checked: o[key], onchange: e => o[key] = e.target.checked }), label);
    let el;
    if (kind === 'select') el = h('select', { name: key, onchange: e => o[key] = e.target.value }, opt.map(([v, t]) => h('option', { value: v, selected: v === (o[key] ?? opt[0][0]) }, t)));
    else if (kind === 'list') { el = h('textarea', { name: key, class: 'code tiny', spellcheck: 'false', placeholder: opt || '', oninput: e => o[key] = e.target.value.split('\n').map(x => x.trim()).filter(Boolean) }); el.value = (o[key] || []).join('\n'); }
    else if (kind === 'entries') { el = h('textarea', { name: key, class: 'code tiny', spellcheck: 'false', placeholder: opt || '', oninput: e => o[key] = e.target.value.split('\n').map(x => x.trim()).filter(Boolean).map(x => { const [from, ...rest] = x.split(/\s+/); return { from, to: rest.join(' ') }; }) }); el.value = (o[key] || []).map(x => x.from + ' ' + x.to).join('\n'); }
    else if (kind === 'number') el = h('input', { name: key, type: 'number', value: o[key] || '', placeholder: opt || '', oninput: e => o[key] = +e.target.value || 0 });
    else el = h('input', { name: key, value: o[key] || '', placeholder: opt || '', autocapitalize: 'none', spellcheck: false, oninput: e => o[key] = e.target.value.trim() });
    return field(label, el);
  };
  const draw = () => box.replaceChildren(...list.map((o, i) => h('div', { class: 'sub object' },
    h('div', { class: 'grid' }, fields.map(f => input(o, f))),
    h('div', { class: 'row' }, extra ? extra(o) : null, h('button', { class: 'sm danger push', onclick: () => { list.splice(i, 1); draw(); } }, 'Убрать')))));
  draw();
  return h('details', { class: 'section', 'data-title': title, open: list.length > 0 }, h('summary', {}, title + (list.length ? ' (' + list.length + ')' : '')), h('p', { class: 'muted small' }, note), box,
    h('button', { class: 'sm gap-b', onclick: () => { list.push(blank()); draw(); } }, '+ добавить'));
}

async function objectsTab(root) {
  const r = await api('GET', '/nginx/global'), g = r.config;
  for (const k of ['upstreams', 'zones', 'caches', 'maps', 'log_formats', 'streams']) g[k] = g[k] || [];
  const rip = g.real_ip, ca = g.catch_all, res = h('div');
  const servers = 'по серверу на строке: 10.0.0.1:8080 weight=2';
  const area = (v, ph, on) => { const t = h('textarea', { class: 'code tiny', spellcheck: 'false', placeholder: ph, oninput: () => on(t.value.split(/\s+/).filter(Boolean)) }); t.value = (v || []).join('\n'); return t; };
  const header = h('input', { value: rip.header || '', placeholder: 'X-Forwarded-For', oninput: e => rip.header = e.target.value.trim() });
  const recursive = check('Пропускать доверенные адреса в цепочке (real_ip_recursive)', rip.recursive);
  const action = h('select', { 'aria-label': 'Неизвестный домен', onchange: e => ca.action = e.target.value }, [['', 'как настроено в nginx'], ['444', 'разорвать соединение (444)'], ['404', 'ответить 404']].map(([v, l]) => h('option', { value: v, selected: v === (ca.action || '') }, l)));
  const disable = check('Отключить стандартный сайт «default» (иначе он тоже объявлен сервером по умолчанию)', ca.disable_default);
  const usage = o => { const u = r.usage[o.name]; return u ? [h('span', { class: 'muted small' }, `занято ${fmtBytes(u.size)}, файлов ${u.files}`), h('button', { class: 'sm', onclick: guard(async () => { await api('POST', `/nginx/cache/${o.name}/purge`); toast('Кэш очищен'); objectsTab(root); }) }, 'Очистить')] : null; };
  const send = check_ => guard(async () => {
    rip.recursive = recursive.get(); ca.disable_default = disable.get();
    res.replaceChildren();
    try {
      await api('PUT', '/nginx/global' + (check_ ? '?check=1' : ''), g);
      if (check_) return res.replaceChildren(h('pre', { class: 'log okbox' }, 'nginx -t: конфигурация корректна, ничего не сохранено'));
      toast('Применено'); await objectsTab(root); checkPending();
    } catch (e) { res.replaceChildren(h('pre', { class: 'log errbox' }, e.message)); }
  });
  root.replaceChildren(h('div', { class: 'card' }, h('p', { class: 'muted small' }, 'Эти объекты панель хранит в своих файлах (conf.d/gsp-global.conf и gsp-stream.conf). Удалить зону или кэш, на которые ссылается сайт, nginx не даст.'),
    objectList(g.upstreams, [['name', 'Имя', 'text', 'backend'], ['servers', 'Серверы', 'list', servers], ['balance', 'Алгоритм', 'select', [['', 'по очереди'], ['least_conn', 'least_conn'], ['ip_hash', 'ip_hash'], ['random', 'random']]], ['keepalive', 'Keepalive-соединений', 'number']], () => ({ name: '', servers: [] }), 'Upstream', 'Группы серверов для всех сайтов. В правиле прокси укажите http://имя.'),
    objectList(g.zones, [['name', 'Имя', 'text', 'api'], ['kind', 'Тип', 'select', [['req', 'запросы (limit_req)'], ['conn', 'соединения (limit_conn)']]], ['key', 'Ключ', 'text', '$binary_remote_addr'], ['size', 'Память', 'text', '10m'], ['rate', 'Скорость (для запросов)', 'text', '10r/s']], () => ({ name: '', kind: 'req' }), 'Зоны лимитов', 'Подключаются в своих директивах сайта или маршрута: limit_req zone=имя burst=20;'),
    objectList(g.caches, [['name', 'Имя', 'text', 'pages'], ['kind', 'Для чего', 'select', [['fastcgi', 'PHP (fastcgi)'], ['proxy', 'прокси']]], ['keys', 'Память под ключи', 'text', '10m'], ['max_size', 'Размер на диске', 'text', '512m'], ['inactive', 'Удалять неиспользуемое через', 'text', '60m']], () => ({ name: '', kind: 'fastcgi' }), 'Кэши', 'После создания выберите кэш в настройках сайта (вкладка «PHP») или в правиле прокси.', usage),
    objectList(g.maps, [['name', 'Новая переменная (без $)', 'text', 'is_bot'], ['geo', 'По IP-адресу (geo)', 'bool'], ['source', 'Источник', 'text', '$http_user_agent'], ['default', 'По умолчанию', 'text', '0'], ['entries', 'Строки «откуда куда»', 'entries', '~*bot 1\n10.0.0.0/8 1']], () => ({ name: '', source: '', default: '', entries: [] }), 'map и geo', 'Таблицы «вход → значение». Пробелы внутри «откуда» не поддерживаются.'),
    objectList(g.log_formats, [['name', 'Имя', 'text', 'timing'], ['json', 'JSON', 'bool'], ['fields', 'Переменные, по одной', 'list', 'remote_addr\ntime_iso8601\nrequest\nstatus\nrequest_time']], () => ({ name: '', fields: ['remote_addr', 'time_iso8601', 'request', 'status', 'request_time'] }), 'Форматы журнала', 'Выбираются в настройках сайта.'),
    objectList(g.streams, [['name', 'Имя', 'text', 'db'], ['listen', 'Порт на сервере', 'number', '3307'], ['udp', 'UDP', 'bool'], ['servers', 'Куда', 'list', servers], ['allow', 'Разрешить только', 'list', '10.0.0.0/8'], ['timeout', 'Таймаут простоя', 'text', '10m']], () => ({ name: '', servers: [] }), 'Проброс TCP/UDP (stream)', 'Нужен модуль libnginx-mod-stream. Порты 22, 80 и 443 заняты другими службами.'),
    h('details', { class: 'section', 'data-title': 'Реальный IP', open: (rip.from || []).length > 0 }, h('summary', {}, 'Реальный IP за прокси'), h('p', { class: 'muted small' }, 'Если перед сервером стоит балансировщик или CDN, перечислите его адреса: тогда в журналах и лимитах будет IP посетителя.'),
      field('Доверенные адреса', area(rip.from, '10.0.0.0/8', v => rip.from = v)), field('Заголовок', header), recursive.el),
    h('details', { class: 'section', 'data-title': 'Неизвестный домен', open: !!ca.action }, h('summary', {}, 'Неизвестный домен'), field('Что отвечать, если ни один сайт не подошёл', action), disable.el),
    h('div', { class: 'row gap-t' }, h('button', { onclick: send(true) }, 'Проверить'), h('button', { class: 'primary', onclick: send(false) }, 'Сохранить и применить')), res));
}

// ---------- Файлы ----------
async function pageFiles(main) {
  let path = '', allowed = [];
  const body = h('div');
  main.append(pageHead('Файлы'), body);
  const join = (a, b) => (a.endsWith('/') ? a : a + '/') + b;
  const parent = p => { const i = p.lastIndexOf('/'); return i <= 0 ? '/' : p.slice(0, i); };
  // переход по пути: всё, что выше разрешённых каталогов, ведёт к их списку
  const open = guard(p => load(p && allowed.some(a => p === a || p.startsWith(a.replace(/\/?$/, '/'))) ? p : ''));
  const ask = (title, label, value, okLabel, fn) => { const n = h('input', { value }); modal(title, field(label, n), [{ label: 'Отмена' }, { label: okLabel, primary: true, onclick: async () => { await fn(n.value); load(); } }]); };
  async function load(p) {
    path = p ?? path;
    const r = await api('GET', '/files?path=' + encodeURIComponent(path));
    const roots = r.roots || [];
    if (!path) allowed = roots.map(x => x.name);
    const crumbs = h('div', { class: 'crumbs row' }, h('a', { onclick: () => load('') }, 'Каталоги'),
      path.split('/').filter(Boolean).map((seg, i, arr) => [h('span', { class: 'muted' }, '/'), h('a', { onclick: () => open('/' + arr.slice(0, i + 1).join('/')) }, seg)]));
    const inputFile = h('input', { type: 'file', multiple: true, style: 'display:none', onchange: guard(async e => { const fd = new FormData(); for (const f of e.target.files) fd.append('file', f); const rr = await fetch('/api/files/upload?dir=' + encodeURIComponent(path), { method: 'POST', headers: { 'X-Requested-With': 'gsp' }, body: fd }); const j = await rr.json(); if (!rr.ok) throw new Error(j.error); toast('Загружено файлов: ' + j.files); load(); }) });
    const tools = path ? h('div', { class: 'row' },
      h('button', { class: 'sm', onclick: () => ask('Новый каталог', 'Имя', '', 'Создать', v => api('POST', '/files/mkdir', { path: join(path, v) })) }, '+ Каталог'),
      h('button', { class: 'sm', onclick: () => ask('Новый файл', 'Имя', '', 'Создать', v => api('PUT', '/files/write', { path: join(path, v), content: '' })) }, '+ Файл'),
      h('button', { class: 'sm primary', onclick: () => inputFile.click() }, '⇧ Загрузить'), inputFile) : null;
    const rows = path ? [h('tr', {}, h('td', { colspan: 4 }, h('a', { class: 'link', onclick: () => open(allowed.includes(path) ? '' : parent(path)) }, '↑ ..')))] : [];
    const entries = path ? r.entries : roots.map(x => ({ name: x.name, is_dir: true, abs: true }));
    entries.forEach(e => {
      const full = e.abs ? e.name : join(path, e.name);
      rows.push(h('tr', { 'data-name': e.name },
        h('td', {}, h('a', { class: 'link', onclick: () => e.is_dir ? load(full) : edit(full) }, (e.is_dir ? '📁 ' : '📄 ') + e.name)),
        h('td', { class: 'muted small' }, e.is_dir ? '' : fmtBytes(e.size)), h('td', { class: 'muted small mono' }, e.mode || ''),
        e.abs ? h('td') : actionsCell(
          e.is_dir ? null : h('a', { class: 'btn sm', href: '/api/files/download?path=' + encodeURIComponent(full) }, 'Скачать'),
          h('button', { class: 'sm', onclick: () => ask('Переименовать', 'Новое имя', e.name, 'OK', v => api('POST', '/files/rename', { from: full, to: join(path, v) })) }, 'Переименовать'),
          h('button', { class: 'sm danger', onclick: () => confirmBox('Удалить ' + full + '?', async () => { await api('DELETE', '/files?path=' + encodeURIComponent(full)); load(); }) }, 'Удалить'))));
    });
    body.replaceChildren(h('div', { class: 'card' }, h('div', { class: 'row sp gap-b' }, crumbs, tools), table(null, rows, 'Каталог пуст')));
  }
  async function edit(full) {
    let content;
    try { content = (await api('GET', '/files/read?path=' + encodeURIComponent(full))).content; } catch (e) { return toast(e.message, true); }
    const ta = h('textarea', { spellcheck: 'false', class: 'tall' }); ta.value = content;
    const save = async () => { await api('PUT', '/files/write', { path: full, content: ta.value }); toast('Сохранено'); return false; };
    ta.addEventListener('keydown', e => { if ((e.ctrlKey || e.metaKey) && e.code === 'KeyS') { e.preventDefault(); guard(save)(); } });
    modal(full, ta, [{ label: 'Закрыть' }, { label: 'Сохранить', primary: true, sticky: true, onclick: save }], true);
  }
  await load('');
}

// ---------- Настройки ----------
async function pageSettings(main, sub) {
  const items = SETTINGS.filter(x => !x[2] || isAdmin());
  const tab = (items.find(x => x[0] === sub) || items[0])[0];
  const body = h('div');
  main.append(pageHead('Настройки'), revealTab(h('div', { class: 'seg versions' }, items.map(([k, l]) => h('button', { class: k === tab ? 'on' : '', 'data-key': k, onclick: () => goTo('settings/' + k) }, l))), '.on'), body);
  ({ profile: profileCard, updates: updateCard, gate: siteUsersCard, users: usersCard, audit: auditCard })[tab](body);
}

function profileCard(main) {
  const u = ME.user;
  const old = h('input', { type: 'password', autocomplete: 'current-password' }), nw = h('input', { type: 'password', autocomplete: 'new-password' });
  main.append(h('div', { class: 'card narrow' }, h('h2', {}, 'Смена пароля'), h('p', { class: 'muted small' }, 'Вы вошли как ' + u.username + ' (' + u.role + '). Смена пароля завершит другие сессии.'),
    field('Текущий пароль', old), field('Новый пароль (от 10 символов)', nw),
    h('button', { class: 'primary', onclick: guard(async () => { await api('POST', '/me/password', { old: old.value, new: nw.value }); old.value = nw.value = ''; toast('Пароль изменён'); }) }, 'Изменить')));
  const tf = h('div', { class: 'card narrow' });
  const drawTF = () => {
    if (u.totp_enabled) {
      const pw = h('input', { type: 'password' }), code = h('input', { maxlength: 6, inputmode: 'numeric' });
      tf.replaceChildren(h('h2', {}, 'Двухфакторная аутентификация'), h('p', {}, badge('включена', 'ok')), field('Пароль', pw), field('Код из приложения', code),
        h('button', { class: 'danger', onclick: guard(async () => { await api('POST', '/me/2fa/disable', { password: pw.value, code: code.value }); u.totp_enabled = false; drawTF(); }) }, 'Отключить 2FA'));
    } else {
      tf.replaceChildren(h('h2', {}, 'Двухфакторная аутентификация (TOTP)'), h('p', { class: 'muted' }, 'Google Authenticator, Aegis и др.'),
        h('button', { class: 'primary', onclick: guard(async () => {
          const r = await api('POST', '/me/2fa/setup'); const code = h('input', { maxlength: 6, inputmode: 'numeric' });
          tf.replaceChildren(h('h2', {}, 'Настройка 2FA'), h('p', {}, 'Добавьте ключ вручную в приложение-аутентификатор:'), h('pre', { class: 'log' }, r.secret), h('p', { class: 'small muted mono wrap' }, r.uri), field('Код из приложения', code),
            h('button', { class: 'primary', onclick: guard(async () => { await api('POST', '/me/2fa/enable', { code: code.value }); u.totp_enabled = true; drawTF(); toast('2FA включена'); }) }, 'Подтвердить и включить'));
        }) }, 'Включить 2FA'));
    }
  };
  drawTF(); main.append(tf);
}

// общая карточка списка аккаунтов
function accountsCard(main, { title, note, url, addTitle, fields, columns, actions }) {
  const card = h('div', { class: 'card' });
  const load = async () => {
    const list = await api('GET', url);
    card.replaceChildren(
      h('div', { class: 'row sp' }, h('h2', {}, title), h('button', { class: 'primary sm', onclick: () => {
        const f = fields();
        modal(addTitle, h('div', {}, f.map(x => field(x.label, x.input))), [{ label: 'Отмена' }, { label: 'Создать', primary: true, onclick: async () => { await api('POST', url, Object.fromEntries(f.map(x => [x.key, x.input.value]))); load(); } }]);
      } }, '+ Добавить')),
      note ? h('p', { class: 'muted small' }, note) : '',
      table(null, list.map(x => h('tr', { 'data-user': x.username }, columns(x), actionsCell(actions(x, load)))), 'Аккаунтов пока нет'));
  };
  load().catch(e => card.replaceChildren(h('div', { class: 'err-box' }, e.message)));
  main.append(card);
}

function siteUsersCard(main) {
  accountsCard(main, {
    title: 'Аккаунты для сайтов', addTitle: 'Новый аккаунт для сайтов', url: '/siteusers',
    note: 'Любой из этих аккаунтов может войти на любой сайт с включённой «Защитой входом». К самой панели они доступа не дают.',
    fields: () => [{ key: 'username', label: 'Логин', input: h('input', { autocomplete: 'off', name: 'username' }) }, { key: 'password', label: 'Пароль (от 8 символов)', input: h('input', { type: 'password', autocomplete: 'new-password', name: 'password' }) }],
    columns: x => [h('td', {}, x.username), h('td', { class: 'muted small' }, fmtDate(x.created))],
    actions: (x, load) => [
      h('button', { class: 'sm', onclick: () => { const p = h('input', { type: 'password', autocomplete: 'new-password' }); modal('Новый пароль для ' + x.username, field('Пароль (от 8 символов)', p), [{ label: 'Отмена' }, { label: 'Сменить', primary: true, onclick: async () => { await api('POST', '/siteusers/' + x.id + '/password', { password: p.value }); toast('Пароль изменён, старые сессии завершены'); } }]); } }, 'Пароль'),
      h('button', { class: 'sm danger', onclick: () => confirmBox('Удалить аккаунт ' + x.username + '? Он сразу потеряет доступ ко всем сайтам.', async () => { await api('DELETE', '/siteusers/' + x.id); load(); }) }, 'Удалить')],
  });
}

function usersCard(main) {
  accountsCard(main, {
    title: 'Пользователи панели', addTitle: 'Новый пользователь', url: '/users',
    fields: () => [{ key: 'username', label: 'Логин', input: h('input', { name: 'username' }) }, { key: 'password', label: 'Пароль (от 10 символов)', input: h('input', { type: 'password', name: 'password' }) },
      { key: 'role', label: 'Роль', input: h('select', {}, h('option', { value: 'viewer' }, 'viewer (только чтение)'), h('option', { value: 'admin' }, 'admin')) }],
    columns: x => [h('td', {}, x.username), h('td', {}, badge(x.role), x.totp_enabled ? h('span', { class: 'gap-l' }, badge('2FA', 'ok')) : null)],
    actions: (x, load) => [x.id === ME.user.id ? null : h('button', { class: 'sm danger', onclick: () => confirmBox('Удалить ' + x.username + '?', async () => { await api('DELETE', '/users/' + x.id); load(); }) }, 'Удалить')],
  });
}

function auditCard(main) {
  const card = h('div', { class: 'card' }), list = h('div');
  const search = h('input', { type: 'search', class: 'filter', placeholder: 'Фильтр по действию, пользователю, IP…', 'aria-label': 'Фильтр журнала' });
  let rows = [];
  const draw = () => {
    const q = search.value.trim().toLowerCase();
    list.replaceChildren(table(['Время', 'Пользователь', 'IP', 'Действие', 'Детали'], rows.filter(a => [a.user, a.ip, a.action, a.detail].join(' ').toLowerCase().includes(q))
      .map(a => h('tr', {}, h('td', { class: 'small' }, fmtDate(a.time)), h('td', {}, a.user), h('td', { class: 'mono small' }, a.ip), h('td', { class: 'mono small' }, a.action), h('td', { class: 'small muted wrap' }, a.detail))), 'Записей нет'));
  };
  const load = guard(async () => { rows = await api('GET', '/audit') || []; draw(); });
  search.addEventListener('input', draw);
  card.append(h('div', { class: 'row sp gap-b' }, search, h('button', { class: 'sm', onclick: load }, 'Обновить')), list);
  main.append(card); load();
}

// ---------- запуск ----------
boot();
