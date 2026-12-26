'use strict';
// Архивы в файловом менеджере: создание, просмотр содержимого, распаковка.

const FM_ARCHIVE = /\.(zip|tar|tgz|tbz2?|txz|tzst|gz|bz2|xz|zst|7z|rar)$/i;
const fmIsArchive = e => !e.is_dir && !e.broken && FM_ARCHIVE.test(e.name);
const fmStem = n => n.replace(/\.(tar\.)?[^.]+$/i, '') || 'архив';
const FM_FORMATS = [['zip', 'ZIP — откроется везде'], ['tar.gz', 'TAR.GZ — сохраняет владельцев и права'], ['tar.zst', 'TAR.ZST — быстро и плотно', 'zstd'], ['tar.xz', 'TAR.XZ — плотно, но медленно', 'xz'],
  ['tar.bz2', 'TAR.BZ2', 'bzip2'], ['7z', '7z — плотно', 'bsdtar'], ['tar', 'TAR — без сжатия']];

// Предложение поставить недостающую программу. need() — какая нужна сейчас.
function fmToolBox(need) {
  const box = h('div', { class: 'banner hidden' });
  let state = { missing: [], packages: {} };
  const draw = () => {
    const t = need(), miss = t && state.missing.includes(t);
    box.classList.toggle('hidden', !miss);
    if (miss) box.replaceChildren(h('div', { class: 'row sp' }, h('span', {}, 'Для этого формата нужен пакет ' + state.packages[t] + '.'), h('button', { class: 'sm', onclick: guard(async ev => {
      const b = ev.target; b.disabled = true; b.textContent = 'Устанавливаю…';
      try {
        const { job } = await api('POST', '/files/archive/install', { tool: t });
        fmTasks.watch(job, 'Установка пакета ' + state.packages[t]);
        for (;;) {
          await new Promise(r => setTimeout(r, 1000));
          const j = await api('GET', '/jobs/' + job);
          if (j.status !== 'running') { if (j.status !== 'done') throw new Error(j.error || 'не удалось установить пакет'); break; }
          if (!box.isConnected) return;
        }
        await load();
      } finally { b.disabled = false; b.textContent = 'Установить'; }
    }) }, 'Установить')));
    return miss;
  };
  const load = async () => { state = await api('GET', '/files/archive/tools'); draw(); };
  guard(load)();
  return { el: box, draw };
}

function fmPack(paths, dir, done) {
  const saved = (() => { try { return JSON.parse(localStorage.getItem('gsp-pack')) || {}; } catch (e) { return {}; } })();
  const name = h('input', { value: paths.length === 1 ? fmBase(paths[0]) : fmBase(dir), autocapitalize: 'off', spellcheck: 'false' });
  const format = h('select', {}, FM_FORMATS.map(([v, l]) => h('option', { value: v }, l)));
  format.value = FM_FORMATS.some(f => f[0] === saved.format) ? saved.format : 'zip';
  const level = h('select', {}, [[1, 'быстрее'], [6, 'обычно'], [9, 'плотнее']].map(([v, l]) => h('option', { value: v }, l))); level.value = saved.level || 6;
  const exclude = h('input', { value: saved.exclude || '', placeholder: 'node_modules, .git, *.log', autocapitalize: 'off', spellcheck: 'false' });
  const tool = fmToolBox(() => (FM_FORMATS.find(f => f[0] === format.value) || [])[2]);
  const lvl = field('Сжатие', level);
  const draw = () => { tool.draw(); lvl.classList.toggle('hidden', format.value === 'tar'); };
  format.addEventListener('change', draw); draw();
  modal('Создать архив', h('div', {}, h('p', { class: 'muted small' }, paths.length === 1 ? fmBase(paths[0]) : fmObjects(paths.length)), field('Имя', name, 'Расширение добавится само'), h('div', { class: 'grid2' }, field('Формат', format), lvl), tool.el,
    field('Не включать', exclude, 'Имена или маски через запятую')), [{ label: 'Отмена' }, { label: 'Создать', primary: true, onclick: async () => {
    if (tool.draw()) throw new Error('Сначала установите пакет или выберите другой формат');
    localStorage.setItem('gsp-pack', JSON.stringify({ format: format.value, level: +level.value, exclude: exclude.value }));
    if (await fmOp({ action: 'archive', paths, dest: dir, name: name.value.trim(), format: format.value, level: +level.value, exclude: exclude.value.split(',').map(x => x.trim()).filter(Boolean) }) && done) done();
  } }]);
}

