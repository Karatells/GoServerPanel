'use strict';
// Базы данных: изменение структуры — столбцы, индексы, связи, операции, код процедур и представлений.

Object.assign(DB_ICONS, {
  plus: '<path d="M12 5v14M5 12h14"/>',
  down: '<path d="M12 4v15M5 12l7 7 7-7"/>',
  up: '<path d="M12 20V5M5 12l7-7 7 7"/>',
});
const dbDrafts = new Map(); // неприменённая структура: переход в другой раздел её не теряет
const dbOptCache = {};
function dbChoices(c, db) {
  const eng = dbEngOf(c), k = c + '/' + (eng === 'mysql' ? '' : db);
  return dbOptCache[k] || (dbOptCache[k] = api('GET', `/dbx/${c}/choices?` + dbQ({ db: eng === 'mysql' ? '' : db })).catch(e => { delete dbOptCache[k]; throw e; }));
}
const dbList = (id, items) => h('datalist', { id }, items.map(x => Array.isArray(x) ? h('option', { value: x[0] }, x[1]) : h('option', { value: x })));
let dbSeq = 0;
// поле с подсказками из списка
function dbPickInput(items, value, attrs = {}) { const id = 'dbl' + ++dbSeq, i = h('input', { list: id, autocapitalize: 'none', autocomplete: 'off', spellcheck: 'false', value, ...attrs }); return { input: i, el: h('div', {}, i, dbList(id, items)) }; }
const dbSelect = (items, value, attrs) => { const s = h('select', attrs || {}, items.map(x => { const [v, l] = Array.isArray(x) ? x : [x, x]; return h('option', { value: v }, l); })); if (value != null) s.value = value; return s; };

// ---------- план и выполнение ----------
function dbFresh(ctx, db) { ctx.tree.forget(db); delete dbNames[ctx.c + '/' + db]; delete dbOptCache[ctx.c + '/' + (ctx.eng === 'mysql' ? '' : db)]; }
// Ответ сервера или задачи. onDone вызывается, когда работа закончена.
function dbFinish(r, title, onDone) {
  if (r.job) return jobModal(r.job, title, onDone, '/dbx/jobs/' + r.job + '/cancel');
  onDone(r);
}
// Показывает, что будет выполнено. o: title, label, backup, danger, quick (без окна, если не о чем предупредить), done
async function dbPlan(ctx, ddl, o) {
  const path = `/dbx/${ctx.c}/ddl`, p = await api('POST', path, { ...ddl, plan: true });
  const under = [...document.querySelectorAll('.overlay:not(.fm-menu)')].pop(); // форма ждёт под планом: отмена вернёт в неё
  const after = r => { if (under) under.remove(); dbFresh(ctx, ddl.db); if (!o.silent) toast(o.ok || 'Готово'); if (o.done) o.done(r); else ctx.reload(); };
  const send = extra => api('POST', path, { ...ddl, print: p.print, ...extra });
  if (o.quick && !p.warn.length) return dbFinish(await send({}), o.title, after);
  const keep = o.backup ? check(`Сначала сделать копию таблицы (${fmtBytes(p.size)})`, p.size <= 1 << 30) : null;
  const many = p.sql.length > 1;
  const run = async extra => {
    try { const r = await send({ backup: !!(keep && keep.get()), ...extra }); setTimeout(() => dbFinish(r, o.title, after)); } catch (e) {
      const d = e.data || {};
      if (d.stale) { setTimeout(guard(() => dbPlan(ctx, ddl, o))); toast(e.message, true); return; }
      if (d.rebuild) { confirmBox('Сервер не умеет сделать это на ходу: таблица будет перестроена целиком, и запись в неё остановится до конца работы. Продолжить?', () => { m.close(); return run({ rebuild: true }); }, 'Перестроить'); return false; }
      if (d.done) { dbFresh(ctx, ddl.db); throw new Error(`${e.message}\n\nУже выполнено команд: ${d.done} из ${p.sql.length}. Ошибка в команде:\n${d.sql}`); }
      throw e;
    }
  };
  const m = modal(o.title, h('div', {}, p.warn.length ? h('ul', { class: 'db-warns' }, p.warn.map(w => h('li', {}, w))) : null, dbCode(p.sql.map(x => x + ';').join('\n')),
    many ? h('p', { class: 'muted small' }, ctx.eng === 'postgres' ? 'Команды выполнятся одной транзакцией: при ошибке ничего не изменится.' : 'MySQL фиксирует каждую команду сразу: при ошибке выполненные раньше останутся.') : null, keep && keep.el),
  [{ label: 'Отмена' }, { label: o.label || 'Применить', primary: true, onclick: () => run({}) }], true);
  if (o.danger) m.el.querySelector('.foot .primary').classList.add('danger');
  return false;
}

// ---------- столбцы ----------
const DB_COLTYPES = {
  mysql: [['INT', 'целое, до 2 млрд'], ['INT UNSIGNED', 'целое без знака, до 4 млрд'], ['BIGINT', 'большое целое'], ['BIGINT UNSIGNED', 'большое целое без знака'], ['TINYINT(1)', 'да или нет: 1 или 0'], ['SMALLINT', 'целое до 32 767'], ['DECIMAL(10,2)', 'точное дробное: деньги'], ['DOUBLE', 'приближённое дробное'], ['VARCHAR(255)', 'строка до 255 знаков'], ['CHAR(36)', 'строка постоянной длины'], ['TEXT', 'текст до 64 КБ'], ['MEDIUMTEXT', 'текст до 16 МБ'], ['LONGTEXT', 'текст до 4 ГБ'], ['DATE', 'дата'], ['DATETIME', 'дата и время'], ['TIMESTAMP', 'дата и время с учётом часового пояса'], ['TIME', 'время'], ['YEAR', 'год'], ["ENUM('a','b')", 'одно значение из списка'], ["SET('a','b')", 'несколько значений из списка'], ['JSON', 'данные JSON'], ['BLOB', 'двоичные данные до 64 КБ'], ['MEDIUMBLOB', 'двоичные данные до 16 МБ'], ['VARBINARY(255)', 'двоичная строка'], ['BINARY(16)', 'двоичная строка постоянной длины']],
  postgres: [['integer', 'целое, до 2 млрд'], ['bigint', 'большое целое'], ['smallint', 'целое до 32 767'], ['numeric(10,2)', 'точное дробное: деньги'], ['double precision', 'приближённое дробное'], ['text', 'текст любой длины'], ['varchar(255)', 'строка до 255 знаков'], ['boolean', 'да или нет'], ['timestamptz', 'дата и время с учётом часового пояса'], ['timestamp', 'дата и время без пояса'], ['date', 'дата'], ['time', 'время'], ['interval', 'промежуток времени'], ['uuid', 'уникальный номер UUID'], ['jsonb', 'данные JSON'], ['json', 'данные JSON как есть'], ['bytea', 'двоичные данные'], ['inet', 'адрес IP'], ['text[]', 'массив строк'], ['integer[]', 'массив чисел'], ['tsvector', 'для полнотекстового поиска']],
};
const dbCol = c => ({ name: c.name, type: c.type, null: !!c.null, default: c.default ?? null, auto: !!c.auto, generated: c.generated || '', stored: !!c.stored, extra: c.extra || '', collation: c.collation || '', comment: c.comment || '', check: c.check || '' });
const dbSame = (a, b) => JSON.stringify(a) === JSON.stringify(b);
const dbTextType = t => /char|text|enum|^set\b|citext/i.test(t);
const dbNumType = t => /^\s*(tinyint|smallint|mediumint|int|integer|bigint|decimal|numeric|float|double|real|serial)/i.test(t);
const dbLit = (eng, s) => "'" + (eng === 'mysql' ? s.replace(/\\/g, '\\\\') : s).replace(/'/g, "''") + "'";
// Значение по умолчанию: вид и текст для формы
function dbDefault(eng, d) {
  if (d == null) return ['none', ''];
  const s = d.trim(), m = /^'((?:[^']|'')*)'(::[\w "[\]().,]+)?$/.exec(s);
  if (/^null(::.*)?$/i.test(s)) return ['null', ''];
  if (/^(current_timestamp|now)(\(\d?\))?$/i.test(s)) return ['now', s];
  if (m) return ['value', eng === 'mysql' ? m[1].replace(/''/g, "'").replace(/\\\\/g, '\\') : m[1].replace(/''/g, "'")];
  if (/^-?\d+(\.\d+)?$/.test(s) || /^(true|false)$/i.test(s)) return ['value', s];
  return ['expr', s];
}

