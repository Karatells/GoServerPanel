'use strict';
// Файловый менеджер: список с выделением, буфер, совпадения имён, загрузка частями, корзина.
// Всё, что доступно мышью и клавишами, доступно и касанием: меню «⋯», долгое нажатие, нижняя полоса.

let filesNav = null; // открытая страница файлов сама обрабатывает смену пути
const FM_TRASH = '@trash';
const fmHash = p => 'files' + p.split('/').map(encodeURIComponent).join('/');
const fmJoin = (a, b) => (a.endsWith('/') ? a : a + '/') + b;
const fmParent = p => { const i = p.lastIndexOf('/'); return i <= 0 ? '/' : p.slice(0, i); };
const fmBase = p => p.slice(p.lastIndexOf('/') + 1);
const fmCompact = () => matchMedia('(max-width: 600px)').matches;
const fmPlural = (n, a, b, c) => n + ' ' + (n % 10 === 1 && n % 100 !== 11 ? a : n % 10 >= 2 && n % 10 <= 4 && (n % 100 < 10 || n % 100 >= 20) ? b : c);
const fmObjects = n => fmPlural(n, 'объект', 'объекта', 'объектов');
const fmCmp = new Intl.Collator('ru', { numeric: true, sensitivity: 'base' }).compare;
const fmExt = n => { const i = n.lastIndexOf('.'); return i > 0 ? n.slice(i + 1).toLowerCase() : ''; };

const FM_ICONS = {
  file: '<path d="M6 3h8l5 5v12a1 1 0 01-1 1H6a1 1 0 01-1-1V4a1 1 0 011-1z"/><path d="M14 3v5h5"/>',
  image: '<rect x="3" y="4" width="18" height="16" rx="2"/><circle cx="9" cy="10" r="2"/><path d="M4 18l5-5 4 4 3-3 4 4"/>',
  archive: '<path d="M4 8h16v11a1 1 0 01-1 1H5a1 1 0 01-1-1zM3 4h18v4H3zM10 12h4"/>',
  link: '<path d="M10 14a4 4 0 006 0l3-3a4 4 0 00-6-6l-1 1M14 10a4 4 0 00-6 0l-3 3a4 4 0 006 6l1-1"/>',
  trash: '<path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13M10 11v6M14 11v6"/>',
  more: '<path d="M12 5h.01M12 12h.01M12 19h.01" stroke-width="3"/>',
  up: '<path d="M12 20V5M5 12l7-7 7 7"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  upload: '<path d="M12 16V4M7 9l5-5 5 5M4 16v4h16v-4"/>',
};
const FM_KIND = Object.fromEntries([
  ['image', 'png jpg jpeg gif webp svg ico bmp avif'], ['archive', 'zip tar gz tgz bz2 xz zst 7z rar'],
  ['code', 'php html htm css js mjs ts json xml yml yaml sql sh py conf ini env md'],
].flatMap(([k, l]) => l.split(' ').map(x => [x, k])));
const fmKind = e => e.is_dir ? 'folder' : FM_KIND[fmExt(e.name)] || 'file';

// ---------- буфер ----------
const fmClip = {
  get() { try { return JSON.parse(sessionStorage.getItem('gsp-clip')); } catch (e) { return null; } },
  set(v) { if (v) sessionStorage.setItem('gsp-clip', JSON.stringify(v)); else sessionStorage.removeItem('gsp-clip'); },
};
const fmPrefs = {
  get() { let v = {}; try { v = JSON.parse(localStorage.getItem('gsp-files')) || {}; } catch (e) { /* повреждённые настройки */ } return { sort: 'name', desc: false, hidden: true, ...v }; },
  set(v) { localStorage.setItem('gsp-files', JSON.stringify({ ...this.get(), ...v })); },
};

// ---------- нижняя область: полоса действий, задачи, загрузки ----------
function fmDock() {
  let d = document.querySelector('.fm-dock');
  if (!d) {
    d = h('div', { class: 'fm-dock' }, h('div', { class: 'fm-tasks', 'aria-live': 'polite' }), h('div', { class: 'fm-upload' }), h('div', { class: 'fm-bar' }));
    document.body.append(d);
  }
  return { tasks: d.children[0], upload: d.children[1], bar: d.children[2] };
}
const fmChanged = () => window.dispatchEvent(new Event('gsp-files'));

function fmProgress(title, note, share, ...buttons) {
  return h('div', { class: 'card fm-task' },
    h('div', { class: 'row sp' }, h('b', { class: 'ellipsis' }, title), h('div', { class: 'row' }, buttons)),
    share == null ? null : h('div', { class: 'bar' }, h('i', { style: 'width:' + Math.round(share * 100) + '%' })),
    note ? h('div', { class: 'muted small ellipsis' }, note) : null);
}

const fmTasks = {
  shown: new Map(), hidden: new Set(), timer: 0,
  async poll() {
    clearTimeout(this.timer);
    if (!ME) { this.shown.clear(); fmDock().tasks.replaceChildren(); return; }
    let list;
    try { list = await api('GET', '/files/jobs'); } catch (e) { if (ME && this.busy()) this.timer = setTimeout(() => this.poll(), 3000); return; }
    let changed = false;
    for (const j of list) {
      if (this.hidden.has(j.id)) continue;
      const old = this.shown.get(j.id);
      if (j.status !== 'running' && !old) { this.hidden.add(j.id); continue; } // закончилась до открытия страницы
      if (j.status !== 'running' && old.status === 'running') {
        changed = true;
        if (j.status !== 'failed') { toast(j.status === 'done' ? j.name + ' — готово' : j.name + ' — отменено'); this.hidden.add(j.id); this.shown.delete(j.id); continue; }
      }
      this.shown.set(j.id, j);
    }
    const alive = new Set(list.map(j => j.id));
    for (const [id, j] of this.shown) if (!alive.has(id) && j.status === 'running') this.shown.delete(id); // панель перезапустили
    this.draw();
    if (changed) fmChanged();
    if (this.busy()) this.timer = setTimeout(() => this.poll(), 600);
  },
  busy() { return [...this.shown.values()].some(j => j.status === 'running'); },
  watch(id, name) { this.shown.set(id, { id, name, status: 'running', fresh: Date.now() }); clearTimeout(this.timer); this.timer = setTimeout(() => this.poll(), 120); },
  draw() {
    fmDock().tasks.replaceChildren(...[...this.shown.values()].map(j => {
      if (j.status === 'failed') {
        return fmProgress(j.name, null, null,
          h('button', { class: 'sm', onclick: () => modal(j.name, h('pre', { class: 'log errbox' }, j.output.trim()), null, true) }, 'Подробнее'),
          h('button', { class: 'iconbtn', 'aria-label': 'Скрыть', onclick: () => { this.hidden.add(j.id); this.shown.delete(j.id); this.draw(); } }, '✕'));
      }
      const p = j.progress || {};
      const share = p.total ? p.done / p.total : p.total_files ? p.files / p.total_files : 0;
      const note = (p.total ? fmtBytes(p.done) + ' из ' + fmtBytes(p.total) : p.total_files ? p.files + ' из ' + p.total_files : '') + (p.current ? ' · ' + (p.current.startsWith('/') ? fmBase(p.current) : p.current) : '');
      return fmProgress(j.name, note, Math.min(share, 1), h('button', { class: 'sm', onclick: guard(() => api('POST', '/files/jobs/' + j.id + '/cancel')) }, 'Отмена'));
    }));
    fmDock().tasks.querySelectorAll('.fm-task').forEach(e => { if (e.querySelector('.sm')?.textContent === 'Подробнее') e.classList.add('err'); });
  },
};

