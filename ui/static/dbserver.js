'use strict';
// Базы данных: пользователи и права, состояние сервера.

Object.assign(DB_ICONS, {
  users: '<circle cx="9" cy="8" r="3.5"/><path d="M2.500 20c0-3.600 2.900-6 6.500-6s6.500 2.400 6.500 6M16 4.800a3.500 3.500 0 010 6.400M18 14.500c2.200.8 3.500 2.800 3.500 5.500"/>',
  stop: '<rect x="6" y="6" width="12" height="12" rx="2"/>',
  pause: '<path d="M8 5v14M16 5v14"/>',
});
const DB_HOME = [['', 'Базы'], ['users', 'Пользователи'], ['backups', 'Копии'], ['server', 'Сервер']];
const DB_SERVER = [['server', 'Обзор'], ['processes', 'Подключения'], ['slow', 'Медленные запросы'], ['variables', 'Переменные'], ['sizes', 'Размеры']];
const dbHomeTabs = (ctx, tab, counts = {}) => segmented(DB_HOME.map(([k, l]) => [k, l, counts[k]]), tab, k => ctx.go('db/' + ctx.c + (k ? '/:' + k : '')), 'db-tabs');
const dbSvg = (tag, attrs, ...kids) => { const e = document.createElementNS('http://www.w3.org/2000/svg', tag); for (const [k, v] of Object.entries(attrs || {})) if (v != null) e.setAttribute(k, v); e.append(...kids.flat().filter(x => x != null)); return e; };
const dbDur = s => s < 0 ? '' : s < 60 ? Math.round(s) + ' с' : s < 3600 ? Math.floor(s / 60) + ' мин ' + Math.round(s % 60) + ' с' : s < 86400 ? Math.floor(s / 3600) + ' ч ' + Math.floor(s % 3600 / 60) + ' мин' : Math.floor(s / 86400) + ' дн ' + Math.floor(s % 86400 / 3600) + ' ч';
const dbSec = s => s >= 60 ? dbDur(s) : (s >= 10 ? s.toFixed(1) : s >= 0.1 ? s.toFixed(2) : (s * 1000).toFixed(s < 0.001 ? 2 : 1)).replace('.', ',') + (s >= 0.1 ? ' с' : ' мс');

// ---------- права: названия ----------
const DB_PRIV = {
  SELECT: 'читать строки', INSERT: 'добавлять строки', UPDATE: 'менять строки', DELETE: 'удалять строки', TRUNCATE: 'очищать таблицы целиком', EXECUTE: 'вызывать процедуры',
  CREATE: 'создавать таблицы', DROP: 'удалять таблицы', ALTER: 'менять таблицы', INDEX: 'создавать и удалять индексы', REFERENCES: 'создавать внешние ключи', TRIGGER: 'создавать триггеры', EVENT: 'создавать события', 'CREATE VIEW': 'создавать представления', 'SHOW VIEW': 'видеть запрос представления', 'CREATE ROUTINE': 'создавать процедуры', 'ALTER ROUTINE': 'менять и удалять процедуры', 'CREATE TEMPORARY TABLES': 'временные таблицы', 'LOCK TABLES': 'блокировать таблицы',
  CONNECT: 'подключаться к базе', TEMPORARY: 'временные таблицы', USAGE: 'видеть содержимое схемы', MAINTAIN: 'обслуживать таблицы',
  PROCESS: 'видеть чужие запросы', FILE: 'читать и писать файлы сервера', RELOAD: 'сбрасывать журналы и кеши', 'SHOW DATABASES': 'видеть имена всех баз', 'CREATE USER': 'управлять пользователями', SHUTDOWN: 'останавливать сервер', SUPER: 'права администратора', 'REPLICATION CLIENT': 'видеть состояние репликации', 'REPLICATION SLAVE': 'читать журнал изменений',
};
const DB_PRIVDATA = ['SELECT', 'INSERT', 'UPDATE', 'DELETE'], DB_PRIVDEF = ['CREATE', 'DROP', 'ALTER', 'INDEX', 'REFERENCES', 'CREATE VIEW', 'SHOW VIEW', 'TRIGGER'];
const DB_PRIVDB = [...DB_PRIVDATA, ...DB_PRIVDEF, 'EXECUTE', 'CREATE ROUTINE', 'ALTER ROUTINE', 'EVENT', 'CREATE TEMPORARY TABLES', 'LOCK TABLES'];
const DB_PRIVS = {
  mysql: { server: [...DB_PRIVDB, 'PROCESS', 'SHOW DATABASES', 'RELOAD', 'FILE', 'CREATE USER', 'REPLICATION CLIENT', 'REPLICATION SLAVE', 'SHUTDOWN', 'SUPER'], db: DB_PRIVDB, table: [...DB_PRIVDATA, ...DB_PRIVDEF], column: ['SELECT', 'INSERT', 'UPDATE', 'REFERENCES'] },
  postgres: { db: ['CONNECT', 'CREATE', 'TEMPORARY'], schema: ['USAGE', 'CREATE'], table: [...DB_PRIVDATA, 'TRUNCATE', 'REFERENCES', 'TRIGGER'] },
};
DB_PRIVS.postgres.future = DB_PRIVS.postgres.table;
const DB_LEVELS = { mysql: [['db', 'База'], ['table', 'Таблица'], ['column', 'Столбцы'], ['server', 'Весь сервер']], postgres: [['table', 'Таблицы'], ['schema', 'Схема'], ['db', 'База'], ['future', 'Будущие таблицы']] };
const DB_PRESETS = [['site', 'Сайт', 'читать и менять данные, создавать и менять таблицы'], ['read', 'Только чтение', 'видеть данные, ничего не меняя'], ['all', 'Всё', 'полный доступ к базе']];
const DB_ATTRS = [['CREATEDB', 'создавать базы'], ['CREATEROLE', 'управлять ролями'], ['REPLICATION', 'читать журнал изменений'], ['BYPASSRLS', 'видеть строки в обход политик доступа'], ['INHERIT', 'сразу пользоваться правами ролей, в которые входит'], ['SUPERUSER', 'всё без ограничений']];
const dbWho = a => a.name + (a.host ? '@' + a.host : '');
function dbPrivText(eng, r) {
  if (r.owner) return 'владелец: может всё';
  const all = (DB_PRIVS[eng][r.level] || []), p = r.privs;
  if (!p.length) return r.grant ? '' : 'только вход';
  if (p.includes('ALL PRIVILEGES') || (all.length > 3 && all.every(x => p.includes(x)))) return 'все права';
  if (p.every(x => x === 'SELECT' || x === 'SHOW VIEW')) return r.level === 'column' ? 'читать' : 'только чтение';
  const l = [...p].sort((a, b) => (all.indexOf(a) + 99) % 99 - (all.indexOf(b) + 99) % 99).map(x => DB_PRIV[x] || x);
  return l.slice(0, 5).join(', ') + (l.length > 5 ? ` и ещё ${l.length - 5}` : '');
}
function dbRightName(eng, r) {
  const sch = r.schema && r.schema !== 'public' ? r.schema + '.' : '';
  if (r.level === 'server') return 'Весь сервер';
  if (r.level === 'db') return /[%_]/.test((r.mask || '').replace(/\\./g, '')) ? r.db + ' (шаблон имени)' : r.db;
  if (r.level === 'schema') return 'Схема ' + r.schema;
  if (r.level === 'future') return 'Будущие таблицы' + (r.schema ? ' схемы ' + r.schema : '') + ', которые создаст ' + r.table;
  if (eng === 'postgres') return r.table ? 'Таблица ' + sch + r.table : r.count === r.total ? 'Все таблицы схемы ' + r.schema : `${r.count} из ${r.total} таблиц схемы ${r.schema}`;
  return r.db + '.' + r.table + (r.cols ? ' (' + r.cols.join(', ') + ')' : '');
}

