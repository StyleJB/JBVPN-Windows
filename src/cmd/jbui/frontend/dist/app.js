/* JB VPN — слой интерфейса к Go-бэкенду (Wails v2).
   Всё в IIFE: глобальные имена не должны перекрывать биндинги Wails (window.go). */
(function () {
'use strict';
/* Всё состояние живёт в Go; здесь только отрисовка и вызовы. */

const $ = (s, r) => (r || document).querySelector(s);
const $$ = (s, r) => Array.from((r || document).querySelectorAll(s));
const esc = s => String(s == null ? '' : s).replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));

const App = () => (window.go && window.go.main && window.go.main.App) || null;

/* Всплывающее сообщение поверх всех экранов (обновления, ошибки действий).
   Раньше результат уходил в notice() — а тот вставляет полосу в #v-connect,
   поэтому ответ «Проверить обновления» с экрана «Настройки» просто не был виден. */
function toast(text) {
  if (!text) return;
  let host = document.getElementById('toasts');
  if (!host) {
    host = document.createElement('div');
    host.id = 'toasts';
    document.body.appendChild(host);
  }
  const el = document.createElement('div');
  el.className = 'toast';
  el.textContent = text;
  el.onclick = () => el.remove();
  host.appendChild(el);
  setTimeout(() => { el.classList.add('out'); setTimeout(() => el.remove(), 250); }, 8000);
  while (host.children.length > 3) host.firstChild.remove();
}

/* Полоса-объяснение над главным экраном: почему не подключается, нужен ли вход. */
function notice(text) {
  // Уведомления больше не вставляются в поток экрана: раньше полоса над
  // героем сдвигала кнопку «Подключиться» и по ней было легко промахнуться.
  if (text) toast(text);
}

let state = { connected: false };
let nodes = [];
let apps = [];
let settings = {};
let lastSessionKey = 0;
let lastErrorShown = '';
let lastDevicesConnected = null;

/* ---------- окно ---------- */
const winBtns = $$('.win-btns .wb');
if (winBtns[0]) winBtns[0].onclick = () => App() && App().WinMin();
if (winBtns[1]) winBtns[1].onclick = () => App() && App().WinMax();
if (winBtns[2]) winBtns[2].onclick = () => App() && App().WinClose();

/* ---------- навигация ---------- */
const titles = { connect: 'Подключение', nodes: 'Узлы', devices: 'Устройства', apps: 'Приложения', test: 'Тест соединения', diag: 'Диагностика', settings: 'Настройки' };
// English пока скрыт до полного перевода: половинчатый язык хуже, чем один.
const I18N_ENABLED = false;
function showView(view) {
  $$('.nav a').forEach(a => a.classList.toggle('on', a.dataset.view === view));
  $$('.view').forEach(v => v.classList.toggle('on', v.id === 'v-' + view));
  $('#title').textContent = titles[view] || '';
  $('#statusPill').style.display = view === 'connect' ? 'flex' : 'none';
  if (view === 'apps' && !apps.length) loadApps();
  if (view === 'devices') loadDevices();
}
$$('.nav a').forEach(a => (a.onclick = e => { e.preventDefault(); showView(a.dataset.view); }));

/* ---------- главный экран ---------- */
function renderState(st) {
  state = st || {};
  const on = !!state.connected;
  const disconnecting = !!state.disconnecting;
  document.body.classList.toggle('on', on);
  document.body.classList.toggle('connecting', !!state.connecting);
  document.body.classList.toggle('disconnecting', disconnecting);
  document.body.classList.toggle('err', !!state.lastError && !on && !state.connecting && !disconnecting);

  const btn = $('#toggle');
  btn.disabled = !!state.connecting || disconnecting;
  btn.textContent = disconnecting ? 'Отключаемся…'
    : state.connecting ? 'Подключение…' : on ? 'Отключить' : 'Подключиться';

  $('.pill-txt').textContent = disconnecting ? 'Отключаемся'
    : state.lastError && !on ? 'Ошибка'
      : state.connecting ? 'Подключаемся' : on ? 'Защищено' : 'Не защищено';

  const hs = $('#heroState');
  if (hs) hs.textContent = disconnecting ? 'Отключаемся…'
    : state.lastError && !on ? 'Ошибка подключения'
      : state.connecting ? 'Подключаемся…' : on ? 'Защищено' : 'Не защищено';
  const hsub = $('#heroSub');
  if (hsub) hsub.textContent = disconnecting
    ? 'Останавливаем туннель и отпускаем сессию устройства'
    : state.lastError && !on ? String(state.lastError).slice(0, 110)
      : state.connecting ? ('Устанавливаем туннель' + (state.nodeName ? ' к ' + state.nodeName : ''))
        : on ? (state.nodeName ? state.nodeName + (state.country ? ' · ' + state.country : '') : 'VPN активен')
          : (state.nodeName ? 'Выбран ' + state.nodeName + '. Нажмите «Подключиться».'
            : 'Включите VPN — IP и трафик будут скрыты');

  const name = state.nodeName || '';
  const flag = state.flag || '🌐';
  const place = name ? (name + (state.country ? ', ' + state.country : '')) : 'Узел не выбран';
  $('.place .flag').textContent = flag;
  $('.place-txt').textContent = place;
  $('.meta .metro').textContent = state.ping ? state.ping + ' мс' : '—';
  $('.meta span:last-child').textContent = state.protocol || (name ? '—' : 'Выберите сервер');

  // Трафик: при выключенном соединении — честные нули, счёт идёт от старта сессии.
  // Раньше эти id жили только в тегах под кнопкой, а карточка «Трафик сессии»
  // оставалась статичной разметкой (1.84 ГБ / 246 МБ / 12:41) — отсюда «окно
  // не поднялось». Теперь те же значения идут и в карточку (#tr-*), а таймер
  // «В сети» тикает локально раз в секунду, не дожидаясь событий ядра.
  const upTxt = fmtBytes(on ? state.upload : 0);
  const downTxt = fmtBytes(on ? state.download : 0);
  const timeTxt = on && state.sessionStart ? timeSince(state.sessionStart) : '—';
  $('#t-up').textContent = upTxt;
  $('#t-down').textContent = downTxt;
  $('#t-time').textContent = timeTxt;
  const trUp = document.getElementById('tr-up');
  if (trUp) trUp.textContent = upTxt;
  const trDown = document.getElementById('tr-down');
  if (trDown) trDown.textContent = downTxt;
  const trTime = document.getElementById('tr-time');
  if (trTime) trTime.textContent = timeTxt;

  const heroPing = document.getElementById('heroPing');
  if (heroPing) heroPing.textContent = state.ping ? String(state.ping) : '—';
  const heroProto = document.getElementById('heroProto');
  if (heroProto) heroProto.textContent = state.protocol || '—';
  const heroSession = document.getElementById('heroSession');
  if (heroSession) heroSession.textContent = timeTxt;

  // Скорости: при выключенном — 0.0, иначе реальные значения от ядра.
  // При смене сессии/отключении историю чистим, иначе «пик» прошлой сессии
  // остаётся на экране при нулевом трафике.
  const sessionKey = on ? (state.sessionStart || 1) : 0;
  if (sessionKey !== lastSessionKey) {
    lastSessionKey = sessionKey;
    speedHist.length = 0;
  }
  const downBps = on ? (state.downSpeed || 0) : 0;
  const upBps = on ? (state.upSpeed || 0) : 0;
  const downMb = (downBps * 8 / 1e6);
  const upMb = (upBps * 8 / 1e6);
  const spd = $('#spd'); if (spd) spd.textContent = downMb.toFixed(1);
  const spdUp = $('#spd-up'); if (spdUp) spdUp.textContent = upMb.toFixed(1);
  if (on) {
    speedHist.push(downMb);
    if (speedHist.length > 60) speedHist.shift();
    const peak = speedHist.length ? Math.max(...speedHist) : 0;
    const avg = speedHist.length ? speedHist.reduce((a, b) => a + b, 0) / speedHist.length : 0;
    const spdPeak = $('#spdPeak'); if (spdPeak) spdPeak.textContent = peak.toFixed(1) + ' Мбит/с';
    const spdAvg = $('#spdAvg'); if (spdAvg) spdAvg.textContent = avg.toFixed(1) + ' Мбит/с';
  } else {
    const spdPeak = $('#spdPeak'); if (spdPeak) spdPeak.textContent = '—';
    const spdAvg = $('#spdAvg'); if (spdAvg) spdAvg.textContent = '—';
  }
  drawGraph(speedHist, on);

  const modeName = { tun: 'TUN', proxy: 'Прокси', mixed: 'Mixed' }[state.mode] || '';
  $('#modes-hint').textContent = on && modeName
    ? 'Режим: ' + modeName + '. Чтобы сменить — отключитесь.'
    : 'TUN — весь трафик, Прокси — только браузеры, Mixed — и то и другое.';
  $$('#modes button').forEach(b => { b.disabled = on || !!state.connecting || disconnecting; });

  // подпись аккаунта
  const who = $('.side-foot .who');
  if (who) {
    $('b', who).textContent = state.email || 'Нет входа';
    $('span', who).textContent = state.hasSession
      ? (state.plan || '—') + (state.expires ? ' · до ' + state.expires : '')
      : 'Войдите в кабинете jbvpn.ru';
    $('.side-foot .avatar').textContent = initials(state.email);
  }

  const authBtn = document.getElementById('auth-open');
  if (authBtn) {
    authBtn.textContent = state.hasSession ? 'Аккаунт' : (state.hasKey ? 'Ключ активен' : 'Войти / ключ');
    authBtn.classList.toggle('on', !state.hasSession && !state.hasKey);
  }
  // Статус лицензии. Раньше здесь была вписанная руками дата «До 12.12.2026»,
  // которая не имела отношения к аккаунту пользователя: она показывала
  // подписку даже без входа. Теперь — только данные сессии с сервера.
  const licVal = document.getElementById('lic-val');
  const licTxt = document.getElementById('lic-txt');
  const licDot = document.getElementById('lic-dot');
  if (licVal && licTxt) {
    if (state.hasSession) {
      licTxt.textContent = state.expires ? 'До ' + state.expires : (state.plan || 'Активна');
      licVal.style.color = '#9EF0C8';
      licVal.style.borderColor = 'rgba(61,220,151,.28)';
      licVal.style.background = 'rgba(61,220,151,.09)';
      if (licDot) licDot.style.display = '';
    } else if (state.hasKey) {
      licTxt.textContent = 'Ключ доступа';
      licVal.style.color = '#A9BCFF';
      licVal.style.borderColor = 'rgba(120,150,255,.28)';
      licVal.style.background = 'rgba(120,150,255,.09)';
      if (licDot) licDot.style.display = 'none';
    } else {
      licTxt.textContent = 'Нет подписки';
      licVal.style.color = '#FF9B9B';
      licVal.style.borderColor = 'rgba(255,107,107,.25)';
      licVal.style.background = 'rgba(255,107,107,.08)';
      if (licDot) licDot.style.display = 'none';
    }
  }

  const clrKey = document.getElementById('a-clearkey');
  if (clrKey) clrKey.style.display = state.hasKey ? '' : 'none';

  if (state.lastError) {
    $('.pill-txt').textContent = 'Ошибка';
    // Не спамим одним и тем же тостом на каждом событии состояния.
    if (state.lastError !== lastErrorShown) {
      lastErrorShown = state.lastError;
      toast(state.lastError);
    }
  } else {
    lastErrorShown = '';
  }
  syncNodeMarks();
  // Экран «Устройства» должен сам обновиться, когда туннель поднялся/упал:
  // иначе там висит «Не подключено» до ручного нажатия «Обновить».
  if (lastDevicesConnected === null) {
    lastDevicesConnected = on;
  } else if (lastDevicesConnected !== on) {
    lastDevicesConnected = on;
    const dv = document.getElementById('v-devices');
    if (dv && dv.classList.contains('on')) setTimeout(loadDevices, 250);
  }
  // Счётчик выбранных приложений держим в актуальном виде на любом событии
  // состояния, а не только после перерисовки экрана «Приложения».
  updateAppsNote();
}

