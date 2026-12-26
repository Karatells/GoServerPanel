'use strict';
// Страница «Файлы»: одна или две панели со списком (files.js), дерево с избранным, корзина, поиск.

const FM_DRAG = 'application/x-gsp-files';

async function pageFiles(main, _sub, rest) {
  Object.assign(ICONS, FM_ICONS);
  const wide = matchMedia('(min-width: 900px)'), roomy = matchMedia('(min-width: 1100px)'), fine = matchMedia('(pointer: fine)').matches;
  let tree = null, treeRoots = '', trashSeq = 0, raf = 0, closeSide = null;

  const sh = {
    main, conf: { trash: true, trash_days: 30, web_user: 'www-data' }, roots: [], favorites: [], panes: [], active: null, trash: false, drag: null,
    two: () => wide.matches && !!fmPrefs.get().two,
    other: p => sh.two() && !sh.trash ? sh.panes.find(x => x !== p) : null,
    arrow: p => p.second ? '←' : '→',
    each: f => sh.panes.slice(0, sh.two() ? 2 : 1).forEach(f),
    update(r) { sh.conf = r; sh.roots = r.roots; sh.favorites = r.favorites; drawSide(); },
    activate(p) {
      if (sh.active === p) return;
      sh.active = p; sh.panes.forEach(x => x.card.classList.toggle('active', x === p));
      p.paint(); buttons(); if (tree) tree.reveal(p.path);
    },
    async loaded(p, moved, folders) {
      if (p !== sh.active) return;
      buttons();
      if (!tree) return;
      if (folders) await tree.refresh(p.path);
      if (moved || folders) await tree.reveal(p.path);
    },
    favItem(path) {
      const on = sh.favorites.includes(path);
      return { label: on ? 'Убрать из избранного' : 'В избранное', icon: 'star', run: async () => { sh.favorites = (await api('PUT', '/files/favorites', { path, on: !on })).favorites; drawSide(); toast(on ? 'Убрано из избранного' : 'Добавлено в избранное'); } };
    },
    pickDir: () => pickDir.click(),
    // куда можно бросить: строка-каталог, крошка, узел дерева или вся панель, если тащат не из неё
    dropzone(el, home) {
      const outside = e => e.dataTransfer.types.includes('Files') && !e.dataTransfer.types.includes(FM_DRAG), ours = e => e.dataTransfer.types.includes(FM_DRAG);
      const target = e => {
        const t = e.target.closest('[data-drop]');
        if (t && el.contains(t)) return { el: t, dir: t.dataset.drop };
        return home && home.path && (outside(e) || sh.drag !== home) ? { el, dir: home.path } : null;
      };
      const unmark = () => main.querySelectorAll('.drop').forEach(x => x.classList.remove('drop'));
      el.addEventListener('dragover', e => {
        unmark(); const t = (ours(e) || outside(e)) && target(e);
        if (!t) return;
        e.preventDefault(); t.el.classList.add('drop'); e.dataTransfer.dropEffect = outside(e) || e.ctrlKey ? 'copy' : 'move';
      });
      el.addEventListener('dragleave', e => { if (!el.contains(e.relatedTarget)) unmark(); });
      el.addEventListener('drop', guard(async e => {
        unmark(); const t = target(e), copy = e.ctrlKey, from = sh.drag;
        if (!t) return;
        e.preventDefault();
        if (outside(e)) return fmUploads.add(t.dir, await fmDropped(e.dataTransfer));
        const ps = JSON.parse(e.dataTransfer.getData(FM_DRAG));
        if (ps.includes(t.dir) || (!copy && ps.every(p => fmParent(p) === t.dir))) return;
        if (await fmOp({ action: copy ? 'copy' : 'move', paths: ps, dest: t.dir }) && from) from.clear();
      }));
    },
  };

  // ---------- шапка ----------
  const pickInput = (attrs, tag) => h('input', { type: 'file', style: 'display:none', multiple: true, ...attrs, onchange: e => { fmUploads.add(sh.active.path, [...e.target.files].map(file => ({ file, rel: tag ? file.webkitRelativePath : file.name }))); e.target.value = ''; } });
  const pickFiles = pickInput({}), pickDir = pickInput({ webkitdirectory: '' }, true), pickPhoto = pickInput({ accept: 'image/*', capture: 'environment' });
  const ib = (name, label, run, cls) => h('button', { class: 'iconbtn ' + (cls || ''), title: label, 'aria-label': label, onclick: run }, icon(name, 19));
  const treeBtn = ib('tree', 'Дерево каталогов', () => { if (roomy.matches) { fmPrefs.set({ tree: !fmPrefs.get().tree }); layout(); } else openSide(); });
  const twoBtn = ib('split', 'Две панели', guard(async () => { fmPrefs.set({ two: !fmPrefs.get().two }); await layout(); }), 'fm-two-btn');
  const upBtn = h('button', { class: 'primary fm-wide', onclick: () => pickFiles.click() }, icon('upload', 16), 'Загрузить');
  const newBtn = h('button', { class: 'fm-wide', onclick: e => createMenu(e.currentTarget) }, icon('plus', 16), 'Создать');
  const codeBtn = h('button', { class: 'fm-wide fm-code', title: 'Открыть эту папку в VS Code', 'aria-label': 'Открыть эту папку в VS Code', onclick: () => fmEditFolder(sh.active.path, sh.conf) }, icon('code', 16), h('span', {}, 'Открыть в VS Code'));
  const fab = h('button', { class: 'primary fm-fab', 'aria-label': 'Добавить', onclick: e => createMenu(e.currentTarget, true) }, icon('plus', 24));
  const ph = pageHead('Файлы', '', treeBtn, twoBtn, ib('trash', 'Корзина', () => goTo('files/' + FM_TRASH)), ib('sliders', 'Вид и настройки', e => viewMenu(e.currentTarget)), codeBtn, newBtn, upBtn);
  ph.classList.add('fm-page-h');
  const favs = h('div', { class: 'fm-favs' }), treeBox = h('div', {});
  const nav = h('aside', { class: 'fm-nav', 'aria-label': 'Каталоги' }, favs, h('div', { class: 'fm-nav-t' }, 'Каталоги'), treeBox);
  const shade = h('div', { class: 'fm-shade', onclick: () => closeSide && closeSide() });
  const grip = h('div', { class: 'fm-grip', role: 'separator', 'aria-orientation': 'vertical', title: 'Ширина дерева' });
  const trashBox = h('div', { class: 'fm-trash hidden' }), panes = h('div', { class: 'fm-panes' }, trashBox), body = h('div', { class: 'fm-body' }, shade, nav, grip, panes);
  main.append(ph, body, fab, pickFiles, pickDir, pickPhoto);
  main.classList.add('fm-main');
  sh.dropzone(nav);

  const buttons = () => { for (const b of [upBtn, newBtn, fab]) b.classList.toggle('hidden', sh.trash || !sh.active.path); codeBtn.classList.toggle('hidden', sh.trash || !sh.active.path || !fmCanFolder()); };
  function createMenu(el, all) {
    const r = el.getBoundingClientRect();
    fmMenu('Добавить', [all && { label: 'Загрузить файлы', icon: 'upload', run: () => pickFiles.click() }, all && !fine && { label: 'Сделать фото', icon: 'image', run: () => pickPhoto.click() }, ...sh.active.createItems()], all ? { x: r.right - 240, y: r.top - 240 } : fmUnder(el));
  }
  function viewMenu(el) {
    const p = fmPrefs.get(), all = () => sh.each(x => x.apply());
    const sort = (k, label) => ({ label, on: p.sort === k, run: () => { fmPrefs.set({ sort: k, desc: p.sort === k ? !p.desc : k === 'size' || k === 'mod' }); all(); } });
    fmMenu('Вид', [{ label: 'Списком', icon: 'rows', on: !p.grid, run: () => { fmPrefs.set({ grid: false }); all(); } }, { label: 'Плиткой', icon: 'tiles', on: !!p.grid, run: () => { fmPrefs.set({ grid: true }); all(); } }, '-',
      sort('name', 'По имени'), sort('size', 'По размеру'), sort('mod', 'По дате'), sort('type', 'По типу'), '-',
      { label: 'Скрытые файлы', on: p.hidden, run: () => { fmPrefs.set({ hidden: !p.hidden }); all(); } }, { label: 'Обновить', run: refresh }, '-',
      { label: 'Разрешённые каталоги', icon: 'lock', run: () => fmRootsDialog(sh, refresh) }, { label: 'Настройки корзины', icon: 'trash', run: settings }], fmUnder(el));
  }
  const refresh = async () => {
    if (sh.trash) return showTrash();
    const list = sh.panes.slice(0, sh.two() ? 2 : 1);
    await Promise.all(list.map(p => p.reload()));
    if (tree) { for (const r of sh.roots) await tree.refresh(r); await tree.reveal(sh.active.path); }
  };

  // ---------- дерево и избранное ----------
  const go = guard(async p => { if (closeSide) closeSide(); if (sh.trash) { sh.active = sh.panes[0]; } await sh.active.go(p); });
  function drawSide() {
    favs.replaceChildren(...(sh.favorites.length ? [h('div', { class: 'fm-nav-t' }, 'Избранное'), ...sh.favorites.map(p => h('div', { class: 'fm-fav' },
      h('button', { class: 'fm-node', title: p, 'data-drop': p, onclick: () => go(p) }, h('span', { class: 'fm-ico' }, icon('star', 16)), h('span', { class: 'ellipsis' }, fmBase(p) || p)),
      h('button', { class: 'iconbtn', 'aria-label': 'Убрать из избранного: ' + fmBase(p), title: 'Убрать из избранного', onclick: guard(sh.favItem(p).run) }, '✕')))] : []));
    const key = sh.roots.join('\n');
    if (!(closeSide || (roomy.matches && fmPrefs.get().tree)) || (tree && key === treeRoots)) return;
    treeRoots = key; tree = fmTree({ roots: sh.roots, files: false, onOpen: go }); treeBox.replaceChildren(tree.el);
    if (sh.active) tree.reveal(sh.active.path);
  }
  function openSide() {
    const unback = onBack(() => closeSide && closeSide());
    closeSide = () => { closeSide = null; unback(); body.classList.remove('open'); treeBtn.focus({ preventScroll: true }); };
    body.classList.add('open'); drawSide(); nav.querySelector('button')?.focus({ preventScroll: true });
  }
  grip.addEventListener('pointerdown', e => {
    e.preventDefault(); grip.setPointerCapture(e.pointerId);
    const x0 = e.clientX, w0 = nav.offsetWidth; let w = w0;
    const move = ev => { w = Math.max(170, Math.min(480, w0 + ev.clientX - x0)); body.style.setProperty('--fm-nav', w + 'px'); };
    grip.addEventListener('pointermove', move);
    grip.addEventListener('lostpointercapture', () => { grip.removeEventListener('pointermove', move); fmPrefs.set({ nav: w }); }, { once: true });
  });

  // ---------- раскладка ----------
  async function layout() {
    const two = sh.two(), side = roomy.matches && fmPrefs.get().tree;
    if (roomy.matches && closeSide) closeSide();
    body.classList.toggle('side', side); body.classList.toggle('two', two);
    treeBtn.classList.toggle('active', side); twoBtn.classList.toggle('active', two);
    let fresh = null;
    if (two && !sh.panes[1]) { fresh = fmPane(sh, true); sh.panes.push(fresh); panes.append(fresh.card); }
    if (sh.panes[1]) sh.panes[1].card.classList.toggle('hidden', !two || sh.trash);
    if (!two && sh.active !== sh.panes[0]) sh.activate(sh.panes[0]);
    drawSide(); measure();
    if (fresh) await fresh.load(sessionStorage.getItem('gsp-pane2') ?? sh.panes[0].path); else sh.active.paint();
  }
  function measure() { body.style.setProperty('--fm-top', Math.round(panes.getBoundingClientRect().top + scrollY) + 'px'); sh.each(p => p.fit()); }

  // ---------- корзина ----------
  async function settings() {
    const t = await api('GET', '/files/trash');
    const on = check('Использовать корзину', t.trash), days = h('input', { type: 'number', min: 1, max: 365, value: t.trash_days });
    modal('Настройки корзины', h('div', {}, on.el, h('p', { class: 'muted small' }, 'Включена: при удалении панель спрашивает, убрать файлы в корзину или удалить навсегда. Отключена: файлы удаляются сразу после подтверждения.'),
      field('Хранить, дней', days, 'Потом файлы удаляются автоматически. Место на диске до этого не освобождается.')), [{ label: 'Отмена' }, { label: 'Сохранить', primary: true, onclick: async () => {
      await api('PUT', '/files/settings', { trash: on.get(), trash_days: +days.value });
      toast('Сохранено'); await refresh();
      if (!on.get() && t.items.length) confirmBox(`В корзине осталось: ${fmObjects(t.items.length)}. Очистить её сейчас?`, async () => { await api('DELETE', '/files/trash'); toast('Корзина очищена'); await refresh(); }, 'Очистить');
    } }]);
  }
  async function showTrash() {
    const my = ++trashSeq, t = await api('GET', '/files/trash');
    if (my !== trashSeq || !main.isConnected) return;
    sh.trash = true; sh.conf = { ...sh.conf, trash: t.trash, trash_days: t.trash_days };
    sh.panes.forEach(p => { p.clear(); p.card.classList.add('hidden'); }); trashBox.classList.remove('hidden');
    buttons(); sh.active.paint();
    const restore = it => guard(async () => {
      let decision = '';
      for (;;) {
        try { await api('POST', '/files/trash/' + it.id + '/restore', { decision }); break; } catch (e) {
          if (!e.data || !e.data.conflicts) throw e;
          const c = e.data.conflicts[0], a = await fmAsk({ ...c, options: c.options.filter(o => o !== 'skip') }, 0);
          if (!a) return;
          decision = a.decision;
        }
      }
      toast('Восстановлено: ' + it.path); await showTrash();
    });
    trashBox.replaceChildren(h('div', { class: 'card' },
      h('div', { class: 'row sp gap-b' }, h('div', { class: 'row' }, h('a', { class: 'btn sm', href: '#files' }, '← К файлам'), h('h2', { class: 'fm-h' }, 'Корзина')), h('div', { class: 'row' }, h('button', { class: 'sm', onclick: guard(settings) }, 'Настройки'),
        t.items.length ? h('button', { class: 'sm danger', onclick: () => confirmBox('Очистить корзину? Восстановить файлы будет нельзя.', async () => { await api('DELETE', '/files/trash'); await showTrash(); }, 'Очистить') }, 'Очистить') : null)),
      h('p', { class: 'muted small' }, t.trash ? `Файлы хранятся ${fmPlural(t.trash_days, 'день', 'дня', 'дней')}, потом удаляются. Сейчас занято ${fmtBytes(t.items.reduce((s, i) => s + i.size, 0))}.` : 'Корзина отключена: новые файлы удаляются сразу.'),
      table(['Имя', 'Удалён', 'Размер', ''], t.items.map(it => h('tr', { 'data-name': it.name }, h('td', { class: 'wrap' }, h('b', {}, it.name), h('div', { class: 'muted small mono wrap' }, it.path)), h('td', { class: 'small muted' }, fmtDate(it.time)), h('td', { class: 'small muted' }, fmtBytes(it.size)),
        actionsCell(h('button', { class: 'sm', onclick: restore(it) }, 'Восстановить'), h('button', { class: 'sm danger', onclick: () => confirmBox('Удалить «' + it.name + '» навсегда?', async () => { await api('DELETE', '/files/trash/' + it.id); await showTrash(); }) }, 'Удалить')))), 'Корзина пуста')));
    document.title = 'Корзина — GoServerPanel';
  }

  // ---------- события страницы ----------
  const busy = () => document.querySelector('.overlay, .ide');
  const keys = e => {
    if (closeSide && e.key === 'Escape') { e.preventDefault(); return closeSide(); }
    if (busy() || sh.trash || e.target.closest('input:not([type=checkbox]), textarea, select, .fm-nav')) return;
    sh.active.keys(e);
  };
  const pasted = e => { if (!sh.trash && sh.active.path && !busy() && e.clipboardData.files.length) fmUploads.add(sh.active.path, [...e.clipboardData.files].map(file => ({ file, rel: file.name === 'image.png' ? 'снимок-' + new Date().toISOString().slice(0, 19).replace(/[T:]/g, '-') + '.png' : file.name }))); };
  const scrolled = () => { if (!raf && !sh.two()) raf = requestAnimationFrame(() => { raf = 0; sh.panes[0].rows(); }); };
  const relayout = guard(layout), changed = guard(async () => { if (!document.querySelector('.ide')) await refresh(); });
  document.addEventListener('keydown', keys); document.addEventListener('paste', pasted);
  addEventListener('scroll', scrolled, { passive: true }); addEventListener('resize', measure); addEventListener('gsp-files', changed);
  wide.addEventListener('change', relayout); roomy.addEventListener('change', relayout);
  const watch = new ResizeObserver(() => sh.each(p => p.rows())); watch.observe(panes);
  const open = async p => {
    if (p === FM_TRASH || p === '/' + FM_TRASH) return showTrash();
    trashSeq++; sh.trash = false; trashBox.classList.add('hidden');
    sh.panes.forEach((x, i) => x.card.classList.toggle('hidden', i > 0 && !sh.two()));
    sh.activate(sh.panes[0]);
    await sh.panes[0].load(p);
  };
  const decode = p => { try { return p.split('/').map(decodeURIComponent).join('/').replace(/(.)\/$/, '$1').replace(/^\/$/, ''); } catch (e) { return ''; } };
  filesNav = p => { if (closeSide) closeSide(); return guard(open)(decode(p)); };
  cleanups.push(() => {
    filesNav = null; trashSeq++; if (closeSide) closeSide(); sh.panes.forEach(p => p.leave());
    document.removeEventListener('keydown', keys); document.removeEventListener('paste', pasted);
    removeEventListener('scroll', scrolled); removeEventListener('resize', measure); removeEventListener('gsp-files', changed);
    wide.removeEventListener('change', relayout); roomy.removeEventListener('change', relayout); watch.disconnect();
    document.body.classList.remove('fm-selecting', 'fm-dragging'); fmDock().bar.replaceChildren();
  });

  const navW = fmPrefs.get().nav; if (navW) body.style.setProperty('--fm-nav', navW + 'px');
  sh.panes.push(fmPane(sh, false)); panes.prepend(sh.panes[0].card);
  sh.activate(sh.panes[0]);
  await open(decode(rest || ''));
  await layout();
}