// ---------- изменение пользователя: план, предупреждения, выполнение ----------
async function dbAccPlan(ctx, op, o) {
  const path = `/dbx/${ctx.c}/account`, risky = ['password', 'drop', 'rename', 'lock'].includes(op.op);
  const [p, use] = await Promise.all([api('POST', path, { ...op, plan: true }), risky ? api('GET', `/dbx/${ctx.c}/usage?` + dbQ({ name: op.name })).catch(() => null) : null]);
  const under = [...document.querySelectorAll('.overlay:not(.fm-menu)')].pop();
  const sites = use && use.files.length ? h('div', { class: 'db-use' }, h('b', {}, op.op === 'password' ? 'Пароль придётся сменить и здесь, иначе сайты потеряют базу:' : 'Эти сайты потеряют доступ к базе:'), h('ul', {}, use.files.map(f => h('li', { class: 'mono small wrap' }, f)))) : null;
  const m = modal(o.title, h('div', {}, p.warn.length ? h('ul', { class: 'db-warns' }, p.warn.map(w => h('li', {}, w))) : null, sites, dbCode(p.sql.map(x => x + ';').join('\n'))), [{ label: 'Отмена' }, { label: o.label || 'Применить', primary: true, onclick: async () => {
    const r = await api('POST', path, op); if (under) under.remove(); toast(o.ok || 'Готово');
    if (r.password) dbCreds('Данные доступа', { 'Пользователь': dbWho(op), 'Пароль': r.password });
    if (o.done) o.done(r); else ctx.reload();
  } }], true);
  if (o.danger) m.el.querySelector('.foot .primary').classList.add('danger');
  return false;
}
const dbUserGo = (ctx, a, db) => ctx.go(dbHash(ctx.c, { page: 'user' }, '', { name: a.name, host: a.host || undefined, db: db || undefined }));
const dbHosts = [['localhost', 'только этот сервер'], ['127.0.0.1', 'этот сервер по сети'], ['%', 'любой адрес'], ['192.168.%', 'локальная сеть']];

function dbUserNew(ctx) {
  const my = ctx.eng === 'mysql', bases = (dbCache.dbs[ctx.c] || []).filter(d => !d.system).map(d => d.name);
  const name = h('input', { name: 'user', autocapitalize: 'none', autocomplete: 'off', spellcheck: 'false' }), pass = h('input', { placeholder: 'пусто — придумает панель', autocomplete: 'off', autocapitalize: 'none' }), host = dbPickInput(dbHosts, 'localhost');
  const auth = dbSelect([['', 'по паролю'], ['native', 'по паролю, для старых программ'], ['socket', 'имя пользователя системы, без пароля']]), db = dbSelect([['', 'пока без доступа'], ...bases]), set = dbSelect(DB_PRESETS.map(([k, l, t]) => [k, l + ' — ' + t])), pf = field('Пароль', pass), sf = field('Права', set);
  const paint = () => { pf.classList.toggle('hidden', auth.value === 'socket'); sf.classList.toggle('hidden', !db.value); };
  const body = h('div', {}, field('Имя', name), my ? field('Откуда можно войти', host.el, 'localhost — сайты на этом же сервере') : null, pf, my ? h('details', { class: 'gap-t' }, h('summary', {}, 'Способ входа'), field('Способ', auth)) : null, field('База', db), sf);
  body.addEventListener('change', paint); paint();
  modal('Новый пользователь', body, [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: () => dbAccPlan(ctx, { op: 'create', name: name.value.trim(), host: my ? host.input.value.trim() : '', auth: my ? auth.value : '', pass: pass.value, gen: !pass.value && auth.value !== 'socket', attrs: my ? undefined : { LOGIN: true }, preset: db.value ? set.value : '', right: { db: db.value } },
    { title: 'Новый пользователь ' + name.value.trim(), label: 'Создать', ok: 'Пользователь создан' }) }]);
}
// Права на базу: кому и какой набор. user или db могут быть заданы заранее
async function dbPresetBox(ctx, o) {
  const users = o.user ? [] : (await api('GET', `/dbx/${ctx.c}/accounts`)).filter(a => !a.system && !a.super);
  if (!o.user && !users.length) return modal('Права на ' + o.db, h('p', { class: 'muted' }, 'Пользователей пока нет.'), [{ label: 'Отмена' }, { label: 'Создать пользователя', primary: true, onclick: () => { setTimeout(() => dbUserNew(ctx)); } }]);
  const who = dbSelect(users.map((a, i) => [String(i), dbWho(a)])), db = dbSelect((dbCache.dbs[ctx.c] || []).filter(d => !d.system).map(d => d.name), o.db || null);
  const set = h('div', { class: 'db-sets' }, DB_PRESETS.map(([k, l, t], i) => h('label', {}, h('input', { type: 'radio', name: 'dbset', value: k, checked: !i }), h('span', {}, h('b', {}, l), h('span', { class: 'muted small' }, t)))));
  modal(o.db ? 'Права на ' + o.db : 'Доступ к базе', h('div', {}, o.user ? null : field('Пользователь', who), o.db ? null : field('База', db), set, ctx.eng === 'postgres' ? h('p', { class: 'muted small' }, 'Набор действует и на таблицы, которые появятся позже.') : null), [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: () => {
    const a = o.user || users[+who.value], base = o.db || db.value; if (!base) throw new Error('Сначала создайте базу');
    return dbAccPlan(ctx, { op: 'preset', name: a.name, host: a.host, preset: set.querySelector(':checked').value, right: { db: base } }, { title: `${dbWho(a)} → ${base}`, label: 'Выдать', ok: 'Права выданы', done: o.done });
  } }]);
}
// Точные права на один объект
function dbRightBox(ctx, a, was, base) {
  const eng = ctx.eng, my = eng === 'mysql', r = was || { level: my ? 'db' : 'table', db: base, schema: 'public', privs: [] }, bases = (dbCache.dbs[ctx.c] || []).filter(d => !d.system || d.name === r.db).map(d => d.name);
  const level = dbSelect(DB_LEVELS[eng], r.level), db = dbSelect(bases, r.db || bases[0]), schema = h('select'), tab = h('select'), cols = h('div', { class: 'db-cols' }), privs = h('div', { class: 'db-privs' }), more = check('Может передавать эти права другим', !!r.grant);
  const f = { db: field('База', db), schema: field('Схема', schema), tab: field('Таблица', tab), cols: h('div', { class: 'f' }, h('span', {}, 'Столбцы'), cols) }, fill = (s, items, v) => { s.replaceChildren(...items.map(x => h('option', { value: Array.isArray(x) ? x[0] : x }, Array.isArray(x) ? x[1] : x))); if (v != null) s.value = v; if (s.selectedIndex < 0) s.selectedIndex = 0; };
  if (was) { if (was.mask && !bases.includes(r.db)) { db.append(h('option', { value: r.db }, r.db)); db.value = r.db; } for (const s of [level, db]) s.disabled = true; }
  const paintPrivs = () => {
    const all = [...new Set([...DB_PRIVS[eng][level.value], ...(was ? was.privs : [])])], had = was ? was.privs : [];
    const box = p => { const c = check('', had.includes(p) || had.includes('ALL PRIVILEGES')); c.input.value = p; c.el.append(h('span', {}, h('b', { class: 'mono small' }, p), h('span', { class: 'muted small' }, ' ' + (DB_PRIV[p] || '')))); return c.el; };
    privs.replaceChildren(h('div', { class: 'row gap-b' }, h('button', { type: 'button', class: 'sm', onclick: () => privs.querySelectorAll('input').forEach(i => { i.checked = true; }) }, 'Отметить все'), h('button', { type: 'button', class: 'sm', onclick: () => privs.querySelectorAll('input').forEach(i => { i.checked = false; }) }, 'Снять все')), h('div', {}, all.map(box)));
    f.db.classList.toggle('hidden', level.value === 'server'); f.schema.classList.toggle('hidden', my || level.value === 'db'); f.tab.classList.toggle('hidden', !['table', 'column'].includes(level.value)); f.cols.classList.toggle('hidden', level.value !== 'column');
  };
  const paintCols = guard(async () => {
    if (level.value !== 'column' || !tab.value) return cols.replaceChildren();
    const t = await api('GET', `/dbx/${ctx.c}/table?` + dbQ({ db: db.value, name: tab.value }));
    cols.replaceChildren(...t.columns.map(c => { const x = check(c.name, !!(was && was.cols && was.cols.includes(c.name))); x.input.value = c.name; return x.el; }));
  });
  const paintObjs = guard(async () => {
    if (level.value === 'server' || level.value === 'db') return;
    const objs = await ctx.tree.load(db.value), rel = objs.filter(o => dbIsTable(o.type));
    if (!my) fill(schema, [...new Set(objs.map(o => o.schema).filter(Boolean))].sort(dbCmp), schema.value || r.schema);
    fill(tab, [...(my ? [] : [['', 'все таблицы схемы']]), ...rel.filter(o => my || o.schema === schema.value).map(o => o.name).sort(dbCmp)], tab.value || r.table || '');
    return paintCols();
  });
  level.addEventListener('change', () => { paintPrivs(); paintObjs(); }); db.addEventListener('change', () => { schema.replaceChildren(); tab.replaceChildren(); paintObjs(); }); schema.addEventListener('change', () => { tab.replaceChildren(); paintObjs(); }); tab.addEventListener('change', paintCols);
  paintPrivs(); paintObjs();
  const picked = box => [...box.querySelectorAll('input:checked')].map(i => i.value);
  modal((was ? 'Права: ' : 'Новые права: ') + dbWho(a), h('div', {}, h('div', { class: 'db-form' }, field('На что', level), f.db, f.schema, f.tab), f.cols, privs, more.el), [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: () => {
    const l = level.value, p = picked(privs), right = { level: l, db: l === 'server' ? '' : db.value, mask: was && l === 'db' ? was.mask : undefined, schema: my || l === 'db' ? undefined : schema.value, table: ['table', 'column'].includes(l) ? tab.value : undefined, cols: l === 'column' ? picked(cols) : undefined, privs: p, grant: more.get() };
    if (!p.length && !was) throw new Error('Отметьте хотя бы одно право');
    return dbAccPlan(ctx, { op: p.length ? 'grant' : 'revoke', name: a.name, host: a.host, right }, { title: 'Права ' + dbWho(a), ok: 'Права изменены' });
  } }], true);
}

