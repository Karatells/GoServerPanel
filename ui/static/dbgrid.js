'use strict';
// Таблица данных: страницы, сортировка, условия, просмотр строк и значений. Рисуются только видимые строки.

const DB_OPS = {
  eq: 'равно', ne: 'не равно', gt: 'больше', ge: 'не меньше', lt: 'меньше', le: 'не больше', between: 'между', in: 'одно из',
  contains: 'содержит', ncontains: 'не содержит', starts: 'начинается с', ends: 'заканчивается на', re: 'регулярное выражение',
  empty: 'пустая строка', nempty: 'не пустая строка', null: 'NULL', nnull: 'не NULL',
};
const DB_SIGN = { eq: '=', ne: '≠', gt: '>', ge: '≥', lt: '<', le: '≤', contains: 'содержит', ncontains: 'не содержит', starts: 'начинается с', ends: 'заканчивается на', re: '~', empty: 'пусто', nempty: 'не пусто', null: 'NULL', nnull: 'не NULL', in: 'из' };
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

function dbGrid(ctx, cur, t, top) {
  const eng = ctx.eng, base = `/dbx/${eng}`, id = [eng, t.db, t.schema || '', t.name].join('/'), touch = matchMedia('(pointer: coarse)').matches, H = touch ? 42 : 34;
  const q0 = cur.query || {}, names = new Set(t.columns.map(c => c.name)), pref = dbPrefs.get();
  let filter = { any: !!q0.any, conds: (Array.isArray(q0.f) ? q0.f : []).filter(c => Array.isArray(c) && names.has(c[0]) && DB_OPS[c[1]]).map(c => ({ col: c[0], op: c[1], val: c[2] || '', to: c[3] || '', in: c[4] || undefined })) };
  let sort = (Array.isArray(q0.s) ? q0.s : []).filter(s => Array.isArray(s) && names.has(s[0])).map(s => ({ col: s[0], desc: !!s[1] }));
  let size = [25, 50, 100, 250, 500].includes(pref.size) ? pref.size : 50, offset = 0, page = null, total = null, ctl = null, countCtl = null, act = null, timer = 0, gone = false;
  let hidden = new Set((pref.hide || {})[id] || []), widths = { ...((pref.w || {})[id] || {}) };
  const labels = {}, ref = { db: t.db, schema: t.schema, name: t.name }, fkOf = {};
  for (const f of t.fks) if (f.cols.length === 1) fkOf[f.cols[0]] = f;
  const lead = new Set(t.indexes.filter(x => x.cols.length && !x.cols[0].expr).map(x => x.cols[0].name));

  const bar = h('div', { class: 'db-conds' }), note = h('div', { class: 'db-warn hidden' }), foot = h('div', { class: 'db-foot' }), thead = h('thead'), tbody = h('tbody'), cg = h('colgroup');
  const tbl = h('table', { class: 'db-grid', role: 'grid' }, cg, thead, tbody), box = h('div', { class: 'db-scroll', tabindex: 0, 'aria-label': 'Данные таблицы' }, tbl), busy = h('div', { class: 'db-busy hidden' });
  const ib = (name, label, run) => h('button', { class: 'iconbtn', title: label, 'aria-label': label, onclick: run }, icon(name, 18));
  const tools = h('div', { class: 'db-tools' }, bar, h('div', { class: 'row' }, ib('columns', 'Столбцы', pickCols), ib('refresh', 'Обновить', () => load({ keep: true }))));
  const card = h('div', { class: 'card db-card' }, tools, note, h('div', { class: 'db-area' }, box, busy), foot);
  const el = h('div', {}, top, card);

  const shown = () => page.columns.filter(c => !hidden.has(c.name));
  const save = (key, v) => { const all = { ...(dbPrefs.get()[key] || {}) }; delete all[id]; if (v) all[id] = v; const ks = Object.keys(all); for (const k of ks.slice(0, Math.max(0, ks.length - 150))) delete all[k]; dbPrefs.set({ [key]: all }); };
  const address = () => dbHash(eng, cur, '', filter.conds.length || sort.length ? { f: filter.conds.map(c => [c.col, c.op, c.val, c.to, c.in]), any: filter.any || undefined, s: sort.map(s => [s.col, s.desc ? 1 : 0]) } : null);

  // ---------- загрузка ----------
  async function load(o = {}) {
    if (gone) return; // старая таблица видна, пока открывается новая
    if (ctl) ctl.abort();
    const my = ctl = new AbortController(), req = { ...ref, filter, sort, limit: size };
    if (o.last) req.last = true; else if (o.after) req.after = o.after; else if (o.before) req.before = o.before; else req.offset = o.keep ? offset || 0 : o.offset || 0;
    clearTimeout(timer);
    timer = setTimeout(() => { busy.replaceChildren(h('span', {}, 'Выполняется запрос…'), h('button', { class: 'sm', onclick: () => my.abort() }, 'Остановить')); busy.classList.remove('hidden'); }, 400);
    try {
      const p = await api('POST', base + '/rows', req, my.signal);
      if (my !== ctl) return;
      page = p; err.remove();
      if (o.last) offset = total && total.exact ? Math.max(0, total.n - p.rows.length) : null;
      else if (o.after) offset = offset == null ? null : offset + (o.step || size);
      else if (o.before) offset = offset == null ? null : Math.max(0, offset - size);
      else offset = req.offset;
      if (!o.keep) { box.scrollTop = 0; act = null; }
      history.replaceState(null, '', '#' + address());
      draw(); drawFoot(); fetchLabels();
      if (!o.page) count();
    } catch (e) {
      if (my !== ctl) return;
      err.textContent = my.signal.aborted ? 'Запрос остановлен' : e.message; if (!err.isConnected) card.insertBefore(err, card.children[1]);
    } finally { if (my === ctl) { clearTimeout(timer); busy.classList.add('hidden'); fit(); } }
  }
  const err = h('div', { class: 'err-box db-err' });
  // Точное число строк: сразу известно на последней странице, иначе считаем до 2 секунд. Большую таблицу без спроса не считаем.
  async function count(full) {
    if (gone) return;
    if (countCtl) countCtl.abort();
    if (!full && !page.more && offset != null) { total = { n: offset + page.rows.length, exact: true }; return drawFoot(); }
    const est = filter.conds.length ? -1 : t.rows;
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
  const cellURL = (row, c, as) => '/api' + base + '/cell?' + dbQ({ ...ref, col: c.name, key: page.keys[row], as });
  function cellView(c, v, row, big) {
    if (v == null) return h('span', { class: 'db-null' }, 'NULL');
    if (dbIsBin(v)) {
      if (v.mime && page.keys[row] && v.size < 4 << 20) return h('img', { class: 'db-img', loading: 'lazy', alt: v.mime, src: cellURL(row, c, 'image') });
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
    cg.replaceChildren(h('col', { style: 'width:36px' }), ...cols.map(x => h('col', { style: `width:${x.w}px` })), h('col'));
    tbl.style.minWidth = cols.reduce((s, x) => s + x.w, 36) + 'px';
    const mark = c => { const i = sort.findIndex(s => s.col === c.name); return i < 0 ? null : h('span', { class: 'db-dir' }, (sort[i].desc ? '▼' : '▲') + (sort.length > 1 ? i + 1 : '')); };
    thead.replaceChildren(h('tr', {}, h('th', { class: 'db-open' }), cols.map(({ c }, n) => h('th', { class: (dbNumeric(c) ? 'num' : '') + (n ? '' : ' pin'), 'data-col': c.name, 'aria-sort': sort[0] && sort[0].col === c.name ? (sort[0].desc ? 'descending' : 'ascending') : null, title: c.name + ' · ' + c.type + (c.comment ? '\n' + c.comment : '') },
      h('button', { class: 'fm-sort', onclick: e => setSort(c, e.shiftKey), oncontextmenu: e => { e.preventDefault(); headMenu(c, { x: e.clientX, y: e.clientY }); } }, t.key.includes(c.name) ? icon('key', 13) : null, h('span', { class: 'ellipsis' }, c.name), mark(c)),
      h('span', { class: 'db-grip', onpointerdown: e => resize(e, n) }))), h('th', { class: 'db-rest' })));
    rows();
  }
  // Высота строки одна, поэтому место невидимых строк заменяют две распорки.
  let drawn = '';
  function rows(force = true) {
    if (!page) return;
    const n = page.rows.length, from = Math.max(0, Math.floor(box.scrollTop / H) - 6), to = Math.min(n, Math.ceil((box.scrollTop + (box.clientHeight || 600)) / H) + 6), key = from + '-' + to;
    if (!force && key === drawn) return;
    drawn = key;
    const pad = k => k > 0 ? h('tr', { class: 'db-pad', style: `height:${k * H}px` }, h('td', { colspan: cols.length + 2 })) : null, out = [pad(from)];
    for (let r = from; r < to; r++) {
      const row = page.rows[r];
      out.push(h('tr', { 'data-row': r, style: `height:${H}px` }, h('td', { class: 'db-open' }, h('button', { class: 'iconbtn', tabindex: -1, title: 'Открыть строку', 'aria-label': 'Открыть строку', onclick: () => openRow(r) }, icon('open', 14))), cols.map(({ c, i }, n) => {
        const f = fkOf[c.name], v = row[i], l = f && labels[c.name] && labels[c.name][v];
        return h('td', { class: (dbNumeric(c) ? 'num' : '') + (n ? '' : ' pin') + (act && act.r === r && act.c === n ? ' cur' : ''), 'data-c': n }, cellView(c, v, r), l ? h('span', { class: 'db-label' }, ' ' + l) : null, f && v != null && !touch ? h('a', { class: 'db-fk', href: '#' + follow(f, v), title: 'Открыть строку в ' + f.ref.name, 'aria-label': 'Открыть строку в ' + f.ref.name }, '↗') : null);
      }), h('td', { class: 'db-rest' })));
    }
    out.push(pad(n - to));
    if (!n) out.push(h('tr', {}, h('td', { colspan: cols.length + 2, class: 'muted db-zero' }, filter.conds.length ? 'По этим условиям ничего не найдено' : 'В таблице нет строк')));
    tbody.replaceChildren(...out.filter(Boolean));
  }
  const follow = (f, v) => dbHash(eng, f.ref, '', { f: [[f.ref_cols[0], 'eq', String(v)]] });
  box.addEventListener('scroll', () => rows(false), { passive: true });
  function resize(e, n) {
    e.preventDefault(); e.stopPropagation();
    const g = e.target, x0 = e.clientX, w0 = cols[n].w; g.setPointerCapture(e.pointerId);
    const move = ev => { cols[n].w = Math.max(48, Math.min(900, w0 + ev.clientX - x0)); cg.children[n + 1].style.width = cols[n].w + 'px'; tbl.style.minWidth = cols.reduce((s, x) => s + x.w, 36) + 'px'; };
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
    const slow = sort.find(s => !lead.has(s.col)), on = slow && sort.indexOf(slow) === 0 && t.rows > 200000 && !filter.conds.length;
    note.classList.toggle('hidden', !on); if (on) note.textContent = `У столбца ${slow.col} нет индекса: сортировка ${dbEst(t.rows)} строк может занять время.`;
  }
  function headMenu(c, at) {
    fmMenu(c.name + ' · ' + c.type, [{ label: 'По возрастанию', run: () => setSort(c, false, false) }, { label: 'По убыванию', run: () => setSort(c, false, true) }, sort.length ? { label: 'Без сортировки', run: () => { sort = []; warn(); load({ page: true }); } } : null, '-',
      { label: 'Добавить условие', icon: 'filter', run: () => editCond(null, c.name) }, { label: 'Копировать имя', icon: 'copy', run: () => dbCopy(c.name) }, { label: 'Скрыть столбец', icon: 'eye', disabled: cols.length < 2, run: () => { hidden.add(c.name); saveHidden(); } }], at);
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
      h('button', { class: 'db-add', onclick: () => editCond(null) }, icon('filter', 15), filter.conds.length ? 'Ещё условие' : 'Условие'),
      filter.conds.length > 1 ? h('button', { class: 'db-add', onclick: () => { filter.conds = []; refilter(); } }, 'Сбросить') : '');
    requestAnimationFrame(fit);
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
    const { c, i } = cols[n], v = page.rows[r][i], f = fkOf[c.name], whole = dbWhole(v) && c.kind !== 'geo';
    setAct(r, n);
    fmMenu(c.name, [{ label: 'Показать такие же', icon: 'filter', disabled: !whole, run: () => addCond(c, v) }, { label: 'Исключить такие', disabled: !whole, run: () => addCond(c, v, true) }, f && v != null ? { label: 'Открыть в ' + f.ref.name, icon: 'link', run: () => ctx.go(follow(f, v)) } : null, '-',
      { label: 'Копировать', icon: 'copy', key: 'Ctrl C', run: () => copyCell(r, n) }, { label: 'Открыть значение', key: 'Enter', run: () => dbValue(c, v, r) }, { label: 'Открыть строку', icon: 'open', run: () => openRow(r) }], at);
  }
  const fullText = async (c, v, r) => { if (dbWhole(v) || !page.keys[r]) return dbText(v); const x = await api('GET', base + '/cell?' + dbQ({ ...ref, col: c.name, key: page.keys[r], as: 'text' })); return x.text; };
  const copyCell = guard(async (r, n) => { const { c, i } = cols[n], v = page.rows[r][i]; await dbCopy(dbIsBin(v) ? dbText(v) : dbBool(c, await fullText(c, v, r))); });
  function setAct(r, n) {
    act = { r, c: n };
    tbody.querySelectorAll('td.cur').forEach(x => x.classList.remove('cur'));
    if (r * H < box.scrollTop) box.scrollTop = r * H; else if ((r + 2) * H + 4 > box.scrollTop + box.clientHeight) box.scrollTop = (r + 2) * H + 4 - box.clientHeight + 12;
    rows(false);
    const td = tbody.querySelector(`tr[data-row="${r}"] td[data-c="${n}"]`); if (!td) return;
    td.classList.add('cur');
    if (n) { const pin = 36 + cols[0].w, a = td.offsetLeft, b = a + td.offsetWidth; if (a < box.scrollLeft + pin) box.scrollLeft = a - pin; else if (b > box.scrollLeft + box.clientWidth) box.scrollLeft = Math.min(a - pin, b - box.clientWidth); }
  }
  const at = e => { const td = e.target.closest('td[data-c]'), tr = td && td.closest('tr'); return td ? [+tr.dataset.row, +td.dataset.c] : null; };
  tbody.addEventListener('click', e => { const p = at(e); if (!p || e.target.closest('a')) return; if (fmCompact()) return openRow(p[0]); setAct(...p); box.focus({ preventScroll: true }); });
  tbody.addEventListener('dblclick', e => { const p = at(e); if (p && !fmCompact()) dbValue(cols[p[1]].c, page.rows[p[0]][cols[p[1]].i], p[0]); });
  tbody.addEventListener('contextmenu', e => { const p = at(e); if (p && !e.target.closest('a')) { e.preventDefault(); cellMenu(...p, { x: e.clientX, y: e.clientY }); } });
  function keys(e) {
    if (!page || !page.rows.length || e.altKey) return;
    if (document.activeElement !== box && document.activeElement !== document.body) return;
    const go = (dr, dc) => { e.preventDefault(); const a = act || { r: 0, c: 0 }; setAct(Math.max(0, Math.min(page.rows.length - 1, act ? a.r + dr : 0)), Math.max(0, Math.min(cols.length - 1, act ? a.c + dc : 0))); };
    const mod = e.ctrlKey || e.metaKey, vis = Math.max(1, Math.floor(box.clientHeight / H) - 2);
    if (e.key === 'ArrowDown') go(mod ? 1e6 : 1, 0); else if (e.key === 'ArrowUp') go(mod ? -1e6 : -1, 0); else if (e.key === 'ArrowRight') go(0, mod ? 1e6 : 1); else if (e.key === 'ArrowLeft') go(0, mod ? -1e6 : -1);
    else if (e.key === 'PageDown') go(vis, 0); else if (e.key === 'PageUp') go(-vis, 0); else if (e.key === 'Home') go(mod ? -1e6 : 0, -1e6); else if (e.key === 'End') go(mod ? 1e6 : 0, 1e6);
    else if (act && e.key === 'Enter') { e.preventDefault(); if (e.shiftKey) openRow(act.r); else dbValue(cols[act.c].c, page.rows[act.r][cols[act.c].i], act.r); }
    else if (act && mod && e.code === 'KeyC' && !String(getSelection())) { e.preventDefault(); copyCell(act.r, act.c); }
    else if (act && (e.key === 'ContextMenu' || (e.shiftKey && e.key === 'F10'))) { e.preventDefault(); const b = tbody.querySelector('td.cur').getBoundingClientRect(); cellMenu(act.r, act.c, { x: b.left, y: b.bottom }); }
  }

  // ---------- значение и строка ----------
  async function dbValue(c, v, r) {
    const key = page.keys[r], url = as => cellURL(r, c, as), info = h('span', { class: 'muted small' }, c.type), area = h('div', {}), seg = h('div', {});
    let text = v == null || dbIsBin(v) ? null : dbText(v);
    const plain = s => h('pre', { class: 'log tall db-value' }, s);
    const m = modal(c.name, h('div', {}, h('div', { class: 'row sp gap-b' }, info, h('div', { class: 'row' }, seg, key && v != null ? h('a', { class: 'btn sm', href: url('') }, 'Скачать') : null)), area), [{ label: 'Копировать', onclick: async () => { await dbCopy(text == null ? dbText(v) : dbBool(c, text)); return false; } }, { label: 'Закрыть', primary: true }], true);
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
    if (!key) return area.append(h('p', { class: 'muted small' }, 'Показано начало значения. У таблицы нет ключа, поэтому целиком его не прочитать.'));
    try { text = await fullText(c, v, r); if (m.el.isConnected) show(); } catch (e) { area.append(h('div', { class: 'err-box' }, e.message)); }
  }
  function openRow(r) {
    const head = h('div', { class: 'row sp gap-b' }), list = h('div', { class: 'db-form' });
    const m = modal('Строка', h('div', {}, head, list), [{ label: 'Закрыть', primary: true }], true);
    m.el.classList.add('db-row');
    const step = d => { if (page.rows[r + d]) { r += d; paint(); } };
    m.el.addEventListener('keydown', e => { if (e.altKey || e.target.closest('input')) return; if (e.key === 'ArrowLeft') step(-1); else if (e.key === 'ArrowRight') step(1); });
    const paint = () => {
      const row = page.rows[r], by = Object.fromEntries(page.columns.map((c, i) => [c.name, row[i]]));
      m.el.querySelector('h2').textContent = t.name + (t.key.length ? ' · ' + t.key.map(k => dbText(by[k])).join(', ') : '');
      head.replaceChildren(h('span', { class: 'muted small' }, `Строка ${offset == null ? r + 1 + ' на странице' : dbNum(offset + r + 1)}`), h('div', { class: 'row' }, h('button', { class: 'sm', disabled: !r, onclick: () => step(-1) }, '‹ Предыдущая'), h('button', { class: 'sm', disabled: r >= page.rows.length - 1, onclick: () => step(1) }, 'Следующая ›')));
      const refs = t.refs.filter(f => f.cols.every(k => dbWhole(by[k]) && by[k] != null));
      list.replaceChildren(...page.columns.map((c, i) => {
        const v = row[i], f = fkOf[c.name], l = f && labels[c.name] && labels[c.name][v];
        return h('div', { class: 'db-item' }, h('div', { class: 'db-item-n' }, t.key.includes(c.name) ? icon('key', 13) : null, h('b', { class: 'wrap' }, c.name), h('span', { class: 'muted small' }, c.type), c.comment ? h('div', { class: 'muted small wrap' }, c.comment) : null),
          h('div', { class: 'db-item-v wrap' }, cellView(c, v, r, dbText(v).length < 600), l ? h('span', { class: 'db-label' }, ' ' + l) : null, f && v != null ? h('a', { class: 'db-link small', href: '#' + follow(f, v) }, ' ' + f.ref.name + ' ↗') : null),
          h('button', { class: 'iconbtn', title: 'Действия', 'aria-label': 'Действия: ' + c.name, onclick: e => fmMenu(c.name, [{ label: 'Копировать', icon: 'copy', run: async () => dbCopy(dbIsBin(v) ? dbText(v) : dbBool(c, await fullText(c, v, r))) }, { label: 'Открыть значение', icon: 'open', run: () => dbValue(c, v, r) }, { label: 'Показать такие же', icon: 'filter', disabled: !dbWhole(v) || c.kind === 'geo', run: () => { m.close(); addCond(c, v); } }, { label: 'Исключить такие', disabled: !dbWhole(v) || c.kind === 'geo', run: () => { m.close(); addCond(c, v, true); } }], fmUnder(e.currentTarget)) }, icon('dots', 18)));
      }), refs.length ? h('div', { class: 'db-refs' }, h('div', { class: 'fm-nav-t' }, 'Связанные строки'), h('div', { class: 'db-chips' }, refs.map(f => h('a', { class: 'db-obj', href: '#' + dbHash(eng, f.ref, '', { f: f.ref_cols.map((k, j) => [k, 'eq', dbIsBin(by[f.cols[j]]) ? dbHex(by[f.cols[j]].b64) : by[f.cols[j]]]) }) }, icon('table', 15), f.ref.name, h('span', { class: 'muted small' }, ' ' + f.ref_cols.join(', ')))))) : '');
    };
    paint();
  }

  // ---------- страницы ----------
  function drawFoot() {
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
  drawBar(); warn();
  return { el, keys, fit, start: () => load(), leave: () => { gone = true; if (ctl) ctl.abort(); if (countCtl) countCtl.abort(); clearTimeout(timer); ctl = countCtl = null; } };
}