function initials(email) {
  if (!email) return 'JB';
  return email.slice(0, 2).toUpperCase();
}

function fmtBytes(n) {
  if (!n) return '0 МБ';
  const u = ['Б', 'КБ', 'МБ', 'ГБ', 'ТБ'];
  let i = 0, v = n;
  while (v >= 1024 && i < u.length - 1) { v /= 1024; i++; }
  return v.toFixed(v < 10 && i > 0 ? 2 : 0) + ' ' + u[i];
}

function timeSince(ts) {
  const s = Math.max(0, Math.floor(Date.now() / 1000 - ts));
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60);
  return (h ? h + ':' : '') + String(m).padStart(2, '0') + ':' + String(s % 60).padStart(2, '0');
}

$('#toggle').onclick = async () => {
  const a = App();
  if (!a) { notice('Нет связи с ядром программы — переустановите JB VPN.'); return; }
  try {
    // Явное намерение по подписи кнопки: если на экране «Отключить», гасим
    // туннель, даже если сторож уже успел перевести состояние в «подключаюсь».
    if (state.connected) await a.Disconnect();
    else await a.Toggle();
  }
  catch (e) { notice(String(e && e.message ? e.message : e)); }
  try { renderState(await a.GetState()); } catch (e) { notice(String(e)); }
  // Без входа и без ключа подключаться не к чему: сразу открываем окно входа,
  // а не оставляем пользователя с текстом ошибки.
  if (state.lastError && /ключ|вход|кабинет/i.test(state.lastError)) openAuth('login');
};

const orbWrap = document.getElementById('orbWrap');
if (orbWrap) {
  orbWrap.onclick = () => { const b = document.getElementById('toggle'); if (b && !b.disabled) b.click(); };
  orbWrap.onkeydown = e => {
    if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); orbWrap.click(); }
  };
}

/* ---------- узлы ---------- */
function bars(ping) {
  const lvl = !ping ? 0 : ping < 60 ? 8 : ping < 110 ? 6 : ping < 180 ? 4 : 2;
  let h = '';
  const hs = [5, 8, 6, 9, 7, 10, 4, 3];
  for (let i = 0; i < 8; i++) {
    const on = i < lvl;
    h += '<i class="' + (on ? 'f1' : '') + '" style="height:' + hs[i] + 'px"></i>';
  }
  return '<div class="bars">' + h + '</div>';
}

function meter(ping, load) {
  const p = Math.min(100, Math.max(8, Math.round((ping || 60) * 0.7 + Math.min(load || 0, 200) * 0.15)));
  const cls = p > 70 ? 'high' : p > 45 ? 'mid' : '';
  return '<div class="meter"><i class="' + cls + '" style="width:' + p + '%"></i></div>';
}

function spark(seed) {
  let d = 'M0,16';
  for (let i = 1; i <= 8; i++) {
    const y = 9 + ((seed * (i + 3)) % 9);
    d += ' L' + (i * 13) + ',' + y;
  }
  return '<svg class="spark" viewBox="0 0 104 26" preserveAspectRatio="none"><path d="' + d +
    '" fill="none" stroke="#8FA5FF" stroke-width="1.4" opacity=".75"/></svg>';
}

const MAP_POS = { s1: [45, 34], s2: [61, 23], s3: [20, 50], s4: [53, 46] };

function nodeMapPos(n) {
  const id = String((n && n.id) || '').toLowerCase();
  if (MAP_POS[id]) return MAP_POS[id];
  const name = String((n && (n.country || n.name)) || '').toLowerCase();
  if (name.includes('фин') || name.includes('hels')) return [57, 24];
  if (name.includes('герм') || name.includes('frank')) return [50, 42];
  if (name.includes('сша') || name.includes('phoenix') || name.includes('финик')) return [18, 48];
  if (name.includes('нидер') || name.includes('amst')) return [47, 37];
  return [40 + (Math.abs(id.charCodeAt(0) || 3) % 22), 30 + (Math.abs(id.charCodeAt(1) || 5) % 18)];
}

function fastestNode() {
  return nodes.filter(n => n.online !== false)
    .slice()
    .sort((a, b) => (a.ping || 9999) - (b.ping || 9999))[0] || null;
}

async function pickNode(id) {
  const a = App();
  if (!a) return;
  if (id === '__auto') {
    state.nodeId = '__auto';
    syncNodeMarks();
    try { await a.SelectNode('__auto'); } catch (e) { console.warn(e); }
    try { renderState(await a.GetState()); } catch (e) { console.warn(e); }
    return;
  }
  state.nodeId = id;
  syncNodeMarks();
  try { await a.SelectNode(id); } catch (e) { console.warn(e); }
  try { renderState(await a.GetState()); } catch (e) { console.warn(e); }
}