// ---------- совпадения имён ----------
const FM_DECISION = {
  replace: ['Заменить', 'Файл в каталоге назначения будет перезаписан'],
  merge: ['Объединить с заменой', 'Одинаковые файлы внутри будут перезаписаны'],
  merge_skip: ['Объединить без замены', 'Одинаковые файлы внутри останутся прежними'],
  rename: ['Оставить оба', 'Новому будет добавлено «(копия)»'],
  skip: ['Пропустить', 'Ничего не менять'],
};
// одно решение для файлов и каталогов сразу
const fmFit = (d, options) => options.includes(d) ? d : ({ replace: 'merge', merge: 'replace', merge_skip: 'skip' })[d];

function fmAsk(c, left) {
  return new Promise(resolve => {
    const all = check(`Так же для остальных (${left})`, false);
    const side = (label, e) => h('div', { class: 'fm-side' }, h('span', { class: 'muted small' }, label), h('b', {}, e.is_dir ? 'каталог' : fmtBytes(e.size)), h('span', { class: 'small' }, e.mod && !e.mod.startsWith('0001') ? fmtDate(e.mod) : 'с этого устройства'));
    let answer = null;
    const m = modal('Имя уже занято', h('div', {},
      h('p', { class: 'wrap' }, h('b', {}, c.name)), h('div', { class: 'fm-sides' }, side('Сейчас там', c.dst), side('Новый', c.src)),
      h('div', { class: 'fm-choices' }, c.options.map(o => h('button', { 'data-decision': o, onclick: () => { answer = { decision: o, all: all.get() }; m.close(); } }, h('b', {}, FM_DECISION[o][0]), h('span', { class: 'muted small' }, FM_DECISION[o][1])))),
      left ? all.el : null), [{ label: 'Отменить всё' }]);
    const remove = m.el.remove.bind(m.el);
    m.el.remove = () => { remove(); resolve(answer); };
  });
}

async function fmResolve(list) {
  const out = {};
  for (let i = 0; i < list.length; i++) {
    const a = await fmAsk(list[i], list.length - i - 1);
    if (!a) return null;
    out[list[i].path] = a.decision;
    if (a.all) {
      for (const c of list.slice(i + 1)) { const d = fmFit(a.decision, c.options); if (d && c.options.includes(d)) { out[c.path] = d; } }
      list = [...list.slice(0, i + 1), ...list.slice(i + 1).filter(c => !out[c.path])];
    }
  }
  return out;
}

// fmOp запускает операцию; null — пользователь передумал.
async function fmOp(body) {
  for (;;) {
    try {
      const r = await api('POST', '/files/op', body);
      fmTasks.watch(r.job, 'Выполняется…');
      return r.job;
    } catch (e) {
      if (!e.data || !e.data.conflicts) throw e;
      const d = await fmResolve(e.data.conflicts);
      if (!d) return null;
      body = { ...body, decisions: { ...body.decisions, ...d } };
    }
  }
}

// ---------- загрузка ----------
const fmUploads = {
  items: [], active: 0, asking: Promise.resolve(), chunk: 8 << 20,
  add(dir, files) {
    if (!files.length) return;
    const batch = { all: null };
    if (!this.pending().length) this.items = [];
    for (const f of files) this.items.push({ dir, file: f.file, rel: f.rel, sent: 0, state: 'wait', batch });
    this.pump();
  },
  pending() { return this.items.filter(i => i.state === 'wait' || i.state === 'run'); },
  pump() {
    this.draw();
    while (this.active < 2) {
      const it = this.items.find(i => i.state === 'wait');
      if (!it) break;
      it.state = 'run'; this.active++;
      this.one(it).then(() => { if (it.state === 'run') it.state = 'done'; }, e => { it.state = it.stop ? 'stopped' : 'failed'; it.error = e.message; })
        .finally(() => { this.active--; this.pump(); if (!this.pending().length) this.end(); });
    }
  },
  end() {
    const n = this.items.filter(i => i.state === 'done').length;
    if (n) toast('Загружено: ' + fmPlural(n, 'файл', 'файла', 'файлов'));
    if (!this.items.some(i => i.state === 'failed')) this.items = [];
    this.draw(); fmChanged();
  },
  // вопросы по очереди: окно одно, а загрузок две
  ask(it, conflict) {
    const run = async () => {
      if (it.batch.all) { const d = fmFit(it.batch.all, conflict.options); if (conflict.options.includes(d)) return d; }
      if (it.stop) return null;
      const a = await fmAsk(conflict, this.pending().filter(i => i.batch === it.batch && i !== it).length);
      if (!a) { this.stop(); return null; }
      if (a.all) it.batch.all = a.decision;
      return a.decision;
    };
    return this.asking = this.asking.then(run, run);
  },
  async decide(it, call) {
    let decision = '';
    for (;;) {
      try { return await call(decision); } catch (e) {
        if (!e.data || !e.data.conflicts) throw e;
        decision = await this.ask(it, e.data.conflicts[0]);
        if (!decision) throw new Error('отменено');
        if (decision === 'skip') { it.state = 'skipped'; return null; }
      }
    }
  },
  async one(it) {
    const f = it.file, key = 'gsp-up:' + [it.dir, it.rel, f.size, f.lastModified].join('|');
    let id = localStorage.getItem(key), pos = 0;
    if (id) { try { pos = (await api('GET', '/files/upload/' + id)).received; } catch (e) { id = null; } }
    if (!id) {
      const u = await this.decide(it, decision => api('POST', '/files/upload', { dir: it.dir, name: it.rel, size: f.size, decision }));
      if (!u) return;
      id = u.id; localStorage.setItem(key, id);
    }
    it.id = id;
    let tries = 0;
    while (pos < f.size) {
      if (it.stop) break;
      it.sent = pos;
      try {
        pos = await this.send(it, id, pos, f.slice(pos, pos + this.chunk)); tries = 0; it.note = '';
      } catch (e) {
        if (it.stop) break;
        if (e.fatal || ++tries > 100) throw e;
        it.note = 'нет связи, повтор…'; this.draw();
        await new Promise(r => setTimeout(r, Math.min(1000 * tries, 10000)));
        try { pos = (await api('GET', '/files/upload/' + id)).received; } catch (e2) { if (e2.data) throw e2; }
      }
    }
    if (it.stop) { localStorage.removeItem(key); await api('DELETE', '/files/upload/' + id).catch(() => { }); throw new Error('отменено'); }
    await this.decide(it, decision => api('POST', '/files/upload/' + id + '/finish', { decision }));
    if (it.state === 'skipped') await api('DELETE', '/files/upload/' + id).catch(() => { });
    localStorage.removeItem(key);
    it.sent = f.size;
  },
  send(it, id, pos, blob) {
    return new Promise((ok, no) => {
      const x = it.xhr = new XMLHttpRequest();
      x.open('PUT', '/api/files/upload/' + id + '?offset=' + pos);
      x.setRequestHeader('X-Requested-With', 'gsp');
      x.timeout = 10 * 60 * 1000;
      x.upload.onprogress = e => { it.sent = pos + e.loaded; this.draw(); };
      x.onerror = x.ontimeout = x.onabort = () => no(new Error('связь прервана'));
      x.onload = () => {
        let d = {}; try { d = JSON.parse(x.responseText); } catch (e) { /* не JSON */ }
        if (x.status === 200) return ok(d.received);
        const err = new Error(d.error || 'HTTP ' + x.status);
        err.fatal = x.status === 401 || x.status === 403 || (x.status === 409 && /space|места/i.test(err.message));
        no(err);
      };
      x.send(blob);
    });
  },
  stop() { for (const i of this.items) if (i.state === 'wait') i.state = 'stopped'; else if (i.state === 'run') { i.stop = true; if (i.xhr) i.xhr.abort(); } this.draw(); },
  draw() {
    const now = Date.now(), box = fmDock().upload, left = this.pending();
    if (left.length && now - (this.drawn || 0) < 150 && box.firstChild) return;
    this.drawn = now;
    const failed = this.items.filter(i => i.state === 'failed');
    if (!left.length && !failed.length) return box.replaceChildren();
    if (!left.length) {
      return box.replaceChildren(fmProgress('Не загружено: ' + fmPlural(failed.length, 'файл', 'файла', 'файлов'), failed[0].rel + ': ' + failed[0].error, null,
        h('button', { class: 'sm', onclick: () => { for (const i of failed) { i.state = 'wait'; i.error = ''; } this.pump(); } }, 'Повторить'),
        h('button', { class: 'iconbtn', 'aria-label': 'Скрыть', onclick: () => { this.items = []; this.draw(); } }, '✕')));
    }
    const all = this.items.filter(i => i.state !== 'stopped' && i.state !== 'skipped'), total = all.reduce((s, i) => s + i.file.size, 0), sent = all.reduce((s, i) => s + (i.state === 'done' ? i.file.size : i.sent), 0);
    const cur = left.find(i => i.state === 'run') || left[0];
    box.replaceChildren(fmProgress(`Загрузка: ${all.length - left.length} из ${all.length}`, `${fmtBytes(sent)} из ${fmtBytes(total)} · ${cur.note || cur.rel}`, total ? sent / total : 0, h('button', { class: 'sm', onclick: () => this.stop() }, 'Отмена')));
  },
};
window.addEventListener('beforeunload', e => { if (fmUploads.pending().length) e.preventDefault(); });

