'use strict';
// Базы данных: выгрузка, загрузка из файлов, копии и расписание.

Object.assign(DB_ICONS, {
  save: '<path d="M12 4v11M7 10l5 5 5-5M4 16v4h16v-4"/>',
  load: '<path d="M12 16V5M7 10l5-5 5 5M4 16v4h16v-4"/>',
});
const DB_COLLATIONS = ['utf8mb4_unicode_ci', 'utf8mb4_general_ci', 'utf8mb4_0900_ai_ci', 'utf8mb4_bin', 'utf8_general_ci', 'latin1_swedish_ci'];
const DB_FORMATS = [['csv', 'CSV'], ['xlsx', 'XLSX (Excel)'], ['tsv', 'TSV'], ['json', 'JSON'], ['jsonl', 'JSON Lines'], ['insert', 'Команды INSERT']];
const DB_DELIMS = [[',', 'запятая'], [';', 'точка с запятой'], ['\t', 'табуляция'], ['|', 'вертикальная черта']];

// ---------- выгрузка ----------
// Файл скачивает сам браузер; о неудаче посреди потока узнаём у панели.
async function dbDownload(ctx, spec) {
  const { token } = await api('POST', `/dbx/${ctx.c}/export`, spec), url = '/api/dbexport/' + token;
  const a = h('a', { href: url, download: '' }); document.body.append(a); a.click(); a.remove();
  const t0 = Date.now();
  const watch = async () => {
    let s; try { s = await api('GET', '/dbexport/' + token + '/state'); } catch (e) { return; }
    if (s.state === 'failed') return void modal('Файл не выгружен', h('div', {}, h('div', { class: 'err-box' }, s.error), s.bytes ? h('p', { class: 'muted small' }, 'Скачанная часть неполная, её нельзя использовать.') : null));
    if (s.state === 'done') return void toast('Выгружено: ' + fmtBytes(s.bytes));
    if (s.state === 'wait' && Date.now() - t0 > 60000) return;
    setTimeout(watch, Date.now() - t0 < 5000 ? 500 : 2000);
  };
  setTimeout(watch, 400); toast('Файл готовится…');
}
/* o: db, name и schema (таблица), tables (вся база), sql (запрос), filter и sort (условия на экране), keys (выделенные строки), cols (видимые столбцы), view (представление) */
function dbExport(ctx, o) {
  const pg = ctx.eng === 'postgres', whole = !!o.tables, saved = dbPrefs.get().exp || {}, dump = !o.sql;
  const fmt = dbSelect([...(dump && !o.view ? [['sql', 'SQL — структура и данные']] : []), ...DB_FORMATS.filter(f => !(o.sql && f[0] === 'insert'))], whole ? 'sql' : saved.fmt || 'csv'); if (fmt.selectedIndex < 0) fmt.selectedIndex = 0;
  const what = dbSelect([['', 'структура и данные'], ['structure', 'только структура'], ['data', 'только данные']], ''), drop = check('Удалять объекты перед созданием (DROP)', true), own = check('Без владельцев и прав', false), one = check('Отдельный INSERT на каждую строку', false), gz = check('Сжать (.gz)', whole);
  const delim = dbSelect(DB_DELIMS, saved.delim || ','), cs = dbSelect([['utf8', 'UTF-8'], ['utf8bom', 'UTF-8 с BOM — для Excel'], ['cp1251', 'Windows-1251']], saved.cs || 'utf8'), head = check('Имена столбцов в первой строке', true), safe = check('Защитить от формул Excel', true);
  const filtered = o.filter && (o.filter.conds.length || o.filter.sql), some = o.keys && o.keys.length;
  const rows = dbSelect([some ? ['keys', `Выделенные (${o.keys.length})`] : null, filtered ? ['filter', 'Подходящие под условия'] : null, ['all', 'Все']].filter(Boolean)), vis = o.cols ? check('Только видимые столбцы', false) : null;
  const picks = whole ? o.tables.map(t => [t, check((t.schema && t.schema !== 'public' ? t.schema + '.' : '') + t.name, true)]) : [], allBox = check('Все таблицы', true), list = h('div', { class: 'db-cols' }, picks.map(([, c]) => c.el));
  allBox.input.addEventListener('change', () => picks.forEach(([, c]) => { c.input.checked = allBox.get(); })); list.addEventListener('change', () => { allBox.input.checked = picks.every(([, c]) => c.get()); });
  const f = { what: field('Содержимое', what), rows: field('Строки', rows), delim: field('Разделитель', delim), cs: field('Кодировка', cs) }, tip = h('p', { class: 'muted small' }), under = [drop, pg ? own : null, one, head, safe, vis, gz].filter(Boolean);
  const paint = () => {
    const v = fmt.value, sql = v === 'sql', csv = v === 'csv' || v === 'tsv', on = (el, x) => el.classList.toggle('hidden', !x);
    on(f.what, sql); on(f.rows, !sql && !whole && (some || filtered)); on(f.delim, v === 'csv'); on(f.cs, csv); on(drop.el, sql && what.value !== 'data'); on(own.el, sql); on(one.el, sql && what.value !== 'structure'); on(head.el, csv || v === 'xlsx'); on(safe.el, csv); on(gz.el, v !== 'xlsx' && !(whole && !sql)); if (vis) on(vis.el, !sql);
    tip.textContent = { insert: 'Только строки, без структуры таблицы.', xlsx: 'До 1 048 575 строк на таблицу. Длинные числа сохраняются текстом, чтобы Excel не потерял цифры.' }[v] || (whole && !sql ? 'Каждая таблица — отдельный файл в архиве ZIP.' : csv && safe.get() ? 'К тексту, который начинается с = + - @, добавится апостроф. Для загрузки обратно в базу защиту лучше снять.' : '');
  };
  const body = h('div', {}, h('div', { class: 'db-form' }, field('Формат', fmt), Object.values(f)), under.map(x => x.el), tip, picks.length > 1 ? h('details', { class: 'gap-t' }, h('summary', {}, 'Выбрать таблицы'), allBox.el, list) : null);
  body.addEventListener('change', paint); paint();
  modal('Выгрузить ' + (o.sql ? 'результат запроса' : o.name || o.db), body, [{ label: 'Отмена' }, { label: 'Скачать', primary: true, onclick: async () => {
    const v = fmt.value, spec = { db: o.db, schema: o.schema, name: o.name, gzip: gz.get() && !gz.el.classList.contains('hidden') };
    const chosen = picks.filter(([, c]) => c.get()).map(([t]) => t); if (whole && picks.length && !chosen.length) throw new Error('Выберите хотя бы одну таблицу');
    const full = t => pg ? `"${t.schema.replace(/"/g, '""')}"."${t.name.replace(/"/g, '""')}"` : t.name;
    if (v === 'sql') spec.dump = { tables: whole ? (chosen.length === picks.length ? [] : chosen.map(full)) : [full(o)], what: what.value, drop: drop.get(), no_owner: own.get(), one_row: one.get() };
    else {
      Object.assign(spec, { format: v, delim: v === 'csv' ? delim.value : '', charset: cs.value, no_head: !head.get(), raw: !safe.get() });
      if (o.sql) spec.sql = o.sql; else if (whole) spec.tables = chosen.map(t => ({ schema: t.schema, name: t.name })); else { if (rows.value === 'keys') spec.keys = o.keys; if (rows.value === 'filter') spec.filter = o.filter; if (o.sort && o.sort.length) spec.sort = o.sort; if (vis && vis.get()) spec.cols = o.cols; }
      dbPrefs.set({ exp: { fmt: v, delim: delim.value, cs: cs.value } });
    }
    await dbDownload(ctx, spec);
  } }]);
}