function dbColForm(ctx, col, o) { // o: pk, opts, isNew, save(col, pk)
  const eng = ctx.eng, my = eng === 'mysql', c = dbCol(col), types = DB_COLTYPES[eng];
  const name = h('input', { value: c.name, autocapitalize: 'none', autocomplete: 'off', maxlength: 64 }), type = dbPickInput(types.concat((o.enums || []).map(e => [e, 'перечисление'])), c.type, { 'aria-label': 'Тип' });
  const quick = h('div', { class: 'db-types' }, (my ? ['INT', 'VARCHAR(255)', 'TEXT', 'DATETIME', 'DECIMAL(10,2)', 'TINYINT(1)', 'JSON'] : ['integer', 'text', 'timestamptz', 'numeric(10,2)', 'boolean', 'uuid', 'jsonb']).map(t => h('button', { type: 'button', class: 'sm', onclick: e => { e.preventDefault(); type.input.value = t; sync(); } }, t)));
  const note = h('small', { class: 'muted' }), nul = check('Может быть пустым (NULL)', c.null), auto = check('Автонумерация', c.auto), pk = check('Первичный ключ', o.pk);
  const [k0, v0] = dbDefault(eng, c.default), serial = !my && c.auto && !c.extra;
  const kind = dbSelect([['none', 'нет'], ['value', 'значение'], ['now', 'текущее время'], ['null', 'NULL'], ['expr', 'выражение SQL']], k0), val = h('input', { value: v0, autocapitalize: 'none', autocomplete: 'off', 'aria-label': 'Значение по умолчанию' });
  const comment = h('input', { value: c.comment }), gen = h('input', { class: 'mono', value: c.generated, autocapitalize: 'none', placeholder: my ? 'price * qty' : 'price * qty' }), stored = check('Хранить на диске, а не считать при чтении', c.stored);
  const coll = dbPickInput((o.opts && o.opts.collations) || [], c.collation), upd = check('Обновлять время при каждом изменении строки', /on update/i.test(c.extra));
  const defBox = h('div', { class: 'db-def' }, kind, val), defField = field('По умолчанию', defBox), collField = field('Сопоставление', coll.el, 'Правила сравнения и сортировки текста. Пусто — как у таблицы.'), genField = field('Вычисляемый столбец', gen, 'Выражение из других столбцов. Пусто — обычный столбец.');
  const more = h('details', { open: !!(c.generated || upd.get()) }, h('summary', {}, 'Дополнительно'), collField, genField, my ? stored.el : null, my ? upd.el : null);
  let touched = false;
  function sync() {
    const t = type.input.value.trim(), hit = types.find(x => x[0].toLowerCase() === t.toLowerCase()) || types.find(x => x[0].split(/[( ]/)[0].toLowerCase() === t.split(/[( ]/)[0].toLowerCase());
    note.textContent = hit ? hit[1] : t ? '' : 'Выберите из списка или впишите';
    const g = !!gen.value.trim(), a = auto.get();
    val.classList.toggle('hidden', !['value', 'expr'].includes(kind.value)); val.classList.toggle('mono', kind.value === 'expr'); defField.classList.toggle('hidden', g || a); collField.classList.toggle('hidden', !dbTextType(t));
    auto.el.classList.toggle('hidden', g || !(dbNumType(t) || a)); stored.el.classList.toggle('hidden', !g); upd.el.classList.toggle('hidden', !/datetime|timestamp/i.test(t));
    if (pk.get() && nul.get()) nul.input.checked = false; nul.input.disabled = pk.get();
  }
  type.input.addEventListener('input', sync); gen.addEventListener('input', sync); [kind, val].forEach(e => e.addEventListener('input', () => { touched = true; sync(); }));
  [auto, pk].forEach(x => x.input.addEventListener('change', () => { if (x === auto && auto.get() && o.isNew) { pk.input.checked = true; } sync(); }));
  const m = modal(o.isNew ? 'Новый столбец' : 'Столбец ' + col.name, h('div', {}, field('Имя', name), h('div', { class: 'f' }, h('label', { class: 'f' }, h('span', {}, 'Тип'), type.el, note), quick), h('div', { class: 'db-flags' }, nul.el, pk.el, auto.el), defField, field('Комментарий', comment), more),
    [{ label: 'Отмена' }, { label: o.isNew ? 'Добавить' : 'Сохранить', primary: true, onclick: () => {
      const n = { ...c, name: name.value.trim(), type: type.input.value.trim(), null: nul.get() && !pk.get(), comment: comment.value, generated: gen.value.trim(), auto: auto.get() };
      if (!n.name) throw new Error('Укажите имя столбца'); if (!n.type) throw new Error('Укажите тип');
      if (o.taken && o.taken(n.name)) throw new Error('Столбец с таким именем уже есть');
      n.stored = n.generated ? (my ? stored.get() : true) : false;
      n.collation = dbTextType(n.type) ? coll.input.value.trim() : '';
      if (n.check && n.type !== c.type && /json_valid/i.test(n.check)) n.check = '';
      if (n.generated || n.auto) { if (!(serial && n.auto)) n.default = null; } else {
        if (c.auto && serial && !touched) n.default = null;
        if (touched) { const v = val.value; n.default = { none: null, null: 'NULL', now: my ? 'CURRENT_TIMESTAMP' + (/\((\d)\)/.exec(n.type) || [''])[0] : 'now()', expr: v.trim() || null, value: dbNumType(n.type) && /^-?\d+(\.\d+)?$/.test(v.trim()) ? v.trim() : /^bool/i.test(n.type) && /^(true|false)$/i.test(v.trim()) ? v.trim().toLowerCase() : dbLit(eng, v) }[kind.value]; }
      }
      if (my && n.auto) n.default = null;
      if (my) { const has = /on update/i.test(n.extra), want = upd.get() && /datetime|timestamp/i.test(n.type); if (has !== want) n.extra = want ? 'on update CURRENT_TIMESTAMP' + (/\((\d)\)/.exec(n.type) || [''])[0] : n.extra.replace(/on update \S+/i, '').trim(); } else if (!n.auto) n.extra = '';
      o.save(n, pk.get());
    } }]);
  sync();
  if (o.isNew && !matchMedia('(pointer: coarse)').matches) name.select();
  return m;
}

// Список столбцов с накоплением правок. d: { list: [{ old, orig, col, drop, pk }], pk0: [имена] }
const dbDraftOf = t => ({ sig: JSON.stringify([t.columns, t.key]), pk0: ((t.indexes.find(i => i.primary) || {}).cols || []).map(c => c.name), list: t.columns.map(c => ({ old: c.name, orig: dbCol(c), col: dbCol(c), pk: ((t.indexes.find(i => i.primary) || {}).cols || []).findIndex(x => x.name === c.name) + 1 })) });
function dbDiff(eng, d) {
  const live = d.list.filter(x => !x.drop), out = d.list.filter(x => x.drop).map(x => ({ old: x.old, drop: true })), moved = new Set();
  if (eng === 'mysql') { // переставлены те, кто не входит в самую длинную часть с прежним порядком
    const old = live.filter(x => x.old), idx = old.map(x => x.at), len = [], prev = []; let best = -1;
    for (let i = 0; i < idx.length; i++) { len[i] = 1; prev[i] = -1; for (let j = 0; j < i; j++) if (idx[j] < idx[i] && len[j] + 1 > len[i]) { len[i] = len[j] + 1; prev[i] = j; } if (best < 0 || len[i] > len[best]) best = i; }
    const keep = new Set(); for (let i = best; i >= 0; i = prev[i]) keep.add(old[i]);
    old.forEach(x => { if (!keep.has(x)) moved.add(x); });
  }
  live.forEach((x, i) => {
    const after = i ? live[i - 1].col.name : '';
    if (!x.old) out.push({ col: x.col, after: eng === 'mysql' ? after : undefined }); else if (moved.has(x)) out.push({ old: x.old, col: x.col, after }); else if (!dbSame(x.orig, x.col)) out.push({ old: x.old, col: x.col });
  });
  const pk = live.filter(x => x.pk).sort((a, b) => a.pk - b.pk), was = d.pk0;
  const samePk = pk.length === was.length && pk.every((x, i) => x.old === was[i]);
  return { changes: out, primary: samePk ? undefined : pk.map(x => x.col.name), moved };
}
function dbColsEditor(ctx, d, o) { // o: opts, enums, view (только чтение), fk(name), onchange, foot
  const eng = ctx.eng, my = eng === 'mysql', el = h('div', {});
  d.list.forEach((x, i) => { if (x.at == null) x.at = i; });
  const nextPk = () => Math.max(0, ...d.list.map(x => x.pk || 0)) + 1;
  const form = (x, isNew) => dbColForm(ctx, x.col, { pk: !!x.pk, isNew, opts: o.opts, enums: o.enums, taken: n => d.list.some(y => y !== x && !y.drop && (my ? y.col.name.toLowerCase() === n.toLowerCase() : y.col.name === n)), save: (col, pk) => { x.col = col; x.pk = pk ? x.pk || nextPk() : 0; if (isNew) d.list.push(x); changed(); } });
  const add = () => form({ old: '', orig: null, pk: 0, col: dbCol({ name: '', type: my ? 'VARCHAR(255)' : 'text', null: true }) }, true);
  const move = (x, by) => { const l = d.list, i = l.indexOf(x); let j = i + by; while (l[j] && l[j].drop) j += by; if (!l[j]) return; l.splice(i, 1); l.splice(j, 0, x); changed(); };
  const changed = () => { draw(); o.onchange && o.onchange(); };
  function draw() {
    const { moved } = dbDiff(eng, d), live = d.list.filter(x => !x.drop), y = scrollY;
    const mini = (ic, label, run, off, cls = '') => h('button', { class: 'iconbtn ' + cls, title: label, 'aria-label': label, disabled: off, onclick: e => { e.stopPropagation(); run(); } }, icon(ic, 17));
    const rows = d.list.map(x => {
      const c = x.col, st = x.drop ? 'удаляется' : !x.old ? 'новый' : !dbSame(x.orig, c) || !!x.pk !== d.pk0.includes(x.old) ? 'изменён' : moved.has(x) ? 'перемещён' : '', ref = o.fk && x.old && o.fk(x.old);
      return h('tr', { 'data-name': c.name, class: !o.table ? '' : x.drop ? 'del' : !x.old ? 'new' : st ? 'chg' : '' }, h('td', {}, o.view ? h('b', {}, c.name) : h('button', { class: 'db-colname', disabled: x.drop, onclick: () => form(x) }, c.name), x.pk ? h('span', { class: 'db-key', title: 'Первичный ключ' }, icon('key', 14)) : null, ref ? h('span', { class: 'muted small' }, ' → ' + ref) : null, st && o.table ? h('span', { class: 'db-st' }, st) : null, x.old && x.old !== c.name ? h('div', { class: 'muted small' }, 'было ' + x.old) : null, c.comment ? h('div', { class: 'muted small wrap' }, c.comment) : null),
        h('td', { class: 'mono wrap' }, c.type), h('td', {}, c.null ? h('span', { class: 'db-null' }, 'NULL') : h('span', { class: 'muted small' }, 'нет')), h('td', { class: 'mono wrap' }, c.default == null ? '' : c.default),
        h('td', { class: 'muted small wrap' }, [c.auto ? 'автонумерация' : '', my ? c.extra : '', c.generated ? 'вычисляется: ' + c.generated : '', c.collation].filter(Boolean).join(' · ')),
        o.view ? null : h('td', { class: 'actions' }, h('div', { class: 'row end db-acts' }, x.drop ? h('button', { class: 'sm', onclick: () => { x.drop = false; changed(); } }, 'Вернуть') : [my || !o.table ? [mini('up', 'Выше', () => move(x, -1), live[0] === x), mini('down', 'Ниже', () => move(x, 1), live.at(-1) === x)] : null, mini('pencil', 'Изменить столбец ' + c.name, () => form(x)), mini('trash', 'Удалить столбец ' + c.name, () => { if (x.old) x.drop = true; else d.list.splice(d.list.indexOf(x), 1); changed(); })])));
    });
    el.replaceChildren(dbCards(['Столбец', 'Тип', 'NULL', 'По умолчанию', 'Дополнительно', ...(o.view ? [] : [''])], rows, 'Столбцов пока нет'));
    scrollTo(0, y);
  }
  draw();
  return { el, add, draw, push: (col, pk) => { d.list.push({ old: '', orig: null, col: dbCol(col), pk: pk ? nextPk() : 0, at: d.list.length }); changed(); } };
}
const dbEnums = (ctx, db) => ctx.eng === 'mysql' ? [] : (dbCache.objs[ctx.c + '/' + db] || []).filter(o => o.type === 'enum').map(o => dbName(ctx.eng, o));

async function dbStructureEdit(ctx, cur, t) {
  const key = [ctx.c, cur.db, cur.schema, cur.name].join('/'), can = t.type === 'table' || t.type === 'foreign', opts = can ? await dbChoices(ctx.c, cur.db).catch(() => ({})) : {};
  let d = dbDrafts.get(key); const now = dbDraftOf(t);
  if (d && d.sig !== now.sig) { dbDrafts.delete(key); d = null; toast('Структура таблицы изменилась, прежний черновик сброшен', true); }
  d = d || now;
  const bar = h('div', { class: 'db-ebar hidden' });
  const fk = n => (t.fks.find(f => f.cols.includes(n)) || { ref: {} }).ref.name;
  const send = () => { const x = dbDiff(ctx.eng, d); return { op: 'alter', ...dbRef(cur), changes: x.changes, primary: x.primary }; };
  const apply = guard(() => dbPlan(ctx, send(), { title: 'Изменить таблицу ' + cur.name, backup: d.list.some(x => x.drop), ok: 'Структура изменена', done: () => { dbDrafts.delete(key); ctx.reload(); } }));
  function drawBar() {
    const x = dbDiff(ctx.eng, d), n = x.changes.length + (x.primary ? 1 : 0); bar.classList.toggle('hidden', !n);
    if (n) dbDrafts.set(key, d); else dbDrafts.delete(key);
    bar.replaceChildren(h('div', { class: 'row sp' }, h('span', {}, h('b', {}, 'Не применено: '), fmPlural(n, 'правка', 'правки', 'правок')), h('div', { class: 'row' }, h('button', { class: 'sm', onclick: () => { dbDrafts.delete(key); ctx.reload(); } }, 'Отменить всё'), h('button', { class: 'sm primary', title: 'Ctrl+S', onclick: apply }, 'Проверить и применить'))));
  }
  const ed = dbColsEditor(ctx, d, { opts, enums: dbEnums(ctx, cur.db), view: !can, fk, table: true, onchange: drawBar }); drawBar();
  const noKey = can && ctx.eng === 'mysql' && !t.key.length && t.type === 'table';
  const addId = guard(() => { let n = 'id'; while (t.columns.some(c => c.name.toLowerCase() === n)) n = n === 'id' ? 'row_id' : '_' + n; return dbPlan(ctx, { op: 'alter', ...dbRef(cur), changes: [{ col: dbCol({ name: n, type: 'BIGINT UNSIGNED', auto: true }), after: '' }], primary: [n] }, { title: 'Добавить ключ' }); });
  return { el: h('div', { class: 'card db-card db-struct' }, h('div', { class: 'db-tools' }, h('span', { class: 'muted small' }, fmPlural(t.columns.length, 'столбец', 'столбца', 'столбцов')), can ? h('button', { class: 'sm', onclick: ed.add }, '+ Столбец') : null),
    noKey ? h('div', { class: 'db-warn' }, 'У таблицы нет ключа: строки в ней труднее найти и править. ', h('button', { class: 'sm', onclick: addId }, 'Добавить столбец-номер')) : null, h('div', { class: 'db-pad' }, ed.el), bar),
    keys: e => { if ((e.ctrlKey || e.metaKey) && e.code === 'KeyS') { e.preventDefault(); if (dbDrafts.has(key)) apply(); } } };
}

// ---------- индексы, связи, проверки ----------
function dbDupes(t) { // индекс — начало другого: он лишний
  const out = {}, sig = i => i.cols.map(c => c.name + (c.len || '') + (c.desc ? '-' : ''));
  for (const a of t.indexes) {
    if (a.primary || a.where || !/^btree$/i.test(a.method)) continue; const s = sig(a);
    const b = t.indexes.find(x => x !== a && !x.where && /^btree$/i.test(x.method) && !out[x.name] && s.every((v, i) => sig(x)[i] === v) && (!a.unique || (x.unique && x.cols.length === s.length)));
    if (b) out[a.name] = b.name;
  }
  return out;
}
function dbIndexForm(ctx, cur, t) {
  const my = ctx.eng === 'mysql', cols = [{ name: '' }], box = h('div', {}), name = h('input', { autocapitalize: 'none', placeholder: 'пусто — подберётся само' });
  const kind = dbSelect(my ? [['', 'Обычный'], ['unique', 'Уникальный: значения не повторяются'], ['fulltext', 'Полнотекстовый: поиск слов'], ['spatial', 'Пространственный: координаты']] : [['', 'Обычный'], ['unique', 'Уникальный: значения не повторяются']]);
  const method = dbSelect([['btree', 'btree — сравнение и сортировка'], ['gin', 'gin — jsonb, массивы, поиск слов'], ['gist', 'gist — диапазоны, геометрия'], ['brin', 'brin — огромные таблицы по времени'], ['hash', 'hash — только равенство']]), where = h('input', { class: 'mono', autocapitalize: 'none', placeholder: 'deleted_at IS NULL' }), online = check('Не останавливать запись (CONCURRENTLY)', t.rows > 100000);
  function draw() {
    box.replaceChildren(...cols.map((c, i) => {
      const s = dbSelect([['', '— столбец —'], ...t.columns.map(x => [x.name, x.name + ' · ' + x.type]), ...(my ? [] : [['\0', 'выражение…']])], c.expr ? '\0' : c.name, { 'aria-label': 'Столбец ' + (i + 1), onchange: e => { c.expr = e.target.value === '\0'; c.name = c.expr ? '' : e.target.value; const x = t.columns.find(y => y.name === c.name); c.len = my && x && /text|blob/i.test(x.type) && kind.value !== 'fulltext' ? 100 : 0; draw(); } });
      return h('div', { class: 'db-line' }, s, c.expr ? h('input', { class: 'mono', placeholder: 'lower(email)', 'aria-label': 'Выражение', value: c.name, oninput: e => { c.name = e.target.value; } }) : null,
        my && c.name && kind.value !== 'fulltext' && dbTextType((t.columns.find(y => y.name === c.name) || {}).type || '') ? h('input', { class: 'w-xs', inputmode: 'numeric', placeholder: 'длина', title: 'Сколько первых знаков входит в индекс', 'aria-label': 'Длина', value: c.len || '', oninput: e => { c.len = +e.target.value || 0; } }) : null,
        ['', 'unique'].includes(kind.value) && (my || method.value === 'btree') ? h('button', { type: 'button', class: 'sm', title: 'Порядок', onclick: () => { c.desc = !c.desc; draw(); } }, c.desc ? 'по убыванию' : 'по возрастанию') : null,
        !my && ['gin', 'gist'].includes(method.value) ? h('input', { class: 'w-m mono', placeholder: 'класс, например gin_trgm_ops', 'aria-label': 'Класс операторов', value: c.ops || '', oninput: e => { c.ops = e.target.value.trim(); } }) : null,
        cols.length > 1 ? h('button', { type: 'button', class: 'iconbtn', title: 'Убрать', 'aria-label': 'Убрать столбец', onclick: () => { cols.splice(i, 1); draw(); } }, '×') : null);
    }), h('button', { type: 'button', class: 'sm', onclick: () => { cols.push({ name: '' }); draw(); } }, '+ Столбец'));
  }
  kind.addEventListener('change', draw); method.addEventListener('change', draw); draw();
  modal('Новый индекс', h('div', {}, field('Вид', kind), h('div', { class: 'f' }, h('span', { class: 'muted small' }, 'Столбцы по порядку'), box), my ? null : [field('Устройство', method), field('Условие', where, 'Индекс только для части строк. Пусто — для всех.'), online.el], field('Имя', name)),
    [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: async () => {
      const list = cols.filter(c => c.name.trim()); if (!list.length) throw new Error('Выберите столбец');
      return dbPlan(ctx, { op: 'index_add', ...dbRef(cur), online: !my && online.get(), index: { name: name.value.trim(), unique: kind.value === 'unique', method: my ? (kind.value === 'unique' ? '' : kind.value) : method.value, where: my ? '' : where.value.trim(), cols: list.map(c => ({ name: c.name, expr: c.expr || undefined, len: c.len || undefined, desc: c.desc || undefined, ops: c.ops || undefined })) } }, { title: 'Новый индекс', label: 'Создать', ok: 'Индекс создан' });
    } }]);
}
const DB_RULES = [['', 'запретить'], ['CASCADE', 'удалить или изменить следом'], ['SET NULL', 'записать NULL'], ['NO ACTION', 'NO ACTION'], ['SET DEFAULT', 'значение по умолчанию']];
function dbFKForm(ctx, cur, t) {
  const my = ctx.eng === 'mysql', objs = (dbCache.objs[ctx.c + '/' + cur.db] || []).filter(o => o.type === 'table'), label = o => (o.schema && o.schema !== 'public' ? o.schema + '.' : '') + o.name;
  const table = dbSelect([['', '— таблица —'], ...objs.map((o, i) => [String(i), label(o)])]), box = h('div', {}), name = h('input', { autocapitalize: 'none', placeholder: 'пусто — подберётся само' }), del = dbSelect(DB_RULES), upd = dbSelect(DB_RULES), pairs = [['', '']]; let ref = null;
  const draw = () => box.replaceChildren(...pairs.map((p, i) => {
    const bad = p[0] && p[1] && ref && (() => { const n = c => (c.type || '').toLowerCase().replace(/int\(\d+\)/, 'int'), a = t.columns.find(c => c.name === p[0]), b = ref.columns.find(c => c.name === p[1]); return a && b && n(a) !== n(b) ? `${a.type} и ${b.type}: типы разные` : ''; })();
    return h('div', {}, h('div', { class: 'db-line' }, dbSelect([['', '— столбец —'], ...t.columns.map(c => [c.name, c.name + ' · ' + c.type])], p[0], { 'aria-label': 'Столбец', onchange: e => { p[0] = e.target.value; draw(); } }), h('span', { class: 'muted' }, '→'), dbSelect([['', ref ? '— столбец —' : 'сначала таблица'], ...(ref ? ref.columns.map(c => [c.name, c.name + ' · ' + c.type]) : [])], p[1], { 'aria-label': 'На что ссылается', disabled: !ref, onchange: e => { p[1] = e.target.value; draw(); } })), bad ? h('small', { class: 'db-ewarn' }, bad) : null);
  }), h('button', { type: 'button', class: 'sm', onclick: () => { pairs.push(['', '']); draw(); } }, '+ Столбец'));
  table.addEventListener('change', guard(async () => { ref = null; const o = objs[+table.value]; if (table.value !== '' && o) { ref = await api('GET', `/dbx/${ctx.c}/table?` + dbQ({ db: cur.db, schema: o.schema, name: o.name })); if (ref.key.length === 1) pairs[0][1] = ref.key[0]; } draw(); })); draw();
  modal('Новый внешний ключ', h('div', {}, field('Ссылается на таблицу', table), h('div', { class: 'f' }, h('span', { class: 'muted small' }, 'Столбцы'), box), field('Если строку там удалят', del), field('Если её ключ изменят', upd), field('Имя', name)),
    [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: async () => {
      const l = pairs.filter(p => p[0] && p[1]), o = objs[+table.value]; if (table.value === '' || !l.length) throw new Error('Выберите таблицу и столбцы');
      return dbPlan(ctx, { op: 'fk_add', ...dbRef(cur), fk: { name: name.value.trim(), cols: l.map(p => p[0]), ref: { db: cur.db, schema: o.schema, name: o.name }, ref_cols: l.map(p => p[1]), on_delete: del.value, on_update: upd.value } }, { title: 'Новый внешний ключ', label: 'Создать', ok: 'Ключ создан' });
    } }]);
}
function dbCheckForm(ctx, cur) {
  const e = h('input', { class: 'mono', autocapitalize: 'none', placeholder: 'price >= 0' }), name = h('input', { autocapitalize: 'none', placeholder: 'пусто — подберётся само' });
  modal('Новая проверка', h('div', {}, h('p', { class: 'muted small' }, 'Сервер не запишет строку, для которой условие ложно.'), field('Условие', e), field('Имя', name)), [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: () => dbPlan(ctx, { op: 'check_add', ...dbRef(cur), item: name.value.trim(), expr: e.value.trim() }, { title: 'Новая проверка', label: 'Создать' }) }]);
}

