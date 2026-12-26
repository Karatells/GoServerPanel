'use strict';
// Таблица данных: страницы, сортировка, условия, просмотр строк и значений. Рисуются только видимые строки.

const DB_OPS = {
  eq: 'равно', ne: 'не равно', gt: 'больше', ge: 'не меньше', lt: 'меньше', le: 'не больше', between: 'между', in: 'одно из',
  contains: 'содержит', ncontains: 'не содержит', starts: 'начинается с', ends: 'заканчивается на', re: 'регулярное выражение',
  empty: 'пустая строка', nempty: 'не пустая строка', null: 'NULL', nnull: 'не NULL',
};
const DB_SIGN = { eq: '=', ne: '≠', gt: '>', ge: '≥', lt: '<', le: '≤', contains: 'содержит', ncontains: 'не содержит', starts: 'начинается с', ends: 'заканчивается на', re: '~', empty: 'пусто', nempty: 'не пусто', null: 'NULL', nnull: 'не NULL', in: 'из' };
const DB_FN = { now: 'NOW()', today: 'CURRENT_DATE', uuid: 'UUID()', default: 'по умолчанию', md5: 'MD5(…)', sha256: 'SHA-256(…)' };
const dbOwn = new Set(); // условия, введённые здесь: чужие из ссылки без спроса не выполняются
const dbPending = new Map(); // неприменённые правки таблиц: переход в другой раздел их не теряет
addEventListener('beforeunload', e => { if (dbPending.size) e.preventDefault(); });
const dbFile64 = f => new Promise((ok, no) => { const r = new FileReader(); r.onload = () => ok(r.result.slice(r.result.indexOf(',') + 1)); r.onerror = () => no(new Error('файл не прочитан')); r.readAsDataURL(f); });
// Текст из буфера: столбцы через табуляцию, значения с переносами в кавычках
function dbTSV(text) {
  const out = [[]]; let cur = '', q = false; const s = text.replace(/\r\n?/g, '\n').replace(/\n$/, '');
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (q) { if (c === '"') { if (s[i + 1] === '"') { cur += '"'; i++; } else q = false; } else cur += c; } else if (c === '"' && cur === '') q = true; else if (c === '\t') { out.at(-1).push(cur); cur = ''; } else if (c === '\n') { out.at(-1).push(cur); cur = ''; out.push([]); } else cur += c;
  }
  out.at(-1).push(cur); return out;
}
const DB_NOVAL = ['empty', 'nempty', 'null', 'nnull'];
const dbNumeric = c => ['int', 'dec', 'float'].includes(c.kind);
function dbOpsFor(c) {
  const nul = c.null ? ['null', 'nnull'] : [];
  if (dbNumeric(c) || c.kind === 'date') return ['eq', 'ne', 'gt', 'ge', 'lt', 'le', 'between', 'in', ...(c.kind === 'date' ? ['starts'] : []), ...nul];
  if (c.kind === 'bool' || c.kind === 'bin' || c.kind === 'bit') return ['eq', 'ne', ...nul];
  if (c.kind === 'enum') return ['eq', 'ne', 'in', ...nul];
  if (c.kind === 'geo') return nul;
  return ['contains', 'eq', 'ne', 'starts', 'ends', 'ncontains', 're', 'in', 'gt', 'lt', 'empty', 'nempty', ...nul];
}

const dbHex = b64 => [...atob(b64)].map(c => c.charCodeAt(0).toString(16).padStart(2, '0')).join('');
const dbIsBin = v => v && typeof v === 'object' && v.b64 != null;
const dbText = v => v == null ? '' : typeof v === 'string' ? v : v.text != null ? v.text : '0x' + dbHex(v.b64);
const dbWhole = v => v == null || typeof v === 'string' || (dbIsBin(v) && v.size <= 64); // значение пришло целиком
const dbBool = (c, v) => c.kind === 'bool' ? (v === 't' ? 'true' : v === 'f' ? 'false' : v) : v;

// serialize() из PHP: WordPress хранит в нём настройки. Длины строк там в байтах.
function dbUnserialize(text) {
  if (!/^(a:\d+:\{|O:\d+:"|s:\d+:"|i:-?\d+;|b:[01];|d:|N;)/.test(text)) return undefined;
  const b = new TextEncoder().encode(text), dec = new TextDecoder(); let i = 0;
  const until = ch => { const s = i, c = ch.charCodeAt(0); while (i < b.length && b[i] !== c) i++; if (i >= b.length) throw new Error('обрыв'); return dec.decode(b.subarray(s, i++)); };
  const str = () => { const n = +until(':'); if (b[i] !== 34) throw new Error('кавычка'); const s = dec.decode(b.subarray(i + 1, i + 1 + n)); i += n + 2; if (i > b.length) throw new Error('обрыв'); return s; };
  const read = depth => {
    if (depth > 60) throw new Error('глубина');
    const t = String.fromCharCode(b[i]); i += 2;
    if (t === 'N') return null;
    if (t === 'i' || t === 'd') return Number(until(';'));
    if (t === 'b') return until(';') === '1';
    if (t === 's') { const s = str(); i++; return s; }
    if (t === 'a' || t === 'O') {
      const cls = t === 'O' ? str() : null; if (cls != null) i++;
      const n = +until(':'); i++;
      const pairs = []; for (let k = 0; k < n; k++) pairs.push([read(depth + 1), read(depth + 1)]);
      if (b[i++] !== 125) throw new Error('скобка');
      if (cls == null && pairs.every(([k], j) => k === j)) return pairs.map(p => p[1]);
      const o = Object.create(null); if (cls != null) o['(класс)'] = cls;
      for (const [k, v] of pairs) o[String(k).replace(/^\0.*\0/, '')] = v;
      return o;
    }
    throw new Error('тип ' + t);
  };
  try { const v = read(0); return i === b.length ? v : undefined; } catch (e) { return undefined; }
}
function dbPretty(text) {
  const s = text.trim();
  if (/^[[{]/.test(s)) try { JSON.parse(s); return { kind: 'JSON', text: dbIndent(s) }; } catch (e) { /* не JSON */ }
  const v = dbUnserialize(text);
  return v !== undefined && typeof v === 'object' && v !== null ? { kind: 'PHP', text: JSON.stringify(v, null, 2) } : null;
}
// Отступы без разбора в числа: JSON.parse исказил бы большие целые.
function dbIndent(s) {
  let out = '', d = 0, str = false; const nl = () => '\n' + '  '.repeat(d);
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (str) { out += c; if (c === '\\') out += s[++i]; else if (c === '"') str = false; continue; }
    if (c === '"') { str = true; out += c; } else if (c === '{' || c === '[') {
      const m = /^\s*[}\]]/.exec(s.slice(i + 1, i + 50)); if (m) { out += c + m[0].trim(); i += m[0].length; } else { d++; out += c + nl(); }
    } else if (c === '}' || c === ']') { d--; out += nl() + c; } else if (c === ',') out += c + nl(); else if (c === ':') out += ': '; else if (!/\s/.test(c)) out += c;
  }
  return out;
}