// Перетащенные каталоги читаются рекурсивно; записи нужно забрать до первого await.
async function fmDropped(dt) {
  const entries = [...dt.items].map(i => i.webkitGetAsEntry && i.webkitGetAsEntry()).filter(Boolean);
  if (!entries.length) return [...dt.files].map(file => ({ file, rel: file.name }));
  const out = [];
  const walk = async (e, prefix) => {
    if (e.isFile) return out.push({ file: await new Promise((a, b) => e.file(a, b)), rel: prefix + e.name });
    const rd = e.createReader();
    for (;;) { // за один вызов отдаётся не больше 100 записей
      const part = await new Promise((a, b) => rd.readEntries(a, b));
      if (!part.length) break;
      for (const k of part) await walk(k, prefix + e.name + '/');
    }
  };
  for (const e of entries) await walk(e, '');
  return out;
}

// ---------- меню: у курсора на широком экране, лист снизу на телефоне ----------
function fmMenu(title, items, at) {
  document.querySelectorAll('.fm-menu').forEach(e => e.remove());
  const box = h('div', { class: 'fm-pop', role: 'menu' }, title ? h('div', { class: 'fm-pop-title ellipsis' }, title) : null, items.filter(Boolean).map(i => i === '-' ? h('hr') :
    h('button', { role: 'menuitem', class: (i.danger ? 'danger' : '') + (i.on ? ' on' : ''), disabled: i.disabled, onclick: () => { ov.remove(); guard(i.run)(); } }, i.icon ? icon(i.icon, 17) : null, h('span', {}, i.label), i.key ? h('kbd', {}, i.key) : null, i.on ? '✓' : null)));
  const ov = h('div', { class: 'overlay fm-menu' }, box);
  ov.addEventListener('pointerdown', e => { if (e.target === ov) { e.preventDefault(); ov.addEventListener('click', () => ov.remove(), { once: true }); } });
  ov.addEventListener('contextmenu', e => { e.preventDefault(); if (e.target === ov) ov.remove(); });
  ov.addEventListener('keydown', e => {
    if (e.key === 'Escape') { e.stopPropagation(); return ov.remove(); }
    const b = [...box.querySelectorAll('button:not(:disabled)')], i = b.indexOf(document.activeElement);
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') { e.preventDefault(); b[(i + (e.key === 'ArrowDown' ? 1 : b.length - 1)) % b.length].focus(); }
  });
  document.body.append(ov);
  if (!fmCompact()) {
    const r = box.getBoundingClientRect();
    box.style.left = Math.max(8, Math.min(at.x, innerWidth - r.width - 8)) + 'px';
    box.style.top = Math.max(8, Math.min(at.y, innerHeight - r.height - 8)) + 'px';
  }
  box.querySelector('button')?.focus({ preventScroll: true });
}
const fmUnder = el => { const r = el.getBoundingClientRect(); return { x: r.right - 240, y: r.bottom + 4 }; };

// ---------- права ----------
function fmModeField(label, value) {
  const text = h('input', { class: 'w-xs mono', inputmode: 'numeric', maxlength: 3, value, 'aria-label': label });
  const boxes = [];
  const sync = () => { const n = /^[0-7]{3}$/.test(text.value) ? parseInt(text.value, 8) : 0; boxes.forEach(([b, bit]) => { b.checked = !!(n & bit); }); };
  const grid = h('div', { class: 'fm-mode' }, h('span'), ['Чтение', 'Запись', 'Запуск'].map(x => h('span', { class: 'muted small' }, x)),
    ['Владелец', 'Группа', 'Остальные'].map((who, i) => [h('span', {}, who), [4, 2, 1].map((b, k) => {
      const bit = b << (6 - 3 * i), c = h('input', { type: 'checkbox', 'aria-label': who + ': ' + ['чтение', 'запись', 'запуск'][k], onchange: () => { text.value = boxes.reduce((s, [x, v]) => s | (x.checked ? v : 0), 0).toString(8).padStart(3, '0'); } });
      boxes.push([c, bit]); return h('label', { class: 'fm-bit' }, c);
    })]));
  text.addEventListener('input', sync); sync();
  return { el: h('div', { class: 'fm-perm' }, h('div', { class: 'row sp' }, h('b', {}, label), text), grid), get: () => text.value.trim(), set: v => { text.value = v; sync(); } };
}