// ---------- поиск ----------
// Последний поиск помнится до перезагрузки: можно открыть находку и вернуться к списку.
let fmFound = null;

function fmSearch(sh, pane, dir = pane.path) {
  if (!dir) return;
  const old = fmFound && fmFound.dir === dir ? fmFound : null, q = old ? old.q : {};
  const input = (value, placeholder) => h('input', { value: value || '', placeholder, autocapitalize: 'off', autocomplete: 'off', spellcheck: 'false' });
  const name = input(q.name, '*.php или часть имени'), text = input(q.text, 'Например, DB_PASSWORD');
  const re = check('Регулярное выражение', q.regexp), cs = check('Учитывать регистр', q.case);
  const sum = h('div', { class: 'muted small', 'aria-live': 'polite' }), out = h('div', { class: 'fm-found' });
  let ctl = null, last = '';

  const close = fn => () => { m.close(); return guard(fn)(); };
  const line = f => {
    const rows = [];
    if (last !== f.path) {
      last = f.path;
      const rel = f.path.slice(dir.length).replace(/^\//, ''), i = rel.lastIndexOf('/'), kind = fmKind({ is_dir: f.is_dir, name: rel });
      rows.push(h('button', { class: 'fm-hit', title: 'Показать в каталоге: ' + f.path, onclick: close(() => pane.pick(f.path)) }, h('span', { class: 'fm-ico ' + kind }, icon(kind, 18)), h('span', { class: 'wrap' }, i >= 0 ? h('span', { class: 'muted' }, rel.slice(0, i + 1)) : null, h('b', {}, rel.slice(i + 1))), h('span', { class: 'muted small' }, f.is_dir ? '' : fmtBytes(f.size))));
    }
    if (f.line) rows.push(h('button', { class: 'fm-hit fm-hit-line mono small', onclick: close(() => fmEdit(f.path, sh.conf, f.line)) }, h('span', { class: 'muted' }, f.line), h('span', { class: 'ellipsis' }, f.text)));
    return rows;
  };
  const total = (n, end) => !end ? `Ищу… найдено ${n}` : (n ? 'Найдено: ' + n : 'Ничего не найдено') + (end.partial ? '. Показана только часть, уточните запрос' : '') + (end.timeout ? '. Поиск остановлен через 30 секунд, выберите каталог поменьше' : '') + (end.error ? '. ' + end.error : '');

  async function run() {
    if (ctl) ctl.abort();
    const my = ctl = new AbortController(), v = { name: name.value.trim(), text: text.value, regexp: re.get(), case: cs.get() };
    const p = new URLSearchParams({ path: dir, name: v.name, text: v.text }); if (v.regexp) p.set('regexp', 1); if (v.case) p.set('case', 1);
    out.replaceChildren(); last = ''; sum.textContent = 'Ищу…';
    const items = [];
    try {
      const r = await fetch('/api/files/search?' + p, { headers: { 'X-Requested-With': 'gsp' }, signal: my.signal });
      if (r.status === 401) { ME = null; return renderLogin(); }
      if (!r.ok) throw new Error((await r.json().catch(() => ({}))).error || 'HTTP ' + r.status);
      const rd = r.body.pipeThrough(new TextDecoderStream()).getReader();
      let buf = '', end = null;
      for (;;) {
        const { value, done } = await rd.read(); if (done) break;
        const part = (buf + value).split('\n'); buf = part.pop();
        const got = part.filter(Boolean).map(x => JSON.parse(x)); if (got.length && got[got.length - 1].end) end = got.pop();
        items.push(...got); out.append(...got.flatMap(line)); sum.textContent = total(items.length, end);
      }
      if (!end) throw new Error('поиск прерван: нет связи с панелью');
      fmFound = { dir, q: v, items, end };
    } catch (e) { if (my === ctl && e.name !== 'AbortError') sum.textContent = 'Ошибка: ' + e.message; }
  }
  const m = modal('Поиск в «' + (fmBase(dir) || dir) + '»', h('div', {}, h('div', { class: 'fm-search' }, field('Имя файла', name), field('Текст внутри', text)), h('div', { class: 'fm-search-opts' }, re.el, cs.el), sum, out),
    [{ label: 'Закрыть' }, { label: 'Найти', primary: true, onclick: () => { run(); return false; } }], true);
  const remove = m.el.remove.bind(m.el); m.el.remove = () => { if (ctl) ctl.abort(); remove(); };
  for (const i of [name, text]) i.addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); run(); } });
  if (old) { out.append(...old.items.flatMap(line)); sum.textContent = total(old.items.length, old.end); }
}