function renderNodes(list) {
  nodes = list || [];
  const strip = $('#strip');
  const nlist = $('#nlist');
  const mini = $('#mini');
  if (!nodes.length) {
    strip.innerHTML = '<div class="empty">Узлов пока нет: нужен вход и активная подписка.</div>';
    nlist.innerHTML = '<div class="empty">Список пуст — проверьте вход и подписку.</div>';
    mini.innerHTML = '';
    renderMap();
    return;
  }

  const best = fastestNode();
  strip.innerHTML = (best ? `
    <div class="node auto" data-id="__auto" title="Быстрейшая локация + автоматическое переключение при сбое">
      <div class="top"><span class="flag">⚡</span><span class="nm">Авто</span><span class="pg">${best.ping ? best.ping + ' мс' : '—'}</span></div>
      <div class="cty">Быстрейшая локация · failover</div>
      <div class="autoline"><i></i><i></i><i></i></div>
      <span class="automark">УМНО</span>
    </div>` : '') + nodes.map(n => `
    <div class="node" data-id="${esc(n.id)}">
      <div class="top"><span class="flag">${esc(n.flag)}</span><span class="nm">${esc(n.name)}</span><span class="pg">${n.ping ? n.ping + ' мс' : '—'}</span></div>
      <div class="cty">${esc(n.country)}${n.port ? ' · ' + n.port : ''}</div>
      ${bars(n.ping)}
      <span class="selmark">ВЫБРАН</span>
    </div>`).join('');

  nlist.innerHTML = nodes.map(n => `
    <div class="nrow" data-id="${esc(n.id)}">
      <div class="ntile">${esc(n.flag)}</div>
      <div class="ninfo"><b>${esc(n.name)}</b><span>${esc(n.country)} · ${esc(n.protocol || 'VLESS')}${n.port ? ' · :' + n.port : ''}</span></div>
      ${spark((n.ping || 40) + n.name.length)}
      <div class="nstat"><div class="v">${n.ping ? n.ping + ' мс' : '—'}</div>${meter(n.ping, n.load)}</div>
      <div class="check"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3"><path d="M5 13l4 4 10-10"/></svg></div>
    </div>`).join('');

  mini.innerHTML = nodes.slice(0, 4).map(n => `
    <div class="node-mini" data-id="${esc(n.id)}"><span class="flag">${esc(n.flag)}</span>${esc(n.name)}<span class="ping">${n.ping || ''}</span></div>`).join('');

  $$('.node', strip).forEach(el => (el.onclick = () => pickNode(el.dataset.id)));
  $$('.nrow', nlist).forEach(el => (el.onclick = () => pickNode(el.dataset.id)));
  $$('.node-mini', mini).forEach(el => (el.onclick = () => pickNode(el.dataset.id)));

  renderMap();
  syncNodeMarks();
}

function renderMap() {
  const dots = document.getElementById('mapDots');
  const lines = document.getElementById('mapLines');
  const caption = document.getElementById('mapCaption');
  if (!dots || !lines) return;
  if (!nodes.length) {
    dots.innerHTML = '';
    lines.innerHTML = '';
    if (caption) caption.textContent = 'Нет узлов';
    return;
  }
  const autoPick = state.nodeId === '__auto' ? fastestNode() : null;
  const selectedId = autoPick ? autoPick.id
    : state.nodeId && nodes.some(n => n.id === state.nodeId) ? state.nodeId
      : (nodes[0] && nodes[0].id);
  const selected = nodes.find(n => n.id === selectedId) || nodes[0];
  const pos = nodeMapPos(selected);
  if (caption) caption.textContent = selected.name + (selected.country ? ' · ' + selected.country : '');
  lines.innerHTML = '<line x1="9" y1="52" x2="' + pos[0] + '" y2="' + pos[1] + '" class="selected"/>' +
    '<line x1="9" y1="52" x2="' + pos[0] + '" y2="' + pos[1] + '" style="stroke:rgba(110,139,255,.18);stroke-width:2.2;stroke-dasharray:none;filter:blur(2px)"/>';
  dots.innerHTML = nodes.map(n => {
    const p = nodeMapPos(n);
    return '<button class="mdot' + (n.id === selectedId ? ' sel' : '') + '" data-id="' + esc(n.id) +
      '" style="left:' + p[0] + '%;top:' + p[1] + '%" title="' + esc(n.name) + '">' +
      '<span class="mdot-flag">' + esc(n.flag) + '</span>' +
      '<span class="mdot-name">' + esc(n.name) + '</span>' +
      '<span class="mdot-ping">' + (n.ping ? n.ping + ' мс' : '—') + '</span></button>';
  }).join('');
  $$('.mdot', dots).forEach(el => (el.onclick = () => pickNode(el.dataset.id)));
}

function syncNodeMarks() {
  const id = state.nodeId || '';
  $$('.node, .nrow').forEach(el => {
    const on = el.dataset.id && el.dataset.id === id;
    el.classList.toggle('sel', !!on);
    const m = $('.selmark', el);
    if (m) m.style.display = on ? '' : 'none';
  });
  $$('.node-mini').forEach(el => el.classList.toggle('sel', el.dataset.id === id));
  $$('.mdot').forEach(el => el.classList.toggle('sel', el.dataset.id === id));
}

/* поиск по узлам / приложениям */
const searchNodes = $('#v-nodes .search input');
if (searchNodes) searchNodes.oninput = () => {
  const q = searchNodes.value.trim().toLowerCase();
  $$('#nlist .nrow').forEach(el => {
    el.style.display = !q || el.textContent.toLowerCase().includes(q) ? '' : 'none';
  });
};

const reping = $('#v-nodes .ghost');
if (reping) reping.onclick = async () => {
  const a = App();
  if (!a) { notice('Нет связи с ядром программы.'); return; }
  reping.disabled = true;
  try {
    await a.Refresh();
    renderNodes(await a.GetNodes());
    renderState(await a.GetState());
  } catch (e) { notice(String(e && e.message ? e.message : e)); }
  reping.disabled = false;
};

/* ---------- приложения ---------- */
const tileColors = ['#4285F4,#34A853', '#2AABEE,#229ED9', '#5865F2,#404EED', '#1B2838,#66C0F4', '#1DB954,#0F7A34', '#8A8F9C,#5A5F6B'];

async function loadApps() {
  const a = App();
  if (!a) return;
  try { apps = await a.GetApps(); } catch (e) { apps = []; }
  renderApps();
}

function renderApps() {
  const box = $('#alist');
  box.innerHTML = apps.map((it, i) => `
    <div class="arow" data-path="${esc(it.path)}">
      <div class="atile" style="background:linear-gradient(145deg,${tileColors[i % tileColors.length]})">${esc((it.name || '?')[0].toUpperCase())}</div>
      <div class="awho"><b>${esc(it.name)}</b><span>${esc(it.publisher || 'Без издателя')} · ${it.procs} ${plural(it.procs, 'процесс', 'процесса', 'процессов')}</span></div>
      <div class="sw${it.selected ? ' on' : ''}"></div>
    </div>`).join('');

  $$('.arow', box).forEach(row => {
    const sw = $('.sw', row);
    sw.onclick = async e => {
      e.stopPropagation();
      const on = !sw.classList.contains('on');
      sw.classList.toggle('on', on);
      const a = App();
      if (a) { try { await a.SetAppSelected(row.dataset.path, on); } catch (err) { console.warn(err); } }
      const it = apps.find(x => x.path === row.dataset.path);
      if (it) it.selected = on;
      updateAppsNote();
      scheduleSplitApply();
    };
  });
  updateAppsNote();
}

function plural(n, one, few, many) {
  const m10 = n % 10, m100 = n % 100;
  if (m10 === 1 && m100 !== 11) return one;
  if (m10 >= 2 && m10 <= 4 && (m100 < 10 || m100 >= 20)) return few;
  return many;
}

function updateAppsNote() {
  const n = apps.filter(a => a.selected).length;
  const note = document.getElementById('apps-note');
  if (note) {
    note.textContent = n
      ? 'Выбрано ' + n + ' ' + plural(n, 'приложение', 'приложения', 'приложений') + '.'
      : 'Ничего не выбрано.';
  }
  // Счётчик на главном экране. Раньше он был прошит единицей и не зависел
  // от списка — при нуле выбранных приложений всё равно показывал «1».
  const cnt = document.getElementById('apps-count');
  if (cnt) cnt.textContent = String(n);
}

const searchApps = $('#v-apps .search input');
if (searchApps) searchApps.oninput = () => {
  const q = searchApps.value.trim().toLowerCase();
  $$('#alist .arow').forEach(el => {
    el.style.display = !q || el.textContent.toLowerCase().includes(q) ? '' : 'none';
  });
};

/* ---------- устройства ---------- */
const KIND_TITLE = {
  app: 'Приложение', openvpn: 'OpenVPN', wireguard: 'WireGuard',
  ios: 'iPhone / iPad', android: 'Android', windows: 'Windows', macos: 'macOS',
  karing: 'Karing', happ: 'Happ'
};
let devInfo = null;