// ---------- новая таблица ----------
const dbNewDrafts = {};
async function dbCreatePage(ctx, cur) {
  const eng = ctx.eng, my = eng === 'mysql', opts = await dbChoices(ctx.c, cur.db).catch(() => ({})), key = ctx.c + '/' + cur.db;
  const d = dbNewDrafts[key] || (dbNewDrafts[key] = { pk0: [], list: [], name: '', comment: '', engine: 'InnoDB', coll: '', schema: 'public' });
  const info = (dbCache.dbs[ctx.c] || []).find(x => x.name === cur.db) || {}, schemas = [...new Set((dbCache.objs[key] || []).map(o => o.schema).filter(Boolean))];
  const bind = (k, el) => { el.addEventListener('input', () => { d[k] = el.value; }); return el; };
  const name = bind('name', h('input', { value: d.name, autocapitalize: 'none', autocomplete: 'off', placeholder: 'orders', maxlength: 64 })), comment = bind('comment', h('input', { value: d.comment })), schema = bind('schema', dbSelect(schemas.length ? schemas : ['public'], d.schema)), engine = bind('engine', dbSelect(opts.engines || ['InnoDB'], d.engine)), coll = dbPickInput(opts.collations || [], d.coll, { placeholder: info.collation || 'как у базы' }); bind('coll', coll.input);
  const ed = dbColsEditor(ctx, d, { opts, enums: dbEnums(ctx, cur.db) }), time = my ? { type: 'DATETIME', default: 'CURRENT_TIMESTAMP' } : { type: 'timestamptz', default: 'now()' };
  const has = n => d.list.some(x => x.col.name.toLowerCase() === n), preset = (n, col, pk) => h('button', { class: 'sm', onclick: () => has(n) ? toast('Столбец ' + n + ' уже есть') : ed.push({ name: n, ...col }, pk) }, n);
  const presets = h('div', { class: 'row db-presets' }, h('span', { class: 'muted small' }, 'Готовые:'), preset('id', { type: my ? 'BIGINT UNSIGNED' : 'bigint', auto: true }, true), my ? null : preset('uuid', { type: 'uuid', default: 'gen_random_uuid()' }, true), preset('name', { type: my ? 'VARCHAR(255)' : 'text' }), preset('created_at', time), preset('updated_at', { ...time, extra: my ? 'on update CURRENT_TIMESTAMP' : '' }), preset('deleted_at', { type: time.type, null: true }));
  const create = guard(async () => {
    if (!name.value.trim()) { name.focus(); throw new Error('Укажите имя таблицы'); }
    const pk = d.list.filter(x => x.pk).sort((a, b) => a.pk - b.pk).map(x => x.col.name), r = { db: cur.db, schema: my ? undefined : schema.value, name: name.value.trim() };
    await dbPlan(ctx, { op: 'create', ...r, columns: d.list.map(x => x.col), primary: pk, set: my ? { engine: engine.value, collation: coll.input.value.trim(), comment: comment.value } : { comment: comment.value } }, { title: 'Новая таблица ' + r.name, label: 'Создать', ok: 'Таблица создана', done: () => { delete dbNewDrafts[key]; ctx.refreshDbs(); ctx.go(dbHash(ctx.c, r, 'structure')); } });
  });
  return { el: h('div', {}, dbTrail(ctx, cur), dbPages(ctx, cur), h('div', { class: 'card' }, h('h2', {}, 'Новая таблица'), h('div', { class: 'db-form' }, field('Имя', name), my ? null : field('Схема', schema), field('Комментарий', comment), my ? [field('Движок', engine), field('Сопоставление', coll.el)] : null)),
    h('div', { class: 'card db-card db-struct' }, h('div', { class: 'db-tools' }, presets, h('button', { class: 'sm', onclick: ed.add }, '+ Столбец')), h('div', { class: 'db-pad' }, ed.el), h('div', { class: 'db-ebar' }, h('div', { class: 'row sp' }, h('span', { class: 'muted small' }, 'Индексы и связи добавляются после создания.'), h('div', { class: 'row' }, h('button', { class: 'sm', onclick: () => { delete dbNewDrafts[key]; ctx.go(dbHash(ctx.c, { db: cur.db })); } }, 'Отмена'), h('button', { class: 'sm primary', onclick: create }, 'Создать таблицу')))))) };
}

