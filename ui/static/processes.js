'use strict';
// «Процессы» — аналог htop. Функции из app.js (h, api, modal…) вызываются только во время работы страницы.

const fmtDur = s => { s = Math.floor(s); const d = Math.floor(s / 86400), hh = Math.floor(s % 86400 / 3600), mm = Math.floor(s % 3600 / 60), ss = s % 60; const p = n => String(n).padStart(2, '0'); return (d ? d + 'д ' : '') + (hh || d ? hh + ':' + p(mm) : mm) + ':' + p(ss); };
const fmtRate = v => v < 1 ? '0' : fmtBytes(v) + '/с';
const sizeOf = s => { const m = /^([\d.]+)\s*([kmg])?/i.exec(s); return m ? +m[1] * ({ k: 1024, m: 1048576, g: 1073741824 }[(m[2] || '').toLowerCase()] || 1) : NaN; };

// Язык фильтра: слова соединяются по «И», минус исключает.
// user:www-data  state:D,Z  cpu>5  mem>100M  service:nginx  port:443  pid:812+
function compileFilter(text, procs) {
  const tests = [];
  for (let word of text.trim().toLowerCase().split(/\s+/).filter(Boolean)) {
    let not = false;
    if (word.startsWith('-') && word.length > 1) { not = true; word = word.slice(1); }
    let m, f;
    if (word === 'kthread') f = p => p.kernel;
    else if ((m = /^user:(.+)/.exec(word))) f = p => p.user.toLowerCase() === m[1];
    else if ((m = /^state:(.+)/.exec(word))) { const set = m[1].toUpperCase().split(','); f = p => set.includes(p.state); }
    else if ((m = /^cpu([<>])([\d.]+)/.exec(word))) { const [, op, n] = m; f = p => op === '>' ? p.cpu > +n : p.cpu < +n; }
    else if ((m = /^mem([<>])(.+)/.exec(word))) { const [, op, v] = m, n = sizeOf(v); f = p => isNaN(n) || (op === '>' ? p.rss > n : p.rss < n); }
    else if ((m = /^service:(.+)/.exec(word))) f = p => (p.unit || '').toLowerCase().includes(m[1]);
    else if ((m = /^port:(\d+)/.exec(word))) f = p => (p.ports || []).includes(+m[1]);
    else if ((m = /^pid:(\d+)(\+?)/.exec(word))) {
      const ids = new Set([+m[1]]);
      if (m[2]) for (let grew = true; grew;) { grew = false; for (const p of procs) if (!ids.has(p.pid) && ids.has(p.ppid)) { ids.add(p.pid); grew = true; } }
      f = p => ids.has(p.pid);
    } else f = p => (p.pid + ' ' + p.user + ' ' + p.name + ' ' + p.cmd + ' ' + (p.unit || '')).toLowerCase().includes(word);
    tests.push(not ? p => !f(p) : f);
  }
  return p => tests.every(t => t(p));
}

// ключ, заголовок, значение для сортировки, ячейка, по умолчанию, скрыт на телефоне
const PCOLS = [
  ['pid', 'PID', p => p.pid, p => p.pid, true, false],
  ['ppid', 'PPID', p => p.ppid, p => p.ppid, false, true],
  ['user', 'Пользователь', p => p.user, p => p.user, true, true],
  ['pr', 'PR', p => p.pr, p => p.pr, false, true],
  ['ni', 'NI', p => p.nice, p => p.nice, false, true],
  ['virt', 'VIRT', p => p.virt, p => fmtBytes(p.virt), false, true],
  ['rss', 'RES', p => p.rss, p => fmtBytes(p.rss), true, false],
  ['shr', 'SHR', p => p.shr, p => fmtBytes(p.shr), false, true],
  ['state', 'S', p => p.state, p => p.state, true, true],
  ['cpu', 'CPU %', p => p.cpu, null, true, false],
  ['mem', 'MEM %', p => p.mem, p => p.mem.toFixed(1), true, true],
  ['time', 'TIME+', p => p.cpu_time, p => fmtDur(p.cpu_time), true, true],
  ['age', 'Запущен', p => p.age, p => fmtDur(p.age) + ' назад', false, true],
  ['threads', 'Потоки', p => p.threads, p => p.threads, false, true],
  ['read', 'Чтение', p => p.read, p => fmtRate(p.read), false, true],
  ['write', 'Запись', p => p.write, p => fmtRate(p.write), false, true],
  ['unit', 'Служба', p => p.unit || '', p => p.unit || '', true, true],
  ['ports', 'Порты', p => (p.ports || [])[0] || 0, p => (p.ports || []).join(', '), false, true],
  ['cmd', 'Команда', p => p.cmd.toLowerCase(), null, true, false],
];
const STATES = { R: 'работает', S: 'спит', D: 'ждёт диск', Z: 'зомби', T: 'остановлен', I: 'простой', t: 'отладка', X: 'завершён' };