// fixed — готовый результат запроса: { page, id, lock, refresh, tools }. Условий и страниц у него нет.
function dbGrid(ctx, cur, t, top, fixed) {
  const eng = ctx.eng, base = `/dbx/${ctx.c}`, id = fixed ? fixed.id : [ctx.c, t.db, t.schema || '', t.name].join('/'), touch = matchMedia('(pointer: coarse)').matches, H = touch ? 42 : 34;
  const q0 = cur.query || {}, names = new Set(t.columns.map(c => c.name)), pref = dbPrefs.get();
  let filter = { any: !!q0.any, sql: typeof q0.w === 'string' ? q0.w : '', conds: (Array.isArray(q0.f) ? q0.f : []).filter(c => Array.isArray(c) && names.has(c[0]) && DB_OPS[c[1]]).map(c => ({ col: c[0], op: c[1], val: c[2] || '', to: c[3] || '', in: c[4] || undefined })) };
  let sort = (Array.isArray(q0.s) ? q0.s : []).filter(s => Array.isArray(s) && names.has(s[0])).map(s => ({ col: s[0], desc: !!s[1] }));
  let size = [25, 50, 100, 250, 500].includes(pref.size) ? pref.size : 50, offset = 0, page = null, total = null, ctl = null, countCtl = null, act = null, timer = 0, gone = false;
  let hidden = new Set((pref.hide || {})[id] || []), widths = { ...((pref.w || {})[id] || {}) };
  const canEdit = t.type === 'table' && !(fixed && fixed.lock) && !(eng === 'mysql' && t.engine === 'PERFORMANCE_SCHEMA'), LEAD = canEdit ? 62 : 36;
  let list = [], pend = dbPending.get(id) || { rows: {}, ins: [], undo: [] }, picked = new Set(), last = null, bad = null, editing = null;
  const labels = {}, ref = { db: t.db, schema: t.schema, name: t.name }, fkOf = {};
  for (const f of t.fks) if (f.cols.length === 1) fkOf[f.cols[0]] = f;
  const lead = new Set(t.indexes.filter(x => x.cols.length && !x.cols[0].expr).map(x => x.cols[0].name));

  const bar = h('div', { class: 'db-conds' }), note = h('div', { class: 'db-warn hidden' }), ebar = h('div', { class: 'db-ebar hidden' }), foot = h('div', { class: 'db-foot' }), thead = h('thead'), tbody = h('tbody'), cg = h('colgroup');
  const tbl = h('table', { class: 'db-grid' + (canEdit ? ' edit' : ''), role: 'grid' }, cg, thead, tbody), box = h('div', { class: 'db-scroll', tabindex: 0, 'aria-label': 'Данные таблицы' }, tbl), busy = h('div', { class: 'db-busy hidden' });
  const ib = (name, label, run) => h('button', { class: 'iconbtn', title: label, 'aria-label': label, onclick: run }, icon(name, 18));
  const tools = fixed ? h('div', { class: 'db-tools' }, fixed.tools, h('div', { class: 'row' }, fixed.page.rows.length ? [fixed.sql ? ib('save', 'Выгрузить', () => dbExport(ctx, { db: fixed.db, sql: fixed.sql })) : null, ib('copy', 'Копировать всё', () => copyRows(true)), ib('columns', 'Столбцы', pickCols)] : null)) : h('div', { class: 'db-tools' }, bar, h('div', { class: 'row' }, canEdit ? h('button', { class: 'db-newrow', title: 'Добавить строку', onclick: () => rowForm(null) }, icon('plus', 16), h('span', {}, 'Строка')) : null, ib('columns', 'Столбцы', pickCols), canEdit ? null : ib('save', 'Выгрузить', () => exportDialog()), ib('refresh', 'Обновить', () => load({ keep: true })), canEdit ? ib('dots', 'Ещё', e => fmMenu(t.name, [{ label: 'Изменить все подходящие строки', icon: 'wand', run: massDialog }, '-', { label: 'Выгрузить в файл', icon: 'save', run: exportDialog }, { label: 'Загрузить из файла', icon: 'load', run: () => ctx.go(dbHash(ctx.c, { db: t.db, page: 'import' }, '', { t: t.name, s: t.schema })) }], fmUnder(e.currentTarget))) : null));
  const card = h('div', { class: 'card db-card' }, tools, note, h('div', { class: 'db-area' }, box, busy), ebar, foot);
  const el = h('div', {}, top, card);

  const exportDialog = () => dbExport(ctx, { ...ref, filter, sort, view: t.type !== 'table', keys: [...picked].map(r => list[r].key).filter(Boolean), cols: hidden.size && page ? shown().map(c => c.name) : null });
  const shown = () => page.columns.filter(c => !hidden.has(c.name));
  const save = (key, v) => { if (fixed) return; const all = { ...(dbPrefs.get()[key] || {}) }; delete all[id]; if (v) all[id] = v; const ks = Object.keys(all); for (const k of ks.slice(0, Math.max(0, ks.length - 150))) delete all[k]; dbPrefs.set({ [key]: all }); };
  const filtered = () => filter.conds.length > 0 || !!filter.sql;
  const address = () => dbHash(ctx.c, cur, '', filtered() || sort.length ? { w: filter.sql || undefined, f: filter.conds.map(c => [c.col, c.op, c.val, c.to, c.in]), any: filter.any || undefined, s: sort.map(s => [s.col, s.desc ? 1 : 0]) } : null);

  // ---------- загрузка ----------
  async function load(o = {}) {
    if (gone) return; // старая таблица видна, пока открывается новая
    if (fixed) { if (o.keep && page) return fixed.refresh(); page = fixed.page; offset = 0; act = null; localSort(); draw(); drawFoot(); drawEdits(); return requestAnimationFrame(fit); }
    if (ctl) ctl.abort();
    const my = ctl = new AbortController(), req = { ...ref, filter, sort, limit: size };
    if (o.keep && last) Object.assign(req, last); else if (o.last) req.last = true; else if (o.after) req.after = o.after; else if (o.before) req.before = o.before; else req.offset = o.offset || 0;
    closeEdit();
    clearTimeout(timer);
    timer = setTimeout(() => { busy.replaceChildren(h('span', {}, 'Выполняется запрос…'), h('button', { class: 'sm', onclick: () => my.abort() }, 'Остановить')); busy.classList.remove('hidden'); }, 400);
    try {
      const p = await api('POST', base + '/rows', req, my.signal);
      if (my !== ctl) return;
      page = p; err.remove(); picked.clear();
      const { after, before, last: end, offset: from } = req; last = { after, before, last: end, offset: from };
      if (o.keep) { /* то же место */ } else if (o.last) offset = total && total.exact ? Math.max(0, total.n - p.rows.length) : null;
      else if (o.after) offset = offset == null ? null : offset + (o.step || size);
      else if (o.before) offset = offset == null ? null : Math.max(0, offset - size);
      else offset = req.offset;
      if (!o.keep) { box.scrollTop = 0; act = null; }
      history.replaceState(null, '', '#' + address());
      draw(); drawFoot(); drawEdits(); fetchLabels();
      if (!o.page) count();
    } catch (e) {
      if (my !== ctl) return;
      err.textContent = my.signal.aborted ? 'Запрос остановлен' : e.message; if (!err.isConnected) card.insertBefore(err, card.children[1]);
    } finally { if (my === ctl) { clearTimeout(timer); busy.classList.add('hidden'); fit(); } }
  }
  // Результат запроса сортируется на месте: сервер его уже отдал.
  function localSort() {
    if (!sort.length) { if (fixed.orig) { page.rows = fixed.orig.map(x => x[0]); page.keys = fixed.orig.map(x => x[1]); } return; }
    fixed.orig = fixed.orig || page.rows.map((r, i) => [r, page.keys[i]]);
    const by = sort.map(s => { const i = page.columns.findIndex(c => c.name === s.col); return [i, dbNumeric(page.columns[i]), s.desc ? -1 : 1]; });
    const rows = [...fixed.orig].sort(([a], [b]) => { for (const [i, num, d] of by) { const x = a[i], y = b[i]; const k = x === y ? 0 : x == null ? -1 : y == null ? 1 : num ? x - y || dbCmp(dbText(x), dbText(y)) : dbCmp(dbText(x), dbText(y)); if (k) return k * d; } return 0; });
    page.rows = rows.map(x => x[0]); page.keys = rows.map(x => x[1]);
  }
  const err = h('div', { class: 'err-box db-err' });
  // Точное число строк: сразу известно на последней странице, иначе считаем до 2 секунд. Большую таблицу без спроса не считаем.
  async function count(full) {
    if (gone) return;
    if (countCtl) countCtl.abort();
    if (!full && !page.more && offset != null) { total = { n: offset + page.rows.length, exact: true }; return drawFoot(); }
    const est = filtered() ? -1 : t.rows;
    if (!full) { total = est >= 0 ? { n: est } : null; drawFoot(); if (est > 2e6) return; }
    const my = countCtl = new AbortController();
    if (full) { total = { ...total, wait: true }; drawFoot(); }
    try {
      const r = await api('POST', base + '/count', { ...ref, filter, full: !!full }, my.signal);
      if (my !== countCtl) return;
      total = r.count >= 0 ? { n: r.count, exact: true } : est >= 0 ? { n: est } : { n: -1 };
    } catch (e) { if (my !== countCtl) return; total = est >= 0 ? { n: est } : { n: -1 }; if (full) toast(e.message, true); }
    drawFoot();
  }
  async function fetchLabels() {
    const p = page;
    await Promise.all(p.columns.map(async (c, i) => {
      const f = fkOf[c.name]; if (!f) return;
      const have = labels[c.name] || (labels[c.name] = {}), vals = [...new Set(p.rows.map(r => r[i]).filter(v => typeof v === 'string' && !(v in have)))];
      if (!vals.length) return;
      try { const l = await api('POST', base + '/labels', { ...f.ref, col: f.ref_cols[0], values: vals }); for (const v of vals) have[v] = l[v] || ''; } catch (e) { /* без подписей таблица полезна и так */ }
    }));
    if (p === page && Object.keys(fkOf).length && el.isConnected) draw(true);
  }

  // ---------- таблица ----------
  const cellURL = (row, c, as) => '/api' + base + '/cell?' + dbQ({ ...ref, col: c.name, key: list[row] && list[row].key, as });
  function cellView(c, v, row, big) {
    if (v === undefined) return h('span', { class: 'db-empty' }, c.auto ? 'авто' : c.generated ? 'вычисляется' : 'по умолчанию');
    if (v == null) return h('span', { class: 'db-null' }, 'NULL');
    if (v.fn) return h('span', { class: 'db-fn' }, DB_FN[v.fn] || v.fn);
    if (dbIsBin(v)) {
      if (v.mime && list[row].key && v.size < 4 << 20) return h('img', { class: 'db-img', loading: 'lazy', alt: v.mime, src: cellURL(row, c, 'image') });
      return h('span', { class: 'mono' }, v.size ? '0x' + dbHex(v.b64).slice(0, big ? 128 : 24) + (v.size > (big ? 64 : 12) ? '…' : '') : '', h('span', { class: 'muted small' }, ' ' + fmtBytes(v.size)));
    }
    const s = dbBool(c, dbText(v));
    if (s === '') return h('span', { class: 'db-empty' }, 'пусто');
    return s.length > 200 && !big ? s.slice(0, 200) + '…' : s + (typeof v === 'object' ? '…' : '');
  }
  function width(c, i) {
    if (widths[c.name]) return widths[c.name];
    let n = c.name.length + (fkOf[c.name] ? 3 : 0) + 3;
    for (const r of page.rows.slice(0, 60)) { const v = r[i]; let s = dbIsBin(v) ? 22 : Math.min(200, dbText(v).length); const l = labels[c.name]; if (l && l[v]) s += Math.min(24, l[v].length) + 2; if (s > n) n = s; }
    return Math.round(Math.max(64, Math.min(touch ? 220 : 340, n * 8.2 + 24)));
  }
  let cols = [];
  function draw(keep) {
    if (!page) return;
    const pos = new Map(page.columns.map((c, i) => [c.name, i]));
    cols = shown().map(c => ({ c, i: pos.get(c.name) })); if (!keep || cols.some(x => !x.w)) cols.forEach(x => { x.w = width(x.c, x.i); });
    cg.replaceChildren(h('col', { style: `width:${LEAD}px` }), ...cols.map(x => h('col', { style: `width:${x.w}px` })), h('col'));
    tbl.style.minWidth = cols.reduce((s, x) => s + x.w, LEAD) + 'px';
    const mark = c => { const i = sort.findIndex(s => s.col === c.name); return i < 0 ? null : h('span', { class: 'db-dir' }, (sort[i].desc ? '▼' : '▲') + (sort.length > 1 ? i + 1 : '')); };
    thead.replaceChildren(h('tr', {}, h('th', { class: 'db-open' }, canEdit ? h('input', { type: 'checkbox', 'aria-label': 'Выбрать все строки на странице', onchange: e => { picked = new Set(e.target.checked ? list.keys() : []); rows(); drawEdits(); } }) : null), cols.map(({ c }, n) => h('th', { class: (dbNumeric(c) ? 'num' : '') + (n ? '' : ' pin'), 'data-col': c.name, 'aria-sort': sort[0] && sort[0].col === c.name ? (sort[0].desc ? 'descending' : 'ascending') : null, title: c.name + ' · ' + c.type + (c.comment ? '\n' + c.comment : '') },
      h('button', { class: 'fm-sort', onclick: e => setSort(c, e.shiftKey), oncontextmenu: e => { e.preventDefault(); headMenu(c, { x: e.clientX, y: e.clientY }); } }, t.key.includes(c.name) ? icon('key', 13) : null, h('span', { class: 'ellipsis' }, c.name), mark(c)),
      h('span', { class: 'db-grip', onpointerdown: e => resize(e, n) }))), h('th', { class: 'db-rest' })));
    relist(); rows();
  }
  // Высота строки одна, поэтому место невидимых строк заменяют две распорки.
  let drawn = '';
  function rows(force = true) {
    if (!page) return;
    const n = list.length, from = Math.max(0, Math.floor(box.scrollTop / H) - 6), to = Math.min(n, Math.ceil((box.scrollTop + (box.clientHeight || 600)) / H) + 6), key = from + '-' + to;
    if (!force && key === drawn) return;
    drawn = key; if (editing && force) closeEdit();
    const pad = k => k > 0 ? h('tr', { class: 'db-pad', style: `height:${k * H}px` }, h('td', { colspan: cols.length + 2 })) : null, out = [pad(from)];
    for (let r = from; r < to; r++) {
      const it = list[r], row = it.vals;
      if (editing && editing.r === r) { out.push(tbody.querySelector(`tr[data-row="${r}"]`)); continue; }
      out.push(h('tr', { 'data-row': r, class: (it.ins ? 'new' : it.del ? 'del' : '') + (picked.has(r) ? ' sel' : '') + (bad && bad === (it.ins || it.key) ? ' bad' : ''), style: `height:${H}px` }, h('td', { class: 'db-open' }, canEdit ? h('input', { type: 'checkbox', tabindex: -1, checked: picked.has(r), 'aria-label': 'Выбрать строку', onclick: e => pickRow(r, e) }) : null, h('button', { class: 'iconbtn', tabindex: -1, title: 'Открыть строку', 'aria-label': 'Открыть строку', onclick: () => openRow(r) }, icon('open', 14))), cols.map(({ c, i }, n) => {
        const f = fkOf[c.name], v = row[i], l = f && labels[c.name] && labels[c.name][v];
        return h('td', { class: (dbNumeric(c) ? 'num' : '') + (n ? '' : ' pin') + (act && act.r === r && act.c === n ? ' cur' : '') + (it.set && c.name in it.set && !it.ins ? ' chg' : ''), 'data-c': n }, cellView(c, v, r), l ? h('span', { class: 'db-label' }, ' ' + l) : null, f && typeof v === 'string' && !touch ? h('a', { class: 'db-fk', href: '#' + follow(f, v), title: 'Открыть строку в ' + f.ref.name, 'aria-label': 'Открыть строку в ' + f.ref.name }, '↗') : null);
      }), h('td', { class: 'db-rest' })));
    }
    out.push(pad(n - to));
    if (!page.rows.length && !n) out.push(h('tr', {}, h('td', { colspan: cols.length + 2, class: 'muted db-zero' }, fixed ? 'Запрос не вернул строк' : filter.conds.length || filter.sql ? 'По этим условиям ничего не найдено' : 'В таблице нет строк')));
    tbody.replaceChildren(...out.filter(Boolean));
  }
  const follow = (f, v) => dbHash(ctx.c, f.ref, '', { f: [[f.ref_cols[0], 'eq', String(v)]] });
  box.addEventListener('scroll', () => rows(false), { passive: true });
  function resize(e, n) {
    e.preventDefault(); e.stopPropagation();
    const g = e.target, x0 = e.clientX, w0 = cols[n].w; g.setPointerCapture(e.pointerId);
    const move = ev => { cols[n].w = Math.max(48, Math.min(900, w0 + ev.clientX - x0)); cg.children[n + 1].style.width = cols[n].w + 'px'; tbl.style.minWidth = cols.reduce((s, x) => s + x.w, LEAD) + 'px'; };
    g.addEventListener('pointermove', move);
    g.addEventListener('lostpointercapture', () => { g.removeEventListener('pointermove', move); widths[cols[n].c.name] = cols[n].w; save('w', widths); }, { once: true });
  }

  // ---------- сортировка и столбцы ----------
  function setSort(c, add, desc) {
    if (c.kind === 'geo') return toast('По этому столбцу сортировать нельзя', true);
    const old = sort.find(s => s.col === c.name), next = desc != null ? { col: c.name, desc } : !old ? { col: c.name, desc: false } : old.desc ? null : { col: c.name, desc: true };
    sort = add ? (old ? sort.map(s => s === old ? next : s).filter(Boolean) : [...sort, next].filter(Boolean)) : next ? [next] : [];
    warn(); load({ page: true });
  }
  function warn() {
    if (fixed) return; const slow = sort.find(s => !lead.has(s.col)), on = slow && sort.indexOf(slow) === 0 && t.rows > 200000 && !filtered();
    note.classList.toggle('hidden', !on); if (on) note.textContent = `У столбца ${slow.col} нет индекса: сортировка ${dbEst(t.rows)} строк может занять время.`;
  }
  function headMenu(c, at) {
    fmMenu(c.name + ' · ' + c.type, [{ label: 'По возрастанию', run: () => setSort(c, false, false) }, { label: 'По убыванию', run: () => setSort(c, false, true) }, sort.length ? { label: 'Без сортировки', run: () => { sort = []; warn(); load({ page: true }); } } : null, '-',
      fixed ? null : { label: 'Добавить условие', icon: 'filter', run: () => editCond(null, c.name) }, { label: 'Копировать имя', icon: 'copy', run: () => dbCopy(c.name) }, { label: 'Скрыть столбец', icon: 'eye', disabled: cols.length < 2, run: () => { hidden.add(c.name); saveHidden(); } }], at);
  }
  const saveHidden = () => { save('hide', hidden.size ? [...hidden] : null); act = null; draw(); };
  function pickCols() {
    if (!page) return;
    const cs = page.columns.map(c => ({ c, k: check(c.name, !hidden.has(c.name)) })), all = h('button', { class: 'sm', onclick: () => cs.forEach(x => { x.k.input.checked = true; }) }, 'Показать все');
    modal('Столбцы', h('div', {}, h('div', { class: 'row gap-b' }, all, h('button', { class: 'sm', onclick: () => { widths = {}; save('w', null); draw(); toast('Ширина сброшена'); } }, 'Сбросить ширину')), h('div', { class: 'db-cols' }, cs.map(x => { x.k.el.append(h('span', { class: 'muted small' }, ' ' + x.c.type)); return x.k.el; }))),
      [{ label: 'Отмена' }, { label: 'Применить', primary: true, onclick: () => { const h2 = cs.filter(x => !x.k.get()).map(x => x.c.name); if (h2.length === cs.length) throw new Error('Оставьте хотя бы один столбец'); hidden = new Set(h2); saveHidden(); } }]);
  }

  // ---------- условия ----------
  const refilter = () => { drawBar(); warn(); total = null; load(); };
  const condText = c => [h('b', {}, c.col), ' ', c.op === 'between' ? `от ${c.val} до ${c.to}` : DB_SIGN[c.op] + (DB_NOVAL.includes(c.op) ? '' : ' ' + (c.op === 'in' ? c.in.join(', ') : c.val === '' ? '«»' : c.val))];
  function drawBar() {
    bar.replaceChildren(...filter.conds.flatMap((c, i) => [i ? h('button', { class: 'db-join', title: 'Сменить: И / ИЛИ', onclick: () => { filter.any = !filter.any; refilter(); } }, filter.any ? 'или' : 'и') : null,
      h('span', { class: 'db-cond' }, h('button', { class: 'ellipsis', title: 'Изменить условие', onclick: () => editCond(i) }, condText(c)), h('button', { 'aria-label': 'Убрать условие', title: 'Убрать условие', onclick: () => { filter.conds.splice(i, 1); refilter(); } }, '✕'))]).filter(Boolean),
      ...(filter.sql ? [filter.conds.length ? h('span', { class: 'muted small' }, 'и') : '', h('span', { class: 'db-cond' }, h('button', { class: 'ellipsis mono', title: 'Изменить условие', onclick: ownCond }, filter.sql), h('button', { 'aria-label': 'Убрать условие', title: 'Убрать условие', onclick: () => { filter.sql = ''; refilter(); } }, '✕'))] : []),
      h('button', { class: 'db-add', onclick: () => editCond(null) }, icon('filter', 15), filtered() ? 'Ещё условие' : 'Условие'),
      filter.sql ? '' : h('button', { class: 'db-add', title: 'Своё условие WHERE', onclick: ownCond }, 'SQL'),
      filter.conds.length > 1 ? h('button', { class: 'db-add', onclick: () => { filter.conds = []; filter.sql = ''; refilter(); } }, 'Сбросить') : '');
    requestAnimationFrame(fit);
  }
  function ownCond(given) {
    const x = h('textarea', { rows: 4, class: 'mono', spellcheck: 'false', autocapitalize: 'none', placeholder: eng === 'mysql' ? "total > 100 AND created >= NOW() - INTERVAL 7 DAY" : "total > 100 AND created >= now() - interval '7 days'" }); x.value = typeof given === 'string' ? given : filter.sql;
    const m = modal('Своё условие', h('div', {}, field('WHERE', x, 'Условие на SQL. Соединяется с остальными через И.')), [{ label: 'Отмена' }, { label: 'Показать', primary: true, onclick: () => { filter.sql = x.value.trim(); dbOwn.add(filter.sql); refilter(); } }]);
    if (typeof given === 'string') m.el.querySelector('.modal h2').after(h('p', { class: 'db-ewarn small' }, 'Условие пришло из ссылки. Проверьте его: это SQL, который выполнится с полными правами.'));
    x.addEventListener('keydown', e => { if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); m.el.querySelector('.foot .primary').click(); } });
  }
  function editCond(i, col) {
    const old = i == null ? null : filter.conds[i], cs = t.columns, sel = h('select', { 'aria-label': 'Столбец' }, cs.map(c => h('option', { value: c.name }, c.name + '  ·  ' + c.type)));
    sel.value = old ? old.col : col || (sort[0] && sort[0].col) || (cs.find(c => c.kind === 'text') || cs[0]).name;
    const op = h('select', { 'aria-label': 'Условие' }), vals = h('div', {}); let get = () => ({});
    const drawVal = o => {
      const c = cs.find(x => x.name === sel.value), k = op.value, hint = c.kind === 'date' && k !== 'starts' ? 'например 2026-12-26 или 2026-12-26 10:00' : c.kind === 'bin' ? 'шестнадцатерично' : k === 're' ? 'как в самой СУБД' : '';
      const one = (v, label) => { const x = c.kind === 'enum' && c.values ? h('select', {}, c.values.map(s => h('option', { value: s }, s))) : c.kind === 'bool' ? h('select', {}, [['t', 'true'], ['f', 'false']].map(([a, b]) => h('option', { value: a }, b))) : h('input', { autocapitalize: 'none', autocomplete: 'off', inputmode: dbNumeric(c) && !touch ? 'decimal' : null }); if (v != null && v !== '') x.value = v; return { x, el: field(label, x, hint) }; };
      if (DB_NOVAL.includes(k) || !k) { get = () => ({ val: '', to: '' }); return vals.replaceChildren(); }
      if (k === 'between') { const a = one(o && o.val, 'От'), b = one(o && o.to, 'До'); get = () => ({ val: a.x.value, to: b.x.value }); return vals.replaceChildren(a.el, b.el); }
      if (k === 'in') { const x = h('textarea', { rows: 4 }, (o && o.in || []).join('\n')); get = () => { const l = x.value.split('\n').map(s => s.trim()).filter(Boolean); if (!l.length) throw new Error('Введите хотя бы одно значение'); return { val: '', to: '', in: l }; }; return vals.replaceChildren(field('Значения, каждое с новой строки', x)); }
      const a = one(o && o.val, 'Значение'); get = () => ({ val: a.x.value, to: '' }); vals.replaceChildren(a.el);
    };
    const drawOp = o => { const c = cs.find(x => x.name === sel.value), ops = dbOpsFor(c); op.replaceChildren(...ops.map(k => h('option', { value: k }, DB_OPS[k]))); if (o && ops.includes(o.op)) op.value = o.op; drawVal(o); };
    sel.addEventListener('change', () => drawOp()); op.addEventListener('change', () => { let v = {}; try { v = get(); } catch (e) { /* пустой список */ } drawVal(v); });
    drawOp(old);
    const done = () => { if (!op.value) throw new Error('Для этого типа условий нет'); const c = { col: sel.value, op: op.value, ...get() }; if (old) filter.conds[i] = c; else filter.conds.push(c); refilter(); };
    const m = modal(old ? 'Изменить условие' : 'Новое условие', h('div', {}, field('Столбец', sel), field('Условие', op), vals), [{ label: 'Отмена' }, { label: 'Показать', primary: true, onclick: done }]);
    m.el.addEventListener('keydown', e => { if (e.key === 'Enter' && e.target.tagName === 'INPUT') { e.preventDefault(); m.el.querySelector('.foot .primary').click(); } });
    if (old || col) vals.querySelector('input, select, textarea')?.focus();
  }
  function addCond(c, v, not) {
    const x = v == null ? { op: not ? 'nnull' : 'null', val: '' } : { op: not ? 'ne' : 'eq', val: dbIsBin(v) ? dbHex(v.b64) : v };
    if (!not) filter.conds = filter.conds.filter(y => y.col !== c.name);
    filter.conds.push({ col: c.name, to: '', ...x }); refilter();
  }

  // ---------- ячейки ----------
  function cellMenu(r, n, at) {
    const { c, i } = cols[n], it = list[r], v = it.vals[i], f = fkOf[c.name], whole = dbWhole(v) && v !== undefined && !(v && v.fn) && c.kind !== 'geo', w = writable(it, c);
    setAct(r, n);
    fmMenu(c.name, [w ? { label: 'Изменить', icon: 'pencil', key: 'Enter', run: () => startEdit(r, n) } : null, w && c.null ? { label: 'Записать NULL', key: 'Del', disabled: v === null, run: () => setCell(it, c, { v: null }) } : null, w && c.kind === 'text' ? { label: 'Записать пустую строку', disabled: v === '', run: () => setCell(it, c, { v: '' }) } : null, w && it.set && c.name in it.set ? { label: 'Вернуть прежнее', run: () => setCell(it, c, undefined) } : null, w ? '-' : null,
      ...(fixed ? [] : [{ label: 'Показать такие же', icon: 'filter', disabled: !whole, run: () => addCond(c, v) }, { label: 'Исключить такие', disabled: !whole, run: () => addCond(c, v, true) }]), f && typeof v === 'string' ? { label: 'Открыть в ' + f.ref.name, icon: 'link', run: () => ctx.go(follow(f, v)) } : null, '-',
      { label: 'Копировать', icon: 'copy', key: 'Ctrl C', run: () => copyCell(r, n) }, { label: 'Открыть значение', disabled: v === undefined, run: () => dbValue(c, v, r) }, { label: 'Открыть строку', icon: 'open', run: () => openRow(r) },
      ...(canEdit ? ['-', fixed ? null : { label: 'Дублировать строку', run: () => duplicate(it) }, { label: it.del ? 'Не удалять строку' : 'Удалить строку', icon: 'trash', danger: !it.del, disabled: !it.ins && !it.key, run: () => delRows([it]) }] : [])], at);
  }
  const fullText = async (c, v, r) => { if (v && v.fn) return DB_FN[v.fn]; if (dbWhole(v) || !list[r].key) return dbText(v); const x = await api('GET', base + '/cell?' + dbQ({ ...ref, col: c.name, key: list[r].key, as: 'text' })); return x.text; };
  const copyCell = guard(async (r, n) => { const { c, i } = cols[n], v = list[r].vals[i]; await dbCopy(dbIsBin(v) ? dbText(v) : dbBool(c, await fullText(c, v, r))); });
  function setAct(r, n) {
    act = { r, c: n };
    tbody.querySelectorAll('td.cur').forEach(x => x.classList.remove('cur'));
    if (r * H < box.scrollTop) box.scrollTop = r * H; else if ((r + 2) * H + 4 > box.scrollTop + box.clientHeight) box.scrollTop = (r + 2) * H + 4 - box.clientHeight + 12;
    rows(false);
    const td = tbody.querySelector(`tr[data-row="${r}"] td[data-c="${n}"]`); if (!td) return;
    td.classList.add('cur');
    if (n) { const pin = LEAD + cols[0].w, a = td.offsetLeft, b = a + td.offsetWidth; if (a < box.scrollLeft + pin) box.scrollLeft = a - pin; else if (b > box.scrollLeft + box.clientWidth) box.scrollLeft = Math.min(a - pin, b - box.clientWidth); }
  }
  const at = e => { const td = e.target.closest('td[data-c]'), tr = td && td.closest('tr'); return td ? [+tr.dataset.row, +td.dataset.c] : null; };
  tbody.addEventListener('click', e => { const p = at(e); if (!p || e.target.closest('a, input, select')) return; if (editing) closeEdit(true); if (fmCompact()) return openRow(p[0]); setAct(...p); box.focus({ preventScroll: true }); });
  tbody.addEventListener('dblclick', e => { const p = at(e); if (p && !fmCompact() && !e.target.closest('input, select')) startEdit(...p); });
  tbody.addEventListener('contextmenu', e => { const p = at(e); if (p && !e.target.closest('a, input, select')) { e.preventDefault(); cellMenu(...p, { x: e.clientX, y: e.clientY }); } });
  function keys(e) {
    if (!page || editing) return;
    if ((e.ctrlKey || e.metaKey) && e.code === 'KeyZ' && pend.undo.length) { e.preventDefault(); return undo(); }
    if ((e.ctrlKey || e.metaKey) && e.code === 'KeyS' && changes().length) { e.preventDefault(); return apply(); }
    if (!list.length || e.altKey || (document.activeElement !== box && document.activeElement !== document.body)) return;
    const go = (dr, dc) => { e.preventDefault(); const a = act || { r: 0, c: 0 }; setAct(Math.max(0, Math.min(list.length - 1, act ? a.r + dr : 0)), Math.max(0, Math.min(cols.length - 1, act ? a.c + dc : 0))); };
    const mod = e.ctrlKey || e.metaKey, vis = Math.max(1, Math.floor(box.clientHeight / H) - 2);
    if (e.key === 'ArrowDown') go(mod ? 1e6 : 1, 0); else if (e.key === 'ArrowUp') go(mod ? -1e6 : -1, 0); else if (e.key === 'ArrowRight') go(0, mod ? 1e6 : 1); else if (e.key === 'ArrowLeft') go(0, mod ? -1e6 : -1);
    else if (e.key === 'PageDown') go(vis, 0); else if (e.key === 'PageUp') go(-vis, 0); else if (e.key === 'Home') go(mod ? -1e6 : 0, -1e6); else if (e.key === 'End') go(mod ? 1e6 : 0, 1e6);
    else if (act && (e.key === 'Enter' || e.key === 'F2')) { e.preventDefault(); if (e.shiftKey) openRow(act.r); else startEdit(act.r, act.c); }
    else if (act && e.key === 'Tab') { if (act.c + (e.shiftKey ? -1 : 1) in cols) go(0, e.shiftKey ? -1 : 1); }
    else if (act && (e.key === 'Delete' || e.key === 'Backspace')) { e.preventDefault(); const it = list[act.r], c = cols[act.c].c; if (picked.size) delRows([...picked].map(x => list[x])); else if (writable(it, c)) { if (c.null) setCell(it, c, { v: null }); else if (c.kind === 'text') setCell(it, c, { v: '' }); } }
    else if (act && e.key === ' ' && canEdit) { e.preventDefault(); pickRow(act.r, e); }
    else if (act && e.key.length === 1 && !mod && writable(list[act.r], cols[act.c].c)) { e.preventDefault(); startEdit(act.r, act.c, e.key); }
    else if (mod && e.code === 'KeyC' && !String(getSelection()) && (act || picked.size)) { e.preventDefault(); if (picked.size) copyRows(); else copyCell(act.r, act.c); }
    else if (act && (e.key === 'ContextMenu' || (e.shiftKey && e.key === 'F10'))) { e.preventDefault(); const b = tbody.querySelector('td.cur').getBoundingClientRect(); cellMenu(act.r, act.c, { x: b.left, y: b.bottom }); }
  }

  // ---------- значение и строка ----------
  async function dbValue(c, v, r) {
    const it = list[r], key = it.key, url = as => cellURL(r, c, as), info = h('span', { class: 'muted small' }, c.type), area = h('div', {}), seg = h('div', {});
    let text = v == null || dbIsBin(v) ? null : dbText(v);
    const plain = s => h('pre', { class: 'log tall db-value' }, s);
    const m = modal(c.name, h('div', {}, h('div', { class: 'row sp gap-b' }, info, h('div', { class: 'row' }, seg, key && v != null ? h('a', { class: 'btn sm', href: url('') }, 'Скачать') : null)), area), [writable(it, c) ? { label: 'Изменить', onclick: () => valueForm(it, c, text) } : null, { label: 'Копировать', onclick: async () => { await dbCopy(text == null ? dbText(v) : dbBool(c, text)); return false; } }, { label: 'Закрыть', primary: true }].filter(Boolean), true);
    if (v && v.fn) return area.replaceChildren(h('span', { class: 'db-fn' }, DB_FN[v.fn]));
    if (v == null) return area.replaceChildren(h('span', { class: 'db-null' }, 'NULL'));
    if (dbIsBin(v)) {
      info.textContent = c.type + ' · ' + fmtBytes(v.size) + (v.mime ? ' · ' + v.mime : '');
      if (v.mime && key) return area.replaceChildren(h('img', { class: 'db-pic', alt: c.name, src: url('image') }));
      return area.replaceChildren(plain(dbHex(v.b64).replace(/(.{2})/g, '$1 ').replace(/(.{48})/g, '$1\n') + (v.size > 64 ? '\n…' : '')), v.size > 64 ? h('p', { class: 'muted small' }, key ? 'Показаны первые 64 байта. Целиком — «Скачать».' : 'Показаны первые 64 байта.') : '');
    }
    const show = () => {
      const p = dbPretty(text); info.textContent = c.type + ' · ' + fmPlural(text.length, 'знак', 'знака', 'знаков');
      if (!p) return area.replaceChildren(text === '' ? h('span', { class: 'db-empty' }, 'пустая строка') : plain(dbBool(c, text)));
      const pick = k => { seg.replaceChildren(segmented([['p', p.kind], ['t', 'Как есть']], k, pick)); area.replaceChildren(plain(k === 'p' ? p.text : text)); }; pick('p');
    };
    show();
    if (dbWhole(v)) return;
    if (!key) return area.append(h('p', { class: 'muted small' }, 'Показано начало значения: целиком его здесь не прочитать.'));
    try { text = await fullText(c, v, r); if (m.el.isConnected) show(); } catch (e) { area.append(h('div', { class: 'err-box' }, e.message)); }
  }
  function openRow(r) {
    const head = h('div', { class: 'row sp gap-b' }), form = h('div', { class: 'db-form' });
    const m = modal('Строка', h('div', {}, head, form), [canEdit ? { label: 'Удалить', onclick: () => delRows([list[r]]) } : null, canEdit && !fixed ? { label: 'Дублировать', onclick: () => { duplicate(list[r]); } } : null, canEdit ? { label: 'Изменить', onclick: () => rowForm(list[r]) } : null, { label: 'Закрыть', primary: true }].filter(Boolean), true);
    m.el.classList.add('db-row');
    const step = d => { if (list[r + d]) { r += d; paint(); } };
    m.el.addEventListener('keydown', e => { if (e.altKey || e.target.closest('input')) return; if (e.key === 'ArrowLeft') step(-1); else if (e.key === 'ArrowRight') step(1); });
    const paint = () => {
      const it = list[r], row = it.vals, by = Object.fromEntries(page.columns.map((c, i) => [c.name, row[i]]));
      m.el.querySelector('h2').textContent = (t.name || 'Строка') + (t.key.length ? ' · ' + t.key.map(k => dbText(by[k])).join(', ') : '');
      head.replaceChildren(h('span', { class: 'muted small' }, it.ins ? 'Новая строка' : `Строка ${offset == null ? it.pi + 1 + ' на странице' : dbNum(offset + it.pi + 1)}`), h('div', { class: 'row' }, h('button', { class: 'sm', disabled: !r, onclick: () => step(-1) }, '‹ Предыдущая'), h('button', { class: 'sm', disabled: r >= list.length - 1, onclick: () => step(1) }, 'Следующая ›')));
      const refs = t.refs.filter(f => f.cols.every(k => dbWhole(by[k]) && (typeof by[k] === 'string' || dbIsBin(by[k]))));
      form.replaceChildren(...page.columns.map((c, i) => {
        const v = row[i], f = fkOf[c.name], l = f && labels[c.name] && labels[c.name][v];
        return h('div', { class: 'db-item' }, h('div', { class: 'db-item-n' }, t.key.includes(c.name) ? icon('key', 13) : null, h('b', { class: 'wrap' }, c.name), h('span', { class: 'muted small' }, c.type), c.comment ? h('div', { class: 'muted small wrap' }, c.comment) : null),
          h('div', { class: 'db-item-v wrap' }, cellView(c, v, r, !(v && v.fn) && dbText(v).length < 600), l ? h('span', { class: 'db-label' }, ' ' + l) : null, f && typeof v === 'string' ? h('a', { class: 'db-link small', href: '#' + follow(f, v) }, ' ' + f.ref.name + ' ↗') : null),
          h('button', { class: 'iconbtn', title: 'Действия', 'aria-label': 'Действия: ' + c.name, onclick: e => fmMenu(c.name, [{ label: 'Копировать', icon: 'copy', run: async () => dbCopy(dbIsBin(v) ? dbText(v) : dbBool(c, await fullText(c, v, r))) }, { label: 'Открыть значение', icon: 'open', run: () => dbValue(c, v, r) }, ...(fixed ? [] : [{ label: 'Показать такие же', icon: 'filter', disabled: !dbWhole(v) || c.kind === 'geo', run: () => { m.close(); addCond(c, v); } }, { label: 'Исключить такие', disabled: !dbWhole(v) || c.kind === 'geo', run: () => { m.close(); addCond(c, v, true); } }])], fmUnder(e.currentTarget)) }, icon('dots', 18)));
      }), refs.length ? h('div', { class: 'db-refs' }, h('div', { class: 'fm-nav-t' }, 'Связанные строки'), h('div', { class: 'db-chips' }, refs.map(f => h('a', { class: 'db-obj', href: '#' + dbHash(ctx.c, f.ref, '', { f: f.ref_cols.map((k, j) => [k, 'eq', dbIsBin(by[f.cols[j]]) ? dbHex(by[f.cols[j]].b64) : by[f.cols[j]]]) }) }, icon('table', 15), f.ref.name, h('span', { class: 'muted small' }, ' ' + f.ref_cols.join(', ')))))) : '');
    };
    paint();
  }

  // ---------- правка ----------
  const DESC = n => fmPlural(n, 'строка', 'строки', 'строк');
  const writable = (it, c) => canEdit && !c.generated && !it.del && !!(it.ins || it.key);
  const asCell = x => x === undefined ? undefined : x.fn ? { fn: x.fn } : x.b64 != null ? { b64: x.b64.slice(0, 88), size: Math.floor(x.b64.length * 3 / 4) - (x.b64.endsWith('==') ? 2 : x.b64.endsWith('=') ? 1 : 0) } : x.v;
  const asVal = v => dbIsBin(v) ? { b64: v.b64 } : { v };
  // Строки на экране: сначала новые, затем страница с наложенными правками.
  function relist() {
    list = pend.ins.map(ins => ({ ins, set: ins.set, vals: page.columns.map(c => asCell(ins.set[c.name])) }));
    page.rows.forEach((row, pi) => {
      const key = page.keys[pi], e = key && pend.rows[key];
      list.push({ pi, key, orig: row, set: e && e.set, del: !!e && e.op === 'delete', vals: e && e.set ? row.map((v, i) => page.columns[i].name in e.set ? asCell(e.set[page.columns[i].name]) : v) : row });
    });
  }
  const changes = () => [...Object.entries(pend.rows).map(([key, e]) => ({ op: e.op, key, set: e.op === 'delete' ? undefined : e.set, old: e.old })), ...pend.ins.map(x => ({ op: 'insert', set: x.set }))];
  const snap = () => { pend.undo.push(JSON.stringify([pend.rows, pend.ins])); if (pend.undo.length > 100) pend.undo.shift(); };
  const undo = () => { [pend.rows, pend.ins] = JSON.parse(pend.undo.pop()); changed(); };
  const changed = () => { bad = null; picked.clear(); stash(); relist(); if (act && act.r >= list.length) act = null; rows(); drawEdits(); };
  function stash() { if (changes().length) dbPending.set(id, pend); else dbPending.delete(id); }
  function put(it, c, val) {
    if (it.ins) { if (val === undefined) delete it.ins.set[c.name]; else it.ins.set[c.name] = val; return; }
    const o = it.orig[page.columns.findIndex(x => x.name === c.name)], e = pend.rows[it.key] || { op: 'update', set: {}, old: {} };
    const same = val === undefined || (!val.fn && val.b64 == null && (typeof o === 'string' || o === null) && val.v === o);
    if (same) { delete e.set[c.name]; delete e.old[c.name]; } else { e.set[c.name] = val; if (dbWhole(o)) e.old[c.name] = asVal(o); }
    if (Object.keys(e.set).length) pend.rows[it.key] = e; else delete pend.rows[it.key];
  }
  const setCell = (it, c, val) => { snap(); put(it, c, val); changed(); };
  function delRows(its) {
    snap();
    const back = its.every(it => it.del);
    for (const it of its) if (it.ins) pend.ins = pend.ins.filter(x => x !== it.ins); else if (back) delete pend.rows[it.key]; else if (it.key) pend.rows[it.key] = { op: 'delete', old: Object.fromEntries(page.columns.map((c, i) => [c, it.orig[i]]).filter(([c, v]) => !c.generated && (typeof v === 'string' || v === null)).map(([c, v]) => [c.name, { v }])) };
    changed();
  }
  let from = 0;
  function pickRow(r, e) {
    const on = !picked.has(r);
    if (e.shiftKey) for (let i = Math.min(from, r); i <= Math.max(from, r); i++) picked[on ? 'add' : 'delete'](i); else picked[on ? 'add' : 'delete'](r);
    from = r; rows(); drawEdits();
  }
  const copyRows = guard(async all => { const its = all === true ? list : [...picked].sort((a, b) => a - b).map(r => list[r]), q = s => /[\t\n"]/.test(s) ? '"' + s.replace(/"/g, '""') + '"' : s; await dbCopy([cols.map(x => x.c.name), ...its.map(it => cols.map(x => { const v = it.vals[x.i]; return v === null ? 'NULL' : v === undefined ? '' : v.fn ? DB_FN[v.fn] : q(dbText(v)); }))].map(l => l.join('\t')).join('\n')); });

  function drawEdits() {
    const cs = changes(), n = k => cs.filter(c => c.op === k).length, parts = [[n('update'), 'изменено'], [n('insert'), 'добавлено'], [n('delete'), 'удалено']].filter(x => x[0]).map(([k, l]) => l + ' ' + k).join(', ');
    ebar.classList.toggle('hidden', !cs.length && !picked.size);
    const tx = eng === 'mysql' && /^(MyISAM|MEMORY|CSV|ARCHIVE|MRG_MYISAM|Aria)$/i.test(t.engine), warnText = cs.length && tx ? `Таблица ${t.engine} не умеет откатывать: при ошибке часть правок останется.` : cs.length && !t.key.length ? 'У таблицы нет ключа: строка ищется по всем значениям. Надёжнее добавить первичный ключ.' : '';
    ebar.replaceChildren(...[picked.size ? h('div', { class: 'row sp' }, h('span', {}, 'Выбрано: ' + picked.size), h('div', { class: 'row' }, h('button', { class: 'sm', onclick: copyRows }, 'Копировать'), fixed ? null : h('button', { class: 'sm', onclick: exportDialog }, 'Выгрузить'), h('button', { class: 'sm danger', onclick: () => delRows([...picked].map(r => list[r])) }, 'Удалить'))) : null,
      cs.length ? h('div', { class: 'row sp' }, h('span', {}, h('b', {}, 'Не применено: '), parts), h('div', { class: 'row' }, h('button', { class: 'sm', onclick: guard(showSQL) }, 'SQL'), h('button', { class: 'sm', title: 'Ctrl+Z', disabled: !pend.undo.length, onclick: undo }, 'Шаг назад'), h('button', { class: 'sm', onclick: () => { snap(); pend.rows = {}; pend.ins = []; changed(); } }, 'Отменить всё'), h('button', { class: 'sm primary', title: 'Ctrl+S', onclick: guard(apply) }, 'Применить'))) : null,
      warnText ? h('div', { class: 'small db-ewarn' }, warnText) : null].filter(Boolean));
    requestAnimationFrame(fit);
  }
  async function showSQL() { const r = await api('POST', base + '/changes', { ...ref, changes: changes(), plan: true }); modal('Будет выполнено', dbCode(r.sql.map(x => x + ';').join('\n')), null, true); }
  let applying = false;
  async function apply() {
    if (applying) return;
    const cs = changes(), src = [...Object.keys(pend.rows), ...pend.ins]; applying = true; bad = null;
    try {
      await api('POST', base + '/changes', { ...ref, changes: cs });
      pend.rows = {}; pend.ins = []; pend.undo = []; stash(); toast('Применено'); await load({ keep: true });
    } catch (e) {
      const d = e.data || {};
      if (d.index == null) throw e;
      bad = src[d.index]; rows(); const at = list.findIndex(it => (it.ins || it.key) === bad); if (at >= 0) setAct(at, act ? act.c : 0);
      if (d.conflict) conflict(cs[d.index], d); else modal('Ничего не применено', h('div', {}, h('div', { class: 'err-box' }, d.error), h('p', { class: 'muted small' }, at >= 0 ? 'Строка с ошибкой выделена красным. Правки сохранены: исправьте и примените снова.' : 'Строка с ошибкой на другой странице. Правки сохранены.')));
    } finally { applying = false; }
  }
  // Кто-то изменил строку раньше: показываем обе версии.
  function conflict(c, d) {
    const drop = () => { snap(); delete pend.rows[c.key]; changed(); load({ keep: true }); }, val = v => v === undefined ? '' : cellText(v);
    if (!d.row) return modal('Строки больше нет', h('p', {}, 'Её удалили, пока вы правили. Ничего не применено.'), [{ label: 'Убрать мою правку', primary: true, onclick: drop }]);
    const now = Object.fromEntries(d.columns.map((x, i) => [x.name, d.row[i]])), names = c.op === 'delete' ? Object.keys(c.old).filter(k => cellText(now[k]) !== cellText(asCell(c.old[k]))) : Object.keys(c.set);
    modal('Строку изменил кто-то другой', h('div', {}, h('p', { class: 'muted' }, 'Ничего не применено. Выберите, какая версия останется.'), dbCards(['Столбец', 'Было', 'Сейчас в базе', c.op === 'delete' ? '' : 'Ваше'], names.map(k => h('tr', {}, h('td', {}, h('b', {}, k)), h('td', { class: 'wrap' }, val(asCell(c.old[k]))), h('td', { class: 'wrap' }, val(now[k])), h('td', { class: 'wrap' }, c.set ? val(asCell(c.set[k])) : '')))) ),
      [{ label: 'Оставить чужую', onclick: drop }, { label: c.op === 'delete' ? 'Всё равно удалить' : 'Записать мою', primary: true, onclick: () => { const e = pend.rows[c.key]; e.old = {}; if (e.set) for (const k of Object.keys(e.set)) if (dbWhole(now[k])) e.old[k] = asVal(now[k]); guard(apply)(); } }], true);
  }
  const cellText = v => v === null ? 'NULL' : v === undefined ? '' : v.fn ? DB_FN[v.fn] : dbText(v).slice(0, 300);

  // ---------- правка в ячейке ----------
  function startEdit(r, n, typed) {
    const it = list[r], { c, i } = cols[n], v = it.vals[i];
    if (!writable(it, c)) return v === undefined ? undefined : dbValue(c, v, r);
    const s = typeof v === 'string' ? v : null, simple = c.kind !== 'bin' && c.kind !== 'set' && (v == null || (s != null && s.length <= 200 && !/\n/.test(s) && !dbPretty(s)));
    if (!simple) return v && !v.fn ? dbValue(c, v, r) : valueForm(it, c);
    closeEdit(true); setAct(r, n);
    const td = tbody.querySelector(`tr[data-row="${r}"] td[data-c="${n}"]`); if (!td) return;
    const opts = c.kind === 'bool' ? [['t', 'true'], ['f', 'false']] : c.kind === 'enum' && c.values ? c.values.map(x => [x, x || 'пусто']) : null;
    const x = opts ? h('select', { class: 'db-in' }, c.null || s == null ? h('option', { value: '\0' }, 'NULL') : null, opts.map(([a, b]) => h('option', { value: a }, b))) : h('input', { class: 'db-in' + (dbNumeric(c) ? ' num' : ''), autocomplete: 'off', autocapitalize: 'none', spellcheck: 'false', placeholder: v === null ? 'NULL' : '', inputmode: dbNumeric(c) ? 'decimal' : null });
    x.value = opts ? (s == null ? '\0' : s) : typed != null ? typed : s || '';
    if (fkOf[c.name]) suggest(x, fkOf[c.name]);
    editing = { r, n, x, commit: () => { const val = x.value === '\0' ? null : x.value; if (val === (s == null ? (opts ? null : '') : s)) return; snap(); put(it, c, { v: val }); return true; } };
    td.replaceChildren(x); td.classList.add('editing'); x.focus(); if (x.select && typed == null) x.select();
    const move = (dr, dc) => { closeEdit(true); box.focus({ preventScroll: true }); const nr = Math.max(0, Math.min(list.length - 1, r + dr)), nc = Math.max(0, Math.min(cols.length - 1, n + dc)); setAct(nr, nc); };
    x.addEventListener('keydown', e => {
      if (e.isComposing) return;
      if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); closeEdit(); box.focus({ preventScroll: true }); } else if (e.key === 'Enter') { e.preventDefault(); move(e.shiftKey ? -1 : 1, 0); } else if (e.key === 'Tab') { e.preventDefault(); move(0, e.shiftKey ? -1 : 1); }
      else if ((e.ctrlKey || e.metaKey) && e.code === 'KeyS') { e.preventDefault(); closeEdit(true); guard(apply)(); }
    });
    x.addEventListener('blur', () => setTimeout(() => { if (editing && editing.x === x && document.activeElement !== x) closeEdit(true); }));
  }
  function closeEdit(save) { const e = editing; if (!e) return; editing = null; if (save && e.commit()) changed(); else rows(); }
  // Подсказки для внешнего ключа: по имени клиента находится его номер
  function suggest(x, f) {
    const dl = h('datalist', { id: 'dl' + Math.random().toString(36).slice(2) }); x.setAttribute('list', dl.id); document.body.append(dl);
    let tm = 0; const ask = async () => { if (!x.isConnected) return dl.remove(); try { dl.replaceChildren(...(await api('GET', base + '/lookup?' + dbQ({ ...f.ref, col: f.ref_cols[0], q: x.value }))).map(([v, l]) => h('option', { value: v }, l ? v + ' · ' + l : v))); } catch (e) { /* подсказки необязательны */ } };
    x.addEventListener('input', () => { clearTimeout(tm); tm = setTimeout(ask, 200); }); x.addEventListener('focus', ask, { once: true });
    new MutationObserver((_, o) => { if (!x.isConnected) { dl.remove(); o.disconnect(); } }).observe(document.body, { childList: true, subtree: true });
  }
  // Вставка из Excel и других таблиц
  function pasted(e) {
    if (!canEdit || !act || editing || document.querySelector('.overlay') || (document.activeElement !== box && document.activeElement !== document.body)) return;
    const text = e.clipboardData.getData('text/plain'); if (!text) return;
    e.preventDefault();
    const grid = dbTSV(text), its = []; if (grid.length > 5000) return toast('За один раз вставляется до 5000 строк', true);
    snap(); let skipped = 0;
    grid.forEach((line, k) => {
      let it = list[act.r + k]; if (!it && fixed) return; if (!it) { const ins = { set: {} }; pend.ins.push(ins); it = { ins }; }
      line.forEach((s, j) => { const x = cols[act.c + j]; if (!x) return; if (!writable(it, x.c) || x.c.kind === 'bin') { skipped++; return; } put(it, x.c, { v: s === 'NULL' && x.c.null ? null : s }); });
      its.push(it);
    });
    changed(); toast('Вставлено: ' + DESC(grid.length) + (skipped ? `, пропущено ячеек: ${skipped}` : ''));
  }

  // ---------- форма ----------
  // Поле одного столбца. get(): undefined — оставить как есть (в новой строке — по умолчанию).
  function input(c, v, it) {
    const modes = [['v', 'Значение']], isNew = !!(it && it.ins) || !it, long = v && typeof v === 'object' && !v.fn && !dbWhole(v);
    if (c.null) modes.push(['null', 'NULL']);
    if (isNew || c.default != null) modes.push(['default', c.auto ? 'Авто' : 'По умолчанию']);
    if (c.kind === 'date') modes.push(['now', 'NOW()'], ['today', 'Сегодня']);
    if ((c.kind === 'text' || c.kind === 'other') && c.kind !== 'bin') modes.push(['uuid', 'UUID']); if (c.kind === 'text') modes.push(['md5', 'MD5 от'], ['sha256', 'SHA-256 от']);
    if (long || (c.kind === 'bin' && v)) modes.unshift(['keep', 'Оставить']);
    const start = v === undefined ? 'default' : v === null ? 'null' : v.fn || (modes[0][0] === 'keep' ? 'keep' : 'v'), s = typeof v === 'string' ? v : '';
    let x, val, file = null;
    if (c.kind === 'bool' || (c.kind === 'enum' && c.values)) { x = h('select', {}, (c.kind === 'bool' ? [['t', 'true'], ['f', 'false']] : c.values.map(k => [k, k || 'пусто'])).map(([a, b]) => h('option', { value: a }, b))); if (s) x.value = s; val = () => ({ v: x.value }); }
    else if (c.kind === 'set' && c.values) { const on = new Set(s.split(',')), cs = c.values.map(k => check(k, on.has(k))); x = h('div', { class: 'db-set' }, cs.map(k => k.el)); val = () => ({ v: c.values.filter((_, i) => cs[i].get()).join(',') }); }
    else if (c.kind === 'bin') { x = h('input', { type: 'file', onchange: () => { file = x.files[0]; } }); val = async () => { if (!file) { if (start === 'v' && v) return undefined; throw new Error(c.name + ': выберите файл'); } if (file.size > 32 << 20) throw new Error(c.name + ': файл больше 32 МБ'); return { b64: await dbFile64(file) }; }; }
    else {
      const area = c.kind === 'json' || c.kind === 'geo' || (c.kind === 'text' && (long || s.length > 80 || /\n/.test(s) || /text|clob/.test(c.type)));
      x = area ? h('textarea', { rows: Math.min(14, Math.max(3, s.split('\n').length + 1)), spellcheck: 'false' }) : h('input', { autocomplete: 'off', autocapitalize: 'none', inputmode: dbNumeric(c) ? 'decimal' : null, placeholder: c.kind === 'date' ? ({ date: '2026-12-26', time: '10:00:00' }[c.type] || '2026-12-26 10:00:00') : '' });
      x.value = c.kind === 'json' && s ? (dbPretty(s) || { text: s }).text : s; const shown = x.value;
      val = () => { if (x.value === shown && start === 'v') return undefined; if (c.kind === 'json' && x.value.trim()) try { JSON.parse(x.value); } catch (e) { throw new Error(`${c.name}: это не JSON (${e.message})`); } return { v: x.value }; };
      if (it !== undefined && fkOf[c.name]) suggest(x, fkOf[c.name]);
    }
    const mode = h('select', { class: 'db-mode', 'aria-label': 'Что записать: ' + c.name }, modes.map(([k, l]) => h('option', { value: k }, l)));
    mode.value = modes.some(m => m[0] === start) ? start : 'v';
    const sync = () => { const idle = mode.value === 'default' && isNew; x.classList.toggle('hidden', !idle && !['v', 'md5', 'sha256'].includes(mode.value)); x.classList.toggle('dim', idle); }; sync();
    mode.addEventListener('change', guard(async () => { if (mode.value === 'v' && long && !dbIsBin(v) && !x.value) { x.value = await fullText(c, v, list.indexOf(it)); } sync(); if (!x.classList.contains('hidden') && x.focus) x.focus(); }));
    x.addEventListener('input', () => { if (mode.value !== 'md5' && mode.value !== 'sha256') { mode.value = 'v'; sync(); } });
    return {
      el: h('div', { class: 'db-field' }, x, modes.length > 1 ? mode : null), c, focus: () => { if (x.classList.contains('hidden')) { mode.value = 'v'; sync(); } if (x.focus) x.focus(); }, load: () => { mode.value = 'v'; mode.dispatchEvent(new Event('change')); },
      async get() { const m = mode.value; if (m === 'keep' || (m === start && m !== 'v' && !['md5', 'sha256'].includes(m))) return undefined; if (m === 'null') return { v: null }; if (m === 'default' && isNew) return null; if (m === 'v') return val(); return ['md5', 'sha256'].includes(m) ? { fn: m, v: x.value } : { fn: m }; },
    };
  }
  function valueForm(it, c) {
    const i = page.columns.findIndex(x => x.name === c.name), v = it.vals[i], f = input(c, v, it);
    modal('Изменить ' + c.name, h('div', {}, h('p', { class: 'muted small' }, c.type), f.el), [{ label: 'Отмена' }, { label: 'Готово', primary: true, onclick: async () => { const x = await f.get(); if (x !== undefined) setCell(it, c, x || undefined); } }], true);
    if (v && typeof v === 'object' && !dbIsBin(v) && !v.fn) f.load(); else f.focus();
  }
  function rowForm(it, seed) {
    const cs = page ? page.columns : t.columns, vals = it ? it.vals : cs.map(c => seed && seed[c.name] ? asCell(seed[c.name]) : undefined), stub = it || null;
    const fs = cs.filter(c => !c.generated).map(c => { const f = input(c, vals[cs.indexOf(c)], stub); return { ...f, seed: seed && seed[c.name] }; });
    const body = h('div', { class: 'db-form' }, fs.map(f => h('div', { class: 'db-item edit' }, h('div', { class: 'db-item-n' }, t.key.includes(f.c.name) ? icon('key', 13) : null, h('b', { class: 'wrap' }, f.c.name), h('span', { class: 'muted small' }, f.c.type + (f.c.null ? '' : ' · обязательно')), f.c.comment ? h('div', { class: 'muted small wrap' }, f.c.comment) : null, f.c.default != null && !f.c.auto ? h('div', { class: 'muted small wrap' }, 'по умолчанию: ' + f.c.default) : null), f.el)));
    const save = async () => {
      const got = []; for (const f of fs) { let x = await f.get(); if (x === undefined && f.seed) x = f.seed; if (x !== undefined) got.push([f.c, x || undefined]); }
      if (it && !got.length) return;
      snap();
      if (it) for (const [c, x] of got) put(it, c, x); else pend.ins.push({ set: Object.fromEntries(got.filter(g => g[1]).map(([c, x]) => [c.name, x])) });
      changed(); if (!it) box.scrollTop = 0;
    };
    const m = modal(it ? 'Изменить строку' : 'Новая строка', body, [{ label: 'Отмена', sticky: true }, it ? null : { label: 'Готово и ещё', onclick: async () => { await save(); setTimeout(() => rowForm(null)); } }, { label: 'Готово', primary: true, onclick: save }].filter(Boolean), true);
    m.el.classList.add('db-row');
    m.el.addEventListener('keydown', e => { if (e.key === 'Enter' && ((e.ctrlKey || e.metaKey) || e.target.tagName === 'INPUT')) { e.preventDefault(); m.el.querySelector('.foot .primary').click(); } });
  }
  const duplicate = guard(async it => {
    const seed = {}, r = list.indexOf(it);
    for (const [i, c] of page.columns.entries()) {
      const v = it.vals[i]; if (v === undefined || c.auto || c.generated) continue;
      if (it.set && c.name in it.set) seed[c.name] = it.set[c.name];
      else if (dbWhole(v)) seed[c.name] = asVal(v);
      else if (dbIsBin(v)) seed[c.name] = { b64: await dbFile64(await (await fetch(cellURL(r, c, ''))).blob()) }; else seed[c.name] = { v: await fullText(c, v, r) };
    }
    rowForm(null, seed);
  });

  // ---------- действие по условиям ----------
  function massDialog() {
    let action = 'set', plan = null; const cs = t.columns.filter(c => !c.generated), box2 = h('div', {}), out = h('div', {}), sel = h('select', {}), a = h('input', { autocapitalize: 'none' }), b = h('input', { autocapitalize: 'none' }); let f = null;
    const reset = () => { plan = null; out.replaceChildren(); go.textContent = 'Посмотреть план'; go.classList.remove('danger'); };
    const field2 = () => { f = input(cs.find(c => c.name === sel.value), '', undefined); return field('Новое значение', f.el); };
    const paint = () => {
      const l = action === 'replace' ? cs.filter(c => c.kind === 'text') : cs; const was = sel.value; sel.replaceChildren(...l.map(c => h('option', { value: c.name }, c.name + '  ·  ' + c.type))); if (l.some(c => c.name === was)) sel.value = was;
      box2.replaceChildren(...[segmented([['set', 'Записать значение'], ['replace', 'Заменить текст'], ['delete', 'Удалить']], action, k => { action = k; paint(); reset(); }), h('p', { class: 'small' + (filtered() ? ' muted' : ' db-ewarn') }, filtered() ? 'Строки, подходящие под условия над таблицей.' : 'Условий нет: действие затронет все строки таблицы.'),
        action === 'delete' ? null : field('Столбец', sel), action === 'set' && l.length ? field2() : null, action === 'replace' ? h('div', {}, field('Найти (с учётом регистра)', a), field('Заменить на', b), h('p', { class: 'muted small' }, 'Осторожно с настройками WordPress: в них записана длина строк, и замена адреса другой длины их испортит.')) : null].filter(Boolean));
    };
    sel.addEventListener('change', () => { if (action === 'set') paint(); reset(); });
    const body = h('div', {}, box2, out), send = async o => api('POST', base + '/mass', { ...ref, action, filter, col: action === 'delete' ? '' : sel.value, val: action === 'set' ? (await f.get()) || { v: '' } : undefined, find: a.value, replace: b.value, ...o });
    const m = modal('Все подходящие строки', body, [{ label: 'Отмена' }, { label: 'Посмотреть план', primary: true, onclick: async () => {
      if (!plan) { const r = await send({ plan: true }); if (!r.count) { out.replaceChildren(h('p', {}, 'Подходящих строк нет.')); return false; } plan = r; out.replaceChildren(dbCode(r.sql + ';')); setTimeout(() => { go.textContent = (action === 'delete' ? 'Удалить ' : 'Изменить ') + dbNum(r.count) + ' ' + fmPlural(r.count, 'строку', 'строки', 'строк').split(' ')[1]; go.classList.toggle('danger', action === 'delete'); }); return false; }
      try { await send({ want: plan.count }); } catch (e) { setTimeout(reset); throw e; }
      toast('Готово: ' + DESC(plan.count)); load(); } }], true);
    const go = m.el.querySelector('.foot .primary'); body.addEventListener('input', reset); paint();
  }

  // ---------- страницы ----------
  function drawFoot() {
    if (fixed) return foot.replaceChildren(h('span', { class: 'muted small' }, fixed.note));
    const n = page.rows.length, first = offset === 0, exact = total && total.exact, prev = !first && n > 0, next = page.more || (offset == null && total && !exact && false);
    const goNext = () => load({ page: true, ...(page.end ? { after: page.end, step: n } : { offset: (offset || 0) + n }) }), goPrev = () => load({ page: true, ...(page.first && (offset == null || offset > size) ? { before: page.first } : { offset: Math.max(0, (offset || 0) - size) }) });
    const range = !n ? '0 строк' : offset == null ? 'последние строки' : `${dbNum(offset + 1)}–${dbNum(offset + n)}`;
    const sum = !total ? '' : total.wait ? ' из …' : exact ? ' из ' + dbNum(total.n) : total.n >= 0 ? ' из ' + dbEst(total.n) : ' из многих';
    const canCount = total && !exact && !total.wait, last = page.sort.length > 0;
    const sel = h('select', { class: 'db-size', 'aria-label': 'Строк на странице', title: 'Строк на странице', onchange: e => { size = +e.target.value; dbPrefs.set({ size }); load(); } }, [25, 50, 100, 250, 500].map(x => h('option', { value: x, selected: x === size }, x)));
    const btn = (l, label, on, run) => h('button', { class: 'iconbtn', title: label, 'aria-label': label, disabled: !on, onclick: run }, l);
    foot.replaceChildren(h('div', { class: 'row' }, h('button', { class: 'db-range', title: 'Перейти к строке', onclick: jump }, range), sum ? h('button', { class: 'db-range muted', disabled: !canCount, title: canCount ? 'Посчитать точно' : '', onclick: () => count(true) }, sum) : null, h('span', { class: 'muted small db-ms' }, page.ms + ' мс')),
      h('div', { class: 'row' }, btn('«', 'Первая страница', prev, () => load({ page: true })), btn('‹', 'Назад', prev, goPrev), btn('›', 'Дальше', next, goNext), btn('»', 'Последняя страница', next && last, () => load({ page: true, last: true })), sel));
  }
  function jump() {
    const x = h('input', { type: 'number', min: 1, value: (offset || 0) + 1 });
    modal('Перейти к строке', h('div', {}, field('Номер строки', x, t.rows > 1e6 ? 'Далёкая строка большой таблицы открывается медленно. Быстрее найти её условием.' : '')), [{ label: 'Отмена' }, { label: 'Перейти', primary: true, onclick: () => { const n = Math.floor(+x.value); if (!(n >= 1)) throw new Error('Введите номер от 1'); load({ page: true, offset: n - 1 }); } }]);
  }
  function fit() {
    if (!el.isConnected) return;
    const nav = document.querySelector('.bottomnav'), below = foot.offsetHeight + (nav && nav.offsetHeight ? nav.offsetHeight + 12 : 18);
    box.style.maxHeight = Math.max(240, innerHeight - (box.getBoundingClientRect().top + scrollY) - below) + 'px'; rows(false);
  }
  document.addEventListener('paste', pasted);
  const given = filter.sql && !dbOwn.has(filter.sql) ? filter.sql : ''; if (given) filter.sql = '';
  drawBar(); warn();
  return { el, keys, fit, start: () => { load(); if (given) ownCond(given); }, leave: () => { gone = true; stash(); document.removeEventListener('paste', pasted); if (ctl) ctl.abort(); if (countCtl) countCtl.abort(); clearTimeout(timer); ctl = countCtl = null; } };
}
