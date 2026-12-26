'use strict';
// Схема связей: таблицы и внешние ключи в SVG. Рядом словарь — описание базы для печати.

const ER_ROW = 20, ER_HEAD = 30, ER_MAX = 25;
const dbErSaved = {
  all() { try { return JSON.parse(localStorage.getItem('gsp-db-er')) || {}; } catch (e) { return {}; } },
  get(k) { return this.all()[k] || {}; },
  set(k, v) { const a = this.all(); delete a[k]; a[k] = v; for (const x of Object.keys(a).slice(0, -20)) delete a[x]; try { localStorage.setItem('gsp-db-er', JSON.stringify(a)); } catch (e) { /* нет места: расстановка не запомнится */ } },
};
const dbErKey = t => (t.schema && t.schema !== 'public' ? t.schema + '.' : '') + t.name;
const dbSchemaTabs = (ctx, cur, tab) => segmented([['schema', 'Схема'], ['dict', 'Словарь']], tab, k => ctx.go(dbHash(ctx.c, { db: cur.db, page: k })), 'db-tabs db-sub');
const dbSave = (blob, name) => { const u = typeof blob === 'string' ? blob : URL.createObjectURL(blob), a = h('a', { href: u, download: name }); document.body.append(a); a.click(); a.remove(); if (typeof blob !== 'string') setTimeout(() => URL.revokeObjectURL(u), 10000); };

// Расстановка: связанные таблицы стоят столбцами, те, на которые ссылаются, — левее. Группы укладываются рядами.
function dbErLayout(list, edges) {
  const near = new Map(list.map(t => [t, new Set()])), up = new Map(list.map(t => [t, new Set()]));
  for (const e of edges) if (e.a !== e.b) { near.get(e.a).add(e.b); near.get(e.b).add(e.a); up.get(e.a).add(e.b); }
  const seen = new Set(), groups = [];
  for (const t of list) {
    if (seen.has(t)) continue;
    const g = [t]; seen.add(t); for (const x of g) for (const y of near.get(x)) if (!seen.has(y)) { seen.add(y); g.push(y); }
    groups.push(g);
  }
  const boxes = groups.map(g => {
    const rank = new Map(), busy = new Set();
    const depth = t => { if (rank.has(t)) return rank.get(t); if (busy.has(t)) return 0; busy.add(t); let r = 0; for (const p of up.get(t)) r = Math.max(r, depth(p) + 1); busy.delete(t); rank.set(t, r); return r; };
    g.forEach(depth);
    for (const t of g) if (!up.get(t).size) { const kids = [...near.get(t)].map(k => rank.get(k)); if (kids.length) rank.set(t, Math.max(0, Math.min(...kids) - 1)); } // справочник — рядом с тем, кто на него ссылается
    const limit = Math.max(700, Math.sqrt(g.reduce((s, t) => s + (t.w + 80) * (t.h + 24), 0)) * 0.9), rows = [];
    for (const t of g) (rows[rank.get(t)] = rows[rank.get(t)] || []).push(t);
    const place = new Map(), cols = rows.filter(Boolean);
    for (let pass = 0; pass < 4; pass++) for (const c of cols) {
      if (pass) { const w = new Map(c.map(t => { const n = [...near.get(t)].filter(x => place.has(x)); return [t, n.length ? n.reduce((s, x) => s + place.get(x), 0) / n.length : place.get(t)]; })); c.sort((a, b) => w.get(a) - w.get(b)); }
      let y = 0; const all = c.reduce((s, t) => s + t.h + 24, 0); for (const t of c) { place.set(t, y + t.h / 2 - all / 2); y += t.h + 24; }
    }
    let x = 0, high = 0; const parts = [];
    for (const c of cols) { let part = [], y = 0; for (const t of c) { if (y && y + t.h > limit) { parts.push([part, y]); part = []; y = 0; } part.push(t); y += t.h + 24; } parts.push([part, y]); }
    for (const [, y] of parts) high = Math.max(high, y - 24);
    for (const [part, sum] of parts) { let y = (high - sum + 24) / 2, w = 0; for (const t of part) { t.x = x; t.y = y; y += t.h + 24; w = Math.max(w, t.w); } x += w + 80; }
    return { g, w: x - 80, h: high };
  }).sort((a, b) => b.g.length - a.g.length || b.h - a.h);
  const wide = Math.max(...boxes.map(b => b.w), Math.sqrt(boxes.reduce((s, b) => s + (b.w + 60) * (b.h + 60), 0)) * 1.3);
  let x = 0, y = 0, row = 0;
  for (const b of boxes) { if (x && x + b.w > wide) { x = 0; y += row + 60; row = 0; } for (const t of b.g) { t.x += x; t.y += y; } x += b.w + 60; row = Math.max(row, b.h); }
}

