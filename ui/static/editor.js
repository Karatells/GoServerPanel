'use strict';
// Редактор конфигов nginx без внешних библиотек: подсветка поверх textarea, номера строк,
// поиск и замена, дополнение по Tab/Ctrl+Space, подсказка, переход по include, черновик в браузере.

const NGX_HINTS = Object.fromEntries(`
user|Пользователь и группа рабочих процессов
worker_processes|Число рабочих процессов (auto — по числу ядер)
worker_rlimit_nofile|Лимит открытых файлов на процесс
worker_connections|Соединений на один процесс
events|Блок настроек обработки соединений
http|Блок настроек HTTP
stream|Блок проброса TCP и UDP
server|Виртуальный сервер, а внутри upstream — адрес сервера
location|Правила для части адресов
upstream|Группа серверов для балансировки
include|Подключить файл или маску файлов
listen|Адрес и порт, на которых принимать соединения
server_name|Домены этого сервера
root|Каталог с файлами сайта
alias|Подменить путь location на каталог
index|Индексные файлы
try_files|Проверить файлы по порядку, иначе перейти по последнему аргументу
return|Сразу ответить кодом или перенаправить
rewrite|Переписать адрес по регулярному выражению
if|Условие; внутри location безопасны только return и rewrite
set|Задать переменную
error_page|Своя страница для кодов ошибок
access_log|Журнал запросов (off — не вести)
error_log|Журнал ошибок и его уровень
log_format|Свой формат журнала
sendfile|Отдавать файлы средствами ядра
tcp_nopush|Отправлять заголовки и начало файла одним пакетом
tcp_nodelay|Не задерживать мелкие пакеты
keepalive_timeout|Сколько держать соединение открытым
keepalive_requests|Запросов на одно соединение
types_hash_max_size|Размер таблицы типов файлов
server_tokens|Показывать версию nginx в ответах
client_max_body_size|Максимальный размер запроса (загрузки файлов)
client_body_timeout|Сколько ждать тело запроса
client_header_timeout|Сколько ждать заголовки
send_timeout|Сколько ждать клиента при отправке
reset_timedout_connection|Сбрасывать зависшие соединения
gzip|Сжатие ответов
gzip_types|Какие типы сжимать
gzip_comp_level|Степень сжатия 1–9
gzip_vary|Заголовок Vary: Accept-Encoding
gzip_proxied|Сжимать ответы для прокси
gzip_min_length|Не сжимать ответы меньше
proxy_pass|Передать запрос другому серверу
proxy_set_header|Заголовок запроса к upstream
proxy_http_version|Версия HTTP к upstream
proxy_read_timeout|Сколько ждать ответа upstream
proxy_connect_timeout|Сколько ждать соединения с upstream
proxy_send_timeout|Сколько ждать при отправке upstream
proxy_buffering|Буферизовать ответ upstream
proxy_buffers|Число и размер буферов ответа
proxy_cache|Зона кэша ответов прокси
proxy_cache_path|Каталог и зона кэша прокси
proxy_cache_valid|Сколько хранить ответы по кодам
proxy_next_upstream|Когда пробовать следующий сервер
fastcgi_pass|Адрес PHP-FPM
fastcgi_param|Параметр, передаваемый PHP
fastcgi_index|Индексный файл для FastCGI
fastcgi_split_path_info|Разделить SCRIPT_NAME и PATH_INFO
fastcgi_read_timeout|Сколько ждать ответа PHP
fastcgi_buffers|Буферы ответа PHP
fastcgi_buffer_size|Буфер заголовков ответа PHP
fastcgi_cache|Зона кэша ответов PHP
ssl_certificate|Файл сертификата с цепочкой
ssl_certificate_key|Файл закрытого ключа
ssl_protocols|Разрешённые версии TLS
ssl_ciphers|Разрешённые шифры
ssl_prefer_server_ciphers|Выбирать шифр по списку сервера
ssl_session_cache|Кэш TLS-сессий
ssl_session_timeout|Срок жизни TLS-сессии
ssl_stapling|Прикладывать статус отзыва сертификата
ssl_client_certificate|CA, которым подписаны сертификаты посетителей
ssl_verify_client|Требовать сертификат посетителя
ssl_crl|Список отозванных сертификатов
add_header|Заголовок ответа (в location с add_header родительские не наследуются)
expires|Срок кэша в браузере
etag|Заголовок ETag
autoindex|Список файлов каталога
allow|Разрешить адрес или сеть
deny|Запретить адрес или сеть
auth_basic|Вход по паролю
auth_basic_user_file|Файл паролей
auth_request|Проверять доступ подзапросом
limit_req|Ограничить частоту запросов по зоне
limit_req_zone|Зона лимита частоты
limit_conn|Ограничить число соединений по зоне
limit_conn_zone|Зона лимита соединений
map|Переменная по таблице значений
geo|Переменная по IP-адресу
set_real_ip_from|Доверенный прокси для реального IP
real_ip_header|Из какого заголовка брать IP
default_type|Тип ответа по умолчанию
types|Соответствие расширений типам
charset|Кодировка ответа
internal|location только для внутренних переходов
valid_referers|Допустимые Referer
disable_symlinks|Запрет переходов по символическим ссылкам
stub_status|Страница счётчиков соединений
open_file_cache|Кэш дескрипторов файлов
resolver|DNS для имён в переменных
load_module|Подключить динамический модуль
pid|Файл с номером главного процесса
multi_accept|Принимать все новые соединения сразу
use|Способ обработки соединений
`.trim().split('\n').map(l => l.split('|')));

