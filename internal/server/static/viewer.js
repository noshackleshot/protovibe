// Вьюер: держит прототип в iframe, рисует тулбар, ведёт протокол postMessage
// из protocol.md и ходит в API за комментариями. Один файл, без сборки —
// сервис маленький, фреймворк был бы избыточен.

(function () {
  const AUTHOR_KEY = 'proto:author';
  const SOLO_SCREEN_MS = 1500;
  const body = document.body;

  const cfg = {
    token: body.dataset.token,
    version: parseInt(body.dataset.version, 10),
    contentOrigin: body.dataset.contentOrigin,
    title: body.dataset.title,
    screens: JSON.parse(body.dataset.screens || '[]'),
    start: body.dataset.start,
  };
  body.style.setProperty('--theme-color', body.dataset.themeColor || '#000');

  const frame = document.getElementById('protoFrame');
  const toolbar = document.getElementById('toolbar');
  const tbLabel = document.getElementById('tbLabel');
  const tbIdx = document.getElementById('tbIdx');
  const tbTitle = document.getElementById('tbTitle');
  const btnComment = document.getElementById('btnComment');
  const btnComments = document.getElementById('btnComments');
  const commentsBadge = document.getElementById('commentsBadge');
  const versionSelect = document.getElementById('versionSelect');
  const btnQR = document.getElementById('btnQR');
  const qrPopover = document.getElementById('qrPopover');
  const qrImg = document.getElementById('qrImg');
  const sheetBackdrop = document.getElementById('sheetBackdrop');
  const composer = document.getElementById('composer');
  const composerScreen = document.getElementById('composerScreen');
  const composerElement = document.getElementById('composerElement');
  const viewerToast = document.getElementById('viewerToast');
  const composerAuthor = document.getElementById('composerAuthor');
  const composerText = document.getElementById('composerText');
  const composerCancel = document.getElementById('composerCancel');
  const composerSubmit = document.getElementById('composerSubmit');
  const drawer = document.getElementById('commentsDrawer');
  const drawerBody = document.getElementById('drawerBody');
  const drawerClose = document.getElementById('drawerClose');
  // Кнопки и окна промпта в разметке нет, если у пользователя нет права публикации.
  const btnAgent = document.getElementById('btnAgent');
  const agentSheet = document.getElementById('agentSheet');

  let mode = 'browse';
  let ready = false;
  let layerReady = false;
  let currentScreen = null;
  let pendingPin = null;
  let pendingFocus = null;
  let comments = [];
  let tree = { versions: [], branches: [] };
  const ancestors = new Set();
  let bundleSpoke = false;
  let linkedScreen = null;
  let soloTimer = null;
  const missingPins = new Set();
  const openModals = new Set();

  function screenTitle(id) {
    const s = cfg.screens.find((x) => x.id === id);
    return s ? s.title : id;
  }

  // ── протокол ────────────────────────────────────────────
  //
  // /c/ отдаётся с CSP sandbox (без allow-same-origin) — документ внутри
  // iframe получает opaque origin, чтобы не мог выставить куку на
  // родительский домен (где может жить сессия SSO/админки). Из-за этого:
  //   - event.origin у входящих сообщений будет строкой "null", а не
  //     реальным content-origin — проверяем оба варианта;
  //   - постить в iframe можно только с targetOrigin '*' (opaque origin
  //     нельзя адресовать иначе); сообщения не несут секретов, это ок.
  // Настоящая защита от чужого источника — event.source === iframe.contentWindow,
  // а не event.origin: подделать конкретный window-объект нельзя.

  function postToFrame(msg) {
    if (!frame.contentWindow) return;
    frame.contentWindow.postMessage(msg, '*');
  }

  window.addEventListener('message', (event) => {
    if (event.origin !== 'null' && event.origin !== cfg.contentOrigin) return;
    if (event.source !== frame.contentWindow) return;
    const msg = event.data;
    if (!msg || typeof msg.type !== 'string') return;
    if (msg.type === 'proto:ready') onReady(msg);
    else if (msg.type === 'proto:screen') onScreen(msg);
    else if (msg.type === 'pins:hello') onHello(msg);
    else if (msg.type === 'pins:pick') onPick(msg);
    else if (msg.type === 'pins:resolved') onResolved(msg);
    else if (msg.type === 'pins:focused') onFocused(msg);
    else if (msg.type === 'pins:chrome') onChrome(msg);
  });

  // Через пять секунд без вестей: нет proto:ready — бандл без runtime, показываем только
  // название; нет pins:hello — слой пинов не поднялся (например, HTML из кэша до выкладки).
  setTimeout(() => {
    if (!ready) {
      tbIdx.textContent = '';
      tbTitle.textContent = cfg.title;
    }
    if (!layerReady) {
      btnComment.disabled = true;
      btnComment.title = 'Слой комментариев не загрузился — обновите страницу';
    }
  }, 5000);

  // proto:* шлёт бандл: он знает свои экраны. Слою пинов текущий экран пересказываем.
  function onReady(msg) {
    ready = true;
    bundleSpoke = true;
    // Runtime v1 открывает экран из хэша сам; мосту многостраничной сборки говорим командой.
    if (linkedScreen && linkedScreen !== msg.screen) postToFrame({ type: 'proto:go', screen: linkedScreen });
    linkedScreen = null;
    updateScreenLabel(msg.screen, 1, cfg.screens.length || 1, screenTitle(msg.screen));
    tellScreen(msg.screen);
  }

  function onScreen(msg) {
    bundleSpoke = true;
    updateScreenLabel(msg.id, msg.index, msg.total, msg.title || screenTitle(msg.id));
    history.replaceState(null, '', '#/' + msg.id);
    sendView(msg.id);
    tellScreen(msg.id);
  }

  function tellScreen(id) {
    if (typeof id !== 'string') return;
    currentScreen = id;
    postToFrame({ type: 'pins:screen', id });
  }

  // pins:hello приходит на каждую загрузку документа в iframe: у многостраничной сборки
  // это каждый переход, и новому документу нужно заново отдать режим и пины.
  function onHello(msg) {
    layerReady = true;
    body.dataset.layer = 'up';
    if (typeof msg.screen === 'string') currentScreen = msg.screen;
    btnComment.disabled = false;
    btnComment.title = 'Режим комментирования';
    postToFrame({ type: 'pins:mode', mode });
    sendBars();
    sendPins();
    // Бандл без runtime и моста о себе не скажет ничего: это один экран, его id — start
    // манифеста. Ждём полторы секунды, чтобы не перебить настоящий proto:screen.
    clearTimeout(soloTimer);
    soloTimer = setTimeout(() => { if (!bundleSpoke) tellScreen(cfg.start); }, SOLO_SCREEN_MS);
    if (pendingFocus && Date.now() - pendingFocus.at < 5000) postToFrame({ type: 'pins:focus', id: pendingFocus.id });
  }

  function onResolved(msg) {
    if (!Array.isArray(msg.found) || !Array.isArray(msg.missing)) return;
    msg.found.forEach((id) => missingPins.delete(id));
    msg.missing.forEach((id) => missingPins.add(id));
    renderDrawer();
  }

  const FOCUS_FAIL = {
    hidden: 'Элемент сейчас скрыт: в прототипе другое состояние экрана',
    missing: 'Элемент не найден на экране',
    screen: 'Экран комментария не открылся',
  };

  function onFocused(msg) {
    if (!pendingFocus || pendingFocus.id !== msg.id) return;
    pendingFocus = null;
    if (!msg.ok) toast(FOCUS_FAIL[msg.reason] || FOCUS_FAIL.hidden);
  }

  let toastTimer = null;
  function toast(text) {
    viewerToast.textContent = text;
    viewerToast.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { viewerToast.hidden = true; }, 4000);
  }

  // Просмотр экрана уходит в сервис, а тот пересылает его в Rybbit как
  // /{slug}/{screen}: токен из адреса вьюера в аналитику не попадает.
  let lastViewed = null;
  function sendView(id) {
    if (id === lastViewed) return;
    lastViewed = id;
    fetch('/p/' + cfg.token + '/views', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      keepalive: true,
      body: JSON.stringify({
        version: cfg.version,
        screen: id,
        referrer: document.referrer,
        language: navigator.language,
        screen_width: screen.width,
        screen_height: screen.height,
      }),
    }).catch(() => {});
  }

  function updateScreenLabel(id, index, total, title) {
    tbIdx.textContent = index + '/' + total + ' · ';
    tbTitle.textContent = title || cfg.title;
  }

  function onPick(msg) {
    if (mode !== 'comment' || typeof msg.screen !== 'string') return;
    pendingPin = { screen: msg.screen, x: msg.x, y: msg.y, anchor: msg.anchor || 'content', target: msg.target || null };
    openComposer();
  }

  // То же описание, что сервис показывает в админке.
  function describe(target) {
    const e = target && target.element;
    if (!e) return '';
    return e.tag + (e.role ? '[role=' + e.role + ']' : '') + (e.text ? ' «' + e.text + '»' : '');
  }

  // ── тулбар: сворачивание ───────────────────────────────

  const NARROW_PX = 700;
  const narrow = matchMedia('(max-width: ' + NARROW_PX + 'px)');
  tbLabel.addEventListener('click', (e) => {
    e.stopPropagation();
    if (!narrow.matches) toolbar.classList.toggle('collapsed');
    requestAnimationFrame(keepToolbarInside);
  });
  toolbar.addEventListener('click', () => {
    if (toolbar.classList.contains('collapsed')) toolbar.classList.remove('collapsed');
    requestAnimationFrame(keepToolbarInside);
  });

  // ── тулбар: перетаскивание (десктоп) ───────────────────
  // Тулбар закрывает кусок прототипа, поэтому его можно утащить за ручку, за
  // название или за свёрнутую точку. Позиция хранится долями окна на каждый
  // прототип, двойной клик по ручке возвращает его в угол.

  const POS_KEY = 'proto:tbpos:' + cfg.token;
  const EDGE = 8;
  const tbGrip = document.getElementById('tbGrip');
  let suppressClick = false;

  function placeToolbar(x, y) {
    const r = toolbar.getBoundingClientRect();
    const left = Math.min(Math.max(EDGE, x), innerWidth - r.width - EDGE);
    const top = Math.min(Math.max(EDGE, y), innerHeight - r.height - EDGE);
    toolbar.style.left = left + 'px';
    toolbar.style.top = top + 'px';
    toolbar.style.right = 'auto';
  }
  function keepToolbarInside() {
    if (!toolbar.style.left) return;
    const r = toolbar.getBoundingClientRect();
    placeToolbar(r.left, r.top);
    placeQR();
  }
  function placeQR() {
    if (narrow.matches || !toolbar.style.left) {
      qrPopover.style.left = qrPopover.style.top = qrPopover.style.right = '';
      return;
    }
    const r = toolbar.getBoundingClientRect();
    const w = qrPopover.offsetWidth || 212;
    const h = qrPopover.offsetHeight || 240;
    qrPopover.style.right = 'auto';
    qrPopover.style.left = Math.min(Math.max(EDGE, r.right - w), innerWidth - w - EDGE) + 'px';
    qrPopover.style.top = (r.bottom + 8 + h <= innerHeight ? r.bottom + 8 : Math.max(EDGE, r.top - 8 - h)) + 'px';
  }
  function resetToolbar() {
    toolbar.style.left = toolbar.style.top = toolbar.style.right = '';
    try { localStorage.removeItem(POS_KEY); } catch (e) { /* приватный режим */ }
    placeQR();
  }
  function restoreToolbar() {
    if (narrow.matches) {
      toolbar.style.left = toolbar.style.top = toolbar.style.right = '';
      return;
    }
    let p = null;
    try { p = JSON.parse(localStorage.getItem(POS_KEY) || 'null'); } catch (e) { /* нет доступа */ }
    if (p) placeToolbar(p.x * innerWidth, p.y * innerHeight);
  }

  toolbar.addEventListener('pointerdown', (e) => {
    if (narrow.matches || e.button !== 0) return;
    const collapsed = toolbar.classList.contains('collapsed');
    if (!collapsed && !tbGrip.contains(e.target) && !tbLabel.contains(e.target)) return;
    suppressClick = false;
    const start = toolbar.getBoundingClientRect();
    const dx = e.clientX - start.left;
    const dy = e.clientY - start.top;
    const sx = e.clientX;
    const sy = e.clientY;
    let moving = false;
    // iframe гасим сразу, а не после порога: первое же движение мыши над ним
    // ушло бы в прототип, и тулбар так и не узнал бы, что его тянут.
    body.classList.add('tb-dragging');
    toolbar.setPointerCapture(e.pointerId);

    const move = (ev) => {
      if (!moving) {
        if (Math.hypot(ev.clientX - sx, ev.clientY - sy) < 4) return;
        moving = true;
        toolbar.classList.add('dragging');
      }
      placeToolbar(ev.clientX - dx, ev.clientY - dy);
      placeQR();
    };
    const up = () => {
      removeEventListener('pointermove', move);
      removeEventListener('pointerup', up);
      removeEventListener('pointercancel', up);
      if (toolbar.hasPointerCapture(e.pointerId)) toolbar.releasePointerCapture(e.pointerId);
      body.classList.remove('tb-dragging');
      if (!moving) return;
      suppressClick = true;
      toolbar.classList.remove('dragging');
      const r = toolbar.getBoundingClientRect();
      try { localStorage.setItem(POS_KEY, JSON.stringify({ x: r.left / innerWidth, y: r.top / innerHeight })); } catch (err) { /* не сохраним — не страшно */ }
    };
    addEventListener('pointermove', move);
    addEventListener('pointerup', up);
    addEventListener('pointercancel', up);
  });
  // Клик, который завершил перетаскивание, не должен сворачивать или разворачивать тулбар.
  toolbar.addEventListener('click', (e) => {
    if (!suppressClick) return;
    suppressClick = false;
    e.stopImmediatePropagation();
    e.preventDefault();
  }, true);
  tbGrip.addEventListener('dblclick', resetToolbar);
  addEventListener('resize', keepToolbarInside);
  narrow.addEventListener('change', () => { restoreToolbar(); placeQR(); layoutDevice(); });
  restoreToolbar();

  // ── режим показа ───────────────────────────────────────
  // Web-прототип показывается как на десктопе или как на телефоне. iframe в дереве не
  // двигается и src ему не переприсваивается: перенос или новый адрес перезагрузили бы
  // прототип. Режим — атрибуты body и переменные, размер окна прототипа — раскладочный
  // размер iframe, подгонка под окно — transform: scale на обёртке (zoom изменил бы
  // innerWidth вложенного документа).

  // Экран устройства целиком: top и bottom — зоны статус-бара и полоски «домой», между ними
  // окно прототипа. У Android страница идёт до нижнего края, полоска жестов лежит поверх.
  const PHONES = {
    iphone: { w: 393, h: 852, top: 59, bottom: 34, bezel: 12 },
    android: { w: 412, h: 915, top: 52, bottom: 0, bezel: 8 },
  };
  const DEVICE_KEY = 'proto:device:' + cfg.token;
  const PHONE_KEY = 'proto:phone:' + cfg.token;
  const PHONE_GAP = 12;
  const PHONE_VARS = ['--screen-w', '--screen-h', '--zone-top-h', '--zone-bottom-h', '--bezel'];
  const DESKTOP_W = 1440;
  const DEVICE_SETTLE_MS = 150;
  const ZONE_FALLBACK = '#1d1d21';
  const HEX = /^#[0-9a-f]{6}$/i;
  const stage = document.getElementById('stage');
  const btnDevice = document.getElementById('btnDevice');
  const deviceTop = document.getElementById('deviceTop');
  const deviceBottom = document.getElementById('deviceBottom');
  const phoneButtons = [document.getElementById('btnIphone'), document.getElementById('btnAndroid')];
  let deviceChoice = null;
  let phoneChoice = 'iphone';
  let chrome = null;

  function storedPhone() {
    let saved = null;
    try { saved = localStorage.getItem(PHONE_KEY); } catch (e) { /* приватный режим */ }
    return saved === 'android' ? 'android' : 'iphone';
  }
  function readChoice() {
    const phone = storedPhone();
    const q = new URLSearchParams(location.search).get('device');
    if (q === 'iphone' || q === 'android') return { mode: 'mobile', phone: q };
    if (q === 'mobile' || q === 'desktop') return { mode: q, phone };
    let saved = null;
    try { saved = localStorage.getItem(DEVICE_KEY); } catch (e) { /* приватный режим */ }
    return { mode: saved === 'mobile' || saved === 'desktop' ? saved : null, phone };
  }
  function deviceMode() {
    return deviceChoice || (narrow.matches ? 'mobile' : 'desktop');
  }
  function stageBox() {
    const cs = getComputedStyle(stage);
    return {
      w: stage.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight),
      h: stage.clientHeight - parseFloat(cs.paddingTop) - parseFloat(cs.paddingBottom),
    };
  }
  function layoutDevice() {
    if (!btnDevice) return;
    const m = deviceMode();
    const view = m === 'mobile' ? (narrow.matches ? 'full' : 'framed') : (narrow.matches ? 'scaled' : 'full');
    body.dataset.device = m;
    body.dataset.view = view;
    body.dataset.phone = phoneChoice;
    ['--device-scale', '--device-x', '--device-y', '--desktop-h'].concat(PHONE_VARS).forEach((v) => body.style.removeProperty(v));
    // Размеры снимаем уже с новым видом: у рамки и у полосы тулбара отступы сцены разные.
    const box = stageBox();
    if (view === 'framed') {
      const p = PHONES[phoneChoice];
      [p.w, p.h, p.top, p.bottom, p.bezel].forEach((v, i) => body.style.setProperty(PHONE_VARS[i], v + 'px'));
      const shellW = p.w + 2 * p.bezel;
      const shellH = p.h + 2 * p.bezel;
      const scale = Math.max(0.1, Math.min(1, (box.h - 2 * PHONE_GAP) / shellH, (box.w - 2 * PHONE_GAP) / shellW));
      body.style.setProperty('--device-scale', String(scale));
      // Целый пиксель: при масштабе 1 половинка дала бы мыльный текст.
      body.style.setProperty('--device-x', Math.round((box.w - shellW * scale) / 2) + 'px');
      body.style.setProperty('--device-y', Math.round((box.h - shellH * scale) / 2) + 'px');
    } else if (view === 'scaled') {
      const scale = box.w / DESKTOP_W;
      body.style.setProperty('--device-scale', String(scale));
      body.style.setProperty('--desktop-h', (box.h / scale) + 'px');
    }
    const label = m === 'mobile' ? 'Показать как на десктопе' : 'Показать как на телефоне';
    btnDevice.classList.toggle('active', m === 'mobile');
    btnDevice.setAttribute('aria-pressed', String(m === 'mobile'));
    btnDevice.setAttribute('aria-label', label);
    btnDevice.title = label;
    phoneButtons.forEach((b) => {
      const on = b.dataset.phone === phoneChoice;
      b.classList.toggle('active', on);
      b.setAttribute('aria-pressed', String(on));
    });
    paintZones();
    sendBars();
  }
  function setDevice(m, phone) {
    if (!btnDevice) return false;
    const changed = deviceMode() !== m || (!!phone && phone !== phoneChoice);
    deviceChoice = m;
    if (phone) phoneChoice = phone;
    try {
      localStorage.setItem(DEVICE_KEY, m);
      if (phone) localStorage.setItem(PHONE_KEY, phone);
    } catch (e) { /* не запомним — не страшно */ }
    // Параметр из чужой ссылки после своего выбора соврал бы и вернул старый режим при перезагрузке.
    const url = new URL(location.href);
    if (url.searchParams.has('device')) {
      url.searchParams.set('device', m === 'mobile' ? phoneChoice : m);
      history.replaceState(null, '', url.toString());
    }
    layoutDevice();
    return changed;
  }
  // Ширина окна, в котором оставлен комментарий, называет устройство: 412 — Android,
  // другая телефонная — iPhone.
  function commentDevice(c) {
    const w = c.target && c.target.viewport && c.target.viewport.w;
    if (typeof w !== 'number') return null;
    if (w === PHONES.android.w) return { mode: 'mobile', phone: 'android' };
    return w <= NARROW_PX ? { mode: 'mobile', phone: 'iphone' } : { mode: 'desktop' };
  }

  // ── зоны телефона ──────────────────────────────────────
  // Цвет зон вокруг выреза считает слой пинов (pins:chrome): документ прототипа отсюда не
  // виден. iPhone красит зоны по правилу Safari, Android — статус-бар цветом theme-color.

  function onChrome(msg) {
    if (!HEX.test(msg.top) || !HEX.test(msg.bottom)) return;
    chrome = {
      top: msg.top,
      bottom: msg.bottom,
      theme: HEX.test(msg.theme) ? msg.theme : null,
      scheme: msg.scheme === 'dark' ? 'dark' : 'light',
    };
    paintZones();
  }
  function inkFor(hex) {
    const lum = [1, 3, 5].map((i) => {
      const v = parseInt(hex.slice(i, i + 2), 16) / 255;
      return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4);
    });
    return 0.2126 * lum[0] + 0.7152 * lum[1] + 0.0722 * lum[2] > 0.179 ? 'dark' : 'light';
  }
  function paintZones() {
    if (!deviceTop) return;
    const manifest = body.dataset.manifestTheme;
    const fallback = HEX.test(manifest) ? manifest : ZONE_FALLBACK;
    let top = fallback;
    let bottom = fallback;
    if (chrome) {
      bottom = chrome.bottom;
      if (phoneChoice === 'android') top = chrome.theme || (chrome.scheme === 'dark' ? '#1f1f1f' : '#ffffff');
      else top = chrome.top;
    }
    body.style.setProperty('--zone-top', top);
    body.style.setProperty('--zone-bottom', bottom);
    deviceTop.dataset.ink = inkFor(top);
    deviceBottom.dataset.ink = inkFor(bottom);
  }
  function sendBars() {
    if (!btnDevice) return;
    postToFrame({ type: 'pins:scrollbars', mode: body.dataset.view === 'framed' ? 'hidden' : 'auto' });
  }

  if (btnDevice) {
    btnDevice.addEventListener('click', () => setDevice(deviceMode() === 'mobile' ? 'desktop' : 'mobile'));
    phoneButtons.forEach((b) => b.addEventListener('click', () => setDevice('mobile', b.dataset.phone)));
  }
  addEventListener('resize', layoutDevice);

  // ── режим комментирования ──────────────────────────────

  btnComment.addEventListener('click', () => {
    if (btnComment.disabled) return;
    mode = mode === 'comment' ? 'browse' : 'comment';
    applyMode();
  });

  function applyMode() {
    btnComment.classList.toggle('active', mode === 'comment');
    btnComment.setAttribute('aria-pressed', String(mode === 'comment'));
    postToFrame({ type: 'pins:mode', mode });
  }

  // ── композер ────────────────────────────────────────────

  function openComposer() {
    composerScreen.textContent = screenTitle(pendingPin.screen);
    composerElement.textContent = describe(pendingPin.target);
    // С сессией поля имени нет: комментарий подписывает сервис.
    const savedAuthor = composerAuthor ? localStorage.getItem(AUTHOR_KEY) || '' : '';
    if (composerAuthor) composerAuthor.value = savedAuthor;
    composerText.value = '';
    showModal(composer);
    (composerAuthor && !savedAuthor ? composerAuthor : composerText).focus();
  }

  function closeComposer(toBrowse) {
    hideModal(composer);
    pendingPin = null;
    sendPins();
    if (toBrowse && mode === 'comment') {
      mode = 'browse';
      applyMode();
    }
  }

  composerCancel.addEventListener('click', () => closeComposer(true));
  composerSubmit.addEventListener('click', submitComment);

  async function submitComment() {
    const text = composerText.value.trim();
    const author = composerAuthor ? composerAuthor.value.trim() : undefined;
    if (!text || author === '' || !pendingPin) return;
    if (composerAuthor) localStorage.setItem(AUTHOR_KEY, author);
    composerSubmit.disabled = true;
    try {
      const res = await fetch('/p/' + cfg.token + '/comments', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          version: cfg.version,
          screen: pendingPin.screen,
          x: pendingPin.x,
          y: pendingPin.y,
          anchor: pendingPin.anchor,
          target: pendingPin.target || undefined,
          text,
          author,
        }),
      });
      if (!res.ok) throw new Error(await res.text());
      await loadComments();
      closeComposer(true);
    } catch (err) {
      alert('Не удалось отправить комментарий: ' + err.message);
    } finally {
      composerSubmit.disabled = false;
    }
  }

  // ── комментарии: загрузка, бейдж, пины, шторка ─────────

  async function loadComments() {
    const res = await fetch('/p/' + cfg.token + '/comments');
    if (!res.ok) return;
    comments = (await res.json()) || [];
    renderBadge();
    renderDrawer();
  }

  function renderBadge() {
    const openN = comments.filter((c) => c.status === 'open').length;
    commentsBadge.hidden = openN === 0;
    commentsBadge.textContent = String(openN);
  }

  // Дерево версий: из него выбор версии в тулбаре и цепочка предков открытой версии. Без
  // него (сеть, старый сервис) выбор версии скрыт, а пины рисуются только для своей версии.
  async function loadTree() {
    try {
      const res = await fetch('/p/' + cfg.token + '/versions');
      if (!res.ok) return;
      const data = await res.json();
      tree = { versions: data.versions || [], branches: data.branches || [] };
    } catch (e) {
      return;
    }
    const parentOf = new Map(tree.versions.map((v) => [v.n, v.parent]));
    ancestors.clear();
    for (let n = parentOf.get(cfg.version); n && !ancestors.has(n); n = parentOf.get(n)) ancestors.add(n);
    renderVersions();
  }

  function versionLabel(n) {
    const v = tree.versions.find((x) => x.n === n);
    return 'v' + n + (v && v.branch !== 'main' ? ' · ' + v.branch : '');
  }

  // Комментарий своей версии рисуется всегда. Открытый комментарий версии-предка всё ещё
  // вопрос к этой, но пин получает, только если привязан к элементу: слой сам решит, есть ли
  // такой элемент здесь. Координаты чужой раскладки на эту не переносим. Комментарий
  // параллельной ветки или версии-потомка к этой версии не относится: он остаётся в шторке.
  function isPinned(c) {
    if (c.version === cfg.version) return true;
    return c.status === 'open' && !!c.target && ancestors.has(c.version);
  }

  // Комментарию нечего показать в открытой версии: пина нет, шторка ведёт на его версию.
  function gone(c) {
    if (c.version === cfg.version) return false;
    return !isPinned(c) || missingPins.has(c.id);
  }

  function versionURL(c) {
    return '/p/' + cfg.token + '?v=' + c.version + '#/' + c.screen;
  }

  // pins:set заодно стирает черновой пин слоя.
  function sendPins() {
    const pins = comments.filter(isPinned).map((c) => ({
      id: c.id, n: c.n, status: c.status, screen: c.screen, x: c.x, y: c.y, anchor: c.anchor,
      cross: c.version !== cfg.version, target: c.target || null,
    }));
    postToFrame({ type: 'pins:set', pins });
  }

  function focusComment(c) {
    pendingFocus = { id: c.id, at: Date.now() };
    if (c.screen !== currentScreen) postToFrame({ type: 'proto:go', screen: c.screen });
    postToFrame({ type: 'pins:focus', id: c.id });
  }

  function renderDrawer() {
    drawerBody.innerHTML = '';
    if (!comments.length) {
      const empty = document.createElement('div');
      empty.className = 'drawer-empty';
      empty.textContent = 'Комментариев пока нет';
      drawerBody.appendChild(empty);
      return;
    }
    const groups = new Map();
    comments.forEach((c) => {
      if (!groups.has(c.screen)) groups.set(c.screen, []);
      groups.get(c.screen).push(c);
    });
    groups.forEach((items, screenId) => {
      const h = document.createElement('div');
      h.className = 'drawer-group-title';
      h.textContent = screenTitle(screenId);
      drawerBody.appendChild(h);
      items.forEach((c) => drawerBody.appendChild(renderCommentItem(c)));
    });
  }

  let openReplyId = null;

  async function submitReply(c, authorInput, textInput, btn) {
    const text = textInput.value.trim();
    const author = authorInput ? authorInput.value.trim() : undefined;
    if (!text || author === '') {
      (author === '' ? authorInput : textInput).focus();
      return;
    }
    if (authorInput) {
      try { localStorage.setItem(AUTHOR_KEY, author); } catch (e) { /* приватный режим */ }
    }
    btn.disabled = true;
    try {
      const res = await fetch('/p/' + cfg.token + '/comments/' + encodeURIComponent(c.id) + '/replies', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ author, text }),
      });
      if (!res.ok) throw new Error(await res.text() || 'ошибка отправки');
      const created = await res.json();
      if (!Array.isArray(c.replies)) c.replies = [];
      c.replies.push(created);
      openReplyId = null;
      renderDrawer();
    } catch (err) {
      alert('Не удалось отправить ответ: ' + err.message);
      btn.disabled = false;
    }
  }

  function renderCommentItem(c) {
    const el = document.createElement('div');
    el.className = 'c-item' + (c.status === 'resolved' ? ' resolved' : '');
    el.dataset.id = c.id;

    const row = document.createElement('div');
    row.className = 'c-row';
    const num = document.createElement('span');
    num.className = 'c-num';
    num.textContent = String(c.n);
    const author = document.createElement('span');
    author.className = 'c-author';
    author.textContent = c.author;
    const time = document.createElement('span');
    time.className = 'c-time';
    time.textContent = relTime(c.created_at);
    row.append(num, author, time);
    el.appendChild(row);

    if (c.version !== cfg.version) {
      const ver = document.createElement('span');
      ver.className = 'c-ver';
      ver.textContent = versionLabel(c.version);
      row.appendChild(ver);
    }

    if (gone(c)) {
      const tag = document.createElement('a');
      tag.className = 'c-gone';
      tag.href = versionURL(c);
      tag.title = 'Открыть версию v' + c.version + ', к которой оставлен комментарий';
      tag.textContent = 'нет в этой версии';
      row.appendChild(tag);
    } else if (!c.target) {
      const approx = document.createElement('span');
      approx.className = 'c-approx';
      approx.title = 'Комментарий старого формата: метка стоит по координатам, а не на элементе';
      approx.textContent = '≈ по координатам';
      row.appendChild(approx);
    }

    const element = describe(c.target);
    if (element) {
      const target = document.createElement('div');
      target.className = 'c-el';
      target.textContent = element;
      el.appendChild(target);
    }

    const text = document.createElement('div');
    text.className = 'c-text';
    text.textContent = c.text;
    el.appendChild(text);

    const replies = Array.isArray(c.replies) ? c.replies : [];
    if (replies.length) {
      const thread = document.createElement('div');
      thread.className = 'c-thread';
      replies.forEach((rep) => {
        const msg = document.createElement('div');
        msg.className = 'c-msg';
        const mHead = document.createElement('div');
        mHead.className = 'c-msg-head';
        const mAuthor = document.createElement('span');
        mAuthor.className = 'c-msg-author';
        mAuthor.textContent = rep.author;
        const mTime = document.createElement('span');
        mTime.className = 'c-time';
        mTime.textContent = relTime(rep.created_at);
        mHead.append(mAuthor, mTime);
        const mText = document.createElement('div');
        mText.className = 'c-msg-text';
        mText.textContent = rep.text;
        msg.append(mHead, mText);
        thread.appendChild(msg);
      });
      el.appendChild(thread);
    }

    if (c.reply) {
      const reply = document.createElement('div');
      reply.className = 'c-reply';
      reply.textContent = '✓ ' + c.reply;
      el.appendChild(reply);
    }

    if (c.status !== 'resolved') {
      const actions = document.createElement('div');
      actions.className = 'c-actions';
      const replyBtn = document.createElement('button');
      replyBtn.type = 'button';
      replyBtn.className = 'c-reply-btn';
      replyBtn.dataset.replyToggle = c.id;
      replyBtn.textContent = openReplyId === c.id ? 'Скрыть' : 'Ответить';
      replyBtn.addEventListener('click', (e) => {
        e.stopPropagation();
        openReplyId = openReplyId === c.id ? null : c.id;
        renderDrawer();
        if (openReplyId === c.id) {
          const card = drawerBody.querySelector('.c-item[data-id="' + CSS.escape(c.id) + '"]');
          const first = card && (card.querySelector('.c-reply-author:placeholder-shown') || card.querySelector('.c-reply-input'));
          if (first) first.focus();
        }
      });
      actions.appendChild(replyBtn);
      el.appendChild(actions);

      if (openReplyId === c.id) {
        const form = document.createElement('div');
        form.className = 'c-reply-form';
        let authorInput = null;
        if (composerAuthor) {
          authorInput = document.createElement('input');
          authorInput.type = 'text';
          authorInput.className = 'f-input c-reply-author';
          authorInput.placeholder = 'Ваше имя';
          authorInput.maxLength = 80;
          try { authorInput.value = localStorage.getItem(AUTHOR_KEY) || ''; } catch (e) { /* приватный режим */ }
          form.appendChild(authorInput);
        }
        const textInput = document.createElement('textarea');
        textInput.className = 'f-textarea c-reply-input';
        textInput.rows = 2;
        textInput.placeholder = 'Ответить в тред…';
        textInput.maxLength = 4000;
        form.appendChild(textInput);

        const bar = document.createElement('div');
        bar.className = 'c-reply-bar';
        const cancelBtn = document.createElement('button');
        cancelBtn.type = 'button';
        cancelBtn.className = 'btn btn-ghost c-reply-cancel';
        cancelBtn.textContent = 'Отмена';
        cancelBtn.addEventListener('click', (e) => {
          e.stopPropagation();
          openReplyId = null;
          renderDrawer();
        });
        const sendBtn = document.createElement('button');
        sendBtn.type = 'button';
        sendBtn.className = 'btn btn-primary c-reply-submit';
        sendBtn.textContent = 'Отправить';
        sendBtn.addEventListener('click', (e) => {
          e.stopPropagation();
          submitReply(c, authorInput, textInput, sendBtn);
        });
        textInput.addEventListener('keydown', (e) => {
          if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
            e.preventDefault();
            submitReply(c, authorInput, textInput, sendBtn);
          } else if (e.key === 'Escape') {
            e.stopPropagation();
            openReplyId = null;
            renderDrawer();
          }
        });
        bar.append(cancelBtn, sendBtn);
        form.appendChild(bar);
        el.appendChild(form);
      }
    }

    el.addEventListener('click', (e) => {
      if (e.target.closest('a, button, input, textarea, .c-reply-form')) return;
      if (gone(c)) location.href = versionURL(c);
      else {
        const m = commentDevice(c);
        if (m && setDevice(m.mode, m.phone)) setTimeout(() => focusComment(c), DEVICE_SETTLE_MS);
        else focusComment(c);
      }
    });
    return el;
  }

  function relTime(iso) {
    const diff = (Date.now() - new Date(iso).getTime()) / 1000;
    if (diff < 60) return 'только что';
    if (diff < 3600) return Math.floor(diff / 60) + ' мин назад';
    if (diff < 86400) return Math.floor(diff / 3600) + ' ч назад';
    return new Date(iso).toLocaleDateString('ru-RU');
  }

  btnComments.addEventListener('click', () => {
    if (drawer.hidden) showModal(drawer);
    else hideModal(drawer);
  });
  drawerClose.addEventListener('click', () => hideModal(drawer));

  // Форма выхода здесь невозможна: CSP вьюера запрещает form-action.
  const btnLogout = document.getElementById('btnLogout');
  if (btnLogout) {
    btnLogout.addEventListener('click', async () => {
      btnLogout.disabled = true;
      try { await fetch('/logout', { method: 'POST' }); } catch (e) { /* сеть: перезагрузка покажет, вышли ли */ }
      location.reload();
    });
  }

  // ── промпт для агента ───────────────────────────────────

  if (btnAgent) {
    const agentText = document.getElementById('agentText');
    const agentCopy = document.getElementById('agentCopy');
    let loaded = false;
    let loading = false;
    let copyTimer = null;

    // Каждый запрос выдаёт новый токен, поэтому промпт запрашивается один раз на страницу:
    // повторное открытие окна показывает тот же текст.
    btnAgent.addEventListener('click', async () => {
      if (!agentSheet.hidden) {
        hideModal(agentSheet);
        return;
      }
      showModal(agentSheet);
      if (loaded || loading) return;
      loading = true;
      agentText.value = 'Готовлю промпт…';
      try {
        const res = await fetch('/p/' + cfg.token + '/agent-prompt', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ version: cfg.version }),
        });
        if (!res.ok) throw new Error((await res.text()).trim() || 'HTTP ' + res.status);
        agentText.value = (await res.json()).prompt;
        agentText.scrollTop = 0;
        agentCopy.disabled = false;
        loaded = true;
      } catch (e) {
        hideModal(agentSheet);
        toast('Промпт не получен: ' + e.message);
      }
      loading = false;
    });

    const copied = (label) => {
      agentCopy.textContent = label;
      clearTimeout(copyTimer);
      copyTimer = setTimeout(() => { agentCopy.textContent = 'Скопировать'; }, 2000);
    };
    // Без буфера обмена (запрет в браузере, http не с localhost) текст остаётся выделенным.
    const selectAll = () => {
      agentText.focus();
      agentText.select();
      copied('Выделено, скопируйте вручную');
    };
    agentCopy.addEventListener('click', () => {
      if (!navigator.clipboard || !navigator.clipboard.writeText) {
        selectAll();
        return;
      }
      navigator.clipboard.writeText(agentText.value).then(() => copied('Скопировано'), selectAll);
    });
    document.getElementById('agentClose').addEventListener('click', () => hideModal(agentSheet));
  }

  // ── модалки: общий бэкдроп + Esc ────────────────────────

  // Шторка на десктопе — боковая панель рядом с прототипом, затемнять его незачем:
  // клик по комментарию как раз показывает метку в прототипе.
  function showModal(el) {
    el.hidden = false;
    openModals.add(el);
    if (el !== drawer || narrow.matches) sheetBackdrop.hidden = false;
  }
  function hideModal(el) {
    el.hidden = true;
    openModals.delete(el);
    if (![...openModals].some((m) => m !== drawer || narrow.matches)) sheetBackdrop.hidden = true;
  }

  sheetBackdrop.addEventListener('click', () => {
    if (!composer.hidden) closeComposer(true);
    if (!drawer.hidden) hideModal(drawer);
    if (agentSheet && !agentSheet.hidden) hideModal(agentSheet);
  });
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return;
    if (!composer.hidden) closeComposer(true);
    if (!drawer.hidden) hideModal(drawer);
    if (agentSheet && !agentSheet.hidden) hideModal(agentSheet);
    if (!qrPopover.hidden) closeQR();
  });

  // ── QR (десктоп) ────────────────────────────────────────

  function closeQR() {
    qrPopover.hidden = true;
    document.removeEventListener('click', qrOutsideHandler, true);
  }
  function qrOutsideHandler(e) {
    if (qrPopover.hidden) return;
    if (qrPopover.contains(e.target) || btnQR.contains(e.target)) return;
    closeQR();
  }
  btnQR.addEventListener('click', () => {
    if (!qrPopover.hidden) {
      closeQR();
      return;
    }
    qrImg.src = '/p/' + cfg.token + '/qr.png';
    qrPopover.hidden = false;
    placeQR();
    document.addEventListener('click', qrOutsideHandler, true);
  });

  // ── переключатель версий ────────────────────────────────

  // Версии группируются по веткам, только когда непустых веток больше одной: с одной
  // веткой список остаётся плоским.
  function renderVersions() {
    if (tree.versions.length < 2) return;
    const filled = tree.branches.filter((b) => b.head > 0);
    const multi = filled.length > 1;
    versionSelect.innerHTML = '';
    filled.forEach((b) => {
      let box = versionSelect;
      if (multi) {
        box = document.createElement('optgroup');
        box.label = b.name + (b.base > 0 ? ' · от v' + b.base : '');
        versionSelect.appendChild(box);
      }
      tree.versions.filter((v) => v.branch === b.name).forEach((v) => {
        const opt = document.createElement('option');
        opt.value = String(v.n);
        opt.textContent = v.n === cfg.version ? versionLabel(v.n) : 'v' + v.n;
        if (v.n === cfg.version) opt.selected = true;
        box.appendChild(opt);
      });
    });
    versionSelect.hidden = false;
  }
  versionSelect.addEventListener('change', () => {
    const url = new URL(location.href);
    url.searchParams.set('v', versionSelect.value);
    url.searchParams.delete('branch');
    location.href = url.toString();
  });

  // ── карта версий ────────────────────────────────────────
  // Бандл карты весит сотни килобайт, а открывают её редко: скрипт и стили подключаются по
  // первому нажатию. Карта ложится поверх прототипа отдельным слоем, iframe под ней не трогаем.

  const btnMap = document.getElementById('btnMap');
  let mapAssets = null;
  let mapOverlay = null;
  let mapHandle = null;

  function loadMapAssets() {
    if (mapAssets) return mapAssets;
    const added = [];
    const tag = (el, attr, url) => new Promise((resolve, reject) => {
      el[attr] = url;
      el.onload = resolve;
      el.onerror = () => reject(new Error(url));
      added.push(el);
      document.head.appendChild(el);
    });
    const link = document.createElement('link');
    link.rel = 'stylesheet';
    mapAssets = Promise.all([
      tag(link, 'href', btnMap.dataset.mapCss),
      tag(document.createElement('script'), 'src', btnMap.dataset.mapJs),
    ]).catch((err) => {
      added.forEach((el) => el.remove());
      mapAssets = null;
      throw err;
    });
    return mapAssets;
  }

  function closeMap() {
    if (!mapHandle) return;
    mapHandle.unmount();
    mapHandle = null;
    mapOverlay.hidden = true;
    btnMap.focus();
  }

  async function openMap() {
    if (mapHandle) return;
    btnMap.disabled = true;
    try {
      await loadMapAssets();
    } catch (err) {
      toast('Карта версий не загрузилась, попробуйте ещё раз');
      return;
    } finally {
      btnMap.disabled = false;
    }
    if (mapHandle) return;
    if (!mapOverlay) {
      mapOverlay = document.createElement('div');
      mapOverlay.className = 'pm-overlay';
      mapOverlay.tabIndex = -1;
      mapOverlay.setAttribute('role', 'dialog');
      mapOverlay.setAttribute('aria-modal', 'true');
      mapOverlay.setAttribute('aria-label', 'Карта версий');
      body.appendChild(mapOverlay);
    }
    mapOverlay.hidden = false;
    mapHandle = window.ProtoMap.mount(mapOverlay, {
      mode: 'viewer', token: cfg.token, current: cfg.version, platform: body.dataset.platform,
      contentOrigin: cfg.contentOrigin, title: cfg.title, onClose: closeMap,
      onOpenVersion: (n) => {
        const url = new URL(location.href);
        url.searchParams.set('v', String(n));
        url.searchParams.delete('branch');
        location.href = url.toString();
      },
    });
    // Пока фокус в iframe прототипа, Esc до этого документа не доходит.
    mapOverlay.focus();
  }
  btnMap.addEventListener('click', openMap);

  // ── старт ────────────────────────────────────────────────

  // Хэш вьюера — ссылка на экран; сервер его не видит, поэтому адрес iframe собирается здесь.
  // src ставится один раз: в шаблоне его нет. Второй переход того же iframe на адрес с хэшем
  // спорил с навигацией самого прототипа и иногда перезагружал его в пустой документ.
  if (/^#\/[a-z0-9][a-z0-9_-]{0,63}$/.test(location.hash)) linkedScreen = location.hash.slice(2);
  if (btnDevice) {
    const choice = readChoice();
    deviceChoice = choice.mode;
    phoneChoice = choice.phone;
  }
  layoutDevice();
  frame.src = body.dataset.iframeSrc + (linkedScreen ? '#/' + linkedScreen : '');

  btnComment.disabled = true;
  btnComment.title = 'Ожидание прототипа…';
  tbTitle.textContent = cfg.title;
  // Слой здоровается раньше, чем загрузится этот файл: без ping первый pins:hello теряется.
  frame.addEventListener('load', () => postToFrame({ type: 'pins:ping' }));
  postToFrame({ type: 'pins:ping' });
  loadTree().then(loadComments).then(sendPins);
})();