// ---------- пользователи ----------
async function dbUsersPage(ctx) {
  const l = await api('GET', `/dbx/${ctx.c}/accounts`), my = ctx.eng === 'mysql', find = h('input', { type: 'search', class: 'filter', placeholder: 'Найти…', 'aria-label': 'Найти пользователя' }), box = h('div', {});
  const draw = () => {
    const q = find.value.trim().toLowerCase(), sys = dbPrefs.get().sys, shown = l.filter(a => (sys || !a.system) && (dbWho(a) + ' ' + a.dbs.join(' ')).toLowerCase().includes(q));
    box.replaceChildren(dbCards(['Пользователь', my ? 'Откуда' : 'Входит в роли', 'Состояние', my ? 'Базы' : 'Владеет базами'], shown.map(a => h('tr', { 'data-name': a.name, onclick: e => { if (!e.target.closest('a') && !String(getSelection())) dbUserGo(ctx, a); } },
      h('td', {}, h('a', { class: 'db-link', href: '#' + dbHash(ctx.c, { page: 'user' }, '', { name: a.name, host: a.host || undefined }) }, a.name || '(без имени)')), h('td', { class: 'muted small mono' }, my ? a.host || '—' : (a.in || []).join(', ') || '—'), h('td', {}, dbAccBadges(ctx.eng, a)), h('td', { class: 'small wrap' }, a.super ? 'все' : a.dbs.slice(0, 6).join(', ') + (a.dbs.length > 6 ? ` и ещё ${a.dbs.length - 6}` : '') || '—'))), q ? 'Не найдено' : 'Пользователей пока нет'));
  };
  find.addEventListener('input', draw); draw();
  const hidden = l.filter(a => a.system).length, sys = hidden ? h('button', { class: 'sm' + (dbPrefs.get().sys ? ' active' : ''), onclick: () => { dbPrefs.set({ sys: !dbPrefs.get().sys }); ctx.reload(); } }, dbPrefs.get().sys ? 'Скрыть служебных' : `Показать служебных (${hidden})`) : null;
  return { el: h('div', {}, dbHomeTabs(ctx, 'users'), h('div', { class: 'card' }, h('div', { class: 'row sp gap-b' }, h('div', { class: 'row' }, l.length > 6 ? find : null, sys), h('button', { class: 'primary', onclick: () => dbUserNew(ctx) }, '+ Пользователь')), box)) };
}
function dbAccBadges(eng, a) {
  return h('span', { class: 'db-badges' }, a.system ? badge('служебный') : null, a.super ? badge('администратор', 'warn', 'Полный доступ ко всем базам') : null, a.role || (eng === 'postgres' && !a.login && !a.locked) ? badge('роль', '', 'Группа прав: войти под этим именем нельзя') : a.locked ? badge('заблокирован', 'err') : a.system ? null : badge('вход открыт', 'ok'), a.no_pass && a.login && !a.system ? (eng === 'mysql' ? badge('без пароля', 'err', 'Войти можно, не зная пароля') : badge('пароль не задан', '', 'По паролю войти нельзя')) : null);
}
async function dbUserPage(ctx, cur) {
  const eng = ctx.eng, my = eng === 'mysql', q = cur.query || {}, a = await api('GET', `/dbx/${ctx.c}/account?` + dbQ({ name: q.name, host: q.host, db: q.db }));
  const bases = (dbCache.dbs[ctx.c] || []).filter(d => !d.system).map(d => d.name), base = q.db || (a.rights.find(r => r.level === 'db') || {}).db || '';
  if (!my && !q.db && base) Object.assign(a, await api('GET', `/dbx/${ctx.c}/account?` + dbQ({ name: q.name, db: base })));
  const who = dbWho(a), op = (x, o) => dbAccPlan(ctx, { name: a.name, host: a.host, ...x }, { title: who, ...o }), B = (l, run, cls = '') => h('button', { class: 'sm ' + cls, onclick: guard(run) }, l), off = a.system || (my && a.name === 'root');
  const back = () => ctx.go('db/' + ctx.c + '/:users'), group = !my && !a.login && !a.locked;
  const password = () => { const p = h('input', { placeholder: 'пусто — придумает панель', autocomplete: 'off', autocapitalize: 'none' }); modal('Пароль ' + who, field('Новый пароль', p, 'Не короче 8 символов'), [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: () => op({ op: 'password', pass: p.value, gen: !p.value }, { title: 'Сменить пароль ' + who, label: 'Сменить', ok: 'Пароль изменён' }) }]); };
  const rename = () => { const n = h('input', { value: a.name, autocapitalize: 'none' }), hs = dbPickInput(dbHosts, a.host || ''); modal('Переименовать ' + who, h('div', {}, field('Имя', n), my ? field('Откуда можно войти', hs.el) : null), [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: () => op({ op: 'rename', to: n.value.trim(), to_host: my ? hs.input.value.trim() : '' }, { ok: 'Готово', done: () => dbUserGo(ctx, { name: n.value.trim(), host: my ? hs.input.value.trim() : '' }) }) }]); };
  const enter = h('div', { class: 'card' }, h('h2', {}, 'Вход'), group ? null : dbOp('Пароль', a.plugin ? 'Способ входа: ' + a.plugin : '', B('Сменить', password)), off ? null : [dbOp(my ? 'Имя и адрес' : 'Имя', my ? 'Войти можно ' + (a.host === '%' ? 'с любого адреса' : a.host === 'localhost' ? 'только с этого сервера' : 'с адреса ' + a.host) : '', B('Изменить', rename)), a.role ? null : dbOp(a.locked ? 'Вход закрыт' : group ? 'Войти нельзя: это роль' : 'Вход открыт', '', a.locked || group ? B('Открыть вход', () => op({ op: 'unlock' }, { ok: 'Вход открыт' })) : B('Заблокировать', () => op({ op: 'lock' }, { label: 'Заблокировать', ok: 'Вход закрыт' })))]);
  const cards = [enter];

  // права
  const list = a.rights.filter(r => my ? r.level !== 'server' || r.privs.length : true), sel = !my && bases.length ? dbSelect(bases.map(b => [b, 'внутри базы ' + b]), base || bases[0], { 'aria-label': 'База', class: 'db-auto', onchange: e => dbUserGo(ctx, a, e.target.value) }) : null;
  const drop = r => op({ op: 'revoke', right: { ...r } }, { title: 'Забрать права: ' + dbRightName(eng, r), label: 'Забрать', danger: true, ok: 'Права сняты' });
  const row = r => h('tr', { 'data-level': r.level }, h('td', { class: 'wrap' }, dbRightName(eng, r)), h('td', { class: 'small wrap', title: r.privs.join(', ') }, dbPrivText(eng, r), r.grant ? h('span', { class: 'muted' }, (r.privs.length ? ', ' : '') + 'может передавать') : null), actionsCell(off || r.owner ? null : [r.level === 'column' ? null : B('Изменить', () => dbRightBox(ctx, a, r)), r.count && r.count !== r.total && !r.table ? null : B('Забрать', () => drop(r), 'danger')]));
  cards.push(h('div', { class: 'card' }, h('div', { class: 'row sp gap-b' }, h('h2', {}, 'Права'), h('div', { class: 'row' }, sel, off ? null : [h('button', { class: 'sm primary', onclick: guard(() => dbPresetBox(ctx, { user: a })) }, '+ Доступ к базе'), h('button', { class: 'sm', onclick: () => dbRightBox(ctx, a, null, base) }, 'Точные права')])),
    a.super ? h('p', { class: 'muted small' }, 'Администратор: доступны все базы, что бы ни было записано ниже.') : null, dbCards(['На что', 'Что можно', ''], list.map(row), 'Прав нет: войти можно, увидеть данные нельзя'), a.grants && a.grants.length ? h('details', { class: 'gap-t' }, h('summary', {}, 'Команды GRANT'), dbCode(a.grants.map(x => x + ';').join('\n'))) : null));

  if (my && !off && !a.role) {
    const L = [['queries', 'Запросов в час'], ['updates', 'Изменений в час'], ['connections', 'Входов в час'], ['conn', 'Подключений сразу']].map(([k, l]) => [k, l, h('input', { inputmode: 'numeric', value: (a.limits || {})[k] === '0' ? '' : (a.limits || {})[k] || '', placeholder: 'без ограничений' })]);
    cards.push(h('div', { class: 'card' }, h('h2', {}, 'Ограничения'), h('div', { class: 'db-form' }, L.map(([, l, i]) => field(l, i))), h('div', { class: 'row end' }, B('Сохранить', () => op({ op: 'limits', limits: Object.fromEntries(L.map(([k, , i]) => [k, i.value.trim() || '0'])) }, { ok: 'Ограничения изменены' })))));
  }
  if (!my && !off) {
    const ch = DB_ATTRS.map(([k, t]) => { const c = check('', (a.attrs || []).includes(k)); c.input.value = k; c.el.append(h('span', {}, h('b', { class: 'mono small' }, k), h('span', { class: 'muted small' }, ' ' + t))); return c; }), conn = h('input', { inputmode: 'numeric', placeholder: 'без ограничений', value: (a.limits || {}).conn && a.limits.conn !== '-1' ? a.limits.conn : '' }), until = h('input', { type: 'datetime-local', value: a.until && a.until !== 'infinity' ? a.until.slice(0, 16).replace(' ', 'T') : '' }), u0 = until.value;
    const save = () => { const at = {}; ch.forEach(c => { const k = c.input.value; if (c.get() !== (a.attrs || []).includes(k)) at[k] = c.get(); }); const x = { op: 'attrs', attrs: at, limits: { conn: conn.value.trim() || '-1' } }; if (until.value !== u0) x.until = until.value ? until.value.replace('T', ' ') : 'infinity'; return op(x, { ok: 'Свойства изменены' }); };
    cards.push(h('div', { class: 'card' }, h('h2', {}, 'Свойства роли'), h('div', { class: 'db-privs' }, h('div', {}, ch.map(c => c.el))), h('div', { class: 'db-form' }, field('Подключений сразу', conn), field('Пароль действует до', until, 'Пусто — бессрочно')), h('div', { class: 'row end' }, B('Сохранить', save))));
    const roles = (await dbChoices(ctx.c, base || 'postgres').catch(() => ({ roles: [] }))).roles || [], join = dbSelect(roles.filter(r => r !== a.name && r !== 'postgres' && !(a.in || []).includes(r)));
    const own = dbSelect(bases.filter(b => !a.dbs.includes(b)));
    cards.push(h('div', { class: 'card' }, h('h2', {}, 'Роли и владение'), (a.in || []).map(r => dbOp(r, 'получает права этой роли', B('Выйти', () => op({ op: 'unmember', to: r }), 'danger'))), (a.members || []).length ? h('p', { class: 'muted small' }, 'В неё входят: ' + a.members.join(', ')) : null,
      join.options.length ? dbOp('Добавить в роль', 'Права той роли достанутся и этой', join, B('Добавить', () => op({ op: 'member', to: join.value }))) : null, own.options.length ? dbOp('Сделать владельцем базы', '', own, B('Назначить', () => op({ op: 'owner', right: { db: own.value } }))) : null));
  }
  if (!off) {
    const heirs = my ? [] : ((await dbChoices(ctx.c, base || 'postgres').catch(() => ({}))).roles || []).filter(r => r !== a.name), heir = dbSelect(heirs, 'postgres');
    const del = () => my ? op({ op: 'drop' }, { title: 'Удалить ' + who, label: 'Удалить', danger: true, ok: 'Пользователь удалён', done: back }) : modal('Удалить ' + who, field('Кому передать его таблицы и базы', heir), [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: () => op({ op: 'drop', to: heir.value }, { title: 'Удалить ' + who, label: 'Удалить', danger: true, ok: 'Роль удалена', done: back }) }]);
    cards.push(h('div', { class: 'card db-danger' }, h('h2', {}, 'Опасное'), dbOp('Удалить', 'Данные в базах останутся', B('Удалить', del, 'danger'))));
  }
  return { el: h('div', {}, h('div', { class: 'db-trail' }, h('div', { class: 'fm-trail' }, h('a', { href: '#db/' + ctx.c }, ctx.far ? ctx.far.name : 'Базы'), h('span', { class: 'muted' }, '›'), h('a', { href: '#db/' + ctx.c + '/:users' }, 'Пользователи'), h('span', { class: 'muted' }, '›'), h('a', { class: 'here' }, who)), dbAccBadges(eng, a)), a.system ? h('p', { class: 'muted' }, 'Служебная учётная запись: через неё работает сам сервер или панель. Менять её нельзя.') : null, cards) };
}