// ---------- код: представления, процедуры, триггеры, события ----------
const DB_KIND = { view: 'представление', matview: 'материализованное представление', procedure: 'процедура', function: 'функция', event: 'событие', trigger: 'триггер', sequence: 'последовательность', enum: 'тип', table: 'таблица', foreign: 'внешняя таблица', schema: 'схема' };
function dbTemplate(eng, type, table) {
  const my = eng === 'mysql', t = table || 'orders';
  return my ? {
    view: `CREATE VIEW new_view AS\nSELECT *\nFROM ${t};`, procedure: 'CREATE PROCEDURE new_procedure(IN p_id INT)\nBEGIN\n    SELECT p_id;\nEND', function: 'CREATE FUNCTION new_function(a INT, b INT) RETURNS INT\nDETERMINISTIC\nBEGIN\n    RETURN a + b;\nEND',
    event: 'CREATE EVENT new_event\nON SCHEDULE EVERY 1 DAY\nDO\n    DELETE FROM logs WHERE created_at < NOW() - INTERVAL 30 DAY;', trigger: `CREATE TRIGGER new_trigger BEFORE UPDATE ON ${t}\nFOR EACH ROW\nBEGIN\n    SET NEW.updated_at = NOW();\nEND`,
  }[type] : {
    view: `CREATE VIEW new_view AS\nSELECT *\nFROM ${t};`, matview: `CREATE MATERIALIZED VIEW new_view AS\nSELECT *\nFROM ${t};`, procedure: 'CREATE PROCEDURE new_procedure(p_id integer)\nLANGUAGE plpgsql AS $$\nBEGIN\n    RAISE NOTICE \'%\', p_id;\nEND\n$$;', function: 'CREATE FUNCTION new_function(a integer, b integer) RETURNS integer\nLANGUAGE sql IMMUTABLE AS $$\n    SELECT a + b;\n$$;',
    trigger: `CREATE TRIGGER new_trigger BEFORE UPDATE ON ${t}\nFOR EACH ROW EXECUTE FUNCTION my_trigger_function();`,
  }[type];
}
function dbCodeBox(ctx, o) { // o: type, ref (в нём и имя, если правка), item, sql, table, done
  const isNew = !o.item && !(o.ref.name && o.type !== 'trigger'), my = ctx.eng === 'mysql', kind = DB_KIND[o.type];
  dbNames[ctx.c + '/' + o.ref.db] || api('GET', `/dbx/${ctx.c}/names?` + dbQ({ db: o.ref.db })).then(n => { dbNames[ctx.c + '/' + o.ref.db] = n; }).catch(() => { });
  const ed = codeEditor(o.sql, { tall: true, lang: 'sql', keys: ['(', ')', ',', ';', "'", '=', 'Tab'], suggest: (s, p) => { const w = /[\w$\u0080-\uffff]*$/.exec(s.slice(0, p))[0]; return w || /\.$/.test(s.slice(0, p)) ? dbComplete(ctx.eng, dbNames[ctx.c + '/' + o.ref.db] || [], s, p).slice(0, 8).map(x => x.insert) : []; } });
  const hint = isNew ? '' : my && o.type !== 'view' ? 'Панель удалит прежний вариант и создаст новый. Если новый не примется, прежний вернётся.' : !my && o.type === 'view' ? 'В CREATE OR REPLACE новые столбцы можно добавить только в конец. Для других изменений удалите представление и создайте заново.' : '';
  const m = modal((isNew ? 'Новый объект: ' : 'Изменить: ') + kind + (isNew ? '' : ' ' + (o.item || o.ref.name)), h('div', { class: 'db-codebox' }, ed.el, hint ? h('p', { class: 'muted small' }, hint) : null),
    [{ label: 'Отмена', sticky: true }, { label: isNew ? 'Создать' : 'Сохранить', primary: true, onclick: async () => {
      const ddl = { op: 'code', type: o.type, ...o.ref, item: o.item, sql: ed.get() }, path = `/dbx/${ctx.c}/ddl`, p = await api('POST', path, { ...ddl, plan: true }), r = await api('POST', path, { ...ddl, print: p.print });
      setTimeout(() => dbFinish(r, 'Сохранение', () => { dbFresh(ctx, o.ref.db); toast(isNew ? 'Создано' : 'Сохранено'); if (o.done) o.done(); else ctx.reload(); }));
    } }], true);
  m.el.classList.add('db-row');
}
const dbViewSQL = (eng, cur, t) => eng === 'mysql' ? t.def.replace(/^CREATE (?!OR REPLACE)/, 'CREATE OR REPLACE ') : t.type === 'matview' ? `CREATE MATERIALIZED VIEW ${dbName(eng, cur)} AS\n${t.def}` : `CREATE OR REPLACE VIEW ${dbName(eng, cur)} AS\n${t.def}`;
const dbTriggerSQL = (eng, cur, x) => eng === 'mysql' ? `CREATE TRIGGER ${dbQuote(eng, x.name)} ${x.info} ON ${dbQuote(eng, cur.name)}\nFOR EACH ROW\n${x.def}` : x.def + ';';
const dbDropObj = (ctx, cur, type, extra = {}) => guard(() => dbPlan(ctx, { op: 'drop', type, id: cur.id, ...dbRef(cur), ...extra }, { title: 'Удалить: ' + DB_KIND[type] + ' ' + (extra.item || cur.name), label: 'Удалить', danger: true, backup: type === 'table', ok: 'Удалено', done: () => { ctx.refreshDbs(); if (extra.item) ctx.reload(); else ctx.go(dbHash(ctx.c, { db: cur.db })); } }));
const dbRename = (ctx, cur, type) => { const n = h('input', { value: cur.name, autocapitalize: 'none', maxlength: 64 }); modal('Переименовать', field('Новое имя', n), [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: () => dbPlan(ctx, { op: 'rename', type, ...dbRef(cur), to: { name: n.value.trim() } }, { title: 'Переименовать ' + cur.name, done: () => ctx.go(dbHash(ctx.c, { ...cur, name: n.value.trim(), page: '' })) }) }]); n.select(); };
const dbMove = (ctx, cur, type) => guard(async () => {
  const my = ctx.eng === 'mysql', list = my ? (dbCache.dbs[ctx.c] || []).filter(d => !d.system && d.name !== cur.db).map(d => d.name) : [...new Set((dbCache.objs[ctx.c + '/' + cur.db] || []).map(o => o.schema))].filter(s => s && s !== cur.schema);
  if (!list.length) return toast(my ? 'Другой базы нет' : 'Другой схемы нет: сначала создайте её', true);
  const s = dbSelect(list); modal('Перенести ' + cur.name, field(my ? 'В базу' : 'В схему', s), [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: () => dbPlan(ctx, { op: 'move', type, id: cur.id, ...dbRef(cur), to: my ? { db: s.value } : { schema: s.value } }, { title: 'Перенести ' + cur.name, done: () => { dbFresh(ctx, my ? s.value : cur.db); ctx.go(cur.type === 'function' || cur.type === 'procedure' ? dbHash(ctx.c, { db: cur.db }) : dbHash(ctx.c, { ...cur, ...(my ? { db: s.value } : { schema: s.value }) })); } }) }]);
});