// ---------- загрузка ----------
// Файл уходит на сервер частями и с докачкой, как в файловом менеджере.
function dbUpload(file, onSent) { const it = { base: '/dbupload', dir: '', rel: file.name, file, sent: 0, state: 'run', batch: {}, onSent }; return { it, done: fmUploads.one(it).then(() => it.result.path) }; }
async function dbServerFile(onPick) {
  const list = h('div', { class: 'db-pick' }), where = h('div', { class: 'mono small wrap muted' }); let m;
  const go = async path => {
    const r = await api('GET', '/files' + (path ? '?path=' + encodeURIComponent(path) : '')), up = path && !r.roots.includes(path) ? path.replace(/\/[^/]+$/, '') || '/' : path ? '' : null;
    const items = path ? r.entries.map(e => ({ ...e, path: path.replace(/\/$/, '') + '/' + e.name })) : r.roots.map(p => ({ name: p, path: p, is_dir: true })), isDir = e => e.is_dir;
    where.textContent = path || 'Разрешённые каталоги';
    list.replaceChildren(...(up != null ? [h('button', { class: 'fm-node', onclick: guard(() => go(up)) }, h('span', { class: 'fm-ico' }, icon('folder', 16)), '..')] : []), ...items.sort((a, b) => !!isDir(b) - !!isDir(a) || dbCmp(a.name, b.name)).map(e => h('button', { class: 'fm-node', onclick: guard(async () => { if (isDir(e)) return go(e.path); m.close(); onPick({ from: 'server', name: e.path }); }) }, h('span', { class: 'fm-ico' }, icon(isDir(e) ? 'folder' : 'file', 16)), h('span', { class: 'ellipsis' }, e.name), isDir(e) ? null : h('span', { class: 'db-note' }, fmtBytes(e.size)))));
  };
  m = modal('Файл на сервере', h('div', {}, where, list), [{ label: 'Отмена' }]); await go('');
}