// ---------- страница ----------
async function pageFiles(main, _sub, rest) {
  Object.assign(ICONS, FM_ICONS);
  let path = '', roots = [], entries = [], view = [], conf = { trash: true, trash_days: 30, web_user: 'www-data' };
  let sel = new Set(), anchor = -1, cursor = -1, seq = 0, touch = false, first = 0, last = 0;
  const fine = matchMedia('(pointer: fine)').matches;
  const big = matchMedia('(max-width: 820px), (pointer: coarse)');
  const rowH = () => big.matches ? 58 : 42;

  const crumbs = h('nav', { class: 'fm-crumbs', 'aria-label': 'Путь' });
  const filter = h('input', { type: 'search', class: 'filter', placeholder: 'Фильтр…', 'aria-label': 'Фильтр по имени' });
  const head = h('div', { class: 'fm-row fm-head' });
  const list = h('div', { class: 'fm-list', role: 'list' });
  const note = h('div', { class: 'muted small fm-note' });
  const card = h('div', { class: 'card fm-card' }, h('div', { class: 'fm-tools' }, crumbs, filter), head, list, note);
  const trashBox = h('div', { class: 'hidden' });
  const pick = (attrs, tag) => h('input', { type: 'file', style: 'display:none', multiple: true, ...attrs, onchange: e => { fmUploads.add(path, [...e.target.files].map(file => ({ file, rel: tag ? file.webkitRelativePath : file.name }))); e.target.value = ''; } });
  const pickFiles = pick({}), pickDir = pick({ webkitdirectory: '' }, true), pickPhoto = pick({ accept: 'image/*', capture: 'environment' });
  const upBtn = h('button', { class: 'primary fm-wide', onclick: () => pickFiles.click() }, icon('upload', 16), 'Загрузить');
  const newBtn = h('button', { class: 'fm-wide', onclick: e => createMenu(e.currentTarget) }, icon('plus', 16), 'Создать');
  const trashBtn = h('button', { class: 'iconbtn', title: 'Корзина', 'aria-label': 'Корзина', onclick: () => goTo('files/' + FM_TRASH) }, icon('trash', 19));
  const viewBtn = h('button', { class: 'iconbtn', title: 'Вид и настройки', 'aria-label': 'Вид и настройки', onclick: e => viewMenu(e.currentTarget) }, icon('sliders', 19));
  const fab = h('button', { class: 'primary fm-fab', 'aria-label': 'Добавить', onclick: e => createMenu(e.currentTarget, true) }, icon('plus', 24));
  const ph = pageHead('Файлы', '', trashBtn, viewBtn, newBtn, upBtn);
  ph.classList.add('fm-page-h');
  main.append(ph, card, trashBox, fab, pickFiles, pickDir, pickPhoto);
  main.classList.add('fm-main');

  const full = e => e.root ? e.name : fmJoin(path, e.name);
  const chosen = () => entries.filter(e => sel.has(e.name));
  const paths = es => es.map(full);

  // ---------- отрисовка ----------
  function drawHead() {
    const p = fmPrefs.get();
    const col = (key, label, cls) => h('button', { class: 'fm-sort ' + (cls || ''), 'aria-label': 'Сортировать: ' + label, onclick: () => { fmPrefs.set({ sort: key, desc: p.sort === key ? !p.desc : key !== 'name' }); apply(); } }, label, p.sort === key ? (p.desc ? ' ▼' : ' ▲') : '');
    const all = h('input', { type: 'checkbox', 'aria-label': 'Выбрать всё', checked: view.length && sel.size >= view.length, onchange: e => { sel = new Set(e.target.checked ? view.map(x => x.name) : []); paint(); } });
    head.replaceChildren(h('label', { class: 'fm-check' }, all), h('span'), col('name', 'Имя'), col('size', 'Размер', 'fm-size'), col('mod', 'Изменён', 'fm-date'), h('span', { class: 'fm-perms' }, 'Права'), h('span', { class: 'fm-owner' }, 'Владелец'), h('span'));
    head.classList.toggle('hidden', !path || !view.length);
  }
  function apply() {
    const p = fmPrefs.get(), q = filter.value.trim().toLowerCase(), dir = p.desc ? -1 : 1;
    view = entries.filter(e => (p.hidden || !e.name.startsWith('.')) && (!q || e.name.toLowerCase().includes(q)));
    const key = { size: (a, b) => (a.is_dir ? 0 : a.size) - (b.is_dir ? 0 : b.size), mod: (a, b) => a.t - b.t, type: (a, b) => fmCmp(fmExt(a.name), fmExt(b.name)) }[p.sort];
    view.sort((a, b) => (b.is_dir - a.is_dir) || ((key ? key(a, b) : fmCmp(a.name, b.name)) * dir) || fmCmp(a.name, b.name));
    const names = new Set(view.map(e => e.name));
    sel = new Set([...sel].filter(n => names.has(n))); // скрытое фильтром не должно попасть под удаление
    anchor = cursor = -1;
    drawHead(); rows(true); paint();
    const dirs = view.filter(e => e.is_dir).length;
    note.classList.toggle('hidden', !path);
    note.textContent = !path ? '' : !view.length ? (entries.length ? 'Ничего не найдено' : 'Каталог пуст. Перетащите сюда файлы или нажмите «Загрузить».') :
      [dirs ? fmPlural(dirs, 'каталог', 'каталога', 'каталогов') : '', view.length - dirs ? fmPlural(view.length - dirs, 'файл', 'файла', 'файлов') + ', ' + fmtBytes(view.reduce((s, e) => s + (e.is_dir ? 0 : e.size), 0)) : ''].filter(Boolean).join(' · ');
  }
  function row(e, i) {
    const kind = fmKind(e), day = e.mod ? fmtDate(e.mod).slice(0, -3) : '';
    return h('div', { class: 'fm-row' + (e.name.startsWith('.') ? ' dim' : ''), role: 'listitem', 'data-i': i, 'data-name': e.name, 'data-drop': e.is_dir && !e.broken ? full(e) : null, draggable: fine && !e.root ? 'true' : null, style: `top:${i * rowH()}px;height:${rowH()}px` },
      e.root ? h('span') : h('label', { class: 'fm-check' }, h('input', { type: 'checkbox', 'aria-label': 'Выбрать ' + e.name })),
      h('span', { class: 'fm-ico ' + kind }, icon(e.link && !e.is_dir ? 'link' : kind, 20)),
      h('span', { class: 'fm-name' }, h('a', { href: e.is_dir ? '#' + fmHash(full(e)) : '#', class: 'ellipsis', draggable: 'false', title: e.name }, e.name),
        e.link ? h('span', { class: 'small ellipsis ' + (e.broken ? 'fm-broken' : 'muted') }, (e.broken ? '⚠ → ' : '→ ') + e.link) : null,
        e.root ? null : h('span', { class: 'fm-meta muted small ellipsis' }, (e.is_dir ? '' : fmtBytes(e.size) + ' · ') + day)),
      h('span', { class: 'fm-size muted small' }, e.root || e.is_dir ? '' : fmtBytes(e.size)), h('span', { class: 'fm-date muted small' }, day),
      h('span', { class: 'fm-perms mono small muted', title: e.mode }, e.perm), h('span', { class: 'fm-owner small muted ellipsis' }, e.user === e.group ? e.user : e.user && e.user + ':' + e.group),
      e.root ? h('span') : h('button', { class: 'iconbtn fm-more', 'aria-label': 'Действия: ' + e.name }, icon('more', 18)));
  }
  // большие каталоги рисуются окном вокруг видимой части
  function rows(force) {
    const n = view.length, H = rowH(), top = -list.getBoundingClientRect().top;
    const a = n <= 300 ? 0 : Math.max(0, Math.min(n, Math.floor(top / H)) - 15), b = n <= 300 ? n : Math.min(n, Math.ceil((top + innerHeight) / H) + 15);
    if (!force && a === first && b === last) return;
    first = a; last = b;
    list.style.height = n * H + 'px';
    list.replaceChildren(...view.slice(a, b).map((e, k) => row(e, a + k)));
    marks();
  }
  function marks() {
    list.querySelectorAll('.fm-row').forEach(r => { const on = sel.has(r.dataset.name); r.classList.toggle('sel', on); r.classList.toggle('cur', +r.dataset.i === cursor); const c = r.querySelector('input'); if (c) c.checked = on; });
  }
  function paint() {
    marks();
    const all = head.querySelector('input'); if (all) { all.checked = view.length > 0 && sel.size >= view.length; all.indeterminate = sel.size > 0 && sel.size < view.length; }
    main.classList.toggle('selecting', sel.size > 0);
    document.body.classList.toggle('fm-selecting', sel.size > 0);
    const bar = fmDock().bar, c = fmClip.get(), es = chosen();
    const act = (label, run, cls) => h('button', { class: 'sm ' + (cls || ''), onclick: guard(run) }, label);
    if (sel.size) {
      const size = es.reduce((s, e) => s + (e.is_dir ? 0 : e.size), 0);
      bar.replaceChildren(h('div', { class: 'card fm-act' }, h('div', { class: 'row' }, h('button', { class: 'iconbtn', 'aria-label': 'Снять выделение', onclick: clear }, '✕'), h('b', {}, 'Выбрано ' + sel.size), size ? h('span', { class: 'muted small' }, fmtBytes(size)) : null,
        h('button', { class: 'sm fm-all', onclick: () => { sel = new Set(view.map(x => x.name)); paint(); } }, 'Все')),
        h('div', { class: 'row fm-acts' }, act('Копировать', () => take('copy', es)), act('Вырезать', () => take('move', es)), act('Скачать', () => download(es), 'fm-get'), act('Удалить', () => remove(es), 'danger'),
          h('button', { class: 'sm', onclick: e => { const r = e.currentTarget.getBoundingClientRect(); entryMenu(es, { x: r.left, y: r.top - 260 }); } }, 'Ещё'))));
    } else if (c && c.paths.length) {
      const here = path && path !== FM_TRASH;
      bar.replaceChildren(h('div', { class: 'card fm-act' }, h('span', {}, (c.mode === 'copy' ? 'Копировать: ' : 'Перенести: ') + (c.paths.length === 1 ? fmBase(c.paths[0]) : fmObjects(c.paths.length))),
        h('div', { class: 'row' }, h('button', { class: 'primary sm', disabled: !here, onclick: guard(paste) }, 'Вставить сюда'), h('button', { class: 'sm', onclick: () => { fmClip.set(null); paint(); } }, 'Отмена'))));
    } else bar.replaceChildren();
  }
  const clear = () => { sel.clear(); paint(); };

  // ---------- переходы ----------
  function drawCrumbs() {
    const root = roots.filter(r => path === r || path.startsWith(r + '/')).sort((a, b) => b.length - a.length)[0];
    const up = path && h('a', { class: 'iconbtn', href: '#' + (path === root ? 'files' : fmHash(fmParent(path))), 'aria-label': 'На уровень выше', title: 'На уровень выше', 'data-drop': path === root ? null : fmParent(path) }, icon('up', 17));
    const parts = [h('a', { href: '#files' }, 'Каталоги')];
    if (root) {
      parts.push(h('a', { href: '#' + fmHash(root), 'data-drop': root }, root));
      path.slice(root.length).split('/').filter(Boolean).reduce((p, s) => { p = fmJoin(p, s); parts.push(h('a', { href: '#' + fmHash(p), 'data-drop': p }, s)); return p; }, root);
    }
    parts[parts.length - 1].classList.add('here');
    crumbs.replaceChildren(up || '', h('div', { class: 'fm-trail' }, parts.flatMap((p, i) => i ? [h('span', { class: 'muted' }, '›'), p] : [p])));
    const t = crumbs.lastChild; t.scrollLeft = t.scrollWidth;
  }
  async function load(p, keep) {
    const my = ++seq;
    if (p === '/' + FM_TRASH || p === FM_TRASH) return showTrash(my);
    let r;
    try { r = await api('GET', '/files?path=' + encodeURIComponent(p)); } catch (e) {
      if (my !== seq || !main.isConnected) return;
      if (!p) throw e;
      if (!roots.length) roots = (await api('GET', '/files')).roots;
      const up = roots.some(x => p.startsWith(x + '/')) ? fmParent(p) : '';
      toast(e.message, true);
      history.replaceState(null, '', '#' + (up ? fmHash(up) : 'files')); // каталог удалили снаружи — поднимаемся
      return load(up);
    }
    if (my !== seq || !main.isConnected) return;
    trashBox.classList.add('hidden'); card.classList.remove('hidden');
    conf = r; roots = r.roots;
    const moved = path !== r.path;
    path = r.path;
    entries = path ? r.entries.map(e => ({ ...e, t: Date.parse(e.mod) })) : roots.map(name => ({ name, is_dir: true, root: true }));
    if (!keep) { filter.value = ''; sel.clear(); if (moved) scrollTo(0, 0); }
    for (const b of [upBtn, newBtn, fab]) b.classList.toggle('hidden', !path);
    filter.classList.toggle('hidden', !path);
    if (moved || !keep) drawCrumbs();
    apply();
    if (r.truncated) note.textContent = 'Показаны первые ' + entries.length + ' записей: каталог слишком большой. ' + note.textContent;
    document.title = (path ? fmBase(path) : 'Файлы') + ' — GoServerPanel';
  }
  const reload = () => path === FM_TRASH ? load(FM_TRASH) : load(path, true);
  const open = e => { if (e.broken) return toast('Цель ссылки недоступна: ' + e.link, true); if (e.is_dir) goTo(fmHash(full(e))); else if (e.special) props(e); else if (fmIsArchive(e)) fmArchiveView(full(e), path); else edit(e); };

  // ---------- действия ----------
  const take = (mode, es) => { fmClip.set({ mode, paths: paths(es) }); sel.clear(); paint(); };
  async function paste() {
    const c = fmClip.get();
    if (!c || !path || path === FM_TRASH) return;
    if (await fmOp({ action: c.mode, paths: c.paths, dest: path })) { fmClip.set(null); paint(); }
  }
  const drop = (ps, dest, copy) => fmOp({ action: copy ? 'copy' : 'move', paths: ps, dest }).then(j => { if (j) clear(); });
  async function download(es) {
    let url = '/api/files/download?path=' + encodeURIComponent(full(es[0]));
    if (es.length > 1 || es[0].is_dir) url = '/api/files/bundle/' + (await api('POST', '/files/bundle', { paths: paths(es) })).token;
    const a = h('a', { href: url, download: '' }); document.body.append(a); a.click(); a.remove();
  }
  function ask(title, value, okLabel, fn) {
    const n = h('input', { value, autocapitalize: 'off', autocomplete: 'off', spellcheck: 'false' });
    const save = async () => { const v = n.value.trim(); if (!v || v.includes('/')) throw new Error('Введите имя без «/»'); await fn(v); };
    const m = modal(title, field('Имя', n), [{ label: 'Отмена' }, { label: okLabel, primary: true, onclick: save }]);
    n.addEventListener('keydown', e => { if (e.key === 'Enter') m.el.querySelector('button.primary').click(); });
    const dot = value.lastIndexOf('.'); n.setSelectionRange(0, dot > 0 ? dot : value.length);
  }
  const show = async name => { await load(path, true); const i = view.findIndex(e => e.name === name); if (i >= 0) { sel = new Set([name]); cursor = anchor = i; reveal(i); paint(); } };
  const create = dir => ask(dir ? 'Новый каталог' : 'Новый файл', '', 'Создать', async v => {
    await api('POST', '/files/create', { path: fmJoin(path, v), dir });
    if (dir) await show(v); else { await load(path, true); setTimeout(() => edit({ name: v }), 0); }
  });
  const rename = e => ask('Переименовать', e.name, 'Переименовать', async v => { await api('POST', '/files/rename', { from: full(e), to: fmJoin(path, v) }); await show(v); });
  function remove(es, forever) {
    if (!es.length) return;
    const what = es.length === 1 ? '«' + es[0].name + '»' : fmObjects(es.length), ps = paths(es);
    const run = action => async () => { await fmOp({ action, paths: ps }); clear(); };
    if (conf.trash && !forever) {
      return modal('Удалить ' + what + '?', h('p', {}, `Из корзины можно восстановить в течение ${fmPlural(conf.trash_days, 'дня', 'дней', 'дней')}. Удалённое навсегда вернуть нельзя.`),
        [{ label: 'Отмена' }, { label: 'Удалить навсегда', onclick: run('delete') }, { label: 'В корзину', primary: true, onclick: run('trash') }]);
    }
    modal('Удалить ' + what + ' навсегда?', h('p', {}, 'Восстановить будет нельзя.'), [{ label: 'Отмена' }, { label: 'Удалить навсегда', primary: true, onclick: run('delete') }]);
  }
  async function edit(e) {
    const p = full(e);
    let r;
    try { r = await api('GET', '/files/read?path=' + encodeURIComponent(p)); } catch (err) { if (!err.data) throw err; return props(e, err.message); }
    const ta = h('textarea', { spellcheck: 'false', autocapitalize: 'off', class: 'tall code' }); ta.value = r.content;
    let saved = ta.value;
    const put = async tag => { const text = ta.value; r.etag = (await api('PUT', '/files/write', { path: p, content: text, etag: tag })).etag; saved = text; toast('Сохранено'); };
    const save = async () => {
      try { await put(r.etag); } catch (err) {
        if (!err.data || !err.data.changed) throw err;
        modal('Файл изменился', h('p', {}, 'Пока файл был открыт, его изменил кто-то ещё. Перезаписать своей версией или открыть новую? Ваши правки при этом пропадут.'), [{ label: 'Отмена' },
          { label: 'Открыть новую', onclick: async () => { r = await api('GET', '/files/read?path=' + encodeURIComponent(p)); ta.value = saved = r.content; } }, { label: 'Перезаписать', primary: true, onclick: () => put('') }]);
      }
      return false;
    };
    ta.addEventListener('keydown', ev => { if ((ev.ctrlKey || ev.metaKey) && ev.code === 'KeyS') { ev.preventDefault(); guard(save)(); } });
    const m = modal(e.name, h('div', {}, h('p', { class: 'muted small mono wrap' }, p), ta), [{ label: 'Закрыть', onclick: () => {
      if (ta.value === saved) return true;
      confirmBox('Закрыть без сохранения?', () => m.close(), 'Закрыть'); return false;
    } }, { label: 'Сохранить', primary: true, sticky: true, onclick: save }], true);
    const gone = new MutationObserver(() => { if (!m.el.isConnected) { gone.disconnect(); if (main.isConnected) reload(); } }); gone.observe(document.body, { childList: true });
  }
  async function props(e, why) {
    const p = full(e), body = h('div', {}, 'Считаю…');
    modal(e.name, body, [{ label: 'Закрыть' }, e.is_dir || e.special || e.broken ? null : { label: 'Скачать', primary: true, onclick: () => download([e]) }].filter(Boolean));
    const s = await api('GET', '/files/stat?path=' + encodeURIComponent(p));
    const line = (k, v) => v ? h('tr', {}, h('td', { class: 'muted' }, k), h('td', { class: 'wrap' }, v)) : null;
    const hash = h('span', { class: 'mono small wrap' }, h('button', { class: 'sm', onclick: guard(async () => { hash.textContent = 'Считаю…'; try { hash.textContent = (await api('GET', '/files/stat?hash=1&path=' + encodeURIComponent(p))).sha256; } catch (err) { hash.textContent = err.message; } }) }, 'Посчитать'));
    body.replaceChildren(why ? h('div', { class: 'banner' }, why) : '', h('table', { class: 'fm-props' }, h('tbody', {}, line('Путь', h('span', { class: 'mono small' }, s.path)), line('Ссылка на', s.link),
      line('Размер', (s.partial ? 'больше ' : '') + fmtBytes(s.bytes) + (s.bytes >= 1024 ? ` (${s.bytes.toLocaleString('ru-RU')} байт)` : '')), s.is_dir ? line('Внутри', `файлов ${s.files}, каталогов ${Math.max(0, s.dirs - 1)}`) : null,
      line('Изменён', fmtDate(s.mod)), line('Права', h('span', { class: 'mono' }, s.perm + '  ' + s.mode)), line('Владелец', s.user + ':' + s.group), s.is_dir || s.special || s.link ? null : line('SHA-256', hash))));
  }
  function perms(es) {
    const dirs = es.filter(e => e.is_dir), fs = es.filter(e => !e.is_dir);
    const fm = fmModeField('Файлы', fs[0] ? fs[0].perm : '644'), dm = fmModeField('Каталоги', dirs[0] ? dirs[0].perm : '755');
    const rec = check('Применить ко всему внутри каталогов', false);
    const own = h('select', {}, h('option', { value: '' }, 'не менять (' + [...new Set(es.map(e => e.user))].join(', ') + ')'), [...new Set([conf.web_user, 'root'])].map(u => h('option', { value: u }, u)));
    const draw = () => { fm.el.classList.toggle('hidden', !fs.length && !rec.get()); };
    rec.input.addEventListener('change', draw); draw();
    modal('Права: ' + (es.length === 1 ? es[0].name : fmObjects(es.length)), h('div', {}, dirs.length ? rec.el : null, h('div', { class: 'fm-perms-grid' }, fm.el, dirs.length ? dm.el : null), field('Владелец', own),
      h('div', { class: 'chips' }, h('button', { class: 'sm', onclick: () => { fm.set('644'); dm.set('755'); } }, 'Обычные: 644 / 755'), h('button', { class: 'sm', onclick: () => { fm.set('600'); dm.set('700'); } }, 'Секретные: 600 / 700'),
        dirs.length ? h('button', { class: 'sm', title: 'Владелец — пользователь сайта, права 644 и 755 для всего содержимого', onclick: () => { fm.set('644'); dm.set('755'); own.value = conf.web_user; rec.input.checked = true; draw(); } }, 'Исправить права сайта') : null)),
      [{ label: 'Отмена' }, { label: 'Применить', primary: true, onclick: async () => {
        const r = rec.get();
        await fmOp({ action: 'perms', paths: paths(es), file_mode: fs.length || r ? fm.get() : '', dir_mode: dirs.length ? dm.get() : '', owner: own.value, recursive: r }); clear();
      } }]);
  }

  // ---------- меню ----------
  function entryMenu(es, at) {
    if (!es.length) return;
    const one = es.length === 1 && es[0];
    fmMenu(one ? one.name : 'Выбрано ' + es.length, [
      one && { label: one.is_dir || fmIsArchive(one) ? 'Открыть' : 'Редактировать', icon: one.is_dir ? 'folder' : fmIsArchive(one) ? 'archive' : 'code', key: fine ? 'Enter' : '', run: () => open(one), disabled: one.broken },
      { label: es.length > 1 || one.is_dir ? 'Скачать архивом' : 'Скачать', run: () => download(es), disabled: one && (one.broken || one.special) },
      one && !main.classList.contains('selecting') ? { label: 'Выделить', run: () => { sel = new Set([one.name]); paint(); } } : null, '-',
      { label: 'Копировать', key: fine ? 'Ctrl C' : '', run: () => take('copy', es) }, { label: 'Вырезать', key: fine ? 'Ctrl X' : '', run: () => take('move', es) },
      { label: 'Дублировать', run: async () => { await fmOp({ action: 'copy', paths: paths(es), dest: path }); clear(); } },
      one && { label: 'Переименовать', key: fine ? 'F2' : '', run: () => rename(one) }, '-',
      es.every(fmIsArchive) ? { label: 'Распаковать…', icon: 'archive', run: () => fmUnpack(paths(es), path, null, clear) } : null, { label: 'Создать архив…', icon: 'archive', run: () => fmPack(paths(es), path, clear) }, '-',
      { label: 'Права и владелец', run: () => perms(es) }, one && { label: 'Свойства', run: () => props(one) }, '-',
      { label: 'Удалить', icon: 'trash', danger: true, key: fine ? 'Del' : '', run: () => remove(es) }], at);
  }
  const createItems = () => [{ label: 'Новый каталог', icon: 'folder', run: () => create(true) }, { label: 'Новый файл', icon: 'file', run: () => create(false) }, fine ? { label: 'Загрузить каталог', icon: 'upload', run: () => pickDir.click() } : null];
  function createMenu(el, all) {
    const r = el.getBoundingClientRect();
    fmMenu('Добавить', [all && { label: 'Загрузить файлы', icon: 'upload', run: () => pickFiles.click() }, all && !fine && { label: 'Сделать фото', icon: 'image', run: () => pickPhoto.click() }, ...createItems()], all ? { x: r.right - 240, y: r.top - 240 } : fmUnder(el));
  }
  function viewMenu(el) {
    const p = fmPrefs.get(), sort = (k, label) => ({ label, on: p.sort === k, run: () => { fmPrefs.set({ sort: k, desc: p.sort === k ? !p.desc : k === 'size' || k === 'mod' }); apply(); } });
    fmMenu('Вид', [sort('name', 'По имени'), sort('size', 'По размеру'), sort('mod', 'По дате'), sort('type', 'По типу'), '-',
      { label: 'Скрытые файлы', on: p.hidden, run: () => { fmPrefs.set({ hidden: !p.hidden }); apply(); } }, { label: 'Обновить', run: reload }, '-', { label: 'Настройки корзины', icon: 'trash', run: settings }], fmUnder(el));
  }
  async function settings() {
    const t = await api('GET', '/files/trash');
    const on = check('Использовать корзину', t.trash), days = h('input', { type: 'number', min: 1, max: 365, value: t.trash_days });
    modal('Настройки корзины', h('div', {}, on.el, h('p', { class: 'muted small' }, 'Включена: при удалении панель спрашивает, убрать файлы в корзину или удалить навсегда. Отключена: файлы удаляются сразу после подтверждения.'),
      field('Хранить, дней', days, 'Потом файлы удаляются автоматически. Место на диске до этого не освобождается.')), [{ label: 'Отмена' }, { label: 'Сохранить', primary: true, onclick: async () => {
      await api('PUT', '/files/settings', { trash: on.get(), trash_days: +days.value });
      toast('Сохранено'); await reload();
      if (!on.get() && t.items.length) confirmBox(`В корзине осталось: ${fmObjects(t.items.length)}. Очистить её сейчас?`, async () => { await api('DELETE', '/files/trash'); toast('Корзина очищена'); await reload(); }, 'Очистить');
    } }]);
  }

  // ---------- корзина ----------
  async function showTrash(my) {
    const t = await api('GET', '/files/trash');
    if (my !== seq || !main.isConnected) return;
    path = FM_TRASH; entries = []; view = []; conf = { ...conf, trash: t.trash, trash_days: t.trash_days }; sel.clear(); paint();
    card.classList.add('hidden'); trashBox.classList.remove('hidden');
    for (const b of [upBtn, newBtn, fab]) b.classList.add('hidden');
    const restore = it => guard(async () => {
      let decision = '';
      for (;;) {
        try { await api('POST', '/files/trash/' + it.id + '/restore', { decision }); break; } catch (e) {
          if (!e.data || !e.data.conflicts) throw e;
          const c = e.data.conflicts[0], a = await fmAsk({ ...c, options: c.options.filter(o => o !== 'skip') }, 0);
          if (!a) return;
          decision = a.decision;
        }
      }
      toast('Восстановлено: ' + it.path); load(FM_TRASH);
    });
    trashBox.replaceChildren(h('div', { class: 'card' },
      h('div', { class: 'row sp gap-b' }, h('div', { class: 'row' }, h('a', { class: 'btn sm', href: '#files' }, '← К файлам'), h('h2', { class: 'fm-h' }, 'Корзина')), h('div', { class: 'row' }, h('button', { class: 'sm', onclick: guard(settings) }, 'Настройки'),
        t.items.length ? h('button', { class: 'sm danger', onclick: () => confirmBox('Очистить корзину? Восстановить файлы будет нельзя.', async () => { await api('DELETE', '/files/trash'); load(FM_TRASH); }, 'Очистить') }, 'Очистить') : null)),
      h('p', { class: 'muted small' }, t.trash ? `Файлы хранятся ${fmPlural(t.trash_days, 'день', 'дня', 'дней')}, потом удаляются. Сейчас занято ${fmtBytes(t.items.reduce((s, i) => s + i.size, 0))}.` : 'Корзина отключена: новые файлы удаляются сразу.'),
      table(['Имя', 'Удалён', 'Размер', ''], t.items.map(it => h('tr', { 'data-name': it.name }, h('td', { class: 'wrap' }, h('b', {}, it.name), h('div', { class: 'muted small mono wrap' }, it.path)), h('td', { class: 'small muted' }, fmtDate(it.time)), h('td', { class: 'small muted' }, fmtBytes(it.size)),
        actionsCell(h('button', { class: 'sm', onclick: restore(it) }, 'Восстановить'), h('button', { class: 'sm danger', onclick: () => confirmBox('Удалить «' + it.name + '» навсегда?', async () => { await api('DELETE', '/files/trash/' + it.id); load(FM_TRASH); }) }, 'Удалить')))), 'Корзина пуста')));
    document.title = 'Корзина — GoServerPanel';
  }

  // ---------- мышь и касание ----------
  const at = e => { const r = e.target.closest && e.target.closest('.fm-list > .fm-row'); return r ? { el: r, i: +r.dataset.i, e: view[+r.dataset.i] } : null; };
  const toggle = i => { const n = view[i].name; if (sel.has(n)) sel.delete(n); else sel.add(n); anchor = cursor = i; paint(); };
  const range = (i, add) => { const [a, b] = [Math.min(anchor < 0 ? i : anchor, i), Math.max(anchor < 0 ? i : anchor, i)]; if (!add) sel.clear(); for (let k = a; k <= b; k++) sel.add(view[k].name); cursor = i; if (anchor < 0) anchor = i; paint(); };
  let press = 0, skipClick = false, start = null;
  const unpress = () => { clearTimeout(press); press = 0; };
  list.addEventListener('pointerdown', e => {
    touch = e.pointerType !== 'mouse'; skipClick = false; unpress();
    const r = at(e);
    if (!touch || !r || r.e.root || e.target.closest('.fm-more')) return;
    start = e;
    press = setTimeout(() => { press = 0; skipClick = true; if (navigator.vibrate) navigator.vibrate(15); if (view[r.i] === r.e) toggle(r.i); }, 450);
  });
  list.addEventListener('pointermove', e => { if (press && start && Math.hypot(e.clientX - start.clientX, e.clientY - start.clientY) > 10) unpress(); });
  for (const t of ['pointerup', 'pointercancel', 'pointerleave']) list.addEventListener(t, unpress);
  list.addEventListener('click', e => {
    const r = at(e); if (!r) return;
    if (skipClick) { e.preventDefault(); skipClick = false; return; }
    if (e.target.closest('.fm-more')) { const b = e.target.closest('.fm-more'); return entryMenu(sel.has(r.e.name) ? chosen() : [r.e], fmUnder(b)); }
    if (e.target.closest('.fm-check')) { e.preventDefault(); return setTimeout(() => e.shiftKey ? range(r.i, true) : toggle(r.i)); } // после отмены клика флажок вернётся сам
    const link = e.target.closest('a');
    if (link && !touch && (e.ctrlKey || e.metaKey) && r.e.is_dir) return; // новая вкладка
    e.preventDefault();
    if (r.e.root) return open(r.e);
    if (touch) return sel.size ? toggle(r.i) : guard(open)(r.e);
    if (link && !e.shiftKey && !e.ctrlKey) return guard(open)(r.e);
    if (e.shiftKey) return range(r.i, e.ctrlKey || e.metaKey);
    if (e.ctrlKey || e.metaKey) return toggle(r.i);
    sel = new Set([r.e.name]); anchor = cursor = r.i; paint();
  });
  list.addEventListener('dblclick', e => { const r = at(e); if (r && !touch && !r.e.root && !e.target.closest('a, button, label')) guard(open)(r.e); });
  card.addEventListener('contextmenu', e => {
    if (e.target.closest('input')) return;
    e.preventDefault();
    if (touch) return; // долгое нажатие выделяет
    const r = at(e);
    if (r && r.e.root) return;
    if (!r) { if (path) fmMenu('', [{ label: 'Вставить', key: 'Ctrl V', disabled: !fmClip.get(), run: paste }, '-', ...createItems()], { x: e.clientX, y: e.clientY }); return; }
    if (!sel.has(r.e.name)) { sel = new Set([r.e.name]); anchor = cursor = r.i; paint(); }
    entryMenu(chosen(), { x: e.clientX, y: e.clientY });
  });

  // ---------- перетаскивание ----------
  const TYPE = 'application/x-gsp-files';
  const ours = e => e.dataTransfer.types.includes(TYPE), outside = e => e.dataTransfer.types.includes('Files') && !ours(e);
  const unmark = () => main.querySelectorAll('.drop').forEach(x => x.classList.remove('drop'));
  list.addEventListener('dragstart', e => {
    const r = at(e); if (!r || r.e.root) return;
    if (!sel.has(r.e.name)) { sel = new Set([r.e.name]); paint(); }
    e.dataTransfer.setData(TYPE, JSON.stringify(paths(chosen()))); e.dataTransfer.effectAllowed = 'copyMove';
  });
  card.addEventListener('dragover', e => {
    const t = e.target.closest('[data-drop]');
    if (!path || !(outside(e) || (ours(e) && t))) return unmark();
    e.preventDefault(); unmark(); (t || card).classList.add('drop');
    e.dataTransfer.dropEffect = outside(e) || e.ctrlKey ? 'copy' : 'move';
  });
  card.addEventListener('dragleave', e => { if (!card.contains(e.relatedTarget)) unmark(); });
  card.addEventListener('drop', guard(async e => {
    unmark(); const t = e.target.closest('[data-drop]'), dest = t ? t.dataset.drop : path;
    if (!path) return;
    if (ours(e)) { e.preventDefault(); const ps = JSON.parse(e.dataTransfer.getData(TYPE)); if (t && !ps.includes(dest)) await drop(ps, dest, e.ctrlKey); return; }
    if (outside(e)) { e.preventDefault(); fmUploads.add(dest, await fmDropped(e.dataTransfer)); }
  }));

  // ---------- клавиши ----------
  const reveal = i => { const y = list.getBoundingClientRect().top + i * rowH(); if (y < 130) scrollBy(0, y - 130); else if (y + rowH() > innerHeight - 110) scrollBy(0, y + rowH() - innerHeight + 110); rows(); };
  const keys = e => {
    if (document.querySelector('.overlay') || e.target.closest('input:not([type=checkbox]), textarea, select') || path === FM_TRASH) return;
    const mod = e.ctrlKey || e.metaKey, es = chosen(), go = f => { e.preventDefault(); guard(f)(); };
    if (mod && !e.shiftKey && !e.altKey) {
      if (e.code === 'KeyA' && path) return go(() => { sel = new Set(view.map(x => x.name)); paint(); });
      if (e.code === 'KeyC' && es.length && !String(getSelection())) return go(() => take('copy', es));
      if (e.code === 'KeyX' && es.length) return go(() => take('move', es));
      if (e.code === 'KeyV' && fmClip.get()) return go(paste);
      return;
    }
    if (e.altKey || mod) return;
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      if (!view.length) return;
      const i = Math.max(0, Math.min(view.length - 1, cursor < 0 ? 0 : cursor + (e.key === 'ArrowDown' ? 1 : -1)));
      return go(() => { if (view[i].root) cursor = i; else if (e.shiftKey) range(i); else { sel = new Set([view[i].name]); anchor = cursor = i; } reveal(i); paint(); });
    }
    if (e.key === 'Enter' && cursor >= 0 && !e.target.closest('button, a')) return go(() => open(view[cursor]));
    if (e.key === 'Backspace' && path) return go(() => goTo(roots.includes(path) ? 'files' : fmHash(fmParent(path))));
    if (e.key === 'F2' && es.length === 1) return go(() => rename(es[0]));
    if (e.key === 'F4' && es.length === 1 && !es[0].is_dir) return go(() => edit(es[0]));
    if (e.key === 'Delete' && es.length) return go(() => remove(es, e.shiftKey));
    if (e.key === '/' && path) return go(() => filter.focus());
    if (e.key === 'Escape' && sel.size) return go(clear);
  };
  const pasted = e => { if (path && path !== FM_TRASH && !document.querySelector('.overlay') && e.clipboardData.files.length) fmUploads.add(path, [...e.clipboardData.files].map(file => ({ file, rel: file.name === 'image.png' ? 'снимок-' + new Date().toISOString().slice(0, 19).replace(/[T:]/g, '-') + '.png' : file.name }))); };
  let raf = 0;
  const scrolled = () => { if (!raf) raf = requestAnimationFrame(() => { raf = 0; rows(); }); };
  const resized = () => rows(true);
  const changed = guard(async () => { if (!document.querySelector('.overlay:not(.fm-menu) textarea')) await reload(); });
  filter.addEventListener('input', apply);
  filter.addEventListener('keydown', e => { if (e.key === 'Escape') { filter.value = ''; apply(); filter.blur(); } });
  document.addEventListener('keydown', keys); document.addEventListener('paste', pasted);
  addEventListener('scroll', scrolled, { passive: true }); addEventListener('resize', resized); addEventListener('gsp-files', changed);
  filesNav = p => guard(load)(decode(p));
  cleanups.push(() => {
    filesNav = null; seq++; unpress();
    document.removeEventListener('keydown', keys); document.removeEventListener('paste', pasted);
    removeEventListener('scroll', scrolled); removeEventListener('resize', resized); removeEventListener('gsp-files', changed);
    document.body.classList.remove('fm-selecting'); fmDock().bar.replaceChildren();
  });
  function decode(p) { try { return p.split('/').map(decodeURIComponent).join('/').replace(/(.)\/$/, '$1').replace(/^\/$/, ''); } catch (e) { return ''; } }
  await load(decode(rest || ''));
}