// ---------- сервер ----------
const dbServerHead = (ctx, tab) => [dbHomeTabs(ctx, 'server'), segmented(DB_SERVER, tab, k => ctx.go('db/' + ctx.c + '/:' + k), 'db-tabs db-sub')];
// Повторяет запрос, пока страница открыта и видна.
function dbPoll(ms, run) {
  let t = 0, dead = false;
  const tick = async () => { clearTimeout(t); if (dead) return; if (!document.hidden) try { await run(); } catch (e) { /* следующая попытка покажет */ } if (!dead) { clearTimeout(t); t = setTimeout(tick, ms); } };
  const seen = () => { if (!document.hidden) tick(); };
  document.addEventListener('visibilitychange', seen);
  return { start: tick, stop: () => { dead = true; clearTimeout(t); document.removeEventListener('visibilitychange', seen); } };
}
const DB_WINDOW = 300;
const dbStat = {}; // снимки счётчиков за 5 минут: графики не начинаются заново при переходах

// График одной величины за 5 минут. o: title, unit, fmt, max (жёсткий верх)
function dbChart(o) {
  const plot = h('div', { class: 'db-plot' }), now = h('b', {}), el = h('div', { class: 'card db-chart' }, h('div', { class: 'row sp' }, h('h2', {}, o.title), now), plot), tip = h('div', { class: 'db-tip hidden' });
  let pts = [], end = 0, geo = null, hover = null;
  const nice = v => { const p = 10 ** Math.floor(Math.log10(v)), m = v / p; return (m <= 1 ? 1 : m <= 2 ? 2 : m <= 5 ? 5 : 10) * p; };
  function draw() {
    const w = plot.clientWidth, H = 150; if (!w) return;
    const top = o.max || Math.max(nice(Math.max(o.min || 1, ...pts.map(p => p.v))), 1e-9), L = 44, R = 10, T = 8, B = 20, x = t => L + (w - L - R) * (1 - (end - t) / DB_WINDOW), y = v => T + (H - T - B) * (1 - Math.min(v, top) / top);
    geo = { x, y, L, R, w, H, T, B };
    const s = dbSvg('svg', { width: w, height: H, viewBox: `0 0 ${w} ${H}`, role: 'img', 'aria-label': o.title + ' за 5 минут, сейчас ' + (pts.length ? o.fmt(pts[pts.length - 1].v) : 'нет данных') });
    for (const k of [0, .5, 1]) { const yy = Math.round(y(top * k)) + .5; s.append(dbSvg('line', { x1: L, x2: w - R, y1: yy, y2: yy, class: 'grid' }), dbSvg('text', { x: L - 6, y: yy + 4, 'text-anchor': 'end' }, o.tick ? o.tick(top * k) : o.fmt(top * k))); }
    s.append(dbSvg('text', { x: L, y: H - 4 }, '5 мин назад'), dbSvg('text', { x: w - R, y: H - 4, 'text-anchor': 'end' }, 'сейчас'));
    const parts = []; pts.forEach((p, i) => { if (!i || p.t - pts[i - 1].t > (o.gap || 10)) parts.push([]); parts[parts.length - 1].push(p); });
    for (const g of parts) { const d = g.map((p, i) => (i ? 'L' : 'M') + x(p.t).toFixed(1) + ' ' + y(p.v).toFixed(1)).join(''); if (g.length > 1) s.append(dbSvg('path', { d: d + `L${x(g[g.length - 1].t).toFixed(1)} ${y(0)}L${x(g[0].t).toFixed(1)} ${y(0)}Z`, class: 'area' }), dbSvg('path', { d, class: 'line' })); }
    const last = pts[pts.length - 1]; if (last) s.append(dbSvg('circle', { cx: x(last.t), cy: y(last.v), r: 4, class: 'dot' }));
    now.textContent = last ? o.fmt(last.v) : o.none || '…';
    plot.replaceChildren(s, tip); mark();
  }
  function mark() {
    plot.querySelectorAll('.cross').forEach(e => e.remove());
    const p = hover != null && pts.length ? pts.reduce((a, b) => Math.abs(geo.x(b.t) - hover) < Math.abs(geo.x(a.t) - hover) ? b : a) : null;
    tip.classList.toggle('hidden', !p); if (!p) return;
    const X = geo.x(p.t); plot.firstChild.append(dbSvg('g', { class: 'cross' }, dbSvg('line', { x1: X, x2: X, y1: geo.T, y2: geo.H - geo.B }), dbSvg('circle', { cx: X, cy: geo.y(p.v), r: 4.500, class: 'dot' })));
    tip.replaceChildren(h('b', {}, o.fmt(p.v)), h('span', { class: 'muted' }, new Date(p.t * 1000).toLocaleTimeString('ru')));
    tip.style.left = Math.max(0, Math.min(geo.w - tip.offsetWidth, X - tip.offsetWidth / 2)) + 'px';
  }
  plot.addEventListener('pointermove', e => { hover = e.clientX - plot.getBoundingClientRect().left; if (geo) mark(); });
  for (const n of ['pointerleave', 'pointercancel']) plot.addEventListener(n, () => { hover = null; if (geo) mark(); });
  return { el, draw, set(p, t) { pts = p; end = t; draw(); } };
}
async function dbServerPage(ctx) {
  const eng = ctx.eng, my = eng === 'mysql', H = dbStat[ctx.c] = dbStat[ctx.c] || [], tiles = h('div', { class: 'db-tiles' }), per = my ? 'Запросов в секунду' : 'Транзакций в секунду', n1 = v => (v >= 100 ? dbNum(Math.round(v)) : (Math.round(v * 10) / 10).toString().replace('.', ','));
  const C = [dbChart({ title: per, fmt: n1 }), dbChart({ title: 'Подключений', fmt: v => dbNum(Math.round(v)), tick: n1, min: 4 }), dbChart({ title: 'Чтения из памяти', fmt: v => n1(v) + ' %', tick: v => v + ' %', max: 100, gap: 60, none: 'чтений нет' })];
  const nums = h('div', {}), err = h('div', { class: 'err-box hidden' }), det = h('details', { class: 'card' }, h('summary', {}, 'Значения таблицей'), nums);
  const rates = () => H.slice(1).map((b, i) => { const a = H[i], dt = b.at - a.at, hit = b.hits - a.hits, rd = b.reads - a.reads; return { t: b.at, ok: dt > 0 && dt < 30 && b.uptime >= a.uptime, q: Math.max(0, (b.queries - a.queries) / dt), hit: hit + rd > 0 ? 100 * hit / (hit + rd) : null, conns: b.conns }; }).filter(x => x.ok);
  const tile = (l, v, s, bad) => h('div', { class: 'card db-tile' }, h('span', { class: 'muted small' }, l), h('b', { class: bad ? 'db-ewarn' : '' }, v), s ? h('span', { class: 'muted small' }, s) : null);
  const paint = () => {
    const s = H[H.length - 1]; if (!s) return; const r = rates(), total = s.hits + s.reads;
    C[0].set(r.map(x => ({ t: x.t, v: x.q })), s.at); C[1].set(H.map(x => ({ t: x.at, v: x.conns })), s.at); C[2].set(r.filter(x => x.hit != null).map(x => ({ t: x.t, v: x.hit })), s.at);
    tiles.replaceChildren(...[tile('Подключений', dbNum(s.conns), `из ${s.max_conns}` + (s.peak ? `, было до ${s.peak}` : ''), s.conns > s.max_conns * .8), tile('Работают сейчас', dbNum(s.active)), tile('Ждут блокировку', dbNum(s.waits), s.deadlocks ? 'взаимных блокировок: ' + dbNum(s.deadlocks) : '', s.waits > 0),
      tile('Чтения из памяти', total ? n1(100 * s.hits / total) + ' %' : '—', 'память под кеш: ' + fmtBytes(s.cache), total > 1e6 && s.hits / total < .9), tile(my ? 'Временных таблиц на диске' : 'Временных файлов', dbNum(s.tmp_disk)), my ? tile('Медленных запросов', dbNum(s.slow)) : null, tile('Работает', dbDur(s.uptime), s.version)].filter(Boolean));
    if (det.open) nums.replaceChildren(table(['Время', [per, 'num'], ['Подключений', 'num'], ['Из памяти', 'num']], r.filter((x, i) => (r.length - 1 - i) % 5 === 0).reverse().map(x => h('tr', {}, h('td', {}, new Date(x.t * 1000).toLocaleTimeString('ru')), h('td', { class: 'num' }, n1(x.q)), h('td', { class: 'num' }, x.conns), h('td', { class: 'num' }, x.hit == null ? '—' : n1(x.hit) + ' %'))), 'Данные собираются…'));
  };
  det.addEventListener('toggle', paint);
  const poll = dbPoll(2000, async () => { try { const s = await api('GET', `/dbx/${ctx.c}/status`); H.push(s); while (H.length && H[0].at < s.at - DB_WINDOW) H.shift(); err.classList.add('hidden'); paint(); } catch (e) { err.textContent = e.message; err.classList.remove('hidden'); } });
  const restart = () => confirmBox('Перезапустить сервер баз? Открытые подключения оборвутся, сайты несколько секунд не смогут работать с базой.', () => dbVarSend(ctx, { restart: true }), 'Перезапустить');
  return { el: h('div', {}, dbServerHead(ctx, 'server'), err, tiles, h('div', { class: 'db-charts' }, C.map(c => c.el)), det, ctx.far ? null : h('div', { class: 'card' }, dbOp('Перезапустить сервер', 'Нужно после некоторых переменных', h('button', { class: 'sm', onclick: restart }, 'Перезапустить')))), start: poll.start, leave: poll.stop, fit: () => C.forEach(c => c.draw()) };
}
// Меняет переменные; если нужен перезапуск, ведёт до его конца.
async function dbVarSend(ctx, body, done) {
  const r = await api('PUT', `/dbx/${ctx.c}/variables`, body), end = () => { if (done) done(r); else ctx.reload(); };
  if (r.job) setTimeout(() => jobModal(r.job, 'Перезапуск сервера', () => {}, null, end)); else { toast('Готово'); end(); }
}

