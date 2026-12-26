'use strict';
// SQL-редактор: вкладки со своими подключениями, подсказки, история, закладки, планы запросов.

const DB_WORDS = 'SELECT FROM WHERE AND OR NOT NULL IS IN LIKE BETWEEN EXISTS AS ON JOIN LEFT RIGHT INNER FULL OUTER CROSS NATURAL USING GROUP BY HAVING ORDER ASC DESC LIMIT OFFSET UNION ALL INTERSECT EXCEPT DISTINCT CASE WHEN THEN ELSE END WITH RECURSIVE INSERT INTO VALUES UPDATE SET DELETE CREATE ALTER DROP TABLE VIEW INDEX UNIQUE PRIMARY FOREIGN KEY REFERENCES CONSTRAINT CHECK DEFAULT COLUMN ADD RENAME TO TRUNCATE DATABASE SCHEMA TRIGGER PROCEDURE FUNCTION BEGIN COMMIT ROLLBACK SAVEPOINT START TRANSACTION EXPLAIN ANALYZE GRANT REVOKE CALL TRUE FALSE IF OVER PARTITION WINDOW FOR CASCADE RESTRICT INTERVAL CAST'.split(' ');
const DB_WORDS_OF = {
  mysql: 'AUTO_INCREMENT ENGINE CHARSET COLLATE SHOW TABLES DATABASES COLUMNS DESCRIBE USE REPLACE IGNORE DUPLICATE REGEXP DIV XOR FORCE STRAIGHT_JOIN PROCESSLIST STATUS VARIABLES WARNINGS'.split(' '),
  postgres: 'ILIKE SIMILAR RETURNING CONFLICT DO NOTHING EXCLUDED SERIAL LATERAL FETCH FIRST ROWS ONLY MATERIALIZED EXTENSION SEQUENCE TYPE ENUM VACUUM REINDEX CONCURRENTLY FILTER ARRAY SHOW NULLS LAST'.split(' '),
};
const DB_FUNCS = {
  mysql: 'COUNT SUM AVG MIN MAX COALESCE IFNULL NULLIF CONCAT CONCAT_WS GROUP_CONCAT LENGTH CHAR_LENGTH LOWER UPPER TRIM SUBSTRING LEFT RIGHT REPLACE ROUND FLOOR CEIL ABS MOD RAND NOW CURDATE CURTIME DATE DATE_FORMAT DATE_ADD DATE_SUB DATEDIFF TIMESTAMPDIFF UNIX_TIMESTAMP FROM_UNIXTIME YEAR MONTH DAY JSON_EXTRACT JSON_UNQUOTE JSON_OBJECT JSON_ARRAYAGG ROW_NUMBER RANK LAG LEAD LAST_INSERT_ID UUID MD5 SHA2 GREATEST LEAST'.split(' '),
  postgres: 'count sum avg min max coalesce nullif concat concat_ws string_agg array_agg length lower upper trim substring replace split_part round floor ceil abs mod random now current_date date_trunc date_part extract to_char to_date to_timestamp age generate_series jsonb_build_object jsonb_agg jsonb_each jsonb_array_elements row_number rank lag lead md5 gen_random_uuid greatest least pg_size_pretty pg_total_relation_size unnest regexp_replace regexp_matches'.split(' '),
};
const DB_RESERVED = new Set([...DB_WORDS, 'USER', 'COLUMNS', 'RANK', 'ROWS', 'ROW', 'GROUPS', 'SYSTEM', 'LEAD', 'LAG', 'FETCH', 'ARRAY', 'ONLY', 'ANALYSE', 'BOTH', 'COLLATE', 'DO', 'PLACING', 'RETURNING', 'SOME', 'SYMMETRIC', 'TRAILING', 'LEADING', 'VARIADIC', 'WINDOW', 'ACCESSIBLE', 'CHANGE', 'CONDITION', 'CONTINUE', 'CURSOR', 'DATABASES', 'DESCRIBE', 'DIV', 'EACH', 'EXIT', 'FORCE', 'IGNORE', 'KEYS', 'KILL', 'LINES', 'LOAD', 'LOCK', 'LOOP', 'MATCH', 'MOD', 'OPTIMIZE', 'OPTION', 'OUT', 'PURGE', 'RANGE', 'READ', 'REGEXP', 'RELEASE', 'REPEAT', 'REPLACE', 'REQUIRE', 'RETURN', 'SHOW', 'SIGNAL', 'SQL', 'STARTING', 'UNDO', 'UNLOCK', 'UNSIGNED', 'USAGE', 'USE', 'WHILE', 'WRITE', 'XOR', 'ZEROFILL'].map(w => w.toLowerCase()));
for (const w of ['begin', 'commit', 'rollback', 'start', 'transaction', 'savepoint', 'schema', 'view', 'if', 'truncate']) DB_RESERVED.delete(w);

const DB_LEX = {
  mysql: /(\s+)|(--(?=\s|$)[^\n]*|#[^\n]*|\/\*[^]*?(?:\*\/|$))|('(?:[^'\\]|\\[^]|'')*'?|"(?:[^"\\]|\\[^]|"")*"?)|(`(?:[^`]|``)*`?)|([A-Za-z_$\u0080-\uffff][\w$\u0080-\uffff]*)|(\d[\w.]*)|([^])/g,
  postgres: /(\s+)|(--[^\n]*|\/\*[^]*?(?:\*\/|$))|([eE]'(?:[^'\\]|\\[^]|'')*'?|'(?:[^']|'')*'?|(\$[A-Za-z_\u0080-\uffff]?[\w\u0080-\uffff]*\$)[^]*?(?:\4|$))|("(?:[^"]|"")*"?)|([A-Za-z_\u0080-\uffff][\w$\u0080-\uffff]*)|(\d[\w.]*)|([^])/g,
};
function dbLex(eng, text) {
  const out = [], names = eng === 'mysql' ? ['ws', 'com', 'str', 'id', 'word', 'num', 'p'] : ['ws', 'com', 'str', null, 'id', 'word', 'num', 'p'];
  for (const m of text.matchAll(DB_LEX[eng])) { let k = 'p'; for (let i = 0; i < names.length; i++) if (names[i] && m[i + 1] !== undefined) { k = names[i]; break; } out.push({ k, s: m[0], i: m.index }); }
  return out;
}