async function dbImportPage(ctx, cur) {
  const eng = ctx.eng, my = eng === 'mysql', q = cur.query || {}, fresh = !cur.db, objs = fresh ? [] : (dbCache.objs[ctx.c + '/' + cur.db] || []).filter(o => o.type === 'table');
  const box = h('div', {}), step = h('div', {}), pick = h('input', { type: 'file', class: 'hidden', onchange: () => { if (pick.files[0]) send(pick.files[0]); } });
  let src = null, up = null, gone = false;
  const name = h('input', { value: q.new || '', placeholder: 'mydb', autocapitalize: 'none', name: 'db' }), coll = dbSelect(DB_COLLATIONS, DB_COLLATIONS[0]), users = fresh && !my ? await api('GET', `/db/${ctx.c}/users`) : [], owner = dbSelect([['', 'postgres'], ...users.map(u => u.name)], '');
  const start = () => {
    src = null; step.replaceChildren();
    const zone = h('div', { class: 'db-drop' }, h('p', {}, h('b', {}, 'Перетащите файл сюда'), ' или выберите:'), h('div', { class: 'row' }, h('button', { class: 'primary', onclick: () => pick.click() }, 'Файл с устройства'), h('button', { onclick: guard(() => dbServerFile(use)) }, 'Файл на сервере')), h('p', { class: 'muted small' }, 'SQL, CSV, TSV, JSON, JSON Lines; можно сжатые: .gz, .zip, .bz2, .xz, .zst'), pick);
    zone.addEventListener('dragover', e => { e.preventDefault(); zone.classList.add('over'); }); zone.addEventListener('dragleave', () => zone.classList.remove('over'));
    zone.addEventListener('drop', e => { e.preventDefault(); zone.classList.remove('over'); if (e.dataTransfer.files[0]) send(e.dataTransfer.files[0]); });
    box.replaceChildren(zone);
  };
  const send = async file => {
    const bar = h('div'), show = n => bar.replaceChildren(fmProgress('Отправка: ' + file.name, `${fmtBytes(n)} из ${fmtBytes(file.size)}`, file.size ? n / file.size : 0, h('button', { class: 'sm', onclick: () => { up.it.stop = true; if (up.it.xhr) up.it.xhr.abort(); } }, 'Отмена')));
    pick.value = ''; box.replaceChildren(bar); up = dbUpload(file, show); show(0);
    try { const path = await up.done; up = null; if (!gone) await use({ from: 'upload', name: path, label: file.name }); } catch (e) { up = null; if (!gone) { start(); toast(e.message, true); } }
  };
  const chosen = p => box.replaceChildren(h('div', { class: 'row sp' }, h('div', { class: 'wrap' }, h('b', {}, src.label || src.name), h('span', { class: 'muted small' }, p && p.size != null ? ' · ' + fmtBytes(p.size) : '')), h('button', { class: 'sm', onclick: start }, 'Другой файл')));
  async function use(s) {
    src = s; chosen(null); step.replaceChildren(h('p', { class: 'muted' }, 'Читаем файл…'));
    try { await look({}); } catch (e) { fail(e); }
  }
  const fail = (e, opts) => step.replaceChildren(h('div', { class: 'card' }, h('div', { class: 'err-box' }, e.message), e.data && e.data.kind === 'rows' && opts !== false ? h('div', { class: 'gap-t' }, rowsHead({}, true)) : null, h('div', { class: 'row gap-t' }, h('button', { class: 'sm', onclick: guard(() => look({ format: 'sql' })) }, 'Открыть как SQL'), h('button', { class: 'sm', onclick: guard(() => look({ format: 'csv' })) }, 'Открыть как CSV'))));
  async function look(o) {
    let p; try { p = await api('POST', `/dbx/${ctx.c}/preview`, { source: { from: src.from, name: src.name }, ...o }); } catch (e) { if (e.data && e.data.need_elevate) throw e; return fail(e); }
    chosen(p); step.replaceChildren(p.kind === 'sql' ? sqlForm(p) : fresh ? h('div', { class: 'card' }, h('p', {}, 'Это таблица, а не дамп SQL. Сначала откройте или создайте базу, затем загрузите файл в неё.')) : rowsForm(p.preview));
  }
  const target = () => fresh ? { db: name.value.trim(), new: my ? { collation: coll.value } : { owner: owner.value } } : { db: cur.db };
  const send2 = async body => {
    const t = target(); if (!t.db) throw new Error('Укажите имя новой базы');
    const r = await api('POST', `/dbx/${ctx.c}/import`, { source: { from: src.from, name: src.name }, ...t, ...body }), table = body.rows && body.rows.name;
    jobModal(r.job, 'Загрузка в ' + t.db, async () => {
      dbFresh(ctx, t.db); await ctx.refreshDbs();
    }, '/dbx/jobs/' + r.job + '/cancel', ok => {
      if (ok && !gone) ctx.go(dbHash(ctx.c, table ? { db: t.db, schema: body.rows.schema, name: table } : { db: t.db }));
    });
  };
  const info = () => (dbCache.dbs[ctx.c] || []).find(x => x.name === cur.db) || { size: 0 };
  function sqlForm(p) {
    const go = check('Продолжать после ошибок', false), only = h('input', { placeholder: 'если в файле их несколько', autocapitalize: 'none' }), keep = fresh ? null : check(`Сначала сделать копию базы (${fmtBytes(info().size)})`, info().size <= 1 << 30);
    return h('div', { class: 'card' }, h('h2', {}, 'Дамп SQL'), h('pre', { class: 'log db-head' }, p.head.slice(0, 1500) || 'Файл пуст'), h('div', { class: 'db-form' }, my ? field('Взять из файла только базу', only) : null), keep ? keep.el : null, go.el,
      h('p', { class: 'muted small' }, my ? 'Команды выполняет временный пользователь с правами только на эту базу: другие базы и права сервера файл не затронет. Команды USE, CREATE DATABASE и GRANT пропускаются.' : 'Команды выполняются от имени владельца базы, одной транзакцией. Команды psql (\\!, \\i) отклоняются, владельцы и права из файла не переносятся.'),
      h('div', { class: 'row end' }, h('button', { class: 'primary', onclick: guard(() => send2({ sql: { continue: go.get(), only: only.value.trim() }, backup: !!(keep && keep.get()) })) }, 'Загрузить')));
  }
  function rowsHead(p, lone) {
    const f = dbSelect([['csv', 'CSV'], ['tsv', 'TSV'], ['json', 'JSON']], p.format === 'jsonl' ? 'json' : p.format || 'csv'), d = dbSelect([...(p.delim && !DB_DELIMS.some(x => x[0] === p.delim) ? [[p.delim, p.delim]] : []), ...DB_DELIMS], p.delim || ','), c = dbSelect([['utf8', 'UTF-8'], ['cp1251', 'Windows-1251']], p.charset || 'utf8'), nh = check('В первой строке имена столбцов', !p.no_head);
    const text = () => f.value !== 'json', again = guard(() => look({ format: f.value, delim: f.value === 'csv' ? d.value : '', charset: text() ? c.value : '', no_head: text() && !nh.get() }));
    const el = h('div', {}, h('div', { class: 'db-form' }, field('Формат', f), text() ? [f.value === 'csv' ? field('Разделитель', d) : null, field('Кодировка', c)] : null), text() ? nh.el : null, lone ? h('button', { class: 'sm', onclick: again }, 'Прочитать ещё раз') : null);
    if (!lone) el.addEventListener('change', again); return el;
  }
  function rowsForm(p) {
    const table = dbSelect([...objs.map((o, i) => [String(i), (o.schema && o.schema !== 'public' ? o.schema + '.' : '') + o.name]), ['new', '+ Новая таблица']], String(objs.findIndex(o => o.name === q.t && (o.schema || '') === (q.s || '')))); if (table.selectedIndex < 0) table.value = 'new';
    const body = h('div', {}), conflict = dbSelect([['stop', 'остановиться, ничего не загружая'], ['skip', 'пропустить строку'], ['update', 'обновить строку в таблице']], 'stop'), clear = check('Сначала удалить все строки таблицы', false), keep = check(`Сначала сделать копию базы (${fmtBytes(info().size)})`, false);
    const nameIn = h('input', { value: ((src.label || src.name).split('/').pop().replace(/\.(gz|zip|bz2|xz|zst)$/i, '').replace(/\.\w+$/, '').replace(/[^\p{L}\p{N}_]+/gu, '_').replace(/^_+|_+$/g, '') || 'import').slice(0, 60).toLowerCase(), autocapitalize: 'none' });
    const sample = i => p.rows.slice(0, 3).map(r => r[i] === null ? 'NULL' : r[i] === undefined ? '' : r[i]).map(s => s.length > 40 ? s.slice(0, 40) + '…' : s).join(' · ');
    let ready = null;
    const draw = guard(async () => {
      const v = table.value; body.replaceChildren(h('p', { class: 'muted' }, 'Загрузка…'));
      if (v === 'new') {
        const l = p.columns.map(c => ({ on: check('', true), name: h('input', { value: c.name.replace(/\s+/g, '_').slice(0, 60), 'aria-label': 'Имя столбца', autocapitalize: 'none' }), type: h('input', { value: c.type, 'aria-label': 'Тип', autocapitalize: 'none' }), pk: h('input', { type: 'radio', name: 'dbpk' }) })), none = h('input', { type: 'radio', name: 'dbpk', checked: true });
        const id = check('Добавить столбец id с номером строки', !p.columns.some(c => c.name.toLowerCase() === 'id')); const own = l.find((x, i) => p.columns[i].name.toLowerCase() === 'id');
        body.replaceChildren(field('Имя таблицы', nameIn), dbCards(['', 'Столбец', 'Тип', 'Ключ', 'Значения'], l.map((x, i) => h('tr', {}, h('td', {}, x.on.el), h('td', {}, x.name), h('td', {}, x.type), h('td', {}, x.pk), h('td', { class: 'muted small wrap' }, sample(i))))), h('label', { class: 'c' }, none, 'Без ключа из файла'), id.el); if (own) own.pk.checked = true;
        ready = () => {
          const use = l.filter(x => x.on.get()), key = l.find(x => x.pk.checked && x.on.get()), create = use.map(x => ({ name: x.name.value.trim(), type: x.type.value.trim(), null: x !== key })); if (!key && id.get()) create.unshift({ name: 'id', type: my ? 'bigint' : 'bigint', auto: true });
          return { name: nameIn.value.trim(), schema: my ? undefined : 'public', map: l.map(x => x.on.get() ? x.name.value.trim() : ''), create, primary: key ? [key.name.value.trim()] : id.get() ? ['id'] : [] };
        };
      } else {
        const o = objs[+v], t = await api('GET', `/dbx/${ctx.c}/table?` + dbQ({ db: cur.db, schema: o.schema, name: o.name })), cols = t.columns.filter(c => !c.generated), taken = new Set();
        const norm = s => s.toLowerCase().replace(/[\s_-]+/g, ''), l = p.names.map(n => { const c = cols.find(c => !taken.has(c.name) && c.name === n) || cols.find(c => !taken.has(c.name) && norm(c.name) === norm(n)); if (c) taken.add(c.name); return c ? c.name : ''; });
        if (p.no_head && !taken.size) cols.slice(0, l.length).forEach((c, i) => { l[i] = c.name; });
        const sel = l.map(x => dbSelect([['', 'не загружать'], ...cols.map(c => [c.name, c.name + ' · ' + c.type])], x)), left = h('p', { class: 'muted small' });
        const say = () => { const used = new Set(sel.map(s => s.value)), miss = cols.filter(c => !used.has(c.name)); left.textContent = miss.length ? 'Останутся со значением по умолчанию: ' + miss.map(c => c.name).join(', ') : ''; }; say();
        body.replaceChildren(dbCards(['В файле', 'Значения', 'Столбец таблицы'], p.names.map((n, i) => h('tr', {}, h('td', { class: 'mono wrap' }, n), h('td', { class: 'muted small wrap' }, sample(i)), h('td', {}, sel[i])))), left, h('div', { class: 'db-form' }, field('Если такой ключ уже есть', conflict)), clear.el, keep.el); body.onchange = say;
        ready = () => ({ name: o.name, schema: o.schema, map: sel.map(s => s.value), conflict: conflict.value, clear: clear.get() });
      }
    });
    table.addEventListener('change', draw); draw();
    return h('div', { class: 'card' }, h('h2', {}, 'Строки из файла'), rowsHead(p), h('div', { class: 'db-form gap-t' }, field('Загрузить в таблицу', table)), body, h('div', { class: 'row end' }, h('button', { class: 'primary', onclick: guard(() => ready && send2({ backup: table.value !== 'new' && keep.get(), rows: { format: p.format, delim: p.delim, charset: p.charset, no_head: p.no_head, ...ready() } })) }, 'Загрузить')));
  }
  start(); if (q.file) use({ from: q.from === 'backup' ? 'backup' : 'server', name: q.file });
  return { el: h('div', {}, dbTrail(ctx, cur), fresh ? h('div', { class: 'card' }, h('h2', {}, 'Новая база из файла'), h('div', { class: 'db-form' }, field('Имя базы', name), my ? field('Сопоставление', coll) : field('Владелец', owner))) : dbPages(ctx, cur), h('div', { class: 'card' }, fresh ? null : h('h2', {}, 'Файл'), box), step), leave: () => { gone = true; if (up) { up.it.stop = true; if (up.it.xhr) up.it.xhr.abort(); } } };
}

