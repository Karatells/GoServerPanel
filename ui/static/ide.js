'use strict';
// Редактор файлов: вкладки, дерево, два движка на выбор — Monaco (редактор VS Code) и лёгкий codeEditor.
// На компьютере по умолчанию Monaco, на планшете лёгкий с возможностью переключиться, на телефоне только лёгкий.

const MONACO = '/monaco/0.58.0/vs';
// Имена файлов зависят от версии; что все они есть в архиве, проверяет ui/monaco_test.go.
const MONACO_WORKERS = { json: 'json.worker-BJDtq78O', css: 'css.worker-lEaMCAnc', html: 'html.worker-rsc3ukne', ts: 'ts.worker-UVPVlqGu', editor: 'editor.worker-Dpo8bqBT' };
const IDE_LANG = Object.fromEntries(`php:php phtml:php inc:php html:html htm:html tpl:html vue:html twig:twig css:css scss:scss less:less js:javascript mjs:javascript cjs:javascript jsx:javascript
ts:typescript tsx:typescript json:json map:json webmanifest:json sql:sql yml:yaml yaml:yaml ini:ini conf:ini cfg:ini env:ini htaccess:ini service:ini toml:ini properties:ini sh:shell bash:shell zsh:shell
md:markdown xml:xml svg:xml xsl:xml py:python go:go rb:ruby java:java c:cpp h:cpp cpp:cpp cs:csharp rs:rust lua:lua pl:perl`.trim().split(/\s+/).map(x => x.split(':')));
const ideDevice = () => {
  const coarse = matchMedia('(pointer: coarse)').matches;
  return innerWidth < 600 || (coarse && Math.min(screen.width, screen.height) < 600) ? 'phone' : coarse ? 'tablet' : 'desktop';
};
const ideEngine = () => {
  const d = ideDevice();
  return d === 'phone' ? 'light' : localStorage.getItem('gsp-editor') || (d === 'desktop' ? 'code' : 'light');
};

let monacoReady = null;
function loadMonaco() {
  return monacoReady = monacoReady || new Promise((ok, no) => {
    const fail = () => { monacoReady = null; no(new Error('редактор VS Code не загрузился')); };
    const script = (src, next) => document.head.append(h('script', { src: MONACO + src, onload: next, onerror: fail }));
    // перевод должен загрузиться раньше самого редактора
    script('/nls/lang/ru.js', () => script('/loader.js', () => {
      window.require.config({ paths: { vs: MONACO } });
      window.require(['vs/editor/editor.main'], () => { setupMonaco(window.monaco); ok(window.monaco); }, fail);
    }));
  });
}