async function dbProcPage(ctx) {
  const eng = ctx.eng, box = h('div', {}), waits = h('div', {}); let all = false, paused = false, last = [];
  const kill = (p, conn) => confirmBox(conn ? `Закрыть подключение ${p.id} (${p.user})? Незаконченная транзакция отменится.` : `Остановить запрос пользователя ${p.user}?`, async () => { await api('POST', `/dbx/${ctx.c}/kill`, { id: p.id, conn }); toast(conn ? 'Подключение закрыто' : 'Запрос остановлен'); await load(); }, conn ? 'Закрыть' : 'Остановить');
  const text = p => p.query ? h('button', { class: 'db-query mono small', title: 'Показать целиком', onclick: () => modal('Запрос подключения ' + p.id, h('div', {}, dbCode(p.query)), [{ label: 'Закрыть' }], true) }, p.query.slice(0, 300)) : h('span', { class: 'muted' }, '—');
  const draw = () => {
    if (String(getSelection())) return;
    const by = new Map(last.map(p => [p.id, p])), stuck = last.filter(p => (p.by || []).length), shown = last.filter(p => all || (!p.panel && (p.active || p.tx >= 0))).sort((a, b) => b.active - a.active || b.seconds - a.seconds);
    waits.replaceChildren(...(stuck.length ? [h('div', { class: 'card db-danger' }, h('h2', {}, 'Кто кого ждёт'), stuck.map(p => p.by.map(id => { const w = by.get(id); return dbOp(`${p.user} (${p.id}) ждёт ${w ? w.user : ''} (${id}) уже ${dbDur(p.seconds)}`, (w && w.query ? 'Держит: ' + w.query.slice(0, 160) : 'Держит блокировку без активного запроса: транзакция не закончена') + (w && w.tx >= 0 ? ` · транзакция открыта ${dbDur(w.tx)}` : ''), w ? h('button', { class: 'sm danger', onclick: () => kill(w, true) }, 'Закрыть виновника') : null); })))] : []));
    box.replaceChildren(dbCards(['№', 'Пользователь', 'База', ['Время', 'num'], 'Состояние', 'Запрос', ''], shown.map(p => h('tr', { 'data-id': p.id }, h('td', { class: 'mono small' }, p.id), h('td', { class: 'small' }, p.user + (p.host ? '@' + p.host : ''), p.panel ? [' ', badge('панель')] : null), h('td', { class: 'small' }, p.db || '—'), h('td', { class: 'num small' + (p.active && p.seconds > 10 ? ' db-ewarn' : '') }, dbDur(p.seconds)), h('td', { class: 'small muted' }, p.state || '—', p.tx >= 0 ? h('div', {}, 'транзакция ' + dbDur(p.tx)) : null), h('td', { class: 'db-qcell' }, text(p)), actionsCell(p.panel ? null : [p.active ? h('button', { class: 'sm', onclick: () => kill(p, false) }, 'Остановить') : null, h('button', { class: 'sm danger', onclick: () => kill(p, true) }, 'Закрыть')]))), all ? 'Подключений нет' : 'Сейчас ничего не выполняется'));
  };
  const load = async () => { last = await api('GET', `/dbx/${ctx.c}/processes`); draw(); };
  const poll = dbPoll(3000, () => paused || document.querySelector('.overlay') ? null : load()), hold = h('button', { class: 'sm', onclick: () => { paused = !paused; hold.textContent = paused ? 'Продолжить' : 'Пауза'; } }, 'Пауза');
  await load();
  return { el: h('div', {}, dbServerHead(ctx, 'processes'), waits, h('div', { class: 'card' }, h('div', { class: 'row sp gap-b' }, segmented([['', 'Работают'], ['all', 'Все']], '', k => { all = k === 'all'; draw(); }), hold), box)), start: poll.start, leave: poll.stop };
}