// ---------- подсказки ----------
const dbNames = {}; // «mysql/shop» → [{ s, t, c }]
const dbUnq = s => /^[`"]/.test(s) ? s.slice(1, -1).replace(/``|""/g, x => x[0]) : s;
function dbComplete(eng, names, text, pos) {
  const toks = dbLex(eng, text), here = toks.findIndex(t => t.i < pos && t.i + t.s.length >= pos);
  const inside = toks[here]; if (inside && (inside.k === 'com' || (inside.k === 'str' && (pos < inside.i + inside.s.length || inside.s.length < 2 || inside.s.at(-1) !== inside.s.replace(/^e/i, '')[0])))) return [];
  const word = /[\w$\u0080-\uffff]*$/.exec(text.slice(0, pos))[0], low = word.toLowerCase();
  let a = here < 0 ? 0 : here, b = a; while (a > 0 && toks[a - 1].s !== ';') a--; while (b < toks.length && toks[b].s !== ';') b++;
  const st = toks.slice(a, b).filter(t => t.k !== 'ws' && t.k !== 'com'), before = st.filter(t => t.i + t.s.length <= pos - word.length);
  const isName = t => t && (t.k === 'id' || t.k === 'word'), eq = (x, y) => x.toLowerCase() === y.toLowerCase(), find = n => names.find(x => x.t === n) || names.find(x => eq(x.t, n));
  const used = []; // таблицы запроса и их псевдонимы
  st.forEach((t, i) => {
    if (t.k !== 'word' || !/^(FROM|JOIN|UPDATE|INTO|TABLE)$/i.test(t.s)) return;
    for (let j = i + 1; isName(st[j]); j++) {
      let n = dbUnq(st[j].s); if (st[j + 1] && st[j + 1].s === '.' && isName(st[j + 2])) { n = dbUnq(st[j + 2].s); j += 2; }
      if (st[j + 1] && /^AS$/i.test(st[j + 1].s)) j++;
      const al = isName(st[j + 1]) && !DB_RESERVED.has(st[j + 1].s.toLowerCase()) ? dbUnq(st[++j].s) : n, x = find(n);
      if (x) used.push({ al, x });
      if (!st[j + 1] || st[j + 1].s !== ',') break; j++;
    }
  });
  const prev = before.at(-1), out = [], seen = new Set();
  const add = (label, kind, detail, ins) => { const k = kind + label; if (!seen.has(k) && (!low || label.toLowerCase().includes(low))) { seen.add(k); out.push({ label, kind, detail, insert: ins || label }); } };
  const cols = (x, d) => x.c.forEach(c => add(c, 'col', d || x.t, dbQuote(eng, c)));
  if (prev && prev.s === '.') {
    const q = before.at(-2); if (!isName(q)) return [];
    const n = dbUnq(q.s), u = used.find(u => eq(u.al, n)), x = u ? u.x : find(n);
    if (x) cols(x); else names.filter(y => y.s && eq(y.s, n)).forEach(y => add(y.t, 'table', y.s, dbQuote(eng, y.t)));
  } else {
    const wantTable = prev && /^(FROM|JOIN|UPDATE|INTO|TABLE|TRUNCATE|DESCRIBE)$/i.test(prev.s) || (prev && prev.s === ',' && /^(FROM)$/i.test((before.filter(t => t.k === 'word' && /^(SELECT|FROM|WHERE|ORDER|GROUP|SET)$/i.test(t.s)).at(-1) || { s: '' }).s));
    const tables = () => names.forEach(x => add(x.t, 'table', x.s && x.s !== 'public' ? x.s : 'таблица', dbName(eng, { schema: x.s, name: x.t })));
    if (wantTable) { tables(); if (names.length) return dbRank(out, low); }
    used.forEach(u => { cols(u.x); if (!eq(u.al, u.x.t)) add(u.al, 'table', u.x.t); });
    if (!wantTable) tables();
    if (low) { [...DB_WORDS, ...DB_WORDS_OF[eng]].forEach(w => add(w, 'word', '')); DB_FUNCS[eng].forEach(w => add(w, 'fn', 'функция', w + '(')); }
  }
  return dbRank(out, low);
}
const dbRank = (l, low) => { const kind = { col: 0, table: 1, word: 2, fn: 3 }, start = x => x.label.toLowerCase().startsWith(low) ? 0 : 1; return low ? l.map((x, i) => [x, i]).sort(([a, i], [b, j]) => start(a) - start(b) || kind[a.kind] - kind[b.kind] || i - j).map(x => x[0]).filter(x => x.label.toLowerCase() !== low || x.insert !== x.label) : l; };

// ---------- оформление ----------
function dbFormat(eng, text) {
  const key = s => dbLex(eng, s).filter(t => t.k !== 'ws').map(t => t.k === 'word' ? t.s.toLowerCase() : t.s.trimEnd()).join('\u0001');
  const known = new Set([...DB_WORDS, ...DB_WORDS_OF[eng]]), toks = dbLex(eng, text), parts = [[]];
  let blanks = 0;
  for (const t of toks) { if (t.k === 'ws') { blanks = (t.s.match(/\n/g) || []).length; continue; } parts.at(-1).push({ ...t, nl: blanks }); blanks = 0; if (t.s === ';') parts.push([]); }
  const one = l => {
    const code = l.filter(t => t.k !== 'com'), head = code.slice(0, 6).map(t => t.s.toUpperCase());
    if (/^(DO|DECLARE)$/.test(head[0]) || (head[0] === 'CREATE' && head.some(w => /^(PROCEDURE|FUNCTION|TRIGGER|EVENT)$/.test(w))) || /DELIMITER/i.test(text)) return null;
    let out = '', inList = false, between = false; const stack = [], pads = [''], ind = () => pads.at(-1), lead = () => /^ */.exec(out.slice(out.lastIndexOf('\n') + 1))[0];
    const nl = (x = 0) => { out = out.trimEnd(); if (out) out += '\n' + ind() + '  '.repeat(x); };
    const join = /^(LEFT|RIGHT|INNER|FULL|CROSS|NATURAL|STRAIGHT_JOIN|JOIN)$/;
    l.forEach((t, i) => {
      const w = t.k === 'word' ? t.s.toUpperCase() : t.s, p = l[i - 1], pw = p ? (p.k === 'word' ? p.s.toUpperCase() : p.s) : '', n = l[i + 1], nw = n ? n.s.toUpperCase() : '';
      const txt = t.k === 'word' && known.has(w) && pw !== '.' && nw !== '.' ? w : t.s, fn = stack.length > 0 && !stack.at(-1).sub;
      if (t.k === 'com') { if (t.nl && out) nl(inList ? 1 : 0); else if (out && !/\s$/.test(out)) out += ' '; out += t.s.trimEnd(); if (/^(--|#)/.test(t.s)) nl(inList ? 1 : 0); return; }
      if (t.k === 'word' && pw !== '.' && !fn) {
        if (/^(SELECT|FROM|WHERE|HAVING|LIMIT|OFFSET|UNION|INTERSECT|EXCEPT|VALUES|RETURNING|SET|WINDOW)$/.test(w) && !(w === 'VALUES' && pw === '=') && !(w === 'SET' && /^(CHARACTER|ALTER|UPDATE|DELETE)$/.test(pw)) || (/^(GROUP|ORDER)$/.test(w) && nw === 'BY') || (w === 'ON' && /^(DUPLICATE|CONFLICT)$/.test(nw))) { if (!(w === 'SELECT' && pw === '(')) nl(); inList = /^(SELECT|SET)$/.test(w); }
        else if (join.test(w) && !join.test(pw) && pw !== 'OUTER' && nw !== '(') { nl(); inList = false; } else if (/^(AND|OR)$/.test(w)) { if (between && w === 'AND') between = false; else nl(1); } else if (/^(WHEN|ELSE)$/.test(w)) nl(inList ? 2 : 1); else if (w === 'END') nl(1);
        if (w === 'BETWEEN') between = true;
      }
      if (w === ']') stack.pop(); if (w === ')') { const k = stack.pop(); if (k && k.sub) { pads.pop(); out = out.trimEnd() + '\n' + k.at; inList = k.list; } }
      const tight = !out || /[\s(.]$/.test(out) || /^[,;).]$/.test(w) || (w === '(' && p && (p.k === 'word' || p.k === 'id') && !known.has(pw)) || (w === '(' && DB_FUNCS[eng].some(f => f.toUpperCase() === pw)) || (pw === ':' && p.i + 1 === t.i) || (w === ':' && n && n.s === ':' && n.i === t.i + 1) || (p && p.i + 1 === t.i && pw === '-' && i > 1 && l[i - 2].s === '-') || (w === '[') || (pw === '[') || w === ']' || (p && p.i + p.s.length === t.i && /^[^\w\s'"`]+$/.test(pw + w) && (w !== '-' || pw === '-') && !/[(),;]/.test(pw + w)) || (/^[-+@$:]$/.test(pw) && p.i + 1 === t.i && (i < 2 || /[(,=<>]$/.test(l[i - 2].s) || (l[i - 2].k === 'word' && known.has(l[i - 2].s.toUpperCase())) || pw === '@' || pw === ':'));
      out += (tight ? '' : ' ') + txt;
      if (w === '(') { const sub = /^(SELECT|WITH)$/.test(nw); const at = lead(); stack.push({ sub, at, list: inList }); if (sub) { pads.push(at + '  '); nl(); inList = false; } } else if (w === '[') stack.push({});
      if (w === ',' && !fn && inList) nl(1);
      if (w === 'SELECT' && !/^(DISTINCT|ALL)$/.test(nw) && l.slice(i).findIndex(x => x.s === ',') > 0 && l.slice(i).findIndex(x => x.s === ',') < (l.slice(i).findIndex(x => /^FROM$/i.test(x.s)) + 1 || 1e9)) nl(1);
    });
    return out.trim();
  };
  const res = []; for (const l of parts) { if (!l.length) continue; const f = one(l); if (f == null) return text; res.push(f); }
  const out = res.join('\n\n') + '\n';
  return key(out) === key(text) ? out : text; // оформление не должно менять сам запрос
}