function devKind(k) {
  return KIND_TITLE[String(k || '').toLowerCase()] || 'Устройство';
}
function ago(ts) {
  if (!ts) return '';
  const s = Math.max(0, Math.floor(Date.now() / 1000 - ts));
  if (s < 60) return 'только что';
  if (s < 3600) return Math.floor(s / 60) + ' мин назад';
  if (s < 86400) return Math.floor(s / 3600) + ' ч назад';
  return Math.floor(s / 86400) + ' дн назад';
}
function devSvg() {
  return '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><rect x="3.5" y="5" width="12" height="9" rx="2"/><path d="M6.5 19h6M9.5 14v5"/><rect x="16.5" y="10" width="4.5" height="9" rx="1.6"/></svg>';
}
const NODE_CITY = { s1: 'Amsterdam', s2: 'Helsinki', s3: 'Phoenix', s4: 'Frankfurt', billing: 'Billing' };
const TUN_APP = { jbvpn: 'Android', 'jbvpn-win': 'Windows', 'jbvpn-android': 'Android', jbvpn_android: 'Android' };
function nodeLabel(v) {
  if (!v) return '';
  const n = nodes.find(x => x.id === v || x.host === v);
  if (n) return n.name + (n.country ? ' · ' + n.country : '');
  return NODE_CITY[v] || v;
}
function tunAppLabel(v) {
  return TUN_APP[String(v || '').toLowerCase()] || devKind(v);
}

function renderDevices(info) {
  devInfo = info || { devices: [] };
  const list = devInfo.devices || [];
  const host = document.getElementById('dlist');
  if (!host) return;

  const count = document.getElementById('dev-count');
  if (count) {
    count.textContent = devInfo.limit
      ? (devInfo.used || 0) + ' из ' + devInfo.limit + ' слотов'
      : list.length + ' устройств';
  }

  if (!list.length) {
    host.innerHTML = '<div class="dev-empty">В аккаунте пока нет устройств.<br>Подключитесь на этом компьютере — слот создастся автоматически.</div>';
    return;
  }

  host.innerHTML = list.map(d => {
    const tun = d.active_tunnel;
    const live = !!(tun && (tun.ttl == null || tun.ttl > 0));
    const cur = !!d.current;
    const bits = ['Слот ' + d.slot, devKind(d.kind)];
    if (d.main) bits.push('основное');
    if (live) {
      if (tun.node) bits.push(nodeLabel(tun.node));
      if (tun.app) bits.push(tunAppLabel(tun.app));
      bits.push(ago(tun.ts));
    } else if (d.last_issued_at) {
      bits.push('выдан ' + ago(d.last_issued_at));
    }
    const state = live
      ? '<div class="dev-state live"><i></i>В сети</div>'
      : '<div class="dev-state"><i></i>Не подключено</div>';
    const btn = live && !cur
      ? '<button class="dev-btn" data-code="' + esc(d.code || '') + '">Отключить</button>'
      : (cur ? '<span class="pillval" style="cursor:default">Это устройство</span>' : '');
    return '<div class="devcard' + (cur ? ' cur' : '') + '">' +
      '<div class="dev-icon">' + devSvg() + '</div>' +
      '<div class="dev-main"><div class="dev-name">' + esc(d.label || ('Устройство ' + d.slot)) +
        (cur ? '<span class="cur-badge">текущее</span>' : '') + '</div>' +
      '<div class="dev-meta">' + bits.map(b => esc(b)).join('<span class="sep"></span>') + '</div></div>' +
      '<div class="dev-right">' + state + btn + '</div></div>';
  }).join('');

  $$('#dlist .dev-btn').forEach(b => {
    b.onclick = async () => {
      const code = b.dataset.code;
      if (!code) return;
      if (!window.confirm('Завершить VPN-сессию этого устройства? Ему придётся подключиться заново.')) return;
      b.disabled = true;
      b.textContent = 'Отключаю…';
      try {
        await App().EvictDevice(code);
        await loadDevices();
      } catch (e) {
        toast('Не удалось отключить: ' + String(e && e.message ? e.message : e));
        b.disabled = false;
        b.textContent = 'Отключить';
      }
    };
  });
}

async function loadDevices() {
  const host = document.getElementById('dlist');
  const a = App();
  if (!a) return;
  if (!state || !state.hasSession) {
    if (host) host.innerHTML = '<div class="dev-empty">Войдите в аккаунт, чтобы увидеть слоты и активные сессии.</div>';
    const count = document.getElementById('dev-count');
    if (count) count.textContent = 'нужен вход';
    return;
  }
  if (host && !host.children.length) host.innerHTML = '<div class="dev-empty">Загружаю устройства…</div>';
  try {
    renderDevices(await a.GetDevices());
  } catch (e) {
    if (host) host.innerHTML = '<div class="dev-empty">Не удалось загрузить устройства: ' + esc(String(e && e.message ? e.message : e)) + '</div>';
  }
}

const devRefresh = document.getElementById('dev-refresh');
if (devRefresh) devRefresh.onclick = () => loadDevices();

/* ---------- тест соединения (порт экрана SpeedTest из Android) ---------- */
/* Показ IP только звёздочками — как IpMask в Android-клиенте: адрес нужен
   лишь для сверки выхода с узлом, а в скриншот он попадать не должен. */
function ipMask(v) {
  v = String(v == null ? '' : v).trim();
  if (!v || v === '—' || v === 'неизвестен') return '—';
  return '****';
}
function mbit(bps) {
  if (!bps || bps <= 0) return '—';
  return (bps * 8 / 1e6).toFixed(1);
}
function ctSet(id, val) {
  const el = document.getElementById(id);
  if (el) el.textContent = val;
}
function ctBadge(id, kind) {
  const el = document.getElementById(id);
  if (!el) return;
  el.classList.remove('good', 'bad');
  if (kind) el.classList.add(kind);
}

let ctState = null;

function renderConnTest(t) {
  if (!t || typeof t !== 'object') return;
  ctState = t;

  const running = !!t.running;
  const done = !!t.done;

  // Туннель
  let tun = 'Не проверялся';
  if (running && !t.tunnel) tun = 'Проверяю…';
  if (t.tunnel) tun = 'Трафик идёт через узел';
  if (done && !t.tunnel) tun = 'Трафик не идёт через узел';
  ctSet('ct-tunnel', tun);
  ctSet('ct-tunnel-sub', t.tunnelText || 'Идёт ли трафик через узел');
  ctBadge('ct-tunnel-badge', t.tunnel ? 'good' : (done ? 'bad' : ''));
  ctSet('ct-tunnel-badge', t.tunnel ? 'OK' : (done ? 'НЕТ' : '—'));

  ctSet('ct-ip', ipMask(t.exitIp));
  ctSet('ct-node-sub', t.nodeName || '—');
  ctSet('ct-check', t.checkMs ? t.checkMs + ' мс' : '—');

  // Пинг
  const okPing = !!t.pingOk;
  ctSet('ct-ping', okPing ? String(t.pingAvg) : '—');
  ctSet('ct-ping-min', okPing ? String(t.pingMin) : '—');
  ctSet('ct-ping-max', okPing ? String(t.pingMax) : '—');
  ctSet('ct-loss', t.sent ? t.lossPct + ' %' : '—');
  ctSet('ct-jitter', t.jitter ? t.jitter + ' мс' : '—');
  ctSet('ct-probes', t.sent ? t.received + ' / ' + t.sent : '—');

  // Скорость
  ctSet('ct-down', mbit(t.downBps));
  ctSet('ct-up', mbit(t.upBps));
  ctSet('ct-down-mb', t.downMb ? t.downMb.toFixed(1) + ' МБ' : '—');
  ctSet('ct-up-mb', t.upMb ? t.upMb.toFixed(1) + ' МБ' : '—');

  // Прогресс
  const bar = document.getElementById('ct-bar');
  if (bar) bar.style.width = Math.round(Math.max(0, Math.min(1, t.progress || 0)) * 100) + '%';
  ctSet('ct-phase', t.phase ? t.phase : (done ? 'Готово' : 'Готов к проверке'));

  const btn = document.getElementById('ct-run');
  const fast = document.getElementById('ct-run-fast');
  if (btn) {
    btn.disabled = running;
    btn.textContent = running ? 'Идёт тест…' : 'Начать тест';
  }
  if (fast) fast.disabled = running;

  if (t.error) toast(t.error);
}