// Кнопки над процедурой, событием, последовательностью, типом
async function dbObjectTools(ctx, cur, def) {
  const type = cur.type, eng = ctx.eng, my = eng === 'mysql', B = (l, run, cls = '') => h('button', { class: 'sm ' + cls, onclick: guard(run) }, l), ddl = (x, o) => dbPlan(ctx, { ...dbRef(cur), type, id: cur.id, ...x }, { title: cur.name, ...o });
  const edit = B('Изменить', () => dbCodeBox(ctx, { type, ref: { ...dbRef(cur), id: cur.id }, sql: def })), drop = B('Удалить', dbDropObj(ctx, cur, type), 'danger');
  if (type === 'procedure' || type === 'function') return [B('Выполнить', async () => {
    const args = await api('GET', `/dbx/${ctx.c}/args?` + dbQ({ ...dbRef(cur), type, id: cur.id })), nm = dbName(eng, { ...cur, name: cur.name.replace(/\(.*$/s, '') }), used = {};
    const p = args.map((a, i) => { let n = (a.name || 'p' + (i + 1)).replace(/[^\w]/g, '_'); if (used[n]) n += i; used[n] = 1; return { ...a, n: /^\d/.test(n) ? 'p' + n : n }; });
    const outs = my ? p.filter(a => a.mode !== 'IN') : [], list = p.filter(a => my || type === 'procedure' || a.mode !== 'OUT').map(a => my && a.mode !== 'IN' ? '@' + a.n : a.mode === 'OUT' ? 'NULL' : ':' + a.n + (my ? '' : '::' + a.type)).join(', ');
    ctx.go(dbHash(ctx.c, { db: cur.db, page: 'sql' }, '', { sql: outs.filter(a => a.mode === 'INOUT').map(a => `SET @${a.n} = :${a.n};\n`).join('') + (type === 'procedure' ? `CALL ${nm}(${list});` : `SELECT ${my ? '' : '* FROM '}${nm}(${list});`) + (outs.length ? '\nSELECT ' + outs.map(a => '@' + a.n).join(', ') + ';' : '') }));
  }), edit, my ? null : B('Перенести', dbMove(ctx, cur, type)), drop];
  if (type === 'event') { const off = /\bDISABLE\b/.test(def.split(/\bDO\b/)[0]); return [B(off ? 'Включить' : 'Выключить', () => ddl({ op: 'toggle', set: { on: off ? '1' : '0' } }, { quick: true })), edit, drop]; }
  if (type === 'sequence') return [my ? null : B('Изменить', () => { const next = h('input', { inputmode: 'numeric' }), step = h('input', { inputmode: 'numeric' }); modal('Последовательность ' + cur.name, h('div', {}, field('Следующее значение', next, 'пусто — не менять'), field('Шаг', step, 'пусто — не менять')), [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: () => ddl({ op: 'sequence', set: { next: next.value, step: step.value } }, {}) }]); }), B('Переименовать', () => dbRename(ctx, cur, type)), drop];
  if (type === 'enum') {
    const vals = [...def.matchAll(/^ {2}'((?:[^']|'')*)'/gm)].map(m => m[1].replace(/''/g, "'"));
    return [B('+ Значение', () => { const v = h('input', {}), b = dbSelect([['', 'в конец'], ...vals.map(x => [x, 'перед «' + x + '»'])]); modal('Новое значение', h('div', {}, field('Значение', v), field('Место', b)), [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: () => ddl({ op: 'enum', item: 'add', values: [v.value], set: { before: b.value } }, {}) }]); }),
      B('Изменить значение', () => { const a = dbSelect(vals), v = h('input', {}); modal('Изменить значение', h('div', {}, field('Было', a), field('Станет', v)), [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: () => ddl({ op: 'enum', item: 'rename', set: { from: a.value, to: v.value } }, {}) }]); }), B('Переименовать', () => dbRename(ctx, cur, type)), drop];
  }
  return [drop];
}

