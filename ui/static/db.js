'use strict';
// Базы данных: дерево, обзор, структура. Таблица данных — в dbgrid.js.

const DB_ENG = { mysql: 'MySQL / MariaDB', postgres: 'PostgreSQL' };
const DB_TYPES = [['table', 'Таблицы'], ['foreign', 'Внешние таблицы'], ['view', 'Представления'], ['matview', 'Материализованные'], ['procedure', 'Процедуры'], ['function', 'Функции'], ['event', 'События'], ['sequence', 'Последовательности'], ['enum', 'Типы']];
const DB_ICON = { table: 'table', foreign: 'table', view: 'eye', matview: 'eye', procedure: 'code', function: 'code', event: 'clock', sequence: 'hash', schema: 'layers', enum: 'tag' };
const DB_ICONS = {
  pencil: '<path d="M4 20l1-4L16 5l3 3L8 19z"/>',
  wand: '<path d="M4 20L15 9M14 4v3M12.5 5.5h3M19 9v3M17.5 10.5h3M19 3v2M18 4h2"/>',
  table: '<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M3 10h18M3 15h18M9 10v10"/>',
  eye: '<path d="M2 12s3.6-6.5 10-6.5S22 12 22 12s-3.6 6.5-10 6.5S2 12 2 12z"/><circle cx="12" cy="12" r="2.8"/>',
  clock: '<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3.5 2"/>',
  hash: '<path d="M9 4L7 20M17 4l-2 16M4 9h16M3.5 15h16"/>',
  layers: '<path d="M12 3l9 5-9 5-9-5z"/><path d="M3 13l9 5 9-5"/>',
  key: '<circle cx="8" cy="15" r="4"/><path d="M11 12l8-8M16 7l3 3"/>',
  filter: '<path d="M4 5h16l-6 8v6l-4-2v-4z"/>',
  columns: '<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M9 4v16M15 4v16"/>',
  refresh: '<path d="M20 11a8 8 0 10-2.3 6.3M20 4v7h-7"/>',
  open: '<path d="M14 4h6v6M20 4l-8 8M10 4H6a2 2 0 00-2 2v12a2 2 0 002 2h12a2 2 0 002-2v-4"/>',
  dots: '<path d="M5 12h.01M12 12h.01M19 12h.01"/>',
  play: '<path d="M7 4l13 8-13 8z"/>',
  star: '<path d="M12 3l2.7 5.6 6.1.9-4.4 4.3 1 6.1-5.4-2.9-5.4 2.9 1-6.1L3.2 9.500l6.1-.9z"/>',
  tag: '<path d="M4 4h8l9 9-8 8-9-9z"/><circle cx="8.5" cy="8.5" r="1.3"/>',
  expand: '<path d="M4 9V4h5M20 9V4h-5M4 15v5h5M20 15v5h-5"/>',
  copy: '<rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V6a2 2 0 00-2-2H6a2 2 0 00-2 2v8a2 2 0 002 2h2"/>',
};
const dbPrefs = {
  get() { let v = {}; try { v = JSON.parse(localStorage.getItem('gsp-db')) || {}; } catch (e) { /* повреждённые настройки */ } return { sys: false, size: 50, tree: true, ...v }; },
  set(v) { try { localStorage.setItem('gsp-db', JSON.stringify({ ...this.get(), ...v })); } catch (e) { /* хранилище переполнено: настройка не запомнится */ } },
};
let dbServers = []; // удалённые серверы. Подключение (c) — «mysql», «postgres» или номер удалённого: им начинаются адреса и ключи всех списков
const dbRemote = c => dbServers.find(s => s.id === c);
const dbEngOf = c => (dbRemote(c) || {}).engine || (c === 'postgres' ? c : 'mysql');
const dbCache = { dbs: {}, objs: {} }; // списки помнятся до перезагрузки: дерево и Ctrl+K открываются сразу
let dbNav = null;

const dbNum = n => String(n).replace(/\B(?=(\d{3})+(?!\d))/g, ' ');
const dbEst = n => n < 0 ? '' : '≈ ' + dbNum(n);
const dbCmp = (a, b) => a.localeCompare(b, 'ru', { numeric: true, sensitivity: 'base' });
const dbQ = o => Object.entries(o).filter(([, v]) => v).map(([k, v]) => k + '=' + encodeURIComponent(v)).join('&');
const dbCopy = async text => { try { await navigator.clipboard.writeText(text); toast('Скопировано'); } catch (e) { toast('Браузер не разрешил копирование', true); } };