async function runConnTest(withSpeed) {
  const a = App();
  if (!a) { toast('Нет связи с ядром программы.'); return; }
  try {
    await a.RunConnTest(!!withSpeed);
  } catch (e) {
    const msg = String(e && e.message ? e.message : e);
    toast(msg);
    ctSet('ct-phase', msg);
  }
}

const ctRunBtn = document.getElementById('ct-run');
if (ctRunBtn) ctRunBtn.onclick = () => runConnTest(true);
const ctFastBtn = document.getElementById('ct-run-fast');
if (ctFastBtn) ctFastBtn.onclick = () => runConnTest(false);

// Таймер «В сети» тикает сам: события от ядра приходят раз в секунду только
// пока идёт опрос статистики, а между ними цифра не должна замирать.
setInterval(() => {
  if (!state || !state.connected || !state.sessionStart) return;
  const el = document.getElementById('tr-time');
  if (el) el.textContent = timeSince(state.sessionStart);
}, 1000);

/* Применение раздельного туннеля.
   Правила по процессам попадают в конфиг ядра только при подключении, поэтому
   после смены режима или списка приложений туннель нужно перезапустить — иначе
   галочки меняются, а трафик идёт по-старому. Дебаунс: пока пользователь
   проставляет несколько галочек подряд, перезапуск делаем один раз. */
let splitApplyTimer = null;
function scheduleSplitApply() {
  if (splitApplyTimer) clearTimeout(splitApplyTimer);
  splitApplyTimer = setTimeout(async () => {
    splitApplyTimer = null;
    const a = App();
    if (!a) return;
    if (!state || !state.connected) {
      notice('Выбор сохранён — правила разделения применятся при подключении.');
      return;
    }
    notice('Перезапускаю туннель, чтобы применить разделение…');
    try {
      const restarted = await a.ReapplySplit();
      notice(restarted ? 'Туннель перезапущен: разделение применено.' : '');
    } catch (e) {
      notice('Не удалось применить разделение: ' + String(e && e.message ? e.message : e));
    }
  }, 1500);
}

/* режим раздельного туннеля */
$$('#v-apps .seg button').forEach((btn, i) => {
  btn.onclick = async () => {
    $$('#v-apps .seg button').forEach(x => x.classList.remove('on'));
    btn.classList.add('on');
    const mode = i === 0 ? 'only' : 'exclude';
    settings.splitMode = mode;
    const a = App();
    if (a) { try { await a.SetSplitMode(mode); } catch (e) { console.warn(e); } }
    scheduleSplitApply();
  };
});

/* ---------- настройки ---------- */
/* Только реально работающие переключатели; остальные экран не показывает. */
const WORKING_SETTINGS = { autostart: 1, autoconnect: 1, killswitch: 1, lanAccess: 1, bypassRu: 1, tray: 1, autoUpdate: 1, smartwifi: 1, schedule: 1 };

function renderSettings(map) {
  settings = map || {};
  // Привязка по data-key, а не по позиции карточки: новый блок Smart Connect
  // сдвигал ряды, и переключатели начинали менять чужие настройки.
  $$('#v-settings .sw[data-key]').forEach(sw => {
    const key = sw.dataset.key;
    if (!WORKING_SETTINGS[key]) {
      sw.style.display = 'none';
      return;
    }
    sw.classList.toggle('on', !!settings[key]);
    sw.onclick = async () => {
      const on = !sw.classList.contains('on');
      sw.classList.toggle('on', on);
      settings[key] = on;
      const a = App();
      if (a) { try { await a.SetSetting(key, on); } catch (e) { console.warn(e); } }
    };
  });

  const st = document.getElementById('set-schedule-start');
  const en = document.getElementById('set-schedule-end');
  if (st) st.value = settings.scheduleStart || '09:00';
  if (en) en.value = settings.scheduleEnd || '18:00';
  [[st, 'scheduleStart'], [en, 'scheduleEnd']].forEach(([el, key]) => {
    if (!el) return;
    el.onchange = async () => {
      const v = el.value || (key === 'scheduleStart' ? '09:00' : '18:00');
      settings[key] = v;
      const a = App();
      if (a) { try { await a.SetSetting(key, v); } catch (e) { toast('Не удалось сохранить время: ' + String(e && e.message ? e.message : e)); } }
    };
  });

  // «только выбранные» на главном экране отражает режим
  const segOn = (settings.splitMode || 'only') === 'only';
  $$('#v-apps .seg button').forEach((b, i) => b.classList.toggle('on', (i === 0) === segOn));
  const splitSw = $('#v-connect .col .card:nth-child(3) .sw');
  if (splitSw) {
    splitSw.classList.toggle('on', segOn);
    splitSw.onclick = async () => {
      const next = (settings.splitMode || 'only') === 'only' ? 'exclude' : 'only';
      settings.splitMode = next;
      const a = App();
      if (a) { try { await a.SetSplitMode(next); } catch (e) { console.warn(e); } }
      renderSettings(settings);
    };
  }
}

/* ---------- служебные действия ---------- */
function wireActions() {
  const a = App();
  if (!a) return;

  const ping = $('#ping-all');
  if (ping) {
    ping.onclick = async () => {
      ping.disabled = true;
      const label = ping.innerHTML;
      ping.textContent = 'Проверяю…';
      try {
        const list = await a.PingAll();
        renderNodes(list);
        renderState(await a.GetState());
        const alive = (list || []).filter(n => n.ping > 0).length;
        notice(alive
          ? 'Замер завершён: ответили ' + alive + ' из ' + list.length + ' узлов. Список отсортирован по задержке.'
          : 'Ни один узел не ответил — проверьте интернет и подписку.');
      } catch (e) {
        toast('Проверка пинга: ' + String(e && e.message ? e.message : e));
      } finally {
        ping.innerHTML = label;
        ping.disabled = false;
      }
    };
  }

  const upd = $('#chk-upd');
  if (upd) {
    upd.onclick = async () => {
      upd.textContent = 'Проверяю…';
      try {
        const info = await a.CheckUpdateInfo();
        toast(info && info.message ? info.message : 'Проверка обновлений завершена.');
        if (info && info.newer) {
          // Ничего не скачиваем и не запускаем молча: открываем страницу,
          // где пользователь сам нажмёт «Скачать».
          try { await a.OpenURL(info.url || 'https://jbvpn.ru/download.html'); } catch (_) {}
        }
      } catch (e) {
        toast('Проверка обновлений: ' + String(e && e.message ? e.message : e));
      } finally {
        upd.textContent = 'Проверить';
      }
    };
  }

  const logs = $('#open-logs');
  if (logs) {
    logs.onclick = async () => {
      try {
        await a.OpenLogs();
      } catch (e) {
        notice('Не удалось открыть папку: ' + String(e && e.message ? e.message : e));
      }
    };
  }

  /* ---------- диагностика подключения ---------- */
  const diagText = $('#diag-text');
  const diagRun = $('#diag-run');
  const diagSet = text => { if (diagText) { diagText.textContent = text || ''; } };
  if (diagRun) {
    diagRun.onclick = async () => {
      diagRun.textContent = 'Собираю…';
      try {
        diagSet(await a.Diagnostics());
      } catch (e) {
        diagSet('Не удалось собрать диагностику: ' + String(e && e.message ? e.message : e));
      } finally {
        diagRun.textContent = 'Собрать';
      }
    };
  }
  const diagSave = $('#diag-save');
  if (diagSave) {
    diagSave.onclick = async () => {
      try {
        const path = await a.SaveDiagnostics();
        toast('Файл сохранён: ' + path + ' (путь скопирован)');
      } catch (e) { toast('Не удалось сохранить: ' + String(e && e.message ? e.message : e)); }
    };
  }
  const diagCopy = $('#diag-copy');
  if (diagCopy) {
    diagCopy.onclick = async () => {
      try { await a.CopyDiagnostics(); toast('Диагностика скопирована в буфер.'); }
      catch (e) { toast('Не удалось скопировать: ' + String(e && e.message ? e.message : e)); }
    };
  }
  const diagSupport = $('#diag-support');
  if (diagSupport) {
    diagSupport.onclick = async () => {
      diagSupport.disabled = true;
      const old = diagSupport.textContent;
      diagSupport.textContent = 'Отправляю…';
      try {
        const msg = await a.SendDiagnostics();
        toast(msg);
      } catch (e) {
        toast(String(e && e.message ? e.message : e));
      } finally {
        diagSupport.disabled = false;
        diagSupport.textContent = old;
      }
    };
  }
  const diagEmail = $('#diag-email');
  if (diagEmail) {
    diagEmail.onclick = async () => {
      try { await a.OpenSupportEmail(); }
      catch (e) { toast('Не удалось открыть почту: ' + String(e && e.message ? e.message : e)); }
    };
  }
  const diagFolder = $('#diag-folder');
  if (diagFolder) {
    diagFolder.onclick = async () => {
      try { await a.OpenDiagnosticsFolder(); }
      catch (e) { toast('Не удалось открыть папку: ' + String(e && e.message ? e.message : e)); }
    };
  }

  const reset = $('#reset-set');
  if (reset) {
    reset.onclick = async () => {
      if (!window.confirm('Вернуть все настройки к состоянию после установки?')) return;
      try {
        renderSettings(await a.ResetSettings());
        applyLookFromSettings();
        toast('Настройки сброшены.');
      } catch (e) {
        notice('Сброс не удался: ' + String(e && e.message ? e.message : e));
      }
    };
  }
}