async function dbSlowPage(ctx) {
  const eng = ctx.eng, my = eng === 'mysql', r = await api('GET', `/dbx/${ctx.c}/slow`), B = (l, run, cls = '') => h('button', { class: 'sm ' + cls, onclick: guard(run) }, l);
  const enable = async () => {
    if (my) { const s = h('input', { inputmode: 'decimal', value: r.limit && r.limit !== '10' ? r.limit : '1' }); return modal('Журнал медленных запросов', h('div', {}, field('Записывать запросы дольше, секунд', s, 'Для начала подойдёт 1. Маленькое число быстро увеличит журнал.'), r.suggest ? h('p', { class: 'muted small' }, 'Журнал: ' + r.suggest) : null), [{ label: 'Отмена' }, { label: r.on ? 'Сохранить' : 'Включить', primary: true, onclick: () => dbVarSend(ctx, { keep: true, set: [r.suggest ? { name: 'slow_query_log_file', value: r.suggest } : null, { name: 'long_query_time', value: s.value.trim().replace(',', '.') }, { name: 'slow_query_log', value: 'ON' }].filter(Boolean) }) }]); }
    if (r.need === 'extension') return dbVarSend(ctx, { stat: true });
    const v = (await api('GET', `/dbx/${ctx.c}/variables`)).find(x => x.name === 'shared_preload_libraries'), libs = (v && v.value || '').split(',').map(x => x.trim()).filter(Boolean);
    confirmBox('Чтобы включить статистику запросов, PostgreSQL надо перезапустить: сайты несколько секунд не смогут работать с базой. Если сервер не запустится, панель вернёт прежние настройки.', () => dbVarSend(ctx, { keep: true, restart: true, stat: true, set: [{ name: 'shared_preload_libraries', value: [...libs, 'pg_stat_statements'].join(', ') }] }), 'Включить и перезапустить');
  };
  const show = q => modal('Запрос', h('div', {}, h('div', { class: 'db-facts small muted' }, [`${dbNum(q.count)} раз`, 'всего ' + dbSec(q.total), 'в среднем ' + dbSec(q.total / q.count), 'дольше всего ' + dbSec(q.max), r.rows + ': ' + dbNum(q.rows), q.user].filter(Boolean).join(' · ')), dbCode(q.sample || q.query)), [{ label: 'Закрыть' }, q.db && (dbCache.dbs[ctx.c] || []).some(d => d.name === q.db) ? { label: 'Открыть в редакторе', primary: true, onclick: () => { ctx.go(dbHash(ctx.c, { db: q.db, page: 'sql' }, '', { sql: q.sample || q.query })); } } : null].filter(Boolean), true);
  const head = h('div', { class: 'row sp gap-b' }, h('span', { class: 'muted small wrap' }, !r.on ? 'Запросы сейчас не записываются.' : my ? `Записываются запросы дольше ${String(r.limit).replace('.', ',')} с. Журнал: ${r.file}` : 'Статистика по всем запросам с последнего сброса.', r.part ? ' Журнал большой: показан его конец.' : ''), h('div', { class: 'row' }, !r.on ? B('Включить', enable, 'primary') : my ? [B('Порог', enable), B('Выключить', () => dbVarSend(ctx, { keep: true, set: [{ name: 'slow_query_log', value: 'OFF' }] }))] : B('Сбросить', () => confirmBox('Начать статистику заново?', async () => { await api('DELETE', `/dbx/${ctx.c}/slow`); ctx.reload(); }, 'Сбросить'))));
  return { el: h('div', {}, dbServerHead(ctx, 'slow'), h('div', { class: 'card' }, head, r.notice ? h('div', { class: 'err-box' }, r.notice) : null, r.on || r.top.length ? dbCards(['Запрос', 'База', ['Раз', 'num'], ['Всего', 'num'], ['В среднем', 'num'], ['Дольше всего', 'num'], [r.rows[0].toUpperCase() + r.rows.slice(1), 'num']], r.top.map(q => h('tr', {}, h('td', { class: 'db-qcell' }, h('button', { class: 'db-query mono small', onclick: () => show(q) }, q.query.slice(0, 300))), h('td', { class: 'small' }, q.db || '—'), h('td', { class: 'num small' }, dbNum(q.count)), h('td', { class: 'num small' }, dbSec(q.total)), h('td', { class: 'num small' }, dbSec(q.total / q.count)), h('td', { class: 'num small' }, dbSec(q.max)), h('td', { class: 'num small muted' }, dbNum(q.rows)))), 'Медленных запросов пока нет')
    : h('p', { class: 'muted' }, my ? 'Журнал покажет, какие запросы тормозят сайт: обычно им не хватает индекса.' : 'Статистика покажет, какие запросы занимают сервер дольше всего. Нужно расширение pg_stat_statements: оно входит в PostgreSQL.'))) };
}