// Меню «Создать» в базе
function dbCreateMenu(ctx, cur, at) {
  const eng = ctx.eng, my = eng === 'mysql', ref = { db: cur.db, schema: my ? undefined : 'public' }, first = (dbCache.objs[ctx.c + '/' + cur.db] || []).find(o => o.type === 'table'), code = type => () => dbCodeBox(ctx, { type, ref, sql: dbTemplate(eng, type, first && dbName(eng, first)) });
  const ask = (title, fields, run) => modal(title, h('div', {}, fields), [{ label: 'Отмена' }, { label: 'Создать', primary: true, onclick: run }]), inp = p => h('input', { autocapitalize: 'none', placeholder: p }), plan = (x, o) => dbPlan(ctx, { ...ref, ...x }, { title: 'Создать', quick: true, ok: 'Создано', ...o });
  const schemas = () => dbSelect([...new Set((dbCache.objs[ctx.c + '/' + cur.db] || []).map(o => o.schema).filter(Boolean))], 'public');
  fmMenu('Создать', [{ label: 'Таблицу', icon: 'table', run: () => ctx.go(dbHash(ctx.c, { db: cur.db, page: 'new' })) }, { label: 'Представление', icon: 'eye', run: code('view') }, my ? null : { label: 'Материализованное представление', icon: 'eye', run: code('matview') }, '-', { label: 'Процедуру', icon: 'code', run: code('procedure') }, { label: 'Функцию', icon: 'code', run: code('function') }, my ? { label: 'Событие по расписанию', icon: 'clock', run: code('event') } : null,
    my ? null : '-', my ? null : { label: 'Схему', icon: 'layers', run: () => { const n = inp('shop'); ask('Новая схема', field('Имя', n), () => plan({ op: 'schema_create', to: { schema: n.value.trim() } })); } },
    my ? null : { label: 'Последовательность', icon: 'hash', run: () => { const n = inp('order_no'), s = schemas(), a = inp('1'), b = inp('1'); ask('Новая последовательность', [field('Имя', n), field('Схема', s), field('Начать с', a), field('Шаг', b)], () => plan({ op: 'sequence', item: 'new', schema: s.value, name: n.value.trim(), set: { start: a.value, step: b.value } })); } },
    my ? null : { label: 'Перечисление (ENUM)', icon: 'tag', run: () => { const n = inp('order_status'), s = schemas(), v = h('textarea', { rows: 5, placeholder: 'new\npaid\nsent' }); ask('Новое перечисление', [field('Имя', n), field('Схема', s), field('Значения', v, 'По одному в строке, по порядку')], () => plan({ op: 'enum', item: 'new', schema: s.value, name: n.value.trim(), values: v.value.split('\n').map(x => x.trim()).filter(Boolean) })); } }], at);
}