/* ---------- график скорости (реальные значения) ---------- */
const speedHist = [];
function drawGraph(hist, on) {
  const line = $('#line'), area = $('#area');
  if (!line || !area) return;
  const max = Math.max(5, ...hist, 1);
  const w = 224, h = 46;
  const pts = (hist.length ? hist : [0]).map((v, i, arr) => {
    const x = arr.length === 1 ? w : (i * w) / (arr.length - 1);
    const y = h - Math.min(1, v / max) * (h - 6) - 2;
    return [x, y];
  });
  // добиваем пустую историю до полной ширины, чтобы линия не «прыгала»
  while (pts.length < 2) pts.push([w, h - 2]);
  const d = 'M' + pts.map(p => p[0].toFixed(1) + ',' + p[1].toFixed(1)).join(' L');
  line.setAttribute('d', d);
  area.setAttribute('d', 'M0,' + (h + 6) + ' L' + pts.map(p => p[0].toFixed(1) + ',' + p[1].toFixed(1)).join(' L') +
    ' L' + w + ',' + (h + 6) + ' Z');
  line.style.opacity = on ? '.9' : '.25';
  const dot = document.getElementById('graphDot');
  if (dot) {
    const last = pts[pts.length - 1];
    dot.setAttribute('cx', last[0].toFixed(1));
    dot.setAttribute('cy', last[1].toFixed(1));
    dot.style.opacity = on ? '1' : '0';
  }
}

/* ---------- режимы работы ---------- */
function renderMode(modes) {
  const cur = (modes && modes.mode) || 'mixed';
  $$('#modes button').forEach(b => b.classList.toggle('on', b.dataset.mode === cur));
  const hint = $('#modes-hint');
  if (hint && modes && modes.active) {
    hint.textContent = 'Режим: ' + ({ tun: 'TUN', proxy: 'Прокси', mixed: 'Mixed' }[modes.active] || '') +
      '. Чтобы сменить — отключитесь.';
  }
}

$$('#modes button').forEach(btn => {
  btn.onclick = async () => {
    const a = App();
    if (!a) return;
    if (state.connected) { notice('Сначала отключитесь — режим меняется на выключенном соединении.'); return; }
    $$('#modes button').forEach(b => b.classList.toggle('on', b === btn));
    btn.disabled = true;
    try {
      await a.SetMode(btn.dataset.mode);
      settings.mode = btn.dataset.mode;
      renderMode(await a.GetMode());
      notice('');
    } catch (e) {
      const msg = String(e && e.message ? e.message : e);
      if (msg.indexOf('администратор') >= 0) {
        if (window.confirm('Режим ' + btn.dataset.mode.toUpperCase() +
          ' создаёт сетевой адаптер и требует прав администратора.\n\nПерезапустить программу с правами администратора?')) {
          try { await a.Elevate(); } catch (err) { notice(String(err && err.message ? err.message : err)); }
        } else {
          renderMode(await a.GetMode());
        }
      } else {
        notice(msg);
        renderMode(await a.GetMode());
      }
    } finally {
      btn.disabled = false;
    }
  };
});

/* ---------- тема и язык ---------- */
const LANGS = ['ru', 'en'];
const I18N = [
  ['.nav a[data-view="connect"]', 'Подключение', 'Connect'],
  ['.nav a[data-view="nodes"]', 'Узлы', 'Locations'],
  ['.nav a[data-view="apps"]', 'Приложения', 'Apps'],
  ['.nav a[data-view="settings"]', 'Настройки', 'Settings'],
  ['#toggle', null, null], // подпись зависит от состояния — обновляется в renderState
  ['#v-connect .col .card:nth-child(1) h3', 'Скорость', 'Speed'],
  ['#v-connect .col .card:nth-child(2) h3', 'Трафик сессии', 'Session traffic'],
  ['#v-connect .col .card:nth-child(3) h3', 'Раздельный туннель', 'Split tunnel'],
  ['#v-nodes .ghost', 'Проверить пинг', 'Measure ping'],
  ['#v-apps .seg button:nth-child(1)', 'Только выбранные', 'Only selected'],
  ['#v-apps .seg button:nth-child(2)', 'Все, кроме выбранных', 'All except selected'],
  ['.side-label', 'Быстрый выбор', 'Quick pick'],
  ['#v-settings .card:nth-child(1) h3', 'Подключение', 'Connection'],
  ['#v-settings .card:nth-child(2) h3', 'Сеть', 'Network'],
  ['#v-settings .card:nth-child(3) h3', 'Интерфейс', 'Interface'],
  ['#v-settings .card:nth-child(4) h3', 'О программе', 'About'],
];

function applyTheme(theme) {
  const light = theme === 'light';
  document.body.classList.toggle('light', light);
  const sub = $('#set-theme-sub');
  if (sub) sub.textContent = light ? 'Светлая' : 'Тёмная';
  const btn = $('#set-theme');
  if (btn) btn.firstChild.textContent = light ? 'Тёмная' : 'Светлая';
}

function applyLang(lang) {
  const en = lang === 'en';
  document.documentElement.lang = en ? 'en' : 'ru';
  I18N.forEach(([sel, ru, e]) => {
    if (!ru) return;
    const el = document.querySelector(sel);
    if (!el) return;
    // у кнопок с иконкой меняем только текстовый узел в конце
    const txt = en ? e : ru;
    if (el.children.length && el.tagName !== 'BUTTON') return;
    if (el.tagName === 'BUTTON' && el.querySelector('svg')) {
      const last = Array.from(el.childNodes).filter(n => n.nodeType === 3).pop();
      if (last) last.textContent = txt; else el.appendChild(document.createTextNode(txt));
    } else {
      el.textContent = txt;
    }
  });
  const sub = $('#set-lang-sub');
  if (sub) sub.textContent = en ? 'English' : 'Русский · English скоро';
  const btn = $('#set-lang');
  if (btn) btn.firstChild.textContent = 'Русский';
  titles.connect = en ? 'Connection' : 'Подключение';
  titles.nodes = en ? 'Locations' : 'Узлы';
  titles.apps = en ? 'Apps' : 'Приложения';
  titles.settings = en ? 'Settings' : 'Настройки';
  const cur = $('.nav a.on');
  $('#title').textContent = titles[cur ? cur.dataset.view : 'connect'] || '';
  renderState(state);
}

function wireLook() {
  const a = App();
  if (!a) return;
  const themeBtn = $('#set-theme');
  if (themeBtn) themeBtn.onclick = async () => {
    const next = (settings.theme === 'light') ? 'dark' : 'light';
    settings.theme = next;
    applyTheme(next);
    try { await a.SetSetting('theme', next); } catch (e) { console.warn(e); }
  };
  const langBtn = $('#set-lang');
  if (langBtn) langBtn.onclick = () => toast('Английский язык пока недоступен — готовится полный перевод.');

  // Выборы вместо «клик — следующее значение»: видно все варианты, нельзя
  // случайно сменить DNS/MTU одним нажатием.
  const bindSelect = (id, key, after) => {
    const el = document.getElementById(id);
    if (!el) return;
    el.onchange = async () => {
      const value = el.value;
      settings[key] = (key === 'mtu') ? Number(value) : value;
      if (after) after(value);
      try {
        await a.SetSetting(key, settings[key]);
        toast('Сохранено. Применится при следующем подключении.');
      } catch (e) { toast('Не удалось сохранить: ' + String(e && e.message ? e.message : e)); }
    };
  };
  bindSelect('set-dns', 'dns');
  bindSelect('set-mtu', 'mtu');
  bindSelect('set-stack', 'stack', v => {
    const sub = $('#set-stack-sub');
    if (sub) sub.textContent = v === 'gvisor' ? 'Gvisor (стабильнее)' : 'Системный';
  });
  bindSelect('set-proto', 'proto', v => {
    const sub = $('#set-proto-sub');
    if (sub) sub.textContent = ({ vless: 'Reality · VLESS', ws: 'VLESS · WS' }[v] || 'Авто (как у узла)');
  });
}