async function dbVarsPage(ctx) {
  const eng = ctx.eng, my = eng === 'mysql', l = await api('GET', `/dbx/${ctx.c}/variables`), find = h('input', { type: 'search', class: 'filter', placeholder: 'Имя или описание…', 'aria-label': 'Найти переменную', autocapitalize: 'none' }), box = h('div', {}); let only = '';
  const changed = v => v.panel || v.pending || (v.source && !['compiled', ''].includes(v.source)), size = v => my && v.type === 'int' && +v.value >= 65536 && /size|buffer|memory|packet/.test(v.name) ? fmtBytes(+v.value) : !my && /^\d*[kM]?B$/.test(v.unit || '') && +v.value > 0 ? fmtBytes(+v.value * (parseInt(v.unit) || 1) * (/MB/.test(v.unit) ? 1048576 : /kB/.test(v.unit) ? 1024 : 1)) : v.unit && +v.value > 0 ? v.value + ' ' + v.unit : '';
  function edit(v) {
    const bool = v.type === 'bool', on = my ? ['ON', 'OFF'] : ['on', 'off'], opts = bool ? on : v.options, cur = bool ? (/^(1|on|yes|true)$/i.test(v.value) ? on[0] : on[1]) : v.value, i = opts ? dbSelect([...new Set([cur, ...opts])], cur) : h('input', { value: v.value, autocapitalize: 'none', autocomplete: 'off', spellcheck: 'false' });
    const hint = [v.min && v.max ? `от ${v.min} до ${v.max}` : '', v.unit ? 'единица: ' + v.unit + (my ? '' : ', можно писать с единицей: 256MB, 5s') : '', size(v) ? 'сейчас ' + size(v) : ''].filter(Boolean).join('; '), keep = check('Сохранить и после перезапуска сервера', true), now = check('Сразу перезапустить сервер', false);
    if (v.restart) { keep.input.disabled = true; }
    const send = value => dbVarSend(ctx, { keep: !my || !ctx.far && keep.get(), restart: v.restart && now.get(), set: [{ name: v.name, value }] }, r => { if (r.restart) toast('Записано. Подействует после перезапуска сервера'); ctx.reload(); });
    modal(v.name, h('div', {}, v.text ? h('p', { class: 'muted small wrap' }, v.text) : null, field('Значение', i, hint), v.default !== '' && v.default !== v.value ? h('p', { class: 'muted small wrap' }, 'По умолчанию: ' + v.default) : null, my && ctx.far ? h('p', { class: 'muted small' }, 'Действует до перезапуска сервера: файлы настроек удалённой машины панель не меняет.') : my ? keep.el : null, !v.restart ? null : ctx.far ? h('p', { class: 'small db-ewarn' }, 'Подействует только после перезапуска, перезапустить удалённый сервер панель не может.') : [h('p', { class: 'small db-ewarn' }, 'Подействует только после перезапуска. Если сервер с новым значением не запустится, панель вернёт прежнее.'), now.el]),
      [{ label: 'Отмена' }, v.panel ? { label: 'Вернуть исходное', onclick: () => send(null) } : null, { label: 'Сохранить', primary: true, onclick: () => send(i.value.trim()) }].filter(Boolean));
  }
  const draw = () => {
    const q = find.value.trim().toLowerCase(), s = l.filter(v => (!only || changed(v)) && (v.name + ' ' + (v.text || '')).toLowerCase().includes(q)).sort((a, b) => b.name.toLowerCase().includes(q) - a.name.toLowerCase().includes(q) || 0);
    box.replaceChildren(dbCards(['Переменная', 'Значение', 'Описание', ''], s.slice(0, 150).map(v => h('tr', { 'data-name': v.name }, h('td', { class: 'mono small wrap' }, v.name, h('div', { class: 'db-badges' }, v.panel ? badge('изменена панелью', 'ok') : null, v.pending ? badge('ждёт перезапуска', 'warn') : null)), h('td', { class: 'mono small wrap' }, v.value === '' ? h('span', { class: 'muted' }, 'пусто') : v.value.length > 200 ? v.value.slice(0, 200) + '…' : v.value, size(v) ? h('div', { class: 'muted' }, size(v)) : null), h('td', { class: 'small muted wrap' }, v.text || '', v.restart ? h('div', {}, 'нужен перезапуск') : null), actionsCell(v.fixed || my && ctx.far && v.restart ? null : h('button', { class: 'sm', onclick: () => edit(v) }, 'Изменить')))), only && !q ? 'Настройки не менялись' : 'Не найдено'),
      s.length > 150 ? h('p', { class: 'muted small' }, `Показаны первые 150 из ${s.length}. Уточните поиск.`) : '');
  };
  find.addEventListener('input', draw); draw();
  const pend = l.filter(v => v.pending);
  return { el: h('div', {}, dbServerHead(ctx, 'variables'), pend.length ? h('div', { class: 'card row sp' }, h('span', {}, 'Ждут перезапуска: ' + pend.map(v => v.name).join(', ')), ctx.far ? null : h('button', { class: 'sm', onclick: () => confirmBox('Перезапустить сервер баз? Сайты несколько секунд не смогут работать с базой.', () => dbVarSend(ctx, { restart: true }), 'Перезапустить') }, 'Перезапустить')) : null, h('div', { class: 'card' }, h('div', { class: 'row sp gap-b' }, segmented([['', 'Все', l.length], ['c', 'Изменённые', l.filter(changed).length]], '', k => { only = k; draw(); }), find), box)) };
}