const escapeHTML = s => s.replace(/[&<>]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;' }[c]));

function highlightNginx(src, errLine) {
  const re = /(#[^\n]*)|("(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*')|(\$\{?[A-Za-z0-9_]+\}?)|([{};])|([^\s{};"'#$]+)|(\s+)|(.)/g;
  let out = '', start = true;
  for (const m of src.matchAll(re)) {
    const t = escapeHTML(m[0]);
    if (m[1]) out += `<i class="c">${t}</i>`;
    else if (m[2]) { out += `<i class="s">${t}</i>`; start = false; }
    else if (m[3]) { out += `<i class="v">${t}</i>`; start = false; }
    else if (m[4]) { out += `<i class="p">${t}</i>`; start = true; }
    else if (m[5]) { out += start ? `<i class="d">${t}</i>` : t; start = false; }
    else out += t;
  }
  if (errLine) {
    const lines = out.split('\n');
    if (lines[errLine - 1] != null) lines[errLine - 1] = `<mark>${lines[errLine - 1] || ' '}</mark>`;
    out = lines.join('\n');
  }
  return out + '\n';
}

// ---------- подсветка остальных языков ----------
const HL_WORDS = {
  php: 'abstract and array as break callable case catch class clone const continue declare default do echo else elseif empty endfor endforeach endif endswitch endwhile enum extends final finally fn for foreach function global goto if implements include include_once instanceof insteadof interface isset list match namespace new null or print private protected public readonly require require_once return static switch throw trait true false try unset use var while xor yield self parent int string bool float void mixed',
  javascript: 'async await break case catch class const continue debugger default delete do else export extends false finally for from function get if import in instanceof let new null of return set static super switch this throw true try typeof undefined var void while with yield interface type enum implements private public protected readonly as declare namespace string number boolean any',
  json: 'true false null',
  css: 'important media supports import keyframes font-face include mixin extend use from to',
  sql: 'add all alter and as asc auto_increment between by case charset collate column constraint create cross database default delete desc distinct drop else end engine exists false foreign from full group having if in index inner insert int into is join key left like limit lock not null offset on or order outer primary references rename replace right select set table text then to true truncate union unique unlock update use using values varchar view when where with',
  shell: 'if then else elif fi for while until do done case esac in function return exit export local readonly set unset shift source echo cd test true false trap eval exec',
  python: 'and as assert async await break class continue def del elif else except False finally for from global if import in is lambda None nonlocal not or pass raise return True try while with yield self',
  go: 'break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var nil true false string int error bool byte',
};
HL_WORDS.typescript = HL_WORDS.javascript; HL_WORDS.scss = HL_WORDS.less = HL_WORDS.css; HL_WORDS.ruby = HL_WORDS.python + ' end module require puts unless';
for (const k of ['java', 'cpp', 'csharp', 'rust', 'lua', 'perl']) HL_WORDS[k] = HL_WORDS.javascript + ' int char float double struct fn let mut impl pub use local my sub';
const HL_STR = '"(?:[^"\\\\\\n]|\\\\[^])*"?|\'(?:[^\'\\\\\\n]|\\\\[^])*\'?';
const hlCache = {};
// порядок групп: комментарий, строка, переменная, слово, число
function hlRule(lang) {
  if (hlCache[lang]) return hlCache[lang];
  const hash = '#[^\\n]*', slash = '//[^\\n]*|/\\*[^]*?(?:\\*/|$(?![^]))';
  const com = { php: slash + '|' + hash, css: '/\\*[^]*?(?:\\*/|$(?![^]))', sql: '--[^\\n]*|/\\*[^]*?(?:\\*/|$(?![^]))', shell: '(?<![^\\s;])' + hash, python: hash, ruby: hash, perl: hash, lua: '--[^\\n]*', yaml: '(?<!\\S)' + hash, ini: '^[ \\t]*[#;][^\\n]*', dockerfile: '^' + hash, json: '(?!)' }[lang] || slash;
  const tpl = ['javascript', 'typescript', 'go'].includes(lang) ? '|`(?:[^`\\\\]|\\\\[^])*`?' : '';
  const vars = { php: '\\$\\w+', shell: '\\$\\{?[\\w@#?*]+\\}?', scss: '\\$[\\w-]+|--[\\w-]+', css: '--[\\w-]+|#[\\da-fA-F]{3,8}\\b', less: '@[\\w-]+', yaml: '^[ \\t-]*[\\w./"-]+(?=\\s*:(?:\\s|$))', ini: '^[ \\t]*[\\w.-]+(?=\\s*=)|^[ \\t]*\\[[^\\]\\n]*\\]', json: '"(?:[^"\\\\\\n]|\\\\.)*"(?=\\s*:)', perl: '[$@%]\\w+', ruby: '[@:]\\w+', sql: '`[^`\\n]*`' }[lang] || '(?!)';
  const word = lang === 'css' || lang === 'scss' || lang === 'less' ? '[\\w-]+(?=\\s*:)|@[\\w-]+' : '[A-Za-z_][\\w-]*';
  // ключ JSON похож на строку, поэтому переменные проверяются раньше строк
  return hlCache[lang] = { re: new RegExp(`(${com})|(${vars})|(${HL_STR}${tpl})|(${word})|(\\b\\d[\\w.]*)`, 'gm'), words: new Set((HL_WORDS[lang] || '').split(' ')), any: /css|less/.test(lang), low: lang === 'sql' };
}
function hlPlain(src, lang) {
  const r = hlRule(lang);
  let out = '', at = 0;
  for (const m of src.matchAll(r.re)) {
    if (!m[0]) continue;
    out += escapeHTML(src.slice(at, m.index)); at = m.index + m[0].length;
    const w = r.low ? m[0].toLowerCase() : m[0];
    const c = m[1] ? 'c' : m[2] ? 'v' : m[3] ? 's' : m[4] ? (r.any || r.words.has(w) ? 'd' : '') : 'n';
    const t = escapeHTML(m[0]);
    out += c ? `<i class="${c}">${t}</i>` : t;
  }
  return out + escapeHTML(src.slice(at));
}
// HTML с вложенными PHP, стилями и скриптами
function hlMarkup(src) {
  const re = /(<!--[^]*?(?:-->|$))|(<\?(?:php\b|=)?[^]*?(?:\?>|$))|(<(script|style)\b[^>]*>)([^]*?)(?=<\/\4|$)|(<\/?[\w:-]+(?:<\?[^]*?\?>|"[^"]*"|'[^']*'|[^>"'])*>?)|(\{[{%#][^]*?[}%#]\})/gi;
  const tag = t => escapeHTML(t).replace(/^(&lt;\/?[\w:-]+)|("[^"]*"|'[^']*')/g, (x, a, b) => a ? `<i class="d">${a}</i>` : `<i class="s">${b}</i>`);
  let out = '', at = 0;
  for (const m of src.matchAll(re)) {
    out += escapeHTML(src.slice(at, m.index)); at = m.index + m[0].length;
    if (m[1]) out += `<i class="c">${escapeHTML(m[1])}</i>`;
    else if (m[2]) out += /^<\?xml/.test(m[2]) ? `<i class="c">${escapeHTML(m[2])}</i>` : hlPlain(m[2], 'php');
    else if (m[3]) out += tag(m[3]) + hlPlain(m[5], m[4].toLowerCase() === 'style' ? 'css' : 'javascript');
    else if (m[6]) out += tag(m[6]);
    else out += `<i class="v">${escapeHTML(m[7])}</i>`;
  }
  return out + escapeHTML(src.slice(at));
}
const hlMarkdown = src => escapeHTML(src).replace(/^(#{1,6} .*)$|(```[^]*?(?:```|$(?![^])))|(`[^`\n]+`)|(\*\*[^*\n]+\*\*)/gm, (x, a, b, c, d) => `<i class="${a || d ? 'd' : 's'}">${x}</i>`);
function highlightCode(src, lang, errLine) {
  if (lang === 'nginx') return highlightNginx(src, errLine);
  let out = lang === 'plaintext' ? escapeHTML(src) : ['php', 'html', 'xml', 'twig'].includes(lang) ? hlMarkup(src) : lang === 'markdown' ? hlMarkdown(src) : hlPlain(src, lang);
  if (errLine) { // отдельный слой: разметка многострочных элементов не должна рваться
    out = `<b class="hl-err" style="top:calc(8px + ${errLine - 1} * 1lh)"></b>` + out;
  }
  return out + '\n';
}

// codeEditor: textarea с подсветкой. draftKey — под каким именем хранить несохранённое в браузере.
function codeEditor(text, { tall, draftKey, onInclude, lang = 'nginx', suggest, keys: keyset } = {}) {
  const ta = h('textarea', { spellcheck: 'false', class: 'code', wrap: 'off', autocapitalize: 'none', autocomplete: 'off', 'aria-label': 'Текст конфигурации' });
  const pre = h('pre', { class: 'hl', 'aria-hidden': 'true' }), nums = h('pre', { class: 'nums', 'aria-hidden': 'true' });
  const hint = h('div', { class: 'ed-hint muted small' }), restored = h('div');
  ta.value = text;
  let errLine = 0, orig = text, shown = -1;
  const big = () => ta.value.length > 200000;
  const paint = () => {
    const n = ta.value.split('\n').length;
    if (n !== shown) { shown = n; nums.textContent = Array.from({ length: n }, (_, i) => i + 1).join('\n'); }
    wrap.classList.toggle('plain', big());
    pre.innerHTML = big() ? '' : highlightCode(ta.value, lang, errLine);
    sync();
  };
  const sync = () => { pre.scrollTop = ta.scrollTop; pre.scrollLeft = ta.scrollLeft; nums.scrollTop = ta.scrollTop; };
  const lineAt = () => { const before = ta.value.slice(0, ta.selectionStart).split('\n').length - 1; return ta.value.split('\n')[before] || ''; };
  const word = () => (suggest ? /[\w$\u0080-\uffff]*$/ : /[A-Za-z_]*$/).exec(ta.value.slice(0, ta.selectionStart))[0];
  const matches = () => { if (suggest) return suggest(ta.value, ta.selectionStart).slice(0, 8); const w = word(); return lang === 'nginx' && w.length > 1 ? Object.keys(NGX_HINTS).filter(k => k.startsWith(w) && k !== w).slice(0, 8) : []; };
  const complete = name => { const w = word(); ta.setRangeText(name, ta.selectionStart - w.length, ta.selectionStart, 'end'); ta.focus(); changed(); };
  const context = () => {
    const line = lineAt().trim(), name = line.split(/[\s{;]/)[0], list = matches(), inc = /^include\s+([^;]+);/.exec(line);
    hint.replaceChildren(
      list.length ? h('span', {}, 'Дополнить (Tab): ', list.map(k => h('button', { class: 'sm', title: suggest ? null : NGX_HINTS[k], onmousedown: e => e.preventDefault(), onclick: () => complete(k) }, k)))
        : lang === 'nginx' && NGX_HINTS[name] ? h('span', {}, h('b', { class: 'mono' }, name), ' — ' + NGX_HINTS[name]) : '',
      inc && onInclude ? h('button', { class: 'sm', onclick: () => onInclude(inc[1].replace(/["']/g, '')) }, 'Открыть ' + inc[1]) : '');
  };
  const store = () => { if (draftKey) { try { ta.value === orig ? localStorage.removeItem(draftKey) : localStorage.setItem(draftKey, ta.value); } catch (e) { /* нет места */ } } };
  let onChange = () => { };
  const changed = () => { errLine = 0; paint(); context(); store(); onChange(); };
  ta.addEventListener('input', changed);
  ta.addEventListener('scroll', sync);
  ta.addEventListener('keyup', context);
  ta.addEventListener('click', context);
  ta.addEventListener('keydown', e => {
    if ((e.ctrlKey && e.code === 'Space') || (e.key === 'Tab' && !e.ctrlKey && !e.altKey)) {
      const list = matches();
      e.preventDefault();
      if (list.length) return complete(list[0]);
      if (e.key === 'Tab') { ta.setRangeText('    ', ta.selectionStart, ta.selectionEnd, 'end'); changed(); }
    } else if (e.key === 'Enter' && !e.ctrlKey && !e.metaKey) {
      const line = ta.value.slice(0, ta.selectionStart).split('\n').pop(), indent = /^\s*/.exec(line)[0] + (/[{(\[]\s*$/.test(line) ? '    ' : '');
      e.preventDefault(); ta.setRangeText('\n' + indent, ta.selectionStart, ta.selectionEnd, 'end'); changed();
    }
  });
  const goTo = pos => {
    ta.focus(); ta.setSelectionRange(pos, pos);
    const line = ta.value.slice(0, pos).split('\n').length;
    ta.scrollTop = Math.max(0, (line - 5) * parseFloat(getComputedStyle(ta).lineHeight)); sync();
  };
  // поиск и замена
  const find = h('input', { type: 'search', class: 'w-m', placeholder: 'Найти', 'aria-label': 'Найти в файле' }), repl = h('input', { class: 'w-m', placeholder: 'Заменить на', 'aria-label': 'Заменить на' });
  const found = h('span', { class: 'muted small' });
  const next = () => {
    const q = find.value;
    if (!q) return;
    let i = ta.value.indexOf(q, ta.selectionEnd);
    if (i < 0) i = ta.value.indexOf(q);
    found.textContent = i < 0 ? 'не найдено' : 'совпадений: ' + (ta.value.split(q).length - 1);
    if (i >= 0) { goTo(i); ta.setSelectionRange(i, i + q.length); }
  };
  find.addEventListener('keydown', e => { if (e.key === 'Enter') next(); });
  const replace = all => () => {
    if (!find.value) return;
    if (all) ta.value = ta.value.split(find.value).join(repl.value);
    else if (ta.value.slice(ta.selectionStart, ta.selectionEnd) === find.value) ta.setRangeText(repl.value, ta.selectionStart, ta.selectionEnd, 'end');
    changed(); next();
  };
  const searchBar = h('details', { class: 'ed-search' }, h('summary', {}, 'Поиск и замена'), h('div', { class: 'row' }, find, h('button', { class: 'sm', onclick: next }, 'Дальше'), repl, h('button', { class: 'sm', onclick: replace(false) }, 'Заменить'), h('button', { class: 'sm', onclick: replace(true) }, 'Заменить все'), found));
  const keys = h('div', { class: 'ed-keys' }, (keyset || lang === 'nginx' ? keyset || ['{', '}', ';', '$', 'Tab', '#', '"'] : ['Tab', '{', '}', '(', ')', '[', ']', '<', '>', ';', '$', '=', '"', "'", '/', '#']).map(k => h('button', { class: 'sm', onmousedown: e => e.preventDefault(), onclick: () => { ta.setRangeText(k === 'Tab' ? '    ' : k, ta.selectionStart, ta.selectionEnd, 'end'); ta.focus(); changed(); } }, k)));
  const wrap = h('div', { class: 'ed' + (tall ? ' tall' : '') }, nums, h('div', { class: 'ed-body' }, pre, ta));
  if (draftKey) {
    let saved = null;
    try { saved = localStorage.getItem(draftKey); } catch (e) { /* */ }
    if (saved != null && saved !== text) {
      restored.replaceChildren(h('div', { class: 'banner' }, h('div', {}, 'В этом браузере осталась несохранённая правка файла.'),
        h('button', { class: 'sm', onclick: () => { ta.value = saved; restored.replaceChildren(); changed(); } }, 'Восстановить'),
        h('button', { class: 'sm', onclick: () => { localStorage.removeItem(draftKey); restored.replaceChildren(); } }, 'Выбросить')));
    }
  }
  paint();
  const goLine = line => goTo(ta.value.split('\n').slice(0, line - 1).join('\n').length + (line > 1 ? 1 : 0));
  return {
    el: h('div', {}, restored, searchBar, wrap, keys, hint), ta,
    get: () => ta.value,
    set: v => { ta.value = v; changed(); },
    onChange: fn => { onChange = fn; },
    dirty: () => ta.value !== orig,
    markSaved: () => { orig = ta.value; store(); },
    markError: line => { errLine = line; paint(); if (line) goLine(line); },
    goLine,
  };
}