// ---------- копии ----------
const DB_DAYS = ['воскресеньям', 'понедельникам', 'вторникам', 'средам', 'четвергам', 'пятницам', 'субботам'];
const dbLabel = s => [...s].slice(0, 100).join('').replace(/[^\p{L}\p{N}_.-]+/gu, '_');
function dbRestore(ctx, b, dbs) {
  const eng = ctx.eng, my = eng === 'mysql', mine = dbs.filter(d => !d.system), same = mine.find(d => dbLabel(d.name) === b.base), part = !same && b.base.includes('.') && mine.find(d => b.base.startsWith(dbLabel(d.name) + '.'));
  const to = dbSelect([...mine.map(d => [d.name, d.name + (d === same ? ' — из неё сделана копия' : '')]), [':new', '+ Новая база']], (same || part || {}).name || ':new'), name = h('input', { value: same ? same.name + '_copy' : b.base.replace(/[^\w-]/g, '_'), autocapitalize: 'none' }), coll = dbSelect(DB_COLLATIONS, DB_COLLATIONS[0]);
  const clean = check('Сначала убрать всё, что есть в базе', !part), keep = check('Перед этим сделать копию нынешнего состояния', true), nf = field('Имя новой базы', name), cf = my ? field('Сопоставление', coll) : null, tip = h('p', { class: 'muted small' });
  const paint = () => { const n = to.value === ':new'; nf.classList.toggle('hidden', !n); if (cf) cf.classList.toggle('hidden', !n); clean.el.classList.toggle('hidden', n); keep.el.classList.toggle('hidden', n); tip.textContent = n ? '' : part ? 'Это копия отдельной таблицы: она заменит таблицу с тем же именем, остальные не изменятся.' : clean.get() ? 'База станет точно такой, какой была ' + fmtDate(b.time) + '.' : 'Таблицы из копии заменят одноимённые, остальные останутся.'; };
  const body = h('div', {}, h('p', { class: 'mono small wrap muted' }, b.file), field('Восстановить в', to), nf, cf, clean.el, keep.el, tip); body.addEventListener('change', paint); paint();
  modal('Восстановление', body, [{ label: 'Отмена' }, { label: 'Восстановить', primary: true, onclick: async () => {
    const n = to.value === ':new', db = n ? name.value.trim() : to.value, r = await api('POST', `/dbx/${ctx.c}/restore`, { file: b.file, db, new: n ? { collation: my ? coll.value : '' } : undefined, clean: clean.get(), backup: keep.get() });
    setTimeout(() => jobModal(r.job, 'Восстановление ' + db, () => dbFresh(ctx, db), '/dbx/jobs/' + r.job + '/cancel', () => { delete dbCache.dbs[ctx.c]; ctx.reload(); }));
  } }]);
}
function dbPlanCopies(ctx, s, dbs) {
  const db = dbSelect(dbs.filter(d => !d.system).map(d => d.name), s ? s.db : null), every = dbSelect([['day', 'каждый день'], ['week', 'раз в неделю']], s ? s.every : 'day'), day = dbSelect([1, 2, 3, 4, 5, 6, 0].map(i => [String(i), 'по ' + DB_DAYS[i]]), String(s ? s.day : 1)), hour = dbSelect([...Array(24).keys()].map(i => [String(i), String(i).padStart(2, '0') + ':00']), String(s ? s.hour : 3)), keep = h('input', { type: 'number', min: 1, max: 365, value: s ? s.keep : 7 }), df = field('День', day);
  if (s) db.disabled = true; const paint = () => df.classList.toggle('hidden', every.value !== 'week'); every.addEventListener('change', paint); paint();
  modal('Копии по расписанию', h('div', {}, field('База', db), field('Как часто', every), df, field('Время сервера', hour), field('Хранить последних', keep, 'Старые копии, сделанные по расписанию, удаляются. Сделанные вручную остаются.')), [{ label: 'Отмена' }, { label: 'Сохранить', primary: true, onclick: async () => { await api('PUT', `/dbx/${ctx.c}/schedule`, { db: db.value, every: every.value, day: +day.value, hour: +hour.value, keep: +keep.value }); toast('Расписание сохранено'); ctx.reload(); } }]);
}
function dbCopies(ctx, backups, plans, dbs) {
  const auto = new Set(plans.flatMap(s => s.files || []));
  const del = b => confirmBox('Удалить копию ' + b.file + '?', async () => { await api('DELETE', '/dbbackups/' + encodeURIComponent(b.file) + '?c=' + ctx.c); ctx.reload(); });
  const off = s => confirmBox(`Больше не делать копии базы ${s.db}? Готовые копии останутся.`, async () => { await api('PUT', `/dbx/${ctx.c}/schedule`, { db: s.db, every: '' }); ctx.reload(); }, 'Выключить');
  return [ctx.far ? null : h('div', { class: 'card' }, h('div', { class: 'row sp gap-b' }, h('h2', {}, 'По расписанию'), h('button', { class: 'sm', onclick: () => dbPlanCopies(ctx, null, dbs) }, '+ Расписание')), plans.length ? plans.map(s => dbOp(s.db, `${s.every === 'week' ? 'по ' + DB_DAYS[s.day] : 'каждый день'} в ${String(s.hour).padStart(2, '0')}:00, хранить ${s.keep}` + (s.last && !s.last.startsWith('0001') ? ' · последняя: ' + fmtDate(s.last) : ' · ещё не было'), s.error ? badge('ошибка', 'err', s.error) : null, h('button', { class: 'sm', onclick: () => dbPlanCopies(ctx, s, dbs) }, 'Изменить'), h('button', { class: 'sm', onclick: () => off(s) }, 'Выключить'))) : h('p', { class: 'muted small' }, 'Панель может сама делать копии баз и удалять устаревшие.')),
    h('div', { class: 'card' }, h('div', { class: 'row sp gap-b' }, h('h2', {}, 'Готовые копии'), h('span', { class: 'muted small' }, backups.length ? 'всего ' + fmtBytes(backups.reduce((n, b) => n + b.size, 0)) : '')), dbCards(['Файл', 'Дата', ['Размер', 'num'], ''], backups.map(b => h('tr', {}, h('td', { class: 'mono wrap' }, b.file, auto.has(b.file) ? h('span', { class: 'muted small' }, ' по расписанию') : null), h('td', { class: 'muted' }, fmtDate(b.time)), h('td', { class: 'num muted' }, fmtBytes(b.size)), actionsCell(
      h('a', { class: 'btn sm', href: '/api/dbbackups/' + encodeURIComponent(b.file) + '?c=' + ctx.c }, 'Скачать'), h('button', { class: 'sm', onclick: () => dbRestore(ctx, b, dbs) }, 'Восстановить'), h('button', { class: 'sm danger', onclick: () => del(b) }, 'Удалить')))), 'Копий пока нет'))];
}
const dbPlanErrors = plans => plans.filter(s => s.error).map(s => h('div', { class: 'err-box gap-b' }, `Копия базы ${s.db} по расписанию не сделана: ${s.error}`));
function dbCopyBase(ctx, d) {
  const n = h('input', { value: d.replace(/[^\w-]/g, '_') + '_test', autocapitalize: 'none' }), g = check('Дать те же права тем же пользователям', true);
  modal('Копия базы ' + d, h('div', {}, field('Имя новой базы', n), g.el, h('p', { class: 'muted small' }, 'Подходит для тестовой версии сайта.' + (ctx.eng === 'mysql' ? ' События (EVENT) не копируются, чтобы не выполняться дважды.' : ''))), [{ label: 'Отмена' }, { label: 'Скопировать', primary: true, onclick: async () => {
    const to = n.value.trim(), r = await api('POST', `/dbx/${ctx.c}/copy`, { db: d, to, grants: g.get() });
    setTimeout(() => jobModal(r.job, 'Копия ' + d + ' → ' + to, () => ctx.refreshDbs(), '/dbx/jobs/' + r.job + '/cancel', ok => ok && ctx.go(dbHash(ctx.c, { db: to }))));
  } }]);
}