async function dbSizesPage(ctx) {
  const eng = ctx.eng, r = await api('GET', `/dbx/${ctx.c}/sizes`), top = Math.max(1, ...r.big.map(x => x.size)), link = x => h('a', { class: 'db-link', href: '#' + dbHash(ctx.c, x) }, x.db + ' › ' + (x.schema && x.schema !== 'public' ? x.schema + '.' : '') + x.name);
  const drop = x => dbPlan(ctx, { op: 'index_drop', db: x.db, schema: x.schema, name: x.name, item: x.index, online: eng === 'postgres' }, { title: 'Удалить индекс ' + x.index, label: 'Удалить', danger: true, ok: 'Индекс удалён' });
  return { el: h('div', {}, dbServerHead(ctx, 'sizes'), h('div', { class: 'card' }, h('h2', {}, 'Самые большие таблицы'), dbCards(['Таблица', ['Размер', 'num'], '', ['Строк', 'num']], r.big.map(x => h('tr', {}, h('td', { class: 'wrap' }, link(x)), h('td', { class: 'num' }, fmtBytes(x.size)), h('td', { class: 'db-barcell' }, h('div', { class: 'db-bar', style: `width:${Math.max(1, 100 * x.size / top)}%` })), h('td', { class: 'num muted' }, dbEst(x.rows)))), 'Таблиц пока нет')),
    h('div', { class: 'card' }, h('h2', {}, 'Индексы, которыми не пользовались'), h('p', { class: 'muted small' }, r.note || `Каждый индекс замедляет запись и занимает место. Наблюдение идёт с ${fmtDate(r.since)}: если это недавно, выводы делать рано.`), r.note ? null : dbCards(['Индекс', 'Таблица', ['Размер', 'num'], ''], r.unused.map(x => h('tr', {}, h('td', { class: 'wrap' }, x.index), h('td', { class: 'wrap' }, link(x)), h('td', { class: 'num muted' }, x.size ? fmtBytes(x.size) : ''), actionsCell(h('button', { class: 'sm danger', onclick: guard(() => drop(x)) }, 'Удалить')))), 'Все индексы используются'))) };
}