function applyLookFromSettings() {
  applyTheme(settings.theme === 'light' ? 'light' : 'dark');
  applyLang('ru');
  const dnsSel = document.getElementById('set-dns');
  if (dnsSel && settings.dns) dnsSel.value = String(settings.dns);
  const mtuSel = document.getElementById('set-mtu');
  if (mtuSel && settings.mtu) mtuSel.value = String(settings.mtu);
  const stackSel = document.getElementById('set-stack');
  if (stackSel) stackSel.value = settings.stack === 'gvisor' ? 'gvisor' : 'system';
  const stackSub = $('#set-stack-sub');
  if (stackSub) stackSub.textContent = (settings.stack === 'gvisor') ? 'Gvisor (стабильнее)' : 'Системный';
  const protoSel = document.getElementById('set-proto');
  if (protoSel) protoSel.value = ['vless', 'ws'].includes(settings.proto) ? settings.proto : 'auto';
  const protoSub = $('#set-proto-sub');
  if (protoSub) protoSub.textContent = ({ vless: 'Reality · VLESS', ws: 'VLESS · WS' }[settings.proto] || 'Авто (как у узла)');
  renderMode({ mode: settings.mode || 'mixed', active: state.mode });
}

/* порог «нужны права» в Connect: предлагаем UAC, а не просто ошибку */
const rawToggle = $('#toggle').onclick;
$('#toggle').onclick = async () => {
  try { await rawToggle(); } catch (e) { notice(String(e && e.message ? e.message : e)); }
  if (state.lastError && state.lastError.indexOf('администратор') >= 0) {
    const a = App();
    if (a && window.confirm('Для режима TUN/Mixed нужны права администратора.\n\nПерезапустить программу с правами администратора?')) {
      try { await a.Elevate(); } catch (err) { notice(String(err && err.message ? err.message : err)); }
    }
  }
};


/* ---------- вход в аккаунт, регистрация, ключ доступа ---------- */
const AUTH_TITLES = {
  login:  ['Вход в аккаунт', 'Тот же аккаунт, что на jbvpn.ru и в Telegram-боте.'],
  reg:    ['Регистрация', 'Создайте аккаунт — подписка и узлы появятся сразу после кода из письма.'],
  key:    ['Ключ доступа', 'Вставьте ссылку vless:// из кабинета. Можно без аккаунта.'],
  verify: ['Подтверждение почты', 'Код отправлен на {mail}.'],
  reset:  ['Сброс пароля', 'Пришлём ссылку на почту — пароль задаётся в браузере.'],
};
let authMail = '';
let authBusy = false;

function aErr(msg) {
  const el = document.getElementById('a-err');
  if (!el) return;
  if (!msg) { el.classList.remove('on'); el.textContent = ''; return; }
  el.textContent = msg;
  el.classList.add('on');
}

function errText(e) {
  const s = String(e && e.message ? e.message : e || '');
  return s.replace(/^Error:\s*/, '');
}

function openAuth(tab) {
  const m = document.getElementById('auth');
  if (!m) return;
  setTab(tab || 'login');
  if (authMail) {
    const lm = document.getElementById('a-mail');
    if (lm && !lm.value) lm.value = authMail;
  }
  m.classList.add('on');
}

function closeAuth() {
  const m = document.getElementById('auth');
  if (m) m.classList.remove('on');
  // пароль не должен оставаться открытым к следующему входу
  ['a-pass', 'r-pass'].forEach(id => pwShow(id, false));
  aErr('');
}

/* Первый запуск: короткое знакомство вместо пустого экрана. Показываем один
   раз на установку; после входа или ручного закрытия больше не мешает. */
function onboarded() {
  try { return localStorage.getItem('jb_onboarded') === '1'; } catch (_) { return true; }
}
function markOnboarded() {
  try { localStorage.setItem('jb_onboarded', '1'); } catch (_) {}
}
function openOnboard() {
  const m = document.getElementById('onb');
  if (m) m.classList.add('on');
}
function closeOnboard() {
  const m = document.getElementById('onb');
  if (m) m.classList.remove('on');
}

// pwShow — переключить/выставить видимость пароля и вид «глаза».
function pwShow(id, show) {
  const inp = document.getElementById(id);
  const btn = document.querySelector('.pw-eye[data-target="' + id + '"]');
  if (!inp) return;
  inp.type = show ? 'text' : 'password';
  if (btn) {
    btn.classList.toggle('on', !!show);
    btn.setAttribute('aria-pressed', show ? 'true' : 'false');
    btn.title = show ? 'Скрыть пароль' : 'Показать пароль';
    btn.setAttribute('aria-label', btn.title);
  }
}

function setTab(tab) {
  $$('#a-tabs button').forEach(b => b.classList.toggle('on', b.dataset.tab === tab));
  $$('#auth .pane').forEach(p => p.classList.toggle('on', p.id === 'p-' + tab));
  const t = AUTH_TITLES[tab] || AUTH_TITLES.login;
  $('#a-title').textContent = t[0];
  $('#a-sub').textContent = t[1].replace('{mail}', authMail || 'почту');
  if (tab === 'verify') {
    const h = $('#v-hint');
    if (h) h.textContent = 'Код отправлен на ' + (authMail || 'почту') + '. Проверьте папку «Спам».';
  }
  if (tab === 'key') {
    const clr = $('#a-clearkey');
    if (clr) clr.style.display = state.hasKey ? '' : 'none';
  }
  const acc = $('#a-account');
  if (acc) {
    acc.style.display = state.hasSession ? 'flex' : 'none';
    const who = $('#a-who');
    if (who) who.textContent = state.email || 'выполнен вход';
  }
  aErr('');
}

// Общая обёртка: блокируем кнопку, показываем ошибку словами сервера.
async function authRun(btn, fn) {
  const a = App();
  if (!a) { aErr('Нет связи с ядром программы — переустановите JB VPN.'); return; }
  if (authBusy) return;
  authBusy = true;
  const old = btn.textContent;
  btn.disabled = true;
  btn.textContent = 'Подождите…';
  aErr('');
  try {
    await fn(a);
  } catch (e) {
    aErr(errText(e));
  } finally {
    authBusy = false;
    btn.disabled = false;
    btn.textContent = old;
  }
}

async function afterAuth(msg) {
  const a = App();
  markOnboarded();
  try {
    renderState(await a.GetState());
  } catch (e) { /* состояние обновится событием */ }
  try { renderNodes(await a.GetNodes()); } catch (e) { /* узлы не критичны */ }
  closeAuth();
  if (msg) notice(msg);
}