function setupMonaco(monaco) {
  const L = monaco.languages;
  // По умолчанию Monaco запускает фоновые потоки из blob:, а политика страницы разрешает только свои файлы.
  const kind = { json: 'json', css: 'css', scss: 'css', less: 'css', html: 'html', handlebars: 'html', razor: 'html', typescript: 'ts', javascript: 'ts' };
  self.MonacoEnvironment = { getWorker: (_, label) => new Worker(`${MONACO}/assets/${MONACO_WORKERS[kind[label] || 'editor']}.js`, { name: label }) };
  L.register({ id: 'nginx' });
  L.setLanguageConfiguration('nginx', { comments: { lineComment: '#' }, brackets: [['{', '}']], autoClosingPairs: [{ open: '{', close: '}' }, { open: '"', close: '"' }, { open: "'", close: "'" }] });
  L.setMonarchTokensProvider('nginx', { tokenizer: {
    root: [[/#.*$/, 'comment'], [/[{};]/, { token: 'delimiter' }], [/[a-z_][\w.]*/, { token: 'keyword', next: '@args' }], [/\s+/, ''], [/./, '']],
    args: [[/#.*$/, 'comment'], [/[{};]/, { token: 'delimiter', next: '@pop' }], [/\$\{?\w+\}?/, 'variable'], [/"([^"\\]|\\.)*"|'([^'\\]|\\.)*'/, 'string'], [/\b\d+[kmgshd]?\b/i, 'number'], [/[^\s{};"'#$]+/, ''], [/\s+/, ''], [/./, '']],
  } });
  const doc = k => ({ value: `**${k}** — ${NGX_HINTS[k]}` });
  L.registerCompletionItemProvider('nginx', { provideCompletionItems(model, pos) {
    const w = model.getWordUntilPosition(pos), range = { startLineNumber: pos.lineNumber, endLineNumber: pos.lineNumber, startColumn: w.startColumn, endColumn: w.endColumn };
    return { suggestions: Object.keys(NGX_HINTS).map(k => ({ label: k, kind: L.CompletionItemKind.Property, insertText: k, detail: NGX_HINTS[k], range })) };
  } });
  L.registerHoverProvider('nginx', { provideHover(model, pos) { const w = model.getWordAtPosition(pos); return w && NGX_HINTS[w.word] ? { contents: [doc(w.word)] } : null; } });
}

// ---------- дерево каталогов ----------
// files: показывать ли файлы. onOpen(path, isDir, entry)
function fmTree({ roots, name, files, onOpen }) {
  const el = h('div', { class: 'fm-tree', role: 'tree' }), nodes = new Map();
  let cur = '';
  const node = (path, name, dir, depth, entry) => {
    const kids = h('div', { role: 'group' }), kind = dir ? 'folder' : fmKind(entry);
    const n = { path, dir, open: false, kids };
    const arrow = h('span', { class: 'fm-arrow' }, dir ? '›' : '');
    n.row = h('button', { class: 'fm-node', role: 'treeitem', style: `padding-left:${6 + depth * 14}px`, title: path, 'data-path': path, 'data-drop': dir ? path : null, onclick: guard(async e => {
      if (dir && (e.target === arrow || files)) await toggle(n); else { if (dir && !n.open) toggle(n); onOpen(path, dir, entry); }
    }) }, arrow, h('span', { class: 'fm-ico ' + kind }, icon(kind, 16)), h('span', { class: 'ellipsis' }, name));
    n.fill = async () => {
      const r = await api('GET', '/files?path=' + encodeURIComponent(path));
      const list = r.entries.filter(x => !x.broken && !x.special && (files || x.is_dir)).sort((a, b) => b.is_dir - a.is_dir || fmCmp(a.name, b.name));
      const old = new Map([...nodes].filter(([p, x]) => x.open && p.startsWith(path + '/')));
      for (const p of [...nodes.keys()]) if (p.startsWith(path + '/')) nodes.delete(p);
      kids.replaceChildren(...list.slice(0, 1000).flatMap(x => node(fmJoin(path, x.name), x.name, x.is_dir, depth + 1, x)));
      if (list.length > 1000) kids.append(h('div', { class: 'muted small fm-node' }, `… ещё ${list.length - 1000}`));
      mark();
      for (const p of old.keys()) if (nodes.has(p) && fmParent(p) === path) { const k = nodes.get(p); await toggle(k, true); }
    };
    n.arrow = arrow;
    nodes.set(path, n);
    return [n.row, kids];
  };
  const toggle = async (n, on = !n.open) => {
    n.open = on; n.arrow.classList.toggle('open', on); n.row.setAttribute('aria-expanded', on);
    if (on) { try { await n.fill(); } catch (e) { n.open = false; n.arrow.classList.remove('open'); throw e; } } else n.kids.replaceChildren();
  };
  const mark = () => nodes.forEach((n, p) => n.row.classList.toggle('on', p === cur));
  el.replaceChildren(...roots.flatMap(r => node(r, name || r, true, 0, { name: r, is_dir: true })));
  return {
    el,
    async reveal(path) {
      cur = path;
      const root = roots.filter(r => path === r || path.startsWith(r + '/')).sort((a, b) => b.length - a.length)[0];
      if (!root) return mark();
      let p = root;
      for (const seg of ['', ...path.slice(root.length).split('/').filter(Boolean)]) {
        if (seg) p = fmJoin(p, seg);
        const n = nodes.get(p);
        if (!n || p === path) break;
        if (!n.open) await toggle(n, true).catch(() => { });
      }
      if (!files) { const own = nodes.get(path); if (own && !own.open) await toggle(own, true).catch(() => { }); }
      mark();
      const n = nodes.get(path), box = n && el.closest('.fm-nav, .ide-side'); // не scrollIntoView: он сдвинул бы и страницу
      if (box) { const a = n.row.getBoundingClientRect(), b = box.getBoundingClientRect(); if (a.top < b.top || a.bottom > b.bottom) box.scrollTop += a.top - b.top - b.height / 3; }
    },
    async expand(path) { const n = nodes.get(path); if (n && !n.open) await toggle(n, true); },
    async refresh(path) { const n = nodes.get(path), box = el.closest('.fm-nav, .ide-side'), y = box && box.scrollTop; if (n && n.open) await n.fill().catch(() => { }); if (box) box.scrollTop = y; },
  };
}

// ---------- окно редактора ----------
let ide = null;

// fmEdit открывает файл. Возвращает false, если это не текст.
async function fmEdit(path, conf, line) {
  if (ide && ide.has(path)) return ide.show(path, line);
  const r = await api('GET', '/files/read?path=' + encodeURIComponent(path));
  if (ide && ide.has(path)) return ide.show(path, line); // второй щелчок, пока файл читался
  if (!ide) ide = createIDE(conf);
  ide.add(path, r, line);
}
// fmEditFolder открывает папку: в дереве только она, файлы выбирают там же.
function fmEditFolder(path, conf) { if (!ide) ide = createIDE(conf, path); }
const fmCanFolder = () => ideDevice() !== 'phone';

function createIDE(conf, folder) {
  const docs = [];
  let cur = null, engine = folder ? 'code' : ideEngine(), mono = null, ed = null, light = null, force = false, timer = 0;
  const tabs = h('div', { class: 'ide-tabs', role: 'tablist' }), host = h('div', { class: 'ide-host' }), msg = h('div', { class: 'ide-msg' }), foot = h('div', { class: 'ide-foot muted small' });
  const tree = fmTree({ roots: folder ? [folder] : conf.roots, name: folder && (fmBase(folder) || folder), files: true, onOpen: guard(async (p, dir, e) => {
    if (dir) return;
    if (fmIsArchive(e)) return fmArchiveView(p, fmParent(p));
    if (fmMediaKind(e)) return fmMedia([e], e, fmParent(p));
    await fmEdit(p, conf); if (innerWidth < 1100) root.classList.remove('side');
  }) });
  const menuBtn = h('button', { class: 'iconbtn', 'aria-label': 'Действия', title: 'Действия', onclick: e => menu(e.currentTarget) }, icon('more', 18));
  const saveBtn = h('button', { class: 'primary sm', onclick: () => guard(save)() }, 'Сохранить');
  const root = h('div', { class: 'ide' + (folder || innerWidth >= 1100 ? ' side' : ''), role: 'dialog', 'aria-label': 'Редактор' },
    h('div', { class: 'ide-top' }, h('button', { class: 'iconbtn', title: 'Дерево файлов', 'aria-label': 'Дерево файлов', onclick: () => root.classList.toggle('side') }, icon('folder', 18)), tabs, saveBtn,
      menuBtn, h('button', { class: 'iconbtn', 'aria-label': 'Закрыть редактор', title: 'Закрыть редактор', onclick: () => history.back() }, '✕')),
    h('div', { class: 'ide-mid' }, h('div', { class: 'ide-side' }, tree.el), h('div', { class: 'ide-main' }, msg, host)), foot);
  document.body.append(root); document.body.classList.add('ide-open');
  const unfit = fitViewport(root);
  history.pushState({ ide: 1 }, '', location.hash); // «Назад» закрывает редактор, а не уводит со страницы

  const text = d => d.get ? d.get() : d.text;
  const dirty = d => text(d) !== d.saved;
  const key = d => 'gsp-edit:file:' + d.path;
  const touch = () => { clearTimeout(timer); timer = setTimeout(() => {
    if (!cur) return;
    const t = text(cur), was = cur.dirty; cur.dirty = t !== cur.saved;
    try { if (cur.dirty && t.length < 300000) localStorage.setItem(key(cur), t); else localStorage.removeItem(key(cur)); } catch (e) { /* нет места */ }
    if (was !== cur.dirty) drawTabs();
  }, 200); };

  function drawTabs() {
    tabs.replaceChildren(...docs.map(d => h('div', { class: 'ide-tab' + (d === cur ? ' on' : ''), title: d.path }, h('button', { role: 'tab', 'aria-selected': d === cur, onclick: () => show(d.path) }, (d.dirty ? '● ' : '') + d.name), h('button', { class: 'ide-x', 'aria-label': 'Закрыть ' + d.name, onclick: () => closeDoc(d) }, '✕'))));
    const on = tabs.querySelector('.on'); if (on) on.scrollIntoView({ inline: 'nearest', block: 'nearest' });
    saveBtn.disabled = menuBtn.disabled = !cur;
    if (cur) drawFoot();
  }
  function drawFoot(pos) {
    const enc = { 'utf-8': 'UTF-8', 'utf-8-bom': 'UTF-8 с BOM', 'windows-1251': 'Windows-1251' }[cur.enc];
    foot.replaceChildren(h('span', { class: 'ellipsis mono' }, cur.path), h('span', { class: 'ide-info' }, [pos, enc, cur.eol === '\r\n' ? 'CRLF' : 'LF', cur.lang, engine === 'code' ? 'VS Code' : 'лёгкий редактор'].filter(Boolean).join(' · ')));
  }
  const say = (text_, bad, line) => msg.replaceChildren(text_ ? h('div', { class: 'ide-say' + (bad ? ' bad' : '') }, h('span', { class: 'wrap' }, text_), h('span', { class: 'row' }, line ? h('button', { class: 'sm', onclick: () => jump(line) }, 'К строке ' + line) : null, h('button', { class: 'iconbtn', 'aria-label': 'Скрыть', onclick: () => say('') }, '✕'))) : '');
  function jump(line) {
    if (engine === 'code' && ed) { ed.revealLineInCenter(line); ed.setPosition({ lineNumber: line, column: 1 }); ed.focus(); } else if (light) light.goLine(line);
  }

  // ---------- движки ----------
  async function mount() {
    const d = cur;
    if (!d) return;
    if (engine === 'code') {
      if (!mono) {
        host.replaceChildren(h('p', { class: 'muted ide-wait' }, 'Загружаю VS Code…'));
        try { mono = await loadMonaco(); } catch (e) { toast(e.message + ': открыт лёгкий редактор', true); engine = 'light'; return mount(); }
        if (!ide || cur !== d) return ide && mount();
      }
      light = null;
      if (!ed) {
        const box = h('div', { class: 'ide-code' }); host.replaceChildren(box);
        ed = mono.editor.create(box, { model: null, automaticLayout: true, fontSize: 14, theme: document.documentElement.dataset.theme === 'dark' ? 'vs-dark' : 'vs', wordBasedSuggestions: 'allDocuments', fixedOverflowWidgets: true, scrollBeyondLastLine: false, minimap: { enabled: innerWidth >= 1100 }, bracketPairColorization: { enabled: true }, stickyScroll: { enabled: true }, mouseWheelZoom: true, padding: { top: 8 } });
        ed.onDidChangeCursorPosition(e => cur && drawFoot(`${e.position.lineNumber}:${e.position.column}`));
      }
      if (!d.model) {
        d.model = mono.editor.createModel(d.text, d.lang, mono.Uri.file(d.path));
        d.model.setEOL(mono.editor.EndOfLineSequence.LF);
        d.model.onDidChangeContent(touch);
      }
      d.get = () => d.model.getValue();
      ed.setModel(d.model); if (d.view) ed.restoreViewState(d.view);
      ed.focus();
    } else {
      light = codeEditor(d.text, { tall: true, lang: d.lang });
      d.get = () => light.get();
      const mine = light;
      light.onChange(() => { if (light === mine) touch(); });
      host.replaceChildren(light.el);
      if (ideDevice() === 'desktop') light.ta.focus();
    }
    drawFoot();
    if (d.line) { jump(d.line); d.line = 0; }
  }
  // ни одного файла: дерево остаётся, можно открыть следующий
  function empty() {
    cur = null; light = null; if (ed) { ed.dispose(); ed = null; }
    say(''); drawTabs(); foot.replaceChildren(h('span', { class: 'ellipsis mono' }, folder || ''));
    host.replaceChildren(h('div', { class: 'ide-empty muted' }, icon('code', 40), h('p', {}, 'Нет открытых файлов. Выберите файл в дереве.'),
      h('div', { class: 'row' }, h('button', { onclick: () => root.classList.add('side') }, 'Показать дерево'), h('button', { onclick: () => history.back() }, 'Закрыть редактор'))));
    tree.reveal('');
  }
  // перед сменой вкладки или движка текст забирается в документ
  function stash() {
    if (!cur || !cur.get) return;
    cur.text = cur.get(); cur.dirty = cur.text !== cur.saved;
    if (engine === 'code') { if (ed) cur.view = ed.saveViewState(); } else cur.get = null;
  }
  function drop() { stash(); if (ed) { ed.dispose(); ed = null; } for (const d of docs) { if (d.model) { d.text = d.model.getValue(); d.model.dispose(); d.model = null; } d.get = null; } light = null; }
  function setEngine(e) { drop(); engine = e; localStorage.setItem('gsp-editor', e); mount(); }

  function show(path, line) { const d = docs.find(x => x.path === path); if (d && line) { if (d === cur) return jump(line); d.line = line; } if (!d || d === cur) return; stash(); cur = d; say(''); drawTabs(); mount(); tree.reveal(path); }
  function fill(d, r) {
    d.crlf = (r.content.match(/\r\n/g) || []).length; const lf = (r.content.match(/\n/g) || []).length - d.crlf;
    d.eol = d.crlf > lf ? '\r\n' : '\n'; d.mixed = d.crlf > 0 && lf > 0;
    d.text = d.saved = r.content.replace(/\r\n?/g, '\n'); d.enc = r.encoding; d.etag = r.etag; d.dirty = false;
  }
  function add(path, r, line) {
    const name = fmBase(path), inNginx = conf.nginx_dir && path.startsWith(conf.nginx_dir + '/');
    const rel = inNginx ? path.slice(conf.nginx_dir.length + 1) : '';
    const d = { path, name, inNginx, line, nginx: rel === 'nginx.conf' || /^(conf\.d\/[\w.-]+\.conf|snippets\/[\w.-]+)$/.test(rel) ? rel : '' };
    d.lang = inNginx && !/\.(html|php|pem|crt|key)$/.test(name) ? 'nginx' : IDE_LANG[fmExt(name)] || (/^\.(env|htaccess|gitignore|user\.ini)/.test(name) ? 'ini' : /^dockerfile$/i.test(name) ? 'dockerfile' : 'plaintext');
    fill(d, r); stash(); docs.push(d); cur = d; drawTabs();
    const draft = localStorage.getItem(key(d));
    say(d.mixed ? 'В файле смешаны концы строк Windows и Linux. При сохранении они станут одинаковыми.' : '');
    mount(); tree.reveal(path);
    if (draft != null && draft !== d.saved) {
      msg.replaceChildren(h('div', { class: 'ide-say' }, h('span', {}, 'В этом браузере осталась несохранённая правка файла.'), h('span', { class: 'row' }, h('button', { class: 'sm', onclick: () => { put(d, draft); say(''); } }, 'Восстановить'), h('button', { class: 'sm', onclick: () => { localStorage.removeItem(key(d)); say(''); } }, 'Выбросить'))));
    } else localStorage.removeItem(key(d));
  }
  function put(d, t) { d.text = t; if (d.model) d.model.pushEditOperations([], [{ range: d.model.getFullModelRange(), text: t }], () => null); else if (d === cur && light) light.set(t); touch(); }

  // ---------- сохранение ----------
  async function save(d = cur) {
    if (!d) return;
    const t = text(d), body = d.eol === '\r\n' ? t.replace(/\n/g, '\r\n') : t;
    saveBtn.disabled = true; say('');
    try {
      if (d.nginx) {
        if (d.etag && (await api('GET', '/files/read?path=' + encodeURIComponent(d.path))).etag !== d.etag) return conflict(d);
        try { await api('PUT', '/nginx/file', { name: d.nginx, content: t }); } catch (e) {
          const m = new RegExp(d.name.replace(/[.]/g, '[.]') + ':(\\d+)').exec(e.message) || /строка (\d+)/.exec(e.message);
          return say('Не сохранено. ' + e.message, true, m && +m[1]);
        }
        const r = await api('GET', '/files/read?path=' + encodeURIComponent(d.path)); d.etag = r.etag; d.eol = '\n';
        done(d, t); toast('Сохранено: nginx -t пройден, nginx перезагружен'); checkPending();
        return;
      }
      try { d.etag = (await api('PUT', '/files/write', { path: d.path, content: body, encoding: d.enc, etag: d.etag })).etag; } catch (e) {
        if (e.data && e.data.changed) return conflict(d);
        const m = /строка (\d+)/.exec(e.message);
        return say('Не сохранено. ' + e.message, true, m && +m[1]);
      }
      done(d, t); toast('Сохранено: ' + d.name);
      await lint(d, t);
    } finally { saveBtn.disabled = !cur; }
  }
  function done(d, t) { d.saved = t; d.dirty = text(d) !== t; if (!d.dirty) localStorage.removeItem(key(d)); drawTabs(); }
  // проверка после сохранения только сообщает: файл уже записан
  async function lint(d, t) {
    let bad = null;
    if (d.lang === 'php') { try { bad = (await api('POST', '/files/check', { content: t })).problem; } catch (e) { /* php в системе нет */ } }
    if (d.lang === 'json' && t.trim()) { try { JSON.parse(t); } catch (e) { const m = /position (\d+)/.exec(e.message); bad = { line: m ? t.slice(0, +m[1]).split('\n').length : 0, message: 'JSON: ' + e.message }; } }
    if (d.inNginx) { const r = await api('POST', '/nginx/test'); if (!r.ok) bad = { line: 0, message: r.output }; else return say('nginx -t пройден. Изменения начнут действовать после перезагрузки nginx (раздел «Веб-сервер»).'); }
    if (bad && cur === d) {
      say('Сохранено, но есть ошибка. ' + bad.message, true, bad.line);
      if (d.model && bad.line) mono.editor.setModelMarkers(d.model, 'gsp', [{ severity: mono.MarkerSeverity.Error, message: bad.message, startLineNumber: bad.line, endLineNumber: bad.line, startColumn: 1, endColumn: 1000 }]);
    } else if (d.model) mono.editor.setModelMarkers(d.model, 'gsp', []);
  }
  const disk = d => api('GET', '/files/read?path=' + encodeURIComponent(d.path));
  function conflict(d) {
    modal('Файл изменился', h('p', {}, 'Пока файл был открыт, его изменил кто-то ещё. Что сделать с вашей версией?'), [{ label: 'Отмена' },
      engine === 'code' ? { label: 'Показать различия', onclick: async () => { await diff(d); return false; } } : null,
      { label: 'Сохранить рядом', onclick: async () => {
        const dot = d.name.lastIndexOf('.'), name = dot > 0 ? d.name.slice(0, dot) + ' (моя версия)' + d.name.slice(dot) : d.name + ' (моя версия)', p = fmJoin(fmParent(d.path), name);
        await api('POST', '/files/create', { path: p, dir: false }); await api('PUT', '/files/write', { path: p, content: text(d), encoding: d.enc, etag: '' }); toast('Сохранено: ' + name);
      } },
      { label: 'Открыть новую', onclick: async () => reload(d) }, { label: 'Перезаписать', primary: true, onclick: async () => { d.etag = ''; await save(d); } }].filter(Boolean));
  }
  async function reload(d) { const r = await disk(d); fill(d, r); const t = d.saved; put(d, t); d.dirty = false; localStorage.removeItem(key(d)); drawTabs(); }
  async function diff(d) {
    const r = await disk(d), box = h('div', { class: 'ide-diff' });
    const m = modal('На диске → в редакторе', box, [{ label: 'Закрыть' }], true);
    const de = mono.editor.createDiffEditor(box, { automaticLayout: true, readOnly: true, renderSideBySide: innerWidth > 1000, theme: document.documentElement.dataset.theme === 'dark' ? 'vs-dark' : 'vs' });
    const a = mono.editor.createModel(r.content.replace(/\r\n?/g, '\n'), d.lang), b = mono.editor.createModel(text(d), d.lang);
    de.setModel({ original: a, modified: b });
    const remove = m.el.remove.bind(m.el); m.el.remove = () => { remove(); de.dispose(); a.dispose(); b.dispose(); };
  }

  // ---------- меню и закрытие ----------
  function menu(el) {
    const d = cur, enc = (v, l) => ({ label: l, on: d.enc === v, run: () => { d.enc = v; d.saved = null; touch(); drawFoot(); } });
    fmMenu(d.name, [{ label: 'Сохранить', key: 'Ctrl S', run: () => save() }, docs.length > 1 ? { label: 'Сохранить все', run: async () => { stash(); for (const x of docs) if (x.dirty || dirty(x)) await save(x); } } : null,
      { label: 'Прочитать с диска заново', run: () => { if (dirty(d)) confirmBox('Несохранённые правки пропадут. Прочитать файл заново?', () => reload(d), 'Прочитать'); else return reload(d); } },
      engine === 'code' ? { label: 'Различия с диском', run: () => diff(d) } : null, engine === 'code' ? { label: 'Палитра команд', key: 'F1', run: () => { ed.focus(); ed.trigger('', 'editor.action.quickCommand'); } } : null, '-',
      ideDevice() === 'phone' ? null : { label: engine === 'code' ? 'Лёгкий редактор' : 'Открыть в VS Code', icon: 'code', run: () => setEngine(engine === 'code' ? 'light' : 'code') }, '-',
      enc('utf-8', 'UTF-8'), enc('utf-8-bom', 'UTF-8 с BOM'), enc('windows-1251', 'Windows-1251'), '-',
      { label: 'Концы строк LF (Linux)', on: d.eol === '\n', run: () => { d.eol = '\n'; d.saved = null; touch(); drawFoot(); } }, { label: 'Концы строк CRLF (Windows)', on: d.eol === '\r\n', disabled: !!d.nginx, run: () => { d.eol = '\r\n'; d.saved = null; touch(); drawFoot(); } }], fmUnder(el));
  }
  function forget(d) {
    localStorage.removeItem(key(d));
    const i = docs.indexOf(d); if (i < 0) return;
    docs.splice(i, 1);
    if (d === cur) { clearTimeout(timer); cur = null; light = null; if (ed) ed.setModel(null); } // до dispose: к закрытому файлу больше не обращаемся
    if (d.model) d.model.dispose();
    if (!docs.length) { empty(); if (ideDevice() === 'phone') history.back(); return; }
    if (!cur) { const n = docs[Math.min(i, docs.length - 1)]; show(n.path); } else drawTabs();
  }
  function closeDoc(d) {
    if (!dirty(d)) return forget(d);
    modal('Сохранить изменения?', h('p', { class: 'wrap' }, d.name), [{ label: 'Отмена' }, { label: 'Не сохранять', onclick: () => forget(d) }, { label: 'Сохранить', primary: true, onclick: async () => { await save(d); if (!dirty(d)) forget(d); } }]);
  }
  function destroy() {
    clearTimeout(timer); window.removeEventListener('popstate', back); window.removeEventListener('beforeunload', leave);
    for (const d of docs) if (d.model) d.model.dispose();
    if (ed) ed.dispose();
    ed = cur = null; docs.length = 0;
    unfit(); root.remove(); document.body.classList.remove('ide-open'); ide = null; fmChanged();
  }
  const back = () => {
    if (history.state && history.state.ide) return;
    stash();
    const bad = docs.filter(d => dirty(d));
    if (force || !bad.length) return destroy();
    history.pushState({ ide: 1 }, '', location.hash);
    modal('Закрыть редактор?', h('p', { class: 'wrap' }, 'Не сохранено: ' + bad.map(d => d.name).join(', ')), [{ label: 'Отмена' },
      { label: 'Не сохранять', onclick: () => { for (const d of bad) localStorage.removeItem(key(d)); force = true; history.back(); } },
      { label: 'Сохранить и закрыть', primary: true, onclick: async () => { for (const d of bad) await save(d); if (!docs.some(dirty)) { force = true; history.back(); } } }]);
  };
  const leave = e => { if (docs.some(dirty)) e.preventDefault(); };
  window.addEventListener('popstate', back); window.addEventListener('beforeunload', leave);
  root.addEventListener('keydown', e => { if ((e.ctrlKey || e.metaKey) && e.code === 'KeyS') { e.preventDefault(); e.stopPropagation(); guard(save)(); } }, true);
  if (folder) { empty(); guard(tree.expand)(folder); if (engine === 'code') loadMonaco().catch(() => { }); }
  return { has: p => docs.some(d => d.path === p), show, add };
}

// ---------- просмотр картинок, звука, видео ----------
const FM_MEDIA = Object.fromEntries([['image', 'png jpg jpeg gif webp avif bmp ico svg'], ['video', 'mp4 webm mov'], ['audio', 'mp3 ogg wav m4a flac'], ['pdf', 'pdf']].flatMap(([k, l]) => l.split(' ').map(x => [x, k])));
const fmMediaKind = e => !e.is_dir && !e.broken && FM_MEDIA[fmExt(e.name)];
const fmViewURL = p => '/api/files/view?path=' + encodeURIComponent(p);

function fmMedia(list, cur, dir) {
  if (fmMediaKind(cur) === 'pdf') return window.open(fmViewURL(fmJoin(dir, cur.name)), '_blank', 'noopener');
  list = list.filter(e => ['image', 'video', 'audio'].includes(fmMediaKind(e)));
  let at = 0, sx = null;
  const stage = h('div', { class: 'fm-stage' }), title = h('b', { class: 'ellipsis' }), info = h('span', { class: 'small' });
  const go = d => { at = (at + d + list.length) % list.length; draw(); };
  const box = h('div', { class: 'overlay fm-view', role: 'dialog', tabindex: '-1' }, h('div', { class: 'fm-view-top' }, title, info, h('a', { class: 'btn sm', 'data-dl': '', download: '' }, 'Скачать'), h('button', { class: 'iconbtn', 'aria-label': 'Закрыть', onclick: () => box.remove() }, '✕')), stage,
    list.length > 1 ? h('button', { class: 'fm-prev', 'aria-label': 'Предыдущий', onclick: () => go(-1) }, '‹') : null, list.length > 1 ? h('button', { class: 'fm-next', 'aria-label': 'Следующий', onclick: () => go(1) }, '›') : null);
  function draw() {
    const e = list[at], p = fmJoin(dir, e.name), kind = fmMediaKind(e), src = fmViewURL(p) + '&v=' + encodeURIComponent(e.mod);
    title.textContent = e.name; info.textContent = fmtBytes(e.size) + (list.length > 1 ? ` · ${at + 1} из ${list.length}` : '');
    box.querySelector('[data-dl]').href = '/api/files/download?path=' + encodeURIComponent(p);
    const bad = () => stage.replaceChildren(h('p', {}, 'Браузер не смог показать этот файл'));
    stage.replaceChildren(kind === 'image' ? h('img', { src, alt: e.name, onerror: bad, onload: ev => { if (ev.target.naturalWidth) info.textContent = ev.target.naturalWidth + '×' + ev.target.naturalHeight + ' · ' + info.textContent; } }) : h(kind, { src, controls: true, onerror: bad }));
  }
  box.addEventListener('keydown', e => { if (e.key === 'Escape') box.remove(); if (e.key === 'ArrowLeft') go(-1); if (e.key === 'ArrowRight') go(1); });
  stage.addEventListener('click', e => { if (e.target === stage) box.remove(); });
  stage.addEventListener('touchstart', e => { sx = e.touches.length === 1 ? e.touches[0].clientX : null; }, { passive: true });
  stage.addEventListener('touchend', e => { if (sx == null) return; const d = e.changedTouches[0].clientX - sx; if (Math.abs(d) > 60 && list.length > 1) go(d < 0 ? 1 : -1); sx = null; });
  at = Math.max(0, list.findIndex(e => e.name === cur.name));
  document.body.append(box); draw(); box.focus();
}

// ---------- журнал ----------
async function fmLog(path, onEdit) {
  const pre = h('pre', { class: 'log fm-log' }, 'Читаю…'), q = h('input', { type: 'search', class: 'filter', placeholder: 'Показать строки со словом…', 'aria-label': 'Фильтр' }), follow = check('Следить', true), info = h('span', { class: 'muted small' });
  let lines = [], from = -1, timer = 0;
  const m = modal(fmBase(path), h('div', {}, h('div', { class: 'row gap-b' }, q, follow.el, info), pre), [onEdit ? { label: 'В редакторе', onclick: () => { setTimeout(onEdit, 0); } } : null, { label: 'Закрыть', primary: true }].filter(Boolean), true);
  const draw = () => {
    const s = q.value.toLowerCase(), end = pre.scrollHeight - pre.scrollTop - pre.clientHeight < 40;
    pre.textContent = (s ? lines.filter(l => l.toLowerCase().includes(s)) : lines).join('\n') || (s ? 'Ничего не найдено' : '(пусто)');
    if (end || from < 0) pre.scrollTop = pre.scrollHeight;
  };
  const poll = async () => {
    if (!m.el.isConnected) return;
    if (follow.get() || from < 0) {
      try {
        const first = from < 0, r = await api('GET', `/files/tail?path=${encodeURIComponent(path)}&from=${from}`);
        if (r.text || r.reset) {
          if (r.reset) lines = [];
          const add = r.text.split('\n'); if (lines.length) lines[lines.length - 1] += add.shift(); lines.push(...add);
          lines = lines.slice(-5000); draw();
        } else if (first) draw();
        from = r.from; info.textContent = fmtBytes(r.size); if (first) pre.scrollTop = pre.scrollHeight;
      } catch (e) { info.textContent = e.message; if (from < 0) { pre.textContent = e.message; return; } }
    }
    timer = setTimeout(poll, 2000);
  };
  q.addEventListener('input', draw);
  const remove = m.el.remove.bind(m.el); m.el.remove = () => { clearTimeout(timer); remove(); };
  await poll();
}