// ---------- операции ----------
const dbOp = (title, text, ...btns) => h('div', { class: 'db-op' }, h('div', {}, h('b', {}, title), text ? h('div', { class: 'muted small' }, text) : null), h('div', { class: 'row' }, btns));
async function dbTableOps(ctx, cur, t) {
  const eng = ctx.eng, my = eng === 'mysql', isTable = t.type === 'table', opts = await dbChoices(ctx.c, cur.db).catch(() => ({})), B = (l, run, cls = '') => h('button', { class: 'sm ' + cls, onclick: guard(run) }, l), ddl = (x, o) => dbPlan(ctx, { ...dbRef(cur), type: t.type, ...x }, { title: cur.name, ...o });
  const comment = h('input', { value: t.comment || '' }), engine = dbSelect([...new Set([t.engine, ...(opts.engines || [])])].filter(Boolean), t.engine), coll = dbPickInput(opts.collations || [], t.collation || ''), ai = h('input', { inputmode: 'numeric', placeholder: 'не менять' }), owner = dbSelect([['', 'не менять'], ...(opts.roles || [])]);
  const save = () => { const s = {}; if (comment.value !== (t.comment || '')) s.comment = comment.value; if (my) { if (engine.value !== t.engine) s.engine = engine.value; if (coll.input.value.trim() !== (t.collation || '')) s.collation = coll.input.value.trim(); if (ai.value.trim()) s.auto_increment = ai.value.trim(); } else if (owner.value) s.owner = owner.value; return ddl({ op: 'options', set: s }, { title: 'Свойства ' + cur.name, ok: 'Свойства изменены', backup: !!(s.engine || s.collation) }); };
  const out = h('div', {}), maint = (l, item) => B(l, () => { out.replaceChildren(h('p', { class: 'muted small' }, 'Выполняется…')); return ddl({ op: 'maint', item }, { quick: true, silent: true, done: r => { const text = (r && r.output || '').split('\n').slice(1).join('\n').trim(); out.replaceChildren(h('pre', { class: 'log' }, text || 'Готово')); } }).finally(() => { if (out.textContent === 'Выполняется…') out.replaceChildren(); }); });
  const copy = () => { const n = h('input', { value: cur.name + '_copy', autocapitalize: 'none' }), data = check('Вместе с данными', true); modal('Копия таблицы', h('div', {}, field('Имя новой таблицы', n), data.el), [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: () => ddl({ op: 'copy', to: { name: n.value.trim() }, data: data.get() }, { title: 'Копия таблицы ' + cur.name, ok: 'Таблица скопирована', done: () => ctx.go(dbHash(ctx.c, { ...cur, name: n.value.trim() })) }) }]); };
  const cascade = () => my ? null : check('Вместе со всем, что зависит (CASCADE)', false), drop = () => { if (my) return dbDropObj(ctx, cur, t.type)(); const c = cascade(); modal('Удалить ' + cur.name, c.el, [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: () => dbDropObj(ctx, cur, t.type, { cascade: c.get() })() }]); };
  return h('div', {}, isTable || !my ? h('div', { class: 'card' }, h('h2', {}, 'Свойства'), h('div', { class: 'db-form' }, field('Комментарий', comment), my && isTable ? [field('Движок', engine), field('Сопоставление', coll.el), field('Следующий номер', ai, 'AUTO_INCREMENT')] : null, my ? null : field('Владелец', owner)), h('div', { class: 'row end' }, B('Сохранить', save, 'primary'))) : null,
    h('div', { class: 'card' }, h('h2', {}, 'Действия'), dbOp('Переименовать', '', B('Переименовать', () => dbRename(ctx, cur, t.type))), my && !isTable ? null : dbOp('Перенести', my ? 'В другую базу на этом сервере' : 'В другую схему этой базы', B('Перенести', dbMove(ctx, cur, t.type))), isTable ? dbOp('Скопировать', 'Структура или структура с данными', B('Скопировать', copy)) : null, t.type === 'matview' ? dbOp('Обновить данные', 'Запрос выполнится заново', B('Обновить', () => ddl({ op: 'refresh' }, { quick: true, ok: 'Данные обновлены' }))) : null),
    isTable ? h('div', { class: 'card' }, h('h2', {}, 'Обслуживание'), my ? [dbOp('Обновить статистику', 'Помогает серверу выбирать индексы', maint('ANALYZE', 'analyze')), dbOp('Проверить', 'Ищет повреждения', maint('CHECK', 'check')), dbOp('Сжать', 'Возвращает место после удаления строк', maint('OPTIMIZE', 'optimize')), /myisam|aria|archive|csv/i.test(t.engine) ? dbOp('Починить', 'Восстанавливает повреждённую таблицу', maint('REPAIR', 'repair')) : null]
      : [dbOp('Обновить статистику', 'Помогает серверу выбирать индексы', maint('ANALYZE', 'analyze')), dbOp('Убрать мёртвые строки', 'Место освобождается для новых строк, таблица доступна', maint('VACUUM', 'vacuum')), dbOp('Сжать', 'Возвращает место диску, таблица на это время закрыта', maint('VACUUM FULL', 'full')), dbOp('Перестроить индексы', '', maint('REINDEX', 'reindex'))], out) : null,
    h('div', { class: 'card db-danger' }, h('h2', {}, 'Опасное'), isTable ? dbOp('Очистить', 'Удаляет все строки, структура остаётся', B('Очистить', () => ddl({ op: 'truncate' }, { title: 'Очистить ' + cur.name, label: 'Очистить', danger: true, backup: true, ok: 'Таблица очищена' }), 'danger')) : null, dbOp('Удалить', isTable ? 'Вместе со всеми строками' : '', B('Удалить', drop, 'danger'))));
}

