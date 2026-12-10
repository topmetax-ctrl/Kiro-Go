// Public pricing page. Renders the published price book from GET /api/pricing.
// Every price is computed by the server; this file only formats values and does
// display math (credits / turnCredits, sums for the calculator, bar widths).
(() => {
  'use strict';

  const SUPPORTED = ['vi', 'en', 'zh'];
  const LOCALES = { vi: 'vi-VN', en: 'en-US', zh: 'zh-CN' };
  const LANG_LABEL = { vi: 'lang.vi', en: 'lang.en', zh: 'lang.zh' };
  const ASSET_VERSION = '20261209b';
  const TIME_ZONE = 'Asia/Ho_Chi_Minh';
  const KINDS = [
    ['input', 'kind.input'],
    ['output', 'kind.output'],
    ['cacheRead', 'kind.cacheRead'],
    ['cacheWrite5m', 'kind.cacheWrite5m'],
    ['cacheWrite1h', 'kind.cacheWrite1h']
  ];
  const KIND_LABEL = Object.fromEntries(KINDS);
  const MAX_REQUESTS = 1000000;
  const PACKAGE_MODELS = 3;
  const DAYS = 30;

  const ICON_TURN = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="m5 8 4 4-4 4M12 16h7" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/></svg>';
  const ICON_CHEV = '<svg class="chev" viewBox="0 0 24 24" aria-hidden="true"><path d="m6 9 6 6 6-6" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/></svg>';
  const ICON_CLOCK = '<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="9" fill="none" stroke="currentColor" stroke-width="2"/><path d="M12 7v5l3 2" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"/></svg>';
  const ICON_ALERT = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 3 2 20h20L12 3z" fill="none" stroke="currentColor" stroke-width="2" stroke-linejoin="round"/><path d="M12 10v4M12 17v.5" stroke="currentColor" stroke-width="2" stroke-linecap="round"/></svg>';

  const $ = (id) => document.getElementById(id);
  const dict = {};
  const state = { lang: pickLang(), view: 'loading', book: null, calcModel: '', calcRequests: 100 };

  // ---------- Storage, i18n ----------

  function store(key, value) {
    try {
      if (value === undefined) return localStorage.getItem(key);
      localStorage.setItem(key, value);
    } catch (e) { /* private mode: keep defaults */ }
    return null;
  }

  // ?lang= wins, then the choice saved on any of the app's pages, then the
  // browser's preferred languages in order, then English.
  function pickLang() {
    const q = new URLSearchParams(location.search).get('lang');
    if (SUPPORTED.includes(q)) return q;
    const saved = store('kiro_lang');
    if (SUPPORTED.includes(saved)) return saved;
    const prefs = navigator.languages && navigator.languages.length ? navigator.languages : [navigator.language];
    for (const tag of prefs) {
      const l = String(tag || '').slice(0, 2).toLowerCase();
      if (SUPPORTED.includes(l)) return l;
    }
    return 'en';
  }

  function t(key, ...args) {
    let text = dict[key] != null ? String(dict[key]) : key;
    args.forEach((arg, i) => { text = text.split('{' + i + '}').join(String(arg)); });
    return text;
  }

  async function loadDict(lang) {
    for (const l of lang === 'en' ? ['en'] : [lang, 'en']) {
      try {
        const res = await fetch('/locales/pricing/' + l + '.json?v=' + ASSET_VERSION);
        if (!res.ok) continue;
        const data = await res.json();
        Object.keys(dict).forEach((k) => { delete dict[k]; });
        Object.assign(dict, data);
        return;
      } catch (e) { /* try the next language */ }
    }
  }

  function applyI18n() {
    document.querySelectorAll('[data-i18n]').forEach((el) => {
      if (dict[el.dataset.i18n] != null) el.textContent = dict[el.dataset.i18n];
    });
    document.querySelectorAll('[data-i18n-aria-label]').forEach((el) => {
      if (dict[el.dataset.i18nAriaLabel] != null) el.setAttribute('aria-label', dict[el.dataset.i18nAriaLabel]);
    });
    document.documentElement.lang = state.lang;
    document.title = t('meta.title') + ' · ' + t('brand.name');
    $('langSelect').innerHTML = SUPPORTED.map((l) =>
      '<option value="' + l + '"' + (l === state.lang ? ' selected' : '') + '>' + esc(t(LANG_LABEL[l])) + '</option>').join('');
    applyTheme();
  }

  // ---------- Theme (shared "kiro_theme" key: light | dark | system) ----------

  const darkQuery = window.matchMedia ? window.matchMedia('(prefers-color-scheme: dark)') : null;

  function isDark() {
    const pref = store('kiro_theme');
    if (pref === 'dark' || pref === 'light') return pref === 'dark';
    return !!(darkQuery && darkQuery.matches);
  }

  // The browser bar follows the page background. Both theme-color tags get the
  // chosen theme so a stored choice wins over the system scheme.
  const THEME_COLOR = { light: '#fafafa', dark: '#050505' };

  function applyTheme() {
    const dark = isDark();
    document.documentElement.classList.toggle('dark', dark);
    document.documentElement.classList.toggle('light', !dark);
    document.querySelectorAll('meta[name="theme-color"]').forEach((m) => { m.content = THEME_COLOR[dark ? 'dark' : 'light']; });
    const label = t(dark ? 'theme.toLight' : 'theme.toDark');
    $('themeBtn').setAttribute('aria-label', label);
    $('themeBtn').title = label;
  }

  // ---------- Formatting ----------

  function esc(s) {
    return String(s == null ? '' : s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  }

  function num(v) {
    const n = Number(v);
    return Number.isFinite(n) ? n : 0;
  }

  const locale = () => LOCALES[state.lang] || 'vi-VN';

  function fmtInt(n) {
    return new Intl.NumberFormat(locale(), { maximumFractionDigits: 0 }).format(num(n));
  }

  // fmtCompact writes large counts as K/M/B/T like the admin UI and the usage
  // portal: one decimal for K and M, two for B and T, trailing zeros dropped.
  const UNITS = ['K', 'M', 'B', 'T'];
  const UNIT_DIGITS = [1, 1, 2, 2];
  function fmtCompact(n) {
    n = num(n);
    let v = Math.abs(n);
    if (v < 1000) return fmtInt(n);
    v /= 1000;
    let i = 0;
    while (i < UNITS.length - 1 && Number(v.toFixed(UNIT_DIGITS[i])) >= 1000) { v /= 1000; i++; }
    return (n < 0 ? '-' : '') + String(Number(v.toFixed(UNIT_DIGITS[i]))) + UNITS[i];
  }

  // fmtMoney uses the currency's own decimals (VND has none). A positive amount
  // that would round to zero keeps two significant digits instead.
  function fmtMoney(v) {
    v = num(v);
    const currency = (state.book && state.book.currency) || 'VND';
    try {
      const nf = new Intl.NumberFormat(locale(), { style: 'currency', currency });
      const digits = nf.resolvedOptions().maximumFractionDigits;
      if (v > 0 && v < 0.5 * Math.pow(10, -digits)) {
        return new Intl.NumberFormat(locale(), { style: 'currency', currency, maximumSignificantDigits: 2 }).format(v);
      }
      return nf.format(v);
    } catch (e) {
      return fmtInt(v) + ' ' + currency;
    }
  }

  function fmtMultiplier(m) {
    return '×' + new Intl.NumberFormat(locale(), { maximumFractionDigits: 2 }).format(num(m));
  }

  function fmtPercent(ratio) {
    return new Intl.NumberFormat(locale(), { style: 'percent', maximumFractionDigits: 0 }).format(num(ratio));
  }

  function fmtDate(iso) {
    const d = new Date(iso);
    if (!iso || Number.isNaN(d.getTime())) return '';
    try {
      return new Intl.DateTimeFormat(locale(), { dateStyle: 'long', timeZone: TIME_ZONE }).format(d);
    } catch (e) {
      return d.toLocaleDateString(locale());
    }
  }

  function fmtList(items) {
    try { return new Intl.ListFormat(locale(), { type: 'conjunction' }).format(items); } catch (e) { return items.join(', '); }
  }

  const unitName = () => (state.book && state.book.unitName) || t('unit.fallback');
  const credits = (n) => t('amount.credits', fmtCompact(n), unitName());

  // ---------- Data ----------

  // normalize turns the untrusted JSON into a predictable shape. Strings stay
  // raw here and are escaped at render time.
  function normalize(raw) {
    const str = (v) => (v == null ? '' : String(v));
    const models = (Array.isArray(raw.models) ? raw.models : [])
      .filter((m) => m && typeof m === 'object' && m.visible !== false)
      .map((m) => ({
        id: str(m.model),
        name: str(m.displayName || m.model),
        family: str(m.family),
        badge: str(m.badge),
        description: str(m.description),
        multiplier: num(m.multiplier),
        credits: m.creditsPerMillion && typeof m.creditsPerMillion === 'object' ? m.creditsPerMillion : {},
        prices: m.pricePerMillion && typeof m.pricePerMillion === 'object' ? m.pricePerMillion : {},
        turnCredits: num(m.turnCredits),
        turnPrice: num(m.turnPrice)
      }));
    const packages = (Array.isArray(raw.packages) ? raw.packages : [])
      .filter((p) => p && typeof p === 'object' && num(p.credits) > 0)
      .map((p) => ({
        name: str(p.name),
        note: str(p.note),
        credits: num(p.credits),
        price: num(p.price),
        unitPrice: num(p.unitPrice),
        discount: num(p.discount),
        highlight: p.highlight === true
      }));
    return {
      version: raw.version,
      updatedAt: raw.updatedAt,
      currency: typeof raw.currency === 'string' && /^[A-Za-z]{3}$/.test(raw.currency) ? raw.currency.toUpperCase() : 'VND',
      unitName: str(raw.unitName),
      unitPrice: num(raw.unitPrice),
      typicalTurn: raw.typicalTurn && typeof raw.typicalTurn === 'object' ? raw.typicalTurn : {},
      models: groupByFamily(models),
      packages
    };
  }

  // groupByFamily keeps families in the order they first appear and models in
  // data order inside each family.
  function groupByFamily(models) {
    const groups = new Map();
    models.forEach((m) => {
      if (!groups.has(m.family)) groups.set(m.family, []);
      groups.get(m.family).push(m);
    });
    return Array.from(groups.values()).flat();
  }

  const shortName = (m) => m.family || m.name;
  const maxMultiplier = (models) => Math.max(0, ...models.map((m) => m.multiplier));
  // The reference model is the standard one (×1); otherwise the first listed.
  const referenceModel = (models) => models.find((m) => m.multiplier === 1) || models[0] || null;
  const turnModels = (models) => models.filter((m) => m.turnCredits > 0);
  const has = (obj, k) => obj[k] != null && obj[k] !== '' && Number.isFinite(Number(obj[k]));

  // ---------- Small render helpers ----------

  function barRow(label, ratio, value, cls) {
    const pct = ratio > 0 ? Math.max(ratio * 100, 1.5) : 0;
    return '<li class="bar-row' + (cls ? ' ' + cls : '') + '"><span class="bar-label">' + esc(label) + '</span>' +
      '<span class="bar" aria-hidden="true"><i style="width:' + pct.toFixed(2) + '%"></i></span>' +
      '<span class="bar-value">' + esc(value) + '</span></li>';
  }

  // ---------- Sections ----------

  function renderHero(b) {
    const ref = referenceModel(turnModels(b.models));
    const chips = [t('hero.unitChip', unitName())];
    if (b.unitPrice > 0) chips.push(t('hero.priceChip', unitName(), fmtMoney(b.unitPrice)));
    if (ref) chips.push(t('hero.turnChip', shortName(ref), fmtMoney(ref.turnPrice)));
    $('heroChips').innerHTML = chips.map((c) => '<li class="chip">' + esc(c) + '</li>').join('');
  }

  function renderHow(b) {
    // Step 1: what a typical request is made of. Cache dominates, which is why
    // step 3 matters.
    const tt = b.typicalTurn;
    const parts = [
      ['kind.cacheRead', num(tt.cacheRead), 'c-read'],
      ['kind.cacheWrite', num(tt.cacheWrite5m) + num(tt.cacheWrite1h), 'c-write'],
      ['kind.input', num(tt.input), 'c-in'],
      ['kind.output', num(tt.output), 'c-out']
    ].filter((p) => p[1] > 0);
    const total = parts.reduce((s, p) => s + p[1], 0);
    $('howTurn').innerHTML = total > 0
      ? '<p class="ex-label">' + esc(t('how.turnLabel', fmtCompact(total))) + '</p>' +
        '<div class="stack" aria-hidden="true">' + parts.map((p) => '<i class="' + p[2] + '" style="width:' + (p[1] / total * 100).toFixed(2) + '%"></i>').join('') + '</div>' +
        '<ul class="legend">' + parts.map((p) => '<li><i class="dot ' + p[2] + '"></i>' + esc(t(p[0])) + ' <b>' + esc(fmtCompact(p[1])) + '</b></li>').join('') + '</ul>'
      : '';

    // Step 2: the multiplier ladder, scaled to the most expensive model.
    const max = maxMultiplier(b.models);
    const ladder = b.models.filter((m) => m.multiplier > 0);
    $('howMult').innerHTML = ladder.length && max > 0
      ? '<p class="ex-label">' + esc(t('how.multLabel')) + '</p><ul class="bars">' +
        ladder.map((m) => barRow(shortName(m), m.multiplier / max, fmtMultiplier(m.multiplier))).join('') + '</ul>'
      : '';

    // Step 3: input against cache read for the standard model.
    const ref = referenceModel(b.models);
    const p = ref ? ref.prices : {};
    const top = ref ? Math.max(num(p.input), num(p.cacheRead)) : 0;
    $('howCache').innerHTML = ref && has(p, 'input') && has(p, 'cacheRead') && top > 0
      ? '<p class="ex-label">' + esc(t('how.cacheLabel', shortName(ref))) + '</p><ul class="bars">' +
        barRow(t('kind.input'), num(p.input) / top, fmtMoney(p.input), 'c-in') +
        barRow(t('kind.cacheRead'), num(p.cacheRead) / top, fmtMoney(p.cacheRead), 'c-read') + '</ul>'
      : '';
  }

  function modelCard(m, max) {
    const p = m.prices;
    const share = max > 0 && m.multiplier > 0 ? Math.max(m.multiplier / max * 100, 1.5) : 0;
    const price = (k) => '<div><dt>' + esc(t(KIND_LABEL[k])) + '</dt><dd>' + esc(has(p, k) ? fmtMoney(p[k]) : '—') + '</dd></div>';
    const rows = KINDS.filter(([k]) => has(p, k) || has(m.credits, k)).map(([k, label]) =>
      '<tr><th scope="row">' + esc(t(label)) + '</th>' +
      '<td>' + esc(has(p, k) ? fmtMoney(p[k]) : '—') + '</td>' +
      '<td' + (has(m.credits, k) ? ' title="' + esc(fmtInt(m.credits[k])) + '"' : '') + '>' +
        esc(has(m.credits, k) ? fmtCompact(m.credits[k]) : '—') + '</td></tr>').join('');
    return '<li class="card model-card">' +
      '<div class="mc-head"><span class="eyebrow">' + esc(m.family) + '</span>' +
        (m.badge ? '<span class="badge">' + esc(m.badge) + '</span>' : '') + '</div>' +
      '<h3 class="mc-name">' + esc(m.name) + '</h3>' +
      '<div class="mult"><span class="mult-label">' + esc(t('models.multiplier')) + '</span>' +
        '<b class="mult-chip">' + esc(fmtMultiplier(m.multiplier)) + '</b>' +
        '<span class="bar" aria-hidden="true"><i style="width:' + share.toFixed(2) + '%"></i></span></div>' +
      '<p class="mc-desc">' + esc(m.description) + '</p>' +
      '<div class="mc-prices"><p class="caption">' + esc(t('models.priceCaption')) + '</p>' +
        '<dl>' + price('input') + price('output') + '</dl></div>' +
      (m.turnCredits > 0
        ? '<p class="mc-turn" title="' + esc(credits(m.turnCredits)) + '">' + ICON_TURN + '<span>' + esc(t('models.turn', fmtMoney(m.turnPrice))) + '</span></p>'
        : '<p class="mc-turn"></p>') +
      (rows
        ? '<details class="mc-more"><summary><span>' + esc(t('models.details')) + '</span>' + ICON_CHEV + '</summary>' +
          '<table><caption>' + esc(t('models.tableCaption')) + '</caption><thead><tr>' +
          '<th scope="col">' + esc(t('models.col.kind')) + '</th><th scope="col">' + esc(t('models.col.price')) + '</th>' +
          '<th scope="col">' + esc(unitName()) + '</th></tr></thead><tbody>' + rows + '</tbody></table></details>'
        : '<div></div>') +
      '</li>';
  }

  function renderModels(b) {
    const max = maxMultiplier(b.models);
    $('modelGrid').innerHTML = b.models.map((m) => modelCard(m, max)).join('');
    $('modelGrid').hidden = b.models.length === 0;
    $('modelsEmpty').hidden = b.models.length > 0;
  }

  function packageCard(pk, models) {
    const turns = models.map((m) => '<li><span>' + esc(shortName(m)) + '</span><b>' +
      esc(t('packages.turns', fmtInt(Math.floor(pk.credits / m.turnCredits)))) + '</b></li>').join('');
    return '<li class="card package-card' + (pk.highlight ? ' is-highlight' : '') + '">' +
      '<div class="pk-head"><h3>' + esc(pk.name) + '</h3>' +
        (pk.highlight ? '<span class="pill-strong">' + esc(t('packages.recommended')) + '</span>' : '') + '</div>' +
      '<p class="pk-price">' + esc(fmtMoney(pk.price)) + '</p>' +
      '<p class="pk-credits" title="' + esc(fmtInt(pk.credits)) + '">' + esc(credits(pk.credits)) + '</p>' +
      '<p class="pk-unit">' + (pk.unitPrice > 0 ? '<span>' + esc(t('packages.unitPrice', fmtMoney(pk.unitPrice), unitName())) + '</span>' : '') +
        (pk.discount > 0.005 ? '<span class="save">' + esc(t('packages.save', fmtPercent(pk.discount))) + '</span>' : '') + '</p>' +
      (turns ? '<div class="pk-turns"><p class="caption">' + esc(t('packages.enough')) + '</p><ul>' + turns + '</ul></div>' : '') +
      (pk.note ? '<p class="pk-note">' + esc(pk.note) + '</p>' : '') +
      '</li>';
  }

  function renderPackages(b) {
    $('packages').hidden = b.packages.length === 0;
    // Show the strongest few models with a per-request figure: they are the
    // ones where "how many requests" matters most.
    const top = turnModels(b.models).sort((a, c) => c.multiplier - a.multiplier).slice(0, PACKAGE_MODELS);
    $('packageGrid').innerHTML = b.packages.map((pk) => packageCard(pk, top)).join('');
  }

  function turnSummary(tt) {
    const parts = [
      ['calc.turn.cacheRead', num(tt.cacheRead)],
      ['calc.turn.cacheWrite', num(tt.cacheWrite5m) + num(tt.cacheWrite1h)],
      ['calc.turn.input', num(tt.input)],
      ['calc.turn.output', num(tt.output)]
    ].filter((p) => p[1] > 0);
    return parts.length ? fmtList(parts.map((p) => t(p[0], fmtCompact(p[1])))) : '';
  }

  function renderCalc(b) {
    const models = turnModels(b.models);
    $('calc').hidden = models.length === 0;
    if (!models.length) return;
    if (!models.some((m) => m.id === state.calcModel)) state.calcModel = referenceModel(models).id;
    $('calcModel').innerHTML = models.map((m) =>
      '<option value="' + esc(m.id) + '"' + (m.id === state.calcModel ? ' selected' : '') + '>' + esc(m.name) + '</option>').join('');
    const summary = turnSummary(b.typicalTurn);
    const price = fmtMoney(b.unitPrice);
    $('calcNote').textContent = summary
      ? t('calc.note', summary, price, unitName())
      : t('calc.noteShort', price, unitName());
    updateCalc();
  }

  // packageFor names the smallest package that covers the month, or how many of
  // the largest one it takes.
  function packageFor(monthCredits, packages) {
    if (monthCredits <= 0 || !packages.length) return '';
    const sorted = packages.slice().sort((a, c) => a.credits - c.credits);
    const fit = sorted.find((p) => p.credits >= monthCredits);
    if (fit) return t('calc.fits', fit.name, fmtMoney(fit.price));
    const largest = sorted[sorted.length - 1];
    return t('calc.fitsMany', fmtInt(Math.ceil(monthCredits / largest.credits)), largest.name);
  }

  function updateCalc() {
    const b = state.book;
    const m = b && b.models.find((x) => x.id === state.calcModel && x.turnCredits > 0);
    if (!m) { $('calcOut').innerHTML = ''; return; }
    const n = state.calcRequests;
    const tile = (label, c, money) => '<div class="calc-tile"><p class="caption">' + esc(t(label)) + '</p>' +
      '<p class="calc-money">≈ ' + esc(fmtMoney(money)) + '</p>' +
      '<p class="calc-credits" title="' + esc(fmtInt(c)) + '">' + esc(credits(c)) + '</p></div>';
    const fit = packageFor(n * m.turnCredits * DAYS, b.packages);
    $('calcOut').innerHTML = '<div class="calc-tiles">' +
      tile('calc.perDay', n * m.turnCredits, n * m.turnPrice) +
      tile('calc.perMonth', n * m.turnCredits * DAYS, n * m.turnPrice * DAYS) + '</div>' +
      (fit ? '<p class="calc-fit">' + esc(fit) + '</p>' : '');
  }

  function renderFooter(b) {
    const date = fmtDate(b.updatedAt);
    $('footVersion').textContent = b.version != null && b.version !== ''
      ? t('footer.version', b.version, date || '—')
      : '';
  }

  function renderState() {
    const box = $('stateBox');
    const view = state.view;
    if (view !== 'unpublished' && view !== 'error') {
      box.hidden = true;
      box.innerHTML = '';
      return;
    }
    const unpublished = view === 'unpublished';
    box.setAttribute('role', unpublished ? 'status' : 'alert');
    box.className = 'state-card ' + (unpublished ? 'is-info' : 'is-error');
    const title = unpublished ? t('state.unpublished.title') : t('state.error.title');
    const body = unpublished ? t('state.unpublished.body') : t('state.error.body');
    box.innerHTML = '<span class="state-icon" aria-hidden="true">' + (unpublished ? ICON_CLOCK : ICON_ALERT) + '</span>' +
      '<h2>' + esc(title) + '</h2><p>' + esc(body) + '</p>' +
      (unpublished
        ? '<a class="btn" href="/usage">' + esc(t('nav.usage')) + '</a>'
        : '<button type="button" class="btn btn-primary" id="retryBtn">' + esc(t('state.retry')) + '</button>');
    box.hidden = false;
    const retry = $('retryBtn');
    if (retry) retry.addEventListener('click', loadBook);
  }

  function render() {
    const ready = state.view === 'ready';
    $('skeleton').hidden = state.view !== 'loading';
    $('loadingText').hidden = state.view !== 'loading';
    $('content').hidden = !ready;
    $('main').setAttribute('aria-busy', String(state.view === 'loading'));
    $('heroChips').hidden = !ready && state.view !== 'loading';
    $('footNote').hidden = !ready;
    renderState();
    if (!ready) {
      $('footVersion').textContent = '';
      return;
    }
    const b = state.book;
    renderHero(b);
    renderHow(b);
    renderModels(b);
    renderPackages(b);
    renderCalc(b);
    renderFooter(b);
  }

  // ---------- Loading ----------

  async function loadBook() {
    state.view = 'loading';
    render();
    let view = 'error';
    try {
      const res = await fetch('/api/pricing', { headers: { Accept: 'application/json' } });
      // Any 404 means there is nothing to show yet; the contract body is
      // {"error":"pricing_not_published"}.
      if (res.status === 404) {
        view = 'unpublished';
      } else if (res.ok) {
        const raw = await res.json();
        if (raw && typeof raw === 'object' && raw.published === false) {
          view = 'unpublished';
        } else if (raw && typeof raw === 'object') {
          state.book = normalize(raw);
          view = 'ready';
        }
      }
    } catch (e) { /* network or JSON error: show the retry state */ }
    state.view = view;
    render();
  }

  // ---------- Wiring ----------

  function wire() {
    $('langSelect').addEventListener('change', async (e) => {
      if (!SUPPORTED.includes(e.target.value)) return;
      state.lang = e.target.value;
      store('kiro_lang', state.lang);
      const url = new URL(location.href);
      if (url.searchParams.has('lang')) {
        url.searchParams.delete('lang');
        history.replaceState(null, '', url.pathname + url.search + url.hash);
      }
      await loadDict(state.lang);
      applyI18n();
      render();
    });
    $('themeBtn').addEventListener('click', () => {
      store('kiro_theme', isDark() ? 'light' : 'dark');
      applyTheme();
    });
    if (darkQuery && darkQuery.addEventListener) darkQuery.addEventListener('change', applyTheme);
    $('calcModel').addEventListener('change', (e) => {
      state.calcModel = e.target.value;
      updateCalc();
    });
    $('calcRequests').addEventListener('input', (e) => {
      const n = Math.floor(Number(e.target.value));
      state.calcRequests = Number.isFinite(n) ? Math.min(Math.max(n, 0), MAX_REQUESTS) : 0;
      updateCalc();
    });
  }

  async function boot() {
    applyTheme();
    wire();
    await loadDict(state.lang);
    applyI18n();
    $('calcRequests').value = String(state.calcRequests);
    await loadBook();
  }

  boot();
})();