// what: { items, base } — выборочная распаковка из просмотра
function fmUnpack(paths, dir, what, done) {
  const one = paths.length === 1, stem = one ? fmStem(fmBase(paths[0])) : '';
  const where = h('select', {}, h('option', { value: 'dir' }, one ? 'в новый каталог' : 'каждый в свой каталог'), h('option', { value: 'here' }, 'прямо в этот каталог'));
  const name = h('input', { value: stem, autocapitalize: 'off', spellcheck: 'false' }), dest = h('input', { value: dir, class: 'mono', autocapitalize: 'off', spellcheck: 'false' });
  const exists = h('select', {}, h('option', { value: 'rename' }, 'распаковать рядом под новым именем'), h('option', { value: 'merge_skip' }, 'оставить прежние файлы'), h('option', { value: 'merge' }, 'заменить файлами из архива'));
  const trust = check('Доверяю архиву: не проверять степень сжатия', false);
  const nameF = field('Имя каталога', name);
  const draw = () => nameF.classList.toggle('hidden', where.value !== 'dir' || !one);
  where.addEventListener('change', draw); draw();
  const tool = fmToolBox(() => { for (const p of paths) { const e = fmExt(p); const t = { '7z': 'bsdtar', rar: 'bsdtar', xz: 'xz', txz: 'xz', zst: 'zstd', tzst: 'zstd' }[e]; if (t) return t; } return null; });
  modal('Распаковать', h('div', {}, h('p', { class: 'muted small wrap' }, (one ? fmBase(paths[0]) : fmObjects(paths.length)) + (what && what.items.length ? ': выбрано ' + what.items.length : '')), tool.el,
    field('Каталог', dest), h('div', { class: 'grid2' }, field('Куда', where), nameF), field('Если имя занято', exists), h('details', {}, h('summary', {}, 'Дополнительно'), trust.el)), [{ label: 'Отмена' }, { label: 'Распаковать', primary: true, onclick: async () => {
    if (tool.draw()) throw new Error('Сначала установите пакет');
    if (where.value === 'dir' && one && !name.value.trim()) throw new Error('Введите имя каталога');
    await fmOp({ action: 'extract', paths, dest: dest.value.trim(), name: where.value === 'dir' ? (one ? name.value.trim() : 'архив') : '', exists: exists.value, trust: trust.get(), ...(what || {}) });
    if (done) done();
  } }]);
}

async function fmArchiveView(p, dir) {
  const body = h('div', { class: 'fm-arc' }, 'Читаю оглавление…'), sel = new Set();
  let list = [], at = '', partial = false;
  const tool = fmToolBox(() => ({ '7z': 'bsdtar', rar: 'bsdtar', xz: 'xz', txz: 'xz', zst: 'zstd', tzst: 'zstd' })[fmExt(p)]);
  const m = modal(fmBase(p), h('div', {}, tool.el, body), [{ label: 'Закрыть' }, { label: 'Распаковать…', primary: true, onclick: () => { setTimeout(() => fmUnpack([p], dir, sel.size || at ? { items: sel.size ? [...sel] : [at], base: at } : null), 0); } }], true);
  const go = m.el.querySelector('button.primary');
  const draw = () => {
    const kids = new Map(), pre = at ? at + '/' : '';
    for (const e of list) {
      if (!e.name.startsWith(pre) || e.name === at) continue;
      const rest = e.name.slice(pre.length), i = rest.indexOf('/'), n = i < 0 ? rest : rest.slice(0, i);
      const k = kids.get(n) || { name: n, is_dir: i >= 0 || e.is_dir, size: 0, count: 0, link: '' };
      if (i < 0) { k.is_dir = k.is_dir || e.is_dir; k.mod = e.mod; k.link = e.link; }
      if (!e.is_dir) { k.size = e.size < 0 ? -1 : k.size + e.size; k.count++; }
      kids.set(n, k);
    }
    const rows = [...kids.values()].sort((a, b) => b.is_dir - a.is_dir || fmCmp(a.name, b.name));
    const open = to => ev => { ev.preventDefault(); at = to; sel.clear(); draw(); };
    const crumbs = [h('a', { href: '#', onclick: open('') }, 'Архив')];
    at.split('/').filter(Boolean).reduce((q, s) => { q = q ? q + '/' + s : s; crumbs.push(h('a', { href: '#', onclick: open(q) }, s)); return q; }, '');
    crumbs[crumbs.length - 1].classList.add('here');
    const shown = rows.slice(0, 1000);
    body.replaceChildren(partial ? h('div', { class: 'banner' }, 'Архив большой: показана только часть содержимого. Распакуется всё.') : '', h('div', { class: 'fm-trail' }, crumbs.flatMap((c, i) => i ? [h('span', { class: 'muted' }, '›'), c] : [c])),
      h('div', { class: 'fm-arc-list' }, shown.map(k => {
        const full = pre + k.name;
        return h('div', { class: 'fm-arc-row' }, h('label', { class: 'fm-check' }, h('input', { type: 'checkbox', 'aria-label': 'Выбрать ' + k.name, checked: sel.has(full), onchange: e => { if (e.target.checked) sel.add(full); else sel.delete(full); label(); } })),
          h('span', { class: 'fm-ico ' + fmKind(k) }, icon(fmKind(k), 18)), k.is_dir ? h('a', { href: '#', class: 'ellipsis', onclick: open(full) }, k.name) : h('span', { class: 'ellipsis' }, k.name + (k.link ? ' → ' + k.link : '')),
          h('span', { class: 'muted small' }, k.size < 0 ? '' : fmtBytes(k.size)));
      }), rows.length ? null : h('p', { class: 'muted' }, 'Пусто')), rows.length > shown.length ? h('p', { class: 'muted small' }, `Показаны первые ${shown.length} из ${rows.length}`) : '',
      h('p', { class: 'muted small' }, `Всего: ${fmPlural(list.filter(e => !e.is_dir).length, 'файл', 'файла', 'файлов')}`));
    label();
  };
  const label = () => { go.textContent = sel.size ? `Распаковать выбранное (${sel.size})…` : at ? 'Распаковать этот каталог…' : 'Распаковать…'; };
  try { const r = await api('GET', '/files/archive?path=' + encodeURIComponent(p)); list = r.entries; partial = r.partial; draw(); } catch (e) { body.replaceChildren(h('div', { class: 'err-box' }, e.message)); }
}