// Удаление базы: имя вводится руками, копия предлагается заранее
function dbDropBase(ctx, d) {
  const info = (dbCache.dbs[ctx.c] || []).find(x => x.name === d) || { size: 0 }, n = h('input', { autocapitalize: 'none', autocomplete: 'off', placeholder: d }), keep = check(`Сначала сделать копию (${fmtBytes(info.size)})`, info.size <= 1 << 30);
  const m = modal('Удалить базу ' + d, h('div', {}, h('p', {}, 'Все таблицы и данные будут потеряны.'), keep.el, field('Введите имя базы', n)), [{ label: 'Отмена' }, { label: 'Удалить', primary: true, onclick: async () => {
    if (n.value !== d) throw new Error('Имя не совпадает');
    const r = await api('DELETE', dbPath(ctx.c, d) + (keep.get() ? '?backup=1' : '')); setTimeout(() => dbFinish(r, 'Удаление базы ' + d, async () => { dbFresh(ctx, d); toast('База удалена'); await ctx.refreshDbs(); ctx.go('db/' + ctx.c); }));
  } }]);
  m.el.querySelector('.foot .primary').classList.add('danger');
}
async function dbBaseOps(ctx, cur) {
  const eng = ctx.eng, my = eng === 'mysql', opts = await dbChoices(ctx.c, cur.db), info = (dbCache.dbs[ctx.c] || []).find(x => x.name === cur.db) || {}, B = (l, run, cls = '') => h('button', { class: 'sm ' + cls, onclick: guard(run) }, l), ddl = (x, o) => dbPlan(ctx, { db: cur.db, ...x }, { title: cur.db, ...o, done: async () => { await ctx.refreshDbs(); ctx.reload(); } });
  const coll = dbPickInput(opts.collations || [], info.collation || ''), owner = dbSelect(opts.roles || [], info.owner), objs = dbCache.objs[ctx.c + '/' + cur.db] || [], schemas = [...new Set(objs.map(o => o.schema).filter(Boolean))].sort(dbCmp);
  const rename = () => { const n = h('input', { value: cur.db, autocapitalize: 'none' }), f = check('Отключить всех, кто сейчас работает с базой', false); modal('Переименовать базу', h('div', {}, h('p', { class: 'muted small' }, 'Сайты и программы, где указано старое имя, перестанут работать.'), field('Новое имя', n), f.el), [{ label: 'Отмена' }, { label: 'Переименовать', primary: true, onclick: async () => { await api('POST', '/dbx/postgres/rename', { db: cur.db, to: n.value.trim(), force: f.get() }); dbFresh(ctx, cur.db); await ctx.refreshDbs(); ctx.go(dbHash(ctx.c, { db: n.value.trim() })); } }]); };
  const cards = [h('div', { class: 'card' }, h('h2', {}, 'База'), my ? dbOp('Сопоставление', 'Для новых таблиц', coll.el, B('Сохранить', () => ddl({ op: 'db_options', set: { collation: coll.input.value.trim() } }))) : [dbOp('Владелец', '', owner, B('Сохранить', () => ddl({ op: 'db_options', set: { owner: owner.value } }))), dbOp('Переименовать', '', B('Переименовать', rename))], dbOp('Сохранить в файл', 'Файл появится в разделе «Копии»', B('Сделать копию', dbBackup(ctx, cur.db))), dbOp('Копия под другим именем', 'Новая база с тем же содержимым, например для тестовой версии сайта', B('Скопировать', () => dbCopyBase(ctx, cur.db))))];
  if (!my) {
    cards.push(h('div', { class: 'card' }, h('h2', {}, 'Схемы'), schemas.map(s => dbOp(s, fmPlural(objs.filter(o => o.schema === s && o.type !== 'schema').length, 'объект', 'объекта', 'объектов'), s === 'public' ? null : [B('Переименовать', () => { const n = h('input', { value: s, autocapitalize: 'none' }); modal('Переименовать схему', field('Новое имя', n), [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: () => ddl({ op: 'schema_rename', schema: s, to: { schema: n.value.trim() } }) }]); }), B('Удалить', () => { const c = check('Вместе с таблицами и всем содержимым', false); modal('Удалить схему ' + s, c.el, [{ label: 'Отмена' }, { label: 'Дальше', primary: true, onclick: () => ddl({ op: 'drop', type: 'schema', schema: s, cascade: c.get() }, { label: 'Удалить', danger: true }) }]); }, 'danger')]))));
    const find = h('input', { type: 'search', class: 'filter', placeholder: 'Найти расширение…', 'aria-label': 'Найти расширение' }), box = h('div', {}), ext = (x, a, o) => () => ddl({ op: 'extension', item: x.name, set: { action: a } }, o);
    const draw = () => { const q = find.value.trim().toLowerCase(), l = (opts.extensions || []).filter(x => q ? (x.name + ' ' + x.comment).toLowerCase().includes(q) : x.installed); box.replaceChildren(...(l.length ? l.slice(0, 60).map(x => dbOp(x.name + ' ' + (x.installed || x.version), x.comment, x.installed ? [x.installed !== x.version && x.version ? B('Обновить до ' + x.version, ext(x, 'update')) : null, x.name === 'plpgsql' ? null : B('Отключить', ext(x, 'drop', { label: 'Отключить', danger: true }), 'danger')] : B('Подключить', ext(x, 'create', { quick: true })))) : [h('p', { class: 'muted' }, 'Не найдено')])); };
    find.addEventListener('input', draw); draw(); cards.push(h('div', { class: 'card' }, h('div', { class: 'row sp gap-b' }, h('h2', {}, 'Расширения'), find), box));
  }
  cards.push(h('div', { class: 'card db-danger' }, h('h2', {}, 'Опасное'), dbOp('Удалить базу', 'Вместе со всеми таблицами', B('Удалить', () => dbDropBase(ctx, cur.db), 'danger'))));
  return { el: h('div', {}, dbTrail(ctx, cur), dbPages(ctx, cur), cards) };
}
