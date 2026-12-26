'use strict';
// Поиск по всей базе, конструктор запросов, подключение удалённых серверов.

const dbMark = (text, q) => { const i = text.toLowerCase().indexOf(q.toLowerCase()); return i < 0 ? text : [text.slice(0, i), h('mark', {}, text.slice(i, i + q.length)), text.slice(i + q.length)]; };
const dbFound = {}; // последний поиск: возврат из таблицы не заставляет искать заново
async function dbSearchPage(ctx, cur) {
  const key = ctx.c + '/' + cur.db, objs = (dbCache.objs[key] || []).filter(o => o.type === 'table' || o.type === 'matview'), S = dbFound[key] = dbFound[key] || { text: '', exact: false, tables: null, hits: [], state: '' };
  const text = h('input', { type: 'search', value: S.text, placeholder: 'Почта, номер заказа, часть текста…', 'aria-label': 'Что искать', maxlength: 1000, autocomplete: 'off', autocapitalize: 'none' }), exact = check('Значение целиком', S.exact), state = h('div', { class: 'muted small' }), out = h('div', {});
  const go = h('button', { class: 'primary', type: 'submit' }, 'Найти'), stop = h('button', { type: 'button', class: 'danger hidden', onclick: () => ctl && ctl.abort() }, 'Остановить'), where = h('button', { type: 'button', class: 'sm', onclick: choose });
  let ctl = null, gone = false;
  const names = () => { where.textContent = S.tables ? 'В таблицах: ' + S.tables.length : 'Во всех таблицах'; };
  const nm = x => dbErKey(x);
  function choose() {
    const pick = new Set(S.tables ? S.tables.map(nm) : objs.map(nm)), f = h('input', { type: 'search', placeholder: 'Фильтр…', 'aria-label': 'Фильтр таблиц' }), list = h('div', { class: 'db-pick' });
    const draw = () => { const q = f.value.trim().toLowerCase(); list.replaceChildren(...objs.filter(o => nm(o).toLowerCase().includes(q)).map(o => { const c = check(nm(o), pick.has(nm(o))); c.input.addEventListener('change', () => { if (c.get()) pick.add(nm(o)); else pick.delete(nm(o)); }); return c.el; })); };
    f.addEventListener('input', draw); draw();
    modal('Где искать', h('div', {}, objs.length > 10 ? f : null, h('div', { class: 'row gap-b gap-t' }, h('button', { class: 'sm', onclick: () => { objs.forEach(o => pick.add(nm(o))); draw(); } }, 'Все'), h('button', { class: 'sm', onclick: () => { pick.clear(); draw(); } }, 'Ни одной')), list), [{ label: 'Отмена' }, { label: 'Готово', primary: true, onclick: () => { const l = objs.filter(o => pick.has(nm(o))); if (!l.length) throw new Error('Выберите хотя бы одну таблицу'); S.tables = l.length === objs.length ? null : l; names(); } }]);
  }
  const card = x => {
    const ref = { db: cur.db, schema: x.schema, name: x.name }, open = '#' + dbHash(ctx.c, ref, '', { f: (x.cols || []).map(c => [c, S.did.exact ? 'eq' : 'contains', S.did.text]), any: true });
    return h('div', { class: 'card', 'data-name': x.name }, h('div', { class: 'row sp gap-b' }, h('div', {}, h('b', { class: 'wrap' }, nm(x)), ' ', x.error ? null : h('span', { class: 'muted small' }, x.more ? `первые ${x.rows.length} строк` : fmPlural(x.rows.length, 'строка', 'строки', 'строк'))), x.error ? null : h('a', { class: 'btn sm', href: open }, 'Открыть строки')),
      x.error ? h('p', { class: 'muted small wrap' }, 'Пропущена: ' + x.error) : h('div', { class: 'db-hits' }, x.rows.map(r => h('div', { class: 'db-hit' }, r.map(c => h('div', { class: 'wrap' }, h('span', { class: 'muted small mono' }, c.col + ': '), dbMark(c.text, S.did.text)))))));
  };
  const say = t => { S.state = t; state.textContent = t; };
  async function run(e) {
    if (e) e.preventDefault(); if (ctl) return; const q = text.value.trim(); if (!q) { text.focus(); return; }
    S.text = q; S.exact = exact.get(); S.did = { text: q, exact: S.exact }; S.hits = []; out.replaceChildren(); ctl = new AbortController(); go.classList.add('hidden'); stop.classList.remove('hidden'); say('Ищем…'); let rows = 0, skipped = 0, last = null;
    const total = () => (rows ? `Найдено: ${fmPlural(rows, 'строка', 'строки', 'строк')} в ${S.hits.length - skipped} табл.` : 'Ничего не найдено') + (skipped ? `, пропущено таблиц: ${skipped}` : '');
    try {
      await dbStream(`/dbx/${ctx.c}/search`, { db: cur.db, text: q, exact: S.exact, tables: S.tables ? S.tables.map(o => ({ schema: o.schema, name: o.name })) : [] }, x => {
        if (x.t === 'table') { last = x; say(`Таблица ${x.n} из ${x.of}: ${nm(x)}` + (rows ? ` · найдено строк: ${rows}` : '')); } else if (x.t === 'hit' || x.t === 'skip') { S.hits.push(x); if (x.t === 'skip') skipped++; else rows += x.rows.length; out.append(card(x)); } else if (x.t === 'fail') throw new Error(x.error); else if (x.t === 'done') { last = null; say(total()); }
      }, ctl.signal);
      if (last) throw new Error('соединение прервалось');
    } catch (err) { if (err.name === 'AbortError') say(`Остановлено на таблице ${last ? last.n + ' из ' + last.of : 1}. ` + total()); else { say(''); out.prepend(h('div', { class: 'err-box gap-b' }, err.message)); if (err.data && err.data.need_elevate) { ctl = null; reset(); out.replaceChildren(); if (await askElevate(err.data)) return run(); return; } } }
    ctl = null; if (!gone) reset();
  }
  const reset = () => { go.classList.remove('hidden'); stop.classList.add('hidden'); };
  names(); state.textContent = S.state; out.append(...S.hits.map(card));
  const el = h('div', {}, dbTrail(ctx, cur), dbPages(ctx, cur), h('form', { class: 'card', onsubmit: run }, h('div', { class: 'db-find-row' }, text, go, stop), h('div', { class: 'row gap-t' }, exact.el, where, state)), out);
  return { el, start: () => { if (matchMedia('(pointer: fine)').matches) text.focus({ preventScroll: true }); }, leave: () => { gone = true; if (ctl) ctl.abort(); } };
}