// Адрес: #db/подключение/база/таблица/вкладка; в PostgreSQL перед таблицей схема. Служебные части начинаются с «:» — в именах этот знак закодирован.
function dbHash(c, r, tab, query) {
  const eng = dbEngOf(c); let s = 'db/' + c;
  if (r && r.db) s += '/' + encodeURIComponent(r.db);
  if (r && r.page) s += '/:' + r.page;
  if (r && r.name) {
    if (eng === 'postgres') s += '/' + encodeURIComponent(r.schema);
    s += '/' + (r.type && !dbIsTable(r.type) ? ':' + r.type + ':' + (r.id || '') + ':' : '') + encodeURIComponent(r.name);
  }
  if (tab) s += '/' + tab;
  return s + (query ? '?q=' + encodeURIComponent(JSON.stringify(query)) : '');
}
const dbQuote = (eng, n) => (eng === 'mysql' ? /^[A-Za-z_][\w$]*$/ : /^[a-z_][\w$]*$/).test(n) && !DB_RESERVED.has(n.toLowerCase()) ? n : eng === 'mysql' ? '`' + n.replace(/`/g, '``') + '`' : '"' + n.replace(/"/g, '""') + '"';
const dbName = (eng, r) => (r.schema && r.schema !== 'public' ? dbQuote(eng, r.schema) + '.' : '') + dbQuote(eng, r.name);
const dbIsTable = t => ['table', 'foreign', 'view', 'matview'].includes(t);
function dbParse(rest) {
  const [path, q] = rest.replace(/^\//, '').split('?q=');
  const dec = s => { try { return decodeURIComponent(s || ''); } catch (e) { return ''; } };
  const p = path.split('/'), c = p.shift() || 'mysql', eng = dbEngOf(c), out = { c, eng, db: '', schema: '', name: '', type: '', id: '', tab: '', page: '', query: null };
  if (p[0] && p[0][0] === ':') { out.page = p[0].slice(1); if (q) try { out.query = JSON.parse(dec(q)); } catch (e) { /* испорченная ссылка */ } return out; }
  out.db = dec(p.shift());
  if (/^:[a-z]+$/.test(p[0] || '')) { out.page = p[0].slice(1); if (q) try { out.query = JSON.parse(dec(q)); } catch (e) { /* испорченная ссылка */ } return out; }
  if (eng === 'postgres') out.schema = dec(p.shift());
  const n = p.shift() || '', m = /^:(\w+):(\d*):(.*)$/.exec(n);
  if (m) [out.type, out.id, out.name] = [m[1], m[2], dec(m[3])]; else out.name = dec(n);
  out.tab = p.shift() || '';
  if (q) try { out.query = JSON.parse(dec(q)); } catch (e) { /* испорченная ссылка: открываем без условий */ }
  return out;
}
const dbRef = c => ({ db: c.db, schema: c.schema || undefined, name: c.name });

// Ctrl+K: базы и таблицы тех баз, которые уже открывались
async function dbPalette(add) {
  const st = await api('GET', '/db').catch(() => ({}));
  await Promise.all(Object.keys(DB_ENG).map(async eng => {
    if (!st[eng]?.installed) return;
    const dbs = dbCache.dbs[eng] || await api('GET', `/dbx/${eng}/databases`).catch(() => []);
    for (const d of dbs) if (!d.system) add('База: ' + d.name, DB_ENG[eng], () => goTo(dbHash(eng, { db: d.name })));
  }));
  for (const [k, objs] of Object.entries(dbCache.objs)) {
    const i = k.indexOf('/'), c = k.slice(0, i), db = k.slice(i + 1), far = dbRemote(c);
    for (const o of objs) if (dbIsTable(o.type)) add('Таблица: ' + o.name, far ? far.name + ' › ' + db : db, () => goTo(dbHash(c, { ...o, db })));
  }
}

// ---------- дерево ----------
function dbTree(ctx) {
  const find = h('input', { type: 'search', class: 'db-find', placeholder: 'Найти таблицу…', 'aria-label': 'Найти в дереве', autocomplete: 'off' });
  const list = h('div', { class: 'fm-tree', role: 'tree' }), el = h('div', {}, find, list), open = new Set(), closed = new Set();
  let cur = {};
  const row = (depth, o) => h('div', { class: 'db-node' }, h('button', {
    class: 'fm-node' + (o.on ? ' on' : ''), role: 'treeitem', style: `padding-left:${6 + depth * 14}px`, title: o.title || o.label, 'aria-expanded': o.open == null ? null : String(o.open),
    onclick: guard(async e => { if (o.toggle && (!o.go || e.target.closest('.fm-arrow'))) await o.toggle(); else o.go(); }),
  }, h('span', { class: 'fm-arrow' + (o.open ? ' open' : '') }, o.open == null ? '' : '›'), o.icon ? h('span', { class: 'fm-ico' }, icon(o.icon, 16)) : null, h('span', { class: 'ellipsis' }, o.label), o.note ? h('span', { class: 'db-note' }, o.note) : null));
  const flip = async key => { if (open.has(key)) open.delete(key); else { open.add(key); await load(key); } draw(); };
  const load = async db => { const k = ctx.c + '/' + db; if (!dbCache.objs[k]) dbCache.objs[k] = await api('GET', `/dbx/${ctx.c}/objects?` + dbQ({ db })); return dbCache.objs[k]; };
  function groups(out, db, objs, depth, q, prefix) {
    for (const [type, label] of DB_TYPES) {
      const items = objs.filter(o => o.type === type).sort((a, b) => dbCmp(a.name, b.name));
      if (!items.length) continue;
      const key = prefix + '/' + type, on = q ? true : type === 'table' ? !closed.has(key) : open.has(key) || (cur.name && items.some(o => o.name === cur.name && o.schema === (cur.schema || undefined)) && !closed.has(key));
      out.push(row(depth, { label, note: items.length, open: on, toggle: () => { if (on) { open.delete(key); closed.add(key); } else { open.add(key); closed.delete(key); } draw(); } }));
      if (on) for (const o of items.slice(0, 3000)) out.push(row(depth + 1, { label: o.name, title: o.name + (o.comment ? ' — ' + o.comment : ''), icon: DB_ICON[type], on: o.name === cur.name && (o.schema || '') === (cur.schema || '') && db === cur.db, go: () => ctx.go(dbHash(ctx.c, { ...o, db })) }));
    }
  }
  function draw() {
    const q = find.value.trim().toLowerCase(), out = [], y = el.parentElement ? el.parentElement.scrollTop : 0;
    for (const d of (dbCache.dbs[ctx.c] || []).filter(d => !d.system || dbPrefs.get().sys || d.name === cur.db)) {
      const all = dbCache.objs[ctx.c + '/' + d.name], objs = q ? (all || []).filter(o => o.name && o.name.toLowerCase().includes(q)) : all || [];
      if (q && !objs.length && !d.name.toLowerCase().includes(q)) continue;
      const on = q ? objs.length > 0 : open.has(d.name);
      out.push(row(0, { label: d.name, icon: 'database', open: on, note: fmtBytes(d.size), on: d.name === cur.db && !cur.name, toggle: () => flip(d.name), go: guard(async () => { open.add(d.name); ctx.go(dbHash(ctx.c, { db: d.name })); }) }));
      if (!on) continue;
      const schemas = [...new Set((all || []).map(o => o.schema).filter(Boolean))].sort(dbCmp);
      if (schemas.length > 1 || (schemas.length === 1 && schemas[0] !== 'public')) {
        for (const s of schemas) {
          const mine = objs.filter(o => o.schema === s && o.type !== 'schema'), key = d.name + '//' + s, sOn = q ? mine.length > 0 : !closed.has(key);
          if (q && !mine.length) continue;
          out.push(row(1, { label: s, icon: 'layers', note: mine.length || 'пусто', open: sOn, toggle: () => { if (sOn) closed.add(key); else closed.delete(key); draw(); } }));
          if (sOn) groups(out, d.name, mine, 2, q, key);
        }
      } else groups(out, d.name, objs, 1, q, d.name);
      if (all && !objs.some(o => o.type !== 'schema')) out.push(h('div', { class: 'muted small db-none' }, 'пусто'));
    }
    if (!out.length) out.push(h('div', { class: 'muted small db-none' }, q ? 'Не найдено. Ищем в раскрытых базах.' : 'Баз пока нет'));
    list.replaceChildren(...out);
    if (el.parentElement) el.parentElement.scrollTop = y;
  }
  find.addEventListener('input', draw);
  return {
    el, draw, load, isOpen: db => open.has(db),
    reveal(c) {
      const moved = c.db !== cur.db || c.name !== cur.name; cur = c;
      if (c.db) open.add(c.db);
      draw();
      const n = moved && list.querySelector('.fm-node.on'), box = el.closest('.fm-nav'); // не scrollIntoView: он сдвинул бы и страницу
      if (n && box) { const a = n.getBoundingClientRect(), b = box.getBoundingClientRect(); if (a.top < b.top || a.bottom > b.bottom) box.scrollTop += a.top - b.top - b.height / 3; }
    },
    forget(db) { delete dbCache.objs[ctx.c + '/' + db]; },
  };
}

// ---------- страница ----------
async function pageDB(main, sub, rest) {
  Object.assign(ICONS, FM_ICONS, DB_ICONS);
  const [st, far] = await Promise.all([api('GET', '/db'), isAdmin() ? api('GET', '/dbservers') : []]), roomy = matchMedia('(min-width: 1100px)');
  dbServers = far;
  let cur = dbParse(rest || ''), seq = 0, closeSide = null, view = null;
  // У каждого подключения свой ctx: окно или действие, начатое до переключения, не попадёт на другой сервер
  const make = () => { const x = { c: cur.c, eng: cur.eng, far: dbRemote(cur.c), go: hash => { if (closeSide) closeSide(); goTo(hash); }, reload: () => open() }; x.refreshDbs = async () => { dbCache.dbs[x.c] = await api('GET', `/dbx/${x.c}/databases`); if (tree && ctx === x) tree.draw(); return dbCache.dbs[x.c]; }; return x; };
  let ctx = make();
  const ib = (name, label, run) => h('button', { class: 'iconbtn', title: label, 'aria-label': label, onclick: run }, icon(name, 19));
  const treeBtn = ib('sidebar', 'Список баз', () => { if (roomy.matches) { dbPrefs.set({ tree: !dbPrefs.get().tree }); layout(); } else openSide(); });
  const engSeg = h('div', { class: 'seg versions' }), content = h('div', { class: 'db-content' });
  const nav = h('aside', { class: 'fm-nav', 'aria-label': 'Базы и таблицы' }), shade = h('div', { class: 'fm-shade', onclick: () => closeSide && closeSide() });
  const grip = h('div', { class: 'fm-grip', role: 'separator', 'aria-orientation': 'vertical', title: 'Ширина списка' });
  const body = h('div', { class: 'fm-body db-body' }, shade, nav, grip, content);
  const head = pageHead('Базы данных', '', isAdmin() ? treeBtn : null, engSeg);
  head.classList.add('db-page-h'); main.classList.add('fm-main', 'db-main');
  main.append(head, body);
  let tree = null;

  const drawEng = () => engSeg.replaceChildren(...Object.entries(DB_ENG).map(([k, l]) => h('button', { class: ctx.c === k ? 'on' : '', 'data-key': k, onclick: () => goTo('db/' + k) }, h('span', { class: 'dot' + (st[k]?.installed ? ' ok' : '') }), l.split(' / ').map((x, i) => i ? h('span', { class: 'db-wide' }, ' / ' + x) : x))),
    isAdmin() ? h('button', { class: 'db-far' + (ctx.far ? ' on' : ''), 'data-key': 'far', title: 'Серверы на других машинах', onclick: e => dbServers.length ? farMenu(e.currentTarget) : dbServerBox(null, added) }, ctx.far ? h('span', { class: 'ellipsis' }, ctx.far.name) : dbServers.length ? 'Другие' : '+ Сервер', dbServers.length ? ' ▾' : '') : '');
  const added = async id => { dbServers = await api('GET', '/dbservers'); dbForget(id); if (ctx.c === id) { tree = null; ctx = make(); await open(); } else goTo('db/' + id); };
  const farMenu = at => fmMenu('Серверы', [...dbServers.map(s => ({ label: s.name + ' · ' + (s.engine === 'mysql' ? 'MySQL' : 'PostgreSQL'), on: s.id === ctx.c, run: () => goTo('db/' + s.id) })), '-', { label: 'Добавить сервер', icon: 'plus', run: () => dbServerBox(null, added) }, ctx.far ? { label: 'Изменить подключение', icon: 'pencil', run: () => dbServerBox(ctx.far, added) } : null, ctx.far ? { label: 'Убрать из панели', icon: 'trash', danger: true, run: () => dbServerDrop(ctx.far, async () => { dbForget(ctx.c); dbServers = await api('GET', '/dbservers'); goTo('db/mysql'); }) } : null], fmUnder(at));
  const works = () => ctx.far || st[ctx.c]?.installed, ready = () => isAdmin() && works();
  function layout() {
    const side = ready() && roomy.matches && dbPrefs.get().tree;
    if (roomy.matches && closeSide) closeSide();
    body.classList.toggle('side', !!side); treeBtn.classList.toggle('active', !!side); treeBtn.classList.toggle('hidden', !ready());
    body.style.setProperty('--db-top', Math.round(body.getBoundingClientRect().top + scrollY) + 'px');
    if (view && view.fit) view.fit();
  }
  function openSide() {
    const unback = onBack(() => closeSide && closeSide());
    closeSide = () => { closeSide = null; unback(); body.classList.remove('open'); treeBtn.focus({ preventScroll: true }); };
    body.classList.add('open'); tree && tree.reveal(cur);
  }
  grip.addEventListener('pointerdown', e => {
    e.preventDefault(); grip.setPointerCapture(e.pointerId);
    const x0 = e.clientX, w0 = nav.offsetWidth; let w = w0;
    const move = ev => { w = Math.max(180, Math.min(520, w0 + ev.clientX - x0)); body.style.setProperty('--fm-nav', w + 'px'); };
    grip.addEventListener('pointermove', move);
    grip.addEventListener('lostpointercapture', () => { grip.removeEventListener('pointermove', move); dbPrefs.set({ nav: w }); layout(); }, { once: true });
  });

  async function open() {
    const my = ++seq, fresh = () => my === seq && main.isConnected;
    if (view && view.leave) view.leave();
    view = null; if (ctx.c !== cur.c || ctx.eng !== cur.eng) { ctx = make(); content.replaceChildren(); } drawEng();
    const show = (...kids) => content.replaceChildren(...kids.flat().filter(Boolean));
    if (!DB_ENG[ctx.c] && !ctx.far) { layout(); return show(h('div', { class: 'card' }, empty('database', 'Сервер не найден', 'Его убрали из панели или ссылка устарела.', h('a', { class: 'btn', href: '#db/mysql' }, 'К базам этого сервера')))); }
    if (!works()) { layout(); return show(dbInstall(ctx.eng)); }
    if (!isAdmin()) { layout(); return show(await dbViewer(ctx.eng)); }
    if (!tree || tree.of !== ctx) { tree = dbTree(ctx); tree.of = ctx; nav.replaceChildren(tree.el); }
    ctx.tree = tree; layout();
    try {
      const need = [dbCache.dbs[ctx.c] && cur.db ? null : ctx.refreshDbs()];
      if (cur.db) need.push(tree.load(cur.db));
      if (cur.db) { tree.reveal(cur); if (!content.children.length) show(h('div', { class: 'card muted' }, 'Загрузка…')); }
      await Promise.all(need);
      if (!fresh()) return;
      tree.reveal(cur);
      document.title = (cur.name || cur.db || 'Базы данных') + ' — GoServerPanel';
      let v;
      if (cur.page === 'sql') v = await dbSqlPage(ctx, cur);
      else if (cur.db && cur.page === 'new') v = await dbCreatePage(ctx, cur);
      else if (cur.db && cur.page === 'ops') v = await dbBaseOps(ctx, cur);
      else if (cur.db && DB_TOOLS[cur.page]) v = await DB_TOOLS[cur.page](ctx, cur);
      else if (cur.page === 'import') v = await dbImportPage(ctx, cur);
      else if (!cur.db) v = await ({ users: dbUsersPage, user: dbUserPage, server: dbServerPage, processes: dbProcPage, slow: dbSlowPage, variables: dbVarsPage, sizes: dbSizesPage }[cur.page] || dbHome)(ctx, cur);
      else if (!cur.name) v = await dbOverview(ctx, cur);
      else if (cur.type) v = await dbObject(ctx, cur);
      else v = await dbTablePage(ctx, cur, fresh);
      if (!fresh()) { if (v && v.leave) v.leave(); return; }
      view = v; show(v.el); if (v.start) v.start(); layout();
    } catch (e) {
      if (fresh()) show(cur.db ? dbTrail(ctx, cur) : null, h('div', { class: 'err-box' }, e.message), h('button', { onclick: guard(open) }, 'Повторить'));
    }
  }
  dbNav = r => { if (closeSide) closeSide(); cur = dbParse(r); return open(); };
  const relayout = () => layout(), keys = e => {
    if (closeSide && e.key === 'Escape') { e.preventDefault(); return closeSide(); }
    if (view && view.keys && !document.querySelector('.overlay') && !e.target.closest('input, textarea, select, .fm-nav')) view.keys(e);
  };
  roomy.addEventListener('change', relayout); addEventListener('resize', relayout); document.addEventListener('keydown', keys);
  cleanups.push(() => { dbNav = null; seq++; if (closeSide) closeSide(); if (view && view.leave) view.leave(); roomy.removeEventListener('change', relayout); removeEventListener('resize', relayout); document.removeEventListener('keydown', keys); });
  const w = dbPrefs.get().nav; if (w) body.style.setProperty('--fm-nav', w + 'px');
  await open();
}

function dbInstall(eng) {
  const name = eng === 'mysql' ? 'MariaDB' : 'PostgreSQL';
  return h('div', { class: 'card' }, empty('database', 'Сервер СУБД не установлен', 'Панель установит ' + name + ' через apt и включит автозапуск.',
    isAdmin() ? h('button', { class: 'primary', onclick: guard(async () => { const r = await api('POST', `/db/${eng}/install`); jobModal(r.job, 'Установка ' + name, () => renderShell()); }) }, 'Установить ' + name) : null));
}
// viewer видит только списки
async function dbViewer(eng) {
  const [dbs, users] = await Promise.all([api('GET', `/db/${eng}/databases`), api('GET', `/db/${eng}/users`)]);
  return h('div', {}, h('div', { class: 'card' }, table(['База'], dbs.map(d => h('tr', {}, h('td', { class: 'mono' }, d))), 'Баз пока нет')),
    h('div', { class: 'card' }, table(['Пользователь'], users.map(u => h('tr', {}, h('td', { class: 'mono' }, u.name + (u.host ? '@' + u.host : '')))), 'Пользователей пока нет')));
}

// Путь над содержимым: сервер › база › схема › объект
function dbTrail(ctx, c, ...right) {
  const parts = [[ctx.far ? ctx.far.name : 'Базы', 'db/' + ctx.c]];
  if (c.db) parts.push([c.db, dbHash(ctx.c, { db: c.db })]);
  if (c.name) parts.push([(c.schema && c.schema !== 'public' ? c.schema + '.' : '') + c.name, null]);
  return h('div', { class: 'db-trail' }, h('div', { class: 'fm-trail' }, parts.map(([l, to], i) => [i ? h('span', { class: 'muted' }, '›') : null, i === parts.length - 1 ? h('a', { class: 'here' }, l) : h('a', { href: '#' + to }, l)])), h('div', { class: 'row' }, right));
}

// ---------- действия с базой ----------
const dbCreds = (title, o) => modal(title, h('div', {}, h('p', { class: 'muted' }, 'Сохраните пароль — повторно он показан не будет.'), h('pre', { class: 'log' }, Object.entries(o).map(([k, v]) => k + ': ' + v).join('\n'))));
const dbPath = (c, d) => `/db/${c}/databases/${encodeURIComponent(d)}`;
const dbBackup = (ctx, d) => guard(async () => { const r = await api('POST', dbPath(ctx.c, d) + '/backup'); jobModal(r.job, 'Бэкап ' + d, () => ctx.reload()); });
const dbDrop = (ctx, d) => () => dbDropBase(ctx, d);
const dbGrant = (ctx, d) => guard(() => dbPresetBox(ctx, { db: d }));
function dbCreate(ctx) {
  const name = h('input', { placeholder: 'mydb', name: 'db', autocapitalize: 'none' }), user = h('input', { placeholder: 'пусто — без пользователя', name: 'user', autocapitalize: 'none' }), pass = h('input', { placeholder: 'пусто — сгенерировать', name: 'pass' });
  const coll = h('select', {}, ['utf8mb4_unicode_ci', 'utf8mb4_general_ci', 'utf8mb4_0900_ai_ci', 'utf8mb4_bin', 'utf8_general_ci', 'latin1_swedish_ci'].map(c => h('option', { value: c }, c)));
  modal('Новая база данных', h('div', {}, field('Имя', name), ctx.eng === 'mysql' ? field('Кодировка', coll) : null, field('Создать пользователя (владельца)', user), field('Пароль', pass)),
    [{ label: 'Отмена' }, { label: 'Создать', primary: true, onclick: async () => { const r = await api('POST', `/db/${ctx.c}/databases`, { name: name.value, collation: coll.value, user: user.value, password: pass.value }); ctx.reload(); if (r.user) dbCreds('Данные доступа', { 'БД': r.name, 'Пользователь': r.user, 'Пароль': r.password }); } }]);
}

// ---------- список баз, копии ----------
async function dbHome(ctx, cur) {
  const eng = ctx.eng, tab = cur.page === 'backups' ? 'backups' : 'dbs', dbs = dbCache.dbs[ctx.c];
  const [all, plans] = await Promise.all([api('GET', '/dbbackups?c=' + ctx.c), api('GET', `/dbx/${ctx.c}/schedule`)]), backups = all.filter(b => b.file.startsWith(eng + '_'));
  const shown = dbs.filter(d => !d.system || dbPrefs.get().sys);
  const more = h('button', { class: 'iconbtn', title: 'Вид', 'aria-label': 'Вид', onclick: e => fmMenu('Вид', [{ label: 'Системные базы', on: dbPrefs.get().sys, run: () => { dbPrefs.set({ sys: !dbPrefs.get().sys }); ctx.reload(); } }, { label: 'Обновить', icon: 'refresh', run: ctx.reload }], fmUnder(e.currentTarget)) }, icon('sliders', 18));
  const bar = [dbHomeTabs(ctx, tab === 'dbs' ? '' : tab, { '': shown.length, backups: backups.length }), h('div', { class: 'row end gap-b' }, more, h('button', { onclick: () => ctx.go('db/' + ctx.c + '/:import') }, 'Из файла'), tab === 'dbs' ? h('button', { class: 'primary', onclick: () => dbCreate(ctx) }, '+ База') : null)];
  let pane;
  if (tab === 'dbs') pane = table(['База', ['Таблиц', 'num'], ['Размер', 'num'], eng === 'mysql' ? 'Сопоставление' : 'Владелец', ''], shown.map(d => h('tr', { 'data-name': d.name }, h('td', {}, h('a', { class: 'db-link', href: '#' + dbHash(ctx.c, { db: d.name }) }, d.name), d.system ? h('span', { class: 'muted small' }, ' системная') : null),
    h('td', { class: 'num muted' }, d.tables < 0 ? '' : d.tables, h('span', { class: 'db-only-phone' }, d.tables < 0 ? '' : ' табл.')), h('td', { class: 'num muted' }, fmtBytes(d.size)), h('td', { class: 'muted small' }, eng === 'mysql' ? d.collation : d.owner), actionsCell(d.system ? null : [
      h('button', { class: 'sm', onclick: dbBackup(ctx, d.name) }, 'Бэкап'), h('button', { class: 'sm', onclick: dbGrant(ctx, d.name) }, 'Права'), h('button', { class: 'sm danger', onclick: dbDrop(ctx, d.name) }, 'Удалить')]))), 'Баз пока нет');
  return { el: h('div', {}, bar, dbPlanErrors(plans), tab === 'backups' ? dbCopies(ctx, backups, plans, dbs) : h('div', { class: 'card' }, pane)) };
}

// ---------- обзор базы ----------
const DB_PAGES = [['', 'Таблицы'], ['sql', 'SQL'], ['query', 'Конструктор'], ['search', 'Поиск'], ['schema', 'Схема'], ['import', 'Загрузка'], ['ops', 'Операции']];
const DB_TOOLS = { schema: (...a) => dbSchemaPage(...a), dict: (...a) => dbDictPage(...a), search: (...a) => dbSearchPage(...a), query: (...a) => dbBuildPage(...a) };
const dbPages = (ctx, cur) => segmented(DB_PAGES, { new: '', dict: 'schema' }[cur.page] ?? (cur.page || ''), k => ctx.go(dbHash(ctx.c, { db: cur.db, page: k })), 'db-tabs');
async function dbOverview(ctx, cur) {
  const objs = dbCache.objs[ctx.c + '/' + cur.db], db = (dbCache.dbs[ctx.c] || []).find(d => d.name === cur.db) || { size: 0 };
  const rels = objs.filter(o => dbIsTable(o.type)), others = objs.filter(o => !dbIsTable(o.type) && o.type !== 'schema'), pg = ctx.eng === 'postgres';
  const find = h('input', { type: 'search', placeholder: 'Фильтр…', 'aria-label': 'Фильтр таблиц', class: 'filter' }), box = h('div', {}), multi = pg && new Set(rels.map(o => o.schema)).size > 1;
  let by = 'name', desc = false;
  const cols = [['name', 'Имя'], ['rows', 'Строк', 'num'], ['data', 'Данные', 'num'], ['index', 'Индексы', 'num'], pg ? null : ['engine', 'Движок'], ['comment', 'Комментарий']].filter(Boolean);
  const draw = () => {
    const q = find.value.trim().toLowerCase(), list = rels.filter(o => (o.schema + '.' + o.name + ' ' + (o.comment || '')).toLowerCase().includes(q)).sort((a, b) => (typeof a[by] === 'number' ? a[by] - b[by] : dbCmp(a[by] || '', b[by] || '')) * (desc ? -1 : 1) || dbCmp(a.name, b.name));
    box.replaceChildren(h('div', { class: 'table-wrap' }, h('table', { class: 'db-list' }, h('thead', {}, h('tr', {}, cols.map(([k, l, c]) => h('th', { class: c || '' }, h('button', { class: 'fm-sort', onclick: () => { desc = by === k ? !desc : !!c; by = k; draw(); } }, l, by === k ? (desc ? ' ▼' : ' ▲') : ''))))),
      h('tbody', {}, list.length ? list.slice(0, 2000).map(o => h('tr', { 'data-name': o.name, onclick: e => { if (!e.target.closest('a') && !String(getSelection())) ctx.go(dbHash(ctx.c, { ...o, db: cur.db })); } }, h('td', {}, h('span', { class: 'fm-ico' }, icon(DB_ICON[o.type], 16)), ' ', h('a', { class: 'db-link', href: '#' + dbHash(ctx.c, { ...o, db: cur.db }) }, multi ? h('span', { class: 'muted' }, o.schema + '.') : null, o.name)),
        h('td', { class: 'num muted' }, dbEst(o.rows)), h('td', { class: 'num muted' }, o.data ? fmtBytes(o.data) : ''), h('td', { class: 'num muted' }, o.index ? fmtBytes(o.index) : ''), pg ? null : h('td', { class: 'muted small' }, o.engine), h('td', { class: 'muted small wrap' }, o.comment)))
        : h('tr', {}, h('td', { colspan: cols.length, class: 'muted' }, rels.length ? 'Ничего не найдено' : 'В базе пока нет таблиц'))))));
  };
  find.addEventListener('input', draw); draw();
  const menu = e => fmMenu(cur.db, [{ label: 'Обновить', icon: 'refresh', run: async () => { ctx.tree.forget(cur.db); await ctx.refreshDbs(); ctx.reload(); } }, '-', { label: 'Выгрузить', icon: 'save', run: () => dbExport(ctx, { db: cur.db, tables: rels.filter(o => o.type === 'table') }) }, { label: 'Загрузить из файла', icon: 'load', run: () => ctx.go(dbHash(ctx.c, { db: cur.db, page: 'import' })) }, '-', { label: 'Сделать копию', icon: 'copy', run: dbBackup(ctx, cur.db) }, { label: 'Выдать права', icon: 'shield', run: dbGrant(ctx, cur.db) }, '-', { label: 'Удалить базу', icon: 'trash', danger: true, run: dbDrop(ctx, cur.db) }].filter(i => !db.system || i.icon === 'refresh'), fmUnder(e.currentTarget));
  const facts = [fmPlural(rels.length, 'таблица', 'таблицы', 'таблиц'), fmtBytes(db.size), pg ? 'владелец ' + db.owner : db.collation].filter(Boolean).join(' · ');
  const extra = DB_TYPES.filter(([t]) => others.some(o => o.type === t)).map(([t, l]) => h('div', { class: 'card' }, h('h2', {}, l), h('div', { class: 'db-chips' }, others.filter(o => o.type === t).map(o => h('a', { class: 'db-obj', href: '#' + dbHash(ctx.c, { ...o, db: cur.db }) }, icon(DB_ICON[t], 15), (pg && o.schema !== 'public' ? o.schema + '.' : '') + o.name)))));
  return { el: h('div', {}, dbTrail(ctx, cur, h('button', { class: 'iconbtn', title: 'Действия с базой', 'aria-label': 'Действия с базой', onclick: menu }, icon('dots', 20))), dbPages(ctx, cur),
    h('div', { class: 'card' }, h('div', { class: 'row sp gap-b' }, h('span', { class: 'muted small' }, facts), h('div', { class: 'row' }, rels.length > 5 ? find : null, db.system ? null : h('button', { class: 'sm', onclick: e => dbCreateMenu(ctx, cur, fmUnder(e.currentTarget)) }, '+ Создать'))), box), extra) };
}

// ---------- процедуры, события, последовательности ----------
const dbCode = text => h('div', { class: 'db-code' }, h('button', { class: 'iconbtn', title: 'Копировать', 'aria-label': 'Копировать', onclick: () => dbCopy(text) }, icon('copy', 17)), h('pre', { class: 'log' }, text));
async function dbObject(ctx, cur) {
  const d = await api('GET', `/dbx/${ctx.c}/definition?` + dbQ({ ...dbRef(cur), type: cur.type, id: cur.id }));
  const sys = ((dbCache.dbs[ctx.c] || []).find(x => x.name === cur.db) || {}).system, tools = sys ? null : await dbObjectTools(ctx, cur, d.def || '');
  return { el: h('div', {}, dbTrail(ctx, cur), h('div', { class: 'card' }, tools ? h('div', { class: 'row gap-b' }, tools) : null, d.def ? dbCode(d.def) : h('p', { class: 'muted' }, 'Определение недоступно'))) };
}

// Широкая справочная таблица; на телефоне строки становятся карточками, подпись столбца — в data-l.
function dbCards(head, rows, none) {
  rows.forEach(tr => [...tr.children].forEach((td, i) => { const l = [].concat(head[i])[0]; if (i && l) td.dataset.l = l; }));
  const el = table(head, rows, none); el.classList.add('db-cards'); return el;
}

// ---------- таблица ----------
async function dbTablePage(ctx, cur, fresh) {
  const t = await api('GET', `/dbx/${ctx.c}/table?` + dbQ(dbRef(cur)));
  if (!fresh()) return {};
  const isView = t.type === 'view' || t.type === 'matview';
  const sys = ((dbCache.dbs[ctx.c] || []).find(x => x.name === cur.db) || {}).system;
  const n = t.indexes.length + t.fks.length + t.refs.length + t.checks.length;
  const tabs = [['data', 'Данные'], ['structure', 'Структура', t.columns.length], t.type === 'view' ? null : ['keys', 'Индексы и связи', n], t.triggers.length || t.type === 'table' ? ['triggers', 'Триггеры', t.triggers.length] : null, t.def ? ['def', isView ? 'Запрос' : 'CREATE'] : null, sys ? null : ['ops', 'Операции']].filter(Boolean);
  const tab = tabs.some(x => x[0] === cur.tab) ? cur.tab : 'data';
  const facts = [isView ? 'представление' : t.engine, t.type === 'view' ? '' : fmtBytes(t.data + t.index)].filter(Boolean).join(' · ');
  const sqlBtn = h('button', { class: 'sm', title: 'Открыть в SQL-редакторе', onclick: () => ctx.go(dbHash(ctx.c, { db: cur.db, page: 'sql' }, '', { sql: 'SELECT * FROM ' + dbName(ctx.eng, cur) + '\nLIMIT 100;' })) }, 'SQL');
  const top = h('div', {}, dbTrail(ctx, cur, h('span', { class: 'muted small db-wide' }, facts), sqlBtn), segmented(tabs, tab, k => ctx.go(dbHash(ctx.c, cur, k === 'data' ? '' : k)), 'db-tabs'), t.comment ? h('p', { class: 'muted small db-comment wrap' }, t.comment) : null);
  if (tab === 'data') return dbGrid(ctx, cur, t, top);
  if (tab === 'structure') { const e = await dbStructureEdit(ctx, cur, sys ? { ...t, type: 'system' } : t); return { el: h('div', {}, top, e.el), keys: e.keys }; }
  const body = tab === 'keys' ? dbKeys(ctx, cur, t, sys) : tab === 'triggers' ? dbTriggers(ctx, cur, t, sys) : tab === 'ops' ? await dbTableOps(ctx, cur, t) : h('div', { class: 'card' }, isView && !sys ? h('div', { class: 'row gap-b' }, h('button', { class: 'sm', onclick: () => dbCodeBox(ctx, { type: t.type, ref: dbRef(cur), sql: dbViewSQL(ctx.eng, cur, t) }) }, 'Изменить')) : null, dbCode(t.def));
  return { el: h('div', {}, top, body) };
}

function dbTriggers(ctx, cur, t, sys) {
  const pg = ctx.eng === 'postgres', edit = x => dbCodeBox(ctx, { type: 'trigger', ref: dbRef(cur), item: x && x.name, sql: x ? dbTriggerSQL(ctx.eng, cur, x) : dbTemplate(ctx.eng, 'trigger', dbName(ctx.eng, cur)) });
  return [...t.triggers.map(x => h('div', { class: 'card' }, h('div', { class: 'row sp gap-b' }, h('div', { class: 'row' }, h('b', {}, x.name), x.info ? h('span', { class: 'muted small' }, x.info) : null), sys ? null : h('div', { class: 'row' },
    pg ? h('button', { class: 'sm', onclick: guard(() => dbPlan(ctx, { op: 'toggle', type: 'trigger', ...dbRef(cur), item: x.name, set: { on: x.info ? '1' : '0' } }, { title: x.name, quick: true })) }, x.info ? 'Включить' : 'Выключить') : null, h('button', { class: 'sm', onclick: () => edit(x) }, 'Изменить'), h('button', { class: 'sm danger', onclick: dbDropObj(ctx, cur, 'trigger', { item: x.name }) }, 'Удалить'))), dbCode(x.def))),
  h('div', { class: 'card' }, h('div', { class: 'row sp' }, h('span', { class: 'muted' }, t.triggers.length ? 'Триггер выполняет код при изменении строк.' : 'Триггеров нет. Триггер выполняет код при изменении строк.'), sys ? null : h('button', { class: 'sm', onclick: () => edit(null) }, '+ Триггер')))];
}

function dbKeys(ctx, cur, t, sys) {
  const can = !sys && t.type === 'table', dupes = dbDupes(t), pg = ctx.eng === 'postgres';
  const cols = x => x.cols.map(c => c.name + (c.len ? `(${c.len})` : '') + (c.desc ? ' ↓' : '')).join(', ');
  const to = r => h('a', { class: 'db-link', href: '#' + dbHash(ctx.c, r, 'structure') }, (r.db !== t.db ? r.db + '.' : '') + (r.schema && r.schema !== 'public' ? r.schema + '.' : '') + r.name);
  const add = (label, run) => can ? h('button', { class: 'sm', onclick: () => run(ctx, cur, t) }, label) : null, none = text => h('p', { class: 'muted small' }, text);
  const block = (title, body, btn) => h('div', { class: 'card' }, h('div', { class: 'row sp gap-b' }, h('h2', {}, title), btn), body);
  const del = (op, item, what) => can || (op === 'index_drop' && t.type === 'matview' && !sys) ? h('td', { class: 'actions' }, h('div', { class: 'row end' }, h('button', { class: 'iconbtn', title: 'Удалить ' + what, 'aria-label': 'Удалить ' + what + ' ' + item, onclick: guard(() => dbPlan(ctx, { op, ...dbRef(cur), item, online: pg && op === 'index_drop' && t.rows > 100000 }, { title: 'Удалить ' + what + ' ' + item, label: 'Удалить', danger: true, ok: 'Удалено' })) }, icon('trash', 17)))) : h('td', {});
  return [
    block('Индексы', dbCards(['Имя', 'Столбцы', 'Вид', ['Размер', 'num'], ''], t.indexes.map(x => h('tr', {}, h('td', { class: 'wrap' }, x.name), h('td', { class: 'mono wrap' }, cols(x), x.where ? h('div', { class: 'muted small' }, 'WHERE ' + x.where) : null, dupes[x.name] ? h('div', { class: 'small db-ewarn' }, 'повторяет индекс ' + dupes[x.name]) : null), h('td', { class: 'small' }, x.primary ? 'первичный ключ' : x.unique ? 'уникальный' : 'обычный', h('span', { class: 'muted' }, ' · ' + x.method)), h('td', { class: 'num muted' }, x.size ? fmtBytes(x.size) : ''), del('index_drop', x.name, 'индекс'))), 'Индексов нет'), add('+ Индекс', dbIndexForm)),
    t.type === 'matview' ? null : block('Внешние ключи', t.fks.length ? dbCards(['Столбцы', 'Ссылается на', 'При удалении', 'При изменении', ''], t.fks.map(f => h('tr', {}, h('td', { class: 'mono wrap' }, f.cols.join(', ')), h('td', {}, to(f.ref), h('span', { class: 'mono muted' }, ' (' + f.ref_cols.join(', ') + ')')), h('td', { class: 'small muted' }, f.on_delete), h('td', { class: 'small muted' }, f.on_update), del('fk_drop', f.name, 'ключ')))) : none('Связей с другими таблицами нет'), add('+ Ключ', dbFKForm)),
    t.refs.length ? block('На эту таблицу ссылаются', dbCards(['Таблица', 'Её столбцы', 'Столбцы здесь'], t.refs.map(f => h('tr', {}, h('td', {}, to(f.ref)), h('td', { class: 'mono wrap' }, f.ref_cols.join(', ')), h('td', { class: 'mono wrap' }, f.cols.join(', ')))))) : null,
    t.type === 'matview' ? null : block('Проверки', t.checks.length ? dbCards(['Имя', 'Условие', ''], t.checks.map(x => h('tr', {}, h('td', { class: 'wrap' }, x.name), h('td', { class: 'mono wrap' }, x.def), del('check_drop', x.name, 'проверку')))) : none('Проверок нет'), add('+ Проверка', dbCheckForm)),
  ].filter(Boolean);
}