// ---------- планы ----------
// Узел: { name, what, rows, real, cost, ms, warn: [], more: [], kids: [] }
function dbPlanTree(eng, texts) {
  const text = texts.join('\n');
  if (eng === 'postgres') {
    const top = JSON.parse(text)[0];
    const walk = p => {
      const loops = p['Actual Loops'] || 1, n = { name: p['Node Type'] + (p['Join Type'] && p['Join Type'] !== 'Inner' ? ' ' + p['Join Type'] : ''), what: [p['Relation Name'] || p['CTE Name'] || p['Function Name'], p['Index Name'] ? 'индекс ' + p['Index Name'] : ''].filter(Boolean).join(' · '), rows: p['Plan Rows'], real: p['Actual Rows'] == null ? null : p['Actual Rows'] * loops, cost: p['Total Cost'], ms: p['Actual Total Time'] == null ? null : p['Actual Total Time'] * loops, warn: [], more: [], kids: (p.Plans || []).map(walk) };
      for (const k of ['Filter', 'Index Cond', 'Hash Cond', 'Merge Cond', 'Join Filter', 'Recheck Cond', 'Sort Key', 'Group Key', 'Sort Method', 'Rows Removed by Filter', 'Heap Fetches', 'Workers Launched']) if (p[k] != null) n.more.push(k + ': ' + [].concat(p[k]).join(', '));
      if (p['Shared Read Blocks']) n.more.push('прочитано с диска: ' + fmtBytes(p['Shared Read Blocks'] * 8192));
      if (p['Node Type'] === 'Seq Scan' && p['Plan Rows'] + (p['Rows Removed by Filter'] || 0) > 10000) n.warn.push('читает таблицу целиком');
      if (/external/i.test(p['Sort Method'] || '') || p['Temp Written Blocks']) n.warn.push('не хватило памяти: временные файлы на диске');
      if (n.real != null && Math.max(n.real, 1) / Math.max(p['Plan Rows'] * loops, 1) > 20) n.warn.push('строк намного больше, чем ожидал планировщик');
      return n;
    };
    return { root: walk(top.Plan), total: top['Execution Time'], plan: top['Planning Time'] };
  }
  if (/^\s*->/.test(text)) { // MySQL EXPLAIN ANALYZE — дерево текстом
    const root = { kids: [] }, st = [[-1, root]];
    for (const line of text.split('\n')) {
      const m = /^(\s*)-> (.*)$/.exec(line); if (!m) continue;
      const c = /\(cost=([\d.e+]+)(?:\.\.[\d.e+]+)? rows=([\d.e+]+)\)/.exec(m[2]), a = /\(actual time=([\d.]+)\.\.([\d.]+) rows=([\d.e+]+) loops=(\d+)\)/.exec(m[2]);
      const n = { name: m[2].replace(/\s*\((cost|actual|never)[^)]*\)/g, '').trim(), what: '', cost: c ? +c[1] : null, rows: c ? +c[2] : null, real: a ? +a[3] * a[4] : null, ms: a ? +a[2] * a[4] : null, warn: [], more: /never executed/.test(m[2]) ? ['не выполнялся'] : [], kids: [] };
      if (/^Table scan on (?!<)/.test(n.name) && (n.real || n.rows) > 10000) n.warn.push('читает таблицу целиком');
      while (st.at(-1)[0] >= m[1].length) st.pop();
      st.at(-1)[1].kids.push(n); st.push([m[1].length, n]);
    }
    return { root: root.kids.length === 1 ? root.kids[0] : { name: 'План', warn: [], more: [], kids: root.kids } };
  }
  const ACCESS = { ALL: 'полный просмотр', index: 'весь индекс', range: 'диапазон индекса', ref: 'по индексу', eq_ref: 'по ключу', const: 'одна строка', system: 'одна строка', fulltext: 'полнотекстовый индекс', index_merge: 'несколько индексов', ref_or_null: 'по индексу и NULL', unique_subquery: 'по ключу', index_subquery: 'по индексу' };
  const NAMES = { query_block: 'Запрос', nested_loop: 'Вложенный цикл', ordering_operation: 'Сортировка', grouping_operation: 'Группировка', duplicates_removal: 'Удаление повторов', filesort: 'Сортировка', temporary_table: 'Временная таблица', read_sorted_file: 'Чтение отсортированного', union_result: 'Объединение', materialized: 'Временный результат', materialized_from_subquery: 'Временный результат', 'block-nl-join': 'Соединение через буфер', window: 'Оконные функции', windowing: 'Оконные функции', buffer_result: 'Буфер', attached_subqueries: 'Подзапросы', subqueries: 'Подзапросы', query_specifications: 'Части объединения', having_subqueries: 'Подзапросы HAVING', optimized_away_subqueries: 'Подзапросы', select_list_subqueries: 'Подзапросы' };
  const num = v => v == null ? null : +v;
  const walk = (key, v) => {
    if (Array.isArray(v)) { const kids = v.flatMap(x => Object.entries(x).filter(([, y]) => y && typeof y === 'object').map(([k, y]) => walk(k, y))); return kids.length === 1 && key !== 'nested_loop' ? kids[0] : { name: NAMES[key] || key, warn: [], more: [], kids }; }
    const c = v.cost_info || {}, n = { name: NAMES[key] || key, what: '', cost: num(c.prefix_cost || c.query_cost || v.cost || c.sort_cost), rows: num(v.rows_examined_per_scan || v.rows), real: v.r_rows == null ? null : v.r_rows * (v.r_loops || 1), ms: num(v.r_total_time_ms), warn: [], more: [], kids: [] };
    if (v.table_name) {
      n.name = 'Таблица ' + v.table_name; n.what = [ACCESS[v.access_type] || v.access_type, v.key ? 'индекс ' + v.key : ''].filter(Boolean).join(' · ');
      if (v.access_type === 'ALL' && Math.max(n.rows || 0, n.real || 0) > 10000) n.warn.push('читает таблицу целиком');
      if (v.filtered != null && v.filtered < 100) n.more.push('подходит ' + (+v.filtered).toFixed(1) + '% строк');
      if (v.attached_condition) n.more.push('условие: ' + v.attached_condition);
      if (v.possible_keys && !v.key) n.more.push('возможные индексы: ' + v.possible_keys.join(', '));
    }
    if (v.sort_key) n.more.push('порядок: ' + v.sort_key);
    if (v.using_temporary_table) n.warn.push('временная таблица'); if (v.r_sort_mode && v.r_sort_passes) n.warn.push('сортировка на диске');
    for (const [k, y] of Object.entries(v)) if (y && typeof y === 'object' && !/^(cost_info|possible_keys|used_key_parts|used_columns|ref|key_length|r_engine_stats|partitions|index_merge)$/.test(k)) { const x = walk(k, y); if (x.kids.length || x.rows != null || x.what || x.ms != null) n.kids.push(x); }
    return n;
  };
  const js = JSON.parse(text), root = walk('query_block', js.query_block || js);
  return { root, total: (js.query_block || {}).r_total_time_ms };
}
function dbPlanView(eng, texts) {
  let p; try { p = dbPlanTree(eng, texts); } catch (e) { return dbCode(texts.join('\n')); }
  const measure = n => n.ms != null ? n.ms : n.cost, all = [], own = n => { const m = measure(n); all.push(n); n.kids.forEach(own); if (m != null) n.own = Math.max(0, m - (eng === 'mysql' && n.name.startsWith('Таблица') ? 0 : n.kids.reduce((s, k) => s + (measure(k) || 0), 0))); }; own(p.root);
  const most = all.filter(n => n.own > 0 && !(n === p.root && n.kids.length)).sort((a, b) => b.own - a.own)[0], sum = all.reduce((s, n) => s + (n.own || 0), 0), fx = v => dbNum(v >= 100 ? Math.round(v) : +v.toFixed(2));
  const node = n => h('li', {}, h('div', { class: 'db-plan-n' + (n === most && all.length > 1 ? ' peak' : '') }, h('div', { class: 'row' }, h('b', {}, n.name), n.what ? h('span', {}, n.what) : null, n === most && all.length > 1 ? badge('самый дорогой шаг', 'warn') : null, n.warn.map(w => badge(w, 'err'))),
    h('div', { class: 'muted small' }, [n.real != null ? 'строк ' + dbNum(Math.round(n.real)) + (n.rows != null ? ` (ожидалось ${dbNum(Math.round(n.rows))})` : '') : n.rows != null ? 'строк ≈ ' + dbNum(Math.round(n.rows)) : '', n.ms != null ? fx(n.ms) + ' мс' : '', n.cost != null ? 'цена ' + fx(n.cost) : '', n.own && sum ? Math.round(n.own / sum * 100) + '% работы' : ''].filter(Boolean).join(' · ')),
    n.more.length ? h('div', { class: 'small mono wrap' }, n.more.map(x => h('div', {}, x))) : null), n.kids.length ? h('ul', {}, n.kids.map(node)) : null);
  return h('div', { class: 'db-plan' }, p.total != null ? h('p', { class: 'muted small' }, 'Выполнение: ' + fx(+p.total) + ' мс' + (p.plan != null ? ', планирование: ' + fx(p.plan) + ' мс' : '')) : null, h('ul', {}, node(p.root)), h('details', {}, h('summary', { class: 'small muted' }, 'Исходный план'), dbCode(texts.join('\n'))));
}

