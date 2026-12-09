// Слой пинов (протокол v2, PROTOCOL.md). Сервис вставляет этот файл текстом в каждый HTML из
// /c/ сразу после <head>, поэтому он один на все виды бандлов и на все уже опубликованные
// версии и выполняется раньше кода бандла. Захватывает тап в режиме комментария, привязывает
// комментарий к элементу и рисует пины поверх документа. В сеть не ходит: всё уходит вьюеру
// через postMessage.
(function () {
  'use strict';
  if (window.__protoPinLayer) return;
  window.__protoPinLayer = 2;

  // Документ, открытый верхним уровнем, сам себе родитель: так слой можно гонять без вьюера.
  var host = window.parent;
  var ID = /^[a-z0-9][a-z0-9_-]{0,63}$/;
  var TAG = /^[a-z][a-z0-9-]{0,31}$/;
  var ROLE = /^[a-z-]{1,40}$/;
  var KEY = /^[a-z0-9][a-z0-9-]{0,63}$/;
  var TEXT_MAX = 120;
  var HIT_MS = 200;
  var CHROME_MS = 200;
  var SCREEN_WAIT_MS = 1500;
  var SELF = ':scope';
  var ACTION = 'a[href],button,input,select,textarea,label,summary,[role],[data-go],[data-set],[data-toggle],' +
    '[data-radio],[data-back],[data-close],[data-toast],[data-model],[data-testid]';
  var STABLE = ['data-testid', 'data-go', 'data-set', 'data-toggle', 'data-model', 'data-tab', 'name', 'aria-label'];
  var GUARDED = ['pointerdown', 'pointerup', 'mousedown', 'mouseup', 'touchstart', 'touchend', 'click', 'dblclick',
    'auxclick', 'contextmenu', 'submit'];
  // Сообщения пинов версии 1. Обработчики runtime v1 и мостов остались в опубликованных
  // бандлах; слой стоит в очереди слушателей первым и не пускает к ним эти сообщения.
  var LEGACY = { 'proto:mode': 1, 'proto:pins': 1, 'proto:focus-pin': 1 };

  var mode = 'browse';
  var pins = [];
  var draft = null;
  var told = null;
  var hoverEl = null;
  var focusId = null;
  var layer = null;
  var shadow = null;
  var hl = null;
  var edge = null;
  var nodes = {};
  var raf = 0;
  var epoch = 1;
  var reported = '';
  var mustReport = false;
  var parsed = document.readyState !== 'loading';
  var chromeSent = '';
  var chromeTimer = 0;
  var colorMemo = {};
  var colorMemoSize = 0;
  var colorCtx = null;
  var barsStyle = null;

  function post(msg) { host.postMessage(msg, '*'); }
  function clamp01(v) { return Math.min(1, Math.max(0, v)); }
  function round4(v) { return Math.round(v * 10000) / 10000; }
  function norm(s) { return String(s || '').replace(/\s+/g, ' ').trim(); }
  function tagOf(el) { return el.tagName.toLowerCase(); }

  // ── экран ──────────────────────────────────────────────────

  // Путь страницы внутри версии: мост пишет его и от корня сборки, и с префиксом /c/{token}/v{n}.
  function normPath(p) {
    p = p.replace(/[?#].*$/, '').replace(/^\/c\/[^/]+\/v\d+/, '').replace(/index\.html?$/, '');
    return '/' + p.replace(/^\.?\/+|\/+$/g, '');
  }

  function metaScreen() {
    var meta = document.querySelector('meta[name="proto-screens"]');
    if (!meta) return null;
    var list;
    try { list = JSON.parse(meta.getAttribute('content')); } catch (e) { return null; }
    if (!Array.isArray(list)) return null;
    var here = normPath(location.pathname);
    for (var i = 0; i < list.length; i++) {
      var s = list[i];
      if (s && ID.test(s.id) && typeof s.path === 'string' && normPath(s.path) === here) return s.id;
    }
    return null;
  }

  // Runtime v1 знает экран сам. Многостраничной сборке и бандлу без runtime его называет
  // вьюер (pins:screen), а до того страница сборки узнаётся по meta[name="proto-screens"].
  function currentScreen() {
    try {
      var p = window.proto;
      if (p && typeof p.current === 'string' && ID.test(p.current)) return p.current;
    } catch (e) { /* чужой window.proto */ }
    var act = document.querySelector('[data-screen].is-active');
    if (act && ID.test(act.getAttribute('data-screen'))) return act.getAttribute('data-screen');
    return told || metaScreen();
  }

  function sectioned() { return !!document.querySelector('[data-screen]'); }

  function screenRoot(id, cur) {
    if (!id || !ID.test(id)) return null;
    var s = document.querySelector('[data-screen="' + id + '"]');
    if (s) return s;
    if (sectioned()) return null;
    return id === cur ? document.body : null;
  }

  // ── локатор ────────────────────────────────────────────────

  function textOf(el) {
    var tag = tagOf(el);
    var t = '';
    if (tag !== 'input' && tag !== 'textarea' && tag !== 'select') t = norm(el.textContent);
    if (!t) {
      t = norm(el.getAttribute('aria-label') || el.getAttribute('alt') || el.getAttribute('title') ||
        el.getAttribute('placeholder') || el.getAttribute('name'));
    }
    return Array.from(t).slice(0, TEXT_MAX).join('');
  }

  function pickEl(node, root) {
    var el = node && node.nodeType === 1 ? node : node && node.parentElement;
    if (!el || !root.contains(el)) return root;
    while (el.ownerSVGElement) el = el.ownerSVGElement;
    var action = el.closest(ACTION);
    if (action && action !== root && root.contains(action)) el = action;
    while (el !== root && !TAG.test(tagOf(el))) el = el.parentElement;
    return el;
  }

  function quote(v) { return '"' + v.replace(/\\/g, '\\\\').replace(/"/g, '\\"') + '"'; }

  function count(root, sel) {
    try { return root.querySelectorAll(sel).length; } catch (e) { return 0; }
  }

  function attrOk(v) { return !!v && v.length <= 120 && !/[\u0000-\u001f\u007f]/.test(v); }

  function stableSelector(el, root) {
    var tag = tagOf(el);
    var cands = [];
    if (el.id && !/\d{4,}/.test(el.id) && attrOk(el.id)) cands.push('#' + CSS.escape(el.id));
    STABLE.forEach(function (a) {
      var v = el.getAttribute(a);
      if (attrOk(v)) cands.push(tag + '[' + a + '=' + quote(v) + ']');
    });
    var group = el.getAttribute('data-radio');
    var value = el.getAttribute('data-value');
    if (attrOk(group) && value !== null && (!value || attrOk(value))) {
      cands.push(tag + '[data-radio=' + quote(group) + '][data-value=' + quote(value) + ']');
    }
    for (var i = 0; i < cands.length; i++) if (count(root, cands[i]) === 1) return cands[i];
    return '';
  }

  function pathOf(el, root) {
    var parts = [];
    for (var n = el; n && n !== root; n = n.parentElement) {
      var i = 1;
      for (var s = n.previousElementSibling; s; s = s.previousElementSibling) if (s.tagName === n.tagName) i++;
      parts.unshift(CSS.escape(tagOf(n)) + ':nth-of-type(' + i + ')');
    }
    return parts.join('>');
  }

  function locatorOf(el, root) {
    if (el === root) return { v: 1, sel: SELF, path: '', tag: tagOf(el), text: '' };
    return { v: 1, sel: stableSelector(el, root), path: pathOf(el, root), tag: tagOf(el), text: textOf(el) };
  }

  // Порядок: стабильный атрибут (при нескольких совпадениях — по подписи, затем по пути),
  // структурный путь, единственный элемент того же тега с той же подписью. В своей версии
  // пути верим и без подписи: текст счётчика или таймера мог смениться. В чужой версии
  // (cross) путь без совпавшей подписи — это уже другой элемент.
  function resolve(pin, cur) {
    var loc = pin.target.locator;
    var root = screenRoot(pin.screen, cur);
    if (!root) return null;
    if (loc.sel === SELF) return root;
    var byPath = null;
    var list = [];
    var i;
    if (loc.path) {
      try { byPath = root.querySelector(':scope>' + loc.path); } catch (e) { byPath = null; }
    }
    if (loc.sel) {
      try { list = root.querySelectorAll(loc.sel); } catch (e) { list = []; }
      if (list.length === 1) return list[0];
      if (loc.text) for (i = 0; i < list.length; i++) if (textOf(list[i]) === loc.text) return list[i];
      for (i = 0; i < list.length; i++) if (list[i] === byPath) return byPath;
    }
    if (byPath && tagOf(byPath) === loc.tag && (!pin.cross || textOf(byPath) === loc.text)) return byPath;
    if (loc.text && TAG.test(loc.tag)) {
      list = root.getElementsByTagName(loc.tag);
      var found = null;
      var n = 0;
      for (i = 0; i < list.length && n < 2; i++) if (textOf(list[i]) === loc.text) { found = list[i]; n++; }
      if (n === 1) return found;
    }
    return null;
  }

  function clippers(el) {
    var out = [];
    for (var a = el.parentElement; a && a !== document.documentElement; a = a.parentElement) {
      var cs = getComputedStyle(a);
      if (cs.overflowX !== 'visible' || cs.overflowY !== 'visible') out.push(a);
    }
    return out;
  }

  // Повторный поиск — только когда элемент отсоединён или документ менялся (epoch растёт
  // по MutationObserver, смене экрана и размера окна), а не на каждый кадр.
  function lookup(pin, cur) {
    if (pin._epoch === epoch && pin._cur === cur && (!pin._el || pin._el.isConnected)) return pin._el;
    pin._el = resolve(pin, cur);
    pin._epoch = epoch;
    pin._cur = cur;
    pin._clip = pin._el ? clippers(pin._el) : null;
    pin._hit = null;
    return pin._el;
  }

  function rendered(el) {
    if (typeof el.checkVisibility === 'function') {
      return el.checkVisibility({ checkVisibilityCSS: true, visibilityProperty: true });
    }
    return el.getClientRects().length > 0;
  }

  // ── где стоит пин ──────────────────────────────────────────

  // Один hit-test закрывает скрытую вкладку, перекрытие шапкой и оверлеем. Он дорогой,
  // поэтому повторяется, когда точка сдвинулась, и не реже раза в HIT_MS.
  function unobscured(pin, el, r, x, y, now) {
    var h = pin._hit;
    if (h && Math.abs(h.x - x) < 0.5 && Math.abs(h.y - y) < 0.5 && now - h.at < HIT_MS) return h.ok;
    // Точка проверки чуть внутри элемента: на самой кромке попадание уходит соседу.
    var hx = Math.min(Math.max(x, r.left + Math.min(1, r.width / 2)), r.right - Math.min(1, r.width / 2));
    var hy = Math.min(Math.max(y, r.top + Math.min(1, r.height / 2)), r.bottom - Math.min(1, r.height / 2));
    var hit = document.elementFromPoint(hx, hy);
    var ok = !!hit && (el.contains(hit) || hit.contains(el));
    pin._hit = { x: x, y: y, at: now, ok: ok };
    return ok;
  }

  function placeOnElement(pin, cur, now) {
    var el = lookup(pin, cur);
    if (!el || !rendered(el)) return null;
    var r = el.getBoundingClientRect();
    if (!r.width && !r.height) return null;
    var x = r.left + pin.target.fx * r.width;
    var y = r.top + pin.target.fy * r.height;
    // Элемент, уехавший за край своего скроллера, пин уводит за собой: hit-test этого не
    // ловит, когда под точкой оказался общий предок.
    var clip = pin._clip || [];
    for (var i = 0; i < clip.length; i++) {
      var c = clip[i].getBoundingClientRect();
      if (x < c.left - 0.5 || x > c.right + 0.5 || y < c.top - 0.5 || y > c.bottom + 0.5) return null;
    }
    return unobscured(pin, el, r, x, y, now) ? { x: x, y: y } : null;
  }

  function contentScroller(root) { return root === document.body ? null : root.querySelector('.p-body'); }

  // Комментарии без локатора: координаты версии 1, пересчитанные на каждый кадр.
  function placeLegacy(pin, cur) {
    var root = screenRoot(pin.screen, cur);
    if (!root) return null;
    if (root === document.body) {
      var se = document.scrollingElement || document.documentElement;
      return { x: pin.x * innerWidth, y: pin.anchor === 'content' ? pin.y - se.scrollTop : pin.y };
    }
    var r = root.getBoundingClientRect();
    if (!r.width) return null;
    var scale = root.offsetWidth ? r.width / root.offsetWidth : 1;
    var x = r.left + pin.x * r.width;
    var sc = contentScroller(root);
    if (pin.anchor === 'content' && sc) {
      var sr = sc.getBoundingClientRect();
      var y = sr.top + (pin.y - sc.scrollTop) * scale;
      return y < sr.top || y > sr.bottom ? null : { x: x, y: y };
    }
    return { x: x, y: r.top + pin.y * scale };
  }

  function place(pin, cur, now) {
    if (!cur || pin.screen !== cur) return null;
    return pin.target ? placeOnElement(pin, cur, now) : placeLegacy(pin, cur);
  }

  // ── отрисовка ──────────────────────────────────────────────

  // Пин — капля с остриём в точке тапа: круг с центром в точке закрывал подпись мелкого элемента.
  var CSS_TEXT =
    '.pin{position:absolute;left:0;top:0;width:26px;height:26px;margin:-26px 0 0 0;border-radius:13px 13px 13px 2px;' +
    'box-sizing:border-box;background:#ff5a36;color:#fff;font:700 12px/26px -apple-system,Inter,system-ui,sans-serif;' +
    'text-align:center;box-shadow:0 0 0 2px #fff,0 2px 8px rgba(0,0,0,.35)}' +
    '.pin[data-flip]{margin-top:0;border-radius:2px 13px 13px 13px}' +
    '.pin[hidden],.hl[hidden],.edge[hidden]{display:none}' +
    '.pin[data-status="resolved"]{background:#8b8b93;opacity:.75}' +
    '.pin[data-status="draft"]{background:#2f6bff}' +
    '.pin[data-approx]{background:rgba(255,255,255,.92);color:#ff5a36;border:2px dashed #ff5a36;line-height:22px;' +
    'box-shadow:0 2px 8px rgba(0,0,0,.25)}' +
    '.pin[data-approx][data-status="resolved"]{color:#8b8b93;border-color:#8b8b93}' +
    '.pin.is-focus{animation:pf 1.2s ease-out 2}' +
    '@keyframes pf{0%{box-shadow:0 0 0 2px #fff,0 0 0 0 rgba(255,90,54,.7)}100%{box-shadow:0 0 0 2px #fff,0 0 0 18px rgba(255,90,54,0)}}' +
    '.hl{position:absolute;left:0;top:0;box-sizing:border-box;border:2px solid #2f6bff;background:rgba(47,107,255,.14);border-radius:4px}' +
    '.edge{position:absolute;left:0;top:0;right:0;bottom:0;box-shadow:inset 0 0 0 3px #ff5a36}';

  function build() {
    layer = document.createElement('div');
    layer.id = 'proto-pin-layer';
    layer.setAttribute('aria-hidden', 'true');
    layer.style.cssText = 'all:initial!important;position:fixed!important;left:0!important;top:0!important;' +
      'right:0!important;bottom:0!important;z-index:2147483647!important;pointer-events:none!important;' +
      'display:block!important';
    shadow = layer.attachShadow({ mode: 'open' });
    var style = document.createElement('style');
    style.textContent = CSS_TEXT;
    edge = document.createElement('div');
    edge.className = 'edge';
    edge.hidden = true;
    hl = document.createElement('div');
    hl.className = 'hl';
    hl.hidden = true;
    shadow.appendChild(style);
    shadow.appendChild(edge);
    shadow.appendChild(hl);
    document.documentElement.appendChild(layer);

    var cursor = document.createElement('style');
    cursor.textContent = 'html[data-pins-mode="comment"],html[data-pins-mode="comment"] *{cursor:crosshair!important}';
    (document.head || document.documentElement).appendChild(cursor);
  }

  function nodeFor(pin) {
    var n = nodes[pin.id];
    if (n) return n;
    n = document.createElement('div');
    n.className = 'pin';
    n.setAttribute('data-pin-id', pin.id);
    n.setAttribute('data-status', pin.status);
    if (!pin.target) n.setAttribute('data-approx', '1');
    n.textContent = String(pin.n);
    n.hidden = true;
    shadow.appendChild(n);
    nodes[pin.id] = n;
    return n;
  }

  function dropNodes() {
    Object.keys(nodes).forEach(function (id) { nodes[id].remove(); });
    nodes = {};
  }

  function frame() {
    raf = 0;
    if (!document.body) { schedule(); return; }
    if (!layer) build();
    if (!layer.isConnected) document.documentElement.appendChild(layer);
    var cur = currentScreen();
    var now = Date.now();
    var all = draft ? pins.concat([draft]) : pins;
    all.forEach(function (pin) {
      var n = nodeFor(pin);
      var focused = pin.id === focusId;
      if (n.classList.contains('is-focus') !== focused) n.classList.toggle('is-focus', focused);
      var p = place(pin, cur, now);
      if (!p) { if (!n.hidden) n.hidden = true; return; }
      var tr = 'translate(' + (Math.round(p.x * 10) / 10) + 'px,' + (Math.round(p.y * 10) / 10) + 'px)';
      if (n.style.transform !== tr) n.style.transform = tr;
      var flip = p.y < 28;
      if (n.hasAttribute('data-flip') !== flip) n.toggleAttribute('data-flip', flip);
      if (n.hidden) n.hidden = false;
    });

    var marked = draft ? (draft.screen === cur ? lookup(draft, cur) : null) : (mode === 'comment' ? hoverEl : null);
    if (marked && marked.isConnected && rendered(marked)) {
      var r = marked.getBoundingClientRect();
      hl.style.transform = 'translate(' + r.left + 'px,' + r.top + 'px)';
      hl.style.width = r.width + 'px';
      hl.style.height = r.height + 'px';
      hl.hidden = false;
    } else if (!hl.hidden) hl.hidden = true;
    if (edge.hidden !== (mode !== 'comment')) edge.hidden = mode !== 'comment';

    if (mustReport && parsed) report(cur);
    if (all.length || mode === 'comment') schedule();
  }

  function schedule() { if (!raf) raf = requestAnimationFrame(frame); }

  function touch() { epoch++; mustReport = true; schedule(); }

  // ── тап в режиме комментария ───────────────────────────────

  function snapshot() {
    var src;
    try { src = window.proto && window.proto.state; } catch (e) { return null; }
    if (!src || typeof src !== 'object') return null;
    var out = {};
    var n = 0;
    Object.keys(src).forEach(function (k) {
      var v = src[k];
      var scalar = typeof v === 'boolean' || (typeof v === 'number' && isFinite(v)) ||
        (typeof v === 'string' && v.length <= 500);
      if (n < 64 && KEY.test(k) && scalar) { out[k] = v; n++; }
    });
    return n ? out : null;
  }

  function fallback(root, el, cx, cy) {
    if (root === document.body) {
      var se = document.scrollingElement || document.documentElement;
      return { x: clamp01(cx / innerWidth), y: cy + se.scrollTop, anchor: 'content' };
    }
    var r = root.getBoundingClientRect();
    var scale = root.offsetWidth ? r.width / root.offsetWidth : 1;
    var x = r.width ? clamp01((cx - r.left) / r.width) : 0;
    var sc = contentScroller(root);
    if (sc && sc.contains(el)) {
      return { x: x, y: (cy - sc.getBoundingClientRect().top) / scale + sc.scrollTop, anchor: 'content' };
    }
    return { x: x, y: (cy - r.top) / scale, anchor: 'fixed' };
  }

  function pick(screen, root, node, cx, cy) {
    var el = pickEl(node, root);
    var r = el.getBoundingClientRect();
    var role = (el.getAttribute('role') || '').toLowerCase();
    var target = {
      locator: locatorOf(el, root),
      fx: round4(r.width ? clamp01((cx - r.left) / r.width) : 0.5),
      fy: round4(r.height ? clamp01((cy - r.top) / r.height) : 0.5),
      element: { tag: tagOf(el), role: ROLE.test(role) ? role : '', text: textOf(el) },
      viewport: { w: innerWidth, h: innerHeight },
    };
    var state = snapshot();
    if (state) target.state = state;
    var fb = fallback(root, el, cx, cy);
    if (nodes._draft) { nodes._draft.remove(); delete nodes._draft; }
    draft = { id: '_draft', n: '+', screen: screen, status: 'draft', cross: false, target: target };
    schedule();
    post({
      type: 'pins:pick',
      screen: screen,
      x: round4(fb.x),
      y: Math.min(99999, Math.max(0, Math.round(fb.y))),
      anchor: fb.anchor,
      target: target,
    });
  }

  // Корень, внутри которого тап принадлежит экрану. Карта экранов runtime (.proto-chrome)
  // лежит вне экранов: её слой не блокирует и не пинит.
  function tapRoot(t, cur) {
    if (!t || t.nodeType !== 1) return null;
    var root = cur ? screenRoot(cur, cur) : (sectioned() ? null : document.body);
    if (!root) return null;
    if (root.contains(t)) return root;
    return root === document.body && t === document.documentElement ? root : null;
  }

  // Слушатель стоит на window в фазе захвата и зарегистрирован раньше любого кода бандла:
  // до обработчиков прототипа (переход, тумблер, ссылка) событие не доходит. Тач-события
  // не отменяем, иначе пропадут прокрутка пальцем и сам click.
  function guard(e) {
    if (mode !== 'comment') return;
    var cur = currentScreen();
    var root = tapRoot(e.target, cur);
    if (!root) return;
    e.stopImmediatePropagation();
    if (e.type.indexOf('touch') !== 0) e.preventDefault();
    if (e.type !== 'click' || !cur) return;
    var cx = e.clientX;
    var cy = e.clientY;
    if (!e.detail && !cx && !cy) {
      var r = e.target.getBoundingClientRect();
      cx = r.left + r.width / 2;
      cy = r.top + r.height / 2;
    }
    pick(cur, root, e.target, cx, cy);
  }
  GUARDED.forEach(function (name) { window.addEventListener(name, guard, { capture: true, passive: false }); });

  window.addEventListener('pointermove', function (e) {
    if (mode !== 'comment') return;
    var root = tapRoot(e.target, currentScreen());
    hoverEl = root ? pickEl(e.target, root) : null;
  }, { capture: true, passive: true });
  window.addEventListener('pointerout', function (e) {
    if (!e.relatedTarget) hoverEl = null;
  }, { capture: true, passive: true });

  // ── цвет зон телефона и полосы прокрутки ───────────────────
  // Вьюер рисует вокруг документа рамку телефона, но сам документ не видит. Слой считает за
  // него то, чем браузер телефона красит зоны вокруг выреза: Safari берёт фон закреплённого
  // элемента у края окна, Chrome на Android — theme-color.

  function parseColor(s) {
    s = String(s || '').trim();
    if (!s) return null;
    var m = /^rgba?\(\s*([\d.]+)[\s,]+([\d.]+)[\s,]+([\d.]+)(?:\s*[,/]\s*([\d.]+)(%?))?\s*\)$/.exec(s);
    if (m) return [+m[1], +m[2], +m[3], m[4] === undefined ? 1 : clamp01(m[5] ? m[4] / 100 : +m[4])];
    if (Object.prototype.hasOwnProperty.call(colorMemo, s)) return colorMemo[s];
    var out = null;
    try {
      if (CSS.supports('color', s)) {
        if (!colorCtx) colorCtx = document.createElement('canvas').getContext('2d', { willReadFrequently: true });
        colorCtx.clearRect(0, 0, 1, 1);
        colorCtx.fillStyle = s;
        colorCtx.fillRect(0, 0, 1, 1);
        var d = colorCtx.getImageData(0, 0, 1, 1).data;
        out = [d[0], d[1], d[2], d[3] / 255];
      }
    } catch (e) { out = null; }
    if (colorMemoSize >= 64) { colorMemo = {}; colorMemoSize = 0; }
    colorMemo[s] = out;
    colorMemoSize++;
    return out;
  }

  function over(c, under) {
    var a = c[3];
    return [0, 1, 2].map(function (i) { return Math.round(c[i] * a + under[i] * (1 - a)); });
  }

  function toHex(rgb) {
    return '#' + rgb.map(function (v) {
      return (256 + Math.min(255, Math.max(0, Math.round(v)))).toString(16).slice(1);
    }).join('');
  }

  function pageScheme() {
    var v = getComputedStyle(document.documentElement).colorScheme;
    if (!v || v === 'normal') {
      var meta = document.querySelector('meta[name="color-scheme"]');
      v = (meta && meta.getAttribute('content')) || '';
    }
    var dark = /\bdark\b/.test(v);
    if (dark && /\blight\b/.test(v)) return matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
    return dark ? 'dark' : 'light';
  }

  function paint(el, under) {
    var bg = el && parseColor(getComputedStyle(el).backgroundColor);
    return bg ? over(bg, under) : under;
  }

  function themeColor(base) {
    var metas = document.querySelectorAll('meta[name="theme-color"]');
    for (var i = 0; i < metas.length; i++) {
      var media = metas[i].getAttribute('media');
      var content = norm(metas[i].getAttribute('content'));
      if (media && !matchMedia(media).matches) continue;
      if (!content || !CSS.supports('color', content)) continue;
      var c = parseColor(content);
      if (c) return toHex(over(c, base));
    }
    return null;
  }

  // Проба в одной точке у края вместо обхода всего DOM: пересчёт идёт при прокрутке. Элемент
  // с pointer-events: none и содержимое shadow DOM в пробу не попадают — их зона возьмёт с body.
  function edgeColor(atBottom, base) {
    var cw = document.documentElement.clientWidth;
    var list = document.elementsFromPoint(cw / 2, atBottom ? innerHeight - 2 : 2);
    var c = base;
    for (var i = list.length - 1; i >= 0; i--) {
      var el = list[i];
      if (el === layer) continue;
      var cs = getComputedStyle(el);
      if (cs.position !== 'fixed' && cs.position !== 'sticky') continue;
      var r = el.getBoundingClientRect();
      if (r.width < 0.8 * cw) continue;
      if (atBottom ? Math.abs(innerHeight - r.bottom) > 3 : Math.abs(r.top) > 4) continue;
      var bg = parseColor(cs.backgroundColor);
      if (bg) c = over(bg, c);
    }
    return toHex(c);
  }

  function chromeNow() {
    if (!document.body) return;
    var scheme = pageScheme();
    var canvas = scheme === 'dark' ? [0, 0, 0] : [255, 255, 255];
    var base = paint(document.body, paint(document.documentElement, canvas));
    var msg = {
      type: 'pins:chrome',
      top: edgeColor(false, base),
      bottom: edgeColor(true, base),
      theme: themeColor(canvas),
      scheme: scheme,
      view: { w: innerWidth, h: innerHeight, cw: document.documentElement.clientWidth },
    };
    var key = JSON.stringify(msg);
    if (key === chromeSent) return;
    chromeSent = key;
    post(msg);
  }

  function chromeSoon() {
    if (!chromeTimer) chromeTimer = setTimeout(function () { chromeTimer = 0; chromeNow(); }, CHROME_MS);
  }

  function setScrollbars(mode) {
    if (!barsStyle) {
      barsStyle = document.createElement('style');
      barsStyle.textContent =
        'html[data-pins-scrollbars="hidden"],html[data-pins-scrollbars="hidden"] *{scrollbar-width:none!important}' +
        'html[data-pins-scrollbars="hidden"]::-webkit-scrollbar,html[data-pins-scrollbars="hidden"] *::-webkit-scrollbar{display:none!important}';
      (document.head || document.documentElement).appendChild(barsStyle);
    }
    if (mode === 'hidden') document.documentElement.setAttribute('data-pins-scrollbars', 'hidden');
    else document.documentElement.removeAttribute('data-pins-scrollbars');
    chromeNow();
  }

  // ── сообщения вьюера ───────────────────────────────────────

  function str(v, max) { return typeof v === 'string' && v.length <= max ? v : ''; }

  function cleanTarget(t) {
    var l = t && typeof t === 'object' && t.locator;
    if (!l || typeof l !== 'object' || l.v !== 1) return null;
    var loc = { v: 1, sel: str(l.sel, 512), path: str(l.path, 1024), tag: str(l.tag, 32), text: str(l.text, 400) };
    if (!loc.sel && !loc.path) return null;
    return {
      locator: loc,
      fx: clamp01(+t.fx || 0),
      fy: clamp01(+t.fy || 0),
      state: t.state && typeof t.state === 'object' ? t.state : null,
    };
  }

  function cleanPins(list) {
    if (!Array.isArray(list)) return [];
    return list.slice(0, 500).filter(function (p) { return p && ID.test(p.screen) && p.id !== '_draft'; }).map(function (p) {
      return {
        id: String(p.id), n: p.n, screen: p.screen, cross: p.cross === true,
        status: p.status === 'resolved' ? 'resolved' : 'open',
        x: +p.x || 0, y: +p.y || 0, anchor: p.anchor === 'fixed' ? 'fixed' : 'content',
        target: cleanTarget(p.target),
      };
    });
  }

  // Вьюеру нужно знать, чей элемент в этом документе не нашёлся: такой комментарий он
  // пометит «нет в этой версии». Экран другой страницы многостраничной сборки отсюда не
  // виден, про него слой молчит.
  function report(cur) {
    mustReport = false;
    var found = [];
    var missing = [];
    pins.forEach(function (pin) {
      if (!pin.target) return;
      if (screenRoot(pin.screen, cur)) (lookup(pin, cur) ? found : missing).push(pin.id);
      else if (sectioned()) missing.push(pin.id);
    });
    var key = JSON.stringify([found, missing]);
    if (key === reported) return;
    reported = key;
    post({ type: 'pins:resolved', found: found, missing: missing });
  }

  function restore(state) {
    var p;
    try { p = window.proto; } catch (e) { return; }
    if (!state || !p || typeof p.set !== 'function') return;
    var cur = p.state || {};
    Object.keys(state).forEach(function (k) {
      if (KEY.test(k) && cur[k] !== state[k]) {
        try { p.set(k, state[k]); } catch (e) { /* состояние прототипа не наше */ }
      }
    });
  }

  function focused(id, ok, reason) {
    var msg = { type: 'pins:focused', id: id, ok: ok };
    if (!ok) msg.reason = reason;
    post(msg);
  }

  function focus(id) {
    var pin = null;
    pins.forEach(function (p) { if (p.id === id) pin = p; });
    if (!pin) { focused(id, false, 'missing'); return; }
    var started = Date.now();
    (function waitScreen() {
      if (pin.screen !== currentScreen()) {
        if (Date.now() - started < SCREEN_WAIT_MS) { setTimeout(waitScreen, 50); return; }
        focused(id, false, 'screen');
        return;
      }
      if (pin.target) restore(pin.target.state);
      setTimeout(function () {
        epoch++;
        var cur = currentScreen();
        var el = pin.target ? lookup(pin, cur) : null;
        if (el) el.scrollIntoView({ block: 'center', inline: 'center', behavior: 'instant' });
        else if (!pin.target && pin.anchor === 'content') {
          var root = screenRoot(pin.screen, cur);
          var sc = root && (contentScroller(root) || document.scrollingElement);
          if (sc) sc.scrollTop = Math.max(0, pin.y - sc.clientHeight / 3);
        }
        // Экран мог ещё въезжать анимацией: ждём, пока точка пина откроется.
        var until = Date.now() + 700;
        (function check() {
          pin._hit = null;
          if (place(pin, currentScreen(), Date.now())) {
            // Класс снимается и ставится в одном проходе: повторный фокус того же пина
            // перезапускает анимацию, а подсветка не ждёт следующего кадра.
            var node = nodes[id];
            if (node) {
              node.classList.remove('is-focus');
              void node.offsetWidth;
            }
            focusId = id;
            frame();
            focused(id, true);
          } else if (Date.now() < until) setTimeout(check, 50);
          else focused(id, false, pin.target && !el ? 'missing' : 'hidden');
        })();
      }, 60);
    })();
  }

  function hello() { post({ type: 'pins:hello', v: 2, screen: currentScreen() }); }

  window.addEventListener('message', function (e) {
    var m = e.data;
    if (!m || typeof m.type !== 'string') return;
    if (LEGACY[m.type]) { e.stopImmediatePropagation(); return; }
    if (e.source !== host) return;
    if (m.type === 'pins:ping') {
      if (parsed) {
        hello();
        chromeSent = '';
        chromeNow();
      }
    } else if (m.type === 'pins:mode') {
      mode = m.mode === 'comment' ? 'comment' : 'browse';
      if (mode === 'browse') hoverEl = null;
      document.documentElement.setAttribute('data-pins-mode', mode);
      schedule();
    } else if (m.type === 'pins:screen') {
      if (ID.test(m.id) && m.id !== told) { told = m.id; touch(); chromeSoon(); }
    } else if (m.type === 'pins:set') {
      pins = cleanPins(m.pins);
      draft = null;
      focusId = null;
      reported = '';
      if (shadow) dropNodes();
      touch();
    } else if (m.type === 'pins:focus') {
      focus(String(m.id));
    } else if (m.type === 'pins:scrollbars') {
      setScrollbars(m.mode === 'hidden' ? 'hidden' : 'auto');
    }
  }, true);

  var settle = 0;
  new MutationObserver(function () {
    if (!settle) settle = setTimeout(function () { settle = 0; touch(); }, 100);
    chromeSoon();
  }).observe(document, { childList: true, subtree: true });
  window.addEventListener('resize', touch);

  // Смена темы и фон шапки после прокрутки приходят атрибутами и классами. Обработчик только
  // взводит таймер: у прототипа с покадровой анимацией через style он зовётся на каждый кадр.
  new MutationObserver(chromeSoon).observe(document, { attributes: true, subtree: true });
  ['load', 'resize'].forEach(function (name) { window.addEventListener(name, chromeSoon); });
  window.addEventListener('scroll', chromeSoon, { capture: true, passive: true });
  ['transitionend', 'animationend'].forEach(function (name) { window.addEventListener(name, chromeSoon, true); });
  matchMedia('(prefers-color-scheme: dark)').addEventListener('change', chromeSoon);

  function onParsed() {
    // Через задачу: инлайновый runtime бандла к этому моменту уже выставил window.proto.
    setTimeout(function () { parsed = true; hello(); touch(); chromeNow(); }, 0);
  }
  if (parsed) onParsed();
  else document.addEventListener('DOMContentLoaded', onParsed);
})();