// ---------- конструктор запросов ----------
const DB_AGG = [['', 'как есть'], ['count', 'количество'], ['countd', 'количество разных'], ['sum', 'сумма'], ['avg', 'среднее'], ['min', 'наименьшее'], ['max', 'наибольшее']];
const DB_QOPS = ['eq', 'ne', 'gt', 'ge', 'lt', 'le', 'contains', 'starts', 'in', 'between', 'null', 'nnull'];
const dbQNum = t => /^(tiny|small|medium|big)?int|^(decimal|numeric|float|double|real|year)/i.test(t || '');
function dbBuildSQL(eng, s) {
  const Q = n => dbQuote(eng, n), my = eng === 'mysql', str = v => "'" + (my ? v.replace(/\\/g, '\\\\') : v).replace(/'/g, "''") + "'";
  const col = (a, c) => (s.tables.length > 1 ? Q(a) + '.' : '') + Q(c), type = (a, c) => { const t = s.tables.find(t => t.as === a); return ((t && t.cols.find(x => x.name === c)) || {}).type; };
  const lit = (x, v) => { v = v.trim(); return dbQNum(type(x.a, x.c)) && /^-?\d+(\.\d+)?$/.test(v) ? v : str(v); };
  const like = v => { const e = v.replace(/[|%_]/g, '|$&'); return [e, e !== v ? " ESCAPE '|'" : '']; };
  const tab = t => dbName(eng, t) + (t.as !== t.name ? ' AS ' + Q(t.as) : ''), used = {}, names = s.out.map(x => x.c);
  const expr = x => { if (x.c === '*') return 'COUNT(*)'; const n = col(x.a, x.c); return !x.fn ? n : x.fn === 'countd' ? `COUNT(DISTINCT ${n})` : x.fn.toUpperCase() + `(${n})`; };
  const label = x => { let n = x.c === '*' ? 'total' : x.fn ? (x.fn === 'countd' ? 'count' : x.fn) + '_' + x.c : names.filter(c => c === x.c).length > 1 ? x.a + '_' + x.c : x.c; while (used[n]) n += '_2'; used[n] = 1; return n; };
  const list = s.out.map(x => { const e = expr(x), n = label(x); return e + (n !== x.c ? ' AS ' + Q(n) : ''); }), agg = s.out.some(x => x.fn || x.c === '*');
  const L = ['SELECT ' + (s.distinct && !agg ? 'DISTINCT ' : '') + (list.length ? list.join(',\n  ') : '*'), 'FROM ' + tab(s.tables[0])];
  s.tables.slice(1).forEach(t => { const on = t.on.filter(p => p.c && p.a2 && p.c2).map(p => `${col(t.as, p.c)} = ${col(p.a2, p.c2)}`); L.push(on.length ? `${t.left ? 'LEFT ' : ''}JOIN ${tab(t)} ON ${on.join(' AND ')}` : `CROSS JOIN ${tab(t)}`); });
  const conds = s.conds.filter(x => x.c && (x.op === 'null' || x.op === 'nnull' || x.v !== '')).map(x => {
    const n = col(x.a, x.c), L1 = my ? 'LIKE' : 'ILIKE', nt = my || /char|text|enum/i.test(type(x.a, x.c) || '') ? n : `CAST(${n} AS text)`;
    switch (x.op) {
      case 'null': return n + ' IS NULL'; case 'nnull': return n + ' IS NOT NULL';
      case 'contains': { const [v, e] = like(x.v); return `${nt} ${L1} ${str('%' + v + '%')}${e}`; } case 'starts': { const [v, e] = like(x.v); return `${nt} ${L1} ${str(v + '%')}${e}`; }
      case 'in': return `${n} IN (${x.v.split(',').map(v => v.trim()).filter(Boolean).map(v => lit(x, v)).join(', ') || 'NULL'})`;
      case 'between': return `${n} BETWEEN ${lit(x, x.v)} AND ${lit(x, x.v2 || x.v)}`;
      default: return `${n} ${{ eq: '=', ne: '<>', gt: '>', ge: '>=', lt: '<', le: '<=' }[x.op]} ${lit(x, x.v)}`;
    }
  });
  if (conds.length) L.push('WHERE ' + conds.join(s.any ? '\n   OR ' : '\n  AND '));
  if (agg) { const g = s.out.filter(x => !x.fn && x.c !== '*').map(x => col(x.a, x.c)); if (g.length) L.push('GROUP BY ' + g.join(', ')); }
  const sort = s.out.filter(x => x.sort).map(x => expr(x) + (x.sort === 'desc' ? ' DESC' : '')); if (sort.length) L.push('ORDER BY ' + sort.join(', '));
  if (s.limit > 0) L.push('LIMIT ' + s.limit);
  return L.join('\n') + ';';
}
const dbBuilds = {};
async function dbBuildPage(ctx, cur) {
  const all = await api('GET', `/dbx/${ctx.c}/schema?` + dbQ({ db: cur.db })), key = ctx.c + '/' + cur.db, fresh = () => ({ tables: [], out: [], conds: [], any: false, distinct: false, limit: 100 }), find = r => all.find(t => t.name === r.name && (t.schema || '') === (r.schema || ''));
  let s = dbBuilds[key] || fresh(); if (!s.tables.every(t => find(t))) s = fresh();
  s.tables.forEach(t => { t.cols = find(t).cols; }); dbBuilds[key] = s;
  const box = h('div', { class: 'db-build' }), code = h('div'), X = (label, run) => h('button', { class: 'iconbtn', title: label, 'aria-label': label, onclick: run }, '✕');
  const sql = () => dbBuildSQL(ctx.eng, s), paint = () => code.replaceChildren(s.tables.length ? dbCode(sql()) : h('p', { class: 'muted' }, 'Выберите таблицу — запрос появится здесь.'));
  // связи новой таблицы с уже выбранными, в обе стороны
  function links(t) {
    const l = [], same = (r, x) => r.db === cur.db && r.name === x.name && (r.schema || '') === (x.schema || '');
    for (const x of s.tables) { for (const f of t.fks || []) if (same(f.ref, x)) l.push({ to: x, on: f.cols.map((c, i) => ({ c, a2: x.as, c2: f.ref_cols[i] })) }); for (const f of (find(x).fks || [])) if (same(f.ref, t)) l.push({ to: x, on: f.cols.map((c, i) => ({ c: f.ref_cols[i], a2: x.as, c2: c })) }); }
    return l;
  }
  function add() {
    const q = h('input', { type: 'search', placeholder: 'Фильтр…', 'aria-label': 'Фильтр таблиц' }), list = h('div', { class: 'db-pick' }), rows = all.flatMap(t => { const l = links(t); return (l.length ? l : [null]).map(k => ({ t, k })); }).sort((a, b) => !!b.k - !!a.k || dbCmp(dbErKey(a.t), dbErKey(b.t)));
    const put = ({ t, k }) => { let as = t.name, i = 2; while (s.tables.some(x => x.as === as)) as = t.name + '_' + i++; s.tables.push({ name: t.name, schema: t.schema, as, cols: t.cols, left: false, on: k ? k.on : s.tables.length ? [{ c: '', a2: '', c2: '' }] : [] }); m.close(); draw(); };
    const show = () => { const v = q.value.trim().toLowerCase(); list.replaceChildren(...rows.filter(r => dbErKey(r.t).toLowerCase().includes(v)).slice(0, 500).map(r => h('button', { class: 'db-pick-i', onclick: () => put(r) }, h('span', {}, h('b', {}, dbErKey(r.t)), r.k ? h('span', { class: 'muted small' }, ' связь с ' + r.k.to.as + ' по ' + r.k.on.map(p => p.c === p.c2 ? p.c : p.c + ' = ' + p.c2).join(', ')) : r.t.comment ? h('span', { class: 'muted small' }, ' ' + r.t.comment) : null)))); };
    q.addEventListener('input', show); show(); const m = modal(s.tables.length ? 'Добавить таблицу' : 'Из какой таблицы', h('div', {}, q, list), [{ label: 'Отмена' }]);
  }
  const every = () => s.tables.flatMap(t => t.cols.map(c => [JSON.stringify([t.as, c.name]), (s.tables.length > 1 ? t.as + '.' : '') + c.name]));
  const drop = t => { const i = s.tables.indexOf(t); if (!i && s.tables.length > 1) { const n = s.tables[1]; n.on = []; n.left = false; } s.tables.splice(i, 1); s.tables.forEach((x, j) => { x.on = x.on.filter(p => p.a2 !== t.as); if (j && !x.on.length) x.on = [{ c: '', a2: '', c2: '' }]; }); s.out = s.out.filter(x => x.a !== t.as); s.conds = s.conds.filter(x => x.a !== t.as); draw(); };
  const on = (el, f) => { el.addEventListener('change', () => { f(el.value); paint(); }); return el; };
  function tableCard(t, i) {
    const before = s.tables.slice(0, i).flatMap(x => x.cols.map(c => [JSON.stringify([x.as, c.name]), x.as + '.' + c.name]));
    const join = i ? h('div', { class: 'db-join' }, on(dbSelect([['', 'Только строки с парой'], ['1', 'И строки без пары']], t.left ? '1' : '', { 'aria-label': 'Вид соединения' }), v => { t.left = !!v; }), t.on.map(p => h('div', { class: 'row' }, on(dbSelect([['', 'столбец'], ...t.cols.map(c => c.name)], p.c, { 'aria-label': 'Столбец этой таблицы' }), v => { p.c = v; }), '=', on(dbSelect([['', 'столбец'], ...before], p.a2 ? JSON.stringify([p.a2, p.c2]) : '', { 'aria-label': 'Столбец другой таблицы' }), v => { [p.a2, p.c2] = v ? JSON.parse(v) : ['', '']; }))), t.on.some(p => !p.c || !p.a2) ? h('div', { class: 'small db-ewarn' }, 'Без условия каждая строка соединится с каждой') : null) : null;
    const chips = h('div', { class: 'db-chips db-cols' }, t.cols.map(c => { const x = check(c.name, s.out.some(o => o.a === t.as && o.c === c.name)); x.el.title = c.type + (c.comment ? ' — ' + c.comment : ''); x.input.addEventListener('change', () => { if (x.get()) s.out.push({ a: t.as, c: c.name, fn: '', sort: '' }); else s.out = s.out.filter(o => !(o.a === t.as && o.c === c.name)); drawOut(); }); return x.el; }));
    return h('div', { class: 'card', 'data-name': t.as }, h('div', { class: 'row sp gap-b' }, h('b', { class: 'wrap' }, dbErKey(t), t.as !== t.name ? h('span', { class: 'muted' }, ' как ' + t.as) : null), X('Убрать таблицу ' + t.as, () => drop(t))), join, chips);
  }
  const outBox = h('div'), condBox = h('div');
  function drawOut() {
    outBox.replaceChildren(...(s.out.length ? s.out.map((x, i) => h('div', { class: 'db-qrow' }, h('span', { class: 'mono wrap grow' }, x.c === '*' ? 'число строк' : (s.tables.length > 1 ? x.a + '.' : '') + x.c), x.c === '*' ? null : on(dbSelect(DB_AGG, x.fn, { 'aria-label': 'Вычислить' }), v => { x.fn = v; }), on(dbSelect([['', 'без сортировки'], ['asc', 'по возрастанию'], ['desc', 'по убыванию']], x.sort, { 'aria-label': 'Сортировка' }), v => { x.sort = v; }), h('div', { class: 'row' }, h('button', { class: 'iconbtn', title: 'Выше', 'aria-label': 'Выше', disabled: !i, onclick: () => { s.out.splice(i - 1, 0, ...s.out.splice(i, 1)); drawOut(); } }, '↑'), X('Убрать столбец', () => { s.out.splice(i, 1); draw(); })))) : [h('p', { class: 'muted small' }, 'Отметьте столбцы в таблицах. Пока не выбран ни один, запрос вернёт все.')])); paint();
  }
  function drawConds() {
    condBox.replaceChildren(...s.conds.map((x, i) => { const none = x.op === 'null' || x.op === 'nnull', val = (k, l) => { const e = h('input', { value: x[k] || '', placeholder: l, 'aria-label': l, autocapitalize: 'none' }); e.addEventListener('input', () => { x[k] = e.value; paint(); }); return e; }, c = dbSelect(every(), JSON.stringify([x.a, x.c]), { 'aria-label': 'Столбец' }), o = dbSelect(DB_QOPS.map(k => [k, DB_OPS[k]]), x.op, { 'aria-label': 'Условие' }); on(c, v => { [x.a, x.c] = JSON.parse(v); }); o.addEventListener('change', () => { x.op = o.value; drawConds(); }); return h('div', { class: 'db-qrow' }, c, o, none ? null : val('v', x.op === 'in' ? 'через запятую' : x.op === 'between' ? 'от' : 'значение'), x.op === 'between' ? val('v2', 'до') : null, X('Убрать условие', () => { s.conds.splice(i, 1); drawConds(); })); })); paint();
  }
  function draw() {
    const dis = check('Без повторов', s.distinct), lim = h('input', { type: 'number', min: 0, value: s.limit || '', class: 'w-s', placeholder: 'все', 'aria-label': 'Сколько строк' });
    dis.input.addEventListener('change', () => { s.distinct = dis.get(); paint(); }); lim.addEventListener('input', () => { s.limit = Math.max(0, Math.floor(+lim.value) || 0); paint(); });
    box.replaceChildren(...[h('div', { class: 'db-build-t' }, s.tables.map(tableCard), h('button', { onclick: add, class: s.tables.length ? '' : 'primary' }, '+ Таблица')),
      s.tables.length ? h('div', {}, h('div', { class: 'card' }, h('div', { class: 'row sp gap-b' }, h('h2', {}, 'Результат'), h('button', { class: 'sm', disabled: s.out.some(x => x.c === '*'), onclick: () => { s.out.push({ a: '', c: '*', fn: '', sort: '' }); draw(); } }, '+ Число строк')), outBox, h('div', { class: 'row gap-t' }, dis.el, h('label', { class: 'c' }, 'Строк не больше', lim))),
        h('div', { class: 'card' }, h('div', { class: 'row sp gap-b' }, h('h2', {}, 'Условия'), h('div', { class: 'row' }, s.conds.length > 1 ? on(dbSelect([['', 'все сразу'], ['1', 'любое']], s.any ? '1' : '', { 'aria-label': 'Как соединить условия' }), v => { s.any = !!v; }) : null, h('button', { class: 'sm', onclick: () => { const t = s.tables[0]; s.conds.push({ a: t.as, c: t.cols[0].name, op: 'eq', v: '' }); draw(); } }, '+ Условие'))), condBox)) : null].filter(Boolean));
    if (s.tables.length) { drawOut(); drawConds(); } else paint();
  }
  draw();
  const send = () => { if (!s.tables.length) return toast('Сначала выберите таблицу', true); ctx.go(dbHash(ctx.c, { db: cur.db, page: 'sql' }, '', { sql: sql() })); };
  return { el: h('div', {}, dbTrail(ctx, cur), dbPages(ctx, cur), h('div', { class: 'card db-build-sql' }, code, h('div', { class: 'row gap-t' }, h('button', { class: 'primary', onclick: send }, 'Открыть в SQL-редакторе'), h('button', { onclick: () => { s = dbBuilds[key] = fresh(); draw(); } }, 'Начать заново'))), box) };
}

// ---------- удалённые серверы ----------
function dbForget(c) { // всё, что запомнено о подключении; тексты запросов остаются
  for (const m of [dbCache.dbs, dbCache.objs, dbNames, dbOptCache, dbStat, dbFound, dbBuilds]) for (const k of Object.keys(m)) if (k === c || k.startsWith(c + '/')) delete m[k];
  for (const m of [dbPending, dbDrafts]) for (const k of [...m.keys()]) if (String(k).startsWith(c + '/')) m.delete(k);
}
const dbServerDrop = (s, done) => confirmBox(`Убрать сервер «${s.name}» из панели? Базы на нём останутся как есть, копии, сделанные панелью, останутся на диске.`, async () => { await api('DELETE', '/dbservers/' + s.id); toast('Сервер убран'); await done(); }, 'Убрать');
function dbServerBox(old, done) {
  const o = old || { engine: 'mysql', tls: 'require' }, I = (v, a = {}) => h('input', { value: v ?? '', autocapitalize: 'none', autocomplete: 'off', spellcheck: 'false', ...a });
  const eng = dbSelect(Object.entries(DB_ENG), o.engine, { name: 'engine' }), name = I(o.name, { name: 'title', maxlength: 40, placeholder: 'Например, база магазина' }), host = I(o.host, { name: 'host', placeholder: 'db.example.com или 10.0.0.5' }), port = I(o.port, { name: 'port', inputmode: 'numeric' }), user = I(o.user, { name: 'dbuser' }), pass = I('', { name: 'dbpass', type: 'password', autocomplete: 'new-password', placeholder: old ? 'пусто — прежний' : '' }), db = I(o.db, { name: 'base', placeholder: 'postgres' });
  const tls = dbSelect([['require', 'Шифровать'], ['verify', 'Шифровать и проверять сертификат'], ['', 'Без шифрования']], o.tls || '', { name: 'tls' }), ca = h('textarea', { rows: 4, class: 'mono', placeholder: '-----BEGIN CERTIFICATE-----', name: 'ca', value: o.ca || '' });
  const ssh = check('Подключаться через SSH', !!o.ssh_host), sh = I(o.ssh_host, { name: 'sshhost', placeholder: 'адрес машины с базой' }), sp = I(o.ssh_port, { inputmode: 'numeric', placeholder: '22', name: 'sshport' }), su = I(o.ssh_user, { placeholder: 'root', name: 'sshuser' }), keyBox = h('div', { class: 'muted small' }, 'Загрузка ключа…');
  const caF = field('Сертификат центра (CA)', ca, 'Пусто — доверять центрам, известным системе'), dbF = field('База для входа', db), sshF = h('div', {}, h('div', { class: 'grid2' }, field('SSH-сервер', sh), field('Порт SSH', sp), field('Пользователь SSH', su)), keyBox), warn = h('p', { class: 'small db-ewarn' }); let asked = false;
  const sync = () => {
    port.placeholder = eng.value === 'mysql' ? '3306' : '5432'; dbF.classList.toggle('hidden', eng.value === 'mysql'); caF.classList.toggle('hidden', tls.value !== 'verify'); sshF.classList.toggle('hidden', !ssh.get()); host.placeholder = ssh.get() ? '127.0.0.1' : 'db.example.com или 10.0.0.5';
    warn.textContent = !tls.value && !ssh.get() ? 'Без шифрования пароль и данные видны всем, кто может просматривать сеть. Подходит только для своей закрытой сети.' : '';
    if (ssh.get() && !asked) { asked = true; api('GET', '/dbservers/key').then(r => keyBox.replaceChildren(h('p', {}, 'Добавьте этот ключ панели в ~/.ssh/authorized_keys пользователя SSH на той машине. Адрес сервера баз указывается так, как он виден оттуда: обычно 127.0.0.1.'), dbCode(r.key))).catch(e => { asked = false; keyBox.textContent = e.message; }); }
  };
  [eng, tls, ssh.input].forEach(e => e.addEventListener('change', sync)); if (old) eng.disabled = true; sync();
  modal(old ? 'Подключение «' + old.name + '»' : 'Сервер на другой машине', h('div', {}, h('div', { class: 'grid2' }, field('СУБД', eng), field('Название', name), field('Адрес', host), field('Порт', port), field('Пользователь', user), field('Пароль', pass), dbF, field('Защита', tls)), caF, warn, ssh.el, sshF), [{ label: 'Отмена' }, { label: 'Подключить', primary: true, onclick: async () => {
    const body = { id: o.id, engine: eng.value, name: name.value.trim(), host: host.value.trim() || (ssh.get() ? '127.0.0.1' : ''), port: +port.value || (eng.value === 'mysql' ? 3306 : 5432), user: user.value.trim(), db: eng.value === 'mysql' ? '' : db.value.trim(), tls: tls.value, ca: tls.value === 'verify' ? ca.value.trim() : '', ssh_host: ssh.get() ? sh.value.trim() : '', ssh_port: ssh.get() ? +sp.value || 22 : 0, ssh_user: ssh.get() ? su.value.trim() || 'root' : '' };
    if (ssh.get() && !body.ssh_host) throw new Error('Укажите SSH-сервер'); if (!old || pass.value) body.pass = pass.value;
    const r = await api('POST', '/dbservers', body); toast('Подключено: ' + r.version); await done(r.id);
  } }], true);
}