// ---------- состояние ----------
const dbHist = {
  get: () => { try { return JSON.parse(localStorage.getItem('gsp-db-hist')) || []; } catch (e) { return []; } },
  put(x) { if (dbPrefs.get().noHist || x.sql.length > 20000) return; const l = this.get().filter(y => !(y.sql === x.sql && y.db === x.db && (y.c || y.eng) === x.c)); l.unshift(x); while (l.length > 200) l.pop(); this.set(l); },
  set(l) { while (l.length >= 0) try { localStorage.setItem('gsp-db-hist', JSON.stringify(l)); return; } catch (e) { if (!l.length) return; l.length = Math.floor(l.length / 2); } },
};
// Вкладки живут, пока открыта панель; тексты переживают и перезагрузку страницы.
const dbTabs = {
  all: null, n: 0,
  load() { if (this.all) return this.all; let l = []; try { l = JSON.parse(localStorage.getItem('gsp-db-sql')) || []; } catch (e) { /* повреждено */ } this.all = l.filter(t => t && DB_ENG[t.eng]).map(t => ({ id: ++this.n, eng: t.eng, c: String(t.c || t.eng), db: String(t.db || ''), name: String(t.name || ''), text: String(t.text || ''), last: t.last })); return this.all; },
  save() { try { localStorage.setItem('gsp-db-sql', JSON.stringify(this.all.map(t => ({ eng: t.eng, c: t.c, db: t.db, name: t.name, text: t.text.slice(0, 200000), last: t.last })))); } catch (e) { /* нет места */ } },
  add({ eng, c }, db, text = '') { const used = new Set(this.all.map(t => t.name)); let i = 1; while (used.has('Запрос ' + i)) i++; const t = { id: ++this.n, eng, c, db, name: 'Запрос ' + i, text }; this.all.push(t); return t; },
};
addEventListener('beforeunload', e => { if ((dbTabs.all || []).some(t => t.tx || t.busy)) e.preventDefault(); });
async function dbStream(path, body, on, signal) {
  const r = await fetch('/api' + path, { method: 'POST', credentials: 'same-origin', headers: { 'X-Requested-With': 'gsp', 'Content-Type': 'application/json' }, body: JSON.stringify(body), signal });
  if (!/ndjson/.test(r.headers.get('Content-Type') || '')) { const d = await r.json().catch(() => null); if (r.status === 401) { ME = null; renderLogin(); } if (!r.ok) { const e = new Error((d && d.error) || 'HTTP ' + r.status); e.data = d; throw e; } return d; }
  const rd = r.body.getReader(), dec = new TextDecoder(); let buf = '';
  for (;;) { const { value, done } = await rd.read(); buf += done ? dec.decode() : dec.decode(value, { stream: true }); const l = buf.split('\n'); buf = l.pop(); for (const s of l) if (s) on(JSON.parse(s)); if (done) break; }
  return null;
}

// ---------- страница ----------
let dbMono = false;
function dbMonaco(mono) {
  if (dbMono) return; dbMono = true;
  const K = mono.languages.CompletionItemKind, kinds = { col: K.Field, table: K.Struct, word: K.Keyword, fn: K.Function };
  for (const lang of ['mysql', 'pgsql']) mono.languages.registerCompletionItemProvider(lang, { triggerCharacters: ['.', ' '], provideCompletionItems(model, pos, c) {
    const t = (dbTabs.all || []).find(x => x.model === model); if (!t) return { suggestions: [] };
    const off = model.getOffsetAt(pos), text = model.getValue();
    if (c.triggerCharacter === ' ' && !/\b(from|join|update|into|table)\s$/i.test(text.slice(Math.max(0, off - 12), off))) return { suggestions: [] };
    const w = /[\w$\u0080-\uffff]*$/.exec(text.slice(0, off))[0], range = { startLineNumber: pos.lineNumber, endLineNumber: pos.lineNumber, startColumn: pos.column - w.length, endColumn: pos.column };
    return { suggestions: dbComplete(t.eng, dbNames[t.c + '/' + t.db] || [], text, off).slice(0, 400).map((x, i) => ({ label: { label: x.label, description: x.detail }, kind: kinds[x.kind], insertText: x.insert, filterText: x.label, sortText: String(i).padStart(4, '0'), range })) };
  } });
}