function wireAuth() {
  const onbStart = document.getElementById('onb-start');
  if (onbStart) onbStart.onclick = () => { markOnboarded(); closeOnboard(); openAuth('login'); };
  const onbKey = document.getElementById('onb-key');
  if (onbKey) onbKey.onclick = () => { markOnboarded(); closeOnboard(); openAuth('key'); };
  const onbSkip = document.getElementById('onb-skip');
  if (onbSkip) onbSkip.onclick = () => { markOnboarded(); closeOnboard(); notice('Можно войти позже — кнопка «Войти / ключ» слева внизу.'); };

  const open = $('#auth-open');
  if (open) open.onclick = () => openAuth(state.hasSession ? 'key' : 'login');
  const plan = $('#v-connect') ? $('.side-foot .plan') : null;
  if (plan) {
    plan.style.cursor = 'pointer';
    plan.title = 'Аккаунт: вход, выход, ключ';
    plan.onclick = () => openAuth(state.hasSession ? 'key' : 'login');
  }
  const cl = $('#a-close');
  if (cl) cl.onclick = closeAuth;
  const m = $('#auth');
  if (m) m.onclick = e => { if (e.target === m) closeAuth(); };

  $$('#a-tabs button').forEach(b => (b.onclick = () => setTab(b.dataset.tab)));

  // вход
  const login = () => {
    const mail = ($('#a-mail').value || '').trim();
    const pass = $('#a-pass').value || '';
    if (!mail || !pass) { aErr('Укажите почту и пароль.'); return; }
    authRun($('#b-login'), async a => {
      await a.Login(mail, pass);
      authMail = mail;
      await afterAuth('Вы вошли. Узлы загружены.');
    });
  };
  $('#b-login').onclick = login;
  ['a-mail', 'a-pass'].forEach(id => {
    const el = document.getElementById(id);
    if (el) el.onkeydown = e => { if (e.key === 'Enter') login(); };
  });

  // регистрация
  const reg = () => {
    const mail = ($('#r-mail').value || '').trim();
    const pass = $('#r-pass').value || '';
    if (!mail || !pass) { aErr('Укажите почту и пароль.'); return; }
    if (pass.length < 8) { aErr('Пароль короче 8 символов сервер не примет.'); return; }
    authRun($('#b-reg'), async a => {
      const res = await a.Register(mail, pass);
      authMail = mail;
      if (res && res.needVerify) {
        setTab('verify');
        const el = document.getElementById('v-code');
        if (el) el.focus();
      } else {
        await afterAuth('Аккаунт создан, вы вошли. Узлы загружены.');
      }
    });
  };
  $('#b-reg').onclick = reg;
  ['r-mail', 'r-pass'].forEach(id => {
    const el = document.getElementById(id);
    if (el) el.onkeydown = e => { if (e.key === 'Enter') reg(); };
  });


  // код подтверждения
  const verify = () => {
    const code = ($('#v-code').value || '').trim();
    if (!code) { aErr('Введите код из письма.'); return; }
    authRun($('#b-verify'), async a => {
      await a.VerifyEmail(authMail, code);
      await afterAuth('Почта подтверждена, вы вошли.');
    });
  };
  $('#b-verify').onclick = verify;
  const vc = document.getElementById('v-code');
  if (vc) vc.onkeydown = e => { if (e.key === 'Enter') verify(); };
  const resend = $('#a-resend');
  if (resend) resend.onclick = () => authRun($('#b-verify'), async a => {
    await a.ResendCode(authMail);
    aErr('');
    notice('Код отправлен повторно на ' + authMail + '.');
  });
  const back = $('#a-back');
  if (back) back.onclick = () => setTab('reg');

  // сброс пароля
  const forgot = $('#a-forgot');
  if (forgot) forgot.onclick = () => {
    const mail = ($('#a-mail').value || '').trim();
    if (mail) $('#s-mail').value = mail;
    $('#s-step2').style.display = 'none';
    setTab('reset');
  };
  const reset = () => {
    const mail = ($('#s-mail').value || '').trim();
    if (!mail) { aErr('Укажите почту.'); return; }
    authRun($('#b-reset'), async a => {
      await a.RequestReset(mail);
      authMail = mail;
      const done = $('#s-done');
      if (done) done.textContent = 'Письмо со ссылкой отправлено на ' + mail +
        '. Откройте ссылку из письма в браузере — там задаётся новый пароль. Письмо может попасть в «Спам».';
      $('#s-step2').style.display = 'flex';
      aErr('');
      notice('Ссылка для смены пароля отправлена на ' + mail + '.');
    });
  };
  $('#b-reset').onclick = reset;
  const reset2 = () => {
    const a = App();
    if (!a) { aErr('Нет связи с ядром программы.'); return; }
    a.OpenCabinet();
  };
  $('#b-reset2').onclick = reset2;
  const back2 = $('#a-back2');
  if (back2) back2.onclick = () => setTab('login');

  // ключ доступа
  const key = () => {
    const link = ($('#k-link').value || '').trim();
    if (!link) { aErr('Вставьте ссылку vless://…'); return; }
    if (link.indexOf('vless://') !== 0) { aErr('Ссылка должна начинаться с vless://'); return; }
    authRun($('#b-key'), async a => {
      await a.SetAccessKey(link);
      $('#k-link').value = '';
      await afterAuth('Ключ сохранён. Можно подключаться.');
    });
  };
  $('#b-key').onclick = key;
  const clr = $('#a-clearkey');
  if (clr) clr.onclick = () => authRun($('#b-key'), async a => {
    await a.ClearAccessKey();
    await afterAuth('Ключ удалён.');
  });

  // кабинет и выход
  ['a-cab', 'a-cab2'].forEach(id => {
    const el = document.getElementById(id);
    if (el) el.onclick = async () => {
      const a = App();
      if (a) { try { await a.OpenCabinet(); } catch (e) { aErr(errText(e)); } }
    };
  });
  const out = $('#a-logout');
  if (out) out.onclick = () => authRun(out, async a => {
    await a.Logout();
    await afterAuth('Вы вышли из аккаунта.');
  });

  document.addEventListener('keydown', e => {
    if (e.key === 'Escape') closeAuth();
  });
}

/* ---------- запуск ---------- */
(async function boot() {
  // Биндинги Wails вставляются в <head>, но на медленной машине успевают
  // появиться позже первого кадра — ждём до 6 секунд, иначе показываем
  // внятную ошибку вместо мёртвых кнопок.
  let a = App();
  for (let i = 0; !a && i < 60; i++) {
    await new Promise(r => setTimeout(r, 100));
    a = App();
  }
  if (!a) {
    notice('Оболочка не связалась с ядром программы (нет window.go). Переустановите JB VPN.');
    return;
  }
  try {
    // Версия и дата сборки берутся из ядра, а не из разметки: раньше в окне
    // «О программе» и в подписи слева оставались зашитые 1.11.5 / 1.11.3,
    // и после обновления выглядело, будто установилась старая версия.
    try {
      const v = await a.Version();
      const bd = (typeof a.BuildDate === 'function') ? await a.BuildDate() : '';
      const av = document.getElementById('app-ver'); if (av && v) av.textContent = v;
      const ov = document.getElementById('about-ver'); if (ov && v) ov.textContent = 'JB VPN ' + v;
      const ob = document.getElementById('about-build'); if (ob && bd) ob.textContent = 'Сборка от ' + bd + ' · x64';
    } catch (_) {}
    renderSettings(await a.GetSettings());
    wireActions();
    wireLook();
    renderMode(await a.GetMode());
    applyLookFromSettings();
    renderState(await a.GetState());
    renderNodes(await a.GetNodes());
    // Замеряем задержку сразу в фоне: до ручного клика все узлы показывали
    // одинаковые «300 мс», что вводило в заблуждение.
    setTimeout(async () => {
      try {
        const measured = await a.PingAll();
        if (measured && measured.length) {
          renderNodes(measured);
          renderState(await a.GetState());
        }
      } catch (_) { /* нет сети/подписки — останутся прочерки */ }
    }, 900);
    // Если токен уже был на диске, окно входа не должно висеть поверх
    // загруженного аккаунта (гонка старого boot с фоновым reload).
    const authModal = document.getElementById('auth');
    if (state.hasSession && authModal && authModal.classList.contains('on')) closeAuth();
    // Список приложений нужен не только своему экрану: от него зависит
    // счётчик «Приложений» на главном. Скан идёт в фоне, окно не ждёт.
    setTimeout(() => { loadApps(); }, 50);
    wireAuth();
    // Первый запуск без входа и без ключа: сначала короткое знакомство,
    // затем вход. Иначе кнопка «Подключить» упирается в непонятную ошибку.
    if (!state.hasSession && !state.hasKey) {
      setTimeout(() => { if (onboarded()) openAuth('login'); else openOnboard(); }, 350);
    }
    if (window.runtime && window.runtime.EventsOn) {
      window.runtime.EventsOn('state', renderState);
      window.runtime.EventsOn('nodes', renderNodes);
      window.runtime.EventsOn('conntest', renderConnTest);
      // Тихая проверка обновлений (настройка «Проверять обновления»): ядро
      // присылает сообщение, только если версия действительно новее.
      window.runtime.EventsOn('update', msg => { if (msg) toast(msg); });
    }
  } catch (e) {
    notice('Ошибка запуска: ' + String(e && e.message ? e.message : e));
  }
})();
})();

// «Глаз» на полях пароля. Привязываем сразу при загрузке, не полагаясь на
// wireAuth(): она вызывается только частью сценариев, и кнопка оставалась мёртвой.
(function () {
  function bindEyes() {
    document.querySelectorAll('.pw-eye').forEach(btn => {
      if (btn.dataset.bound === '1') return;
      btn.dataset.bound = '1';
      btn.addEventListener('mousedown', e => e.preventDefault());
      btn.addEventListener('click', e => {
        e.preventDefault();
        const id = btn.dataset.target;
        const inp = document.getElementById(id);
        if (!inp) return;
        const show = inp.type === 'password';
        inp.type = show ? 'text' : 'password';
        btn.classList.toggle('on', show);
        btn.setAttribute('aria-pressed', show ? 'true' : 'false');
        btn.title = show ? 'Скрыть пароль' : 'Показать пароль';
        btn.setAttribute('aria-label', btn.title);
        inp.focus();
        try { inp.setSelectionRange(inp.value.length, inp.value.length); } catch (_) {}
      });
    });
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', bindEyes);
  else bindEyes();
})();