// ---------- разрешённые каталоги ----------
async function fmRootsDialog(sh, done) {
  let r = await api('GET', '/files');
  const list = h('div', { class: 'fm-roots' }), add = h('input', { placeholder: '/srv/projects', class: 'mono', autocapitalize: 'off', autocomplete: 'off', spellcheck: 'false', 'aria-label': 'Путь к каталогу' }), err = h('div', { class: 'fm-broken small', role: 'alert' });
  const save = async roots => {
    err.textContent = '';
    try { await api('PUT', '/files/roots', { roots }); r = await api('GET', '/files'); add.value = ''; draw(); await done(); } catch (e) { err.textContent = e.message; }
  };
  const draw = () => list.replaceChildren(...r.roots.filter(p => !r.extra_roots.includes(p)).map(p => h('div', { class: 'fm-root' }, icon('lock', 16), h('span', { class: 'mono wrap' }, p), h('span', { class: 'muted small' }, 'config.yaml'))),
    ...r.extra_roots.map(p => h('div', { class: 'fm-root' }, icon('folder', 16), h('span', { class: 'mono wrap' }, p, r.roots.includes(p) ? null : h('span', { class: 'fm-broken small' }, ' — не найден')), h('button', { class: 'iconbtn', title: 'Убрать из списка', 'aria-label': 'Убрать ' + p, onclick: () => save(r.extra_roots.filter(x => x !== p)) }, '✕'))));
  const put = () => { const p = add.value.trim(); if (p) return save([...r.extra_roots, p]); };
  add.addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); put(); } });
  draw();
  modal('Разрешённые каталоги', h('div', {}, h('p', { class: 'muted small' }, 'Файловый менеджер работает только внутри этих каталогов. Удаление из списка не трогает файлы на диске.'), list,
    h('div', { class: 'fm-root-add' }, add, h('button', { onclick: put }, 'Добавить')), err), [{ label: 'Закрыть' }]);
}