async function dbSqlPage(ctx, cur) {
  const eng = ctx.eng, base = `/dbx/${ctx.c}`, all = dbTabs.load(), pg = eng === 'postgres';
  const mine = () => all.filter(t => t.c === ctx.c);
  let tab, ed = null, light = null, mono = null, grid = null, gone = false, shown = 0;
  if (cur.query && typeof cur.query.sql === 'string') { // из таблицы или закладки: только подставляем, выполняет человек
    const text = cur.query.sql.slice(0, 200000); tab = mine().find(t => t.db === cur.db && t.text === text) || mine().find(t => t.db === cur.db && !t.text.trim()) || dbTabs.add(ctx, cur.db); tab.text = text; history.replaceState(null, '', '#' + dbHash(ctx.c, { db: cur.db, page: 'sql' }));
  } else tab = mine().filter(t => t.db === cur.db).sort((a, b) => (b.last || 0) - (a.last || 0))[0] || dbTabs.add(ctx, cur.db);
  const ib = (name, label, run) => h('button', { class: 'iconbtn', title: label, 'aria-label': label, onclick: run }, icon(name, 18));
  const strip = h('div', { class: 'db-strip', role: 'tablist' }), host = h('div', { class: 'db-ed' }), txbar = h('div'), out = h('div', { class: 'db-out' }), grip = h('div', { class: 'db-vgrip', title: 'Высота редактора' });
  const runBtn = h('button', { class: 'primary', title: 'Запрос под курсором или выделенное (Ctrl+Enter)', onclick: () => run('one') }, icon('play', 15), h('span', {}, 'Выполнить'));
  const allBtn = h('button', { title: 'Все запросы по порядку (Ctrl+Shift+Enter)', onclick: () => run('all') }, 'Всё'), stopBtn = h('button', { class: 'danger hidden', onclick: guard(() => api('POST', `${base}/sessions/${tab.sid}/cancel`)) }, 'Остановить');
  const planBtn = h('button', { title: 'План запроса', onclick: e => fmMenu('План запроса', [{ label: 'Как сервер выполнит запрос', run: () => run('one', { explain: 'plan' }) }, { label: 'Выполнить и замерить', run: () => run('one', { explain: 'analyze' }) }], fmUnder(e.currentTarget)) }, 'План');
  const ro = h('span', { class: 'db-ro hidden' }, 'только чтение');
  const bar = h('div', { class: 'db-tools' }, h('div', { class: 'row' }, runBtn, allBtn, stopBtn, planBtn, ro), h('div', { class: 'row' }, ib('star', 'Закладки', guard(openMarks)), ib('clock', 'История', historyBox), ib('wand', 'Оформить запрос', pretty), ib('dots', 'Настройки', settings)));
  const card = h('div', { class: 'card db-card db-sql' }, strip, bar, host, grip, txbar, out);
  const el = h('div', {}, dbTrail(ctx, cur), cur.db ? dbPages(ctx, cur) : null, card);
  const desk = () => ideDevice() === 'desktop' ? dbPrefs.get().sqlEd !== 'light' : dbPrefs.get().sqlEd === 'code';

  // ---------- редактор ----------
  const names = () => dbNames[ctx.c + '/' + tab.db] || [];
  async function learn() { const k = ctx.c + '/' + tab.db; if (!tab.db || dbNames[k]) return; dbNames[k] = []; try { dbNames[k] = await api('GET', base + '/names?' + dbQ({ db: tab.db })); } catch (e) { delete dbNames[k]; } }
  const text = () => ed ? tab.model.getValue() : light ? light.get() : tab.text;
  const keep = () => { tab.text = text(); if (ed) tab.view = ed.saveViewState(); clearTimeout(tab.tm); tab.tm = setTimeout(() => dbTabs.save(), 400); };
  async function mount() {
    if (desk()) {
      if (!mono) { host.replaceChildren(h('p', { class: 'muted ide-wait' }, 'Загружаю редактор…')); try { mono = await loadMonaco(); dbMonaco(mono); } catch (e) { toast(e.message, true); mono = null; } if (gone) return; }
      if (mono) {
        light = null;
        if (!ed) {
          const box = h('div', { class: 'db-code-ed' }); host.replaceChildren(box);
          ed = mono.editor.create(box, { model: null, automaticLayout: true, fontSize: 14, theme: document.documentElement.dataset.theme === 'dark' ? 'vs-dark' : 'vs', minimap: { enabled: false }, scrollBeyondLastLine: false, fixedOverflowWidgets: true, wordBasedSuggestions: 'off', padding: { top: 8 }, lineNumbersMinChars: 3, renderLineHighlight: 'line', quickSuggestions: true });
          ed.addAction({ id: 'gsp-run', label: 'Выполнить запрос под курсором', keybindings: [mono.KeyMod.CtrlCmd | mono.KeyCode.Enter], contextMenuGroupId: 'navigation', run: () => run('one') });
          ed.addAction({ id: 'gsp-all', label: 'Выполнить всё', keybindings: [mono.KeyMod.CtrlCmd | mono.KeyMod.Shift | mono.KeyCode.Enter], contextMenuGroupId: 'navigation', run: () => run('all') });
          ed.onDidChangeModelContent(() => { if (!gone) { keep(); mono.editor.setModelMarkers(tab.model, 'gsp', []); } });
        }
        if (!tab.model || tab.model.isDisposed()) { tab.model = mono.editor.createModel(tab.text, pg ? 'pgsql' : 'mysql'); tab.model.setEOL(mono.editor.EndOfLineSequence.LF); }
        ed.setModel(tab.model); if (tab.view) ed.restoreViewState(tab.view); ed.focus(); return;
      }
    }
    if (ed) { ed.dispose(); ed = null; }
    light = codeEditor(tab.text, { tall: true, lang: 'sql', suggest: (s, p) => { const r = dbComplete(eng, names(), s, p), w = /[\w$\u0080-\uffff]*$/.exec(s.slice(0, p))[0]; return w || /[.\s]$/.test(s.slice(0, p)) ? r.slice(0, 8).map(x => x.insert) : []; }, keys: ['SELECT ', '* ', 'FROM ', 'WHERE ', "'", pg ? '"' : '`', '=', '(', ')', ',', ';', '%'] });
    light.onChange(keep); host.replaceChildren(light.el);
    light.ta.addEventListener('keydown', e => { if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); run(e.shiftKey ? 'all' : 'one'); } });
    if (ideDevice() === 'desktop') light.ta.focus();
  }
  // Что выполнить: выделение, запрос под курсором или весь текст
  function piece(mode) {
    const s = text(); let a, b;
    if (ed) { const x = ed.getSelection(); a = tab.model.getOffsetAt(x.getStartPosition()); b = tab.model.getOffsetAt(x.getEndPosition()); } else { a = light.ta.selectionStart; b = light.ta.selectionEnd; }
    if (mode === 'all') return { text: s, line: 1 };
    if (b > a && s.slice(a, b).trim()) return { text: s.slice(a, b), line: s.slice(0, a).split('\n').length };
    return { text: s, line: 1, cursor: [...s.slice(0, a)].length };
  }
  function mark(line, msg) {
    if (ed && tab.model) { const n = Math.min(line, tab.model.getLineCount()); mono.editor.setModelMarkers(tab.model, 'gsp', [{ startLineNumber: n, endLineNumber: n, startColumn: 1, endColumn: tab.model.getLineMaxColumn(n), message: msg, severity: mono.MarkerSeverity.Error }]); ed.revealLineInCenterIfOutsideViewport(n); } else if (light) { const y = scrollY; light.markError(line); scrollTo(0, y); }
  }
  async function pretty() {
    const s = text(), f = dbFormat(eng, s); if (f === s) return toast('Оформлять нечего или запрос слишком необычный');
    if (ed) { ed.pushUndoStop(); ed.executeEdits('gsp', [{ range: tab.model.getFullModelRange(), text: f }]); ed.pushUndoStop(); } else light.set(f);
  }

  // ---------- выполнение ----------
  async function session() { if (!tab.sid) { const t = tab; t.sid = (await api('POST', base + '/sessions', { db: t.db })).id; } return tab.sid; }
  const editsLost = () => (tab.results || []).some(r => r.id && dbPending.has(r.id));
  async function run(mode, extra = {}) {
    const t = tab; if (t.busy) return;
    const p = piece(mode); if (!p.text.trim()) return toast('Напишите запрос', true);
    if (editsLost() && !extra.force) return confirmBox('В результате остались непримененные правки. Выполнить новый запрос и потерять их?', () => { (t.results || []).forEach(r => dbPending.delete(r.id)); setTimeout(() => run(mode, { ...extra, force: true })); }, 'Выполнить');
    await exec(t, { ...p, ...extra });
  }
  async function exec(t, p) {
    const pr = dbPrefs.get(), body = { text: p.text, line: p.line, cursor: p.cursor, explain: p.explain, params: p.params, confirm: p.confirm, readonly: !!pr.sqlRO, continue: !!pr.sqlGo, timeout: pr.sqlTime || 60 };
    delete body.force; t.busy = Date.now(); t.last = Date.now(); drawBar(); if (light) light.markError(0); if (ed) mono.editor.setModelMarkers(t.model, 'gsp', []);
    const res = []; let r = null, again = false;
    try {
      const had = !!t.sid, wasTx = t.tx; await session();
      const on = e => {
        if (e.t === 'start') { r = { sql: e.sql, line: e.line, sets: [], explain: p.explain }; res.push(r); } else if (e.t === 'cols') r.sets.push({ columns: e.columns, table: e.table, key: e.key, rows: [], keys: [] }); else if (e.t === 'rows') { const s = r.sets.at(-1); s.rows.push(...e.rows); if (e.keys) s.keys.push(...e.keys); }
        else if (e.t === 'end') { r.end = e; if (r.sets.length) r.sets.at(-1).more = e.more; } else if (e.t === 'error') { r.err = e; if (e.closed) { t.sid = null; t.tx = ''; } } else if (e.t === 'done') { t.tx = e.tx || ''; t.dbNow = e.db; }
      };
      let d;
      try { d = await dbStream(`${base}/sessions/${t.sid}/run`, body, on); } catch (e) {
        if (!(e.data && e.data.closed)) throw e;
        t.sid = null; t.tx = '';
        if (wasTx) throw new Error('Сеанс закрыт, незавершённая транзакция откачена. Выполните запросы заново.');
        if (!had) throw e; again = true;
      }
      if (d && d.ask) { t.busy = 0; if (t === tab) drawBar(); return ask(t, p, d.ask); }
      if (!again) {
        t.results = res; t.pick = Math.max(0, res.findIndex(x => x.err)); if (!res.some(x => x.err)) t.pick = Math.max(0, res.length - 1);
        const bad = res.find(x => x.err), sum = res.reduce((s, x) => s + ((x.end || x.err || {}).ms || 0), 0);
        const st = p.cursor != null && res[0] ? res[0].sql : p.text.trim(); dbHist.put({ t: Date.now(), eng, c: ctx.c, db: t.db, sql: st, ms: Math.round(sum), bad: bad ? 1 : undefined });
        if (/\b(create|alter|drop|rename|truncate)\b/i.test(p.text)) { delete dbNames[ctx.c + '/' + t.db]; learn(); ctx.tree.forget(t.db); if (ctx.tree.isOpen(t.db)) ctx.tree.load(t.db).then(() => !gone && ctx.tree.draw()).catch(() => { }); }
        if (t === tab && !gone) { drawOut(); if (bad) mark(bad.err.line, bad.err.error); }
      }
    } catch (e) { if (t === tab && !gone) { t.results = null; out.replaceChildren(h('div', { class: 'err-box db-err' }, e.message)); } else toast(e.message, true); } finally { t.busy = 0; if (!gone) { drawBar(); drawStrip(); } }
    if (again) return exec(t, p);
  }
  function ask(t, p, a) {
    if (a.params) {
      const old = t.vals || (t.vals = {}), xs = a.params.map(n => { const x = h('input', { autocapitalize: 'none', autocomplete: 'off' }); x.value = old[n] || ''; return [n, x]; });
      const m = modal('Параметры запроса', h('div', {}, xs.map(([n, x]) => field(':' + n, x)), h('p', { class: 'muted small' }, "NULL подставится как NULL." + (pg ? '' : " Число — как число; чтобы передать его строкой, возьмите в кавычки: '007'."))), [{ label: 'Отмена' }, { label: 'Выполнить', primary: true, onclick: () => { const v = {}; for (const [n, x] of xs) v[n] = old[n] = x.value; setTimeout(() => exec(t, { ...p, params: { ...p.params, ...v } })); } }]);
      m.el.addEventListener('keydown', e => { if (e.key === 'Enter' && e.target.tagName === 'INPUT') { e.preventDefault(); m.el.querySelector('.foot .primary').click(); } });
      return;
    }
    const m = modal('Проверьте запрос', h('div', {}, a.danger.slice(0, 20).map(d => h('div', { class: 'gap-b' }, h('p', {}, d.why + '.'), h('pre', { class: 'log' }, d.sql))), a.danger.length > 20 ? h('p', { class: 'muted' }, 'и ещё ' + (a.danger.length - 20)) : null, t.tx ? h('p', { class: 'muted small' }, 'Транзакция открыта: изменения данных можно будет отменить через ROLLBACK' + (pg ? '.' : ', изменения структуры — нет.')) : null), [{ label: 'Отмена' }, { label: 'Выполнить', primary: true, onclick: () => { setTimeout(() => exec(t, { ...p, confirm: true })); } }]);
    m.el.querySelector('.foot .primary').classList.add('danger');
  }

  // ---------- результаты ----------
  const PL = (n, a, b, c) => dbNum(n) + ' ' + fmPlural(n, a, b, c).split(' ').slice(1).join(' ');
  const title = r => { const v = (/^[\s(]*(\w+)/.exec(r.sql.replace(/^(\s*(--[^\n]*\n|\/\*[^]*?\*\/))+/, '')) || [0, 'SQL'])[1].toUpperCase(); return v + (r.err ? '' : r.sets.length ? ' · ' + dbNum(r.sets.reduce((s, x) => s + x.rows.length, 0)) + (r.end && r.end.more ? '+' : '') : r.end && r.end.affected != null ? ' · ' + dbNum(r.end.affected) : ''); };
  function drawOut() {
    if (grid) { grid.leave(); grid = null; }
    const l = tab.results; if (!l) return out.replaceChildren(h('p', { class: 'muted small db-hint' }, ideDevice() === 'desktop' ? 'Ctrl+Enter — запрос под курсором, Ctrl+Shift+Enter — всё подряд.' : 'Выполняется запрос, в котором стоит курсор.'));
    const r = l[tab.pick] || l[0], kids = [];
    if (!r) return out.replaceChildren();
    if (l.length > 1) kids.push(revealTab(h('div', { class: 'db-res' }, l.slice(0, 200).map((x, i) => h('button', { class: (x === r ? 'on' : '') + (x.err ? ' bad' : ''), title: x.sql.slice(0, 300), onclick: () => { tab.pick = i; drawOut(); } }, i + 1 + '. ' + title(x)))), '.on'));
    const e = r.end || r.err || {}, ms = e.ms != null ? (e.ms < 10 ? e.ms.toFixed(1) : Math.round(e.ms)) + ' мс' : '';
    if (r.err) kids.push(h('div', { class: 'err-box db-err' }, h('div', {}, r.err.error), h('button', { class: 'sm', onclick: () => mark(r.err.line, r.err.error) }, 'Строка ' + r.err.line)));
    if (e.notes && e.notes.length) kids.push(h('div', { class: 'db-notes small' }, e.notes.map(n => h('div', { class: 'wrap' }, n))));
    if (r.explain && r.sets.length) kids.push(dbPlanView(eng, r.sets[0].rows.map(x => dbText(x[0]))));
    else if (r.sets.length) {
      if (r.sets.length > 1) kids.push(segmented(r.sets.map((s, i) => [String(i), 'Набор ' + (i + 1), s.rows.length]), String(r.set || 0), k => { r.set = +k; drawOut(); }, 'db-sets'));
      const s = r.sets[r.set || 0], n = s.rows.length, key = s.key || [], tbl = s.table || {}; s.id = s.id || 'sql/' + tab.id + '/' + (++shown) + '/' + Date.now(); r.id = s.id;
      const why = s.table ? (tab.tx ? 'правка откроется после COMMIT или ROLLBACK' : 'результат можно править') : '';
      const t = { type: s.table ? 'table' : 'result', db: tbl.db || tab.db, schema: tbl.schema, name: tbl.name || '', columns: s.columns, key, fks: [], refs: [], indexes: [], engine: 'InnoDB', rows: n };
      grid = dbGrid(ctx, { db: t.db, schema: t.schema, name: t.name, query: null }, t, null, { id: s.id, lock: !!tab.tx, sql: tab.tx || !/^\s*(select|with|show|table|values|\()/i.test(r.sql) ? '' : r.sql, db: r.db || tab.db, page: { columns: s.columns, rows: s.rows, keys: s.keys, sort: [], more: false, ms: e.ms }, note: [s.more ? `Показаны первые ${PL(n, 'строка', 'строки', 'строк')}: остальное добавит LIMIT … OFFSET` : PL(n, 'строка', 'строки', 'строк'), ms, why].filter(Boolean).join(' · '),
        tools: h('span', { class: 'muted small mono ellipsis db-src', title: r.sql }, r.sql.replace(/\s+/g, ' ').slice(0, 300)), refresh: () => { const st = r.sql.length < 2000 ? r.sql : null; if (!st) return toast('Правки записаны. Выполните запрос ещё раз, чтобы увидеть их.'); return exec(tab, { text: st, line: r.line }); } });
      grid.el.querySelector('.db-card').classList.remove('card'); kids.push(grid.el);
    } else if (!r.err) kids.push(h('p', { class: 'db-done' }, e.affected != null ? 'Готово: ' + PL(e.affected, 'строка', 'строки', 'строк') : 'Готово', e.insert_id ? h('span', { class: 'muted' }, ' · новый номер ' + e.insert_id) : null, h('span', { class: 'muted small' }, ' · ' + ms)));
    out.replaceChildren(...kids); if (grid) grid.start();
  }
  let tick = 0;
  function drawBar() {
    const b = tab.busy; runBtn.classList.toggle('hidden', !!b); allBtn.classList.toggle('hidden', !!b); planBtn.classList.toggle('hidden', !!b); stopBtn.classList.toggle('hidden', !b); ro.classList.toggle('hidden', !dbPrefs.get().sqlRO);
    clearInterval(tick); if (b) { const say = () => { stopBtn.textContent = 'Остановить · ' + Math.floor((Date.now() - b) / 1000) + ' с'; }; say(); tick = setInterval(say, 1000); }
    const end = q => exec(tab, { text: q, line: 1 });
    txbar.replaceChildren(tab.tx ? h('div', { class: 'db-tx' + (tab.tx === 'failed' ? ' bad' : '') }, h('span', {}, tab.tx === 'failed' ? 'Ошибка внутри транзакции: дальше возможен только откат.' : 'Транзакция открыта: изменения пока видны только в этой вкладке.'), h('div', { class: 'row' }, tab.tx === 'failed' ? null : h('button', { class: 'sm primary', disabled: !!b, onclick: () => end('COMMIT') }, 'COMMIT'), h('button', { class: 'sm', disabled: !!b, onclick: () => end('ROLLBACK') }, 'ROLLBACK'))) : '');
  }

  // ---------- вкладки ----------
  function drawStrip() {
    strip.replaceChildren(...mine().map(t => h('div', { class: 'db-tab' + (t === tab ? ' on' : ''), role: 'tab', 'aria-selected': String(t === tab) }, h('button', { class: 'ellipsis', title: (t.db || 'без базы') + '\nДвойной щелчок — переименовать', onclick: () => t === tab ? null : show(t), ondblclick: () => rename(t) }, t.tx ? h('span', { class: 'db-dot', title: 'Открытая транзакция' }) : null, t.name, t.db !== cur.db ? h('span', { class: 'muted small' }, ' · ' + (t.db || 'сервер')) : null), h('button', { class: 'db-x', 'aria-label': 'Закрыть ' + t.name, title: 'Закрыть', onclick: () => close(t) }, '✕'))), h('button', { class: 'iconbtn', title: 'Новый запрос', 'aria-label': 'Новый запрос', onclick: () => { const t = dbTabs.add(ctx, cur.db); show(t); } }, icon('plus', 16)));
    revealTab(strip, '.on');
  }
  function show(t) { keep(); t.last = Date.now(); dbTabs.save(); if (t.db !== cur.db) return ctx.go(dbHash(ctx.c, { db: t.db, page: 'sql' })); tab = t; drawStrip(); drawBar(); drawOut(); mount(); }
  function rename(t) { const x = h('input', { maxlength: 60 }); x.value = t.name; const m = modal('Название вкладки', field('Название', x), [{ label: 'Отмена' }, { label: 'Сохранить', primary: true, onclick: () => { t.name = x.value.trim() || t.name; dbTabs.save(); drawStrip(); } }]); x.addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); m.el.querySelector('.foot .primary').click(); } }); }
  function close(t) {
    const go = () => {
      const i = all.indexOf(t); all.splice(i, 1); if (t.sid) api('DELETE', `${base}/sessions/${t.sid}`).catch(() => { }); (t.results || []).forEach(r => dbPending.delete(r.id));
      if (t === tab) { const l = mine().filter(x => x.db === cur.db); tab = l.at(-1) || dbTabs.add(ctx, cur.db); drawBar(); drawOut(); mount(); }
      if (t.model) t.model.dispose(); dbTabs.save(); drawStrip();
    };
    if (t === tab) keep();
    if (t.tx || t.busy) return confirmBox(t.tx ? 'В этой вкладке открыта транзакция. При закрытии она будет отменена.' : 'Запрос ещё выполняется. Остановить его и закрыть вкладку?', go, 'Закрыть');
    if (t.text.trim().length > 200) return confirmBox('Закрыть вкладку «' + t.name + '»? Выполненные запросы останутся в истории.', go, 'Закрыть'); go();
  }

  // ---------- история, закладки, настройки ----------
  const put = s => { const now = text(); if (!now.trim()) { if (ed) tab.model.setValue(s); else light.set(s); keep(); } else { const t = dbTabs.add(ctx, cur.db, s); show(t); } };
  function picker(titleText, items, emptyText, row) {
    const find = h('input', { type: 'search', placeholder: 'Найти…', 'aria-label': 'Найти' }), box = h('div', { class: 'db-pick' });
    const draw = () => { const q = find.value.trim().toLowerCase(), l = items().filter(x => (x.sql + ' ' + (x.name || '')).toLowerCase().includes(q)); box.replaceChildren(...(l.length ? l.slice(0, 200).map(x => row(x, m, draw)) : [h('p', { class: 'muted' }, q ? 'Не найдено' : emptyText)])); };
    let m = null; find.addEventListener('input', draw); m = modal(titleText, h('div', {}, find, box), null, true); draw(); return m;
  }
  function historyBox() {
    picker('История запросов', () => dbHist.get().filter(x => (x.c || x.eng) === ctx.c), dbPrefs.get().noHist ? 'История выключена в настройках.' : 'Здесь появятся выполненные запросы.', (x, m) => h('button', { class: 'db-pick-i', onclick: () => { m.close(); put(x.sql); } }, h('span', { class: 'muted small' }, new Date(x.t).toLocaleString('ru-RU'), ' · ', x.db || 'сервер', ' · ', x.ms + ' мс', x.bad ? ' · ошибка' : ''), h('code', {}, x.sql.slice(0, 400))));
  }
  async function openMarks() {
    let list = await api('GET', base + '/queries');
    const m = picker('Закладки', () => list, 'Закладок пока нет. Сохраните текущий запрос, чтобы открыть его с любого устройства.', (x, m2, draw) => h('div', { class: 'db-pick-r' }, h('button', { class: 'db-pick-i', onclick: () => { m2.close(); put(x.sql); } }, h('span', {}, h('b', {}, x.name), h('span', { class: 'muted small' }, ' · ' + [x.db, x.user].filter(Boolean).join(' · '))), h('code', {}, x.sql.slice(0, 300))), h('button', { class: 'iconbtn', title: 'Удалить закладку', 'aria-label': 'Удалить закладку ' + x.name, onclick: () => confirmBox('Удалить закладку «' + x.name + '»?', async () => { await api('DELETE', `${base}/queries/${x.id}`); list = list.filter(y => y !== x); draw(); }) }, icon('trash', 17))));
    m.el.querySelector('.foot').prepend(h('button', { onclick: () => { const p = piece('one'), x = h('input', { maxlength: 100 }); const sql = p.cursor != null ? current(p) : p.text; if (!sql.trim()) return toast('Запрос пустой', true); modal('Новая закладка', h('div', {}, field('Название', x), h('pre', { class: 'log' }, sql.slice(0, 1000)), h('p', { class: 'muted small' }, 'Параметры вида :id панель спросит при выполнении.')), [{ label: 'Отмена' }, { label: 'Сохранить', primary: true, onclick: async () => { list.push(await api('POST', base + '/queries', { name: x.value, db: tab.db, sql })); m.close(); toast('Закладка сохранена'); } }]); } }, 'Сохранить текущий запрос'));
  }
  // запрос под курсором для закладки: границы по точкам с запятой вне строк
  function current(p) { const pos = [...p.text].slice(0, p.cursor).join('').length, l = dbLex(eng, p.text); let a = 0, last = ''; for (const t of l) if (t.s === ';') { const s = p.text.slice(a, t.i); if (s.trim()) last = s; a = t.i + 1; if (pos <= t.i + 1 && last) return last.trim(); } return (p.text.slice(a).trim() || last).trim(); }
  function settings(e) {
    const pr = dbPrefs.get(), flip = k => () => { dbPrefs.set({ [k]: !dbPrefs.get()[k] }); drawBar(); }, time = pr.sqlTime || 60;
    fmMenu('Настройки', [{ label: 'Только чтение', on: pr.sqlRO, disabled: !!tab.tx, run: flip('sqlRO') }, { label: 'Продолжать после ошибки', on: pr.sqlGo, run: flip('sqlGo') }, { label: 'Предел времени: ' + (time < 3600 ? time / 60 + ' мин' : time / 3600 + ' ч'), icon: 'clock', run: () => fmMenu('Предел времени запроса', [[60, '1 минута'], [600, '10 минут'], [3600, '1 час'], [86400, '24 часа']].map(([s, l]) => ({ label: l, on: time === s, run: () => dbPrefs.set({ sqlTime: s }) })), fmUnder(card.querySelector('.db-tools .iconbtn:last-child'))) }, '-',
      { label: 'Редактор VS Code', on: desk(), run: () => { keep(); dbPrefs.set({ sqlEd: desk() ? 'light' : 'code' }); mount(); } }, { label: 'Вести историю', on: !pr.noHist, run: flip('noHist') }, { label: 'Очистить историю', disabled: !dbHist.get().length, run: () => { dbHist.set([]); toast('История очищена'); } }], fmUnder(e.currentTarget));
  }

  const setH = v => { host.style.height = v + 'px'; };
  grip.addEventListener('pointerdown', e => { e.preventDefault(); grip.setPointerCapture(e.pointerId); const y0 = e.clientY, h0 = host.offsetHeight; let v = h0; const mv = ev => { v = Math.max(90, Math.min(innerHeight - 200, h0 + ev.clientY - y0)); setH(v); if (grid) grid.fit(); }; grip.addEventListener('pointermove', mv); grip.addEventListener('lostpointercapture', () => { grip.removeEventListener('pointermove', mv); dbPrefs.set({ sqlH: v }); }, { once: true }); });
  setH(Math.min(dbPrefs.get().sqlH || (innerHeight < 700 ? 170 : 220), innerHeight - 200));
  drawStrip(); drawBar(); learn();
  return { el, keys: e => { if (grid && !host.contains(e.target)) grid.keys(e); }, fit: () => grid && grid.fit(), start: () => { mount(); drawOut(); }, leave: () => { keep(); gone = true; clearInterval(tick); dbTabs.save(); if (grid) grid.leave(); if (ed) { ed.dispose(); ed = null; } } };
}