async function dbSchemaPage(ctx, cur) {
  const all = await api('GET', `/dbx/${ctx.c}/schema?` + dbQ({ db: cur.db })), key = ctx.c + '/' + cur.db, saved = dbErSaved.get(key), S = dbSvg;
  const tables = all.filter(t => t.type === 'table'), schemas = [...new Set(tables.map(t => t.schema).filter(Boolean))].sort(dbCmp);
  let full = saved.full ?? tables.length <= 40, lone = saved.lone ?? true, only = '', list = [], edges = [], view = { x: 0, y: 0, k: 1 }, sel = null, touched = false;
  const world = S('g'), svg = S('svg', { class: 'db-er', tabindex: 0, role: 'group', 'aria-label': 'Схема связей таблиц' }, world), info = h('div', { class: 'db-er-info hidden' });
  const byRef = new Map(tables.map(t => [(t.schema || '') + '\0' + t.name, t]));
  const target = (t, f) => f.ref.db === cur.db ? byRef.get((f.ref.schema || '') + '\0' + f.ref.name) : null;
  const store = () => dbErSaved.set(key, { full, lone, pos: touched ? Object.fromEntries(tables.filter(t => t.x != null).map(t => [dbErKey(t), [Math.round(t.x), Math.round(t.y)]])) : undefined });
  const move = () => world.setAttribute('transform', `translate(${view.x} ${view.y}) scale(${view.k})`);

  function shape(t) {
    const fk = new Set((t.fks || []).flatMap(f => f.cols)), keys = t.cols.filter(c => c.key || fk.has(c.name));
    const rows = full ? t.cols.slice(0, ER_MAX) : keys; if (full) for (const c of keys) if (!rows.includes(c)) rows.push(c);
    t.rowOf = new Map(rows.map((c, i) => [c.name, i])); t.shown = rows; t.fkset = fk; const rest = full ? t.cols.length - rows.length : 0;
    t.w = Math.min(320, Math.max(150, dbErKey(t).length * 8.2 + 26, ...rows.map(c => (c.name.length + Math.min(c.type.length, 18)) * 7 + 48))); t.h = ER_HEAD + (rows.length + (rest ? 1 : 0)) * ER_ROW + 6; t.rest = rest;
  }
  const cut = (s, n) => s.length > n ? s.slice(0, Math.max(1, n - 1)) + '…' : s;
  function drawTable(t) {
    const g = t.g = S('g', { class: 'er-t', tabindex: 0, role: 'button', 'aria-label': 'Таблица ' + dbErKey(t) });
    const nm = Math.floor((t.w - 24) / 8), title = S('text', { x: 12, y: 20, class: 'er-n' }); title.textContent = cut(dbErKey(t), nm);
    const tip = S('title'); tip.textContent = dbErKey(t) + (t.comment ? ' — ' + t.comment : '');
    g.append(tip, S('rect', { class: 'er-b', width: t.w, height: t.h, rx: 8 }), S('path', { class: 'er-h', d: `M0 ${ER_HEAD}V8a8 8 0 0 1 8-8H${t.w - 8}a8 8 0 0 1 8 8V${ER_HEAD}z` }), title);
    t.shown.forEach((c, i) => {
      const y = ER_HEAD + i * ER_ROW + 16, type = S('text', { x: t.w - 10, y, class: 'er-y', 'text-anchor': 'end' }), space = Math.floor((t.w - 40) / 7), ty = cut(c.type, Math.max(6, Math.min(18, space - Math.min(c.name.length, space - 6)))); type.textContent = ty;
      const name = S('text', { x: 24, y, class: 'er-c' + (c.key ? ' er-k' : '') }); name.textContent = cut(c.name, space - ty.length);
      g.append(c.key ? S('circle', { cx: 13, cy: y - 4, r: 3.5, class: 'er-pk' }) : t.fkset.has(c.name) ? S('circle', { cx: 13, cy: y - 4, r: 3, class: 'er-fk' }) : '', name, type);
    });
    if (t.rest) { const m = S('text', { x: 24, y: ER_HEAD + t.shown.length * ER_ROW + 16, class: 'er-y' }); m.textContent = 'ещё ' + t.rest; g.append(m); }
    g.addEventListener('keydown', e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); pick(t); } });
    put(t); return g;
  }
  const put = t => t.g.setAttribute('transform', `translate(${t.x} ${t.y})`);
  const rowY = (t, c) => t.y + (t.rowOf.has(c) ? ER_HEAD + t.rowOf.get(c) * ER_ROW + 12 : ER_HEAD / 2);
  function line(e) {
    const { a, b, f } = e, y1 = rowY(a, f.cols[0]), y2 = rowY(b, f.ref_cols[0]); let x1, x2, s1, s2;
    if (a.x >= b.x + b.w + 20) [x1, s1, x2, s2] = [a.x, -1, b.x + b.w, 1]; else if (b.x >= a.x + a.w + 20) [x1, s1, x2, s2] = [a.x + a.w, 1, b.x, -1]; else [x1, s1, x2, s2] = [a.x + a.w, 1, b.x + b.w, 1];
    const d = Math.max(36, Math.min(160, Math.abs(x2 - x1) / 2));
    e.el.setAttribute('d', `M${x1} ${y1 - 5}L${x1 + s1 * 11} ${y1}L${x1} ${y1 + 5}M${x1} ${y1}H${x1 + s1 * 11}C${x1 + s1 * d} ${y1} ${x2 + s2 * d} ${y2} ${x2 + s2 * 9} ${y2}H${x2}M${x2 + s2 * 6} ${y2 - 5}v10`);
  }
  function build(fresh) {
    const old = new Map(tables.map(t => [t, t.x == null ? null : [t.x, t.y]]));
    list = tables.filter(t => !only || t.schema === only); list.forEach(shape);
    const inside = new Set(list); edges = [];
    for (const t of list) for (const f of t.fks || []) { const b = target(t, f); if (b && inside.has(b)) edges.push({ a: t, b, f }); }
    if (!lone) { const tied = new Set(edges.flatMap(e => [e.a, e.b])); list = list.filter(t => tied.has(t)); }
    if (list.length) dbErLayout(list, edges);
    const pos = saved.pos || {};
    if (!fresh && (touched || saved.pos)) { // своя расстановка остаётся, новые таблицы встают ниже
      touched = true; const auto = []; for (const t of list) { const p = old.get(t) || pos[dbErKey(t)]; if (p) [t.x, t.y] = p; else auto.push(t); }
      if (auto.length && auto.length < list.length) { const kept = list.filter(t => !auto.includes(t)), by = Math.max(...kept.map(t => t.y + t.h)) + 60, top = Math.min(...auto.map(t => t.y)), left = Math.min(...kept.map(t => t.x)) - Math.min(...auto.map(t => t.x)); for (const t of auto) { t.y += by - top; t.x += left; } }
    }
    for (const e of edges) { e.el = S('path', { class: 'er-l' }); const tip = S('title'); tip.textContent = `${dbErKey(e.a)} (${e.f.cols.join(', ')}) → ${dbErKey(e.b)} (${e.f.ref_cols.join(', ')})`; e.el.append(tip); line(e); }
    world.replaceChildren(...edges.map(e => e.el), ...list.map(drawTable)); pick(null);
    empty0.classList.toggle('hidden', list.length > 0); facts.textContent = fmPlural(list.length, 'таблица', 'таблицы', 'таблиц') + ', ' + fmPlural(edges.length, 'связь', 'связи', 'связей');
  }
  function pick(t) {
    sel = t; world.classList.toggle('er-dim', !!t); const near = new Set([t]);
    for (const e of edges) { const on = !!t && (e.a === t || e.b === t); e.el.classList.toggle('on', on); if (on) { near.add(e.a); near.add(e.b); } }
    for (const x of list) { x.g.classList.toggle('on', x === t); x.g.classList.toggle('near', !!t && near.has(x)); }
    info.classList.toggle('hidden', !t);
    if (t) { const go = tab => () => ctx.go(dbHash(ctx.c, { db: cur.db, schema: t.schema, name: t.name }, tab)); info.replaceChildren(h('div', { class: 'grow' }, h('b', { class: 'wrap' }, dbErKey(t)), h('div', { class: 'muted small wrap' }, [dbEst(t.rows) && dbEst(t.rows) + ' строк', fmPlural(t.cols.length, 'столбец', 'столбца', 'столбцов'), t.comment].filter(Boolean).join(' · '))), h('div', { class: 'row' }, h('button', { class: 'sm', onclick: go('') }, 'Данные'), h('button', { class: 'sm', onclick: go('structure') }, 'Структура'), h('button', { class: 'iconbtn', title: 'Снять выделение', 'aria-label': 'Снять выделение', onclick: () => pick(null) }, '✕'))); }
  }
  const bounds = () => ({ x: Math.min(...list.map(t => t.x)), y: Math.min(...list.map(t => t.y)), r: Math.max(...list.map(t => t.x + t.w)), b: Math.max(...list.map(t => t.y + t.h)) });
  function whole() { if (!list.length) return; const r = svg.getBoundingClientRect(), b = bounds(), w = b.r - b.x, hh = b.b - b.y; view.k = Math.min(1, Math.max(0.05, Math.min((r.width - 40) / w, (r.height - 40) / hh))); view.x = (r.width - w * view.k) / 2 - b.x * view.k; view.y = (r.height - hh * view.k) / 2 - b.y * view.k; move(); }
  function zoom(f, cx, cy) { const r = svg.getBoundingClientRect(); cx = cx == null ? r.width / 2 : cx - r.left; cy = cy == null ? r.height / 2 : cy - r.top; const k = Math.max(0.05, Math.min(2.5, view.k * f)); view.x = cx - (cx - view.x) * k / view.k; view.y = cy - (cy - view.y) * k / view.k; view.k = k; move(); }
  function center(t) { const r = svg.getBoundingClientRect(); view.k = Math.max(view.k, 0.8); view.x = r.width / 2 - (t.x + t.w / 2) * view.k; view.y = r.height / 2 - (t.y + Math.min(t.h, r.height / view.k) / 2) * view.k; move(); }

  // один палец двигает таблицу или поле, два — меняют масштаб
  const at = new Map(); let drag = null, gap = 0;
  svg.addEventListener('pointerdown', e => {
    if (e.button) return; at.set(e.pointerId, e); svg.setPointerCapture(e.pointerId);
    const g = e.target.closest('.er-t'); drag = at.size === 1 ? { t: g && list.find(t => t.g === g), x: e.clientX, y: e.clientY, far: false } : null; if (at.size === 2) { const [p, q] = [...at.values()]; gap = Math.hypot(p.clientX - q.clientX, p.clientY - q.clientY); }
  });
  svg.addEventListener('pointermove', e => {
    if (!at.has(e.pointerId)) return; const was = at.get(e.pointerId); at.set(e.pointerId, e); const dx = e.clientX - was.clientX, dy = e.clientY - was.clientY;
    if (at.size === 2) { const [p, q] = [...at.values()], d = Math.hypot(p.clientX - q.clientX, p.clientY - q.clientY); view.x += dx / 2; view.y += dy / 2; if (gap) zoom(d / gap, (p.clientX + q.clientX) / 2, (p.clientY + q.clientY) / 2); gap = d; return; }
    if (!drag) return;
    if (!drag.far) { if (Math.hypot(e.clientX - drag.x, e.clientY - drag.y) < 5) return; drag.far = true; if (drag.t) { world.append(drag.t.g); svg.classList.add('grab'); } }
    if (drag.t) { drag.t.x += dx / view.k; drag.t.y += dy / view.k; put(drag.t); for (const l of edges) if (l.a === drag.t || l.b === drag.t) line(l); } else { view.x += dx; view.y += dy; move(); }
  });
  const up = e => { at.delete(e.pointerId); if (drag && e.type === 'pointerup') { if (!drag.far) pick(drag.t && drag.t !== sel ? drag.t : null); else if (drag.t) { touched = true; store(); } } drag = null; svg.classList.remove('grab'); };
  svg.addEventListener('pointerup', up); svg.addEventListener('pointercancel', up);
  svg.addEventListener('wheel', e => { e.preventDefault(); zoom(Math.exp(-Math.max(-60, Math.min(60, e.deltaY)) * 0.004), e.clientX, e.clientY); }, { passive: false });
  svg.addEventListener('focusin', e => { const t = list.find(x => x.g === e.target); if (t && t.g.matches(':focus-visible')) center(t); });

  // картинка: цвета темы подставляются значениями, чтобы файл открывался где угодно
  function picture() {
    const b = bounds(), m = 24, w = Math.ceil(b.r - b.x + m * 2), hh = Math.ceil(b.b - b.y + m * 2), css = getComputedStyle(document.documentElement), v = n => css.getPropertyValue(n).trim(), g = world.cloneNode(true);
    g.removeAttribute('transform'); g.removeAttribute('class'); g.querySelectorAll('[class]').forEach(e => e.classList.remove('on', 'near')); g.querySelectorAll('[tabindex]').forEach(e => { e.removeAttribute('tabindex'); e.removeAttribute('role'); });
    const style = S('style'); style.textContent = `text{font:13px system-ui,"Segoe UI",Roboto,sans-serif;fill:${v('--text')}}.er-n,.er-k{font-weight:600}.er-y{fill:${v('--muted')};font-size:12px}.er-b{fill:${v('--panel')};stroke:${v('--border')}}.er-h{fill:${v('--accent-soft')}}.er-l{fill:none;stroke:${v('--muted')};stroke-width:1.3}.er-pk{fill:${v('--accent')}}.er-fk{fill:none;stroke:${v('--accent')};stroke-width:1.5}`;
    const out = S('svg', { xmlns: 'http://www.w3.org/2000/svg', viewBox: `${b.x - m} ${b.y - m} ${w} ${hh}`, width: w, height: hh }, style, S('rect', { x: b.x - m, y: b.y - m, width: w, height: hh, fill: v('--bg') }), g);
    return { text: new XMLSerializer().serializeToString(out), w, h: hh };
  }
  const file = cur.db.replace(/[^\p{L}\p{N}_.-]+/gu, '_') + '-schema';
  const png = () => new Promise((ok, no) => { const p = picture(), k = Math.min(2, 8000 / Math.max(p.w, p.h)), img = new Image(); img.onerror = () => no(new Error('Картинку собрать не удалось, сохраните SVG')); img.onload = () => { const c = h('canvas'); c.width = p.w * k; c.height = p.h * k; c.getContext('2d').drawImage(img, 0, 0, c.width, c.height); c.toBlob(b => { if (!b) return no(new Error('Схема слишком большая для PNG, сохраните SVG')); dbSave(b, file + '.png'); ok(); }); }; img.src = 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(p.text); });

  const facts = h('span', { class: 'muted small' }), ib = (l, label, run) => h('button', { class: 'iconbtn', title: label, 'aria-label': label, onclick: run }, l);
  const empty0 = h('div', { class: 'db-er-none muted hidden' }, tables.length ? 'Таблиц со связями нет. Включите показ остальных в меню «Вид».' : 'В базе пока нет таблиц');
  const find = h('input', { type: 'search', class: 'filter', placeholder: 'Найти таблицу…', 'aria-label': 'Найти таблицу на схеме', autocomplete: 'off' });
  find.addEventListener('input', () => { const q = find.value.trim().toLowerCase(), t = q && (list.find(t => t.name.toLowerCase() === q) || list.find(t => t.name.toLowerCase().startsWith(q)) || list.find(t => dbErKey(t).toLowerCase().includes(q))); pick(t || null); if (t) center(t); });
  const redo = fresh => { build(fresh); whole(); store(); };
  const looks = e => fmMenu('Вид', [{ label: 'Все столбцы', on: full, run: () => { full = !full; redo(!touched); } }, { label: 'Таблицы без связей', on: lone, run: () => { lone = !lone; redo(!touched); } }, '-', { label: 'Расставить заново', icon: 'wand', run: () => { touched = false; delete saved.pos; redo(true); } }], fmUnder(e.currentTarget));
  const saveMenu = e => fmMenu('Сохранить', [{ label: 'SVG', disabled: !list.length, run: () => dbSave(new Blob([picture().text], { type: 'image/svg+xml' }), file + '.svg') }, { label: 'PNG', disabled: !list.length, run: png }], fmUnder(e.currentTarget));
  const pickSchema = schemas.length > 1 ? dbSelect([['', 'Все схемы'], ...schemas], '', { class: 'db-size', 'aria-label': 'Схема' }) : null;
  if (pickSchema) pickSchema.addEventListener('change', () => { only = pickSchema.value; build(!touched); whole(); });
  const box = h('div', { class: 'db-er-box' }, svg, empty0, h('div', { class: 'db-er-zoom' }, ib('+', 'Крупнее', () => zoom(1.25)), ib('−', 'Мельче', () => zoom(0.8)), ib(icon('expand', 17), 'Показать всё', whole)), info);
  let first = true;
  const el = h('div', {}, dbTrail(ctx, cur), dbPages(ctx, cur), dbSchemaTabs(ctx, cur, 'schema'), h('div', { class: 'card db-card' }, h('div', { class: 'db-tools db-er-tools' }, h('div', { class: 'row grow' }, find, pickSchema, facts), h('div', { class: 'row' }, ib(icon('sliders', 18), 'Вид', looks), ib(icon('save', 18), 'Сохранить картинку', saveMenu))), box));
  const fit = () => { if (!el.isConnected) return; const nav = document.querySelector('.bottomnav'); box.style.height = Math.max(320, innerHeight - (box.getBoundingClientRect().top + scrollY) - (nav && nav.offsetHeight ? nav.offsetHeight + 12 : 18)) + 'px'; if (first) { first = false; whole(); } };
  return { el, fit, start: () => build(false), keys: e => { const s = { '+': 1.25, '=': 1.25, '-': 0.8 }[e.key]; if (s && !e.ctrlKey && !e.metaKey) { e.preventDefault(); zoom(s); } else if (e.key === '0' && !e.ctrlKey && !e.metaKey) whole(); else if (e.key === 'Escape' && sel) pick(null); else if (e.target === svg && e.key.startsWith('Arrow')) { e.preventDefault(); view.x += { ArrowLeft: 60, ArrowRight: -60 }[e.key] || 0; view.y += { ArrowUp: 60, ArrowDown: -60 }[e.key] || 0; move(); } } };
}