function prefs() {
  let v = {};
  try { v = JSON.parse(localStorage.getItem('procs') || '{}'); } catch (e) { /* испорченные настройки игнорируются */ }
  return { cols: PCOLS.filter(c => c[4]).map(c => c[0]), sort: 'cpu', dir: -1, tree: false, kernel: false, every: 2000, group: '', ...v };
}

async function pageProcesses(main) {
  const P = prefs(), save = () => localStorage.setItem('procs', JSON.stringify(P));
  let data = { procs: [], cpus: 1, sys: { cores: [], load: [0, 0, 0] } }, sel = 0, paused = false, timer, frozen = null, hover = false, failed = 0;
  const marked = new Set(), collapsed = new Set(), history = [];
  const q = h('input', { type: 'search', class: 'filter wide-filter', placeholder: 'Фильтр: nginx user:www-data cpu>5 port:443', 'aria-label': 'Фильтр процессов' });
  const head = h('div'), bar = h('div'), body = h('div', { class: 'card ptable' }), lost = h('div');

  const toggle = (label, key, title) => { const c = check(label, P[key]); c.input.addEventListener('change', () => { P[key] = c.get(); save(); frozen = null; draw(); }); c.el.title = title || ''; return c.el; };
  const select = (label, value, options, on) => h('select', { class: 'w-m', 'aria-label': label, onchange: e => on(e.target.value) }, options.map(([v, l]) => h('option', { value: v, selected: String(v) === String(value) }, l)));
  const pauseBtn = h('button', { onclick: () => togglePause() }, '⏸ Пауза');
  const togglePause = () => { paused = !paused; pauseBtn.textContent = paused ? '▶ Продолжить' : '⏸ Пауза'; if (!paused) tick(); };
  const chips = [['Все', ''], ['Грузят CPU', 'cpu>5'], ['Много памяти', 'mem>100M'], ['Зависшие', 'state:D,Z'], ['Веб-стек', ''], ['Слушают порты', '']];
  const chipRow = h('div', { class: 'row chips' }, chips.map(([label, f]) => h('button', {
    class: 'sm', onclick: () => {
      quick = label === 'Веб-стек' || label === 'Слушают порты' ? label : '';
      q.value = f; frozen = null; if (label === 'Слушают порты') tick(); else draw();
    }
  }, label)));
  let quick = '';
  const columnsDlg = () => {
    const checks = PCOLS.filter(c => c[0] !== 'cmd').map(c => [c[0], check(c[1], P.cols.includes(c[0]))]);
    modal('Столбцы', h('div', { class: 'cols' }, checks.map(x => x[1].el)), [{ label: 'Отмена' }, { label: 'Применить', primary: true, onclick: () => { P.cols = [...checks.filter(x => x[1].get()).map(x => x[0]), 'cmd']; save(); tick(); } }]);
  };

  main.append(pageHead('Процессы', null, h('button', { class: 'sm', onclick: () => helpDlg() }, 'Клавиши'), h('button', { onclick: columnsDlg }, 'Столбцы'), pauseBtn), lost, head,
    h('div', { class: 'row gap-b' }, q, toggle('Дерево', 'tree', 'Вложенность процессов (F5)'), toggle('Потоки ядра', 'kernel'),
      select('Группировка', P.group, [['', 'без групп'], ['unit', 'по службам'], ['user', 'по пользователям']], v => { P.group = v; save(); draw(); }),
      select('Интервал', P.every, [[1000, 'каждую 1 с'], [2000, 'каждые 2 с'], [5000, 'каждые 5 с']], v => { P.every = +v; save(); schedule(); })),
    chipRow, bar, body);

  const pctClass = v => v > 90 ? 'crit' : v > 70 ? 'hi' : '';
  const meter = (label, pct, text) => h('div', { class: 'meter' }, h('span', { class: 'ml' }, label), h('div', { class: 'bar' }, h('i', { class: pctClass(pct), style: 'width:' + Math.min(100, pct).toFixed(0) + '%' })), h('span', { class: 'mv' }, text));
  function spark() {
    const ns = 'http://www.w3.org/2000/svg', svg = document.createElementNS(ns, 'svg'), path = document.createElementNS(ns, 'polyline');
    svg.setAttribute('viewBox', '0 0 119 100'); svg.setAttribute('preserveAspectRatio', 'none'); svg.setAttribute('class', 'spark');
    path.setAttribute('points', history.map((v, i) => `${i + 120 - history.length},${100 - v}`).join(' '));
    path.setAttribute('fill', 'none'); path.setAttribute('stroke', 'currentColor'); path.setAttribute('stroke-width', '1.5'); path.setAttribute('vector-effect', 'non-scaling-stroke');
    svg.append(path); return svg;
  }
  function drawHead() {
    const s = data.sys, total = s.mem_total || 1;
    const used = s.mem_used / total * 100, cache = Math.min(100 - used, s.mem_cache / total * 100);
    const count = st => data.procs.filter(p => p.state === st).length;
    head.replaceChildren(h('div', { class: 'phead' },
      h('div', { class: 'card tile' }, h('div', { class: 'row sp' }, h('b', {}, 'CPU'), h('span', { class: 'small muted' }, (s.cpu || 0).toFixed(0) + ' % · ' + data.cpus + ' яд.')),
        h('div', { class: 'cores' + (s.cores.length > 8 ? ' many' : '') }, s.cores.map((v, i) => meter(String(i), v, v.toFixed(0) + '%'))), spark()),
      h('div', { class: 'card tile' }, h('b', {}, 'Память'),
        h('div', { class: 'meter' }, h('span', { class: 'ml' }, 'RAM'), h('div', { class: 'bar stack', title: 'занято / кэш / свободно' }, h('i', { class: pctClass(used), style: 'width:' + used.toFixed(1) + '%' }), h('i', { class: 'cache', style: 'width:' + cache.toFixed(1) + '%' })), h('span', { class: 'mv' }, used.toFixed(0) + '%')),
        h('div', { class: 'small muted' }, `${fmtBytes(s.mem_used || 0)} занято · ${fmtBytes(s.mem_cache || 0)} кэш · из ${fmtBytes(s.mem_total || 0)}`),
        s.swap_total ? meter('Swap', s.swap_used / s.swap_total * 100, fmtBytes(s.swap_used)) : h('div', { class: 'small muted' }, 'Swap не настроен'),
        h('div', { class: 'small muted' }, `Диск ↓${fmtRate(s.disk_read || 0)} ↑${fmtRate(s.disk_write || 0)}`),
        h('div', { class: 'small muted' }, `Сеть ↓${fmtRate(s.net_rx || 0)} ↑${fmtRate(s.net_tx || 0)}`)),
      h('div', { class: 'card tile' }, h('div', { class: 'row sp' }, h('b', {}, 'Нагрузка'), h('span', { class: 'mono small' }, s.load.map(x => x.toFixed(2)).join('  '))),
        h('div', { class: 'small muted' }, `Процессов ${data.procs.length}, потоков ${data.threads || 0}`),
        h('div', { class: 'small muted' }, `R ${count('R')} · S ${count('S') + count('I')} · D ${count('D')} · Z ${count('Z')} · T ${count('T')}`),
        h('div', { class: 'small muted' }, 'Аптайм ' + fmtUptime(s.uptime || 0) + (s.temp ? ` · ${s.temp.toFixed(0)} °C` : '')))));
  }

  const column = k => PCOLS.find(c => c[0] === k) || PCOLS[0];
  const order = list => {
    const get = column(P.sort)[2];
    return list.sort((a, b) => { const x = get(a), y = get(b); return (x < y ? -1 : x > y ? 1 : a.pid - b.pid) * P.dir; });
  };
  // строки: [процесс, глубина, число потомков, суммы свёрнутой ветки] или {group}
  function rows() {
    let list = data.procs.filter(p => P.kernel || !p.kernel);
    if (quick === 'Веб-стек') list = list.filter(p => /^(nginx|php|mysqld|mariadbd|postgres|redis)/.test(p.name));
    if (quick === 'Слушают порты') list = list.filter(p => p.ports && p.ports.length);
    const text = q.value.trim();
    if (text) list = list.filter(compileFilter(text, data.procs));
    if (P.group) {
      const groups = new Map();
      for (const p of list) { const k = p[P.group] || '—'; if (!groups.has(k)) groups.set(k, []); groups.get(k).push(p); }
      const sum = (l, f) => l.reduce((n, p) => n + p[f], 0);
      const out = [];
      [...groups].map(([name, l]) => ({ name, l, cpu: sum(l, 'cpu'), rss: sum(l, 'rss') })).sort((a, b) => b.cpu - a.cpu || b.rss - a.rss).forEach(g => {
        out.push({ group: g }); if (!collapsed.has('g:' + g.name)) order(g.l).forEach(p => out.push({ p, d: 1 }));
      });
      return out;
    }
    if (!P.tree || text || quick) return order(list).map(p => ({ p, d: 0 }));
    const ids = new Set(list.map(p => p.pid)), kids = new Map(), roots = [];
    for (const p of list) { if (ids.has(p.ppid) && p.ppid !== p.pid) { if (!kids.has(p.ppid)) kids.set(p.ppid, []); kids.get(p.ppid).push(p); } else roots.push(p); }
    const total = p => (kids.get(p.pid) || []).reduce((s, c) => { const t = total(c); return { cpu: s.cpu + t.cpu, rss: s.rss + t.rss }; }, { cpu: p.cpu, rss: p.rss });
    const out = [], walk = (p, d) => {
      const n = (kids.get(p.pid) || []).length, shut = n && collapsed.has(p.pid);
      out.push({ p, d, n, sum: shut ? total(p) : null });
      if (!shut) order(kids.get(p.pid) || []).forEach(c => walk(c, d + 1));
    };
    order(roots).forEach(p => walk(p, 0));
    return out;
  }

  // ---------- действия ----------
  const targets = () => data.procs.filter(p => marked.size ? marked.has(p.pid) : p.pid === sel);
  const act = async (path, list, body, label) => {
    let r;
    try { r = await api('POST', path, { ...body, targets: list.map(p => ({ pid: p.pid, start: p.start })) }); }
    catch (e) {
      if (!e.data || !e.data.need_password) throw e;
      askPassword(e.data.need_totp, 'Это может отрезать доступ к серверу или остановить службу.', auth => act(path, list, { ...body, ...auth }, label));
      return;
    }
    const bad = r.results.filter(x => !x.ok);
    if (bad.length) toast(bad.map(x => `PID ${x.pid}: ${x.error}`).join('; '), true);
    if (r.results.length > bad.length) toast(`${label}: ${r.results.length - bad.length}`);
    marked.clear(); setTimeout(tick, 400);
  };
  const askPassword = (totp, why, then) => {
    const pw = h('input', { type: 'password', autocomplete: 'current-password' }), code = h('input', { inputmode: 'numeric', maxlength: 6 });
    modal('Подтвердите паролем', h('div', {}, h('p', { class: 'muted' }, why + ' Подтверждение действует 5 минут.'), field('Пароль панели', pw), totp ? field('Код 2FA', code) : null),
      [{ label: 'Отмена' }, { label: 'Подтвердить', primary: true, onclick: () => then({ password: pw.value, totp: code.value }) }]);
  };
  const names = l => l.length === 1 ? `${l[0].pid} (${l[0].name})` : `${l.length} шт.: ${l.slice(0, 5).map(p => p.name).join(', ')}${l.length > 5 ? '…' : ''}`;
  const signal = (sig, label) => {
    const list = targets().filter(p => p.guard !== 'no');
    if (!list.length) return toast('Нечего отправлять: процессы защищены или не выбраны', true);
    const go = () => act('/processes/signal', list, { signal: sig }, label);
    if (['KILL', 'TERM', 'INT', 'QUIT'].includes(sig)) confirmBox(`${label} — ${names(list)}? Несохранённые данные могут пропасть.` + (list.some(p => p.state === 'D') ? ' Процесс в состоянии D не отреагирует, пока не закончит ввод-вывод.' : '') + (list.some(p => p.state === 'Z') ? ' Зомби уже завершён: действуйте над его родителем.' : ''), go, label);
    else guard(go)();
  };
  const signalMenu = () => {
    if (!targets().length) return;
    modal('Сигнал: ' + names(targets()), h('div', { class: 'row' }, [['TERM', 'Завершить (TERM)'], ['KILL', 'Убить (KILL)'], ['INT', 'Прервать (INT)'], ['QUIT', 'QUIT'], ['HUP', 'Перечитать (HUP)'], ['STOP', 'Приостановить'], ['CONT', 'Продолжить'], ['USR1', 'USR1'], ['USR2', 'USR2']]
      .map(([s, l]) => h('button', { onclick: e => { e.target.closest('.overlay').remove(); signal(s, l); } }, l))));
  };
  const niceDlg = () => {
    const list = targets().filter(p => p.guard !== 'no'); if (!list.length) return;
    const n = h('input', { type: 'number', min: -20, max: 19, value: list[0].nice });
    modal('Приоритет: ' + names(list), h('div', {}, h('p', { class: 'muted small' }, 'Nice от -20 (самый высокий приоритет) до 19 (самый низкий). 0 — обычный.'), field('Nice', n)), [{ label: 'Отмена' }, { label: 'Применить', primary: true, onclick: () => act('/processes/nice', list, { nice: +n.value }, 'Приоритет изменён') }]);
  };
  const renice = delta => { const list = targets().filter(p => p.guard !== 'no'); if (list.length) guard(() => act('/processes/nice', list, { nice: Math.max(-20, Math.min(19, list[0].nice + delta)) }, 'Приоритет ' + (list[0].nice + delta)))(); };

  // ---------- карточка ----------
  async function details(p) {
    const url = x => `/processes/${p.pid}${x}?start=${p.start}`;
    let d;
    try { d = await api('GET', url('')); } catch (e) { return toast(e.message, true); }
    let tab = 'main';
    const tabs = h('div'), pane = h('div', { class: 'tab-body' });
    const pre = t => h('pre', { class: 'log' }, t || '(пусто)');
    const kv = rows => table(null, rows.filter(r => r[1] !== '' && r[1] != null).map(([k, v]) => h('tr', {}, h('td', { class: 'muted' }, k), h('td', { class: 'wrap mono small' }, v))), 'Нет данных');
    const mem = d.memory || {};
    const panes = {
      main: () => kv([['Команда', d.cmd], ['Программа', d.exe], ['Каталог', d.cwd], ['Служба', d.unit], ['Пользователь', p.user], ['Состояние', p.state + ' — ' + (STATES[p.state] || '')], ['Родители', d.parents ? d.parents.map(x => `${x.name} (${x.pid})`).join(' → ') : ''], ['Запущен', fmtDur(p.age) + ' назад'], ['Потоков', p.threads], ['Nice', p.nice]]),
      memory: () => kv([['RSS', fmtBytes(mem.rss || 0)], ['PSS (с долей общих)', fmtBytes(mem.pss || 0)], ['USS (только свои)', fmtBytes(mem.uss || 0)], ['Анонимная', fmtBytes(mem.anon || 0)], ['В swap', fmtBytes(mem.swap || 0)], ['Виртуальная', fmtBytes(p.virt)]]),
      net: () => table(['Протокол', 'Локальный', 'Удалённый', 'Состояние'], d.sockets.map(s => h('tr', {}, h('td', {}, s.proto), h('td', { class: 'mono small' }, s.local_ip + ':' + s.local_port), h('td', { class: 'mono small' }, s.remote_port ? s.remote_ip + ':' + s.remote_port : ''), h('td', {}, s.state))), 'Сетевых соединений нет'),
      files: () => h('div', {}, h('p', { class: 'muted small' }, 'Открытых дескрипторов: ' + d.fd_count + ' (показано до 500 файлов)'), pre(d.files.join('\n'))),
      threads: () => table(['TID', 'Имя', 'Состояние', 'CPU-время'], (d.threads || []).map(t => h('tr', {}, h('td', {}, t.tid), h('td', {}, t.name), h('td', {}, t.state), h('td', {}, fmtDur(t.time)))), 'Нет данных'),
      env: () => h('div', {}, h('div', { class: 'row sp gap-b' }, h('span', { class: 'muted small' }, 'Секреты скрыты (***)'), h('button', { class: 'sm', onclick: () => askPassword(ME.user.totp_enabled, 'Будут показаны пароли и ключи процесса.', async auth => { d = await api('POST', url('/reveal'), auth); show('env'); }) }, 'Показать секреты')), pre(d.env.join('\n'))),
      limits: () => h('div', {}, pre((d.limits || []).join('\n')), Object.keys(d.cgroup).length ? [h('h3', {}, 'Ограничения службы (cgroup)'), kv(Object.entries(d.cgroup))] : null),
      journal: () => { const out = pre('Загрузка…'); api('GET', url('/journal')).then(r => { out.textContent = r.log || 'Процесс не принадлежит службе или журнал пуст'; out.scrollTop = out.scrollHeight; }).catch(e => { out.textContent = e.message; }); return out; },
    };
    const show = k => {
      tab = k;
      tabs.replaceChildren(segmented([['main', 'Обзор'], ['memory', 'Память'], ['net', 'Сеть', d.sockets.length], ['files', 'Файлы'], ['threads', 'Потоки'], ['env', 'Окружение'], ['limits', 'Лимиты'], ['journal', 'Журнал']], tab, show));
      pane.replaceChildren(panes[k]());
    };
    show('main');
    modal(`${p.name} · PID ${p.pid}`, h('div', {}, tabs, pane), [{ label: 'Закрыть' }], true);
  }

  const helpDlg = () => modal('Клавиши', table(null, [['/ или F3', 'фильтр'], ['F5 или t', 'дерево'], ['F6', 'следующий столбец сортировки'], ['P / M / T', 'сортировка по CPU / памяти / времени'], ['K', 'потоки ядра'], ['↑ ↓', 'выбор строки'], ['пробел', 'пометить несколько'], ['Enter', 'карточка процесса'], ['F7 / F8', 'повысить / понизить приоритет'], ['F9 или k', 'меню сигналов'], ['Esc', 'снять выбор']]
    .map(([a, b]) => h('tr', {}, h('td', {}, h('kbd', {}, a)), h('td', {}, b)))));

  function draw() {
    drawHead();
    let list = rows();
    // пока курсор над таблицей, порядок строк не меняется, чтобы строка не убегала из-под руки
    if (hover && frozen) {
      const pos = new Map(frozen.map((k, i) => [k, i]));
      list.sort((a, b) => (pos.get(a.p ? a.p.pid : 'g:' + a.group.name) ?? 1e9) - (pos.get(b.p ? b.p.pid : 'g:' + b.group.name) ?? 1e9));
    }
    frozen = list.map(r => r.p ? r.p.pid : 'g:' + r.group.name);
    const cur = targets();
    const one = cur.length === 1 ? cur[0] : null, locked = cur.length && cur.every(p => p.guard === 'no');
    bar.replaceChildren(cur.length ? h('div', { class: 'card pactions' },
      h('div', { class: 'grow' }, h('b', {}, one ? `PID ${one.pid} · ${one.name}` : `Выбрано: ${cur.length}`), one ? h('div', { class: 'small muted ellipsis' }, one.user + ' · ' + one.cmd) : null),
      h('div', { class: 'row' },
        one ? h('button', { class: 'sm primary', onclick: () => details(one) }, 'Подробнее') : null,
        locked ? h('span', { class: 'muted small' }, 'Защищён: системный процесс, поток ядра или сама панель') : [
          cur.some(p => p.guard === 'danger') ? badge('системный', 'warn', 'Потребуется пароль') : null,
          h('button', { class: 'sm', onclick: () => signal('TERM', 'Завершить') }, 'Завершить'), h('button', { class: 'sm danger', onclick: () => signal('KILL', 'Убить') }, 'Убить'),
          one && one.state === 'T' ? h('button', { class: 'sm', onclick: () => signal('CONT', 'Продолжить') }, 'Продолжить') : h('button', { class: 'sm', onclick: () => signal('STOP', 'Приостановить') }, 'Приостановить'),
          h('button', { class: 'sm', onclick: signalMenu }, 'Сигнал…'), h('button', { class: 'sm', onclick: niceDlg }, 'Приоритет')],
        h('button', { class: 'sm', title: 'Снять выбор', onclick: () => { sel = 0; marked.clear(); draw(); } }, '✕'))) : '');

    const cols = [...PCOLS.filter(c => P.cols.includes(c[0]) && c[0] !== 'cmd'), column('cmd')];
    const th = cols.map(([k, l, , , , hide]) => h('th', { class: 'sortable' + (hide ? ' hide-s' : ''), onclick: () => sortBy(k) }, l + (k === P.sort ? (P.dir < 0 ? ' ▼' : ' ▲') : '')));
    const shown = list.slice(0, 600);
    const cell = ([k, , , render, , hide], r) => {
      const p = r.p, cls = 'c-' + k + (hide ? ' hide-s' : '');
      if (k === 'cpu') { const v = r.sum ? r.sum.cpu : p.cpu; return h('td', { class: cls + ' cpu' }, h('span', { class: 'cbar' }, h('i', { class: v > 80 ? 'crit' : v > 30 ? 'hi' : '', style: 'width:' + Math.min(100, v) + '%' })), (r.sum ? 'Σ ' : '') + v.toFixed(1)); }
      if (k === 'rss' && r.sum) return h('td', { class: cls, title: 'Сумма по ветке, общие страницы посчитаны несколько раз' }, 'Σ ' + fmtBytes(r.sum.rss));
      if (k === 'cmd') return h('td', { title: p.cmd, class: 'cmd' + (p.kernel ? ' muted' : '') + (p.state === 'Z' ? ' zombie' : '') },
        P.tree && !P.group && r.d ? h('span', { class: 'muted', style: 'padding-left:' + Math.min(r.d, 12) * 14 + 'px' }, '└ ') : '',
        r.n ? h('button', { class: 'twist', title: 'Свернуть или развернуть ветку', onclick: e => { e.stopPropagation(); collapsed.has(p.pid) ? collapsed.delete(p.pid) : collapsed.add(p.pid); draw(); } }, collapsed.has(p.pid) ? '▸' : '▾') : '',
        p.state === 'T' ? '⏸ ' : '', p.state === 'Z' ? '☠ ' : '',
        h('span', { class: 'only-s' }, p.name + ' · ' + p.user + ' '), h('span', { class: 'ctext' }, p.cmd));
      return h('td', { class: cls }, render(p));
    };
    const tr = r => {
      if (r.group) {
        const g = r.group, svc = P.group === 'unit' && /^(nginx|mysql|mariadb|postgresql|redis-server|php\d\.\d-fpm)$/.test(g.name);
        return h('tr', { class: 'group', onclick: () => { const k = 'g:' + g.name; collapsed.has(k) ? collapsed.delete(k) : collapsed.add(k); draw(); } },
          h('td', { colspan: cols.length }, h('div', { class: 'row sp' }, h('b', {}, (collapsed.has('g:' + g.name) ? '▸ ' : '▾ ') + g.name + ' '),
            h('span', { class: 'muted small' }, `${g.l.length} проц. · CPU ${g.cpu.toFixed(1)}% · ${fmtBytes(g.rss)}`),
            svc ? h('button', { class: 'sm', onclick: e => { e.stopPropagation(); confirmBox('Перезапустить службу ' + g.name + '?', async () => { await api('POST', `/services/${g.name}/restart`); toast(g.name + ': перезапущена'); tick(); }, 'Перезапустить'); } }, 'Перезапустить') : h('span'))));
      }
      const p = r.p;
      return h('tr', { class: (p.pid === sel ? 'sel' : '') + (marked.has(p.pid) ? ' marked' : ''), 'data-pid': p.pid, onclick: e => { if (e.ctrlKey || e.metaKey) marked.has(p.pid) ? marked.delete(p.pid) : marked.add(p.pid); else { marked.clear(); sel = sel === p.pid ? 0 : p.pid; } draw(); }, ondblclick: () => details(p) }, cols.map(c => cell(c, r)));
    };
    const wrap = body.firstChild, top = wrap ? wrap.scrollTop : 0;
    body.replaceChildren(h('div', { class: 'table-wrap' }, h('table', { class: 'procs' }, h('thead', {}, h('tr', {}, th)), h('tbody', {}, shown.map(tr)))),
      list.length > shown.length ? h('div', { class: 'muted small pad' }, `Показаны первые ${shown.length} из ${list.length}: уточните фильтр.`) : '', !list.length ? h('div', { class: 'muted pad' }, 'Ничего не найдено') : '');
    body.firstChild.scrollTop = top;
  }
  const sortBy = k => { if (P.sort === k) P.dir = -P.dir; else { P.sort = k; P.dir = ['pid', 'ppid', 'user', 'cmd', 'unit', 'state'].includes(k) ? 1 : -1; } save(); frozen = null; draw(); };

  const keys = e => {
    if (document.querySelector('.overlay') || e.ctrlKey || e.metaKey || e.altKey) return;
    if (e.target.matches('input, select, textarea')) { if (e.key === 'Escape') e.target.blur(); return; }
    const move = d => {
      const ids = frozen.filter(x => typeof x === 'number'), i = ids.indexOf(sel);
      sel = ids[Math.max(0, Math.min(ids.length - 1, i < 0 ? 0 : i + d))] || 0; draw();
      body.querySelector('tr.sel')?.scrollIntoView({ block: 'nearest' });
    };
    const map = {
      '/': () => q.focus(), F3: () => q.focus(), F5: () => { P.tree = !P.tree; save(); location.hash === '#processes' && renderShell(); }, t: () => map.F5(),
      F6: () => { const c = P.cols; sortBy(c[(c.indexOf(P.sort) + 1) % c.length]); }, P: () => sortBy('cpu'), M: () => sortBy('rss'), T: () => sortBy('time'),
      K: () => { P.kernel = !P.kernel; save(); renderShell(); }, ArrowDown: () => move(1), ArrowUp: () => move(-1),
      ' ': () => { if (sel) { marked.has(sel) ? marked.delete(sel) : marked.add(sel); move(1); } },
      Enter: () => { const p = data.procs.find(x => x.pid === sel); if (p) details(p); },
      F7: () => renice(-1), F8: () => renice(1), F9: signalMenu, k: signalMenu, Escape: () => { sel = 0; marked.clear(); draw(); },
    };
    if (map[e.key] && !(e.key === 'Enter' && e.target.closest('button, a'))) { e.preventDefault(); map[e.key](); }
  };
  document.addEventListener('keydown', keys);
  body.addEventListener('pointerenter', e => { if (e.pointerType === 'mouse') hover = true; });
  body.addEventListener('pointerleave', () => { hover = false; });

  const tick = async () => {
    if (paused || document.hidden) return;
    try {
      const ports = P.cols.includes('ports') || quick === 'Слушают порты' || /port:/.test(q.value);
      data = await api('GET', '/processes' + (ports ? '?ports=1' : ''));
      failed = 0; lost.replaceChildren(); body.classList.remove('stale');
      history.push(Math.min(100, data.sys.cpu)); if (history.length > 120) history.shift();
      for (const id of marked) if (!data.procs.some(p => p.pid === id)) marked.delete(id);
      draw();
    } catch (e) {
      if (++failed > 1) { lost.replaceChildren(h('div', { class: 'banner' }, 'Нет связи с сервером: данные устарели. ' + e.message)); body.classList.add('stale'); }
    }
  };
  const schedule = () => { clearInterval(timer); timer = setInterval(tick, P.every); };
  q.addEventListener('input', () => { quick = ''; frozen = null; if (/port:/.test(q.value)) tick(); else draw(); });
  cleanups.push(() => { clearInterval(timer); document.removeEventListener('keydown', keys); });
  await tick(); await new Promise(r => setTimeout(r, 900)); await tick(); schedule();
}