// ---------- словарь ----------
async function dbDictPage(ctx, cur) {
  const all = (await api('GET', `/dbx/${ctx.c}/schema?` + dbQ({ db: cur.db }))).sort((a, b) => dbCmp(dbErKey(a), dbErKey(b))), box = h('div', { class: 'db-dict' });
  const find = h('input', { type: 'search', class: 'filter', placeholder: 'Таблица, столбец, описание…', 'aria-label': 'Найти в словаре' });
  const one = t => {
    const to = new Map(); for (const f of t.fks || []) f.cols.forEach((c, i) => to.set(c, (f.ref.db !== cur.db ? f.ref.db + '.' : '') + dbErKey(f.ref) + '.' + f.ref_cols[i]));
    return h('section', { class: 'card', 'data-name': t.name }, h('h2', {}, h('a', { class: 'db-link', href: '#' + dbHash(ctx.c, { db: cur.db, schema: t.schema, name: t.name }, 'structure') }, dbErKey(t)), t.type !== 'table' ? h('span', { class: 'muted small' }, ' представление') : null), t.comment ? h('p', { class: 'muted wrap' }, t.comment) : null,
      dbCards(['Столбец', 'Тип', 'NULL', 'По умолчанию', 'Описание'], t.cols.map(c => h('tr', {}, h('td', { class: 'mono wrap' }, c.key ? h('b', { title: 'Первичный ключ' }, c.name, ' 🔑') : c.name), h('td', { class: 'mono small wrap' }, c.type), h('td', { class: 'small muted' }, c.null ? 'да' : 'нет'), h('td', { class: 'mono small wrap' }, c.default), h('td', { class: 'small wrap' }, c.comment, to.has(c.name) ? h('div', { class: 'muted' }, '→ ' + to.get(c.name)) : null))), 'Столбцов нет'));
  };
  const draw = () => { const q = find.value.trim().toLowerCase(), l = all.filter(t => !q || [dbErKey(t), t.comment, ...t.cols.flatMap(c => [c.name, c.comment])].some(s => s && s.toLowerCase().includes(q))); box.replaceChildren(...(l.length ? l.map(one) : [h('div', { class: 'card muted' }, all.length ? 'Ничего не найдено' : 'В базе пока нет таблиц')])); };
  find.addEventListener('input', draw); draw();
  return { el: h('div', { class: 'db-print' }, dbTrail(ctx, cur), dbPages(ctx, cur), dbSchemaTabs(ctx, cur, 'dict'), h('h1', { class: 'db-print-h' }, 'База ' + cur.db), h('div', { class: 'row sp gap-b db-noprint' }, find, h('button', { onclick: () => print() }, 'Печать')), box) };
}
