/*
 * Kiro-Go admin UI logic.
 */
(() => {
  'use strict';

  // State
  const baseUrl = location.origin;
  if (localStorage.getItem('kiro_remember') !== '1') {
    localStorage.removeItem('admin_password');
    localStorage.removeItem('admin_login_time');
  }
  let password = sessionStorage.getItem('admin_password') || localStorage.getItem('admin_password') || '';
  const supportedLangs = ['zh', 'en', 'vi'];
  // A language picked in the app is kept. Until then the page follows the
  // browser's preferred languages, in order, and falls back to English.
  function browserLang() {
    const prefs = navigator.languages && navigator.languages.length ? navigator.languages : [navigator.language];
    for (const tag of prefs) {
      const l = String(tag || '').slice(0, 2).toLowerCase();
      if (supportedLangs.includes(l)) return l;
    }
    return 'en';
  }
  let currentLang = localStorage.getItem('kiro_lang');
  if (!supportedLangs.includes(currentLang)) currentLang = browserLang();
  const dict = { en: null, zh: null, vi: null };
  let accountsData = [];
  const selectedAccounts = new Set();
  let filterKeyword = '';
  let filterStatus = 'all';
  let privacyModeEnabled = true;
  let promptRules = [];
  let builderIdSession = '';
  let builderIdPollTimer = null;
  let iamSession = '';
  let microsoftSession = '';
  let microsoftSelectionId = '';
  let microsoftStage = 'kiro';
  let microsoftAuthorizeUrl = '';
  let microsoftProfiles = [];
  let microsoftSelectedProfileArn = '';
  let microsoftBusy = false;
  let microsoftGeneration = 0;
  let exportSelectedIds = new Set();
  let currentVersion = '';
  let testLogs = [];
  let testModalAccountId = '';
  let testModalModels = [];
  let testModalLoadingModels = false;
  let testModalModelError = false;
  let testModalRunning = false;
  let customSelectUid = 0;
  let customSelectObserver = null;
  let customSelectRefreshQueued = false;
  // A dropdown this long is faster to type into than to scroll, so selects at or
  // above this many options grow a filter box. data-search="true"/"false" on the
  // <select> overrides the guess either way.
  const CUSTOM_SELECT_SEARCH_MIN = 8;
  let netInterfacesData = null;
  let customApiAddr = localStorage.getItem('kiro_api_custom_addr') || '';
  let securityWarnings = [];
  let injectFeatureAvailable = false;

  // DOM helpers
  const $ = (id) => document.getElementById(id);
  const qsa = (sel, root) => Array.from((root || document).querySelectorAll(sel));
  function escapeHtml(s) {
    const d = document.createElement('div');
    d.textContent = s == null ? '' : String(s);
    return d.innerHTML;
  }
  function escapeAttr(s) {
    return escapeHtml(s).replace(/"/g, '&quot;');
  }
  // Trigger a browser download of `data` serialized as pretty JSON.
  function downloadJson(filename, data) {
    const blob = new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = filename;
    a.click();
    URL.revokeObjectURL(url);
  }
  // Today as YYYY-MM-DD, for download filenames.
  function todayStamp() {
    return new Date().toISOString().slice(0, 10);
  }
  async function copyText(input) {
    const isPromise = input && typeof input.then === 'function';
    if (isPromise && typeof ClipboardItem !== 'undefined' && navigator.clipboard && navigator.clipboard.write) {
      const blobPromise = Promise.resolve(input).then(t => new Blob([String(t == null ? '' : t)], { type: 'text/plain' }));
      await navigator.clipboard.write([new ClipboardItem({ 'text/plain': blobPromise })]);
      return;
    }
    const text = isPromise ? await input : input;
    const str = String(text == null ? '' : text);
    if (navigator.clipboard && navigator.clipboard.writeText) {
      try {
        await navigator.clipboard.writeText(str);
        return;
      } catch (e) { }
    }
    const ta = document.createElement('textarea');
    ta.value = str;
    ta.readOnly = true;
    ta.className = 'clipboard-proxy';
    document.body.appendChild(ta);
    const range = document.createRange();
    range.selectNodeContents(ta);
    const sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(range);
    ta.setSelectionRange(0, str.length);
    document.execCommand('copy');
    sel.removeAllRanges();
    document.body.removeChild(ta);
  }
  function renderEndpointCode(id, value) {
    const el = $(id);
    if (!el) return;
    const raw = String(value || '');
    el.dataset.rawValue = raw;
    try {
      const url = new URL(raw);
      const path = url.pathname + url.search + url.hash;
      el.innerHTML =
        '<span class="api-code-protocol">' + escapeHtml(url.protocol + '//') + '</span>' +
        '<span class="api-code-host">' + escapeHtml(url.host) + '</span>' +
        '<span class="api-code-path">' + escapeHtml(path) + '</span>';
    } catch (e) {
      el.textContent = raw;
    }
  }

  // i18n
  async function loadLocale(lang) {
    if (dict[lang]) return dict[lang];
    try {
      const res = await fetch('/admin/locales/' + lang + '.json?v=' + Date.now(), { cache: 'no-store' });
      dict[lang] = await res.json();
    } catch (e) {
      dict[lang] = {};
    }
    return dict[lang];
  }
  function t(key, ...args) {
    const active = dict[currentLang] || {};
    const fallback = dict.en || {};
    let text = active[key] || fallback[key] || key;
    args.forEach((arg, idx) => { text = text.replace('{' + idx + '}', () => arg); });
    return text;
  }
  function applyTranslations() {
    qsa('[data-i18n]').forEach(el => { el.textContent = t(el.dataset.i18n); });
    qsa('[data-i18n-placeholder]').forEach(el => { el.placeholder = t(el.dataset.i18nPlaceholder); });
    qsa('[data-i18n-title]').forEach(el => { el.title = t(el.dataset.i18nTitle); });
    qsa('[data-i18n-aria-label]').forEach(el => { el.setAttribute('aria-label', t(el.dataset.i18nAriaLabel)); });
    document.title = t('app.title');
    document.documentElement.lang = currentLang;
    updateLangSelects();
    applyTheme(getThemePref());
    refreshCustomSelects();
  }
  async function setLang(lang) {
    if (!supportedLangs.includes(lang)) lang = 'en';
    currentLang = lang;
    localStorage.setItem('kiro_lang', lang);
    await loadLocale(lang);
    applyTranslations();
    renderVersionBadge();
    renderAccounts();
    renderPromptRules();
    renderTokenOpt();
    renderUpstreams();
    renderModelRoutes();
    buildApiAddrOptions();
    renderSecurityWarnings();
    renderLogs(logsCache);
    renderStatsTable();
    renderStatsCompare();
    renderStatsTrend(statsTrendLast.buckets, statsTrendLast.unit, statsTrendLast.minuteSinceMs);
    renderCacheAnalytics();
    renderFwdWindowChip();
    // The callers leaderboard caches its rows for the IP text filter, so it
    // re-renders from cache on a language switch like the other tables.
    renderTopIps();
    renderTopKeys();
    renderTopModelProviders();
    renderTopModels();
    renderOverview();
    renderApiKeys();
    renderModelGroupsViews();
    renderPricing();
    refreshApiKeyDialogs();
    // Inline stats and any expanded detail panels are innerHTML-built, so they
    // need an explicit re-render to pick up the new locale.
    renderProviderInlineStats();
    renderScopeTags();
    if (fwdChartLast) renderForwardChart(fwdChartLast.series, fwdChartLast.pct);
    renderStatsSummary();
    populateForwardModelFilter();
    // The nav hints, the sheet and the palette all render labels through t(),
    // so they need the same nudge as the other innerHTML-built surfaces.
    syncShortcutUi();
    // An open route editor is innerHTML-built too, and its own filter box takes its
    // placeholder from applyTranslations — so leaving the rows alone would switch the
    // box's language while the badges, tooltips and match count beside it kept the
    // old one. Guarded, so this is a no-op when the editor is closed.
    if (isDialogOpen('modelRouteModal') && routeTargetDraft.length) renderRouteTargets();
    Object.keys(openProviderDetails).forEach(key => {
      if (!providerDetailCache[key]) return;
      const k = pdSplitKey(key);
      pdHosts(k.surface, k.id).forEach(el => {
        el.innerHTML = renderProviderDetailHTML(providerDetailCache[key]);
      });
    });
  }
  function updateLangSelects() {
    qsa('.lang-select').forEach(sel => {
      if (sel.value !== currentLang) sel.value = currentLang;
      // The custom-select overlay caches the trigger label, so it needs a nudge
      // whenever the value or the option text changes underneath it.
      syncCustomSelect(sel);
    });
  }

  // Custom select
  function getCustomSelectLabel(select) {
    const option = select.selectedOptions && select.selectedOptions[0];
    return ((option && option.textContent) || select.value || '').trim();
  }
  function syncCustomSelect(select) {
    const wrap = select && select.__customSelect;
    if (!wrap) return;
    const value = wrap.querySelector('.custom-select-value');
    const trigger = wrap.querySelector('.custom-select-trigger');
    if (value) value.textContent = getCustomSelectLabel(select);
    if (trigger) trigger.disabled = select.disabled;
    wrap.classList.toggle('is-disabled', select.disabled);
    qsa('.custom-select-option', wrap).forEach(option => {
      const selected = option.dataset.index === String(select.selectedIndex);
      option.classList.toggle('is-selected', selected);
      option.setAttribute('aria-selected', String(selected));
    });
  }
  // A select is searchable when it opts in explicitly, or when it simply has too
  // many options to scan by eye. Deciding per-select (rather than globally) keeps
  // two-item toggles free of a pointless filter box.
  function customSelectSearchable(select) {
    const flag = select.dataset.search;
    if (flag === 'true') return true;
    if (flag === 'false') return false;
    return select.options.length >= CUSTOM_SELECT_SEARCH_MIN;
  }
  function renderCustomSelectOptions(select) {
    const wrap = select && select.__customSelect;
    if (!wrap) return;
    const content = wrap.querySelector('.custom-select-content');
    const trigger = wrap.querySelector('.custom-select-trigger');
    if (!content) return;
    if (trigger) labelCustomSelect(select, trigger, content, select.id);
    // Options live in their own box so re-rendering the list never destroys the
    // search input the user is typing into.
    const box = wrap.querySelector('.custom-select-options') || content;
    const searchWrap = wrap.querySelector('.custom-select-search');
    const input = wrap.querySelector('.custom-select-search-input');
    const searchable = customSelectSearchable(select);
    if (searchWrap) searchWrap.hidden = !searchable;
    if (input) {
      input.placeholder = t('common.searchPlaceholder');
      input.setAttribute('aria-label', t('common.searchPlaceholder'));
      if (!searchable) input.value = '';
    }
    const typed = (searchable && input ? input.value : '').trim();
    const kw = typed.toLowerCase();
    box.innerHTML = '';
    let shown = 0;
    // A free-text select (data-free-text) also offers the typed text as a value
    // of its own, labelled by data-free-text-label ("Contains “op”").
    if (typed && select.dataset.freeText === 'true') {
      const item = document.createElement('button');
      item.type = 'button';
      item.className = 'custom-select-option custom-select-option--free';
      item.setAttribute('role', 'option');
      item.dataset.freeText = typed;
      item.textContent = t(select.dataset.freeTextLabel, typed);
      box.appendChild(item);
      shown++;
    }
    Array.from(select.options).forEach((option, index) => {
      const label = (option.textContent || option.value || '').trim();
      // data-sub is a second, searchable line under the label and data-hint a
      // figure on the right (a count), for options that carry more than a name.
      const sub = option.dataset.sub || '';
      const hint = option.dataset.hint || '';
      if (kw && !(label + ' ' + sub).toLowerCase().includes(kw)) return;
      const item = document.createElement('button');
      item.type = 'button';
      item.className = 'custom-select-option';
      item.setAttribute('role', 'option');
      item.dataset.index = String(index);
      item.disabled = option.disabled;
      if (sub || hint) {
        item.classList.add('custom-select-option--rich');
        const main = document.createElement('span');
        main.className = 'custom-select-option-label';
        main.textContent = label;
        if (sub) {
          const line = document.createElement('span');
          line.className = 'custom-select-option-sub';
          line.textContent = sub;
          main.appendChild(line);
        }
        item.appendChild(main);
        if (hint) {
          const fig = document.createElement('span');
          fig.className = 'custom-select-option-hint';
          fig.textContent = hint;
          item.appendChild(fig);
        }
      } else {
        item.textContent = label;
      }
      box.appendChild(item);
      shown++;
    });
    if (!shown) {
      const empty = document.createElement('div');
      empty.className = 'custom-select-empty muted-text text-xs';
      empty.textContent = t('common.noMatch');
      box.appendChild(empty);
    }
    syncCustomSelect(select);
  }
  function placeCustomSelectContent(select) {
    const wrap = select && select.__customSelect;
    if (!wrap || !wrap.classList.contains('is-open')) return;
    const trigger = wrap.querySelector('.custom-select-trigger');
    const content = wrap.querySelector('.custom-select-content');
    if (!trigger || !content) return;
    const rect = trigger.getBoundingClientRect();
    const gap = 4;
    const below = window.innerHeight - rect.bottom - gap;
    const above = rect.top - gap;
    const openUp = below < 180 && above > below;
    const available = Math.max(96, Math.min(224, (openUp ? above : below) - 4));
    // data-menu-width ("24rem") opens a list wider than its trigger, for options
    // that carry more than a short name; it stays inside the viewport.
    const rem = parseFloat(getComputedStyle(document.documentElement).fontSize) || 16;
    const width = Math.min(Math.max(rect.width, (parseFloat(select.dataset.menuWidth) || 0) * rem), window.innerWidth - 16);
    const left = Math.max(8, Math.min(rect.left, window.innerWidth - width - 8));
    content.style.left = Math.round(left) + 'px';
    content.style.width = Math.round(width) + 'px';
    content.style.maxHeight = Math.round(available) + 'px';
    content.style.top = openUp ? 'auto' : Math.round(rect.bottom + gap) + 'px';
    content.style.bottom = openUp ? Math.round(window.innerHeight - rect.top + gap) + 'px' : 'auto';
    content.dataset.side = openUp ? 'top' : 'bottom';
  }
  function setCustomSelectOpen(select, open) {
    const wrap = select && select.__customSelect;
    if (!wrap) return;
    const trigger = wrap.querySelector('.custom-select-trigger');
    const content = wrap.querySelector('.custom-select-content');
    if (!trigger || !content) return;
    if (open && !select.disabled) {
      closeAllCustomSelects(select);
      renderCustomSelectOptions(select);
      wrap.classList.add('is-open');
      trigger.setAttribute('aria-expanded', 'true');
      content.hidden = false;
      placeCustomSelectContent(select);
      requestAnimationFrame(() => placeCustomSelectContent(select));
      // On a searchable select the point of opening is usually to type, so focus
      // goes to the filter box; otherwise it lands on the current option so the
      // arrow keys work straight away.
      const input = wrap.querySelector('.custom-select-search-input');
      if (customSelectSearchable(select) && input) {
        input.value = '';
        renderCustomSelectOptions(select);
        input.focus({ preventScroll: true });
      } else {
        const selected = content.querySelector('.custom-select-option.is-selected:not(:disabled)') || content.querySelector('.custom-select-option:not(:disabled)');
        if (selected) selected.focus({ preventScroll: true });
      }
    } else {
      wrap.classList.remove('is-open');
      trigger.setAttribute('aria-expanded', 'false');
      content.hidden = true;
    }
  }
  function closeAllCustomSelects(except) {
    qsa('select.custom-select-native').forEach(select => {
      if (select !== except) setCustomSelectOpen(select, false);
    });
  }
  function chooseCustomSelectOption(select, index) {
    const option = select.options[index];
    if (!option || option.disabled) return;
    // By index, not value: a free-text entry may share its value with a listed
    // option ("Contains glm-5" beside "glm-5").
    select.selectedIndex = index;
    select.dispatchEvent(new Event('input', { bubbles: true }));
    select.dispatchEvent(new Event('change', { bubbles: true }));
    syncCustomSelect(select);
    setCustomSelectOpen(select, false);
    const trigger = select.__customSelect && select.__customSelect.querySelector('.custom-select-trigger');
    if (trigger && trigger.isConnected) trigger.focus({ preventScroll: true });
  }
  // chooseCustomSelectFreeText picks typed text on a free-text select. The text
  // is kept in the select's one option marked data-free, so its owner can tell
  // it from a listed value even when the two read the same.
  function chooseCustomSelectFreeText(select, text) {
    let option = Array.from(select.options).find(o => o.dataset.free === '1');
    if (!option) {
      option = document.createElement('option');
      option.dataset.free = '1';
      select.insertBefore(option, select.options[1] || null);
    }
    option.value = text;
    option.textContent = t(select.dataset.freeTextLabel, text);
    chooseCustomSelectOption(select, option.index);
  }
  function pickCustomSelectItem(select, item) {
    if (item.dataset.freeText != null) chooseCustomSelectFreeText(select, item.dataset.freeText);
    else chooseCustomSelectOption(select, parseInt(item.dataset.index, 10));
  }
  function focusSiblingCustomOption(current, dir) {
    const options = qsa('.custom-select-option:not(:disabled)', current.parentElement);
    const index = options.indexOf(current);
    const next = options[(index + dir + options.length) % options.length];
    if (next) next.focus({ preventScroll: true });
  }
  function getCustomSelectLabelElement(select) {
    const explicit = qsa('label').find(label => label.htmlFor === select.id);
    if (explicit) return explicit;
    const group = select.closest('.form-group');
    return group ? group.querySelector('label') : null;
  }
  function labelCustomSelect(select, trigger, content, id) {
    trigger.id = id + '-trigger';
    const valueId = id + '-value';
    const value = trigger.querySelector('.custom-select-value');
    if (value) value.id = valueId;
    // An explicit aria-label on the select wins over the surrounding form-group's
    // label. Repeated controls (one provider picker per route target row) all sit
    // under one group label, so borrowing it would announce every row identically.
    const label = select.getAttribute('aria-label') ? null : getCustomSelectLabelElement(select);
    if (label) {
      if (!label.id) label.id = id + '-label';
      trigger.removeAttribute('aria-label');
      trigger.setAttribute('aria-labelledby', label.id + ' ' + valueId);
    } else {
      trigger.removeAttribute('aria-labelledby');
      trigger.setAttribute('aria-label', select.getAttribute('aria-label') || getCustomSelectLabel(select));
    }
    content.setAttribute('aria-labelledby', trigger.id);
  }
  function enhanceCustomSelect(select) {
    if (!select || select.__customSelect || select.dataset.nativeSelect === 'true') return;

    const id = select.id || 'custom-select-' + (++customSelectUid);
    if (!select.id) select.id = id;

    const wrap = document.createElement('div');
    wrap.className = 'custom-select';
    wrap.dataset.customSelect = 'true';
    if (select.id === 'filterStatusSelect') wrap.classList.add('custom-select-filter');
    // Toolbar selects size themselves with a Tailwind width class (w-48!), but
    // the class stays on the hidden native select. Hand its width to the visible
    // wrapper, or every select in a toolbar fills a row of its own.
    const widthClass = Array.from(select.classList).find(c => /^w-\d+!?$/.test(c));
    if (widthClass) wrap.style.setProperty('--cs-width', parseInt(widthClass.slice(2), 10) / 4 + 'rem');

    const trigger = document.createElement('button');
    trigger.type = 'button';
    trigger.className = 'custom-select-trigger';
    trigger.setAttribute('aria-haspopup', 'listbox');
    trigger.setAttribute('aria-expanded', 'false');
    trigger.setAttribute('aria-controls', id + '-menu');
    trigger.innerHTML =
      '<span class="custom-select-value"></span>' +
      '<i class="fa-solid fa-chevron-down custom-select-icon" aria-hidden="true"></i>';

    const content = document.createElement('div');
    content.id = id + '-menu';
    content.className = 'custom-select-content';
    content.setAttribute('role', 'listbox');
    content.hidden = true;

    // The filter box is built for every select but stays hidden unless the
    // select is searchable, so option-count changes only have to flip `hidden`
    // rather than rebuild the popover.
    const searchWrap = document.createElement('div');
    searchWrap.className = 'custom-select-search';
    const searchInput = document.createElement('input');
    searchInput.type = 'text';
    searchInput.className = 'custom-select-search-input';
    searchInput.autocomplete = 'off';
    searchWrap.appendChild(searchInput);
    const optionsBox = document.createElement('div');
    optionsBox.className = 'custom-select-options';
    content.appendChild(searchWrap);
    content.appendChild(optionsBox);
    labelCustomSelect(select, trigger, content, id);

    wrap.appendChild(trigger);
    wrap.appendChild(content);
    select.insertAdjacentElement('afterend', wrap);
    select.classList.add('custom-select-native');
    select.setAttribute('aria-hidden', 'true');
    select.tabIndex = -1;
    select.__customSelect = wrap;
    wrap.__nativeSelect = select;

    trigger.addEventListener('click', () => setCustomSelectOpen(select, !wrap.classList.contains('is-open')));
    trigger.addEventListener('keydown', e => {
      if (['ArrowDown', 'ArrowUp', 'Enter', ' '].includes(e.key)) {
        e.preventDefault();
        setCustomSelectOpen(select, true);
      }
    });
    // Typing refilters in place. Re-rendering only touches the options box, so
    // the input keeps both its value and focus.
    searchInput.addEventListener('input', () => {
      renderCustomSelectOptions(select);
      placeCustomSelectContent(select);
    });
    searchInput.addEventListener('keydown', e => {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        // Step into the list; from the box itself, Down starts at the top and Up
        // wraps to the bottom.
        const options = qsa('.custom-select-option:not(:disabled)', optionsBox);
        if (!options.length) return;
        e.preventDefault();
        (e.key === 'ArrowDown' ? options[0] : options[options.length - 1]).focus({ preventScroll: true });
      } else if (e.key === 'Enter') {
        // Enter on a filtered-to-one list is the fast path: pick it without
        // making the user arrow down first. A name typed in full picks that
        // option, even below a free-text entry ("Contains …").
        const items = qsa('.custom-select-option:not(:disabled)', optionsBox);
        if (!items.length) return;
        e.preventDefault();
        const typed = searchInput.value.trim().toLowerCase();
        const exact = items.find(i => i.dataset.index != null &&
          (select.options[+i.dataset.index].textContent || '').trim().toLowerCase() === typed);
        pickCustomSelectItem(select, exact || items[0]);
      } else if (e.key === 'Escape') {
        e.preventDefault();
        setCustomSelectOpen(select, false);
        trigger.focus({ preventScroll: true });
      }
    });
    // Clicks inside the filter box must not reach the document-level
    // outside-click handler that closes every open select.
    searchWrap.addEventListener('click', e => e.stopPropagation());
    content.addEventListener('click', e => {
      const option = e.target.closest('.custom-select-option');
      if (!option) return;
      pickCustomSelectItem(select, option);
    });
    content.addEventListener('keydown', e => {
      const option = e.target.closest('.custom-select-option');
      if (!option) return;
      if (e.key === 'ArrowDown') { e.preventDefault(); focusSiblingCustomOption(option, 1); }
      else if (e.key === 'ArrowUp') { e.preventDefault(); focusSiblingCustomOption(option, -1); }
      else if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); pickCustomSelectItem(select, option); }
      else if (e.key === 'Escape') { e.preventDefault(); setCustomSelectOpen(select, false); trigger.focus({ preventScroll: true }); }
    });
    select.addEventListener('change', () => syncCustomSelect(select));
    renderCustomSelectOptions(select);
  }
  function enhanceCustomSelects(root) {
    qsa('select:not(.custom-select-native)', root || document).forEach(enhanceCustomSelect);
  }
  function refreshCustomSelects(root) {
    enhanceCustomSelects(root);
    qsa('select.custom-select-native', root || document).forEach(renderCustomSelectOptions);
  }
  function positionOpenCustomSelects() {
    qsa('select.custom-select-native').forEach(placeCustomSelectContent);
  }
  function queueCustomSelectRefresh() {
    if (customSelectRefreshQueued) return;
    customSelectRefreshQueued = true;
    requestAnimationFrame(() => {
      customSelectRefreshQueued = false;
      refreshCustomSelects();
      positionOpenCustomSelects();
    });
  }
  function initCustomSelectObserver() {
    if (customSelectObserver || !document.body || typeof MutationObserver === 'undefined') return;
    customSelectObserver = new MutationObserver(mutations => {
      let shouldRefresh = false;
      for (const mutation of mutations) {
        const target = mutation.target;
        if (target && target.closest && target.closest('.custom-select')) continue;
        if (target && target.matches && target.matches('select')) {
          shouldRefresh = true;
          break;
        }
        for (const node of mutation.addedNodes || []) {
          if (node.nodeType !== 1) continue;
          if ((node.matches && node.matches('select')) || (node.querySelector && node.querySelector('select'))) {
            shouldRefresh = true;
            break;
          }
        }
        if (shouldRefresh) break;
      }
      if (shouldRefresh) queueCustomSelectRefresh();
    });
    customSelectObserver.observe(document.body, {
      childList: true,
      subtree: true,
      attributes: true,
      attributeFilter: ['disabled', 'class', 'id', 'data-native-select']
    });
  }

  // Theme
  const THEME_ORDER = ['system', 'light', 'dark'];
  const themeMQ = window.matchMedia('(prefers-color-scheme: dark)');
  function resolveTheme(pref) {
    if (pref === 'dark') return 'dark';
    if (pref === 'light') return 'light';
    return themeMQ.matches ? 'dark' : 'light';
  }
  function applyTheme(pref) {
    const resolved = resolveTheme(pref);
    const root = document.documentElement;
    root.classList.toggle('dark', resolved === 'dark');
    root.dataset.themePref = pref;
    qsa('.theme-toggle').forEach(btn => {
      btn.dataset.theme = pref;
      const themeLabel = t('theme.status', t('theme.' + pref));
      btn.setAttribute('aria-label', themeLabel);
      btn.setAttribute('title', themeLabel);
    });
  }
  function getThemePref() {
    const saved = localStorage.getItem('kiro_theme');
    return THEME_ORDER.includes(saved) ? saved : 'system';
  }
  function initTheme() {
    applyTheme(getThemePref());
    themeMQ.addEventListener('change', () => {
      if (getThemePref() === 'system') applyTheme('system');
    });
  }
  function toggleTheme() {
    const cur = getThemePref();
    const next = THEME_ORDER[(THEME_ORDER.indexOf(cur) + 1) % THEME_ORDER.length];
    localStorage.setItem('kiro_theme', next);
    applyTheme(next);
  }

  // Privacy and email mask
  function initPrivacyMode() {
    const saved = localStorage.getItem('privacyMode');
    privacyModeEnabled = saved === null ? true : saved === 'true';
    const toggle = $('privacyModeToggle');
    if (toggle) toggle.checked = privacyModeEnabled;
  }
  function maskEmail(email) {
    if (!privacyModeEnabled || !email || email.indexOf('@') === -1) return email;
    const [local, domain] = email.split('@');
    const maskedLocal = local.length <= 2 ? local : local.substring(0, 2) + '***';
    const parts = domain.split('.');
    if (parts.length >= 2) {
      const tld = parts[parts.length - 1];
      const sld = parts[parts.length - 2];
      const maskedSld = sld.length <= 2 ? sld : sld.substring(0, 2) + '***';
      const subs = parts.slice(0, -2).map(s => s.length <= 2 ? s : s.substring(0, 2) + '***');
      return maskedLocal + '@' + [...subs, maskedSld, tld].join('.');
    }
    return maskedLocal + '@' + domain;
  }
  function getDisplayEmail(email, id) {
    const raw = email || (id ? id.substring(0, 12) + '...' : '-');
    return maskEmail(raw);
  }

  // Toast bridge
  const toast = function (msg, variant, opts) {
    if (typeof window.toast === 'function') return window.toast(msg, variant, opts);
    try { console.warn('[toast missing]', variant, msg); } catch (_) { }
    return function () {};
  };
  const toastPrimary = (msg, opts) => toast(msg, 'primary', opts);
  const toastWarning = (msg, opts) => toast(msg, 'warning', opts);
  const toastError = (msg, opts) => toast(msg, 'error', opts);

  // Modal helpers
  let modalScrollY = 0;
  let confirmResolve = null;
  const modalFocusStack = [];
  function lockModalScroll() {
    if (document.body.classList.contains('modal-open')) return;
    modalScrollY = window.scrollY || document.documentElement.scrollTop || 0;
    document.body.style.top = '-' + modalScrollY + 'px';
    document.body.classList.add('modal-open');
  }
  function unlockModalScrollIfIdle() {
    if (qsa('.modal.active').length > 0) return;
    if (!document.body.classList.contains('modal-open')) return;
    document.body.classList.remove('modal-open');
    document.body.style.top = '';
    window.scrollTo(0, modalScrollY);
  }
  function getModalFocusable(modal) {
    return qsa('a[href], button:not([disabled]), input:not([disabled]), textarea:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])', modal)
      .filter(el => !el.closest('[hidden]'));
  }
  function prepareDialog(modal) {
    modal.setAttribute('role', 'dialog');
    modal.setAttribute('aria-modal', 'true');
    modal.setAttribute('aria-hidden', 'false');
    if (!modal.hasAttribute('tabindex')) modal.tabIndex = -1;
    const title = modal.querySelector('.modal-title');
    if (title) {
      if (!title.id) title.id = modal.id + 'Title';
      modal.setAttribute('aria-labelledby', title.id);
    }
  }
  function focusDialog(modal) {
    if (modal.contains(document.activeElement) && document.activeElement !== modal) return;
    const focusable = getModalFocusable(modal);
    const target = focusable[0] || modal;
    if (target && target.focus) target.focus({ preventScroll: true });
  }
  function trapDialogFocus(e) {
    const modal = e.currentTarget;
    if (e.key !== 'Tab' || !modal.classList.contains('active')) return;
    const focusable = getModalFocusable(modal);
    if (!focusable.length) {
      e.preventDefault();
      modal.focus({ preventScroll: true });
      return;
    }
    const first = focusable[0];
    const last = focusable[focusable.length - 1];
    if (e.shiftKey && document.activeElement === first) {
      e.preventDefault();
      last.focus({ preventScroll: true });
    } else if (!e.shiftKey && document.activeElement === last) {
      e.preventDefault();
      first.focus({ preventScroll: true });
    }
  }
  function isDialogOpen(id) {
    const modal = $(id);
    return !!modal && modal.classList.contains('active');
  }
  // Every .modal carries the same z-index (100), so two open dialogs are ordered
  // by their position in the document -- and confirmModal is declared before the
  // dialogs that raise it. A confirm opened from the key list therefore painted
  // BEHIND that list: active in the DOM, invisible, and unreachable by the mouse,
  // so the button looked dead. Stack dialogs by the order they were opened
  // instead. Capped below the 220 layer that dropdown popovers use.
  const DIALOG_BASE_Z = 100;
  const DIALOG_MAX_Z = 200;
  function applyDialogStackOrder(modal, depth) {
    modal.style.zIndex = String(Math.min(DIALOG_BASE_Z + (depth - 1) * 10, DIALOG_MAX_Z));
  }

  function openDialog(id) {
    const modal = $(id);
    if (!modal) return;
    prepareDialog(modal);
    modalFocusStack.push({ id, el: document.activeElement });
    applyDialogStackOrder(modal, modalFocusStack.length);
    modal.removeEventListener('keydown', trapDialogFocus);
    modal.addEventListener('keydown', trapDialogFocus);
    modal.classList.add('active');
    lockModalScroll();
    focusDialog(modal);
    setTimeout(() => focusDialog(modal), 0);
  }
  function closeDialog(id) {
    const modal = $(id);
    if (!modal) return;
    modal.classList.remove('active');
    modal.setAttribute('aria-hidden', 'true');
    modal.style.zIndex = '';
    const stackIndex = modalFocusStack.map(item => item.id).lastIndexOf(id);
    const previous = stackIndex >= 0 ? modalFocusStack.splice(stackIndex, 1)[0].el : null;
    unlockModalScrollIfIdle();
    if (previous && previous.isConnected && previous.focus) {
      requestAnimationFrame(() => previous.focus({ preventScroll: true }));
    }
  }
  // Escape must dismiss whatever dialog is on top, and it has to run the dialog's
  // OWN close function: confirmModal resolves a promise, the editors clear their
  // editing state. bindDialogBackdropClose already knows that function per dialog,
  // so reuse its registry instead of a blind closeDialog().
  const dialogCloseFns = {};
  function closeTopDialog() {
    const open = qsa('.modal.active');
    if (!open.length) return false;
    // The focus stack records open order; fall back to DOM order for a dialog
    // opened without it.
    let id = '';
    for (let i = modalFocusStack.length - 1; i >= 0; i--) {
      const candidate = $(modalFocusStack[i].id);
      if (candidate && candidate.classList.contains('active')) { id = modalFocusStack[i].id; break; }
    }
    if (!id) id = open[open.length - 1].id;
    if (!id) return false;
    const fn = dialogCloseFns[id];
    if (fn) fn();
    else closeDialog(id);
    return true;
  }
  function bindDialogEscape() {
    // Capture phase on purpose: the combobox closes itself from a bubbling handler,
    // so by the time a bubbling listener here ran, `.is-open` would already be gone
    // and one Escape would dismiss both the list and the dialog behind it. Running
    // first lets us see the combobox still open and yield to it.
    document.addEventListener('keydown', e => {
      if (e.key !== 'Escape') return;
      if (document.querySelector('.custom-select.is-open')) return;
      // Same courtesy for a filter box that clears itself on Escape (bindListSearch
      // marks them). Inside a dialog the two meanings collide, and dismissing the
      // dialog would throw away every unsaved edit underneath the filter — so the
      // narrower one wins while there is something to clear, and an empty box falls
      // through to closing the dialog like anything else in it. The decision has to
      // be made here: this listener is on the capture phase for the combobox's sake,
      // so the box's own bubbling handler could never stop it.
      const filterBox = e.target && e.target.closest && e.target.closest('input[data-filter-clear]');
      if (filterBox && filterBox.value) return;
      // The route editor's position input has the same collision, with no value gate: an
      // emptied field still means "I am editing a position", and Escape there abandons
      // that edit -- not the route around it.
      if (e.target && e.target.closest && e.target.closest('input[data-target-jump]')) return;
      if (closeTopDialog()) e.preventDefault();
    }, true);
  }
  function bindDialogBackdropClose(id, closeFn) {
    const modal = $(id);
    if (!modal) return;
    dialogCloseFns[id] = closeFn;
    let startedOnBackdrop = false;
    modal.addEventListener('pointerdown', e => {
      startedOnBackdrop = e.target === modal;
    });
    modal.addEventListener('click', e => {
      if (startedOnBackdrop && e.target === modal) closeFn();
      startedOnBackdrop = false;
    });
  }
  function closeConfirm(value) {
    if (!confirmResolve) return;
    const resolve = confirmResolve;
    confirmResolve = null;
    closeDialog('confirmModal');
    resolve(!!value);
  }
  function confirmAction(message, opts) {
    opts = opts || {};
    if (confirmResolve) closeConfirm(false);
    const modal = $('confirmModal');
    const title = $('confirmTitle');
    const msg = $('confirmMessage');
    const ok = $('confirmOk');
    const cancel = $('confirmCancel');
    const close = $('confirmClose');
    if (!modal || !title || !msg || !ok || !cancel || !close) {
      return Promise.resolve(false);
    }
    title.textContent = opts.title || t('common.confirm');
    msg.textContent = message || '';
    ok.textContent = opts.confirmText || t('common.confirm');
    cancel.textContent = opts.cancelText || t('common.cancel');
    ok.className = 'btn ' + (opts.variant === 'danger' ? 'btn-danger' : 'btn-primary');
    cancel.className = 'btn btn-secondary';
    ok.onclick = () => closeConfirm(true);
    cancel.onclick = () => closeConfirm(false);
    close.onclick = () => closeConfirm(false);
    const pending = new Promise(resolve => { confirmResolve = resolve; });
    openDialog('confirmModal');
    ok.focus({ preventScroll: true });
    return pending;
  }

  // Fetch wrapper
  function api(path, opts) {
    opts = opts || {};
    opts.headers = Object.assign({ 'X-Admin-Password': password }, opts.headers || {});
    if (opts.body && !opts.headers['Content-Type']) opts.headers['Content-Type'] = 'application/json';
    return fetch('/admin/api' + path, opts);
  }

  // Login
  // The SSE log stream (EventSource) cannot send custom headers, so the admin
  // password is mirrored into a cookie that the backend also accepts.
  function setAdminCookie(value) {
    document.cookie = 'admin_password=' + encodeURIComponent(value) + '; path=/; SameSite=Strict';
  }
  function clearAdminCookie() {
    document.cookie = 'admin_password=; path=/; SameSite=Strict; expires=Thu, 01 Jan 1970 00:00:00 GMT';
  }
  function clearActivePassword() {
    sessionStorage.removeItem('admin_password');
    sessionStorage.removeItem('admin_login_time');
    localStorage.removeItem('admin_password');
    localStorage.removeItem('admin_login_time');
    clearAdminCookie();
    password = '';
  }
  function getActiveLoginTime() {
    const storage = sessionStorage.getItem('admin_password') ? sessionStorage : localStorage;
    return parseInt(storage.getItem('admin_login_time') || '0', 10);
  }
  function setActivePassword(nextPassword, remember) {
    const now = Date.now().toString();
    password = nextPassword;
    setAdminCookie(nextPassword);
    sessionStorage.setItem('admin_password', nextPassword);
    sessionStorage.setItem('admin_login_time', now);
    if (remember) {
      localStorage.setItem('admin_password', nextPassword);
      localStorage.setItem('admin_login_time', now);
      localStorage.setItem('kiro_remember', '1');
      localStorage.setItem('kiro_remembered_pwd', nextPassword);
    } else {
      localStorage.removeItem('admin_password');
      localStorage.removeItem('admin_login_time');
      localStorage.removeItem('kiro_remember');
      localStorage.removeItem('kiro_remembered_pwd');
    }
  }
  async function tryAutoLogin() {
    if (!password) return;
    setAdminCookie(password);
    const loginTime = getActiveLoginTime();
    if (loginTime && Date.now() - loginTime > 72 * 3600 * 1000) {
      clearActivePassword();
      return;
    }
    try {
      const res = await api('/status');
      if (res.ok) { showMain(); loadData(); }
    } catch (e) { }
  }
  async function login() {
    password = $('pwdField').value;
    try {
      const res = await api('/status');
      if (res.ok) {
        const remember = $('rememberPwd');
        setActivePassword(password, !!(remember && remember.checked));
        showMain(); loadData();
      } else {
        toast(t('login.error'), 'error');
      }
    } catch (e) {
      toast(t('login.connectError'), 'error');
    }
  }
  function initRememberMe() {
    const remember = $('rememberPwd');
    const field = $('pwdField');
    if (!remember || !field) return;
    if (localStorage.getItem('kiro_remember') === '1') {
      remember.checked = true;
      const saved = localStorage.getItem('kiro_remembered_pwd');
      if (saved) field.value = saved;
    }
  }
  function logout() {
    clearActivePassword();
    location.reload();
  }
  function showMain() {
    $('loginPage').classList.add('hidden');
    $('mainPage').classList.remove('hidden');
    startRouter();
  }

  // Data loaders
  async function loadData() {
    await Promise.all([loadStats(), loadAccounts(), loadSettings(), loadVersion(), loadInjectStatus()]);
    // renderApiEndpoints() supersedes the per-endpoint renderEndpointCode calls:
    // it renders the same set from the selected base address.
    renderApiEndpoints();
    loadNetInterfaces();
    setTimeout(checkUpdate, 2000);
  }
  // Base URL currently selected for the API endpoint display. Defaults to how
  // the admin page itself was reached (location.origin).
  function apiEndpointBase() {
    const sel = $('apiAddrSelect');
    if (sel && sel.value) return sel.value;
    return baseUrl;
  }
  function renderApiEndpoints() {
    const base = apiEndpointBase();
    renderEndpointCode('claudeEndpoint', base + '/v1/messages');
    renderEndpointCode('openaiEndpoint', base + '/v1/chat/completions');
    renderEndpointCode('openaiResponsesEndpoint', base + '/v1/responses');
    renderEndpointCode('modelsEndpoint', base + '/v1/models');
    renderEndpointCode('statsEndpoint', base + '/v1/stats');
  }
  // Build a base URL for a given hostname, preserving the protocol and port the
  // browser is currently using (robust when reached via a TLS terminator on a
  // non-default port).
  function baseUrlForHost(host) {
    const port = location.port ? ':' + location.port : '';
    return location.protocol + '//' + host + port;
  }
  async function loadNetInterfaces() {
    const sel = $('apiAddrSelect');
    if (!sel) return;
    try {
      const res = await api('/net-interfaces');
      if (!res.ok) return;
      netInterfacesData = await res.json();
    } catch (e) { return; }
    buildApiAddrOptions();
  }
  // Rebuild the address dropdown from cached interface data. Split from the fetch
  // so it can re-run on language change to re-translate the option labels.
  function buildApiAddrOptions() {
    const sel = $('apiAddrSelect');
    if (!sel || !netInterfacesData) return;
    const data = netInterfacesData;
    const addrs = Array.isArray(data.addrs) ? data.addrs : [];
    const options = [];
    // Localhost always first; value mirrors exactly how the page was reached.
    options.push({ value: baseUrl, label: t('api.addrLocalhost') });
    addrs.forEach(a => {
      if (!a || !a.ip || a.isLoopback) return;
      const ifaceSuffix = a.iface ? ' · ' + a.iface : '';
      options.push({ value: baseUrlForHost(a.ip), label: t('api.addrLan') + ' · ' + a.ip + ifaceSuffix });
    });
    // Manually-entered address (public IP, domain, or tunnel URL) always offered last.
    if (customApiAddr) {
      options.push({ value: customApiAddr, label: t('api.addrCustom') + ' · ' + customApiAddr });
    }

    // Preserve the current selection across a language-triggered rebuild.
    const saved = sel.value || localStorage.getItem('kiro_api_addr');
    sel.innerHTML = '';
    let matched = false;
    options.forEach(opt => {
      const o = document.createElement('option');
      o.value = opt.value;
      o.textContent = opt.label;
      if (opt.value === saved) { o.selected = true; matched = true; }
      sel.appendChild(o);
    });
    if (!matched) sel.value = baseUrl;

    // Warn when a LAN address is offered but the server is not bound to all
    // interfaces, so those addresses are not actually reachable.
    const warn = $('apiAddrWarning');
    if (warn) {
      const hasLan = options.length > 1;
      if (hasLan && data.listensAll === false) {
        warn.querySelector('span').textContent = t('api.addrLanUnreachable', data.host || '127.0.0.1');
        warn.classList.remove('hidden');
      } else {
        warn.classList.add('hidden');
      }
    }

    refreshCustomSelects(sel.parentElement || document);
    renderApiEndpoints();
  }
  function initApiAddrSelect() {
    const sel = $('apiAddrSelect');
    if (!sel) return;
    sel.addEventListener('change', () => {
      localStorage.setItem('kiro_api_addr', sel.value);
      renderApiEndpoints();
    });

    const detectBtn = $('detectPublicIpBtn');
    if (detectBtn) {
      detectBtn.addEventListener('click', async () => {
        const out = $('publicIpResult');
        detectBtn.disabled = true;
        try {
          const res = await api('/public-ip');
          const d = await res.json();
          if (d && d.ok && d.ip) {
            const addr = location.protocol + '//' + d.ip + (d.port ? ':' + d.port : '');
            if (out) {
              out.textContent = t('api.publicIpFound', addr);
              out.classList.remove('hidden');
            }
            // Prefill the manual-address box so the operator can apply it in one click.
            const input = $('customAddrInput');
            if (input && !input.value) input.value = addr;
          } else {
            if (out) {
              out.textContent = t('api.publicIpFailed');
              out.classList.remove('hidden');
            }
          }
        } catch (e) {
          if (out) { out.textContent = t('api.publicIpFailed'); out.classList.remove('hidden'); }
        } finally {
          detectBtn.disabled = false;
        }
      });
    }

    const applyBtn = $('applyCustomAddrBtn');
    if (applyBtn) {
      applyBtn.addEventListener('click', () => {
        const input = $('customAddrInput');
        if (!input) return;
        let v = (input.value || '').trim();
        if (!v) { toast(t('api.customAddrEmpty'), 'error'); return; }
        // Accept a bare host/IP or a full URL; normalize to an origin.
        if (!/^https?:\/\//i.test(v)) {
          const port = location.port ? ':' + location.port : '';
          v = location.protocol + '//' + v + (/:\d+$/.test(v) ? '' : port);
        }
        v = v.replace(/\/+$/, '');
        customApiAddr = v;
        localStorage.setItem('kiro_api_custom_addr', v);
        localStorage.setItem('kiro_api_addr', v);
        buildApiAddrOptions();
        const sel2 = $('apiAddrSelect');
        if (sel2) { sel2.value = v; refreshCustomSelects(sel2.parentElement || document); }
        renderApiEndpoints();
        toast(t('api.customAddrApplied'), 'success');
      });
    }
  }
  async function loadStats() {
    const res = await api('/status');
    const d = await res.json();
    $('statAccounts').textContent = d.accounts || 0;
    $('statRequests').textContent = formatNum(d.totalRequests || 0);
    $('statSuccess').textContent = formatNum(d.successRequests || 0);
    $('statFailed').textContent = formatNum(d.failedRequests || 0);
    $('statTokens').textContent = formatNum(d.totalTokens || 0);
    $('statCredits').textContent = formatNumber(d.totalCredits || 0, 1);
    // Web Search tool stats — fire-and-forget, best-effort (card hidden if API absent)
    loadToolStats().catch(() => {});
  }

  async function loadToolStats() {
    try {
      const res = await api('/tool-stats?kind=web_search');
      const d = await res.json();
      const s = d.stats;
      if (!s) return;
      $('statWebSearchUses').textContent = formatNum(s.uses || 0);
      $('statWebSearchExecs').textContent = formatNum(s.executions || 0);
      $('statWebSearchCache').textContent = formatNum(s.cacheHits || 0);
    } catch (e) { /* admin API absent or error — card stays zero */ }
  }

  // ===== Logs =====
  let logsFilter = 'all';
  let logsAutoTimer = null;
  let logsCache = [];

  function errorTypeLabel(type) {
    if (!type) return '';
    const key = 'errors.type' + type.charAt(0).toUpperCase() + type.slice(1);
    return t(key) || type;
  }

  function formatLogTime(ts) {
    const d = new Date(ts * 1000);
    const pad = n => String(n).padStart(2, '0');
    return pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + ' ' +
      pad(d.getHours()) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds());
  }

  function accountLabel(id) {
    if (!id) return '-';
    const acc = accountsData.find(a => a.id === id);
    if (acc && acc.email) {
      return privacyModeEnabled ? maskEmail(acc.email) : acc.email;
    }
    return id.slice(0, 8);
  }

  async function loadLogs() {
    try {
      const res = await api('/logs');
      const d = await res.json();
      const logs = d.logs || [];
      renderLogs(logs);
    } catch (e) {
      // silent
    }
  }

  // This table is fed only by the Kiro account pool paths (recordSuccessLogSplit
  // and recordFailureWithDetails); forwarded requests are recorded in a separate
  // store and shown under Forwarding. With the pool switched off, an empty table
  // is therefore the correct and permanent state, which reads exactly like a
  // broken view unless it says so.
  function logsEmptyHTML() {
    const poolLive = (accountsData || []).some(a => a && a.enabled);
    if (poolLive) return '<p class="text-muted">' + escapeHtml(t('logs.empty')) + '</p>';
    return '<p class="text-muted">' + escapeHtml(t('logs.emptyPoolOff')) +
      ' <a class="text-link" href="#/forwarding/activity">' + escapeHtml(t('logs.emptyPoolOffLink')) + '</a></p>';
  }

  function renderLogs(logs) {
    logsCache = logs;
    const list = $('logsList');
    const summary = $('logsSummary');
    if (!list) return;

    const total = logs.length;
    const okCount = logs.filter(l => l.status === 'success').length;
    const errCount = total - okCount;
    summary.innerHTML =
      '<span>' + escapeHtml(t('logs.total')) + ': <strong>' + total + '</strong></span>' +
      '<span>' + escapeHtml(t('logs.success')) + ': <strong>' + okCount + '</strong></span>' +
      '<span>' + escapeHtml(t('logs.errors')) + ': <strong>' + errCount + '</strong></span>';

    const filtered = logs.filter(l => logsFilter === 'all' || l.status === logsFilter);

    if (!filtered.length) {
      // A filter that matched nothing is a different statement from a table with
      // nothing in it, so only the latter explains itself.
      list.innerHTML = total ? '<p class="text-muted">' + escapeHtml(t('logs.empty')) + '</p>' : logsEmptyHTML();
      return;
    }

    let html = '<table class="logs-table"><thead><tr>' +
      '<th>' + escapeHtml(t('logs.time')) + '</th>' +
      '<th>' + escapeHtml(t('logs.status')) + '</th>' +
      '<th>' + escapeHtml(t('logs.endpoint')) + '</th>' +
      '<th>' + escapeHtml(t('logs.model')) + '</th>' +
      '<th>' + escapeHtml(t('logs.account')) + '</th>' +
      '<th>' + escapeHtml(t('logs.tokens')) + '</th>' +
      '<th>' + escapeHtml(t('logs.duration')) + '</th>' +
      '<th>' + escapeHtml(t('logs.detail')) + '</th>' +
      '</tr></thead><tbody>';
    for (const l of filtered) {
      const isErr = l.status === 'error';
      const statusCell = '<span class="log-status log-status--' + escapeAttr(l.status) + '">' +
        escapeHtml(isErr ? t('logs.statusError') : t('logs.statusSuccess')) + '</span>';
      let detailCell;
      if (isErr) {
        detailCell = '<span class="err-badge err-badge--' + escapeAttr(l.errorType || 'unknown') + '">' +
          escapeHtml(errorTypeLabel(l.errorType || 'unknown')) + '</span> ' +
          '<span class="log-msg" title="' + escapeAttr(l.error) + '">' + escapeHtml(l.error) + '</span>';
      } else {
        detailCell = '<span class="text-muted">' + (l.credits ? (l.credits.toFixed(3) + ' cr') : '-') + '</span>';
      }
      html += '<tr>' +
        '<td>' + escapeHtml(formatLogTime(l.time)) + '</td>' +
        '<td>' + statusCell + '</td>' +
        '<td>' + escapeHtml(l.endpoint) + '</td>' +
        '<td>' + escapeHtml(l.model || '-') + '</td>' +
        '<td>' + escapeHtml(accountLabel(l.accountId)) + '</td>' +
        '<td>' + (l.tokens ? formatNum(l.tokens) : '-') + '</td>' +
        '<td>' + (l.duration ? (l.duration + 'ms') : '-') + '</td>' +
        '<td>' + detailCell + '</td>' +
        '</tr>';
    }
    html += '</tbody></table>';
    list.innerHTML = html;
  }

  async function clearLogs() {
    if (!confirm(t('logs.clearConfirm'))) return;
    await api('/logs', { method: 'DELETE' });
    renderLogs([]);
    toast(t('logs.cleared'), 'success');
  }

  function toggleLogsAutoRefresh() {
    const on = $('logsAutoRefresh').checked;
    if (logsAutoTimer) { clearInterval(logsAutoTimer); logsAutoTimer = null; }
    if (on) {
      logsAutoTimer = setInterval(() => {
        if (isActiveRoute('accounts/logs')) loadLogs();
      }, 5000);
    }
  }

  async function loadAccounts() {
    const res = await api('/accounts');
    accountsData = await res.json();
    renderAccounts();
  }
  async function loadInjectStatus() {
    const prev = injectFeatureAvailable;
    try {
      const res = await api('/inject/status', { method: 'GET' });
      const d = await res.json();
      injectFeatureAvailable = !!(d && d.available);
    } catch (e) {
      injectFeatureAvailable = false;
    }
    // loadData() runs this in parallel with loadAccounts(); if the account list
    // rendered before this flag resolved, the Inject buttons are missing. Re-render
    // once the flag becomes known so the buttons appear regardless of request order.
    if (injectFeatureAvailable !== prev && accountsData.length) renderAccounts();
  }

  // Account list
  function getFilteredAccounts() {
    return accountsData.filter(a => {
      if (filterStatus === 'enabled' && !a.enabled) return false;
      if (filterStatus === 'disabled' && (a.enabled || (a.banStatus && a.banStatus !== 'ACTIVE'))) return false;
      if (filterStatus === 'banned' && (!a.banStatus || a.banStatus === 'ACTIVE')) return false;
      if (filterKeyword) {
        const kw = filterKeyword.toLowerCase();
        if (!(a.email || '').toLowerCase().includes(kw)) return false;
      }
      return true;
    });
  }
  function onFilterChange() {
    filterKeyword = $('filterSearch').value;
    filterStatus = $('filterStatusSelect').value;
    renderAccounts();
  }
  function toggleSelectAll(checked) {
    const filtered = getFilteredAccounts();
    if (checked) filtered.forEach(a => selectedAccounts.add(a.id));
    else selectedAccounts.clear();
    renderAccounts();
    updateBatchBar();
  }
  function toggleSelectAccount(id) {
    if (selectedAccounts.has(id)) selectedAccounts.delete(id);
    else selectedAccounts.add(id);
    updateBatchBar();
  }
  function updateBatchBar() {
    const bar = $('batchBar');
    const count = selectedAccounts.size;
    const cb = $('selectAllCheckbox');
    if (cb) {
      const filtered = getFilteredAccounts();
      const selectedFiltered = filtered.filter(a => selectedAccounts.has(a.id)).length;
      cb.checked = filtered.length > 0 && selectedFiltered === filtered.length;
      cb.indeterminate = selectedFiltered > 0 && selectedFiltered < filtered.length;
    }
    if (count > 0) {
      bar.classList.remove('hidden');
      $('batchCount').textContent = String(count);
    } else {
      bar.classList.add('hidden');
    }
  }

  function formatSubscriptionLabel(type) {
    const s = (type || '').toUpperCase();
    if (s.includes('POWER')) return t('subscription.power');
    if (s.includes('PRO_PLUS') || s.includes('PROPLUS')) return t('subscription.proPlus');
    if (s.includes('PRO')) return t('subscription.pro');
    if (s.includes('FREE')) return t('subscription.free');
    return type || t('subscription.free');
  }
  function getSubBadge(type) {
    const s = (type || '').toUpperCase();
    if (s.includes('POWER')) return '<span class="badge badge-power">' + escapeHtml(formatSubscriptionLabel(type)) + '</span>';
    if (s.includes('PRO_PLUS') || s.includes('PROPLUS')) return '<span class="badge badge-proplus">' + escapeHtml(formatSubscriptionLabel(type)) + '</span>';
    if (s.includes('PRO')) return '<span class="badge badge-pro">' + escapeHtml(formatSubscriptionLabel(type)) + '</span>';
    return '<span class="badge badge-free">' + escapeHtml(formatSubscriptionLabel(type)) + '</span>';
  }
  function getTrialBadge(a) {
    if (a.trialStatus === 'ACTIVE' && a.trialUsageLimit > 0) {
      return '<span class="badge badge-trial">' + escapeHtml(t('accounts.trial')) + '</span>';
    }
    return '';
  }
  function formatTrialExpiry(ts) {
    if (!ts) return '';
    const date = new Date(ts * 1000);
    const diffDays = Math.ceil((date - new Date()) / (1000 * 60 * 60 * 24));
    if (diffDays < 0) return '(' + t('accounts.trialExpired') + ')';
    if (diffDays === 0) return '(' + t('accounts.trialToday') + ')';
    if (diffDays <= 7) return '(' + diffDays + t('accounts.trialDays') + ')';
    return '';
  }
  function formatAuthMethod(method) {
    if (!method) return '-';
    const normalized = String(method).toLowerCase();
    if (normalized === 'external_idp' || normalized === 'azuread') return t('auth.microsoft');
    if (normalized === 'idc') return t('auth.enterprise');
    if (normalized === 'social') return t('auth.social');
    if (normalized === 'api_key' || normalized === 'apikey') return t('auth.apiKey');
    if (normalized === 'builderid') return 'BuilderID';
    if (normalized === 'github') return t('local.providerGithub');
    if (normalized === 'google') return t('local.providerGoogle');
    return method;
  }
  function getStatusBadge(a) {
    const out = [];
    const isBanned = a.banStatus && a.banStatus !== 'ACTIVE';
    if (isBanned) {
      if (a.banStatus === 'BANNED') out.push('<span class="badge badge-banned">' + escapeHtml(t('accounts.banned')) + '</span>');
      else if (a.banStatus === 'SUSPENDED') out.push('<span class="badge badge-suspended">' + escapeHtml(t('accounts.suspended')) + '</span>');
      out.push('<span class="badge badge-warning">' + escapeHtml(t('accounts.disabled')) + '</span>');
    } else {
      if (!a.hasToken)
        out.push('<span class="badge badge-error">' + escapeHtml(t('accounts.noToken')) + '</span>');
      else if (a.expiresAt && a.expiresAt < Date.now() / 1000)
        out.push('<span class="badge badge-warning">' + escapeHtml(t('accounts.expired')) + '</span>');
      else
        out.push('<span class="badge badge-success">' + escapeHtml(t('accounts.normal')) + '</span>');
      out.push(a.enabled
        ? '<span class="badge badge-info">' + escapeHtml(t('accounts.enabled')) + '</span>'
        : '<span class="badge badge-warning">' + escapeHtml(t('accounts.disabled')) + '</span>');
    }
    return out.join('');
  }
  function formatTokenExpiry(ts) {
    if (!ts) return '-';
    const diff = ts - Date.now() / 1000;
    if (diff <= 0) return t('time.expired');
    if (diff < 3600) return Math.floor(diff / 60) + t('time.minutes');
    if (diff < 86400) return Math.floor(diff / 3600) + t('time.hours');
    return Math.floor(diff / 86400) + t('time.days');
  }
  // formatNum writes a count compactly: 950, 5.7K, 3.4M, 1.02B, 2.30T. K and M
  // keep one decimal; B and T keep two, because one decimal there hides tens of
  // millions. It moves up a unit as soon as the shown figure would read 1000, so
  // 999,950 is 1.0M rather than 1000.0K and 999,950,000 is 1.00B.
  const COMPACT_UNITS = ['K', 'M', 'B', 'T'];
  const COMPACT_DIGITS = [1, 1, 2, 2];
  function formatNum(n) {
    n = Number(n) || 0;
    let v = Math.abs(n);
    if (v < 1000) return String(n);
    v /= 1000;
    let i = 0;
    while (i < COMPACT_UNITS.length - 1 && v >= 1000 - 0.5 / 10 ** COMPACT_DIGITS[i]) { v /= 1000; i++; }
    return (n < 0 ? '-' : '') + v.toFixed(COMPACT_DIGITS[i]) + COMPACT_UNITS[i];
  }
  // appLocale is the locale of the language picked in the app, for numbers and
  // month names that should follow it rather than the browser's language.
  function appLocale() {
    return { en: 'en-US', vi: 'vi-VN', zh: 'zh-CN' }[currentLang];
  }
  // formatInt writes a whole number in full with the language's digit grouping.
  function formatInt(n) {
    return Math.round(Number(n) || 0).toLocaleString(appLocale());
  }
  // formatShare writes part / total as a percentage with one decimal.
  function formatShare(part, total) {
    return (total ? part / total : 0).toLocaleString(appLocale(), { style: 'percent', minimumFractionDigits: 1, maximumFractionDigits: 1 });
  }
  function applyUsageBars(root) {
    qsa('.usage-fill[data-usage-pct]', root).forEach(el => {
      const pct = Math.max(0, Math.min(100, parseFloat(el.dataset.usagePct) || 0));
      el.style.width = pct + '%';
    });
  }

  // maskProfileLabel masks the profile identifier under privacy mode. The region
  // is not a secret and stays visible; only the ARN/short-id is masked.
  function maskProfileLabel(label) {
    if (!privacyModeEnabled || !label) return label;
    return label.length <= 4 ? '***' : label.substring(0, 4) + '***';
  }

  // renderProfileLine shows the account's currently pinned Kiro profile
  // (region + short identifier) as a dedicated line, distinct from the auth
  // region badge. Data comes from the /accounts payload — no per-card API call.
  function renderProfileLine(a) {
    if (!a.hasPinnedProfile) {
      return '<div class="account-profile account-profile-none" title="' + escapeAttr(t('accounts.profileNone')) + '">' +
        '<span class="account-profile-label">' + escapeHtml(t('accounts.profileNone')) + '</span>' +
        '</div>';
    }
    const region = a.currentProfileRegion || '';
    const label = maskProfileLabel(a.currentProfileLabel || '');
    const fullTitle = t('accounts.profile') + ': ' + region + ' · ' + (a.currentProfileLabel || '');
    return '<div class="account-profile" title="' + escapeAttr(fullTitle) + '">' +
      '<span class="account-profile-tag">' + escapeHtml(t('accounts.profile')) + '</span>' +
      '<span class="account-profile-region">' + escapeHtml(region) + '</span>' +
      '<span class="account-profile-sep">·</span>' +
      '<span class="account-profile-label">' + escapeHtml(label) + '</span>' +
      '</div>';
  }

  function renderAccounts() {
    const container = $('accountsList');
    if (!container) return;
    const filtered = getFilteredAccounts();
    if (filtered.length === 0) {
      container.innerHTML = '<div class="empty-state">' + escapeHtml(t('accounts.empty')) + '</div>';
      return;
    }
    container.innerHTML = filtered.map(a => {
      const usagePct = (a.usagePercent || 0) * 100;
      const usageClass = usagePct > 90 ? 'critical' : usagePct > 70 ? 'high' : '';
      const trialPct = (a.trialUsagePercent || 0) * 100;
      const trialClass = trialPct > 90 ? 'critical' : trialPct > 70 ? 'high' : '';
      const isSelected = selectedAccounts.has(a.id);
      const weight = a.weight || 0;
      const weightBadge = weight >= 2 ? '<span class="badge badge-warning">' + escapeHtml(t('accounts.weightShort')) + ':' + weight + '</span>' : '';
      const overageBadge = renderOverageBadge(a);
      const banned = a.banStatus && a.banStatus !== 'ACTIVE';
      const idAttr = escapeAttr(a.id);
      const displayEmail = getDisplayEmail(a.email, a.id);
      const selectLabel = t('accounts.selectAccount', displayEmail);

      const refreshSvg = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M23 4v6h-6M1 20v-6h6"/><path d="M3.51 9a9 9 0 0 1 14.85-3.36L23 10M1 14l4.64 4.36A9 9 0 0 0 20.49 15"/></svg>';
      const userSvg = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M20 21v-2a4 4 0 0 0-4-4H8a4 4 0 0 0-4 4v2"/><circle cx="12" cy="7" r="4"/></svg>';
      const copySvg = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="13" height="13" rx="2" ry="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>';

      return '' +
        '<div class="account-card' + (isSelected ? ' selected' : '') + '" data-id="' + idAttr + '">' +
        '<div class="account-header">' +
        '<div class="account-info">' +
        '<input type="checkbox" class="account-checkbox" ' + (isSelected ? 'checked' : '') + ' data-id="' + idAttr + '" aria-label="' + escapeAttr(selectLabel) + '" />' +
        '<div class="account-info-text">' +
        '<div class="account-email">' + escapeHtml(displayEmail) + '</div>' +
        '<div class="account-meta">' +
        getSubBadge(a.subscriptionType) +
        getTrialBadge(a) +
        weightBadge +
        overageBadge +
        '<span class="badge badge-info">' + escapeHtml(formatAuthMethod(a.provider || a.authMethod)) + '</span>' +
        getStatusBadge(a) +
        '</div>' +
        '</div>' +
        '</div>' +
        '<div class="account-actions">' +
        '<button class="btn btn-icon btn-sm btn-ghost" data-action="refresh" data-id="' + idAttr + '" title="' + escapeAttr(t('accounts.refresh')) + '">' + refreshSvg + '</button>' +
        '<button class="btn btn-icon btn-sm btn-ghost" data-action="detail" data-id="' + idAttr + '" title="' + escapeAttr(t('accounts.detail')) + '">' + userSvg + '</button>' +
        '<button class="btn btn-icon btn-sm btn-ghost" data-action="copyJSON" data-id="' + idAttr + '" title="' + escapeAttr(t('accounts.copyJSON')) + '">' + copySvg + '</button>' +
        (banned ? '' :
          '<button class="btn btn-sm ' + (a.enabled ? 'btn-outline' : 'btn-primary') + '" data-action="toggle" data-id="' + idAttr + '" data-enabled="' + (!a.enabled) + '">' +
          escapeHtml(a.enabled ? t('accounts.disable') : t('accounts.enable')) +
          '</button>') +
        '<button class="btn btn-sm btn-secondary" data-action="test" data-id="' + idAttr + '" id="test-' + idAttr + '">' + escapeHtml(t('accounts.test')) + '</button>' +
        (injectFeatureAvailable ?
          '<button class="btn btn-sm btn-outline" data-action="inject" data-id="' + idAttr + '" id="inject-' + idAttr + '" title="Ghi credential vào Kiro IDE để đăng nhập account này">Inject</button>' : '') +
        '<button class="btn btn-sm btn-danger" data-action="delete" data-id="' + idAttr + '">' + escapeHtml(t('accounts.delete')) + '</button>' +
        '</div>' +
        '</div>' +
        renderProfileLine(a) +
        (a.usageLimit > 0 ?
          '<div class="account-usage">' +
          '<div class="usage-label">' + escapeHtml(t('accounts.mainQuota')) + '</div>' +
          '<div class="usage-bar"><div class="usage-fill ' + usageClass + '" data-usage-pct="' + escapeAttr(usagePct) + '"></div></div>' +
          '<div class="usage-text"><span>' + (a.usageCurrent != null ? formatNumber(a.usageCurrent, 1) : 0) + ' / ' + (a.usageLimit != null ? formatNumber(a.usageLimit, 0) : 0) + '</span><span>' + usagePct.toFixed(1) + '%</span></div>' +
          '</div>' : '') +
        (a.trialUsageLimit > 0 ?
          '<div class="account-usage">' +
          '<div class="usage-label">' + escapeHtml(t('accounts.trialQuota')) + ' ' + escapeHtml(formatTrialExpiry(a.trialExpiresAt)) + '</div>' +
          '<div class="usage-bar"><div class="usage-fill ' + trialClass + '" data-usage-pct="' + escapeAttr(trialPct) + '"></div></div>' +
          '<div class="usage-text"><span>' + (a.trialUsageCurrent != null ? formatNumber(a.trialUsageCurrent, 1) : 0) + ' / ' + (a.trialUsageLimit != null ? formatNumber(a.trialUsageLimit, 0) : 0) + '</span><span>' + trialPct.toFixed(1) + '%</span></div>' +
          '</div>' : '') +
        '<div class="account-stats">' +
        '<div class="account-stat"><div class="account-stat-value">' + formatNum(a.requestCount || 0) + '</div><div class="account-stat-label">' + escapeHtml(t('accounts.requests')) + '</div></div>' +
        '<div class="account-stat"><div class="account-stat-value">' + formatNum(a.totalTokens || 0) + '</div><div class="account-stat-label">' + escapeHtml(t('accounts.tokens')) + '</div></div>' +
        '<div class="account-stat"><div class="account-stat-value">' + formatNumber(a.totalCredits || 0, 1) + '</div><div class="account-stat-label">' + escapeHtml(t('accounts.credits')) + '</div></div>' +
        '<div class="account-stat"><div class="account-stat-value">' + escapeHtml(formatTokenExpiry(a.expiresAt)) + '</div><div class="account-stat-label">' + escapeHtml(t('accounts.expiry')) + '</div></div>' +
        '</div>' +
        '</div>';
    }).join('');
    applyUsageBars(container);
    enhanceCustomSelects(container);
  }

  // Account actions
  async function refreshAccount(id, card) {
    if (card) card.classList.add('loading');
    try {
      const res = await api('/accounts/' + id + '/refresh', { method: 'POST' });
      const d = await res.json();
      if (d.success) loadAccounts();
      else toastError(t('accounts.refreshFailed') + ': ' + (d.error || ''));
    } catch (e) {
      toastError(t('accounts.refreshFailed'));
    }
    if (card) card.classList.remove('loading');
  }
  async function injectAccount(id, btn) {
    const acc = accountsData.find(a => a.id === id);
    const email = acc ? getDisplayEmail(acc.email, acc.id) : id;
    const ok = await confirmAction(
      'Ghi credential của "' + email + '" vào Kiro IDE trên máy này? File đăng nhập hiện tại sẽ bị ghi đè. Sau khi xong, hãy khởi động lại Kiro IDE.',
      { title: 'Inject vào Kiro IDE', confirmText: 'Inject' }
    );
    if (!ok) return;
    if (btn) btn.setAttribute('aria-busy', 'true');
    try {
      const res = await api('/inject', { method: 'POST', body: JSON.stringify({ id }) });
      const d = await res.json();
      if (res.ok && d.success) {
        toast(d.message || 'Đã ghi credential. Khởi động lại Kiro IDE để đăng nhập.', 'success', { duration: 8000 });
        if (d.cliNote) toastWarning(d.cliNote, { duration: 8000 });
      } else {
        toastError('Inject thất bại: ' + (d.error || t('common.failed')));
      }
    } catch (e) {
      toastError((e && e.message) || t('common.failed'));
    }
    if (btn) btn.removeAttribute('aria-busy');
  }
  async function toggleAccount(id, enabled) {
    await api('/accounts/' + id, { method: 'PUT', body: JSON.stringify({ enabled }) });
    loadAccounts();
  }
  async function deleteAccount(id) {
    const ok = await confirmAction(t('accounts.confirmDelete'), {
      title: t('accounts.delete'),
      confirmText: t('accounts.delete'),
      variant: 'danger'
    });
    if (!ok) return;
    try {
      const res = await api('/accounts/' + id, { method: 'DELETE' });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) throw new Error(d.error || t('common.failed'));
      toast(t('accounts.deleteSuccess'), 'danger', { icon: 'fa-solid fa-trash' });
      loadAccounts(); loadStats();
    } catch (e) {
      toast((e && e.message) || t('common.failed'), 'error');
    }
  }
  function credentialImportPayloadFromFullAccount(a) {
    const payload = {
      clientId: a.clientId || '',
      clientSecret: a.clientSecret || '',
      accessToken: a.accessToken || '',
      refreshToken: a.refreshToken || ''
    };
    if (a.authMethod) payload.authMethod = a.authMethod;
    if (a.provider) payload.provider = a.provider;
    if (a.tokenEndpoint) payload.tokenEndpoint = a.tokenEndpoint;
    if (a.issuerUrl) payload.issuerUrl = a.issuerUrl;
    if (a.scopes) payload.scopes = a.scopes;
    if (a.userId) payload.userId = a.userId;
    if (a.profileArn) payload.profileArn = a.profileArn;
    if (a.region) payload.region = a.region;
    // Kiro Hosted SSO metadata: copied JSON must keep these or the account
    // re-imports as social and fails auth.
    if (a.idpClientId) payload.idpClientId = a.idpClientId;
    if (a.loginHint) payload.loginHint = a.loginHint;
    if (a.idpTokenEndpoint) payload.idpTokenEndpoint = a.idpTokenEndpoint;
    if (a.expiresAt) payload.expiresAt = a.expiresAt;
    return payload;
  }
  function credentialImportPayloadFromExportAccount(a) {
    const credentials = a.credentials || {};
    return credentialImportPayloadFromFullAccount({
      clientId: credentials.clientId,
      clientSecret: credentials.clientSecret,
      accessToken: credentials.accessToken,
      refreshToken: credentials.refreshToken,
      authMethod: credentials.authMethod || a.authMethod,
      provider: credentials.provider || a.provider || a.idp,
      tokenEndpoint: credentials.tokenEndpoint,
      issuerUrl: credentials.issuerUrl,
      scopes: credentials.scopes,
      idpClientId: credentials.idpClientId || a.idpClientId,
      loginHint: credentials.loginHint || a.loginHint,
      idpTokenEndpoint: credentials.idpTokenEndpoint || a.idpTokenEndpoint,
      expiresAt: credentials.expiresAt || a.expiresAt,
      userId: a.userId,
      profileArn: a.profileArn,
      region: credentials.region || a.region
    });
  }
  async function copyAccountJSON(id, btn) {
    try {
      const jsonPromise = api('/accounts/' + id + '/full').then(async res => {
        if (!res.ok) throw new Error('Failed');
        const a = await res.json();
        return JSON.stringify(credentialImportPayloadFromFullAccount(a), null, 2);
      });
      await copyText(jsonPromise);
      flashCopySuccess(btn);
      toastPrimary(t('accounts.copyJSONSuccess'));
    } catch (e) {
      toastError(t('common.failed'));
    }
  }
  function flashCopySuccess(btn) {
    if (!btn) return;
    const html = btn.innerHTML, cls = btn.className;
    btn.disabled = true;
    btn.className = 'btn btn-icon btn-sm btn-success';
    btn.innerHTML = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="20 6 9 17 4 12"/></svg>';
    setTimeout(() => { btn.disabled = false; btn.className = cls; btn.innerHTML = html; }, 800);
  }

  // Batch actions
  async function batchAction(action) {
    const ids = Array.from(selectedAccounts);
    if (!ids.length) return;
    const confirmKey = 'batch.confirm' + action.charAt(0).toUpperCase() + action.slice(1);
    const ok = await confirmAction(t(confirmKey, ids.length), {
      title: t('common.confirm'),
      confirmText: t('common.confirm'),
      variant: action === 'disable' ? 'danger' : 'primary'
    });
    if (!ok) return;
    const dismiss = toast(t('batch.processing'), 'info', { duration: 0 });
    try {
      const res = await api('/accounts/batch', { method: 'POST', body: JSON.stringify({ ids, action }) });
      const d = await res.json();
      if (!res.ok || !d.success) throw new Error(d.error || t('common.failed'));
      dismiss();
      if (action === 'refresh') {
        toast(t('batch.refreshResult', d.refreshed || 0, d.failed || 0), d.failed ? 'warning' : 'success');
      } else if (action === 'enable') {
        toast(t('batch.enableResult', d.count || ids.length), 'success');
      } else if (action === 'disable') {
        toast(t('batch.disableResult', d.count || ids.length), 'success');
      } else {
        toast(t('batch.done'), 'success');
      }
      selectedAccounts.clear();
      updateBatchBar();
      loadAccounts(); loadStats();
    } catch (e) {
      dismiss();
      toast((e && e.message) || t('common.failed'), 'error');
    }
  }
  async function batchRefreshModels() {
    const ids = Array.from(selectedAccounts);
    if (!ids.length) return;
    const confirmed = await confirmAction(t('batch.confirmRefreshModels', ids.length), {
      title: t('models.refreshAll'),
      confirmText: t('common.confirm')
    });
    if (!confirmed) return;
    const dismiss = toast(t('detail.refreshModelCache') + '…', 'info', { duration: 0 });
    let ok = 0, fail = 0;
    for (const id of ids) {
      try {
        const res = await api('/accounts/' + id + '/models/refresh', { method: 'POST' });
        const d = await res.json();
        if (d.success) ok++; else fail++;
      } catch { fail++; }
    }
    dismiss();
    toast(t('batch.refreshModelsResult', ok, fail), fail ? 'warning' : 'success');
    selectedAccounts.clear();
    updateBatchBar();
    loadAccounts();
  }
  async function batchDelete() {
    const ids = Array.from(selectedAccounts);
    if (!ids.length) return;
    const confirmed = await confirmAction(t('batch.confirmDelete', ids.length), {
      title: t('accounts.delete'),
      confirmText: t('accounts.delete'),
      variant: 'danger'
    });
    if (!confirmed) return;
    const dismiss = toast(t('batch.deleting'), 'info', { duration: 0 });
    let ok = 0, fail = 0;
    for (const id of ids) {
      try {
        const res = await api('/accounts/' + id, { method: 'DELETE' });
        const d = await res.json().catch(() => ({}));
        if (res.ok && d.success !== false) ok++; else fail++;
      } catch { fail++; }
    }
    dismiss();
    toast(t('batch.deleteResult', ok, fail), fail ? 'warning' : 'success', { icon: 'fa-solid fa-trash' });
    selectedAccounts.clear();
    updateBatchBar();
    loadAccounts(); loadStats();
  }
  async function refreshAllModels() {
    const ok = await confirmAction(t('models.confirmRefreshAll'), {
      title: t('models.refreshAll'),
      confirmText: t('models.refreshAll')
    });
    if (!ok) return;
    const dismiss = toast(t('detail.refreshModelCache') + '…', 'info', { duration: 0 });
    try {
      const res = await api('/accounts/models/refresh', { method: 'POST' });
      const d = await res.json();
      dismiss();
      toast(t('models.refreshAllDone', d.refreshed || 0), 'success');
    } catch (e) {
      dismiss();
      toast(t('common.failed'), 'error');
    }
  }
  async function refreshAccountModels(id) {
    const dismiss = toast(t('detail.refreshModelCache') + '…', 'info', { duration: 0 });
    try {
      const res = await api('/accounts/' + id + '/models/refresh', { method: 'POST' });
      const d = await res.json();
      dismiss();
      if (d.success) toast(t('detail.refreshModelCache') + ' · ' + (d.count || 0), 'success');
      else toast(t('common.failed') + (d.error ? ': ' + d.error : ''), 'error');
    } catch (e) {
      dismiss();
      toast(t('common.failed'), 'error');
    }
  }

  // Detail modal
  function detailItem(label, value) {
    return '<div class="detail-item"><div class="detail-label">' + escapeHtml(label) + '</div><div class="detail-value">' + escapeHtml(value) + '</div></div>';
  }
  function showDetail(id) {
    const a = accountsData.find(x => x.id === id);
    if (!a) return;
    const idAttr = escapeAttr(id);
    $('detailBody').innerHTML =
      '<div class="detail-section"><h4>' + escapeHtml(t('detail.basicInfo')) + '</h4><div class="detail-grid">' +
      detailItem(t('detail.email'), getDisplayEmail(a.email, null)) +
      detailItem(t('detail.userId'), a.userId || '-') +
      detailItem(t('detail.authMethod'), formatAuthMethod(a.provider || a.authMethod)) +
      detailItem(t('detail.region'), a.region || 'us-east-1') +
      '</div></div>' +

      '<div class="detail-section"><h4>' + escapeHtml(t('detail.machineId')) + '</h4><div class="machine-id-row">' +
      '<input type="text" id="machineIdInput" value="' + escapeAttr(a.machineId || '') + '" placeholder="UUID" />' +
      '<button class="btn btn-sm btn-outline" id="generateMachineIdBtn" type="button">' + escapeHtml(t('detail.generate')) + '</button>' +
      '<button class="btn btn-sm btn-primary" data-detail-action="saveMachineId" data-id="' + idAttr + '" type="button">' + escapeHtml(t('detail.save')) + '</button>' +
      '</div></div>' +

      '<div class="detail-section"><h4>' + escapeHtml(t('detail.weight')) + '</h4>' +
      '<div class="form-group">' +
      '<input type="number" id="weightInput" value="' + (a.weight || 0) + '" min="0" max="10" />' +
      '<small>' + escapeHtml(t('detail.weightHint')) + '</small>' +
      '</div>' +
      '<button class="btn btn-sm btn-primary" data-detail-action="saveWeight" data-id="' + idAttr + '" type="button">' + escapeHtml(t('detail.save')) + '</button>' +
      '</div>' +

      '<div class="detail-section">' +
      '<h4>' + escapeHtml(t('detail.overage')) +
      ' <button class="btn btn-sm btn-outline" data-detail-action="refreshOverage" data-id="' + idAttr + '" type="button">' + escapeHtml(t('detail.overageRefresh')) + '</button>' +
      '</h4>' +
      '<p class="help-block">' + escapeHtml(t('detail.overageHint')) + '</p>' +
      renderOverageBlock(a, idAttr) +
      '</div>' +

      '<div class="detail-section"><h4>' + escapeHtml(t('detail.proxyURL')) + '</h4><div class="machine-id-row">' +
      '<input type="text" id="proxyURLInput" value="' + escapeAttr(a.proxyURL || '') + '" placeholder="socks5://host:port" />' +
      '<button class="btn btn-sm btn-primary" data-detail-action="saveProxyURL" data-id="' + idAttr + '" type="button">' + escapeHtml(t('detail.save')) + '</button>' +
      '</div><p class="help-block">' + escapeHtml(t('detail.proxyHint')) + '</p></div>' +

      '<div class="detail-section"><h4>' + escapeHtml(t('detail.subscription')) + '</h4><div class="detail-grid">' +
      detailItem(t('detail.subscriptionType'), a.subscriptionTitle || (a.subscriptionType ? formatSubscriptionLabel(a.subscriptionType) : '-')) +
      detailItem(t('detail.tokenExpiry'), a.expiresAt ? new Date(a.expiresAt * 1000).toLocaleString() : '-') +
      detailItem(t('detail.mainQuota'), (a.usageCurrent != null ? formatNumber(a.usageCurrent, 1) : 0) + ' / ' + (a.usageLimit != null ? formatNumber(a.usageLimit, 0) : 0)) +
      detailItem(t('detail.resetDate'), a.nextResetDate || '-') +
      (a.trialUsageLimit > 0 ?
        detailItem(t('detail.trialQuota'), (a.trialUsageCurrent != null ? formatNumber(a.trialUsageCurrent, 1) : 0) + ' / ' + formatNumber(a.trialUsageLimit, 0)) +
        detailItem(t('detail.trialStatus'), a.trialStatus || '-') +
        detailItem(t('detail.trialExpiry'), a.trialExpiresAt ? new Date(a.trialExpiresAt * 1000).toLocaleString() : '-')
        : '') +
      '</div></div>' +

      '<div class="detail-section"><h4>' + escapeHtml(t('detail.statistics')) + '</h4><div class="detail-grid">' +
      detailItem(t('detail.requestCount'), formatNum(a.requestCount || 0)) +
      detailItem(t('detail.errorCount'), formatNum(a.errorCount || 0)) +
      detailItem(t('detail.totalTokens'), formatNum(a.totalTokens || 0)) +
      detailItem(t('detail.totalCredits'), formatNumber(a.totalCredits || 0, 2)) +
      '</div></div>' +

      '<div class="detail-section">' +
      '<h4>' + escapeHtml(t('detail.models')) +
      ' <button class="btn btn-sm btn-outline" data-detail-action="loadModels" data-id="' + idAttr + '" type="button">' + escapeHtml(t('detail.loadModels')) + '</button>' +
      ' <button class="btn btn-sm btn-outline" data-detail-action="refreshModels" data-id="' + idAttr + '" type="button">' + escapeHtml(t('detail.refreshModelCache')) + '</button>' +
      '</h4>' +
      '<div id="modelsList" class="model-list"></div>' +
      '</div>' +

      '<div class="detail-section">' +
      '<h4>' + escapeHtml(t('detail.profiles')) +
      ' <button class="btn btn-sm btn-outline" data-detail-action="discoverProfiles" data-id="' + idAttr + '" type="button">' + escapeHtml(t('detail.discover')) + '</button>' +
      '</h4>' +
      '<div id="profilesList" class="model-list"><p class="empty-state">' + escapeHtml(t('detail.profilesHint')) + '</p></div>' +
      '</div>';

    openDialog('detailModal');
  }

  // discoverProfiles lists an account's profiles across all candidate regions and
  // renders a picker. Selecting a profile pins it (with a confirm) and refreshes
  // that account's model cache. No secrets are shown or stored.
  async function discoverProfiles(id) {
    const c = $('profilesList');
    if (!c) return;
    c.innerHTML = '<p class="empty-state">' + escapeHtml(t('detail.loading')) + '</p>';
    let btns = document.querySelectorAll('[data-detail-action="discoverProfiles"][data-id="' + id + '"]');
    btns.forEach(b => { b.disabled = true; });
    try {
      const res = await api('/accounts/' + id + '/profiles');
      const d = await res.json();
      if (!res.ok || !d.profiles || d.profiles.length === 0) {
        c.innerHTML = '<p class="message message-error">' + escapeHtml(d.error || t('detail.noProfiles')) + '</p>';
        return;
      }
      let pinnedArn = '';
      try {
        const pr = await api('/accounts/' + id + '/profile');
        const pd = await pr.json();
        if (pd.pinned) pinnedArn = pd.pinned.arn || '';
      } catch (e) { /* non-fatal */ }

      const warn = (d.regionErrors && Object.keys(d.regionErrors).length)
        ? '<p class="message message-warning">' + escapeHtml(t('detail.profileRegionsFailed', Object.keys(d.regionErrors).join(', '))) + '</p>'
        : '';
      c.innerHTML = warn + d.profiles.map(p => {
        const isPinned = p.arn === pinnedArn;
        const tag = isPinned ? ' <span class="credit-ratio">' + escapeHtml(t('detail.profilePinned')) + '</span>' : '';
        const disabled = isPinned ? ' disabled' : '';
        return '<div class="model-item">' +
          '<div class="model-name">' + escapeHtml(p.displayName || p.arn) + tag + '</div>' +
          '<div class="model-info">' + escapeHtml(p.region) + ' — ' + escapeHtml(p.arn) + '</div>' +
          '<button class="btn btn-sm btn-primary" data-profile-select="1" data-id="' + escapeHtml(id) +
          '" data-arn="' + escapeHtml(p.arn) + '" data-region="' + escapeHtml(p.region) + '" type="button"' + disabled + '>' + escapeHtml(t('detail.profileUse')) + '</button>' +
          '</div>';
      }).join('');
    } catch (e) {
      c.innerHTML = '<p class="message message-error">' + escapeHtml(t('detail.loadFailed')) + '</p>';
    } finally {
      btns.forEach(b => { b.disabled = false; });
    }
  }

  async function selectProfile(id, arn, region, btn) {
    if (!confirm(t('detail.profileSwitchConfirm', arn, region))) return;
    if (btn) btn.disabled = true;
    try {
      const res = await api('/accounts/' + id + '/profile', {
        method: 'POST',
        body: JSON.stringify({ arn: arn, region: region }),
      });
      const d = await res.json();
      if (res.ok && d.success) {
        if (d.modelCacheRefreshed) {
          toast(t('detail.profileSwitchedModels', d.modelCount != null ? d.modelCount : 0), 'success');
        } else {
          toast(t('detail.profileSwitched'), 'success');
        }
        loadAccounts();
        discoverProfiles(id);
      } else {
        toast(d.error || t('detail.profileSwitchFailed'), 'error');
        if (btn) btn.disabled = false;
      }
    } catch (e) {
      toast(t('detail.profileSwitchFailed'), 'error');
      if (btn) btn.disabled = false;
    }
  }
  async function loadModels(id) {
    const c = $('modelsList');
    c.innerHTML = '<p class="empty-state">' + escapeHtml(t('detail.loading')) + '</p>';
    try {
      const res = await api('/accounts/' + id + '/models');
      const d = await res.json();
      if (d.success && d.models) {
        const sorted = d.models.slice().sort((a, b) => {
          if (a.modelId === 'auto') return -1;
          if (b.modelId === 'auto') return 1;
          return (a.rateMultiplier || 1) - (b.rateMultiplier || 1);
        });
        c.innerHTML = sorted.map(m => {
          const ratio = m.rateMultiplier || 1;
          return '<div class="model-item">' +
            '<div class="model-name">' + escapeHtml(m.modelId) + '</div>' +
            '<div class="model-credit"><span class="credit-ratio">' + escapeHtml(t('detail.creditMultiplier', ratio)) + '</span></div>' +
            '<div class="model-info">' + escapeHtml(m.description || '') + '</div>' +
            '</div>';
        }).join('') || '<p class="empty-state">' + escapeHtml(t('detail.noModels')) + '</p>';
      } else {
        c.innerHTML = '<p class="message message-error">' + escapeHtml(t('detail.loadFailed')) + ': ' + escapeHtml(d.error || '') + '</p>';
        toast(t('detail.loadFailed') + (d.error ? ': ' + d.error : ''), 'error');
      }
    } catch (e) {
      c.innerHTML = '<p class="message message-error">' + escapeHtml(t('detail.loadFailed')) + '</p>';
      toast(t('detail.loadFailed'), 'error');
    }
  }
  async function generateMachineId() {
    try {
      const res = await api('/generate-machine-id');
      const d = await res.json();
      if (d.machineId) $('machineIdInput').value = d.machineId;
    } catch (e) {
      toast(t('detail.generateFailed'), 'error');
    }
  }
  async function putAccount(id, body, successMsg) {
    try {
      const res = await api('/accounts/' + id, { method: 'PUT', body: JSON.stringify(body) });
      const d = await res.json();
      if (d.success) {
        toast(successMsg, 'success');
        loadAccounts();
      } else {
        toast(t('detail.saveFailed') + (d.error ? ': ' + d.error : ''), 'error');
      }
    } catch (e) {
      toast(t('detail.saveFailed'), 'error');
    }
  }
  async function saveMachineId(id) {
    const m = $('machineIdInput').value.trim();
    if (m && !/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(m) && !/^[0-9a-f]{32}$/i.test(m)) {
      toast(t('detail.machineIdError'), 'warning'); return;
    }
    await putAccount(id, { machineId: m }, t('detail.saved'));
  }
  async function saveWeight(id) {
    const weight = parseInt($('weightInput').value, 10) || 0;
    await putAccount(id, { weight }, t('detail.saved'));
  }
  function renderOverageBadge(a) {
    const status = (a.overageStatus || '').toUpperCase();
    if (status === 'ENABLED') {
      return '<span class="badge badge-warning">' + escapeHtml(t('accounts.overageOn')) + '</span>';
    }
    if (status === 'DISABLED') {
      return '<span class="badge badge-muted">' + escapeHtml(t('accounts.overageOff')) + '</span>';
    }
    return '';
  }
  function renderOverageBlock(a, idAttr) {
    const status = (a.overageStatus || '').toUpperCase();
    const capable = !a.overageCapability || a.overageCapability === 'OVERAGE_CAPABLE';
    const checked = status === 'ENABLED';
    const checkedAt = a.overageCheckedAt ? new Date(a.overageCheckedAt * 1000).toLocaleString() : '-';
    const statusText = status === 'ENABLED' ? t('detail.overageEnabled')
      : status === 'DISABLED' ? t('detail.overageDisabled')
      : t('detail.overageUnknown');
    const disabledAttr = capable ? '' : ' disabled';
    return '<div class="form-group flex items-center gap-2">' +
      '<label class="switch"><input type="checkbox" id="overageSwitchInput-' + idAttr + '" data-detail-action="toggleOverage" data-id="' + idAttr + '" ' + (checked ? 'checked' : '') + disabledAttr + ' /><span class="slider"></span></label>' +
      '<span id="overageSwitchLabel-' + idAttr + '">' + escapeHtml(statusText) + '</span>' +
      '</div>' +
      (capable ? '' : '<p class="help-block" style="color:#ef4444">' + escapeHtml(t('detail.overageNotCapable')) + '</p>') +
      '<div class="detail-grid">' +
      detailItem(t('detail.overageStatus'), status || '-') +
      detailItem(t('detail.overageCap'), a.overageCap ? '$' + Number(a.overageCap).toFixed(2) : '-') +
      detailItem(t('detail.overageRate'), a.overageRate ? '$' + Number(a.overageRate).toFixed(4) : '-') +
      detailItem(t('detail.overageCurrent'), a.currentOverages ? '$' + Number(a.currentOverages).toFixed(4) : '$0') +
      detailItem(t('detail.overageCheckedAt'), checkedAt) +
      '</div>';
  }
  async function toggleOverageSwitch(id, inputEl) {
    const desired = inputEl.checked;
    const labelEl = $('overageSwitchLabel-' + id);
    const oldLabel = labelEl ? labelEl.textContent : '';
    inputEl.disabled = true;
    if (labelEl) labelEl.textContent = t('detail.overageSwitching');
    try {
      const res = await api('/accounts/' + encodeURIComponent(id) + '/overage', {
        method: 'POST',
        body: JSON.stringify({ enabled: desired }),
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) {
        throw new Error(d.error || t('accounts.overageSwitchFailed'));
      }
      if (labelEl) {
        labelEl.textContent = d.overageStatus === 'ENABLED' ? t('detail.overageEnabled')
          : d.overageStatus === 'DISABLED' ? t('detail.overageDisabled')
          : t('detail.overageUnknown');
      }
      inputEl.checked = d.overageStatus === 'ENABLED';
      await loadAccounts();
    } catch (e) {
      inputEl.checked = !desired;
      if (labelEl) labelEl.textContent = oldLabel;
      toast(t('accounts.overageSwitchFailed') + ': ' + (e.message || e), 'warning');
    } finally {
      inputEl.disabled = false;
    }
  }
  async function refreshAccountOverage(id) {
    try {
      const res = await api('/accounts/' + encodeURIComponent(id) + '/overage', { method: 'GET' });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) {
        throw new Error(d.error || t('accounts.overageSwitchFailed'));
      }
      await loadAccounts();
      showDetail(id);
    } catch (e) {
      toast(t('accounts.overageSwitchFailed') + ': ' + (e.message || e), 'warning');
    }
  }
  async function saveProxyURL(id) {
    const url = $('proxyURLInput').value.trim();
    if (url && !/^(socks5|socks5h|http|https):\/\//.test(url)) {
      toast(t('detail.proxyFormatError'), 'warning'); return;
    }
    await putAccount(id, { proxyURL: url }, t('detail.proxySaved'));
  }
  function closeDetailModal() { closeDialog('detailModal'); }

  // Test flow
  function getTestAccount(id) {
    return accountsData.find(a => a.id === id) || null;
  }
  function getTestModelValue() {
    const choice = $('testModelChoice');
    return (choice && choice.value.trim()) || 'claude-sonnet-4';
  }
  function renderTestLog() {
    const c = $('testModalLog');
    if (!c) return;
    if (!testLogs.length) {
      c.innerHTML = '<div class="test-log-empty">' + escapeHtml(t('accounts.testLog.empty')) + '</div>';
      return;
    }
    c.innerHTML = testLogs.map(log =>
      '<div class="test-log-line ' + escapeAttr(log.type || 'info') + '">' +
      '<span class="test-log-time">' + escapeHtml(log.time) + '</span>' +
      '<span class="test-log-message">' + escapeHtml(log.msg) + '</span>' +
      '</div>'
    ).join('');
    c.scrollTop = c.scrollHeight;
  }
  function addTestLog(msg, type) {
    const time = new Date().toLocaleTimeString();
    testLogs.push({ time, msg, type });
    if (testLogs.length > 100) testLogs.shift();
    renderTestLog();
  }
  function clearTestLog() {
    testLogs = [];
    renderTestLog();
  }
  function renderTestModal() {
    const body = $('testBody');
    if (!body) return;
    const acc = getTestAccount(testModalAccountId);
    const idAttr = escapeAttr(testModalAccountId);
    const email = acc ? getDisplayEmail(acc.email, acc.id) : testModalAccountId;
    const proxy = acc ? (acc.proxyURL || t('accounts.testLog.globalProxy')) : '?';
    const statusText = testModalLoadingModels
      ? t('accounts.testModelsLoading')
      : testModalModelError
        ? t('accounts.testModelsFallback')
        : t('accounts.testModelsReady', testModalModels.length);
    const modelField = testModalLoadingModels
      ? '<div class="test-model-loading">' + escapeHtml(t('accounts.testModelsLoading')) + '</div>'
      : testModalModels.length
        ? '<select id="testModelChoice">' +
        testModalModels.map(m => '<option value="' + escapeAttr(m) + '">' + escapeHtml(m) + '</option>').join('') +
        '</select>'
        : '<input type="text" id="testModelChoice" placeholder="claude-sonnet-4" value="claude-sonnet-4" />';

    body.innerHTML =
      '<div class="test-modal-account">' +
      '<div class="test-modal-account-main">' +
      '<div class="test-modal-email">' + escapeHtml(email) + '</div>' +
      '<div class="test-modal-meta">' +
      '<span>' + escapeHtml(formatAuthMethod(acc && (acc.provider || acc.authMethod))) + '</span>' +
      '<span>' + escapeHtml(proxy) + '</span>' +
      '</div>' +
      '</div>' +
      '<span class="test-modal-status">' + escapeHtml(statusText) + '</span>' +
      '</div>' +
      '<div class="test-modal-grid">' +
      '<div class="form-group test-model-field">' +
      '<label for="testModelChoice">' + escapeHtml(t('accounts.selectModel')) + '</label>' +
      modelField +
      '</div>' +
      '<div class="test-log-card">' +
      '<div class="test-log-header">' +
      '<span class="test-log-title">' + escapeHtml(t('accounts.testLog.title')) + '</span>' +
      '<button class="btn btn-xs btn-outline test-log-clear" id="testLogClear" type="button">' + escapeHtml(t('accounts.testLog.clear')) + '</button>' +
      '</div>' +
      '<div class="test-log-content" id="testModalLog"></div>' +
      '</div>' +
      '</div>' +
      '<div class="modal-footer">' +
      '<button class="btn btn-secondary" id="testModalCancelBtn" type="button">' + escapeHtml(t('common.close')) + '</button>' +
      '<button class="btn btn-primary" id="testRunBtn" data-id="' + idAttr + '" type="button" ' + (testModalLoadingModels ? 'disabled' : '') + '>' + escapeHtml(t('accounts.test')) + '</button>' +
      '</div>';

    if (!testModalLoadingModels) enhanceCustomSelects(body);
    renderTestLog();
  }
  async function testAccount(id) {
    testModalAccountId = id;
    testModalModels = [];
    testModalLoadingModels = true;
    testModalModelError = false;
    testModalRunning = false;
    testLogs = [];
    renderTestModal();
    openDialog('testModal');
    try {
      const res = await api('/accounts/' + id + '/models/cached');
      const d = await res.json();
      testModalModels = Array.isArray(d.models) ? d.models.slice().sort() : [];
    } catch (e) {
      testModalModelError = true;
    } finally {
      testModalLoadingModels = false;
      renderTestModal();
    }
  }
  function closeTestModal() {
    closeAllCustomSelects();
    closeDialog('testModal');
  }
  async function runTestAccount(id, model) {
    if (testModalRunning) return;
    testModalRunning = true;
    const modalBtn = $('testRunBtn');
    if (modalBtn) modalBtn.setAttribute('aria-busy', 'true');
    const acc = accountsData.find(a => a.id === id);
    const email = acc ? getDisplayEmail(acc.email, acc.id) : id;
    const proxy = acc ? (acc.proxyURL || t('accounts.testLog.globalProxy')) : '?';
    addTestLog(t('accounts.testLog.start', email, model, proxy), 'info');
    try {
      const startTime = Date.now();
      const res = await api('/accounts/' + id + '/test', { method: 'POST', body: JSON.stringify({ model }) });
      const elapsed = ((Date.now() - startTime) / 1000).toFixed(1);
      const d = await res.json();
      if (d.success) {
        addTestLog(t('accounts.testLog.success', email, elapsed, d.reply), 'ok');
      } else {
        addTestLog(t('accounts.testLog.failed', email, elapsed, d.error || t('common.unknownError')), 'err');
      }
    } catch (e) {
      addTestLog(t('accounts.testLog.error', email, e.message), 'err');
    }
    testModalRunning = false;
    if (modalBtn) modalBtn.removeAttribute('aria-busy');
  }

  // Settings
  async function loadSettings() {
    const res = await api('/settings');
    const d = await res.json();
    $('requireApiKey').checked = d.requireApiKey;
    $('allowOverUsage').checked = d.allowOverUsage || false;
    if ($('managedSessions')) $('managedSessions').checked = d.managedSessions || false;
    $('maxPayloadBytes').value = String(d.maxPayloadBytes || 2000000);
    if ($('publicModelCatalog')) $('publicModelCatalog').value = d.publicModelCatalog || '';
    await Promise.all([loadThinkingConfig(), loadEndpointConfig(), loadProxyConfig(), loadPromptFilter(), loadTokenOpt(true), loadMemoryConfig(), loadWebSearchConfig(), loadApiKeys(), loadUpstreams(), loadSecurityConfig(), loadKiroGoModels()]);
    refreshCustomSelects();
  }
  async function loadThinkingConfig() {
    const res = await api('/thinking');
    const d = await res.json();
    $('thinkingSuffix').value = d.suffix || '-thinking';
    $('openaiThinkingFormat').value = d.openaiFormat || 'reasoning_content';
    $('claudeThinkingFormat').value = d.claudeFormat || 'thinking';
    // The server stores "let the model choose" as an empty string; the picker
    // spells that "auto".
    $('thinkingDefaultEffort').value = d.defaultEffort || 'auto';
    $('advertiseEffortModels').checked = d.advertiseEffortModels || false;
  }
  async function saveThinkingConfig() {
    const res = await api('/thinking', {
      method: 'POST', body: JSON.stringify({
        suffix: $('thinkingSuffix').value || '-thinking',
        openaiFormat: $('openaiThinkingFormat').value,
        claudeFormat: $('claudeThinkingFormat').value,
        defaultEffort: $('thinkingDefaultEffort').value,
        advertiseEffortModels: $('advertiseEffortModels').checked
      })
    });
    const d = await res.json();
    if (d.success) toast(t('settings.thinkingSaved'), 'success');
    else toast(t('common.saveFailed') + ': ' + (d.error || ''), 'error');
  }
  async function loadEndpointConfig() {
    const res = await api('/endpoint');
    const d = await res.json();
    $('preferredEndpoint').value = d.preferredEndpoint || 'auto';
    $('endpointFallback').checked = d.endpointFallback !== false;
  }
  async function saveEndpointConfig() {
    const res = await api('/endpoint', {
      method: 'POST', body: JSON.stringify({
        preferredEndpoint: $('preferredEndpoint').value,
        endpointFallback: $('endpointFallback').checked
      })
    });
    const d = await res.json();
    if (d.success) toast(t('settings.endpointSaved'), 'success');
    else toast(t('common.saveFailed') + ': ' + (d.error || ''), 'error');
  }
  async function loadSecurityConfig() {
    const res = await api('/security');
    const d = await res.json();
    $('adminAllowlist').value = (d.adminAllowlist || []).join('\n');
    $('trustProxy').checked = !!d.trustProxy;
    $('tlsCertFile').value = d.tlsCertFile || '';
    $('tlsKeyFile').value = d.tlsKeyFile || '';
    $('secYourIp').textContent = d.clientIP || '';
    renderSecurityWarnings(d.warnings || []);
  }
  function renderSecurityWarnings(list) {
    if (arguments.length > 0) securityWarnings = Array.isArray(list) ? list : [];
    const el = $('securityWarnings');
    if (!el) return;
    if (securityWarnings.length === 0) {
      el.classList.add('hidden');
      return;
    }
    const text = securityWarnings.map(w => t('security.warn.' + w.code)).join(' · ');
    el.querySelector('span').textContent = text;
    el.classList.remove('hidden');
  }
  async function saveSecurityConfig() {
    const allowlist = $('adminAllowlist').value.split('\n').map(s => s.trim()).filter(Boolean);
    const tlsCert = $('tlsCertFile').value.trim();
    const tlsKey = $('tlsKeyFile').value.trim();
    const res = await api('/security', {
      method: 'POST', body: JSON.stringify({
        adminAllowlist: allowlist,
        trustProxy: $('trustProxy').checked,
        tlsCertFile: tlsCert,
        tlsKeyFile: tlsKey
      })
    });
    const d = await res.json();
    if (d.success) {
      toast(t('settings.securitySaved'), 'success');
      renderSecurityWarnings(d.warnings || []);
      if (tlsCert || tlsKey) toast(t('settings.tlsRestartHint'), 'warning');
    } else {
      toast(t('common.saveFailed') + ': ' + (d.error || ''), 'error');
    }
  }
  async function loadProxyConfig() {
    const res = await api('/proxy');
    const d = await res.json();
    const url = d.proxyURL || '';
    if (!url) {
      $('proxyType').value = 'none';
      $('proxyFields').classList.add('hidden');
      return;
    }
    try {
      const u = new URL(url);
      const scheme = u.protocol.replace(':', '');
      $('proxyType').value = scheme.startsWith('socks5') ? 'socks5' : 'http';
      $('proxyHost').value = u.hostname;
      $('proxyPort').value = u.port;
      $('proxyUsername').value = decodeURIComponent(u.username);
      $('proxyPassword').value = decodeURIComponent(u.password);
      $('proxyFields').classList.remove('hidden');
    } catch (e) {
      $('proxyType').value = 'none';
      $('proxyFields').classList.add('hidden');
    }
  }
  function onProxyTypeChange() {
    const type = $('proxyType').value;
    $('proxyFields').classList.toggle('hidden', type === 'none');
  }
  async function saveProxyConfig() {
    const type = $('proxyType').value;
    let url = '';
    if (type !== 'none') {
      const host = $('proxyHost').value.trim();
      const port = $('proxyPort').value.trim();
      if (!host || !port) { toast(t('settings.proxyHostRequired'), 'warning'); return; }
      const u = $('proxyUsername').value.trim();
      const p = $('proxyPassword').value.trim();
      const auth = u ? (p ? encodeURIComponent(u) + ':' + encodeURIComponent(p) + '@' : encodeURIComponent(u) + '@') : '';
      url = type + '://' + auth + host + ':' + port;
    }
    const res = await api('/proxy', { method: 'POST', body: JSON.stringify({ proxyURL: url }) });
    const d = await res.json();
    if (d.success) toast(t('settings.proxySaved'), 'success');
    else toast(t('common.saveFailed') + ': ' + (d.error || ''), 'error');
  }
  async function importProxies() {
    const raw = $('proxyImportList').value.trim();
    if (!raw) { toast(t('proxyImport.listRequired'), 'warning'); return; }
    const autoTest = $('proxyImportAutoTest').checked;
    const dryRun = $('proxyImportDryRun').checked;
    const btn = $('proxyImportBtn');
    btn.disabled = true;
    const dismiss = toast(t('proxyImport.processing'), 'info', { duration: 0 });
    try {
      const res = await api('/proxy/import', {
        method: 'POST',
        body: JSON.stringify({ proxies: raw, autoTest, dryRun })
      });
      const d = await res.json();
      dismiss();
      if (!d.success) {
        toast(t('common.failed') + ': ' + (d.error || ''), 'error');
        return;
      }
      renderProxyImportResults(d);
      toast(t('proxyImport.summary', d.assigned || 0, d.reachable || 0, d.total || 0), d.reachable < d.total ? 'warning' : 'success');
      loadAccounts();
    } catch (e) {
      dismiss();
      toast(t('common.failed'), 'error');
    } finally {
      btn.disabled = false;
    }
  }
  function renderProxyImportResults(d) {
    const box = $('proxyImportResults');
    const rows = (d.results || []).map(r => {
      let status, cls;
      if (r.error) { status = '✗ ' + r.error; cls = 'error-text'; }
      else if (r.tested && !r.testPassed) { status = '⚠ ' + t('proxyImport.testFailed'); cls = 'warning-text'; }
      else if (r.tested && r.testPassed) { status = '✓ ' + t('proxyImport.testOk'); cls = 'success-text'; }
      else if (r.assigned) { status = '✓ ' + t('proxyImport.assigned'); cls = 'success-text'; }
      else if (r.reachable) { status = '✓ ' + t('proxyImport.reachable'); cls = 'success-text'; }
      else { status = '✗'; cls = 'error-text'; }
      const target = r.assignedEmail ? ' → ' + escapeHtml(r.assignedEmail) : '';
      const scheme = r.scheme ? '[' + escapeHtml(r.scheme) + '] ' : '';
      const label = escapeHtml(r.maskedUrl || r.raw);
      return '<div class="test-log-line"><span class="font-mono text-xs">' + scheme + label + target +
        '</span> <span class="' + cls + '">' + escapeHtml(status) + '</span></div>';
    }).join('');
    box.innerHTML = rows || '<p class="help-block">' + escapeHtml(t('proxyImport.noResults')) + '</p>';
  }
  async function saveRequireApiKey() {
    try {
      const requireApiKey = $('requireApiKey').checked;
      if (requireApiKey) {
        const hasEnabledKey = Array.isArray(apiKeysCache) && apiKeysCache.some(k => k && k.enabled);
        if (!hasEnabledKey) {
          if (!confirm(t('apiKeys.requireWithoutEnabledKeyWarning'))) {
            $('requireApiKey').checked = false;
            return;
          }
        }
      }
      const res = await api('/settings', { method: 'POST', body: JSON.stringify({ requireApiKey }) });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) throw new Error(d.error || t('common.saveFailed'));
      toast(t('detail.saved'), 'success');
    } catch (e) {
      toast((e && e.message) || t('common.saveFailed'), 'error');
    }
  }
  async function saveModelCatalogConfig() {
    const publicModelCatalog = $('publicModelCatalog').value;
    const res = await api('/settings', { method: 'POST', body: JSON.stringify({ publicModelCatalog }) });
    const d = await res.json().catch(() => ({}));
    if (res.ok && d.success !== false) toast(t('settings.modelCatalogSaved'), 'success');
    else toast(t('common.saveFailed') + ': ' + (d.error || ''), 'error');
  }
  async function saveOverUsageConfig() {
    const allowOverUsage = $('allowOverUsage').checked;
    const maxPayloadBytes = parseInt($('maxPayloadBytes').value, 10);
    await api('/settings', { method: 'POST', body: JSON.stringify({ allowOverUsage, maxPayloadBytes }) });
    toast(t('settings.overUsageSaved'), 'success');
  }
  async function saveManagedSessionsConfig() {
    const managedSessions = $('managedSessions').checked;
    const res = await api('/settings', { method: 'POST', body: JSON.stringify({ managedSessions }) });
    const d = await res.json().catch(() => ({}));
    if (res.ok && d.success !== false) toast(t('settings.managedSessionsSaved'), 'success');
    else toast(t('common.saveFailed') + ': ' + (d.error || ''), 'error');
  }
  async function changePassword() {
    const np = $('newPassword').value;
    if (!np) return toast(t('settings.passwordRequired'), 'warning');
    try {
      const res = await api('/settings', { method: 'POST', body: JSON.stringify({ password: np }) });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) throw new Error(d.error || t('common.saveFailed'));
      setActivePassword(np, localStorage.getItem('kiro_remember') === '1');
      toast(t('settings.passwordChanged'), 'success');
      $('newPassword').value = '';
    } catch (e) {
      toast((e && e.message) || t('common.saveFailed'), 'error');
    }
  }
  async function resetStats() {
    const ok = await confirmAction(t('settings.confirmReset'), {
      title: t('settings.statistics'),
      confirmText: t('settings.resetStats'),
      variant: 'danger'
    });
    if (!ok) return;
    try {
      const res = await api('/stats/reset', { method: 'POST' });
      if (!res.ok) throw new Error(t('common.failed'));
      loadStats();
      toastPrimary(t('settings.statsReset'));
    } catch (e) {
      toastError((e && e.message) || t('common.failed'));
    }
  }
  // Multi API Key management
  let apiKeysCache = [];
  let apiKeysTotal = 0;
  let apiKeyEditingId = '';
  let apiKeyModalMode = 'create';
  let apiKeyModalSubmitting = false;
  let apiKeyLastPortalUrl = '';
  let apiKeyBatchSecrets = [];
  // Model catalog behind every model checklist (key modal, group editor). It is
  // reloaded each time one of those dialogs opens because routes change
  // underneath it; until the first load lands no name is tagged "no route".
  let apiKeyModelOptions = { models: [], unlisted: [] };
  let apiKeyModelOptionsState = 'idle'; // idle | loading | ready | error
  let apiKeyModelLoadSeq = 0;
  // A model checklist. Ticks live in a Set so filtering the list never drops a
  // choice; `initial` keeps every name the record held when its dialog opened
  // listed, even one with no route any more, so nothing the operator did not
  // touch disappears on save. `covered` (key modal only) maps a model to the
  // ticked groups that already grant it: those rows render ticked and locked.
  // Element ids are the prefix plus _modelList, _modelFilter, _modelCount,
  // _modelsAll and _modelsNone.
  function makeModelPicker(prefix, countText) {
    return { prefix, countText, checked: new Set(), initial: new Set(), covered: new Map() };
  }
  const apiKeyModelPicker = makeModelPicker('apiKeyForm', (p, total) => {
    const effective = new Set(p.covered.keys());
    p.checked.forEach(n => effective.add(n));
    return t('apiKeys.modelsEffective', effective.size, total, apiKeyGroupChecked.size);
  });
  const groupModelPicker = makeModelPicker('modelGroupForm', (p, total) =>
    t('apiKeys.modelsCount', p.checked.size, total));
  let apiKeysQuery = { q: '', status: '', mode: '', quota: '', usage: '', modelGroup: '', sort: 'created_desc', offset: 0, limit: 50 };
  // Keys ticked in the list, id -> { name, open }. Kept across paging and
  // filtering so a bulk change can gather keys from several pages. The name
  // labels a refusal; `open` (the key allows every model) drives the bulk
  // dialog's warning that adding a group narrows such a key. Both are refreshed
  // whenever the key shows up in a loaded page again.
  const apiKeySelected = new Map();
  function apiKeySelectionInfo(item) {
    const scope = apiKeyModelScope(item);
    return { name: (item && item.name) || '', open: !scope.groups.length && !scope.extras.length };
  }
  // What the key modal opened with: an edit sends the model fields only when
  // the operator changed them (see submitApiKeyModal).
  let apiKeyModelOpened = { scope: 'all', groups: [], extras: [] };
  // Model groups: named model lists a key holds instead of (or besides)
  // individually ticked models. One cache serves the groups page, the key modal,
  // the list's group filter and badges, and the bulk-assign dialog;
  // loadModelGroups refreshes it after every change that moves a group or its
  // key count.
  let modelGroupsCache = [];
  let modelGroupsState = 'idle'; // idle | loading | ready | error | unsupported
  let modelGroupsLoadSeq = 0;
  let modelGroupEditingId = '';
  let modelGroupSubmitting = false;
  // Group ids ticked in the key modal, and in the bulk dialog's two lists.
  let apiKeyGroupChecked = new Set();
  const modelGroupAssign = { add: new Set(), remove: new Set(), submitting: false };
  // Set while the group editor was opened from the key modal's "New group":
  // the group it creates is ticked on that key.
  let modelGroupTickOnCreate = false;

  let upstreamCache = { providers: [], routes: [] };
  let upstreamEditingId = '';
  let routeEditingId = '';
  // Working copy of the route modal's target list. Held apart from upstreamCache
  // so Cancel discards edits; only submitRouteModal writes it back.
  let routeTargetDraft = [];
  // Sentinel upstream id meaning "the built-in Kiro account pool" rather than a
  // configured provider. Must match metrics.KiroPoolID on the backend, which
  // ResolveRoute turns into a synthetic target and the forwarder treats as "stop
  // relaying, fall through to the pool". Selecting it in a route makes the pool a
  // ranked failover step instead of the all-or-nothing default.
  const KIRO_POOL_ID = '__kiro_pool__';
  // Models fetched per provider (keyed by provider id) for the browse/copy/test UI.
  let providerModels = {};
  let providerModelsLoading = {};
  // Why the failure is remembered separately from the (empty) model list: a provider
  // whose /models answers 401 and one that genuinely offers nothing both leave an
  // empty array, and the route editor has to say which — an empty dropdown with no
  // explanation is the thing that made the field look broken.
  let providerModelsError = {};
  let modelsModalPid = '';
  let modelsModalSearch = '';
  // Filter keywords for the two long lists on the Forwarding tab. View state, not
  // config, and deliberately NOT persisted: a filter that survives a reload hides
  // rows the operator no longer remembers filtering out.
  let provSearch = '';
  let routeSearch = '';
  // The rest of each list's view state: two narrowing filters, the sort, and the
  // page. Filters follow the keyword rule above (per visit, never persisted). The
  // sort and the page size hide nothing, so they are remembered per browser like
  // the hidden-row disclosure below.
  const LIST_SORTS = ['activity', 'requests', 'recent', 'name', 'newest'];
  const LIST_PAGE_SIZES = [10, 20, 50, 100];
  function readListPref(key, allowed, fallback) {
    try {
      const v = localStorage.getItem(key);
      if (v !== null && allowed.includes(v)) return v;
    } catch (e) { /* storage blocked: use the default */ }
    return fallback;
  }
  function writeListPref(key, value) {
    try { localStorage.setItem(key, String(value)); } catch (e) { /* storage blocked: not remembered */ }
  }
  function makeListView(prefKey) {
    return {
      prefKey,
      status: '',    // '' | 'enabled' | 'disabled'
      activity: '',  // '' | '24h' | '7d' | 'idle' | 'never'
      sort: readListPref(prefKey + '_sort', LIST_SORTS, 'activity'),
      pageSize: parseInt(readListPref(prefKey + '_page_size', LIST_PAGE_SIZES.map(String), '20'), 10),
      page: 0,
      // Rows toggled while a status filter is active. Same problem the route editor's
      // routeTargetFilterKeep solves: switching a row off under "Enabled" would make it
      // vanish under the cursor, before the operator can see or undo the click. They
      // stay until a filter, the sort or the keyword is next touched.
      keep: new Set(),
      // Ids of the rows last drawn, in order. A stats load compares against it so the
      // list is redrawn only when the new counters actually reorder what is on screen.
      renderedSig: ''
    };
  }
  const provListView = makeListView('kiro_prov_list');
  const routeListView = makeListView('kiro_route_list');
  // Hidden providers are collapsed behind a "show hidden" disclosure rather than
  // dropped, so an operator can always get back to one. The expanded/collapsed
  // choice is a view preference, so it lives in localStorage; which providers are
  // hidden is config, and lives on the server.
  let showHiddenProviders = localStorage.getItem('kiro_show_hidden_providers') === '1';
  // Same split for hidden route targets, one level down: the flag on the target is
  // config (it rides along with the route, and with export/import), the
  // expanded/collapsed choice is a per-browser view preference.
  //
  // Unlike providers, targets are an ORDERED chain, so hidden rows are elided in
  // place behind a run marker instead of being gathered at the bottom: a chain
  // that silently reads as contiguous when it is not would misdescribe the tier
  // above/below relationships the editor is built to show.
  let showHiddenRouteTargets = localStorage.getItem('kiro_show_hidden_route_targets') === '1';
  // In-modal filter over ONE route's target rows. Deliberately not persisted, unlike
  // the collapse preference above: it is a way of finding a row in the chain being
  // edited, and a stored term would open the next chain with rows already elided.
  let routeTargetSearch = '';
  // The second filter axis: '' (either), 'enabled', or 'disabled'. Separate from the
  // text term rather than folded into it as a keyword, because the two answer
  // different questions and are used together -- "the disabled rows pointing at
  // OpenRouter" is one thought, and a magic word inside the text box could not be
  // combined with a name. Same lifetime as the term: per-visit, never persisted.
  let routeTargetStateFilter = '';
  // Draft indices to keep rendered even though they no longer match the filter.
  //
  // This exists for one interaction: turning a row's switch OFF while the filter says
  // "enabled only". The row instantly stops matching, and the two obvious behaviours
  // are both wrong — vanishing under the cursor the moment it is clicked (the operator
  // cannot undo a toggle they can no longer see), or lingering until some unrelated
  // re-render silently removes it (a background /models fetch is enough, so the row
  // disappears at a moment nobody chose). Keeping it until the FILTER is next touched
  // makes the disappearance something the operator asks for.
  //
  // Indices are safe to hold: reordering is locked while filtering, and the two things
  // that do shift them — removing a row, changing the filter — both clear this.
  let routeTargetFilterKeep = {};
  // The length at which a chain stops fitting on screen. Below it the filter box could
  // only ever hide rows the operator can already see, and the position chip would be a
  // number on every row of a list short enough to count by eye. Both affordances answer
  // the same question -- "how do I reach the row I mean without scrolling past the rest"
  // -- so they appear together, at the same length, and short routes look exactly as
  // they did before. "Make this the primary" is deliberately NOT gated on this: it is a
  // thing to say about a chain of any length, not a way of coping with a long one.
  const ROUTE_TARGET_LONG_CHAIN = 6;
  // Which row's position chip is currently an input, as a draft index, or -1. This
  // is state rather than a chip swapped in the DOM on click, because the list is
  // rebuilt wholesale for reasons that are not the operator's doing -- a background
  // /models fetch is enough -- and an ad-hoc input would go with it mid-typing.
  let routeTargetJumpAt = -1;
  // What has been typed into that editor. It needs somewhere outside the DOM to live
  // for the same reason the box exists at all: the list is rebuilt wholesale by things
  // the operator did not do, and re-rendering the input from the row's CURRENT position
  // would silently undo the number half-typed into it. Every open sets it, so it can
  // never be read stale.
  let routeTargetJumpValue = '';
  // Where the last structural move put the row. The focus snapshot below is keyed by
  // SLOT, so without this the render after a move hands focus to whichever row took
  // the vacated slot -- which is why a second press of the same arrow used to move a
  // different row. It also drives the scroll-and-flash: a promoted row leaves the
  // viewport of a scrolled modal entirely, and a move nobody can see reads as a
  // click that did nothing. Consumed by renderRouteTargets.
  let routeTargetMovedTo = -1;
  // Probe results, keyed by "providerId|model". A probe describes a provider+model
  // PAIR, so reordering or hiding route rows must not carry a verdict onto a
  // different target, and two rows aiming at the same pair legitimately share one
  // result.
  //
  // One store for every place that probes -- the models browser, the route editor --
  // because the thing being described is the pair, not the modal it was clicked in.
  // Testing glm-5.3 while browsing b.ai's models and then building a route to it is
  // one question asked once, and re-probing on the way from one screen to the other
  // is a request the operator did not ask to send. Each entry carries `at`, so age is
  // SHOWN rather than papered over by wiping the map (which is what the route editor
  // used to do on open, taking every still-valid verdict with it).
  let providerProbes = {};
  // Which probe details panels are expanded, keyed the same way. View state: a
  // verdict is a line, and the reason behind it is a JSON body that must not push
  // every other row off the screen until it is asked for.
  let probeDetailOpen = {};
  // Model names served by this kiro-go instance (from /v1/models), used to
  // suggest Target Model values in the route modal. Still free-text + optional.
  let kiroGoModels = [];
  let connectionEditing = { providerId: '', connectionId: '' };
  let bulkImportPid = '';
  let bulkPreview = null;
  let bulkPreviewStale = false;
  let bulkResolutions = {};
  let bulkAnalyzeTimer = null;
  let bulkAnalyzeSeq = 0;
  // Per-provider sequential test runner. Results are session-only.
  let connTest = {};

  async function loadApiKeys() {
    const list = $('apiKeysList');
    if (!list) return;
    const loading = $('apiKeysLoading');
    const errEl = $('apiKeysError');
    if (loading) loading.classList.remove('hidden');
    if (errEl) { errEl.classList.add('hidden'); errEl.textContent = ''; }
    try {
      const q = apiKeysQuery;
      const params = new URLSearchParams();
      if (q.q) params.set('q', q.q);
      if (q.status) params.set('status', q.status);
      if (q.mode) params.set('mode', q.mode);
      if (q.quota) params.set('quota', q.quota);
      if (q.usage) params.set('usage', q.usage);
      if (q.modelGroup) params.set('modelGroup', q.modelGroup);
      if (q.sort) params.set('sort', q.sort);
      params.set('offset', String(q.offset || 0));
      params.set('limit', String(q.limit || 50));
      const res = await api('/api-keys?' + params.toString());
      if (!res.ok) throw new Error('http ' + res.status);
      const d = await res.json();
      apiKeysCache = Array.isArray(d.apiKeys) ? d.apiKeys : [];
      apiKeysTotal = typeof d.total === 'number' ? d.total : apiKeysCache.length;
      apiKeysCache.forEach(k => { if (k && apiKeySelected.has(k.id)) apiKeySelected.set(k.id, apiKeySelectionInfo(k)); });
      renderStoreHealth(d.storeHealth);
      renderApiKeys();
    } catch (e) {
      apiKeysCache = [];
      apiKeysTotal = 0;
      renderStoreHealth(null);
      if (errEl) {
        errEl.textContent = t('apiKeys.loadFailed');
        errEl.classList.remove('hidden');
      }
      renderApiKeys();
    } finally {
      if (loading) loading.classList.add('hidden');
    }
  }

  // Write failures of the API key database since the last restart (corrupt
  // file, failed settlements, lost history rows). Hidden while healthy and on
  // backends that do not report storeHealth.
  function renderStoreHealth(h) {
    const el = $('apiKeysStoreWarning');
    if (!el) return;
    const span = el.querySelector('span');
    if (!h || !h.status || h.status === 'ok') {
      el.classList.add('hidden');
      if (span) span.textContent = '';
      return;
    }
    let text = t(h.status === 'corrupt' ? 'apiKeys.storeCorrupt' : 'apiKeys.storeDegraded',
      formatNumber(h.usageErrors || 0), formatNumber(h.historyErrors || 0), formatNumber(h.cleanupErrors || 0));
    if (h.lastErrorAt) text += ' ' + t('apiKeys.storeLastError', fmtUnixLocal(h.lastErrorAt), h.lastError || '');
    if (span) span.textContent = text;
    el.classList.remove('hidden');
  }

  // formatNumber writes a value that may carry decimals (credits, quota use).
  // From 1,000 up it goes compact through formatNum like every other count in
  // the admin UI. Below that it keeps `digits` decimals when given, otherwise the
  // value as is, with up to four decimals for fractional credits.
  function formatNumber(n, digits) {
    if (n == null || isNaN(n)) return '0';
    n = Number(n);
    const shown = digits != null ? Number(n.toFixed(digits)) : n;
    if (Math.abs(shown) >= 1000) return formatNum(shown);
    if (digits != null) return n.toFixed(digits);
    if (Math.floor(n) === n) return String(n);
    return n.toLocaleString('en-US', { maximumFractionDigits: 4 });
  }
  // formatExact writes the full figure for the tooltip of a compact cell.
  function formatExact(n) {
    return (Number(n) || 0).toLocaleString(appLocale(), { maximumFractionDigits: 4 });
  }

  function apiKeyStatusBadge(item) {
    const st = item.status || (item.enabled ? 'active' : 'disabled');
    const map = { active: 'apiKeys.statusActive', disabled: 'apiKeys.statusDisabled', expired: 'apiKeys.statusExpired', exhausted: 'apiKeys.statusExhausted' };
    const cls = 'ak-status ak-status-' + st;
    return '<span class="' + cls + '">' + escapeHtml(t(map[st] || 'apiKeys.statusActive')) + '</span>';
  }

  // ---- Quota of a key ----
  // The three limit kinds a key can hold at once, in display order. Each names
  // the view fields it is read from, its row in the key form and its quick-fill
  // amounts (absolute in the key form, top-ups in the add-quota dialog).
  const API_KEY_LIMIT_KINDS = [
    {
      kind: 'credits', limit: 'creditLimit', used: 'creditsUsed', remaining: 'creditsRemaining', integer: false,
      labelKey: 'apiKeys.credits', unitKey: 'apiKeys.unitCredits', input: 'apiKeyForm_creditLimit', check: 'apiKeyForm_creditOn',
      presets: [1e6, 5e6, 1e7, 5e7, 1e8, 5e8], grantPresets: [1e7, 5e7, 1e8]
    },
    {
      kind: 'tokens', limit: 'tokenLimit', used: 'tokensUsed', remaining: 'tokensRemaining', integer: true,
      labelKey: 'apiKeys.rawTokens', unitKey: 'apiKeys.unitTokens', input: 'apiKeyForm_tokenLimit', check: 'apiKeyForm_tokenOn',
      presets: [5e6, 1e7, 5e7, 1e8, 2e8, 1e9, 2e9], grantPresets: [1e7, 5e7, 1e8]
    },
    {
      kind: 'requests', limit: 'requestLimit', used: 'requestsCount', remaining: 'requestsRemaining', integer: true,
      labelKey: 'apiKeys.requests', unitKey: 'apiKeys.unitRequests', input: 'apiKeyForm_requestLimit', check: 'apiKeyForm_requestOn',
      presets: [100, 1000, 5000, 10000], grantPresets: [1000, 5000, 10000]
    }
  ];
  // The largest limit the server accepts for any kind.
  const API_KEY_LIMIT_MAX = 1e15;
  const API_KEY_PERIODS = ['daily', 'weekly', 'monthly'];
  const API_KEY_MODE_LABELS = { fixed: 'apiKeys.modeFixed', recurring: 'apiKeys.modeRecurring', unlimited: 'apiKeys.modeUnlimited' };
  const API_KEY_MODE_HINTS = { fixed: 'apiKeys.modeFixedHint', recurring: 'apiKeys.modeRecurringHint', unlimited: 'apiKeys.modeUnlimitedHint' };
  const API_KEY_PERIOD_LABELS = { daily: 'apiKeys.modeDaily', weekly: 'apiKeys.modeWeekly', monthly: 'apiKeys.modeMonthly' };

  function apiKeyLimitSpec(kind) {
    return API_KEY_LIMIT_KINDS.find(s => s.kind === kind) || null;
  }
  // apiKeyPolicy reads a key's reset policy; an empty one is the lifetime default.
  function apiKeyPolicy(item) {
    const p = item && item.resetPolicy;
    return API_KEY_PERIODS.includes(p) ? p : 'lifetime';
  }
  // apiKeyMode is what the page calls a key's quota, derived from its data (no
  // stored type): no limit of any kind is unlimited; otherwise a lifetime
  // policy makes it fixed and a daily, weekly or monthly one recurring.
  function apiKeyMode(item) {
    if (!item || !API_KEY_LIMIT_KINDS.some(s => Number(item[s.limit]) > 0)) return 'unlimited';
    return apiKeyPolicy(item) === 'lifetime' ? 'fixed' : 'recurring';
  }
  function apiKeyModeLabel(item) {
    const mode = apiKeyMode(item);
    return t(mode === 'recurring' ? API_KEY_PERIOD_LABELS[apiKeyPolicy(item)] : API_KEY_MODE_LABELS[mode]);
  }
  // apiKeyLimitRows lists the limits a key has set, each with what its counter
  // has used (the current period for a recurring key) and what is left.
  function apiKeyLimitRows(item) {
    if (!item) return [];
    return API_KEY_LIMIT_KINDS.filter(s => Number(item[s.limit]) > 0).map(s => {
      const limit = Number(item[s.limit]);
      const used = Number(item[s.used]) || 0;
      const left = item[s.remaining];
      const remaining = left != null && isFinite(left) ? Math.max(0, Number(left)) : Math.max(0, limit - used);
      return { spec: s, limit, used, remaining };
    });
  }
  // formatQuotaPct writes the share of a limit used as a whole percent, rounded
  // down so a key reads 100% only once it is out; "<1" keeps a key that has
  // started from reading 0.
  function formatQuotaPct(used, limit) {
    const p = limit > 0 ? used / limit * 100 : 0;
    if (p > 0 && p < 1) return '<1';
    return String(Math.floor(p));
  }
  // One limit as "12.3K / 50.0M credits · 49.9M left · 0%", compact or exact.
  function apiKeyQuotaLineText(row, fmt) {
    return t('apiKeys.quotaLine', fmt(row.used), fmt(row.limit), t(row.spec.unitKey), fmt(row.remaining),
      formatQuotaPct(row.used, row.limit));
  }
  // The same text as HTML that wraps only between its " · " parts, so a narrow
  // column breaks a line into whole pieces instead of splitting a figure.
  function apiKeyQuotaPiecesHtml(text) {
    const pieces = String(text).split(' · ');
    return pieces.map((p, i) => '<span class="ak-nowrap">' + escapeHtml(p + (i < pieces.length - 1 ? ' ·' : '')) + '</span>').join(' ');
  }
  function apiKeyQuotaBar(used, limit) {
    const ratio = limit > 0 ? Math.max(0, Math.min(1, used / limit)) : 0;
    const level = ratio >= 0.95 ? ' is-full' : ratio >= 0.8 ? ' is-high' : '';
    return '<span class="ak-bar" aria-hidden="true"><span class="ak-bar-fill' + level + '" style="width:' +
      (ratio * 100).toFixed(1) + '%"></span></span>';
  }

  // Keys whose quota cell shows full figures instead of K/M/B/T. The cell is a
  // button that flips this, so touch screens, which have no tooltip, can still
  // read the exact numbers.
  const apiKeyQuotaExact = new Set();
  // The quota cell: the mode (with the next reset of a recurring key), then one
  // line and bar per limit that is set; an unlimited key shows its token use.
  function apiKeyQuotaCellHtml(item) {
    const exact = apiKeyQuotaExact.has(item.id);
    const fmt = exact ? formatExact : formatNumber;
    const rows = apiKeyLimitRows(item);
    const periodEnd = apiKeyMode(item) === 'recurring' ? Number(item.periodEnd) || 0 : 0;
    let head = '<span class="ak-quota-mode">' + escapeHtml(apiKeyModeLabel(item)) + '</span>';
    if (periodEnd > 0) {
      head += '<span class="ak-quota-reset">' +
        escapeHtml(t('apiKeys.nextReset', exact ? fmtUnixLocal(periodEnd) : fmtUnixShort(periodEnd))) + '</span>';
    }
    const unlimitedLine = f => t('apiKeys.quotaUnlimitedUsed', f(item.tokensUsed || 0));
    const lines = rows.length
      ? rows.map(r => '<span class="ak-quota-line">' + apiKeyQuotaPiecesHtml(apiKeyQuotaLineText(r, fmt)) + '</span>' + apiKeyQuotaBar(r.used, r.limit))
      : ['<span class="ak-quota-line">' + apiKeyQuotaPiecesHtml(unlimitedLine(fmt)) + '</span>'];
    const tip = rows.length ? rows.map(r => apiKeyQuotaLineText(r, formatExact)) : [unlimitedLine(formatExact)];
    if (periodEnd > 0) tip.push(t('apiKeys.nextReset', fmtUnixLocal(periodEnd)));
    tip.push(t(exact ? 'apiKeys.quotaExactHide' : 'apiKeys.quotaExactShow'));
    return '<button type="button" class="ak-quota-btn' + (exact ? ' is-exact' : '') + '" data-apikey-action="quota" data-id="' +
      escapeAttr(item.id || '') + '" aria-expanded="' + exact + '" title="' + escapeAttr(tip.join('\n')) + '">' +
      '<span class="ak-quota-head">' + head + '</span>' + lines.join('') + '</button>';
  }

  // ---- Dates in the app's language ----
  // toLocaleString follows the browser's language and prints seconds. Table
  // cells use short forms in the language picked in the app instead, with the
  // full moment in their title.
  const dateFormatters = {};
  function dateFormatter(kind) {
    const loc = appLocale();
    const key = (loc || '') + '|' + kind;
    if (!dateFormatters[key]) {
      const opts = kind === 'date' ? { day: '2-digit', month: '2-digit', year: 'numeric' }
        : kind === 'time-s' ? { hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' }
        : { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' };
      dateFormatters[key] = new Intl.DateTimeFormat(loc, opts);
    }
    return dateFormatters[key];
  }
  // fmtDayMonth writes day and month in the locale's order ("08/12", "12/08"),
  // with the year when asked ("08/12/2026", "2026/12/08").
  function fmtDayMonth(d, withYear) {
    const parts = dateFormatter('date').formatToParts(d);
    const y = parts.findIndex(p => p.type === 'year');
    if (withYear || y < 0) return parts.map(p => p.value).join('');
    const sep = y === parts.length - 1 ? y - 1 : y + 1;
    return parts.filter((p, i) => i !== y && !(i === sep && p.type === 'literal')).map(p => p.value).join('').trim();
  }
  function unixToDate(sec) {
    const n = Number(sec);
    if (!(n > 0)) return null;
    const d = new Date(n * 1000);
    return isNaN(d.getTime()) ? null : d;
  }
  // fmtUnixLocal writes the full moment, "08/12/2026 21:27:05", for titles and
  // messages.
  function fmtUnixLocal(sec) {
    const d = unixToDate(sec);
    return d ? fmtDayMonth(d, true) + ' ' + dateFormatter('time-s').format(d) : '—';
  }
  // fmtUnixShort writes a moment for a table cell, "08/12 21:27", with the year
  // when it is not the current one.
  function fmtUnixShort(sec) {
    const d = unixToDate(sec);
    return d ? fmtDayMonth(d, d.getFullYear() !== new Date().getFullYear()) + ' ' + dateFormatter('time').format(d) : '—';
  }
  // fmtUnixDate writes the day with its year, "28/12/2026".
  function fmtUnixDate(sec) {
    const d = unixToDate(sec);
    return d ? fmtDayMonth(d, true) : '—';
  }

  // apiKeyModelScope reads which groups and individually ticked models a key
  // holds. A key from a server that predates groups, or one whose new fields are
  // empty while it still carries a list, shows that list as individual models,
  // so a restricted key never reads as "All models".
  function apiKeyModelScope(item) {
    const list = (v) => Array.isArray(v) ? v.filter(Boolean) : [];
    const groups = list(item && item.modelGroups);
    let extras = list(item && item.extraModels);
    if (!groups.length && !extras.length) extras = list(item && item.allowedModels);
    return { groups, extras };
  }

  function modelGroupById(id) {
    return modelGroupsCache.find(g => g && g.id === id) || null;
  }
  function modelGroupModels(group) {
    return group && Array.isArray(group.models) ? group.models : [];
  }

  // The name cell's badges: one per group (models in the tooltip), then the
  // individually ticked models -- "+N models" beside groups, "N models" alone.
  // They wrap on their own line under the name so several groups do not widen
  // the column and squeeze the actions.
  function apiKeyModelBadges(item) {
    const scope = apiKeyModelScope(item);
    // Until the group list has loaded a badge has no name to show yet; after
    // that, an id the list does not know is shown as is.
    const pending = modelGroupsState === 'idle' || modelGroupsState === 'loading';
    const html = scope.groups.map(gid => {
      const g = modelGroupById(gid);
      const title = g ? modelGroupModels(g).join(', ') : pending ? '' : t('modelGroups.unknown');
      const label = g ? (g.name || gid) : pending ? '…' : gid;
      return '<span class="ak-group-badge"' + (title ? ' title="' + escapeAttr(title) + '"' : '') + '>' + escapeHtml(label) + '</span>';
    });
    if (scope.extras.length) {
      html.push('<span class="ak-model-badge" title="' + escapeAttr(scope.extras.join(', ')) + '">' +
        escapeHtml(t(scope.groups.length ? 'apiKeys.extraModelsBadge' : 'apiKeys.modelsBadge', scope.extras.length)) + '</span>');
    }
    return html.length ? '<div class="ak-key-badges">' + html.join('') + '</div>' : '';
  }

  function renderApiKeys() {
    const list = $('apiKeysList');
    if (!list) return;
    closeApiKeyRowMenu(false);
    if (!apiKeysCache.length) {
      list.innerHTML = '<tr><td colspan="8" class="muted-text" style="padding:0.75rem;">' + escapeHtml(t('apiKeys.empty')) + '</td></tr>';
      renderApiKeysPager();
      syncApiKeySelection();
      return;
    }
    const dateTitle = sec => Number(sec) > 0 ? ' title="' + escapeAttr(fmtUnixLocal(sec)) + '"' : '';
    list.innerHTML = apiKeysCache.map(item => {
      const id = escapeAttr(item.id || '');
      const label = item.name || t('apiKeys.unnamed');
      const warn = usageWarnClass(item);
      const mode = apiKeyMode(item);
      const toggleTip = item.enabled ? t('accounts.disable') : t('accounts.enable');
      // One primary action per row: a fixed key gets more quota, a recurring
      // key has its per-period limit adjusted in the edit form, an unlimited
      // key needs neither. Everything else sits in the row menu.
      let primary = '';
      if (mode === 'fixed') {
        primary = '<button class="btn btn-outline btn-sm" type="button" data-apikey-action="grant" data-id="' + id + '">' +
          escapeHtml(t('apiKeys.actionGrant')) + '</button>';
      } else if (mode === 'recurring') {
        primary = '<button class="btn btn-outline btn-sm" type="button" data-apikey-action="edit" data-id="' + id + '">' +
          escapeHtml(t('apiKeys.actionAdjust')) + '</button>';
      }
      return '<tr data-apikey-id="' + id + '"' + (warn ? ' class="' + warn + '"' : '') + '>' +
        '<td class="ak-check-col"><input type="checkbox" data-apikey-select="1" data-id="' + id + '"' +
          (apiKeySelected.has(item.id) ? ' checked' : '') + ' aria-label="' + escapeAttr(t('apiKeys.selectKey', label)) + '" /></td>' +
        '<td class="ak-key-cell"' + (item.createdAt ? ' title="' + escapeAttr(t('apiKeys.createdTitle', fmtUnixLocal(item.createdAt))) + '"' : '') + '>' +
          '<button type="button" class="ak-key-name" data-apikey-action="edit" data-id="' + id + '">' + escapeHtml(label) + '</button>' +
          '<span class="ak-key-masked">' + escapeHtml(item.keyMasked || '') + '</span>' +
          apiKeyModelBadges(item) + '</td>' +
        '<td><div class="ak-status-cell">' + apiKeyStatusBadge(item) +
          '<label class="switch" title="' + escapeAttr(toggleTip) + '">' +
            '<input type="checkbox" data-apikey-action="toggle" data-id="' + id + '"' + (item.enabled ? ' checked' : '') +
              ' aria-label="' + escapeAttr(t('apiKeys.enableKey', label)) + '" />' +
            '<span class="slider"></span></label></div></td>' +
        '<td class="ak-quota-cell">' + apiKeyQuotaCellHtml(item) + '</td>' +
        '<td class="num" title="' + escapeAttr(formatExact(item.requestsCount || 0)) + '">' + escapeHtml(formatNumber(item.requestsCount || 0)) + '</td>' +
        '<td class="text-xs"' + dateTitle(item.lastUsedAt) + '>' + escapeHtml(fmtUnixShort(item.lastUsedAt)) + '</td>' +
        '<td class="text-xs"' + dateTitle(item.expiresAt) + '>' + escapeHtml(fmtUnixDate(item.expiresAt)) + '</td>' +
        '<td><div class="ak-row-actions">' + primary +
          '<button class="btn btn-outline btn-sm btn-icon ak-more-btn" type="button" data-apikey-action="menu" data-id="' + id + '"' +
            ' aria-haspopup="menu" aria-expanded="false" aria-controls="apiKeyRowMenu" aria-label="' + escapeAttr(t('apiKeys.moreActions', label)) + '"' +
            ' title="' + escapeAttr(t('apiKeys.moreActionsTip')) + '">' +
            '<i class="fa-solid fa-ellipsis" aria-hidden="true"></i></button>' +
        '</div></td></tr>';
    }).join('');
    renderApiKeysPager();
    syncApiKeySelection();
  }

  // The header box reflects this page only (ticked, partly ticked, none); the
  // bulk bar counts every ticked key, on any page.
  function syncApiKeySelection() {
    const all = $('apiKeysSelectAll');
    if (all) {
      const onPage = apiKeysCache.filter(k => apiKeySelected.has(k.id)).length;
      all.checked = apiKeysCache.length > 0 && onPage === apiKeysCache.length;
      all.indeterminate = onPage > 0 && onPage < apiKeysCache.length;
      all.disabled = !apiKeysCache.length;
    }
    const bar = $('apiKeysBulkBar');
    if (bar) bar.classList.toggle('hidden', !apiKeySelected.size);
    const count = $('apiKeysBulkCount');
    if (count) count.textContent = t('batch.selected', formatNum(apiKeySelected.size));
  }

  function selectApiKeysOnPage(on) {
    apiKeysCache.forEach(k => {
      if (!k || !k.id) return;
      if (on) apiKeySelected.set(k.id, apiKeySelectionInfo(k));
      else apiKeySelected.delete(k.id);
    });
    renderApiKeys();
  }

  // usageWarnClass colours a row's quota cell by its fullest limit.
  function usageWarnClass(item) {
    const ratio = apiKeyLimitRows(item).reduce((m, r) => Math.max(m, r.used / r.limit), 0);
    if (ratio >= 1) return 'ak-row-100';
    if (ratio >= 0.9) return 'ak-row-90';
    if (ratio >= 0.8) return 'ak-row-80';
    return '';
  }

  function renderApiKeysPager() {
    const el = $('apiKeysPager');
    if (!el) return;
    const limit = apiKeysQuery.limit || 50;
    const offset = apiKeysQuery.offset || 0;
    const page = Math.floor(offset / limit) + 1;
    const pages = Math.max(1, Math.ceil((apiKeysTotal || 0) / limit));
    el.innerHTML = '<span class="text-xs muted-text">' + escapeHtml(t('apiKeys.pageOf', page, pages, apiKeysTotal || 0)) + '</span>' +
      '<button class="btn btn-outline btn-sm" type="button" id="apiKeysPrev"' + (offset <= 0 ? ' disabled' : '') + '>' + escapeHtml(t('apiKeys.prev')) + '</button>' +
      '<button class="btn btn-outline btn-sm" type="button" id="apiKeysNext"' + (offset + limit >= apiKeysTotal ? ' disabled' : '') + '>' + escapeHtml(t('apiKeys.next')) + '</button>';
    const prev = $('apiKeysPrev');
    const next = $('apiKeysNext');
    if (prev) prev.onclick = () => { apiKeysQuery.offset = Math.max(0, offset - limit); loadApiKeys(); };
    if (next) next.onclick = () => { apiKeysQuery.offset = offset + limit; loadApiKeys(); };
  }

  // Flips one row's quota cell between compact and full figures. Only that
  // cell is redrawn, and focus stays on it.
  function toggleApiKeyQuotaExact(btn) {
    const id = btn.dataset.id;
    const item = apiKeysCache.find(x => x.id === id);
    const cell = btn.closest('td');
    if (!item || !cell) return;
    if (apiKeyQuotaExact.has(id)) apiKeyQuotaExact.delete(id);
    else apiKeyQuotaExact.add(id);
    cell.innerHTML = apiKeyQuotaCellHtml(item);
    const again = cell.querySelector('.ak-quota-btn');
    if (again) again.focus({ preventScroll: true });
  }

  // ---- Row action menu ----
  // One menu element serves every row. It is fixed to the viewport and clamped
  // inside it, so the table's sideways scroll never clips it and it never
  // widens the page. It closes on a click outside, Escape (focus returns to the
  // row's button), Tab, scrolling, resizing, a route change and any redraw of
  // the list.
  const apiKeyRowMenu = { el: null, trigger: null, id: '' };

  function ensureApiKeyRowMenu() {
    if (apiKeyRowMenu.el) return apiKeyRowMenu.el;
    const menu = document.createElement('div');
    menu.id = 'apiKeyRowMenu';
    menu.className = 'ak-row-menu';
    menu.setAttribute('role', 'menu');
    menu.hidden = true;
    document.body.appendChild(menu);
    apiKeyRowMenu.el = menu;
    menu.addEventListener('keydown', e => {
      const items = qsa('[role="menuitem"]', menu);
      if (!items.length) return;
      const at = items.indexOf(document.activeElement);
      let next = -1;
      if (e.key === 'ArrowDown') next = (at + 1) % items.length;
      else if (e.key === 'ArrowUp') next = (at - 1 + items.length) % items.length;
      else if (e.key === 'Home') next = 0;
      else if (e.key === 'End') next = items.length - 1;
      else if (e.key === 'Escape') {
        e.preventDefault();
        closeApiKeyRowMenu(true);
        return;
      } else if (e.key === 'Tab') {
        // Focus goes back to the row's button first, so the browser's own Tab
        // move continues from there instead of from the end of the page.
        closeApiKeyRowMenu(true);
        return;
      }
      if (next >= 0) {
        e.preventDefault();
        items[next].focus({ preventScroll: true });
      }
    });
    // Enter and Space reach here as clicks: the items are real buttons.
    menu.addEventListener('click', e => {
      const btn = e.target.closest('[data-menu-action]');
      if (!btn) return;
      const id = apiKeyRowMenu.id;
      closeApiKeyRowMenu(true);
      runApiKeyRowAction(btn.dataset.menuAction, id);
    });
    document.addEventListener('pointerdown', e => {
      if (menu.hidden) return;
      if (menu.contains(e.target) || (apiKeyRowMenu.trigger && apiKeyRowMenu.trigger.contains(e.target))) return;
      closeApiKeyRowMenu(false);
    }, true);
    window.addEventListener('scroll', e => {
      if (!menu.hidden && !(e.target instanceof Node && menu.contains(e.target))) closeApiKeyRowMenu(false);
    }, true);
    window.addEventListener('resize', () => closeApiKeyRowMenu(false));
    window.addEventListener('hashchange', () => closeApiKeyRowMenu(false));
    return menu;
  }

  function apiKeyRowMenuItems(item) {
    const items = [
      { action: 'edit', icon: 'fa-pen', label: t('apiKeys.actionEdit') },
      { action: 'history', icon: 'fa-clock-rotate-left', label: t('apiKeys.actionHistory') },
      { action: 'portal', icon: 'fa-link', label: t('apiKeys.actionPortal') },
      { action: 'rotate', icon: 'fa-rotate', label: t('apiKeys.actionRotate') }
    ];
    // Only a recurring key has a period counter to clear; a fixed key's counter
    // is its lifetime total, which Add quota tops up instead.
    if (apiKeyMode(item) === 'recurring') items.push({ action: 'reset', icon: 'fa-arrow-rotate-left', label: t('apiKeys.actionReset') });
    items.push({ action: 'delete', icon: 'fa-trash-can', label: t('apiKeys.actionDelete'), danger: true });
    return items;
  }

  function openApiKeyRowMenu(trigger, focusLast) {
    closeApiKeyRowMenu(false);
    const id = trigger.dataset.id;
    const item = apiKeysCache.find(x => x.id === id);
    if (!item) return;
    const menu = ensureApiKeyRowMenu();
    menu.setAttribute('aria-label', t('apiKeys.moreActions', item.name || t('apiKeys.unnamed')));
    menu.innerHTML = apiKeyRowMenuItems(item).map(it =>
      '<button type="button" role="menuitem" tabindex="-1" class="ak-row-menu-item' + (it.danger ? ' is-danger' : '') +
        '" data-menu-action="' + it.action + '"><i class="fa-solid ' + it.icon + '" aria-hidden="true"></i><span>' +
        escapeHtml(it.label) + '</span></button>').join('');
    menu.hidden = false;
    apiKeyRowMenu.trigger = trigger;
    apiKeyRowMenu.id = id;
    trigger.setAttribute('aria-expanded', 'true');
    placeApiKeyRowMenu();
    const items = qsa('[role="menuitem"]', menu);
    const first = focusLast ? items[items.length - 1] : items[0];
    if (first) first.focus({ preventScroll: true });
  }

  // Right-aligned under the button, or above it when there is more room there.
  function placeApiKeyRowMenu() {
    const menu = apiKeyRowMenu.el;
    const trigger = apiKeyRowMenu.trigger;
    if (!menu || menu.hidden || !trigger) return;
    const gap = 4;
    const edge = 8;
    const rect = trigger.getBoundingClientRect();
    const vw = document.documentElement.clientWidth || window.innerWidth;
    const vh = window.innerHeight;
    menu.style.maxHeight = '';
    menu.style.left = '0px';
    menu.style.top = '0px';
    menu.style.bottom = 'auto';
    const width = Math.min(menu.offsetWidth, vw - edge * 2);
    const left = Math.max(edge, Math.min(rect.right - width, vw - width - edge));
    const below = vh - rect.bottom - gap - edge;
    const above = rect.top - gap - edge;
    const openUp = menu.offsetHeight > below && above > below;
    menu.style.left = Math.round(left) + 'px';
    menu.style.top = openUp ? 'auto' : Math.round(rect.bottom + gap) + 'px';
    menu.style.bottom = openUp ? Math.round(vh - rect.top + gap) + 'px' : 'auto';
    menu.style.maxHeight = Math.round(Math.max(120, openUp ? above : below)) + 'px';
  }

  function closeApiKeyRowMenu(restoreFocus) {
    const menu = apiKeyRowMenu.el;
    if (!menu || menu.hidden) return;
    // Focus inside a menu that is about to hide would fall to the page; hand it
    // back to the row's button instead.
    const hadFocus = menu.contains(document.activeElement);
    menu.hidden = true;
    menu.innerHTML = '';
    const trigger = apiKeyRowMenu.trigger;
    apiKeyRowMenu.trigger = null;
    apiKeyRowMenu.id = '';
    if (!trigger) return;
    trigger.setAttribute('aria-expanded', 'false');
    if ((restoreFocus || hadFocus) && trigger.isConnected) trigger.focus({ preventScroll: true });
  }

  // Runs a row action, from the row itself or from its menu.
  function runApiKeyRowAction(action, id) {
    const entry = apiKeysCache.find(x => x.id === id);
    if (!entry) return;
    const name = entry.name || '';
    if (action === 'edit') openApiKeyModal(entry);
    else if (action === 'grant') openApiKeyGrantModal(entry);
    else if (action === 'history') openApiKeyHistory(entry);
    else if (action === 'delete') deleteApiKeyEntry(id, name);
    else if (action === 'reset') resetApiKeyUsageEntry(entry);
    else if (action === 'rotate') rotateApiKeyEntry(id, name);
    else if (action === 'portal') sharePortalLink(id);
  }

  // The modal estimates how far a credit amount goes from the saved price
  // book's read model. It is fetched once per page load and replaced whenever
  // the Pricing page loads or saves a book, so both show the same prices.
  // `priced` holds every name (model or alias) the active book prices: a
  // credit-limited key is refused on any other model (403 model_not_priced).
  const apiKeyPricing = { state: 'idle', preview: null, priced: null, promise: null };
  // Set once the operator touches the quota mode or a limit row, so a late
  // price-book answer never overrides their choice with the credits default.
  let apiKeyQuotaTouched = false;
  function rememberApiKeyPricing(preview, book) {
    const ready = !!preview && Array.isArray(preview.models) && preview.models.length > 0;
    apiKeyPricing.state = ready ? 'ready' : 'none';
    apiKeyPricing.preview = ready ? preview : null;
    apiKeyPricing.priced = null;
    if (ready && book && Array.isArray(book.models)) {
      const names = new Set();
      book.models.forEach(m => {
        if (!m) return;
        [m.model].concat(Array.isArray(m.aliases) ? m.aliases : []).forEach(n => {
          const v = String(n || '').trim();
          if (v) names.add(v);
        });
      });
      apiKeyPricing.priced = names;
    }
    applyApiKeyDefaultLimit();
    syncApiKeyCreditHelper();
    renderModelGroups();
    if (isDialogOpen('apiKeyModal')) renderModelPicker(apiKeyModelPicker);
    if (isDialogOpen('modelGroupModal')) renderModelPicker(groupModelPicker);
  }
  function ensureApiKeyPricing() {
    if (apiKeyPricing.promise) return apiKeyPricing.promise;
    if (apiKeyPricing.state === 'ready' || apiKeyPricing.state === 'none') return Promise.resolve();
    apiKeyPricing.state = 'loading';
    apiKeyPricing.promise = (async () => {
      try {
        const res = await api('/pricing');
        // 404: this backend has no price book, so keys keep the old defaults.
        if (res.status === 404) { rememberApiKeyPricing(null); return; }
        if (!res.ok) throw new Error('HTTP ' + res.status);
        const d = await res.json();
        rememberApiKeyPricing(d && d.preview, d && d.book);
      } catch (e) {
        // Transient: ask again the next time the modal opens.
        apiKeyPricing.state = 'idle';
      } finally {
        apiKeyPricing.promise = null;
      }
    })();
    return apiKeyPricing.promise;
  }
  // New keys default to a fixed credit limit once a price book exists; edits
  // keep whatever the key already has.
  function applyApiKeyDefaultLimit() {
    if (apiKeyPricing.state !== 'ready' || apiKeyQuotaTouched || apiKeyEditingId || !isDialogOpen('apiKeyModal')) return;
    if (apiKeyFormMode() !== 'unlimited') return;
    setApiKeyFormMode('fixed');
    const credits = $('apiKeyForm_creditOn');
    if (credits) credits.checked = true;
    syncApiKeyQuotaUI();
  }
  // "≈ 520 requests of Opus · 1,040 of Sonnet": the amount divided by the
  // server-computed credits of one typical request, for the first visible models.
  function apiKeyCreditEstimate(amount) {
    if (!(amount > 0) || apiKeyPricing.state !== 'ready' || !apiKeyPricing.preview) return '';
    const rows = (apiKeyPricing.preview.models || []).filter(m => m && m.visible && m.turnCredits > 0).slice(0, 3);
    if (!rows.length) return '';
    return t('apiKeys.creditsApprox', rows.map(m =>
      t('apiKeys.creditsTurns', formatInt(Math.floor(amount / m.turnCredits)), m.displayName || m.model)).join(' · '));
  }
  function syncApiKeyCreditHelper() {
    const el = $('apiKeyForm_creditHelper');
    if (!el) return;
    const spec = apiKeyLimitSpec('credits');
    const input = $(spec.input);
    const on = apiKeyFormMode() !== 'unlimited' && apiKeyLimitChecked(spec);
    const text = on && input ? apiKeyCreditEstimate(parseFloat(input.value)) : '';
    el.textContent = text;
    el.title = text ? t('apiKeys.creditsApproxHint') : '';
    el.classList.toggle('hidden', !text);
  }

  // ---- Quota panel of the key form ----
  // The mode is a radio group; the period select and the three limit rows sit
  // under it. Values in hidden rows are kept, so switching back restores them;
  // only the save decides what a mode sends.
  function apiKeyFormMode() {
    const el = document.querySelector('input[name="apiKeyForm_mode"]:checked');
    return el ? el.value : 'unlimited';
  }
  function setApiKeyFormMode(mode) {
    qsa('input[name="apiKeyForm_mode"]').forEach(r => { r.checked = r.value === mode; });
  }
  function apiKeyLimitChecked(spec) {
    const box = spec && $(spec.check);
    return !!(box && box.checked);
  }

  function syncApiKeyQuotaUI() {
    const mode = apiKeyFormMode();
    const limited = mode !== 'unlimited';
    const period = $('apiKeyForm_periodGroup');
    if (period) period.classList.toggle('hidden', mode !== 'recurring');
    const limits = $('apiKeyForm_limitsGroup');
    if (limits) limits.classList.toggle('hidden', !limited);
    const hint = $('apiKeyForm_modeHint');
    if (hint) hint.textContent = t(API_KEY_MODE_HINTS[mode]);
    API_KEY_LIMIT_KINDS.forEach(s => {
      const row = document.querySelector('.ak-limit-row[data-limit-kind="' + s.kind + '"]');
      if (!row) return;
      const on = apiKeyLimitChecked(s);
      row.classList.toggle('is-on', on);
      // Presets are built once per check, then only their highlight follows the
      // amount, so a clicked preset keeps its focus.
      const box = row.querySelector('[data-limit-presets]');
      if (!box) return;
      if (on && !box.childElementCount) {
        box.innerHTML = s.presets.map(n => '<button type="button" class="ak-preset" data-preset="' + n + '" data-limit-kind="' +
          s.kind + '">' + escapeHtml(formatPreset(n)) + '</button>').join('');
      } else if (!on && box.childElementCount) {
        box.innerHTML = '';
      }
      const cur = Number($(s.input).value);
      qsa('[data-preset]', box).forEach(b => b.classList.toggle('is-active', Number(b.dataset.preset) === cur));
    });
    const rawHint = $('apiKeyForm_rawTokensHint');
    if (rawHint) rawHint.classList.toggle('hidden', !(limited && apiKeyLimitChecked(apiKeyLimitSpec('tokens'))));
    syncApiKeyCreditHelper();
    syncApiKeyUnpricedNote();
    syncApiKeyQuotaWarnings();
  }

  // formatPreset labels a quick-fill amount (5M, 1B, 5K). Presets are round
  // numbers, so the label drops the trailing zeros that table cells keep for
  // alignment.
  function formatPreset(n) {
    return formatNum(n).replace(/\.?0+(?=[KMBT]$)/, '');
  }

  function syncApiKeyModalMode() {
    const batch = apiKeyModalMode === 'batch';
    const titleEl = $('apiKeyModalTitle');
    if (titleEl) {
      titleEl.textContent = t(apiKeyEditingId ? 'apiKeys.modalTitleEdit' : (batch ? 'apiKeys.modalTitleBatch' : 'apiKeys.modalTitleCreate'));
    }
    const nameLabel = document.querySelector('label[for="apiKeyForm_name"]');
    if (nameLabel) {
      nameLabel.setAttribute('data-i18n', batch ? 'apiKeys.formNamePrefix' : 'apiKeys.formName');
      nameLabel.textContent = t(batch ? 'apiKeys.formNamePrefix' : 'apiKeys.formName');
    }
    const nameInput = $('apiKeyForm_name');
    if (nameInput) {
      nameInput.setAttribute('data-i18n-placeholder', batch ? 'apiKeys.formNamePrefixPlaceholder' : 'apiKeys.formNamePlaceholder');
      nameInput.placeholder = t(batch ? 'apiKeys.formNamePrefixPlaceholder' : 'apiKeys.formNamePlaceholder');
    }
    const countGroup = $('apiKeyForm_countGroup');
    if (countGroup) countGroup.classList.toggle('hidden', !batch);
    const saveBtn = $('apiKeyModalSaveBtn');
    if (saveBtn) {
      saveBtn.setAttribute('data-i18n', batch ? 'apiKeys.batchCreateBtn' : 'apiKeys.saveBtn');
      saveBtn.textContent = t(batch ? 'apiKeys.batchCreateBtn' : 'apiKeys.saveBtn');
    }
  }

  function syncModelScopeUI() {
    const selected = $('apiKeyForm_modelScope') && $('apiKeyForm_modelScope').value === 'selected';
    const grp = $('apiKeyForm_modelsGroup');
    if (grp) grp.classList.toggle('hidden', !selected);
    if (selected) {
      renderApiKeyGroupChips();
      renderModelPicker(apiKeyModelPicker);
    }
    syncApiKeyUnpricedNote();
  }

  function pickerEl(p, suffix) {
    return $(p.prefix + '_' + suffix);
  }

  // Names a picker shows: the catalog, disabled routes, the names its record
  // held when the dialog opened, the current ticks and the models of ticked
  // groups.
  function modelPickerNames(p) {
    const names = [];
    const seen = new Set();
    const add = (n) => { if (n && !seen.has(n)) { seen.add(n); names.push(n); } };
    (apiKeyModelOptions.models || []).forEach(add);
    p.initial.forEach(add);
    p.checked.forEach(add);
    p.covered.forEach((_, n) => add(n));
    return names.sort((a, b) => a.localeCompare(b));
  }

  function renderModelPicker(p) {
    const box = pickerEl(p, 'modelList');
    if (!box) return;
    const filterEl = pickerEl(p, 'modelFilter');
    const filter = (filterEl ? filterEl.value : '').trim().toLowerCase();
    const ready = apiKeyModelOptionsState === 'ready';
    const known = new Set(apiKeyModelOptions.models || []);
    const unlisted = new Set(apiKeyModelOptions.unlisted || []);
    const priced = apiKeyPricing.state === 'ready' ? apiKeyPricing.priced : null;
    const names = modelPickerNames(p).filter(n => !filter || n.toLowerCase().includes(filter));
    if (!names.length) {
      const key = filter ? 'apiKeys.modelsNoMatch'
        : apiKeyModelOptionsState === 'loading' ? 'apiKeys.modelsLoading' : 'apiKeys.modelsNone';
      box.innerHTML = '<div class="ak-model-empty">' + escapeHtml(t(key)) + '</div>';
    } else {
      box.innerHTML = names.map(n => {
        const via = p.covered.get(n);
        const tags = [];
        const tag = (text, tip) => tags.push({ text, tip: tip || text });
        if (via) tag(t('apiKeys.modelTagGroup', via.join(', ')));
        if (via && p.checked.has(n) && p.initial.has(n)) tag(t('apiKeys.modelTagOwn'));
        if (ready && !known.has(n)) tag(t('apiKeys.modelTagMissing'));
        else if (unlisted.has(n)) tag(t('apiKeys.modelTagDisabled'));
        if (priced && !priced.has(n)) tag(t('apiKeys.modelTagNoPrice'), t('apiKeys.modelTagNoPriceTip'));
        return '<label class="ak-model-option' + (via ? ' is-covered' : '') + '" title="' + escapeAttr(n) + '">' +
          '<input type="checkbox" data-model="' + escapeAttr(n) + '"' +
            (via || p.checked.has(n) ? ' checked' : '') + (via ? ' disabled' : '') + ' />' +
          '<span class="ak-model-name">' + escapeHtml(n) + '</span>' +
          tags.map(g => '<span class="ak-model-tag" title="' + escapeAttr(g.tip) + '">' + escapeHtml(g.text) + '</span>').join('') +
          '</label>';
      }).join('');
    }
    syncModelPickerCount(p);
  }

  function syncModelPickerCount(p) {
    const el = pickerEl(p, 'modelCount');
    if (el) el.textContent = p.countText(p, modelPickerNames(p).length);
    if (p === apiKeyModelPicker) syncApiKeyUnpricedNote();
  }

  // A credit-limited key is refused (403 model_not_priced) on every model the
  // price book does not price, so the key modal names the selected ones while
  // the operator can still change the selection or the limit type.
  function syncApiKeyUnpricedNote() {
    const note = $('apiKeyForm_unpricedNote');
    if (!note) return;
    const priced = apiKeyPricing.state === 'ready' ? apiKeyPricing.priced : null;
    const selected = $('apiKeyForm_modelScope') && $('apiKeyForm_modelScope').value === 'selected';
    const credits = apiKeyFormMode() !== 'unlimited' && apiKeyLimitChecked(apiKeyLimitSpec('credits'));
    let names = [];
    if (priced && selected && credits) {
      const effective = new Set(apiKeyModelPicker.covered.keys());
      apiKeyModelPicker.checked.forEach(n => effective.add(n));
      names = Array.from(effective).filter(n => !priced.has(n)).sort((a, b) => a.localeCompare(b));
    }
    note.classList.toggle('hidden', !names.length);
    const text = $('apiKeyForm_unpricedNoteText');
    if (text) {
      text.textContent = !names.length ? '' : t('apiKeys.unpricedWarn', formatNum(names.length),
        names.slice(0, 5).join(', ') + (names.length > 5 ? ', …' : ''));
    }
  }

  // Toggle every model the filter currently shows; hidden ticks are kept. A row
  // a ticked group covers stays ticked on screen, but its own tick follows the
  // button (Clear is how an individual grant under a group is dropped), so it
  // reads that way again once the group is unticked.
  function setVisiblePickerModels(p, on) {
    const box = pickerEl(p, 'modelList');
    if (!box) return;
    box.querySelectorAll('input[data-model]').forEach(el => {
      if (on) p.checked.add(el.dataset.model);
      else p.checked.delete(el.dataset.model);
    });
    renderModelPicker(p);
  }

  function bindModelPicker(p) {
    const filter = pickerEl(p, 'modelFilter');
    if (filter) filter.addEventListener('input', () => renderModelPicker(p));
    const all = pickerEl(p, 'modelsAll');
    if (all) all.addEventListener('click', () => setVisiblePickerModels(p, true));
    const none = pickerEl(p, 'modelsNone');
    if (none) none.addEventListener('click', () => setVisiblePickerModels(p, false));
    const list = pickerEl(p, 'modelList');
    if (list) list.addEventListener('change', e => {
      const box = e.target.closest('input[data-model]');
      if (!box || box.disabled) return;
      if (box.checked) p.checked.add(box.dataset.model);
      else p.checked.delete(box.dataset.model);
      syncModelPickerCount(p);
    });
  }

  // Models the ticked groups grant, name -> group names. A ticked id missing
  // from the cache grants nothing here: its models are unknown, not empty.
  function syncApiKeyCovered() {
    const covered = new Map();
    apiKeyGroupChecked.forEach(gid => {
      const g = modelGroupById(gid);
      if (!g) return;
      modelGroupModels(g).forEach(m => {
        if (!covered.has(m)) covered.set(m, []);
        covered.get(m).push(g.name);
      });
    });
    apiKeyModelPicker.covered = covered;
  }

  // groupChipsHtml builds one checkbox chip per group (name, model count, the
  // models in the tooltip). Ticked ids the cache does not know are still listed
  // so they can be unticked rather than silently kept or dropped. `attrs` adds
  // per-list data attributes to each box.
  function groupChipsHtml(checked, attrs) {
    const ids = modelGroupsCache.map(g => g.id);
    checked.forEach(gid => { if (!ids.includes(gid)) ids.push(gid); });
    if (!ids.length) {
      const key = modelGroupsState === 'loading' || modelGroupsState === 'idle' ? 'modelGroups.loading'
        : modelGroupsState === 'error' ? 'modelGroups.loadFailed'
        : modelGroupsState === 'unsupported' ? 'modelGroups.unsupported' : 'apiKeys.groupsNone';
      return '<div class="ak-model-empty">' + escapeHtml(t(key)) + '</div>';
    }
    return ids.map(gid => {
      const g = modelGroupById(gid);
      const models = modelGroupModels(g);
      return '<label class="ak-group-chip" title="' + escapeAttr(g ? models.join(', ') : t('modelGroups.unknown')) + '">' +
        '<input type="checkbox" data-group="' + escapeAttr(gid) + '"' + (attrs || '') + (checked.has(gid) ? ' checked' : '') + ' />' +
        '<span class="ak-group-chip-name">' + escapeHtml(g ? g.name : gid) + '</span>' +
        (g ? '<span class="ak-group-chip-count">' + escapeHtml(t('apiKeys.modelsBadge', models.length)) + '</span>' : '') +
        '</label>';
    }).join('');
  }

  function renderApiKeyGroupChips() {
    const box = $('apiKeyForm_groupList');
    if (box) box.innerHTML = groupChipsHtml(apiKeyGroupChecked);
    syncApiKeyCovered();
  }

  // Loads the model catalog and redraws whichever checklist is open.
  async function loadApiKeyModelOptions() {
    const seq = ++apiKeyModelLoadSeq;
    if (apiKeyModelOptionsState !== 'ready') apiKeyModelOptionsState = 'loading';
    renderOpenModelPickers();
    try {
      const res = await api('/api-keys/model-options');
      if (!res.ok) throw new Error('http ' + res.status);
      const d = await res.json();
      if (seq !== apiKeyModelLoadSeq) return;
      apiKeyModelOptions = {
        models: Array.isArray(d.models) ? d.models : [],
        unlisted: Array.isArray(d.unlisted) ? d.unlisted : []
      };
      apiKeyModelOptionsState = 'ready';
    } catch (e) {
      if (seq !== apiKeyModelLoadSeq) return;
      if (apiKeyModelOptionsState !== 'ready') apiKeyModelOptionsState = 'error';
      toast(t('apiKeys.modelsLoadFailed'), 'error');
    }
    renderOpenModelPickers();
  }

  function renderOpenModelPickers() {
    if (isDialogOpen('apiKeyModal')) syncModelScopeUI();
    if (isDialogOpen('modelGroupModal')) renderModelPicker(groupModelPicker);
  }

  // The key form as it opened: the view's own values (sent back as `expect` on
  // a partial update) and the form's rendering of them (to tell what changed).
  // Null while creating.
  let apiKeyFormLoaded = null;
  function snapshotApiKeyForm(entry) {
    if (!entry) { apiKeyFormLoaded = null; return; }
    apiKeyFormLoaded = {
      entry,
      raw: {
        name: entry.name || '',
        enabled: !!entry.enabled,
        expiresAt: Number(entry.expiresAt) || 0,
        tokenLimit: Number(entry.tokenLimit) || 0,
        creditLimit: Number(entry.creditLimit) || 0,
        requestLimit: Number(entry.requestLimit) || 0,
        resetPolicy: entry.resetPolicy || '',
        enforcementMode: entry.enforcementMode || ''
      },
      expiresInput: $('apiKeyForm_expires') ? $('apiKeyForm_expires').value : '',
      mode: apiKeyMode(entry),
      policy: apiKeyPolicy(entry),
      enforcement: entry.enforcementMode === 'strict' ? 'strict' : 'soft'
    };
  }

  // fillApiKeyForm loads a key (or the defaults of a new one) into the form.
  // It also runs when a save meets a newer version of the key, so it resets
  // everything the operator may have typed.
  function fillApiKeyForm(entry) {
    $('apiKeyForm_name').value = entry ? (entry.name || '') : '';
    const keyEl = $('apiKeyForm_key');
    const keyGroup = $('apiKeyForm_keyGroup');
    if (apiKeyEditingId || apiKeyModalMode === 'batch') {
      keyEl.value = entry ? (entry.keyMasked || '') : '';
      keyEl.readOnly = !!apiKeyEditingId;
      if (keyGroup) keyGroup.classList.add('hidden');
    } else {
      keyEl.value = '';
      keyEl.readOnly = false;
      if (keyGroup) keyGroup.classList.remove('hidden');
    }
    $('apiKeyForm_enabled').checked = entry ? !!entry.enabled : true;
    const mode = entry ? apiKeyMode(entry) : (apiKeyPricing.state === 'ready' ? 'fixed' : 'unlimited');
    setApiKeyFormMode(mode);
    API_KEY_LIMIT_KINDS.forEach(s => {
      const v = entry ? Number(entry[s.limit]) || 0 : 0;
      $(s.input).value = v > 0 ? String(v) : '';
      $(s.check).checked = v > 0 || (!entry && mode === 'fixed' && s.kind === 'credits');
    });
    const policy = entry ? apiKeyPolicy(entry) : 'lifetime';
    const periodSel = $('apiKeyForm_resetPolicy');
    if (periodSel) {
      periodSel.value = policy === 'lifetime' ? 'monthly' : policy;
      syncCustomSelect(periodSel);
    }
    const enforceSel = $('apiKeyForm_enforcement');
    if (enforceSel) {
      enforceSel.value = entry && entry.enforcementMode === 'strict' ? 'strict' : 'soft';
      syncCustomSelect(enforceSel);
    }
    if ($('apiKeyForm_expires')) {
      if (entry && entry.expiresAt) {
        const d = new Date(entry.expiresAt * 1000);
        const pad = n => String(n).padStart(2, '0');
        $('apiKeyForm_expires').value = d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + 'T' + pad(d.getHours()) + ':' + pad(d.getMinutes());
      } else {
        $('apiKeyForm_expires').value = '';
      }
    }
    setApiKeyLimitError('', '');
    const scope = apiKeyModelScope(entry);
    apiKeyGroupChecked = new Set(scope.groups);
    apiKeyModelPicker.checked = new Set(scope.extras);
    apiKeyModelPicker.initial = new Set(scope.extras);
    apiKeyModelPicker.covered = new Map();
    const scopeSel = $('apiKeyForm_modelScope');
    const openedScope = scope.groups.length || scope.extras.length ? 'selected' : 'all';
    if (scopeSel) {
      scopeSel.value = openedScope;
      syncCustomSelect(scopeSel);
    }
    apiKeyModelOpened = {
      scope: openedScope,
      groups: Array.from(apiKeyGroupChecked).sort(),
      extras: Array.from(apiKeyModelPicker.checked).sort()
    };
    snapshotApiKeyForm(entry);
    syncApiKeyQuotaUI();
    syncModelScopeUI();
  }

  function openApiKeyModal(entry, mode) {
    apiKeyEditingId = entry ? (entry.id || '') : '';
    apiKeyModalMode = mode || (entry ? 'edit' : 'create');
    if ($('apiKeyForm_count')) $('apiKeyForm_count').value = '10';
    syncApiKeyModalMode();
    apiKeyQuotaTouched = false;
    fillApiKeyForm(entry);
    if ($('apiKeyForm_modelFilter')) $('apiKeyForm_modelFilter').value = '';
    loadApiKeyModelOptions();
    loadModelGroups();
    apiKeyModalSubmitting = false;
    $('apiKeyModalSaveBtn').disabled = false;
    openDialog('apiKeyModal');
    ensureApiKeyPricing().then(applyApiKeyDefaultLimit);
  }

  function closeApiKeyModal() {
    closeDialog('apiKeyModal');
    apiKeyEditingId = '';
    apiKeyModalMode = 'create';
    apiKeyModalSubmitting = false;
    apiKeyFormLoaded = null;
    $('apiKeyModalSaveBtn').disabled = false;
  }

  // apiKeySaveError words a refused key save. would_unrestrict means the change
  // would leave a restricted key with no group and no individual model.
  function apiKeySaveError(d) {
    if (d && d.code === 'would_unrestrict') return t('apiKeys.wouldUnrestrict');
    return (d && d.error) || t('common.saveFailed');
  }

  // Shows a limit problem under its row, or under the limit list when it
  // belongs to no single row. An empty message clears every one of them.
  function setApiKeyLimitError(kind, msg) {
    qsa('[data-limit-error]').forEach(el => {
      const show = !!msg && el.dataset.limitError === kind;
      el.textContent = show ? msg : '';
      el.classList.toggle('hidden', !show);
    });
    const general = $('apiKeyForm_limitsError');
    if (general) {
      const show = !!msg && !apiKeyLimitSpec(kind);
      general.textContent = show ? msg : '';
      general.classList.toggle('hidden', !show);
    }
  }

  // readApiKeyQuotaForm reads the mode, period and limits the form holds. A
  // ticked row needs a positive amount (whole for tokens and requests) up to the
  // server's maximum, and a limited mode needs at least one ticked row; the
  // first problem is returned for the caller to show. An unticked row, and
  // every row in unlimited mode, is 0 ("no limit of this kind"). `policy` is
  // null in unlimited mode: that mode leaves the reset policy alone.
  function readApiKeyQuotaForm() {
    const mode = apiKeyFormMode();
    const limits = { tokenLimit: 0, creditLimit: 0, requestLimit: 0 };
    let error = null;
    if (mode !== 'unlimited') {
      let ticked = 0;
      API_KEY_LIMIT_KINDS.forEach(s => {
        if (!apiKeyLimitChecked(s)) return;
        ticked++;
        const raw = String($(s.input).value || '').trim();
        const v = raw === '' ? NaN : Number(raw);
        const bad = !isFinite(v) || v <= 0 || v > API_KEY_LIMIT_MAX || (s.integer && !Number.isInteger(v));
        if (bad && !error) error = { kind: s.kind, message: t(s.integer ? 'apiKeys.limitInvalidWhole' : 'apiKeys.limitInvalid') };
        limits[s.limit] = v;
      });
      if (!ticked && !error) error = { kind: '', message: t('apiKeys.limitsRequired') };
    }
    const periodSel = $('apiKeyForm_resetPolicy');
    const period = periodSel && API_KEY_PERIODS.includes(periodSel.value) ? periodSel.value : 'monthly';
    const policy = mode === 'fixed' ? 'lifetime' : mode === 'recurring' ? period : null;
    return { mode, limits, policy, error };
  }

  // apiKeyQuotaWarnings lists what a quota edit will do to a key in use, so the
  // operator sees it before saving: a limit at or under what the counter has
  // already used blocks new requests; becoming fixed counts against the
  // lifetime total; becoming recurring, or changing period, continues what is
  // already recorded for the current period of the new kind (zero unless the
  // key used that kind earlier in the same period). Edits only: a new key has
  // used nothing.
  function apiKeyQuotaWarnings(q) {
    const L = apiKeyFormLoaded;
    if (!L || !apiKeyEditingId || q.mode === 'unlimited') return [];
    const entry = L.entry;
    const out = [];
    const toFixed = q.mode === 'fixed' && L.mode !== 'fixed';
    if (toFixed) {
      // The lifetime totals a fixed limit counts against. A lifetime key's own
      // counters already are those; a recurring key needs lifetimeUsage.
      const life = entry.lifetimeUsage && typeof entry.lifetimeUsage === 'object' ? entry.lifetimeUsage : null;
      let over = false;
      const parts = [];
      API_KEY_LIMIT_KINDS.forEach(s => {
        const lim = q.limits[s.limit];
        if (!(lim > 0)) return;
        let used = null;
        if (life && life[s.kind] != null) used = Number(life[s.kind]) || 0;
        else if (L.policy === 'lifetime') used = Number(entry[s.used]) || 0;
        if (used == null) return;
        if (used >= lim) over = true;
        parts.push(t('apiKeys.usedOfLimit', formatExact(used), formatExact(lim), t(s.unitKey)));
      });
      out.push(t(over ? 'apiKeys.warnToFixedOver' : 'apiKeys.warnToFixed') +
        (parts.length ? ' ' + t('apiKeys.warnLifetimeUsed', parts.join('; ')) : ''));
    } else if (q.mode === 'recurring' && L.mode === 'fixed') {
      out.push(t('apiKeys.warnToRecurring'));
    } else if (q.mode === 'recurring' && L.mode === 'recurring' && q.policy !== L.policy) {
      out.push(t('apiKeys.warnPeriodChange'));
    }
    if (!toFixed && q.policy === L.policy) {
      API_KEY_LIMIT_KINDS.forEach(s => {
        const lim = q.limits[s.limit];
        if (!(lim > 0) || lim === L.raw[s.limit]) return;
        const used = Number(entry[s.used]) || 0;
        if (used >= lim) out.push(t('apiKeys.warnBelowUsage', formatExact(lim) + ' ' + t(s.unitKey), formatExact(used) + ' ' + t(s.unitKey)));
      });
    }
    return out;
  }

  function syncApiKeyQuotaWarnings() {
    const box = $('apiKeyForm_quotaWarnings');
    if (!box) return;
    const warnings = apiKeyEditingId ? apiKeyQuotaWarnings(readApiKeyQuotaForm()) : [];
    box.innerHTML = warnings.map(w => '<p><i class="fa-solid fa-triangle-exclamation" aria-hidden="true"></i> ' + escapeHtml(w) + '</p>').join('');
    box.classList.toggle('hidden', !warnings.length);
  }

  // apiKeyEditPayload builds a partial update: only the fields whose value
  // differs from what the form opened with, plus `expect` holding the opened
  // values of exactly those fields. The server refuses the save (409) when one
  // of them changed in the meantime, instead of overwriting someone else's
  // change, and leaves every field it was not sent alone.
  function apiKeyEditPayload(form) {
    const L = apiKeyFormLoaded;
    const next = {};
    if (!L) return next;
    if (form.name !== L.raw.name.trim()) next.name = form.name;
    if (form.enabled !== L.raw.enabled) next.enabled = form.enabled;
    if (form.expiresInput !== L.expiresInput) next.expiresAt = form.expiresAt;
    API_KEY_LIMIT_KINDS.forEach(s => {
      if (form.quota.limits[s.limit] !== L.raw[s.limit]) next[s.limit] = form.quota.limits[s.limit];
    });
    if (form.quota.policy && form.quota.policy !== L.policy) next.resetPolicy = form.quota.policy;
    if (form.enforcementMode !== L.enforcement) next.enforcementMode = form.enforcementMode;
    const fields = Object.keys(next);
    if (fields.length) {
      next.expect = {};
      fields.forEach(f => { next.expect[f] = L.raw[f]; });
    }
    return next;
  }

  // Someone saved this key after the form opened, so nothing was written. The
  // form reloads from the key as it is now; the operator redoes the change on
  // top of it.
  function handleApiKeyConflict(d) {
    const fields = Array.isArray(d.fields) ? d.fields.map(apiKeyFieldLabel).join(', ') : '';
    toast(t('apiKeys.conflict') + (fields ? ' ' + t('apiKeys.conflictFields', fields) : ''), 'warning', { duration: 9000 });
    const fresh = d.apiKey && d.apiKey.id ? d.apiKey : null;
    if (!fresh) { loadApiKeys(); return; }
    const i = apiKeysCache.findIndex(x => x.id === fresh.id);
    if (i >= 0) {
      apiKeysCache[i] = fresh;
      renderApiKeys();
    }
    if (isDialogOpen('apiKeyModal') && apiKeyEditingId === fresh.id) fillApiKeyForm(fresh);
  }

  // A 400 invalid_limit names the field the server refused; show it under
  // that row. Returns whether the reply was one.
  function showApiKeyLimitRefusal(d) {
    if (!d || d.code !== 'invalid_limit') return false;
    const spec = API_KEY_LIMIT_KINDS.find(s => s.limit === d.field) || null;
    setApiKeyLimitError(spec ? spec.kind : '', t('apiKeys.limitRefused'));
    if (spec && $(spec.input)) $(spec.input).focus();
    return true;
  }

  async function submitApiKeyModal() {
    if (apiKeyModalSubmitting) return;
    apiKeyModalSubmitting = true;
    const saveBtn = $('apiKeyModalSaveBtn');
    saveBtn.disabled = true;
    const release = () => {
      apiKeyModalSubmitting = false;
      saveBtn.disabled = false;
    };
    try {
      const name = $('apiKeyForm_name').value.trim();
      const enabled = $('apiKeyForm_enabled').checked;
      const quota = readApiKeyQuotaForm();
      setApiKeyLimitError('', '');
      if (quota.error) {
        setApiKeyLimitError(quota.error.kind, quota.error.message);
        const spec = apiKeyLimitSpec(quota.error.kind);
        if (spec && $(spec.input)) $(spec.input).focus();
        release();
        return;
      }
      const enforcementMode = $('apiKeyForm_enforcement') && $('apiKeyForm_enforcement').value === 'strict' ? 'strict' : 'soft';
      const expiresInput = $('apiKeyForm_expires') ? $('apiKeyForm_expires').value : '';
      const expiresAt = expiresInput ? Math.floor(new Date(expiresInput).getTime() / 1000) : 0;
      // Both lists empty lift the restriction; an empty "limited" choice would do
      // the same, which is the opposite of what the operator meant, so refuse
      // it. A model a ticked group already grants is dropped from the
      // individual list only when the operator ticked it in this dialog: a
      // grant the key already held individually stays, so it survives the group
      // losing that model later.
      const scopeSelected = $('apiKeyForm_modelScope') && $('apiKeyForm_modelScope').value === 'selected';
      syncApiKeyCovered();
      const pick = apiKeyModelPicker;
      const ticks = Array.from(pick.checked).sort();
      const modelGroups = scopeSelected ? Array.from(apiKeyGroupChecked).sort() : [];
      const extraModels = scopeSelected ? ticks.filter(n => !pick.covered.has(n) || pick.initial.has(n)) : [];
      if (scopeSelected && !modelGroups.length && !extraModels.length) throw new Error(t('apiKeys.modelsRequired'));
      // An edit sends the model fields only when the operator changed the scope,
      // the groups or the ticks. A dialog opened on a row that has gone stale
      // (another tab assigned a group since) then leaves the stored selection
      // alone instead of replacing it with the old one.
      const opened = apiKeyModelOpened;
      const sameNames = (a, b) => a.length === b.length && a.every((v, i) => v === b[i]);
      const touched = !apiKeyEditingId || (scopeSelected ? 'selected' : 'all') !== opened.scope ||
        (scopeSelected && (!sameNames(modelGroups, opened.groups) || !sameNames(ticks, opened.extras)));
      const models = !touched ? null : {
        modelGroups,
        extraModels,
        // The effective list as well. This server ignores it whenever the two
        // fields above are sent; a server from before model groups (after a
        // rollback, with this page still open) ignores those instead and reads
        // this one, so a key saved as limited cannot be stored as open.
        allowedModels: scopeSelected ? Array.from(new Set(Array.from(pick.covered.keys()).concat(extraModels))).sort() : []
      };
      let res, d;
      if (apiKeyEditingId) {
        const id = apiKeyEditingId;
        const payload = apiKeyEditPayload({ name, enabled, quota, enforcementMode, expiresInput, expiresAt });
        if (models) Object.assign(payload, models);
        if (!Object.keys(payload).length) {
          toast(t('apiKeys.noChanges'), 'info');
          closeApiKeyModal();
          return;
        }
        const warnings = apiKeyQuotaWarnings(quota);
        if (warnings.length) {
          const ok = await confirmAction(warnings.join(' '), {
            title: t('apiKeys.quotaWarnTitle'), confirmText: t('apiKeys.saveAnyway'), variant: 'danger'
          });
          if (!ok) { release(); return; }
        }
        res = await api('/api-keys/' + encodeURIComponent(id), { method: 'PUT', body: JSON.stringify(payload) });
        d = await res.json().catch(() => ({}));
        if (res.status === 409 && d.code === 'conflict') {
          handleApiKeyConflict(d);
          release();
          return;
        }
        if (!res.ok || d.success === false) {
          if (showApiKeyLimitRefusal(d)) { release(); return; }
          throw new Error(apiKeySaveError(d));
        }
        toast(t('apiKeys.updated'), 'success');
        closeApiKeyModal();
        loadModelGroups();
        await loadApiKeys();
        return;
      }
      // Create and batch create send the whole configuration.
      const payload = {
        name,
        enabled,
        tokenLimit: quota.limits.tokenLimit,
        creditLimit: quota.limits.creditLimit,
        requestLimit: quota.limits.requestLimit,
        resetPolicy: quota.policy || 'lifetime',
        enforcementMode,
        expiresAt
      };
      if (models) Object.assign(payload, models);
      if (apiKeyModalMode === 'batch') {
        const count = parseInt($('apiKeyForm_count') ? $('apiKeyForm_count').value : '0', 10);
        if (!count || count < 1 || count > 100) throw new Error(t('apiKeys.batchInvalidCount'));
        payload.count = count;
        res = await api('/api-keys/batch', { method: 'POST', body: JSON.stringify(payload) });
        d = await res.json().catch(() => ({}));
        if (!res.ok || d.success === false) {
          if (showApiKeyLimitRefusal(d)) { release(); return; }
          throw new Error(apiKeySaveError(d));
        }
        toast(t('apiKeys.batchCreated', d.count || count), 'success');
        closeApiKeyModal();
        loadModelGroups();
        await loadApiKeys();
        showBatchApiKeys(Array.isArray(d.keys) ? d.keys : []);
      } else {
        const keyVal = $('apiKeyForm_key').value.trim();
        if (keyVal) payload.key = keyVal;
        res = await api('/api-keys', { method: 'POST', body: JSON.stringify(payload) });
        d = await res.json().catch(() => ({}));
        if (!res.ok || d.success === false) {
          if (showApiKeyLimitRefusal(d)) { release(); return; }
          throw new Error(apiKeySaveError(d));
        }
        toast(t('apiKeys.created'), 'success');
        closeApiKeyModal();
        loadModelGroups();
        await loadApiKeys();
        if (d.key) showNewApiKey(d.key, d.id);
      }
    } catch (e) {
      toast((e && e.message) || t('common.saveFailed'), 'error');
      release();
    }
  }

  async function toggleApiKeyEntry(id, enabled) {
    try {
      const res = await api('/api-keys/' + encodeURIComponent(id), { method: 'PUT', body: JSON.stringify({ enabled }) });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) throw new Error(d.error || t('common.saveFailed'));
      const item = apiKeysCache.find(x => x.id === id);
      if (item) item.enabled = enabled;
      renderApiKeys();
    } catch (e) {
      toast((e && e.message) || t('common.saveFailed'), 'error');
      await loadApiKeys();
    }
  }

  async function deleteApiKeyEntry(id, name) {
    const ok = await confirmAction(t('apiKeys.confirmDelete', name || t('apiKeys.unnamed')), {
      title: t('apiKeys.actionDelete'),
      confirmText: t('apiKeys.actionDelete'),
      variant: 'danger'
    });
    if (!ok) return;
    try {
      const res = await api('/api-keys/' + encodeURIComponent(id), { method: 'DELETE' });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) throw new Error(d.error || t('common.failed'));
      toast(t('apiKeys.deleteSuccess'), 'success');
      apiKeySelected.delete(id);
      loadModelGroups();
      await loadApiKeys();
    } catch (e) {
      toast((e && e.message) || t('common.failed'), 'error');
    }
  }

  // Clears the current period's counter of a recurring key. The lifetime
  // totals, past periods and request history stay, and the server records the
  // counters it cleared in the key's history. A fixed key is refused
  // (reset_lifetime): its counter is the lifetime total.
  async function resetApiKeyUsageEntry(entry) {
    if (!entry || apiKeyMode(entry) !== 'recurring') return;
    const name = entry.name || t('apiKeys.unnamed');
    const ok = await confirmAction(t('apiKeys.confirmReset', name, t(API_KEY_PERIOD_LABELS[apiKeyPolicy(entry)])), {
      title: t('apiKeys.actionReset'),
      confirmText: t('apiKeys.resetConfirmBtn'),
      variant: 'danger'
    });
    if (!ok) return;
    try {
      const res = await api('/api-keys/' + encodeURIComponent(entry.id) + '/reset-usage', { method: 'POST' });
      const d = await res.json().catch(() => ({}));
      if (res.status === 409 && d.code === 'reset_lifetime') {
        toast(t('apiKeys.resetLifetimeRefused'), 'error');
        await loadApiKeys();
        return;
      }
      if (!res.ok || d.success === false) throw new Error(d.error || t('common.failed'));
      toast(t('apiKeys.usageReset'), 'success');
      await loadApiKeys();
    } catch (e) {
      toast((e && e.message) || t('common.failed'), 'error');
    }
  }

  // ---- Add quota ----
  // Raises one limit of a fixed key by an amount. Usage, the secret, expiry and
  // the other limits stay as they are. The operation id is made once per
  // opening and reused on every retry, so a double click or a retry after a
  // lost reply never grants twice.
  const apiKeyGrant = { entry: null, kind: '', opId: '', submitting: false };

  function newOpId() {
    try {
      if (window.crypto && typeof window.crypto.randomUUID === 'function') return window.crypto.randomUUID();
    } catch (e) { /* not a secure context: fall through */ }
    const bytes = new Uint8Array(16);
    try {
      window.crypto.getRandomValues(bytes);
    } catch (e) {
      for (let i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256);
    }
    return Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('');
  }

  function apiKeyGrantRows() {
    return apiKeyLimitRows(apiKeyGrant.entry);
  }

  function openApiKeyGrantModal(entry) {
    const rows = apiKeyLimitRows(entry);
    if (apiKeyMode(entry) !== 'fixed' || !rows.length) return;
    apiKeyGrant.entry = entry;
    apiKeyGrant.kind = rows[0].spec.kind;
    apiKeyGrant.opId = newOpId();
    apiKeyGrant.submitting = false;
    $('apiKeyGrant_amount').value = '';
    $('apiKeyGrant_reason').value = '';
    setApiKeyGrantError('');
    $('apiKeyGrantSaveBtn').disabled = false;
    renderApiKeyGrant();
    openDialog('apiKeyGrantModal');
    $('apiKeyGrant_amount').focus({ preventScroll: true });
  }

  function closeApiKeyGrantModal() {
    closeDialog('apiKeyGrantModal');
    apiKeyGrant.entry = null;
    apiKeyGrant.submitting = false;
  }

  function setApiKeyGrantError(msg, onAmount) {
    const field = $('apiKeyGrant_amountError');
    const box = $('apiKeyGrant_error');
    if (field) {
      field.textContent = msg && onAmount ? msg : '';
      field.classList.toggle('hidden', !(msg && onAmount));
    }
    if (box) {
      box.textContent = msg && !onAmount ? msg : '';
      box.classList.toggle('hidden', !(msg && !onAmount));
    }
  }

  // The kind picker lists only the limits the key has; a single one is shown as
  // a label instead.
  function renderApiKeyGrant() {
    const entry = apiKeyGrant.entry;
    if (!entry) return;
    const rows = apiKeyGrantRows();
    if (!rows.some(r => r.spec.kind === apiKeyGrant.kind) && rows.length) apiKeyGrant.kind = rows[0].spec.kind;
    $('apiKeyGrant_name').textContent = entry.name || t('apiKeys.unnamed');
    $('apiKeyGrant_masked').textContent = entry.keyMasked || '';
    const kinds = $('apiKeyGrant_kinds');
    const single = $('apiKeyGrant_kindSingle');
    if (rows.length > 1) {
      kinds.innerHTML = rows.map(r => '<label class="seg-item"><input type="radio" name="apiKeyGrant_kind" value="' + r.spec.kind + '"' +
        (r.spec.kind === apiKeyGrant.kind ? ' checked' : '') + ' /><span>' + escapeHtml(t(r.spec.labelKey)) + '</span></label>').join('');
      kinds.classList.remove('hidden');
      single.classList.add('hidden');
      single.textContent = '';
    } else {
      kinds.innerHTML = '';
      kinds.classList.add('hidden');
      single.textContent = rows.length ? t(rows[0].spec.labelKey) : '';
      single.classList.remove('hidden');
    }
    syncApiKeyGrantKind();
  }

  // The parts that follow the chosen kind: unit, input step and top-up presets.
  // The radios themselves are left alone so arrow keys keep their focus.
  function syncApiKeyGrantKind() {
    const spec = apiKeyLimitSpec(apiKeyGrant.kind);
    const unit = spec ? t(spec.unitKey) : '';
    $('apiKeyGrant_unit').textContent = unit;
    const amountEl = $('apiKeyGrant_amount');
    amountEl.step = spec && spec.integer ? '1' : 'any';
    amountEl.inputMode = spec && spec.integer ? 'numeric' : 'decimal';
    const presets = $('apiKeyGrant_presets');
    const cur = Number(amountEl.value);
    presets.innerHTML = (spec ? spec.grantPresets : []).map(n => '<button type="button" class="ak-preset' + (cur === n ? ' is-active' : '') +
      '" data-grant-preset="' + n + '">+' + escapeHtml(formatPreset(n)) + '</button>').join('');
    syncApiKeyGrantPreview();
  }

  function apiKeyGrantFigures(pairs) {
    return pairs.map(p => '<div class="ak-figure"><dt>' + escapeHtml(p[0]) + '</dt><dd>' + escapeHtml(p[1]) + '</dd></div>').join('');
  }

  // apiKeyGrantAmountError checks an amount before it is sent: positive, whole
  // for tokens and requests, and leaving the limit within the server's maximum.
  function apiKeyGrantAmountError(spec, row, raw) {
    const v = raw === '' ? NaN : Number(raw);
    if (!isFinite(v) || v <= 0) return t('apiKeys.grantAmountPositive');
    if (spec.integer && !Number.isInteger(v)) return t('apiKeys.grantAmountWhole');
    if (row && row.limit + v > API_KEY_LIMIT_MAX) return t('apiKeys.grantAmountTooLarge');
    return '';
  }

  // Current limit, used and left, then what the limit and the remainder become
  // with the typed amount, all in full figures.
  function syncApiKeyGrantPreview() {
    const spec = apiKeyLimitSpec(apiKeyGrant.kind);
    const row = apiKeyGrantRows().find(r => r.spec.kind === apiKeyGrant.kind) || null;
    const cur = $('apiKeyGrant_current');
    const prev = $('apiKeyGrant_preview');
    if (!spec || !row) {
      if (cur) cur.innerHTML = '';
      if (prev) prev.innerHTML = '';
      return;
    }
    const unit = ' ' + t(spec.unitKey);
    if (cur) {
      cur.innerHTML = apiKeyGrantFigures([
        [t('apiKeys.grantCurrentLimit'), formatExact(row.limit) + unit],
        [t('apiKeys.grantUsed'), formatExact(row.used) + unit],
        [t('apiKeys.grantRemaining'), formatExact(row.remaining) + unit]
      ]);
    }
    const raw = String($('apiKeyGrant_amount').value || '').trim();
    const valid = raw !== '' && !apiKeyGrantAmountError(spec, row, raw);
    const amount = valid ? Number(raw) : 0;
    const newLimit = row.limit + amount;
    if (prev) {
      prev.innerHTML = apiKeyGrantFigures([
        [t('apiKeys.grantNewLimit'), valid ? formatExact(newLimit) + unit : '—'],
        [t('apiKeys.grantRemainingAfter'), valid ? formatExact(Math.max(0, newLimit - row.used)) + unit : '—']
      ]);
    }
    qsa('[data-grant-preset]', $('apiKeyGrant_presets')).forEach(b => b.classList.toggle('is-active', valid && Number(b.dataset.grantPreset) === amount));
    if (raw !== '' && !valid) setApiKeyGrantError(apiKeyGrantAmountError(spec, row, raw), true);
    else if ($('apiKeyGrant_amountError') && !$('apiKeyGrant_amountError').classList.contains('hidden')) setApiKeyGrantError('', true);
  }

  // After the key changed under the dialog: show its new figures, or close the
  // dialog when Add quota no longer applies to it.
  function refreshApiKeyGrantEntry() {
    if (!isDialogOpen('apiKeyGrantModal') || !apiKeyGrant.entry) return;
    const fresh = apiKeysCache.find(x => x.id === apiKeyGrant.entry.id);
    if (!fresh || apiKeyMode(fresh) !== 'fixed') {
      closeApiKeyGrantModal();
      return;
    }
    apiKeyGrant.entry = fresh;
    renderApiKeyGrant();
  }

  async function submitApiKeyGrant() {
    if (apiKeyGrant.submitting || !apiKeyGrant.entry) return;
    const entry = apiKeyGrant.entry;
    const spec = apiKeyLimitSpec(apiKeyGrant.kind);
    const row = apiKeyGrantRows().find(r => spec && r.spec.kind === spec.kind) || null;
    if (!spec || !row) return;
    const raw = String($('apiKeyGrant_amount').value || '').trim();
    const invalid = apiKeyGrantAmountError(spec, row, raw);
    if (invalid) {
      setApiKeyGrantError(invalid, true);
      $('apiKeyGrant_amount').focus();
      return;
    }
    const amount = Number(raw);
    const reason = String($('apiKeyGrant_reason').value || '').trim().slice(0, 500);
    setApiKeyGrantError('');
    apiKeyGrant.submitting = true;
    const btn = $('apiKeyGrantSaveBtn');
    btn.disabled = true;
    let res = null;
    let d = {};
    try {
      res = await api('/api-keys/' + encodeURIComponent(entry.id) + '/quota-grant', {
        method: 'POST',
        body: JSON.stringify({ kind: spec.kind, amount, reason, opId: apiKeyGrant.opId })
      });
      d = await res.json().catch(() => ({}));
    } catch (e) {
      // The request may or may not have landed. The same operation id makes a
      // retry safe: the server replays a grant it already made.
      res = null;
    }
    apiKeyGrant.submitting = false;
    btn.disabled = false;
    if (!isDialogOpen('apiKeyGrantModal') || apiKeyGrant.entry !== entry) {
      if (res && res.ok) loadApiKeys();
      return;
    }
    if (!res) {
      setApiKeyGrantError(t('apiKeys.grantNetwork'));
      return;
    }
    if (res.ok && d.success !== false) {
      const label = entry.name || t('apiKeys.unnamed');
      if (d.replayed) toast(t('apiKeys.grantReplayed', label), 'info');
      else toast(t('apiKeys.grantDone', formatExact(amount), t(spec.unitKey), label), 'success');
      closeApiKeyGrantModal();
      await loadApiKeys();
      return;
    }
    const code = d && d.code;
    if (res.status === 404) {
      toast(t('apiKeys.grantNotFound'), 'error');
      closeApiKeyGrantModal();
      await loadApiKeys();
    } else if (code === 'periodic_key' || code === 'limit_not_set') {
      toast(t(code === 'periodic_key' ? 'apiKeys.grantPeriodic' : 'apiKeys.grantLimitNotSet'), 'error', { duration: 8000 });
      closeApiKeyGrantModal();
      await loadApiKeys();
    } else if (code === 'op_conflict') {
      // That id already granted something else, so that grant stands. A fresh
      // id lets the operator make a new, deliberate grant after checking.
      apiKeyGrant.opId = newOpId();
      setApiKeyGrantError(t('apiKeys.grantOpConflict'));
      await loadApiKeys();
      refreshApiKeyGrantEntry();
    } else if (code === 'invalid_amount') {
      setApiKeyGrantError(t('apiKeys.grantInvalidAmount'), true);
    } else if (code === 'invalid_kind') {
      setApiKeyGrantError(t('apiKeys.grantInvalidKind'));
    } else if (code === 'invalid_op_id') {
      apiKeyGrant.opId = newOpId();
      setApiKeyGrantError(t('apiKeys.grantInvalidOpId'));
    } else {
      setApiKeyGrantError((d && d.error) || t('common.failed'));
    }
  }

  // ---- History of admin changes ----
  // Newest first, 50 at a time; "Load more" asks for the events before the last
  // one shown. The server keeps a deleted key's history, so this works for any
  // id it was given.
  const apiKeyHistory = { id: '', events: [], hasMore: false, state: 'idle', error: '', seq: 0 };
  const API_KEY_HISTORY_ACTIONS = {
    create: 'apiKeys.histCreate', update: 'apiKeys.histUpdate', grant: 'apiKeys.histGrant',
    reset: 'apiKeys.histReset', rotate: 'apiKeys.histRotate', delete: 'apiKeys.histDelete'
  };
  // Field names of a change, and of the counters a reset recorded.
  const API_KEY_FIELD_LABELS = {
    name: 'apiKeys.formName', enabled: 'apiKeys.fieldEnabled', expiresAt: 'apiKeys.expiration',
    tokenLimit: 'apiKeys.fieldTokenLimit', creditLimit: 'apiKeys.fieldCreditLimit', requestLimit: 'apiKeys.fieldRequestLimit',
    resetPolicy: 'apiKeys.resetPolicy', enforcementMode: 'apiKeys.enforcement',
    modelGroups: 'apiKeys.groupsLabel', extraModels: 'apiKeys.extraModelsLabel', allowedModels: 'apiKeys.fieldAllowedModels',
    tokens: 'apiKeys.fieldTokensUsed', tokensUsed: 'apiKeys.fieldTokensUsed', totalTokens: 'apiKeys.fieldTokensUsed',
    credits: 'apiKeys.fieldCreditsUsed', creditsUsed: 'apiKeys.fieldCreditsUsed',
    requests: 'apiKeys.fieldRequestsUsed', requestsCount: 'apiKeys.fieldRequestsUsed', requestsTotal: 'apiKeys.fieldRequestsUsed',
    requestsSuccess: 'apiKeys.fieldRequestsSuccess', requestsFailed: 'apiKeys.fieldRequestsFailed',
    requestsCancelled: 'apiKeys.fieldRequestsCancelled', requestsRejected: 'apiKeys.fieldRequestsRejected',
    requestsRefused: 'apiKeys.fieldRequestsRefused',
    inputTokens: 'apiKeys.fieldInputTokens', outputTokens: 'apiKeys.fieldOutputTokens'
  };
  const API_KEY_POLICY_LABELS = { lifetime: 'apiKeys.resetLifetime', daily: 'apiKeys.resetDaily', weekly: 'apiKeys.resetWeekly', monthly: 'apiKeys.resetMonthly' };
  const API_KEY_ENFORCE_LABELS = { soft: 'apiKeys.enforceSoftShort', strict: 'apiKeys.enforceStrictShort' };

  // The fields of a change in the order the labels list them (the edit form's
  // order, then usage totals before their breakdown); unknown fields last.
  const API_KEY_FIELD_ORDER = Object.keys(API_KEY_FIELD_LABELS);
  function apiKeyHistoryFields(changes) {
    const rank = f => { const i = API_KEY_FIELD_ORDER.indexOf(f); return i < 0 ? API_KEY_FIELD_ORDER.length : i; };
    return Object.keys(changes).sort((a, b) => rank(a) - rank(b));
  }

  function apiKeyFieldLabel(field) {
    return API_KEY_FIELD_LABELS[field] ? t(API_KEY_FIELD_LABELS[field]) : String(field);
  }

  function openApiKeyHistory(entry) {
    apiKeyHistory.id = entry.id;
    apiKeyHistory.events = [];
    apiKeyHistory.hasMore = false;
    apiKeyHistory.error = '';
    $('apiKeyHistory_name').textContent = entry.name || t('apiKeys.unnamed');
    $('apiKeyHistory_masked').textContent = entry.keyMasked || '';
    openDialog('apiKeyHistoryModal');
    loadApiKeyHistory(false);
  }

  function closeApiKeyHistory() {
    closeDialog('apiKeyHistoryModal');
    apiKeyHistory.seq++;
    apiKeyHistory.id = '';
    apiKeyHistory.events = [];
    apiKeyHistory.state = 'idle';
  }

  async function loadApiKeyHistory(more) {
    const seq = ++apiKeyHistory.seq;
    const id = apiKeyHistory.id;
    if (!id) return;
    apiKeyHistory.state = 'loading';
    apiKeyHistory.error = '';
    renderApiKeyHistory();
    try {
      const params = new URLSearchParams({ limit: '50' });
      const last = apiKeyHistory.events[apiKeyHistory.events.length - 1];
      if (more && last && last.id != null) params.set('before', String(last.id));
      const res = await api('/api-keys/' + encodeURIComponent(id) + '/events?' + params.toString());
      const d = await res.json().catch(() => ({}));
      if (seq !== apiKeyHistory.seq) return;
      if (!res.ok) {
        apiKeyHistory.state = 'error';
        apiKeyHistory.error = res.status === 404 ? t('apiKeys.historyUnsupported') : ((d && d.error) || t('apiKeys.historyLoadFailed'));
      } else {
        const events = Array.isArray(d.events) ? d.events.filter(ev => ev && typeof ev === 'object') : [];
        apiKeyHistory.events = more ? apiKeyHistory.events.concat(events) : events;
        apiKeyHistory.hasMore = !!d.hasMore && events.length > 0;
        apiKeyHistory.state = 'ready';
      }
    } catch (e) {
      if (seq !== apiKeyHistory.seq) return;
      apiKeyHistory.state = 'error';
      apiKeyHistory.error = t('apiKeys.historyLoadFailed');
    }
    renderApiKeyHistory();
  }

  // An event's changes arrive as an object, or as the JSON text the server
  // stored; anything else reads as no changes.
  function apiKeyEventChanges(ev) {
    let c = ev.changes;
    if (typeof c === 'string') {
      try { c = JSON.parse(c); } catch (e) { c = null; }
    }
    return c && typeof c === 'object' && !Array.isArray(c) ? c : {};
  }

  function apiKeyHistoryActionLabel(ev, changes) {
    const fields = Object.keys(changes);
    // A save that only flipped the switch reads as what it did.
    if (ev.action === 'update' && fields.length === 1 && fields[0] === 'enabled') {
      const c = changes.enabled;
      const to = c && typeof c === 'object' && 'to' in c ? c.to : c;
      return t(to ? 'apiKeys.histEnable' : 'apiKeys.histDisable');
    }
    const key = API_KEY_HISTORY_ACTIONS[ev.action];
    return key ? t(key) : String(ev.action || '—');
  }

  function apiKeyHistoryValue(field, v) {
    if (v == null || v === '') return '—';
    if (field === 'enabled') return t(v ? 'apiKeys.histOn' : 'apiKeys.histOff');
    if (field === 'expiresAt') return Number(v) > 0 ? fmtUnixLocal(v) : t('apiKeys.histNoExpiry');
    if (field === 'resetPolicy') return API_KEY_POLICY_LABELS[v] ? t(API_KEY_POLICY_LABELS[v]) : String(v);
    if (field === 'enforcementMode') return API_KEY_ENFORCE_LABELS[v] ? t(API_KEY_ENFORCE_LABELS[v]) : String(v);
    const spec = API_KEY_LIMIT_KINDS.find(s => s.limit === field);
    if (spec) return Number(v) > 0 ? formatExact(v) + ' ' + t(spec.unitKey) : t('apiKeys.histNoLimit');
    if (Array.isArray(v)) {
      if (!v.length) return t('apiKeys.histEmptyList');
      return v.map(x => {
        if (field !== 'modelGroups') return String(x);
        const g = modelGroupById(x);
        return g ? (g.name || String(x)) : String(x);
      }).join(', ');
    }
    if (typeof v === 'number') return formatExact(v);
    if (typeof v === 'boolean') return t(v ? 'apiKeys.histOn' : 'apiKeys.histOff');
    if (typeof v === 'object') return JSON.stringify(v);
    return String(v);
  }

  // A value a new key leaves unset: nothing, zero (no limit or expiry), off,
  // or an empty list.
  function apiKeyHistoryEmptyValue(v) {
    return v == null || v === '' || v === 0 || v === false || (Array.isArray(v) && !v.length);
  }

  function apiKeyHistoryItemHtml(ev) {
    const changes = apiKeyEventChanges(ev);
    const action = String(ev.action || '');
    const tone = action === 'grant' ? ' is-grant' : action === 'delete' || action === 'reset' ? ' is-danger' : '';
    const ts = Number(ev.ts) || 0;
    let html = '<li class="ak-hist-item"><div class="ak-hist-head">' +
      '<span class="ak-hist-action' + tone + '">' + escapeHtml(apiKeyHistoryActionLabel(ev, changes)) + '</span>' +
      '<time class="ak-hist-time"' + (ts ? ' title="' + escapeAttr(fmtUnixLocal(ts)) + '"' : '') + '>' + escapeHtml(fmtUnixShort(ts)) + '</time></div>';
    const spec = action === 'grant' ? apiKeyLimitSpec(ev.kind) : null;
    if (spec && Number(ev.amount) > 0) {
      html += '<div class="ak-hist-amount">' + escapeHtml(t('apiKeys.histGrantAmount', formatExact(ev.amount), t(spec.unitKey))) + '</div>';
    }
    const rows = [];
    apiKeyHistoryFields(changes).forEach(field => {
      const c = changes[field];
      const label = '<span class="ak-hist-field">' + escapeHtml(apiKeyFieldLabel(field)) + ':</span> ';
      const isChange = c && typeof c === 'object' && !Array.isArray(c) && ('from' in c || 'to' in c);
      // A create records every field from nothing; list only the values the
      // key started with, and skip the empty ones (no limit, no expiry, no list).
      if (action === 'create') {
        const v = isChange ? c.to : c;
        if (apiKeyHistoryEmptyValue(v)) return;
        rows.push('<li>' + label + escapeHtml(apiKeyHistoryValue(field, v)) + '</li>');
        return;
      }
      if (isChange) {
        rows.push('<li>' + label + escapeHtml(apiKeyHistoryValue(field, c.from)) + ' <span aria-hidden="true">→</span><span class="sr-only">' +
          escapeHtml(t('apiKeys.histTo')) + '</span> ' + escapeHtml(apiKeyHistoryValue(field, c.to)) + '</li>');
        return;
      }
      rows.push('<li>' + label + escapeHtml(apiKeyHistoryValue(field, c)) + '</li>');
    });
    if (rows.length) html += '<ul class="ak-hist-changes">' + rows.join('') + '</ul>';
    if (ev.reason) html += '<div class="ak-hist-reason">' + escapeHtml(t('apiKeys.histReason', String(ev.reason))) + '</div>';
    const by = [ev.actor || 'admin'];
    if (ev.ip) by.push(String(ev.ip));
    html += '<div class="ak-hist-meta">' + escapeHtml(by.join(' · ')) + '</div></li>';
    return html;
  }

  function renderApiKeyHistory() {
    const list = $('apiKeyHistory_list');
    const status = $('apiKeyHistory_status');
    const more = $('apiKeyHistory_more');
    const retry = $('apiKeyHistory_retry');
    if (!list || !status) return;
    const h = apiKeyHistory;
    list.innerHTML = h.events.map(apiKeyHistoryItemHtml).join('');
    list.classList.toggle('hidden', !h.events.length);
    let text = '';
    if (h.state === 'loading') text = t('apiKeys.historyLoading');
    else if (h.state === 'error') text = h.error || t('apiKeys.historyLoadFailed');
    else if (h.state === 'ready' && !h.events.length) text = t('apiKeys.historyEmpty');
    status.textContent = text;
    status.classList.toggle('hidden', !text);
    status.classList.toggle('is-error', h.state === 'error');
    if (more) more.classList.toggle('hidden', !(h.hasMore && h.state === 'ready'));
    if (retry) retry.classList.toggle('hidden', h.state !== 'error');
  }

  // Redraws the API key dialogs that are open, after a language switch.
  function refreshApiKeyDialogs() {
    syncApiKeyCreditHelper();
    if (isDialogOpen('apiKeyModal')) syncApiKeyQuotaUI();
    if (isDialogOpen('apiKeyGrantModal')) renderApiKeyGrant();
    if (isDialogOpen('apiKeyHistoryModal')) renderApiKeyHistory();
  }

  async function showNewApiKey(plaintext, id) {
    $('apiKeyShowValue').value = plaintext || '';
    apiKeyLastPortalUrl = '';
    const openBtn = $('apiKeyShowPortalBtn');
    const copyBtn = $('apiKeyShowPortalCopyBtn');
    if (openBtn) openBtn.classList.add('hidden');
    if (copyBtn) copyBtn.classList.add('hidden');
    if (id) {
      try {
        const res = await api('/api-keys/' + encodeURIComponent(id) + '/portal-token', { method: 'POST', body: '{}' });
        const d = await res.json().catch(() => ({}));
        if (res.ok && d.url) {
          apiKeyLastPortalUrl = d.url;
          if (openBtn) openBtn.classList.remove('hidden');
          if (copyBtn) copyBtn.classList.remove('hidden');
        }
      } catch (e) { /* portal optional */ }
    }
    openDialog('apiKeyShowModal');
    setTimeout(() => {
      const el = $('apiKeyShowValue');
      if (el) { try { el.select(); } catch (_) { } }
    }, 0);
  }

  function closeShowApiKeyModal() {
    closeDialog('apiKeyShowModal');
    $('apiKeyShowValue').value = '';
    apiKeyLastPortalUrl = '';
  }

  function csvCell(v) {
    const s = v == null ? '' : String(v);
    if (/[",\n]/.test(s)) return '"' + s.replace(/"/g, '""') + '"';
    return s;
  }

  function showBatchApiKeys(rows) {
    apiKeyBatchSecrets = (rows || []).map((row) => ({
      name: row && row.name ? String(row.name) : '',
      key: row && row.key ? String(row.key) : ''
    })).filter((row) => row.key);
    const tbody = $('apiKeyBatchResultRows');
    if (tbody) {
      tbody.innerHTML = apiKeyBatchSecrets.map((row, idx) => {
        return '<tr>' +
          '<td>' + escapeHtml(row.name || t('apiKeys.unnamed')) + '</td>' +
          '<td class="ak-batch-key">' + escapeHtml(row.key) + '</td>' +
          '<td><button class="btn btn-outline btn-sm" type="button" data-batch-copy="' + idx + '">' + escapeHtml(t('apiKeys.copyBtn')) + '</button></td>' +
          '</tr>';
      }).join('') || '<tr><td colspan="3" class="muted-text">' + escapeHtml(t('apiKeys.empty')) + '</td></tr>';
    }
    openDialog('apiKeyBatchResultModal');
  }

  function closeBatchResultModal() {
    closeDialog('apiKeyBatchResultModal');
    apiKeyBatchSecrets = [];
    const tbody = $('apiKeyBatchResultRows');
    if (tbody) tbody.innerHTML = '';
  }

  async function copyBatchSecret(idx) {
    const row = apiKeyBatchSecrets[idx];
    if (!row || !row.key) return;
    try {
      await copyText(row.key);
      toast(t('apiKeys.copySuccess'), 'success');
    } catch (e) {
      toast(t('common.failed'), 'error');
    }
  }

  async function copyAllBatchSecrets() {
    if (!apiKeyBatchSecrets.length) return;
    const text = apiKeyBatchSecrets.map((row) => (row.name ? row.name + '\t' : '') + row.key).join('\n');
    try {
      await copyText(text);
      toast(t('apiKeys.copySuccess'), 'success');
    } catch (e) {
      toast(t('common.failed'), 'error');
    }
  }

  function downloadBatchCsv() {
    if (!apiKeyBatchSecrets.length) return;
    const lines = ['name,key'].concat(apiKeyBatchSecrets.map((row) => csvCell(row.name) + ',' + csvCell(row.key)));
    const blob = new Blob([lines.join('\n')], { type: 'text/csv;charset=utf-8' });
    const a = document.createElement('a');
    a.href = URL.createObjectURL(blob);
    a.download = 'api-keys.csv';
    a.click();
    URL.revokeObjectURL(a.href);
  }

  async function copyNewApiKey() {
    const val = $('apiKeyShowValue').value;
    if (!val) return;
    try {
      await copyText(val);
      toast(t('apiKeys.copySuccess'), 'success');
    } catch (e) {
      toast(t('common.failed'), 'error');
    }
  }

  // ---- Model groups ----
  // loadModelGroups refreshes the shared cache and every view built from it.
  // Only the newest call lands. A failed refresh keeps the last good list; a
  // server without the key store (501) leaves the feature off.
  async function loadModelGroups() {
    const seq = ++modelGroupsLoadSeq;
    if (modelGroupsState !== 'ready') {
      modelGroupsState = 'loading';
      renderModelGroupsViews();
    }
    try {
      const res = await api('/model-groups');
      if (seq !== modelGroupsLoadSeq) return modelGroupsCache;
      if (res.status === 501) {
        modelGroupsCache = [];
        modelGroupsState = 'unsupported';
      } else {
        if (!res.ok) throw new Error('http ' + res.status);
        const d = await res.json();
        if (seq !== modelGroupsLoadSeq) return modelGroupsCache;
        modelGroupsCache = Array.isArray(d.groups) ? d.groups.filter(g => g && g.id) : [];
        modelGroupsState = 'ready';
      }
    } catch (e) {
      if (seq !== modelGroupsLoadSeq) return modelGroupsCache;
      if (modelGroupsState !== 'ready') modelGroupsState = 'error';
    }
    renderModelGroupsViews();
    // Rows only: an empty cache would paint "no keys yet" before the key list
    // itself has loaded.
    if (apiKeysCache.length) renderApiKeys();
    return modelGroupsCache;
  }

  // Everything drawn from the group cache except the key rows, which
  // renderApiKeys owns.
  function renderModelGroupsViews() {
    renderModelGroups();
    populateApiKeyGroupFilter();
    renderOpenModelPickers();
    if (isDialogOpen('modelGroupAssignModal')) renderModelGroupAssign();
  }

  function renderModelGroups() {
    const body = $('modelGroupsList');
    if (!body) return;
    const message = (key) => {
      body.innerHTML = '<tr><td colspan="5" class="muted-text" style="padding:0.75rem;">' + escapeHtml(t(key)) + '</td></tr>';
    };
    if (!modelGroupsCache.length) {
      message(modelGroupsState === 'loading' || modelGroupsState === 'idle' ? 'modelGroups.loading'
        : modelGroupsState === 'error' ? 'modelGroups.loadFailed'
        : modelGroupsState === 'unsupported' ? 'modelGroups.unsupported' : 'modelGroups.empty');
      return;
    }
    const priced = apiKeyPricing.state === 'ready' ? apiKeyPricing.priced : null;
    body.innerHTML = modelGroupsCache.map(g => {
      const id = escapeAttr(g.id);
      const models = modelGroupModels(g);
      // A credit-limited key holding this group is refused on these.
      const unpriced = priced ? models.filter(n => !priced.has(n)) : [];
      const keyCount = Number(g.keyCount) || 0;
      return '<tr data-group-id="' + id + '">' +
        '<td class="ak-group-cell-name">' + escapeHtml(g.name || g.id) + '</td>' +
        '<td class="ak-group-cell-desc">' + (g.description ? escapeHtml(g.description) : '<span class="muted-text">—</span>') + '</td>' +
        '<td class="num"><span class="ak-group-models" title="' + escapeAttr(models.join(', ')) + '">' +
          escapeHtml(t('apiKeys.modelsBadge', formatNum(models.length))) + '</span>' +
          (unpriced.length ? '<span class="ak-group-unpriced" title="' + escapeAttr(t('modelGroups.unpricedTip', unpriced.join(', '))) + '">' +
            '<i class="fa-solid fa-triangle-exclamation" aria-hidden="true"></i>' +
            escapeHtml(t('modelGroups.unpricedCount', formatNum(unpriced.length))) + '</span>' : '') +
          '</td>' +
        '<td class="num">' + (keyCount > 0
          ? '<button type="button" class="ak-group-keys-link" data-group-action="keys" data-id="' + id + '" title="' +
            escapeAttr(t('modelGroups.showKeys')) + '">' + escapeHtml(formatNum(keyCount)) + '</button>'
          : escapeHtml(formatNum(0))) + '</td>' +
        '<td><div class="flex items-center gap-1" style="flex-wrap:wrap;">' +
          '<button class="btn btn-outline btn-sm" type="button" data-group-action="edit" data-id="' + id + '">' + escapeHtml(t('apiKeys.actionEdit')) + '</button>' +
          '<button class="btn btn-danger btn-sm" type="button" data-group-action="delete" data-id="' + id + '">' + escapeHtml(t('apiKeys.actionDelete')) + '</button>' +
        '</div></td></tr>';
    }).join('');
  }

  // The key list's group filter. A group deleted elsewhere drops out of the
  // filter (and the list reloads unfiltered) once a fresh group list proves it
  // is gone; until then the choice stays listed under its id.
  function populateApiKeyGroupFilter() {
    const sel = $('apiKeysFilterGroup');
    if (!sel) return;
    let cur = apiKeysQuery.modelGroup || '';
    if (cur && modelGroupsState === 'ready' && !modelGroupById(cur)) cur = '';
    const opt = (value, label, hint) => '<option value="' + escapeAttr(value) + '"' +
      (hint ? ' data-hint="' + escapeAttr(hint) + '"' : '') + '>' + escapeHtml(label) + '</option>';
    const opts = [opt('', t('apiKeys.groupAny'))];
    modelGroupsCache.forEach(g => opts.push(opt(g.id, g.name || g.id, t('modelGroups.keysCount', formatNum(g.keyCount || 0)))));
    if (cur && !modelGroupById(cur)) opts.push(opt(cur, cur));
    const html = opts.join('');
    if (sel._groupHtml !== html) {
      sel._groupHtml = html;
      sel.innerHTML = html;
    }
    sel.value = cur;
    syncCustomSelect(sel);
    if (cur !== (apiKeysQuery.modelGroup || '')) {
      apiKeysQuery.modelGroup = cur;
      apiKeysQuery.offset = 0;
      loadApiKeys();
    }
  }

  // ---- Page entry points ----
  function openApiKeysPage() {
    loadApiKeys();
    loadModelGroups();
    ensureApiKeyPricing();
  }

  // applyApiKeysParams shows the keys a drill-down names: q (the search box),
  // status, usage and sort, each only when it is a value the toolbar offers.
  // The other filters are cleared so no named key is hidden by them.
  function applyApiKeysParams(params) {
    if (!params || !['q', 'status', 'usage', 'sort'].some(k => params.has(k))) return;
    const pick = (key, allowed) => {
      const v = params.get(key) || '';
      return allowed.includes(v) ? v : '';
    };
    apiKeysQuery.q = (params.get('q') || '').slice(0, 200);
    apiKeysQuery.status = pick('status', ['active', 'disabled', 'expired', 'exhausted']);
    apiKeysQuery.usage = pick('usage', ['high', 'never', 'recent']);
    apiKeysQuery.mode = '';
    apiKeysQuery.quota = '';
    apiKeysQuery.modelGroup = '';
    const sort = pick('sort', ['created_desc', 'name', 'last_used', 'usage']);
    if (sort) apiKeysQuery.sort = sort;
    apiKeysQuery.offset = 0;
    const search = $('apiKeysSearch');
    if (search) search.value = apiKeysQuery.q;
    [['apiKeysFilterStatus', apiKeysQuery.status], ['apiKeysFilterUsage', apiKeysQuery.usage],
      ['apiKeysFilterMode', ''], ['apiKeysFilterQuota', ''], ['apiKeysFilterGroup', ''],
      ['apiKeysSort', apiKeysQuery.sort]].forEach(([id, v]) => {
      const el = $(id);
      if (!el) return;
      el.value = v;
      syncCustomSelect(el);
    });
  }

  // The price book marks the models a credit-limited key would be refused on.
  function openModelGroupsPage() {
    loadModelGroups();
    ensureApiKeyPricing();
  }

  // A group's key count opens the key list showing exactly those keys, so the
  // other filters are cleared rather than left to hide some of them.
  function showModelGroupKeys(gid) {
    apiKeysQuery.q = '';
    apiKeysQuery.status = '';
    apiKeysQuery.mode = '';
    apiKeysQuery.quota = '';
    apiKeysQuery.usage = '';
    apiKeysQuery.modelGroup = gid;
    apiKeysQuery.offset = 0;
    if ($('apiKeysSearch')) $('apiKeysSearch').value = '';
    ['apiKeysFilterStatus', 'apiKeysFilterMode', 'apiKeysFilterQuota', 'apiKeysFilterUsage'].forEach(id => {
      const el = $(id);
      if (!el) return;
      el.value = '';
      syncCustomSelect(el);
    });
    populateApiKeyGroupFilter();
    navigate('apikeys');
  }

  // ---- Group editor ----
  function setModelGroupError(msg) {
    const el = $('modelGroupForm_error');
    if (!el) return;
    el.textContent = msg || '';
    el.classList.toggle('hidden', !msg);
  }

  function openModelGroupModal(group, opts) {
    modelGroupEditingId = group ? group.id : '';
    modelGroupTickOnCreate = !group && !!(opts && opts.tickOnKey);
    ensureApiKeyPricing();
    const title = $('modelGroupModalTitle');
    if (title) {
      const key = group ? 'modelGroups.modalTitleEdit' : 'modelGroups.modalTitleCreate';
      title.setAttribute('data-i18n', key);
      title.textContent = t(key);
    }
    $('modelGroupForm_name').value = group ? (group.name || '') : '';
    $('modelGroupForm_description').value = group ? (group.description || '') : '';
    const models = modelGroupModels(group);
    groupModelPicker.checked = new Set(models);
    groupModelPicker.initial = new Set(models);
    groupModelPicker.covered = new Map();
    $('modelGroupForm_modelFilter').value = '';
    setModelGroupError('');
    modelGroupSubmitting = false;
    $('modelGroupModalSaveBtn').disabled = false;
    renderModelPicker(groupModelPicker);
    openDialog('modelGroupModal');
    loadApiKeyModelOptions();
  }

  function closeModelGroupModal() {
    closeDialog('modelGroupModal');
    modelGroupEditingId = '';
    modelGroupSubmitting = false;
    $('modelGroupModalSaveBtn').disabled = false;
  }

  // The server enforces the same limits; checking here keeps the dialog's own
  // message next to the field instead of a round trip.
  function modelGroupFormError(name, description, models) {
    if (!name) return { msg: t('modelGroups.nameRequired'), focus: 'modelGroupForm_name' };
    if (Array.from(name).length > 64) return { msg: t('modelGroups.nameTooLong', 64), focus: 'modelGroupForm_name' };
    if (Array.from(description).length > 240) return { msg: t('modelGroups.descriptionTooLong', 240), focus: 'modelGroupForm_description' };
    if (!models.length) return { msg: t('modelGroups.modelsRequired'), focus: 'modelGroupForm_modelFilter' };
    return null;
  }

  async function submitModelGroupModal() {
    if (modelGroupSubmitting) return;
    // NFC first, so a name typed with combining marks (o + U+0302) and its
    // precomposed twin (U+00F4) are one name to the server's uniqueness check.
    const name = $('modelGroupForm_name').value.normalize('NFC').trim();
    const description = $('modelGroupForm_description').value.normalize('NFC').trim();
    const models = Array.from(groupModelPicker.checked).sort();
    const invalid = modelGroupFormError(name, description, models);
    if (invalid) {
      setModelGroupError(invalid.msg);
      const el = $(invalid.focus);
      if (el) el.focus();
      return;
    }
    setModelGroupError('');
    modelGroupSubmitting = true;
    const saveBtn = $('modelGroupModalSaveBtn');
    saveBtn.disabled = true;
    const editing = modelGroupEditingId;
    try {
      const res = await api(editing ? '/model-groups/' + encodeURIComponent(editing) : '/model-groups', {
        method: editing ? 'PUT' : 'POST',
        body: JSON.stringify({ name, description, models })
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) {
        if (d.code === 'name_taken') {
          setModelGroupError(t('modelGroups.nameTaken', name));
          $('modelGroupForm_name').focus();
          return;
        }
        throw new Error(d.error || t('common.saveFailed'));
      }
      const updated = Number(d.keysUpdated) || 0;
      toast(!editing ? t('modelGroups.created')
        : updated > 0 ? t('modelGroups.updatedKeys', formatNum(updated)) : t('modelGroups.updated'), 'success');
      const tickId = !editing && modelGroupTickOnCreate && d.group && d.group.id ? d.group.id : '';
      closeModelGroupModal();
      await loadModelGroups();
      if (tickId && isDialogOpen('apiKeyModal')) {
        apiKeyGroupChecked.add(tickId);
        syncModelScopeUI();
      }
    } catch (e) {
      setModelGroupError((e && e.message) || t('common.saveFailed'));
    } finally {
      modelGroupSubmitting = false;
      saveBtn.disabled = false;
    }
  }

  async function deleteModelGroup(id) {
    const g = modelGroupById(id);
    const name = g ? (g.name || id) : id;
    const ok = await confirmAction(t('modelGroups.confirmDelete', name), {
      title: t('apiKeys.actionDelete'),
      confirmText: t('apiKeys.actionDelete'),
      variant: 'danger'
    });
    if (!ok) return;
    try {
      const res = await api('/model-groups/' + encodeURIComponent(id), { method: 'DELETE' });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) {
        if (d.code === 'group_in_use') {
          const n = d.keyCount != null ? d.keyCount : (g && g.keyCount) || 0;
          throw new Error(t('modelGroups.inUse', name, formatNum(n)));
        }
        throw new Error(d.error || t('common.failed'));
      }
      toast(t('modelGroups.deleted'), 'success');
    } catch (e) {
      toast((e && e.message) || t('common.failed'), 'error');
    }
    // Refresh either way: a refusal means this tab's key count was stale.
    await loadModelGroups();
  }

  // ---- Bulk assign ----
  function setModelGroupAssignError(msg) {
    const el = $('modelGroupAssignError');
    if (!el) return;
    el.textContent = msg || '';
    el.classList.toggle('hidden', !msg);
  }

  function renderModelGroupAssign() {
    const summary = $('modelGroupAssignSummary');
    if (summary) summary.textContent = t('modelGroups.assignSummary', formatNum(apiKeySelected.size));
    const add = $('modelGroupAssignAdd');
    if (add) add.innerHTML = groupChipsHtml(modelGroupAssign.add, ' data-assign="add"');
    const remove = $('modelGroupAssignRemove');
    if (remove) remove.innerHTML = groupChipsHtml(modelGroupAssign.remove, ' data-assign="remove"');
    syncModelGroupAssignNote();
  }

  // A bulk add never narrows a key that allows every model: the server skips
  // such keys and lists them in skippedOpen. While some are ticked (on any
  // page) and a group is ticked to add, the dialog says they stay as they are.
  // Removing groups leaves them as they are anyway, so it shows nothing.
  function syncModelGroupAssignNote() {
    const open = modelGroupAssign.add.size ? Array.from(apiKeySelected.values()).filter(s => s.open) : [];
    const note = $('modelGroupAssignNote');
    if (note) note.classList.toggle('hidden', !open.length);
    const text = $('modelGroupAssignNoteText');
    if (text) {
      const names = open.map(s => s.name || t('apiKeys.unnamed'));
      text.textContent = !open.length ? '' : t('modelGroups.assignOpenKept', formatNum(open.length)) + ' ' +
        t('modelGroups.wouldUnrestrictKeys', names.slice(0, 5).join(', ') + (names.length > 5 ? ', …' : ''));
    }
    const save = $('modelGroupAssignSaveBtn');
    if (save) save.disabled = modelGroupAssign.submitting;
  }

  function openModelGroupAssign() {
    if (!apiKeySelected.size) return;
    modelGroupAssign.add = new Set();
    modelGroupAssign.remove = new Set();
    modelGroupAssign.submitting = false;
    setModelGroupAssignError('');
    renderModelGroupAssign();
    openDialog('modelGroupAssignModal');
    loadModelGroups();
  }

  function closeModelGroupAssign() {
    closeDialog('modelGroupAssignModal');
    modelGroupAssign.submitting = false;
    syncModelGroupAssignNote();
  }

  // A group is either added or removed, never both: ticking it in one list
  // unticks it in the other. The boxes are updated in place so focus stays on
  // the one just toggled.
  function toggleModelGroupAssign(list, gid, on) {
    if (list !== 'add' && list !== 'remove') return;
    const mine = modelGroupAssign[list];
    const other = modelGroupAssign[list === 'add' ? 'remove' : 'add'];
    if (on) { mine.add(gid); other.delete(gid); } else mine.delete(gid);
    qsa('#modelGroupAssignModal input[data-assign][data-group]').forEach(box => {
      if (box.dataset.group === gid) box.checked = modelGroupAssign[box.dataset.assign].has(gid);
    });
    setModelGroupAssignError('');
    syncModelGroupAssignNote();
  }

  async function submitModelGroupAssign() {
    if (modelGroupAssign.submitting) return;
    const keyIds = Array.from(apiKeySelected.keys());
    const add = Array.from(modelGroupAssign.add).sort();
    const remove = Array.from(modelGroupAssign.remove).sort();
    if (!keyIds.length) { closeModelGroupAssign(); return; }
    if (!add.length && !remove.length) { setModelGroupAssignError(t('modelGroups.assignPickOne')); return; }
    modelGroupAssign.submitting = true;
    syncModelGroupAssignNote();
    try {
      const res = await api('/model-groups/assign', { method: 'POST', body: JSON.stringify({ keyIds, add, remove }) });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) {
        if (d.code === 'would_unrestrict') {
          const ids = Array.isArray(d.keyIds) ? d.keyIds : [];
          const names = ids.map(id => (apiKeySelected.get(id) || {}).name || id);
          let msg = t('modelGroups.wouldUnrestrict', formatNum(ids.length || keyIds.length));
          if (names.length) {
            msg += ' ' + t('modelGroups.wouldUnrestrictKeys', names.slice(0, 5).join(', ') + (names.length > 5 ? ', …' : ''));
          }
          setModelGroupAssignError(msg);
          return;
        }
        if (d.code === 'unknown_keys') {
          // Deleted elsewhere since they were ticked: drop them from the
          // selection and let the operator apply again to the rest.
          const gone = Array.isArray(d.keyIds) ? d.keyIds : [];
          gone.forEach(id => apiKeySelected.delete(id));
          loadApiKeys();
          if (!apiKeySelected.size) {
            closeModelGroupAssign();
            toastWarning(t('modelGroups.assignKeysGone', formatNum(gone.length)));
            return;
          }
          renderModelGroupAssign();
          setModelGroupAssignError(t('modelGroups.assignKeysGone', formatNum(gone.length)) + '. ' +
            t('modelGroups.assignRetry', formatNum(apiKeySelected.size)));
          return;
        }
        throw new Error(d.error || t('common.saveFailed'));
      }
      const updated = formatNum(Number(d.updated) || 0);
      const kept = Array.isArray(d.skippedOpen) ? d.skippedOpen.length : 0;
      toast(kept ? t('modelGroups.assignedKeptOpen', updated, formatNum(kept)) : t('modelGroups.assigned', updated), 'success');
      apiKeySelected.clear();
      closeModelGroupAssign();
      await Promise.all([loadApiKeys(), loadModelGroups()]);
    } catch (e) {
      setModelGroupAssignError((e && e.message) || t('common.saveFailed'));
    } finally {
      modelGroupAssign.submitting = false;
      syncModelGroupAssignNote();
    }
  }

  function bindModelGroupEvents() {
    const addBtn = $('addModelGroupBtn');
    if (addBtn) addBtn.addEventListener('click', () => openModelGroupModal(null));
    // The key modal stays open underneath, so nothing typed there is lost.
    const newGroupBtn = $('apiKeyForm_newGroup');
    if (newGroupBtn) newGroupBtn.addEventListener('click', () => openModelGroupModal(null, { tickOnKey: true }));
    const list = $('modelGroupsList');
    if (list) list.addEventListener('click', e => {
      const btn = e.target.closest('[data-group-action]');
      if (!btn || !btn.dataset.id) return;
      if (btn.dataset.groupAction === 'edit') {
        const g = modelGroupById(btn.dataset.id);
        if (g) openModelGroupModal(g);
      } else if (btn.dataset.groupAction === 'delete') {
        deleteModelGroup(btn.dataset.id);
      } else if (btn.dataset.groupAction === 'keys') {
        showModelGroupKeys(btn.dataset.id);
      }
    });
    bindModelPicker(groupModelPicker);
    const saveBtn = $('modelGroupModalSaveBtn');
    if (saveBtn) saveBtn.addEventListener('click', submitModelGroupModal);
    const cancelBtn = $('modelGroupModalCancelBtn');
    if (cancelBtn) cancelBtn.addEventListener('click', closeModelGroupModal);
    const closeBtn = $('modelGroupModalClose');
    if (closeBtn) closeBtn.addEventListener('click', closeModelGroupModal);
    bindDialogBackdropClose('modelGroupModal', closeModelGroupModal);

    // Key modal: ticking a group locks the models it grants in the list below.
    const chips = $('apiKeyForm_groupList');
    if (chips) chips.addEventListener('change', e => {
      const box = e.target.closest('input[data-group]');
      if (!box) return;
      if (box.checked) apiKeyGroupChecked.add(box.dataset.group);
      else apiKeyGroupChecked.delete(box.dataset.group);
      syncApiKeyCovered();
      renderModelPicker(apiKeyModelPicker);
    });

    // List selection and the bulk bar.
    const selectAll = $('apiKeysSelectAll');
    if (selectAll) selectAll.addEventListener('change', () => selectApiKeysOnPage(selectAll.checked));
    const keys = $('apiKeysList');
    if (keys) keys.addEventListener('change', e => {
      const box = e.target.closest('input[data-apikey-select]');
      if (!box || !box.dataset.id) return;
      const entry = apiKeysCache.find(x => x.id === box.dataset.id);
      if (box.checked) apiKeySelected.set(box.dataset.id, apiKeySelectionInfo(entry));
      else apiKeySelected.delete(box.dataset.id);
      syncApiKeySelection();
    });
    const clearSel = $('apiKeysClearSelectionBtn');
    if (clearSel) clearSel.addEventListener('click', () => { apiKeySelected.clear(); renderApiKeys(); });
    const assignBtn = $('apiKeysAssignGroupsBtn');
    if (assignBtn) assignBtn.addEventListener('click', openModelGroupAssign);
    const assignBody = $('modelGroupAssignModal');
    if (assignBody) assignBody.addEventListener('change', e => {
      const box = e.target.closest('input[data-assign][data-group]');
      if (box) toggleModelGroupAssign(box.dataset.assign, box.dataset.group, box.checked);
    });
    const assignSave = $('modelGroupAssignSaveBtn');
    if (assignSave) assignSave.addEventListener('click', submitModelGroupAssign);
    const assignCancel = $('modelGroupAssignCancelBtn');
    if (assignCancel) assignCancel.addEventListener('click', closeModelGroupAssign);
    const assignClose = $('modelGroupAssignClose');
    if (assignClose) assignClose.addEventListener('click', closeModelGroupAssign);
    bindDialogBackdropClose('modelGroupAssignModal', closeModelGroupAssign);
  }

  function bindApiKeyEvents() {
    const list = $('apiKeysList');
    if (list) {
      list.addEventListener('click', e => {
        const btn = e.target.closest('[data-apikey-action]');
        if (!btn) return;
        const action = btn.dataset.apikeyAction;
        const id = btn.dataset.id;
        // The switch acts on change, below.
        if (!id || action === 'toggle') return;
        if (action === 'menu') {
          if (apiKeyRowMenu.trigger === btn) closeApiKeyRowMenu(true);
          else openApiKeyRowMenu(btn, false);
          return;
        }
        if (action === 'quota') {
          toggleApiKeyQuotaExact(btn);
          return;
        }
        runApiKeyRowAction(action, id);
      });
      // Arrow keys on a row's menu button open its menu at the first or last item.
      list.addEventListener('keydown', e => {
        if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return;
        const btn = e.target.closest('[data-apikey-action="menu"]');
        if (!btn) return;
        e.preventDefault();
        openApiKeyRowMenu(btn, e.key === 'ArrowUp');
      });
      list.addEventListener('change', e => {
        const cb = e.target.closest('input[data-apikey-action="toggle"]');
        if (!cb) return;
        const id = cb.dataset.id;
        if (!id) return;
        toggleApiKeyEntry(id, cb.checked);
      });
    }
    const addBtn = $('addApiKeyBtn');
    if (addBtn) addBtn.addEventListener('click', () => openApiKeyModal(null, 'create'));
    const batchBtn = $('batchApiKeyBtn');
    if (batchBtn) batchBtn.addEventListener('click', () => openApiKeyModal(null, 'batch'));
    const saveBtn = $('apiKeyModalSaveBtn');
    if (saveBtn) saveBtn.addEventListener('click', submitApiKeyModal);
    const cancelBtn = $('apiKeyModalCancelBtn');
    if (cancelBtn) cancelBtn.addEventListener('click', closeApiKeyModal);
    const closeBtn = $('apiKeyModalClose');
    if (closeBtn) closeBtn.addEventListener('click', closeApiKeyModal);
    const showCloseBtn = $('apiKeyShowCloseBtn');
    if (showCloseBtn) showCloseBtn.addEventListener('click', closeShowApiKeyModal);
    const showCloseX = $('apiKeyShowClose');
    if (showCloseX) showCloseX.addEventListener('click', closeShowApiKeyModal);
    const copyBtn = $('apiKeyShowCopyBtn');
    if (copyBtn) copyBtn.addEventListener('click', copyNewApiKey);
    const portalOpen = $('apiKeyShowPortalBtn');
    if (portalOpen) portalOpen.addEventListener('click', () => { if (apiKeyLastPortalUrl) window.open(apiKeyLastPortalUrl, '_blank'); });
    const portalCopy = $('apiKeyShowPortalCopyBtn');
    if (portalCopy) portalCopy.addEventListener('click', async () => {
      if (!apiKeyLastPortalUrl) return;
      try { await copyText(apiKeyLastPortalUrl); toast(t('apiKeys.copySuccess'), 'success'); } catch (e) { toast(t('common.failed'), 'error'); }
    });
    // Quota panel: switching to a limited mode with no row ticked ticks the
    // usual one (credits once a price book exists, raw tokens otherwise).
    qsa('input[name="apiKeyForm_mode"]').forEach(radio => radio.addEventListener('change', () => {
      apiKeyQuotaTouched = true;
      if (apiKeyFormMode() !== 'unlimited' && !API_KEY_LIMIT_KINDS.some(apiKeyLimitChecked)) {
        const spec = apiKeyLimitSpec(apiKeyPricing.state === 'ready' ? 'credits' : 'tokens');
        if (spec && $(spec.check)) $(spec.check).checked = true;
      }
      setApiKeyLimitError('', '');
      syncApiKeyQuotaUI();
    }));
    const periodSel = $('apiKeyForm_resetPolicy');
    if (periodSel) periodSel.addEventListener('change', syncApiKeyQuotaUI);
    const limitRows = $('apiKeyForm_limitsGroup');
    if (limitRows) {
      limitRows.addEventListener('change', e => {
        const box = e.target.closest('input[data-limit-check]');
        if (!box) return;
        apiKeyQuotaTouched = true;
        setApiKeyLimitError('', '');
        const spec = apiKeyLimitSpec(box.dataset.limitCheck);
        if (box.checked && spec && $(spec.input) && !$(spec.input).value) $(spec.input).focus();
        syncApiKeyQuotaUI();
      });
      // Typing an amount into a row ticks it.
      limitRows.addEventListener('input', e => {
        const input = e.target.closest('input[data-limit-input]');
        if (!input) return;
        apiKeyQuotaTouched = true;
        const spec = apiKeyLimitSpec(input.dataset.limitInput);
        if (spec && Number(input.value) > 0 && $(spec.check)) $(spec.check).checked = true;
        setApiKeyLimitError('', '');
        syncApiKeyQuotaUI();
      });
      limitRows.addEventListener('click', e => {
        const btn = e.target.closest('[data-preset][data-limit-kind]');
        const spec = btn && apiKeyLimitSpec(btn.dataset.limitKind);
        if (!spec || !$(spec.input)) return;
        apiKeyQuotaTouched = true;
        $(spec.input).value = btn.dataset.preset;
        setApiKeyLimitError('', '');
        syncApiKeyQuotaUI();
      });
    }
    const modelScope = $('apiKeyForm_modelScope');
    if (modelScope) modelScope.addEventListener('change', syncModelScopeUI);
    bindModelPicker(apiKeyModelPicker);
    ['apiKeysSearch', 'apiKeysFilterGroup', 'apiKeysFilterStatus', 'apiKeysFilterMode', 'apiKeysFilterQuota', 'apiKeysFilterUsage', 'apiKeysSort'].forEach(id => {
      const el = $(id);
      if (!el) return;
      const apply = () => {
        apiKeysQuery.q = $('apiKeysSearch') ? $('apiKeysSearch').value.trim() : '';
        apiKeysQuery.modelGroup = $('apiKeysFilterGroup') ? $('apiKeysFilterGroup').value : '';
        apiKeysQuery.status = $('apiKeysFilterStatus') ? $('apiKeysFilterStatus').value : '';
        apiKeysQuery.mode = $('apiKeysFilterMode') ? $('apiKeysFilterMode').value : '';
        apiKeysQuery.quota = $('apiKeysFilterQuota') ? $('apiKeysFilterQuota').value : '';
        apiKeysQuery.usage = $('apiKeysFilterUsage') ? $('apiKeysFilterUsage').value : '';
        apiKeysQuery.sort = $('apiKeysSort') ? $('apiKeysSort').value : 'created_desc';
        apiKeysQuery.offset = 0;
        loadApiKeys();
      };
      el.addEventListener(el.tagName === 'INPUT' ? 'input' : 'change', apply);
    });
    bindDialogBackdropClose('apiKeyModal', closeApiKeyModal);
    bindDialogBackdropClose('apiKeyShowModal', closeShowApiKeyModal);
    bindDialogBackdropClose('apiKeyBatchResultModal', closeBatchResultModal);
    const batchRows = $('apiKeyBatchResultRows');
    if (batchRows) batchRows.addEventListener('click', (e) => {
      const btn = e.target.closest('[data-batch-copy]');
      if (!btn) return;
      copyBatchSecret(parseInt(btn.getAttribute('data-batch-copy'), 10));
    });
    const batchCopyAll = $('apiKeyBatchCopyAllBtn');
    if (batchCopyAll) batchCopyAll.addEventListener('click', copyAllBatchSecrets);
    const batchCsv = $('apiKeyBatchCsvBtn');
    if (batchCsv) batchCsv.addEventListener('click', downloadBatchCsv);
    const batchClose = $('apiKeyBatchResultCloseBtn');
    if (batchClose) batchClose.addEventListener('click', closeBatchResultModal);
    const batchCloseX = $('apiKeyBatchResultClose');
    if (batchCloseX) batchCloseX.addEventListener('click', closeBatchResultModal);
    ensureApiKeyRowMenu();
    bindApiKeyGrantEvents();
    bindApiKeyHistoryEvents();
    bindModelGroupEvents();
  }

  function bindApiKeyGrantEvents() {
    const kinds = $('apiKeyGrant_kinds');
    if (kinds) kinds.addEventListener('change', e => {
      const radio = e.target.closest('input[name="apiKeyGrant_kind"]');
      if (!radio || !apiKeyLimitSpec(radio.value)) return;
      // An amount means something else in another unit, so it is cleared.
      apiKeyGrant.kind = radio.value;
      $('apiKeyGrant_amount').value = '';
      setApiKeyGrantError('');
      syncApiKeyGrantKind();
    });
    const amount = $('apiKeyGrant_amount');
    if (amount) {
      amount.addEventListener('input', syncApiKeyGrantPreview);
      amount.addEventListener('keydown', e => {
        if (e.key === 'Enter') { e.preventDefault(); submitApiKeyGrant(); }
      });
    }
    const presets = $('apiKeyGrant_presets');
    if (presets) presets.addEventListener('click', e => {
      const btn = e.target.closest('[data-grant-preset]');
      if (!btn || !amount) return;
      amount.value = btn.dataset.grantPreset;
      syncApiKeyGrantPreview();
    });
    const save = $('apiKeyGrantSaveBtn');
    if (save) save.addEventListener('click', submitApiKeyGrant);
    const cancel = $('apiKeyGrantCancelBtn');
    if (cancel) cancel.addEventListener('click', closeApiKeyGrantModal);
    const close = $('apiKeyGrantClose');
    if (close) close.addEventListener('click', closeApiKeyGrantModal);
    bindDialogBackdropClose('apiKeyGrantModal', closeApiKeyGrantModal);
  }

  function bindApiKeyHistoryEvents() {
    const more = $('apiKeyHistory_more');
    if (more) more.addEventListener('click', () => loadApiKeyHistory(true));
    // A failed first page retries from the top; a failed "Load more" retries that.
    const retry = $('apiKeyHistory_retry');
    if (retry) retry.addEventListener('click', () => loadApiKeyHistory(apiKeyHistory.events.length > 0));
    const closeBtn = $('apiKeyHistoryCloseBtn');
    if (closeBtn) closeBtn.addEventListener('click', closeApiKeyHistory);
    const closeX = $('apiKeyHistoryClose');
    if (closeX) closeX.addEventListener('click', closeApiKeyHistory);
    bindDialogBackdropClose('apiKeyHistoryModal', closeApiKeyHistory);
  }

  async function rotateApiKeyEntry(id, name) {
    const ok = await confirmAction(t('apiKeys.confirmRotate', name || t('apiKeys.unnamed')), {
      title: t('apiKeys.actionRotate'), confirmText: t('apiKeys.actionRotate'), variant: 'danger'
    });
    if (!ok) return;
    try {
      const res = await api('/api-keys/' + encodeURIComponent(id) + '/rotate', { method: 'POST' });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) throw new Error(d.error || t('common.failed'));
      toast(t('apiKeys.rotated'), 'success');
      await loadApiKeys();
      if (d.key) showNewApiKey(d.key, id);
    } catch (e) {
      toast((e && e.message) || t('common.failed'), 'error');
    }
  }

  async function sharePortalLink(id) {
    try {
      const res = await api('/api-keys/' + encodeURIComponent(id) + '/portal-token', { method: 'POST', body: '{}' });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || !d.url) throw new Error(d.error || t('common.failed'));
      await copyText(d.url);
      toast(t('apiKeys.portalCopied'), 'success');
    } catch (e) {
      toast((e && e.message) || t('common.failed'), 'error');
    }
  }

  // ==================== Pricing (credit price book) ====================
  //
  // The server owns the charging formula. This page edits the price book and
  // shows what the server computes for it: every edit is posted to
  // /admin/api/pricing/preview (debounced) and the returned read model fills the
  // price columns, so no token-times-weight arithmetic lives in the browser.
  // A save PUTs the whole book; the server stores it as a new version.
  const PRICING_ROUTE_ID = 'models/pricing';
  const PRICING_KINDS = ['input', 'output', 'cacheRead', 'cacheWrite5m', 'cacheWrite1h'];
  const PRICING_PREVIEW_DELAY_MS = 400;
  const PRICING_PV_KEYS = ['in', 'out', 'turn', 'credits'];
  const pricing = {
    loaded: false,
    loading: false,
    saving: false,
    saved: null,          // the book as last saved on the server
    savedKey: '',         // canonical JSON of `saved`, for the dirty check
    savedPreview: null,   // the server's read model of `saved`
    draft: null,          // the book being edited
    preview: null,        // the latest read model the server returned for the draft
    previewSeq: 0,        // bumped on every edit so a late answer cannot land
    previewTimer: 0,
    previewPending: false,
    previewError: '',
    forceDirty: false,    // a version loaded into the editor counts as a change
    fieldErrors: [],      // [{field, message}] from the last 400
    versions: [],
    routeModels: [],
    changesOpen: {},      // version -> true while its change list is shown
    changesAgainst: {},   // version -> the version it is compared with; '' = the one before it
    changes: {}           // 'version:against' -> {state, data, error} from the changes endpoint
  };
  let pricingLeavePending = false;

  function pricingClone(b) {
    return JSON.parse(JSON.stringify(b || {}));
  }
  function pricingNumber(v) {
    if (v === '' || v == null) return null;
    const n = Number(v);
    return Number.isFinite(n) ? n : null;
  }
  function pricingInt(v) {
    const n = pricingNumber(v);
    return n == null ? null : Math.trunc(n);
  }
  function pricingPerKind(src, toNum) {
    const out = {};
    PRICING_KINDS.forEach(k => { out[k] = toNum(src ? src[k] : null); });
    return out;
  }
  function pricingText(v) {
    return String(v == null ? '' : v).trim();
  }
  function pricingSplitAliases(s) {
    return String(s || '').split(',').map(a => a.trim()).filter(Boolean);
  }
  // pricingCanonical is the book exactly as it is sent to the server, and its
  // JSON is what the dirty check compares. Version and updatedAt are left out:
  // the store assigns both on save.
  function pricingCanonical(b) {
    b = b || {};
    return {
      published: !!b.published,
      currency: pricingText(b.currency).toUpperCase(),
      unitName: pricingText(b.unitName),
      unitPrice: pricingNumber(b.unitPrice),
      defaults: pricingPerKind(b.defaults, pricingNumber),
      typicalTurn: pricingPerKind(b.typicalTurn, pricingInt),
      models: (Array.isArray(b.models) ? b.models : []).map(m => ({
        model: pricingText(m.model),
        aliases: (Array.isArray(m.aliases) ? m.aliases : []).map(pricingText).filter(Boolean),
        displayName: pricingText(m.displayName),
        family: pricingText(m.family),
        multiplier: pricingNumber(m.multiplier),
        weights: m.weights ? pricingPerKind(m.weights, pricingNumber) : null,
        visible: !!m.visible,
        badge: pricingText(m.badge),
        description: pricingText(m.description)
      })),
      packages: (Array.isArray(b.packages) ? b.packages : []).map(p => ({
        name: pricingText(p.name),
        credits: pricingInt(p.credits),
        price: pricingNumber(p.price),
        highlight: !!p.highlight,
        note: pricingText(p.note)
      }))
    };
  }
  function pricingKey(b) {
    return b ? JSON.stringify(pricingCanonical(b)) : '';
  }
  function pricingIsDirty() {
    return !!pricing.draft && (pricing.forceDirty || pricingKey(pricing.draft) !== pricing.savedKey);
  }

  function formatPricingTime(iso) {
    if (!iso) return '—';
    const d = new Date(iso);
    // Go's zero time marshals as year 1; that is "never", not a date.
    if (isNaN(d.getTime()) || d.getFullYear() < 2000) return '—';
    return d.toLocaleString(appLocale(), { dateStyle: 'short', timeStyle: 'short' });
  }
  // The symbol buyers know (₫, $) for a 3-letter code; the code itself while it
  // is half typed or not a currency Intl knows.
  function pricingCurrencySymbol(code) {
    code = pricingText(code).toUpperCase();
    if (code.length !== 3) return code;
    try {
      const part = new Intl.NumberFormat(appLocale(), { style: 'currency', currency: code, currencyDisplay: 'narrowSymbol' })
        .formatToParts(0).find(x => x.type === 'currency');
      return part ? part.value : code;
    } catch (e) {
      return code;
    }
  }
  function pricingSymbol() {
    const p = pricing.preview;
    return pricingCurrencySymbol((p && p.currency) || (pricing.draft && pricing.draft.currency) || '');
  }
  // pricingMoney writes an amount of money: whole units from 1,000 up, two
  // decimals below that (a request can cost a fraction of a đồng's thousand),
  // and the compact form from a million up like every other count here.
  function pricingMoney(n) {
    n = Number(n);
    if (!Number.isFinite(n)) return '—';
    if (Math.abs(n) >= 1e6) return formatNum(n);
    return n.toLocaleString(appLocale(), { maximumFractionDigits: Math.abs(n) >= 1000 ? 0 : 2 });
  }
  function pricingExact(n) {
    n = Number(n);
    return Number.isFinite(n) ? n.toLocaleString(appLocale(), { maximumFractionDigits: 4 }) : '';
  }
  function pricingPvLabel(k, sym) {
    if (k === 'in') return t('pricing.col.inPrice', sym);
    if (k === 'out') return t('pricing.col.outPrice', sym);
    if (k === 'turn') return t('pricing.col.turnPrice', sym);
    return t('pricing.col.turnCredits');
  }

  function showPricingPane(which, message) {
    const loading = $('pricingLoading');
    const err = $('pricingLoadError');
    const editor = $('pricingEditor');
    if (loading) loading.classList.toggle('hidden', which !== 'loading');
    if (err) err.classList.toggle('hidden', which !== 'error');
    if (editor) editor.classList.toggle('hidden', which !== 'editor');
    if (which === 'error' && $('pricingLoadErrorText')) $('pricingLoadErrorText').textContent = message || '';
  }

  // applyPricingSaved makes `book` the saved state and resets the editor to it.
  function applyPricingSaved(book, preview) {
    pricing.saved = pricingClone(book);
    pricing.savedKey = pricingKey(pricing.saved);
    pricing.savedPreview = preview || null;
    resetPricingDraft();
  }
  function resetPricingDraft() {
    clearTimeout(pricing.previewTimer);
    pricing.previewSeq++;
    pricing.draft = pricingClone(pricing.saved);
    pricing.preview = pricing.savedPreview;
    pricing.previewPending = false;
    pricing.previewError = '';
    pricing.forceDirty = false;
    pricing.fieldErrors = [];
  }

  async function fetchPricing() {
    const res = await api('/pricing');
    // An older backend has no pricing API at all.
    if (res.status === 404) throw new Error(t('pricing.notAvailable'));
    const d = await res.json().catch(() => null);
    if (!res.ok) throw new Error((d && d.error) || ('HTTP ' + res.status));
    if (!d || !d.book) throw new Error(t('pricing.badResponse'));
    return d;
  }

  async function loadPricing() {
    if (pricing.loading) return;
    // Coming back to the page must not throw away edits still on screen.
    if (pricing.loaded && pricingIsDirty()) { renderPricing(); return; }
    pricing.loading = true;
    if (!pricing.loaded) showPricingPane('loading');
    try {
      const d = await fetchPricing();
      applyPricingSaved(d.book, d.preview);
      pricing.versions = Array.isArray(d.versions) ? d.versions : [];
      pricing.routeModels = Array.isArray(d.routeModels) ? d.routeModels : [];
      pricing.loaded = true;
      rememberApiKeyPricing(d.preview, d.book);
      showPricingPane('editor');
      renderPricing();
    } catch (e) {
      const msg = (e && e.message) || t('common.unknownError');
      if (pricing.loaded) toast(t('pricing.loadFailed', msg), 'error');
      else showPricingPane('error', t('pricing.loadFailed', msg));
    } finally {
      pricing.loading = false;
    }
  }

  // After a save only the version list and the route names can be new; the book
  // and its preview came back in the PUT response already.
  async function refreshPricingVersions() {
    try {
      const d = await fetchPricing();
      pricing.versions = Array.isArray(d.versions) ? d.versions : pricing.versions;
      pricing.routeModels = Array.isArray(d.routeModels) ? d.routeModels : pricing.routeModels;
      renderPricingVersions();
      renderPricingDatalist();
      renderPricingUnpriced();
    } catch (e) {
      toast(t('pricing.loadFailed', (e && e.message) || t('common.unknownError')), 'error');
    }
  }

  function renderPricing() {
    if (!pricing.loaded || !pricing.draft) return;
    renderPricingGeneral();
    renderPricingModels();
    renderPricingPackages();
    renderPricingVersions();
    renderPricingDatalist();
    renderPricingUnpriced();
    renderPricingHead();
    applyPricingFieldErrors(false);
  }

  function renderPricingHead() {
    if (!pricing.draft) return;
    const saved = pricing.saved || {};
    const pill = $('pricingStatusPill');
    if (pill) {
      pill.className = 'ak-status ' + (saved.published ? 'ak-status-active' : 'ak-status-disabled');
      pill.textContent = t(saved.published ? 'pricing.statusPublished' : 'pricing.statusDraft');
    }
    const dirty = pricingIsDirty();
    const dirtyPill = $('pricingDirtyPill');
    if (dirtyPill) dirtyPill.classList.toggle('hidden', !dirty);
    const meta = $('pricingMeta');
    if (meta) meta.textContent = t('pricing.meta', saved.version || 0, formatPricingTime(saved.updatedAt));
    const pub = $('pricingPublished');
    if (pub) pub.checked = !!pricing.draft.published;
    const save = $('pricingSaveBtn');
    if (save) save.disabled = !dirty || pricing.saving;
    const discard = $('pricingDiscardBtn');
    if (discard) discard.disabled = !dirty || pricing.saving;
    renderPricingPreviewState();
  }

  function renderPricingPreviewState() {
    const el = $('pricingPreviewState');
    if (!el) return;
    let text = t('pricing.previewIdle');
    if (pricing.previewPending) text = t('pricing.previewing');
    else if (pricing.previewError) text = t('pricing.previewFailed', pricing.previewError);
    el.textContent = text;
    el.classList.toggle('danger-text', !pricing.previewPending && !!pricing.previewError);
  }

  function renderPricingGeneral() {
    const d = pricing.draft;
    qsa('#pricingEditor [data-pg]').forEach(el => {
      const path = el.dataset.pg;
      const dot = path.indexOf('.');
      const v = dot < 0 ? d[path] : (d[path.slice(0, dot)] || {})[path.slice(dot + 1)];
      el.value = v == null ? '' : String(v);
    });
  }

  function renderPricingDatalist() {
    const list = $('pricingRouteModels');
    if (!list) return;
    list.innerHTML = (pricing.routeModels || []).map(m => '<option value="' + escapeAttr(m) + '"></option>').join('');
  }

  // Route names that no model row or alias prices. Credit-limited keys are
  // refused on these, so the page says so and offers to add them.
  function pricingUnpricedRouteModels() {
    const priced = new Set();
    ((pricing.draft && pricing.draft.models) || []).forEach(m => {
      const name = pricingText(m.model);
      if (name) priced.add(name);
      (Array.isArray(m.aliases) ? m.aliases : []).forEach(a => { a = pricingText(a); if (a) priced.add(a); });
    });
    const out = [];
    (pricing.routeModels || []).forEach(r => {
      const name = pricingText(r);
      if (name && !priced.has(name) && !out.includes(name)) out.push(name);
    });
    return out;
  }
  function renderPricingUnpriced() {
    const list = pricingUnpricedRouteModels();
    const warn = $('pricingUnpricedWarn');
    if (warn) {
      const span = warn.querySelector('span');
      if (span) span.textContent = list.length ? t('pricing.unpricedWarn', list.join(', ')) : '';
      warn.classList.toggle('hidden', !list.length);
    }
    const label = $('pricingAddUnpricedLabel');
    if (label) label.textContent = t('pricing.addUnpriced', list.length);
    const btn = $('pricingAddUnpricedBtn');
    if (btn) btn.disabled = !list.length;
  }

  function pricingRowButtons(kind, i, n) {
    const btn = (act, icon, labelKey, disabled, extra) =>
      '<button type="button" class="btn btn-outline btn-sm btn-icon' + (extra || '') + '" data-' + kind + '-act="' + act + '" id="' + kind + '-' + i + '-' + act + '"' +
      (disabled ? ' disabled' : '') + ' aria-label="' + escapeAttr(t(labelKey)) + '" title="' + escapeAttr(t(labelKey)) + '">' +
      '<i class="fa-solid ' + icon + '" aria-hidden="true"></i></button>';
    return {
      order: '<span class="pr-row-num">#' + (i + 1) + '</span>' +
        btn('up', 'fa-arrow-up', 'pricing.moveUp', i === 0) +
        btn('down', 'fa-arrow-down', 'pricing.moveDown', i === n - 1),
      remove: btn('remove', 'fa-trash-can', 'pricing.remove', false, ' pr-remove')
    };
  }

  function pricingModelRowHtml(m, i, n) {
    const f = 'models[' + i + ']';
    const pid = 'pm-' + i + '-';
    const label = (key, textKey, lineOne) =>
      '<label class="pr-label' + (lineOne ? ' pr-label-l1' : '') + '" for="' + pid + key + '">' + escapeHtml(t(textKey)) + '</label>';
    const input = (key, type, value, attrs) =>
      '<input type="' + type + '" id="' + pid + key + '" data-pm="' + key + '" data-field="' + f + '.' + key + '" value="' +
      escapeAttr(value == null ? '' : value) + '"' + (attrs || '') + ' />';
    const btns = pricingRowButtons('pm', i, n);
    const own = !!m.weights;
    let h = '<div class="pr-row" data-pm-row="' + i + '">';
    h += '<div class="pr-c pr-c-ord">' + btns.order + '</div>';
    h += '<div class="pr-c pr-c-model">' + label('model', 'pricing.col.model', true) +
      input('model', 'text', m.model, ' list="pricingRouteModels" maxlength="160" autocomplete="off" spellcheck="false" placeholder="' + escapeAttr(t('pricing.modelPlaceholder')) + '"') + '</div>';
    h += '<div class="pr-c pr-c-disp">' + label('displayName', 'pricing.col.displayName', true) +
      input('displayName', 'text', m.displayName, ' maxlength="80" autocomplete="off"') + '</div>';
    h += '<div class="pr-c pr-c-fam">' + label('family', 'pricing.col.family', true) +
      input('family', 'text', m.family, ' maxlength="80" autocomplete="off"') + '</div>';
    h += '<div class="pr-c pr-c-mult">' + label('multiplier', 'pricing.col.multiplier', true) +
      input('multiplier', 'number', m.multiplier, ' min="0" step="any" inputmode="decimal"') + '</div>';
    h += '<div class="pr-c pr-c-vis">' + label('visible', 'pricing.col.visible', true) +
      '<input type="checkbox" id="' + pid + 'visible" data-pm="visible" data-field="' + f + '.visible"' + (m.visible ? ' checked' : '') + ' /></div>';
    h += '<div class="pr-pv">' + PRICING_PV_KEYS.map(k =>
      '<div class="pr-c pr-c-pv pr-c-p' + k + '"><span class="pr-label pr-label-l1" data-pv-label="' + k + '"></span>' +
      '<span class="pr-pv-val" data-pv="' + k + '">—</span></div>').join('') + '</div>';
    h += '<div class="pr-c pr-c-del">' + btns.remove + '</div>';
    h += '<div class="pr-c pr-c-alias">' + label('aliases', 'pricing.col.aliases') +
      input('aliases', 'text', (Array.isArray(m.aliases) ? m.aliases : []).join(', '), ' autocomplete="off" spellcheck="false" placeholder="' + escapeAttr(t('pricing.aliasesPlaceholder')) + '"') + '</div>';
    h += '<div class="pr-c pr-c-badge">' + label('badge', 'pricing.col.badge') +
      input('badge', 'text', m.badge, ' maxlength="40" autocomplete="off"') + '</div>';
    h += '<div class="pr-c pr-c-desc">' + label('description', 'pricing.col.description') +
      input('description', 'text', m.description, ' maxlength="240" autocomplete="off"') + '</div>';
    h += '<div class="pr-c pr-c-own"><label class="pr-own" title="' + escapeAttr(t('pricing.ownWeightsHint')) + '">' +
      '<span class="switch"><input type="checkbox" id="' + pid + 'ownWeights" data-pm="ownWeights"' + (own ? ' checked' : '') + ' /><span class="slider"></span></span>' +
      '<span>' + escapeHtml(t('pricing.ownWeights')) + '</span></label></div>';
    if (own) {
      h += '<div class="pr-c pr-c-wts" data-field="' + f + '.weights"><div class="pr-wts">' + PRICING_KINDS.map(k =>
        '<div class="pr-wt"><label class="pr-label" for="' + pid + 'w-' + k + '">' + escapeHtml(t('pricing.kind.' + k)) + '</label>' +
        '<input type="number" id="' + pid + 'w-' + k + '" data-pm="w.' + k + '" data-field="' + f + '.weights.' + k + '" value="' +
        escapeAttr(m.weights[k] == null ? '' : m.weights[k]) + '" min="0" step="any" inputmode="decimal" /></div>').join('') +
        '</div></div>';
    }
    return h + '</div>';
  }

  function renderPricingModels() {
    const box = $('pricingModels');
    if (!box || !pricing.draft) return;
    const models = Array.isArray(pricing.draft.models) ? pricing.draft.models : (pricing.draft.models = []);
    let html = '<div class="pr-thead" aria-hidden="true"><span></span>' +
      ['pricing.col.model', 'pricing.col.displayName', 'pricing.col.family', 'pricing.col.multiplier'].map(k => '<span>' + escapeHtml(t(k)) + '</span>').join('') +
      '<span class="pr-center">' + escapeHtml(t('pricing.col.visible')) + '</span>' +
      PRICING_PV_KEYS.map(k => '<span class="pr-num" data-pv-label="' + k + '"></span>').join('') + '<span></span></div>';
    html += models.length
      ? models.map((m, i) => pricingModelRowHtml(m, i, models.length)).join('')
      : '<div class="empty-state">' + escapeHtml(t('pricing.noModels')) + '</div>';
    box.innerHTML = html;
    renderPricingPreviewCells();
  }

  function pricingPackageRowHtml(p, i, n, sym) {
    const f = 'packages[' + i + ']';
    const pid = 'pp-' + i + '-';
    const label = (key, text) => '<label class="pr-label pr-label-l1" for="' + pid + key + '">' + escapeHtml(text) + '</label>';
    const input = (key, type, value, attrs) =>
      '<input type="' + type + '" id="' + pid + key + '" data-pp="' + key + '" data-field="' + f + '.' + key + '" value="' +
      escapeAttr(value == null ? '' : value) + '"' + (attrs || '') + ' />';
    const btns = pricingRowButtons('pp', i, n);
    let h = '<div class="pr-row" data-pp-row="' + i + '">';
    h += '<div class="pr-c pr-c-ord">' + btns.order + '</div>';
    h += '<div class="pr-c pr-c-name">' + label('name', t('pricing.pkg.name')) + input('name', 'text', p.name, ' maxlength="40" autocomplete="off"') + '</div>';
    h += '<div class="pr-c pr-c-credits">' + label('credits', t('pricing.pkg.credits')) + input('credits', 'number', p.credits, ' min="1" step="1" inputmode="numeric"') + '</div>';
    h += '<div class="pr-c pr-c-price">' + label('price', t('pricing.pkg.price', sym)) + input('price', 'number', p.price, ' min="0" step="any" inputmode="decimal"') + '</div>';
    h += '<div class="pr-c pr-c-hl">' + label('highlight', t('pricing.pkg.highlight')) +
      '<input type="checkbox" id="' + pid + 'highlight" data-pp="highlight" data-field="' + f + '.highlight"' + (p.highlight ? ' checked' : '') + ' /></div>';
    h += '<div class="pr-c pr-c-note">' + label('note', t('pricing.pkg.note')) + input('note', 'text', p.note, ' maxlength="80" autocomplete="off"') + '</div>';
    h += '<div class="pr-pv">' +
      '<div class="pr-c pr-c-pv pr-c-punit"><span class="pr-label pr-label-l1" data-pk-label="unit"></span><span class="pr-pv-val" data-pk="unit">—</span></div>' +
      '<div class="pr-c pr-c-pv pr-c-pdisc"><span class="pr-label pr-label-l1">' + escapeHtml(t('pricing.pkg.discount')) + '</span><span class="pr-pv-val" data-pk="disc">—</span></div>' +
      '</div>';
    h += '<div class="pr-c pr-c-del">' + btns.remove + '</div>';
    return h + '</div>';
  }

  function renderPricingPackages() {
    const box = $('pricingPackages');
    if (!box || !pricing.draft) return;
    const pkgs = Array.isArray(pricing.draft.packages) ? pricing.draft.packages : (pricing.draft.packages = []);
    const sym = pricingSymbol();
    let html = '<div class="pr-thead" aria-hidden="true"><span></span>' +
      '<span>' + escapeHtml(t('pricing.pkg.name')) + '</span>' +
      '<span>' + escapeHtml(t('pricing.pkg.credits')) + '</span>' +
      '<span data-pk-head="price">' + escapeHtml(t('pricing.pkg.price', sym)) + '</span>' +
      '<span class="pr-center">' + escapeHtml(t('pricing.pkg.highlight')) + '</span>' +
      '<span>' + escapeHtml(t('pricing.pkg.note')) + '</span>' +
      '<span class="pr-num" data-pk-label="unit"></span>' +
      '<span class="pr-num">' + escapeHtml(t('pricing.pkg.discount')) + '</span><span></span></div>';
    html += pkgs.length
      ? pkgs.map((p, i) => pricingPackageRowHtml(p, i, pkgs.length, sym)).join('')
      : '<div class="empty-state">' + escapeHtml(t('pricing.noPackages')) + '</div>';
    box.innerHTML = html;
    renderPricingPreviewCells();
  }

  // The preview answers for the book that was sent, row for row. A row is only
  // trusted when the counts agree and the names match, so a late answer can
  // never paint one model's price onto another.
  function pricingPreviewModel(i) {
    const p = pricing.preview;
    const models = pricing.draft && pricing.draft.models;
    if (!p || !Array.isArray(p.models) || !models || p.models.length !== models.length) return null;
    const row = p.models[i];
    return row && row.model === pricingText(models[i] && models[i].model) ? row : null;
  }
  function pricingPreviewPackage(i) {
    const p = pricing.preview;
    const pkgs = pricing.draft && pricing.draft.packages;
    if (!p || !Array.isArray(p.packages) || !pkgs || p.packages.length !== pkgs.length) return null;
    const row = p.packages[i];
    return row && row.name === pricingText(pkgs[i] && pkgs[i].name) ? row : null;
  }
  function setPricingCell(el, text, title) {
    if (!el) return;
    el.textContent = text;
    if (title) el.title = title;
    else el.removeAttribute('title');
  }

  function renderPricingPreviewCells() {
    const editor = $('pricingEditor');
    if (!editor || !pricing.draft) return;
    const sym = pricingSymbol();
    const cur = (pricing.preview && pricing.preview.currency) || pricingText(pricing.draft.currency).toUpperCase();
    const stale = pricing.previewPending || pricing.fieldErrors.length > 0;
    qsa('[data-pv-label]', editor).forEach(el => { el.textContent = pricingPvLabel(el.dataset.pvLabel, sym); });
    qsa('[data-pk-label="unit"]', editor).forEach(el => { el.textContent = t('pricing.pkg.unitPrice', sym); });
    qsa('[data-pk-head="price"]', editor).forEach(el => { el.textContent = t('pricing.pkg.price', sym); });
    qsa('#pricingModels [data-pm-row]', editor).forEach(rowEl => {
      const row = pricingPreviewModel(Number(rowEl.dataset.pmRow));
      const ppm = (row && row.pricePerMillion) || {};
      const money = (v) => row ? [pricingMoney(v), pricingExact(v) + ' ' + cur] : ['—', ''];
      const cells = {
        in: money(ppm.input),
        out: money(ppm.output),
        turn: money(row && row.turnPrice),
        credits: row ? [formatNum(row.turnCredits || 0), formatInt(row.turnCredits || 0)] : ['—', '']
      };
      PRICING_PV_KEYS.forEach(k => setPricingCell(rowEl.querySelector('[data-pv="' + k + '"]'), cells[k][0], cells[k][1]));
      rowEl.classList.toggle('pr-row-stale', stale || !row);
    });
    qsa('#pricingPackages [data-pp-row]', editor).forEach(rowEl => {
      const row = pricingPreviewPackage(Number(rowEl.dataset.ppRow));
      setPricingCell(rowEl.querySelector('[data-pk="unit"]'), row ? pricingMoney(row.unitPrice) : '—', row ? pricingExact(row.unitPrice) + ' ' + cur : '');
      const disc = row && row.discount > 0
        ? '−' + Number(row.discount).toLocaleString(appLocale(), { style: 'percent', maximumFractionDigits: 1 })
        : '—';
      setPricingCell(rowEl.querySelector('[data-pk="disc"]'), disc, '');
      rowEl.classList.toggle('pr-row-stale', stale || !row);
    });
  }

  function renderPricingVersions() {
    const box = $('pricingVersions');
    if (!box) return;
    const list = (pricing.versions || []).slice().sort((a, b) => (b.version || 0) - (a.version || 0));
    if (!list.length) {
      box.innerHTML = '<div class="empty-state">' + escapeHtml(t('pricing.noVersions')) + '</div>';
      return;
    }
    const current = pricing.saved ? pricing.saved.version : 0;
    box.innerHTML = list.map(v => {
      const meta = [formatPricingTime(v.createdAt), v.author ? t('pricing.versionBy', v.author) : '', t('pricing.versionModels', v.models || 0)]
        .filter(Boolean).join(' · ');
      const num = Number(v.version) || 0;
      const open = !!pricing.changesOpen[num];
      const panelId = 'pricingChanges-' + num;
      return '<div class="pr-version">' +
        '<div class="pr-version-main">' +
          '<div class="pr-version-title"><span>' + escapeHtml(t('pricing.versionLabel', v.version)) + '</span>' +
            (v.version === current ? '<span class="ak-status ak-status-active">' + escapeHtml(t('pricing.versionCurrent')) + '</span>' : '') +
            '<span class="ak-status ak-status-disabled">' + escapeHtml(t(v.published ? 'pricing.versionPublished' : 'pricing.versionDraft')) + '</span>' +
          '</div>' +
          '<div class="pr-version-meta">' + escapeHtml(meta) + '</div>' +
          (v.note ? '<div class="pr-version-note">' + escapeHtml(v.note) + '</div>' : '') +
        '</div>' +
        '<div class="pr-version-actions">' +
          '<button type="button" class="btn btn-outline btn-sm pr-chg-toggle" data-pricing-changes="' + num + '"' +
            ' aria-expanded="' + (open ? 'true' : 'false') + '" aria-controls="' + panelId + '">' +
            '<i class="fa-solid fa-chevron-down" aria-hidden="true"></i><span>' + escapeHtml(t('pricing.changes.view')) + '</span></button>' +
          '<button type="button" class="btn btn-outline btn-sm" data-pricing-version="' + escapeAttr(v.version) + '">' +
            '<i class="fa-solid fa-clock-rotate-left" aria-hidden="true"></i><span>' + escapeHtml(t('pricing.loadVersion')) + '</span></button>' +
        '</div>' +
        '<div class="pr-chg" id="' + panelId + '"' + (open ? '' : ' hidden') + '>' + (open ? pricingChangesPanelHtml(num) : '') + '</div>' +
      '</div>';
    }).join('');
  }

  // ----- What a saved version changed -----
  //
  // A version row opens the server's change list for it: every field that
  // differs from the version before it (or from one the admin picks), and what a
  // typical request costs per model on each side. Saved versions never change,
  // so each answer is kept per version and comparison for the session.
  const PRICING_CHANGE_SCOPES = [
    ['book', 'pricing.general'],
    ['model', 'pricing.models'],
    ['package', 'pricing.packages']
  ];
  const PRICING_CHANGE_FIELDS = {
    published: 'pricing.changes.field.published',
    currency: 'pricing.currency',
    unitName: 'pricing.unitName',
    unitPrice: 'pricing.unitPrice',
    displayName: 'pricing.col.displayName',
    family: 'pricing.col.family',
    multiplier: 'pricing.col.multiplier',
    aliases: 'pricing.col.aliases',
    visible: 'pricing.changes.field.visible',
    badge: 'pricing.col.badge',
    description: 'pricing.col.description',
    credits: 'pricing.pkg.credits',
    price: 'pricing.changes.field.price',
    highlight: 'pricing.pkg.highlight',
    note: 'pricing.pkg.note'
  };
  // Per-kind fields ("weights.cacheRead") read as their group, then the kind.
  const PRICING_CHANGE_GROUPS = {
    defaults: 'pricing.defaults',
    typicalTurn: 'pricing.changes.field.typicalTurn',
    weights: 'pricing.changes.field.weights'
  };

  function pricingChangesKey(v, against) {
    return v + ':' + (against || '');
  }
  // The newest listed version below this one (0 when none is listed). The list
  // holds only the newest versions, so the oldest row has no listed
  // predecessor even when the server has one.
  function pricingListedPrevVersion(v) {
    let prev = 0;
    (pricing.versions || []).forEach(x => {
      const n = Number(x && x.version) || 0;
      if (n < v && n > prev) prev = n;
    });
    return prev;
  }
  // The base of the server's default comparison, from its answer: undefined
  // until that answer is here, null for the first version, else the base meta.
  function pricingDefaultBase(v) {
    const e = pricing.changes[pricingChangesKey(v, '')];
    if (!e || e.state !== 'ok') return undefined;
    const b = e.data.base;
    return b && typeof b === 'object' ? b : null;
  }
  function pricingDefaultAgainstLabel(v) {
    const base = pricingDefaultBase(v);
    if (base === undefined) return t('pricing.changes.againstPrevAny');
    return base ? t('pricing.changes.againstPrev', base.version) : t('pricing.changes.againstNone');
  }

  function pricingChangesPanelHtml(v) {
    const against = String(pricing.changesAgainst[v] || '');
    // The default option ("no against") is the server's own choice and is
    // labelled from its answer. The version it stands for is not offered a
    // second time: the server's base once known, else the listed predecessor,
    // which is the same version whenever one is listed.
    const known = pricingDefaultBase(v);
    const skip = known === undefined ? pricingListedPrevVersion(v) : (known ? Number(known.version) || 0 : 0);
    const others = (pricing.versions || []).map(x => Number(x && x.version) || 0)
      .filter(n => n > 0 && n !== v && n !== skip).sort((a, b) => b - a);
    let bar = '';
    if (others.length) {
      let opts = '<option value=""' + (against === '' ? ' selected' : '') + '>' + escapeHtml(pricingDefaultAgainstLabel(v)) + '</option>';
      opts += others.map(n => '<option value="' + n + '"' + (String(n) === against ? ' selected' : '') + '>' +
        escapeHtml(t('pricing.versionLabel', n)) + '</option>').join('');
      const id = 'pricingAgainst-' + v;
      bar = '<div class="pr-chg-bar"><label for="' + id + '">' + escapeHtml(t('pricing.changes.against')) + '</label>' +
        '<select id="' + id + '" data-pricing-against="' + v + '">' + opts + '</select></div>';
    }
    const entry = pricing.changes[pricingChangesKey(v, against)];
    const busy = !entry || entry.state === 'loading';
    return bar + '<div class="pr-chg-body" data-pricing-changes-body="' + v + '" tabindex="-1" aria-busy="' + busy + '">' +
      pricingChangesBodyHtml(v) + '</div>';
  }

  function pricingChangesBodyHtml(v) {
    const entry = pricing.changes[pricingChangesKey(v, pricing.changesAgainst[v])];
    const warn = text => '<p class="pr-chg-state" role="alert"><i class="fa-solid fa-triangle-exclamation" aria-hidden="true"></i>' +
      '<span>' + escapeHtml(text) + '</span></p>';
    if (!entry || entry.state === 'loading') {
      return '<p class="pr-chg-state muted-text" role="status"><i class="fa-solid fa-spinner fa-spin" aria-hidden="true"></i>' +
        '<span>' + escapeHtml(t('pricing.changes.loading')) + '</span></p>';
    }
    if (entry.state === 'notFound') return warn(t('pricing.changes.notFound'));
    if (entry.state === 'unsupported') return warn(t('pricing.changes.notSupported'));
    if (entry.state === 'error') {
      return '<div class="pr-chg-error">' + warn(t('pricing.changes.loadFailed', entry.error)) +
        '<button type="button" class="btn btn-outline btn-sm" data-pricing-changes-retry="' + v + '">' +
        '<i class="fa-solid fa-rotate-right" aria-hidden="true"></i><span>' + escapeHtml(t('pricing.retry')) + '</span></button></div>';
    }
    return pricingChangesHtml(entry.data, v);
  }

  function pricingChangesHtml(d, v) {
    const base = d.base && typeof d.base === 'object' ? d.base : null;
    if (!base) return '<div class="empty-state pr-chg-empty">' + escapeHtml(t('pricing.changes.firstVersion')) + '</div>';
    const meta = [formatPricingTime(base.createdAt), base.author ? t('pricing.versionBy', base.author) : '']
      .filter(Boolean).join(' · ');
    let h = '<div class="pr-chg-head">' +
      '<span class="pr-chg-head-title">' + escapeHtml(t('pricing.changes.comparedWith', base.version)) + '</span>' +
      (meta ? '<span class="pr-chg-head-meta">' + escapeHtml(meta) + '</span>' : '') +
      (base.note ? '<span class="pr-chg-head-meta">' + escapeHtml(t('pricing.changes.baseNote', base.note)) + '</span>' : '') +
      '</div>';
    const changes = (Array.isArray(d.changes) ? d.changes : []).filter(c => c && typeof c === 'object');
    if (!changes.length) {
      return h + '<div class="empty-state pr-chg-empty">' + escapeHtml(t('pricing.changes.none', base.version)) + '</div>';
    }
    const turn = (Array.isArray(d.turnCost) ? d.turnCost : []).filter(r => r && typeof r === 'object');
    const names = {};
    turn.forEach(r => { if (r.model && r.displayName) names[r.model] = r.displayName; });
    const cur = pricingChangeCurrencies(changes, turn);
    h += pricingTurnCostHtml(turn, v, cur);
    h += '<h4 class="pr-chg-title">' + escapeHtml(t('pricing.changes.details')) + '</h4>';
    h += pricingChangeTablesHtml(changes, names, cur);
    return h;
  }

  // The currency of each side, for money values in the change list: the book's
  // own currency change when there is one, else the currency the server priced
  // the turn costs in, else the saved book's.
  function pricingChangeCurrencies(changes, turn) {
    const fallback = (turn[0] && turn[0].currency) || (pricing.saved && pricing.saved.currency) || '';
    const c = changes.find(x => x.scope === 'book' && x.field === 'currency' && x.kind === 'changed');
    return { before: (c && c.before) || fallback, after: (c && c.after) || fallback, changed: !!c };
  }
  // A money amount as the page writes it. An amount too small for the page's
  // two decimals keeps two significant digits rather than reading as zero.
  function pricingMoneySmall(n) {
    n = Number(n);
    if (n !== 0 && Math.abs(n) < 0.005) return n.toLocaleString(appLocale(), { maximumSignificantDigits: 2 });
    return pricingMoney(n);
  }

  function pricingKindBadge(kind) {
    if (kind === 'added') return '<span class="ak-status ak-status-active">' + escapeHtml(t('pricing.changes.added')) + '</span>';
    if (kind === 'removed') return '<span class="ak-status ak-status-exhausted">' + escapeHtml(t('pricing.changes.removed')) + '</span>';
    return '';
  }
  // A model or package name, with the model id under its display name.
  function pricingChangeNameHtml(key, name, kind) {
    const shown = name && name !== key ? name : key;
    return '<span class="pr-chg-name"><span class="pr-chg-model">' + escapeHtml(shown) + '</span>' + pricingKindBadge(kind) + '</span>' +
      (shown !== key ? '<span class="pr-chg-key">' + escapeHtml(key) + '</span>' : '');
  }

  // Each side is priced in its own book's currency. A server without
  // beforeCurrency/afterCurrency sends one `currency` (the newer side's); the
  // older side then takes the old currency from the book's currency change.
  function pricingTurnCostHtml(rows, v, cur) {
    if (!rows.length) return '';
    const titleId = 'pricingTurnTitle-' + v;
    const price = (amount, credits, currency) => {
      if (amount == null || !Number.isFinite(Number(amount))) return '<span class="muted-text">—</span>';
      const credit = credits == null ? '' : t('pricing.changes.creditsTip', formatInt(credits));
      return '<span>' + escapeHtml(pricingMoneySmall(amount) + ' ' + pricingCurrencySymbol(currency)) + '</span>' +
        (credit ? '<span class="pr-chg-credits">' + escapeHtml(credit) + '</span>' : '');
    };
    const body = rows.map(r => {
      const kind = r.beforePrice == null && r.afterPrice != null ? 'added' : (r.afterPrice == null && r.beforePrice != null ? 'removed' : '');
      // Null on a side that has no price; absent only from an older server.
      const has = k => Object.prototype.hasOwnProperty.call(r, k);
      const beforeCur = has('beforeCurrency') ? r.beforeCurrency : (cur.changed ? cur.before : r.currency);
      const afterCur = has('afterCurrency') ? r.afterCurrency : r.currency;
      // The server leaves the change empty across currencies; say why.
      const otherCurrency = r.beforePrice != null && r.afterPrice != null && r.deltaPct == null &&
        pricingText(beforeCur).toUpperCase() !== pricingText(afterCur).toUpperCase();
      return '<tr' + (Number(r.deltaPct) === 0 && r.deltaPct !== null ? ' class="pr-chg-same"' : '') + '>' +
        '<th scope="row">' + pricingChangeNameHtml(String(r.model || ''), r.displayName, kind) + '</th>' +
        '<td class="num">' + price(r.beforePrice, r.beforeCredits, beforeCur) + '</td>' +
        '<td class="num">' + price(r.afterPrice, r.afterCredits, afterCur) + '</td>' +
        '<td class="num">' + (otherCurrency
          ? '<span class="pr-delta pr-delta-same">' + escapeHtml(t('pricing.changes.otherCurrency')) + '</span>'
          : pricingDeltaHtml(r.deltaPct)) + '</td></tr>';
    }).join('');
    return '<h4 class="pr-chg-title" id="' + titleId + '">' + escapeHtml(t('pricing.changes.turnTitle')) + '</h4>' +
      '<p class="pr-group-hint">' + escapeHtml(t('pricing.changes.turnHint')) + '</p>' +
      '<div class="pr-chg-scroll"><table class="pr-chg-table pr-chg-turn" aria-labelledby="' + titleId + '"><thead><tr>' +
        '<th scope="col">' + escapeHtml(t('pricing.col.model')) + '</th>' +
        '<th scope="col" class="num">' + escapeHtml(t('pricing.changes.colBefore')) + '</th>' +
        '<th scope="col" class="num">' + escapeHtml(t('pricing.changes.colAfter')) + '</th>' +
        '<th scope="col" class="num">' + escapeHtml(t('pricing.changes.colDelta')) + '</th>' +
      '</tr></thead><tbody>' + body + '</tbody></table></div>';
  }

  // The direction is spelled out with an arrow, a sign and hidden text, so it
  // does not depend on the red/green alone.
  function pricingDeltaHtml(pct) {
    if (pct == null || !Number.isFinite(Number(pct))) return '<span class="muted-text">—</span>';
    pct = Number(pct);
    if (pct === 0) return '<span class="pr-delta pr-delta-same">' + escapeHtml(t('pricing.changes.same')) + '</span>';
    const up = pct > 0;
    const text = (pct / 100).toLocaleString(appLocale(), { style: 'percent', maximumFractionDigits: 2, signDisplay: 'always' });
    return '<span class="pr-delta ' + (up ? 'pr-delta-up' : 'pr-delta-down') + '">' +
      '<i class="fa-solid ' + (up ? 'fa-arrow-up' : 'fa-arrow-down') + '" aria-hidden="true"></i>' +
      '<span class="sr-only">' + escapeHtml(t(up ? 'pricing.changes.up' : 'pricing.changes.down')) + ' </span>' +
      escapeHtml(text) + '</span>';
  }

  function pricingChangeTablesHtml(changes, names, cur) {
    const head = '<thead><tr><th scope="col">' + escapeHtml(t('pricing.changes.colField')) + '</th>' +
      '<th scope="col">' + escapeHtml(t('pricing.changes.colBefore')) + '</th>' +
      '<th scope="col">' + escapeHtml(t('pricing.changes.colAfter')) + '</th></tr></thead>';
    const row = c => {
      const pair = pricingChangePairHtml(c.field, c.before, c.after, cur);
      return '<tr><th scope="row">' + escapeHtml(pricingChangeFieldLabel(c.field)) + '</th>' +
        '<td>' + pair[0] + '</td><td>' + pair[1] + '</td></tr>';
    };
    return PRICING_CHANGE_SCOPES.map(([scope, titleKey]) => {
      const rows = changes.filter(c => c.scope === scope);
      if (!rows.length) return '';
      // One group per model or package, in the order the server listed them.
      const order = [];
      const byKey = {};
      rows.forEach(c => {
        const k = String(c.key || '');
        if (!byKey[k]) { byKey[k] = []; order.push(k); }
        byKey[k].push(c);
      });
      const body = order.map(k => {
        const list = byKey[k];
        const fields = list.filter(c => c.kind === 'changed').map(row).join('');
        if (scope === 'book') return '<tbody>' + fields + '</tbody>';
        const whole = list.find(c => c.kind === 'added' || c.kind === 'removed');
        return '<tbody><tr class="pr-chg-group"><th scope="rowgroup" colspan="3">' +
          pricingChangeNameHtml(k, scope === 'model' ? names[k] : '', whole ? whole.kind : '') + '</th></tr>' + fields + '</tbody>';
      }).join('');
      return '<div class="pr-chg-scroll"><table class="pr-chg-table pr-chg-fields"><caption>' + escapeHtml(t(titleKey)) + '</caption>' +
        head + body + '</table></div>';
    }).join('');
  }

  function pricingChangeFieldLabel(path) {
    path = String(path || '');
    if (PRICING_CHANGE_FIELDS[path]) return t(PRICING_CHANGE_FIELDS[path]);
    const dot = path.indexOf('.');
    const group = dot > 0 ? PRICING_CHANGE_GROUPS[path.slice(0, dot)] : '';
    const kind = path.slice(dot + 1);
    if (group && PRICING_KINDS.includes(kind)) return t(group) + ' · ' + t('pricing.kind.' + kind);
    return path;
  }

  // Values read the way the editor shows them: yes/no, lists joined, money with
  // the currency (two decimals), token and credit counts in full, and
  // multipliers and weights with up to ten decimals. `digits` asks for more
  // decimals than that, for a pair that would otherwise read the same.
  function pricingChangeValueHtml(field, v, currency, digits) {
    const empty = '<span class="muted-text">' + escapeHtml(t('pricing.changes.empty')) + '</span>';
    if (v == null) return '<span class="muted-text">—</span>';
    if (typeof v === 'boolean') return escapeHtml(t(v ? 'pricing.changes.yes' : 'pricing.changes.no'));
    if (Array.isArray(v)) return v.length ? escapeHtml(v.map(x => String(x == null ? '' : x)).join(', ')) : empty;
    if (typeof v === 'number') {
      if (!Number.isFinite(v)) return escapeHtml(String(v));
      const num = d => v.toLocaleString(appLocale(), { maximumFractionDigits: Math.max(d, digits || 0) });
      if (field === 'unitPrice' || field === 'price') return escapeHtml(num(2) + ' ' + pricingCurrencySymbol(currency));
      if (field === 'credits' || String(field).startsWith('typicalTurn.')) return escapeHtml(digits ? num(0) : formatInt(v));
      return escapeHtml(num(10));
    }
    const s = String(v);
    return s ? escapeHtml(s) : empty;
  }
  // The before and after cells of a changed row. Two different numbers that
  // round to the same text get more decimals until they differ.
  function pricingChangePairHtml(field, before, after, cur) {
    let pair = [pricingChangeValueHtml(field, before, cur.before), pricingChangeValueHtml(field, after, cur.after)];
    if (typeof before === 'number' && typeof after === 'number' && before !== after) {
      for (let d = 3; d <= 20 && pair[0] === pair[1]; d++) {
        pair = [pricingChangeValueHtml(field, before, cur.before, d), pricingChangeValueHtml(field, after, cur.after, d)];
      }
    }
    return pair;
  }

  function renderPricingChangesBody(v) {
    if (!pricing.changesOpen[v]) return;
    const body = document.querySelector('#pricingVersions [data-pricing-changes-body="' + v + '"]');
    if (!body) return;
    const entry = pricing.changes[pricingChangesKey(v, pricing.changesAgainst[v])];
    body.setAttribute('aria-busy', String(!entry || entry.state === 'loading'));
    body.innerHTML = pricingChangesBodyHtml(v);
    const sel = $('pricingAgainst-' + v);
    const def = sel && sel.querySelector('option[value=""]');
    const label = pricingDefaultAgainstLabel(v);
    if (def && def.textContent !== label) {
      def.textContent = label;
      renderCustomSelectOptions(sel);
      syncCustomSelect(sel);
    }
  }

  function togglePricingChanges(v) {
    if (!(v > 0)) return;
    const open = !pricing.changesOpen[v];
    if (open) pricing.changesOpen[v] = true;
    else delete pricing.changesOpen[v];
    const btn = document.querySelector('#pricingVersions [data-pricing-changes="' + v + '"]');
    if (btn) btn.setAttribute('aria-expanded', open ? 'true' : 'false');
    const panel = $('pricingChanges-' + v);
    if (!panel) return;
    panel.hidden = !open;
    panel.innerHTML = open ? pricingChangesPanelHtml(v) : '';
    if (open) loadPricingChanges(v, false);
  }

  // Fetches the change list for the version and its current comparison, unless
  // that answer is already here. A failed answer is fetched again next time.
  async function loadPricingChanges(v, force) {
    const against = String(pricing.changesAgainst[v] || '');
    const key = pricingChangesKey(v, against);
    const have = pricing.changes[key];
    if (have && have.state === 'loading') return;
    if (have && have.state !== 'error' && !force) { renderPricingChangesBody(v); return; }
    pricing.changes[key] = { state: 'loading' };
    renderPricingChangesBody(v);
    let entry;
    try {
      const res = await api('/pricing/versions/' + encodeURIComponent(v) + '/changes' +
        (against ? '?against=' + encodeURIComponent(against) : ''));
      const d = await res.json().catch(() => null);
      if (res.status === 404 || res.status === 405) {
        // The store's own 404 names the code; any other 404 is a server that
        // predates the endpoint.
        entry = { state: d && d.code === 'version_not_found' ? 'notFound' : 'unsupported' };
      } else if (!res.ok) {
        throw new Error((d && d.error) || ('HTTP ' + res.status));
      } else if (!d || !d.version || typeof d.version !== 'object' || !Array.isArray(d.changes)) {
        throw new Error(t('pricing.badResponse'));
      } else {
        entry = { state: 'ok', data: d };
      }
    } catch (e) {
      entry = { state: 'error', error: (e && e.message) || t('common.unknownError') };
    }
    pricing.changes[key] = entry;
    renderPricingChangesBody(v);
  }

  // A 400 names fields like "models[3].multiplier". The closest element that
  // carries that path (or a parent of it, for "models[3].aliases[1]" or a whole
  // weight group) gets the red border and the server's message beside it.
  function pricingFieldTarget(field) {
    const root = $('pricingEditor');
    let f = String(field || '');
    while (root && f) {
      const el = root.querySelector('[data-field="' + cssEscape(f) + '"]');
      if (el) return el;
      const cut = f.search(/(\[\d+\]|\.[^.[\]]+)$/);
      if (cut <= 0) break;
      f = f.slice(0, cut);
    }
    return null;
  }
  // The server sends a stable code plus positional args for each field error;
  // translate it when the locale knows the code, else show the English message.
  function pricingFieldMessage(fe) {
    if (!fe) return '';
    if (fe.code) {
      const key = 'pricing.validation.' + fe.code;
      const text = t(key, ...(Array.isArray(fe.args) ? fe.args.map(a => typeof a === 'number' ? formatPricingArg(a) : String(a)) : []));
      if (text !== key) return text;
    }
    return fe.message || '';
  }
  function formatPricingArg(n) {
    try { return new Intl.NumberFormat(currentLang === 'vi' ? 'vi-VN' : currentLang === 'zh' ? 'zh-CN' : 'en-US').format(n); } catch (_) { return String(n); }
  }
  function applyPricingFieldErrors(focusFirst) {
    const root = $('pricingEditor');
    const box = $('pricingErrors');
    if (!root || !box) return;
    qsa('.pr-field-error', root).forEach(el => el.remove());
    qsa('.is-invalid', root).forEach(el => { el.classList.remove('is-invalid'); el.removeAttribute('aria-invalid'); });
    const errs = Array.isArray(pricing.fieldErrors) ? pricing.fieldErrors : [];
    if (!errs.length) {
      box.classList.add('hidden');
      box.innerHTML = '';
      return;
    }
    let first = null;
    const unplaced = [];
    errs.forEach(fe => {
      const el = pricingFieldTarget(fe && fe.field);
      if (!el) { unplaced.push(fe); return; }
      const msg = document.createElement('div');
      msg.className = 'pr-field-error';
      msg.textContent = pricingFieldMessage(fe);
      el.classList.add('is-invalid');
      if (el.matches('input, textarea, select')) {
        el.setAttribute('aria-invalid', 'true');
        (el.closest('.pr-wt, .pr-c, .form-group') || el.parentElement).appendChild(msg);
      } else {
        el.appendChild(msg);
      }
      if (!first) first = el;
    });
    box.innerHTML = '<div>' + escapeHtml(t('pricing.invalid', errs.length)) + '</div>' +
      (unplaced.length ? '<ul>' + unplaced.map(fe => '<li><code>' + escapeHtml((fe && fe.field) || '') + '</code> ' + escapeHtml(pricingFieldMessage(fe)) + '</li>').join('') + '</ul>' : '');
    box.classList.remove('hidden');
    if (focusFirst && first) {
      first.scrollIntoView({ block: 'center', behavior: 'auto' });
      if (first.matches('input, textarea, select')) first.focus({ preventScroll: true });
    }
  }

  function schedulePricingPreview() {
    clearTimeout(pricing.previewTimer);
    pricing.previewSeq++;
    pricing.previewPending = true;
    renderPricingPreviewCells();
    renderPricingPreviewState();
    pricing.previewTimer = setTimeout(runPricingPreview, PRICING_PREVIEW_DELAY_MS);
  }
  async function runPricingPreview() {
    if (!pricing.draft) return;
    const seq = ++pricing.previewSeq;
    let res = null;
    let d = null;
    let failure = '';
    try {
      res = await api('/pricing/preview', { method: 'POST', body: JSON.stringify({ book: pricingCanonical(pricing.draft) }) });
      d = await res.json().catch(() => null);
    } catch (e) {
      failure = (e && e.message) || t('common.unknownError');
    }
    if (seq !== pricing.previewSeq) return;
    pricing.previewPending = false;
    if (failure) {
      pricing.previewError = failure;
    } else if (res.ok && d && Array.isArray(d.models)) {
      pricing.preview = d;
      pricing.previewError = '';
      pricing.fieldErrors = [];
    } else if ((res.status === 400 || res.status === 413) && d && Array.isArray(d.fields) && d.fields.length) {
      pricing.previewError = '';
      pricing.fieldErrors = d.fields;
    } else {
      pricing.previewError = (d && d.error) || ('HTTP ' + res.status);
    }
    renderPricingPreviewCells();
    applyPricingFieldErrors(false);
    renderPricingPreviewState();
  }

  // Every edit lands here. `structural` re-renders the row lists (add, remove,
  // reorder, own weights on/off); field indices may have moved, so old field
  // errors are dropped until the next preview names them again.
  function pricingChanged(structural) {
    if (structural) {
      pricing.fieldErrors = [];
      renderPricingModels();
      renderPricingPackages();
      applyPricingFieldErrors(false);
    }
    renderPricingUnpriced();
    renderPricingHead();
    schedulePricingPreview();
  }

  function onPricingGeneralInput(e) {
    const el = e.target.closest('[data-pg]');
    if (!el || !pricing.draft) return;
    const d = pricing.draft;
    const path = el.dataset.pg;
    if (path === 'currency') d.currency = el.value.toUpperCase();
    else if (path === 'unitName') d.unitName = el.value;
    else if (path === 'unitPrice') d.unitPrice = pricingNumber(el.value);
    else {
      const dot = path.indexOf('.');
      const group = path.slice(0, dot);
      const kind = path.slice(dot + 1);
      d[group] = d[group] || {};
      d[group][kind] = group === 'typicalTurn' ? pricingInt(el.value) : pricingNumber(el.value);
    }
    pricingChanged(false);
  }

  function onPricingModelEdit(e) {
    const el = e.target.closest('[data-pm]');
    if (!el || !pricing.draft) return;
    // Checkboxes report on change, text on input; each event is handled once.
    if ((el.type === 'checkbox') !== (e.type === 'change')) return;
    const rowEl = el.closest('[data-pm-row]');
    const i = rowEl ? Number(rowEl.dataset.pmRow) : -1;
    const m = pricing.draft.models[i];
    if (!m) return;
    const key = el.dataset.pm;
    if (key === 'ownWeights') {
      m.weights = el.checked ? pricingPerKind(pricing.draft.defaults, pricingNumber) : null;
      pricingChanged(true);
      const again = $('pm-' + i + '-ownWeights');
      if (again) again.focus({ preventScroll: true });
      return;
    }
    if (key === 'visible') m.visible = el.checked;
    else if (key === 'aliases') m.aliases = pricingSplitAliases(el.value);
    else if (key === 'multiplier') m.multiplier = pricingNumber(el.value);
    else if (key.indexOf('w.') === 0) {
      m.weights = m.weights || pricingPerKind(null, pricingNumber);
      m.weights[key.slice(2)] = pricingNumber(el.value);
    } else m[key] = el.value;
    pricingChanged(false);
  }

  function onPricingPackageEdit(e) {
    const el = e.target.closest('[data-pp]');
    if (!el || !pricing.draft) return;
    if ((el.type === 'checkbox') !== (e.type === 'change')) return;
    const rowEl = el.closest('[data-pp-row]');
    const p = pricing.draft.packages[rowEl ? Number(rowEl.dataset.ppRow) : -1];
    if (!p) return;
    const key = el.dataset.pp;
    if (key === 'highlight') p.highlight = el.checked;
    else if (key === 'credits') p.credits = pricingInt(el.value);
    else if (key === 'price') p.price = pricingNumber(el.value);
    else p[key] = el.value;
    pricingChanged(false);
  }

  // Move, remove: the list is re-rendered, so focus follows the row to where it
  // went (or to its neighbour) instead of falling back to the page.
  function onPricingRowAction(e, kind) {
    const btn = e.target.closest('[data-' + kind + '-act]');
    if (!btn || !pricing.draft) return;
    const rowEl = btn.closest('[data-' + kind + '-row]');
    const list = kind === 'pm' ? pricing.draft.models : pricing.draft.packages;
    const i = rowEl ? Number(rowEl.dataset[kind + 'Row']) : -1;
    if (!list || i < 0 || i >= list.length) return;
    const act = btn.dataset[kind + 'Act'];
    let focusId = '';
    if (act === 'up' && i > 0) {
      [list[i - 1], list[i]] = [list[i], list[i - 1]];
      focusId = kind + '-' + (i - 1) + '-' + (i - 1 === 0 ? 'down' : 'up');
    } else if (act === 'down' && i < list.length - 1) {
      [list[i + 1], list[i]] = [list[i], list[i + 1]];
      focusId = kind + '-' + (i + 1) + '-' + (i + 1 === list.length - 1 ? 'up' : 'down');
    } else if (act === 'remove') {
      list.splice(i, 1);
      focusId = list.length ? kind + '-' + Math.min(i, list.length - 1) + '-remove' : (kind === 'pm' ? 'pricingAddModelBtn' : 'pricingAddPackageBtn');
    } else {
      return;
    }
    pricingChanged(true);
    const next = $(focusId);
    if (next) next.focus({ preventScroll: false });
  }

  function addPricingModel() {
    if (!pricing.draft) return;
    pricing.draft.models.push({ model: '', aliases: [], displayName: '', family: '', multiplier: 1, visible: true, badge: '', description: '' });
    pricingChanged(true);
    const i = pricing.draft.models.length - 1;
    const el = $('pm-' + i + '-model');
    if (el) { el.scrollIntoView({ block: 'center', behavior: 'auto' }); el.focus({ preventScroll: true }); }
  }
  function addPricingUnpriced() {
    if (!pricing.draft) return;
    const names = pricingUnpricedRouteModels();
    if (!names.length) return;
    names.forEach(name => pricing.draft.models.push({ model: name, aliases: [], displayName: '', family: '', multiplier: 1, visible: false, badge: '', description: '' }));
    pricingChanged(true);
    toast(t('pricing.addedUnpriced', names.length), 'success');
    const el = $('pm-' + (pricing.draft.models.length - names.length) + '-model');
    if (el) el.scrollIntoView({ block: 'center', behavior: 'auto' });
  }
  function addPricingPackage() {
    if (!pricing.draft) return;
    pricing.draft.packages.push({ name: '', credits: null, price: null, highlight: false, note: '' });
    pricingChanged(true);
    const el = $('pp-' + (pricing.draft.packages.length - 1) + '-name');
    if (el) { el.scrollIntoView({ block: 'center', behavior: 'auto' }); el.focus({ preventScroll: true }); }
  }

  async function loadPricingVersion(version) {
    if (!pricing.draft) return;
    if (pricingIsDirty()) {
      const ok = await confirmAction(t('pricing.loadVersionConfirm', version), {
        title: t('pricing.loadVersion'), confirmText: t('pricing.loadVersion'), variant: 'danger'
      });
      if (!ok) return;
    }
    try {
      const res = await api('/pricing/versions/' + encodeURIComponent(version));
      const d = await res.json().catch(() => null);
      if (!res.ok || !d || !d.book) throw new Error((d && d.error) || ('HTTP ' + res.status));
      clearTimeout(pricing.previewTimer);
      // Loading old content must not silently change whether /pricing is live:
      // the publish switch stays as it is in the editor, and the admin flips it
      // deliberately if they want to.
      const keepPublished = !!pricing.draft.published;
      pricing.draft = pricingClone(d.book);
      pricing.draft.published = keepPublished;
      pricing.forceDirty = true;
      pricing.fieldErrors = [];
      pricing.previewError = '';
      renderPricing();
      schedulePricingPreview();
      toast(t('pricing.versionLoaded', version), 'success');
      const head = document.querySelector('#pricingEditor .pr-head');
      if (head) head.scrollIntoView({ block: 'start', behavior: 'auto' });
    } catch (e) {
      toast(t('pricing.versionLoadFailed', version, (e && e.message) || t('common.unknownError')), 'error');
    }
  }

  function openPricingSave() {
    if (!pricingIsDirty() || pricing.saving) return;
    const note = $('pricingSaveNote');
    if (note) note.value = '';
    const ok = $('pricingSaveConfirm');
    if (ok) ok.disabled = false;
    openDialog('pricingSaveModal');
    if (note) setTimeout(() => note.focus({ preventScroll: true }), 0);
  }
  function closePricingSave() {
    closeDialog('pricingSaveModal');
  }
  async function submitPricingSave() {
    if (pricing.saving || !pricing.draft) return;
    pricing.saving = true;
    const confirmBtn = $('pricingSaveConfirm');
    if (confirmBtn) confirmBtn.disabled = true;
    renderPricingHead();
    const note = $('pricingSaveNote') ? $('pricingSaveNote').value.trim() : '';
    try {
      const res = await api('/pricing', { method: 'PUT', body: JSON.stringify({ book: pricingCanonical(pricing.draft), note: note }) });
      const d = await res.json().catch(() => null);
      if ((res.status === 400 || res.status === 413) && d && Array.isArray(d.fields) && d.fields.length) {
        closePricingSave();
        pricing.fieldErrors = d.fields;
        renderPricingPreviewCells();
        applyPricingFieldErrors(true);
        toast(t('pricing.invalid', d.fields.length), 'error');
        return;
      }
      if (!res.ok || !d || !d.book) throw new Error((d && d.error) || ('HTTP ' + res.status));
      closePricingSave();
      applyPricingSaved(d.book, d.preview);
      renderPricing();
      if (d.preview) rememberApiKeyPricing(d.preview, d.book);
      else schedulePricingPreview();
      toast(t('pricing.saved', d.book.version), 'success');
      refreshPricingVersions();
    } catch (e) {
      toast(t('pricing.saveFailed', (e && e.message) || t('common.unknownError')), 'error');
    } finally {
      pricing.saving = false;
      if (confirmBtn) confirmBtn.disabled = false;
      renderPricingHead();
    }
  }

  async function discardPricing() {
    if (!pricingIsDirty()) return;
    const ok = await confirmAction(t('pricing.discardConfirm'), {
      title: t('pricing.discard'), confirmText: t('pricing.discard'), variant: 'danger'
    });
    if (!ok) return;
    resetPricingDraft();
    renderPricing();
  }

  // Leaving the page with unsaved edits asks first. The hash has already moved
  // by the time the router hears of it, so it is put back while the question
  // is open; "leave" drops the edits and navigates for real.
  async function guardPricingLeave(route, params) {
    history.replaceState(null, '', '#/' + PRICING_ROUTE_ID);
    setSidebar(false);
    if (pricingLeavePending) return;
    pricingLeavePending = true;
    const ok = await confirmAction(t('pricing.leaveConfirm'), {
      title: t('pricing.leaveTitle'), confirmText: t('pricing.leaveDiscard'), variant: 'danger'
    });
    pricingLeavePending = false;
    if (!ok) return;
    resetPricingDraft();
    renderPricing();
    const query = params ? params.toString() : '';
    navigate(route.id + (query ? '?' + query : ''));
  }

  function bindPricingEvents() {
    const editor = $('pricingEditor');
    if (editor) {
      editor.addEventListener('input', e => {
        if (e.target.closest('[data-pg]')) onPricingGeneralInput(e);
      });
    }
    const models = $('pricingModels');
    if (models) {
      models.addEventListener('input', onPricingModelEdit);
      models.addEventListener('change', onPricingModelEdit);
      models.addEventListener('click', e => onPricingRowAction(e, 'pm'));
    }
    const pkgs = $('pricingPackages');
    if (pkgs) {
      pkgs.addEventListener('input', onPricingPackageEdit);
      pkgs.addEventListener('change', onPricingPackageEdit);
      pkgs.addEventListener('click', e => onPricingRowAction(e, 'pp'));
    }
    const versions = $('pricingVersions');
    if (versions) {
      versions.addEventListener('click', e => {
        const toggle = e.target.closest('[data-pricing-changes]');
        if (toggle) { togglePricingChanges(Number(toggle.dataset.pricingChanges)); return; }
        const retry = e.target.closest('[data-pricing-changes-retry]');
        if (retry) {
          const v = Number(retry.dataset.pricingChangesRetry);
          loadPricingChanges(v, true);
          // The button is gone once the panel shows "loading"; keep focus in it.
          const body = versions.querySelector('[data-pricing-changes-body="' + v + '"]');
          if (body) body.focus({ preventScroll: true });
          return;
        }
        const btn = e.target.closest('[data-pricing-version]');
        if (btn) loadPricingVersion(btn.dataset.pricingVersion);
      });
      versions.addEventListener('change', e => {
        const sel = e.target.closest('[data-pricing-against]');
        if (!sel) return;
        const v = Number(sel.dataset.pricingAgainst);
        pricing.changesAgainst[v] = sel.value;
        loadPricingChanges(v, false);
      });
    }
    const pub = $('pricingPublished');
    if (pub) pub.addEventListener('change', () => {
      if (!pricing.draft) return;
      pricing.draft.published = pub.checked;
      pricingChanged(false);
    });
    const on = (id, fn) => { const el = $(id); if (el) el.addEventListener('click', fn); };
    on('pricingRetryBtn', () => loadPricing());
    on('pricingAddModelBtn', addPricingModel);
    on('pricingAddUnpricedBtn', addPricingUnpriced);
    on('pricingAddPackageBtn', addPricingPackage);
    on('pricingSaveBtn', openPricingSave);
    on('pricingDiscardBtn', discardPricing);
    on('pricingSaveConfirm', submitPricingSave);
    on('pricingSaveCancel', closePricingSave);
    on('pricingSaveClose', closePricingSave);
    const note = $('pricingSaveNote');
    if (note) note.addEventListener('keydown', e => {
      if (e.key === 'Enter' && !e.isComposing) { e.preventDefault(); submitPricingSave(); }
    });
    bindDialogBackdropClose('pricingSaveModal', closePricingSave);
    // A reload or a closed tab loses the draft too; the browser asks for us.
    window.addEventListener('beforeunload', e => {
      if (!pricingIsDirty()) return;
      e.preventDefault();
      e.returnValue = '';
    });
  }

  // ==================== Upstream forwarding ====================
  async function loadUpstreams() {
    const provList = $('upstreamsList');
    const routeList = $('modelRoutesList');
    if (!provList && !routeList) return;
    try {
      const res = await api('/upstreams');
      if (!res.ok) throw new Error('http ' + res.status);
      const d = await res.json();
      upstreamCache = {
        providers: Array.isArray(d.providers) ? d.providers : [],
        routes: Array.isArray(d.routes) ? d.routes : []
      };
      renderUpstreams();
      // An add/edit/delete/toggle from inside the keys modal just refreshed the
      // cache; redraw the modal from it or the operator sees stale rows.
      if (isDialogOpen('upstreamConnsListModal')) renderConnsListModal();
    } catch (e) {
      upstreamCache = { providers: [], routes: [] };
      if (provList) provList.innerHTML = '<div class="muted-text" style="padding:0.5rem 0;">' + escapeHtml(t('upstreams.loadFailed')) + '</div>';
      if (routeList) routeList.innerHTML = '';
    }
  }

  function providerName(id) {
    // The pool sentinel names no configured provider, so resolve it by hand or
    // every route listing it would render the raw "__kiro_pool__" id.
    if (id === KIRO_POOL_ID) return t('upstreams.kiroPoolTarget');
    const p = upstreamCache.providers.find(x => x.id === id);
    return p ? (p.name || p.baseUrl || id) : id;
  }

  // Each list paints its own stat lines from the stats already in memory, since
  // fresh cards start empty and the first stats load can land before they exist.
  function renderUpstreams() {
    renderProviders();
    renderModelRoutes();
  }

  // providerCard renders one provider row. Hidden providers get the same markup —
  // every action stays reachable — plus a marker class and a badge, so the only
  // difference between hidden and visible is where the row is placed and how it
  // looks, never what the operator can do to it.
  function providerCard(item) {
    const id = escapeAttr(item.id || '');
    const name = item.name ? escapeHtml(item.name) : '<span class="muted-text">' + escapeHtml(t('upstreams.unnamed')) + '</span>';
    const baseUrl = escapeHtml(item.baseUrl || '');
    const disabled = !item.enabled
      ? '<span class="text-xs" style="background:rgba(239,68,68,0.15);color:#ef4444;padding:1px 6px;border-radius:4px;">' + escapeHtml(t('upstreams.disabled')) + '</span>'
      : '';
    // A hidden provider that is still enabled keeps forwarding, which is easy to
    // forget once it is out of sight. The badge says so explicitly rather than
    // letting "hidden" read as "off".
    const hiddenBadge = item.hidden
      ? '<span class="text-xs" style="background:rgba(148,163,184,0.18);color:var(--muted-foreground);padding:1px 6px;border-radius:4px;"' +
          ' title="' + escapeAttr(t(item.enabled ? 'upstreams.hiddenStillLive' : 'upstreams.hiddenHint')) + '">' +
          escapeHtml(t('upstreams.hidden')) + '</span>'
      : '';
    const hideIcon = item.hidden ? 'fa-eye' : 'fa-eye-slash';
    const hideTitle = item.hidden ? t('upstreams.actionUnhide') : t('upstreams.actionHide');
    return '<div class="card provider-card' + (item.hidden ? ' is-hidden-provider' : '') + '" data-upstream-id="' + id + '"' +
      ' style="margin-top:0.5rem;padding:0.75rem;">' +
      '<div class="flex items-center gap-2" style="flex-wrap:wrap;justify-content:space-between;">' +
        '<div class="flex items-center gap-2" style="flex-wrap:wrap;">' +
          '<span class="font-semibold">' + name + '</span>' +
          disabled +
          hiddenBadge +
          '<span class="text-xs muted-text font-mono card-row-url">' + baseUrl + '</span>' +
        '</div>' +
        '<div class="flex items-center gap-2 card-row-actions">' +
          '<label class="switch" title="' + escapeAttr(item.enabled ? t('accounts.disable') : t('accounts.enable')) + '">' +
            '<input type="checkbox" data-upstream-action="toggle" data-id="' + id + '"' + (item.enabled ? ' checked' : '') + ' />' +
            '<span class="slider"></span>' +
          '</label>' +
          '<button class="btn btn-outline btn-sm" type="button" data-upstream-action="hide" data-id="' + id + '"' +
            ' title="' + escapeAttr(hideTitle) + '" aria-label="' + escapeAttr(hideTitle) + '">' +
            '<i class="fa-solid ' + hideIcon + '" aria-hidden="true"></i></button>' +
          '<button class="btn btn-outline btn-sm" type="button" data-upstream-action="details" data-id="' + id + '" aria-expanded="false">' + escapeHtml(t('stats.details')) + '</button>' +
          '<button class="btn btn-outline btn-sm" type="button" data-upstream-action="add-key" data-id="' + id + '">' + escapeHtml(t('upstreams.addApiKey')) + '</button>' +
          '<button class="btn btn-outline btn-sm" type="button" data-upstream-action="bulk" data-id="' + id + '">' + escapeHtml(t('upstreams.bulkImport')) + '</button>' +
          '<button class="btn btn-outline btn-sm" type="button" data-upstream-action="load" data-id="' + id + '">' + escapeHtml(t('upstreams.loadModels')) + '</button>' +
          '<button class="btn btn-outline btn-sm" type="button" data-upstream-action="edit" data-id="' + id + '">' + escapeHtml(t('upstreams.actionEdit')) + '</button>' +
          '<button class="btn btn-danger btn-sm" type="button" data-upstream-action="delete" data-id="' + id + '">' + escapeHtml(t('upstreams.actionDelete')) + '</button>' +
        '</div>' +
      '</div>' +
      '<div class="text-xs muted-text font-mono" data-fwd-inline-for="' + id + '" style="margin-top:0.35rem;"></div>' +
      connectionsSummary(item) +
      '<div class="provider-detail hidden" data-provider-detail="' + id + '"></div>' +
    '</div>';
  }

  function providerConnections(item) {
    return (item && Array.isArray(item.connections)) ? item.connections : [];
  }

  function connTestState(pid) {
    if (!connTest[pid]) connTest[pid] = { running: false, abort: null, model: '', results: {}, selected: null };
    return connTest[pid];
  }

  function connHealthLabel(h) {
    switch (h) {
      case 'rate_limited': return t('upstreams.connHealthRateLimited');
      case 'auth_failed': return t('upstreams.connHealthAuthFailed');
      case 'unhealthy': return t('upstreams.connHealthUnhealthy');
      default: return t('upstreams.connHealthOk');
    }
  }

  function connTestLabel(res) {
    if (!res) return '';
    const ms = res.latencyMs != null ? '  ' + res.latencyMs + ' ms' : '';
    switch (res.status) {
      case 'queued': return t('upstreams.connTestQueued');
      case 'testing': return t('upstreams.connTestTesting');
      case 'success': return t('upstreams.connTestSuccess') + ms;
      // The class, next to the status. Across a pool of keys it is the column that
      // separates "these two keys are rejected" from "the endpoint was briefly
      // unavailable while they were tested" — the same status can be either, and only
      // one of them is a reason to replace a credential.
      case 'failed': return t('upstreams.connTestFailed') + (res.http ? '  ' + res.http : '') +
        (res.category ? '  ' + probeCategoryLabel(res.category) : '') + ms;
      case 'timeout': return t('upstreams.connTestTimeout') + ms;
      case 'skipped': return t('upstreams.connTestSkipped');
      case 'stopped': return t('upstreams.connTestStopped');
      default: return '';
    }
  }

  // The reason, on the row's tooltip. No disclosure panel here, unlike the models
  // browser: this list is paged over a pool that runs to three figures, and a panel
  // per row would bury the run it is reporting on. The full text is one hover away
  // and the whole verdict is copyable from the key's own row.
  function connTestTitle(res) {
    if (!res || res.status !== 'failed') return '';
    const bits = [];
    if (res.path) bits.push(t('upstreams.routeTargetTestVia', res.path));
    if (res.kind) bits.push(res.kind);
    if (res.retryAfter) bits.push(t('forward.detailRetryAfter') + ': ' + res.retryAfter);
    const body = res.error || res.message || '';
    if (body) bits.push(String(body).slice(0, 400));
    return bits.join(' — ');
  }

  // connectionsSummary is all a provider CARD shows of its key pool: one line with
  // the count and the health spread, plus the button that opens the manager. The
  // rows themselves live in the keys modal — rendering them inline would put every
  // credential of every provider on one page, which stops being a list long before
  // it stops being possible.
  function connectionsSummary(item) {
    const id = item.id || '';
    const conns = providerConnections(item);
    let ok = 0, limited = 0, auth = 0, down = 0;
    conns.forEach(c => {
      switch (c.health || 'ok') {
        case 'rate_limited': limited++; break;
        case 'auth_failed': auth++; break;
        case 'unhealthy': down++; break;
        default: ok++;
      }
    });
    const chips = [];
    if (ok) chips.push('<span class="conn-health conn-health-ok">' + escapeHtml(t('upstreams.connHealthOk')) + ' ' + ok + '</span>');
    if (limited) chips.push('<span class="conn-health conn-health-rate_limited">' + escapeHtml(t('upstreams.connHealthRateLimited')) + ' ' + limited + '</span>');
    if (auth) chips.push('<span class="conn-health conn-health-auth_failed">' + escapeHtml(t('upstreams.connHealthAuthFailed')) + ' ' + auth + '</span>');
    if (down) chips.push('<span class="conn-health conn-health-unhealthy">' + escapeHtml(t('upstreams.connHealthUnhealthy')) + ' ' + down + '</span>');
    return '<div class="conn-summary">' +
      '<i class="fa-solid fa-key" aria-hidden="true"></i> ' +
      '<button class="btn btn-outline btn-xs" type="button" data-upstream-action="keys" data-id="' + escapeAttr(id) + '">' +
        escapeHtml(t('upstreams.keysBtn', String(conns.length))) + '</button>' +
      chips.join('') +
    '</div>';
  }

  // ---- Keys modal: the pool behind one provider, paginated so a large import
  // stays navigable and the provider list never grows with it. ----
  let connsList = { pid: null, page: 0, pageSize: 50, q: '', resetScroll: false };

  function openConnsListModal(pid) {
    connsList.pid = pid;
    connsList.page = 0;
    connsList.q = '';
    connsList.resetScroll = true;
    const box = $('upstreamConnsSearch');
    if (box) box.value = '';
    renderConnsListModal();
    openDialog('upstreamConnsListModal');
  }

  function connsListProvider() {
    return upstreamCache.providers.find(x => x.id === connsList.pid) || null;
  }

  function connsListFiltered() {
    const p = connsListProvider();
    const all = p ? providerConnections(p) : [];
    const kw = connsList.q.trim().toLowerCase();
    if (!kw) return all;
    return all.filter(c =>
      (c.name || '').toLowerCase().includes(kw) ||
      (c.apiKeyMasked || '').toLowerCase().includes(kw));
  }

  function renderConnsListModal() {
    const p = connsListProvider();
    const body = $('upstreamConnsListBody');
    if (!body) return;
    if (!p) { body.innerHTML = ''; return; }
    $('upstreamConnsListTitle').textContent = t('upstreams.connsModalTitle', p.name || p.baseUrl || connsList.pid);

    const st = connTestState(p.id);
    const all = connsListFiltered();
    const pages = Math.max(1, Math.ceil(all.length / connsList.pageSize));
    if (connsList.page >= pages) connsList.page = pages - 1;
    if (connsList.page < 0) connsList.page = 0;
    const pageRows = all.slice(connsList.page * connsList.pageSize, (connsList.page + 1) * connsList.pageSize);

    renderConnsListStats();

    const models = providerModels[p.id] || [];
    const testModel = st.model || models[0] || '';
    const modelOpts = models.map(m =>
      '<option value="' + escapeAttr(m) + '"' + (m === testModel ? ' selected' : '') + '>' + escapeHtml(m) + '</option>'
    ).join('');
    const rrOn = (p.connectionStrategy || 'round_robin') !== 'primary';

    const rows = pageRows.map(c => {
      const cid = escapeAttr(c.id || '');
      const checked = !st.selected || st.selected[c.id] ? ' checked' : '';
      const res = st.results[c.id];
      const testLine = connTestLabel(res);
      return '<div class="conn-row">' +
        '<label class="conn-check"><input type="checkbox" data-conn-select="' + cid + '" data-pid="' + escapeAttr(p.id) + '"' + checked + ' /></label>' +
        '<div class="conn-main">' +
          '<div class="flex items-center gap-2" style="flex-wrap:wrap;">' +
            '<span class="font-semibold conn-name">' + escapeHtml(c.name || t('upstreams.unnamed')) + '</span>' +
            '<span class="text-xs font-mono muted-text">' + escapeHtml(c.apiKeyMasked || '****') + '</span>' +
            '<span class="conn-health conn-health-' + escapeAttr(c.health || 'ok') + '">' + escapeHtml(connHealthLabel(c.health)) + '</span>' +
            '<span class="text-xs muted-text" data-conn-test="' + cid + '"' +
              ' title="' + escapeAttr(connTestTitle(res)) + '">' + (testLine ? escapeHtml(testLine) : '') + '</span>' +
          '</div>' +
        '</div>' +
        '<div class="flex items-center gap-2">' +
          '<label class="switch" title="' + escapeAttr(t('upstreams.formEnabled')) + '">' +
            '<input type="checkbox" data-conn-action="toggle" data-pid="' + escapeAttr(p.id) + '" data-cid="' + cid + '"' + (c.enabled ? ' checked' : '') + ' />' +
            '<span class="slider"></span></label>' +
          '<button class="btn btn-outline btn-xs" type="button" data-conn-action="edit" data-pid="' + escapeAttr(p.id) + '" data-cid="' + cid + '">' + escapeHtml(t('upstreams.actionEdit')) + '</button>' +
          '<button class="btn btn-danger btn-xs" type="button" data-conn-action="delete" data-pid="' + escapeAttr(p.id) + '" data-cid="' + cid + '">' + escapeHtml(t('upstreams.actionDelete')) + '</button>' +
        '</div>' +
      '</div>';
    }).join('');

    const selCount = selectedConnectionsInView().length;
    const allSelected = all.length > 0 && selCount === all.length;
    const toolbarHost = $('upstreamConnsListToolbar');
    const toolbarHtml =
      '<div class="conn-toolbar">' +
        '<button class="btn btn-ghost btn-xs" type="button" data-conn-action="select-all" data-pid="' + escapeAttr(p.id) + '">' + escapeHtml(allSelected ? t('upstreams.connSelectNone') : t('upstreams.connSelectAll')) + '</button>' +
        '<label class="text-xs">' + escapeHtml(t('upstreams.connTestModel')) +
          ' <select data-conn-action="test-model" data-pid="' + escapeAttr(p.id) + '">' +
            (modelOpts || '<option value="">' + escapeHtml(t('upstreams.connTestModelNone')) + '</option>') +
          '</select></label>' +
        '<label class="flex items-center gap-1 text-xs">' +
          '<span class="switch"><input type="checkbox" data-conn-action="rr" data-pid="' + escapeAttr(p.id) + '"' + (rrOn ? ' checked' : '') + ' /><span class="slider"></span></span>' +
          escapeHtml(t('upstreams.roundRobin')) +
        '</label>' +
        '<button class="btn btn-outline btn-xs" type="button" data-upstream-action="add-key" data-id="' + escapeAttr(p.id) + '">' + escapeHtml(t('upstreams.addApiKey')) + '</button>' +
        '<button class="btn btn-outline btn-xs" type="button" data-upstream-action="bulk" data-id="' + escapeAttr(p.id) + '">' + escapeHtml(t('upstreams.bulkImport')) + '</button>' +
        (st.running
          ? '<button class="btn btn-outline btn-xs" type="button" data-conn-action="stop" data-pid="' + escapeAttr(p.id) + '">' + escapeHtml(t('upstreams.connStop')) + '</button>'
          : '<button class="btn btn-outline btn-xs" type="button" data-conn-action="test-all" data-pid="' + escapeAttr(p.id) + '">' + escapeHtml(t('upstreams.connTestOneByOne')) + '</button>') +
        '<button class="btn btn-danger btn-xs conn-delete-selected" type="button" data-conn-action="delete-selected" data-pid="' + escapeAttr(p.id) + '"' +
          (selCount > 0 && !st.running ? '' : ' disabled') + '>' +
          escapeHtml(t('upstreams.connDeleteSelected', String(selCount))) + '</button>' +
      '</div>';
    if (toolbarHost) toolbarHost.innerHTML = toolbarHtml;
    // A re-render must not throw the operator back to the top of the pool — a test
    // verdict or a toggle repaints the list while they are reading row 40. Turning a
    // page or typing a search IS a new list, so those ask for the top explicitly.
    const panel = $('upstreamConnsListPanel');
    const keepScroll = connsList.resetScroll ? 0 : (panel ? panel.scrollTop : 0);
    connsList.resetScroll = false;
    body.innerHTML =
      (toolbarHost ? '' : toolbarHtml) +
      (rows || '<div class="text-xs muted-text" style="padding:0.75rem 0;">' + escapeHtml(t(upstreamCache.providers.some(x => x.id === connsList.pid) && !providerConnections(p).length ? 'upstreams.connectionsEmpty' : 'upstreams.connsNoMatch')) + '</div>');
    const pagerHost = $('upstreamConnsListPager');
    const pagerHtml =
      '<div class="conn-pager">' +
        '<button class="btn btn-outline btn-xs" type="button" data-conns-page="prev" aria-label="' + escapeAttr(t('apiKeys.prev')) + '" title="' + escapeAttr(t('apiKeys.prev')) + '"' + (connsList.page <= 0 ? ' disabled' : '') + '><i class="fa-solid fa-chevron-left" aria-hidden="true"></i></button>' +
        '<span class="text-xs muted-text">' + escapeHtml(t('upstreams.connsPageInfo',
          String(all.length ? connsList.page * connsList.pageSize + 1 : 0),
          String(Math.min(all.length, (connsList.page + 1) * connsList.pageSize)),
          String(all.length))) + '</span>' +
        '<button class="btn btn-outline btn-xs" type="button" data-conns-page="next" aria-label="' + escapeAttr(t('apiKeys.next')) + '" title="' + escapeAttr(t('apiKeys.next')) + '"' + (connsList.page >= pages - 1 ? ' disabled' : '') + '><i class="fa-solid fa-chevron-right" aria-hidden="true"></i></button>' +
      '</div>';
    if (pagerHost) pagerHost.innerHTML = pages > 1 || all.length > connsList.pageSize ? pagerHtml : '';
    else body.insertAdjacentHTML('beforeend', pagerHtml);
    if (panel) panel.scrollTop = keepScroll;
  }

  // updateConnTestLine refreshes ONE row's test verdict in place. A thousand-key
  // pool must not re-render the whole provider list per key probed — this is the
  // difference between one DOM write per result and one innerHTML rebuild per key.
  function updateConnTestLine(pid, cid) {
    const el = document.querySelector('[data-conn-test="' + cssEscape(cid) + '"]');
    if (el) {
      const res = connTestState(pid).results[cid];
      el.textContent = connTestLabel(res) || '';
      el.title = connTestTitle(res);
    }
    // Only the counters move with each verdict. Re-rendering the whole modal here
    // would rebuild a 750-node list once per key — 137 rebuilds for one Test run.
    if (isDialogOpen('upstreamConnsListModal') && connsList.pid === pid) renderConnsListStats();
  }

  // renderConnsListStats writes the counter line (and the running progress) without
  // touching the row list. Kept separate so both the full render and the per-result
  // update can call it.
  // Ticking one box must not rebuild a thousand rows -- refresh only the two
  // toolbar controls whose text depends on the selection. Scoped to the modal:
  // the provider list renders a select-all of its own.
  function renderConnsListToolbarCount() {
    const p = connsListProvider();
    if (!p) return;
    const st = connTestState(p.id);
    const all = connsListFiltered();
    const selCount = selectedConnectionsInView().length;
    const del = document.querySelector('#upstreamConnsListModal .conn-delete-selected');
    if (del) {
      del.textContent = t('upstreams.connDeleteSelected', String(selCount));
      del.disabled = !(selCount > 0 && !st.running);
    }
    const selAll = document.querySelector('#upstreamConnsListModal [data-conn-action="select-all"]');
    if (selAll) {
      selAll.textContent = all.length > 0 && selCount === all.length
        ? t('upstreams.connSelectNone')
        : t('upstreams.connSelectAll');
    }
  }

  function renderConnsListStats() {
    const p = connsListProvider();
    const stats = $('upstreamConnsListStats');
    if (!p || !stats) return;
    const st = connTestState(p.id);
    const all = connsListFiltered();
    let done = 0, pending = 0;
    Object.values(st.results).forEach(r => {
      if (r.status === 'queued' || r.status === 'testing') pending++;
      else done++;
    });
    if (st.running) {
      stats.textContent = t('upstreams.connTestProgress', String(done), String(done + pending));
      return;
    }
    const passed = all.filter(c => { const r = st.results[c.id]; return r && r.status === 'success'; }).length;
    const failed = all.filter(c => { const r = st.results[c.id]; return r && (r.status === 'failed' || r.status === 'timeout'); }).length;
    stats.textContent = t('upstreams.connStats', String(all.length), String(done), String(passed), String(failed));
  }


  // ---- List view model shared by the provider and route lists ----

  const LIST_DAY_MS = 86400000;

  // activityTier buckets a row by how recently it served traffic: 0 = in flight or
  // within 24 h, 1 = within 7 days, 2 = within 30 days, 3 = older, 4 = never.
  //
  // The default sort orders by tier first and by lifetime requests only inside a
  // tier. A single decay score was the alternative, and it ranks wrongly in the case
  // that matters: a route serving traffic right now would sit below one idle for two
  // weeks whenever the idle one has more lifetime requests. Tiers also make the order
  // explainable from the stat line on each card.
  function activityTier(stat, now) {
    if (!stat) return 4;
    if (stat.inFlight > 0) return 0;
    // Counters loaded from an older stats file can carry requests without a time;
    // they are old traffic, not "never used".
    if (!stat.lastUsed) return stat.requests > 0 ? 3 : 4;
    const age = now - stat.lastUsed;
    if (age <= LIST_DAY_MS) return 0;
    if (age <= 7 * LIST_DAY_MS) return 1;
    if (age <= 30 * LIST_DAY_MS) return 2;
    return 3;
  }

  function activityFilterMatches(filter, tier) {
    switch (filter) {
      case '24h': return tier === 0;
      case '7d': return tier <= 1;
      case 'idle': return tier === 3;
      case 'never': return tier === 4;
      default: return true;
    }
  }

  // compareListRows returns the comparator for a sort key. Every key ends on config
  // order, so equal rows keep a stable position across renders instead of trading
  // places on each redraw.
  function compareListRows(sort) {
    const req = r => (r.stat && r.stat.requests) || 0;
    const last = r => (r.stat && r.stat.lastUsed) || 0;
    const byIndex = (a, b) => a.index - b.index;
    switch (sort) {
      case 'requests': return (a, b) => req(b) - req(a) || last(b) - last(a) || byIndex(a, b);
      // Never-used rows have lastUsed 0, so they fall to the end on their own.
      case 'recent': return (a, b) => last(b) - last(a) || req(b) - req(a) || byIndex(a, b);
      case 'name': return (a, b) =>
        a.name.localeCompare(b.name, appLocale(), { numeric: true, sensitivity: 'base' }) || byIndex(a, b);
      // New providers and routes are appended to the config, so reverse config order
      // is creation order, newest first. Neither carries a timestamp of its own.
      case 'newest': return (a, b) => b.index - a.index;
      default: return (a, b) => a.tier - b.tier || req(b) - req(a) || last(b) - last(a) || byIndex(a, b);
    }
  }

  function listFiltering(view, kw) {
    return !!(kw || view.status || view.activity);
  }

  // listRows filters and sorts one list. The returned rows carry what the sort and
  // the pager need; the caller decides how to split and render them.
  function listRows(items, view, kw, opts) {
    const now = Date.now();
    const stats = {};
    (opts.stats || []).forEach(st => { stats[st[opts.statKey]] = st; });
    const rows = [];
    items.forEach((item, index) => {
      if (kw && !opts.matches(item, kw)) return;
      const stat = stats[item.id];
      const tier = activityTier(stat, now);
      if (!view.keep.has(item.id)) {
        if (view.status === 'enabled' && !item.enabled) return;
        if (view.status === 'disabled' && item.enabled) return;
        if (!activityFilterMatches(view.activity, tier)) return;
      }
      rows.push({ item, id: item.id, index, stat, tier, name: opts.name(item) });
    });
    rows.sort(compareListRows(view.sort));
    return rows;
  }

  // listPage clamps the view's page to what exists and slices it out. Clamping on
  // read keeps the page valid after a delete or a filter shrinks the list, without
  // every mutation having to remember to fix it.
  function listPage(view, items) {
    const pages = Math.max(1, Math.ceil(items.length / view.pageSize));
    if (view.page >= pages) view.page = pages - 1;
    if (view.page < 0) view.page = 0;
    const start = view.page * view.pageSize;
    return { page: view.page, pages, start, pageItems: items.slice(start, start + view.pageSize) };
  }

  // updateListPager refreshes the static pager under a list. It stays visible
  // whenever the list is longer than the smallest page size, even if everything fits
  // on one page: otherwise choosing 100 per page would hide the control needed to
  // go back to 10.
  function updateListPager(prefix, view, count, pg) {
    const host = $(prefix + 'Pager');
    if (!host) return;
    host.hidden = count <= LIST_PAGE_SIZES[0];
    const info = $(prefix + 'PageInfo');
    if (info) {
      info.textContent = t('upstreams.connsPageInfo',
        String(count ? pg.start + 1 : 0),
        String(Math.min(count, pg.start + view.pageSize)),
        String(count));
    }
    const prev = host.querySelector('[data-list-page="prev"]');
    const next = host.querySelector('[data-list-page="next"]');
    if (prev) prev.disabled = view.page <= 0;
    if (next) next.disabled = view.page >= pg.pages - 1;
  }

  function listNoMatchHtml(kw, view, keyword, noMatchKey) {
    // The keyword message quotes the term; with a select narrowing the list too,
    // quoting only the term would blame it for rows the select removed.
    const msg = kw && !view.status && !view.activity
      ? t(noMatchKey, keyword.trim())
      : t('upstreams.noMatchFilters');
    return '<div class="muted-text" style="padding:0.5rem 0;">' + escapeHtml(msg) + '</div>';
  }

  // providerListModel is everything renderProviders draws, computed apart from the
  // DOM so a stats load can ask "would the order change?" without redrawing.
  //
  // Hidden providers keep their disclosure: paging runs over the shown rows followed,
  // when the group is expanded, by the hidden ones, so the group still reads as one
  // block at the end of the list rather than being interleaved by the sort.
  function providerListModel() {
    const view = provListView;
    const kw = provSearch.trim().toLowerCase();
    const filtering = listFiltering(view, kw);
    const rows = listRows(upstreamCache.providers, view, kw, {
      stats: forwardStats.providers, statKey: 'providerId',
      matches: providerMatchesSearch,
      name: p => (p.name || p.baseUrl || '').toLowerCase()
    });
    const shown = rows.filter(r => !r.item.hidden);
    const hiddenOnes = rows.filter(r => r.item.hidden);
    // Filtering is an explicit act of looking for providers, so a match that happens
    // to be hidden is shown rather than left behind a count the operator would have
    // to click. The stored preference is untouched, so clearing the filters restores
    // the collapsed view.
    const expandHidden = showHiddenProviders || (filtering && hiddenOnes.length > 0);
    const items = expandHidden ? shown.concat(hiddenOnes) : shown;
    return Object.assign({ kw, filtering, rows, shown, hiddenOnes, expandHidden, items }, listPage(view, items));
  }

  function listSignature(m) {
    return m.page + '#' + m.items.length + '#' + m.pageItems.map(r => r.id).join('|');
  }

  // Hidden providers are moved below a disclosure row instead of being dropped
  // from the DOM: the point of Hide is decluttering a long list, and a provider
  // you cannot see at all is one you cannot unhide.
  function renderProviders() {
    const list = $('upstreamsList');
    if (!list) return;
    const view = provListView;
    const total = upstreamCache.providers.length;
    // The sidebar badge is how big the pool is without opening the view.
    setNavCount('forwarding/providers', total || '');
    const countEl = $('upstreamProvSearchCount');
    if (!total) {
      if (countEl) countEl.textContent = '';
      list.innerHTML = '<div class="muted-text" style="padding:0.5rem 0;">' + escapeHtml(t('upstreams.providersEmpty')) + '</div>';
      view.renderedSig = '';
      updateListPager('upstreams', view, 0, listPage(view, []));
      return;
    }
    const m = providerListModel();
    // The counter only appears while filtering: on an unfiltered list "31 of 31"
    // is noise, and the card count is already visible.
    if (countEl) countEl.textContent = m.filtering ? t('upstreams.provSearchCount', String(m.rows.length), String(total)) : '';
    view.renderedSig = listSignature(m);
    updateListPager('upstreams', view, m.items.length, m);
    if (!m.rows.length) {
      list.innerHTML = listNoMatchHtml(m.kw, view, provSearch, 'upstreams.provNoMatch');
      return;
    }
    // While filtering the divider is a label, not a control: the filters are what
    // decide visibility, so a toggle here would either be a dead click or fight
    // them. It goes back to being a button when the filters are cleared.
    const divider = () => {
      const caret = m.expandHidden ? 'fa-chevron-down' : 'fa-chevron-right';
      const label = m.filtering
        ? t('upstreams.provHiddenMatchCount', String(m.hiddenOnes.length))
        : t('upstreams.hiddenCount', String(m.hiddenOnes.length));
      return m.filtering
        ? '<div class="btn btn-ghost btn-sm provider-hidden-toggle is-static">' +
            '<i class="fa-solid fa-chevron-down" aria-hidden="true"></i>' +
            escapeHtml(label) +
          '</div>'
        : '<button class="btn btn-ghost btn-sm provider-hidden-toggle" type="button"' +
            ' data-upstream-toggle-hidden="1" aria-expanded="' + (m.expandHidden ? 'true' : 'false') + '">' +
            '<i class="fa-solid ' + caret + '" aria-hidden="true"></i>' +
            escapeHtml(label) +
          '</button>';
    };
    let html = '';
    // The divider opens the hidden block wherever it starts, including at the top of
    // a later page, so a page made only of hidden rows still says what they are.
    let dividerDrawn = false;
    m.pageItems.forEach(r => {
      if (r.item.hidden && !dividerDrawn) { html += divider(); dividerDrawn = true; }
      html += providerCard(r.item);
    });
    // Hiding every provider would otherwise leave a blank panel that looks like a
    // load failure, so say what happened.
    if (!m.shown.length && !m.expandHidden) {
      html += '<div class="muted-text text-xs" style="padding:0.5rem 0;">' +
        escapeHtml(t('upstreams.allHidden')) + '</div>';
    }
    // Collapsed, the disclosure is the end of the list, so it sits on the last page.
    if (m.hiddenOnes.length && !m.expandHidden && m.page === m.pages - 1) html += divider();
    list.innerHTML = html;
    // Fresh cards start with an empty stat line; fill it from the stats in memory.
    renderProviderInlineStats();
  }

  // Matched against what identifies a provider on screen: its name and its base
  // URL. The URL matters as much as the name here — several providers share a
  // name shape ("Kiro API …") and are told apart by host.
  function providerMatchesSearch(p, kw) {
    if (!kw) return true;
    return (p.name || '').toLowerCase().includes(kw) ||
      (p.baseUrl || '').toLowerCase().includes(kw);
  }

  // A route is found by what it routes (the client model), by where it sends
  // (target provider names), or by the model name it rewrites to. Hidden targets
  // are searched too: "which route still points at X" has to answer yes even when
  // that target is collapsed in the editor, or the search would help hide it.
  function routeMatchesSearch(item, kw) {
    if (!kw) return true;
    if ((item.model || '').toLowerCase().includes(kw)) return true;
    return routeTargets(item).some(tg =>
      providerName(tg.upstreamId).toLowerCase().includes(kw) ||
      (tg.targetModel || '').toLowerCase().includes(kw));
  }

  // Render the fetched-model list into the models modal, filtered by the search box.
  function renderModelsModal() {
    const list = $('upstreamModelsList');
    if (!list) return;
    const pid = modelsModalPid;
    const models = providerModels[pid] || [];
    const kw = (modelsModalSearch || '').trim().toLowerCase();
    const filtered = kw ? models.filter(m => m.toLowerCase().includes(kw)) : models;
    const countEl = $('upstreamModelsCount');
    if (countEl) countEl.textContent = t('upstreams.modelsCount', String(filtered.length), String(models.length));
    if (!filtered.length) {
      list.innerHTML = '<div class="muted-text text-xs" style="padding:0.75rem 0;">' + escapeHtml(models.length ? t('upstreams.noModelMatch') : t('upstreams.noModels')) + '</div>';
      return;
    }
    const pidAttr = escapeAttr(pid);
    list.innerHTML = filtered.map(m => {
      const mid = escapeHtml(m);
      const midAttr = escapeAttr(m);
      // The verdict slot, the "why" disclosure and the panel all carry the SAME
      // provider|model key, and all three ship empty: paintProbe fills them from the
      // shared store, so a result survives this list being re-rendered (a keystroke in
      // the filter box is enough) and is shared with the route editor's own Test.
      const key = escapeAttr(probeKey(pid, m));
      return '<div class="upstream-model-row">' +
        '<span class="font-mono text-xs upstream-model-id">' + mid + '</span>' +
        '<span class="upstream-model-test text-xs muted-text" data-probe-for="' + key + '"></span>' +
        '<span class="flex items-center gap-1">' +
          // Hidden until there is a failure to explain: paintProbe owns the flag.
          '<button class="btn btn-ghost btn-xs upstream-model-why" type="button" data-probe-why="' + key + '"' +
            ' aria-expanded="false" hidden>' + escapeHtml(t('upstreams.probeWhy')) + '</button>' +
          '<button class="btn btn-outline btn-xs" type="button" data-model-action="copy" data-model="' + midAttr + '">' + escapeHtml(t('upstreams.copy')) + '</button>' +
          '<button class="btn btn-outline btn-xs" type="button" data-model-action="test" data-pid="' + pidAttr + '" data-model="' + midAttr + '">' + escapeHtml(t('upstreams.test')) + '</button>' +
          '<button class="btn btn-outline btn-xs" type="button" data-model-action="route" data-pid="' + pidAttr + '" data-model="' + midAttr + '">' + escapeHtml(t('upstreams.makeRoute')) + '</button>' +
        '</span>' +
        // Full-width, below its own row: the reason is a JSON body, and squeezing it
        // into the row would either clip it or push the buttons off the line.
        '<div class="upstream-model-detail" data-probe-detail-for="' + key + '" hidden></div>' +
      '</div>';
    }).join('');
    repaintProbes();
  }

  // routeListModel mirrors providerListModel. Route counters are keyed by the
  // config route id (the forwarder records route.ID), so a route deleted and
  // re-created starts from zero, as it should.
  function routeListModel() {
    const view = routeListView;
    const kw = routeSearch.trim().toLowerCase();
    const rows = listRows(upstreamCache.routes, view, kw, {
      stats: forwardStats.routes, statKey: 'routeId',
      matches: routeMatchesSearch,
      name: r => (r.model || '').toLowerCase()
    });
    return Object.assign({ kw, filtering: listFiltering(view, kw), rows, items: rows }, listPage(view, rows));
  }

  function renderModelRoutes() {
    const list = $('modelRoutesList');
    if (!list) return;
    const view = routeListView;
    const total = upstreamCache.routes.length;
    setNavCount('forwarding/routes', total || '');
    const countEl = $('upstreamRouteSearchCount');
    if (!total) {
      if (countEl) countEl.textContent = '';
      list.innerHTML = '<div class="muted-text" style="padding:0.5rem 0;">' + escapeHtml(t('upstreams.routesEmpty')) + '</div>';
      view.renderedSig = '';
      updateListPager('modelRoutes', view, 0, listPage(view, []));
      return;
    }
    const m = routeListModel();
    if (countEl) countEl.textContent = m.filtering ? t('upstreams.routeSearchCount', String(m.rows.length), String(total)) : '';
    view.renderedSig = listSignature(m);
    updateListPager('modelRoutes', view, m.items.length, m);
    if (!m.rows.length) {
      list.innerHTML = listNoMatchHtml(m.kw, view, routeSearch, 'upstreams.routeNoMatch');
      return;
    }
    list.innerHTML = m.pageItems.map(r => routeCard(r.item)).join('');
    renderRouteInlineStats();
  }

  function routeCard(item) {
    const id = escapeAttr(item.id || '');
    const model = escapeHtml(item.model || '');
    const disabled = !item.enabled
      ? '<span class="text-xs" style="background:rgba(239,68,68,0.15);color:#ef4444;padding:1px 6px;border-radius:4px;">' + escapeHtml(t('upstreams.disabled')) + '</span>'
      : '';
    // The target chain in try-order. The first is what a request normally uses;
    // the rest are failover, so they are dimmed and arrow-chained rather than
    // listed as equals.
    const targets = routeTargets(item);
    // A pool target ends the chain: the forwarder stops relaying there and the
    // request falls through to the account pool, so anything listed after it is
    // never tried. The modal marks those rows unreachable; this view has to agree
    // or the two descriptions of one config contradict each other.
    const poolAt = targets.findIndex(tg => tg.upstreamId === KIRO_POOL_ID && tg.enabled !== false);
    // Targets hidden in the editor collapse into a single "+N" chip here instead
    // of being listed: this view and the modal describe ONE config, so a target
    // the operator tidied out of the editor must not reappear in full — but
    // hiding never stops it being routed, so the chip has to say it is there.
    const hiddenTargets = targets.filter(tg => tg.hidden);
    const shown = [];
    targets.forEach((tg, i) => {
      if (tg.hidden) return;
      const nm = escapeHtml(providerName(tg.upstreamId));
      const rewrite = tg.targetModel ? '<span class="muted-text">:' + escapeHtml(tg.targetModel) + '</span>' : '';
      const dead = poolAt >= 0 && i > poolAt;
      const off = (tg.enabled === false || dead)
        ? ' style="text-decoration:line-through;opacity:0.5;"'
        : (i === 0 ? ' style="font-weight:600;"' : ' style="opacity:0.65;"');
      const tip = dead
        ? ' title="' + escapeAttr(t('upstreams.routeTargetUnreachableHint')) + '"'
        : '';
      shown.push('<span class="text-xs font-mono"' + off + tip + '>' + nm + rewrite + '</span>');
    });
    const hiddenChip = hiddenTargets.length
      ? '<span class="text-xs muted-text" title="' +
          escapeAttr(t('upstreams.routeChainHiddenHint',
            hiddenTargets.map(tg => providerName(tg.upstreamId)).join(', ')) +
            // Same caveat as the editor's run marker: the chain reads top-first, so
            // a hidden targets[0] means the target actually serving the route is the
            // one not shown.
            (targets[0] && targets[0].hidden ? ' · ' + t('upstreams.routeTargetHiddenPrimary') : '')) + '">' +
          escapeHtml(t('upstreams.routeChainHidden', String(hiddenTargets.length))) + '</span>'
      : '';
    const chain = targets.length
      ? shown.join(' <span class="muted-text text-xs">&rsaquo;</span> ')
      : '<span class="text-xs" style="color:#ef4444;">' + escapeHtml(t('upstreams.routeNoTargets')) + '</span>';
    const count = targets.length > 1
      ? '<span class="text-xs muted-text" title="' + escapeAttr(t('upstreams.routeFailoverHint')) + '">(' + targets.length + ')</span>'
      : '';
    return '<div class="card" data-route-id="' + id + '" style="margin-top:0.5rem;padding:0.75rem;">' +
      '<div class="flex items-center gap-2" style="flex-wrap:wrap;justify-content:space-between;">' +
        '<div class="flex items-center gap-2" style="flex-wrap:wrap;">' +
          '<span class="font-semibold font-mono">' + model + '</span>' +
          '<span class="muted-text text-xs">&rarr;</span>' +
          chain +
          hiddenChip +
          count +
          disabled +
        '</div>' +
        '<div class="flex items-center gap-2 card-row-actions">' +
          '<label class="switch" title="' + escapeAttr(item.enabled ? t('accounts.disable') : t('accounts.enable')) + '">' +
            '<input type="checkbox" data-route-action="toggle" data-id="' + id + '"' + (item.enabled ? ' checked' : '') + ' />' +
            '<span class="slider"></span>' +
          '</label>' +
          '<button class="btn btn-outline btn-sm" type="button" data-route-action="edit" data-id="' + id + '">' + escapeHtml(t('upstreams.actionEdit')) + '</button>' +
          '<button class="btn btn-danger btn-sm" type="button" data-route-action="delete" data-id="' + id + '">' + escapeHtml(t('upstreams.actionDelete')) + '</button>' +
        '</div>' +
      '</div>' +
      // Same all-time stat line as a provider card: the default sort ranks routes
      // by these numbers, so the order has to be readable from the list itself.
      '<div class="text-xs muted-text font-mono" data-route-inline-for="' + id + '" style="margin-top:0.35rem;"></div>' +
    '</div>';
  }

  // routeTargets normalizes a route to its target list. A route saved by an older
  // build (or hand-edited into config.json) carries only upstreamId/targetModel,
  // and the server migrates those on load — but the UI can be looking at a
  // response produced before that, so it degrades the same way rather than
  // rendering the route as broken.
  function routeTargets(route) {
    if (!route) return [];
    if (Array.isArray(route.targets) && route.targets.length) return route.targets;
    if (route.upstreamId) {
      return [{ upstreamId: route.upstreamId, targetModel: route.targetModel || '', priority: 0, weight: 1, enabled: true }];
    }
    return [];
  }

  async function persistUpstreams() {
    // Never POST connection secrets back: GET only has masks, and connection
    // mutations go through the dedicated CRUD endpoints. Omitting the array
    // tells the server to keep the stored connections.
    const providers = upstreamCache.providers.map(p => {
      const copy = Object.assign({}, p);
      delete copy.connections;
      return copy;
    });
    const res = await api('/upstreams', {
      method: 'POST',
      body: JSON.stringify({ providers, routes: upstreamCache.routes })
    });
    const d = await res.json().catch(() => ({}));
    if (!res.ok || d.success === false) throw new Error(d.error || t('common.saveFailed'));
  }

  function openUpstreamModal(entry) {
    upstreamEditingId = entry ? (entry.id || '') : '';
    $('upstreamModalTitle').textContent = t(upstreamEditingId ? 'upstreams.providerModalEdit' : 'upstreams.providerModalCreate');
    $('upstreamForm_name').value = entry ? (entry.name || '') : '';
    $('upstreamForm_baseUrl').value = entry ? (entry.baseUrl || '') : '';
    const keyGroup = $('upstreamForm_apiKeyGroup');
    if (keyGroup) keyGroup.style.display = upstreamEditingId ? 'none' : '';
    $('upstreamForm_apiKey').value = '';
    $('upstreamForm_proxyUrl').value = entry ? (entry.proxyURL || '') : '';
    // Prices are omitted from JSON when zero, and an empty input is what "not
    // priced" should look like — so 0 renders as blank rather than "0".
    $('upstreamForm_priceIn').value = entry && entry.priceInPerM ? String(entry.priceInPerM) : '';
    $('upstreamForm_priceOut').value = entry && entry.priceOutPerM ? String(entry.priceOutPerM) : '';
    $('upstreamForm_enabled').checked = entry ? !!entry.enabled : true;
    // Unset stays unset: the empty option preserves the provider's existing
    // passthrough behavior, and an unrecognized stored value is shown as unset
    // rather than silently rewritten to something the operator did not choose.
    const strategySelect = $('upstreamForm_webSearchStrategy');
    if (strategySelect) {
      const stored = entry && typeof entry.webSearchStrategy === 'string'
        ? entry.webSearchStrategy.trim().toLowerCase() : '';
      strategySelect.value = ['native', 'local', 'unsupported'].includes(stored) ? stored : '';
      updateWebSearchStrategyHint();
    }
    $('upstreamForm_sessionHeader').value = entry ? (entry.sessionHeader || '') : '';
    // Same unset-stays-unset rule as webSearchStrategy: an unrecognized stored
    // value shows as pass-through rather than being rewritten to a policy the
    // operator never chose.
    const missingSelect = $('upstreamForm_sessionMissingPolicy');
    if (missingSelect) {
      const storedPolicy = entry && typeof entry.sessionMissingPolicy === 'string'
        ? entry.sessionMissingPolicy.trim().toLowerCase() : '';
      missingSelect.value = storedPolicy === 'synthetic_request' ? storedPolicy : '';
      updateSessionMissingPolicyHint();
    }
    openDialog('upstreamModal');
  }

  // updateSessionMissingPolicyHint swaps the help text for the selected policy,
  // because the cost of the synthetic option (availability now, no cross-turn
  // affinity) is not visible from its label alone.
  function updateSessionMissingPolicyHint() {
    const sel = $('upstreamForm_sessionMissingPolicy');
    const hint = $('upstreamForm_sessionMissingPolicyHint');
    if (!sel || !hint) return;
    const key = sel.value === 'synthetic_request'
      ? 'upstreams.sessionMissingPolicyHintSynthetic'
      : 'upstreams.sessionMissingPolicyHintPassthrough';
    hint.setAttribute('data-i18n', key);
    hint.textContent = t(key);
  }

  // updateWebSearchStrategyHint swaps the help text to describe the selected
  // strategy, because the difference between them (who executes the search, and
  // which provider answers) is not obvious from the option label alone.
  function updateWebSearchStrategyHint() {
    const sel = $('upstreamForm_webSearchStrategy');
    const hint = $('upstreamForm_webSearchStrategyHint');
    if (!sel || !hint) return;
    const key = {
      native: 'upstreams.webSearchStrategyHintNative',
      local: 'upstreams.webSearchStrategyHintLocal',
      unsupported: 'upstreams.webSearchStrategyHintDisabled'
    }[sel.value] || 'upstreams.webSearchStrategyHintDefault';
    hint.setAttribute('data-i18n', key);
    hint.textContent = t(key);
  }

  function closeUpstreamModal() {
    closeDialog('upstreamModal');
    upstreamEditingId = '';
  }

  async function submitUpstreamModal() {
    const name = $('upstreamForm_name').value.trim();
    const baseUrl = $('upstreamForm_baseUrl').value.trim();
    const apiKey = $('upstreamForm_apiKey').value.trim();
    const proxyURL = $('upstreamForm_proxyUrl').value.trim();
    // parseFloat of "" is NaN; normalize to 0 so the field means "unpriced".
    const priceInPerM = parseFloat($('upstreamForm_priceIn').value) || 0;
    const priceOutPerM = parseFloat($('upstreamForm_priceOut').value) || 0;
    const enabled = $('upstreamForm_enabled').checked;
    const strategySelect = $('upstreamForm_webSearchStrategy');
    const webSearchStrategy = strategySelect ? strategySelect.value : '';
    // Session affinity mapping (e.g. "X-Opencode-Session" for an OpenCode Go
    // backend). Empty means "no mapping": only the client's own session headers
    // are preserved upstream.
    const sessionHeader = $('upstreamForm_sessionHeader').value.trim();
    const missingPolicySelect = $('upstreamForm_sessionMissingPolicy');
    const sessionMissingPolicy = missingPolicySelect ? missingPolicySelect.value : '';
    if (!baseUrl) { toast(t('upstreams.baseUrlRequired'), 'error'); return; }
    if (priceInPerM < 0 || priceOutPerM < 0) { toast(t('upstreams.priceInvalid'), 'error'); return; }
    // A generated session needs a header to travel in; the server refuses this
    // combination too, but saying so here keeps the operator in the form.
    if (sessionMissingPolicy === 'synthetic_request' && !sessionHeader) {
      toast(t('upstreams.sessionMissingPolicyNeedsHeader'), 'error');
      return;
    }
    const prev = JSON.parse(JSON.stringify(upstreamCache));
    const creating = !upstreamEditingId;
    try {
      if (upstreamEditingId) {
        const p = upstreamCache.providers.find(x => x.id === upstreamEditingId);
        if (p) {
          p.name = name; p.baseUrl = baseUrl; p.proxyURL = proxyURL; p.enabled = enabled;
          p.priceInPerM = priceInPerM; p.priceOutPerM = priceOutPerM;
          p.webSearchStrategy = webSearchStrategy;
          p.sessionHeader = sessionHeader;
          p.sessionMissingPolicy = sessionMissingPolicy;
        }
      } else {
        upstreamCache.providers.push({
          id: '', name, baseUrl, apiKey, proxyURL, enabled, priceInPerM, priceOutPerM, webSearchStrategy,
          sessionHeader, sessionMissingPolicy
        });
      }
      await persistUpstreams();
      toast(t('common.saved'), 'success');
      closeUpstreamModal();
      await loadUpstreams();
      if (creating) revealNewListItem('prov', prev.providers);
    } catch (e) {
      upstreamCache = prev;
      toast((e && e.message) || t('common.saveFailed'), 'error');
    }
  }

  async function toggleProvider(id, enabled) {
    const prev = JSON.parse(JSON.stringify(upstreamCache));
    const p = upstreamCache.providers.find(x => x.id === id);
    if (p) p.enabled = enabled;
    if (provListView.status) provListView.keep.add(id);
    try {
      await persistUpstreams();
      renderUpstreams();
    } catch (e) {
      upstreamCache = prev;
      toast((e && e.message) || t('common.saveFailed'), 'error');
      renderUpstreams();
    }
  }

  // Hiding is presentation-only: it never touches `enabled`, so a hidden provider
  // keeps receiving forwards exactly as before. The flag is stored server-side
  // rather than in localStorage so it follows the config across browsers and
  // rides along with export/import.
  async function setProviderHidden(id, hidden) {
    const prev = JSON.parse(JSON.stringify(upstreamCache));
    const p = upstreamCache.providers.find(x => x.id === id);
    if (!p) return;
    p.hidden = hidden;
    // Unhiding from inside the collapsed group would otherwise move the row out
    // of a section the operator can no longer see.
    if (!hidden) showHiddenProviders = true;
    try {
      await persistUpstreams();
      // A hidden-but-enabled provider is the case worth naming out loud, since
      // the row vanishing could otherwise read as "turned off". The same two
      // strings back the badge tooltip, so the two surfaces cannot drift apart.
      toast(t(hidden ? (p.enabled ? 'upstreams.hiddenStillLive' : 'upstreams.hiddenHint') : 'upstreams.unhidden'),
        hidden && p.enabled ? 'warning' : 'success');
      renderUpstreams();
    } catch (e) {
      upstreamCache = prev;
      toast((e && e.message) || t('common.saveFailed'), 'error');
      renderUpstreams();
    }
  }

  function openConnModal(pid, conn) {
    connectionEditing = { providerId: pid, connectionId: conn ? (conn.id || '') : '' };
    $('upstreamConnModalTitle').textContent = t(connectionEditing.connectionId ? 'upstreams.connModalEdit' : 'upstreams.connModalCreate');
    $('upstreamConnForm_name').value = conn ? (conn.name || '') : '';
    $('upstreamConnForm_apiKey').value = '';
    $('upstreamConnForm_enabled').checked = conn ? !!conn.enabled : true;
    const hint = $('upstreamConnForm_apiKeyHint');
    if (hint) hint.textContent = t(connectionEditing.connectionId ? 'upstreams.connApiKeyHintEdit' : 'upstreams.connApiKeyHint');
    openDialog('upstreamConnModal');
  }

  function closeConnModal() {
    closeDialog('upstreamConnModal');
    connectionEditing = { providerId: '', connectionId: '' };
  }

  async function submitConnModal() {
    const pid = connectionEditing.providerId;
    if (!pid) return;
    const name = $('upstreamConnForm_name').value.trim();
    const apiKey = $('upstreamConnForm_apiKey').value.trim();
    const enabled = $('upstreamConnForm_enabled').checked;
    try {
      let res;
      if (connectionEditing.connectionId) {
        const body = { name, enabled };
        if (apiKey) body.apiKey = apiKey;
        res = await api('/upstreams/' + encodeURIComponent(pid) + '/connections/' + encodeURIComponent(connectionEditing.connectionId), {
          method: 'PATCH', body: JSON.stringify(body)
        });
      } else {
        if (!apiKey) { toast(t('upstreams.connApiKeyRequired'), 'error'); return; }
        res = await api('/upstreams/' + encodeURIComponent(pid) + '/connections', {
          method: 'POST', body: JSON.stringify({ name, apiKey, enabled })
        });
      }
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) throw new Error(d.error || t('common.saveFailed'));
      toast(t('common.saved'), 'success');
      closeConnModal();
      await loadUpstreams();
    } catch (e) {
      toast((e && e.message) || t('common.saveFailed'), 'error');
    }
  }

  async function deleteConnection(pid, cid, name) {
    const ok = await confirmAction(t('upstreams.confirmDeleteConnection', name || t('upstreams.unnamed')), {
      title: t('upstreams.actionDelete'), confirmText: t('upstreams.actionDelete'), variant: 'danger'
    });
    if (!ok) return;
    try {
      const res = await api('/upstreams/' + encodeURIComponent(pid) + '/connections/' + encodeURIComponent(cid), { method: 'DELETE' });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) throw new Error(d.error || t('common.failed'));
      toast(t('upstreams.deleteSuccess'), 'success');
      await loadUpstreams();
    } catch (e) {
      toast((e && e.message) || t('common.failed'), 'error');
    }
  }

  async function toggleConnection(pid, cid, enabled) {
    try {
      const res = await api('/upstreams/' + encodeURIComponent(pid) + '/connections/' + encodeURIComponent(cid), {
        method: 'PATCH', body: JSON.stringify({ enabled })
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) throw new Error(d.error || t('common.saveFailed'));
      await loadUpstreams();
    } catch (e) {
      toast((e && e.message) || t('common.saveFailed'), 'error');
      // Roll the switch back to the server's truth. The modal owns the switch, so
      // repaint it too when it is the surface the operator is looking at.
      renderProviders();
      if (isDialogOpen('upstreamConnsListModal') && connsList.pid === pid) renderConnsListModal();
    }
  }

  async function setRoundRobin(pid, on) {
    const p = upstreamCache.providers.find(x => x.id === pid);
    if (p) p.connectionStrategy = on ? 'round_robin' : 'primary';
    try {
      await persistUpstreams();
      await loadUpstreams();
    } catch (e) {
      toast((e && e.message) || t('common.saveFailed'), 'error');
    }
  }

  // The key-pool modal's bulk actions act on what the operator can see: a search
  // narrows the list, so "everything selected" then means everything the search
  // matched, not the whole pool hidden behind the filter.
  function selectedConnectionsInView() {
    const st = connTestState(connsList.pid);
    return connsListFiltered().filter(c => !st.selected || st.selected[c.id]);
  }

  // Select All is a toggle. Rows start checked (st.selected === null means all),
  // so without a way back to zero the only route to "delete these three" is
  // unchecking the other ninety-seven.
  function toggleConnSelectAll(pid, scope) {
    const st = connTestState(pid);
    const p = upstreamCache.providers.find(x => x.id === pid);
    const list = scope === 'view' ? connsListFiltered() : providerConnections(p);
    const allOn = list.length > 0 && list.every(c => !st.selected || st.selected[c.id]);
    if (!st.selected) {
      st.selected = {};
      providerConnections(p).forEach(c => { st.selected[c.id] = true; });
    }
    list.forEach(c => { st.selected[c.id] = !allOn; });
  }

  async function deleteSelectedConnections(pid) {
    const st = connTestState(pid);
    if (st.running) { toast(t('upstreams.connBusyTesting'), 'warning'); return; }
    const p = upstreamCache.providers.find(x => x.id === pid);
    const conns = selectedConnectionsInView();
    if (!conns.length) { toast(t('upstreams.connNoneSelected'), 'warning'); return; }
    const ok = await confirmAction(
      t('upstreams.connConfirmDeleteSelected', String(conns.length), p ? (p.name || p.baseUrl || pid) : pid),
      { title: t('upstreams.connDeleteSelectedTitle'), confirmText: t('upstreams.actionDelete'), variant: 'danger' });
    if (!ok) return;
    const ids = conns.map(c => c.id);
    try {
      const res = await api('/upstreams/' + encodeURIComponent(pid) + '/connections/bulk-delete', {
        method: 'POST',
        body: JSON.stringify({ ids })
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) throw new Error(d.error || t('common.failed'));
      // Selection and test verdicts are keyed by connection id; leaving the dead
      // ones behind keeps a phantom count on the button after the reload.
      ids.forEach(id => {
        if (st.selected) delete st.selected[id];
        delete st.results[id];
      });
      toast(t('upstreams.connDeletedSelected', String(d.removed != null ? d.removed : ids.length)), 'success');
      await loadUpstreams();
    } catch (e) {
      toast((e && e.message) || t('common.failed'), 'error');
    }
  }

  function selectedConnections(pid) {
    const p = upstreamCache.providers.find(x => x.id === pid);
    const conns = providerConnections(p);
    const st = connTestState(pid);
    if (!st.selected) return conns;
    return conns.filter(c => st.selected[c.id]);
  }

  async function testConnectionsOneByOne(pid) {
    const st = connTestState(pid);
    if (st.running) return;
    const p = upstreamCache.providers.find(x => x.id === pid);
    const conns = selectedConnections(pid);
    if (!conns.length) { toast(t('upstreams.connNoneSelected'), 'warning'); return; }
    let model = st.model || (providerModels[pid] && providerModels[pid][0]) || '';
    if (!model) {
      try { await fetchProviderModelsSilently(pid); } catch (e) { /* optional */ }
      model = (providerModels[pid] && providerModels[pid][0]) || '';
    }
    if (!model) { toast(t('upstreams.connTestModelRequired'), 'error'); return; }
    st.model = model;
    st.running = true;
    st.abort = new AbortController();
    st.results = {};
    conns.forEach(c => { st.results[c.id] = { status: 'queued' }; });
    // One render at the start to show the queued rows and swap Test → Stop; each
    // result then updates only its own row plus the counter line.
    if (isDialogOpen('upstreamConnsListModal') && connsList.pid === pid) renderConnsListModal();
    for (const c of conns) {
      if (!st.running) break;
      st.results[c.id] = { status: 'testing' };
      updateConnTestLine(pid, c.id);
      try {
        const res = await api('/upstreams/' + encodeURIComponent(pid) + '/connections/' + encodeURIComponent(c.id) + '/test', {
          method: 'POST',
          body: JSON.stringify({ model }),
          signal: st.abort.signal
        });
        const d = await res.json().catch(() => ({}));
        if (d.error === 'timeout') st.results[c.id] = { status: 'timeout', latencyMs: d.latencyMs };
        else if (d.ok) st.results[c.id] = { status: 'success', latencyMs: d.latencyMs };
        // The classification travels with the verdict: which key failed is only half
        // the answer, and "was this the key or the endpoint" is the other half.
        else st.results[c.id] = {
          status: 'failed', latencyMs: d.latencyMs, http: d.status, error: d.error,
          category: d.category, kind: d.kind, message: d.message,
          path: d.path, retryAfter: d.retryAfter, retryable: d.retryable
        };
        updateConnTestLine(pid, c.id);
      } catch (e) {
        if (e && e.name === 'AbortError') {
          st.results[c.id] = { status: 'stopped' };
          break;
        }
        st.results[c.id] = { status: 'failed', error: (e && e.message) || 'error' };
      }
    }
    conns.forEach(c => {
      if (st.results[c.id] && st.results[c.id].status === 'queued') st.results[c.id] = { status: 'stopped' };
    });
    st.running = false;
    st.abort = null;
    // Final render restores the Stop → Test button and settles the counters.
    if (isDialogOpen('upstreamConnsListModal') && connsList.pid === pid) renderConnsListModal();
  }

  function stopConnectionTests(pid) {
    const st = connTestState(pid);
    st.running = false;
    if (st.abort) st.abort.abort();
  }

  function openBulkModal(pid) {
    bulkImportPid = pid;
    bulkPreview = null;
    bulkPreviewStale = false;
    bulkResolutions = {};
    if (bulkAnalyzeTimer) { clearTimeout(bulkAnalyzeTimer); bulkAnalyzeTimer = null; }
    bulkAnalyzeSeq++;
    const box = $('upstreamBulkText');
    if (box) box.value = '';
    const sum = $('upstreamBulkSummary');
    if (sum) sum.textContent = '';
    const prev = $('upstreamBulkPreview');
    if (prev) { prev.innerHTML = ''; prev.classList.remove('is-stale'); }
    syncBulkImportBtn();
    openDialog('upstreamBulkModal');
  }

  function closeBulkModal() {
    closeDialog('upstreamBulkModal');
    bulkImportPid = '';
    bulkPreview = null;
    bulkPreviewStale = false;
    bulkResolutions = {};
    if (bulkAnalyzeTimer) { clearTimeout(bulkAnalyzeTimer); bulkAnalyzeTimer = null; }
    bulkAnalyzeSeq++;
  }

  function currentBulkText() {
    const box = $('upstreamBulkText');
    return box ? (box.value || '').trim() : '';
  }

  // Import used to stay disabled until Analyze was pressed, and nothing on
  // screen said so: paste keys, click Import, nothing happens. The preview is a
  // convenience, not a prerequisite -- /connections/import re-parses the raw
  // paste server-side -- so the button is live whenever there is text. Once a
  // fresh preview exists it takes over and can veto, with a tooltip saying why;
  // while the preview is stale (mid-edit) its counts describe the old text, so
  // only the presence of text is trusted.
  function syncBulkImportBtn() {
    const imp = $('upstreamBulkImportBtn');
    if (!imp) return;
    if (currentBulkText() === '') {
      imp.disabled = true;
      imp.title = t('upstreams.bulkEmpty');
      return;
    }
    if (bulkPreview && !bulkPreviewStale && !(bulkPreview.ready > 0)) {
      imp.disabled = true;
      imp.title = t('upstreams.bulkNothingReady');
      return;
    }
    imp.disabled = false;
    imp.title = '';
  }

  // Editing the paste or switching the naming mode invalidates the table on
  // screen. Dim it rather than blanking it so the modal does not flicker on
  // every keystroke, and re-analyze once typing settles.
  function markBulkPreviewStale() {
    bulkPreviewStale = true;
    const el = $('upstreamBulkPreview');
    if (el && el.innerHTML) el.classList.add('is-stale');
  }

  function scheduleBulkAnalyze() {
    if (bulkAnalyzeTimer) clearTimeout(bulkAnalyzeTimer);
    bulkAnalyzeTimer = setTimeout(() => {
      bulkAnalyzeTimer = null;
      analyzeBulkImport(true);
    }, 350);
  }

  function bulkNaming() {
    const el = document.querySelector('input[name="upstreamBulkNaming"]:checked');
    return el ? el.value : 'first_non_key';
  }

  function renderBulkPreview() {
    const el = $('upstreamBulkPreview');
    const sum = $('upstreamBulkSummary');
    if (!el) return;
    bulkPreviewStale = false;
    el.classList.remove('is-stale');
    if (!bulkPreview) {
      el.innerHTML = '';
      if (sum) sum.textContent = '';
      syncBulkImportBtn();
      return;
    }
    if (sum) {
      sum.textContent = t('upstreams.bulkSummary',
        String(bulkPreview.ready || 0), String(bulkPreview.duplicate || 0),
        String(bulkPreview.ambiguous || 0), String(bulkPreview.invalid || 0));
    }
    const lines = Array.isArray(bulkPreview.lines) ? bulkPreview.lines : [];
    el.innerHTML = '<table class="conn-preview-table"><thead><tr>' +
      '<th>' + escapeHtml(t('upstreams.bulkColLine')) + '</th>' +
      '<th>' + escapeHtml(t('upstreams.bulkColName')) + '</th>' +
      '<th>' + escapeHtml(t('upstreams.bulkColKey')) + '</th>' +
      '<th>' + escapeHtml(t('upstreams.bulkColStatus')) + '</th>' +
      '</tr></thead><tbody>' +
      lines.map(row => {
        let status = row.status || '';
        let extra = '';
        if (status === 'ambiguous' && Array.isArray(row.candidates)) {
          extra = row.candidates.map(c =>
            '<button class="btn btn-outline btn-xs" type="button" data-bulk-col="' + escapeAttr(String(c.index)) + '" data-bulk-line="' + escapeAttr(String(row.line)) + '">' +
              escapeHtml(t('upstreams.bulkChooseCol', String(c.index + 1))) + ' ' + escapeHtml(c.masked || '') +
            '</button>'
          ).join(' ');
        }
        return '<tr class="conn-preview-' + escapeAttr(status) + '">' +
          '<td>' + escapeHtml(String(row.line || '')) + '</td>' +
          '<td>' + escapeHtml(row.name || '') + '</td>' +
          '<td class="font-mono">' + escapeHtml(row.keyMasked || '') + '</td>' +
          '<td>' + escapeHtml(t('upstreams.bulkStatus_' + status) || status) + ' ' + extra + '</td>' +
        '</tr>';
      }).join('') +
      '</tbody></table>';
    syncBulkImportBtn();
  }

  // silent is set for the automatic re-analyze that follows typing: it must not
  // fire a toast on every transient empty box or failed keystroke.
  async function analyzeBulkImport(silent) {
    if (!bulkImportPid) return;
    const text = currentBulkText();
    if (!text) {
      bulkPreview = null;
      renderBulkPreview();
      if (!silent) toast(t('upstreams.bulkEmpty'), 'error');
      return;
    }
    // Responses can land out of order once analyze runs per keystroke; only the
    // newest request may paint, or a stale table overwrites a fresh one.
    const seq = ++bulkAnalyzeSeq;
    try {
      const res = await api('/upstreams/' + encodeURIComponent(bulkImportPid) + '/connections/preview', {
        method: 'POST',
        body: JSON.stringify({
          text,
          delimiter: 'auto',
          naming: bulkNaming(),
          resolutions: Object.keys(bulkResolutions).map(line => ({ line: parseInt(line, 10), column: bulkResolutions[line] }))
        })
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) throw new Error(d.error || t('upstreams.bulkFailed'));
      if (seq !== bulkAnalyzeSeq) return;
      bulkPreview = d.preview || d;
      renderBulkPreview();
    } catch (e) {
      if (seq !== bulkAnalyzeSeq) return;
      if (!silent) toast((e && e.message) || t('upstreams.bulkFailed'), 'error');
    }
  }

  async function commitBulkImport() {
    if (!bulkImportPid) return;
    const text = currentBulkText();
    if (!text) { toast(t('upstreams.bulkEmpty'), 'error'); return; }
    try {
      const res = await api('/upstreams/' + encodeURIComponent(bulkImportPid) + '/connections/import', {
        method: 'POST',
        body: JSON.stringify({
          text,
          delimiter: 'auto',
          naming: bulkNaming(),
          resolutions: Object.keys(bulkResolutions).map(line => ({ line: parseInt(line, 10), column: bulkResolutions[line] }))
        })
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) throw new Error(d.error || t('upstreams.bulkFailed'));
      toast(t('upstreams.bulkImported', String(d.added || 0), String(d.duplicate || 0), String(d.ambiguous || 0), String(d.invalid || 0)), 'success');
      closeBulkModal();
      await loadUpstreams();
    } catch (e) {
      toast((e && e.message) || t('upstreams.bulkFailed'), 'error');
    }
  }

  async function deleteProvider(id, name) {
    const ok = await confirmAction(t('upstreams.confirmDeleteProvider', name || t('upstreams.unnamed')), {
      title: t('upstreams.actionDelete'), confirmText: t('upstreams.actionDelete'), variant: 'danger'
    });
    if (!ok) return;
    const prev = JSON.parse(JSON.stringify(upstreamCache));
    upstreamCache.providers = upstreamCache.providers.filter(x => x.id !== id);
    try {
      await persistUpstreams();
      toast(t('upstreams.deleteSuccess'), 'success');
      await loadUpstreams();
    } catch (e) {
      upstreamCache = prev;
      toast((e && e.message) || t('common.failed'), 'error');
    }
  }

  // Fetch the model list from a provider's /models endpoint (like 9router's
  // "Import from /models"). Uses the stored provider ID so the backend supplies
  // the saved API key even though the panel only ever sees a masked value.
  async function loadProviderModels(pid) {
    const p = upstreamCache.providers.find(x => x.id === pid);
    if (!p) return;
    const btn = document.querySelector('[data-upstream-action="load"][data-id="' + (window.CSS && CSS.escape ? CSS.escape(pid) : pid) + '"]');
    if (btn) { btn.disabled = true; btn.textContent = t('upstreams.loadingModels'); }
    try {
      const res = await api('/upstream-models', {
        method: 'POST',
        body: JSON.stringify({ id: pid, baseUrl: p.baseUrl, proxyURL: p.proxyURL })
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.error) throw new Error(d.error || t('upstreams.loadModelsFailed'));
      providerModels[pid] = Array.isArray(d.models) ? d.models : [];
      delete providerModelsError[pid];
      if (!providerModels[pid].length) { toast(t('upstreams.noModels'), 'warning'); return; }
      openModelsModal(pid);
    } catch (e) {
      // Record the reason, not just the empty result: this fills the same cache the
      // route editor reads, and there an empty list with no reason is exactly what
      // used to read as a broken field.
      providerModelsError[pid] = (e && e.message) || t('upstreams.loadModelsFailed');
      providerModels[pid] = [];
      toast((e && e.message) || t('upstreams.loadModelsFailed'), 'error');
    } finally {
      if (btn) { btn.disabled = false; btn.textContent = t('upstreams.loadModels'); }
    }
  }

  // Open the model-browser modal for a provider (list can be long, so it scrolls
  // and is searchable).
  function openModelsModal(pid) {
    modelsModalPid = pid;
    modelsModalSearch = '';
    const p = upstreamCache.providers.find(x => x.id === pid);
    const titleEl = $('upstreamModelsModalTitle');
    if (titleEl) titleEl.textContent = t('upstreams.modelsModalTitle', (p && (p.name || p.baseUrl)) || '');
    const search = $('upstreamModelsSearch');
    if (search) search.value = '';
    renderModelsModal();
    openDialog('upstreamModelsModal');
    if (search) setTimeout(() => search.focus(), 50);
  }

  function closeModelsModal() {
    closeDialog('upstreamModelsModal');
    modelsModalPid = '';
    modelsModalSearch = '';
  }

  // ---- Upstream probes -------------------------------------------------------
  // One probe path behind every Test button in the panel: the models browser and
  // the route editor. Both ask the same question of the same endpoint — "does this
  // provider answer for this model" — so they share the request, the result store,
  // and the way a failure is explained.
  //
  // What the server sends back is the SAME classification the forward path applies
  // to live traffic (providererr.Diagnose*), not a second opinion invented for the
  // admin panel. That is the point of showing it: "rejected" here means a real
  // request would have been rejected and NOT failed over, and "unavailable" means it
  // would have been retried on the next target. A status code alone says neither.
  function probeKey(pid, model) { return pid + '|' + model; }

  // Categories are the error boundary's internal vocabulary. The panel already ships
  // a label per PUBLIC error code for the portal, and the two are one-to-one, so
  // those strings are reused rather than translated a second time under new keys —
  // one wording per concept, in every language, however the operator arrives at it.
  const PROBE_CATEGORY_LABEL_KEYS = {
    rate_limited: 'portal.error.provider_rate_limited',
    timeout: 'portal.error.provider_timeout',
    unavailable: 'portal.error.provider_unavailable',
    rejected: 'portal.error.provider_rejected',
    error: 'portal.error.provider_error',
    canceled: 'portal.error.client_cancelled',
    internal: 'portal.error.internal_error'
  };
  function probeCategoryLabel(cat) {
    const key = PROBE_CATEGORY_LABEL_KEYS[cat];
    return key ? t(key) : String(cat || '');
  }

  // How old a verdict is. Verdicts now outlive the modal they were taken in, which is
  // the point -- but a green tick from twenty minutes ago is a different claim from one
  // from twenty seconds ago, and an operator who cannot tell them apart is better off
  // with no tick at all. Reuses the portal's own two age strings rather than inventing
  // a third wording for the same idea.
  function probeAgeLabel(at) {
    if (!at) return '';
    const secs = Math.max(0, Math.round((Date.now() - at) / 1000));
    if (secs < 60) return t('portal.secondsAgo', String(secs));
    return t('portal.minutesAgo', String(Math.round(secs / 60)));
  }

  // The one-line verdict. A failure leads with the status because that is what the
  // operator recognises, then names the classification, because two 400s can mean
  // different things to the router and only one of them ever fails over.
  function probeVerdictText(rec) {
    if (!rec) return '';
    if (rec.state === 'testing') return t('upstreams.testing');
    if (rec.state === 'ok') return '✓ ' + t('upstreams.testOk', String(rec.latencyMs || 0));
    const parts = [];
    if (rec.status) parts.push('HTTP ' + rec.status);
    if (rec.category) parts.push(probeCategoryLabel(rec.category));
    // Nothing answered and nothing classified: the transport's own word for it, which
    // for our own deadline is the literal "timeout".
    else if (rec.error) parts.push(String(rec.error).slice(0, 60));
    return '✗ ' + (parts.join(' · ') || t('upstreams.testFail'));
  }

  // Only failures get a detail panel. A green row has nothing to explain, and a
  // disclosure on every one of forty-four models is noise standing in for a service.
  function probeHasDetail(rec) { return !!rec && rec.state === 'fail'; }

  // The tooltip stays the at-a-glance version: which API shape answered, then the
  // upstream's own first words. The panel below is the full account.
  function probeVerdictTitle(rec) {
    if (!rec || rec.state === 'testing') return '';
    const bits = [];
    const age = probeAgeLabel(rec.at);
    if (age) bits.push(age);
    if (rec.path) bits.push(t('upstreams.routeTargetTestVia', rec.path));
    const msg = rec.message || rec.error || '';
    if (rec.state === 'fail' && msg) bits.push(String(msg).slice(0, 200));
    return bits.join(' — ');
  }

  // The panel. Everything here is admin-only by construction: the endpoint is behind
  // the admin password, and the body has already been through the boundary's
  // redactor, so a gateway that echoes the request back cannot put our Authorization
  // header on this page.
  function probeDetailHtml(key, rec) {
    const rows = [];
    const add = (label, value) => {
      if (value === '' || value == null) return;
      rows.push('<div class="fwd-detail-item"><span class="fwd-detail-label">' + escapeHtml(label) +
        '</span><span class="fwd-detail-value">' + value + '</span></div>');
    };
    add(t('upstreams.probeClass'), escapeHtml(probeCategoryLabel(rec.category)));
    // Whether the router would move on. This is the field that turns a verdict into a
    // decision: a retryable failure on a primary is survivable if a fallback exists,
    // and a non-retryable one will be returned to the client no matter how many
    // targets sit below it.
    add(t('upstreams.probeRetryable'), escapeHtml(t(rec.retryable ? 'forward.detailYes' : 'forward.detailNo')));
    if (rec.status) add(t('forward.detailStatus'), escapeHtml(String(rec.status)));
    // Transport kind, when nothing answered: "does not resolve" and "resolved and
    // refused the connection" are the same red row and completely different fixes.
    if (rec.kind) add(t('upstreams.probeKind'), escapeHtml(rec.kind));
    if (rec.path) add(t('upstreams.probePath'), '<span class="font-mono">' + escapeHtml(rec.path) + '</span>');
    add(t('forward.detailLatency'), escapeHtml(fwdFmtLatency(rec.latencyMs)));
    if (rec.code) add(t('forward.detailUpstreamCode'), '<span class="font-mono">' + escapeHtml(rec.code) + '</span>');
    if (rec.upstreamRequestId) {
      add(t('forward.detailUpstreamRequestId'), '<span class="font-mono">' + escapeHtml(rec.upstreamRequestId) + '</span>');
    }
    if (rec.retryAfter) add(t('forward.detailRetryAfter'), escapeHtml(rec.retryAfter));
    if (rec.at) {
      add(t('upstreams.probeAt'), escapeHtml(new Date(rec.at).toLocaleTimeString() +
        (probeAgeLabel(rec.at) ? ' · ' + probeAgeLabel(rec.at) : '')));
    }
    if (rec.message && rec.message !== rec.body) add(t('upstreams.probeMessage'), escapeHtml(rec.message));

    // The upstream's own words, verbatim (redacted, capped). This is the field that
    // answers the question a status code cannot: whether the model name, the base URL
    // or the credential is the wrong one.
    const body = rec.body || rec.message || '';
    const err = '<div class="fwd-detail-error"><div class="fwd-detail-label">' +
      escapeHtml(t('forward.detailError')) +
      (rec.truncated ? ' <span class="muted-text">(' + escapeHtml(t('forward.detailTruncated')) + ')</span>' : '') +
      '</div>' + (body
        ? '<pre class="fwd-detail-errtext">' + escapeHtml(body) + '</pre>'
        : '<p class="muted-text text-xs">' + escapeHtml(t('upstreams.probeNoBody')) + '</p>') +
      '</div>';

    return '<div class="fwd-detail-panel">' + err +
      '<div class="fwd-detail-grid">' + rows.join('') + '</div>' +
      '<div class="fwd-detail-actions"><button type="button" class="btn btn-outline btn-sm"' +
      ' data-probe-copy="' + escapeAttr(key) + '"><i class="fa-solid fa-copy" aria-hidden="true"></i>' +
      '<span class="btn-text">' + escapeHtml(t('forward.detailCopy')) + '</span></button></div></div>';
  }

  // Paint one verdict into every slot aiming at that pair WITHOUT re-rendering the
  // list: a probe can land while the operator is typing in a sibling field, and a
  // full re-render would take the caret with it. Both lists therefore ship their
  // slots empty and let this fill them, which is also what restores results after an
  // unrelated re-render.
  function paintProbe(key) {
    const rec = providerProbes[key];
    const sel = '="' + cssEscape(key) + '"]';
    const has = probeHasDetail(rec);
    const open = has && !!probeDetailOpen[key];
    qsa('[data-probe-for' + sel).forEach(el => {
      el.textContent = probeVerdictText(rec);
      el.style.color = !rec ? '' : rec.state === 'ok' ? 'var(--success, #22c55e)'
        : rec.state === 'fail' ? 'var(--danger, #ef4444)' : '';
      el.title = probeVerdictTitle(rec);
    });
    qsa('[data-probe-why' + sel).forEach(btn => {
      btn.hidden = !has;
      btn.setAttribute('aria-expanded', open ? 'true' : 'false');
      btn.textContent = t(open ? 'upstreams.probeWhyHide' : 'upstreams.probeWhy');
    });
    qsa('[data-probe-detail-for' + sel).forEach(host => {
      // Built on expand, not on every paint: a forty-four model list would otherwise
      // carry forty-four hidden panels nobody asked to read.
      host.innerHTML = open ? probeDetailHtml(key, rec) : '';
      host.hidden = !open;
    });
  }

  function toggleProbeDetail(key) {
    if (probeDetailOpen[key]) delete probeDetailOpen[key];
    else probeDetailOpen[key] = true;
    paintProbe(key);
  }

  // Re-apply every known verdict. Called at the end of a list render, since the rows
  // ship their slots empty.
  function repaintProbes() { Object.keys(providerProbes).forEach(paintProbe); }

  // Send the one-token probe and record the verdict. pid/model identify the pair;
  // creds are resolved server-side from the provider id, so the masked key the admin
  // UI holds is not a problem.
  //
  // seq guards against a slower earlier probe overwriting a later one on the same
  // pair — two clicks on Test, or a click in the models browser while the route
  // editor is probing the same target.
  let probeSeq = 0;
  async function runProbe(pid, model) {
    const key = probeKey(pid, model);
    const p = upstreamCache.providers.find(x => x.id === pid);
    const seq = ++probeSeq;
    providerProbes[key] = { state: 'testing', seq: seq, at: Date.now() };
    // A stale panel under a fresh probe would describe the previous answer as if it
    // were this one.
    delete probeDetailOpen[key];
    paintProbe(key);
    let rec;
    try {
      const res = await api('/upstream-test', {
        method: 'POST',
        body: JSON.stringify({ id: pid, baseUrl: p ? p.baseUrl : '', proxyURL: p ? p.proxyURL : '', model })
      });
      const d = await res.json().catch(() => ({}));
      rec = {
        state: d.ok ? 'ok' : 'fail',
        at: Date.now(),
        seq: seq,
        status: d.status || 0,
        latencyMs: d.latencyMs || 0,
        // Which API answered. A target that only speaks one of the two shapes still
        // forwards fine for the clients that use it, so the path is information and
        // not a footnote.
        path: d.path || '',
        category: d.category || '',
        kind: d.kind || '',
        code: d.code || '',
        message: d.message || '',
        body: d.error || '',
        upstreamRequestId: d.upstreamRequestId || '',
        retryAfter: d.retryAfter || '',
        retryable: !!d.retryable,
        truncated: !!d.truncated,
        // A non-2xx with no HTTP status never reached the upstream at all. The panel
        // reads differently for those, so the distinction is kept rather than inferred.
        error: d.ok ? '' : (d.error || d.message || '')
      };
    } catch (e) {
      // The gateway itself did not answer (offline, session expired). Classify it as
      // ours rather than blaming the upstream for a request that never left.
      rec = {
        state: 'fail', at: Date.now(), seq: seq, status: 0, latencyMs: 0,
        category: 'internal', retryable: false,
        body: (e && e.message) || t('common.failed'),
        error: (e && e.message) || t('common.failed')
      };
    }
    // A newer probe on this pair has already answered; this one is history.
    if (providerProbes[key] && providerProbes[key].seq > seq) return providerProbes[key];
    providerProbes[key] = rec;
    paintProbe(key);
    return rec;
  }

  // Open the route modal prefilled from a fetched model (one-click route creation).
  // The browsed provider becomes the primary target, and the model name is used
  // on both sides: it is what the client will send and what that provider expects.
  function makeRouteFromModel(pid, model) {
    closeModelsModal();
    routeEditingId = '';
    $('modelRouteModalTitle').textContent = t('upstreams.routeModalCreate');
    $('routeForm_model').value = model;
    $('routeForm_enabled').checked = true;
    routeTargetDraft = [{ upstreamId: pid, targetModel: '', priority: 0, weight: 1, enabled: true }];
    renderRouteTargets();
    populateClientModelDatalist();
    openDialog('modelRouteModal');
  }

  // Fetch the model names this kiro-go instance serves (public /v1/models, no auth).
  async function loadKiroGoModels() {
    try {
      const res = await fetch('/v1/models', { headers: { 'Accept': 'application/json' } });
      if (!res.ok) return;
      const d = await res.json().catch(() => ({}));
      const arr = Array.isArray(d.data) ? d.data : [];
      kiroGoModels = arr.map(m => (m && (m.id || m.name)) || '').filter(Boolean);
    } catch (e) { /* suggestions only; ignore failures */ }
  }

  // Fill the Client Model datalist with the models this kiro-go instance serves.
  // These are the names clients send; the field stays free-text and optional.
  function populateClientModelDatalist() {
    const dl = $('routeClientModelList');
    if (!dl) return;
    dl.innerHTML = kiroGoModels.map(m => '<option value="' + escapeAttr(m) + '"></option>').join('');
  }

  // routeProviderOptions returns the selectable targets (configured upstreams plus
  // the Kiro pool) with labels made UNIQUE. A searchable text field maps a chosen
  // label back to exactly one id, so duplicate provider names (allowed in config)
  // must be disambiguated with a short id suffix or the mapping would be ambiguous.
  function routeProviderOptions() {
    const out = (upstreamCache.providers || []).map(p => ({
      id: p.id || '',
      label: p.name || p.baseUrl || p.id || ''
    }));
    out.push({ id: KIRO_POOL_ID, label: t('upstreams.kiroPoolTarget') });
    const counts = {};
    out.forEach(o => { counts[o.label] = (counts[o.label] || 0) + 1; });
    out.forEach(o => {
      if (counts[o.label] > 1) o.label = o.label + ' (' + String(o.id).slice(0, 6) + ')';
    });
    return out;
  }

  function routeProviderLabel(id) {
    const o = routeProviderOptions().find(x => x.id === id);
    return o ? o.label : '';
  }

  // The row's provider picker. data-search="true" pins the filter box on rather
  // than leaving it to the option-count threshold, so it is there from the first
  // provider — the box is the whole point of this control.
  //
  // A target whose provider is gone (deleted while the route kept pointing at it)
  // gets a synthetic option for its own id. Without one the select would fall back
  // to its first option and SILENTLY re-aim the target at an unrelated provider on
  // the next save; instead the row names the dead id and says so.
  function providerSelectHTML(tg, i) {
    const opts = routeProviderOptions();
    const current = tg.upstreamId || '';
    const known = opts.some(o => o.id === current);
    let html = '<select data-target-field="upstreamProvider" data-index="' + i + '" data-search="true"' +
      ' aria-label="' + escapeAttr(t('upstreams.routeTargetProviderLabel')) + '">';
    if (!current) {
      html += '<option value="" selected>' + escapeHtml(t('upstreams.routeTargetProviderPick')) + '</option>';
    }
    if (current && !known) {
      html += '<option value="' + escapeAttr(current) + '" selected>' +
        escapeHtml(t('upstreams.routeTargetProviderMissing', current)) + '</option>';
    }
    opts.forEach(o => {
      html += '<option value="' + escapeAttr(o.id) + '"' + (o.id === current ? ' selected' : '') + '>' +
        escapeHtml(o.label) + '</option>';
    });
    return html + '</select>';
  }

  // Focus survives a re-render of the target list. The list is rebuilt wholesale
  // (innerHTML) for reasons that are not always the operator's doing — a provider's
  // model list landing from a background fetch rebuilds it too — so without this a
  // half-typed model name loses its caret, and picking a provider drops focus to
  // <body> with Tab restarting at the top of the modal.
  function captureTargetListFocus(box) {
    const active = document.activeElement;
    if (!active || !box.contains(active)) return null;
    const row = active.closest('[data-target-index]');
    if (!row) return null;
    const snap = {
      index: row.dataset.targetIndex,
      // Anything inside the provider popover (trigger, filter box, an option) comes
      // back as the trigger: the popover itself does not survive the rebuild.
      inSelect: !!active.closest('.custom-select'),
      field: active.dataset.targetField || null,
      // The reorder controls are the keyboard path to what dragging does, so they
      // have to survive the re-render they themselves cause. Snapshotting only the
      // FIELDS meant focus fell to <body> after every arrow press -- and in a dialog
      // with a focus trap that sends the next Tab back to the top of the modal, so
      // moving a row two slots meant tabbing all the way down again between presses.
      action: active.dataset.targetAction || null,
      // The position editor deliberately is not a data-target-field (it must never
      // write into the draft), so it needs its own handle here or a background
      // re-render would close it mid-typing.
      jump: !!active.dataset.targetJump,
      // Focus can also sit on the row itself, which is where a keyboard reorder leaves
      // it once the button it was on goes disabled -- and where Alt+Arrow is pressed
      // from next. Without this the FIRST keyboard move would restore nothing and the
      // second would have nowhere to act from.
      self: active === row,
      start: null,
      end: null
    };
    // selectionStart throws on input types that have no text selection (number).
    try { snap.start = active.selectionStart; snap.end = active.selectionEnd; } catch (e) { /* not a text field */ }
    return snap;
  }

  function restoreTargetListFocus(box, snap) {
    if (!snap) return;
    const row = box.querySelector('[data-target-index="' + snap.index + '"]');
    if (!row) return;
    let el = snap.inSelect
      ? row.querySelector('.custom-select-trigger')
      : (snap.jump
        ? row.querySelector('[data-target-jump]')
        : (snap.field
          ? row.querySelector('[data-target-field="' + snap.field + '"]')
          : (snap.action ? row.querySelector('[data-target-action="' + snap.action + '"]') : null)));
    // The control that was used can be gone or disabled at the row's new home: "move
    // to top" disables its own button by succeeding, and a committed jump removes the
    // input it was typed into. Fall back to the row, which carries tabindex="-1" for
    // exactly this, so the keyboard path continues from where the operator is looking
    // instead of from <body>.
    if (el && el.disabled) el = null;
    if (!el && (snap.action || snap.jump || snap.self)) el = row;
    if (!el) return;
    el.focus({ preventScroll: true });
    if (snap.start !== null && typeof el.setSelectionRange === 'function') {
      try { el.setSelectionRange(snap.start, snap.end); } catch (e) { /* not selectable */ }
    }
  }

  // The note under a row's model field. The field itself stays free text — any name
  // the upstream accepts is valid, including ones its /models never lists — so this
  // reports the state of the SUGGESTIONS. It exists because an empty dropdown was
  // indistinguishable from a broken one: half the providers here answer /models with
  // 401, and the fetch failure was swallowed.
  function targetModelNoteHTML(tg, i) {
    const pid = tg.upstreamId;
    if (!pid || pid === KIRO_POOL_ID) return '';
    // A target pointing at a deleted provider has nothing to fetch from; the select
    // above already says the provider is gone, so stay quiet rather than reporting a
    // model list that can never load.
    if (!upstreamCache.providers.some(p => p.id === pid)) return '';
    const models = providerModels[pid];
    // undefined means "not fetched yet": renderRouteTargets kicks the fetch off right
    // after painting this note, so it is about to be loading — reporting it as such
    // here avoids a render pass whose only job is to flip this one label.
    if (providerModelsLoading[pid] || models === undefined) {
      return '<span class="route-target-model-note text-xs muted-text">' +
        '<i class="fa-solid fa-circle-notch fa-spin" aria-hidden="true"></i>' +
        escapeHtml(t('upstreams.routeTargetModelsLoading')) + '</span>';
    }
    const err = providerModelsError[pid];
    const retry = '<button class="btn btn-ghost btn-xs" type="button" data-target-action="reload-models"' +
      ' data-index="' + i + '">' + escapeHtml(t('upstreams.routeTargetModelsRetry')) + '</button>';
    if (err) {
      return '<span class="route-target-model-note text-xs muted-text">' +
        '<i class="fa-solid fa-triangle-exclamation" aria-hidden="true" style="color:#f59e0b;"></i>' +
        '<span title="' + escapeAttr(t('upstreams.routeTargetModelsFailedHint', err)) + '">' +
          escapeHtml(t('upstreams.routeTargetModelsFailed')) + '</span>' + retry + '</span>';
    }
    if (Array.isArray(models) && !models.length) {
      return '<span class="route-target-model-note text-xs muted-text">' +
        escapeHtml(t('upstreams.routeTargetModelsEmpty')) + retry + '</span>';
    }
    if (Array.isArray(models) && models.length) {
      return '<span class="route-target-model-note text-xs muted-text">' +
        escapeHtml(t('upstreams.routeTargetModelsCount', String(models.length))) + '</span>';
    }
    return '';
  }

  // targetModelOptionsHTML builds the <option>s for one row's model datalist from
  // the row provider's fetched model list.
  function targetModelOptionsHTML(pid) {
    const opts = (providerModels[pid] || []).filter(Boolean);
    return opts.map(m => '<option value="' + escapeAttr(m) + '"></option>').join('');
  }

  // ensureProviderModels kicks a quiet fetch of a provider's model list (no modal)
  // the first time it is needed, so each row's model dropdown fills in on its own.
  function ensureProviderModels(pid) {
    if (!pid || pid === KIRO_POOL_ID) return;
    if (providerModels[pid] === undefined && !providerModelsLoading[pid]) {
      fetchProviderModelsSilently(pid);
    }
  }

  // Fetch a provider's model list without opening the browser modal. Populates the
  // providerModels cache and re-renders the route targets so the matching row's
  // model dropdown fills in. A failure is recorded rather than swallowed: the
  // suggestions are optional, but "we could not read this provider's /models" is
  // exactly what the row has to be able to say (see targetModelNoteHTML).
  async function fetchProviderModelsSilently(pid) {
    const p = upstreamCache.providers.find(x => x.id === pid);
    if (!p) return;
    providerModelsLoading[pid] = true;
    delete providerModelsError[pid];
    try {
      const res = await api('/upstream-models', {
        method: 'POST',
        body: JSON.stringify({ id: pid, baseUrl: p.baseUrl, proxyURL: p.proxyURL })
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.error) {
        providerModelsError[pid] = String(d.error || ('http ' + res.status));
        providerModels[pid] = [];
      } else {
        providerModels[pid] = Array.isArray(d.models) ? d.models : [];
      }
    } catch (e) {
      providerModelsError[pid] = (e && e.message) || t('upstreams.loadModelsFailed');
      providerModels[pid] = [];
    } finally {
      providerModelsLoading[pid] = false;
      // Refresh the open route modal so the row(s) targeting this provider show
      // the freshly fetched models. Guarded so this is a no-op when closed.
      if (isDialogOpen('modelRouteModal') && routeTargetDraft.length) renderRouteTargets();
    }
  }

  // Drop the cached list (and any recorded failure) and fetch again. ensureProviderModels
  // only fetches when the cache entry is undefined, which is what keeps a failed
  // provider from being retried on every render — so a retry has to clear it first.
  function reloadProviderModels(pid) {
    if (!pid || pid === KIRO_POOL_ID) return;
    delete providerModels[pid];
    delete providerModelsError[pid];
    fetchProviderModelsSilently(pid);
  }

  function openRouteModal(entry) {
    routeEditingId = entry ? (entry.id || '') : '';
    $('modelRouteModalTitle').textContent = t(routeEditingId ? 'upstreams.routeModalEdit' : 'upstreams.routeModalCreate');
    $('routeForm_model').value = entry ? (entry.model || '') : '';
    $('routeForm_enabled').checked = entry ? !!entry.enabled : true;
    // draftFromTargets copies as it derives sameTier, so Cancel discards target
    // edits; the cache is only touched on save.
    //
    // Probe verdicts are deliberately NOT cleared here (they used to be). They
    // describe a provider+model pair, not this editing session, so a target tested
    // from the models browser a moment ago is still tested — and each verdict carries
    // its own timestamp, so age is shown rather than assumed. Only the expanded
    // detail panels are collapsed, since those are about reading one failure.
    probeDetailOpen = {};
    routeTargetDraft = entry ? draftFromTargets(routeTargets(entry)) : [newRouteTarget()];
    if (!routeTargetDraft.length) routeTargetDraft = [newRouteTarget()];
    // A stored route can carry a pool target sharing a tier — written by an older
    // build, or by hand. Normalize on load so the badges describe the routing the
    // resolver will actually perform rather than the stale config.
    normalizeDraftTiers();
    // Per-visit, like the draft itself: a box still holding the last route's term
    // would open this chain with rows already elided. Same for the state axis -- a
    // leftover "disabled" would open the next chain looking like it had two rows.
    routeTargetSearch = '';
    routeTargetStateFilter = '';
    clearRouteTargetFilterKeep();
    const targetSearchBox = $('routeTargetSearch');
    if (targetSearchBox) targetSearchBox.value = '';
    const targetStateBox = $('routeTargetStateFilter');
    if (targetStateBox) targetStateBox.value = '';
    // Both are transient view state about the chain being edited, so neither may leak
    // into the next one: an open position editor on row 9 of a chain that no longer has
    // a row 9, or a flash pointing at a row this route never had.
    routeTargetJumpAt = -1;
    routeTargetMovedTo = -1;
    renderRouteTargets();
    populateClientModelDatalist();
    openDialog('modelRouteModal');
  }

  // newRouteTarget defaults to the first provider: with one configured provider
  // (the common case) the operator never has to touch the select.
  //
  // With NO providers it defaults to the Kiro pool rather than to an empty id.
  // submitRouteModal drops targets with a blank upstreamId, so an empty default
  // would make the row silently vanish on save; the pool is always available and
  // is the only destination that needs no configuration at all.
  function newRouteTarget() {
    const first = upstreamCache.providers[0];
    return {
      upstreamId: (first && first.id) || KIRO_POOL_ID,
      targetModel: '', priority: 0, weight: 1, enabled: true, hidden: false, sameTier: false
    };
  }

  // draftFromTargets rebuilds the editable draft from stored targets, deriving
  // each row's sameTier flag from whether it repeats the previous row's priority.
  // Storage keeps explicit priority numbers; the UI shows tier membership. This is
  // the inverse of the numbering done in submitRouteModal, so an edit round-trip
  // preserves tiers instead of flattening them.
  function draftFromTargets(targets) {
    return targets.map((tg, i) => {
      const prev = targets[i - 1];
      return {
        upstreamId: tg.upstreamId || '',
        targetModel: tg.targetModel || '',
        priority: tg.priority || 0,
        weight: tg.weight > 0 ? tg.weight : 1,
        enabled: tg.enabled !== false,
        hidden: !!tg.hidden,
        sameTier: !!prev && (prev.priority || 0) === (tg.priority || 0)
      };
    });
  }

  // The first row opens the first tier by definition. A stale sameTier there
  // would make draftTierNumbers start counting at 1 and mislabel every badge, so
  // every structural change funnels through this.
  //
  // It also enforces that the Kiro pool never shares a tier. Reaching a pool
  // target ends the upstream walk, so a tier containing both the pool and an
  // upstream is not a thing the router can honor: the resolver holds the sentinel
  // at the end of its tier (config/route_resolve.go), which means a shared tier
  // silently means something different from what the badges show. Rather than
  // render a state the backend reinterprets, the pool always opens its own tier —
  // both the pool row itself and the row below it, which would otherwise join the
  // pool's tier.
  function normalizeDraftTiers() {
    if (!routeTargetDraft.length) return;
    routeTargetDraft[0].sameTier = false;
    routeTargetDraft.forEach((tg, i) => {
      if (i === 0) return;
      const prev = routeTargetDraft[i - 1];
      if (tg.upstreamId === KIRO_POOL_ID || prev.upstreamId === KIRO_POOL_ID) {
        tg.sameTier = false;
      }
    });
  }

  // The active filter term, or '' when there is none. Gated on the row count as
  // well as the box: a term left in a hidden box (rows removed until the list fell
  // under the threshold) must not keep filtering a list whose box is gone.
  function routeTargetFilterKeyword() {
    if (routeTargetDraft.length < ROUTE_TARGET_LONG_CHAIN) return '';
    return routeTargetSearch.trim().toLowerCase();
  }

  // The state axis, under the same row-count gate and for the same reason: the
  // control is hidden below the threshold, so a value left in it must stop applying
  // with it. Returns '' when either state is acceptable.
  function routeTargetStateTerm() {
    if (routeTargetDraft.length < ROUTE_TARGET_LONG_CHAIN) return '';
    return routeTargetStateFilter === 'enabled' || routeTargetStateFilter === 'disabled'
      ? routeTargetStateFilter : '';
  }

  // Whether ANY filter is narrowing the list. This is what the structural controls
  // read: elision is what makes "the row above" ambiguous, and it does not matter
  // which axis caused it.
  function routeTargetFilterActive() {
    return !!routeTargetFilterKeyword() || !!routeTargetStateTerm();
  }

  // Matched on what names the destination on the row: the label the provider picker
  // shows, the raw upstream id — the only handle a target left pointing at a deleted
  // provider still has — and the model the row rewrites to.
  function routeTargetMatchesSearch(tg, kw) {
    if (!kw) return true;
    return (routeProviderLabel(tg.upstreamId) || '').toLowerCase().includes(kw) ||
      (tg.upstreamId || '').toLowerCase().includes(kw) ||
      (tg.targetModel || '').toLowerCase().includes(kw);
  }

  // How the active filter reads back to the operator, for the empty-result message.
  // Both axes in one phrase when both are set: they are ANDed, so naming only one
  // would describe a filter that is not the one in force.
  function routeTargetFilterDescription(kw, state) {
    const stateLabel = state === 'enabled' ? t('upstreams.routeTargetStateEnabled')
      : state === 'disabled' ? t('upstreams.routeTargetStateDisabled') : '';
    const term = routeTargetSearch.trim();
    if (kw && stateLabel) return t('upstreams.routeTargetFilterBoth', term, stateLabel);
    if (stateLabel) return stateLabel;
    return term;
  }

  // The two axes are ANDed: each one narrows what the other left. `enabled` is
  // absent-means-true throughout the draft (newRouteTarget sets it, but a route
  // written by an older build or by hand may omit it), so the test is written the
  // same way the row's own switch and the save path write it -- `!== false`.
  function routeTargetMatchesFilters(tg, kw, state) {
    if (!routeTargetMatchesSearch(tg, kw)) return false;
    if (state === 'enabled') return tg.enabled !== false;
    if (state === 'disabled') return tg.enabled === false;
    return true;
  }

  // Clear the keep-set. Called whenever holding an index would be wrong: the filter
  // moved (the operator is asking a new question), or the draft shifted under it.
  function clearRouteTargetFilterKeep() { routeTargetFilterKeep = {}; }

  // renderedTargetIndexes is the draft filtered down to the rows the operator can
  // actually see: hidden rows drop out of it while their run is collapsed.
  // Everything that means "the row above/below" reads this rather than the raw
  // draft — otherwise the ↑ next to a visible row would swap it with an invisible
  // one and read as a button that does nothing.
  function renderedTargetIndexes() {
    const out = [];
    routeTargetDraft.forEach((tg, i) => {
      if (showHiddenRouteTargets || !tg.hidden) out.push(i);
    });
    return out;
  }

  // moveRenderedRow backs the ↑/↓ buttons, which are also the keyboard-accessible
  // path to what dragging does. dir is -1 (up) or +1 (down) counted in RENDERED
  // positions, so one press always moves the row exactly one visible slot,
  // stepping over a whole collapsed run when that is what sits between. Returns
  // whether anything moved.
  function moveRenderedRow(from, dir) {
    const order = renderedTargetIndexes();
    const at = order.indexOf(from);
    if (at < 0) return false;
    const neighbour = order[at + dir];
    if (neighbour === undefined) return false;
    // moveDraftRow takes a gap index: moving up lands in the neighbour's slot, moving
    // down lands just past it. Tiers look after themselves there -- a press that
    // exchanges two rows of one tier leaves that tier alone, and one that carries a row
    // out of its tier hands the tier to whoever is left.
    return moveDraftRow(from, dir > 0 ? neighbour + 1 : neighbour);
  }

  // moveDraftRow relocates one row to an insertion slot, as produced by a drop.
  // insertAt is a gap index (0 == above the first row), so dropping either side
  // of the row's own position is a no-op. Returns whether anything moved.
  //
  // What travels with the row is its TIER IDENTITY, captured before anything shifts.
  // Afterwards a row shares a tier with the row above it exactly when the two were in
  // the same tier already, which is the one rule that keeps a move from rewriting rows
  // nobody touched. sameTier is stored per row as "joins the row above", and that phrase
  // changes meaning under the row it describes: restoring the flags by POSITION -- what
  // this did before -- kept the boundaries still while the rows slid past them, so
  // dragging the last target to the top would pair it with the old primary and separate
  // that primary from the partner it had been splitting traffic with. Two silent changes
  // to the routing, from a gesture that only claimed to move one row.
  //
  // The consequences of carrying identity instead:
  //   - a tier survives a move that leaves it contiguous, wherever the row landed;
  //   - reordering rows WITHIN one tier is free, since order inside a tier is only
  //     reading order (the split is by weight);
  //   - a row that leaves a tier it opened hands the tier to the member below it,
  //     rather than leaving that member to be adopted by whoever moved in;
  //   - a row that lands between two members of a tier splits it instead of joining it.
  //     Nothing in a drop says "join this tier", and quietly enrolling a target into a
  //     live weighted split is the more expensive guess to get wrong.
  function moveDraftRow(from, insertAt) {
    if (!routeTargetDraft[from]) return false;
    if (insertAt === from || insertAt === from + 1) return false;
    const groups = draftTierNumbers();
    const row = routeTargetDraft.splice(from, 1)[0];
    const group = groups.splice(from, 1)[0];
    const landed = insertAt > from ? insertAt - 1 : insertAt;
    routeTargetDraft.splice(landed, 0, row);
    groups.splice(landed, 0, group);
    routeTargetDraft.forEach((tg, i) => { tg.sameTier = i > 0 && groups[i] === groups[i - 1]; });
    // The pool's own tier rule, and the first row's, are enforced on the way out: this
    // reassigns every flag, so a state normalizeDraftTiers forbids must not survive it.
    normalizeDraftTiers();
    // Every move funnels through here, so this is the one place that knows where the
    // row ended up; the render that follows reads it for focus and for the flash.
    routeTargetMovedTo = landed;
    // Any move renumbers the rows between the two slots, so a position editor left open
    // on one of them now points at a different target. Close it rather than let it
    // rewrite a row nobody aimed at.
    routeTargetJumpAt = -1;
    return true;
  }

  // "Make this the primary" is the reorder a long chain actually gets asked for, and
  // unlike the arrows it names an absolute slot instead of a neighbour -- which is why
  // it stays available while the list is filtered: position 0 is position 0 in every
  // rendering, so nothing about it depends on the adjacency a filter hides.
  //
  // It means SOLE primary, which moveDraftRow's tier-identity rule delivers on its own:
  // the arriving row was in nobody else's tier, so it opens its own, and the old primary
  // is not adopted into it. A primary tier two providers were splitting stays a pair one
  // tier further down instead of being broken up by a promotion aimed at neither.
  function promoteTargetToTop(from) {
    if (from <= 0 || !routeTargetDraft[from]) return false;
    return moveDraftRow(from, 0);
  }

  // Move a row to the 1-based position typed into its chip. Returns 'moved', 'same' or
  // 'range', so the caller can tell "already there" from "that is not a position" and
  // say which. Positions count the WHOLE chain, hidden rows included: they are still
  // targets the router walks, and the chips on screen carry the same numbering.
  function moveTargetToPosition(from, pos1) {
    if (!routeTargetDraft[from] || isNaN(pos1)) return 'range';
    const to = Math.round(pos1) - 1;
    if (to < 0 || to >= routeTargetDraft.length) return 'range';
    if (to === from) return 'same';
    // moveDraftRow takes a GAP index, and lifting the row out first shifts everything
    // below it up by one, so landing further down the chain aims one gap past the
    // position asked for.
    return moveDraftRow(from, to > from ? to + 1 : to) ? 'moved' : 'same';
  }

  // draftTierNumbers returns each draft row's tier index, using the same rule as
  // submitRouteModal so the badges always describe what will actually be saved.
  function draftTierNumbers() {
    let tier = -1;
    return routeTargetDraft.map((tg, i) => {
      if (i === 0 || !tg.sameTier) tier++;
      return tier;
    });
  }

  // The box appears with the chain that needs it and goes away again when rows are
  // removed. routeTargetFilterKeyword applies the same threshold, so a term left
  // behind in a box that has just disappeared cannot keep filtering the list.
  function syncRouteTargetSearchRow(shown, total) {
    const row = $('routeTargetSearchRow');
    if (row) row.hidden = total < ROUTE_TARGET_LONG_CHAIN;
    // The select is a control the operator can leave set, so keep the DOM in step with
    // the state: the list is rebuilt wholesale by things nobody clicked, and the enhanced
    // custom-select reads its value from the native element it wraps.
    const state = $('routeTargetStateFilter');
    if (state && state.value !== routeTargetStateFilter) {
      state.value = routeTargetStateFilter;
      refreshCustomSelects(row || document);
    }
    const count = $('routeTargetSearchCount');
    if (count) {
      // Shown-of-total whenever EITHER axis is narrowing. Without this a state-only
      // filter would elide rows with no count beside it, which is the one case where
      // the operator cannot tell a filtered list from a short one.
      count.textContent = routeTargetFilterActive()
        ? t('upstreams.routeTargetSearchCount', String(shown), String(total))
        : '';
    }
  }

  // Scroll the row that just moved into view and flash it. Both halves matter in a
  // modal that scrolls: a promoted row leaves the viewport entirely, and a row that
  // lands next to a collapsed run arrives somewhere the eye was not. The class is
  // re-applied after forcing a reflow, or a second move while the first animation is
  // still running would not blink at all.
  function flashMovedTarget(box, index) {
    const row = box.querySelector('[data-target-index="' + index + '"]');
    if (!row) return;
    row.classList.remove('is-just-moved');
    void row.offsetWidth;
    row.classList.add('is-just-moved');
    // Instant, not smooth: holding Alt+Up walks the row up a slot at a time, and a
    // smooth scroll per press would still be animating when the next one lands.
    row.scrollIntoView({ block: 'nearest' });
  }

  // Renders the draft target list. Tiers, not raw positions, carry the meaning:
  // consecutive rows can share a tier, and rows in the same tier split traffic by
  // weight instead of acting as each other's fallback. Reordering is still the
  // "switch provider" gesture; the tier toggle is what makes weight usable.
  function renderRouteTargets() {
    const box = $('routeTargetsList');
    if (!box) return;
    const focusSnap = captureTargetListFocus(box);
    // A move landed in this tick. The snapshot above is keyed by the SLOT the focused
    // control sat in, which the row has just left, so point it at where the row went.
    const movedTo = routeTargetMovedTo;
    routeTargetMovedTo = -1;
    if (movedTo >= 0 && focusSnap) focusSnap.index = String(movedTo);
    const tiers = draftTierNumbers();
    // A tier with more than one member is the only case where weight does
    // anything, so the weight input is enabled exactly there.
    const tierSizes = {};
    tiers.forEach(n => { tierSizes[n] = (tierSizes[n] || 0) + 1; });
    // Reaching a pool target ends the upstream walk (proxy/upstream_forward.go
    // returns false there and the request falls through to the account pool), so
    // every row below the first one is unreachable. Rows are not dropped for it —
    // moving the pool row back down revives them — but they are marked, because a
    // silently dead target is worse than a visibly dead one.
    const poolRow = routeTargetDraft.findIndex(tg => tg.upstreamId === KIRO_POOL_ID);
    // Rendered order drives the ↑/↓ enabled state below; it equals the draft while
    // hidden rows are expanded.
    const rendered = renderedTargetIndexes();
    const renderedAt = {};
    rendered.forEach((idx, pos) => { renderedAt[idx] = pos; });
    // The filter never removes a row from the DRAFT, only from the rendering: the
    // order of this list IS the routing, so nothing about being filtered may change
    // what a save writes.
    const longChain = routeTargetDraft.length >= ROUTE_TARGET_LONG_CHAIN;
    const kw = routeTargetFilterKeyword();
    const stateTerm = routeTargetStateTerm();
    // `filtering` stands in for "rows are elided" everywhere below. Either axis does
    // that, and the consequences -- inert reordering, a static position chip, a run
    // marker in place of the rows -- follow from the elision, not from which control
    // caused it.
    const filtering = !!kw || !!stateTerm;
    // A row the operator just edited out of the filter stays put (see
    // routeTargetFilterKeep). It counts as shown, because it IS shown -- a count that
    // said 2 next to three rendered rows would be the more confusing of the two.
    const matched = routeTargetDraft.map((tg, i) =>
      routeTargetMatchesFilters(tg, kw, stateTerm) || (filtering && !!routeTargetFilterKeep[i]));
    const matchCount = matched.filter(Boolean).length;
    // Reordering is off while a filter is in force. Position carries the meaning
    // here — "same tier as above" is defined against the row directly above, and the
    // pool's end-of-chain rule against everything below it — so once rows are elided
    // the row above ON SCREEN is no longer the row above IN THE CHAIN. Rather than
    // let a drag or an arrow land somewhere the operator did not aim, the structural
    // controls say why they are inert while every content field stays editable.
    const lockedHint = filtering ? t('upstreams.routeTargetReorderFiltered') : '';
    // The marker names what stands behind it: how many targets, how many of those
    // are still enabled — the case where "out of sight" is easiest to misread as
    // "off" — and, in the tooltip, which providers. That tooltip is also what
    // explains an "unreachable" badge whose cause (a Kiro Pool row) is hidden.
    const hiddenRunMarker = (start, end) => {
      const run = routeTargetDraft.slice(start, end);
      const live = run.filter(tg => tg.enabled !== false).length;
      // "Which target serves this route" is the question the editor exists to
      // answer, so a run that swallowed the top tier has to say so — otherwise
      // collapsing (or reordering across a collapsed run) leaves the primary
      // invisible with nothing on screen admitting it.
      let hasPrimary = false;
      for (let j = start; j < end; j++) {
        if (tiers[j] === 0) hasPrimary = true;
      }
      const label = t('upstreams.routeTargetHiddenRun', String(run.length)) +
        (live ? ' · ' + t('upstreams.routeTargetHiddenLiveCount', String(live)) : '') +
        (hasPrimary ? ' · ' + t('upstreams.routeTargetHiddenPrimary') : '');
      const action = showHiddenRouteTargets
        ? t('upstreams.routeTargetHiddenCollapse')
        : t('upstreams.routeTargetHiddenShow');
      const names = run.map(tg => routeProviderLabel(tg.upstreamId) || tg.upstreamId).join(', ');
      return '<button class="route-target-hidden-run" type="button" data-target-toggle-hidden="1"' +
        ' aria-expanded="' + (showHiddenRouteTargets ? 'true' : 'false') + '"' +
        ' title="' + escapeAttr(t('upstreams.routeTargetHiddenNames', names)) + '">' +
        '<span>' + escapeHtml(label) + '</span>' +
        '<span class="route-target-hidden-run-action">' + escapeHtml(action) + '</span>' +
      '</button>';
    };
    // A run of rows the filter did not match, elided in place. Static text rather
    // than a disclosure: the keyword is what decides visibility here, so a toggle
    // would either be a dead click or fight the box — the same call the provider
    // list's hidden divider makes while its own search is active. It still names the
    // providers behind it, so a filtered view never hides WHICH targets it set aside.
    const filteredRunMarker = (start, end) => {
      const run = routeTargetDraft.slice(start, end);
      const names = run.map(tg => routeProviderLabel(tg.upstreamId) || tg.upstreamId).join(', ');
      return '<div class="route-target-hidden-run is-static"' +
        ' title="' + escapeAttr(t('upstreams.routeTargetFilteredNames', names)) + '">' +
        '<span>' + escapeHtml(t('upstreams.routeTargetFilteredRun', String(run.length))) + '</span>' +
      '</div>';
    };
    const targetRow = (tg, i) => {
      const isPool = tg.upstreamId === KIRO_POOL_ID;
      const pos = renderedAt[i] === undefined ? -1 : renderedAt[i];
      const unreachable = poolRow >= 0 && i > poolRow;
      const tier = tiers[i];
      // The pool is never a weighted member of a tier: it terminates the chain
      // rather than being relayed to, so splitting traffic with it is not a thing
      // the router can do.
      const shares = tierSizes[tier] > 1 && !isPool;
      const badge = tier === 0
        ? '<span class="text-xs" style="background:rgba(34,197,94,0.15);color:#16a34a;padding:1px 6px;border-radius:4px;">' + escapeHtml(t('upstreams.routeTargetPrimary')) + '</span>'
        : '<span class="text-xs muted-text">' + escapeHtml(t('upstreams.routeTargetFallback')) + ' ' + tier + '</span>';
      // Rows after the first can join the tier above; joining is what puts two
      // targets at equal priority so their weights become meaningful.
      //
      // Not offered where it cannot mean anything: the pool never shares a tier
      // (it terminates the chain rather than splitting traffic), so neither a pool
      // row nor the row directly below one gets the toggle. normalizeDraftTiers
      // enforces the same rule on the data, so a stale flag cannot survive either;
      // hiding the control keeps the UI from advertising a state it will undo.
      const noTierToggle = i === 0 || isPool ||
        (routeTargetDraft[i - 1] && routeTargetDraft[i - 1].upstreamId === KIRO_POOL_ID);
      const tierToggle = noTierToggle
        ? ''
        : '<label class="text-xs muted-text flex items-center gap-1" title="' + escapeAttr(lockedHint || t('upstreams.routeTargetSameTierHint')) + '">' +
            '<input type="checkbox" data-target-field="sameTier" data-index="' + i + '"' + (tg.sameTier ? ' checked' : '') +
              (filtering ? ' disabled' : '') + ' />' +
            escapeHtml(t('upstreams.routeTargetSameTier')) +
          '</label>';
      const shareLabel = shares
        ? '<span class="text-xs muted-text">' + escapeHtml(t('upstreams.routeTargetSplitting')) + '</span>'
        : '';
      const poolNote = isPool
        ? '<span class="text-xs muted-text" title="' + escapeAttr(t('upstreams.kiroPoolTargetHint')) + '">' +
            escapeHtml(t('upstreams.kiroPoolTargetNote')) + '</span>'
        : '';
      const deadNote = unreachable
        ? '<span class="text-xs" style="background:rgba(239,68,68,0.15);color:#ef4444;padding:1px 6px;border-radius:4px;"' +
            ' title="' + escapeAttr(t('upstreams.routeTargetUnreachableHint')) + '">' +
            escapeHtml(t('upstreams.routeTargetUnreachable')) + '</span>'
        : '';
      // A hidden target that is still enabled keeps serving traffic from a slot it
      // no longer visibly occupies. The badge says so on the row rather than
      // letting the eye icon imply "off" — the same reasoning, and the same pair of
      // strings-per-state shape, as the hidden-provider badge.
      const hiddenBadge = tg.hidden
        ? '<span class="text-xs" style="background:rgba(148,163,184,0.18);color:var(--muted-foreground);padding:1px 6px;border-radius:4px;"' +
            ' title="' + escapeAttr(t(tg.enabled === false ? 'upstreams.routeTargetHiddenHint' : 'upstreams.routeTargetHiddenLive')) + '">' +
            escapeHtml(t('upstreams.hidden')) + '</span>'
        : '';
      const hideIcon = tg.hidden ? 'fa-eye' : 'fa-eye-slash';
      const hideTitle = tg.hidden ? t('upstreams.actionUnhide') : t('upstreams.actionHide');
      // The probe is keyed by what this row will actually send, so the slot follows
      // the row's own provider+model pair and a verdict cannot outlive an edit that
      // changed either half.
      const probeModel = routeTargetProbeModel(tg);
      const testKey = probeKey(tg.upstreamId, probeModel);
      // The pool is answered locally instead of being relayed to, so there is no
      // endpoint to probe; with no model name on either side there is nothing to ask
      // for. Both are disabled-with-a-reason rather than hidden, so the button does
      // not silently come and go.
      const testTitle = isPool
        ? t('upstreams.routeTargetTestPoolHint')
        : (probeModel ? t('upstreams.routeTargetTestHint', probeModel) : t('upstreams.routeTargetTestNoModel'));
      // The verdict, and the disclosure for its reason. Both are keyed by the PAIR, so
      // a result probed from the models browser already shows here — and the reason a
      // target was refused reaches the operator on the screen where the fix is (change
      // the model name, or the provider), instead of only as a truncated tooltip.
      const testSlot = '<span class="route-target-test text-xs font-mono" data-probe-for="' +
        escapeAttr(testKey) + '"></span>' +
        '<button class="btn btn-ghost btn-xs route-target-why" type="button" data-probe-why="' +
        escapeAttr(testKey) + '" aria-expanded="false" hidden>' + escapeHtml(t('upstreams.probeWhy')) + '</button>';
      // The row is only made draggable on mousedown over the handle (see the
      // dragstart wiring), so dragging never starts from the text inputs and
      // ordinary text selection inside them keeps working.
      const handle = '<span class="route-target-handle' + (filtering ? ' is-locked' : '') +
        '" data-target-handle="1" aria-hidden="true"' +
        ' title="' + escapeAttr(lockedHint || t('common.dragToReorder')) + '">' +
        '<i class="fa-solid fa-grip-vertical"></i></span>';
      // The chain position, and the handle for typing a different one. It is a second
      // number next to the tier badge on purpose: the badge answers "when is this row
      // tried", the chip answers "where in the list does it sit", and the moment two
      // rows share a tier those stop being the same number. A bare "type a position"
      // box was the alternative and it would have asked for a number the UI never
      // shows -- countable only by eye, through collapsed runs, past rows a filter had
      // set aside. Positions count the whole chain, hidden rows included, because
      // those are still targets the router walks.
      const posLabel = String(i + 1);
      const posTitle = t('upstreams.routeTargetPositionHint', posLabel, String(routeTargetDraft.length));
      // Locked while filtering, unlike "to top": an absolute position is only usable
      // if the operator can see what is at it, and elided runs make that a guess.
      const positionChip = !longChain ? '' : (routeTargetJumpAt === i && !filtering)
        ? '<input type="number" class="route-target-pos-input" data-target-jump="1" data-index="' + i + '"' +
            ' min="1" max="' + routeTargetDraft.length + '" value="' + escapeAttr(routeTargetJumpValue) + '"' +
            ' aria-label="' + escapeAttr(t('upstreams.routeTargetJumpLabel')) + '"' +
            ' title="' + escapeAttr(t('upstreams.routeTargetJumpHint')) + '" />'
        : (filtering
          ? '<span class="route-target-pos is-static" title="' + escapeAttr(lockedHint) + '">#' +
              escapeHtml(posLabel) + '</span>'
          : '<button class="route-target-pos" type="button" data-target-action="jump" data-index="' + i + '"' +
              ' title="' + escapeAttr(posTitle) + '" aria-label="' + escapeAttr(posTitle) + '">#' +
              escapeHtml(posLabel) + '</button>');
      // Each row's model field suggests ITS OWN provider's models via a per-row
      // datalist. A single shared datalist (the old behaviour) could only ever
      // reflect one provider, so fallback rows suggested the primary's models.
      const modelListId = 'routeTargetModelList-' + i;
      // The provider picker is a real select, enhanced into a searchable popover by
      // the shared custom-select. It used to be a text input over a datalist, which
      // was searchable in name only: the native popup filters by whatever is already
      // in the box, so a row that already had a provider suggested exactly that one
      // and nothing else — the list of 30+ upstreams was unreachable without first
      // clearing the field. A select also removes the label→id round trip, so a
      // half-typed name can no longer resolve to nothing and snap back.
      const providerField = providerSelectHTML(tg, i);
      // tabindex="-1" keeps the row out of the Tab cycle (getModalFocusable skips it)
      // while making it a place focus can be PUT: after a move the control that was
      // used may be disabled at the row's new home, and landing on the row keeps
      // Alt+Arrow working from where the operator is looking.
      return '<div class="card route-target-row' + (tg.hidden ? ' is-hidden-target' : '') + '" draggable="false"' +
        ' tabindex="-1" data-target-index="' + i + '" style="margin-top:0.5rem;padding:0.5rem;">' +
        '<div class="flex items-center gap-2 route-target-row-head">' +
          '<div class="flex items-center gap-2 route-target-row-meta" style="flex-wrap:wrap;">' + handle + positionChip + badge + hiddenBadge + tierToggle + shareLabel + poolNote + deadNote + testSlot + '</div>' +
          '<div class="flex items-center gap-1 route-target-row-actions">' +
            // Disabled on the row that is already first in the DRAFT, not the first on
            // screen: "primary" is a property of the chain, so a row sitting at the top
            // of a collapsed view with live hidden rows above it can still be promoted.
            '<button class="btn btn-outline btn-sm" type="button" data-target-action="top" data-index="' + i + '"' +
              (i === 0 ? ' disabled' : '') +
              ' title="' + escapeAttr(t('upstreams.routeTargetToTopHint', altKeyLabel())) + '"' +
              ' aria-label="' + escapeAttr(t('upstreams.routeTargetToTop')) + '">' +
              '<i class="fa-solid fa-angles-up" aria-hidden="true"></i></button>' +
            '<button class="btn btn-outline btn-sm" type="button" data-target-action="up" data-index="' + i + '"' +
              (pos > 0 && !filtering ? '' : ' disabled') +
              ' title="' + escapeAttr(lockedHint || t('upstreams.routeTargetUpHint', altKeyLabel())) + '"' +
              ' aria-label="' + escapeAttr(t('upstreams.routeTargetUp')) + '">&uarr;</button>' +
            '<button class="btn btn-outline btn-sm" type="button" data-target-action="down" data-index="' + i + '"' +
              (pos >= 0 && pos < rendered.length - 1 && !filtering ? '' : ' disabled') +
              ' title="' + escapeAttr(lockedHint || t('upstreams.routeTargetDownHint', altKeyLabel())) + '"' +
              ' aria-label="' + escapeAttr(t('upstreams.routeTargetDown')) + '">&darr;</button>' +
            '<button class="btn btn-outline btn-sm" type="button" data-target-action="test" data-index="' + i + '"' +
              (isPool || !probeModel ? ' disabled' : '') +
              ' title="' + escapeAttr(testTitle) + '" aria-label="' + escapeAttr(t('upstreams.test')) + '">' +
              '<i class="fa-solid fa-bolt" aria-hidden="true"></i></button>' +
            '<button class="btn btn-outline btn-sm" type="button" data-target-action="hide" data-index="' + i + '"' +
              ' title="' + escapeAttr(hideTitle) + '" aria-label="' + escapeAttr(hideTitle) + '">' +
              '<i class="fa-solid ' + hideIcon + '" aria-hidden="true"></i></button>' +
            '<button class="btn btn-danger btn-sm" type="button" data-target-action="remove" data-index="' + i + '"' +
              (routeTargetDraft.length <= 1 ? ' disabled' : '') + '>&times;</button>' +
          '</div>' +
        '</div>' +
        '<div class="flex items-center gap-2" style="flex-wrap:wrap;margin-top:0.35rem;">' +
          providerField +
          // Target Model rewrites the model name sent to an upstream HTTP endpoint.
          // The pool is not relayed to, so there is nothing to rewrite: the request
          // reaches the account pool under its original client model name. Showing
          // the field would invite an edit that silently does nothing.
          (isPool
            ? '<span class="muted-text text-xs" style="flex:1;min-width:9rem;">' +
                escapeHtml(t('upstreams.kiroPoolTargetNoRewrite')) + '</span>'
            : '<input type="text" data-target-field="targetModel" data-index="' + i + '" list="' + modelListId + '" autocomplete="off"' +
                ' value="' + escapeAttr(tg.targetModel || '') + '" style="flex:1;min-width:9rem;"' +
                ' placeholder="' + escapeAttr(t('upstreams.targetModelPlaceholder')) + '" />' +
              '<datalist id="' + modelListId + '">' + targetModelOptionsHTML(tg.upstreamId) + '</datalist>') +
          '<input type="number" min="1" data-target-field="weight" data-index="' + i + '"' +
            ' value="' + escapeAttr(String(tg.weight > 0 ? tg.weight : 1)) + '" style="width:4.5rem;"' +
            (shares ? '' : ' disabled') +
            ' title="' + escapeAttr(t(shares ? 'upstreams.routeTargetWeightHint' : 'upstreams.routeTargetWeightInert')) + '" />' +
          '<label class="switch" title="' + escapeAttr(t('upstreams.formEnabled')) + '">' +
            '<input type="checkbox" data-target-field="enabled" data-index="' + i + '"' + (tg.enabled === false ? '' : ' checked') + ' />' +
            '<span class="slider"></span>' +
          '</label>' +
          targetModelNoteHTML(tg, i) +
        '</div>' +
        // Below the row's own fields, full width: the panel holds a JSON error body,
        // and the row is already two lines of controls. Empty and hidden until the
        // disclosure is used — paintProbe builds it on demand.
        '<div class="route-target-detail" data-probe-detail-for="' + escapeAttr(testKey) + '" hidden></div>' +
      '</div>';
    };
    // Hidden rows are elided as a run, with the marker standing exactly where they
    // sit, so the visible chain never claims two rows are adjacent when they are
    // not — "same tier as above" and the pool's end-of-chain rule are both stated
    // relative to the row above, and a silently closed gap would misdescribe both.
    // Expanding keeps the marker as that run's header, which is what makes the
    // collapse reversible from the same control.
    let html = '';
    if (filtering) {
      // While filtering, a hidden row that matches is rendered anyway: searching is
      // an explicit act of looking for one target, so leaving the match behind a
      // collapsed run would make the filter hide the row it was asked to find. The
      // stored collapse preference is untouched, so clearing the box brings the
      // collapsed view back — the same bargain the provider list strikes.
      for (let i = 0; i < routeTargetDraft.length;) {
        if (!matched[i]) {
          const start = i;
          while (i < routeTargetDraft.length && !matched[i]) i++;
          html += filteredRunMarker(start, i);
          continue;
        }
        html += targetRow(routeTargetDraft[i], i);
        i++;
      }
      // One marker spanning the whole chain would say "12 filtered out" and nothing
      // else, which reads as a rendering failure rather than an empty result. The
      // message names WHAT was asked for, because with two axes an empty result has
      // two possible causes and the operator has to see which combination is in force
      // -- a bare "no match" next to a text box that still has a term in it invites
      // clearing the wrong control.
      if (!matchCount) {
        html = '<div class="muted-text text-xs" style="padding:0.5rem 0;">' +
          escapeHtml(t('upstreams.routeTargetNoMatch', routeTargetFilterDescription(kw, stateTerm))) + '</div>';
      }
    } else {
      for (let i = 0; i < routeTargetDraft.length;) {
        if (!showHiddenRouteTargets && routeTargetDraft[i].hidden) {
          const start = i;
          while (i < routeTargetDraft.length && routeTargetDraft[i].hidden) i++;
          html += hiddenRunMarker(start, i);
          continue;
        }
        if (showHiddenRouteTargets && routeTargetDraft[i].hidden &&
            (i === 0 || !routeTargetDraft[i - 1].hidden)) {
          let end = i;
          while (end < routeTargetDraft.length && routeTargetDraft[end].hidden) end++;
          html += hiddenRunMarker(i, end);
        }
        html += targetRow(routeTargetDraft[i], i);
        i++;
      }
      // Hiding every target would otherwise leave the editor looking empty, which
      // reads as "this route lost its targets" rather than "they are collapsed".
      if (!rendered.length) {
        html += '<div class="muted-text text-xs" style="padding:0.5rem 0;">' +
          escapeHtml(t('upstreams.routeTargetAllHidden')) + '</div>';
      }
    }
    box.innerHTML = html;
    syncRouteTargetSearchRow(matchCount, routeTargetDraft.length);
    // Each row ships a plain <select> for its provider; enhance them into searchable
    // popovers now rather than waiting for the MutationObserver's next frame, which
    // would flash the native select on every re-render.
    refreshCustomSelects(box);
    restoreTargetListFocus(box, focusSnap);
    // The row markup ships its verdict slot empty, so restore what has been probed:
    // reorder / hide / provider change all rebuild this list, and a result that
    // vanished on the next click would read as "the test was lost".
    repaintProbes();
    // Fill each row's model dropdown from its own provider, fetching quietly the
    // first time a provider's model list is needed.
    routeTargetDraft.forEach(tg => ensureProviderModels(tg.upstreamId));
    // Focus is deliberately not moved here: restoreTargetListFocus only redirects
    // focus that was already inside the list, so a mouse click is never answered with
    // a caret the operator did not ask for. The flash is what a mouse user gets.
    if (movedTo >= 0) flashMovedTarget(box, movedTo);
  }

  function closeRouteModal() {
    closeDialog('modelRouteModal');
    routeEditingId = '';
    routeTargetDraft = [];
    // The verdicts outlive the modal on purpose (see openRouteModal); only the
    // expanded panels are a property of this visit.
    probeDetailOpen = {};
  }

  // The model a target will ACTUALLY send: its rewrite when set, otherwise the
  // client model, because an empty Target Model means "keep the original name"
  // (see the field's own note). Probing anything else would test a request the
  // forwarder never makes.
  function routeTargetProbeModel(tg) {
    const rewrite = ((tg && tg.targetModel) || '').trim();
    if (rewrite) return rewrite;
    const el = $('routeForm_model');
    return el ? el.value.trim() : '';
  }

  // Aim the shared probe at the pair THIS row will forward: its rewrite when set,
  // otherwise the client model, because that is the request the forwarder makes.
  function testRouteTarget(i) {
    const tg = routeTargetDraft[i];
    if (!tg || tg.upstreamId === KIRO_POOL_ID) return;
    const model = routeTargetProbeModel(tg);
    if (!model) { toast(t('upstreams.routeTargetTestNoModel'), 'error'); return; }
    runProbe(tg.upstreamId, model);
  }

  // Copy one verdict as JSON. A failed probe is what gets pasted into a ticket to the
  // upstream's support desk or into an issue here, and retyping a request id off the
  // screen is how the wrong one ends up in the ticket.
  function copyProbeRecord(key) {
    const rec = providerProbes[key];
    if (!rec) return;
    const sep = key.lastIndexOf('|');
    const payload = Object.assign({
      provider: providerName(key.slice(0, sep)),
      model: key.slice(sep + 1)
    }, rec);
    // Internal bookkeeping, not part of the report.
    delete payload.seq;
    if (payload.at) payload.at = new Date(payload.at).toISOString();
    copyText(JSON.stringify(payload, null, 2)).then(() => toast(t('common.copied'), 'success'));
  }

  async function submitRouteModal() {
    const model = $('routeForm_model').value.trim();
    const enabled = $('routeForm_enabled').checked;
    if (!model) { toast(t('upstreams.routeModelRequired'), 'error'); return; }
    // Priority comes from list position, but rows flagged sameTier share the tier
    // of the row above instead of starting a new one. That distinction is what
    // makes weight reachable at all: the resolver only splits traffic by weight
    // among targets of EQUAL priority (config/route_resolve.go), so numbering
    // every row 0,1,2,... — as this did before — left every tier with a single
    // member and the weight field permanently inert.
    //
    // Normalize once more before numbering: what gets SAVED must match the badges,
    // and a pool row may never share a tier (the resolver holds the sentinel last
    // within its tier, so a shared tier would persist an order the router refuses
    // to honor).
    normalizeDraftTiers();
    const kept = routeTargetDraft.filter(tg => tg.upstreamId);
    let tier = -1;
    const targets = kept.map((tg, i) => {
      // The first row always opens a tier; sameTier is meaningless there.
      if (i === 0 || !tg.sameTier) tier++;
      return {
        upstreamId: tg.upstreamId,
        targetModel: (tg.targetModel || '').trim(),
        priority: tier,
        weight: tg.weight > 0 ? tg.weight : 1,
        enabled: tg.enabled !== false,
        // Presentation-only, but it belongs in the saved route: the operator's
        // tidy-up of a long chain should survive a reload and follow the config
        // through export/import, exactly like a hidden provider.
        hidden: !!tg.hidden
      };
    });
    if (!targets.length) { toast(t('upstreams.providerRequired'), 'error'); return; }
    const prev = JSON.parse(JSON.stringify(upstreamCache));
    const creating = !routeEditingId;
    try {
      if (routeEditingId) {
        const r = upstreamCache.routes.find(x => x.id === routeEditingId);
        if (r) {
          r.model = model;
          r.targets = targets;
          r.enabled = enabled;
          // Clear the legacy 1:1 fields so they cannot contradict targets. The
          // server re-derives them for export; keeping a stale value here would
          // make an old build resolve a provider the operator already replaced.
          r.upstreamId = '';
          r.targetModel = '';
        }
      } else {
        upstreamCache.routes.push({ id: '', model, targets, enabled });
      }
      await persistUpstreams();
      toast(t('common.saved'), 'success');
      closeRouteModal();
      await loadUpstreams();
      if (creating) revealNewListItem('route', prev.routes);
    } catch (e) {
      upstreamCache = prev;
      toast((e && e.message) || t('common.saveFailed'), 'error');
    }
  }

  async function toggleRoute(id, enabled) {
    const prev = JSON.parse(JSON.stringify(upstreamCache));
    const r = upstreamCache.routes.find(x => x.id === id);
    if (r) r.enabled = enabled;
    if (routeListView.status) routeListView.keep.add(id);
    try {
      await persistUpstreams();
      renderUpstreams();
    } catch (e) {
      upstreamCache = prev;
      toast((e && e.message) || t('common.saveFailed'), 'error');
      renderUpstreams();
    }
  }

  async function deleteRoute(id, model) {
    const ok = await confirmAction(t('upstreams.confirmDeleteRoute', model || ''), {
      title: t('upstreams.actionDelete'), confirmText: t('upstreams.actionDelete'), variant: 'danger'
    });
    if (!ok) return;
    const prev = JSON.parse(JSON.stringify(upstreamCache));
    upstreamCache.routes = upstreamCache.routes.filter(x => x.id !== id);
    try {
      await persistUpstreams();
      toast(t('upstreams.deleteSuccess'), 'success');
      await loadUpstreams();
    } catch (e) {
      upstreamCache = prev;
      toast((e && e.message) || t('common.failed'), 'error');
    }
  }

  // ===== Forwarding config export / import =====
  // Export hits the dedicated endpoint rather than serializing upstreamCache:
  // the cache holds MASKED api keys (apiGetUpstreams masks them), which would
  // produce a file that imports but cannot authenticate.
  async function exportUpstreamsConfig() {
    const btn = $('upstreamExportBtn');
    if (btn) btn.disabled = true;
    try {
      const res = await api('/upstreams/export');
      if (!res.ok) throw new Error('http ' + res.status);
      const data = await res.json();
      downloadJson('kiro-forwarding-' + todayStamp() + '.json', data);
    } catch (e) {
      toastError(t('upstreams.exportFailed'));
    } finally {
      if (btn) btn.disabled = false;
    }
  }

  function openUpstreamImportModal() {
    const txt = $('upstreamImportText');
    if (txt) txt.value = '';
    const file = $('upstreamImportFile');
    if (file) file.value = '';
    const results = $('upstreamImportResults');
    if (results) results.innerHTML = '';
    openDialog('upstreamImportModal');
  }

  function closeUpstreamImportModal() {
    closeDialog('upstreamImportModal');
  }

  async function submitUpstreamImport() {
    const txt = $('upstreamImportText');
    const raw = txt ? txt.value.trim() : '';
    if (!raw) { toastWarning(t('upstreams.importEmpty')); return; }
    // Parse client-side so a typo never reaches the network.
    let bundle;
    try {
      bundle = JSON.parse(raw);
    } catch (e) {
      toastError(t('upstreams.importInvalidJson'));
      return;
    }

    const btn = $('upstreamImportConfirmBtn');
    if (btn) btn.disabled = true;
    try {
      const res = await api('/upstreams/import', { method: 'POST', body: JSON.stringify(bundle) });
      const d = await res.json().catch(() => ({}));
      if (!res.ok || d.success === false) {
        // Leave the modal open with the pasted text intact so the user can fix it.
        toastError(t('upstreams.importFailed') + (d.error ? ': ' + d.error : ''));
        return;
      }
      renderUpstreamImportResult(d);
      const skipped = (d.providersSkipped || 0) + (d.routesSkipped || 0);
      toast(t('upstreams.importSummary',
        d.providersAdded || 0, d.providersSkipped || 0,
        d.routesAdded || 0, d.routesSkipped || 0),
        skipped ? 'warning' : 'success');
      await loadUpstreams();
      // Nothing was skipped, so there is nothing left to read: close. When
      // entries WERE skipped, stay open so the user can see which and why.
      if (!skipped) closeUpstreamImportModal();
    } catch (e) {
      toastError(t('upstreams.importFailed'));
    } finally {
      if (btn) btn.disabled = false;
    }
  }

  // Renders import counts and skip lists. Every label comes from an untrusted
  // imported file and lands in innerHTML, so it MUST be escaped.
  function renderUpstreamImportResult(d) {
    const box = $('upstreamImportResults');
    if (!box) return;
    const reasonText = (reason) => {
      if (reason === 'duplicate') return t('upstreams.importReasonDuplicate');
      if (reason === 'unknownProvider') return t('upstreams.importReasonUnknownProvider');
      return reason || '';
    };
    const skipList = (titleKey, items) => {
      if (!items || !items.length) return '';
      return '<div class="mt-2"><strong class="text-xs">' + escapeHtml(t(titleKey)) + '</strong>' +
        items.map(it => '<div class="text-xs muted-text">· ' + escapeHtml(it.label || '') +
          ' <span class="warning-text">(' + escapeHtml(reasonText(it.reason)) + ')</span></div>').join('') +
        '</div>';
    };
    box.innerHTML = '<div class="text-sm">' +
      escapeHtml(t('upstreams.importSummary',
        d.providersAdded || 0, d.providersSkipped || 0,
        d.routesAdded || 0, d.routesSkipped || 0)) +
      '</div>' +
      skipList('upstreams.importSkippedProviders', d.skippedProviders) +
      skipList('upstreams.importSkippedRoutes', d.skippedRoutes);
  }

  function bindUpstreamEvents() {
    const provList = $('upstreamsList');
    if (provList) {
      provList.addEventListener('click', e => {
        const btn = e.target.closest('[data-upstream-action]');
        if (!btn) return;
        const action = btn.dataset.upstreamAction;
        const id = btn.dataset.id;
        if (!id) return;
        const entry = upstreamCache.providers.find(x => x.id === id);
        if (action === 'edit') openUpstreamModal(entry);
        else if (action === 'delete') deleteProvider(id, entry ? entry.name : '');
        else if (action === 'load') loadProviderModels(id);
        else if (action === 'details') toggleProviderDetail(id, btn, provList);
        else if (action === 'hide') setProviderHidden(id, !(entry && entry.hidden));
        else if (action === 'keys') openConnsListModal(id);
        else if (action === 'add-key') openConnModal(id, null);
        else if (action === 'bulk') openBulkModal(id);
      });
      // The hidden-group disclosure. Bound here rather than on the button itself
      // because the button is re-rendered on every list change.
      provList.addEventListener('click', e => {
        if (!e.target.closest('[data-upstream-toggle-hidden]')) return;
        showHiddenProviders = !showHiddenProviders;
        localStorage.setItem('kiro_show_hidden_providers', showHiddenProviders ? '1' : '0');
        renderProviders();
      });
      // The keys modal reuses the conn-action vocabulary but lives outside the
      // provider list, so it carries its own delegation. Bound on the whole modal:
      // the toolbar sits in the sticky header and the pager in the footer, so a
      // listener on the row list alone would miss both.
      const connsBody = $('upstreamConnsListModal') || $('upstreamConnsListBody');
      if (connsBody) {
        connsBody.addEventListener('click', e => {
          const ubtn = e.target.closest('[data-upstream-action]');
          if (ubtn) {
            const act = ubtn.dataset.upstreamAction;
            const pid = ubtn.dataset.id;
            if (act === 'add-key') openConnModal(pid, null);
            else if (act === 'bulk') openBulkModal(pid);
            return;
          }
          const pageBtn = e.target.closest('[data-conns-page]');
          if (pageBtn) {
            if (pageBtn.dataset.connsPage === 'prev') connsList.page--;
            else connsList.page++;
            connsList.resetScroll = true;
            renderConnsListModal();
            return;
          }
          const btn = e.target.closest('[data-conn-action]');
          if (!btn) return;
          const action = btn.dataset.connAction;
          const pid = btn.dataset.pid;
          if (!pid) return;
          const p = upstreamCache.providers.find(x => x.id === pid);
          const cid = btn.dataset.cid;
          const conn = p ? providerConnections(p).find(c => c.id === cid) : null;
          if (action === 'edit') openConnModal(pid, conn);
          else if (action === 'delete') deleteConnection(pid, cid, conn ? conn.name : '');
          else if (action === 'test-all') testConnectionsOneByOne(pid);
          else if (action === 'stop') stopConnectionTests(pid);
          else if (action === 'delete-selected') deleteSelectedConnections(pid);
          else if (action === 'select-all') {
            toggleConnSelectAll(pid, 'view');
            renderConnsListModal();
          }
        });
        connsBody.addEventListener('change', e => {
          const connToggle = e.target.closest('input[data-conn-action="toggle"]');
          if (connToggle) {
            toggleConnection(connToggle.dataset.pid, connToggle.dataset.cid, connToggle.checked);
            return;
          }
          const rr = e.target.closest('input[data-conn-action="rr"]');
          if (rr) { setRoundRobin(rr.dataset.pid, rr.checked); return; }
          const sel = e.target.closest('select[data-conn-action="test-model"]');
          if (sel) { connTestState(sel.dataset.pid).model = sel.value; return; }
          const pick = e.target.closest('input[data-conn-select]');
          if (pick) {
            const st = connTestState(pick.dataset.pid);
            if (!st.selected) st.selected = {};
            providerConnections(upstreamCache.providers.find(x => x.id === pick.dataset.pid)).forEach(c => {
              if (st.selected[c.id] === undefined) st.selected[c.id] = true;
            });
            st.selected[pick.dataset.connSelect] = pick.checked;
            // The delete button carries the count, so it has to follow the box.
            renderConnsListToolbarCount();
          }
        });
      }
      const connsSearch = $('upstreamConnsSearch');
      if (connsSearch) {
        let debounce;
        connsSearch.addEventListener('input', () => {
          clearTimeout(debounce);
          debounce = setTimeout(() => {
            connsList.q = connsSearch.value;
            connsList.page = 0;
            connsList.resetScroll = true;
            renderConnsListModal();
          }, 150);
        });
      }

      // Actions rendered inside an expanded detail panel.
      provList.addEventListener('click', e => {
        const btn = e.target.closest('[data-pd-action]');
        if (!btn) return;
        const id = btn.dataset.id;
        if (!id) return;
        const action = btn.dataset.pdAction;
        if (action === 'reset') resetProviderStats(id);
        else if (action === 'export') exportProviderEvents(id);
        else if (action === 'events') filterEventsByProvider(id);
      });
      provList.addEventListener('change', e => {
        const cb = e.target.closest('input[data-upstream-action="toggle"]');
        if (cb) {
          const id = cb.dataset.id;
          if (id) toggleProvider(id, cb.checked);
          return;
        }
        const connToggle = e.target.closest('input[data-conn-action="toggle"]');
        if (connToggle) {
          toggleConnection(connToggle.dataset.pid, connToggle.dataset.cid, connToggle.checked);
          return;
        }
        const rr = e.target.closest('input[data-conn-action="rr"]');
        if (rr) {
          setRoundRobin(rr.dataset.pid, rr.checked);
          return;
        }
        const sel = e.target.closest('select[data-conn-action="test-model"]');
        if (sel) {
          connTestState(sel.dataset.pid).model = sel.value;
          return;
        }
        const pick = e.target.closest('input[data-conn-select]');
        if (pick) {
          const st = connTestState(pick.dataset.pid);
          if (!st.selected) st.selected = {};
          providerConnections(upstreamCache.providers.find(x => x.id === pick.dataset.pid)).forEach(c => {
            if (st.selected[c.id] === undefined) st.selected[c.id] = true;
          });
          st.selected[pick.dataset.connSelect] = pick.checked;
        }
      });
      provList.addEventListener('click', e => {
        const bulkCol = e.target.closest('[data-bulk-col]');
        if (bulkCol) return;
        const btn = e.target.closest('[data-conn-action]');
        if (!btn) return;
        const action = btn.dataset.connAction;
        const pid = btn.dataset.pid;
        if (!pid) return;
        const p = upstreamCache.providers.find(x => x.id === pid);
        const cid = btn.dataset.cid;
        const conn = p ? providerConnections(p).find(c => c.id === cid) : null;
        if (action === 'edit') openConnModal(pid, conn);
        else if (action === 'delete') deleteConnection(pid, cid, conn ? conn.name : '');
        else if (action === 'test-all') testConnectionsOneByOne(pid);
        else if (action === 'stop') stopConnectionTests(pid);
        else if (action === 'select-all') {
          toggleConnSelectAll(pid);
          renderProviders();
        }
      });
    }
    // The list filters: two on the Forwarding tab, one inside the route editor. Every
    // box lives OUTSIDE the list it filters, so re-rendering never takes the caret
    // out of it.
    const bindListSearch = (inputId, apply) => {
      const box = $(inputId);
      if (!box) return;
      let debounce;
      box.addEventListener('input', () => {
        clearTimeout(debounce);
        debounce = setTimeout(() => apply(box.value), 150);
      });
      // A filter is view state with no undo anywhere else in the UI, so Escape
      // clears it from the keyboard instead of forcing a select-all-delete. The
      // marker is what bindDialogEscape yields to: a box inside a dialog has to
      // clear itself without the dialog closing on the same key.
      box.dataset.filterClear = '1';
      box.addEventListener('keydown', e => {
        if (e.key !== 'Escape' || !box.value) return;
        e.preventDefault();
        e.stopPropagation();
        clearTimeout(debounce);
        box.value = '';
        apply('');
      });
    };
    // A new keyword is a new list: back to page 1, and rows held visible after a
    // toggle are released (renderProviders repaints the stat lines itself).
    bindListSearch('upstreamProvSearch', v => {
      provSearch = v;
      provListView.page = 0;
      provListView.keep.clear();
      renderProviders();
    });
    bindListSearch('upstreamRouteSearch', v => {
      routeSearch = v;
      routeListView.page = 0;
      routeListView.keep.clear();
      renderModelRoutes();
    });
    // The selects beside each box and the pager under each list. Selects commit one
    // choice per interaction, so no debounce; the sort and page size are remembered.
    const bindListControls = (prefix, pagerPrefix, view, render) => {
      const listTop = () => {
        // Turning a page from the pager at the bottom must land on the first card,
        // not leave the operator looking at the end of the new page.
        const card = $(pagerPrefix + 'Pager') && $(pagerPrefix + 'Pager').closest('.card');
        if (card && card.getBoundingClientRect().top < 0) card.scrollIntoView({ block: 'start' });
      };
      [['Status', 'status'], ['Activity', 'activity'], ['Sort', 'sort']].forEach(([suffix, field]) => {
        const el = $(prefix + suffix);
        if (!el) return;
        el.value = view[field];
        syncCustomSelect(el);
        el.addEventListener('change', () => {
          view[field] = el.value;
          if (field === 'sort') writeListPref(view.prefKey + '_sort', el.value);
          view.page = 0;
          view.keep.clear();
          render();
        });
      });
      const size = $(pagerPrefix + 'PageSize');
      if (size) {
        size.value = String(view.pageSize);
        syncCustomSelect(size);
        size.addEventListener('change', () => {
          const n = parseInt(size.value, 10);
          if (!LIST_PAGE_SIZES.includes(n)) return;
          // Keep the first visible row on screen rather than jumping to page 1.
          const first = view.page * view.pageSize;
          view.pageSize = n;
          view.page = Math.floor(first / n);
          writeListPref(view.prefKey + '_page_size', n);
          render();
        });
      }
      const pager = $(pagerPrefix + 'Pager');
      if (pager) {
        pager.addEventListener('click', e => {
          const btn = e.target.closest('[data-list-page]');
          if (!btn || btn.disabled) return;
          view.page += btn.dataset.listPage === 'next' ? 1 : -1;
          render();
          listTop();
        });
      }
    };
    bindListControls('upstreamProv', 'upstreams', provListView, renderProviders);
    bindListControls('upstreamRoute', 'modelRoutes', routeListView, renderModelRoutes);
    // Third box, inside the route editor rather than on the tab: same shape, and
    // outside its list for the same reason.
    bindListSearch('routeTargetSearch', v => {
      routeTargetSearch = v;
      // The position editor is locked while filtering, so an open one is dropped rather
      // than parked: it would otherwise reappear on a row the operator has stopped
      // looking at the moment the box is cleared.
      routeTargetJumpAt = -1;
      // Touching a filter is what settles any row being held from a previous edit.
      clearRouteTargetFilterKeep();
      if (isDialogOpen('modelRouteModal')) renderRouteTargets();
    });
    // The state axis beside it. No debounce and no Escape-to-clear: a select commits
    // one discrete choice per interaction, and Escape inside an open custom-select
    // popover already means "close the popover" (bindDialogEscape yields to it), so
    // taking that key here would collide with the control's own.
    const targetStateFilter = $('routeTargetStateFilter');
    if (targetStateFilter) {
      targetStateFilter.addEventListener('change', () => {
        routeTargetStateFilter = targetStateFilter.value;
        // Same reasoning as the text box: an open position editor is dropped rather
        // than parked, because it is inert while rows are elided.
        routeTargetJumpAt = -1;
        clearRouteTargetFilterKeep();
        if (isDialogOpen('modelRouteModal')) renderRouteTargets();
      });
    }
    // Per-model actions (copy / test / make route) live inside the models modal.
    const modelsList = $('upstreamModelsList');
    if (modelsList) {
      modelsList.addEventListener('click', e => {
        const mbtn = e.target.closest('[data-model-action]');
        if (!mbtn) return;
        const action = mbtn.dataset.modelAction;
        const model = mbtn.dataset.model || '';
        const pid = mbtn.dataset.pid || '';
        if (action === 'copy') copyText(model).then(() => toast(t('upstreams.copied'), 'success'));
        else if (action === 'test') runProbe(pid, model);
        else if (action === 'route') makeRouteFromModel(pid, model);
      });
      // The verdict's own two controls: expand the reason, and copy it. Delegated
      // from the stable list container, because paintProbe replaces the panel's
      // contents in place.
      modelsList.addEventListener('click', e => {
        const why = e.target.closest('[data-probe-why]');
        if (why) { toggleProbeDetail(why.dataset.probeWhy); return; }
        const copy = e.target.closest('[data-probe-copy]');
        if (copy) copyProbeRecord(copy.dataset.probeCopy);
      });
    }
    const modelsSearch = $('upstreamModelsSearch');
    if (modelsSearch) {
      modelsSearch.addEventListener('input', () => {
        modelsModalSearch = modelsSearch.value;
        renderModelsModal();
      });
    }
    const modelsClose = $('upstreamModelsModalClose');
    if (modelsClose) modelsClose.addEventListener('click', closeModelsModal);
    const modelsCloseBtn = $('upstreamModelsModalCloseBtn');
    if (modelsCloseBtn) modelsCloseBtn.addEventListener('click', closeModelsModal);
    const routeList = $('modelRoutesList');
    if (routeList) {
      routeList.addEventListener('click', e => {
        const btn = e.target.closest('[data-route-action]');
        if (!btn) return;
        const action = btn.dataset.routeAction;
        const id = btn.dataset.id;
        if (!id) return;
        const entry = upstreamCache.routes.find(x => x.id === id);
        if (action === 'edit') openRouteModal(entry);
        else if (action === 'delete') deleteRoute(id, entry ? entry.model : '');
      });
      routeList.addEventListener('change', e => {
        const cb = e.target.closest('input[data-route-action="toggle"]');
        if (!cb) return;
        const id = cb.dataset.id;
        if (id) toggleRoute(id, cb.checked);
      });
    }
    const addProvBtn = $('addUpstreamBtn');
    if (addProvBtn) addProvBtn.addEventListener('click', () => openUpstreamModal(null));
    const addRouteBtn = $('addRouteBtn');
    // No provider gate: the Kiro pool is always a valid target, so a route is
    // configurable with zero upstreams configured ("send this model to the pool"
    // is a legitimate route on its own).
    if (addRouteBtn) addRouteBtn.addEventListener('click', () => openRouteModal(null));
    const upSave = $('upstreamModalSaveBtn');
    if (upSave) upSave.addEventListener('click', submitUpstreamModal);
    const upCancel = $('upstreamModalCancelBtn');
    if (upCancel) upCancel.addEventListener('click', closeUpstreamModal);
    const upClose = $('upstreamModalClose');
    if (upClose) upClose.addEventListener('click', closeUpstreamModal);
    const upStrategy = $('upstreamForm_webSearchStrategy');
    if (upStrategy) upStrategy.addEventListener('change', updateWebSearchStrategyHint);
    const upMissingPolicy = $('upstreamForm_sessionMissingPolicy');
    if (upMissingPolicy) upMissingPolicy.addEventListener('change', updateSessionMissingPolicyHint);
    const rtSave = $('modelRouteModalSaveBtn');
    if (rtSave) rtSave.addEventListener('click', submitRouteModal);
    const rtCancel = $('modelRouteModalCancelBtn');
    if (rtCancel) rtCancel.addEventListener('click', closeRouteModal);
    const rtClose = $('modelRouteModalClose');
    if (rtClose) rtClose.addEventListener('click', closeRouteModal);
    // Target rows are re-rendered on every structural change, so both listeners
    // are delegated from the stable container rather than bound per row.
    // The Client Model is the probe model for every row that does not rewrite it, so
    // editing it re-aims those rows: re-render to re-key their verdict slots (which
    // drops results that were true for the old name) and to flip their Test button
    // between enabled and "nothing to probe". The caret is in a field outside the
    // list, so rebuilding the rows cannot steal it.
    const routeModelInput = $('routeForm_model');
    if (routeModelInput) {
      routeModelInput.addEventListener('input', () => {
        if (isDialogOpen('modelRouteModal') && routeTargetDraft.length) renderRouteTargets();
      });
    }
    const rtTargets = $('routeTargetsList');
    if (rtTargets) {
      rtTargets.addEventListener('click', e => {
        const btn = e.target.closest('[data-target-action]');
        if (!btn || btn.disabled) return;
        const i = parseInt(btn.dataset.index, 10);
        if (isNaN(i) || !routeTargetDraft[i]) return;
        const action = btn.dataset.targetAction;
        if (action === 'remove') {
          if (routeTargetDraft.length <= 1) return;
          routeTargetDraft.splice(i, 1);
          // Removing a row shifts every position below it, so an open position editor
          // would be sitting on a different target than the one it was opened for --
          // and a held index would name a different row for the same reason.
          routeTargetJumpAt = -1;
          clearRouteTargetFilterKeep();
        } else if (action === 'up') {
          if (!moveRenderedRow(i, -1)) return;
        } else if (action === 'down') {
          if (!moveRenderedRow(i, 1)) return;
        } else if (action === 'top') {
          if (!promoteTargetToTop(i)) return;
        } else if (action === 'jump') {
          // Clicking another row's chip moves the editor there: only one is ever open,
          // so there is never a caret in two positions at once. Rendered first, then
          // focused, because the input does not exist until the row is rebuilt.
          routeTargetJumpAt = i;
          routeTargetJumpValue = String(i + 1);
          renderRouteTargets();
          const jumpBox = rtTargets.querySelector('[data-target-jump]');
          if (jumpBox) { jumpBox.focus(); jumpBox.select(); }
          return;
        } else if (action === 'test') {
          // No re-render: testRouteTarget paints its own slot, and rebuilding the list
          // here would drop the caret out of whatever field is being edited.
          testRouteTarget(i);
          return;
        } else if (action === 'reload-models') {
          // Suggestions only, so this never touches the draft — it refetches and lets
          // the fetch's own completion re-render the note.
          reloadProviderModels(routeTargetDraft[i].upstreamId);
          renderRouteTargets();
          return;
        } else if (action === 'hide') {
          // Draft-only, like every other field in this modal: Cancel discards it,
          // Save persists it with the route. Writing through immediately — the way
          // the provider list's Hide does — would also commit whatever half-finished
          // target edits are sitting next to it.
          routeTargetDraft[i].hidden = !routeTargetDraft[i].hidden;
        } else {
          return;
        }
        normalizeDraftTiers();
        renderRouteTargets();
      });
      // The verdict's own controls, in a listener of their own: the handler above
      // returns on anything that is not a [data-target-action], and these two must not
      // re-render the list — paintProbe swaps the panel in place, so the caret stays
      // wherever it was in the row's fields.
      rtTargets.addEventListener('click', e => {
        const why = e.target.closest('[data-probe-why]');
        if (why) { toggleProbeDetail(why.dataset.probeWhy); return; }
        const copy = e.target.closest('[data-probe-copy]');
        if (copy) copyProbeRecord(copy.dataset.probeCopy);
      });
      // The hidden-run disclosure. Delegated from the stable container because the
      // markers are re-rendered on every list change, and it flips ALL runs at once:
      // one preference, mirroring the provider list's single "show hidden" toggle,
      // instead of per-run state the operator has to keep track of.
      rtTargets.addEventListener('click', e => {
        if (!e.target.closest('[data-target-toggle-hidden]')) return;
        showHiddenRouteTargets = !showHiddenRouteTargets;
        localStorage.setItem('kiro_show_hidden_route_targets', showHiddenRouteTargets ? '1' : '0');
        renderRouteTargets();
      });
      // Field edits write straight into the draft. Text inputs use 'input' so a
      // half-typed model name is not lost when the row re-renders for another
      // reason; selects and checkboxes only emit 'change'.
      const applyField = e => {
        // The position editor is not a draft field -- it must never write into the chain
        // -- but its text still has to survive a re-render it did not ask for, so it is
        // kept in step here alongside the fields that do.
        const jumpBox = e.target.closest && e.target.closest('[data-target-jump]');
        if (jumpBox) { routeTargetJumpValue = jumpBox.value; return; }
        const el = e.target.closest('[data-target-field]');
        if (!el) return;
        const i = parseInt(el.dataset.index, 10);
        if (isNaN(i) || !routeTargetDraft[i]) return;
        const field = el.dataset.targetField;
        if (field === 'upstreamProvider') {
          // The picker is a <select>, so its value IS the provider id: no label
          // lookup, and no way to commit a name that resolves to nothing. The
          // custom-select fires 'input' then 'change' for one pick; act on 'change'
          // alone or the row would be rebuilt twice per selection.
          if (e.type !== 'change') return;
          const id = el.value;
          if (!id || id === routeTargetDraft[i].upstreamId) return;
          routeTargetDraft[i].upstreamId = id;
          // Provider changed: the row's model suggestions, weight state, pool shape
          // and reachability of rows below can all change, so re-render the list.
          // renderRouteTargets carries focus back to this row's trigger.
          normalizeDraftTiers();
          renderRouteTargets();
          return;
        }
        if (field === 'enabled') {
          routeTargetDraft[i].enabled = el.checked;
          // Under a state filter this row may have just stopped matching. Pin it so the
          // switch the operator is looking at is still there to be clicked back.
          if (routeTargetStateTerm()) routeTargetFilterKeep[i] = true;
        }
        else if (field === 'weight') routeTargetDraft[i].weight = Math.max(1, parseInt(el.value, 10) || 1);
        else if (field === 'sameTier') {
          // Both checkbox fields must read .checked, not .value: the generic
          // branch below would store the string "on" and never clear the flag.
          routeTargetDraft[i].sameTier = el.checked;
          // Tier membership decides the badges and whether weight is editable, so
          // the whole list has to re-render — unlike the other fields, which only
          // affect the row being typed into.
          renderRouteTargets();
          return;
        }
        else {
          routeTargetDraft[i][field] = el.value;
          // A verdict belongs to the pair that was probed. Once the model text moves,
          // the row aims somewhere else, so drop the stale ✓/✗ instead of letting it
          // vouch for a target nobody tested. (The map keeps it under the old key, so
          // undoing the edit brings the result back.)
          if (field === 'targetModel') {
            const row = el.closest('.route-target-row');
            const slot = row && row.querySelector('[data-probe-for]');
            if (slot) { slot.textContent = ''; slot.title = ''; slot.style.color = ''; }
            // The reason panel and its disclosure go with the verdict: left standing,
            // they would explain a rejection of a model name no longer in the field.
            const why = row && row.querySelector('[data-probe-why]');
            if (why) { why.hidden = true; why.setAttribute('aria-expanded', 'false'); }
            const panel = row && row.querySelector('[data-probe-detail-for]');
            if (panel) { panel.innerHTML = ''; panel.hidden = true; }
          }
        }
      };
      rtTargets.addEventListener('change', applyField);
      rtTargets.addEventListener('input', applyField);

      // Keyboard reordering, and the position editor's own two keys. This is what
      // replaces the pointer on a long chain: hold Alt+Up and the row walks, with no
      // 1.25rem grip to aim at and no drag inside a container that does not
      // auto-scroll. It lives here rather than in the global dispatcher, which
      // deliberately ignores Alt -- leaving the browser and the OS their own
      // combinations -- and returns on any open dialog because a dialog has its own
      // keys.
      rtTargets.addEventListener('keydown', e => {
        if (e.isComposing) return;
        const jumpBox = e.target.closest && e.target.closest('[data-target-jump]');
        if (jumpBox) {
          const at = parseInt(jumpBox.dataset.index, 10);
          if (e.key === 'Escape') {
            // Abandon the edit and keep the dialog: bindDialogEscape yields to this
            // input for the same reason it yields to a filter box -- dismissing the
            // editor would otherwise throw away every unsaved target edit under it.
            // stopPropagation is not what saves it (that handler is on the capture
            // phase); it only keeps the sidebar's document-level Escape out of this.
            e.preventDefault();
            e.stopPropagation();
            routeTargetJumpAt = -1;
            renderRouteTargets();
            return;
          }
          if (e.key !== 'Enter' || isNaN(at)) return;
          e.preventDefault();
          const outcome = moveTargetToPosition(at, parseInt(jumpBox.value, 10));
          if (outcome === 'range') {
            // Left open with the refused value still in it: emptying the field or
            // closing the editor would hide both what was typed and why it bounced.
            toast(t('upstreams.routeTargetJumpRange', String(routeTargetDraft.length)), 'warning');
            return;
          }
          routeTargetJumpAt = -1;
          normalizeDraftTiers();
          renderRouteTargets();
          return;
        }
        if (!e.altKey || e.metaKey || e.ctrlKey || e.shiftKey) return;
        // Narrower than isTypingTarget on purpose: a text field owns Alt+Arrow on
        // macOS (paragraph navigation) and a number input owns the arrows outright, but
        // the enable switch owns neither, so focus sitting on it should not make the
        // keys dead.
        const tag = e.target.tagName;
        if (e.target.isContentEditable || tag === 'TEXTAREA' || tag === 'SELECT' ||
            (tag === 'INPUT' && e.target.type !== 'checkbox' && e.target.type !== 'radio')) return;
        const row = e.target.closest('.route-target-row');
        if (!row) return;
        const at = parseInt(row.dataset.targetIndex, 10);
        if (isNaN(at) || !routeTargetDraft[at]) return;
        let moved = false;
        if (e.key === 'Home') {
          e.preventDefault();
          moved = promoteTargetToTop(at);
        } else if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
          e.preventDefault();
          // The same lock the arrow buttons carry, for the same reason. A key that goes
          // quiet reads as broken, so it says why -- once, in a toast, rather than in a
          // tooltip nobody hovers a keyboard over.
          if (routeTargetFilterActive()) {
            toast(t('upstreams.routeTargetReorderFiltered'), 'warning');
            return;
          }
          moved = moveRenderedRow(at, e.key === 'ArrowUp' ? -1 : 1);
        } else {
          return;
        }
        if (!moved) return;
        normalizeDraftTiers();
        renderRouteTargets();
      });

      // Drag to reorder. The row carries draggable=false in the markup and is
      // only armed while the pointer is held on the grip: HTML5 drag on a
      // container would otherwise swallow text selection and caret placement in
      // the target-model input.
      let dragFrom = -1;
      rtTargets.addEventListener('mousedown', e => {
        const row = e.target.closest('.route-target-row');
        if (!row) return;
        // Never armed while the list is filtered: with rows elided, a drop between
        // two visible rows names a gap that is not the one under the cursor.
        row.draggable = !routeTargetFilterActive() && !!e.target.closest('[data-target-handle]');
      });
      // Disarm on release so a later drag attempt from an input cannot inherit
      // the armed state left by an earlier grip press.
      rtTargets.addEventListener('mouseup', () => {
        qsa('.route-target-row', rtTargets).forEach(r => { r.draggable = false; });
      });
      rtTargets.addEventListener('dragstart', e => {
        const row = e.target.closest('.route-target-row');
        if (!row || !row.draggable) return;
        dragFrom = parseInt(row.dataset.targetIndex, 10);
        row.classList.add('is-dragging');
        if (e.dataTransfer) {
          e.dataTransfer.effectAllowed = 'move';
          // Firefox refuses to start a drag unless some payload is set.
          e.dataTransfer.setData('text/plain', String(dragFrom));
        }
      });
      // dragover fires continuously; the marker class is recomputed from the
      // pointer's position relative to each row's midpoint, which is what makes
      // the insertion point follow the cursor.
      rtTargets.addEventListener('dragover', e => {
        if (dragFrom < 0) return;
        e.preventDefault();
        if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
        const row = e.target.closest('.route-target-row');
        qsa('.route-target-row', rtTargets).forEach(r => r.classList.remove('drop-above', 'drop-below'));
        if (!row) return;
        const rect = row.getBoundingClientRect();
        row.classList.add(e.clientY < rect.top + rect.height / 2 ? 'drop-above' : 'drop-below');
      });
      rtTargets.addEventListener('drop', e => {
        if (dragFrom < 0) return;
        e.preventDefault();
        const row = e.target.closest('.route-target-row');
        const from = dragFrom;
        dragFrom = -1;
        if (!row) { renderRouteTargets(); return; }
        const to = parseInt(row.dataset.targetIndex, 10);
        const rect = row.getBoundingClientRect();
        // Convert "which row, which half" into a gap index so dropping below the
        // last row appends rather than landing on it.
        const insertAt = e.clientY < rect.top + rect.height / 2 ? to : to + 1;
        moveDraftRow(from, insertAt);
        renderRouteTargets();
      });
      // dragend also covers the cancelled drag (Esc, or a drop outside the
      // list), where no drop event ever arrives.
      rtTargets.addEventListener('dragend', () => {
        dragFrom = -1;
        qsa('.route-target-row', rtTargets).forEach(r => {
          r.draggable = false;
          r.classList.remove('is-dragging', 'drop-above', 'drop-below');
        });
      });
    }
    const rtAddTarget = $('routeAddTargetBtn');
    if (rtAddTarget) rtAddTarget.addEventListener('click', () => {
      // See addRouteBtn: newRouteTarget falls back to the pool sentinel, so a row
      // can be added without any provider configured.
      routeTargetDraft.push(newRouteTarget());
      // A new row is enabled and points at the first provider, so under any filter in
      // force it probably does not match -- and "+ Add target" that adds an invisible
      // row is indistinguishable from a button that does nothing. Pin it, like an
      // edited row: appending shifts no existing index, so the held ones stay valid.
      if (routeTargetFilterActive()) routeTargetFilterKeep[routeTargetDraft.length - 1] = true;
      renderRouteTargets();
    });
    const upExport = $('upstreamExportBtn');
    if (upExport) upExport.addEventListener('click', exportUpstreamsConfig);
    const upImport = $('upstreamImportBtn');
    if (upImport) upImport.addEventListener('click', openUpstreamImportModal);
    const upImpConfirm = $('upstreamImportConfirmBtn');
    if (upImpConfirm) upImpConfirm.addEventListener('click', submitUpstreamImport);
    const upImpCancel = $('upstreamImportCancelBtn');
    if (upImpCancel) upImpCancel.addEventListener('click', closeUpstreamImportModal);
    const upImpClose = $('upstreamImportModalClose');
    if (upImpClose) upImpClose.addEventListener('click', closeUpstreamImportModal);
    const upImpFile = $('upstreamImportFile');
    if (upImpFile) upImpFile.addEventListener('change', e => {
      const f = e.target.files && e.target.files[0];
      if (!f) return;
      f.text().then(txt => {
        const box = $('upstreamImportText');
        if (box) box.value = txt;
      }).catch(() => toastError(t('upstreams.importFailed')));
    });
    bindDialogBackdropClose('upstreamModal', closeUpstreamModal);
    bindDialogBackdropClose('modelRouteModal', closeRouteModal);
    bindDialogBackdropClose('upstreamModelsModal', closeModelsModal);
    bindDialogBackdropClose('upstreamImportModal', closeUpstreamImportModal);
    bindDialogBackdropClose('upstreamConnModal', closeConnModal);
    bindDialogBackdropClose('upstreamBulkModal', closeBulkModal);
    const connsListClose = $('upstreamConnsListClose');
    if (connsListClose) connsListClose.addEventListener('click', () => closeDialog('upstreamConnsListModal'));
    const connsListCloseBtn = $('upstreamConnsListCloseBtn');
    if (connsListCloseBtn) connsListCloseBtn.addEventListener('click', () => closeDialog('upstreamConnsListModal'));
    bindDialogBackdropClose('upstreamConnsListModal', () => closeDialog('upstreamConnsListModal'));
    const connSave = $('upstreamConnModalSaveBtn');
    if (connSave) connSave.addEventListener('click', submitConnModal);
    const connCancel = $('upstreamConnModalCancelBtn');
    if (connCancel) connCancel.addEventListener('click', closeConnModal);
    const connClose = $('upstreamConnModalClose');
    if (connClose) connClose.addEventListener('click', closeConnModal);
    const bulkAnalyze = $('upstreamBulkAnalyzeBtn');
    // Wrapped: a raw listener passes the click Event as the silent flag.
    if (bulkAnalyze) bulkAnalyze.addEventListener('click', () => analyzeBulkImport(false));
    const bulkTextBox = $('upstreamBulkText');
    if (bulkTextBox) {
      bulkTextBox.addEventListener('input', () => {
        // Column picks are keyed by line number, and editing the paste shifts
        // those lines, so a stored pick would resolve the wrong column.
        bulkResolutions = {};
        markBulkPreviewStale();
        syncBulkImportBtn();
        scheduleBulkAnalyze();
      });
    }
    document.querySelectorAll('input[name="upstreamBulkNaming"]').forEach(radio => {
      radio.addEventListener('change', () => {
        markBulkPreviewStale();
        scheduleBulkAnalyze();
      });
    });
    const bulkImport = $('upstreamBulkImportBtn');
    if (bulkImport) bulkImport.addEventListener('click', commitBulkImport);
    const bulkCancel = $('upstreamBulkCancelBtn');
    if (bulkCancel) bulkCancel.addEventListener('click', closeBulkModal);
    const bulkClose = $('upstreamBulkModalClose');
    if (bulkClose) bulkClose.addEventListener('click', closeBulkModal);
    const bulkPrev = $('upstreamBulkPreview');
    if (bulkPrev) {
      bulkPrev.addEventListener('click', e => {
        const btn = e.target.closest('[data-bulk-col]');
        if (!btn) return;
        bulkResolutions[btn.dataset.bulkLine] = parseInt(btn.dataset.bulkCol, 10);
        analyzeBulkImport(false);
      });
    }
  }

  // ===== Forwarding dashboard =====
  let forwardStats = { overall: {}, providers: [], routes: [], retention: null };
  // Range-scoped copy of providers for the Stats tab. forwardStats stays
  // all-time because the Forwarding tab's inline stats and provider filter
  // depend on it; null means "no window loaded yet, fall back to all-time".
  let statsWindowProviders = null;
  // Custom range (Unix ms) active on the Stats tab; null while a preset from
  // the selector is in effect. Presets slide with now on every refresh; a
  // custom window is frozen — Refresh refetches the same from/to.
  let statsCustomRange = null;
  // Provider multi-filter for the Stats tab: an empty set shows every
  // provider, a non-empty one restricts the table, the comparison block and
  // the trend to the selected ids. The drill-down panel needs no filter — it
  // is scoped per provider already.
  const statsSelectedProviders = new Set();
  let fwdEventsOffset = 0;
  const fwdEventsLimit = 50;
  let fwdEventsTotal = 0;
  let fwdSource = null;
  const fwdProviderNames = {}; // providerId -> name, for labeling events

  // fwdFmtLatency writes a duration: 850 ms, 34.1s, then minutes and hours once
  // the seconds would reach 60, so a long stream reads 4m 31s rather than 270.6s.
  function fwdFmtLatency(ms) {
    if (ms == null) return '-';
    if (Math.abs(ms) < 1000) return Math.round(ms) + ' ms';
    const secs = ms / 1000;
    if (secs < 59.95) return secs.toFixed(1) + 's';
    const total = Math.round(secs);
    const h = Math.floor(total / 3600);
    const m = Math.floor(total % 3600 / 60);
    return h ? h + 'h ' + m + 'm' : m + 'm ' + total % 60 + 's';
  }

  function fwdFmtTime(ms) {
    if (!ms) return '';
    const d = new Date(ms);
    return d.toLocaleTimeString();
  }

  // Aggregate stats: stat cards, chart, percentiles, and per-provider/route
  // counters used by the inline card stats in Settings.
  async function loadForwardStats() {
    try {
      const res = await api('/forward-stats');
      if (!res.ok) throw new Error('http ' + res.status);
      const d = await res.json();
      forwardStats = {
        overall: d.overall || {},
        providers: Array.isArray(d.providers) ? d.providers : [],
        routes: Array.isArray(d.routes) ? d.routes : [],
        // How far back the memory-only views (event log, per-minute series)
        // reach; absent from an older server, in which case labels say "since restart".
        retention: d.retention || null
      };
      forwardStats.providers.forEach(p => { fwdProviderNames[p.providerId] = p.providerName || p.providerId; });
      // The filter badge counts against the provider universe, which just changed.
      updateStatsPfLabel();
      renderScopeTags();
      renderForwardChart(d.timeseries || [], d.windowPercentiles || {});
      populateForwardProviderFilter();
      renderProviderInlineStats();
      renderRouteInlineStats();
      refreshOpenProviderDetails('fwd');
    } catch (e) {
      // Non-fatal: dashboard just shows zeros.
    }
  }

  // renderStatsSummary fills the totals row on Stats: the requests of the
  // providers shown (selected range and provider filter), their split into
  // succeeded / failed / canceled (a bar and a legend that add up to the total)
  // and the request-weighted average latency. With All time selected the rows
  // are the lifetime counters, so the row equals the all-time overall figures.
  function renderStatsSummary() {
    const rows = statsFilteredRows();
    let total = 0, ok = 0, failed = 0, latencySum = 0;
    rows.forEach(p => {
      const n = p.requests || 0;
      total += n;
      ok += p.success || 0;
      failed += p.failed || 0;
      latencySum += (p.avgLatencyMs || 0) * n;
    });
    // Whatever is neither a success nor a failure is a client cancel. Deriving it
    // keeps the three parts summing to the total, also for windowed rows, whose
    // hourly buckets do not count cancels on their own.
    const canceled = Math.max(0, total - ok - failed);
    const totalEl = $('statsSumRequests');
    if (totalEl) { totalEl.textContent = formatNum(total); totalEl.title = formatInt(total); }
    const parts = [
      { tone: 'bc-ok', n: ok, label: t('forward.kpiSucceeded') },
      { tone: 'bc-fail', n: failed, label: t('forward.kpiFailed') },
      { tone: 'bc-cancel', n: canceled, label: t('forward.kpiCanceled') }
    ];
    const bar = $('statsSumBar');
    if (bar) {
      bar.setAttribute('aria-label', t('forward.shareAria', formatInt(ok), formatInt(failed), formatInt(canceled)));
      setHtmlIfChanged(bar, parts.filter(p => p.n).map(p =>
        '<span class="fwd-share-seg ' + p.tone + '" style="flex:' + p.n + ' 1 0"></span>').join(''));
    }
    setHtmlIfChanged($('statsSumLegend'), parts.map(p =>
      '<span class="fwd-kpi-li"><i class="bc-swatch ' + p.tone + '" aria-hidden="true"></i><b title="' + escapeAttr(formatInt(p.n)) + '">' + escapeHtml(formatNum(p.n)) +
        '</b> ' + escapeHtml(p.label) + ' <span class="muted-text">' + escapeHtml(formatShare(p.n, total)) + '</span></span>').join('') +
      '<span class="fwd-kpi-li fwd-kpi-avg muted-text" title="' + escapeAttr(t('forward.kpiAvgLatencyHint')) + '">' +
        escapeHtml(t('forward.kpiAvgLatency')) + ' <b>' + escapeHtml(total ? fwdFmtLatency(Math.round(latencySum / total)) : '—') + '</b></span>');
  }

  // Last chart payload, kept so a language switch can redraw the text built in JS.
  let fwdChartLast = null;

  // ===== Bar charts =====
  // One renderer behind the Forwarding request chart, the Stats trend and the
  // cache analytics: stacked bars over time with a y scale, x ticks, a legend, a
  // tooltip and an explicit "no data" band. fwdStackBars (the geometry) is also
  // what the provider sparkline draws with, minus the chrome.

  let fwdChartSeq = 0;
  // Hosts of charts that have bound their interaction, so a tap elsewhere can
  // dismiss every open tooltip.
  const fwdChartHosts = new Set();

  // fwdSeg describes one stacked segment. tone is the CSS class that colours both
  // the bar and its legend swatch; value reads the segment off a bucket.
  function fwdSeg(key, label, tone, value, format) {
    return { key, label, tone, cls: 'bc-seg ' + tone, value, format };
  }

  // fwdStackBars returns the SVG rects of stacked bars: one column per bucket in
  // a w x h box, segments stacked from the baseline up in segment order.
  // normalize scales every column to the full height (shares, not totals).
  // A non-zero segment is never thinner than minSeg, so a single failure stays
  // visible next to a bar of hundreds.
  function fwdStackBars(buckets, segs, o) {
    const w = o.w, h = o.h, minSeg = o.minSeg || 0;
    const n = buckets.length;
    if (!n) return '';
    const bw = w / n;
    let out = '';
    buckets.forEach((b, i) => {
      if (o.skip && o.skip(i)) return;
      const vals = segs.map(s => Math.max(0, Number(s.value(b)) || 0));
      const total = vals.reduce((a, v) => a + v, 0);
      if (!total) return;
      const denom = o.normalize ? total : o.max;
      const heights = vals.map(v => v ? Math.max(v / denom * h, minSeg) : 0);
      // Minimum heights can push a nearly full bar past the box. Take the excess
      // off the tallest segment (and scale if that is not enough) so no segment
      // is ever drawn on top of another.
      const over = heights.reduce((a, v) => a + v, 0) - h;
      if (over > 0) {
        const tall = heights.indexOf(Math.max(...heights));
        heights[tall] = Math.max(minSeg, heights[tall] - over);
        const sum = heights.reduce((a, v) => a + v, 0);
        if (sum > h) heights.forEach((v, k) => { heights[k] = v * h / sum; });
      }
      let y = h;
      segs.forEach((s, k) => {
        if (!heights[k]) return;
        y -= heights[k];
        // A hairline gap under each segment keeps neighbours of similar
        // lightness apart without relying on hue alone.
        const drawn = heights[k] > 1.5 ? heights[k] - 0.3 : heights[k];
        out += '<rect class="' + s.cls + '" x="' + (i * bw).toFixed(2) + '" y="' + y.toFixed(2) +
          '" width="' + (bw * 0.8).toFixed(2) + '" height="' + drawn.toFixed(2) + '"></rect>';
      });
    });
    return out;
  }

  // fwdFmtTick labels a time on the x axis: just the clock, with the date once
  // the series crosses a calendar day (showDate).
  function fwdFmtTick(ms, showDate) {
    const d = new Date(ms);
    const time = d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    if (!showDate) return time;
    return d.toLocaleDateString(appLocale(), { day: 'numeric', month: 'short' }) + ' ' + time;
  }

  // fwdNiceTop rounds the tallest value up to a round top (1, 1.5, 2, 3, 4, 5, 6
  // or 8 times a power of ten) whose half is a whole number, so the axis can
  // label 0, the middle and the top with values a reader can use.
  function fwdNiceTop(max) {
    if (!(max > 2)) return 2;
    const p = Math.pow(10, Math.floor(Math.log10(max)));
    for (const m of [1, 1.5, 2, 3, 4, 5, 6, 8]) {
      const top = m * p;
      if (top >= max && Number.isInteger(top / 2)) return top;
    }
    return 10 * p;
  }

  // Candidate spacings for time-axis labels, smallest first. Each one up to a day
  // divides a day evenly, so labels land on the same clock times every day.
  const FWD_TICK_STEPS = [1, 2, 5, 10, 15, 30, 60, 120, 180, 360, 720, 1440, 2880].map(m => m * 60000);

  // fwdTimeTicks picks the buckets to label: the ones that start on a round local
  // time (:00/:15/:30/:45, whole hours, midnight) at the smallest spacing that
  // gives at most five labels. A series that holds fewer than two round times
  // falls back to five evenly spaced buckets.
  function fwdTimeTicks(buckets, startOf, bucketMs) {
    const n = buckets.length;
    const starts = buckets.map(startOf);
    for (const step of FWD_TICK_STEPS) {
      if (step < bucketMs) continue;
      const idx = [];
      starts.forEach((ms, i) => {
        const local = ms - new Date(ms).getTimezoneOffset() * 60000;
        if (local % step === 0) idx.push(i);
      });
      if (idx.length > 5) continue;
      if (idx.length >= 2) return idx;
      break;
    }
    return Array.from(new Set([0, 0.25, 0.5, 0.75, 1].map(f => Math.min(n - 1, Math.round(f * (n - 1))))));
  }

  // fwdBarChart draws stacked bars into host.
  //   buckets, startOf(b) -> ms, bucketMs   the series and its resolution
  //   segments                              [fwdSeg(...)] stacked bottom to top
  //   yFormat, unitLabel                    y scale text and what one bar counts
  //   normalize                             every bar as a share of its own total
  //   noDataBefore                          ms; earlier buckets have no data (a
  //                                         restart), which is not zero requests
  //   isGap(b) -> bool | {band, tip}        a bucket inside the series that has no
  //                                         data, hatched like the span before
  //                                         coverage; true is a hole in the store,
  //                                         an object names another reason
  //   fmtTick(ms), fmtHead(start, end)      axis label and tooltip heading, for
  //                                         buckets that are not clock times (days)
  //   tipExtra(b) -> html, onSelect(b, i)   extra tooltip lines; click/Enter handler
  //   clickHint                             tooltip line for selectable buckets
  //   summary, emptyText                    accessible description; text when empty
  // Zero inside the covered span is drawn as an empty column on the baseline;
  // the span before coverage and every gap are hatched and the tooltip says why.
  function fwdBarChart(host, o) {
    if (!host) return;
    const buckets = o.buckets || [];
    const n = buckets.length;
    const segs = o.segments;
    // The charts redraw on every live refresh. When nothing they show has changed
    // (same buckets, labels and coverage) keep the DOM, so a tooltip someone is
    // reading or a focused plot survives an idle refresh.
    const gaps = o.isGap ? buckets.map(b => o.isGap(b) || false) : null;
    const sig = JSON.stringify([buckets, segs.map(s => s.label), o.unitLabel, o.summary, o.noDataBefore || 0, !!o.normalize, o.emptyText,
      gaps ? gaps.map(g => (g === true ? 1 : g ? g.band : 0)) : 0, o.clickHint || '']);
    if (host._bcSig === sig && host.firstChild) return;
    host._bcSig = sig;
    // Remember where the reader was, to put them back after the redraw.
    const prev = host._bc ? host._bc.active : -1;
    const plotFocused = !!(host.contains(document.activeElement) && document.activeElement.classList.contains('bc-plot'));
    const totals = buckets.map(b => segs.reduce((a, s) => a + Math.max(0, Number(s.value(b)) || 0), 0));
    const sum = totals.reduce((a, v) => a + v, 0);
    host._bc = null;
    // o.empty lets the caller decide emptiness by what the series counts (requests)
    // rather than by the plotted metric: failed requests with zero tokens are not
    // "no activity".
    if (!n || (o.empty !== undefined ? o.empty : !sum)) {
      host.innerHTML = '<div class="muted-text text-xs" style="padding:1rem 0;">' + escapeHtml(o.emptyText) + '</div>';
      return;
    }
    // Buckets that end before coverage began carry no data at all.
    let blind = 0;
    if (o.noDataBefore) while (blind < n && o.startOf(buckets[blind]) + o.bucketMs <= o.noDataBefore) blind++;
    const anyGap = !!gaps && gaps.some(Boolean);
    // Consecutive gap buckets are drawn as one hatched band.
    let gapBands = '';
    for (let i = 0; anyGap && i < n; i++) {
      if (!gaps[i] || i < blind) continue;
      let j = i;
      while (j + 1 < n && gaps[j + 1]) j++;
      gapBands += '<div class="bc-nodata" style="left:' + (i * 100 / n).toFixed(3) + '%;width:' + ((j - i + 1) * 100 / n).toFixed(3) + '%"></div>';
      i = j;
    }
    const max = o.normalize ? 100 : fwdNiceTop(Math.max(...totals));
    const scale = max || 1;
    const pct = x => (x * 100 / n).toFixed(3) + '%';
    const showDate = new Date(o.startOf(buckets[0])).toDateString() !== new Date(o.startOf(buckets[n - 1])).toDateString();

    // Each label sits under the middle of the bar it names (bars fill the left
    // 80% of their slot); labels at the ends are kept inside the plot.
    const tickText = ms => o.fmtTick ? o.fmtTick(ms) : fwdFmtTick(ms, showDate);
    const ticks = fwdTimeTicks(buckets, o.startOf, o.bucketMs).map(i => {
      const at = (i + 0.4) / n;
      const edge = at < 0.08 ? ' bc-x-start' : at > 0.92 ? ' bc-x-end' : '';
      return '<span class="bc-x-tick' + edge + '" style="left:' + (at * 100).toFixed(3) + '%">' +
        escapeHtml(tickText(o.startOf(buckets[i]))) + '</span>';
    }).join('');

    const used = segs.filter(s => buckets.some((b, i) => i >= blind && !(gaps && gaps[i]) && (Number(s.value(b)) || 0) > 0));
    const legend = used.map(s => '<span class="bc-legend-item"><i class="bc-swatch ' + s.tone + '" aria-hidden="true"></i>' +
      escapeHtml(s.label) + '</span>').join('') +
      (blind ? '<span class="bc-legend-item"><i class="bc-swatch bc-swatch--nodata" aria-hidden="true"></i>' +
        escapeHtml(t('chart.noDataBand', fwdFmtTick(o.noDataBefore, showDate))) + '</span>' : '') +
      (anyGap ? [...new Set(gaps.filter((g, i) => g && i >= blind).map(g => (g === true ? t('chart.gapBand') : g.band)))]
        .map(label => '<span class="bc-legend-item"><i class="bc-swatch bc-swatch--nodata" aria-hidden="true"></i>' +
          escapeHtml(label) + '</span>').join('') : '');

    host.innerHTML =
      '<div class="bc">' +
        '<div class="bc-unit">' + escapeHtml(o.unitLabel) + '</div>' +
        '<div class="bc-y"><span>' + escapeHtml(o.normalize ? '100%' : o.yFormat(max)) + '</span><span>' +
          escapeHtml(o.normalize ? '50%' : o.yFormat(max / 2)) + '</span><span>' +
          escapeHtml(o.normalize ? '0%' : o.yFormat(0)) + '</span></div>' +
        '<div class="bc-plot" tabindex="0" role="group" aria-roledescription="chart" aria-label="' +
          escapeAttr(o.summary + ' ' + t('chart.keysHint')) + '">' +
          (blind ? '<div class="bc-nodata" style="width:' + pct(blind) + '"></div>' : '') + gapBands +
          '<div class="bc-mid" style="left:' + pct(blind) + '"></div>' +
          '<div class="bc-base" style="left:' + pct(blind) + '"></div>' +
          '<div class="bc-hover" style="width:' + pct(1) + '" hidden></div>' +
          '<svg class="bc-svg" viewBox="0 0 100 40" preserveAspectRatio="none" aria-hidden="true">' +
            fwdStackBars(buckets, segs, { w: 100, h: 40, max: scale, normalize: !!o.normalize, minSeg: 0.8, skip: i => i < blind || !!(gaps && gaps[i]) }) +
          '</svg>' +
          '<div class="bc-tip" role="tooltip" hidden></div>' +
        '</div>' +
        '<div class="bc-x">' + ticks + '</div>' +
        '<div class="bc-legend">' + legend + '</div>' +
        '<div class="sr-only" aria-live="polite"></div>' +
      '</div>';
    host._bc = { o, buckets, n, blind, gaps, showDate, active: -1 };
    fwdBarChartBind(host);
    // A redraw replaces the plot element: hand focus and the open tooltip back.
    if (plotFocused) {
      const plot = host.querySelector('.bc-plot');
      if (plot) plot.focus({ preventScroll: true });
    }
    if (prev >= 0 && prev < n && (plotFocused || host._bcPointerInside)) fwdBarChartShow(host, prev);
  }

  // fwdBarChartTip is the tooltip body for one bucket: its time range, then each
  // segment's value, or the reason there is no data.
  function fwdBarChartTip(host, i) {
    const c = host._bc, o = c.o, b = c.buckets[i];
    const start = o.startOf(b);
    const end = start + o.bucketMs;
    const head = o.fmtHead ? o.fmtHead(start, end)
      : fwdFmtTick(start, c.showDate) + ' – ' + new Date(end).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    if (c.gaps && c.gaps[i] && i >= c.blind) {
      const why = c.gaps[i] === true ? t('chart.gapTip') : c.gaps[i].tip;
      return { html: '<strong>' + escapeHtml(head) + '</strong><div>' + escapeHtml(why) + '</div>', text: head + '. ' + why };
    }
    if (i < c.blind) {
      return { html: '<strong>' + escapeHtml(head) + '</strong><div>' + escapeHtml(t('chart.noDataTip', fwdFmtTick(o.noDataBefore, c.showDate))) + '</div>', text: head + '. ' + t('chart.noDataTip', fwdFmtTick(o.noDataBefore, c.showDate)) };
    }
    const vals = o.segments.map(s => ({ s, v: Math.max(0, Number(s.value(b)) || 0) }));
    const total = vals.reduce((a, x) => a + x.v, 0);
    const fmt = o.tipFormat || o.yFormat;
    const show = x => x.s.format ? x.s.format(x.v, b) : fmt(x.v);
    const lines = vals.map(x => '<div class="bc-tip-row"><i class="bc-swatch ' + x.s.tone + '" aria-hidden="true"></i>' +
      escapeHtml(x.s.label) + ' <b>' + escapeHtml(show(x)) + '</b>' +
      (o.normalize && total ? ' <span class="muted-text">(' + Math.round(x.v * 100 / total) + '%)</span>' : '') + '</div>').join('');
    const extra = o.tipExtra ? o.tipExtra(b) : '';
    const hint = o.onSelect && (!o.selectable || o.selectable(b)) ? '<div class="bc-tip-hint">' + escapeHtml(o.clickHint || t('chart.clickHint')) + '</div>' : '';
    const text = head + '. ' + vals.map(x => x.s.label + ' ' + show(x)).join(', ');
    return { html: '<strong>' + escapeHtml(head) + '</strong>' + lines + extra + hint, text };
  }

  // fwdBarChartShow highlights bucket i and shows its tooltip, kept inside the plot.
  function fwdBarChartShow(host, i) {
    const c = host._bc;
    if (!c) return;
    const plot = host.querySelector('.bc-plot');
    const tip = host.querySelector('.bc-tip');
    const hover = host.querySelector('.bc-hover');
    if (!plot || !tip || !hover) return;
    // Pointer moves inside one bar fire constantly; do not rewrite the tooltip or
    // re-announce it to a screen reader for the same bar.
    if (c.active === i && !tip.hidden) return;
    c.active = i;
    const body = fwdBarChartTip(host, i);
    tip.innerHTML = body.html;
    tip.hidden = false;
    hover.hidden = false;
    hover.style.left = (i * 100 / c.n).toFixed(3) + '%';
    const plotW = plot.clientWidth;
    const tipW = tip.offsetWidth;
    const center = (i + 0.5) * plotW / c.n;
    tip.style.left = Math.max(0, Math.min(plotW - tipW, center - tipW / 2)) + 'px';
    const live = host.querySelector('[aria-live]');
    if (live) live.textContent = body.text;
  }

  function fwdBarChartHide(host) {
    const c = host._bc;
    if (c) c.active = -1;
    const tip = host.querySelector('.bc-tip');
    const hover = host.querySelector('.bc-hover');
    if (tip) tip.hidden = true;
    if (hover) hover.hidden = true;
  }

  // fwdBarChartBind attaches the interaction once per host. Handlers are
  // delegated and read the host's current chart, so re-rendering the chart (every
  // refresh replaces its innerHTML) never needs to rebind.
  function fwdBarChartBind(host) {
    if (host._bcBound) return;
    host._bcBound = true;
    const indexAt = e => {
      const plot = e.target.closest && e.target.closest('.bc-plot');
      const c = host._bc;
      if (!plot || !c) return -1;
      const r = plot.getBoundingClientRect();
      return Math.max(0, Math.min(c.n - 1, Math.floor((e.clientX - r.left) / r.width * c.n)));
    };
    const select = i => {
      const c = host._bc;
      if (!c || i < 0 || i < c.blind || (c.gaps && c.gaps[i]) || !c.o.onSelect) return;
      if (c.o.selectable && !c.o.selectable(c.buckets[i])) return;
      c.o.onSelect(c.buckets[i], i);
    };
    host.addEventListener('pointermove', e => {
      const i = indexAt(e);
      host._bcPointerInside = i >= 0;
      if (i < 0) fwdBarChartHide(host); else fwdBarChartShow(host, i);
    });
    // A finger lifting is a pointerleave too; a touch tooltip stays until the next
    // tap elsewhere (below), a mouse tooltip goes when the mouse does.
    host.addEventListener('pointerleave', e => {
      if (e.pointerType !== 'mouse') return;
      host._bcPointerInside = false;
      fwdBarChartHide(host);
    });
    fwdChartHosts.add(host);
    if (!fwdChartHosts.dismissBound) {
      fwdChartHosts.dismissBound = true;
      document.addEventListener('pointerdown', e => {
        if (e.target.closest && e.target.closest('.bc-plot')) return;
        fwdChartHosts.forEach(h => { h._bcPointerInside = false; fwdBarChartHide(h); });
      });
    }
    // Touch has no hover: the first tap on a bar shows its tooltip, a second tap
    // on the same bar opens it. A mouse click opens at once.
    host.addEventListener('pointerdown', e => {
      host._bcTouch = e.pointerType !== 'mouse';
      if (!host._bcTouch) return;
      const i = indexAt(e);
      if (i >= 0) { host._bcPointerInside = true; fwdBarChartShow(host, i); }
    });
    host.addEventListener('click', e => {
      const i = indexAt(e);
      if (host._bcTouch && host._bcTapped !== i) { host._bcTapped = i; return; }
      host._bcTapped = -1;
      select(i);
    });
    host.addEventListener('focusout', e => {
      if (e.target.closest && e.target.closest('.bc-plot')) fwdBarChartHide(host);
    });
    host.addEventListener('keydown', e => {
      const c = host._bc;
      if (!c || !e.target.closest || !e.target.closest('.bc-plot')) return;
      // Alt/Cmd+Arrow is the browser's history navigation, not ours.
      if (e.altKey || e.ctrlKey || e.metaKey) return;
      let i = c.active < 0 ? c.n - 1 : c.active;
      if (e.key === 'ArrowLeft') i = Math.max(0, i - 1);
      else if (e.key === 'ArrowRight') i = Math.min(c.n - 1, i + 1);
      else if (e.key === 'Home') i = 0;
      else if (e.key === 'End') i = c.n - 1;
      else if (e.key === 'Escape') { fwdBarChartHide(host); return; }
      else if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); select(c.active < 0 ? c.n - 1 : c.active); return; }
      else return;
      e.preventDefault();
      fwdBarChartShow(host, i);
    });
    host.addEventListener('focusin', e => {
      const c = host._bc;
      if (c && c.active < 0 && e.target.closest && e.target.closest('.bc-plot') && e.target.matches(':focus-visible')) fwdBarChartShow(host, c.n - 1);
    });
  }

  // Segment sets shared by the request-count charts.
  function fwdBucketSuccess(b) {
    return b.success != null ? b.success : Math.max(0, (b.requests || 0) - (b.failed || 0));
  }

  function fwdRequestSegments() {
    return [
      fwdSeg('ok', t('chart.segOk'), 'bc-ok', fwdBucketSuccess),
      fwdSeg('failed', t('chart.segFailed'), 'bc-fail', b => b.failed || 0),
      // Canceled requests count in neither success nor failed; named so the
      // columns still add up to the request total.
      fwdSeg('canceled', t('chart.segCanceled'), 'bc-cancel', b => Math.max(0, (b.requests || 0) - fwdBucketSuccess(b) - (b.failed || 0)))
    ];
  }

  // fwdBucketTipExtra adds tokens and average latency to a request-count tooltip.
  function fwdBucketTipExtra(b) {
    let h = '';
    const tokens = (b.inputTokens || 0) + (b.outputTokens || 0);
    if (tokens) h += '<div class="bc-tip-row">' + escapeHtml(t('chart.tipTokens', formatNum(tokens))) + '</div>';
    if (b.requests && b.avgLatencyMs) h += '<div class="bc-tip-row">' + escapeHtml(t('chart.tipLatency', fwdFmtLatency(b.avgLatencyMs))) + '</div>';
    return h;
  }

  // A failure rate above FWD_ALERT_FAIL_RATE of the last hour's requests turns the
  // failure chip red, from FWD_ALERT_MIN_FAILED failures up, so one error among a
  // handful of requests does not read as an incident.
  const FWD_ALERT_FAIL_RATE = 0.05;
  const FWD_ALERT_MIN_FAILED = 3;

  // fwdRecentMetricsHtml is the last-60-minutes figures: the failure chip, the
  // cancels and the latency percentiles of the same window.
  function fwdRecentMetricsHtml(reqs, failed, canceled, pct) {
    let chip;
    if (!reqs) {
      chip = '<span class="fwd-state">' + escapeHtml(t('forward.recentNone')) + '</span>';
    } else {
      const alert = failed / reqs > FWD_ALERT_FAIL_RATE && failed >= FWD_ALERT_MIN_FAILED;
      const threshold = FWD_ALERT_FAIL_RATE.toLocaleString(appLocale(), { style: 'percent' });
      chip = '<span class="fwd-state' + (alert ? ' fwd-state--alert' : '') + '" title="' +
        escapeAttr(t(alert ? 'forward.failAlertHint' : 'forward.failOkHint', threshold, String(FWD_ALERT_MIN_FAILED))) + '">' +
        '<i class="fa-solid ' + (alert ? 'fa-triangle-exclamation' : 'fa-circle-check') + '" aria-hidden="true"></i>' +
        escapeHtml(t('forward.recentFailed', formatShare(failed, reqs), formatNum(failed))) + '</span>';
    }
    const cancel = canceled
      ? '<span class="muted-text">' + escapeHtml(t('forward.recentCanceled', formatNum(canceled))) + '</span>' : '';
    const lat = pct && pct.count
      ? '<span class="fwd-pcts" title="' + escapeAttr(t('forward.pctHint', formatInt(pct.count))) + '">' +
        ['p50', 'p95', 'p99'].map(k => '<span><span class="muted-text">' + k + '</span> <b>' +
          escapeHtml(fwdFmtLatency(pct[k])) + '</b></span>').join('') + '</span>'
      : '<span class="muted-text">' + escapeHtml(t('forward.pctNone')) + '</span>';
    return chip + cancel + lat;
  }

  // renderForwardChart fills the last-60-minutes row of the KPI strip (requests,
  // failures, cancels, latency percentiles, sparkline) and the per-minute chart
  // the sparkline expands into. pct covers the same window as series.
  function renderForwardChart(series, pct) {
    fwdChartLast = { series: series, pct: pct };
    const r = forwardStats.retention;
    const reqs = series.reduce((n, b) => n + (b.requests || 0), 0);
    const failed = series.reduce((n, b) => n + (b.failed || 0), 0);
    const ok = series.reduce((n, b) => n + fwdBucketSuccess(b), 0);
    const canceled = Math.max(0, reqs - ok - failed);
    const host = $('fwdChart');
    if (host) {
      fwdBarChart(host, {
        buckets: series,
        startOf: b => b.minute * 60000,
        bucketMs: 60000,
        segments: fwdRequestSegments(),
        yFormat: formatNum,
        unitLabel: t('chart.unitReqMin'),
        noDataBefore: r ? r.minuteSinceMs : 0,
        emptyText: t('forward.noData'),
        summary: t('chart.summaryRequests', formatNum(reqs), formatNum(failed)),
        tipExtra: fwdBucketTipExtra
      });
    }
    const countEl = $('fwdRecentRequests');
    if (countEl) { countEl.textContent = formatNum(reqs); countEl.title = formatInt(reqs); }
    setHtmlIfChanged($('fwdRecentMetrics'), fwdRecentMetricsHtml(reqs, failed, canceled, pct));
    const spark = $('fwdRecentSpark');
    if (spark) {
      const top = Math.max(1, ...series.map(b => b.requests || 0));
      setHtmlIfChanged(spark, series.length
        ? '<svg viewBox="0 0 100 24" preserveAspectRatio="none">' +
          fwdStackBars(series, fwdRequestSegments(), { w: 100, h: 24, max: top, minSeg: 0.8 }) + '</svg>'
        : '');
    }
  }

  const FWD_CHART_OPEN_KEY = 'kiro_fwd_chart_open';
  // setForwardChartOpen shows or hides the per-minute chart under the KPI strip
  // and remembers the choice for this browser.
  function setForwardChartOpen(open) {
    const panel = $('fwdChartPanel');
    const btn = $('fwdChartToggle');
    if (!panel || !btn) return;
    panel.hidden = !open;
    btn.setAttribute('aria-expanded', String(open));
    try { localStorage.setItem(FWD_CHART_OPEN_KEY, open ? '1' : '0'); } catch (e) { /* storage blocked: not remembered */ }
  }

  function setForwardMoreMenu(open) {
    const btn = $('forwardMoreBtn');
    const menu = $('forwardMoreMenu');
    if (!btn || !menu) return;
    menu.hidden = !open;
    btn.setAttribute('aria-expanded', String(open));
    if (open) {
      const first = menu.querySelector('[role="menuitem"]');
      if (first) first.focus({ preventScroll: true });
    }
  }

  function populateForwardProviderFilter() {
    const sel = $('fwdFilterProvider');
    if (!sel) return;
    const cur = sel.value;
    const opts = ['<option value="">' + escapeHtml(t('forward.allProviders')) + '</option>'];
    forwardStats.providers.forEach(p => {
      opts.push('<option value="' + escapeAttr(p.providerId) + '">' + escapeHtml(p.providerName || p.providerId) + '</option>');
    });
    sel.innerHTML = opts.join('');
    sel.value = cur;
  }

  // fmtAgo renders a past moment relative to now, coarsely: the list stat lines
  // only need to say which of two rows was used more recently, and the exact time
  // is one hover away on the same text.
  function fmtAgo(ms) {
    const secs = Math.max(0, (Date.now() - ms) / 1000);
    if (secs < 60) return t('upstreams.agoJustNow');
    if (secs < 3600) return t('upstreams.agoMinutes', String(Math.floor(secs / 60)));
    if (secs < 86400) return t('upstreams.agoHours', String(Math.floor(secs / 3600)));
    return t('upstreams.agoDays', String(Math.floor(secs / 86400)));
  }

  // inlineStatHtml is the one-line all-time summary on a provider or route card.
  // It ends on "last used", which together with the request count is exactly what
  // the default list sort ranks by.
  function inlineStatHtml(st, extra) {
    let line = t('forward.inlineStat', formatNum(st.requests || 0), formatNum(st.success || 0), formatNum(st.failed || 0), fwdFmtLatency(st.avgLatencyMs));
    const tokens = (st.inputTokens || 0) + (st.outputTokens || 0);
    if (tokens) line += ' · ' + t('stats.inlineTokens', formatNum(tokens));
    if (extra) line += extra;
    // These are lifetime counters, unlike the range-scoped Stats rows.
    let html = scopeAllTimeTag() + ' ' + escapeHtml(line);
    if (st.lastUsed) {
      html += ' · <span title="' + escapeAttr(fwdFmtWhen(st.lastUsed)) + '">' +
        escapeHtml(t('upstreams.lastUsed', fmtAgo(st.lastUsed))) + '</span>';
    }
    return html;
  }

  // Inline mini-stat line on each provider card.
  function renderProviderInlineStats() {
    const byId = {};
    forwardStats.providers.forEach(p => { byId[p.providerId] = p; });
    qsa('#upstreamsList [data-fwd-inline-for]').forEach(el => {
      const p = byId[el.dataset.fwdInlineFor];
      if (!p || !p.requests) { setHtmlIfChanged(el, ''); return; }
      setHtmlIfChanged(el, inlineStatHtml(p, p.rpm ? ' · ' + t('stats.inlineRpm', fwdFmtRate(p.rpm)) : ''));
    });
  }

  // Inline mini-stat line on each route card, from the per-route counters that
  // /forward-stats has always returned but no view used to show.
  function renderRouteInlineStats() {
    const byId = {};
    (forwardStats.routes || []).forEach(r => { byId[r.routeId] = r; });
    qsa('#modelRoutesList [data-route-inline-for]').forEach(el => {
      const r = byId[el.dataset.routeInlineFor];
      setHtmlIfChanged(el, r && r.requests ? inlineStatHtml(r, '') : '');
    });
  }

  // clearListFilters resets one list to its unfiltered first page, boxes included.
  function clearListFilters(kind) {
    const isProv = kind === 'prov';
    const view = isProv ? provListView : routeListView;
    if (isProv) provSearch = ''; else routeSearch = '';
    const box = $(isProv ? 'upstreamProvSearch' : 'upstreamRouteSearch');
    if (box) box.value = '';
    view.status = '';
    view.activity = '';
    view.page = 0;
    view.keep.clear();
    ['Status', 'Activity'].forEach(suffix => {
      const el = $((isProv ? 'upstreamProv' : 'upstreamRoute') + suffix);
      if (el) { el.value = ''; syncCustomSelect(el); }
    });
  }

  // revealNewListItem shows a provider or route the operator just created. With no
  // traffic yet it ranks in the "never used" tier, i.e. on the last page of the
  // default sort, so without this the row they meant to add keys or targets to
  // would vanish on save. Filters that exclude it are cleared, its page is opened,
  // and the card flashes once.
  function revealNewListItem(kind, before) {
    const isProv = kind === 'prov';
    const seen = new Set((before || []).map(x => x.id));
    const added = (isProv ? upstreamCache.providers : upstreamCache.routes).find(x => x.id && !seen.has(x.id));
    if (!added) return;
    const view = isProv ? provListView : routeListView;
    const model = isProv ? providerListModel : routeListModel;
    let at = model().items.findIndex(r => r.id === added.id);
    if (at < 0) {
      clearListFilters(kind);
      at = model().items.findIndex(r => r.id === added.id);
    }
    if (at < 0) return;
    view.page = Math.floor(at / view.pageSize);
    if (isProv) renderProviders(); else renderModelRoutes();
    const el = document.querySelector(isProv
      ? '#upstreamsList [data-upstream-id="' + cssEscape(added.id) + '"]'
      : '#modelRoutesList [data-route-id="' + cssEscape(added.id) + '"]');
    if (!el) return;
    el.scrollIntoView({ block: 'nearest' });
    el.classList.add('is-just-added');
    setTimeout(() => el.classList.remove('is-just-added'), 1600);
  }

  // resortListIfStale redraws a list after fresh counters arrive, but only when they
  // change the rows on screen or their order. Called once per visit to the view
  // (from its route enter hook), never from background refreshes: a list that
  // reshuffles on its own moves the card the operator is about to click.
  // applyProvidersParams applies a status filter from a drill-down link
  // (status=enabled|disabled), clearing the other filters.
  function applyProvidersParams(params) {
    const status = params ? params.get('status') : '';
    if (status !== 'enabled' && status !== 'disabled') return;
    clearListFilters('prov');
    provListView.status = status;
    const sel = $('upstreamProvStatus');
    if (sel) { sel.value = status; syncCustomSelect(sel); }
    renderProviders();
  }

  // revealProviderParam opens one provider from a drill-down link
  // (provider=<id>): the list is filtered to its name, and its detail panel is
  // opened and scrolled into view. An unknown id leaves the list as it is.
  function revealProviderParam(params) {
    const id = params ? params.get('provider') : '';
    if (!id) return;
    const entry = upstreamCache.providers.find(x => x.id === id);
    if (!entry) return;
    clearListFilters('prov');
    provSearch = entry.name || entry.baseUrl || '';
    const box = $('upstreamProvSearch');
    if (box) box.value = provSearch;
    renderProviders();
    const list = $('upstreamsList');
    const btn = list && list.querySelector('[data-upstream-action="details"][data-id="' + cssEscape(id) + '"]');
    const host = list && list.querySelector('[data-provider-detail="' + cssEscape(id) + '"]');
    if (btn && host && host.classList.contains('hidden')) toggleProviderDetail(id, btn, list);
    const card = list && list.querySelector('[data-upstream-id="' + cssEscape(id) + '"]');
    if (card) requestAnimationFrame(() => card.scrollIntoView({ block: 'start' }));
  }

  function resortListIfStale(kind) {
    if (kind === 'prov') {
      if (upstreamCache.providers.length && listSignature(providerListModel()) !== provListView.renderedSig) renderProviders();
    } else if (upstreamCache.routes.length && listSignature(routeListModel()) !== routeListView.renderedSig) {
      renderModelRoutes();
    }
  }

  // ===== Per-provider detail panel =====
  // One panel renderer serves two surfaces with different scopes: the card on
  // the Forwarding tab (all-time) and the row drill-down on the Stats tab (the
  // selected range). State is keyed by "surface:providerId", so loading,
  // caching and re-rendering one surface can never overwrite the other. A single
  // slot per provider once let a live-event refresh drop all-time figures into
  // the panel under a "Last hour" row.

  const PD_ROOT = { fwd: '#upstreamsList', stats: '#statsTableBody' };
  const providerDetailCache = {}; // "surface:id" -> last loaded detail payload
  const openProviderDetails = {}; // "surface:id" -> true while expanded
  const providerDetailSeq = {};   // "surface:id" -> number of the newest request

  function pdKey(surface, id) { return surface + ':' + id; }
  function pdSplitKey(key) {
    const i = key.indexOf(':');
    return { surface: key.slice(0, i), id: key.slice(i + 1) };
  }
  function pdSurfaceOfScope(scope) { return scope && scope.id === 'statsTableBody' ? 'stats' : 'fwd'; }
  function pdHosts(surface, id) {
    return qsa(PD_ROOT[surface] + ' [data-provider-detail="' + cssEscape(id) + '"]');
  }
  function pdOpenIds(surface) {
    return Object.keys(openProviderDetails).map(pdSplitKey).filter(k => k.surface === surface).map(k => k.id);
  }
  // pdWindow is the headline-number scope of a surface: null is all-time.
  function pdWindow(surface) { return surface === 'stats' ? statsDetailWindowParams() : null; }
  function pdScopeKey(win) { return win ? JSON.stringify(win) : 'all'; }

  function fwdFmtRate(n) {
    if (!n) return '0';
    return n >= 10 ? formatNum(Math.round(n)) : n.toFixed(1);
  }

  // fwdFmtPct renders a success rate. The API sends -1 for "no traffic yet",
  // which must read as unknown rather than 0%.
  function fwdFmtPct(v) {
    if (v == null || v < 0) return '—';
    return v.toFixed(1) + '%';
  }

  function fwdFmtCost(v, isPool) {
    if (!v) return '—';
    const n = v >= 1 ? v.toFixed(2) : v.toFixed(4);
    return isPool ? t('stats.creditsValue', n) : '$' + n;
  }

  function fwdFmtWhen(ms) {
    if (!ms) return '—';
    return new Date(ms).toLocaleString();
  }

  // fwdFmtSince renders the start of a window as a clock time, adding the date
  // only when it is not today, so "since 11:03" stays short on the common case.
  function fwdFmtSince(ms) {
    if (!ms) return '';
    const d = new Date(ms);
    const time = d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    if (d.toDateString() === new Date().toDateString()) return time;
    return d.toLocaleDateString(appLocale(), { day: 'numeric', month: 'short' }) + ' ' + time;
  }

  // ---- Scope tags ----
  // Every aggregate on these screens covers one of four windows, and mixing them
  // silently is how a 111-request row ends up beside a 29.8K-request panel:
  //   range  the range selected on the Stats tab (server-side window)
  //   all    lifetime counters, saved to disk, survive restarts
  //   recent figures computed from the in-memory event log (latency percentiles)
  //   log    the event log itself
  //   mem    the per-minute series (charts, ranges up to two hours)
  // recent, log and mem are memory-only and emptied by a restart, so their tags
  // carry the time they actually start from.
  const SCOPE_ICON = {
    range: 'fa-regular fa-clock',
    all: 'fa-solid fa-infinity',
    recent: 'fa-solid fa-hourglass-half',
    log: 'fa-solid fa-hourglass-half',
    mem: 'fa-solid fa-hourglass-half'
  };

  // The hint is a mouse tooltip and also read out by screen readers; sighted
  // keyboard and touch users get the same caveats in the visible notes beside
  // each chart, which is why the tags themselves are not tab stops.
  function scopeTag(kind, text, hint) {
    return '<span class="scope-tag scope-tag--' + kind + '"' +
      (hint ? ' title="' + escapeAttr(hint) + '"' : '') + '>' +
      '<i class="' + SCOPE_ICON[kind] + '" aria-hidden="true"></i>' + escapeHtml(text) +
      (hint ? '<span class="sr-only"> — ' + escapeHtml(hint) + '</span>' : '') + '</span>';
  }

  // setHtmlIfChanged skips the write when the markup is the same as last time.
  // These mounts refresh every couple of seconds under live traffic, and
  // replacing their children would dismiss a tooltip someone is reading.
  function setHtmlIfChanged(el, html) {
    if (!el || el._html === html) return;
    el._html = html;
    el.innerHTML = html;
  }

  function scopeRangeTag(label) {
    return scopeTag('range', t('scope.range', label), t('scope.rangeHint'));
  }

  function scopeAllTimeTag() {
    return scopeTag('all', t('scope.allTime'), t('scope.allTimeHint'));
  }

  // scopeMemoryTag covers the memory-only windows (kind recent, log or mem). The
  // ring and the per-minute series start empty on every restart, so the tag
  // names the moment coverage begins instead of implying history it does not hold.
  function scopeMemoryTag(kind) {
    const r = forwardStats.retention;
    const cap = r && r.eventRingCapacity ? formatNum(r.eventRingCapacity) : '—';
    // The per-minute series is pruned to a rolling window, so it can start later
    // than the event log; each memory-only view reports its own start.
    const from = r ? (kind === 'mem' ? r.minuteSinceMs : r.eventLogSinceMs) : 0;
    const since = fwdFmtSince(from);
    const text = since ? t('scope.' + kind, since) : t('scope.' + kind + 'NoTime');
    return scopeTag(kind, text, t('scope.' + kind + 'Hint', cap));
  }

  // A range is captured as data ({custom, hours}) and turned into text only when
  // it is drawn, so a language switch re-labels it instead of leaving the words
  // it was captured in.
  function statsRangeSnapshot() {
    return {
      custom: statsCustomRange ? { from: statsCustomRange.from, to: statsCustomRange.to } : null,
      hours: statsHistoryHours
    };
  }
  function statsRangeLabelOf(r) {
    return r.custom ? fmtRangeLabel(r.custom.from, r.custom.to) : (r.hours ? rangeLabel(r.hours) : t('stats.rangeAll'));
  }
  // statsRangeIsAll: the All time choice, stored as hours 0 with no custom window.
  function statsRangeIsAll(r) {
    return !r.custom && !r.hours;
  }
  // statsRangeTag tags figures with their range; All time gets the lifetime tag,
  // which says the counters are saved to disk.
  function statsRangeTag(r) {
    return statsRangeIsAll(r) ? scopeAllTimeTag() : scopeRangeTag(statsRangeLabelOf(r));
  }

  // statsRangeInMemory: ranges that reach back less than two hours are served
  // from the per-minute memory (a preset of 1-2 h, or a custom window that
  // starts inside it), the same rule the server uses to pick minute buckets.
  function statsRangeInMemory() {
    return statsCustomRange
      ? statsCustomRange.from >= Date.now() - 120 * 60000
      : statsHistoryHours > 0 && statsHistoryHours * 60 <= 120;
  }

  // statsWindowScope is the scope of the data behind the Stats table, recorded
  // when a response lands (null = the rows are the all-time fallback). The tag
  // reads this, not the live selector, so it can never describe a different
  // range than the rows beside it.
  let statsWindowScope = null;

  // renderScopeTags fills the scope tags that depend on live state (retention,
  // the loaded range) or on the language, so it runs after each stats load and
  // on a language switch.
  function renderScopeTags() {
    const set = (id, html) => setHtmlIfChanged($(id), html);
    // The per-minute series starts empty on a restart; the memory tag shows only
    // while that leaves the 60-minute row short of a full hour.
    const r = forwardStats.retention;
    set('fwdRecentScope', scopeTag('range', t('scope.last60'), t('scope.last60Hint')) +
      (r && r.minuteSinceMs > Date.now() - 3600000 ? scopeMemoryTag('mem') : ''));
    set('fwdEventsScope', scopeMemoryTag('log'));
    const sc = statsWindowScope;
    set('statsScopeLine', sc
      ? statsRangeTag(sc.range) + (sc.inMemory ? scopeMemoryTag('mem') : '')
      : scopeAllTimeTag());
  }

  // fwdFmtTokens renders one token count compactly for a table cell. null or
  // undefined means the upstream never reported the figure and must read as
  // unknown, never as zero.
  function fwdFmtTokens(n) {
    if (n == null) return '—';
    return formatNum(n);
  }

  // fwdTokenCell renders an IN/OUT cell, strictly tri-state. The nested usage
  // object's inputTokens/outputTokens pointers are the canonical presence
  // record: non-nil = the upstream reported the figure (0 renders as "0"), nil
  // = unknown (renders as "—", even when other breakdowns exist — a stream
  // that died before the final usage frame knows its input but not its
  // output). Events without a usage object fall back to the flat totals, whose
  // 0 means "not reported".
  function fwdTokenCell(e, field) {
    const canonical = e.usage ? e.usage[field] : null;
    const v = canonical != null ? canonical : e[field];
    if (v) return fwdFmtTokens(v);
    return canonical != null ? '0' : '—';
  }

  // fwdCacheParts splits a request's input into the three things the cache can
  // have done with it: served it (read), stored it (write), or neither
  // (uncached). total is null when the upstream gave no input total, in which
  // case no remainder can be derived. When the upstream reported only one of
  // read/write, the remainder mixes the unreported part with uncached input, so
  // it is flagged as such instead of being called "uncached".
  function fwdCacheParts(e) {
    const u = e.usage;
    const read = u ? u.cacheReadInputTokens : null;
    const create = u ? u.cacheCreationInputTokens : null;
    const total = (u && u.inputTokens != null) ? u.inputTokens : (e.inputTokens || null);
    const r = read || 0;
    const w = create || 0;
    const rest = total == null ? null : Math.max(0, total - r - w);
    return {
      read, create, total, r, w, rest,
      restIsUncached: read != null && create != null,
      // Tokens processed this turn: everything except cache-read hits.
      active: total == null ? null : Math.max(0, total - r),
      hit: total > 0 && read != null ? Math.round(r * 100 / total) : null
    };
  }

  // fwdCacheBar draws the proportions of a request's input as a thin stacked bar.
  // Colour is never the only signal: the bar is an image with a text label, and
  // the same figures are printed beside it.
  function fwdCacheBar(c) {
    const base = Math.max(c.total || 0, c.r + c.w);
    if (!base) return '';
    const seg = (cls, n) => n > 0
      ? '<i class="cache-seg cache-seg--' + cls + '" style="flex-grow:' + n + '"></i>' : '';
    const named = [];
    if (c.read != null) named.push(t('forward.usageCacheRead') + ' ' + fwdFmtTokens(c.r));
    if (c.create != null) named.push(t('forward.usageCacheWrite') + ' ' + fwdFmtTokens(c.w));
    if (c.rest != null) named.push(t(c.restIsUncached ? 'forward.usageUncached' : 'forward.usageOther') + ' ' + fwdFmtTokens(c.rest));
    const label = named.join(', ');
    return '<span class="cache-bar" role="img" aria-label="' + escapeAttr(label) + '">' +
      seg('read', c.r) + seg('write', c.w) + seg(c.restIsUncached ? 'uncached' : 'other', c.rest || 0) + '</span>';
  }

  // fwdInCell renders the IN cell. Without cache telemetry it is the plain
  // tri-state input total. With cache it shows what the cache took off the
  // request: the total input, struck through once a cache read is involved (like
  // an old price), the hit rate beside it, and below it the active input in green
  // (total minus cache reads: what was actually processed this turn, cache writes
  // included) with a "+Nk write" marker on a request that primes the cache. The
  // read/write/uncached split is in the tooltip and the detail panel.
  function fwdInCell(e) {
    const prefix = fwdUsageSourcePrefix(e);
    const c = fwdCacheParts(e);
    if (c.read == null && c.create == null) {
      return '<span>' + escapeHtml(prefix + fwdTokenCell(e, 'inputTokens')) + '</span>';
    }
    let tip = t('forward.usageTotalInput') + ' ' + fwdFmtTokens(c.total);
    if (c.read != null) tip += '\n' + t('forward.usageCacheRead') + ' ' + fwdFmtTokens(c.r);
    if (c.create != null) tip += '\n' + t('forward.usageCacheWrite') + ' ' + fwdFmtTokens(c.w);
    if (c.rest != null) tip += '\n' + t(c.restIsUncached ? 'forward.usageUncached' : 'forward.usageOther') + ' ' + fwdFmtTokens(c.rest);
    if (c.hit != null) tip += '\n' + t('forward.usageCacheHit') + ' ' + c.hit + '%';
    if (c.active != null) tip += '\n\n' + t('forward.usageActiveInput') + ' ' + fwdFmtTokens(c.active) + ' — ' + t('forward.usageActiveHint');
    // The struck figure is not announced as struck, so each figure carries its name for screen readers.
    const label = key => '<span class="sr-only">' + escapeHtml(t(key)) + ' </span>';
    const hitTag = c.hit != null
      ? '<span class="fwd-in-hit">' + label('forward.usageCacheHit') + c.hit + '%</span>' : '';
    const activeTag = c.active != null
      ? '<span class="fwd-in-active">' + label('forward.usageActiveInput') + '<i class="fa-solid fa-bolt" aria-hidden="true"></i>' + escapeHtml(fwdFmtTokens(c.active)) + '</span>' : '';
    const writeTag = c.w > 0
      ? '<span class="fwd-in-write">+' + escapeHtml(fwdFmtTokens(c.w)) + ' ' + escapeHtml(t('forward.usageWriteShort')) + '</span>' : '';
    return '<span class="fwd-in-merged" title="' + escapeAttr(tip) + '">' +
      '<span class="fwd-in-head"><span class="fwd-in-total' + (c.r > 0 ? ' fwd-in-total-old' : '') + '">' +
        label('forward.usageTotalInput') + escapeHtml(prefix + fwdFmtTokens(c.total)) + '</span>' + hitTag + '</span>' +
      (activeTag || writeTag ? '<span class="fwd-in-sub">' + activeTag + writeTag + '</span>' : '') +
      '</span>';
  }

  // fwdKeyCell renders the API key label recorded on the event. The name is
  // snapshotted server-side, so it survives a later rename or deletion; older
  // events without it fall back to a short id, then an em dash.
  function fwdKeyCell(e) {
    if (e.apiKeyName) {
      return '<span class="fwd-key" title="' + escapeAttr(e.apiKeyName) + '">' + escapeHtml(fwdTruncate(e.apiKeyName, 20)) + '</span>';
    }
    if (e.apiKeyId) {
      return '<span class="fwd-key muted-text" title="' + escapeAttr(e.apiKeyId) + '">' + escapeHtml(String(e.apiKeyId).slice(0, 8)) + '</span>';
    }
    return '<span class="muted-text">—</span>';
  }

  // fwdUsageSourcePrefix marks estimated usage. Upstream-reported figures (the
  // only kind the forward path records today) render unadorned.
  function fwdUsageSourcePrefix(e) {
    return e.usage && e.usage.source === 'estimated' ? '~' : '';
  }

  // fwdProtoLabel maps the wire-protocol label recorded on the event's usage to
  // display text. The values come from response-shape detection on the backend.
  function fwdProtoLabel(p) {
    const labels = {
      anthropic: t('forward.protoAnthropic'),
      openai: t('forward.protoOpenai'),
      responses: t('forward.protoResponses'),
      gemini: t('forward.protoGemini'),
    };
    return labels[p] || p;
  }

  // statusClass buckets an HTTP status into the badge colors already used by the
  // event table.
  function statusClass(code) {
    if (code >= 200 && code < 300) return 'fwd-badge--ok';
    if (code === 499) return 'fwd-badge--warn';
    return 'fwd-badge--err';
  }

  // sparkline draws a compact bar chart of per-minute buckets: the same geometry
  // as the full charts, without axes or tooltip.
  function sparkline(buckets) {
    if (!buckets || !buckets.length) return '';
    const max = Math.max(1, ...buckets.map(b => b.requests || 0));
    const segs = [
      { cls: 'spark-err', value: b => b.failed || 0 },
      { cls: 'spark-ok', value: b => Math.max(0, (b.requests || 0) - (b.failed || 0)) }
    ];
    return '<svg class="provider-spark" viewBox="0 0 100 24" preserveAspectRatio="none">' +
      fwdStackBars(buckets, segs, { w: 100, h: 24, max }) + '</svg>';
  }

  function metricTile(label, value, sub) {
    return '<div class="pd-tile">' +
      '<div class="pd-tile-label">' + escapeHtml(label) + '</div>' +
      '<div class="pd-tile-value">' + escapeHtml(value) + '</div>' +
      (sub ? '<div class="pd-tile-sub">' + escapeHtml(sub) + '</div>' : '') +
      '</div>';
  }

  // pdRecentSince is when the in-memory event log begins, which bounds the
  // percentile sample.
  function pdRecentSince() {
    const r = forwardStats.retention;
    return r ? fwdFmtSince(r.eventLogSinceMs) : '';
  }
  // pctRecentNote says what population a percentile sub-line covers: the
  // successful requests still in the event log, not the tile's range.
  function pctRecentNote(count) {
    const since = pdRecentSince();
    return since ? t('scope.pctRecent', formatNum(count), since) : t('scope.pctRecentNoTime', formatNum(count));
  }

  function pdSection(title, inner) {
    if (!inner) return '';
    return '<div class="pd-section">' +
      '<div class="pd-section-title">' + escapeHtml(title) + '</div>' + inner + '</div>';
  }

  // rangeLabel maps a windowHours value to the same text the Stats tab selector
  // uses, so the badge reads "Last hour" rather than "1 hour window". Unknown
  // values (a hand-edited URL) degrade to a bare hour count instead of blank.
  function rangeLabel(hours) {
    if (!hours || hours <= 0) return '';
    const map = {
      1: t('stats.range1h'), 6: t('stats.range6h'), 24: t('stats.range24h'),
      168: t('stats.range7d'), 720: t('stats.range30d')
    };
    return map[hours] || (hours + 'h');
  }

  // fmtRangeLabel renders a custom window as an absolute range in the viewer's
  // locale, so a frozen window reads as "15/9 08:00 → 15/9 17:00" rather than
  // a relative preset. Same-day windows skip the repeated date.
  function fmtRangeLabel(fromMs, toMs) {
    if (!fromMs || !toMs) return '';
    const from = new Date(fromMs), to = new Date(toMs);
    const dateOpt = { day: 'numeric', month: 'short' };
    const timeOpt = { hour: '2-digit', minute: '2-digit' };
    const time = d => d.toLocaleTimeString(undefined, timeOpt);
    if (from.toDateString() === to.toDateString()) {
      return from.toLocaleDateString(undefined, dateOpt) + ' ' + time(from) + ' → ' + time(to);
    }
    const day = d => d.toLocaleDateString(undefined, dateOpt) + ' ' + time(d);
    return day(from) + ' → ' + day(to);
  }

  // renderProviderDetailHTML builds the whole panel from a /provider-stats
  // payload. isPool switches the cost column to credits, which is the pool's
  // real unit of spend.
  function renderProviderDetailHTML(payload) {
    const d = payload.detail || {};
    const isPool = !!payload.isPool;
    const pct = d.percentiles || {};

    const tiles =
      metricTile(t('stats.tileRequests'), formatNum(d.requests || 0),
        // Cancellations are counted in neither ok nor failed, so show them
        // explicitly — otherwise the two numbers silently fail to add up.
        d.canceled
          ? t('stats.tileOkFailCanceled', formatNum(d.success || 0), formatNum(d.failed || 0), formatNum(d.canceled))
          : t('stats.tileOkFail', formatNum(d.success || 0), formatNum(d.failed || 0))) +
      metricTile(t('stats.tileSuccessRate'), fwdFmtPct(d.successRate),
        d.failStreak ? t('stats.tileStreak', formatNum(d.failStreak)) : '') +
      metricTile(t('stats.tileTokens'), formatNum((d.inputTokens || 0) + (d.outputTokens || 0)),
        t('stats.tileTokenSplit', formatNum(d.inputTokens || 0), formatNum(d.outputTokens || 0))) +
      costTile(d.costUsd, isPool, payload) +
      metricTile(t('stats.tileRpm'), fwdFmtRate(d.rpm),
        t('stats.tileTpm', fwdFmtRate(d.tpm))) +
      metricTile(t('stats.tileLatency'), fwdFmtLatency(d.avgLatencyMs || 0),
        // The average follows the panel's scope; percentiles are always the recent
        // in-memory sample, so the sub-line says so.
        pct.count ? 'p50 ' + fwdFmtLatency(pct.p50) + ' · p95 ' + fwdFmtLatency(pct.p95) + ' · p99 ' + fwdFmtLatency(pct.p99) +
          '\n' + pctRecentNote(pct.count) : '') +
      metricTile(t('stats.tileTtfb'), d.avgTtfbMs ? fwdFmtLatency(d.avgTtfbMs) : '—',
        d.tokensPerSec ? t('stats.tileTokensPerSec', fwdFmtRate(d.tokensPerSec)) : '') +
      metricTile(t('stats.tileConcurrency'), String(d.inFlight || 0),
        t('stats.tilePeak', String(d.peakInFlight || 0))) +
      metricTile(t('stats.tileStream'), formatNum(d.streamed || 0),
        t('stats.tileCanceled', String(d.canceled || 0))) +
      metricTile(t('stats.tileLastOk'), fwdFmtWhen(d.lastOk), '') +
      // Cache hit is token-weighted over only the requests whose upstream
      // reported cache telemetry; the sub-line names that population so an
      // 87% over 340 observable requests cannot read as 87% over all traffic.
      (d.cacheObservedRequests
        ? metricTile(t('stats.tileCacheHit'), fwdFmtPct(d.cacheHitRate),
            t('stats.tileCacheHitSub', formatNum(d.cacheReadInputTokens || 0), formatNum(d.cacheObservedRequests)))
        : '');

    // When headline numbers are scoped to a time window, show a badge so the
    // numbers in the tiles cannot be mistaken for all-time figures. Custom
    // windows echo their rounded-out coverage from the server; presets map to
    // the selector's own text.
    const wh = d.windowHours || 0;
    const wLabel = d.windowFrom
      ? fmtRangeLabel(d.windowFrom, d.windowTo)
      : rangeLabel(wh);
    // Both surfaces say what their headline numbers cover: the selected range
    // on the Stats row, all-time on the Forwarding card.
    const ranged = !!wLabel;
    const windowBadge = '<div class="pd-range-badge">' +
      (ranged ? scopeRangeTag(wLabel) : scopeAllTimeTag()) +
      (ranged ? '<span class="pd-range-alltime-note">' + escapeHtml(t('stats.detailAllTimeNote')) + '</span>' : '') +
      '</div>';

    let html = windowBadge + '<div class="pd-tiles">' + tiles + '</div>';

    const spark = sparkline(d.minutes);
    if (spark) html += pdSection(t('stats.sectionActivity'), spark);

    if (d.statuses && d.statuses.length) {
      const sTitle = ranged ? t('stats.sectionAllTime', t('stats.sectionStatus')) : t('stats.sectionStatus');
      html += pdSection(sTitle,
        '<div class="pd-badges">' + d.statuses.map(s =>
          '<span class="fwd-badge ' + statusClass(s.status) + '">' +
          escapeHtml(String(s.status)) + ' × ' + escapeHtml(formatNum(s.count)) +
          '</span>').join('') + '</div>');
    }

    if (d.models && d.models.length) {
      const mTitle = ranged ? t('stats.sectionAllTime', t('stats.sectionModels')) : t('stats.sectionModels');
      html += pdSection(mTitle,
        '<div class="pd-table-scroll"><table class="pd-table"><thead><tr>' +
        '<th>' + escapeHtml(t('stats.colModel')) + '</th>' +
        '<th>' + escapeHtml(t('stats.colRequests')) + '</th>' +
        '<th>' + escapeHtml(t('stats.colOkPct')) + '</th>' +
        '<th>' + escapeHtml(t('stats.colTokens')) + '</th>' +
        '<th>' + escapeHtml(t('stats.colAvg')) + '</th>' +
        '</tr></thead><tbody>' +
        d.models.map(m => '<tr>' +
          '<td class="font-mono">' + escapeHtml(m.model) + '</td>' +
          '<td>' + escapeHtml(formatNum(m.requests)) + '</td>' +
          '<td>' + escapeHtml(fwdFmtPct(m.successRate)) + '</td>' +
          '<td>' + escapeHtml(formatNum((m.inputTokens || 0) + (m.outputTokens || 0))) + '</td>' +
          '<td>' + escapeHtml(fwdFmtLatency(m.avgLatencyMs)) + '</td>' +
          '</tr>').join('') +
        '</tbody></table></div>');
    }

    if (d.accounts && d.accounts.length) {
      const aTitle = ranged ? t('stats.sectionAllTime', t('stats.sectionAccounts')) : t('stats.sectionAccounts');
      html += pdSection(aTitle,
        '<div class="pd-table-scroll"><table class="pd-table"><thead><tr>' +
        '<th>' + escapeHtml(t('stats.colAccount')) + '</th>' +
        '<th>' + escapeHtml(t('stats.colRequests')) + '</th>' +
        '<th>' + escapeHtml(t('stats.colOkPct')) + '</th>' +
        '<th>' + escapeHtml(t('stats.colTokens')) + '</th>' +
        '<th>' + escapeHtml(t('stats.colAvg')) + '</th>' +
        '</tr></thead><tbody>' +
        d.accounts.map(a => {
          const label = a.accountLabel || a.accountId || '';
          return '<tr>' +
            '<td>' + escapeHtml(privacyModeEnabled ? maskEmail(label) : label) + '</td>' +
            '<td>' + escapeHtml(formatNum(a.requests)) + '</td>' +
            '<td>' + escapeHtml(fwdFmtPct(a.successRate)) + '</td>' +
            '<td>' + escapeHtml(formatNum((a.inputTokens || 0) + (a.outputTokens || 0))) + '</td>' +
            '<td>' + escapeHtml(fwdFmtLatency(a.avgLatencyMs)) + '</td>' +
            '</tr>';
        }).join('') +
        '</tbody></table></div>');
    }

    if (d.recentErrors && d.recentErrors.length) {
      html += pdSection(t('stats.sectionErrors'),
        '<div class="pd-errors">' + d.recentErrors.map(e =>
          '<div class="pd-error">' +
          '<span class="fwd-badge ' + statusClass(e.status) + '">' + escapeHtml(String(e.status || '-')) + '</span>' +
          '<span class="pd-error-time">' + escapeHtml(fwdFmtWhen(e.time)) + '</span>' +
          '<span class="pd-error-msg" title="' + escapeAttr(e.message || '') + '">' + escapeHtml(e.message || '') + '</span>' +
          '</div>').join('') + '</div>');
    }

    // Per-provider actions: a scoped event log and a scoped reset, so an
    // operator can investigate or clear one provider without touching the rest.
    const pid = escapeAttr(payload.providerId || (d.providerId || ''));
    html += '<div class="pd-actions">' +
      '<button class="btn btn-outline btn-sm" type="button" data-pd-action="events" data-id="' + pid + '">' +
      escapeHtml(t('stats.viewEvents')) + '</button>' +
      '<button class="btn btn-outline btn-sm" type="button" data-pd-action="export" data-id="' + pid + '">' +
      escapeHtml(t('stats.exportCsv')) + '</button>' +
      '<button class="btn btn-danger btn-sm" type="button" data-pd-action="reset" data-id="' + pid + '">' +
      escapeHtml(t('stats.resetProvider')) + '</button>' +
      '</div>';

    return html;
  }

  // loadProviderDetail fetches one provider's drill-down for one surface and
  // renders it into that surface's host. The surface decides the scope of the
  // headline numbers (see pdWindow): all-time for the Forwarding card, the
  // selected preset or custom range for the Stats row.
  async function loadProviderDetail(providerId, surface) {
    if (!pdHosts(surface, providerId).length) return;
    const key = pdKey(surface, providerId);
    const seq = (providerDetailSeq[key] || 0) + 1;
    providerDetailSeq[key] = seq;
    const win = pdWindow(surface);
    try {
      let url = '/provider-stats?id=' + encodeURIComponent(providerId);
      if (win && win.hours && win.hours > 0) url += '&hours=' + encodeURIComponent(win.hours);
      if (win && win.from) url += '&from=' + encodeURIComponent(win.from) + '&to=' + encodeURIComponent(win.to);
      const res = await api(url);
      if (!res.ok) throw new Error('http ' + res.status);
      const payload = await res.json();
      // A newer request (range changed, another refresh) owns the panel now; an
      // older answer arriving late must not put its scope back on screen.
      if (providerDetailSeq[key] !== seq) return;
      payload.providerId = providerId;
      payload.scopeKey = pdScopeKey(win);
      providerDetailCache[key] = payload;
      const html = renderProviderDetailHTML(payload);
      // Hosts are resolved after the await: a table re-render during the fetch
      // replaces them, and writing to the detached copies would be lost.
      pdHosts(surface, providerId).forEach(el => { el.innerHTML = html; });
    } catch (e) {
      if (providerDetailSeq[key] !== seq) return;
      pdHosts(surface, providerId).forEach(el => {
        el.innerHTML = '<div class="muted-text text-xs" style="padding:0.75rem 0;">' +
          escapeHtml(t('stats.loadFailed')) + '</div>';
      });
    }
  }

  // cssEscape quotes an id for use inside an attribute selector. Provider ids are
  // UUIDs today, but a hand-imported bundle can carry anything.
  function cssEscape(s) {
    if (window.CSS && CSS.escape) return CSS.escape(s);
    return String(s).replace(/["\\]/g, '\\$&');
  }

  // statsDetailWindowParams returns the window the Stats tab's detail panels
  // should carry: the custom from/to when active, else the preset hours — so a
  // panel always shows the same window as its row.
  function statsDetailWindowParams() {
    if (statsCustomRange) return { from: statsCustomRange.from, to: statsCustomRange.to };
    return { hours: statsHistoryHours };
  }

  // toggleProviderDetail expands or collapses one provider's panel.
  //
  // scope matters: the same providerId has a detail host on BOTH the Forwarding
  // tab and the Stats table, so the host must be resolved within the container
  // the click came from. Resolving globally would toggle whichever surface
  // happens to appear first in the document. The container also names the
  // surface, and with it the scope of the numbers the panel loads.
  function toggleProviderDetail(providerId, btn, scope) {
    const sel = '[data-provider-detail="' + cssEscape(providerId) + '"]';
    const root = scope || document;
    const host = root.querySelector(sel);
    if (!host) return;
    const surface = pdSurfaceOfScope(scope);
    const key = pdKey(surface, providerId);
    const open = !host.classList.contains('hidden');
    if (open) {
      host.classList.add('hidden');
      delete openProviderDetails[key];
      if (btn) btn.setAttribute('aria-expanded', 'false');
      return;
    }
    host.classList.remove('hidden');
    openProviderDetails[key] = true;
    if (btn) btn.setAttribute('aria-expanded', 'true');
    if (!host.innerHTML) {
      host.innerHTML = '<div class="muted-text text-xs" style="padding:0.75rem 0;">' +
        escapeHtml(t('stats.loading')) + '</div>';
    }
    loadProviderDetail(providerId, surface);
  }

  // refreshOpenProviderDetails re-fetches the expanded panels of one surface, so
  // an open panel tracks live traffic instead of freezing at its opening
  // snapshot. Each surface is refreshed by the loader that owns its scope:
  // loadForwardStats for the Forwarding cards, loadStatsWindow for the Stats rows.
  // A hidden host means closed: the Forwarding cards are rebuilt on config
  // changes without re-opening.
  function refreshOpenProviderDetails(surface) {
    pdOpenIds(surface).forEach(id => {
      if (pdHosts(surface, id).some(h => !h.classList.contains('hidden'))) loadProviderDetail(id, surface);
    });
  }

  // resetProviderStats clears one provider's counters after confirmation.
  async function resetProviderStats(providerId) {
    const cached = providerDetailCache[pdKey('stats', providerId)] || providerDetailCache[pdKey('fwd', providerId)];
    const label = (cached && cached.name) || providerId;
    if (!confirm(t('stats.confirmResetProvider', label))) return;
    try {
      const res = await api('/forward-stats/reset-provider', {
        method: 'POST',
        body: JSON.stringify({ id: providerId })
      });
      if (!res.ok) throw new Error('http ' + res.status);
      toast(t('stats.resetProviderDone'), 'success');
      // Both loaders refresh the open panels of their own surface, so the fresh
      // zeros arrive with the scope each panel is meant to show.
      loadForwardStats();
      loadStatsWindow();
    } catch (e) {
      toastError(t('stats.resetProviderFailed'));
    }
  }

  // exportProviderEvents downloads this provider's event log as CSV. The admin
  // password rides in a cookie (as for SSE), so a plain navigation authenticates.
  function exportProviderEvents(providerId) {
    setAdminCookie(password);
    const url = '/admin/api/forward-events/export?format=csv&provider=' + encodeURIComponent(providerId);
    window.open(url, '_blank');
  }

  // filterEventsByProvider scopes the shared event log to one provider and
  // scrolls to it, rather than duplicating a second log widget per panel.
  function filterEventsByProvider(providerId) {
    const sel = $('fwdFilterProvider');
    if (sel) {
      sel.value = providerId;
      // The custom-select wrapper mirrors the native value into its own label.
      if (typeof syncCustomSelect === 'function') syncCustomSelect(sel);
    }
    // Navigating runs the activity view's enter hook, which resets the offset and
    // refetches with the filter just set — so this must not fetch as well, or the
    // click costs two requests. The table lives in that view, so without the
    // navigation the scroll below would target a hidden element and appear to do
    // nothing.
    navigate('forwarding/activity');
    const table = $('fwdEventsBody');
    if (table && table.closest('.card')) {
      table.closest('.card').scrollIntoView({ behavior: 'smooth', block: 'start' });
    }
  }

  // ===== Stats tab: cross-provider comparison =====
  // Reads the same /forward-stats payload the Forwarding tab loads, so the two
  // views cannot disagree, and reuses the shared provider detail panel for
  // drill-down.

  let statsSortKey = 'requests';
  let statsSortDesc = true;
  let statsHistoryHours = 1;
  // Hourly rollups are kept 30 days (metrics hourWindowHours); the trend for
  // All time shows that much.
  const STATS_HISTORY_MAX_HOURS = 720;
  // Last trend payload, kept so a language switch can re-render the chart
  // heading and note (both are built in JS, not via data-i18n).
  let statsTrendLast = { buckets: [], unit: 'hour', minuteSinceMs: 0 };

  // Top page state. The range is shared by every leaderboard tab; 0 means
  // all-time, and 24 h is the default, matching the selected option in the
  // markup. The open tab is remembered (it hides nothing); a tab whose rows
  // predate the current range reloads when it is next shown.
  let topHours = 24;
  const TOP_TABS = ['ips', 'keys', 'models'];
  let topTab = readListPref('kiro_top_tab', TOP_TABS, 'ips');
  const topLoadedHours = { ips: null, keys: null, models: null };

  // Callers-by-IP tab state. The fetched leaderboard is cached so the IP text
  // filter re-renders client-side without refetching.
  let topIpsQuery = '';
  let topIpsCache = [];
  let topIpsTrustProxy = false;
  // The server's geo data source ({name, url, builtAt}); null when it has no
  // databases (or predates them), which hides the Network column.
  let topIpsGeoSource = null;
  // The server's geo updater state (running, last error, auto-monthly); null on
  // a server without one, which hides the download button.
  let topIpsGeoUpdate = null;
  // The rows the table shows: topIpsCache with IPv6 addresses folded per /64
  // (groupTopIps). Rebuilt on every fetch, not on every render.
  let topIpsRows = [];
  // Expanded /64 network rows. Not remembered: a reload starts folded.
  const topIpsOpenNets = new Set();
  // Every row on screen (single IPs, networks, their addresses) by its key, so
  // the agent popover finds the row it was opened from.
  let topIpsIndex = new Map();
  // Sort and pager, the Stats-table header sort plus the provider list's pager.
  // Like those, the sort and page size are remembered (they hide nothing); the
  // page is not.
  const TOP_IPS_SORTS = ['ip', 'network', 'ua', 'requests', 'okPct', 'tokens', 'avg', 'lastUsed'];
  const topIpsSort = {
    key: readListPref('kiro_top_ips_sort', TOP_IPS_SORTS, 'requests'),
    desc: readListPref('kiro_top_ips_sort_dir', ['asc', 'desc'], 'desc') === 'desc'
  };
  const topIpsView = {
    prefKey: 'kiro_top_ips',
    pageSize: parseInt(readListPref('kiro_top_ips_page_size', LIST_PAGE_SIZES.map(String), '20'), 10),
    page: 0
  };

  // statsSortValue projects a provider row onto its sort key. tokens is derived
  // rather than stored, and lastUsed sorts unused providers last regardless of
  // direction (a never-used provider is not "oldest").
  function statsSortValue(row, key) {
    if (key === 'tokens') return (row.inputTokens || 0) + (row.outputTokens || 0);
    if (key === 'providerName') return (row.providerName || '').toLowerCase();
    return row[key] || 0;
  }

  // statsRows is the single entry point to the data behind the Stats tab, so
  // the range filter only has to be honoured in one place.
  function statsRows() {
    return statsWindowProviders || forwardStats.providers || [];
  }

  // statsFilteredRows applies the provider multi-filter. The heatmap and the
  // comparison bars recompute over whatever this returns, so "compare the
  // three providers I actually use" falls out of the same code path.
  function statsFilteredRows() {
    const rows = statsRows();
    if (!statsSelectedProviders.size) return rows;
    return rows.filter(p => statsSelectedProviders.has(p.providerId));
  }

  function sortedStatsRows() {
    const rows = statsFilteredRows().slice();
    rows.sort((a, b) => {
      const av = statsSortValue(a, statsSortKey);
      const bv = statsSortValue(b, statsSortKey);
      let cmp;
      if (typeof av === 'string' || typeof bv === 'string') {
        cmp = String(av).localeCompare(String(bv));
      } else {
        cmp = av - bv;
      }
      return statsSortDesc ? -cmp : cmp;
    });
    return rows;
  }

  // ---- At-a-glance comparison ----
  // The numeric table is exact but demands that the reader do the ranking. This
  // block does the ranking for them: one "who wins" card per dimension, then a
  // normalised bar per provider so the size of the gap is visible too.
  //
  // Only providers with traffic take part. A provider with zero requests has no
  // latency and no success rate, and including it would either invent a 0 or
  // hand it a bogus win.

  function statsCompareRows() {
    return statsFilteredRows().filter(p => (p.requests || 0) > 0);
  }

  // costPer1M normalises spend so a low-volume provider is not flattered by a
  // small total bill. Returns null when the provider has no price configured or
  // no tokens yet — an unpriced provider is unknown, not free.
  function costPer1M(p) {
    const tokens = (p.inputTokens || 0) + (p.outputTokens || 0);
    if (!p.costUsd || !tokens) return null;
    return p.costUsd / tokens * 1e6;
  }

  function statsProviderLabel(p) {
    return p.providerName || p.providerId || t('upstreams.unnamed');
  }

  // compareMetric describes one comparable dimension: how to read the value off
  // a row, which direction is better, and how to format it.
  //
  // sortHint names the sort order rather than saying "lower is better". Since the
  // bars encode raw magnitude, the ranking is communicated by position and colour,
  // and the heading should tell the reader how the list is ordered.
  //
  // Cost is USD-only on purpose. The Kiro pool is metered in credits, so the two
  // units cannot share a scale or a winner; the pool still appears in the
  // latency, reliability and volume comparisons, where the units do match.
  function statsCompareMetrics() {
    return [
      {
        key: 'latency',
        label: t('stats.cmpLatency'),
        sortHint: t('stats.cmpSortFastest'),
        lowerBetter: true,
        value: p => p.avgLatencyMs || 0,
        format: v => fwdFmtLatency(v),
        champion: t('stats.cmpFastest')
      },
      {
        key: 'success',
        label: t('stats.cmpSuccess'),
        sortHint: t('stats.cmpSortReliable'),
        lowerBetter: false,
        // -1 means "no decided requests" (e.g. everything was canceled); such a
        // provider is excluded from this dimension rather than scored as 0%.
        value: p => (p.successRate == null || p.successRate < 0 ? null : p.successRate),
        format: v => fwdFmtPct(v),
        champion: t('stats.cmpMostReliable')
      },
      {
        key: 'cost',
        label: t('stats.cmpCost'),
        sortHint: t('stats.cmpSortCheapest'),
        lowerBetter: true,
        value: p => (p.isPool ? null : costPer1M(p)),
        format: v => '$' + (v >= 1 ? v.toFixed(2) : v.toFixed(4)),
        champion: t('stats.cmpCheapest'),
        note: t('stats.cmpCostNote')
      },
      {
        key: 'volume',
        label: t('stats.cmpVolume'),
        sortHint: t('stats.cmpSortBusiest'),
        lowerBetter: false,
        value: p => p.requests || 0,
        format: v => formatNum(v),
        champion: t('stats.cmpBusiest')
      }
    ];
  }

  // metricEntries pairs each eligible provider with its value for one metric,
  // best first.
  function metricEntries(metric, rows) {
    const out = [];
    rows.forEach(p => {
      const v = metric.value(p);
      if (v == null || !isFinite(v)) return;
      out.push({ provider: p, value: v });
    });
    out.sort((a, b) => metric.lowerBetter ? a.value - b.value : b.value - a.value);
    return out;
  }

  // barPct scales a value to bar width.
  //
  // The bar always encodes the RAW magnitude: a longer bar means a bigger number,
  // never "better". An earlier version inverted the scale for lower-is-better
  // metrics so the winner had the longest bar; that read backwards, because a
  // 364ms provider drawn as a full-width bar looks like the slowest one no matter
  // what the caption says. Direction is carried by sort order and colour instead.
  //
  // Skewed distributions get a log scale. With one provider at 13.1K requests and
  // the rest in the hundreds, a linear scale collapses everything below the leader
  // into an indistinguishable dot, so 347 and 140 look identical.
  function barPct(value, entries, useLog) {
    const vals = entries.map(e => e.value).filter(v => isFinite(v));
    const max = Math.max(...vals);
    if (!isFinite(max) || max <= 0) return 0;
    if (!useLog) return (value / max) * 100;
    // log1p keeps zero at zero and is defined for all non-negative values.
    return (Math.log1p(Math.max(0, value)) / Math.log1p(max)) * 100;
  }

  // shouldLogScale reports whether a metric's spread is wide enough that a linear
  // bar chart would hide the differences among the smaller entries. The threshold
  // is the ratio between the largest value and the median.
  function shouldLogScale(entries) {
    const vals = entries.map(e => e.value).filter(v => isFinite(v) && v > 0).sort((a, b) => a - b);
    if (vals.length < 3) return false;
    const median = vals[Math.floor(vals.length / 2)];
    const max = vals[vals.length - 1];
    return median > 0 && max / median >= 20;
  }

  // How many rows each bar group shows before "show all". The top of the ranking
  // is what an operator acts on; 12th versus 13th place changes no decision.
  const STATS_BAR_COLLAPSED = 5;
  const statsBarExpanded = {}; // metric key -> true while fully expanded

  function statsChampionCard(metric, entries) {
    // A "winner" chosen from a field of one is not a comparison. This happens in
    // practice on the cost metric, where usually only a provider or two has
    // pricing configured.
    if (entries.length < 2) {
      const only = entries.length === 1
        ? t('stats.cmpOnlyOne', statsProviderLabel(entries[0].provider), metric.format(entries[0].value))
        : t('stats.cmpNoData');
      return '<div class="stats-champ stats-champ--empty">' +
        '<div class="stats-champ-title">' + escapeHtml(metric.champion) + '</div>' +
        '<div class="stats-champ-name muted-text">' + escapeHtml(only) + '</div>' +
        '</div>';
    }
    const best = entries[0];
    // The runner-up gap is the actionable part: "fastest" matters much less when
    // the second place is 2% behind than when it is twice as slow.
    let gap = '';
    const next = entries[1];
    const a = best.value, b = next.value;
    if (a > 0 && b > 0) {
      const pct = metric.lowerBetter ? (b - a) / b * 100 : (a - b) / a * 100;
      if (pct >= 1) gap = t('stats.cmpGap', pct.toFixed(0), statsProviderLabel(next.provider));
    }
    return '<div class="stats-champ">' +
      '<div class="stats-champ-title">' + escapeHtml(metric.champion) + '</div>' +
      '<div class="stats-champ-name" title="' + escapeAttr(statsProviderLabel(best.provider)) + '">' +
        escapeHtml(statsProviderLabel(best.provider)) + '</div>' +
      '<div class="stats-champ-value">' + escapeHtml(metric.format(best.value)) + '</div>' +
      (gap ? '<div class="stats-champ-gap">' + escapeHtml(gap) + '</div>' : '') +
      '</div>';
  }

  // rankTone buckets a row's rank into a colour tier. Colour now carries rank
  // information for every row rather than marking only first and last, which left
  // the middle of the field as a wall of identical bars.
  function rankTone(i, n) {
    if (i === 0) return 'best';
    if (n > 2 && i === n - 1) return 'worst';
    // Top third / middle / bottom third.
    if (i < n / 3) return 'good';
    if (i < (n * 2) / 3) return 'mid';
    return 'poor';
  }

  function statsCompareBars(metric, entries) {
    // With fewer than two participants there is no comparison to draw; the
    // champion card already states the single value.
    if (entries.length < 2) return '';

    const useLog = shouldLogScale(entries);
    const expanded = !!statsBarExpanded[metric.key];
    const hidden = Math.max(0, entries.length - STATS_BAR_COLLAPSED);
    const shown = expanded ? entries : entries.slice(0, STATS_BAR_COLLAPSED);

    const rowsHtml = shown.map((e, i) => {
      const pct = Math.max(1.5, Math.min(100, barPct(e.value, entries, useLog)));
      const label = statsProviderLabel(e.provider);
      return '<div class="stats-bar-row">' +
        '<span class="stats-bar-rank">' + (i + 1) + '</span>' +
        '<span class="stats-bar-label" title="' + escapeAttr(label) + '">' +
          escapeHtml(label) +
          (e.provider.isPool ? ' <span class="stats-tag stats-tag--pool">' + escapeHtml(t('stats.poolTag')) + '</span>' : '') +
        '</span>' +
        '<span class="stats-bar-track">' +
          '<span class="stats-bar-fill stats-bar-fill--' + rankTone(i, entries.length) + '" style="width:' + pct.toFixed(1) + '%"></span>' +
        '</span>' +
        '<span class="stats-bar-value">' + escapeHtml(metric.format(e.value)) + '</span>' +
        '</div>';
    }).join('');

    const toggle = hidden
      ? '<button type="button" class="stats-bar-more" data-cmp-toggle="' + escapeAttr(metric.key) + '">' +
          escapeHtml(expanded ? t('stats.cmpShowLess') : t('stats.cmpShowAll', String(entries.length))) +
        '</button>'
      : '';

    return '<div class="stats-cmp-group">' +
      '<div class="stats-cmp-head">' +
        '<span class="stats-cmp-title">' + escapeHtml(metric.label) + '</span>' +
        '<span class="stats-cmp-hint">' + escapeHtml(metric.sortHint) + '</span>' +
      '</div>' +
      (metric.note ? '<div class="stats-cmp-note">' + escapeHtml(metric.note) + '</div>' : '') +
      (useLog ? '<div class="stats-cmp-note">' + escapeHtml(t('stats.cmpLogNote')) + '</div>' : '') +
      rowsHtml +
      toggle +
      '</div>';
  }

  function renderStatsCompare() {
    const host = $('statsCompare');
    if (!host) return;
    const rows = statsCompareRows();
    // With a single active provider there is nothing to compare against, so the
    // block would be pure decoration.
    if (rows.length < 2) {
      // With one provider left the champion cards are decoration; point at the
      // drill-down instead, which is the useful view for a single provider.
      host.innerHTML = rows.length
        ? '<p class="muted-text text-xs stats-cmp-empty">' + escapeHtml(t('stats.cmpNeedTwo')) + '</p>' +
          '<p class="muted-text text-xs stats-cmp-empty">' + escapeHtml(t('stats.cmpSingleHint')) + '</p>'
        : '';
      return;
    }

    const metrics = statsCompareMetrics();
    const entriesByKey = {};
    metrics.forEach(m => { entriesByKey[m.key] = metricEntries(m, rows); });

    host.innerHTML =
      '<div class="stats-champ-grid">' +
        metrics.map(m => statsChampionCard(m, entriesByKey[m.key])).join('') +
      '</div>' +
      '<div class="stats-cmp-bars">' +
        metrics.map(m => statsCompareBars(m, entriesByKey[m.key])).join('') +
      '</div>';
  }

  // ---- Table heatmap ----
  // Tints the best and worst cell of each comparable column. Only columns with a
  // meaningful direction are tinted: total tokens and total cost measure how
  // much a provider was used, not how well it performed, so tinting them would
  // punish the provider carrying the most traffic.
  const STATS_HEAT_COLS = {
    requests: { lowerBetter: false },
    successRate: { lowerBetter: false },
    avgLatencyMs: { lowerBetter: true },
    rpm: { lowerBetter: false }
  };

  // statsHeatClasses maps providerId -> column key -> 'best' | 'worst'.
  function statsHeatClasses(rows) {
    const out = {};
    if (rows.length < 2) return out;
    Object.keys(STATS_HEAT_COLS).forEach(key => {
      const lower = STATS_HEAT_COLS[key].lowerBetter;
      const vals = [];
      rows.forEach(p => {
        let v = key === 'successRate'
          ? (p.successRate == null || p.successRate < 0 ? null : p.successRate)
          : p[key];
        if (v == null || !isFinite(v)) return;
        vals.push({ id: p.providerId, v: v });
      });
      if (vals.length < 2) return;
      vals.sort((a, b) => lower ? a.v - b.v : b.v - a.v);
      const bestV = vals[0].v, worstV = vals[vals.length - 1].v;
      // An all-equal column has no winner to highlight.
      if (bestV === worstV) return;
      vals.forEach(e => {
        if (e.v !== bestV && e.v !== worstV) return;
        out[e.id] = out[e.id] || {};
        out[e.id][key] = e.v === bestV ? 'best' : 'worst';
      });
    });
    return out;
  }

  function heatCls(heat, id, key) {
    const v = heat[id] && heat[id][key];
    return v ? ' stats-heat--' + v : '';
  }

  function renderStatsTable() {
    const body = $('statsTableBody');
    if (!body) return;
    const rows = sortedStatsRows();
    if (!rows.length) {
      body.innerHTML = '<tr><td colspan="8" class="muted-text" style="padding:1rem;text-align:center;">' +
        escapeHtml(t('stats.noProviders')) + '</td></tr>';
      return;
    }

    // Heatmap ranks only providers with traffic, matching the comparison block.
    const heat = statsHeatClasses(rows.filter(p => (p.requests || 0) > 0));

    body.innerHTML = rows.map(p => {
      const id = escapeAttr(p.providerId || '');
      const tokens = (p.inputTokens || 0) + (p.outputTokens || 0);
      const name = p.providerName || p.providerId || t('upstreams.unnamed');
      // Health dot: a provider on a failure streak is called out here, because
      // this table is where an operator decides which provider to stop using.
      const dotClass = p.requests === 0 ? 'idle' : (p.healthy ? 'ok' : 'bad');
      const badges =
        (p.isPool ? '<span class="stats-tag stats-tag--pool">' + escapeHtml(t('stats.poolTag')) + '</span>' : '') +
        (p.configured && !p.enabled && !p.isPool ? '<span class="stats-tag stats-tag--off">' + escapeHtml(t('upstreams.disabled')) + '</span>' : '') +
        (!p.configured ? '<span class="stats-tag stats-tag--orphan" title="' + escapeAttr(t('stats.orphanHint')) + '">' + escapeHtml(t('stats.orphanTag')) + '</span>' : '');
      const pid = p.providerId || '';

      return '<tr class="stats-row" data-stats-provider="' + id + '" tabindex="0">' +
        '<td><span class="stats-dot stats-dot--' + dotClass + '"></span>' +
          '<span class="stats-name">' + escapeHtml(name) + '</span>' + badges + '</td>' +
        '<td class="num' + heatCls(heat, pid, 'requests') + '">' + escapeHtml(formatNum(p.requests || 0)) + '</td>' +
        '<td class="num' + heatCls(heat, pid, 'successRate') + '">' + escapeHtml(fwdFmtPct(p.successRate)) + '</td>' +
        '<td class="num">' + escapeHtml(tokens ? formatNum(tokens) : '—') + '</td>' +
        '<td class="num">' + fwdCostHtml(p.costUsd, p.isPool, p.isPool || !p.configured ? null : ((p.priceInPerM || 0) > 0 || (p.priceOutPerM || 0) > 0)) + '</td>' +
        '<td class="num' + heatCls(heat, pid, 'avgLatencyMs') + '">' + escapeHtml(p.requests ? fwdFmtLatency(p.avgLatencyMs) : '—') + '</td>' +
        '<td class="num' + heatCls(heat, pid, 'rpm') + '">' + escapeHtml(fwdFmtRate(p.rpm)) + '</td>' +
        '<td class="num">' + escapeHtml(p.lastUsed ? fwdFmtWhen(p.lastUsed) : '—') + '</td>' +
        '</tr>' +
        '<tr class="stats-detail-row"><td colspan="8">' +
          '<div class="provider-detail hidden" data-provider-detail="' + id + '"></div>' +
        '</td></tr>';
    }).join('');

    // Reflect the active sort in the header.
    qsa('#statsTable th[data-stats-sort]').forEach(th => {
      const active = th.dataset.statsSort === statsSortKey;
      th.classList.toggle('sorted', active);
      th.classList.toggle('desc', active && statsSortDesc);
      th.setAttribute('aria-sort', active ? (statsSortDesc ? 'descending' : 'ascending') : 'none');
    });

    // Re-expand whatever was open before the re-render. A cached panel from a
    // different range is not shown under the new rows; it waits for the refresh.
    const scopeKey = pdScopeKey(pdWindow('stats'));
    pdOpenIds('stats').forEach(pid => {
      const host = document.querySelector('#statsTableBody [data-provider-detail="' + cssEscape(pid) + '"]');
      if (!host) return;
      host.classList.remove('hidden');
      const cached = providerDetailCache[pdKey('stats', pid)];
      host.innerHTML = cached && cached.scopeKey === scopeKey
        ? renderProviderDetailHTML(cached)
        : '<div class="muted-text text-xs" style="padding:0.75rem 0;">' + escapeHtml(t('stats.loading')) + '</div>';
    });
  }

  // statsTrendMetric is what the trend plots: requests (success / failed /
  // canceled), tokens (input / output) or the average latency of each bucket.
  // Every one is a figure the buckets already carry; there is no per-bucket p95.
  let statsTrendMetric = 'requests';

  function statsTrendConfig(unit) {
    const perUnit = unit === 'minute';
    if (statsTrendMetric === 'tokens') {
      return {
        segments: [
          fwdSeg('in', t('chart.segInput'), 'bc-in', b => b.inputTokens || 0),
          fwdSeg('out', t('chart.segOutput'), 'bc-out', b => b.outputTokens || 0)
        ],
        yFormat: formatNum,
        unitLabel: t(perUnit ? 'chart.unitTokensMin' : 'chart.unitTokensHour')
      };
    }
    if (statsTrendMetric === 'latency') {
      return {
        // An average over zero requests is undefined, not 0 ms.
        segments: [fwdSeg('lat', t('chart.segLatency'), 'bc-lat', b => (b.requests ? b.avgLatencyMs : 0) || 0,
          (v, b) => b.requests ? fwdFmtLatency(v) : t('chart.noRequests'))],
        yFormat: fwdFmtLatency,
        unitLabel: t(perUnit ? 'chart.unitLatencyMin' : 'chart.unitLatencyHour')
      };
    }
    return {
      segments: fwdRequestSegments(),
      yFormat: formatNum,
      unitLabel: t(perUnit ? 'chart.unitReqMin' : 'chart.unitReqHour'),
      tipExtra: fwdBucketTipExtra
    };
  }

  // renderStatsTrend draws the history chart. The bucket unit follows the
  // selected range (per-minute for the 1-hour view, hourly beyond that), so the
  // heading names the unit rather than assuming hours. minuteSinceMs marks where
  // the per-minute memory began: minutes before it are drawn as "no data", never
  // as zero requests.
  function renderStatsTrend(buckets, unit, minuteSinceMs) {
    statsTrendLast = { buckets: buckets || [], unit: unit, minuteSinceMs: minuteSinceMs || 0 };
    const host = $('statsTrendChart');
    const isMinute = unit === 'minute';
    const title = $('statsTrendTitle');
    if (title) title.textContent = t(isMinute ? 'stats.trendTitleMinute' : 'stats.trendTitle');
    const note = $('statsTrendNote');
    // Per-minute buckets live only in memory, so say when they begin instead of
    // letting an empty 1-hour chart read as "no traffic" after a restart.
    // All time draws the 30 days of hourly history; the totals above go further back.
    if (note) {
      note.textContent = !isMinute
        ? (!statsCustomRange && !statsHistoryHours ? t('stats.trendAllNote') : '')
        : (minuteSinceMs
          ? t('stats.trendMinuteNoteSince', fwdFmtSince(minuteSinceMs))
          : t('stats.trendMinuteNote'));
    }
    if (!host) return;
    const series = buckets || [];
    const total = series.reduce((n, b) => n + (b.requests || 0), 0);
    const failed = series.reduce((n, b) => n + (b.failed || 0), 0);
    const tokens = series.reduce((n, b) => n + (b.inputTokens || 0) + (b.outputTokens || 0), 0);
    const cfg = statsTrendConfig(unit);
    const weighted = series.reduce((n, b) => n + (b.avgLatencyMs || 0) * (b.requests || 0), 0);
    const ariaSummary = statsTrendMetric === 'tokens'
      ? t('chart.summaryTokens', formatNum(tokens))
      : statsTrendMetric === 'latency'
        ? t('chart.summaryLatency', total ? fwdFmtLatency(Math.round(weighted / total)) : '—')
        : t('chart.summaryRequests', formatNum(total), formatNum(failed));
    fwdBarChart(host, {
      buckets: series,
      startOf: b => b.minute * (isMinute ? 60000 : 3600000),
      bucketMs: isMinute ? 60000 : 3600000,
      segments: cfg.segments,
      yFormat: cfg.yFormat,
      unitLabel: cfg.unitLabel,
      tipExtra: cfg.tipExtra,
      // Only the per-minute series is memory-only; hourly rollups are persisted.
      noDataBefore: isMinute ? minuteSinceMs : 0,
      empty: !total,
      emptyText: t('forward.noData'),
      summary: ariaSummary
    });

    const summary = $('statsTrendSummary');
    if (summary) {
      summary.textContent = total
        ? t('stats.trendSummary', formatNum(total), formatNum(failed), formatNum(tokens))
        : '';
    }
  }

  // ===== Cache analytics (Stats tab) =====
  // Cache read, write by TTL tier and uncached input over time, from the event
  // log: only events carry the 5m/1h split. Figures cover the selected range and
  // provider filter, but only back to where the event log starts (the card says
  // where). Kiro-pool traffic and estimated usage are left out because their
  // cache figures are not measured by an upstream; the card says how many.
  // It reports what happened; it does not judge why a miss happened.

  let cacheSeriesLast = null;
  let cacheView = 'writes';
  let cacheSeriesSeq = 0;

  async function loadCacheSeries() {
    const card = $('cacheCard');
    if (!card) return;
    const seq = ++cacheSeriesSeq;
    // The range this request asks for, captured now so the card's tag names the
    // data that comes back even if the selector moves meanwhile.
    const range = statsRangeSnapshot();
    const params = new URLSearchParams(statsRangeParams('cache'));
    if (statsSelectedProviders.size) params.set('provider', Array.from(statsSelectedProviders).join(','));
    let d = null;
    try {
      const res = await api('/forward-cache-series?' + params.toString());
      if (!res.ok) throw new Error('http ' + res.status);
      d = await res.json();
      d.range = range;
    } catch (e) { d = null; }
    // An answer for an older range or filter must not replace a newer one.
    if (seq !== cacheSeriesSeq) return;
    cacheSeriesLast = d;
    renderCacheAnalytics();
  }

  // fwdChartMessage replaces a chart with a plain message and forgets its last
  // drawing: otherwise an identical redraw later would be skipped as "unchanged"
  // and the message would stay.
  function fwdChartMessage(host, text) {
    if (!host) return;
    host._bcSig = null;
    host._bc = null;
    host.innerHTML = '<div class="muted-text text-xs" style="padding:1rem 0;">' + escapeHtml(text) + '</div>';
  }

  function cacheSegments(view) {
    if (view === 'share') {
      return [
        fwdSeg('read', t('forward.usageCacheRead'), 'bc-read', b => b.read),
        fwdSeg('write', t('forward.usageCacheWrite'), 'bc-write', b => b.write),
        fwdSeg('unc', t('forward.usageUncached'), 'bc-unc', b => b.uncached)
      ];
    }
    return [
      fwdSeg('w5m', t('cache.seg5m'), 'bc-w5m', b => b.write5m),
      fwdSeg('w1h', t('cache.seg1h'), 'bc-w1h', b => b.write1h),
      fwdSeg('wun', t('cache.segUntiered'), 'bc-wun', b => b.writeUntiered)
    ];
  }

  // cacheOpenWindow drills into Activity for the requests behind a bar: the same
  // time slice (clamped to the range the chart was drawn for), the providers
  // selected on this tab, and the same population (requests with upstream cache
  // usage, or those that wrote to the cache) so the list matches the bar.
  function cacheOpenWindow(since, until, population) {
    const d = cacheSeriesLast;
    if (d) { since = Math.max(since, d.from); until = Math.min(until, d.to); }
    openActivityWindow({
      providerIds: Array.from(statsSelectedProviders),
      since, until,
      minCacheWrite: population === 'writes' ? 1 : 0,
      cacheEligible: population !== 'writes',
      label: fwdFmtSince(since) + (until > since ? ' – ' + new Date(until).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) : '')
    });
  }

  function renderCacheAnalytics() {
    const card = $('cacheCard');
    if (!card) return;
    const d = cacheSeriesLast;
    const set = (id, html) => { const el = $(id); if (el) el.innerHTML = html; };
    const ret = (d && d.retention) || forwardStats.retention;
    const cap = ret && ret.eventRingCapacity ? formatNum(ret.eventRingCapacity) : '—';
    set('cacheScope', (d && d.range && !statsRangeIsAll(d.range) ? scopeRangeTag(statsRangeLabelOf(d.range)) : '') + (d && d.coverageFrom
      ? scopeTag('log', t('scope.log', fwdFmtSince(d.coverageFrom)), t('scope.logHint', cap)) : ''));
    if (!d) {
      set('cacheTiles', '');
      fwdChartMessage($('cacheChart'), t('stats.loadFailed'));
      set('cacheNotes', '');
      set('cacheTopWrites', '');
      return;
    }
    const tot = d.totals || {};
    const ex = d.excluded || {};
    const tok = fwdFmtTokens;

    // Notes first: they explain an empty card as much as a full one.
    const notes = [];
    const left = [];
    if (ex.pool) left.push(t('cache.exclPool', formatNum(ex.pool)));
    if (ex.estimated) left.push(t('cache.exclEstimated', formatNum(ex.estimated)));
    if (ex.notReported) left.push(t('cache.exclNotReported', formatNum(ex.notReported)));
    notes.push(t('cache.noteCounted', formatNum(d.eligible || 0)) + (left.length ? ' ' + t('cache.noteLeftOut', left.join(' · ')) : ''));
    if (d.coverageFrom && d.coverageFrom > d.from + d.bucketMs) notes.push(t('cache.noteCoverage', fwdFmtSince(d.coverageFrom)));
    notes.push(t('cache.noteNoVerdict'));
    set('cacheNotes', notes.map(n => '<p>' + escapeHtml(n) + '</p>').join(''));

    if (!d.eligible) {
      set('cacheTiles', '');
      fwdChartMessage($('cacheChart'), t('cache.empty'));
      set('cacheTopWrites', '');
      return;
    }

    const reuse = tot.readInput > 0 ? tot.read * 100 / tot.readInput : -1;
    const tierParts = [t('cache.tier5m', tok(tot.write5m || 0)), t('cache.tier1h', tok(tot.write1h || 0))];
    if (tot.writeUntiered) tierParts.push(t('cache.tierUntiered', tok(tot.writeUntiered)));
    set('cacheTiles',
      metricTile(t('cache.tileReuse'), fwdFmtPct(reuse), tot.readInput > 0 ? t('cache.tileReuseSub', tok(tot.read), tok(tot.readInput)) : '') +
      metricTile(t('cache.tileWrites'), tok(tot.write || 0), tierParts.join(' · ')) +
      metricTile(t('cache.tileUncached'), tok(tot.uncached || 0), tot.input > 0 ? t('cache.tileUncachedSub', (tot.uncached * 100 / tot.input).toFixed(1)) : '') +
      metricTile(t('cache.tileBig'), formatNum(tot.bigWrites || 0), t('cache.tileBigSub', tok(d.bigWriteMin), tok(tot.maxWrite || 0))));

    const title = $('cacheChartTitle');
    if (title) title.textContent = t(cacheView === 'share' ? 'cache.chartShare' : 'cache.chartWrites');
    const normalize = cacheView === 'share';
    fwdBarChart($('cacheChart'), {
      buckets: d.buckets || [],
      startOf: b => b.startMs,
      bucketMs: d.bucketMs,
      segments: cacheSegments(cacheView),
      yFormat: tok,
      unitLabel: t(normalize ? 'cache.unitShare' : 'cache.unitTokens', fwdFmtBucketWidth(d.bucketMs)),
      normalize,
      noDataBefore: d.coverageFrom,
      // With requests counted but nothing written, say so rather than "no requests".
      emptyText: t(normalize ? 'cache.empty' : 'cache.noWrites'),
      summary: t('cache.summaryChart', formatNum(d.eligible), tok(tot.write || 0)),
      tipFormat: tok,
      tipExtra: b => '<div class="bc-tip-row">' + escapeHtml(t('cache.tipRequests', formatNum(b.requests || 0), tok(b.read || 0))) + '</div>',
      // A bar with no write has nothing to open in the writes view.
      selectable: b => cacheView !== 'writes' || b.write > 0,
      onSelect: b => cacheOpenWindow(b.startMs, b.startMs + d.bucketMs - 1, cacheView === 'writes' ? 'writes' : 'eligible')
    });

    const rows = (d.topWrites || []);
    set('cacheTopWrites', rows.length
      ? '<div class="pd-table-scroll"><table class="pd-table"><thead><tr>' +
          '<th>' + escapeHtml(t('forward.colTime')) + '</th>' +
          '<th>' + escapeHtml(t('forward.colProvider')) + '</th>' +
          '<th>' + escapeHtml(t('forward.colModel')) + '</th>' +
          '<th>' + escapeHtml(t('forward.usageCacheWrite')) + '</th>' +
          '<th>' + escapeHtml(t('forward.usageCacheRead')) + '</th>' +
          '<th>' + escapeHtml(t('forward.usageCacheHit')) + '</th>' +
          '<th><span class="sr-only">' + escapeHtml(t('forward.colDetail')) + '</span></th>' +
          '</tr></thead><tbody>' +
          rows.map((w, i) => {
            const tier = ' <span class="muted-text">' + escapeHtml(fwdTierSplit(w.write5m, w.write1h) || t('forward.detailCacheTierUnknown')) + '</span>';
            return '<tr>' +
              '<td class="font-mono">' + escapeHtml(fwdFmtWhen(w.time)) + '</td>' +
              '<td>' + escapeHtml(w.providerName || fwdProviderNames[w.providerId] || w.providerId || '—') + '</td>' +
              '<td class="font-mono">' + escapeHtml(w.model || '—') + '</td>' +
              '<td class="font-mono">' + escapeHtml(tok(w.write)) + tier + '</td>' +
              '<td class="font-mono">' + escapeHtml(w.read == null ? '—' : tok(w.read)) + '</td>' +
              '<td class="font-mono">' + escapeHtml(w.read == null || !(w.input > 0) ? '—' : Math.round(w.read * 100 / w.input) + '%') + '</td>' +
              '<td><button type="button" class="btn btn-outline btn-sm" data-cache-open="' + i + '">' + escapeHtml(t('cache.openRequest')) + '</button></td>' +
              '</tr>';
          }).join('') + '</tbody></table></div>'
      : '<div class="muted-text text-xs">' + escapeHtml(t('cache.noWrites')) + '</div>');
  }

  // fwdFmtBucketWidth names a bucket width for the axis unit ("1 min", "15 min", "1 h").
  function fwdFmtBucketWidth(ms) {
    return ms >= 3600000 ? (ms / 3600000) + ' h' : (ms / 60000) + ' min';
  }

  // loadStatsCharts refreshes everything on the Stats tab that is drawn over time.
  function loadStatsCharts() {
    loadStatsHistory();
    loadCacheSeries();
  }

  // loadStatsHistory fetches the trend for the selected range and provider
  // filter. One selected provider (or none) is a single request — the endpoint
  // already scopes by id. Several selected providers fetch one series each and
  // merge here: every response shares the unit (same range), and buckets line
  // up on their raw minute/hour keys.
  async function loadStatsHistory() {
    try {
      const params = new URLSearchParams(statsRangeParams('history'));
      const ids = statsFilteredRows().map(p => p.providerId).filter(Boolean);
      if (ids.length <= 1) {
        if (ids.length === 1) params.set('id', ids[0]);
        const res = await api('/forward-history?' + params.toString());
        if (!res.ok) throw new Error('http ' + res.status);
        const d = await res.json();
        renderStatsTrend(d.buckets || [], d.unit, d.minuteSinceMs);
        return;
      }
      const responses = await Promise.all(ids.map(id => {
        const p = new URLSearchParams(params);
        p.set('id', id);
        return api('/forward-history?' + p.toString()).then(res => {
          if (!res.ok) throw new Error('http ' + res.status);
          return res.json();
        });
      }));
      const unit = responses[0] ? responses[0].unit : 'hour';
      renderStatsTrend(mergeHistoryBuckets(responses), unit, responses[0] ? responses[0].minuteSinceMs : 0);
    } catch (e) {
      renderStatsTrend([], !statsCustomRange && statsHistoryHours > 0 && statsHistoryHours <= 1 ? 'minute' : 'hour', 0);
    }
  }

  // mergeHistoryBuckets sums same-unit series bucket-for-bucket on their raw
  // keys, so a multi-provider trend reads exactly like a single-provider one.
  // Per-provider responses gap-fill with empty buckets, which keeps quiet
  // stretches visible instead of collapsing the axis.
  function mergeHistoryBuckets(responses) {
    const byKey = new Map();
    responses.forEach(r => (r.buckets || []).forEach(b => {
      const key = b.minute || 0;
      let t = byKey.get(key);
      if (!t) {
        t = { minute: key, requests: 0, success: 0, failed: 0, inputTokens: 0, outputTokens: 0, costUsd: 0, latencySum: 0 };
        byKey.set(key, t);
      }
      t.requests += b.requests || 0;
      t.success += fwdBucketSuccess(b);
      t.failed += b.failed || 0;
      t.inputTokens += b.inputTokens || 0;
      t.outputTokens += b.outputTokens || 0;
      t.costUsd += b.costUsd || 0;
      // Each bucket carries only its average; weighting by requests recovers the
      // merged average without needing the per-request sums.
      t.latencySum += (b.avgLatencyMs || 0) * (b.requests || 0);
    }));
    return Array.from(byKey.values())
      .map(b => Object.assign(b, { avgLatencyMs: b.requests ? Math.round(b.latencySum / b.requests) : 0 }))
      .sort((a, b) => a.minute - b.minute);
  }
  // statsRangeParams renders the active Stats-tab range as query params: the
  // custom window's from/to when one is applied, otherwise the preset's hours.
  // All time (hours 0) means no window for the provider figures, which are
  // lifetime counters. The series cannot go back that far, so they ask for what
  // their store keeps: 30 days of hourly history ('history'), and the event log
  // from its first event ('cache').
  function statsRangeParams(kind) {
    if (statsCustomRange) {
      return { from: String(statsCustomRange.from), to: String(statsCustomRange.to) };
    }
    if (statsHistoryHours > 0) return { hours: String(statsHistoryHours) };
    if (kind === 'history') return { hours: String(STATS_HISTORY_MAX_HOURS) };
    if (kind === 'cache') {
      const r = forwardStats.retention;
      return r && r.eventLogSinceMs > 0 ? { from: String(r.eventLogSinceMs) } : { hours: String(STATS_HISTORY_MAX_HOURS) };
    }
    return {};
  }

  // loadStatsWindow refetches the per-provider figures scoped to the selected
  // range and re-renders the two surfaces that read them. On failure the window
  // copy is dropped so the tab falls back to all-time rather than freezing on a
  // stale range.
  let statsWindowSeq = 0;

  async function loadStatsWindow() {
    const seq = ++statsWindowSeq;
    // What this request asks for, captured now: the scope tag must describe the
    // data that comes back, even if the selector moves while it is in flight.
    const scope = { range: statsRangeSnapshot(), inMemory: statsRangeInMemory() };
    let providers = null;
    try {
      const params = new URLSearchParams(statsRangeParams());
      const res = await api('/forward-stats?' + params.toString());
      if (!res.ok) throw new Error('http ' + res.status);
      const d = await res.json();
      providers = Array.isArray(d.providers) ? d.providers : null;
    } catch (e) {
      providers = null;
    }
    // A newer request owns the table now.
    if (seq !== statsWindowSeq) return;
    statsWindowProviders = providers;
    statsWindowScope = providers ? scope : null;
    renderScopeTags();
    renderStatsSummary();
    renderStatsTable();
    renderStatsCompare();
    refreshOpenProviderDetails('stats');
  }

  // loadTopIps fetches the per-source-IP leaderboard for the selected range and
  // renders it. The range filter is server-side (an all-time aggregate cannot be
  // re-cut by time); the text filter, the sort and the pager run client-side over
  // the fetched rows, so typing, sorting and paging never refetch.
  //
  // Every IP in the range is fetched (limit 0), not a top slice: sorting by "last
  // used" or filtering for an agent over the 50 busiest would silently miss the
  // quiet caller that is the answer. The server caps its table at 5000 IPs.
  async function loadTopIps() {
    try {
      const params = new URLSearchParams({ limit: '0' });
      if (topHours > 0) params.set('hours', String(topHours));
      topLoadedHours.ips = topHours;
      const res = await api('/top-ips?' + params.toString());
      if (!res.ok) throw new Error('http ' + res.status);
      const d = await res.json();
      topIpsCache = Array.isArray(d.ips) ? d.ips : [];
      topIpsTrustProxy = !!d.trustProxy;
      topIpsGeoSource = d.geo && typeof d.geo === 'object' ? d.geo : null;
      topIpsGeoUpdate = d.geoUpdate && typeof d.geoUpdate === 'object' ? d.geoUpdate : null;
    } catch (e) {
      topIpsCache = [];
      topIpsGeoSource = null;
    }
    topIpsRows = groupTopIps(topIpsCache);
    renderTopIps();
    // A download started elsewhere (another tab, the monthly check) is
    // followed too, so the page shows its outcome.
    if (topIpsGeoUpdate && topIpsGeoUpdate.running) pollGeoUpdate();
  }

  // ipSortKey turns an address into a fixed-width string that sorts in address
  // order with a plain comparison: IPv4 first, octets zero-padded; then IPv6 with
  // "::" expanded and every group padded to four hex digits. A text sort would put
  // 14.x after 101.x, and a numeric collator misreads hex groups (0a00 < 0900).
  function ipSortKey(addr) {
    const a = String(addr || '').toLowerCase();
    if (/^\d{1,3}(\.\d{1,3}){3}$/.test(a)) return '4:' + a.split('.').map(o => o.padStart(3, '0')).join('.');
    if (a.includes(':')) {
      const halves = a.split('::');
      const head = halves[0] ? halves[0].split(':') : [];
      const tail = halves.length > 1 && halves[1] ? halves[1].split(':') : [];
      const fill = halves.length > 1 ? Array(Math.max(0, 8 - head.length - tail.length)).fill('0') : [];
      return '6:' + head.concat(fill, tail).map(g => g.padStart(4, '0')).join(':');
    }
    return '9:' + a;
  }

  // ---- IPv6 networks ----
  // An IPv6 device picks the last 64 bits of its address itself and rotates them
  // (privacy addresses), so one home or phone line shows up as several addresses
  // inside the same /64. Addresses sharing a /64 fold into one network row, the
  // IPv6 counterpart of a household behind one NATed IPv4 address; the row
  // expands to the individual addresses.
  function ipv6Net64(addr) {
    const a = String(addr || '');
    // IPv4-mapped ("::ffff:1.2.3.4") and zoned addresses are not public /64s.
    if (!a.includes(':') || a.includes('.') || a.includes('%')) return '';
    return ipSortKey(a).slice(2).split(':').slice(0, 4)
      .map(g => g.replace(/^0+(?=.)/, '')).join(':') + '::/64';
  }

  // mergeIpGroup sums the addresses of one /64 into a network row. Latency is
  // request-weighted; agents merge per string (counts add, newest sighting wins).
  // Geo comes from the busiest address: one /64 is one connection, one owner.
  function mergeIpGroup(net, members) {
    const sum = k => members.reduce((s, m) => s + (m[k] || 0), 0);
    const requests = sum('requests');
    const latency = members.reduce((s, m) => s + (m.requests ? (m.avgLatencyMs || 0) * m.requests : 0), 0);
    let agents;
    // Same "no agents key" contract as a single row: an old server sends none.
    if (members.some(m => Array.isArray(m.agents))) {
      const byUa = new Map();
      members.forEach(m => (m.agents || []).forEach(a => {
        const ua = a.ua || '';
        const cur = byUa.get(ua) || { ua, requests: 0, lastUsed: 0 };
        cur.requests += a.requests || 0;
        cur.lastUsed = Math.max(cur.lastUsed, a.lastUsed || 0);
        byUa.set(ua, cur);
      }));
      agents = Array.from(byUa.values()).sort((a, b) => b.requests - a.requests || b.lastUsed - a.lastUsed);
    }
    const busiest = members.reduce((b, m) => ((m.requests || 0) > (b.requests || 0) ? m : b), members[0]);
    return {
      ip: net,
      members,
      requests,
      success: sum('success'),
      failed: sum('failed'),
      canceled: sum('canceled'),
      totalTokens: sum('totalTokens'),
      costUsd: sum('costUsd'),
      avgLatencyMs: requests ? Math.round(latency / requests) : 0,
      lastUsed: members.reduce((t, m) => Math.max(t, m.lastUsed || 0), 0),
      agents,
      geo: busiest.geo
    };
  }

  // groupTopIps folds IPv6 addresses that share a /64; a /64 seen through one
  // address only stays a plain row with its full address.
  function groupTopIps(rows) {
    const nets = new Map();
    const out = [];
    rows.forEach(r => {
      const net = ipv6Net64(r.ip);
      if (!net) { out.push(r); return; }
      if (!nets.has(net)) nets.set(net, []);
      nets.get(net).push(r);
    });
    nets.forEach((members, net) => out.push(members.length > 1 ? mergeIpGroup(net, members) : members[0]));
    return out;
  }

  // ---- Network column ----
  // countryName localises an ISO country code with the browser's own region
  // names, so the server sends codes only.
  let topIpsRegionNames = null;
  let topIpsRegionLocale = '';
  function countryName(code) {
    if (!code) return '';
    try {
      if (!topIpsRegionNames || topIpsRegionLocale !== appLocale()) {
        topIpsRegionLocale = appLocale();
        topIpsRegionNames = new Intl.DisplayNames([topIpsRegionLocale], { type: 'region' });
      }
      return topIpsRegionNames.of(code) || code;
    } catch (e) {
      return code;
    }
  }

  // topIpGeoParts is what the Network cell shows: the owner (organisation, else
  // its AS number) and the place (locality when the data has one, province or
  // state, country). The locality is where the carrier places the address block,
  // so the column hint calls it an estimate.
  function topIpGeoParts(geo) {
    if (!geo) return null;
    if (geo.private) return { name: t('stats.geoPrivate'), place: '', private: true };
    return {
      name: geo.org || (geo.asn ? 'AS' + geo.asn : ''),
      place: [geo.city, geo.region, countryName(geo.country)].filter(Boolean).join(', ')
    };
  }

  function topIpGeoText(geo) {
    const p = topIpGeoParts(geo);
    if (!p) return '';
    return [p.name, p.place, geo.country, geo.asn ? 'AS' + geo.asn : '', geo.hosting ? t('stats.geoHosting') : '']
      .filter(Boolean).join(' ');
  }

  function topIpGeoHtml(geo) {
    const p = topIpGeoParts(geo);
    if (!p || (!p.name && !p.place)) return '<span class="muted-text">—</span>';
    if (p.private) return '<span class="muted-text">' + escapeHtml(p.name) + '</span>';
    const title = [geo.asn ? 'AS' + geo.asn : '', geo.org, p.place].filter(Boolean).join(' · ');
    const main = p.name || p.place;
    const sub = p.name ? p.place : '';
    // The Datacenter tag rides on the second line, so it never cuts the owner.
    const tag = geo.hosting
      ? '<span class="stats-tag stats-tag--dc" title="' + escapeAttr(t('stats.geoHostingHint')) + '">' +
          escapeHtml(t('stats.geoHosting')) + '</span>'
      : '';
    return '<div class="top-ips-geo" title="' + escapeAttr(title) + '">' +
        '<div class="top-ips-geo-name">' + escapeHtml(main) + '</div>' +
        (sub || tag
          ? '<div class="top-ips-geo-sub text-xs muted-text">' + tag +
              (sub ? '<span class="top-ips-geo-place">' + escapeHtml(sub) + '</span>' : '') + '</div>'
          : '') +
      '</div>';
  }

  // topIpMatches is the text filter: address (a network's own addresses too),
  // any agent, or the network owner and place.
  function topIpMatches(row, q) {
    if ((row.ip || '').toLowerCase().includes(q)) return true;
    if ((row.members || []).some(m => (m.ip || '').toLowerCase().includes(q))) return true;
    if ((row.agents || []).some(a => (a.ua || '').toLowerCase().includes(q))) return true;
    // Place names carry Vietnamese accents ("Tây Mỗ"), so the match ignores them.
    return foldPlain(topIpGeoText(row.geo)).includes(foldPlain(q));
  }

  // topIpSortValue projects an IP row onto a sort key. null is "no value" (no
  // agent recorded, no request to average) and sorts last in both directions,
  // so reversing a column never brings the blanks to the top.
  function topIpSortValue(ip, key) {
    switch (key) {
      case 'ip': return ipSortKey(String(ip.ip || '').replace(/\/\d+$/, ''));
      case 'network': {
        const p = topIpGeoParts(ip.geo);
        return p && (p.name || p.place) ? [p.name, p.place].filter(Boolean).join(' ') : null;
      }
      case 'ua': {
        const first = (ip.agents || [])[0];
        return first && first.ua ? first.ua : null;
      }
      case 'okPct': return ip.requests ? (ip.success || 0) / ip.requests : null;
      case 'tokens': return ip.totalTokens || 0;
      case 'avg': return ip.requests ? (ip.avgLatencyMs || 0) : null;
      case 'lastUsed': return ip.lastUsed || null;
      default: return ip.requests || 0;
    }
  }

  // sortedTopIps orders rows by the active column. Ties fall back to request
  // volume, then the address, so equal rows keep their place across renders.
  // Agent strings use a numeric collator, so claude-cli/2.1.99 sorts before 2.1.280.
  function sortedTopIps(rows) {
    const key = topIpsSort.key;
    const dir = topIpsSort.desc ? -1 : 1;
    const coll = new Intl.Collator(appLocale(), { numeric: true, sensitivity: 'base' });
    return rows.slice().sort((a, b) => {
      const av = topIpSortValue(a, key);
      const bv = topIpSortValue(b, key);
      if (av === null || bv === null) {
        if (av !== bv) return av === null ? 1 : -1;
      } else {
        const c = key === 'ip' ? (av < bv ? -1 : av > bv ? 1 : 0)
          : typeof av === 'string' ? coll.compare(av, bv) : av - bv;
        if (c) return c * dir;
      }
      return (b.requests || 0) - (a.requests || 0) || coll.compare(a.ip || '', b.ip || '');
    });
  }

  function setTopIpsSort(key) {
    if (!TOP_IPS_SORTS.includes(key)) return;
    if (key === topIpsSort.key) {
      topIpsSort.desc = !topIpsSort.desc;
    } else {
      topIpsSort.key = key;
      // Text reads best A→Z; every numeric column reads best largest-first.
      topIpsSort.desc = key !== 'ip' && key !== 'ua' && key !== 'network';
    }
    writeListPref('kiro_top_ips_sort', topIpsSort.key);
    writeListPref('kiro_top_ips_sort_dir', topIpsSort.desc ? 'desc' : 'asc');
    topIpsView.page = 0;
    renderTopIps();
  }

  function renderTopIps() {
    const body = $('topIpsBody');
    if (!body) return;
    // The rows the popover points into are about to be replaced.
    closeTopIpAgents(false);
    const note = $('statsTopIpsNote');
    if (note) note.textContent = topIpsTrustProxy ? t('stats.topIpsProxyOn') : '';
    const q = topIpsQuery.trim().toLowerCase();
    // The filter matches the agent and the network too: "which IPs run curl" and
    // "who calls from a datacenter" are as common as "what is 1.2.3.4".
    const rows = sortedTopIps(q ? topIpsRows.filter(r => topIpMatches(r, q)) : topIpsRows);
    // A server that predates agent tracking sends no `agents` key at all; the
    // column stays hidden there rather than showing a row of dashes that reads
    // as "these callers sent no User-Agent". Same for geo without databases.
    const showUa = topIpsCache.some(ip => Array.isArray(ip.agents));
    const showGeo = !!topIpsGeoSource;
    qsa('#topIpsTable .top-ips-ua-col').forEach(th => { th.hidden = !showUa; });
    qsa('#topIpsTable .top-ips-geo-col').forEach(th => { th.hidden = !showGeo; });
    qsa('#topIpsTable th[data-ips-sort]').forEach(th => {
      const active = th.dataset.ipsSort === topIpsSort.key;
      th.classList.toggle('sorted', active);
      th.classList.toggle('desc', active && topIpsSort.desc);
      th.setAttribute('aria-sort', active ? (topIpsSort.desc ? 'descending' : 'ascending') : 'none');
    });
    renderTopIpsGeoCredit();
    const cols = 6 + (showUa ? 1 : 0) + (showGeo ? 1 : 0);
    // Counts are addresses, not rows: a folded network is still N callers.
    const addrs = r => (r.members ? r.members.length : 1);
    const countEl = $('topIpsCount');
    if (countEl) {
      const nets = topIpsRows.filter(r => r.members).length;
      countEl.textContent = q
        ? t('stats.topIpsCountFiltered', String(rows.reduce((n, r) => n + addrs(r), 0)), String(topIpsCache.length))
        : nets
          ? t('stats.topIpsCountGrouped', String(topIpsCache.length), String(nets))
          : t('stats.topIpsCount', String(topIpsCache.length));
    }
    const pg = listPage(topIpsView, rows);
    updateListPager('topIps', topIpsView, rows.length, pg);
    topIpsIndex = new Map();
    if (!rows.length) {
      body.innerHTML = '<tr><td colspan="' + cols + '" class="muted-text" style="padding:1rem;text-align:center;">' +
        escapeHtml(q ? t('stats.topIpsNoMatch') : t('stats.topIpsEmpty')) + '</td></tr>';
      return;
    }
    const statCells = ip => {
      const ok = ip.requests ? (100 * (ip.success || 0) / ip.requests) : -1;
      return (showUa ? '<td class="top-ips-ua">' + topIpAgentsHtml(ip) + '</td>' : '') +
        '<td class="num">' + escapeHtml(formatNum(ip.requests || 0)) + '</td>' +
        '<td class="num">' + escapeHtml(fwdFmtPct(ok)) + '</td>' +
        '<td class="num">' + escapeHtml(ip.totalTokens ? formatNum(ip.totalTokens) : '—') + '</td>' +
        '<td class="num">' + escapeHtml(ip.requests ? fwdFmtLatency(ip.avgLatencyMs) : '—') + '</td>' +
        '<td class="num">' + escapeHtml(ip.lastUsed ? fwdFmtWhen(ip.lastUsed) : '—') + '</td>';
    };
    body.innerHTML = pg.pageItems.map(ip => {
      topIpsIndex.set(ip.ip || '', ip);
      if (!ip.members) {
        return '<tr>' +
          '<td><span class="stats-name font-mono">' + escapeHtml(ip.ip || '—') + '</span></td>' +
          (showGeo ? '<td>' + topIpGeoHtml(ip.geo) + '</td>' : '') +
          statCells(ip) + '</tr>';
      }
      // A search for one of its addresses opens the network, so the hit shows.
      const hit = q && !(ip.ip || '').toLowerCase().includes(q) &&
        ip.members.some(m => (m.ip || '').toLowerCase().includes(q));
      const open = hit || topIpsOpenNets.has(ip.ip);
      const head = '<tr class="top-ips-net">' +
        '<td><button type="button" class="top-ips-net-btn" data-ip-net="' + escapeAttr(ip.ip) + '"' +
          ' aria-expanded="' + (open ? 'true' : 'false') + '" title="' + escapeAttr(t('stats.ipNetHint')) + '">' +
          '<i class="fa-solid fa-chevron-right top-ips-net-caret" aria-hidden="true"></i>' +
          '<span class="stats-name font-mono">' + escapeHtml(ip.ip) + '</span>' +
          '<span class="fwd-chip">' + escapeHtml(t('stats.ipNetCount', String(ip.members.length))) + '</span>' +
        '</button></td>' +
        (showGeo ? '<td>' + topIpGeoHtml(ip.geo) + '</td>' : '') +
        statCells(ip) + '</tr>';
      if (!open) return head;
      // Addresses repeat the network's owner only where it differs.
      const netGeo = topIpGeoText(ip.geo);
      return head + sortedTopIps(ip.members).map(m => {
        topIpsIndex.set(m.ip || '', m);
        const match = q && (m.ip || '').toLowerCase().includes(q);
        return '<tr class="top-ips-member' + (match ? ' is-match' : '') + '">' +
          '<td><span class="top-ips-member-ip font-mono">' + escapeHtml(m.ip || '—') + '</span></td>' +
          (showGeo ? '<td>' + (topIpGeoText(m.geo) === netGeo ? '' : topIpGeoHtml(m.geo)) + '</td>' : '') +
          statCells(m) + '</tr>';
      }).join('');
    }).join('');
  }

  // The licence of the default data (DB-IP Lite, CC BY 4.0) asks for a credit
  // line linking to the source; the date shows how old the download is. A
  // server that can download the data adds the update button here, or, before
  // the first download, an offer to fetch it.
  function renderTopIpsGeoCredit() {
    const el = $('topIpsGeoCredit');
    if (!el) return;
    const src = topIpsGeoSource;
    const upd = topIpsGeoUpdate;
    el.hidden = !src && !upd;
    if (el.hidden) { el.innerHTML = ''; return; }
    let text;
    if (src) {
      const url = /^https:\/\//.test(src.url || '') ? src.url : '';
      const label = 'IP Geolocation by ' + (src.name || 'DB-IP');
      text = (url
        ? '<a href="' + escapeAttr(url) + '" target="_blank" rel="noopener noreferrer">' + escapeHtml(label) + '</a>'
        : escapeHtml(label)) +
        (src.builtAt ? ' · ' + escapeHtml(t('stats.geoBuilt', new Date(src.builtAt).toLocaleDateString(appLocale()))) : '') +
        (upd && upd.autoMonthly
          ? ' · <span class="top-ips-geo-auto" title="' + escapeAttr(t('stats.geoAutoMonthlyHint')) + '">' +
              escapeHtml(t('stats.geoAutoMonthly')) + '</span>'
          : '');
    } else {
      text = escapeHtml(t('stats.geoMissing'));
    }
    let html = '<span>' + text + '</span>';
    if (upd) {
      const running = !!upd.running;
      const label = running ? t('stats.geoUpdating') : (src ? t('stats.geoUpdate') : t('stats.geoInstall'));
      html += '<button type="button" class="btn btn-outline btn-xs" data-geo-update' +
          ' title="' + escapeAttr(t('stats.geoUpdateHint')) + '"' + (running ? ' disabled aria-busy="true"' : '') + '>' +
          '<i class="fa-solid fa-rotate' + (running ? ' fa-spin' : '') + '" aria-hidden="true"></i>' +
          '<span>' + escapeHtml(label) + '</span></button>';
      if (upd.lastError && !running) {
        html += '<span class="top-ips-geo-error">' + escapeHtml(t('stats.geoUpdateFailed', upd.lastError)) + '</span>';
      }
    }
    el.innerHTML = html;
  }

  // startGeoUpdate asks the server to download the geo data; the download runs
  // there (about 70 MB), and pollGeoUpdate follows it.
  async function startGeoUpdate() {
    try {
      const res = await api('/geoip/update', { method: 'POST' });
      if (!res.ok) throw new Error('HTTP ' + res.status);
      const d = await res.json();
      if (d.status) topIpsGeoUpdate = d.status;
    } catch (e) {
      toastError(t('stats.geoUpdateFailed', e.message || String(e)));
      return;
    }
    renderTopIpsGeoCredit();
    pollGeoUpdate();
  }

  // pollGeoUpdate checks a running download every 2 s. When it ends it reports
  // the outcome and reloads the table, so new data shows without a refresh.
  // One poller at a time.
  let topIpsGeoPoll = null;
  function pollGeoUpdate() {
    if (topIpsGeoPoll) return;
    const tick = async () => {
      let d = null;
      try {
        const res = await api('/geoip/status');
        if (res.ok) d = await res.json();
      } catch (e) {
        // A dropped poll is retried on the next tick.
      }
      if (d && d.status) {
        topIpsGeoUpdate = d.status;
        if (!d.status.running) {
          topIpsGeoPoll = null;
          if (d.status.lastError) toastError(t('stats.geoUpdateFailed', d.status.lastError));
          else toastPrimary(t('stats.geoUpdated'));
          loadTopIps();
          return;
        }
        renderTopIpsGeoCredit();
      }
      topIpsGeoPoll = setTimeout(tick, 2000);
    };
    topIpsGeoPoll = setTimeout(tick, 2000);
  }

  // topIpAgentsHtml renders the agents one IP presented: the busiest one (what
  // the caller mostly runs) cut to the column, the rest behind a "+N" chip. The
  // whole cell is a button opening the full list, even for a single agent, whose
  // string is often longer than the column.
  function uaLabel(ua) {
    return ua ? ua : t('stats.uaNone');
  }
  function topIpAgentsHtml(ip) {
    const agents = ip.agents || [];
    if (!agents.length) return '<span class="muted-text">—</span>';
    const first = agents[0];
    return '<button type="button" class="top-ips-ua-btn" data-ip-agents="' + escapeAttr(ip.ip || '') + '"' +
      ' aria-haspopup="dialog" aria-expanded="false" title="' + escapeAttr(t('stats.uaShowAll')) + '">' +
      '<span class="top-ips-ua-main font-mono' + (first.ua ? '' : ' muted-text') + '">' + escapeHtml(uaLabel(first.ua)) + '</span>' +
      (agents.length > 1 ? '<span class="fwd-chip">+' + (agents.length - 1) + '</span>' : '') +
      '</button>';
  }

  // ---- User-Agent popover ----
  // One fixed-position element on <body>: the table sits in a horizontal scroller
  // that would clip anything positioned inside it. It shows a snapshot of one IP
  // and closes whenever the rows behind it are redrawn, the route changes, or its
  // trigger scrolls out of view, so it never points at a row that is gone.
  let topIpAgentsPop = null;
  let topIpAgentsTrigger = null;

  function topIpAgentsPopHtml(ip) {
    const q = topIpsQuery.trim().toLowerCase();
    const agents = ip.agents || [];
    const items = agents.map(a => {
      const match = q && (a.ua || '').toLowerCase().includes(q);
      return '<li class="ua-pop-item' + (match ? ' is-match' : '') + '">' +
        '<div class="ua-pop-ua font-mono' + (a.ua ? '' : ' muted-text') + '">' + escapeHtml(uaLabel(a.ua)) + '</div>' +
        '<div class="ua-pop-meta text-xs muted-text"' + (a.lastUsed ? ' title="' + escapeAttr(fwdFmtWhen(a.lastUsed)) + '"' : '') + '>' +
          escapeHtml(t('stats.uaSeen', formatNum(a.requests || 0), a.lastUsed ? fmtAgo(a.lastUsed) : '—')) +
        '</div>' +
      '</li>';
    }).join('');
    // Agents are not kept per time bucket: a windowed view can only say which
    // agents were seen in it, so say so when a window is selected.
    const note = topHours > 0
      ? '<p class="ua-pop-note text-xs muted-text">' + escapeHtml(t('stats.uaPopWindowNote')) + '</p>'
      : '';
    return '<div class="ua-pop-head">' +
        '<div class="ua-pop-title">' +
          '<span class="font-mono">' + escapeHtml(ip.ip || '—') + '</span>' +
          (agents.length > 1 ? '<span class="text-xs muted-text">' + escapeHtml(t('stats.uaPopCount', String(agents.length))) + '</span>' : '') +
        '</div>' +
        '<button type="button" class="btn btn-ghost btn-xs ua-pop-close" data-ua-pop-close' +
          ' aria-label="' + escapeAttr(t('common.close')) + '" title="' + escapeAttr(t('common.close')) + '">' +
          '<i class="fa-solid fa-xmark" aria-hidden="true"></i></button>' +
      '</div>' +
      '<ul class="ua-pop-list">' + items + '</ul>' + note;
  }

  function placeTopIpAgents() {
    const pop = topIpAgentsPop;
    const trigger = topIpAgentsTrigger;
    if (!pop || pop.hidden || !trigger) return;
    const rect = trigger.getBoundingClientRect();
    // A trigger scrolled out of sight leaves a popover pointing at nothing.
    if (!trigger.isConnected || rect.bottom < 0 || rect.top > window.innerHeight) {
      closeTopIpAgents(false);
      return;
    }
    const gap = 6;
    // Measure at the natural height, not the cap left by the last placement.
    pop.style.maxHeight = '';
    const width = Math.min(pop.offsetWidth, window.innerWidth - 16);
    const left = Math.max(8, Math.min(rect.left, window.innerWidth - width - 8));
    const below = window.innerHeight - rect.bottom - gap;
    const above = rect.top - gap;
    const openUp = below < pop.offsetHeight && above > below;
    pop.style.left = Math.round(left) + 'px';
    pop.style.maxHeight = Math.round(Math.max(120, (openUp ? above : below) - 8)) + 'px';
    pop.style.top = openUp ? 'auto' : Math.round(rect.bottom + gap) + 'px';
    pop.style.bottom = openUp ? Math.round(window.innerHeight - rect.top + gap) + 'px' : 'auto';
  }

  function openTopIpAgents(trigger) {
    const ip = topIpsIndex.get(trigger.dataset.ipAgents || '');
    if (!ip) return;
    openTopPop(trigger, t('stats.uaPopTitle', ip.ip || ''), topIpAgentsPopHtml(ip));
  }

  // openTopPop shows one row's detail list (an IP's agents, a key's source IPs)
  // in the shared popover, anchored to the cell that opened it.
  function openTopPop(trigger, label, html) {
    closeTopIpAgents(false);
    if (!topIpAgentsPop) {
      topIpAgentsPop = document.createElement('div');
      topIpAgentsPop.id = 'topIpsAgentsPop';
      topIpAgentsPop.className = 'ua-pop';
      topIpAgentsPop.setAttribute('role', 'dialog');
      topIpAgentsPop.tabIndex = -1;
      topIpAgentsPop.hidden = true;
      document.body.appendChild(topIpAgentsPop);
    }
    const pop = topIpAgentsPop;
    pop.setAttribute('aria-label', label);
    pop.innerHTML = html;
    pop.hidden = false;
    topIpAgentsTrigger = trigger;
    trigger.setAttribute('aria-expanded', 'true');
    placeTopIpAgents();
    // Focus moves in so a screen reader reads the list and Escape lands here;
    // closing hands it back to the trigger.
    pop.focus({ preventScroll: true });
  }

  function closeTopIpAgents(restoreFocus) {
    const pop = topIpAgentsPop;
    if (!pop || pop.hidden) return;
    pop.hidden = true;
    const trigger = topIpAgentsTrigger;
    topIpAgentsTrigger = null;
    if (trigger) {
      trigger.setAttribute('aria-expanded', 'false');
      if (restoreFocus && trigger.isConnected) trigger.focus();
    }
  }

  // ---- Top page tabs ----
  // openTop runs on entering the page: it shows the remembered tab and loads it.
  function openTop() {
    showTopTab(topTab, false);
    loadTopTab(topTab);
  }

  // applyTopParams opens the leaderboard a drill-down names: tab (ips, keys,
  // models), a preset range (hours, 0 for all time; Top has no custom range),
  // sort (a column of that tab, largest first) and q (the tab's text filter).
  // Other filters of the tab are cleared so the named row is not hidden.
  function applyTopParams(params) {
    if (!params) return;
    const tab = params.get('tab');
    if (TOP_TABS.includes(tab)) {
      topTab = tab;
      writeListPref('kiro_top_tab', tab);
    }
    const r = routeParamRange(params);
    if (r && !r.from) {
      topHours = r.hours;
      const sel = $('topIpsRangeSelect');
      if (sel) { sel.value = r.hours ? String(r.hours) : ''; syncCustomSelect(sel); }
      topIpsView.page = 0;
      topKeysView.page = 0;
      topModelsView.page = 0;
    }
    const sortKey = params.get('sort');
    const sort = topTab === 'keys' ? topKeysSort : topTab === 'models' ? topModelsSort : null;
    if (sort && sortKey && sort.allowed.includes(sortKey) && !sort.textKeys.includes(sortKey)) {
      sort.key = sortKey;
      sort.desc = true;
      writeListPref(sort.prefKey + '_sort', sort.key);
      writeListPref(sort.prefKey + '_sort_dir', 'desc');
    }
    if (params.has('q')) {
      const q = params.get('q').slice(0, 200);
      const setBox = (id, v) => { const el = $(id); if (el) el.value = v; };
      if (topTab === 'keys') {
        topKeysQuery = q;
        topKeysStatus = '';
        setBox('topKeysFilter', q);
        const st = $('topKeysStatus');
        if (st) { st.value = ''; syncCustomSelect(st); }
        topKeysView.page = 0;
      } else if (topTab === 'models') {
        topModelsQuery = q;
        topModelsProvider = '';
        setBox('topModelsFilter', q);
        topModelsView.page = 0;
      } else {
        topIpsQuery = q;
        setBox('topIpsFilterIp', q);
        topIpsView.page = 0;
      }
    }
  }

  function loadTopTab(tab) {
    if (tab === 'keys') loadTopKeys();
    else if (tab === 'models') loadTopModels();
    else loadTopIps();
  }

  // ---- Shared list mechanics for the Top Keys / Top Models tables ----
  // Each table keeps a sort ({key, desc}, remembered per browser), a pager view
  // and a header row of th[data-top-sort]. Top IPs predates these and keeps its
  // own copy (it also folds IPv6 networks).
  function makeTopSort(prefKey, allowed, textKeys) {
    return {
      prefKey, allowed, textKeys,
      key: readListPref(prefKey + '_sort', allowed, 'requests'),
      desc: readListPref(prefKey + '_sort_dir', ['asc', 'desc'], 'desc') === 'desc'
    };
  }
  function makeTopView(prefKey) {
    return {
      prefKey,
      pageSize: parseInt(readListPref(prefKey + '_page_size', LIST_PAGE_SIZES.map(String), '20'), 10),
      page: 0
    };
  }

  // toggleTopSort applies a header click: the same column reverses, a new one
  // starts in its natural direction (text A-Z, numbers largest first).
  function toggleTopSort(sort, key) {
    if (!sort.allowed.includes(key)) return false;
    if (key === sort.key) {
      sort.desc = !sort.desc;
    } else {
      sort.key = key;
      sort.desc = !sort.textKeys.includes(key);
    }
    writeListPref(sort.prefKey + '_sort', sort.key);
    writeListPref(sort.prefKey + '_sort_dir', sort.desc ? 'desc' : 'asc');
    return true;
  }

  // sortTopRows orders rows by valueOf(row, sort.key). null is "no value" and
  // sorts last in both directions; ties fall back to volume, then idOf.
  function sortTopRows(rows, sort, valueOf, idOf) {
    const dir = sort.desc ? -1 : 1;
    const coll = new Intl.Collator(appLocale(), { numeric: true, sensitivity: 'base' });
    return rows.slice().sort((a, b) => {
      const av = valueOf(a, sort.key);
      const bv = valueOf(b, sort.key);
      if (av === null || bv === null) {
        if (av !== bv) return av === null ? 1 : -1;
      } else {
        const c = typeof av === 'string' ? coll.compare(av, bv) : av - bv;
        if (c) return c * dir;
      }
      return (b.requests || 0) - (a.requests || 0) || coll.compare(idOf(a), idOf(b));
    });
  }

  // topStatValue covers the columns every leaderboard row shares.
  function topStatValue(row, key) {
    switch (key) {
      case 'okPct': return row.requests ? (row.success || 0) / row.requests : null;
      case 'tokens': return row.totalTokens || 0;
      case 'avg': return row.requests ? (row.avgLatencyMs || 0) : null;
      case 'lastUsed': return row.lastUsed || null;
      default: return row.requests || 0;
    }
  }

  // topStatCells renders those shared columns, in table order.
  function topStatCells(row) {
    const ok = row.requests ? (100 * (row.success || 0) / row.requests) : -1;
    return '<td class="num">' + escapeHtml(formatNum(row.requests || 0)) + '</td>' +
      '<td class="num">' + escapeHtml(fwdFmtPct(ok)) + '</td>' +
      '<td class="num">' + escapeHtml(row.totalTokens ? formatNum(row.totalTokens) : '—') + '</td>' +
      '<td class="num">' + escapeHtml(row.requests ? fwdFmtLatency(row.avgLatencyMs) : '—') + '</td>' +
      '<td class="num">' + escapeHtml(row.lastUsed ? fwdFmtWhen(row.lastUsed) : '—') + '</td>';
  }

  function syncTopSortHeaders(tableId, sort) {
    qsa('#' + tableId + ' th[data-top-sort]').forEach(th => {
      const active = th.dataset.topSort === sort.key;
      th.classList.toggle('sorted', active);
      th.classList.toggle('desc', active && sort.desc);
      th.setAttribute('aria-sort', active ? (sort.desc ? 'descending' : 'ascending') : 'none');
    });
  }

  // topTableMessage fills the body with one centred line (empty, no match, or a
  // server without the endpoint).
  function topTableMessage(body, cols, msg) {
    body.innerHTML = '<tr><td colspan="' + cols + '" class="muted-text" style="padding:1rem;text-align:center;">' +
      escapeHtml(msg) + '</td></tr>';
  }

  // fetchTopRows loads one leaderboard for the shared range. null means the
  // server has no such endpoint (404); an empty list covers every other failure.
  async function fetchTopRows(path, field) {
    const params = new URLSearchParams({ limit: '0' });
    if (topHours > 0) params.set('hours', String(topHours));
    try {
      const res = await api(path + '?' + params.toString());
      if (res.status === 404) return null;
      if (!res.ok) throw new Error('http ' + res.status);
      const d = await res.json();
      return Array.isArray(d[field]) ? d[field] : [];
    } catch (e) {
      return [];
    }
  }

  // bindTopList wires one table's header sort (click, Enter, Space), its pager
  // and page size; onClick gets every other click in the table first.
  function bindTopList(o) {
    const table = $(o.tableId);
    if (table) {
      table.addEventListener('click', e => {
        const th = e.target.closest('th[data-top-sort]');
        if (th) {
          if (toggleTopSort(o.sort, th.dataset.topSort)) { o.view.page = 0; o.render(); }
          return;
        }
        if (o.onClick) o.onClick(e);
      });
      table.addEventListener('keydown', e => {
        if (e.key !== 'Enter' && e.key !== ' ') return;
        const th = e.target.closest('th[data-top-sort]');
        if (!th) return;
        e.preventDefault();
        if (toggleTopSort(o.sort, th.dataset.topSort)) { o.view.page = 0; o.render(); }
      });
    }
    const size = $(o.pagerId + 'PageSize');
    if (size) {
      size.value = String(o.view.pageSize);
      syncCustomSelect(size);
      size.addEventListener('change', () => {
        const n = parseInt(size.value, 10);
        if (!LIST_PAGE_SIZES.includes(n)) return;
        // Keep the first visible row on screen rather than jumping to page 1.
        const first = o.view.page * o.view.pageSize;
        o.view.pageSize = n;
        o.view.page = Math.floor(first / n);
        writeListPref(o.view.prefKey + '_page_size', n);
        o.render();
      });
    }
    const pager = $(o.pagerId + 'Pager');
    if (pager) {
      pager.addEventListener('click', e => {
        const btn = e.target.closest('[data-list-page]');
        if (!btn || btn.disabled) return;
        o.view.page += btn.dataset.listPage === 'next' ? 1 : -1;
        o.render();
        const card = pager.closest('.card');
        if (card && card.getBoundingClientRect().top < 0) card.scrollIntoView({ block: 'start' });
      });
    }
  }

  // topSeenCellHtml is the cell for a row's related list (a key's IPs, a model's
  // providers): the busiest entry, a "+N" chip for the rest, the whole cell a
  // button opening the full list, like the User-Agent cell.
  function topSeenCellHtml(attr, id, items, label, hint) {
    if (!items.length) return '<span class="muted-text">—</span>';
    return '<button type="button" class="top-ips-ua-btn" ' + attr + '="' + escapeAttr(id) + '"' +
      ' aria-haspopup="dialog" aria-expanded="false" title="' + escapeAttr(hint) + '">' +
      '<span class="top-ips-ua-main">' + label(items[0]) + '</span>' +
      (items.length > 1 ? '<span class="fwd-chip">+' + (items.length - 1) + '</span>' : '') +
      '</button>';
  }

  // topPopHtml is the popover body for those lists: a title, the items, and the
  // windowed-count note when a range is selected.
  function topPopHtml(title, countText, itemsHtml, windowNote) {
    const note = topHours > 0
      ? '<p class="ua-pop-note text-xs muted-text">' + escapeHtml(windowNote) + '</p>'
      : '';
    return '<div class="ua-pop-head">' +
        '<div class="ua-pop-title">' +
          '<span>' + escapeHtml(title) + '</span>' +
          (countText ? '<span class="text-xs muted-text">' + escapeHtml(countText) + '</span>' : '') +
        '</div>' +
        '<button type="button" class="btn btn-ghost btn-xs ua-pop-close" data-ua-pop-close' +
          ' aria-label="' + escapeAttr(t('common.close')) + '" title="' + escapeAttr(t('common.close')) + '">' +
          '<i class="fa-solid fa-xmark" aria-hidden="true"></i></button>' +
      '</div>' +
      '<ul class="ua-pop-list">' + itemsHtml + '</ul>' + note;
  }

  function topSeenMetaHtml(x) {
    return '<div class="ua-pop-meta text-xs muted-text"' + (x.lastUsed ? ' title="' + escapeAttr(fwdFmtWhen(x.lastUsed)) + '"' : '') + '>' +
      escapeHtml(t('stats.uaSeen', formatNum(x.requests || 0), x.lastUsed ? fmtAgo(x.lastUsed) : '—')) +
      '</div>';
  }

  // showTopTab switches the visible leaderboard (the WAI-ARIA tabs pattern: one
  // tab in the tab order, arrows move between them). A tab loaded under another
  // range reloads; one already current is shown from its cached rows.
  function showTopTab(tab, load) {
    if (!TOP_TABS.includes(tab)) return;
    closeTopIpAgents(false);
    topTab = tab;
    writeListPref('kiro_top_tab', tab);
    qsa('#topTabs [data-top-tab]').forEach(btn => {
      const on = btn.dataset.topTab === tab;
      btn.setAttribute('aria-selected', String(on));
      btn.tabIndex = on ? 0 : -1;
      const pane = $(btn.getAttribute('aria-controls'));
      if (pane) pane.hidden = !on;
    });
    // The Trust Proxy note is about resolving caller IPs, which both tabs show.
    if (load && topLoadedHours[tab] !== topHours) loadTopTab(tab);
  }

  // ---- Top Keys ----
  // Per-key rows come from /top-keys (the live metrics store, same counters as
  // Top IPs). Each key's current name and status come from the API Keys list,
  // fetched alongside it; the row's own name is the fallback that still labels a
  // deleted key. A server without the endpoint leaves the tab with a notice.
  let topKeysCache = [];
  let topKeysSupported = true;
  // API Keys list by id; null when it could not be loaded. Complete is false when
  // the server returned only a page of the keys, in which case a key missing from
  // it cannot be called deleted.
  let topKeysRegistry = null;
  let topKeysRegistryComplete = false;
  let topKeysQuery = '';
  let topKeysStatus = '';
  let topKeysIndex = new Map();
  const topKeysSort = makeTopSort('kiro_top_keys',
    ['name', 'status', 'ips', 'requests', 'okPct', 'tokens', 'avg', 'lastUsed'], ['name', 'status']);
  const topKeysView = makeTopView('kiro_top_keys');
  // The API Keys list caps one page at 200 (Service.List).
  const TOP_KEYS_REGISTRY_LIMIT = 200;

  async function loadTopKeys() {
    topLoadedHours.keys = topHours;
    const [rows, regRes] = await Promise.all([
      fetchTopRows('/top-keys', 'keys'),
      api('/api-keys?limit=' + TOP_KEYS_REGISTRY_LIMIT).catch(() => null)
    ]);
    topKeysSupported = rows !== null;
    topKeysCache = rows || [];
    try {
      if (!regRes || !regRes.ok) throw new Error('http ' + (regRes ? regRes.status : 0));
      const d = await regRes.json();
      const list = Array.isArray(d.apiKeys) ? d.apiKeys : [];
      topKeysRegistry = new Map(list.map(k => [k.id, k]));
      topKeysRegistryComplete = list.length >= (typeof d.total === 'number' ? d.total : list.length);
    } catch (e) {
      topKeysRegistry = null;
      topKeysRegistryComplete = false;
    }
    renderTopKeys();
  }

  // topKeyInfo resolves what a row shows about its key: the API Keys entry when
  // there is one, else the name it last ran under, and whether it is the unkeyed
  // row or a key since deleted.
  function topKeyInfo(row) {
    const id = row.keyId || '';
    if (!id) return { kind: 'unkeyed', name: t('top.keyUnkeyed'), entry: null };
    const entry = topKeysRegistry ? topKeysRegistry.get(id) : null;
    if (entry) return { kind: 'key', name: entry.name || t('apiKeys.unnamed'), entry };
    const deleted = !!topKeysRegistry && topKeysRegistryComplete;
    return { kind: deleted ? 'deleted' : 'unknown', name: row.name || id.slice(0, 8), entry: null };
  }

  // topKeyStatus is the status filter's value for a row: the API Keys status, or
  // deleted / unkeyed for the rows that have none.
  function topKeyStatus(row) {
    const info = topKeyInfo(row);
    if (info.kind === 'key') return info.entry.status || (info.entry.enabled ? 'active' : 'disabled');
    return info.kind === 'unknown' ? '' : info.kind;
  }

  function topKeyMatches(row, q) {
    const info = topKeyInfo(row);
    const hay = [info.name, row.name, row.keyId, info.entry && info.entry.keyMasked];
    if (hay.some(v => v && String(v).toLowerCase().includes(q))) return true;
    return (row.ips || []).some(x => (x.ip || '').toLowerCase().includes(q));
  }

  function topKeySortValue(row, key) {
    switch (key) {
      case 'name': return topKeyInfo(row).name.toLowerCase();
      case 'status': return topKeyStatus(row) || null;
      case 'ips': return (row.ips || []).length || null;
      default: return topStatValue(row, key);
    }
  }

  function topKeyNameHtml(row, info) {
    if (info.kind === 'unkeyed') {
      return '<span class="top-keys-name muted-text" title="' + escapeAttr(t('top.keyUnkeyedHint')) + '">' +
        escapeHtml(info.name) + '</span>';
    }
    const masked = info.entry && info.entry.keyMasked
      ? '<div class="top-keys-masked font-mono text-xs muted-text">' + escapeHtml(info.entry.keyMasked) + '</div>'
      : '';
    const tag = info.kind === 'deleted'
      ? '<span class="stats-tag stats-tag--orphan" title="' + escapeAttr(t('top.keyDeletedHint')) + '">' + escapeHtml(t('top.keyDeleted')) + '</span>'
      : '';
    return '<div class="top-keys-name"><span class="stats-name">' + escapeHtml(info.name) + '</span>' + tag + '</div>' + masked;
  }

  function topKeyStatusHtml(info) {
    if (info.kind === 'key') return apiKeyStatusBadge(info.entry);
    return '<span class="muted-text">—</span>';
  }

  function topKeyIpsPopHtml(row, info) {
    const q = topKeysQuery.trim().toLowerCase();
    const ips = row.ips || [];
    const items = ips.map(x => {
      const match = q && (x.ip || '').toLowerCase().includes(q);
      return '<li class="ua-pop-item' + (match ? ' is-match' : '') + '">' +
        '<button type="button" class="ua-pop-link font-mono" data-top-goto-ip="' + escapeAttr(x.ip || '') + '"' +
          ' title="' + escapeAttr(t('top.ipShowInIps')) + '">' + escapeHtml(x.ip || '—') + '</button>' +
        topSeenMetaHtml(x) +
      '</li>';
    }).join('');
    return topPopHtml(info.name, ips.length > 1 ? t('top.ipsPopCount', String(ips.length)) : '',
      items, t('top.ipsPopWindowNote'));
  }

  function openTopKeyIps(trigger) {
    const row = topKeysIndex.get(trigger.dataset.keyIps || '');
    if (!row) return;
    const info = topKeyInfo(row);
    openTopPop(trigger, t('top.ipsPopTitle', info.name), topKeyIpsPopHtml(row, info));
  }

  // showIpInTop switches to Top IPs filtered to one address, the way back from
  // a key to the caller behind it.
  function showIpInTop(ip) {
    topIpsQuery = ip;
    topIpsView.page = 0;
    const input = $('topIpsFilterIp');
    if (input) input.value = ip;
    showTopTab('ips', true);
    renderTopIps();
  }

  // openTopKeyInApiKeys opens the key's edit dialog on the API Keys page, the
  // page that owns the key; Top Keys only reads it.
  function openTopKeyInApiKeys(id) {
    const entry = topKeysRegistry && topKeysRegistry.get(id);
    if (!entry) return;
    navigateThen('apikeys', () => openApiKeyModal(entry, 'edit'));
  }

  function renderTopKeys() {
    const body = $('topKeysBody');
    if (!body) return;
    closeTopIpAgents(false);
    syncTopSortHeaders('topKeysTable', topKeysSort);
    const q = topKeysQuery.trim().toLowerCase();
    const rows = sortTopRows(topKeysCache.filter(r =>
      (!q || topKeyMatches(r, q)) && (!topKeysStatus || topKeyStatus(r) === topKeysStatus)),
    topKeysSort, topKeySortValue, r => r.keyId || '');
    const countEl = $('topKeysCount');
    if (countEl) {
      countEl.textContent = !topKeysSupported ? ''
        : (q || topKeysStatus)
          ? t('top.keysCountFiltered', String(rows.length), String(topKeysCache.length))
          : t('top.keysCount', String(topKeysCache.length));
    }
    const pg = listPage(topKeysView, rows);
    updateListPager('topKeys', topKeysView, rows.length, pg);
    topKeysIndex = new Map();
    if (!rows.length) {
      topTableMessage(body, 9, !topKeysSupported ? t('top.keysUnsupported')
        : (q || topKeysStatus) ? t('top.keysNoMatch') : t('top.keysEmpty'));
      return;
    }
    body.innerHTML = pg.pageItems.map(row => {
      topKeysIndex.set(row.keyId || '', row);
      const info = topKeyInfo(row);
      const action = info.kind === 'key'
        ? '<button type="button" class="btn btn-ghost btn-xs" data-top-key-open="' + escapeAttr(row.keyId) + '"' +
            ' title="' + escapeAttr(t('top.keyOpen')) + '" aria-label="' + escapeAttr(t('top.keyOpen') + ': ' + info.name) + '">' +
            '<i class="fa-solid fa-pen-to-square" aria-hidden="true"></i></button>'
        : '';
      return '<tr>' +
        '<td>' + topKeyNameHtml(row, info) + '</td>' +
        '<td>' + topKeyStatusHtml(info) + '</td>' +
        '<td class="top-ips-ua">' + topSeenCellHtml('data-key-ips', row.keyId || '', row.ips || [],
          x => '<span class="font-mono">' + escapeHtml(x.ip) + '</span>', t('top.ipsShowAll')) + '</td>' +
        topStatCells(row) +
        '<td class="top-keys-act">' + action + '</td>' +
        '</tr>';
    }).join('');
  }

  // ---- Top Models ----
  // Per client model (the name callers ask for, which routes match on), from
  // /top-models, with the provider/model pairs that served it. The provider
  // filter offers the providers present in the loaded rows.
  let topModelsCache = [];
  let topModelsSupported = true;
  let topModelsQuery = '';
  let topModelsProvider = '';
  let topModelsIndex = new Map();
  const topModelsSort = makeTopSort('kiro_top_models',
    ['model', 'served', 'requests', 'okPct', 'tokens', 'avg', 'lastUsed'], ['model', 'served']);
  const topModelsView = makeTopView('kiro_top_models');

  async function loadTopModels() {
    topLoadedHours.models = topHours;
    const rows = await fetchTopRows('/top-models', 'models');
    topModelsSupported = rows !== null;
    topModelsCache = rows || [];
    renderTopModelProviders();
    renderTopModels();
  }

  function servedLabel(x) {
    return (x.provider || '—') + ' · ' + (x.model || '—');
  }

  // renderTopModelProviders rebuilds the provider select from the loaded rows.
  // A selected provider with no rows in the new range stays selected (and
  // listed), so a range change never quietly widens the filter.
  function renderTopModelProviders() {
    const sel = $('topModelsProvider');
    if (!sel) return;
    const names = new Set();
    topModelsCache.forEach(r => (r.served || []).forEach(x => { if (x.provider) names.add(x.provider); }));
    if (topModelsProvider) names.add(topModelsProvider);
    const coll = new Intl.Collator(appLocale(), { numeric: true, sensitivity: 'base' });
    sel.innerHTML = '<option value="">' + escapeHtml(t('top.providerAll')) + '</option>' +
      Array.from(names).sort(coll.compare).map(n =>
        '<option value="' + escapeAttr(n) + '">' + escapeHtml(n) + '</option>').join('');
    sel.value = topModelsProvider;
    syncCustomSelect(sel);
  }

  function topModelMatches(row, q) {
    if ((row.model || '').toLowerCase().includes(q)) return true;
    return (row.served || []).some(x => servedLabel(x).toLowerCase().includes(q));
  }

  function topModelSortValue(row, key) {
    switch (key) {
      case 'model': return (row.model || '').toLowerCase();
      case 'served': {
        const first = (row.served || [])[0];
        return first ? servedLabel(first).toLowerCase() : null;
      }
      default: return topStatValue(row, key);
    }
  }

  function servedItemHtml(x) {
    return '<span class="top-models-prov">' + escapeHtml(x.provider || '—') + '</span>' +
      '<span class="font-mono">' + escapeHtml(x.model || '—') + '</span>';
  }

  function openTopModelServed(trigger) {
    const row = topModelsIndex.get(trigger.dataset.modelServed || '');
    if (!row) return;
    const q = topModelsQuery.trim().toLowerCase();
    const served = row.served || [];
    const items = served.map(x => {
      const match = (q && servedLabel(x).toLowerCase().includes(q)) || (topModelsProvider && x.provider === topModelsProvider);
      return '<li class="ua-pop-item' + (match ? ' is-match' : '') + '">' +
        '<div class="ua-pop-ua">' + servedItemHtml(x) + '</div>' + topSeenMetaHtml(x) + '</li>';
    }).join('');
    openTopPop(trigger, t('top.servedPopTitle', row.model || ''),
      topPopHtml(row.model || '', served.length > 1 ? t('top.servedPopCount', String(served.length)) : '',
        items, t('top.servedPopWindowNote')));
  }

  function renderTopModels() {
    const body = $('topModelsBody');
    if (!body) return;
    closeTopIpAgents(false);
    syncTopSortHeaders('topModelsTable', topModelsSort);
    const q = topModelsQuery.trim().toLowerCase();
    const prov = topModelsProvider;
    const rows = sortTopRows(topModelsCache.filter(r =>
      (!q || topModelMatches(r, q)) && (!prov || (r.served || []).some(x => x.provider === prov))),
    topModelsSort, topModelSortValue, r => r.model || '');
    const countEl = $('topModelsCount');
    if (countEl) {
      countEl.textContent = !topModelsSupported ? ''
        : (q || prov)
          ? t('top.modelsCountFiltered', String(rows.length), String(topModelsCache.length))
          : t('top.modelsCount', String(topModelsCache.length));
    }
    const pg = listPage(topModelsView, rows);
    updateListPager('topModels', topModelsView, rows.length, pg);
    topModelsIndex = new Map();
    if (!rows.length) {
      topTableMessage(body, 7, !topModelsSupported ? t('top.modelsUnsupported')
        : (q || prov) ? t('top.modelsNoMatch') : t('top.modelsEmpty'));
      return;
    }
    body.innerHTML = pg.pageItems.map(row => {
      topModelsIndex.set(row.model || '', row);
      return '<tr>' +
        '<td><span class="stats-name font-mono">' + escapeHtml(row.model || '—') + '</span></td>' +
        '<td class="top-ips-ua">' + topSeenCellHtml('data-model-served', row.model || '', row.served || [],
          servedItemHtml, t('top.servedShowAll')) + '</td>' +
        topStatCells(row) +
        '</tr>';
    }).join('');
  }


  function openStats() {
    loadForwardStats();
    loadStatsWindow();
    loadStatsCharts();
  }

  // applyStatsParams takes the range of a drill-down link: hours (a preset, 0 for
  // all time) or a custom from/to, shown in the picker like one typed there.
  function applyStatsParams(params) {
    const r = routeParamRange(params);
    if (!r) return;
    const sel = $('statsRangeSelect');
    if (r.from) {
      statsCustomRange = { from: r.from, to: r.to };
      const from = $('statsCustomFrom');
      const to = $('statsCustomTo');
      if (from) from.value = toLocalInputValue(r.from);
      if (to) to.value = toLocalInputValue(r.to);
      showStatsCustomRange();
      if (sel) sel.value = 'custom';
    } else {
      statsCustomRange = null;
      hideStatsCustomRange();
      statsHistoryHours = r.hours;
      if (sel) sel.value = String(r.hours);
    }
    if (sel) syncCustomSelect(sel);
  }

  // ===== Provider multi-filter (Stats tab) =====

  // renderProviderFilterMenu rebuilds the checkbox list from the full provider
  // universe, preserving the current selection. Built on open, so a provider
  // added since the last open is listed too.
  function renderProviderFilterMenu() {
    const menu = $('statsPfMenu');
    if (!menu) return;
    const items = statsRows().map(p => {
      const id = p.providerId || '';
      const checked = statsSelectedProviders.has(id) ? ' checked' : '';
      const label = p.providerName || p.providerId || t('upstreams.unnamed');
      return '<label class="stats-pf-item">' +
        '<input type="checkbox" data-pf-id="' + escapeAttr(id) + '"' + checked + '>' +
        '<span class="stats-pf-name">' + escapeHtml(label) + '</span>' +
        (p.isPool ? ' <span class="stats-tag stats-tag--pool">' + escapeHtml(t('stats.poolTag')) + '</span>' : '') +
        '</label>';
    }).join('');
    menu.innerHTML =
      '<div class="stats-pf-head">' +
        '<span>' + escapeHtml(t('stats.providerFilterTitle')) + '</span>' +
        '<button type="button" class="stats-pf-clear" id="statsPfClear">' +
          escapeHtml(t('stats.providerFilterClear')) + '</button>' +
      '</div>' +
      '<div class="stats-pf-list">' +
        (items || '<span class="muted-text text-xs">' + escapeHtml(t('stats.noProviders')) + '</span>') +
      '</div>';
  }

  // applyProviderFilter refreshes every filtered surface. Table and comparison
  // re-render from the already-fetched rows; the trend refetches because its
  // provider cut is server-side.
  function applyProviderFilter() {
    updateStatsPfLabel();
    renderStatsSummary();
    renderStatsTable();
    renderStatsCompare();
    loadStatsCharts();
  }

  function updateStatsPfLabel() {
    const el = $('statsPfLabel');
    if (el) {
      el.textContent = statsSelectedProviders.size
        ? t('stats.providerFilterCount', String(statsSelectedProviders.size), String(statsRows().length))
        : t('stats.providerFilterAll');
    }
    const btn = $('statsPfBtn');
    if (btn) btn.classList.toggle('stats-pf-btn--active', statsSelectedProviders.size > 0);
  }

  function closeProviderFilterMenu() {
    const menu = $('statsPfMenu');
    const btn = $('statsPfBtn');
    if (menu) menu.classList.add('hidden');
    if (btn) btn.setAttribute('aria-expanded', 'false');
  }

  // ===== Custom range (Stats tab) =====

  // toLocalInputValue formats a timestamp for a datetime-local input: local
  // wall time, minute precision — exactly what the input round-trips.
  function toLocalInputValue(ms) {
    const d = new Date(ms);
    const pad = n => String(n).padStart(2, '0');
    return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) +
      'T' + pad(d.getHours()) + ':' + pad(d.getMinutes());
  }

  function showStatsCustomRange() {
    const row = $('statsCustomRange');
    if (!row) return;
    // Prefill with the last day so Apply works as-is for the common case.
    const from = $('statsCustomFrom');
    const to = $('statsCustomTo');
    if (from && !from.value) from.value = toLocalInputValue(Date.now() - 24 * 3600000);
    if (to && !to.value) to.value = toLocalInputValue(Date.now());
    row.classList.remove('hidden');
  }

  function hideStatsCustomRange() {
    const row = $('statsCustomRange');
    if (row) row.classList.add('hidden');
    const err = $('statsCustomError');
    if (err) err.textContent = '';
  }

  function applyStatsCustomRange() {
    const fromMs = new Date(($('statsCustomFrom') || {}).value || '').getTime();
    const toRaw = ($('statsCustomTo') || {}).value || '';
    const toMs = toRaw ? new Date(toRaw).getTime() : Date.now();
    const errEl = $('statsCustomError');
    // Mirror the server-side retention clamp, so the picker never asks for
    // data the store no longer keeps.
    const minFrom = Date.now() - 30 * 24 * 3600000;
    if (!isFinite(fromMs) || fromMs <= 0 || fromMs > Date.now() ||
        (toRaw && (!isFinite(toMs) || toMs <= fromMs)) || fromMs < minFrom) {
      if (errEl) errEl.textContent = t('stats.customInvalid');
      return;
    }
    if (errEl) errEl.textContent = '';
    statsCustomRange = { from: fromMs, to: toMs };
    loadStatsWindow();
    loadStatsCharts();
  }

  function bindStatsEvents() {
    // Delegated so the per-group "show all" buttons survive every re-render.
    const cmp = $('statsCompare');
    if (cmp) {
      cmp.addEventListener('click', e => {
        const btn = e.target.closest('[data-cmp-toggle]');
        if (!btn) return;
        const key = btn.dataset.cmpToggle;
        statsBarExpanded[key] = !statsBarExpanded[key];
        renderStatsCompare();
      });
    }

    const table = $('statsTable');
    if (table) {
      table.addEventListener('click', e => {
        const th = e.target.closest('th[data-stats-sort]');
        if (th) {
          const key = th.dataset.statsSort;
          if (key === statsSortKey) {
            statsSortDesc = !statsSortDesc;
          } else {
            statsSortKey = key;
            // Names read best A→Z; every numeric column reads best largest-first.
            statsSortDesc = key !== 'providerName';
          }
          renderStatsTable();
          return;
        }
        const row = e.target.closest('tr[data-stats-provider]');
        if (row) toggleProviderDetail(row.dataset.statsProvider, null, $('statsTableBody'));
      });
      // Keyboard parity for row expansion.
      table.addEventListener('keydown', e => {
        if (e.key !== 'Enter' && e.key !== ' ') return;
        const row = e.target.closest('tr[data-stats-provider]');
        if (!row) return;
        e.preventDefault();
        toggleProviderDetail(row.dataset.statsProvider, null, $('statsTableBody'));
      });
    }

    const range = $('statsRangeSelect');
    if (range) {
      range.addEventListener('change', () => {
        if (range.value === 'custom') {
          // The Apply button commits: choosing the option only reveals the
          // picker, so tabbing through the selector never refetches.
          showStatsCustomRange();
          return;
        }
        statsCustomRange = null;
        hideStatsCustomRange();
        const hours = parseInt(range.value, 10);
        statsHistoryHours = isFinite(hours) && hours >= 0 ? hours : 24;
        loadStatsWindow();
        loadStatsCharts();
      });
    }

    // A browser can restore radio state on reload; start from what is checked.
    const checkedMetric = document.querySelector('input[name="statsTrendMetric"]:checked');
    if (checkedMetric) statsTrendMetric = checkedMetric.value;
    const checkedView = document.querySelector('input[name="cacheView"]:checked');
    if (checkedView) cacheView = checkedView.value;
    qsa('input[name="cacheView"]').forEach(r => r.addEventListener('change', () => {
      cacheView = r.value;
      renderCacheAnalytics();
    }));
    const topWrites = $('cacheTopWrites');
    if (topWrites) topWrites.addEventListener('click', e => {
      const btn = e.target.closest('[data-cache-open]');
      const w = btn && cacheSeriesLast && (cacheSeriesLast.topWrites || [])[parseInt(btn.dataset.cacheOpen, 10)];
      if (!w) return;
      // The event's own millisecond timestamp, with its provider: exactly that request.
      openActivityWindow({ providerIds: [w.providerId], since: w.time, until: w.time, minCacheWrite: 1, label: fwdFmtWhen(w.time) });
    });
    qsa('input[name="statsTrendMetric"]').forEach(r => r.addEventListener('change', () => {
      statsTrendMetric = r.value;
      renderStatsTrend(statsTrendLast.buckets, statsTrendLast.unit, statsTrendLast.minuteSinceMs);
    }));

    // Provider multi-filter: the menu is rebuilt on open (so it lists newly
    // configured providers); checkbox changes and the reset re-filter without
    // rebuilding, keeping scroll and focus where they are.
    const pfBtn = $('statsPfBtn');
    if (pfBtn) {
      pfBtn.addEventListener('click', e => {
        e.stopPropagation();
        const menu = $('statsPfMenu');
        if (!menu) return;
        if (menu.classList.contains('hidden')) {
          renderProviderFilterMenu();
          menu.classList.remove('hidden');
          pfBtn.setAttribute('aria-expanded', 'true');
        } else {
          closeProviderFilterMenu();
        }
      });
    }
    const pfMenu = $('statsPfMenu');
    if (pfMenu) {
      pfMenu.addEventListener('change', e => {
        const box = e.target.closest('input[data-pf-id]');
        if (!box) return;
        if (box.checked) statsSelectedProviders.add(box.dataset.pfId);
        else statsSelectedProviders.delete(box.dataset.pfId);
        applyProviderFilter();
      });
      pfMenu.addEventListener('click', e => {
        if (e.target.closest('#statsPfClear')) {
          statsSelectedProviders.clear();
          renderProviderFilterMenu();
          applyProviderFilter();
          return;
        }
        // Menu clicks must not reach the outside-close document listener.
        e.stopPropagation();
      });
    }
    document.addEventListener('click', e => {
      if (!e.target.closest('#statsProviderFilter')) closeProviderFilterMenu();
    });

    const customApply = $('statsCustomApply');
    if (customApply) customApply.addEventListener('click', applyStatsCustomRange);

    const refresh = $('statsRefreshBtn');
    if (refresh) refresh.addEventListener('click', openStats);
    const exportBtn = $('statsExportBtn');
    if (exportBtn) {
      exportBtn.addEventListener('click', () => {
        setAdminCookie(password);
        // The export honours the visible view: the active range as a time cut
        // (presets resolve "last N hours" at click time), and a single
        // selected provider as its filter — the events endpoint takes one id.
        const p = new URLSearchParams({ format: 'csv' });
        const ids = statsFilteredRows().map(x => x.providerId).filter(Boolean);
        if (ids.length === 1) p.set('provider', ids[0]);
        if (statsCustomRange) {
          p.set('since', String(statsCustomRange.from));
          p.set('until', String(statsCustomRange.to));
        } else if (statsHistoryHours > 0) {
          p.set('since', String(Date.now() - statsHistoryHours * 3600000));
        }
        window.open('/admin/api/forward-events/export?' + p.toString(), '_blank');
      });
    }

    // Callers-by-IP tab: the range refetches (the time cut happens server-side),
    // the IP filter re-renders from the cached leaderboard without refetching.
    // A new range or filter is a new list, so both go back to page 1; a refresh
    // keeps the page (listPage clamps it if the list shrank).
    // The range is shared: the open tab reloads now, the other when it is shown.
    const ipsRange = $('topIpsRangeSelect');
    if (ipsRange) {
      ipsRange.addEventListener('change', () => {
        topHours = parseInt(ipsRange.value, 10) || 0;
        topIpsView.page = 0;
        topKeysView.page = 0;
        topModelsView.page = 0;
        loadTopTab(topTab);
      });
    }
    const topTabs = $('topTabs');
    if (topTabs) {
      topTabs.addEventListener('click', e => {
        const btn = e.target.closest('[data-top-tab]');
        if (btn) showTopTab(btn.dataset.topTab, true);
      });
      topTabs.addEventListener('keydown', e => {
        const keys = { ArrowLeft: -1, ArrowRight: 1, Home: 'first', End: 'last' };
        if (!(e.key in keys)) return;
        e.preventDefault();
        const i = TOP_TABS.indexOf(topTab);
        const step = keys[e.key];
        const next = step === 'first' ? 0 : step === 'last' ? TOP_TABS.length - 1
          : (i + step + TOP_TABS.length) % TOP_TABS.length;
        showTopTab(TOP_TABS[next], true);
        const btn = topTabs.querySelector('[data-top-tab="' + TOP_TABS[next] + '"]');
        if (btn) btn.focus();
      });
    }
    const keysFilter = $('topKeysFilter');
    if (keysFilter) {
      keysFilter.addEventListener('input', () => {
        topKeysQuery = keysFilter.value;
        topKeysView.page = 0;
        renderTopKeys();
      });
    }
    const keysStatus = $('topKeysStatus');
    if (keysStatus) {
      keysStatus.addEventListener('change', () => {
        topKeysStatus = keysStatus.value;
        topKeysView.page = 0;
        renderTopKeys();
      });
    }
    bindTopList({
      tableId: 'topKeysTable', pagerId: 'topKeys', sort: topKeysSort, view: topKeysView, render: renderTopKeys,
      onClick: e => {
        const open = e.target.closest('[data-top-key-open]');
        if (open) { openTopKeyInApiKeys(open.dataset.topKeyOpen); return; }
        const trigger = e.target.closest('[data-key-ips]');
        if (!trigger) return;
        if (topIpAgentsTrigger === trigger) closeTopIpAgents(true);
        else openTopKeyIps(trigger);
      }
    });
    const modelsFilter = $('topModelsFilter');
    if (modelsFilter) {
      modelsFilter.addEventListener('input', () => {
        topModelsQuery = modelsFilter.value;
        topModelsView.page = 0;
        renderTopModels();
      });
    }
    const modelsProvider = $('topModelsProvider');
    if (modelsProvider) {
      modelsProvider.addEventListener('change', () => {
        topModelsProvider = modelsProvider.value;
        topModelsView.page = 0;
        renderTopModels();
      });
    }
    bindTopList({
      tableId: 'topModelsTable', pagerId: 'topModels', sort: topModelsSort, view: topModelsView, render: renderTopModels,
      onClick: e => {
        const trigger = e.target.closest('[data-model-served]');
        if (!trigger) return;
        if (topIpAgentsTrigger === trigger) closeTopIpAgents(true);
        else openTopModelServed(trigger);
      }
    });
    const ipsFilter = $('topIpsFilterIp');
    if (ipsFilter) {
      ipsFilter.addEventListener('input', () => {
        topIpsQuery = ipsFilter.value;
        topIpsView.page = 0;
        renderTopIps();
      });
    }
    const ipsRefresh = $('topIpsRefreshBtn');
    if (ipsRefresh) ipsRefresh.addEventListener('click', () => loadTopTab(topTab));
    const geoCredit = $('topIpsGeoCredit');
    if (geoCredit) {
      geoCredit.addEventListener('click', e => {
        const btn = e.target.closest('[data-geo-update]');
        if (btn && !btn.disabled) startGeoUpdate();
      });
    }

    // Header sort and the agent popover trigger, delegated: the body is rebuilt on
    // every render, the header is static.
    const ipsTable = $('topIpsTable');
    if (ipsTable) {
      ipsTable.addEventListener('click', e => {
        const th = e.target.closest('th[data-ips-sort]');
        if (th) { setTopIpsSort(th.dataset.ipsSort); return; }
        const netBtn = e.target.closest('[data-ip-net]');
        if (netBtn) {
          const net = netBtn.dataset.ipNet;
          if (netBtn.getAttribute('aria-expanded') === 'true') topIpsOpenNets.delete(net);
          else topIpsOpenNets.add(net);
          renderTopIps();
          // The row was rebuilt; keep the keyboard on its toggle.
          const again = qsa('#topIpsBody [data-ip-net]').find(b => b.dataset.ipNet === net);
          if (again) again.focus();
          return;
        }
        const trigger = e.target.closest('[data-ip-agents]');
        if (!trigger) return;
        if (topIpAgentsTrigger === trigger) closeTopIpAgents(true);
        else openTopIpAgents(trigger);
      });
      ipsTable.addEventListener('keydown', e => {
        if (e.key !== 'Enter' && e.key !== ' ') return;
        const th = e.target.closest('th[data-ips-sort]');
        if (!th) return;
        e.preventDefault();
        setTopIpsSort(th.dataset.ipsSort);
      });
    }
    const ipsPageSize = $('topIpsPageSize');
    if (ipsPageSize) {
      ipsPageSize.value = String(topIpsView.pageSize);
      syncCustomSelect(ipsPageSize);
      ipsPageSize.addEventListener('change', () => {
        const n = parseInt(ipsPageSize.value, 10);
        if (!LIST_PAGE_SIZES.includes(n)) return;
        // Keep the first visible row on screen rather than jumping to page 1.
        const first = topIpsView.page * topIpsView.pageSize;
        topIpsView.pageSize = n;
        topIpsView.page = Math.floor(first / n);
        writeListPref('kiro_top_ips_page_size', n);
        renderTopIps();
      });
    }
    const ipsPager = $('topIpsPager');
    if (ipsPager) {
      ipsPager.addEventListener('click', e => {
        const btn = e.target.closest('[data-list-page]');
        if (!btn || btn.disabled) return;
        topIpsView.page += btn.dataset.listPage === 'next' ? 1 : -1;
        renderTopIps();
        // Turning a page from the pager at the bottom lands on the first row.
        const card = ipsPager.closest('.card');
        if (card && card.getBoundingClientRect().top < 0) card.scrollIntoView({ block: 'start' });
      });
    }
    // The popover closes on a click outside it, Escape, Tab out of it, the close
    // button, or a route change; it follows its trigger on scroll and resize.
    document.addEventListener('click', e => {
      if (!topIpAgentsPop || topIpAgentsPop.hidden) return;
      if (e.target.closest('[data-ua-pop-close]')) { closeTopIpAgents(true); return; }
      const gotoIp = e.target.closest('[data-top-goto-ip]');
      if (gotoIp) { closeTopIpAgents(false); showIpInTop(gotoIp.dataset.topGotoIp); return; }
      if (e.target.closest('#topIpsAgentsPop') || e.target.closest('[data-ip-agents]') ||
        e.target.closest('[data-key-ips]') || e.target.closest('[data-model-served]')) return;
      closeTopIpAgents(false);
    });
    document.addEventListener('keydown', e => {
      if (e.key !== 'Escape' || !topIpAgentsPop || topIpAgentsPop.hidden) return;
      e.preventDefault();
      closeTopIpAgents(true);
    });
    document.addEventListener('focusout', e => {
      if (!topIpAgentsPop || topIpAgentsPop.hidden || !topIpAgentsPop.contains(e.target)) return;
      const next = e.relatedTarget;
      if (next && (topIpAgentsPop.contains(next) || next === topIpAgentsTrigger)) return;
      // A null relatedTarget is a click on plain text or the page; the click
      // handler above decides that one.
      if (next) closeTopIpAgents(false);
    });
    window.addEventListener('scroll', placeTopIpAgents, true);
    window.addEventListener('resize', placeTopIpAgents);
    window.addEventListener('hashchange', () => closeTopIpAgents(false));
  }

  // Client models in the event log, from the last events response.
  let fwdLogModels = [];

  // fwdModelFilter reads the model select: a listed model is an exact pick, the
  // "Contains" entry (data-free) a substring match, "" no filter.
  function fwdModelFilter() {
    const sel = $('fwdFilterModel');
    const o = sel && sel.selectedOptions[0];
    if (!o || !o.value) return null;
    return { text: o.value, exact: o.dataset.free !== '1' };
  }

  // populateForwardModelFilter lists the log's models with their event counts
  // and, under a model that is usually rewritten, the model it goes upstream as.
  function populateForwardModelFilter() {
    const sel = $('fwdFilterModel');
    if (!sel) return;
    const cur = fwdModelFilter();
    const opt = (value, label, attrs) => '<option value="' + escapeAttr(value) + '"' + (attrs || '') + '>' + escapeHtml(label) + '</option>';
    const opts = [opt('', t('forward.allModels'))];
    // The active choice stays listed when it is typed text or a model that has
    // left the log, so refreshing the list never drops the filter in use.
    if (cur && !cur.exact) opts.push(opt(cur.text, t('forward.modelContains', cur.text), ' data-free="1"'));
    else if (cur && !fwdLogModels.some(m => m.model === cur.text)) opts.push(opt(cur.text, cur.text));
    fwdLogModels.forEach(m => {
      opts.push(opt(m.model, m.model, ' data-hint="' + escapeAttr(formatNum(m.count)) + '"' +
        (m.target ? ' data-sub="' + escapeAttr('→ ' + m.target) + '"' : '')));
    });
    // Rebuild only when the list changed. The option count is compared too: a
    // free-text pick adds its option straight to the select, behind this cache.
    const html = opts.join('');
    if (sel._modelHtml === html && sel.options.length === opts.length) return;
    sel._modelHtml = html;
    sel.innerHTML = html;
    if (!cur) return;
    const idx = Array.from(sel.options).findIndex(o => o.value === cur.text && (o.dataset.free === '1') === !cur.exact);
    if (idx >= 0) sel.selectedIndex = idx;
  }

  async function loadForwardEvents() {
    const body = $('fwdEventsBody');
    if (!body) return;
    const params = new URLSearchParams();
    params.set('offset', String(fwdEventsOffset));
    params.set('limit', String(fwdEventsLimit));
    const prov = $('fwdFilterProvider') ? $('fwdFilterProvider').value : '';
    const status = $('fwdFilterStatus') ? $('fwdFilterStatus').value : '';
    const model = fwdModelFilter();
    if (prov) params.set('provider', prov);
    if (status) params.set('status', status);
    if (model) {
      params.set('model', model.text);
      if (model.exact) params.set('modelExact', '1');
    }
    // The range is expressed as a lower bound resolved at request time, not a
    // stored timestamp, so paging and live refreshes always mean "the last N
    // hours from now" rather than from whenever the filter was picked.
    const sinceMs = fwdWindow ? fwdWindow.since : fwdFilterSinceMs();
    if (sinceMs) params.set('since', String(sinceMs));
    if (fwdWindow && fwdWindow.until) params.set('until', String(fwdWindow.until));
    const minWrite = fwdFilterMinCacheWrite();
    if (minWrite) params.set('minCacheWrite', String(minWrite));
    else if (fwdFilterCacheEligible()) params.set('cacheEligible', '1');
    // A multi-provider drill-down overrides the (single-valued) provider select.
    if (fwdWindow && fwdWindow.providers && fwdWindow.providers.length) params.set('provider', fwdWindow.providers.join(','));
    try {
      const res = await api('/forward-events?' + params.toString());
      if (!res.ok) throw new Error('http ' + res.status);
      const d = await res.json();
      fwdEventsTotal = d.total || 0;
      fwdLogModels = Array.isArray(d.models) ? d.models : [];
      populateForwardModelFilter();
      renderForwardEvents(Array.isArray(d.items) ? d.items : []);
    } catch (e) {
      body.innerHTML = '<tr class="fwd-empty-row"><td colspan="10" class="muted-text text-xs" style="padding:0.75rem;">' + escapeHtml(t('common.failed')) + '</td></tr>';
    }
  }

  function renderForwardEvents(items) {
    const body = $('fwdEventsBody');
    if (!body) return;
    if (!items.length) {
      body.innerHTML = '<tr class="fwd-empty-row"><td colspan="10" class="muted-text text-xs" style="padding:0.75rem;">' + escapeHtml(t('forward.noEvents')) + '</td></tr>';
    } else {
      // A fresh page invalidates every retained event: uids are never reused, so
      // stale entries would otherwise accumulate for the life of the tab.
      fwdEventStore = {};
      fwdEventKeys = new Set();
      body.innerHTML = items.map(fwdEventRow).join('');
    }
    const countEl = $('fwdEventsCount');
    if (countEl) countEl.textContent = t('forward.eventsCount', formatNum(fwdEventsTotal));
    updateForwardPagination();
  }

  // Events carry no server-side id, so rows get a client-side uid and the event
  // object is retained to render its detail panel (and copy its JSON) on demand.
  let fwdEventSeq = 0;
  let fwdEventStore = {};
  // Rendered events, keyed by natural identity. The SSE stream backfills its most
  // recent 50 events on connect, which overlaps whatever the REST page just
  // rendered; without this every event present at load time appears twice.
  let fwdEventKeys = new Set();

  // A stable identity for an event that has no server-side id. time is a
  // millisecond stamp and the remaining fields distinguish concurrent requests
  // that share one.
  function fwdEventKey(e) {
    return [e.time, e.providerId, e.accountId, e.clientModel, e.status, e.latencyMs].join('|');
  }

  // fwdResultLabel names what the model did with a served request: answered,
  // stopped at a limit, or refused (with the category the provider named).
  function fwdResultLabel(e) {
    if (e.result === 'refused') {
      return e.refusalCategory ? t('forward.resultRefusedCat', e.refusalCategory) : t('forward.resultRefused');
    }
    if (e.result === 'incomplete') return t('forward.resultIncomplete');
    return e.result === 'success' ? t('forward.resultSuccess') : (e.result || '');
  }

  function fwdEventRow(e) {
    const uid = 'ev' + (++fwdEventSeq);
    fwdEventStore[uid] = e;
    fwdEventKeys.add(fwdEventKey(e));
    // Each name stays in one piece (a long one is cut with an ellipsis, the full
    // text is in the tooltip); the cell breaks only at the arrow.
    const modelName = m => '<span class="fwd-model-name" title="' + escapeAttr(m) + '">' + escapeHtml(m) + '</span>';
    const model = e.targetModel && e.targetModel !== e.clientModel
      ? modelName(e.clientModel) + ' <span class="fwd-model-to"><span class="muted-text">&rarr;</span> ' + modelName(e.targetModel) + '</span>'
      : modelName(e.clientModel || '');
    const prov = escapeHtml(e.providerName || fwdProviderNames[e.providerId] || e.providerId || '');
    // The badge carries the HTTP status (the transport); a served request whose
    // model refused it gets its own colour and the refusal category inline, so
    // it reads neither as a success nor as a provider error.
    const refused = e.ok && e.result === 'refused';
    const badge = refused
      ? '<span class="fwd-badge fwd-badge--refused">' + (e.status || 200) + '</span>'
      : e.ok
        ? '<span class="fwd-badge fwd-badge--ok">' + (e.status || 200) + '</span>'
        : '<span class="fwd-badge fwd-badge--err">' + (e.status || 'ERR') + '</span>';
    // Failures are the reason to open a row, so surface a truncated reason inline
    // and keep the full text for the panel.
    let hint = !e.ok && e.errorMsg
      ? ' <span class="fwd-err-hint" title="' + escapeHtml(e.errorMsg) + '">' + escapeHtml(fwdTruncate(e.errorMsg, 48)) + '</span>'
      : '';
    if (refused) hint = ' <span class="fwd-result-hint fwd-result-hint--refused">' + escapeHtml(fwdResultLabel(e)) + '</span>';
    else if (e.ok && e.result === 'incomplete') hint = ' <span class="fwd-result-hint">' + escapeHtml(t('forward.resultIncomplete')) + '</span>';
    return '<tr class="fwd-event-row" data-fwd-event="' + uid + '" tabindex="0" role="button" aria-expanded="false">' +
      '<td class="font-mono text-xs">' + escapeHtml(fwdFmtTime(e.time)) + '</td>' +
      '<td class="font-mono text-xs">' + model + '</td>' +
      '<td class="text-xs">' + fwdEffortCell(e) + '</td>' +
      '<td class="text-xs">' + prov + '</td>' +
      '<td class="text-xs">' + fwdKeyCell(e) + '</td>' +
      '<td>' + badge + hint + '</td>' +
      '<td class="font-mono text-xs">' + fwdInCell(e) + '</td>' +
      '<td class="font-mono text-xs">' + escapeHtml(fwdUsageSourcePrefix(e) + fwdTokenCell(e, 'outputTokens')) + '</td>' +
      '<td class="font-mono text-xs">' + escapeHtml(fwdFmtLatency(e.latencyMs)) + '</td>' +
      '<td class="fwd-chev"><i class="fa-solid fa-chevron-down" aria-hidden="true"></i></td>' +
      '</tr>' +
      '<tr class="fwd-detail-row hidden" data-fwd-detail="' + uid + '"><td colspan="10"></td></tr>';
  }

  // fwdEffortCell shows the effort level a request ran with and, under it, the
  // thinking mode. Both keep their wire spelling, like the session labels in the
  // detail panel, so what the table shows is what an operator greps the logs for.
  // A forwarded row describes the body sent upstream; a Kiro pool row describes
  // the level the gateway applied, which Kiro only receives as a prompt hint (the
  // tooltip says so). Empty when the request named neither, which is also how
  // events recorded before the field existed look.
  function fwdEffortCell(e) {
    const r = e.reasoning;
    if (!r) return '';
    const hint = e.providerId === '__kiro_pool__' ? ' title="' + escapeAttr(t('forward.effortKiroHint')) + '"' : '';
    const effort = r.effort ? '<span class="fwd-chip"' + hint + '>' + escapeHtml(r.effort) + '</span>' : '';
    const mode = fwdThinkingText(r);
    return effort + (mode ? '<span class="fwd-thinking-mode muted-text">' + escapeHtml(mode) + '</span>' : '');
  }

  // fwdThinkingText is the thinking mode, with its token budget when the request
  // set one ("enabled · 4.1k").
  function fwdThinkingText(r) {
    if (!r || !r.thinking) return '';
    return r.budget ? r.thinking + ' · ' + fwdFmtTokens(r.budget) : r.thinking;
  }

  function fwdTruncate(s, n) {
    s = String(s).replace(/\s+/g, ' ').trim();
    return s.length > n ? s.slice(0, n - 1) + '…' : s;
  }

  // toggleForwardEventDetail expands one event row, rendering its panel lazily.
  async function toggleForwardEventDetail(uid) {
    const body = $('fwdEventsBody');
    if (!body) return;
    const row = body.querySelector('tr[data-fwd-event="' + cssEscape(uid) + '"]');
    const detail = body.querySelector('tr[data-fwd-detail="' + cssEscape(uid) + '"]');
    if (!row || !detail) return;
    const open = !detail.classList.contains('hidden');
    if (open) {
      detail.classList.add('hidden');
      row.setAttribute('aria-expanded', 'false');
      row.classList.remove('fwd-event-row--open');
      return;
    }
    const e = fwdEventStore[uid];
    if (!e) return;
    let extra = null;
    if (e.requestId) {
      try {
        const res = await api('/provider-errors?requestId=' + encodeURIComponent(e.requestId));
        if (res.ok) extra = await res.json();
      } catch (err) { /* admin diagnostic is optional */ }
    }
    detail.querySelector('td').innerHTML = fwdEventDetailHtml(e, uid, extra);
    detail.classList.remove('hidden');
    row.setAttribute('aria-expanded', 'true');
    row.classList.add('fwd-event-row--open');
  }

  // fwdDigest shows a keyed digest short, with the full value on hover; digests
  // are only ever compared for equality, so eight characters tell two apart.
  function fwdDigest(d) {
    return '<span class="font-mono" title="' + escapeAttr(d) + '">' + escapeHtml(String(d).slice(0, 8)) + '</span>';
  }

  // fwdProviderPriced reports whether a provider has per-1M-token prices
  // configured: true or false, or null when the provider is not in the loaded
  // list (deleted, or the list has not loaded). The pool is metered in credits.
  function fwdProviderPriced(providerId) {
    const p = (forwardStats.providers || []).find(x => x.providerId === providerId);
    if (!p || p.isPool || !p.configured) return null;
    return (p.priceInPerM || 0) > 0 || (p.priceOutPerM || 0) > 0;
  }

  // fwdCostText turns a recorded cost into display text. A zero cost means two
  // different things — "free/no tokens" and "no price configured" — and the
  // provider's own price setting is what tells them apart, so it is passed in:
  // priced is true, false, or null when unknown.
  //   returns { text, unpriced }
  function fwdCostText(v, isPool, priced) {
    if (isPool) return { text: fwdFmtCost(v, true), unpriced: false };
    if (v > 0) return { text: fwdFmtCost(v, false), unpriced: false };
    if (priced === false) return { text: t('forward.costNotPriced'), unpriced: true };
    if (priced === true) return { text: '$0.00', unpriced: false };
    return { text: '—', unpriced: false };
  }

  // fwdCostHtml renders fwdCostText for a table cell or detail row.
  function fwdCostHtml(v, isPool, priced) {
    const c = fwdCostText(v, isPool, priced);
    return c.unpriced
      ? '<span class="muted-text" title="' + escapeAttr(t('forward.costNotPricedHint')) + '">' + escapeHtml(c.text) + '</span>'
      : escapeHtml(c.text);
  }

  // costTile shows the estimated cost, or says plainly that the provider has no
  // price set. Priced-ness comes from the panel's own provider config; a provider
  // that is no longer configured reports nothing about it, so its zero stays "—".
  function costTile(costUsd, isPool, payload) {
    const configured = isPool || payload.name != null;
    const priced = !configured ? null : (isPool ? null : ((payload.priceInPerM || 0) > 0 || (payload.priceOutPerM || 0) > 0));
    const c = fwdCostText(costUsd, isPool, priced);
    return metricTile(t('stats.tileCost'), c.text, c.unpriced ? t('forward.costNotPricedSub') : '');
  }

  // fwdDetailSection wraps one group of detail rows. collapsed makes it a
  // <details> that starts closed, for material that is for debugging rather
  // than for reading a request at a glance.
  function fwdDetailSection(title, bodyHtml, collapsed) {
    if (!bodyHtml) return '';
    return collapsed
      ? '<details class="fwd-detail-section"><summary class="fwd-detail-title">' + escapeHtml(title) + '</summary>' + bodyHtml + '</details>'
      : '<section class="fwd-detail-section"><h4 class="fwd-detail-title">' + escapeHtml(title) + '</h4>' + bodyHtml + '</section>';
  }

  // fwdTierSplit renders the upstream's 5m/1h split of a cache write, naming only
  // the tiers it reported (they are independent figures; a missing one is unknown,
  // not zero). Empty when neither was reported.
  function fwdTierSplit(w5, w1) {
    const parts = [];
    if (w5 != null) parts.push('5m ' + fwdFmtTokens(w5));
    if (w1 != null) parts.push('1h ' + fwdFmtTokens(w1));
    return parts.join(' · ');
  }

  // fwdCacheLegend names the three parts of the input beside a wide bar, with
  // each part's share, so the split reads without hovering. A write that the
  // upstream split by TTL tier shows both tiers; one that did not says so.
  function fwdCacheLegend(e, c) {
    const u = e.usage || {};
    const base = Math.max(c.total || 0, c.r + c.w);
    const pct = n => base > 0 ? ' (' + (n * 100 / base >= 10 ? Math.round(n * 100 / base) : (n * 100 / base).toFixed(1)) + '%)' : '';
    const item = (cls, label, n, extra) => '<span class="cache-legend-item"><i class="cache-swatch cache-seg--' + cls + '" aria-hidden="true"></i>' +
      escapeHtml(label + ' ' + fwdFmtTokens(n) + pct(n)) + (extra ? ' <span class="muted-text">' + escapeHtml(extra) + '</span>' : '') + '</span>';
    const items = [];
    if (c.read != null) items.push(item('read', t('forward.usageCacheRead'), c.r));
    if (c.create != null) {
      let tier = '';
      if (c.w > 0) tier = fwdTierSplit(u.cacheCreation5mTokens, u.cacheCreation1hTokens) || t('forward.detailCacheTierUnknown');
      items.push(item('write', t('forward.usageCacheWrite'), c.w, tier));
    }
    if (c.rest != null) items.push(item(c.restIsUncached ? 'uncached' : 'other', t(c.restIsUncached ? 'forward.usageUncached' : 'forward.usageOther'), c.rest));
    return '<div class="cache-legend">' + items.join('') + '</div>';
  }

  // fwdEventDetailHtml renders the fields the table has no room for, in four
  // groups: Overview (what happened), Tokens & cache, Timeline, and Diagnostics
  // (identifiers and the cache fingerprint, collapsed). Every row is conditional,
  // so events recorded before a field existed simply have fewer rows.
  // ErrorMsg is the upstream's own reason: it is deliberately withheld from API
  // clients (it can leak upstream host/proxy topology) but this page is behind
  // admin auth.
  function fwdEventDetailHtml(e, uid, extra) {
    const isPool = e.providerId === '__kiro_pool__';
    const group = () => {
      const rows = [];
      return {
        add(label, value) {
          if (value === '' || value == null) return;
          rows.push('<div class="fwd-detail-item"><span class="fwd-detail-label">' + escapeHtml(label) +
            '</span><span class="fwd-detail-value">' + value + '</span></div>');
        },
        html() { return rows.length ? '<div class="fwd-detail-grid">' + rows.join('') + '</div>' : ''; },
        get count() { return rows.length; }
      };
    };
    const overview = group(), tokens = group(), timeline = group(), diagnostics = group();
    const mono = v => '<span class="font-mono">' + escapeHtml(v) + '</span>';

    // ---- Overview ----
    overview.add(t('forward.detailWhen'), escapeHtml(fwdFmtWhen(e.time)));
    overview.add(t('forward.detailStatus'), escapeHtml(String(e.status || '—')));
    if (e.result) overview.add(t('forward.detailResult'), escapeHtml(fwdResultLabel(e)));
    if (e.stopReason) overview.add(t('forward.detailStopReason'), mono(e.stopReason));
    const route = e.targetModel && e.targetModel !== e.clientModel
      ? escapeHtml(e.clientModel || '—') + ' <span class="muted-text">&rarr;</span> ' + escapeHtml(e.targetModel)
      : escapeHtml(e.clientModel || '—');
    overview.add(t('forward.detailModelRoute'), route);
    // Reasoning settings, and the compat rules that changed them for the target:
    // the thinking mode shown is the one the target received, so a rule that
    // rewrote it is listed beside it.
    const rs = e.reasoning;
    if (rs && rs.effort) {
      overview.add(t('forward.detailEffort'), mono(rs.effort) +
        (isPool ? ' <span class="muted-text">' + escapeHtml(t('forward.effortKiroHint')) + '</span>' : ''));
    }
    if (rs && rs.thinking) overview.add(t('forward.detailThinking'), mono(fwdThinkingText(rs)));
    if (Array.isArray(e.compat) && e.compat.length) {
      overview.add(t('forward.detailCompat'), e.compat.map(c => '<span class="fwd-chip">' + escapeHtml(c) + '</span>').join(' ') +
        ' <span class="muted-text">' + escapeHtml(t('forward.detailCompatHint')) + '</span>');
    }
    overview.add(t('forward.detailProvider'), escapeHtml(e.providerName || fwdProviderNames[e.providerId] || e.providerId || '—'));
    if (e.connectionName) overview.add(t('forward.detailConnection'), escapeHtml(e.connectionName));
    if (e.accountLabel || e.accountId) overview.add(t('forward.detailAccount'), escapeHtml(e.accountLabel || e.accountId));
    if (e.apiKeyName || e.apiKeyId) overview.add(t('forward.detailApiKey'), escapeHtml(e.apiKeyName || e.apiKeyId));
    // Who called: the source IP and the User-Agent. The server omits an empty
    // agent, and events recorded before agents were tracked have none either, so
    // the row appears only when there is an agent to show.
    if (e.clientIp) overview.add(t('forward.detailClientIp'), mono(e.clientIp));
    if (e.userAgent) overview.add(t('stats.colUserAgent'), mono(e.userAgent));
    overview.add(t('forward.detailEndpoint'), escapeHtml(e.endpoint || '—'));
    overview.add(t('forward.detailCost'), fwdCostHtml(e.costUsd, isPool, isPool ? null : fwdProviderPriced(e.providerId)));

    // ---- Tokens & cache ----
    // The nested usage object, when present, is the upstream's own reported
    // detail; its absence means "not reported", rendered as "—" rather than a
    // misleading 0.
    const u = e.usage;
    const c = fwdCacheParts(e);
    const reasoningN = u && u.reasoningOutputTokens != null ? u.reasoningOutputTokens : null;
    const hasTotals = u || e.inputTokens || e.outputTokens;
    let tokenVisual = '';
    if (hasTotals) {
      // Both cells go through the tri-state renderer: with a usage object the
      // canonical pointers decide "reported" vs "unknown", so a missing output
      // total reads "—" rather than a misleading 0.
      tokens.add(t('forward.detailTokensIn'), escapeHtml(fwdTokenCell(e, 'inputTokens')));
      tokens.add(t('forward.detailTokensOut'), escapeHtml(fwdTokenCell(e, 'outputTokens')));
      if (reasoningN != null) tokens.add(t('forward.detailReasoning'), escapeHtml(fwdFmtTokens(reasoningN)));
      if (c.read != null && c.total > 0) tokens.add(t('forward.detailCacheHit'), c.hit + '%');
      // Active input = tokens actually processed this turn = total minus the
      // cache-read hits (cache writes stay inside it). Shown only when a cache
      // breakdown was reported; without one it would just equal the total.
      if ((c.read != null || c.create != null) && c.active != null) {
        tokens.add(t('forward.usageActiveInput'), escapeHtml(fwdFmtTokens(c.active)) +
          ' <span class="muted-text">' + escapeHtml(t('forward.usageActiveHint')) + '</span>');
      }
      if (u && u.source) tokens.add(t('forward.detailUsageSource'), escapeHtml(u.source === 'estimated' ? t('forward.sourceEstimated') : t('forward.sourceUpstream')));
      if (u && u.protocol) tokens.add(t('forward.detailProtocol'), escapeHtml(fwdProtoLabel(u.protocol)));
      if (c.read != null || c.create != null) {
        tokenVisual = '<div class="cache-split">' + fwdCacheBar(c).replace('class="cache-bar"', 'class="cache-bar cache-bar--wide"') + fwdCacheLegend(e, c) + '</div>';
      }
    } else {
      tokens.add(t('forward.detailTokensIn'), '—');
      tokens.add(t('forward.detailTokensOut'), '—');
    }

    // ---- Timeline ----
    timeline.add(t('forward.detailTtfb'), e.ttfbMs ? escapeHtml(fwdFmtLatency(e.ttfbMs)) : '—');
    // After the first byte is derived, and only meaningful for a stream: it is
    // the time spent generating, which TTFB alone hides.
    if (e.stream && e.ttfbMs > 0 && e.latencyMs >= e.ttfbMs) {
      timeline.add(t('forward.detailAfterFirstByte'), escapeHtml(fwdFmtLatency(e.latencyMs - e.ttfbMs)));
    }
    timeline.add(t('forward.detailLatency'), escapeHtml(fwdFmtLatency(e.latencyMs)));
    timeline.add(t('forward.detailStream'), e.stream ? t('forward.detailYes') : t('forward.detailNo'));
    if (e.canceled) timeline.add(t('forward.detailCanceled'), t('forward.detailYes'));

    // ---- Diagnostics ----
    if (e.requestId) diagnostics.add(t('forward.detailRequestId'), mono(e.requestId));
    if (e.routeId) diagnostics.add(t('forward.detailRoute'), mono(e.routeId));
    if (e.upstreamModel) diagnostics.add(t('forward.detailUpstreamModel'), escapeHtml(e.upstreamModel));
    // Session identity of the attempt: which carrier it came from, whether it
    // groups a conversation or only this request, and whether the provider's
    // configured header actually carried it. The id itself is never recorded, so
    // there is nothing here to leak. Absent on events from before this shipped,
    // which is why each row is conditional.
    // Source and scope stay in their wire spelling on purpose: they are the exact
    // tokens the logs and metrics carry, so an operator can grep for what the UI
    // showed. Only the yes/no reading below is localized.
    if (e.sessionSource) diagnostics.add(t('forward.detailSessionSource'), mono(e.sessionSource));
    if (e.sessionScope) diagnostics.add(t('forward.detailSessionScope'), mono(e.sessionScope));
    if (e.sessionSource && e.sessionSource !== 'none') {
      diagnostics.add(t('forward.detailSessionMapped'), e.sessionMapped ? t('forward.detailYes') : t('forward.detailNo'));
    }
    // Cache fingerprint: keyed digests of what the request asked the upstream to
    // cache. Present only on Messages-shaped requests with tracing on.
    const ct = e.cache;
    if (ct) {
      if (ct.conv) diagnostics.add(t('forward.detailCacheConv'), fwdDigest(ct.conv));
      if (ct.tools) diagnostics.add(t('forward.detailCacheTools'), fwdDigest(ct.tools));
      if (ct.system) diagnostics.add(t('forward.detailCacheSystem'), fwdDigest(ct.system));
      if (ct.settings) diagnostics.add(t('forward.detailCacheSettings'), fwdDigest(ct.settings));
      if (ct.msgs) diagnostics.add(t('forward.detailCacheMsgs'), escapeHtml(String(ct.msgs)));
      if (Array.isArray(ct.marks) && ct.marks.length) {
        diagnostics.add(t('forward.detailCacheMarks'), ct.marks.map(m => '<span class="fwd-chip">' + escapeHtml(m) + '</span>').join(' '));
      }
      if (Array.isArray(ct.prefix) && ct.prefix.length) {
        diagnostics.add(t('forward.detailCachePrefix'), '<span title="' + escapeAttr(ct.prefix.join('\n')) + '">' +
          escapeHtml(t('forward.detailCachePrefixCount', String(ct.prefix.length))) + '</span>');
      }
      if (ct.policy) diagnostics.add(t('forward.detailCachePolicy'), mono(ct.policy));
    }

    let err = '';
    const attempts = extra && Array.isArray(extra.attempts) ? extra.attempts : [];
    const diag = attempts.length ? attempts[attempts.length - 1] : null;
    // With a key pool one request can be rejected several times over — once per key,
    // then once per backup provider. Showing only the last rejection would name the
    // wrong credential, so every attempt is listed whenever there is more than one.
    let ladder = '';
    if (attempts.length > 1) {
      ladder = '<div class="fwd-detail-error"><div class="fwd-detail-label">' +
        escapeHtml(t('forward.detailAttempts', String(attempts.length))) + '</div><ol class="fwd-attempt-list">' +
        attempts.map(a => {
          const who = [a.providerName || a.providerId || '—', a.connectionName || ''].filter(Boolean).join(' / ');
          const what = [a.upstreamStatus ? String(a.upstreamStatus) : '', a.upstreamCode || a.category || ''].filter(Boolean).join(' ');
          const why = a.upstreamMessage || a.detail || '';
          return '<li><span class="font-mono">' + escapeHtml(who) + '</span>' +
            (what ? ' <span class="fwd-attempt-status">' + escapeHtml(what) + '</span>' : '') +
            (why ? '<div class="fwd-attempt-why">' + escapeHtml(why) + '</div>' : '') + '</li>';
        }).join('') + '</ol></div>';
    }
    if (diag) {
      // What the upstream answered belongs with what happened; the identifiers
      // it returned belong with the diagnostics.
      if (diag.connectionName && !e.connectionName) overview.add(t('forward.detailConnection'), escapeHtml(diag.connectionName));
      if (diag.upstreamStatus) overview.add(t('forward.detailUpstreamStatus'), escapeHtml(String(diag.upstreamStatus)));
      if (diag.upstreamCode) overview.add(t('forward.detailUpstreamCode'), escapeHtml(diag.upstreamCode));
      if (diag.retryAfter) overview.add(t('forward.detailRetryAfter'), escapeHtml(diag.retryAfter));
      if (diag.upstreamRequestId) diagnostics.add(t('forward.detailUpstreamRequestId'), mono(diag.upstreamRequestId));
      if (diag.publicCode) diagnostics.add(t('forward.detailPublicCode'), escapeHtml(diag.publicCode));
      const raw = diag.detail || diag.upstreamMessage || '';
      err = '<div class="fwd-detail-error"><div class="fwd-detail-label">' +
        escapeHtml(t('forward.detailError')) +
        (diag.detailTruncated ? ' <span class="muted-text">(' + escapeHtml(t('forward.detailTruncated')) + ')</span>' : '') +
        '</div><pre class="fwd-detail-errtext">' + escapeHtml(raw || e.errorMsg || '') + '</pre></div>';
    } else if (e.errorMsg) {
      err = '<div class="fwd-detail-error"><div class="fwd-detail-label">' +
        escapeHtml(t('forward.detailError')) + '</div><pre class="fwd-detail-errtext">' +
        escapeHtml(e.errorMsg) + '</pre></div>';
    } else if (!e.ok) {
      err = '<div class="fwd-detail-error"><div class="fwd-detail-label">' +
        escapeHtml(t('forward.detailError')) + '</div><p class="muted-text text-xs">' +
        escapeHtml(t('forward.detailNoError')) + '</p></div>';
    }

    return '<div class="fwd-detail-panel">' + err + ladder +
      fwdDetailSection(t('forward.sectionOverview'), overview.html()) +
      fwdDetailSection(t('forward.sectionTokens'), tokenVisual + tokens.html()) +
      fwdDetailSection(t('forward.sectionTimeline'), timeline.html()) +
      fwdDetailSection(t('forward.sectionDiagnostics'), diagnostics.html(), true) +
      '<div class="fwd-detail-actions"><button type="button" class="btn btn-outline btn-sm" ' +
      'data-fwd-copy="' + escapeHtml(uid) + '"><i class="fa-solid fa-copy" aria-hidden="true"></i>' +
      '<span class="btn-text">' + escapeHtml(t('forward.detailCopy')) + '</span></button></div></div>';
  }

  function updateForwardPagination() {
    const info = $('fwdPageInfo');
    const from = fwdEventsTotal === 0 ? 0 : fwdEventsOffset + 1;
    const to = Math.min(fwdEventsOffset + fwdEventsLimit, fwdEventsTotal);
    if (info) info.textContent = t('forward.pageInfo', formatInt(from), formatInt(to), formatInt(fwdEventsTotal));
    const prev = $('fwdPrevBtn');
    const next = $('fwdNextBtn');
    if (prev) prev.disabled = fwdEventsOffset <= 0;
    if (next) next.disabled = fwdEventsOffset + fwdEventsLimit >= fwdEventsTotal;
  }

  function openForwardStream() {
    if (fwdSource) return;
    // EventSource authenticates via the admin_password cookie (no headers).
    const src = new EventSource('/admin/api/forward-events/stream');
    fwdSource = src;
    const dot = $('forwardLiveDot');
    src.onopen = () => { if (dot) dot.textContent = '● ' + t('forward.live'); };
    src.onmessage = ev => {
      let e;
      try { e = JSON.parse(ev.data); } catch (err) { return; }
      // Only reflect live events on the first, unfiltered page to avoid
      // fighting active filters/pagination.
      if (fwdEventsOffset === 0 && !fwdFilterActive()) {
        const bodyEl = $('fwdEventsBody');
        // The stream replays its recent history on connect, so an event the REST
        // page already rendered must not be prepended a second time.
        if (bodyEl && !fwdEventKeys.has(fwdEventKey(e))) {
          const empty = bodyEl.querySelector('tr.fwd-empty-row');
          if (empty) bodyEl.innerHTML = '';
          bodyEl.insertAdjacentHTML('afterbegin', fwdEventRow(e));
          // Each event is a pair of rows (summary + its detail row), so trim by
          // event rather than by <tr> or a detail row would outlive its parent.
          const evRows = bodyEl.querySelectorAll('tr[data-fwd-event]');
          for (let i = evRows.length - 1; i >= fwdEventsLimit; i--) {
            const uid = evRows[i].dataset.fwdEvent;
            const det = bodyEl.querySelector('tr[data-fwd-detail="' + cssEscape(uid) + '"]');
            if (det) det.remove();
            evRows[i].remove();
            // Release the identity too, or a trimmed event could never re-render.
            if (fwdEventStore[uid]) fwdEventKeys.delete(fwdEventKey(fwdEventStore[uid]));
            delete fwdEventStore[uid];
          }
        }
      }
      // Refresh aggregate cards/chart lazily. Coalesced: a busy proxy can emit
      // hundreds of events per second, and one refetch each would flood the
      // admin API (and now the open detail panels too).
      scheduleForwardStatsRefresh();
    };
    src.onerror = () => { if (dot) dot.textContent = ''; };
  }

  let fwdStatsRefreshTimer = null;
  function scheduleForwardStatsRefresh() {
    if (fwdStatsRefreshTimer) return;
    fwdStatsRefreshTimer = setTimeout(() => {
      fwdStatsRefreshTimer = null;
      loadForwardStats();
      // The statistics view reads a separate range-scoped payload, so it needs
      // its own refresh; skipped when it is not the open view to avoid a request
      // nobody is looking at. Reachable now that the stream stays open on that
      // view: it used to be dead code, because the stream only lived while the
      // forwarding tab was showing and that hid the stats tab by definition.
      if (isActiveRoute('forwarding/analytics')) loadStatsWindow();
    }, 2000);
  }

  // Selected range as an absolute lower bound in epoch ms, or 0 for "all time".
  // Recomputed on every call so a page kept open does not drift.
  function fwdFilterSinceMs() {
    const sel = $('fwdFilterRange');
    const hours = sel ? parseFloat(sel.value) : NaN;
    if (!isFinite(hours) || hours <= 0) return 0;
    return Date.now() - Math.round(hours * 3600 * 1000);
  }

  // fwdWindow is an exact time window set by a drill-down from a chart or a
  // table (not by the range select): {since, until, label}. While set it replaces
  // the range select, and shows as a removable chip so the view is never
  // silently narrowed.
  let fwdWindow = null;

  // fwdFilterMinCacheWrite is the Activity "cache write at least" filter in tokens.
  function fwdFilterMinCacheWrite() {
    const sel = $('fwdFilterCache');
    const n = sel ? parseInt(sel.value, 10) : 0;
    return n > 0 ? n : 0;
  }

  // fwdFilterCacheEligible: only the requests the cache analytics counts.
  function fwdFilterCacheEligible() {
    const sel = $('fwdFilterCache');
    return !!sel && sel.value === 'elig';
  }

  function fwdFilterActive() {
    const prov = $('fwdFilterProvider') ? $('fwdFilterProvider').value : '';
    const status = $('fwdFilterStatus') ? $('fwdFilterStatus').value : '';
    const model = fwdModelFilter();
    // A range counts as an active filter: live events must not be prepended
    // when the view is scoped, or a row outside the window would slip in. The
    // same goes for a drill-down window and the cache-write filter.
    return !!(prov || status || model || fwdFilterSinceMs() || fwdWindow || fwdFilterMinCacheWrite() || fwdFilterCacheEligible());
  }

  function renderFwdWindowChip() {
    const el = $('fwdFilterWindow');
    // The window replaces the range select, so the select is switched off while
    // it is set rather than left showing a range that does not apply.
    const range = $('fwdFilterRange');
    if (range) {
      range.disabled = !!fwdWindow;
      if (typeof syncCustomSelect === 'function') syncCustomSelect(range);
    }
    if (!el) return;
    el.innerHTML = fwdWindow
      ? scopeTag('range', t('forward.windowChip', fwdWindow.label) +
          (fwdWindow.providers && fwdWindow.providers.length ? ' · ' + t('forward.windowProviders', String(fwdWindow.providers.length)) : ''),
          t('forward.windowChipHint')) +
        '<button type="button" class="btn btn-outline btn-sm" data-fwd-window-clear aria-label="' +
        escapeAttr(t('forward.windowClear')) + '"><i class="fa-solid fa-xmark" aria-hidden="true"></i></button>'
      : '';
  }

  // openActivityWindow opens Activity narrowed to the requests behind a chart bar
  // or a table row: an exact time window, optionally one provider and a minimum
  // cache write. Everything else is reset so the result is exactly that slice.
  function openActivityWindow(o) {
    const setSel = (id, value) => {
      const sel = $(id);
      if (!sel) return;
      sel.value = value;
      if (typeof syncCustomSelect === 'function') syncCustomSelect(sel);
    };
    // The provider select takes one id. A selection of several is carried by the
    // window itself (and named on its chip) so the list is not widened to all.
    const providers = (o.providerIds || []).filter(Boolean);
    setSel('fwdFilterProvider', providers.length === 1 ? providers[0] : '');
    setSel('fwdFilterStatus', '');
    setSel('fwdFilterRange', '');
    // The select offers fixed sizes; a drill-down picks the largest one that does
    // not hide any request it came from. Without a write minimum it asks for the
    // requests the cache chart counted.
    const minWrite = o.minCacheWrite || 0;
    const opts = [100000, 10000, 1000, 1].filter(v => v <= minWrite);
    setSel('fwdFilterCache', opts.length ? String(opts[0]) : (o.cacheEligible ? 'elig' : ''));
    setSel('fwdFilterModel', '');
    fwdWindow = { since: o.since, until: o.until, label: o.label, providers: providers.length > 1 ? providers : [] };
    renderFwdWindowChip();
    // Navigating runs the activity view's enter hook, which resets the offset and
    // fetches with the filters just set.
    navigate('forwarding/activity');
  }

  function closeForwardStream() {
    if (fwdSource) { fwdSource.close(); fwdSource = null; }
    if (fwdStatsRefreshTimer) { clearTimeout(fwdStatsRefreshTimer); fwdStatsRefreshTimer = null; }
    const dot = $('forwardLiveDot');
    if (dot) dot.textContent = '';
  }

  // The stream itself is reconciled by the router from the route's stream
  // declaration; this only has to fetch what the view shows.
  function enterForwardActivity() {
    fwdEventsOffset = 0;
    loadForwardStats();
    loadForwardEvents();
  }

  // applyActivityParams narrows the log to a drill-down: status (success or
  // error), and a range as hours (a preset, 0 for all time) or an exact from/to
  // window. Like openActivityWindow, the other filters are reset so the list is
  // exactly that slice. A link without any of these leaves the filters alone.
  function applyActivityParams(params) {
    if (!params || !['status', 'hours', 'from', 'to'].some(k => params.has(k))) return;
    const setSel = (id, value) => {
      const sel = $(id);
      if (!sel) return;
      sel.value = value;
      syncCustomSelect(sel);
    };
    const status = params.get('status');
    setSel('fwdFilterProvider', '');
    setSel('fwdFilterModel', '');
    setSel('fwdFilterCache', '');
    setSel('fwdFilterStatus', status === 'success' || status === 'error' ? status : '');
    fwdWindow = null;
    const r = routeParamRange(params);
    if (r && r.from) {
      setSel('fwdFilterRange', '');
      fwdWindow = { since: r.from, until: r.to, label: fmtRangeLabel(r.from, r.to), providers: [] };
    } else {
      setSel('fwdFilterRange', r && r.hours ? String(r.hours) : '');
    }
    renderFwdWindowChip();
  }

  function bindForwardEvents() {
    // Row expansion: delegated, so it survives the table being re-rendered on
    // every page load and on each live SSE event.
    const eventsBody = $('fwdEventsBody');
    if (eventsBody) {
      eventsBody.addEventListener('click', e => {
        const copyBtn = e.target.closest('[data-fwd-copy]');
        if (copyBtn) {
          const ev = fwdEventStore[copyBtn.dataset.fwdCopy];
          if (ev) copyText(JSON.stringify(ev, null, 2)).then(() => toast(t('common.copied'), 'success'));
          return;
        }
        const row = e.target.closest('tr[data-fwd-event]');
        if (row) toggleForwardEventDetail(row.dataset.fwdEvent);
      });
      eventsBody.addEventListener('keydown', e => {
        if (e.key !== 'Enter' && e.key !== ' ') return;
        const row = e.target.closest('tr[data-fwd-event]');
        if (!row) return;
        e.preventDefault();
        toggleForwardEventDetail(row.dataset.fwdEvent);
      });
    }

    const prov = $('fwdFilterProvider');
    if (prov) prov.addEventListener('change', () => { fwdEventsOffset = 0; loadForwardEvents(); });
    const status = $('fwdFilterStatus');
    if (status) status.addEventListener('change', () => { fwdEventsOffset = 0; loadForwardEvents(); });
    const range = $('fwdFilterRange');
    if (range) range.addEventListener('change', () => {
      // Picking a range is choosing a different window than a drill-down's.
      fwdWindow = null;
      renderFwdWindowChip();
      fwdEventsOffset = 0;
      loadForwardEvents();
    });
    const cacheSel = $('fwdFilterCache');
    if (cacheSel) cacheSel.addEventListener('change', () => { fwdEventsOffset = 0; loadForwardEvents(); });
    const winChip = $('fwdFilterWindow');
    if (winChip) winChip.addEventListener('click', e => {
      if (!e.target.closest('[data-fwd-window-clear]')) return;
      fwdWindow = null;
      renderFwdWindowChip();
      fwdEventsOffset = 0;
      loadForwardEvents();
    });
    const model = $('fwdFilterModel');
    if (model) model.addEventListener('change', () => { fwdEventsOffset = 0; loadForwardEvents(); });
    const moreBtn = $('forwardMoreBtn');
    const moreMenu = $('forwardMoreMenu');
    if (moreBtn && moreMenu) {
      moreBtn.addEventListener('click', e => {
        // Stopped so the outside-click handler below does not close it again;
        // that also skips the one that closes open selects, so do it here.
        e.stopPropagation();
        closeAllCustomSelects();
        setForwardMoreMenu(moreMenu.hidden);
      });
      moreMenu.addEventListener('focusout', e => {
        if (!moreMenu.contains(e.relatedTarget) && e.relatedTarget !== moreBtn) setForwardMoreMenu(false);
      });
      moreMenu.addEventListener('keydown', e => {
        if (e.key !== 'Escape') return;
        e.preventDefault();
        setForwardMoreMenu(false);
        moreBtn.focus({ preventScroll: true });
      });
      document.addEventListener('click', e => {
        if (!moreMenu.hidden && !moreMenu.contains(e.target)) setForwardMoreMenu(false);
      });
    }
    const chartToggle = $('fwdChartToggle');
    if (chartToggle) {
      let open = false;
      try { open = localStorage.getItem(FWD_CHART_OPEN_KEY) === '1'; } catch (e) { /* storage blocked: start closed */ }
      setForwardChartOpen(open);
      chartToggle.addEventListener('click', () => setForwardChartOpen($('fwdChartPanel').hidden));
    }
    const prev = $('fwdPrevBtn');
    if (prev) prev.addEventListener('click', () => {
      if (fwdEventsOffset <= 0) return;
      fwdEventsOffset = Math.max(0, fwdEventsOffset - fwdEventsLimit);
      loadForwardEvents();
    });
    const next = $('fwdNextBtn');
    if (next) next.addEventListener('click', () => {
      if (fwdEventsOffset + fwdEventsLimit >= fwdEventsTotal) return;
      fwdEventsOffset += fwdEventsLimit;
      loadForwardEvents();
    });
    const reset = $('forwardResetBtn');
    if (reset) reset.addEventListener('click', async () => {
      // Focus goes back to the menu button first, so it lands there again when
      // the confirmation closes instead of on the page body.
      setForwardMoreMenu(false);
      if ($('forwardMoreBtn')) $('forwardMoreBtn').focus({ preventScroll: true });
      const ok = await confirmAction(t('forward.confirmReset'));
      if (!ok) return;
      try {
        const res = await api('/forward-stats/reset', { method: 'POST' });
        if (!res.ok) throw new Error('http ' + res.status);
        fwdEventsOffset = 0;
        toast(t('forward.resetDone'), 'success');
        loadForwardStats();
        loadForwardEvents();
      } catch (e) { toast(t('common.failed'), 'error'); }
    });
  }

  // Prompt filter rules
  async function loadPromptFilter() {
    const res = await api('/prompt-filter');
    const d = await res.json();
    $('filterClaudeCode').checked = !!d.filterClaudeCode;
    $('filterEnvNoise').checked = !!d.filterEnvNoise;
    $('filterStripBoundaries').checked = !!d.filterStripBoundaries;
    promptRules = d.rules || [];
    renderPromptRules();
  }
  async function savePromptFilter() {
    const res = await api('/prompt-filter', {
      method: 'POST', body: JSON.stringify({
        filterClaudeCode: $('filterClaudeCode').checked,
        filterEnvNoise: $('filterEnvNoise').checked,
        filterStripBoundaries: $('filterStripBoundaries').checked,
        rules: promptRules
      })
    });
    const d = await res.json();
    if (d.success) toast(t('settings.promptFilterSaved'), 'success');
    else toast(t('common.saveFailed') + ': ' + (d.error || ''), 'error');
  }
  // ---- Token Optimization ------------------------------------------------
  // Saved settings and runtime state are shown separately on purpose: saving
  // "Headroom, on" does not make Headroom reachable, and the panel must never
  // present one as the other. Everything dynamic goes through escapeHtml.
  let tokenOptState = null; // last GET /token-optimization payload
  const tokenOptRadios = (name) => qsa('input[name="' + name + '"]');
  const tokenOptValue = (name) => {
    const el = document.querySelector('input[name="' + name + '"]:checked');
    return el ? el.value : '';
  };
  function tokenOptSelect(name, value) {
    tokenOptRadios(name).forEach(el => { el.checked = el.value === value; });
  }
  // tokenOptBytes writes a byte size in binary units, moving up a unit as soon as
  // the one-decimal figure would read 1024 (1.0 MB, never 1024.0 KB).
  const BYTE_UNITS = ['KB', 'MB', 'GB', 'TB'];
  function tokenOptBytes(n) {
    n = Number(n) || 0;
    if (n < 1024) return n + ' B';
    let v = n;
    let i = -1;
    while (v >= 1023.95 && i < BYTE_UNITS.length - 1) { v /= 1024; i++; }
    return v.toFixed(1) + ' ' + BYTE_UNITS[i];
  }
  function tokenOptBadge(id, cls, text) {
    const el = $(id);
    if (!el) return;
    el.className = 'badge ' + cls;
    el.textContent = text;
  }
  function tokenOptBadgeHtml(cls, text) {
    return '<span class="badge ' + cls + '">' + escapeHtml(text) + '</span>';
  }
  function setTokenOptError(msg) {
    const el = $('tokenOptError');
    el.textContent = msg || '';
    el.classList.toggle('hidden', !msg);
  }

  async function loadTokenOpt(probe) {
    const res = await api('/token-optimization' + (probe ? '?probe=1' : ''));
    if (!res.ok) return;
    tokenOptState = await res.json();
    renderTokenOptForm(tokenOptState.settings);
    renderTokenOpt();
  }
  // Status only: leaves whatever the operator has typed into the form alone.
  async function refreshTokenOptRuntime() {
    const res = await api('/token-optimization?probe=1');
    if (!res.ok) return;
    tokenOptState = await res.json();
    renderTokenOpt();
  }

  function renderTokenOptForm(s) {
    tokenOptSelect('tokenOptMode', s.mode);
    tokenOptSelect('tokenOptInput', s.inputCompression);
    tokenOptSelect('tokenOptCaveman', s.caveman);
    tokenOptSelect('tokenOptPonytail', s.ponytail);
    tokenOptSelect('tokenOptHeadroomMode', s.headroom.mode);
    $('tokenOptHeadroomUrl').value = s.headroom.baseUrl || '';
    // The token is never returned; an empty field means "keep the stored one".
    $('tokenOptHeadroomKey').value = '';
    $('tokenOptHeadroomClearKey').checked = false;
    $('tokenOptHeadroomClearKey').closest('label').classList.toggle('hidden', !s.headroom.apiKeySet);
    $('tokenOptHeadroomTimeout').value = String(s.headroom.timeoutMs);
    $('tokenOptHeadroomMinBytes').value = String(s.headroom.minBytes);
    $('tokenOptRtkUrl').value = s.rtk.proxyUrl || '';
    $('tokenOptHeadroomResult').textContent = '';
    $('tokenOptRtkResult').textContent = '';
    setTokenOptError('');
    updateTokenOptPanels();
  }

  // Which panels and hints show depends on the CURRENT selection, saved or not.
  function updateTokenOptPanels() {
    const input = tokenOptValue('tokenOptInput');
    $('tokenOptHeadroomPanel').classList.toggle('hidden', input !== 'headroom');
    $('tokenOptRtkPanel').classList.toggle('hidden', input !== 'rtk');
    $('tokenOptModeHint').textContent = t('tokenOpt.modeHint.' + (tokenOptValue('tokenOptMode') || 'off'));
    $('tokenOptHeadroomModeHint').textContent = t('tokenOpt.headroom.modeHint.' + (tokenOptValue('tokenOptHeadroomMode') || 'cache'));
  }

  function tokenOptCheckLine(rep) {
    if (!rep) return escapeHtml(t('tokenOpt.rt.never'));
    const parts = [new Date(rep.checkedAt).toLocaleTimeString()];
    if (rep.reachable) parts.push(rep.latencyMs + ' ms');
    return escapeHtml(parts.join(' · '));
  }

  function renderTokenOpt() {
    if (!tokenOptState) return;
    const rt = tokenOptState.runtime;
    const saved = tokenOptState.settings;
    updateTokenOptPanels();
    const keyEl = $('tokenOptHeadroomKey');
    keyEl.placeholder = saved.headroom.apiKeyMasked || t('tokenOpt.apiKeyPlaceholder');

    // --- Headroom ---
    const hs = rt.headroom;
    const hClass = { disabled: 'badge-muted', unconfigured: 'badge-warning', unverified: 'badge-warning', connected: 'badge-success', disconnected: 'badge-error' }[hs.state] || 'badge-muted';
    tokenOptBadge('tokenOptHeadroomBadge', hClass, t('tokenOpt.state.' + hs.state));
    const activeBadge = hs.active ? tokenOptBadgeHtml('badge-success', t('tokenOpt.state.active'))
      : hs.observing ? tokenOptBadgeHtml('badge-info', t('tokenOpt.state.observing'))
      : tokenOptBadgeHtml('badge-muted', t('tokenOpt.state.inactive'));
    let hRows = '<dt>' + escapeHtml(t('tokenOpt.rt.compression')) + '</dt><dd>' + activeBadge + '</dd>';
    hRows += '<dt>' + escapeHtml(t('tokenOpt.rt.circuit')) + '</dt><dd>' + escapeHtml(t('tokenOpt.rt.circuit.' + hs.circuit)) + '</dd>';
    const lc = hs.lastCheck;
    hRows += '<dt>' + escapeHtml(t('tokenOpt.rt.lastCheck')) + '</dt><dd>' + tokenOptCheckLine(lc) +
      (lc && lc.compressOk ? ' ' + tokenOptBadgeHtml('badge-success', t('tokenOpt.rt.compressOk')) : '') +
      (lc && lc.error ? ' <span class="tokenopt-result is-bad">' + escapeHtml(lc.error) + '</span>' : '') + '</dd>';
    if (lc && lc.version) {
      const tested = lc.compat === 'tested';
      hRows += '<dt>' + escapeHtml(t('tokenOpt.rt.version')) + '</dt><dd><span class="font-mono">' + escapeHtml(lc.version) + '</span> ' +
        tokenOptBadgeHtml(tested ? 'badge-success' : 'badge-warning', tested ? t('tokenOpt.rt.versionTested') : t('tokenOpt.rt.versionUntested', hs.testedVersion)) + '</dd>';
    }
    hRows += '<dt>' + escapeHtml(t('tokenOpt.rt.memo')) + '</dt><dd>' + escapeHtml(String(hs.memoEntries)) + ' (' + escapeHtml(tokenOptBytes(hs.memoBytes)) + ')</dd>';
    $('tokenOptHeadroomStatus').innerHTML = hRows;

    // --- RTK: never "active"; it has no gateway-level mode ---
    const rs = rt.rtk;
    const rClass = { client_side: 'badge-muted', unverified: 'badge-warning', connected: 'badge-success', disconnected: 'badge-error' }[rs.state] || 'badge-muted';
    const rKey = { client_side: 'clientSide', unverified: 'unverified', connected: 'connected', disconnected: 'disconnected' }[rs.state] || 'clientSide';
    tokenOptBadge('tokenOptRtkBadge', rClass, t('tokenOpt.state.' + rKey));
    let rRows = '<dt>' + escapeHtml(t('tokenOpt.rt.gatewayLevel')) + '</dt><dd>' + tokenOptBadgeHtml('badge-muted', t('tokenOpt.rt.no')) + '</dd>';
    rRows += '<dt>' + escapeHtml(t('tokenOpt.rt.routed')) + '</dt><dd>' +
      (rs.routedProviders && rs.routedProviders.length ? rs.routedProviders.map(n => '<span class="font-mono">' + escapeHtml(n) + '</span>').join(', ') : escapeHtml(t('tokenOpt.rt.none'))) + '</dd>';
    if (rs.proxyUrl) {
      rRows += '<dt>' + escapeHtml(t('tokenOpt.rt.lastCheck')) + '</dt><dd>' + tokenOptCheckLine(rs.lastCheck) +
        (rs.lastCheck && rs.lastCheck.error ? ' <span class="tokenopt-result is-bad">' + escapeHtml(rs.lastCheck.error) + '</span>' : '') + '</dd>';
    }
    $('tokenOptRtkStatus').innerHTML = rRows;

    // --- Caveman / Ponytail: observe mode cannot simulate a prompt ---
    const behaviorBadge = (id, b) => {
      if (saved.mode === 'observe' && b.level !== 'off') return tokenOptBadge(id, 'badge-muted', t('tokenOpt.state.notObservable'));
      const cls = { active: 'badge-success', inactive: 'badge-muted', unavailable: 'badge-error' }[b.state] || 'badge-muted';
      tokenOptBadge(id, cls, t('tokenOpt.state.' + b.state));
    };
    behaviorBadge('tokenOptCavemanBadge', rt.caveman);
    behaviorBadge('tokenOptPonytailBadge', rt.ponytail);

    $('tokenOptRuntime').innerHTML = tokenOptRuntimeHtml(rt);
  }

  function tokenOptRuntimeHtml(rt) {
    const row = (k, v) => '<dt>' + escapeHtml(k) + '</dt><dd>' + v + '</dd>';
    const yes = (ok) => tokenOptBadgeHtml(ok ? 'badge-success' : 'badge-muted', ok ? '✓' : '–');
    let h = '';
    if (!rt.assetsVerified) {
      h += '<div class="tokenopt-error" role="alert">' + escapeHtml(t('tokenOpt.rt.assetsBad', rt.assetsError || '')) + '</div>';
    }
    h += '<dl class="tokenopt-kv">';
    h += row(t('tokenOpt.rt.protocols'), ['claude', 'openai', 'responses'].map(p => {
      const c = rt.protocols[p] || {};
      return '<span>' + escapeHtml(t('tokenOpt.rt.protocol.' + p)) + ' ' + escapeHtml(t('tokenOpt.rt.compression')) + yes(c.headroom) + ' ' + escapeHtml(t('tokenOpt.rt.prompts')) + yes(c.behavior) + '</span>';
    }).join('<br>'));
    h += row(t('tokenOpt.rt.protected', ''), rt.exactBytesTools.map(n => '<span class="font-mono">' + escapeHtml(n) + '</span>').join(', '));
    h += row(t('tokenOpt.rt.asset'), (rt.assets || []).map(a =>
      '<span><a href="' + escapeAttr(a.repo) + '" target="_blank" rel="noopener noreferrer">' + escapeHtml(a.title) + '</a> <span class="font-mono">' + escapeHtml(a.tag) + '</span> · ' + escapeHtml(a.license) + '</span>').join('<br>'));
    h += '</dl>';

    // Metrics
    const m = rt.metrics;
    const per = {};
    (m.counters || []).forEach(c => {
      const e = per[c.engine] || (per[c.engine] = { applied: 0, skipped: 0, error: 0, observed: 0, reasons: [] });
      e[c.outcome] = (e[c.outcome] || 0) + c.count;
      if (c.reason && c.outcome !== 'applied') e.reasons.push(c.reason + ' ' + formatNum(c.count));
    });
    h += '<div class="tokenopt-sub">' + escapeHtml(t('tokenOpt.rt.metrics')) + '</div><dl class="tokenopt-kv">';
    Object.keys(per).sort().forEach(name => {
      const e = per[name];
      h += row(name, escapeHtml(t('tokenOpt.rt.applied') + ' ' + formatNum(e.applied) + ' · ' + t('tokenOpt.rt.skipped') + ' ' + formatNum(e.skipped) + ' · ' + t('tokenOpt.rt.errors') + ' ' + formatNum(e.error)) +
        (e.observed ? escapeHtml(' · ' + t('tokenOpt.state.observing') + ' ' + formatNum(e.observed)) : '') +
        (e.reasons.length ? ' <span class="tokenopt-result font-mono">' + escapeHtml(e.reasons.join(', ')) + '</span>' : ''));
    });
    const saving = m.bytesBefore > 0 ? ' (−' + Math.round((1 - m.bytesAfter / m.bytesBefore) * 100) + '%)' : '';
    h += row(t('tokenOpt.rt.replaced'), escapeHtml(formatNum(m.replaced)));
    h += row(t('tokenOpt.rt.bytes'), escapeHtml(tokenOptBytes(m.bytesBefore) + ' → ' + tokenOptBytes(m.bytesAfter) + saving));
    h += row(t('tokenOpt.rt.estTokens'), escapeHtml(formatNum(m.estTokensSaved)));
    h += row(t('tokenOpt.rt.engineTokens'), escapeHtml(formatNum(m.engineTokensSaved)));
    if (m.observedBytesSaved > 0) h += row(t('tokenOpt.rt.observed'), escapeHtml(tokenOptBytes(m.observedBytesSaved)));
    h += row(t('tokenOpt.rt.latency'), escapeHtml(fwdFmtLatency(m.avgDurationMs) + ' / ' + fwdFmtLatency(m.maxDurationMs)));
    if (m.phantomSavings > 0) h += row(t('tokenOpt.rt.phantom'), escapeHtml(formatNum(m.phantomSavings)));
    h += '</dl><small>' + escapeHtml(t('tokenOpt.rt.provenance')) + '</small>';

    // Recent decisions
    const recent = m.recent || [];
    h += '<details class="tokenopt-recent"><summary>' + escapeHtml(t('tokenOpt.rt.recent')) + ' (' + recent.length + ')</summary>';
    h += recent.length ? '<ul>' + recent.map(ev =>
      '<li><span class="font-mono">' + escapeHtml(new Date(ev.time).toLocaleTimeString()) + ' ' + escapeHtml(ev.protocol) + ' ' + escapeHtml(ev.engine) + ' ' + escapeHtml(ev.outcome + (ev.reason ? ':' + ev.reason : '')) + '</span>' +
      (ev.replaced ? ' · ' + escapeHtml(String(ev.replaced)) + ' · ' + escapeHtml(tokenOptBytes(ev.bytesBefore) + ' → ' + tokenOptBytes(ev.bytesAfter)) : '') + '</li>').join('') + '</ul>'
      : '<div>' + escapeHtml(t('tokenOpt.rt.noEvents')) + '</div>';
    return h + '</details>';
  }

  async function saveTokenOpt() {
    const body = {
      mode: tokenOptValue('tokenOptMode'),
      inputCompression: tokenOptValue('tokenOptInput'),
      caveman: tokenOptValue('tokenOptCaveman'),
      ponytail: tokenOptValue('tokenOptPonytail'),
      headroom: {
        baseUrl: $('tokenOptHeadroomUrl').value.trim(),
        timeoutMs: parseInt($('tokenOptHeadroomTimeout').value, 10) || 0,
        minBytes: parseInt($('tokenOptHeadroomMinBytes').value, 10) || 0,
        mode: tokenOptValue('tokenOptHeadroomMode'),
      },
      rtk: { proxyUrl: $('tokenOptRtkUrl').value.trim() },
    };
    // Only send the token when a new one was typed (empty = keep) or removal was asked for.
    const key = $('tokenOptHeadroomKey').value.trim();
    if (key) body.headroom.apiKey = key;
    if ($('tokenOptHeadroomClearKey').checked) body.headroom.clearApiKey = true;
    setTokenOptError('');
    const res = await api('/token-optimization', { method: 'POST', body: JSON.stringify(body) });
    const d = await res.json().catch(() => ({}));
    if (res.ok && d.success) {
      toast(t('tokenOpt.saved'), 'success');
      loadTokenOpt(true);
    } else {
      const msg = (d.field ? d.field + ': ' : '') + (d.error || res.status);
      setTokenOptError(msg);
      toast(t('tokenOpt.saveFailed') + ': ' + msg, 'error');
    }
  }

  // Tests the values currently in the form, saved or not.
  async function testTokenOpt(target) {
    const rtk = target === 'rtk';
    const out = $(rtk ? 'tokenOptRtkResult' : 'tokenOptHeadroomResult');
    const btn = $(rtk ? 'tokenOptRtkTestBtn' : 'tokenOptHeadroomTestBtn');
    out.className = 'tokenopt-result';
    out.textContent = t('tokenOpt.testing');
    btn.disabled = true;
    try {
      let body;
      if (rtk) {
        body = { target, rtk: { proxyUrl: $('tokenOptRtkUrl').value.trim() } };
      } else {
        body = { target, headroom: { baseUrl: $('tokenOptHeadroomUrl').value.trim(), timeoutMs: parseInt($('tokenOptHeadroomTimeout').value, 10) || 0 } };
        const key = $('tokenOptHeadroomKey').value.trim();
        if (key) body.headroom.apiKey = key;
      }
      const res = await api('/token-optimization/test', { method: 'POST', body: JSON.stringify(body) });
      const d = await res.json().catch(() => ({}));
      if (!res.ok) {
        out.classList.add('is-bad');
        out.textContent = (d.field ? d.field + ': ' : '') + (d.error || res.status);
        return;
      }
      const r = d.report;
      const ok = r.reachable && (rtk || r.compressOk);
      out.classList.add(ok ? 'is-ok' : 'is-bad');
      out.textContent = ok ? t('tokenOpt.state.connected') + ' · ' + r.latencyMs + ' ms' : (r.error || t('tokenOpt.state.disconnected'));
      tokenOptState = d.state;
      renderTokenOpt(); // status only: the operator's unsaved edits stay as typed
    } catch (e) {
      out.classList.add('is-bad');
      out.textContent = String(e && e.message || e);
    } finally {
      btn.disabled = false;
    }
  }

  function bindTokenOptEvents() {
    $('saveTokenOptBtn').addEventListener('click', saveTokenOpt);
    $('resetTokenOptBtn').addEventListener('click', () => {
      if (!tokenOptState) return;
      renderTokenOptForm(tokenOptState.settings);
      renderTokenOpt();
      toast(t('tokenOpt.resetDone'), 'primary');
    });
    $('refreshTokenOptBtn').addEventListener('click', refreshTokenOptRuntime);
    $('tokenOptHeadroomTestBtn').addEventListener('click', () => testTokenOpt('headroom'));
    $('tokenOptRtkTestBtn').addEventListener('click', () => testTokenOpt('rtk'));
    ['tokenOptMode', 'tokenOptInput', 'tokenOptHeadroomMode'].forEach(name =>
      tokenOptRadios(name).forEach(el => el.addEventListener('change', updateTokenOptPanels)));
  }

  async function loadMemoryConfig() {
    const res = await api('/memory/config');
    const d = await res.json();
    $('memoryEnabled').checked = !!d.enabled;
    $('memoryBaseURL').value = d.baseURL || '';
    // The key is returned masked; show the mask as a placeholder so the operator
    // knows a key is stored, and leave the field empty so an unchanged save does
    // not overwrite it (backend preserves the stored key on a masked/empty value).
    $('memoryApiKey').value = '';
    $('memoryApiKey').placeholder = d.apiKeyMasked || '';
    $('memoryWriteMode').value = d.writeMode || 'explicit';
    $('memoryRetrievalLimit').value = d.retrievalLimit ? String(d.retrievalLimit) : '';
    $('memoryInject').checked = !!d.inject;
    $('memoryMaxInjectTokens').value = d.maxInjectTokens ? String(d.maxInjectTokens) : '';
    $('memoryRedactSecrets').checked = d.redactSecrets !== false;
    $('memoryStoreSourceCode').checked = !!d.storeSourceCode;
    $('memoryFailOpen').checked = d.failOpen !== false;
    updateMemoryWriteModeWarning();
    refreshCustomSelects();
  }
  function updateMemoryWriteModeWarning() {
    const warn = $('memoryWriteModeWarning');
    if (!warn) return;
    warn.classList.toggle('hidden', $('memoryWriteMode').value !== 'automatic');
  }
  async function saveMemoryConfig() {
    const body = {
      enabled: $('memoryEnabled').checked,
      baseURL: $('memoryBaseURL').value.trim(),
      writeMode: $('memoryWriteMode').value,
      retrievalLimit: parseInt($('memoryRetrievalLimit').value, 10) || 0,
      inject: $('memoryInject').checked,
      maxInjectTokens: parseInt($('memoryMaxInjectTokens').value, 10) || 0,
      redactSecrets: $('memoryRedactSecrets').checked,
      storeSourceCode: $('memoryStoreSourceCode').checked,
      failOpen: $('memoryFailOpen').checked,
    };
    // Only send the API key when the operator typed a new one; an empty field
    // means "keep the stored key" (backend preserves it).
    const key = $('memoryApiKey').value.trim();
    if (key) body.apiKey = key;
    const res = await api('/memory/config', { method: 'POST', body: JSON.stringify(body) });
    const d = await res.json();
    if (d.success) { toast(t('memory.saved'), 'success'); loadMemoryConfig(); }
    else toast(t('common.saveFailed') + ': ' + (d.error || ''), 'error');
  }
  async function loadWebSearchConfig() {
    const res = await api('/websearch');
    const d = await res.json();
    $('webSearchEnabled').checked = !!d.enabled;
    $('webSearchSearxngEnabled').checked = d.searxngEnabled !== false;
    $('webSearchSearxngBaseUrl').value = d.searxngBaseUrl || '';
    $('webSearchTavilyEnabled').checked = !!d.tavilyEnabled;
    $('webSearchTavilyApiKey').value = '';
    $('webSearchTavilyApiKey').placeholder = d.tavilyApiKeyMasked || '';
    $('webSearchAllowPaid').checked = !!d.allowPaidUsage;
    $('webSearchAppendSources').checked = d.appendSources !== false;
    $('webSearchMCPFallback').checked = !!d.mcpFallback;
  }
  async function saveWebSearchConfig() {
    const body = {
      enabled: $('webSearchEnabled').checked,
      searxngEnabled: $('webSearchSearxngEnabled').checked,
      searxngBaseUrl: $('webSearchSearxngBaseUrl').value.trim(),
      tavilyEnabled: $('webSearchTavilyEnabled').checked,
      allowPaidUsage: $('webSearchAllowPaid').checked,
      appendSources: $('webSearchAppendSources').checked,
      mcpFallback: $('webSearchMCPFallback').checked,
    };
    // Only send the API key when the operator typed a new one; an empty field
    // means "keep the stored key" (backend preserves it).
    const key = $('webSearchTavilyApiKey').value.trim();
    if (key) body.tavilyApiKey = key;
    const res = await api('/websearch', { method: 'POST', body: JSON.stringify(body) });
    const d = await res.json();
    if (d.success) { toast(t('webSearch.saved'), 'success'); loadWebSearchConfig(); }
    else toast(t('common.saveFailed') + ': ' + (d.error || ''), 'error');
  }
  function renderPromptRules() {
    const c = $('promptFilterRules');
    if (!c) return;
    if (!promptRules.length) {
      c.innerHTML = '<small class="text-xs muted-text">' + escapeHtml(t('promptFilter.noRules')) + '</small>';
      return;
    }
    c.innerHTML = promptRules.map((r, i) => {
      const isContains = r.type === 'lines-containing';
      const typeLabel = isContains ? t('promptFilter.typeContains') : t('promptFilter.typeRegex');
      const matchPh = isContains ? t('promptFilter.matchPlaceholderContains') : t('promptFilter.matchPlaceholderRegex');
      const replaceRow = !isContains
        ? '<div class="rule-field"><label>' + escapeHtml(t('promptFilter.replace')) + '</label>' +
        '<input value="' + escapeAttr(r.replace || '') + '" data-rule-idx="' + i + '" data-rule-field="replace" placeholder="' + escapeAttr(t('promptFilter.emptyRemove')) + '" />' +
        '</div>'
        : '';
      return '<div class="rule-card' + (r.enabled ? '' : ' disabled') + '">' +
        '<div class="rule-header">' +
        '<label class="switch"><input type="checkbox" ' + (r.enabled ? 'checked' : '') + ' data-rule-toggle="' + i + '" /><span class="slider"></span></label>' +
        '<div class="rule-meta">' +
        '<input class="rule-name-input" value="' + escapeAttr(r.name || '') + '" data-rule-idx="' + i + '" data-rule-field="name" placeholder="' + escapeAttr(t('promptFilter.unnamed')) + '" />' +
        '<span class="rule-type">' + escapeHtml(typeLabel) + '</span>' +
        '</div>' +
        '<button class="rule-remove" data-rule-remove="' + i + '" type="button" aria-label="' + escapeAttr(t('common.remove')) + '">&times;</button>' +
        '</div>' +
        '<div class="rule-body">' +
        '<div class="rule-field"><label>' + escapeHtml(t('promptFilter.match')) + '</label>' +
        '<input value="' + escapeAttr(r.match || '') + '" data-rule-idx="' + i + '" data-rule-field="match" placeholder="' + escapeAttr(matchPh) + '" />' +
        '</div>' +
        replaceRow +
        '</div>' +
        '</div>';
    }).join('');
  }
  function addPromptRule(type) {
    promptRules.push({ id: 'rule-' + Date.now(), name: '', type, match: '', replace: '', enabled: true });
    renderPromptRules();
  }

  // Add-account modal templates
  var METHOD_ICONS = {
    builderid: 'fa-solid fa-id-card',
    iam: 'fa-solid fa-key',
    microsoft: 'fa-brands fa-microsoft',
    sso: 'fa-solid fa-shield-halved',
    local: 'fa-solid fa-folder-open',
    credentials: 'fa-solid fa-code',
    cookie: 'fa-solid fa-cookie-bite',
    kiro: 'fa-solid fa-building',
    apikey: 'fa-solid fa-key'
  };
  function methodCard(type, title, desc) {
    var icon = METHOD_ICONS[type] || 'fa-solid fa-circle-plus';
    return '<button type="button" class="method-card" data-method="' + escapeAttr(type) + '">' +
      '<span class="method-icon"><i class="' + icon + '" aria-hidden="true"></i></span>' +
      '<span class="method-body">' +
      '<span class="method-title">' + escapeHtml(title) + '</span>' +
      '<span class="method-desc">' + escapeHtml(desc) + '</span>' +
      '</span>' +
      '<span class="method-arrow" aria-hidden="true"><i class="fa-solid fa-chevron-right"></i></span>' +
      '</button>';
  }
  function showModal(type) {
    const modal = $('addModal');
    const title = $('modalTitle');
    const body = $('modalBody');
    if (type === 'add') modalAdd(title, body);
    else if (type === 'builderid') modalBuilderId(title, body);
    else if (type === 'iam') modalIam(title, body);
    else if (type === 'microsoft') openMicrosoftModal(title, body);
    else if (type === 'sso') modalSso(title, body);
    else if (type === 'local') modalLocal(title, body);
    else if (type === 'localdetect') modalLocalDetect(title, body);
    else if (type === 'credentials') modalCredentials(title, body);
    else if (type === 'cookie') modalCookie(title, body);
    else if (type === 'apikey') modalApiKey(title, body);
    else if (type === 'apikeybatch') modalApiKeyBatch(title, body);
    else if (type === 'kiro') modalKiro(title, body);
    if (!modal.classList.contains('active')) openDialog('addModal');
    enhanceCustomSelects(body);
  }
  function closeModal() {
    closeDialog('addModal');
    resetMicrosoftFlow(true);
    iamSession = '';
    kiroSsoSession = '';
    if (builderIdPollTimer) { clearTimeout(builderIdPollTimer); builderIdPollTimer = null; }
    if (kiroSsoPollTimer) { clearTimeout(kiroSsoPollTimer); kiroSsoPollTimer = null; }
    builderIdSession = '';
  }
  function modalAdd(title, body) {
    title.textContent = t('modal.addAccount');
    body.innerHTML =
      '<div class="method-list">' +
      methodCard('builderid', t('modal.builderIdTitle'), t('modal.builderIdDesc')) +
      methodCard('iam', t('modal.iamTitle'), t('modal.iamDesc')) +
      methodCard('kiro', t('modal.kiroTitle'), t('modal.kiroDesc')) +
      methodCard('microsoft', t('modal.microsoftTitle'), t('modal.microsoftDesc')) +
      methodCard('sso', t('modal.ssoTitle'), t('modal.ssoDesc')) +
      methodCard('localdetect', t('modal.localDetectTitle'), t('modal.localDetectDesc')) +
      methodCard('local', t('modal.localTitle'), t('modal.localDesc')) +
      methodCard('credentials', t('modal.credentialsTitle'), t('modal.credentialsDesc')) +
      methodCard('cookie', t('modal.cookieTitle'), t('modal.cookieDesc')) +
      methodCard('apikey', t('modal.apikeyTitle'), t('modal.apikeyDesc')) +
      methodCard('apikeybatch', t('modal.apikeyBatchTitle'), t('modal.apikeyBatchDesc')) +
      '</div>' +
      '<div class="modal-footer"><button class="btn btn-secondary" data-close-add="1" type="button">' + escapeHtml(t('common.cancel')) + '</button></div>';
  }
  function modalBuilderId(title, body) {
    title.textContent = t('modal.builderIdTitle');
    body.innerHTML =
      '<p class="help-block">' + escapeHtml(t('modal.builderIdDesc')) + '</p>' +
      '<div id="builderIdStep1">' +
      '<div class="form-group"><label>' + escapeHtml(t('detail.region')) + '</label>' +
      '<input type="text" id="builderIdRegion" value="us-east-1" list="builderIdRegionList" autocomplete="off" />' +
      '<datalist id="builderIdRegionList"><option value="us-east-1"><option value="us-east-2"><option value="us-west-2"><option value="eu-central-1"><option value="eu-west-1"><option value="ap-northeast-1"><option value="ap-southeast-1"><option value="ap-south-1"></datalist></div>' +
      '<div class="modal-footer">' +
      '<button class="btn btn-secondary" data-modal-goto="add" type="button">' + escapeHtml(t('common.back')) + '</button>' +
      '<button class="btn btn-primary" id="startBuilderIdBtn" type="button">' + escapeHtml(t('builderid.startLogin')) + '</button>' +
      '</div>' +
      '</div>' +
      '<div id="builderIdStep2" class="hidden">' +
      '<div class="message message-info message-center"><p class="builder-code" id="builderIdUserCode"></p><p class="text-xs mt-2">' + escapeHtml(t('builderid.verifyCode')) + '</p></div>' +
      '<div class="form-group mt-4"><label>' + escapeHtml(t('builderid.verifyUrl')) + '</label>' +
      '<div class="endpoint"><span id="builderIdVerifyUrl" class="font-mono text-xs"></span></div>' +
      '<div class="flex gap-2 mt-2">' +
      '<button class="btn btn-sm btn-outline flex-1" id="builderIdOpenBtn" type="button">' + escapeHtml(t('builderid.open')) + '</button>' +
      '<button class="btn btn-sm btn-outline flex-1" id="builderIdCopyBtn" type="button">' + escapeHtml(t('common.copy')) + '</button>' +
      '</div>' +
      '</div>' +
      '<p id="builderIdStatus" class="text-center text-sm mt-4 muted-text">' + escapeHtml(t('builderid.waiting')) + '</p>' +
      '<div class="modal-footer"><button class="btn btn-secondary" id="builderIdCancelBtn" type="button">' + escapeHtml(t('common.cancel')) + '</button></div>' +
      '</div>';
    $('startBuilderIdBtn').addEventListener('click', startBuilderIdLogin);
  }
  function modalIam(title, body) {
    title.textContent = t('modal.iamTitle');
    body.innerHTML =
      '<p class="help-block">' + escapeHtml(t('modal.iamDesc')) + '</p>' +
      '<div class="form-group"><label>' + escapeHtml(t('iam.startUrl')) + '</label><input type="text" id="iamStartUrl" placeholder="https://xxx.awsapps.com/start" /></div>' +
      '<div class="form-group"><label>' + escapeHtml(t('detail.region')) + '</label>' +
      '<input type="text" id="iamRegion" value="us-east-1" list="iamRegionList" autocomplete="off" />' +
      '<datalist id="iamRegionList"><option value="us-east-1"><option value="us-east-2"><option value="us-west-2"><option value="eu-central-1"><option value="eu-west-1"><option value="ap-northeast-1"><option value="ap-southeast-1"><option value="ap-south-1"></datalist></div>' +
      '<div id="iamStep2" class="hidden">' +
      '<div class="form-group"><label>' + escapeHtml(t('iam.loginUrl')) + '</label>' +
      '<div class="endpoint"><span id="iamAuthUrl" class="font-mono text-xs"></span></div>' +
      '<div class="flex gap-2 mt-2">' +
      '<button class="btn btn-sm btn-outline flex-1" id="iamOpenBtn" type="button">' + escapeHtml(t('builderid.open')) + '</button>' +
      '<button class="btn btn-sm btn-outline flex-1" id="iamCopyBtn" type="button">' + escapeHtml(t('common.copy')) + '</button>' +
      '</div>' +
      '</div>' +
      '<p class="text-sm mt-3 success-text">' + escapeHtml(t('iam.completeLogin')) + '</p>' +
      '<div class="form-group"><label>' + escapeHtml(t('iam.callbackUrl')) + '</label><input type="text" id="iamCallback" placeholder="http://127.0.0.1:xxx/?code=..." /></div>' +
      '</div>' +
      '<div class="modal-footer">' +
      '<button class="btn btn-secondary" data-modal-goto="add" type="button">' + escapeHtml(t('common.back')) + '</button>' +
      '<button class="btn btn-primary" id="iamBtn" type="button">' + escapeHtml(t('builderid.startLogin')) + '</button>' +
      '</div>';
    $('iamBtn').addEventListener('click', startIamSso);
  }
  function openMicrosoftModal(title, body) {
    resetMicrosoftFlow(true);
    renderMicrosoftModal(title, body);
  }
  function renderMicrosoftModal(title, body) {
    title = title || $('modalTitle');
    body = body || $('modalBody');
    title.textContent = t('modal.microsoftTitle');

    if (microsoftSelectionId && microsoftProfiles.length) {
      body.innerHTML =
        '<p class="help-block">' + escapeHtml(t('microsoft.selectProfileDesc')) + '</p>' +
        '<fieldset class="microsoft-profile-list"><legend class="sr-only">' + escapeHtml(t('microsoft.selectProfileTitle')) + '</legend>' +
        microsoftProfiles.map((profile, index) => {
          const arn = String(profile.arn || '');
          const checked = arn === microsoftSelectedProfileArn || (!microsoftSelectedProfileArn && index === 0);
          return '<label class="microsoft-profile-card' + (checked ? ' selected' : '') + '">' +
            '<input type="radio" name="microsoftProfile" value="' + escapeAttr(arn) + '"' + (checked ? ' checked' : '') + ' />' +
            '<span class="microsoft-profile-body">' +
            '<span class="microsoft-profile-name">' + escapeHtml(profile.name || arn) + '</span>' +
            '<span class="microsoft-profile-arn font-mono">' + escapeHtml(arn) + '</span>' +
            (profile.region ? '<span class="microsoft-profile-region">' + escapeHtml(t('microsoft.profileRegion', profile.region)) + '</span>' : '') +
            '</span></label>';
        }).join('') +
        '</fieldset>' +
        '<div class="modal-footer">' +
        '<button class="btn btn-secondary" data-microsoft-back="1" type="button">' + escapeHtml(t('common.back')) + '</button>' +
        '<button class="btn btn-primary" id="microsoftSelectProfileBtn" type="button">' + escapeHtml(t('microsoft.selectProfile')) + '</button>' +
        '</div>';
      qsa('input[name="microsoftProfile"]', body).forEach(radio => radio.addEventListener('change', e => {
        microsoftSelectedProfileArn = e.target.value;
        qsa('.microsoft-profile-card', body).forEach(card => {
          const input = card.querySelector('input');
          card.classList.toggle('selected', Boolean(input && input.checked));
        });
      }));
      $('microsoftSelectProfileBtn').addEventListener('click', selectMicrosoftProfile);
      syncMicrosoftBusyUI();
      return;
    }

    const hasAuthorizeUrl = Boolean(microsoftAuthorizeUrl);
    const loginLabel = microsoftStage === 'microsoft' ? t('microsoft.providerStep') : t('microsoft.portalStep');
    body.innerHTML =
      '<p class="help-block">' + escapeHtml(t('modal.microsoftDesc')) + '</p>' +
      (hasAuthorizeUrl ?
        '<div class="form-group"><label>' + escapeHtml(loginLabel) + '</label>' +
        '<div class="endpoint"><span id="microsoftAuthUrl" class="font-mono text-xs"></span></div>' +
        '<div class="flex gap-2 mt-2">' +
        '<button class="btn btn-sm btn-outline flex-1" id="microsoftOpenBtn" type="button">' + escapeHtml(t('builderid.open')) + '</button>' +
        '<button class="btn btn-sm btn-outline flex-1" id="microsoftCopyBtn" type="button">' + escapeHtml(t('common.copy')) + '</button>' +
        '</div></div>' +
        '<div class="message message-info microsoft-callback-note"><p>' + escapeHtml(t('microsoft.callbackInstructions')) + '</p></div>' +
        '<div class="form-group mt-4"><label>' + escapeHtml(t('microsoft.callbackUrl')) + '</label>' +
        '<textarea id="microsoftCallback" class="font-mono microsoft-callback-input" placeholder="' + escapeAttr(t('microsoft.callbackPlaceholder')) + '"></textarea></div>'
        : '') +
      '<div class="modal-footer">' +
      '<button class="btn btn-secondary" data-microsoft-back="1" type="button">' + escapeHtml(t('common.back')) + '</button>' +
      '<button class="btn btn-primary" id="microsoftBtn" type="button">' +
      escapeHtml(hasAuthorizeUrl ? t('microsoft.complete') : t('microsoft.start')) +
      '</button></div>';

    if (hasAuthorizeUrl) {
      $('microsoftAuthUrl').textContent = microsoftAuthorizeUrl;
      $('microsoftOpenBtn').addEventListener('click', () => {
        const opened = window.open(microsoftAuthorizeUrl, '_blank', 'noopener');
        if (opened) opened.opener = null;
      });
      $('microsoftCopyBtn').addEventListener('click', async () => {
        await copyText(microsoftAuthorizeUrl);
        toast(t('common.copied'), 'primary');
      });
    }
    $('microsoftBtn').addEventListener('click', hasAuthorizeUrl ? completeMicrosoftLogin : startMicrosoftLogin);
    syncMicrosoftBusyUI();
  }
  function modalSso(title, body) {
    title.textContent = t('modal.ssoTitle');
    body.innerHTML =
      '<div class="help-block">' +
      '<b>' + escapeHtml(t('sso.howToGet')) + '</b>' +
      '<ol class="steps-list">' +
      '<li>' + escapeHtml(t('sso.step1')) + ' <code class="code-inline">view.awsapps.com/start</code></li>' +
      '<li>' + escapeHtml(t('sso.step2')) + '</li>' +
      '<li>' + escapeHtml(t('sso.step3')) + ' <code class="code-inline">x-amz-sso_authn</code></li>' +
      '</ol>' +
      '</div>' +
      '<div class="form-group"><label>' + escapeHtml(t('sso.tokenLabel')) + ' <small>' + escapeHtml(t('sso.tokenHint')) + '</small></label>' +
      '<textarea id="ssoToken" placeholder="' + escapeAttr(t('sso.tokenPlaceholder')) + '"></textarea></div>' +
      '<div class="form-group"><label>' + escapeHtml(t('detail.region')) + '</label>' +
      '<input type="text" id="ssoRegion" value="us-east-1" list="ssoRegionList" autocomplete="off" />' +
      '<datalist id="ssoRegionList"><option value="us-east-1"><option value="us-east-2"><option value="us-west-2"><option value="eu-central-1"><option value="eu-west-1"><option value="ap-northeast-1"><option value="ap-southeast-1"><option value="ap-south-1"></datalist></div>' +
      '<div class="modal-footer">' +
      '<button class="btn btn-secondary" data-modal-goto="add" type="button">' + escapeHtml(t('common.back')) + '</button>' +
      '<button class="btn btn-primary" id="importSsoBtn" type="button">' + escapeHtml(t('common.add')) + '</button>' +
      '</div>';
    $('importSsoBtn').addEventListener('click', importSsoToken);
  }
  function modalApiKey(title, body) {
    title.textContent = t('modal.apiKeyTitle');
    body.innerHTML =
      '<p class="help-block">' + escapeHtml(t('modal.apiKeyDesc')) + '</p>' +
      '<div class="help-block">' +
      '<p>' + escapeHtml(t('apikey.hint')) + '</p>' +
      '<p class="font-mono text-xs">ksk_xxxxxxxx</p>' +
      '<p class="font-mono text-xs">ksk_xxxxxxxx|eu-central-1</p>' +
      '</div>' +
      '<div class="form-group"><label>' + escapeHtml(t('apikey.label')) + '</label>' +
      '<textarea id="kiroApiKeyInput" class="font-mono" placeholder="' + escapeAttr(t('apikey.placeholder')) + '"></textarea></div>' +
      '<div class="form-group"><label>' + escapeHtml(t('detail.region')) + ' <small>' + escapeHtml(t('apikey.regionHint')) + '</small></label>' +
      '<input type="text" id="kiroApiKeyRegion" list="kiroApiKeyRegionList" value="us-east-1" placeholder="us-east-1" autocomplete="off" />' +
      '<datalist id="kiroApiKeyRegionList"><option value="us-east-1"><option value="us-east-2"><option value="us-west-2"><option value="eu-central-1"><option value="eu-west-1"><option value="ap-northeast-1"><option value="ap-southeast-1"><option value="ap-south-1"></datalist></div>' +
      '<div class="form-group"><label>' + escapeHtml(t('apikey.nickname')) + '</label>' +
      '<input type="text" id="kiroApiKeyNickname" placeholder="' + escapeAttr(t('apikey.nicknamePlaceholder')) + '" /></div>' +
      '<div class="modal-footer">' +
      '<button class="btn btn-secondary" data-modal-goto="add" type="button">' + escapeHtml(t('common.back')) + '</button>' +
      '<button class="btn btn-primary" id="importApiKeyBtn" type="button">' + escapeHtml(t('common.add')) + '</button>' +
      '</div>';
    $('importApiKeyBtn').addEventListener('click', importApiKey);
  }

  function modalLocal(title, body) {
    title.textContent = t('modal.localTitle');
    body.innerHTML =
      '<p class="help-block">' + escapeHtml(t('modal.localDesc')) + '</p>' +
      '<div class="help-block">' +
      '<p><b>' + escapeHtml(t('local.fileLocation')) + '</b></p>' +
      '<p>' + escapeHtml(t('local.windows')) + ': <code class="code-inline">%USERPROFILE%\\.aws\\sso\\cache\\</code></p>' +
      '<p>' + escapeHtml(t('local.macosLinux')) + ': <code class="code-inline">~/.aws/sso/cache/</code></p>' +
      '</div>' +
      '<div class="form-group"><label>' + escapeHtml(t('local.loginChannel')) + '</label>' +
      '<select id="localProvider">' +
      '<option value="BuilderId">' + escapeHtml(t('local.providerBuilderId')) + '</option>' +
      '<option value="Enterprise">' + escapeHtml(t('local.providerEnterprise')) + '</option>' +
      '<option value="Google">' + escapeHtml(t('local.providerGoogle')) + '</option>' +
      '<option value="Github">' + escapeHtml(t('local.providerGithub')) + '</option>' +
      '</select>' +
      '</div>' +
      '<div class="form-group">' +
      '<label>' + escapeHtml(t('local.tokenFile')) + ' <small>' + escapeHtml(t('local.tokenRequired')) + '</small></label>' +
      '<div class="input-row">' +
      '<textarea id="localTokenJson" placeholder="' + escapeAttr(t('local.pasteOrUpload')) + '" class="font-mono"></textarea>' +
      '<label class="btn btn-outline btn-sm">' + escapeHtml(t('local.upload')) +
      '<input type="file" accept=".json" id="localTokenFile" class="file-input-hidden" />' +
      '</label>' +
      '</div>' +
      '</div>' +
      '<div id="localClientGroup" class="form-group">' +
      '<label>' + escapeHtml(t('local.clientFile')) + ' <small>' + escapeHtml(t('local.clientRequired')) + '</small></label>' +
      '<div class="input-row">' +
      '<textarea id="localClientJson" placeholder="' + escapeAttr(t('local.pasteOrUpload')) + '" class="font-mono"></textarea>' +
      '<label class="btn btn-outline btn-sm">' + escapeHtml(t('local.upload')) +
      '<input type="file" accept=".json" id="localClientFile" class="file-input-hidden" />' +
      '</label>' +
      '</div>' +
      '</div>' +
      '<div class="modal-footer">' +
      '<button class="btn btn-secondary" data-modal-goto="add" type="button">' + escapeHtml(t('common.back')) + '</button>' +
      '<button class="btn btn-primary" id="importLocalBtn" type="button">' + escapeHtml(t('common.add')) + '</button>' +
      '</div>';
    $('localProvider').addEventListener('change', updateLocalFields);
    $('localTokenFile').addEventListener('change', e => loadLocalFile(e.target, 'localTokenJson'));
    $('localClientFile').addEventListener('change', e => loadLocalFile(e.target, 'localClientJson'));
    $('importLocalBtn').addEventListener('click', importLocalKiro);
  }
  // Auto-detect Kiro credentials from the local SSO cache (same machine only).
  function modalLocalDetect(title, body) {
    title.textContent = t('modal.localDetectTitle');
    body.innerHTML =
      '<p class="help-block">' + escapeHtml(t('modal.localDetectDesc')) + '</p>' +
      '<div id="localDetectStatus" class="help-block">' + escapeHtml(t('localDetect.scanning')) + '</div>' +
      '<div id="localDetectList"></div>' +
      '<div class="modal-footer">' +
      '<button class="btn btn-secondary" data-modal-goto="add" type="button">' + escapeHtml(t('common.back')) + '</button>' +
      '<button class="btn btn-primary" id="localDetectImportBtn" type="button" disabled>' + escapeHtml(t('localDetect.importSelected')) + '</button>' +
      '</div>';
    $('localDetectImportBtn').addEventListener('click', importLocalDetected);
    scanLocalCache();
  }
  async function scanLocalCache() {
    const statusEl = $('localDetectStatus');
    const listEl = $('localDetectList');
    const importBtn = $('localDetectImportBtn');
    try {
      const res = await api('/auth/local-cache/scan', { method: 'GET' });
      const d = await res.json();
      if (!res.ok || d.success === false) throw new Error(d.error || t('common.failed'));
      if (!d.available || !d.accounts || d.accounts.length === 0) {
        statusEl.textContent = t('localDetect.notFound');
        listEl.innerHTML = '';
        importBtn.disabled = true;
        return;
      }
      statusEl.innerHTML = escapeHtml(t('localDetect.found', d.count)) +
        ' <code class="code-inline">' + escapeHtml(d.cacheDir || '') + '</code>';
      listEl.innerHTML = d.accounts.map(a => {
        const label = (a.loginHint || a.provider || a.authMethod || a.fingerprint);
        const meta = formatAuthMethod(a.provider || a.authMethod) + ' · ' + a.region +
          (a.hasClient ? '' : ' · ' + t('localDetect.noClient'));
        const disabled = a.importable ? '' : 'disabled';
        const reason = a.importable ? '' : ' <small class="muted-text">(' + escapeHtml(a.reason || '') + ')</small>';
        return '<label class="export-row' + (a.importable ? '' : ' opacity-50') + '">' +
          '<input type="checkbox" ' + (a.importable ? 'checked' : '') + ' ' + disabled +
          ' data-detect-fp="' + escapeAttr(a.fingerprint) + '" />' +
          '<div class="export-row-text">' +
          '<div class="export-row-email">' + escapeHtml(label) + reason + '</div>' +
          '<div class="export-row-meta">' + escapeHtml(meta) + '</div>' +
          '</div></label>';
      }).join('');
      importBtn.disabled = false;
    } catch (e) {
      statusEl.textContent = (e && e.message) || t('common.failed');
      importBtn.disabled = true;
    }
  }
  async function importLocalDetected() {
    const fps = qsa('[data-detect-fp]:checked', $('localDetectList')).map(cb => cb.dataset.detectFp);
    if (fps.length === 0) return toastWarning(t('localDetect.selectAtLeastOne'));
    const importBtn = $('localDetectImportBtn');
    importBtn.disabled = true;
    try {
      const res = await api('/auth/local-cache/import', {
        method: 'POST', body: JSON.stringify({ fingerprints: fps })
      });
      const d = await res.json();
      if (d.success) {
        closeModal(); loadAccounts(); loadStats();
        toastPrimary(t('localDetect.importSuccess', d.imported || 0));
        (d.results || []).forEach(r => { if (r.success && r.accountId) autoRefreshNewAccount(r.accountId); });
      } else {
        const firstErr = (d.results || []).find(r => r.error);
        toastError(t('common.failed') + (firstErr ? ': ' + firstErr.error : ''));
        importBtn.disabled = false;
      }
    } catch (e) {
      toastError((e && e.message) || t('common.failed'));
      importBtn.disabled = false;
    }
  }
  function modalCredentials(title, body) {
    title.textContent = t('modal.credentialsTitle');
    body.innerHTML =
      '<p class="help-block">' + escapeHtml(t('modal.credentialsDesc')) + '</p>' +
      '<p class="help-block">' + escapeHtml(t('credentials.batchHint')) + '</p>' +
      '<div class="form-group"><label>' + escapeHtml(t('credentials.label')) + '</label>' +
      '<textarea id="credJson" class="font-mono" placeholder=\'[{"refreshToken":"xxx","provider":"BuilderID"}]&#10;or&#10;email----password----refreshToken----clientId----clientSecret\'></textarea>' +
      '</div>' +
      '<div class="modal-footer">' +
      '<button class="btn btn-secondary" data-modal-goto="add" type="button">' + escapeHtml(t('common.back')) + '</button>' +
      '<button class="btn btn-primary" id="importCredBtn" type="button">' + escapeHtml(t('common.add')) + '</button>' +
      '</div>';
    $('importCredBtn').addEventListener('click', importCredentials);
  }
  function modalCookie(title, body) {
    title.textContent = t('modal.cookieTitle');
    body.innerHTML =
      '<div class="help-block">' +
      '<p><b>' + escapeHtml(t('cookie.howToGet')) + '</b></p>' +
      '<ol class="steps-list">' +
      '<li>' + escapeHtml(t('cookie.step1')) + ' <a href="' + escapeAttr(t('cookie.link')) + '" target="_blank">' + escapeHtml(t('cookie.link')) + '</a></li>' +
      '<li>' + escapeHtml(t('cookie.step2')) + '</li>' +
      '<li>' + escapeHtml(t('cookie.step3')) + '</li>' +
      '</ol>' +
      '</div>' +
      '<div class="form-group"><label>' + escapeHtml(t('cookie.provider')) + '</label>' +
      '<select id="cookieProvider">' +
      '<option value="Google">' + escapeHtml(t('cookie.google')) + '</option>' +
      '<option value="Github">' + escapeHtml(t('cookie.github')) + '</option>' +
      '</select>' +
      '</div>' +
      '<div class="form-group"><label>' + escapeHtml(t('cookie.refreshToken')) + '</label>' +
      '<textarea id="cookieRefreshToken" class="font-mono" placeholder="' + escapeAttr(t('cookie.refreshTokenPlaceholder')) + '"></textarea>' +
      '</div>' +
      '<div class="modal-footer">' +
      '<button class="btn btn-secondary" data-modal-goto="add" type="button">' + escapeHtml(t('common.back')) + '</button>' +
      '<button class="btn btn-primary" id="importCookieBtn" type="button">' + escapeHtml(t('common.add')) + '</button>' +
      '</div>';
    $('importCookieBtn').addEventListener('click', importFromCookie);
  }
  function modalApiKey(title, body) {
    title.textContent = t('apikey.title');
    body.innerHTML =
      '<p class="help-block">' + escapeHtml(t('apikey.desc')) + '</p>' +
      '<div class="form-group"><label>' + escapeHtml(t('apikey.keyLabel')) + '</label>' +
      '<input type="password" id="apikeyInput" placeholder="' + escapeAttr(t('apikey.keyPlaceholder')) + '" /></div>' +
      '<div class="form-group"><label>' + escapeHtml(t('apikey.nickname')) + '</label>' +
      '<input type="text" id="apikeyNickname" placeholder="' + escapeAttr(t('apikey.nicknamePlaceholder')) + '" /></div>' +
      '<div class="form-group"><label>' + escapeHtml(t('apikey.authRegion')) + '</label>' +
      '<input type="text" id="apikeyAuthRegion" list="apikeyRegionList" value="us-east-1" placeholder="us-east-1" autocomplete="off" /></div>' +
      '<div class="form-group"><label>' + escapeHtml(t('apikey.apiRegion')) + '</label>' +
      '<input type="text" id="apikeyApiRegion" list="apikeyRegionList" value="us-east-1" placeholder="us-east-1" autocomplete="off" /></div>' +
      '<datalist id="apikeyRegionList"><option value="us-east-1"><option value="us-east-2"><option value="us-west-2"><option value="eu-central-1"><option value="eu-west-1"><option value="ap-northeast-1"><option value="ap-southeast-1"><option value="ap-south-1"></datalist>' +
      '<div class="modal-footer">' +
      '<button class="btn btn-secondary" data-modal-goto="add" type="button">' + escapeHtml(t('common.back')) + '</button>' +
      '<button class="btn btn-primary" id="importApikeyBtn" type="button">' + escapeHtml(t('common.add')) + '</button>' +
      '</div>';
    $('importApikeyBtn').addEventListener('click', importApiKey);
  }
  function modalApiKeyBatch(title, body) {
    title.textContent = t('apikeyBatch.title');
    body.innerHTML =
      '<p class="help-block">' + escapeHtml(t('apikeyBatch.desc')) + '</p>' +
      '<div class="form-group"><label>' + escapeHtml(t('apikeyBatch.listLabel')) + '</label>' +
      '<textarea id="apikeyBatchList" class="font-mono" rows="8" placeholder="' + escapeAttr(t('apikeyBatch.listPlaceholder')) + '"></textarea>' +
      '<p class="help-block">' + escapeHtml(t('apikeyBatch.listHint')) + '</p></div>' +
      '<div class="form-group"><label>' + escapeHtml(t('apikey.apiRegion')) + '</label>' +
      '<input type="text" id="apikeyBatchRegion" list="apikeyRegionList" value="us-east-1" placeholder="us-east-1" autocomplete="off" /></div>' +
      '<div class="modal-footer">' +
      '<button class="btn btn-secondary" data-modal-goto="add" type="button">' + escapeHtml(t('common.back')) + '</button>' +
      '<button class="btn btn-primary" id="importApikeyBatchBtn" type="button">' + escapeHtml(t('apikeyBatch.import')) + '</button>' +
      '</div>' +
      '<div id="apikeyBatchResults" class="mt-3"></div>';
    $('importApikeyBatchBtn').addEventListener('click', importApiKeysBatch);
  }
  function modalKiro(title, body) {
    title.textContent = t('modal.kiroTitle');
    body.innerHTML =
      '<p class="help-block">' + escapeHtml(t('modal.kiroDesc')) + '</p>' +
      '<div id="kiroStep1">' +
      '<div class="form-group"><label>' + escapeHtml(t('kiro.emailLabel')) + '</label>' +
      '<input type="email" id="kiroEmail" placeholder="' + escapeAttr(t('kiro.emailPlaceholder')) + '" /></div>' +
      '<p class="text-xs muted-text">' + escapeHtml(t('kiro.emailHint')) + '</p>' +
      '<div class="modal-footer">' +
      '<button class="btn btn-secondary" data-modal-goto="add" type="button">' + escapeHtml(t('common.back')) + '</button>' +
      '<button class="btn btn-primary" id="startKiroBtn" type="button">' + escapeHtml(t('kiro.startLogin')) + '</button>' +
      '</div>' +
      '</div>' +
      '<div id="kiroStep2" class="hidden">' +
      '<div class="form-group"><label>' + escapeHtml(t('iam.loginUrl')) + '</label>' +
      '<textarea id="kiroAuthUrl" readonly rows="3" class="w-full font-mono text-xs p-2"' +
      ' style="word-break:break-all; resize:none; border:1px solid var(--border); border-radius:var(--radius); background:var(--surface); color:var(--text);"></textarea>' +
      '</div>' +
      '<div class="flex gap-2 mt-2">' +
      '<button class="btn btn-primary btn-sm" id="kiroOpenBtn" type="button">' + escapeHtml(t('builderid.open')) + '</button>' +
      '<button class="btn btn-outline btn-sm" id="kiroCopyBtn" type="button">' + escapeHtml(t('common.copy')) + '</button>' +
      '</div>' +
      '<p id="kiroStatus" class="text-center text-sm mt-4 muted-text">' + escapeHtml(t('builderid.waiting')) + '</p>' +
      '<div class="modal-footer"><button class="btn btn-secondary" id="kiroCancelBtn" type="button">' + escapeHtml(t('common.cancel')) + '</button></div>' +
      '</div>';
    $('startKiroBtn').addEventListener('click', startKiroSso);
  }

  // Kiro SSO state
  var kiroSsoSession = '';
  var kiroSsoPollTimer = null;

  async function startKiroSso() {
    try {
      var email = $('kiroEmail').value.trim();
      var res = await api('/auth/kiro-sso/start', {
        method: 'POST',
        body: JSON.stringify({ loginHint: email || undefined })
      });
      var d = await res.json();
      if (d.sessionId) {
        kiroSsoSession = d.sessionId;
        $('kiroStep1').classList.add('hidden');
        $('kiroStep2').classList.remove('hidden');
        $('kiroAuthUrl').textContent = d.authorizeUrl;
        $('kiroOpenBtn').addEventListener('click', function() {
          window.open($('kiroAuthUrl').textContent, '_blank');
        });
        $('kiroCopyBtn').addEventListener('click', async function() {
          await copyText($('kiroAuthUrl').textContent);
          toast(t('common.copied'), 'primary');
        });
        $('kiroCancelBtn').addEventListener('click', cancelKiroSso);
        pollKiroSso(2);
      } else {
        toastError(t('common.failed') + ': ' + (d.error || ''));
      }
    } catch (e) {
      toastError(t('login.connectError'));
    }
  }

  function pollKiroSso(interval) {
    kiroSsoPollTimer = setTimeout(async function() {
      try {
        var res = await api('/auth/kiro-sso/poll', {
          method: 'POST',
          body: JSON.stringify({ sessionId: kiroSsoSession })
        });
        var d = await res.json();
        if (d.status === 'completed') {
          closeModal(); loadAccounts(); loadStats();
          toastPrimary(t('builderid.success') + ': ' + (d.account?.email || d.account?.id));
          autoRefreshNewAccount(d.account?.id);
        } else if (d.status === 'pending') {
          $('kiroStatus').textContent = t('builderid.waiting');
          pollKiroSso(d.interval || interval);
        } else {
          cancelKiroSso();
          toastError(t('common.failed') + ': ' + (d.error || t('kiro.authFailed')));
        }
      } catch (e) {
        cancelKiroSso();
        toastError(t('login.connectError'));
      }
    }, interval * 1000);
  }

  function cancelKiroSso() {
    if (kiroSsoPollTimer) { clearTimeout(kiroSsoPollTimer); kiroSsoPollTimer = null; }
    if (kiroSsoSession) {
      api('/auth/kiro-sso/cancel', {
        method: 'POST',
        body: JSON.stringify({ sessionId: kiroSsoSession })
      }).catch(function() {});
    }
    kiroSsoSession = '';
    showModal('add');
  }

  function updateLocalFields() {
    const p = $('localProvider').value;
    $('localClientGroup').classList.toggle('hidden', p === 'Google' || p === 'Github');
  }
  function loadLocalFile(input, targetId) {
    const file = input.files[0];
    if (!file) return;
    const r = new FileReader();
    r.onload = e => { $(targetId).value = e.target.result; };
    r.readAsText(file);
  }

  // Import handlers
  async function importApiKey() {
    const raw = ($('kiroApiKeyInput') && $('kiroApiKeyInput').value || '').trim();
    if (!raw) return toastWarning(t('apikey.missing'));
    let key = raw;
    let regionFromKey = '';
    if (raw.includes('|')) {
      const parts = raw.split('|');
      key = (parts[0] || '').trim();
      regionFromKey = (parts[1] || '').trim();
    }
    if (!key) return toastWarning(t('apikey.missing'));
    const region = regionFromKey || ($('kiroApiKeyRegion') && $('kiroApiKeyRegion').value.trim()) || 'us-east-1';
    const nickname = ($('kiroApiKeyNickname') && $('kiroApiKeyNickname').value.trim()) || '';
    const payload = {
      kiroApiKey: key,
      authMethod: 'api_key',
      region,
      nickname
    };
    try {
      const res = await api('/auth/credentials', { method: 'POST', body: JSON.stringify(payload) });
      const d = await res.json();
      if (d.success) {
        closeModal(); loadAccounts(); loadStats();
        toastPrimary(t('apikey.importSuccess') + ': ' + (d.account?.email || d.account?.id));
        autoRefreshNewAccount(d.account?.id);
      } else {
        toastError(t('common.failed') + ': ' + (d.error || ''));
      }
    } catch (e) {
      toastError(t('common.failed') + ': ' + (e.message || e));
    }
  }
  async function importLocalKiro() {
    const provider = $('localProvider').value;
    const tokenJson = $('localTokenJson').value.trim();
    const clientJson = $('localClientJson').value.trim();
    const isSocial = provider === 'Google' || provider === 'Github';
    if (!tokenJson) return toastWarning(t('local.tokenMissing'));
    let tokenData, clientData;
    try { tokenData = JSON.parse(tokenJson); } catch { return toastWarning(t('local.tokenInvalid')); }
    if (!tokenData.refreshToken) return toastWarning(t('local.refreshTokenMissing'));
    if (!isSocial) {
      if (!clientJson) return toastWarning(t('local.clientMissing'));
      try { clientData = JSON.parse(clientJson); } catch { return toastWarning(t('local.clientInvalid')); }
      if (!clientData.clientId || !clientData.clientSecret) return toastWarning(t('local.clientSecretMissing'));
    }
    const authMethod = clientData ? 'idc' : 'social';
    const payload = {
      refreshToken: tokenData.refreshToken,
      accessToken: tokenData.accessToken || '',
      clientId: clientData?.clientId || '',
      clientSecret: clientData?.clientSecret || '',
      region: tokenData.region || '',
      authMethod, provider
    };
    const res = await api('/auth/credentials', { method: 'POST', body: JSON.stringify(payload) });
    const d = await res.json();
    if (d.success) {
      closeModal(); loadAccounts(); loadStats();
      toastPrimary(t('local.importSuccess') + ': ' + (d.account?.email || d.account?.id));
      autoRefreshNewAccount(d.account?.id);
    } else toastError(t('common.failed') + ': ' + (d.error || ''));
  }
  async function importCredentials() {
    const raw = $('credJson').value.trim();
    if (!raw) { toastWarning(t('credentials.jsonError')); return; }
    let items;
    let skipped = 0;
    try {
      const json = JSON.parse(raw);
      const source = json.accounts && Array.isArray(json.accounts)
        ? json.accounts
        : (Array.isArray(json) ? json : [json]);
      items = source.map(normalizeCredentialRecord);
    } catch {
      const parsed = parseLineCredentials(raw);
      items = parsed.items;
      skipped = parsed.skipped;
      if (items.length === 0 && skipped === 0) {
        toastWarning(t('credentials.jsonError'));
        return;
      }
      if (items.length === 0) {
        toastWarning(t('credentials.lineParseAllSkipped', skipped));
        return;
      }
    }
    let ok = 0, fail = 0, newIds = [];
    for (const item of items) {
      const rawMethod = String(item.authMethod || '').trim();
      const rawProvider = String(item.provider || '').trim();
      const methodKey = rawMethod.toLowerCase();
      const providerKey = rawProvider.toLowerCase();
      const kiroApiKey = String(item.kiroApiKey || '').trim();
      const isApiKey = Boolean(kiroApiKey) || methodKey === 'api_key' || methodKey === 'apikey' ||
        (!item.refreshToken && String(item.accessToken || '').trim().startsWith('ksk_'));
      if (!isApiKey && !item.refreshToken) { fail++; continue; }
      if (isApiKey) {
        const payload = {
          id: item.id || '',
          email: item.email || '',
          userId: item.userId || '',
          nickname: item.nickname || '',
          kiroApiKey: kiroApiKey || item.accessToken || '',
          authMethod: 'api_key',
          provider: rawProvider || 'APIKey',
          region: item.region || 'us-east-1'
        };
        try {
          const res = await api('/auth/credentials', { method: 'POST', body: JSON.stringify(payload) });
          const d = await res.json();
          if (d.success) { ok++; if (d.account?.id) newIds.push(d.account.id); }
          else fail++;
        } catch { fail++; }
        continue;
      }
      const externalAliases = [
        'external_idp', 'external-idp', 'external', 'microsoft', 'm365', 'office365',
        'azure', 'azuread', 'azure-ad', 'azure_ad', 'entra', 'entra-id'
      ];
      const isExternalIdp = externalAliases.includes(methodKey) ||
        externalAliases.includes(providerKey) ||
        Boolean(item.tokenEndpoint || item.issuerUrl);
      let authMethod;
      if (isExternalIdp) authMethod = 'external_idp';
      else if (item.clientId && item.clientSecret) authMethod = 'idc';
      else if (methodKey === 'idc') authMethod = 'idc';
      else if (methodKey === 'social' || methodKey === 'google' || methodKey === 'github') authMethod = 'social';
      else authMethod = methodKey ? 'social' : '';
      let provider = isExternalIdp ? 'AzureAD' : rawProvider;
      if (!provider && authMethod === 'social') provider = 'Google';
      if (!provider && authMethod === 'idc') provider = 'BuilderId';
      const payload = {
        id: item.id || '',
        email: item.email || '',
        userId: item.userId || '',
        nickname: item.nickname || '',
        profileArn: item.profileArn || '',
        refreshToken: item.refreshToken,
        accessToken: item.accessToken || '',
        clientId: item.clientId || '',
        clientSecret: item.clientSecret || '',
        authMethod, provider,
        region: item.region || (isExternalIdp ? '' : 'us-east-1'),
        tokenEndpoint: item.tokenEndpoint || '',
        issuerUrl: item.issuerUrl || '',
        scopes: item.scopes || '',
        // Kiro Hosted SSO ("Your organization") carries these three; upstream's
        // Microsoft SSO flow does not. Dropping them makes a re-imported Entra
        // account come back as social and fail with 401 Bad credentials, so they
        // are forwarded alongside upstream's fields rather than replaced by them.
        idpClientId: item.idpClientId || '',
        loginHint: item.loginHint || '',
        idpTokenEndpoint: item.idpTokenEndpoint || ''
      };
      try {
        const res = await api('/auth/credentials', { method: 'POST', body: JSON.stringify(payload) });
        const d = await res.json();
        if (d.success) { ok++; if (d.account?.id) newIds.push(d.account.id); }
        else fail++;
      } catch { fail++; }
    }
    closeModal(); loadAccounts(); loadStats();
    let msg = t('sso.importSuccess', ok);
    if (fail > 0) msg += t('sso.importPartial', fail);
    if (skipped > 0) msg += t('credentials.lineParseSkipped', skipped);
    toastPrimary(msg, { duration: 5200 });
    newIds.forEach(autoRefreshNewAccount);
  }
  function normalizeCredentialRecord(record) {
    const source = record && typeof record === 'object' ? record : {};
    const credentials = source.credentials && typeof source.credentials === 'object'
      ? source.credentials
      : {};
    const value = key => Object.prototype.hasOwnProperty.call(credentials, key)
      ? credentials[key]
      : source[key];
    return {
      id: value('id'),
      email: value('email'),
      userId: value('userId'),
      nickname: value('nickname'),
      profileArn: value('profileArn'),
      accessToken: value('accessToken'),
      refreshToken: value('refreshToken'),
      kiroApiKey: value('kiroApiKey'),
      clientId: value('clientId'),
      clientSecret: value('clientSecret'),
      authMethod: value('authMethod'),
      provider: value('provider') || source.idp,
      region: value('region'),
      tokenEndpoint: value('tokenEndpoint'),
      issuerUrl: value('issuerUrl'),
      scopes: value('scopes'),
      // Kiro Hosted SSO fields. Without them a re-imported Entra account loses
      // its IdP identity and comes back as social (401 Bad credentials).
      idpClientId: value('idpClientId'),
      loginHint: value('loginHint'),
      idpTokenEndpoint: value('idpTokenEndpoint'),
      expiresAt: value('expiresAt')
    };
  }
  function parseLineCredentials(text) {
    const items = [];
    let skipped = 0;
    for (const line of text.split(/\r?\n/)) {
      const trimmed = line.trim();
      if (!trimmed) continue;
      let parts;
      if (trimmed.includes('----')) {
        parts = trimmed.split('----').map(s => s.trim());
      } else if (trimmed.includes('\t')) {
        parts = trimmed.split(/\t+/).map(s => s.trim());
      } else {
        parts = trimmed.split(/\s+/).map(s => s.trim());
      }
      if (parts.length < 5) { skipped++; continue; }
      const refreshToken = parts[2];
      if (!refreshToken) { skipped++; continue; }
      items.push({
        refreshToken,
        clientId: parts[3],
        clientSecret: parts[4],
      });
    }
    return { items, skipped };
  }
  async function importFromCookie() {
    const refreshToken = $('cookieRefreshToken').value.trim();
    if (!refreshToken) return toastWarning(t('cookie.refreshTokenMissing'));
    const provider = $('cookieProvider').value;
    const payload = { refreshToken, accessToken: '', clientId: '', clientSecret: '', authMethod: 'social', provider };
    const res = await api('/auth/credentials', { method: 'POST', body: JSON.stringify(payload) });
    const d = await res.json();
    if (d.success) {
      closeModal(); loadAccounts(); loadStats();
      toastPrimary(t('cookie.importSuccess') + ': ' + (d.account?.email || d.account?.id));
      autoRefreshNewAccount(d.account?.id);
    } else toastError(t('common.failed') + ': ' + (d.error || ''));
  }
  async function importApiKey() {
    const key = $('apikeyInput').value.trim();
    if (!key) return toastWarning(t('apikey.keyRequired'));
    const payload = {
      authMethod: 'api_key',
      kiroApiKey: key,
      nickname: $('apikeyNickname').value.trim() || '',
      region: $('apikeyApiRegion').value.trim() || 'us-east-1',
      authRegion: $('apikeyAuthRegion').value.trim() || 'us-east-1',
      apiRegion: $('apikeyApiRegion').value.trim() || 'us-east-1',
      enabled: true
    };
    const res = await api('/auth/credentials', { method: 'POST', body: JSON.stringify(payload) });
    const d = await res.json();
    if (d.success) {
      closeModal(); loadAccounts(); loadStats();
      toastPrimary(t('apikey.success') + ': ' + (d.account?.email || d.account?.id));
      autoRefreshNewAccount(d.account?.id);
    } else toastError(t('common.failed') + ': ' + (d.error || ''));
  }
  async function importApiKeysBatch() {
    const raw = $('apikeyBatchList').value.trim();
    if (!raw) { toastWarning(t('apikeyBatch.listRequired')); return; }
    const region = $('apikeyBatchRegion').value.trim() || 'us-east-1';
    const btn = $('importApikeyBatchBtn');
    btn.disabled = true;
    const dismiss = toast(t('apikeyBatch.processing'), 'info', { duration: 0 });
    try {
      const res = await api('/auth/apikeys-batch', {
        method: 'POST',
        body: JSON.stringify({ keys: raw, region, authRegion: region, apiRegion: region })
      });
      const d = await res.json();
      dismiss();
      if (!d.success) {
        toast(t('common.failed') + ': ' + (d.error || ''), 'error');
        return;
      }
      renderApiKeyBatchResults(d);
      toast(t('apikeyBatch.summary', d.imported || 0, d.skipped || 0, d.total || 0),
        (d.imported > 0) ? 'success' : 'warning');
      loadAccounts(); loadStats();
    } catch (e) {
      dismiss();
      toast(t('common.failed'), 'error');
    } finally {
      btn.disabled = false;
    }
  }
  function renderApiKeyBatchResults(d) {
    const box = $('apikeyBatchResults');
    if (!box) return;
    const rows = (d.results || []).map(r => {
      let status, cls;
      if (r.skipped) { status = '⊘ ' + t('apikeyBatch.skipped'); cls = 'warning-text'; }
      else if (r.error && !r.imported) { status = '✗ ' + r.error; cls = 'error-text'; }
      else if (r.imported) {
        const credit = r.infoOk
          ? (formatCredit(r.usageCurrent) + ' / ' + formatCredit(r.usageLimit))
          : t('apikeyBatch.infoUnavailable');
        const email = r.email ? ' ' + escapeHtml(r.email) : '';
        status = '✓ ' + escapeHtml(credit) + email;
        cls = 'success-text';
      } else { status = '✗'; cls = 'error-text'; }
      return '<div class="test-log-line"><span class="font-mono text-xs">' + escapeHtml(r.maskedKey || '') +
        '</span> <span class="' + cls + '">' + status + '</span></div>';
    }).join('');
    box.innerHTML = rows || '<p class="help-block">' + escapeHtml(t('apikeyBatch.noResults')) + '</p>';
  }
  function formatCredit(n) {
    if (typeof n !== 'number' || !isFinite(n)) return '0';
    if (Math.abs(n) >= 999.95) return formatNum(Math.round(n));
    return Number.isInteger(n) ? String(n) : n.toFixed(1);
  }
  async function importSsoToken() {
    const res = await api('/auth/sso-token', {
      method: 'POST', body: JSON.stringify({
        bearerToken: $('ssoToken').value,
        region: $('ssoRegion').value
      })
    });
    const d = await res.json();
    if (d.success) {
      closeModal(); loadAccounts(); loadStats();
      const count = d.accounts?.length || 0;
      const errs = d.errors?.length || 0;
      let msg = t('sso.importSuccess', count);
      if (errs > 0) msg += t('sso.importPartial', errs);
      toastPrimary(msg, { duration: 5200 });
      if (d.accounts) d.accounts.forEach(a => autoRefreshNewAccount(a.id));
    } else toastError(t('common.failed') + ': ' + (d.error || ''));
  }
  async function startBuilderIdLogin() {
    const region = $('builderIdRegion').value || 'us-east-1';
    const res = await api('/auth/builderid/start', { method: 'POST', body: JSON.stringify({ region }) });
    const d = await res.json();
    if (d.sessionId) {
      builderIdSession = d.sessionId;
      $('builderIdUserCode').textContent = d.userCode;
      $('builderIdVerifyUrl').textContent = d.verificationUri;
      $('builderIdStep1').classList.add('hidden');
      $('builderIdStep2').classList.remove('hidden');
      $('builderIdOpenBtn').addEventListener('click', () => window.open($('builderIdVerifyUrl').textContent, '_blank'));
      $('builderIdCopyBtn').addEventListener('click', async () => {
        await copyText($('builderIdVerifyUrl').textContent);
        toast(t('common.copied'), 'primary');
      });
      $('builderIdCancelBtn').addEventListener('click', cancelBuilderIdLogin);
      pollBuilderIdAuth(d.interval || 5);
    } else toastError(t('common.failed') + ': ' + (d.error || ''));
  }
  function pollBuilderIdAuth(interval) {
    builderIdPollTimer = setTimeout(async () => {
      try {
        const res = await api('/auth/builderid/poll', { method: 'POST', body: JSON.stringify({ sessionId: builderIdSession }) });
        const d = await res.json();
        if (d.completed) {
          closeModal(); loadAccounts(); loadStats();
          toastPrimary(t('builderid.success') + ': ' + (d.account?.email || d.account?.id));
          autoRefreshNewAccount(d.account?.id);
        } else if (d.success && !d.completed) {
          $('builderIdStatus').textContent = t('builderid.waiting');
          pollBuilderIdAuth(d.interval || interval);
        } else {
          toastError(t('common.failed') + ': ' + (d.error || ''));
          cancelBuilderIdLogin();
        }
      } catch (e) {
        // Server restarted / network dropped mid-poll: surface it and reset the
        // modal instead of leaving the poll loop dead and the UI stuck on
        // "waiting" with no way out.
        toastError(t('login.connectError'));
        cancelBuilderIdLogin();
      }
    }, interval * 1000);
  }
  function cancelBuilderIdLogin() {
    if (builderIdPollTimer) { clearTimeout(builderIdPollTimer); builderIdPollTimer = null; }
    builderIdSession = '';
    showModal('add');
  }
  async function startIamSso() {
    // Wrap the whole flow: a dropped connection mid-request must surface an
    // error and re-enable the button, not throw uncaught and leave it stuck.
    try {
      if (iamSession) {
        const res = await api('/auth/iam-sso/complete', {
          method: 'POST', body: JSON.stringify({
            sessionId: iamSession, callbackUrl: $('iamCallback').value
          })
        });
        const d = await res.json();
        if (d.success) {
          closeModal(); loadAccounts(); loadStats();
          toastPrimary(t('builderid.success') + ': ' + (d.account?.email || d.account?.id));
          autoRefreshNewAccount(d.account?.id);
        } else toastError(t('common.failed') + ': ' + (d.error || ''));
      } else {
        const res = await api('/auth/iam-sso/start', {
          method: 'POST', body: JSON.stringify({
            startUrl: $('iamStartUrl').value, region: $('iamRegion').value
          })
        });
        const d = await res.json();
        if (d.authorizeUrl) {
          iamSession = d.sessionId;
          $('iamAuthUrl').textContent = d.authorizeUrl;
          $('iamStep2').classList.remove('hidden');
          $('iamBtn').textContent = t('iam.complete');
          $('iamOpenBtn').addEventListener('click', () => window.open($('iamAuthUrl').textContent, '_blank'));
          $('iamCopyBtn').addEventListener('click', async () => {
            await copyText($('iamAuthUrl').textContent);
            toast(t('common.copied'), 'primary');
          });
        } else toastError(t('common.failed') + ': ' + (d.error || ''));
      }
    } catch (e) {
      toastError(t('login.connectError'));
    }
  }
  function cancelMicrosoftServerSession(sessionId, selectionId) {
    if (!sessionId && !selectionId) return;
    api('/auth/microsoft-sso/cancel', {
      method: 'POST',
      body: JSON.stringify({
        sessionId: sessionId || '',
        selectionId: selectionId || ''
      })
    }).catch(() => {});
  }
  function resetMicrosoftFlow(notifyServer) {
    const sessionId = microsoftSession;
    const selectionId = microsoftSelectionId;
    microsoftGeneration++;
    microsoftSession = '';
    microsoftSelectionId = '';
    microsoftStage = 'kiro';
    microsoftAuthorizeUrl = '';
    microsoftProfiles = [];
    microsoftSelectedProfileArn = '';
    microsoftBusy = false;
    if (notifyServer) cancelMicrosoftServerSession(sessionId, selectionId);
  }
  function syncMicrosoftBusyUI() {
    const loginAction = $('microsoftBtn');
    if (loginAction) {
      loginAction.disabled = microsoftBusy;
      loginAction.textContent = microsoftBusy
        ? t('microsoft.processing')
        : (microsoftAuthorizeUrl ? t('microsoft.complete') : t('microsoft.start'));
    }
    const profileAction = $('microsoftSelectProfileBtn');
    if (profileAction) {
      profileAction.disabled = microsoftBusy;
      profileAction.textContent = microsoftBusy ? t('microsoft.processing') : t('microsoft.selectProfile');
    }
    qsa('[data-microsoft-back]', $('modalBody')).forEach(button => {
      button.disabled = microsoftBusy;
    });
  }
  async function startMicrosoftLogin() {
    if (microsoftBusy) return;
    microsoftBusy = true;
    syncMicrosoftBusyUI();
    const generation = microsoftGeneration;
    try {
      const res = await api('/auth/microsoft-sso/start', {
        method: 'POST',
        body: JSON.stringify({})
      });
      const d = await res.json().catch(() => ({}));
      if (generation !== microsoftGeneration) {
        cancelMicrosoftServerSession(d.sessionId || '', d.selectionId || '');
        return;
      }
      if (!res.ok || !d.sessionId || !d.authorizeUrl) {
        toastError(t('common.failed') + ': ' + (d.error || res.statusText || ''));
        return;
      }
      microsoftSession = d.sessionId;
      microsoftAuthorizeUrl = d.authorizeUrl;
      microsoftStage = 'kiro';
      microsoftBusy = false;
      renderMicrosoftModal();
    } catch (e) {
      if (generation === microsoftGeneration) {
        toastError(t('common.failed') + ': ' + (e.message || ''));
      }
    } finally {
      if (generation === microsoftGeneration && microsoftBusy) {
        microsoftBusy = false;
        syncMicrosoftBusyUI();
      }
    }
  }
  async function completeMicrosoftLogin() {
    if (microsoftBusy) return;
    const callback = ($('microsoftCallback')?.value || '').trim();
    if (!callback) {
      toastWarning(t('microsoft.callbackRequired'));
      $('microsoftCallback')?.focus();
      return;
    }
    microsoftBusy = true;
    syncMicrosoftBusyUI();
    const generation = microsoftGeneration;
    const sessionId = microsoftSession;
    try {
      const res = await api('/auth/microsoft-sso/complete', {
        method: 'POST',
        body: JSON.stringify({
          sessionId: microsoftSession,
          callbackUrl: callback
        })
      });
      const d = await res.json().catch(() => ({}));
      if (generation !== microsoftGeneration) {
        cancelMicrosoftServerSession(sessionId, d.selectionId || '');
        return;
      }
      if (!res.ok || d.error) {
        toastError(t('common.failed') + ': ' + (d.error || res.statusText || ''));
        return;
      }
      if (d.requiresProfileSelection && d.selectionId && Array.isArray(d.profiles) && d.profiles.length) {
        microsoftSelectionId = d.selectionId;
        microsoftProfiles = d.profiles;
        microsoftSelectedProfileArn = String(d.profiles[0]?.arn || '');
        microsoftBusy = false;
        renderMicrosoftModal();
        return;
      }
      if (d.account) {
        finishMicrosoftLogin(d.account, d.warning);
        return;
      }
      if (d.stage === 'microsoft' && d.authorizeUrl) {
        microsoftStage = 'microsoft';
        microsoftAuthorizeUrl = d.authorizeUrl;
        microsoftBusy = false;
        renderMicrosoftModal();
        return;
      }
      toastError(t('common.failed') + ': ' + (d.error || t('microsoft.invalidResponse')));
    } catch (e) {
      if (generation === microsoftGeneration) {
        toastError(t('common.failed') + ': ' + (e.message || ''));
      }
    } finally {
      if (generation === microsoftGeneration && microsoftBusy) {
        microsoftBusy = false;
        syncMicrosoftBusyUI();
      }
    }
  }
  async function selectMicrosoftProfile() {
    if (microsoftBusy) return;
    const selected = qsa('input[name="microsoftProfile"]:checked', $('modalBody'))[0];
    const profileArn = (selected?.value || microsoftSelectedProfileArn || '').trim();
    if (!profileArn) {
      toastWarning(t('microsoft.profileRequired'));
      return;
    }
    microsoftBusy = true;
    syncMicrosoftBusyUI();
    const generation = microsoftGeneration;
    try {
      const res = await api('/auth/microsoft-sso/select-profile', {
        method: 'POST',
        body: JSON.stringify({
          selectionId: microsoftSelectionId,
          profileArn
        })
      });
      const d = await res.json().catch(() => ({}));
      if (generation !== microsoftGeneration) return;
      if (!res.ok || !d.account) {
        toastError(t('common.failed') + ': ' + (d.error || res.statusText || ''));
        return;
      }
      finishMicrosoftLogin(d.account, d.warning);
    } catch (e) {
      if (generation === microsoftGeneration) {
        toastError(t('common.failed') + ': ' + (e.message || ''));
      }
    } finally {
      if (generation === microsoftGeneration && microsoftBusy) {
        microsoftBusy = false;
        syncMicrosoftBusyUI();
      }
    }
  }
  function finishMicrosoftLogin(account, warning) {
    resetMicrosoftFlow(false);
    closeModal();
    loadAccounts();
    loadStats();
    toastPrimary(t('microsoft.success') + ': ' + (account?.email || account?.id || ''));
    if (warning) toastWarning(String(warning));
    autoRefreshNewAccount(account?.id);
  }
  async function autoRefreshNewAccount(id) {
    if (!id) return;
    try { await api('/accounts/' + id + '/refresh', { method: 'POST' }); } catch (e) { }
    loadAccounts();
  }

  // Export modal
  function showExportModal() {
    if (!accountsData.length) return toastWarning(t('accounts.empty'));
    exportSelectedIds = new Set(accountsData.map(a => a.id));
    renderExportModal();
    openDialog('exportModal');
  }
  function closeExportModal() { closeDialog('exportModal'); }
  function renderExportModal() {
    const body = $('exportBody');
    const all = exportSelectedIds.size === accountsData.length;
    body.innerHTML =
      '<div class="flex items-center justify-between mb-3">' +
      '<span class="text-sm muted-text">' + escapeHtml(t('export.selected', exportSelectedIds.size)) + '</span>' +
      '<button class="btn btn-sm btn-outline" id="exportToggleAllBtn" type="button">' + escapeHtml(all ? t('export.deselectAll') : t('export.selectAll')) + '</button>' +
      '</div>' +
      '<div class="export-list">' +
      accountsData.map(a => {
        const checked = exportSelectedIds.has(a.id);
        return '<label class="export-row' + (checked ? ' selected' : '') + '">' +
          '<input type="checkbox" ' + (checked ? 'checked' : '') + ' data-export-toggle="' + escapeAttr(a.id) + '" />' +
          '<div class="export-row-text">' +
          '<div class="export-row-email">' + escapeHtml(getDisplayEmail(a.email, a.id)) + '</div>' +
          '<div class="export-row-meta">' + escapeHtml(formatAuthMethod(a.provider || a.authMethod)) + ' · ' + escapeHtml(formatSubscriptionLabel(a.subscriptionType)) + '</div>' +
          '</div>' +
          '</label>';
      }).join('') +
      '</div>' +
      '<div id="exportJsonPreview" class="hidden mb-3"><textarea id="exportJsonText" readonly class="font-mono"></textarea></div>' +
      '<div class="modal-footer">' +
      '<button class="btn btn-secondary" id="exportCloseBtn" type="button">' + escapeHtml(t('common.cancel')) + '</button>' +
      '<button class="btn btn-outline" id="exportShowJsonBtn" type="button">' + escapeHtml(t('export.showJson')) + '</button>' +
      '<button class="btn btn-outline" id="exportCopyJsonBtn" type="button">' + escapeHtml(t('export.copyJson')) + '</button>' +
      '<button class="btn btn-primary" id="exportDownloadBtn" type="button">' + escapeHtml(t('export.downloadJson')) + '</button>' +
      '</div>';
    $('exportToggleAllBtn').addEventListener('click', () => {
      if (exportSelectedIds.size === accountsData.length) exportSelectedIds.clear();
      else exportSelectedIds = new Set(accountsData.map(a => a.id));
      renderExportModal();
    });
    $('exportCloseBtn').addEventListener('click', closeExportModal);
    $('exportShowJsonBtn').addEventListener('click', exportShowJson);
    $('exportCopyJsonBtn').addEventListener('click', exportCopyJson);
    $('exportDownloadBtn').addEventListener('click', exportDownloadJson);
    qsa('[data-export-toggle]', body).forEach(cb => cb.addEventListener('change', e => {
      const id = e.target.dataset.exportToggle;
      if (exportSelectedIds.has(id)) exportSelectedIds.delete(id);
      else exportSelectedIds.add(id);
      renderExportModal();
    }));
  }
  async function getExportData() {
    if (exportSelectedIds.size === 0) { toastWarning(t('export.noSelection')); return null; }
    const res = await api('/export', { method: 'POST', body: JSON.stringify({ ids: Array.from(exportSelectedIds) }) });
    if (!res.ok) {
      const err = await res.json().catch(() => ({}));
      toastError(t('common.failed') + ': ' + (err.error || t('common.unknownError')));
      return null;
    }
    return res.json();
  }
  async function exportShowJson() {
    const data = await getExportData();
    if (!data) return;
    $('exportJsonPreview').classList.remove('hidden');
    $('exportJsonText').value = JSON.stringify(data, null, 2);
  }
  async function exportCopyJson() {
    if (exportSelectedIds.size === 0) { toastWarning(t('export.noSelection')); return; }
    const jsonPromise = getExportData().then(data => {
      if (!data) throw new Error('no-data');
      const filtered = (data.accounts || []).map(credentialImportPayloadFromExportAccount);
      return JSON.stringify(filtered, null, 2);
    });
    try {
      await copyText(jsonPromise);
      toast(t('export.copied'), 'primary');
    } catch (e) {
      if (e && e.message !== 'no-data') toastError(t('common.failed'));
    }
  }
  async function exportDownloadJson() {
    const data = await getExportData();
    if (!data) return;
    downloadJson('kiro-accounts-' + todayStamp() + '.json', data);
  }

  // Version and update
  function renderVersionBadge() {
    const badge = $('versionBadge');
    if (badge && currentVersion) badge.textContent = currentVersion.replace(/^v/i, '');
  }
  async function loadVersion() {
    try {
      const res = await api('/version');
      const d = await res.json();
      currentVersion = d.version || '';
      renderVersionBadge();
    } catch (e) { }
  }
  function compareVersions(a, b) {
    const pa = a.split('.').map(Number);
    const pb = b.split('.').map(Number);
    for (let i = 0; i < Math.max(pa.length, pb.length); i++) {
      const na = pa[i] || 0, nb = pb[i] || 0;
      if (na > nb) return 1;
      if (na < nb) return -1;
    }
    return 0;
  }
  function setUpdateButtonLoading(loading) {
    const btn = $('checkUpdateBtn');
    if (!btn) return;
    btn.disabled = loading;
    if (loading) btn.setAttribute('aria-busy', 'true');
    else btn.removeAttribute('aria-busy');
    const label = btn.querySelector('[data-update-label]');
    const icon = btn.querySelector('i');
    if (label) label.textContent = t(loading ? 'update.checking' : 'update.check');
    if (icon) icon.classList.toggle('fa-spin', loading);
  }
  async function checkUpdate(manual) {
    if (manual) setUpdateButtonLoading(true);
    try {
      if (!currentVersion) await loadVersion();
      const current = currentVersion.replace(/^v/i, '');
      if (!current) throw new Error('Current version missing');
      const res = await fetch('https://raw.githubusercontent.com/Quorinex/Kiro-Go/main/version.json?t=' + Date.now());
      if (!res.ok) throw new Error('Fetch failed');
      const d = await res.json();
      const latest = (d.version || '').replace(/^v/i, '');
      if (!latest) throw new Error('Latest version missing');
      if (latest && latest !== current && compareVersions(latest, current) > 0) {
        if (manual) showUpdateModal(latest, d.download, d.changelog);
        else showUpdateToast('available', current, latest);
      } else if (manual) {
        showUpdateToast('current', current, latest || current);
      }
    } catch (e) {
      if (manual) showUpdateToast('error', '', '');
    } finally {
      if (manual) setUpdateButtonLoading(false);
    }
  }
  function showUpdateToast(status, current, latest) {
    if (status === 'available') {
      toast(t('update.availableToast') + (latest ? ': ' + latest : ''), 'warning', {
        icon: 'fa-solid fa-arrow-up',
        duration: 5200,
        onClick: function () { checkUpdate(true); }
      });
      return;
    }
    if (status === 'current') {
      toast(t('update.noUpdatesToast'), 'success', {
        icon: 'fa-solid fa-circle-check',
        duration: 3600
      });
      return;
    }
    toast(t('update.checkFailed'), 'error', {
      icon: 'fa-solid fa-triangle-exclamation',
      duration: 4200
    });
  }
  function showUpdateModal(version, url, changelog) {
    const current = currentVersion.replace(/^v/i, '');
    $('updateBody').innerHTML =
      '<div class="update-shell">' +
      '<div class="update-hero">' +
      '<div class="update-result-icon update-result-info"><i class="fa-solid fa-arrow-up"></i></div>' +
      '<div>' +
      '<h3 class="update-hero-title">' + escapeHtml(t('update.newVersion')) + '</h3>' +
      '<p class="update-hero-copy">' + escapeHtml(t('update.newVersionMessage')) + '</p>' +
      '</div>' +
      '</div>' +
      '<div class="update-version-grid">' +
      '<div class="update-version-card update-version-card-current"><p class="update-version-label">' + escapeHtml(t('update.current')) + '</p><p class="update-version-value update-version-value-current">' + escapeHtml(current) + '</p></div>' +
      '<div class="update-version-card update-version-card-latest"><p class="update-version-label">' + escapeHtml(t('update.latest')) + '</p><p class="update-version-value update-version-value-success">' + escapeHtml(version) + '</p></div>' +
      '</div>' +
      (changelog ? '<div class="update-notes"><p class="update-notes-title">' + escapeHtml(t('update.changelog')) + '</p><p class="update-notes-body">' + escapeHtml(changelog) + '</p></div>' : '') +
      '<div class="update-actions"><a href="' + escapeAttr(url) + '" target="_blank" rel="noopener" class="btn btn-primary">' + escapeHtml(t('update.goDownload')) + '</a></div>' +
      '</div>';
    openDialog('updateModal');
  }
  function showUpdateStatusModal(status, title, message, latest) {
    const current = currentVersion.replace(/^v/i, '');
    const isError = status === 'error';
    $('updateBody').innerHTML =
      '<div class="update-shell">' +
      '<div class="text-center mb-5">' +
      '<div class="update-result-icon update-status-icon update-result-' + (isError ? 'error' : 'success') + '">' +
      '<i class="fa-solid ' + (isError ? 'fa-triangle-exclamation' : 'fa-circle-check') + '"></i>' +
      '</div>' +
      '<p class="text-base font-semibold ' + (isError ? 'danger-text' : 'success-text') + '">' + escapeHtml(title) + '</p>' +
      '<p class="text-sm mt-2 muted-text">' + escapeHtml(message) + '</p>' +
      '</div>' +
      '<div class="update-version-grid">' +
      '<div class="update-version-card update-version-card-current"><p class="update-version-label">' + escapeHtml(t('update.current')) + '</p><p class="update-version-value update-version-value-current">' + escapeHtml(current || '-') + '</p></div>' +
      '<div class="update-version-card' + (!isError ? ' update-version-card-latest' : '') + '"><p class="update-version-label">' + escapeHtml(t('update.latest')) + '</p><p class="update-version-value' + (!isError ? ' update-version-value-success' : '') + '">' + escapeHtml(latest || '-') + '</p></div>' +
      '</div>' +
      '</div>';
    openDialog('updateModal');
  }
  function closeUpdateModal() { closeDialog('updateModal'); }

  // Console (realtime logs)
  let consoleSource = null;
  let consolePaused = false;
  let consoleAutoscroll = true;
  let consoleFilter = 'all';
  let consoleQueue = [];
  let consoleRafScheduled = false;
  const CONSOLE_MAX_LINES = 2000;
  const consoleLevelRank = { debug: 0, info: 1, warn: 2, error: 3 };
  // Older server builds prefixed each line with "LEVEL  YYYY/MM/DD HH:MM:SS ";
  // strip it so the web console doesn't render the level/timestamp twice.
  const consolePrefixRe = /^(?:DEBUG|INFO|WARN|ERROR)\s+\d{4}\/\d{2}\/\d{2} \d{2}:\d{2}:\d{2}\s+/;

  function consoleSetStatus(state) {
    const el = $('consoleStatus');
    const txt = $('consoleStatusText');
    if (!el || !txt) return;
    el.dataset.state = state;
    txt.textContent = t('console.' + state);
  }

  function consoleBuildLine(entry) {
    const level = entry.level || 'info';
    const line = document.createElement('div');
    line.className = 'console-line console-' + level;
    line.dataset.level = level;
    const ts = new Date(entry.ts || Date.now());
    const hh = String(ts.getHours()).padStart(2, '0');
    const mm = String(ts.getMinutes()).padStart(2, '0');
    const ss = String(ts.getSeconds()).padStart(2, '0');

    const tsEl = document.createElement('span');
    tsEl.className = 'console-ts';
    tsEl.textContent = hh + ':' + mm + ':' + ss;
    const badgeEl = document.createElement('span');
    badgeEl.className = 'console-badge';
    badgeEl.textContent = level.toUpperCase();
    const textEl = document.createElement('span');
    textEl.className = 'console-text';
    textEl.textContent = String(entry.text || '').replace(consolePrefixRe, '');

    line.appendChild(tsEl);
    line.appendChild(badgeEl);
    line.appendChild(textEl);
    if (consoleFilter !== 'all' && consoleLevelRank[level] < consoleLevelRank[consoleFilter]) {
      line.classList.add('console-hidden');
    }
    return line;
  }

  // Coalesce bursts: queued entries are flushed to the DOM once per animation
  // frame via a single DocumentFragment, so render cost stays bounded (~60fps)
  // no matter how fast log lines arrive.
  function consoleFlushQueue() {
    consoleRafScheduled = false;
    const out = $('consoleOutput');
    if (!out) { consoleQueue.length = 0; return; }
    if (!consoleQueue.length) return;

    const batch = consoleQueue;
    consoleQueue = [];
    const frag = document.createDocumentFragment();
    for (let i = 0; i < batch.length; i++) frag.appendChild(consoleBuildLine(batch[i]));
    out.appendChild(frag);
    while (out.childElementCount > CONSOLE_MAX_LINES) out.removeChild(out.firstChild);
    if (consoleAutoscroll) out.scrollTop = out.scrollHeight;
  }

  function consoleAppend(entry) {
    consoleQueue.push(entry);
    if (consoleQueue.length > CONSOLE_MAX_LINES) {
      consoleQueue.splice(0, consoleQueue.length - CONSOLE_MAX_LINES);
    }
    if (!consoleRafScheduled) {
      consoleRafScheduled = true;
      requestAnimationFrame(consoleFlushQueue);
    }
  }

  function consoleApplyFilter() {
    qsa('.console-line', $('consoleOutput')).forEach(line => {
      const hide = consoleFilter !== 'all' && consoleLevelRank[line.dataset.level] < consoleLevelRank[consoleFilter];
      line.classList.toggle('console-hidden', hide);
    });
  }

  function openConsole() {
    if (consoleSource) return;
    const out = $('consoleOutput');
    if (out) out.innerHTML = '';
    consoleQueue.length = 0;
    consoleSetStatus('connecting');
    // Sync the active level selector.
    api('/logs/level').then(r => r.ok ? r.json() : null).then(d => {
      if (d && d.level) $('consoleLevel').value = d.level;
      refreshCustomSelects($('tabConsole'));
    }).catch(() => { });
    // EventSource authenticates via the admin_password cookie (no headers).
    const src = new EventSource('/admin/api/logs/stream');
    consoleSource = src;
    src.onopen = () => consoleSetStatus('connected');
    src.onmessage = ev => {
      if (consolePaused) return;
      let entry;
      try { entry = JSON.parse(ev.data); } catch (e) { return; }
      consoleAppend(entry);
    };
    src.onerror = () => {
      consoleSetStatus('connecting');
      // EventSource auto-reconnects; status flips back on the next onopen.
    };
  }

  function closeConsole() {
    if (consoleSource) {
      consoleSource.close();
      consoleSource = null;
    }
  }

  function bindConsoleEvents() {
    const levelSel = $('consoleLevel');
    if (levelSel) levelSel.addEventListener('change', async () => {
      try {
        const res = await api('/logs/level', { method: 'POST', body: JSON.stringify({ level: levelSel.value }) });
        if (res.ok) toastPrimary(t('console.levelChanged', levelSel.value));
        else toastError(t('common.failed'));
      } catch (e) { toastError(t('common.failed')); }
    });
    const filterSel = $('consoleFilter');
    if (filterSel) filterSel.addEventListener('change', () => {
      consoleFilter = filterSel.value;
      consoleApplyFilter();
    });
    const pauseBtn = $('consolePauseBtn');
    if (pauseBtn) pauseBtn.addEventListener('click', () => {
      consolePaused = !consolePaused;
      pauseBtn.dataset.active = String(consolePaused);
      pauseBtn.textContent = t(consolePaused ? 'console.resume' : 'console.pause');
    });
    const autoBtn = $('consoleAutoscrollBtn');
    if (autoBtn) autoBtn.addEventListener('click', () => {
      consoleAutoscroll = !consoleAutoscroll;
      autoBtn.dataset.active = String(consoleAutoscroll);
    });
    const clearBtn = $('consoleClearBtn');
    if (clearBtn) clearBtn.addEventListener('click', () => {
      consoleQueue.length = 0;
      const out = $('consoleOutput');
      if (out) out.innerHTML = '';
    });
  }

  // Floating scroll navigation — a single pill that scrolls either the window
  // (normal tabs) or the console output pane (console tab, which scrolls in its
  // own overflow container rather than the page).
  let scrollNavTarget = null; // null => page/window scrolling
  let scrollNavRaf = false;
  const SCROLL_NAV_THRESHOLD = 24;

  function scrollNavMetrics() {
    if (scrollNavTarget) {
      return {
        top: scrollNavTarget.scrollTop,
        max: scrollNavTarget.scrollHeight - scrollNavTarget.clientHeight,
      };
    }
    const el = document.scrollingElement || document.documentElement;
    return {
      top: window.scrollY || el.scrollTop || 0,
      max: el.scrollHeight - window.innerHeight,
    };
  }

  // Extra room at the bottom of the page while the pill shows (styles.css
  // body.scroll-nav-on), so it never covers the last row, a pager or a count.
  const SCROLL_NAV_ROOM = 64;

  function scrollNavUpdate() {
    scrollNavRaf = false;
    const nav = $('scrollNav');
    if (!nav) return;
    const { top, max } = scrollNavMetrics();
    // The room is not content: leave it out when deciding whether to scroll, or
    // the pill would keep itself visible on a page that otherwise fits.
    const room = !scrollNavTarget && document.body.classList.contains('scroll-nav-on') ? SCROLL_NAV_ROOM : 0;
    nav.hidden = $('mainPage').classList.contains('hidden') || max - room <= SCROLL_NAV_THRESHOLD;
    document.body.classList.toggle('scroll-nav-on', !nav.hidden && !scrollNavTarget);
    if (nav.hidden) return;
    const upBtn = nav.querySelector('[data-dir="up"]');
    const downBtn = nav.querySelector('[data-dir="down"]');
    if (upBtn) upBtn.disabled = top <= SCROLL_NAV_THRESHOLD;
    if (downBtn) downBtn.disabled = top >= max - SCROLL_NAV_THRESHOLD;
  }

  function scrollNavSchedule() {
    if (scrollNavRaf) return;
    scrollNavRaf = true;
    requestAnimationFrame(scrollNavUpdate);
  }

  function scrollNavSetTarget(el) {
    if (scrollNavTarget) scrollNavTarget.removeEventListener('scroll', scrollNavSchedule);
    scrollNavTarget = el || null;
    if (scrollNavTarget) scrollNavTarget.addEventListener('scroll', scrollNavSchedule, { passive: true });
    scrollNavSchedule();
  }

  function scrollNavTo(dir) {
    const { max } = scrollNavMetrics();
    const top = dir === 'up' ? 0 : max;
    (scrollNavTarget || window).scrollTo({ top, behavior: 'smooth' });
  }

  function initScrollNav() {
    const nav = $('scrollNav');
    if (!nav) return;
    nav.querySelectorAll('.scroll-nav-btn').forEach(btn => {
      btn.addEventListener('click', () => scrollNavTo(btn.dataset.dir));
    });
    window.addEventListener('scroll', scrollNavSchedule, { passive: true });
    window.addEventListener('resize', scrollNavSchedule);
    // Content height changes (rendering account cards, forwarding rows, console
    // log lines) don't fire scroll/resize, so observe the panes that grow.
    if (typeof ResizeObserver === 'function') {
      const ro = new ResizeObserver(scrollNavSchedule);
      const container = document.querySelector('.app-main > .container');
      if (container) ro.observe(container);
      const out = $('consoleOutput');
      if (out) ro.observe(out);
    }
    scrollNavSchedule();
  }

  // ===== Overview =====
  //
  // The default view: one read-only snapshot of the gateway for the selected
  // range, from GET /admin/api/overview. The page only formats. Every figure,
  // threshold and health state comes from the server, which also says where
  // each block's data begins. Two rules hold in every renderer below:
  //   null is "not measured" and reads as "—", never as 0;
  //   a block whose data starts after the range start says "Since …", so a short
  //   history never reads as a quiet period.
  // Each figure links to the page that owns its detail, carrying the range (and
  // the clicked row) as route params.

  const OV_RANGE_HOURS = [1, 6, 24, 168, 720];
  // Auto refresh while the page is open and the browser tab is visible.
  const OV_POLL_MS = 60000;
  const OV_KPIS = ['requests', 'tokens', 'credits', 'successRate', 'latencyP95', 'cacheRead'];
  const OV_METRICS = ['requests', 'tokens', 'money', 'errors'];
  const OV_TOP_BY = ['requests', 'tokens', 'credits', 'amount'];
  // The selected range: hours (0 = all time), or a frozen custom from/to that a
  // refresh asks for again instead of sliding with the clock.
  let ovRange = { hours: 24, from: 0, to: 0 };
  // The last good response and the range it was asked for. A failed refresh
  // keeps them on screen under an error line rather than blanking the page.
  let ovData = null;
  let ovDataRange = null;
  let ovError = '';
  let ovLoading = false;
  let ovSeq = 0;
  let ovTimer = 0;
  // View choices hide nothing, so they are remembered like the list sorts.
  let ovMetric = readListPref('kiro_ov_metric', OV_METRICS, 'requests');
  let ovMoney = readListPref('kiro_ov_money', ['credits', 'amount'], 'credits');
  let ovTopBy = readListPref('kiro_ov_top_by', OV_TOP_BY, 'requests');

  // ovNum keeps a finite number and turns anything else (null, missing, a
  // string from a malformed payload) into null, which renders as "—".
  function ovNum(v) {
    return typeof v === 'number' && isFinite(v) ? v : null;
  }
  function ovDash(v, fmt) {
    const n = ovNum(v);
    return n === null ? '—' : fmt(n);
  }
  function ovExact(v, fmt) {
    const n = ovNum(v);
    return n === null ? '' : fmt(n);
  }

  // ---- Money ----
  // An amount is compact like every other figure (formatNum's K/M/B/T), with
  // the currency symbol the UI language uses, on the side that language puts
  // it: "₫3.3M" in English, "3.3M ₫" in Vietnamese. The exact amount in the
  // tooltip is Intl's full currency format. A code Intl does not know is shown
  // as the code itself after the number.
  const ovCurrencyCache = new Map();
  function ovCurrencyParts(code) {
    const key = currentLang + ':' + code;
    if (ovCurrencyCache.has(key)) return ovCurrencyCache.get(key);
    let parts = { symbol: code, before: false, fmt: null };
    if (code) {
      try {
        const fmt = new Intl.NumberFormat(appLocale(), { style: 'currency', currency: code, currencyDisplay: 'narrowSymbol' });
        const p = fmt.formatToParts(1);
        const ci = p.findIndex(x => x.type === 'currency');
        const ni = p.findIndex(x => x.type === 'integer');
        if (ci >= 0) parts = { symbol: p[ci].value, before: ci < ni, fmt };
      } catch (e) { /* not an ISO 4217 code: the code itself labels the amount */ }
    }
    ovCurrencyCache.set(key, parts);
    return parts;
  }
  function ovMoneyExact(v, code) {
    const n = ovNum(v);
    if (n === null) return '—';
    const c = ovCurrencyParts(code || '');
    if (c.fmt) return c.fmt.format(n);
    return formatExact(n) + (code ? ' ' + code : '');
  }
  function ovMoneyCompact(v, code) {
    const n = ovNum(v);
    if (n === null) return '—';
    if (Math.abs(n) < 1000) return ovMoneyExact(n, code);
    const c = ovCurrencyParts(code || '');
    if (!c.symbol) return formatNum(n);
    return c.before ? c.symbol + formatNum(n) : formatNum(n) + ' ' + c.symbol;
  }
  function ovCurrency() {
    const cr = ovData && ovData.kpis && ovData.kpis.credits;
    return cr && typeof cr.currency === 'string' ? cr.currency : '';
  }

  // ---- Range and links ----
  function ovRangeLabel(r) {
    if (!r) return '';
    if (r.from && r.to) return fmtRangeLabel(r.from, r.to);
    return r.hours ? rangeLabel(r.hours) : t('stats.rangeAll');
  }
  function ovRangeQuery(r) {
    if (r.from && r.to) return { from: String(r.from), to: String(r.to) };
    return r.hours > 0 ? { hours: String(r.hours) } : {};
  }
  // ovLinkParams carries the range the data on screen was fetched for, plus
  // extra params. presetOnly drops a custom range for pages that offer only the
  // preset ranges (Top), which then keep their own range.
  function ovLinkParams(extra, presetOnly) {
    const r = ovDataRange || ovRange;
    const p = new URLSearchParams();
    if (r.from && r.to) {
      if (!presetOnly) { p.set('from', String(r.from)); p.set('to', String(r.to)); }
    } else {
      p.set('hours', String(r.hours || 0));
    }
    Object.keys(extra || {}).forEach(k => {
      const v = extra[k];
      if (v !== null && v !== undefined && v !== '') p.set(k, String(v));
    });
    return p;
  }

  // ovSinceAt returns when a block's data starts if that is later than the
  // selected range start, else 0. On all time the range has no start, so the
  // comparison is against where the gateway's logical data begins, and a
  // logical history with holes in it always says so.
  function ovSinceAt(from) {
    const at = ovNum(from);
    if (!ovData || at === null) return 0;
    const start = ovNum((ovData.range || {}).from);
    if (start !== null) return at > start ? at : 0;
    const lg = (ovData.coverage && ovData.coverage.logical) || {};
    if (lg.partial) return at;
    const lgFrom = ovNum(lg.from);
    return lgFrom !== null && at > lgFrom ? at : 0;
  }
  function ovSinceTag(at, textKey, hintKey) {
    const hint = t(hintKey, fwdFmtWhen(at));
    return '<span class="ov-since" title="' + escapeAttr(hint) + '">' +
      '<i class="fa-regular fa-clock" aria-hidden="true"></i>' + escapeHtml(t(textKey, fwdFmtSince(at))) +
      '<span class="sr-only"> — ' + escapeHtml(hint) + '</span></span>';
  }
  // ovSinceHtml is the note under a block whose data does not cover the range.
  // When the logical history has holes and the block starts where the last
  // hole ends, its figure still counts what was recorded before the hole: the
  // data is complete from there rather than starting there, and the note says
  // so. o.text / o.complete name other wordings; o.plain is for data the
  // logical history's holes do not cut (the outcome counters).
  function ovSinceHtml(from, o) {
    o = o || {};
    const at = ovSinceAt(from);
    if (!at) return '';
    const lg = (ovData.coverage && ovData.coverage.logical) || {};
    if (!o.plain && lg.partial && ovNum(lg.from) === at) {
      // The gap banner already says once where the data becomes complete, so
      // the blocks that share that start do not repeat it.
      if (!o.complete) return '';
      return ovSinceTag(at, o.complete, 'overview.completeSinceHint');
    }
    return ovSinceTag(at, o.text || 'overview.since', 'overview.sinceHint');
  }

  // ovDeltaHtml compares with the previous window of the same length, which the
  // server sends only when that window is fully covered. Rates move in
  // percentage points, everything else in percent. The arrow carries no color:
  // more traffic is not good or bad by itself.
  function ovDeltaHtml(value, prev, kind, fmtPrev) {
    const v = ovNum(value);
    const p = ovNum(prev);
    if (v === null || p === null) return '';
    let text;
    let dir;
    if (kind === 'pp') {
      const d = Math.round((v - p) * 10) / 10;
      dir = Math.sign(d);
      text = (d > 0 ? '+' : '') + d.toFixed(1) + ' ' + t('overview.pp');
    } else if (p === 0) {
      dir = Math.sign(v);
      text = v ? t('overview.deltaFromZero') : '0%';
    } else {
      const d = (v - p) * 100 / Math.abs(p);
      const shown = Math.abs(d) >= 100 ? Math.round(d) : Math.round(d * 10) / 10;
      dir = Math.sign(shown);
      text = (shown > 0 ? '+' : '') + (Math.abs(d) >= 100 ? String(shown) : shown.toFixed(1)) + '%';
    }
    const hint = t('overview.deltaHint', fmtPrev(p));
    const icon = dir > 0 ? 'fa-arrow-trend-up' : dir < 0 ? 'fa-arrow-trend-down' : 'fa-minus';
    return '<span class="ov-delta" title="' + escapeAttr(hint) + '"><i class="fa-solid ' + icon + '" aria-hidden="true"></i>' +
      '<b>' + escapeHtml(text) + '</b> <span class="muted-text">' + escapeHtml(t('overview.vsPrev')) + '</span>' +
      '<span class="sr-only"> — ' + escapeHtml(hint) + '</span></span>';
  }

  function ovSkelHtml(lines) {
    let html = '<div class="ov-skel-block" aria-hidden="true">';
    for (let i = 0; i < lines; i++) html += '<span class="ov-skel" style="width:' + (92 - i * 17) + '%"></span>';
    return html + '</div>';
  }
  // What a block shows before any data arrived: a skeleton while loading, a
  // dash after a failed first load (the error line above says why).
  function ovPendingHtml(lines) {
    return ovLoading ? ovSkelHtml(lines) : '<p class="muted-text text-xs ov-empty">—</p>';
  }

  // ---- Loading and polling ----
  async function loadOverview() {
    const seq = ++ovSeq;
    const range = Object.assign({}, ovRange);
    ovLoading = true;
    renderOvHead();
    if (!ovData) renderOverview();
    let failure = '';
    let data = null;
    try {
      const res = await api('/overview?' + new URLSearchParams(ovRangeQuery(range)).toString());
      if (res.status === 404) failure = t('overview.unsupported');
      else if (!res.ok) failure = t('overview.loadFailed', 'HTTP ' + res.status);
      else {
        data = await res.json();
        if (!data || typeof data !== 'object' || Array.isArray(data)) { data = null; failure = t('overview.loadFailed', t('overview.badPayload')); }
      }
    } catch (e) {
      failure = t('overview.loadFailed', (e && e.message) || t('common.unknownError'));
    }
    // A newer request owns the page now.
    if (seq !== ovSeq) return;
    ovLoading = false;
    if (data) {
      ovData = data;
      ovDataRange = range;
      ovError = '';
    } else {
      ovError = failure;
    }
    renderOverview();
  }

  function stopOvPolling() {
    if (ovTimer) { clearInterval(ovTimer); ovTimer = 0; }
  }
  function startOvPolling() {
    stopOvPolling();
    if (document.hidden) return;
    ovTimer = setInterval(() => {
      if (!document.hidden && isActiveRoute('overview')) loadOverview();
    }, OV_POLL_MS);
  }
  // A hidden tab stops polling; coming back refreshes once and resumes.
  function onOvVisibilityChange() {
    if (!isActiveRoute('overview')) return;
    if (document.hidden) { stopOvPolling(); return; }
    loadOverview();
    startOvPolling();
  }

  function openOverview(params) {
    applyOverviewParams(params);
    loadOverview();
    startOvPolling();
  }

  // applyOverviewParams takes a range from a deep link (#/overview?hours=6).
  function applyOverviewParams(params) {
    const r = routeParamRange(params);
    if (!r) return;
    ovRange = r.from ? { hours: 0, from: r.from, to: r.to } : { hours: r.hours, from: 0, to: 0 };
    syncOvRangeInputs();
  }

  function syncOvRangeInputs() {
    const custom = !!(ovRange.from && ovRange.to);
    const value = custom ? 'custom' : String(ovRange.hours || 0);
    qsa('input[name="ovRange"]').forEach(r => { r.checked = r.value === value; });
    if (custom) {
      const from = $('ovCustomFrom');
      const to = $('ovCustomTo');
      if (from) from.value = toLocalInputValue(ovRange.from);
      if (to) to.value = toLocalInputValue(ovRange.to);
    }
    const row = $('ovCustomRange');
    if (row) row.classList.toggle('hidden', !custom);
    const err = $('ovCustomError');
    if (err) err.textContent = '';
  }

  function applyOvCustomRange() {
    const fromMs = new Date(($('ovCustomFrom') || {}).value || '').getTime();
    const toRaw = ($('ovCustomTo') || {}).value || '';
    const toMs = toRaw ? new Date(toRaw).getTime() : Date.now();
    const err = $('ovCustomError');
    if (!isFinite(fromMs) || fromMs <= 0 || fromMs >= Date.now() || !isFinite(toMs) || toMs <= fromMs) {
      if (err) err.textContent = t('overview.customInvalid');
      return;
    }
    if (err) err.textContent = '';
    ovRange = { hours: 0, from: fromMs, to: toMs };
    loadOverview();
  }

  // ---- Rendering ----
  function renderOverview() {
    if (!$('tabOverview')) return;
    renderOvHead();
    renderOvNotices();
    renderOvKpis();
    renderOvAttention();
    renderOvChart();
    renderOvTokens();
    renderOvPerf();
    renderOvTop();
    renderOvProviders();
    renderOvResources();
  }

  const OV_STATE = {
    operational: { icon: 'fa-circle-check', tone: 'ok' },
    degraded: { icon: 'fa-triangle-exclamation', tone: 'warn' },
    idle: { icon: 'fa-circle-pause', tone: 'muted' },
    unknown: { icon: 'fa-circle-question', tone: 'muted' }
  };
  const OV_REASONS = ['store_unhealthy', 'low_success'];

  function ovReasonText(r) {
    return OV_REASONS.includes(r) ? t('overview.reason.' + r) : String(r);
  }

  function renderOvHead() {
    const d = ovData;
    const st = d && d.status && typeof d.status === 'object' ? d.status : null;
    let html = '';
    if (st) {
      const state = OV_STATE[st.state] ? st.state : 'unknown';
      const reasons = Array.isArray(st.reasons) ? st.reasons.map(ovReasonText) : [];
      const hint = t('overview.state.' + state + 'Hint') + (reasons.length ? ' ' + reasons.join(' · ') : '');
      html = '<span class="ov-status ov-tone-' + OV_STATE[state].tone + '" title="' + escapeAttr(hint) + '">' +
        '<i class="fa-solid ' + OV_STATE[state].icon + '" aria-hidden="true"></i>' +
        '<span>' + escapeHtml(t('overview.state.' + state)) + '</span>' +
        (reasons.length ? '<span class="ov-status-why">' + escapeHtml(reasons.join(' · ')) + '</span>' : '') +
        '<span class="sr-only"> — ' + escapeHtml(hint) + '</span></span>';
    }
    setHtmlIfChanged($('ovStatus'), html);
    const up = $('ovUpdated');
    if (up) {
      const at = d ? ovNum(d.generatedAt) : null;
      up.textContent = at
        ? t('overview.updated', new Date(at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' }))
        : (ovLoading ? t('stats.loading') : '');
      up.title = at ? fwdFmtWhen(at) : '';
    }
    const btn = $('ovRefreshBtn');
    if (btn) {
      btn.setAttribute('aria-busy', String(ovLoading));
      const icon = btn.querySelector('i');
      if (icon) icon.classList.toggle('fa-spin', ovLoading);
    }
  }

  function renderOvNotices() {
    const el = $('ovNotices');
    if (!el) return;
    const d = ovData;
    const items = [];
    if (ovError) {
      const kept = d ? ' ' + t('overview.errorKept', ovRangeLabel(ovDataRange),
        ovNum(d.generatedAt) ? fwdFmtSince(d.generatedAt) : '—') : '';
      items.push({ tone: 'err', icon: 'fa-circle-exclamation', text: ovError + kept, retry: true });
    }
    if (d) {
      if (d.status && d.status.state === 'unknown') {
        items.push({ tone: 'warn', icon: 'fa-circle-question', text: t('overview.unknownNote') });
      }
      const lg = d.coverage && d.coverage.logical;
      const gaps = lg && Array.isArray(lg.gaps)
        ? lg.gaps.filter(g => g && ovNum(g.from) !== null && ovNum(g.to) !== null) : [];
      if (gaps.length) {
        // Gaps arrive oldest first; the latest one is what decides where the
        // data becomes complete, so it is the one named.
        const last = gaps[gaps.length - 1];
        const complete = ovNum(lg.from) ? fwdFmtWhen(lg.from) : '—';
        items.push({
          tone: 'warn', icon: 'fa-triangle-exclamation',
          text: t('overview.gapsNote', String(gaps.length), fmtRangeLabel(last.from, last.to), complete),
          hint: ovNum(lg.checkedFrom) ? t('overview.gapsHint', fwdFmtWhen(lg.checkedFrom)) : ''
        });
      }
      const req = d.kpis && d.kpis.requests ? ovNum(d.kpis.requests.value) : null;
      if (req === 0) items.push({ tone: 'muted', icon: 'fa-circle-info', text: t('overview.emptyNote') });
    }
    setHtmlIfChanged(el, items.map(it =>
      '<p class="ov-notice ov-tone-' + it.tone + '"' + (it.hint ? ' title="' + escapeAttr(it.hint) + '"' : '') +
        (it.tone === 'err' ? ' role="alert"' : '') + '>' +
        '<i class="fa-solid ' + it.icon + '" aria-hidden="true"></i><span>' + escapeHtml(it.text) +
        (it.hint ? '<span class="sr-only"> — ' + escapeHtml(it.hint) + '</span>' : '') + '</span>' +
        (it.retry ? '<button type="button" class="btn btn-outline btn-xs" data-ov-retry>' + escapeHtml(t('overview.retry')) + '</button>' : '') +
      '</p>').join(''));
  }

  // ---- KPI cards ----
  // The cards are built once and then filled part by part, so a refresh never
  // replaces a link or the money toggle someone has focused.
  function ensureOvKpiShell() {
    const grid = $('ovKpis');
    if (!grid) return null;
    if (grid.dataset.built) return grid;
    grid.dataset.built = '1';
    const toggle = '<div class="seg ov-seg-xs ov-money" role="radiogroup" data-i18n-aria-label="overview.moneyLabel" aria-label="' +
      escapeAttr(t('overview.moneyLabel')) + '">' +
      ['credits', 'amount'].map(v => '<label class="seg-item"><input type="radio" name="ovMoney" value="' + v + '"' +
        (ovMoney === v ? ' checked' : '') + ' /><span data-i18n="overview.money.' + v + '">' + escapeHtml(t('overview.money.' + v)) +
        '</span></label>').join('') + '</div>';
    grid.innerHTML = OV_KPIS.map(k => '<div class="ov-kpi" data-ov-kpi="' + k + '">' +
      '<a class="ov-kpi-link" data-ov-part="main" href="#/overview"></a>' +
      (k === 'credits' ? toggle : '') +
      '<div class="ov-kpi-delta" data-ov-part="delta"></div>' +
      '<div class="ov-kpi-sub" data-ov-part="sub"></div>' +
      '<div class="ov-kpi-note" data-ov-part="note"></div>' +
      '<div class="ov-kpi-extra" data-ov-part="extra"></div>' +
      '</div>').join('');
    return grid;
  }

  function ovSetKpi(key, o) {
    const card = document.querySelector('#ovKpis [data-ov-kpi="' + key + '"]');
    if (!card) return;
    card.title = o.hint || '';
    const main = card.querySelector('[data-ov-part="main"]');
    if (main) {
      if (main.getAttribute('href') !== o.href) main.setAttribute('href', o.href);
      const value = o.pending
        ? (ovLoading ? '<span class="ov-skel ov-skel-value" aria-hidden="true"></span><span class="sr-only">' + escapeHtml(t('stats.loading')) + '</span>' : '—')
        : escapeHtml(o.value);
      setHtmlIfChanged(main,
        '<span class="ov-kpi-label">' + escapeHtml(o.label) + '<i class="fa-solid fa-arrow-right ov-kpi-go" aria-hidden="true"></i></span>' +
        '<span class="ov-kpi-value"' + (o.exact ? ' title="' + escapeAttr(o.exact) + '"' : '') + '>' + value + '</span>' +
        '<span class="sr-only">' + escapeHtml(o.hint || '') + '</span>');
    }
    ['delta', 'sub', 'note', 'extra'].forEach(part => {
      setHtmlIfChanged(card.querySelector('[data-ov-part="' + part + '"]'), o.pending ? '' : (o[part] || ''));
    });
  }

  function ovFigure(text, exact) {
    return '<span' + (exact ? ' title="' + escapeAttr(exact) + '"' : '') + '>' + escapeHtml(text) + '</span>';
  }

  function renderOvKpis() {
    if (!ensureOvKpiShell()) return;
    qsa('input[name="ovMoney"]').forEach(r => { r.checked = r.value === ovMoney; });
    const d = ovData;
    const pending = !d;
    const k = (d && d.kpis) || {};
    const cov = (d && d.coverage) || {};
    const logicalFrom = cov.logical ? cov.logical.from : null;
    const rawFrom = cov.raw ? cov.raw.from : null;
    const retention = cov.raw && ovNum(cov.raw.retentionDays) !== null ? String(cov.raw.retentionDays) : '—';
    const statsHref = routeHref('forwarding/analytics', ovLinkParams());

    const rq = k.requests || {};
    ovSetKpi('requests', {
      pending, label: t('overview.kpi.requests'), hint: t('overview.kpi.requestsHint'), href: statsHref,
      value: ovDash(rq.value, formatNum), exact: ovExact(rq.value, formatInt),
      delta: ovDeltaHtml(rq.value, rq.prev, 'rel', formatInt),
      note: ovSinceHtml(logicalFrom)
    });

    const tk = k.tokens || {};
    const tokSub = [];
    if (ovNum(tk.input) !== null) tokSub.push(ovFigure(t('overview.tokIn', formatNum(tk.input)), formatInt(tk.input)));
    if (ovNum(tk.output) !== null) tokSub.push(ovFigure(t('overview.tokOut', formatNum(tk.output)), formatInt(tk.output)));
    ovSetKpi('tokens', {
      pending, label: t('overview.kpi.tokens'), hint: t('overview.kpi.tokensHint'), href: statsHref,
      value: ovDash(tk.value, formatNum), exact: ovExact(tk.value, formatInt),
      delta: ovDeltaHtml(tk.value, tk.prev, 'rel', formatInt),
      sub: tokSub.join(' · '),
      note: ovSinceHtml(logicalFrom)
    });

    const cr = k.credits || {};
    const cur = ovCurrency();
    const amount = ovMoney === 'amount';
    const unpriced = ovNum(cr.unpricedRequests);
    const priced = ovNum(cr.pricedRequests);
    let coverage = '';
    if (unpriced !== null && unpriced > 0) {
      const models = Array.isArray(cr.unpricedModels) ? cr.unpricedModels : [];
      const list = models.filter(m => m && m.model).map(m => m.model + (ovNum(m.requests) !== null ? ' (' + formatInt(m.requests) + ')' : '')).join(', ');
      const share = priced !== null ? formatShare(unpriced, priced + unpriced) : '—';
      const hint = t('overview.unpricedHint', list || '—');
      coverage = '<a class="ov-kpi-cov" href="#/models/pricing" title="' + escapeAttr(hint) + '">' +
        '<i class="fa-solid fa-tag" aria-hidden="true"></i><span>' + escapeHtml(t('overview.unpricedLine', formatNum(unpriced), share)) + '</span>' +
        '<span class="sr-only"> — ' + escapeHtml(hint) + '</span></a>';
    }
    ovSetKpi('credits', {
      pending,
      label: t(amount ? 'overview.kpi.amount' : 'overview.kpi.credits'),
      hint: t(amount ? 'overview.kpi.amountHint' : 'overview.kpi.creditsHint'),
      // Per-key credit use is on the API Keys page, ranked by usage.
      href: routeHref('apikeys', new URLSearchParams({ sort: 'usage' })),
      value: amount ? ovMoneyCompact(cr.amount, cur) : ovDash(cr.value, v => formatNumber(v, 1)),
      exact: amount ? (ovNum(cr.amount) === null ? '' : ovMoneyExact(cr.amount, cur)) : ovExact(cr.value, formatExact),
      // prev is the credit figure only; the amount has no previous window.
      delta: amount ? '' : ovDeltaHtml(cr.value, cr.prev, 'rel', formatExact),
      sub: amount
        ? (ovNum(cr.value) === null ? '' : ovFigure(t('overview.creditsSub', formatNumber(cr.value, 1)), formatExact(cr.value)))
        : (ovNum(cr.amount) === null ? '' : ovFigure(t('overview.amountSub', ovMoneyCompact(cr.amount, cur)), ovMoneyExact(cr.amount, cur))),
      note: ovSinceHtml(cov.credits ? cov.credits.from : null),
      extra: coverage
    });

    const sr = k.successRate || {};
    const srSub = [];
    if (ovNum(sr.failed) !== null) {
      // Activity lists upstream attempts held in memory since the last
      // restart, so its rows need not add up to this logical failure count.
      srSub.push('<a class="ov-inline-link" href="' + escapeAttr(routeHref('forwarding/activity', ovLinkParams({ status: 'error' }))) + '" title="' +
        escapeAttr(t('overview.failedLinkHint')) + '">' + escapeHtml(t('overview.srFailed', formatNum(sr.failed))) +
        '<span class="sr-only"> — ' + escapeHtml(t('overview.failedLinkHint')) + '</span></a>');
    }
    if (ovNum(sr.refused)) {
      srSub.push('<a class="ov-inline-link" href="' + escapeAttr(routeHref('forwarding/activity', ovLinkParams({ status: 'refused' }))) + '">' +
        escapeHtml(t('overview.srRefused', formatNum(sr.refused))) + '</a>');
    }
    if (ovNum(sr.cancelled)) srSub.push(ovFigure(t('overview.srCancelled', formatNum(sr.cancelled)), formatInt(sr.cancelled)));
    if (ovNum(sr.rejected)) srSub.push(ovFigure(t('overview.srRejected', formatNum(sr.rejected)), formatInt(sr.rejected)));
    ovSetKpi('successRate', {
      pending, label: t('overview.kpi.successRate'), hint: t('overview.kpi.successRateHint'), href: statsHref,
      value: ovDash(sr.value, fwdFmtPct),
      exact: ovNum(sr.success) !== null && ovNum(sr.failed) !== null
        ? t('overview.srExact', formatInt(sr.success), formatInt(sr.success + (ovNum(sr.refused) || 0) + sr.failed)) : '',
      delta: ovDeltaHtml(sr.value, sr.prev, 'pp', fwdFmtPct),
      sub: srSub.join(' · '),
      note: ovSinceHtml(logicalFrom)
    });

    const lat = k.latencyP95 || {};
    const latSub = [];
    if (ovNum(lat.p50) !== null) latSub.push(ovFigure('P50 ' + fwdFmtLatency(lat.p50)));
    if (ovNum(lat.p99) !== null) latSub.push(ovFigure('P99 ' + fwdFmtLatency(lat.p99)));
    if (ovNum(lat.count) !== null) latSub.push(ovFigure(t('overview.latCount', formatNum(lat.count)), formatInt(lat.count)));
    ovSetKpi('latencyP95', {
      pending, label: t('overview.kpi.latencyP95'), hint: t('overview.kpi.latencyP95Hint', retention), href: statsHref,
      value: ovDash(lat.value, fwdFmtLatency), exact: ovExact(lat.value, v => formatInt(v) + ' ms'),
      delta: ovDeltaHtml(lat.value, lat.prev, 'rel', fwdFmtLatency),
      sub: latSub.join(' · '),
      note: ovSinceHtml(rawFrom)
    });

    const cr2 = k.cacheRead || {};
    ovSetKpi('cacheRead', {
      pending, label: t('overview.kpi.cacheRead'), hint: t('overview.kpi.cacheReadHint'), href: statsHref,
      value: ovDash(cr2.value, fwdFmtPct),
      delta: ovDeltaHtml(cr2.value, cr2.prev, 'pp', fwdFmtPct),
      sub: ovNum(cr2.read) !== null && ovNum(cr2.input) !== null
        ? ovFigure(t('overview.cacheSub', formatNum(cr2.read), formatNum(cr2.input)), formatInt(cr2.read) + ' / ' + formatInt(cr2.input)) : '',
      note: ovSinceHtml(logicalFrom)
    });
  }

  // ---- Needs attention ----
  const OV_ATTN = {
    provider_failing: { icon: 'fa-circle-xmark', tone: 'err' },
    provider_cooldown: { icon: 'fa-hourglass-half', tone: 'warn' },
    pricing_missing: { icon: 'fa-tag', tone: 'warn' },
    key_low_quota: { icon: 'fa-gauge-simple-high', tone: 'warn' },
    key_expiring: { icon: 'fa-calendar-day', tone: 'warn' },
    key_expired: { icon: 'fa-calendar-xmark', tone: 'err' },
    data_partial: { icon: 'fa-circle-half-stroke', tone: 'warn' },
    store_unhealthy: { icon: 'fa-database', tone: 'err' }
  };

  function ovNameList(list) {
    const names = (Array.isArray(list) ? list : [])
      .map(x => typeof x === 'string' ? x : (x && (x.name || x.id)) || '')
      .filter(Boolean);
    if (!names.length) return '';
    return names.slice(0, 3).join(', ') + (names.length > 3 ? ' +' + (names.length - 3) : '');
  }

  function ovAttnText(it) {
    const n = formatNum(ovNum(it.count) || 0);
    if (!OV_ATTN[it.kind]) return t('overview.attn.other', String(it.kind || '?'), n);
    const names = ovNameList(it.kind === 'pricing_missing' ? it.models : it.keys);
    return t('overview.attn.' + it.kind, n) + (names ? ': ' + names : '');
  }

  // ovAttnHref links an item to its target view, narrowed where that view can
  // apply it: one key by name, expired keys by status, low quota by the API
  // Keys "high usage" filter (which also holds the keys close to the limit).
  function ovAttnHref(it) {
    const target = typeof it.target === 'string' ? it.target.split('?')[0] : '';
    if (!target || !routeIndex.has(target)) return '';
    const p = new URLSearchParams();
    if (routeLeaf(routeIndex.get(target)).id === 'apikeys') {
      const keys = Array.isArray(it.keys) ? it.keys.filter(Boolean) : [];
      if (keys.length === 1 && (keys[0].name || keys[0].id)) p.set('q', keys[0].name || keys[0].id);
      else if (it.kind === 'key_expired') p.set('status', 'expired');
      else if (it.kind === 'key_low_quota') p.set('usage', 'high');
    }
    return routeHref(target, p);
  }

  function renderOvAttention() {
    const host = $('ovAttention');
    if (!host) return;
    const count = $('ovAttentionCount');
    if (!ovData) {
      setHtmlIfChanged(host, ovPendingHtml(2));
      if (count) count.textContent = '';
      return;
    }
    const items = Array.isArray(ovData.attention) ? ovData.attention.filter(it => it && typeof it === 'object') : [];
    if (count) count.textContent = items.length ? t('overview.attnCount', String(items.length)) : '';
    if (!items.length) {
      setHtmlIfChanged(host, '<p class="ov-empty ov-tone-ok"><i class="fa-solid fa-circle-check" aria-hidden="true"></i>' +
        escapeHtml(t('overview.attnNone')) + '</p>');
      return;
    }
    setHtmlIfChanged(host, '<ul class="ov-attn">' + items.map(it => {
      const kind = OV_ATTN[it.kind] || { icon: 'fa-circle-info', tone: 'muted' };
      const href = ovAttnHref(it);
      const inner = '<i class="fa-solid ' + kind.icon + ' ov-attn-ico" aria-hidden="true"></i>' +
        '<span class="ov-attn-text">' + escapeHtml(ovAttnText(it)) + '</span>' +
        (href ? '<i class="fa-solid fa-chevron-right ov-attn-go" aria-hidden="true"></i>' : '');
      return '<li class="ov-tone-' + kind.tone + '">' + (href
        ? '<a class="ov-attn-item" href="' + escapeAttr(href) + '">' + inner + '</a>'
        : '<div class="ov-attn-item">' + inner + '</div>') + '</li>';
    }).join('') + '</ul>');
  }

  // ---- Usage over time ----
  function ovMoneyLabel() {
    return t('overview.money.' + ovMoney);
  }

  function ovChartConfig(unit) {
    const per = what => t(unit === 'day' ? 'overview.unitPerDay' : 'overview.unitPerHour', what);
    const cur = ovCurrency();
    if (ovMetric === 'tokens') {
      return {
        segments: [fwdSeg('tok', t('chart.metricTokens'), 'bc-in', p => p.tokens)],
        yFormat: formatNum, tipFormat: formatInt, unitLabel: per(t('overview.unitTokens')),
        total: p => ovNum(p.tokens) || 0, fmtTotal: formatNum
      };
    }
    if (ovMetric === 'money') {
      if (ovMoney === 'amount') {
        return {
          segments: [fwdSeg('amount', ovMoneyLabel(), 'bc-w1h', p => p.amount)],
          yFormat: v => ovMoneyCompact(v, cur), tipFormat: v => ovMoneyExact(v, cur),
          unitLabel: per(cur || ovMoneyLabel()), total: p => ovNum(p.amount) || 0, fmtTotal: v => ovMoneyCompact(v, cur)
        };
      }
      return {
        segments: [fwdSeg('credits', ovMoneyLabel(), 'bc-w1h', p => p.credits)],
        yFormat: formatNum, tipFormat: formatExact, unitLabel: per(t('overview.unitCredits')),
        total: p => ovNum(p.credits) || 0, fmtTotal: v => formatNumber(v, 1)
      };
    }
    if (ovMetric === 'errors') {
      return {
        segments: [fwdSeg('failed', t('chart.segFailed'), 'bc-fail', p => p.failed)],
        yFormat: formatNum, tipFormat: formatInt, unitLabel: per(t('overview.unitErrors')),
        total: p => ovNum(p.failed) || 0, fmtTotal: formatNum, errors: true
      };
    }
    return {
      segments: [
        fwdSeg('ok', t('chart.segOk'), 'bc-ok', p => p.success),
        fwdSeg('refused', t('chart.segRefused'), 'bc-refused', p => p.refused),
        fwdSeg('failed', t('chart.segFailed'), 'bc-fail', p => p.failed),
        // Cancelled and rejected requests are neither; named so the columns add up.
        fwdSeg('other', t('overview.segOther'), 'bc-cancel', p => Math.max(0, (p.requests || 0) - (p.success || 0) - (p.refused || 0) - (p.failed || 0)))
      ],
      yFormat: formatNum, tipFormat: formatInt, unitLabel: per(t('overview.unitRequests')),
      total: p => ovNum(p.requests) || 0, fmtTotal: formatNum,
      tipExtra: p => ovNum(p.tokens) ? '<div class="bc-tip-row">' + escapeHtml(t('chart.tipTokens', formatNum(p.tokens))) + '</div>' : ''
    };
  }

  function renderOvChart() {
    const host = $('ovChart');
    const label = $('ovMetricMoneyLabel');
    if (label) label.textContent = ovMoneyLabel();
    qsa('input[name="ovMetric"]').forEach(r => { r.checked = r.value === ovMetric; });
    if (!host) return;
    if (!ovData) { fwdChartMessage(host, ovLoading ? t('stats.loading') : '—'); return; }
    const s = ovData.series;
    if (!s || !Array.isArray(s.points)) { fwdChartMessage(host, t('overview.noSeries')); return; }
    const unit = s.unit === 'day' ? 'day' : 'hour';
    const bucketMs = unit === 'day' ? 86400000 : 3600000;
    const points = s.points.filter(p => p && ovNum(p.t) !== null);
    // A point inside a gap carries null fields: no data, which is not zero.
    // Credits and amounts are also null before the first price book while
    // requests are counted; those hours are hatched with their own reason.
    const moneyField = ovMetric === 'money' ? (ovMoney === 'amount' ? 'amount' : 'credits') : '';
    const unpricedGap = { band: t('overview.unpricedBand'), tip: t('overview.unpricedTip') };
    const isGap = p => {
      if (ovNum(p.requests) === null) return true;
      return moneyField && ovNum(p[moneyField]) === null ? unpricedGap : false;
    };
    const cfg = ovChartConfig(unit);
    const counted = points.filter(p => !isGap(p));
    const total = counted.length ? counted.reduce((a, p) => a + cfg.total(p), 0) : null;
    const traffic = points.some(p => ovNum(p.requests) !== null && ovNum(p.requests) > 0);
    const dayFmt = { day: 'numeric', month: 'short' };
    // A bar opens Stats on its own hour or day. Stats keeps a limited hourly
    // history, so older bars (all time) have nothing to open there.
    const statsFloor = Date.now() - STATS_HISTORY_MAX_HOURS * 3600000;
    fwdBarChart(host, {
      buckets: points,
      startOf: p => p.t,
      bucketMs,
      segments: cfg.segments,
      yFormat: cfg.yFormat,
      tipFormat: cfg.tipFormat,
      unitLabel: cfg.unitLabel,
      tipExtra: cfg.tipExtra,
      isGap,
      // Hour labels stay short enough for a phone: the clock time, and the date
      // only where a day starts.
      fmtTick: unit === 'day'
        ? ms => new Date(ms).toLocaleDateString(appLocale(), dayFmt)
        : ms => {
          const d = new Date(ms);
          return d.getHours() === 0 && d.getMinutes() === 0
            ? d.toLocaleDateString(appLocale(), dayFmt)
            : d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
        },
      fmtHead: unit === 'day' ? ms => new Date(ms).toLocaleDateString(appLocale(), Object.assign({ weekday: 'short' }, dayFmt)) : undefined,
      empty: !traffic && !points.some(isGap),
      emptyText: t('overview.noTraffic'),
      summary: t('overview.chartSummary', cfg.unitLabel, total === null ? '—' : cfg.fmtTotal(total), ovRangeLabel(ovDataRange)),
      clickHint: t('overview.chartClickHint'),
      selectable: p => p.t + bucketMs > statsFloor && (ovNum(p.requests) || 0) > 0,
      onSelect: p => navigate(routeHref('forwarding/analytics', new URLSearchParams({
        from: String(p.t), to: String(Math.min(p.t + bucketMs - 1, Date.now()))
      })).slice(2))
    });
  }

  // ---- Token breakdown ----
  function ovShareBar(parts, label) {
    const total = parts.reduce((a, p) => a + (p.n || 0), 0);
    const bar = '<div class="fwd-share ov-share" role="img" aria-label="' + escapeAttr(label) + '">' +
      parts.filter(p => p.n > 0).map(p =>
        '<span class="fwd-share-seg ' + p.tone + '" style="flex:' + p.n + ' 1 0" title="' +
        escapeAttr(p.label + ': ' + (p.exact || formatInt(p.n)) + ' (' + formatShare(p.n, total) + ')') + '"></span>').join('') +
      '</div>';
    const legend = '<div class="fwd-kpi-legend">' + parts.map(p =>
      '<span class="fwd-kpi-li"' + (p.hint ? ' title="' + escapeAttr(p.hint) + '"' : '') + '><i class="bc-swatch ' + p.tone + '" aria-hidden="true"></i>' +
        '<b title="' + escapeAttr(p.n === null ? '' : (p.exact || formatInt(p.n))) + '">' + escapeHtml(p.n === null ? '—' : (p.compact || formatNum(p.n))) + '</b> ' +
        escapeHtml(p.label) +
        (p.n !== null && total ? ' <span class="muted-text">' + escapeHtml(formatShare(p.n, total)) + '</span>' : '') +
      '</span>').join('') + '</div>';
    return bar + legend;
  }

  function renderOvTokens() {
    const host = $('ovTokens');
    if (!host) return;
    if (!ovData) { setHtmlIfChanged(host, ovPendingHtml(3)); return; }
    const tk = ovData.tokens && typeof ovData.tokens === 'object' ? ovData.tokens : {};
    const unc = ovNum(tk.uncachedInput);
    const read = ovNum(tk.cacheRead);
    const write = ovNum(tk.cacheWrite);
    const out = ovNum(tk.output);
    const w5 = ovNum(tk.cacheWrite5m);
    const w1 = ovNum(tk.cacheWrite1h);
    if ([unc, read, write, out].every(v => v === null)) {
      setHtmlIfChanged(host, '<p class="muted-text text-xs ov-empty">' + escapeHtml(t('overview.tokNone')) + '</p>');
      return;
    }
    // The 5m/1h split comes from the raw request log, the write total from the
    // logical ledger. The split goes inside the bar only when it fits in the
    // total; otherwise it is reported beside the bar, not mixed into it.
    const split = write !== null && w5 !== null && w1 !== null && w5 + w1 > 0 && w5 + w1 <= write;
    const parts = [{ label: t('forward.usageUncached'), tone: 'bc-unc', n: unc, hint: t('overview.tokUncachedHint') },
      { label: t('forward.usageCacheRead'), tone: 'bc-read', n: read }];
    if (split) {
      parts.push({ label: t('cache.seg5m'), tone: 'bc-w5m', n: w5 });
      parts.push({ label: t('cache.seg1h'), tone: 'bc-w1h', n: w1 });
      if (write - w5 - w1 > 0) parts.push({ label: t('cache.segUntiered'), tone: 'ov-bc-wun', n: write - w5 - w1, hint: t('overview.tokUntieredHint') });
    } else {
      parts.push({ label: t('forward.usageCacheWrite'), tone: 'bc-write', n: write });
    }
    parts.push({ label: t('overview.tokOutput'), tone: 'ov-bc-output', n: out });
    const total = parts.reduce((a, p) => a + (p.n || 0), 0);
    let html = ovShareBar(parts, t('overview.tokSummary', formatNum(total)));
    if (!split && (w5 !== null || w1 !== null)) {
      html += '<p class="ov-line">' + escapeHtml(t('overview.ttlLine', ovDash(w5, formatNum), ovDash(w1, formatNum))) + '</p>';
    }
    const ttlSince = (w5 !== null || w1 !== null) ? ovSinceHtml(tk.ttlFrom, { text: 'overview.ttlSince', complete: 'overview.ttlCompleteSince' }) : '';
    if (ttlSince) html += '<p class="ov-line">' + ttlSince + '</p>';
    const cr = ovData.kpis && ovData.kpis.cacheRead;
    if (cr && ovNum(cr.value) !== null) {
      html += '<p class="ov-line"><b>' + escapeHtml(t('overview.cacheRatio', fwdFmtPct(cr.value))) + '</b> ' +
        '<span class="muted-text">' + escapeHtml(t('overview.cacheRatioDenom', ovDash(cr.read, formatNum), ovDash(cr.input, formatNum))) + '</span></p>';
    }
    const since = ovSinceHtml(ovData.coverage && ovData.coverage.logical ? ovData.coverage.logical.from : null);
    if (since) html += '<p class="ov-line">' + since + '</p>';
    setHtmlIfChanged(host, html);
  }

  // ---- Request performance ----
  function ovTile(label, value, exact, hint) {
    return '<div class="pd-tile"' + (hint ? ' title="' + escapeAttr(hint) + '"' : '') + '>' +
      '<div class="pd-tile-label">' + escapeHtml(label) + '</div>' +
      '<div class="pd-tile-value"' + (exact ? ' title="' + escapeAttr(exact) + '"' : '') + '>' + escapeHtml(value) + '</div>' +
      (hint ? '<span class="sr-only">' + escapeHtml(hint) + '</span>' : '') +
      '</div>';
  }

  function renderOvPerf() {
    const host = $('ovPerf');
    if (!host) return;
    if (!ovData) { setHtmlIfChanged(host, ovPendingHtml(3)); return; }
    const pf = ovData.performance && typeof ovData.performance === 'object' ? ovData.performance : {};
    const apr = ovNum(pf.attemptsPerRequest);
    let html = '<div class="ov-tiles">' +
      ovTile(t('overview.perf.logical'), ovDash(pf.logicalRequests, formatNum), ovExact(pf.logicalRequests, formatInt), t('overview.perf.logicalHint')) +
      ovTile(t('overview.perf.attempts'), ovDash(pf.upstreamAttempts, formatNum), ovExact(pf.upstreamAttempts, formatInt), t('overview.perf.attemptsHint')) +
      ovTile(t('overview.perf.perRequest'),
        apr === null ? '—' : apr.toLocaleString(appLocale(), { minimumFractionDigits: 2, maximumFractionDigits: 3 }), '', t('overview.perf.perRequestHint')) +
      ovTile(t('overview.perf.finalSuccess'), ovDash(pf.finalSuccessRate, fwdFmtPct), '', t('overview.perf.finalSuccessHint')) +
      '</div>';
    // These figures come from hourly rollups: whole hours from hoursFrom, which
    // can start before the range, so they are not the Requests card's window.
    const hoursFrom = ovNum(pf.hoursFrom);
    if (hoursFrom !== null) {
      const hint = t('overview.perf.hoursHint', fwdFmtWhen(hoursFrom));
      html += '<p class="ov-line ov-hours-note muted-text" title="' + escapeAttr(hint) + '">' +
        '<i class="fa-regular fa-clock" aria-hidden="true"></i><span>' + escapeHtml(t('overview.perf.hoursNote', fwdFmtSince(hoursFrom))) +
        '<span class="sr-only"> — ' + escapeHtml(hint) + '</span></span></p>';
    }
    // The same hourly ledger carries the logical history's holes.
    const lg = ovData.coverage && ovData.coverage.logical;
    const gapNote = lg && lg.partial ? ovSinceHtml(lg.from) : '';
    if (gapNote) html += '<p class="ov-line">' + gapNote + '</p>';
    const oc = pf.outcomes && typeof pf.outcomes === 'object' ? pf.outcomes : null;
    const ocFrom = ovData.coverage && ovData.coverage.outcomes ? ovNum(ovData.coverage.outcomes.from) : null;
    html += '<div class="ov-subhead">' + escapeHtml(t('overview.perf.outcomesTitle')) + '</div>';
    if (!oc && ocFrom === null) {
      html += '<p class="muted-text text-xs ov-empty">' + escapeHtml(t('overview.perf.outcomesPending')) + '</p>';
    } else if (!oc || ['firstAttempt', 'recoveredRetry', 'recoveredFallback', 'finalFailed', 'cancelled'].every(k => !ovNum(oc[k]))) {
      // The counters run but recorded nothing in this range.
      html += '<p class="muted-text text-xs ov-empty">' + escapeHtml(t('overview.perf.outcomesNone')) + '</p>';
      if (ocFrom !== null) html += '<p class="ov-line">' + ovSinceTag(ocFrom, 'overview.since', 'overview.perf.outcomesSinceHint') + '</p>';
    } else {
      const parts = [
        { label: t('overview.perf.firstAttempt'), tone: 'bc-ok', n: ovNum(oc.firstAttempt), hint: t('overview.perf.firstAttemptHint') },
        { label: t('overview.perf.retry'), tone: 'bc-in', n: ovNum(oc.recoveredRetry), hint: t('overview.perf.retryHint') },
        { label: t('overview.perf.fallback'), tone: 'bc-w1h', n: ovNum(oc.recoveredFallback), hint: t('overview.perf.fallbackHint') },
        { label: t('overview.perf.finalFailed'), tone: 'bc-fail', n: ovNum(oc.finalFailed), hint: t('overview.perf.finalFailedHint') }
      ];
      if (ovNum(oc.cancelled)) parts.push({ label: t('overview.perf.cancelled'), tone: 'bc-cancel', n: ovNum(oc.cancelled) });
      const total = parts.reduce((a, p) => a + (p.n || 0), 0);
      html += ovShareBar(parts, t('overview.perf.outcomesSummary', formatNum(total)));
      const ocSince = ovSinceHtml(ocFrom, { plain: true });
      if (ocSince) html += '<p class="ov-line">' + ocSince + '</p>';
    }
    setHtmlIfChanged(host, html);
  }

  // ---- Top models and keys ----
  function ovRankValue(row, by) {
    const v = ovNum(row[by]);
    if (v === null) return { text: '—', exact: '' };
    if (by === 'amount') return { text: ovMoneyCompact(v, ovCurrency()), exact: ovMoneyExact(v, ovCurrency()) };
    if (by === 'credits') return { text: formatNumber(v, 1), exact: formatExact(v) };
    return { text: formatNum(v), exact: formatInt(v) };
  }

  // Top sorts by requests and tokens; it has no money columns, so a money
  // ranking opens Top in its own order.
  function ovTopSort(by) {
    return by === 'requests' || by === 'tokens' ? by : '';
  }

  function ovRankHtml(block, kind) {
    if (!block || typeof block !== 'object') return '<li class="ov-rank-empty muted-text">—</li>';
    const rows = block.rank && Array.isArray(block.rank[ovTopBy]) ? block.rank[ovTopBy].filter(r => r && typeof r === 'object') : [];
    if (!rows.length) {
      // A range that ends before the first price book has no credits at all:
      // the money rankings are empty for that reason, not for lack of traffic.
      const unpriced = (ovTopBy === 'credits' || ovTopBy === 'amount') && block.total && typeof block.total === 'object' && ovNum(block.total.credits) === null;
      return '<li class="ov-rank-empty muted-text">' + escapeHtml(t(unpriced ? 'overview.unpricedTip' : 'overview.topEmpty')) + '</li>';
    }
    return rows.map((r, i) => {
      const name = kind === 'models'
        ? (r.model || '—')
        : (r.name || (r.id ? String(r.id).slice(0, 8) : t('top.keyUnkeyed')));
      const q = kind === 'models' ? (r.model || '') : (r.name || r.id || '');
      const href = routeHref('forwarding/callers', ovLinkParams({ tab: kind, sort: ovTopSort(ovTopBy), q }, true));
      const v = ovRankValue(r, ovTopBy);
      const share = ovNum(r.share);
      const pct = share === null ? '—' : formatShare(share, 100);
      return '<li><a class="ov-rank-row" href="' + escapeAttr(href) + '">' +
        '<span class="ov-rank-n" aria-hidden="true">' + (i + 1) + '</span>' +
        '<span class="ov-rank-name' + (kind === 'models' ? ' font-mono' : '') + '" title="' + escapeAttr(name) + '">' + escapeHtml(name) + '</span>' +
        '<span class="ov-rank-val" title="' + escapeAttr(v.exact) + '">' + escapeHtml(v.text) + '</span>' +
        '<span class="ov-rank-pct">' + escapeHtml(pct) + '</span>' +
        '<span class="ov-rank-bar" aria-hidden="true"><span style="width:' + Math.max(0, Math.min(100, share || 0)).toFixed(1) + '%"></span></span>' +
        '</a></li>';
    }).join('');
  }

  function renderOvTop() {
    qsa('input[name="ovTopBy"]').forEach(r => { r.checked = r.value === ovTopBy; });
    const top = ovData && ovData.top && typeof ovData.top === 'object' ? ovData.top : null;
    const models = top ? top.models : null;
    const keys = top ? top.keys : null;
    const setList = (id, html) => setHtmlIfChanged($(id), html);
    if (!ovData) {
      const pend = ovLoading ? '<li aria-hidden="true">' + ovSkelHtml(3) + '</li>' : '<li class="ov-rank-empty muted-text">—</li>';
      setList('ovTopModels', pend);
      setList('ovTopKeys', pend);
    } else {
      setList('ovTopModels', ovRankHtml(models, 'models'));
      setList('ovTopKeys', ovRankHtml(keys, 'keys'));
    }
    // Top Models are read from the raw request log, which keeps a limited
    // number of days; on all time that window is named outright.
    let modelsNote = '';
    if (ovData && models && ovNum(models.from) !== null) {
      const allTime = ovNum((ovData.range || {}).from) === null;
      const days = ovData.coverage && ovData.coverage.raw && ovNum(ovData.coverage.raw.retentionDays);
      modelsNote = allTime
        ? '<span class="ov-since" title="' + escapeAttr(t('overview.sinceHint', fwdFmtWhen(models.from))) + '"><i class="fa-regular fa-clock" aria-hidden="true"></i>' +
          escapeHtml(t('overview.topModelsRaw', days !== null && days !== undefined ? String(days) : '—', fwdFmtSince(models.from))) +
          '<span class="sr-only"> — ' + escapeHtml(t('overview.sinceHint', fwdFmtWhen(models.from))) + '</span></span>'
        : ovSinceHtml(models.from);
    }
    setHtmlIfChanged($('ovTopModelsNote'), modelsNote);
    setHtmlIfChanged($('ovTopKeysNote'), ovData && keys ? ovSinceHtml(keys.from) : '');
    const sort = ovTopSort(ovTopBy);
    const allModels = $('ovTopModelsAll');
    if (allModels) {
      allModels.setAttribute('href', routeHref('forwarding/callers', ovLinkParams({ tab: 'models', sort }, true)));
      allModels.setAttribute('aria-label', t('overview.viewAllOf', t('top.tabModels')));
    }
    const allKeys = $('ovTopKeysAll');
    if (allKeys) {
      allKeys.setAttribute('href', routeHref('forwarding/callers', ovLinkParams({ tab: 'keys', sort }, true)));
      allKeys.setAttribute('aria-label', t('overview.viewAllOf', t('top.tabKeys')));
    }
  }

  // ---- Provider health ----
  // States come from the server's named rules; the page only colors them.
  // Enabled is not healthy, and stale or no traffic is not failing.
  const OV_PROV_STATES = [
    ['healthy', 'ok'], ['degraded', 'warn'], ['cooldown', 'warn'],
    ['failing', 'err'], ['stale', 'muted'], ['noTraffic', 'muted']
  ];

  function ovProvState(state) {
    const found = OV_PROV_STATES.find(s => s[0] === state);
    return found ? { label: t('overview.prov.' + found[0]), hint: t('overview.prov.' + found[0] + 'Hint'), tone: found[1] }
      : { label: String(state || '?'), hint: '', tone: 'muted' };
  }

  function renderOvProviders() {
    const host = $('ovProviders');
    if (!host) return;
    if (!ovData) { setHtmlIfChanged(host, ovPendingHtml(3)); return; }
    const p = ovData.providers && typeof ovData.providers === 'object' ? ovData.providers : null;
    if (!p) { setHtmlIfChanged(host, '<p class="muted-text text-xs ov-empty">—</p>'); return; }
    const disabledHref = routeHref('forwarding/providers', new URLSearchParams({ status: 'disabled' }));
    let html = '<p class="ov-line">' + escapeHtml(t('overview.prov.counts', ovDash(p.total, formatInt), ovDash(p.enabled, formatInt))) +
      (ovNum(p.disabled) ? ' · <a class="ov-inline-link" href="' + escapeAttr(disabledHref) + '">' + escapeHtml(t('overview.prov.disabledCount', formatInt(p.disabled))) + '</a>'
        : ' · ' + escapeHtml(t('overview.prov.disabledCount', ovDash(p.disabled, formatInt)))) + '</p>';
    const states = p.states && typeof p.states === 'object' ? p.states : {};
    html += '<div class="ov-chips">' + OV_PROV_STATES.map(([key]) => {
      const st = ovProvState(key);
      const n = ovNum(states[key]);
      return '<span class="ov-chip ov-tone-' + (n ? st.tone : 'muted') + '" title="' + escapeAttr(st.hint) + '">' +
        '<i class="ov-dot" aria-hidden="true"></i>' + escapeHtml(st.label) + ' <b>' + escapeHtml(n === null ? '—' : formatInt(n)) + '</b>' +
        '<span class="sr-only"> — ' + escapeHtml(st.hint) + '</span></span>';
    }).join('') + '</div>';
    const list = Array.isArray(p.attention) ? p.attention.filter(x => x && typeof x === 'object') : [];
    if (list.length) {
      html += '<ul class="ov-prov-list">' + list.map(x => {
        const st = ovProvState(x.state);
        const href = x.id ? routeHref('forwarding/providers', new URLSearchParams({ provider: x.id })) : '#/forwarding/providers';
        const bits = [];
        if (ovNum(x.failStreak)) bits.push(t('overview.prov.streak', formatInt(x.failStreak)));
        bits.push(ovNum(x.lastOk) ? t('overview.prov.lastOk', fmtAgo(x.lastOk)) : t('overview.prov.neverOk'));
        return '<li><a class="ov-prov-row" href="' + escapeAttr(href) + '"' +
          (ovNum(x.lastOk) ? ' title="' + escapeAttr(t('overview.prov.lastOkAt', fwdFmtWhen(x.lastOk))) + '"' : '') + '>' +
          '<span class="ov-prov-name" title="' + escapeAttr(x.name || x.id || '') + '">' + escapeHtml(x.name || x.id || t('upstreams.unnamed')) + '</span>' +
          '<span class="ov-chip ov-tone-' + st.tone + '"><i class="ov-dot" aria-hidden="true"></i>' + escapeHtml(st.label) + '</span>' +
          '<span class="ov-prov-meta muted-text">' + escapeHtml(bits.join(' · ')) + '</span>' +
          '</a></li>';
      }).join('') + '</ul>';
    } else {
      html += '<p class="ov-empty ov-tone-ok"><i class="fa-solid fa-circle-check" aria-hidden="true"></i>' + escapeHtml(t('overview.prov.noneAttention')) + '</p>';
    }
    setHtmlIfChanged(host, html);
  }

  // ---- Gateway resources ----
  function renderOvResources() {
    const host = $('ovResources');
    if (!host) return;
    if (!ovData) { setHtmlIfChanged(host, ovPendingHtml(4)); return; }
    const r = ovData.resources && typeof ovData.resources === 'object' ? ovData.resources : {};
    const k = r.apiKeys && typeof r.apiKeys === 'object' ? r.apiKeys : {};
    const row = (label, value, href, warn, hint) => '<div class="ov-res-row' + (warn ? ' ov-tone-warn' : '') + '"' +
      (hint ? ' title="' + escapeAttr(hint) + '"' : '') + '>' +
      '<dt>' + escapeHtml(label) + '</dt><dd>' +
      (href ? '<a class="ov-inline-link" href="' + escapeAttr(href) + '">' + escapeHtml(value) + '</a>' : escapeHtml(value)) + '</dd></div>';
    const keysHref = routeHref('apikeys');
    const html = '<dl class="ov-res">' +
      row(t('upstreams.routesTitle'), ovDash(r.routes, formatInt), '#/forwarding/routes') +
      row(t('overview.res.models'), ovDash(r.models, formatInt), '#/models/pricing', false, t('overview.res.modelsHint')) +
      row(t('nav.modelGroups'), ovDash(r.modelGroups, formatInt), '#/models/groups') +
      row(t('overview.res.keys'), t('overview.res.keysValue', ovDash(k.active, formatInt), ovDash(k.total, formatInt)), keysHref) +
      row(t('overview.res.lowQuota'), ovDash(k.lowQuota, formatInt), routeHref('apikeys', new URLSearchParams({ usage: 'high' })), ovNum(k.lowQuota) > 0, t('overview.res.lowQuotaHint')) +
      row(t('overview.res.expiring'), ovDash(k.expiringSoon, formatInt), keysHref, ovNum(k.expiringSoon) > 0) +
      row(t('overview.res.expired'), ovDash(k.expired, formatInt), routeHref('apikeys', new URLSearchParams({ status: 'expired' })), ovNum(k.expired) > 0) +
      '</dl>';
    setHtmlIfChanged(host, html);
  }

  function bindOverviewEvents() {
    qsa('input[name="ovRange"]').forEach(r => r.addEventListener('change', () => {
      if (!r.checked) return;
      if (r.value === 'custom') {
        // Choosing Custom only reveals the picker; Apply commits.
        const row = $('ovCustomRange');
        const from = $('ovCustomFrom');
        const to = $('ovCustomTo');
        if (from && !from.value) from.value = toLocalInputValue(Date.now() - 24 * 3600000);
        if (to && !to.value) to.value = toLocalInputValue(Date.now());
        if (row) row.classList.remove('hidden');
        return;
      }
      const hours = parseInt(r.value, 10);
      if (!(hours === 0 || OV_RANGE_HOURS.includes(hours))) return;
      ovRange = { hours, from: 0, to: 0 };
      const row = $('ovCustomRange');
      if (row) row.classList.add('hidden');
      loadOverview();
    }));
    const apply = $('ovCustomApply');
    if (apply) apply.addEventListener('click', applyOvCustomRange);
    const refresh = $('ovRefreshBtn');
    if (refresh) refresh.addEventListener('click', () => loadOverview());
    const notices = $('ovNotices');
    if (notices) notices.addEventListener('click', e => {
      if (e.target.closest('[data-ov-retry]')) loadOverview();
    });
    qsa('input[name="ovMetric"]').forEach(r => r.addEventListener('change', () => {
      if (!r.checked || !OV_METRICS.includes(r.value)) return;
      ovMetric = r.value;
      writeListPref('kiro_ov_metric', ovMetric);
      renderOvChart();
    }));
    qsa('input[name="ovTopBy"]').forEach(r => r.addEventListener('change', () => {
      if (!r.checked || !OV_TOP_BY.includes(r.value)) return;
      ovTopBy = r.value;
      writeListPref('kiro_ov_top_by', ovTopBy);
      renderOvTop();
    }));
    // The money toggle lives inside the KPI grid, which is built from JS.
    const kpis = $('ovKpis');
    if (kpis) kpis.addEventListener('change', e => {
      const r = e.target.closest('input[name="ovMoney"]');
      if (!r || !r.checked || !['credits', 'amount'].includes(r.value)) return;
      ovMoney = r.value;
      writeListPref('kiro_ov_money', ovMoney);
      renderOvKpis();
      renderOvChart();
    });
    document.addEventListener('visibilitychange', onOvVisibilityChange);
  }

  // ===== Navigation: route registry and hash router =====
  //
  // ROUTES is the single source of truth for four things that used to be edited
  // in four places: the sidebar rows, which panel is visible, what the URL says,
  // and which long-lived connections a view needs. Adding a view is one entry
  // plus one panel element, so a panel cannot exist while being unreachable from
  // the nav, and a row cannot point at a panel nobody wired up.
  //
  // Hierarchy here is data, not DOM nesting: a child names any panel by id. That
  // is what lets the request log sit under Accounts and the provider statistics
  // under Forwarding without either block of markup moving, and it keeps one
  // visibility mechanism instead of a tab layer plus a pane layer.
  //
  // Panel ids are historical (tabStats, tabLogs) and stay as stable ids; the
  // registry, not the id, says where a view belongs.
  //
  // `key` is the second key of the "g" chord for that view. It sits here rather
  // than in the shortcut layer so one table still answers every question about a
  // view: where it appears, what it shows, what it streams, and how to reach it
  // from the keyboard.
  //
  // `enter` receives the route params (URLSearchParams, empty when the link has
  // none); `leave` runs when another view takes over.
  const ROUTES = [
    // First, so it is also the default view (DEFAULT_ROUTE_ID below).
    { id: 'overview', labelKey: 'tabs.overview', icon: 'fa-gauge-high', panel: 'tabOverview', key: 'o', enter: p => openOverview(p), leave: () => stopOvPolling() },
    {
      id: 'accounts', labelKey: 'tabs.accounts', icon: 'fa-users', children: [
        { id: 'accounts/pool', labelKey: 'nav.accountsPool', panel: 'tabAccounts', key: 'a' },
        { id: 'accounts/logs', labelKey: 'tabs.logs', panel: 'tabLogs', key: 'l', enter: () => loadLogs() },
      ],
    },
    { id: 'settings', labelKey: 'tabs.settings', icon: 'fa-sliders', panel: 'tabSettings', key: 's' },
    { id: 'api', labelKey: 'tabs.api', icon: 'fa-plug', panel: 'tabApi', key: 'i' },
    { id: 'apikeys', labelKey: 'tabs.apikeys', icon: 'fa-key', panel: 'tabApikeys', key: 'k', enter: p => { applyApiKeysParams(p); openApiKeysPage(); } },
    {
      // What is sold: which models a key may call (groups) and what each costs
      // (the price book). Later per-group settings live on the groups page.
      // `aliases` keeps links from before the section existed working.
      id: 'models', labelKey: 'tabs.models', icon: 'fa-cubes', children: [
        { id: 'models/groups', labelKey: 'nav.modelGroups', panel: 'tabModelGroups', key: 'm', enter: () => openModelGroupsPage() },
        { id: 'models/pricing', labelKey: 'tabs.pricing', panel: 'tabPricing', key: 'b', aliases: ['pricing'], enter: () => loadPricing() },
      ],
    },
    {
      id: 'forwarding', labelKey: 'tabs.forwarding', icon: 'fa-diagram-project', children: [
        // The pool list carries per-provider counters, so it needs the stats
        // payload but not the event stream.
        // Entering also re-sorts once: the default order ranks by those counters.
        { id: 'forwarding/providers', labelKey: 'upstreams.providersTitle', panel: 'fwdPaneProviders', key: 'p', enter: p => { applyProvidersParams(p); loadForwardStats().then(() => { resortListIfStale('prov'); revealProviderParam(p); }); } },
        // Routes render from upstreamCache, which loadSettings already filled; the
        // stats payload carries the per-route counters for the stat line and sort.
        { id: 'forwarding/routes', labelKey: 'upstreams.routesTitle', panel: 'fwdPaneRoutes', key: 'r', enter: () => loadForwardStats().then(() => resortListIfStale('route')) },
        { id: 'forwarding/activity', labelKey: 'forward.paneActivity', panel: 'fwdPaneActivity', key: 'e', stream: 'forward', enter: p => { applyActivityParams(p); enterForwardActivity(); } },
        { id: 'forwarding/analytics', labelKey: 'tabs.stats', panel: 'tabStats', key: 't', stream: 'forward', enter: p => { applyStatsParams(p); openStats(); } },
        // The caller leaderboards (Top IPs, Top Keys, ...) share one page with a
        // tab per dimension rather than a sidebar row each. The route id and the
        // panel id predate the tabs and stay, so old links keep working.
        { id: 'forwarding/callers', labelKey: 'tabs.top', panel: 'tabTopIps', key: 'w', stream: 'forward', enter: p => { applyTopParams(p); openTop(); } },
      ],
    },
    { id: 'console', labelKey: 'tabs.console', icon: 'fa-terminal', panel: 'tabConsole', key: 'c', stream: 'console', ownScroller: 'consoleOutput' },
  ];

  const routeIndex = new Map();
  const routePanelIds = [];
  // Leaf routes in sidebar order. This is what [ and ] step through and the order
  // the palette and the shortcut sheet list views in, so all three agree with what
  // the sidebar shows without any of them keeping a second list.
  const routeOrder = [];
  // Second key of the "g" chord -> route. Derived from the same table, so a chord
  // can never name a view that does not exist, and two routes claiming one letter
  // is a boot warning instead of one shortcut silently shadowing the other.
  const routeByKey = Object.create(null);
  ROUTES.forEach(section => {
    routeIndex.set(section.id, section);
    if (section.panel) routePanelIds.push(section.panel);
    if (!section.children) registerLeafRoute(section);
    (section.children || []).forEach(child => {
      child.parent = section;
      routeIndex.set(child.id, child);
      if (child.panel) routePanelIds.push(child.panel);
      registerLeafRoute(child);
    });
  });
  function registerLeafRoute(route) {
    routeOrder.push(route);
    // An alias resolves like the route, and applyHash rewrites it to the real id.
    (route.aliases || []).forEach(alias => routeIndex.set(alias, route));
    if (!route.key) return;
    if (routeByKey[route.key]) {
      console.warn('[nav] shortcut key already taken:', route.key, routeByKey[route.key].id, 'vs', route.id);
      return;
    }
    routeByKey[route.key] = route;
  }

  // A section resolves to its first view, so '#/forwarding' and a click on the
  // section row both land somewhere real.
  function routeLeaf(route) {
    if (!route) return null;
    return route.children ? route.children[0] : route;
  }
  const DEFAULT_ROUTE_ID = routeLeaf(ROUTES[0]).id;

  let activeRoute = null;
  let routerStarted = false;
  // Per-route scroll offsets, view state only: deliberately not persisted, and
  // dropped on reload like any other scroll position.
  const routeScroll = Object.create(null);

  function isActiveRoute(id) {
    return !!activeRoute && activeRoute.id === id;
  }

  function renderNav() {
    const list = $('navList');
    if (!list) return;
    let html = '';
    ROUTES.forEach(section => {
      const target = routeLeaf(section);
      html += '<li>';
      html += '<a class="nav-item" href="#/' + escapeAttr(target.id) + '" data-nav="' + escapeAttr(section.id) + '">' +
        '<i class="fa-solid ' + escapeAttr(section.icon) + ' nav-icon" aria-hidden="true"></i>' +
        '<span data-i18n="' + escapeAttr(section.labelKey) + '"></span></a>';
      if (section.children) {
        html += '<ul class="nav-children">';
        section.children.forEach(child => {
          html += '<li><a class="nav-child" href="#/' + escapeAttr(child.id) + '" data-nav="' + escapeAttr(child.id) + '">' +
            '<span class="nav-dot" aria-hidden="true"></span>' +
            '<span data-i18n="' + escapeAttr(child.labelKey) + '"></span>' +
            '<span class="nav-count" data-nav-count="' + escapeAttr(child.id) + '"></span></a></li>';
        });
        html += '</ul>';
      }
      html += '</li>';
    });
    list.innerHTML = html;
    // A route whose panel element is missing would hide everything and show
    // nothing, which is a blank page with no error. Say it once at boot instead,
    // so a typo in the registry is caught by whoever added it.
    routePanelIds.forEach(id => {
      if (!$(id)) console.warn('[nav] route panel missing from the document:', id);
    });
    syncNavShortcutHints();
  }

  // setNavCount is pushed from the render that knows the number, so the nav does
  // not have to reach into feature state to pull it.
  function setNavCount(routeId, value) {
    const el = document.querySelector('#navList [data-nav-count="' + cssEscape(routeId) + '"]');
    if (!el) return;
    el.textContent = value === null || value === undefined || value === '' ? '' : String(value);
  }

  // aria-current marks the one open view. The section row gets a class only:
  // exactly one element in a set may be current, and the section is not the view.
  function markNavActive(route) {
    const sectionId = (route.parent || route).id;
    qsa('#navList a[data-nav]').forEach(a => {
      const entry = routeIndex.get(a.dataset.nav);
      const isLeafLink = !!entry && !entry.children;
      const current = isLeafLink && a.dataset.nav === route.id;
      if (current) a.setAttribute('aria-current', 'page');
      else a.removeAttribute('aria-current');
      a.classList.toggle('is-active', current);
      if (a.classList.contains('nav-item')) a.classList.toggle('is-current-section', a.dataset.nav === sectionId);
    });
  }

  // Long-lived connections are declared by the route and reconciled here rather
  // than opened and closed by hand in each view: moving between two routes that
  // both want the forward stream keeps the one connection instead of tearing it
  // down and dialling again, and leaving the section always closes it. Both
  // openers are idempotent, which is what makes the diff safe to run on every
  // navigation.
  function syncRouteStreams(route) {
    const want = route && route.stream;
    if (want !== 'forward') closeForwardStream();
    if (want !== 'console') closeConsole();
    if (want === 'forward') openForwardStream();
    if (want === 'console') openConsole();
  }

  function rememberRouteScroll(route) {
    if (!route || route.ownScroller) return;
    routeScroll[route.id] = window.scrollY;
  }

  // Restoring the offset on a plain click, not only on back/forward the way a
  // browser does, is the deliberate part: these views are switched between while
  // editing, and being dropped at the top of a four-screen pool list every time
  // is the cost this whole layout exists to remove. The offset is clamped to the
  // new document and applied twice, because a panel that renders in its enter
  // hook can still be growing when the first pass runs.
  function restoreRouteScroll(route) {
    if (route.ownScroller) { window.scrollTo({ top: 0, behavior: 'auto' }); return; }
    const want = routeScroll[route.id] || 0;
    const apply = () => {
      const max = Math.max(0, document.documentElement.scrollHeight - window.innerHeight);
      window.scrollTo({ top: Math.min(want, max), behavior: 'auto' });
    };
    apply();
    requestAnimationFrame(apply);
  }

  function applyRoute(route, params) {
    if (!route) return;
    params = params || new URLSearchParams();
    const drill = params.toString() !== '';
    // Re-selecting the open view must not scroll it: on mobile the row that was
    // just tapped is the one already showing. A link with params into the open
    // view still applies them (a drill-down from inside the same page).
    if (activeRoute && activeRoute.id === route.id) {
      if (drill && typeof route.enter === 'function') route.enter(params);
      setSidebar(false);
      return;
    }
    if (activeRoute && activeRoute.id === PRICING_ROUTE_ID && pricingIsDirty()) { guardPricingLeave(route, params); return; }
    if (activeRoute && typeof activeRoute.leave === 'function') activeRoute.leave();
    rememberRouteScroll(activeRoute);
    // What "g g" comes back to. Recorded here rather than from the URL so it
    // survives a replaceState, and only when the view really changed.
    if (activeRoute) previousRouteId = activeRoute.id;
    activeRoute = route;
    routePanelIds.forEach(id => {
      const el = $(id);
      if (el) el.classList.toggle('hidden', id !== route.panel);
    });
    markNavActive(route);
    syncRouteStreams(route);
    // Console scrolls in its own overflow pane; every other view scrolls the page.
    scrollNavSetTarget(route.ownScroller ? $(route.ownScroller) : null);
    if (typeof route.enter === 'function') route.enter(params);
    // A drill-down lands on the filters it just set, at the top of the view,
    // not at wherever the view was last scrolled to.
    if (drill) window.scrollTo({ top: 0, behavior: 'auto' });
    else restoreRouteScroll(route);
    setSidebar(false);
  }

  // The URL is a hash, not a path: /admin is one Go handler serving one file, so
  // '/admin/forwarding/routes' would 404 on reload, and a hash also survives
  // whatever prefix an operator reverse-proxies this panel under. Fragments are
  // namespaced with a leading slash so they can never match an element id and
  // trigger the browser's own scroll-to-fragment.
  //
  // A view may take optional params after a '?', like a query string:
  // '#/forwarding/analytics?hours=24'. They are how a drill-down carries the
  // range and the clicked row to the view that owns the detail. Each view's
  // enter hook reads only the params it can apply and ignores the rest, and a
  // link without params behaves exactly as before.
  function splitRouteRef(ref) {
    const raw = String(ref || '');
    const at = raw.indexOf('?');
    return at < 0 ? { id: raw, query: '' } : { id: raw.slice(0, at), query: raw.slice(at + 1) };
  }

  function hashRouteRef() {
    return splitRouteRef((location.hash || '').replace(/^#\/?/, ''));
  }

  // routeHref is the link to a view with optional params.
  function routeHref(id, params) {
    const query = params ? params.toString() : '';
    return '#/' + id + (query ? '?' + query : '');
  }

  // routeParamRange reads a range from route params: hours (one of the preset
  // ranges, 0 for all time) or an explicit from/to in epoch ms. Anything else
  // is no range, so a hand-edited URL cannot ask for a window no page offers.
  const ROUTE_RANGE_HOURS = [0, 1, 6, 24, 168, 720];
  function routeParamRange(params) {
    if (!params) return null;
    if (params.has('from') && params.has('to')) {
      const from = Number(params.get('from'));
      const to = Number(params.get('to'));
      if (Number.isFinite(from) && Number.isFinite(to) && from > 0 && to > from) return { from, to };
    }
    if (params.has('hours')) {
      const hours = Number(params.get('hours'));
      if (ROUTE_RANGE_HOURS.includes(hours)) return { hours };
    }
    return null;
  }

  // Single entry point from the URL to a view, so the address bar and the shown
  // panel cannot disagree: an unknown id falls back to the default, and a section
  // id is rewritten to the view it resolves to rather than left in the URL naming
  // something that is not a view. Params survive that rewrite.
  function applyHash() {
    const ref = hashRouteRef();
    const route = routeLeaf(routeIndex.get(ref.id));
    if (!route) { navigate(DEFAULT_ROUTE_ID, { replace: true }); return; }
    if (route.id !== ref.id) { navigate(route.id + (ref.query ? '?' + ref.query : ''), { replace: true }); return; }
    applyRoute(route, new URLSearchParams(ref.query));
  }

  // navigate takes a route id, optionally with params ('apikeys?status=expired').
  function navigate(id, opts) {
    const ref = splitRouteRef(id);
    const target = routeLeaf(routeIndex.get(ref.id));
    if (!target) return;
    const hash = '#/' + target.id + (ref.query ? '?' + ref.query : '');
    if (location.hash === hash) { applyRoute(target, new URLSearchParams(ref.query)); return; }
    // replace is for the boot fallback: an unknown or empty hash should not
    // leave a history entry nobody can go back to.
    if (opts && opts.replace) {
      history.replaceState(null, '', hash);
      applyRoute(target, new URLSearchParams(ref.query));
      return;
    }
    location.hash = hash; // hashchange drives applyRoute, so there is one path in
  }

  // Started once the main page is visible, which is also what makes a deep link
  // survive the login screen.
  function startRouter() {
    if (routerStarted) return;
    routerStarted = true;
    window.addEventListener('hashchange', applyHash);
    applyHash();
  }

  function setSidebar(open) {
    const page = $('mainPage');
    if (!page) return;
    page.classList.toggle('sidebar-open', open);
    const toggle = $('sidebarToggle');
    if (toggle) toggle.setAttribute('aria-expanded', String(open));
    const backdrop = $('sidebarBackdrop');
    if (backdrop) backdrop.hidden = !open;
  }


  // ===== Keyboard shortcuts =====
  //
  // Two tiers, and the split is deliberate.
  //
  // Cmd/Ctrl+K opens the command palette. It carries a non-printable key, so
  // WCAG 2.1.4 does not apply to it and it keeps working when the character
  // shortcuts below are switched off. That makes the palette the keyboard path
  // that always survives -- including for speech-input users, whose dictation is
  // exactly what single-character shortcuts misfire on -- which is why every view
  // is reachable from it and not only from a chord.
  //
  // g + letter, [ , ] and ? are character-key shortcuts. SC 2.1.4 covers these
  // even though the chord is two keys: its Understanding document is explicit
  // that "pressing G and then A in quick succession" still counts as relying on
  // character keys. The criterion is satisfied here by "Turn off" -- the switch in
  // the shortcut sheet -- rather than by remapping, because a remap UI would put a
  // second, editable source of truth in front of every chord while the sheet and
  // the palette render straight from the route registry.
  //
  // Navigation deliberately avoids modifier combinations: Alt+letter is the
  // accesskey trigger in Chrome, Ctrl/Cmd+digit switches browser tabs, and which
  // combinations are free differs per platform. A chord that needs no modifier
  // cannot collide with any of them, which is the trade this design makes and
  // then pays for with the off switch.
  const CHORD_KEY = 'g';
  const CHORD_TIMEOUT_MS = 1500;
  const PALETTE_MODAL_ID = 'cmdPaletteModal';
  const SHORTCUTS_MODAL_ID = 'shortcutsModal';
  let chordArmed = false;
  let chordTimer = 0;
  let charShortcuts = localStorage.getItem('kiro_char_shortcuts') !== '0';
  let previousRouteId = '';

  // Palette entries that are not views. `run` fires after the palette has closed,
  // so a command may open a dialog of its own; adding one is a single entry.
  const COMMANDS = [
    { id: 'cmd:shortcuts', labelKey: 'shortcuts.title', icon: 'fa-keyboard', keys: ['?'], run: () => openShortcutsSheet() },
    { id: 'cmd:addProvider', labelKey: 'upstreams.addProvider', icon: 'fa-plus', run: () => navigateThen('forwarding/providers', () => openUpstreamModal(null)) },
    { id: 'cmd:addRoute', labelKey: 'upstreams.addRoute', icon: 'fa-plus', run: () => navigateThen('forwarding/routes', () => openRouteModal(null)) },
    { id: 'cmd:addKey', labelKey: 'apiKeys.add', icon: 'fa-plus', run: () => navigateThen('apikeys', () => openApiKeyModal(null, 'create')) },
    { id: 'cmd:addAccount', labelKey: 'accounts.add', icon: 'fa-plus', run: () => navigateThen('accounts/pool', () => showModal('add')) },
    { id: 'cmd:theme', labelKey: 'theme.toggle', icon: 'fa-circle-half-stroke', run: () => toggleTheme() },
    { id: 'cmd:privacy', labelKey: 'privacy.label', icon: 'fa-user-secret', run: () => togglePrivacyMode() },
  ];

  // Navigating and then opening a dialog has to wait for the view: assigning
  // location.hash dispatches hashchange asynchronously, and applyRoute scrolls
  // the page in a frame of its own, which would fight the dialog's scroll lock.
  function navigateThen(routeId, fn) {
    if (isActiveRoute(routeId)) { fn(); return; }
    navigate(routeId);
    requestAnimationFrame(() => requestAnimationFrame(fn));
  }

  // Flip the existing control rather than the state behind it, so the checkbox,
  // localStorage and every masked field stay on the one code path that already
  // owns them.
  function togglePrivacyMode() {
    const box = $('privacyModeToggle');
    if (!box) return;
    box.checked = !box.checked;
    box.dispatchEvent(new Event('change', { bubbles: true }));
  }

  function isApplePlatform() {
    const s = (navigator.platform || navigator.userAgent || '');
    return /Mac|iPhone|iPad|iPod/i.test(s);
  }
  function modKeyLabel() {
    return isApplePlatform() ? '⌘' : 'Ctrl';
  }
  // Alt is Option on a Mac, and it is engraved ⌥ there rather than spelled out, so a
  // tooltip promising "Alt" names a key the operator cannot find on the keyboard.
  function altKeyLabel() {
    return isApplePlatform() ? '⌥' : 'Alt';
  }

  // Vietnamese is the working language here, so palette matching has to be
  // diacritic-blind: "thong ke" must find "Thống kê" and "dinh tuyen" must find
  // "Định tuyến". NFD splits the accents off so they can be stripped, but đ is a
  // letter in its own right and survives decomposition, so it is folded by hand.
  // The index map exists because folding changes length -- one source character
  // can fold to one, two or zero -- and without it a highlight would drift by the
  // number of accents that were removed before it.
  function foldIndexed(s) {
    let folded = '';
    const map = [];
    const src = s == null ? '' : String(s);
    for (let i = 0; i < src.length; i++) {
      let c = src[i].normalize('NFD').replace(/[\u0300-\u036f]/g, '');
      if (c === 'đ') c = 'd';
      else if (c === 'Đ') c = 'D';
      c = c.toLowerCase();
      for (let j = 0; j < c.length; j++) map.push(i);
      folded += c;
    }
    return { folded: folded, map: map };
  }
  function foldPlain(s) {
    return foldIndexed(s).folded;
  }

  // A contiguous hit beats a scattered one, and an earlier hit beats a later one,
  // so typing "rou" puts "Model Routes" above a provider that merely contains the
  // letters. The subsequence fallback is what makes initials work ("fr" -> the
  // Forwarding / Routes row).
  function matchToken(token, haystack) {
    const hay = foldIndexed(haystack);
    const idx = hay.folded.indexOf(token);
    if (idx >= 0) {
      return { score: 1000 - Math.min(idx, 900), start: hay.map[idx], end: hay.map[idx + token.length - 1] + 1 };
    }
    let qi = 0;
    for (let i = 0; i < hay.folded.length && qi < token.length; i++) {
      if (hay.folded[i] === token[qi]) qi++;
    }
    return qi === token.length ? { score: 1 } : null;
  }
  // Every whitespace-separated token has to match, which is what lets a query be
  // typed in any order ("routes forward" finds the same row as "forward routes").
  function matchAllTokens(tokens, haystack) {
    let score = 0;
    let range = null;
    for (let i = 0; i < tokens.length; i++) {
      const m = matchToken(tokens[i], haystack);
      if (!m) return null;
      score += m.score;
      if (!range && m.start !== undefined) range = [m.start, m.end];
    }
    return { score: score, range: range };
  }

  function routeLabelPath(route) {
    return route.parent ? t(route.parent.labelKey) + ' › ' + t(route.labelKey) : t(route.labelKey);
  }

  // One list, built from the registry plus COMMANDS, so the palette cannot offer
  // a view that does not exist or miss one that does.
  function paletteActions() {
    const actions = [];
    routeOrder.forEach(route => {
      actions.push({
        id: 'route:' + route.id,
        group: 'shortcuts.groupViews',
        label: routeLabelPath(route),
        icon: (route.parent || route).icon,
        keys: route.key ? [CHORD_KEY, route.key] : [],
        // The route id joins the haystack so the English name still finds the
        // view while the panel is running in Vietnamese or Chinese.
        extra: route.id,
        // Views outrank commands on a near-tie. Without this, "dinh tuyen" put
        // "Thêm định tuyến" above the Model Routes view purely because the
        // command's label is shorter, so Enter would open a dialog when the user
        // was navigating. Small enough that a real command match still wins.
        bias: 60,
        run: () => navigate(route.id),
      });
    });
    COMMANDS.forEach(cmd => {
      actions.push({
        id: cmd.id,
        group: 'shortcuts.groupCommands',
        label: t(cmd.labelKey),
        icon: cmd.icon,
        keys: cmd.keys || [],
        extra: cmd.id,
        bias: 0,
        run: cmd.run,
      });
    });
    return actions;
  }

  let paletteItems = [];
  let paletteActive = 0;

  function keyCapsHTML(keys) {
    if (!keys || !keys.length) return '';
    return '<span class="cmdk-keys">' + keys.map(k => '<kbd>' + escapeHtml(k) + '</kbd>').join('') + '</span>';
  }
  function highlightLabel(label, range) {
    // A hit inside the searchable extras has no place in the visible label, so it
    // is dropped rather than clamped to a range that would mark the wrong letters.
    if (!range || range[1] > label.length) return escapeHtml(label);
    return escapeHtml(label.slice(0, range[0])) + '<mark>' + escapeHtml(label.slice(range[0], range[1])) +
      '</mark>' + escapeHtml(label.slice(range[1]));
  }

  function renderPaletteList() {
    const list = $('cmdPaletteList');
    const input = $('cmdPaletteInput');
    if (!list || !input) return;
    const tokens = foldPlain(input.value.trim()).split(/\s+/).filter(Boolean);
    const scored = [];
    paletteActions().forEach((action, order) => {
      if (!tokens.length) { scored.push({ action: action, range: null, score: 0, order: order }); return; }
      const m = matchAllTokens(tokens, action.label + ' ' + action.extra + ' ' + action.keys.join(''));
      if (m) scored.push({ action: action, range: m.range, score: m.score + (action.bias || 0), order: order });
    });
    // Registry order is meaningful (it is the sidebar), so it decides ties and is
    // kept outright when there is no query: an unfiltered palette is a launcher,
    // and grouping it the way the sidebar groups is what makes it readable.
    scored.sort((a, b) => b.score - a.score || a.order - b.order);
    paletteItems = scored;
    if (paletteActive >= scored.length) paletteActive = 0;
    let html = '';
    let lastGroup = '';
    scored.forEach((entry, i) => {
      const a = entry.action;
      if (!tokens.length && a.group !== lastGroup) {
        lastGroup = a.group;
        html += '<div class="cmdk-group">' + escapeHtml(t(a.group)) + '</div>';
      }
      html += '<div class="cmdk-item" role="option" id="cmdkOpt' + i + '" data-cmdk-index="' + i +
        '" aria-selected="false">' +
        '<i class="fa-solid ' + escapeAttr(a.icon || 'fa-arrow-right') + ' cmdk-ico" aria-hidden="true"></i>' +
        '<span class="cmdk-label">' + highlightLabel(a.label, entry.range) + '</span>' +
        keyCapsHTML(a.keys) + '</div>';
    });
    if (!scored.length) html = '<div class="cmdk-empty">' + escapeHtml(t('shortcuts.paletteEmpty')) + '</div>';
    list.innerHTML = html;
    const count = $('cmdPaletteCount');
    if (count) count.textContent = scored.length ? String(scored.length) : '';
    syncPaletteActive();
  }

  // The highlighted row is aria-activedescendant, not focus: DOM focus stays in
  // the input or the user could not keep typing, so the row needs both its own
  // visible state and an explicit scroll into view, which is what the browser
  // would have done for real focus.
  function syncPaletteActive() {
    const input = $('cmdPaletteInput');
    const rows = qsa('#cmdPaletteList .cmdk-item');
    if (!input) return;
    rows.forEach((row, i) => {
      const on = i === paletteActive;
      row.classList.toggle('is-active', on);
      row.setAttribute('aria-selected', String(on));
      if (on) {
        input.setAttribute('aria-activedescendant', row.id);
        row.scrollIntoView({ block: 'nearest' });
      }
    });
    if (!rows.length) input.removeAttribute('aria-activedescendant');
  }
  function movePaletteActive(delta) {
    if (!paletteItems.length) return;
    paletteActive = (paletteActive + delta + paletteItems.length) % paletteItems.length;
    syncPaletteActive();
  }

  function paletteIsOpen() {
    return isDialogOpen(PALETTE_MODAL_ID);
  }
  function openCommandPalette() {
    const input = $('cmdPaletteInput');
    if (!input) return;
    input.value = '';
    paletteActive = 0;
    renderPaletteList();
    openDialog(PALETTE_MODAL_ID);
    input.focus({ preventScroll: true });
  }
  function closeCommandPalette() {
    if (!paletteIsOpen()) return;
    closeDialog(PALETTE_MODAL_ID);
  }
  function toggleCommandPalette() {
    if (paletteIsOpen()) closeCommandPalette();
    else openCommandPalette();
  }
  function runPaletteEntry(index) {
    const entry = paletteItems[index];
    if (!entry) return;
    closeCommandPalette();
    // closeDialog hands focus back to whatever had it before the palette, one
    // frame later. A command that opens another dialog has to run after that, or
    // the restore would pull focus straight back out of the new dialog.
    requestAnimationFrame(() => entry.action.run());
  }

  function shortcutRowHTML(label, keys) {
    return '<div class="shortcuts-row"><span class="shortcuts-row-label">' + escapeHtml(label) + '</span>' +
      '<span class="shortcuts-row-keys">' + keys.map(k => '<kbd>' + escapeHtml(k) + '</kbd>').join('') +
      '</span></div>';
  }
  // Rendered from the registry, so the sheet cannot advertise a chord the
  // dispatcher does not honour -- which is the failure mode of every hand-written
  // shortcut list.
  function renderShortcutsSheet() {
    const body = $('shortcutsBody');
    if (!body) return;
    let html = '<div class="shortcuts-group-title">' + escapeHtml(t('shortcuts.groupGlobal')) + '</div>';
    html += shortcutRowHTML(t('shortcuts.palette'), [modKeyLabel(), 'K']);
    html += shortcutRowHTML(t('shortcuts.nextView'), [']']);
    html += shortcutRowHTML(t('shortcuts.prevView'), ['[']);
    html += shortcutRowHTML(t('shortcuts.lastView'), [CHORD_KEY, CHORD_KEY]);
    html += shortcutRowHTML(t('shortcuts.openSheet'), ['?']);
    html += '<div class="shortcuts-group-title">' + escapeHtml(t('shortcuts.groupViews')) + '</div>';
    routeOrder.forEach(route => {
      if (!route.key) return;
      html += shortcutRowHTML(routeLabelPath(route), [CHORD_KEY, route.key]);
    });
    body.innerHTML = html;
    const box = $('charShortcutsToggle');
    if (box) box.checked = charShortcuts;
  }
  function openShortcutsSheet() {
    renderShortcutsSheet();
    openDialog(SHORTCUTS_MODAL_ID);
  }
  function closeShortcutsSheet() {
    closeDialog(SHORTCUTS_MODAL_ID);
  }

  // SC 2.1.4 is satisfied through this switch, so it has to be reachable without
  // using a shortcut: the sidebar button opens the sheet it lives in.
  function setCharShortcuts(on) {
    charShortcuts = !!on;
    localStorage.setItem('kiro_char_shortcuts', charShortcuts ? '1' : '0');
    clearChord();
    syncShortcutUi();
  }
  function syncShortcutUi() {
    const box = $('charShortcutsToggle');
    if (box) box.checked = charShortcuts;
    syncNavShortcutHints();
    if (isDialogOpen(SHORTCUTS_MODAL_ID)) renderShortcutsSheet();
    if (paletteIsOpen()) renderPaletteList();
  }
  // The nav rows carry their chord as a hover hint, which is how the shortcuts get
  // discovered by someone who never presses "?". Dropped entirely rather than
  // greyed out when the shortcuts are off: a hint for a key that does nothing is
  // worse than no hint at all.
  function syncNavShortcutHints() {
    qsa('#navList a[data-nav]').forEach(a => {
      const leaf = routeLeaf(routeIndex.get(a.dataset.nav));
      if (!leaf || !leaf.key || !charShortcuts) { a.removeAttribute('title'); return; }
      a.title = t('shortcuts.navHint', CHORD_KEY + ' ' + leaf.key);
    });
  }

  function isTypingTarget(el) {
    if (!el || !el.tagName) return false;
    if (el.isContentEditable) return true;
    const tag = el.tagName;
    return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT';
  }
  function armChord() {
    chordArmed = true;
    if (chordTimer) clearTimeout(chordTimer);
    chordTimer = setTimeout(clearChord, CHORD_TIMEOUT_MS);
    const hint = $('chordHint');
    if (hint) hint.hidden = false;
  }
  function clearChord() {
    chordArmed = false;
    if (chordTimer) { clearTimeout(chordTimer); chordTimer = 0; }
    const hint = $('chordHint');
    if (hint) hint.hidden = true;
  }
  // [ and ] walk the sidebar in the order it is drawn and wrap at both ends, so
  // flipping between two neighbouring views -- providers and routes, activity and
  // analytics -- is one key with nothing to aim at.
  function stepRoute(delta) {
    if (!routeOrder.length) return;
    const at = activeRoute ? routeOrder.indexOf(activeRoute) : -1;
    const next = routeOrder[(at + delta + routeOrder.length) % routeOrder.length];
    if (next) navigate(next.id);
  }
  // g g returns to the view before this one, and because that view then becomes
  // the previous one, pressing it again comes back: the A-B flip for a pair that
  // is not adjacent in the sidebar.
  function gotoPreviousRoute() {
    if (previousRouteId && routeIndex.get(previousRouteId)) navigate(previousRouteId);
  }

  function handleGlobalKeydown(e) {
    if (!routerStarted) return; // still on the login screen
    // A composing IME turns every keystroke into a candidate: Vietnamese telex
    // input would otherwise fire chords in the middle of a word.
    if (e.isComposing || e.keyCode === 229) return;
    if (e.defaultPrevented) return;
    if (isTypingTarget(e.target)) return;
    // The combobox popover reads its own letters for type-ahead.
    if (document.querySelector('.custom-select.is-open')) return;

    const open = qsa('.modal.active');
    const onlyPalette = !open.length || (open.length === 1 && open[0].id === PALETTE_MODAL_ID);
    const mod = e.metaKey || e.ctrlKey;
    if (mod && !e.altKey && !e.shiftKey && (e.key || '').toLowerCase() === 'k' && onlyPalette) {
      e.preventDefault();
      toggleCommandPalette();
      return;
    }
    // Everything below is a character-key shortcut: hence the switch, and hence
    // never firing over a dialog, which has its own keys and its own focus trap.
    if (open.length || !charShortcuts) return;
    // Leave the browser and the OS their own combinations -- Cmd+G, Ctrl+[,
    // Alt+Arrow -- by acting only on an unmodified key.
    if (mod || e.altKey) return;

    const key = (e.key || '').toLowerCase();
    if (chordArmed) {
      clearChord();
      if (key === CHORD_KEY) { e.preventDefault(); gotoPreviousRoute(); return; }
      const route = routeByKey[key];
      if (route) { e.preventDefault(); navigate(route.id); }
      return; // an unknown second key just disarms, it does not act
    }
    if (key === CHORD_KEY) { e.preventDefault(); armChord(); return; }
    if (key === '[') { e.preventDefault(); stepRoute(-1); return; }
    if (key === ']') { e.preventDefault(); stepRoute(1); return; }
    if (e.key === '?') { e.preventDefault(); openShortcutsSheet(); return; }
  }

  function bindShortcutEvents() {
    document.addEventListener('keydown', handleGlobalKeydown);

    const openBtn = $('shortcutsBtn');
    if (openBtn) openBtn.addEventListener('click', openShortcutsSheet);
    const closeBtn = $('shortcutsModalClose');
    if (closeBtn) closeBtn.addEventListener('click', closeShortcutsSheet);
    bindDialogBackdropClose(SHORTCUTS_MODAL_ID, closeShortcutsSheet);
    const charBox = $('charShortcutsToggle');
    if (charBox) charBox.addEventListener('change', e => setCharShortcuts(e.target.checked));

    const input = $('cmdPaletteInput');
    const list = $('cmdPaletteList');
    if (input) {
      input.addEventListener('input', () => { paletteActive = 0; renderPaletteList(); });
      // The global dispatcher ignores anything typed into a field, so the palette
      // handles its own keys -- including the chord that closes it again.
      input.addEventListener('keydown', e => {
        if ((e.metaKey || e.ctrlKey) && !e.altKey && (e.key || '').toLowerCase() === 'k') {
          e.preventDefault();
          closeCommandPalette();
          return;
        }
        if (e.isComposing) return;
        if (e.key === 'ArrowDown') { e.preventDefault(); movePaletteActive(1); return; }
        if (e.key === 'ArrowUp') { e.preventDefault(); movePaletteActive(-1); return; }
        if (e.key === 'Enter') { e.preventDefault(); runPaletteEntry(paletteActive); }
      });
    }
    if (list) {
      // Hover moves the highlight so the mouse and the keyboard cannot end up
      // pointing at two different rows.
      list.addEventListener('mousemove', e => {
        const row = e.target.closest('.cmdk-item');
        if (!row) return;
        const i = parseInt(row.dataset.cmdkIndex, 10);
        if (isNaN(i) || i === paletteActive) return;
        paletteActive = i;
        syncPaletteActive();
      });
      list.addEventListener('click', e => {
        const row = e.target.closest('.cmdk-item');
        if (!row) return;
        runPaletteEntry(parseInt(row.dataset.cmdkIndex, 10));
      });
    }
    bindDialogBackdropClose(PALETTE_MODAL_ID, closeCommandPalette);
    syncShortcutUi();
  }

  // Event wiring
  function bindLoginEvents() {
    $('loginBtn').addEventListener('click', login);
    $('pwdField').addEventListener('keypress', e => { if (e.key === 'Enter') login(); });

    const pwdToggle = $('pwdToggle');
    if (pwdToggle) {
      pwdToggle.addEventListener('click', () => {
        const f = $('pwdField');
        const willShow = f.type === 'password';
        f.type = willShow ? 'text' : 'password';
        pwdToggle.dataset.shown = String(willShow);
        pwdToggle.setAttribute('aria-label', willShow ? t('login.hidePassword') : t('login.showPassword'));
        pwdToggle.innerHTML = willShow
          ? '<i class="fa-solid fa-eye-slash"></i>'
          : '<i class="fa-solid fa-eye"></i>';
      });
    }
  }

  function bindShellEvents() {
    const checkUpdateBtn = $('checkUpdateBtn');
    if (checkUpdateBtn) checkUpdateBtn.addEventListener('click', () => checkUpdate(true));

    document.body.addEventListener('click', e => {
      if (!e.target.closest('.custom-select')) closeAllCustomSelects();
    });
    // The switcher is a <select>, so it reports through change rather than click.
    // Delegated because both copies (login topbar and sidebar) share the class,
    // and the custom-select overlay re-dispatches change from the hidden native
    // element — the listener has to sit on an ancestor to see it either way.
    document.body.addEventListener('change', e => {
      const ls = e.target.closest('.lang-select');
      if (ls && ls.value !== currentLang) setLang(ls.value);
    });
    window.addEventListener('resize', positionOpenCustomSelects);
    window.addEventListener('scroll', positionOpenCustomSelects, true);

    $('loginThemeToggle').addEventListener('click', toggleTheme);
    $('mainThemeToggle').addEventListener('click', toggleTheme);
    $('logoutBtn').addEventListener('click', logout);

    const sidebarToggle = $('sidebarToggle');
    if (sidebarToggle) sidebarToggle.addEventListener('click', () => {
      setSidebar(!$('mainPage').classList.contains('sidebar-open'));
    });
    const sidebarBackdrop = $('sidebarBackdrop');
    if (sidebarBackdrop) sidebarBackdrop.addEventListener('click', () => setSidebar(false));
    document.addEventListener('keydown', e => { if (e.key === 'Escape') setSidebar(false); });

    qsa('[data-copy]').forEach(btn => btn.addEventListener('click', async () => {
      const id = btn.dataset.copy;
      const target = $(id);
      if (!target) return;
      try {
        await copyText(target.dataset.rawValue || target.textContent);
        toast(t('common.copied'), 'primary');
      } catch (e) {
        toast(t('common.failed'), 'error');
      }
    }));

    // API View buttons
    $('viewModelsBtn').addEventListener('click', showModelsView);
    $('viewStatsBtn').addEventListener('click', showStatsView);
    $('apiViewModalClose').addEventListener('click', closeApiViewModal);
    bindDialogBackdropClose('apiViewModal', closeApiViewModal);

    // Logs tab
    const logsRefreshBtn = $('logsRefreshBtn');
    if (logsRefreshBtn) logsRefreshBtn.addEventListener('click', loadLogs);
    const logsClearBtn = $('logsClearBtn');
    if (logsClearBtn) logsClearBtn.addEventListener('click', clearLogs);
    const logsAuto = $('logsAutoRefresh');
    if (logsAuto) logsAuto.addEventListener('change', toggleLogsAutoRefresh);
    const logsFilterSel = $('logsFilterSelect');
    if (logsFilterSel) logsFilterSel.addEventListener('change', e => {
      logsFilter = e.target.value;
      loadLogs();
    });
  }

  function bindAccountEvents() {
    $('privacyModeToggle').addEventListener('change', e => {
      privacyModeEnabled = e.target.checked;
      localStorage.setItem('privacyMode', privacyModeEnabled);
      renderAccounts();
    });

    $('exportBtn').addEventListener('click', showExportModal);
    $('refreshAllModelsBtn').addEventListener('click', refreshAllModels);
    $('addAccountBtn').addEventListener('click', () => showModal('add'));

    $('selectAllCheckbox').addEventListener('change', e => toggleSelectAll(e.target.checked));
    qsa('[data-batch]').forEach(b => b.addEventListener('click', () => {
      const a = b.dataset.batch;
      if (a === 'refreshModels') batchRefreshModels();
      else if (a === 'delete') batchDelete();
      else batchAction(a);
    }));

    $('filterSearch').addEventListener('input', onFilterChange);
    $('filterStatusSelect').addEventListener('change', onFilterChange);

    $('accountsList').addEventListener('click', e => {
      const cb = e.target.closest('.account-checkbox');
      if (cb) {
        toggleSelectAccount(cb.dataset.id);
        const card = cb.closest('.account-card');
        if (card) card.classList.toggle('selected', cb.checked);
        return;
      }
      const btn = e.target.closest('button[data-action]');
      if (!btn) return;
      const id = btn.dataset.id;
      const action = btn.dataset.action;
      if (action === 'refresh') refreshAccount(id, btn.closest('.account-card'));
      else if (action === 'inject') injectAccount(id, btn);
      else if (action === 'detail') showDetail(id);
      else if (action === 'copyJSON') copyAccountJSON(id, btn);
      else if (action === 'toggle') toggleAccount(id, btn.dataset.enabled === 'true');
      else if (action === 'test') testAccount(id);
      else if (action === 'delete') deleteAccount(id);
    });
  }

  function bindSettingsEvents() {
    $('saveRequireApiKeyBtn').addEventListener('click', saveRequireApiKey);
    $('saveOverUsageBtn').addEventListener('click', saveOverUsageConfig);
    $('saveManagedSessionsBtn').addEventListener('click', saveManagedSessionsConfig);
    const saveModelCatalogBtn = $('saveModelCatalogBtn');
    if (saveModelCatalogBtn) saveModelCatalogBtn.addEventListener('click', saveModelCatalogConfig);
    $('saveThinkingBtn').addEventListener('click', saveThinkingConfig);
    $('saveEndpointBtn').addEventListener('click', saveEndpointConfig);
    $('changePasswordBtn').addEventListener('click', changePassword);
    $('saveSecurityBtn').addEventListener('click', saveSecurityConfig);
    $('proxyType').addEventListener('change', onProxyTypeChange);
    $('saveProxyBtn').addEventListener('click', saveProxyConfig);
    $('proxyImportBtn').addEventListener('click', importProxies);
    $('resetStatsBtn').addEventListener('click', resetStats);
    bindApiKeyEvents();
    bindPricingEvents();
    bindUpstreamEvents();
  }

  function bindPromptFilterEvents() {
    $('savePromptFilterBtn').addEventListener('click', savePromptFilter);
    $('addRuleRegexBtn').addEventListener('click', () => addPromptRule('regex'));
    $('addRuleContainsBtn').addEventListener('click', () => addPromptRule('lines-containing'));

    $('promptFilterRules').addEventListener('input', e => {
      const idx = e.target.dataset.ruleIdx;
      const field = e.target.dataset.ruleField;
      if (idx != null && field) promptRules[idx][field] = e.target.value;
    });
    $('promptFilterRules').addEventListener('change', e => {
      if (e.target.dataset.ruleToggle != null) {
        promptRules[e.target.dataset.ruleToggle].enabled = e.target.checked;
        renderPromptRules();
      }
    });
    $('promptFilterRules').addEventListener('click', e => {
      const rm = e.target.closest('[data-rule-remove]');
      if (rm) { promptRules.splice(parseInt(rm.dataset.ruleRemove, 10), 1); renderPromptRules(); }
    });
  }

  function bindMemoryEvents() {
    $('saveMemoryBtn').addEventListener('click', saveMemoryConfig);
    $('memoryWriteMode').addEventListener('change', updateMemoryWriteModeWarning);
    $('saveWebSearchBtn').addEventListener('click', saveWebSearchConfig);
  }

  function bindModalEvents() {
    bindDialogEscape();
    $('addModalClose').addEventListener('click', closeModal);
    $('detailModalClose').addEventListener('click', closeDetailModal);
    $('exportModalClose').addEventListener('click', closeExportModal);
    $('testModalClose').addEventListener('click', closeTestModal);
    $('updateModalClose').addEventListener('click', closeUpdateModal);
    [
      ['addModal', closeModal],
      ['detailModal', closeDetailModal],
      ['exportModal', closeExportModal],
      ['testModal', closeTestModal],
      ['updateModal', closeUpdateModal],
      ['confirmModal', () => closeConfirm(false)],
    ].forEach(([id, fn]) => bindDialogBackdropClose(id, fn));

    $('modalBody').addEventListener('click', e => {
      const m = e.target.closest('[data-method]');
      if (m) { showModal(m.dataset.method); return; }
      const microsoftBack = e.target.closest('[data-microsoft-back]');
      if (microsoftBack) {
        resetMicrosoftFlow(true);
        showModal('add');
        return;
      }
      const g = e.target.closest('[data-modal-goto]');
      if (g) { showModal(g.dataset.modalGoto); return; }
      if (e.target.dataset.closeAdd) closeModal();
    });
  }

  function bindDetailEvents() {
    $('detailBody').addEventListener('click', e => {
      if (e.target.id === 'generateMachineIdBtn') { generateMachineId(); return; }
      const ps = e.target.closest('[data-profile-select]');
      if (ps) { selectProfile(ps.dataset.id, ps.dataset.arn, ps.dataset.region, ps); return; }
      const b = e.target.closest('[data-detail-action]');
      if (!b) return;
      const id = b.dataset.id;
      const a = b.dataset.detailAction;
      if (a === 'saveMachineId') saveMachineId(id);
      else if (a === 'saveWeight') saveWeight(id);
      else if (a === 'toggleOverage') toggleOverageSwitch(id, b);
      else if (a === 'refreshOverage') refreshAccountOverage(id);
      else if (a === 'saveProxyURL') saveProxyURL(id);
      else if (a === 'loadModels') loadModels(id);
      else if (a === 'refreshModels') refreshAccountModels(id);
      else if (a === 'discoverProfiles') discoverProfiles(id);
    });
  }

  function bindTestEvents() {
    $('testBody').addEventListener('click', e => {
      if (e.target.id === 'testLogClear') { clearTestLog(); return; }
      if (e.target.id === 'testModalCancelBtn') { closeTestModal(); return; }
      const run = e.target.closest('#testRunBtn');
      if (run) runTestAccount(run.dataset.id, getTestModelValue());
    });
    $('testBody').addEventListener('keydown', e => {
      if (e.key !== 'Enter') return;
      if (!e.target.closest('#testModelChoice')) return;
      const run = $('testRunBtn');
      if (!run || run.disabled) return;
      e.preventDefault();
      runTestAccount(run.dataset.id, getTestModelValue());
    });
  }

  // ── API View Modal ──
  function closeApiViewModal() {
    closeDialog('apiViewModal');
  }

  function formatUptime(seconds) {
    const d = Math.floor(seconds / 86400);
    const h = Math.floor((seconds % 86400) / 3600);
    const m = Math.floor((seconds % 3600) / 60);
    const s = seconds % 60;
    const parts = [];
    if (d > 0) parts.push(d + (currentLang === 'zh' ? '天' : 'd'));
    if (h > 0) parts.push(h + (currentLang === 'zh' ? '时' : 'h'));
    if (m > 0) parts.push(m + (currentLang === 'zh' ? '分' : 'm'));
    parts.push(s + (currentLang === 'zh' ? '秒' : 's'));
    return parts.join(' ');
  }

  async function showModelsView() {
    const title = $('apiViewTitle');
    const body = $('apiViewBody');
    title.textContent = t('api.viewModelsTitle');
    body.innerHTML = '<div class="api-view-loading"><i class="fa-solid fa-spinner fa-spin"></i> ' + escapeHtml(t('api.loading')) + '</div>';
    openDialog('apiViewModal');

    try {
      const res = await fetch(baseUrl + '/v1/models');
      if (!res.ok) throw new Error('HTTP ' + res.status);
      const data = await res.json();
      const models = data.data || [];
      renderModelsView(body, models);
    } catch (e) {
      body.innerHTML = '<div class="api-view-error"><i class="fa-solid fa-circle-exclamation"></i> ' + escapeHtml(t('api.fetchError') + ': ' + e.message) + '</div>';
    }
  }

  function renderModelsView(container, models) {
    const thinkingSuffix = '-thinking';
    let html = '<div class="api-view-toolbar">';
    html += '<span class="api-view-count">' + escapeHtml(t('api.totalModels').replace('{count}', models.length)) + '</span>';
    html += '<input type="text" class="api-view-search" id="modelsSearchInput" placeholder="' + escapeAttr(t('api.searchModels')) + '" />';
    html += '</div>';
    html += '<div id="modelsGridContainer">';
    html += buildModelsGroupedHtml(models, thinkingSuffix);
    html += '</div>';
    container.innerHTML = html;

    const searchInput = $('modelsSearchInput');
    if (searchInput) {
      searchInput.addEventListener('input', () => {
        const kw = searchInput.value.toLowerCase().trim();
        const filtered = kw ? models.filter(m => (m.id || '').toLowerCase().includes(kw) || (m.owned_by || '').toLowerCase().includes(kw)) : models;
        $('modelsGridContainer').innerHTML = buildModelsGroupedHtml(filtered, thinkingSuffix);
      });
    }
  }

  // SVG icons for model providers (inline style forces size over Tailwind preflight)
  const _svgStyle = 'style="width:1.375rem;height:1.375rem;max-width:1.375rem;max-height:1.375rem;flex:none;display:block"';
  const MODEL_SVGS = {
    claude: '<svg ' + _svgStyle + ' viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><path fill="currentColor" d="M4.709 15.955l4.72-2.647.08-.23-.08-.128H9.2l-.79-.048-2.698-.073-2.339-.097-2.266-.122-.571-.121L0 11.784l.055-.352.48-.321.686.06 1.52.103 2.278.158 1.652.097 2.449.255h.389l.055-.157-.134-.098-.103-.097-2.358-1.596-2.552-1.688-1.336-.972-.724-.491-.364-.462-.158-1.008.656-.722.881.06.225.061.893.686 1.908 1.476 2.491 1.833.365.304.145-.103.019-.073-.164-.274-1.355-2.446-1.446-2.49-.644-1.032-.17-.619a2.97 2.97 0 01-.104-.729L6.283.134 6.696 0l.996.134.42.364.62 1.414 1.002 2.229 1.555 3.03.456.898.243.832.091.255h.158V9.01l.128-1.706.237-2.095.23-2.695.08-.76.376-.91.747-.492.584.28.48.685-.067.444-.286 1.851-.559 2.903-.364 1.942h.212l.243-.242.985-1.306 1.652-2.064.73-.82.85-.904.547-.431h1.033l.76 1.129-.34 1.166-1.064 1.347-.881 1.142-1.264 1.7-.79 1.36.073.11.188-.02 2.856-.606 1.543-.28 1.841-.315.833.388.091.395-.328.807-1.969.486-2.309.462-3.439.813-.042.03.049.061 1.549.146.662.036h1.622l3.02.225.79.522.474.638-.079.485-1.215.62-1.64-.389-3.829-.91-1.312-.329h-.182v.11l1.093 1.068 2.006 1.81 2.509 2.33.127.578-.322.455-.34-.049-2.205-1.657-.851-.747-1.926-1.62h-.128v.17l.444.649 2.345 3.521.122 1.08-.17.353-.608.213-.668-.122-1.374-1.925-1.415-2.167-1.143-1.943-.14.08-.674 7.254-.316.37-.729.28-.607-.461-.322-.747.322-1.476.389-1.924.315-1.53.286-1.9.17-.632-.012-.042-.14.018-1.434 1.967-2.18 2.945-1.726 1.845-.414.164-.717-.37.067-.662.401-.589 2.388-3.036 1.44-1.882.93-1.086-.006-.158h-.055L4.132 18.56l-1.13.146-.487-.456.061-.746.231-.243 1.908-1.312-.006.006z"/></svg>',
    openai: '<svg ' + _svgStyle + ' viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><path fill="currentColor" d="M9.205 8.658v-2.26c0-.19.072-.333.238-.428l4.543-2.616c.619-.357 1.356-.523 2.117-.523 2.854 0 4.662 2.212 4.662 4.566 0 .167 0 .357-.024.547l-4.71-2.759a.797.797 0 00-.856 0l-5.97 3.473zm10.609 8.8V12.06c0-.333-.143-.57-.429-.737l-5.97-3.473 1.95-1.118a.433.433 0 01.476 0l4.543 2.617c1.309.76 2.189 2.378 2.189 3.948 0 1.808-1.07 3.473-2.76 4.163zM7.802 12.703l-1.95-1.142c-.167-.095-.239-.238-.239-.428V5.899c0-2.545 1.95-4.472 4.591-4.472 1 0 1.927.333 2.712.928L8.23 5.067c-.285.166-.428.404-.428.737v6.898zM12 15.128l-2.795-1.57v-3.33L12 8.658l2.795 1.57v3.33L12 15.128zm1.796 7.23c-1 0-1.927-.332-2.712-.927l4.686-2.712c.285-.166.428-.404.428-.737v-6.898l1.974 1.142c.167.095.238.238.238.428v5.233c0 2.545-1.974 4.472-4.614 4.472zm-5.637-5.303l-4.544-2.617c-1.308-.761-2.188-2.378-2.188-3.948A4.482 4.482 0 014.21 6.327v5.423c0 .333.143.571.428.738l5.947 3.449-1.95 1.118a.432.432 0 01-.476 0zm-.262 3.9c-2.688 0-4.662-2.021-4.662-4.519 0-.19.024-.38.047-.57l4.686 2.71c.286.167.571.167.856 0l5.97-3.448v2.26c0 .19-.07.333-.237.428l-4.543 2.616c-.619.357-1.356.523-2.117.523zm5.899 2.83a5.947 5.947 0 005.827-4.756C22.287 18.339 24 15.84 24 13.296c0-1.665-.713-3.282-1.998-4.448.119-.5.19-.999.19-1.498 0-3.401-2.759-5.947-5.946-5.947-.642 0-1.26.095-1.88.31A5.962 5.962 0 0010.205 0a5.947 5.947 0 00-5.827 4.757C1.713 5.447 0 7.945 0 10.49c0 1.666.713 3.283 1.998 4.448-.119.5-.19 1-.19 1.499 0 3.401 2.759 5.946 5.946 5.946.642 0 1.26-.095 1.88-.309a5.96 5.96 0 004.162 1.713z"/></svg>',
    deepseek: '<svg ' + _svgStyle + ' viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><path fill="currentColor" d="M23.748 4.482c-.254-.124-.364.113-.512.234-.051.039-.094.09-.137.136-.372.397-.806.657-1.373.626-.829-.046-1.537.214-2.163.848-.133-.782-.575-1.248-1.247-1.548-.352-.156-.708-.311-.955-.65-.172-.241-.219-.51-.305-.774-.055-.16-.11-.323-.293-.35-.2-.031-.278.136-.356.276-.313.572-.434 1.202-.422 1.84.027 1.436.633 2.58 1.838 3.393.137.093.172.187.129.323-.082.28-.18.552-.266.833-.055.179-.137.217-.329.14a5.526 5.526 0 01-1.736-1.18c-.857-.828-1.631-1.742-2.597-2.458a11.365 11.365 0 00-.689-.471c-.985-.957.13-1.743.388-1.836.27-.098.093-.432-.779-.428-.872.004-1.67.295-2.687.684a3.055 3.055 0 01-.465.137 9.597 9.597 0 00-2.883-.102c-1.885.21-3.39 1.102-4.497 2.623C.082 8.606-.231 10.684.152 12.85c.403 2.284 1.569 4.175 3.36 5.653 1.858 1.533 3.997 2.284 6.438 2.14 1.482-.085 3.133-.284 4.994-1.86.47.234.962.327 1.78.397.63.059 1.236-.03 1.705-.128.735-.156.684-.837.419-.961-2.155-1.004-1.682-.595-2.113-.926 1.096-1.296 2.746-2.642 3.392-7.003.05-.347.007-.565 0-.845-.004-.17.035-.237.23-.256a4.173 4.173 0 001.545-.475c1.396-.763 1.96-2.015 2.093-3.517.02-.23-.004-.467-.247-.588zM11.581 18c-2.089-1.642-3.102-2.183-3.52-2.16-.392.024-.321.471-.235.763.09.288.207.486.371.739.114.167.192.416-.113.603-.673.416-1.842-.14-1.897-.167-1.361-.802-2.5-1.86-3.301-3.307-.774-1.393-1.224-2.887-1.298-4.482-.02-.386.093-.522.477-.592a4.696 4.696 0 011.529-.039c2.132.312 3.946 1.265 5.468 2.774.868.86 1.525 1.887 2.202 2.891.72 1.066 1.494 2.082 2.48 2.914.348.292.625.514.891.677-.802.09-2.14.11-3.054-.614zm1-6.44a.306.306 0 01.415-.287.302.302 0 01.2.288.306.306 0 01-.31.307.303.303 0 01-.304-.308zm3.11 1.596c-.2.081-.399.151-.59.16a1.245 1.245 0 01-.798-.254c-.274-.23-.47-.358-.552-.758a1.73 1.73 0 01.016-.588c.07-.327-.008-.537-.239-.727-.187-.156-.426-.199-.688-.199a.559.559 0 01-.254-.078c-.11-.054-.2-.19-.114-.358.028-.054.16-.186.192-.21.356-.202.767-.136 1.146.016.352.144.618.408 1.001.782.391.451.462.576.685.914.176.265.336.537.445.848.067.195-.019.354-.25.452z"/></svg>',
    qwen: '<svg ' + _svgStyle + ' viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><path fill="currentColor" d="M12.604 1.34c.393.69.784 1.382 1.174 2.075a.18.18 0 00.157.091h5.552c.174 0 .322.11.446.327l1.454 2.57c.19.337.24.478.024.837-.26.43-.513.864-.76 1.3l-.367.658c-.106.196-.223.28-.04.512l2.652 4.637c.172.301.111.494-.043.77-.437.785-.882 1.564-1.335 2.34-.159.272-.352.375-.68.37-.777-.016-1.552-.01-2.327.016a.099.099 0 00-.081.05 575.097 575.097 0 01-2.705 4.74c-.169.293-.38.363-.725.364-.997.003-2.002.004-3.017.002a.537.537 0 01-.465-.271l-1.335-2.323a.09.09 0 00-.083-.049H4.982c-.285.03-.553-.001-.805-.092l-1.603-2.77a.543.543 0 01-.002-.54l1.207-2.12a.198.198 0 000-.197 550.951 550.951 0 01-1.875-3.272l-.79-1.395c-.16-.31-.173-.496.095-.965.465-.813.927-1.625 1.387-2.436.132-.234.304-.334.584-.335a338.3 338.3 0 012.589-.001.124.124 0 00.107-.063l2.806-4.895a.488.488 0 01.422-.246c.524-.001 1.053 0 1.583-.006L11.704 1c.341-.003.724.032.9.34zm-3.432.403a.06.06 0 00-.052.03L6.254 6.788a.157.157 0 01-.135.078H3.253c-.056 0-.07.025-.041.074l5.81 10.156c.025.042.013.062-.034.063l-2.795.015a.218.218 0 00-.2.116l-1.32 2.31c-.044.078-.021.118.068.118l5.716.008c.046 0 .08.02.104.061l1.403 2.454c.046.081.092.082.139 0l5.006-8.76.783-1.382a.055.055 0 01.096 0l1.424 2.53a.122.122 0 00.107.062l2.763-.02a.04.04 0 00.035-.02.041.041 0 000-.04l-2.9-5.086a.108.108 0 010-.113l.293-.507 1.12-1.977c.024-.041.012-.062-.035-.062H9.2c-.059 0-.073-.026-.043-.077l1.434-2.505a.107.107 0 000-.114L9.225 1.774a.06.06 0 00-.053-.031zm6.29 8.02c.046 0 .058.02.034.06l-.832 1.465-2.613 4.585a.056.056 0 01-.05.029.058.058 0 01-.05-.029L8.498 9.841c-.02-.034-.01-.052.028-.054l.216-.012 6.722-.012z"/></svg>',
    mistral: '<svg ' + _svgStyle + ' viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><path clip-rule="evenodd" fill="currentColor" d="M3.428 3.4h3.429v3.428h3.429v3.429h-.002 3.431V6.828h3.427V3.4h3.43v13.714H24v3.429H13.714v-3.428h-3.428v-3.429h-3.43v3.428h3.43v3.429H0v-3.429h3.428V3.4zm10.286 13.715h3.428v-3.429h-3.427v3.429z"/></svg>',
    gemini: '<svg ' + _svgStyle + ' viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><path fill="currentColor" d="M20.616 10.835a14.147 14.147 0 01-4.45-3.001 14.111 14.111 0 01-3.678-6.452.503.503 0 00-.975 0 14.134 14.134 0 01-3.679 6.452 14.155 14.155 0 01-4.45 3.001c-.65.28-1.318.505-2.002.678a.502.502 0 000 .975c.684.172 1.35.397 2.002.677a14.147 14.147 0 014.45 3.001 14.112 14.112 0 013.679 6.453.502.502 0 00.975 0c.172-.685.397-1.351.677-2.003a14.145 14.145 0 013.001-4.45 14.113 14.113 0 016.453-3.678.503.503 0 000-.975 13.245 13.245 0 01-2.003-.678z"/></svg>',
    meta: '<svg ' + _svgStyle + ' viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><path fill="currentColor" d="M6.897 4c1.915 0 3.516.932 5.43 3.376l.282-.373c.19-.246.383-.484.58-.71l.313-.35C14.588 4.788 15.792 4 17.225 4c1.273 0 2.469.557 3.491 1.516l.218.213c1.73 1.765 2.917 4.71 3.053 8.026l.011.392.002.25c0 1.501-.28 2.759-.818 3.7l-.14.23-.108.153c-.301.42-.664.758-1.086 1.009l-.265.142-.087.04a3.493 3.493 0 01-.302.118 4.117 4.117 0 01-1.33.208c-.524 0-.996-.067-1.438-.215-.614-.204-1.163-.56-1.726-1.116l-.227-.235c-.753-.812-1.534-1.976-2.493-3.586l-1.43-2.41-.544-.895-1.766 3.13-.343.592C7.597 19.156 6.227 20 4.356 20c-1.21 0-2.205-.42-2.936-1.182l-.168-.184c-.484-.573-.837-1.311-1.043-2.189l-.067-.32a8.69 8.69 0 01-.136-1.288L0 14.468c.002-.745.06-1.49.174-2.23l.1-.573c.298-1.53.828-2.958 1.536-4.157l.209-.34c1.177-1.83 2.789-3.053 4.615-3.16L6.897 4zm-.033 2.615l-.201.01c-.83.083-1.606.673-2.252 1.577l-.138.199-.01.018c-.67 1.017-1.185 2.378-1.456 3.845l-.004.022a12.591 12.591 0 00-.207 2.254l.002.188c.004.18.017.36.04.54l.043.291c.092.503.257.908.486 1.208l.117.137c.303.323.698.492 1.17.492 1.1 0 1.796-.676 3.696-3.641l2.175-3.4.454-.701-.139-.198C9.11 7.3 8.084 6.616 6.864 6.616zm10.196-.552l-.176.007c-.635.048-1.223.359-1.82.933l-.196.198c-.439.462-.887 1.064-1.367 1.807l.266.398c.18.274.362.56.55.858l.293.475 1.396 2.335.695 1.114c.583.926 1.03 1.6 1.408 2.082l.213.262c.282.326.529.54.777.673l.102.05c.227.1.457.138.718.138.176.002.35-.023.518-.073.338-.104.61-.32.813-.637l.095-.163.077-.162c.194-.459.29-1.06.29-1.785l-.006-.449c-.08-2.871-.938-5.372-2.2-6.798l-.176-.189c-.67-.683-1.444-1.074-2.27-1.074z"/></svg>',
    zhipu: '<svg ' + _svgStyle + ' viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><path fill="currentColor" d="M11.991 23.503a.24.24 0 00-.244.248.24.24 0 00.244.249.24.24 0 00.245-.249.24.24 0 00-.22-.247l-.025-.001zM9.671 5.365a1.697 1.697 0 011.099 2.132l-.071.172-.016.04-.018.054c-.07.16-.104.32-.104.498-.035.71.47 1.279 1.186 1.314h.366c1.309.053 2.338 1.173 2.286 2.523-.052 1.332-1.152 2.38-2.478 2.327h-.174c-.715.018-1.274.64-1.239 1.368 0 .124.018.23.053.337.209.373.54.658.96.8.75.23 1.517-.125 1.9-.782l.018-.035c.402-.64 1.17-.96 1.92-.711.854.284 1.378 1.226 1.099 2.167a1.661 1.661 0 01-2.077 1.102 1.711 1.711 0 01-.907-.711l-.017-.035c-.2-.323-.463-.58-.851-.711l-.056-.018a1.646 1.646 0 00-1.954.746 1.66 1.66 0 01-1.065.764 1.677 1.677 0 01-1.989-1.279c-.209-.906.332-1.83 1.257-2.043a1.51 1.51 0 01.296-.035h.018c.68-.071 1.151-.622 1.116-1.333a1.307 1.307 0 00-.227-.693 2.515 2.515 0 01-.366-1.403 2.39 2.39 0 01.366-1.208c.14-.195.21-.444.227-.693.018-.71-.506-1.261-1.186-1.332l-.07-.018a1.43 1.43 0 01-.299-.07l-.05-.019a1.7 1.7 0 01-1.047-2.114 1.68 1.68 0 012.094-1.101zm-5.575 10.11c.26-.264.639-.367.994-.27.355.096.633.379.728.74.095.362-.007.748-.267 1.013-.402.41-1.053.41-1.455 0a1.062 1.062 0 010-1.482zm14.845-.294c.359-.09.738.024.992.297.254.274.344.665.237 1.025-.107.36-.396.634-.756.718-.551.128-1.1-.22-1.23-.781a1.05 1.05 0 01.757-1.26zm-.064-4.39c.314.32.49.753.49 1.206 0 .452-.176.886-.49 1.206-.315.32-.74.5-1.185.5-.444 0-.87-.18-1.184-.5a1.727 1.727 0 010-2.412 1.654 1.654 0 012.369 0zm-11.243.163c.364.484.447 1.128.218 1.691a1.665 1.665 0 01-2.188.923c-.855-.36-1.26-1.358-.907-2.228a1.68 1.68 0 011.33-1.038c.593-.08 1.183.169 1.547.652zm11.545-4.221c.368 0 .708.2.892.524.184.324.184.724 0 1.048a1.026 1.026 0 01-.892.524c-.568 0-1.03-.47-1.03-1.048 0-.579.462-1.048 1.03-1.048zm-14.358 0c.368 0 .707.2.891.524.184.324.184.724 0 1.048a1.026 1.026 0 01-.891.524c-.569 0-1.03-.47-1.03-1.048 0-.579.461-1.048 1.03-1.048zm10.031-1.475c.925 0 1.675.764 1.675 1.706s-.75 1.705-1.675 1.705-1.674-.763-1.674-1.705c0-.942.75-1.706 1.674-1.706zm-2.626-.684c.362-.082.653-.356.761-.718a1.062 1.062 0 00-.238-1.028 1.017 1.017 0 00-.996-.294c-.547.14-.881.7-.752 1.257.13.558.675.907 1.225.783zm0 16.876c.359-.087.644-.36.75-.72a1.062 1.062 0 00-.237-1.019 1.018 1.018 0 00-.985-.301 1.037 1.037 0 00-.762.717c-.108.361-.017.754.239 1.028.245.263.606.377.953.305l.043-.01zM17.19 3.5a.631.631 0 00.628-.64c0-.355-.279-.64-.628-.64a.631.631 0 00-.628.64c0 .355.28.64.628.64zm-10.38 0a.631.631 0 00.628-.64c0-.355-.28-.64-.628-.64a.631.631 0 00-.628.64c0 .355.279.64.628.64zm-5.182 7.852a.631.631 0 00-.628.64c0 .354.28.639.628.639a.63.63 0 00.627-.606l.001-.034a.62.62 0 00-.628-.64zm5.182 9.13a.631.631 0 00-.628.64c0 .355.279.64.628.64a.631.631 0 00.628-.64c0-.355-.28-.64-.628-.64zm10.38.018a.631.631 0 00-.628.64c0 .355.28.64.628.64a.631.631 0 00.628-.64c0-.355-.279-.64-.628-.64zm5.182-9.148a.631.631 0 00-.628.64c0 .354.279.639.628.639a.631.631 0 00.628-.64c0-.355-.28-.64-.628-.64zm-.384-4.992a.24.24 0 00.244-.249.24.24 0 00-.244-.249.24.24 0 00-.244.249c0 .142.122.249.244.249zM11.991.497a.24.24 0 00.245-.248A.24.24 0 0011.99 0a.24.24 0 00-.244.249c0 .133.108.236.223.247l.021.001zM2.011 6.36a.24.24 0 00.245-.249.24.24 0 00-.244-.249.24.24 0 00-.244.249.24.24 0 00.244.249zm0 11.263a.24.24 0 00-.243.248.24.24 0 00.244.249.24.24 0 00.244-.249.252.252 0 00-.244-.248zm19.995-.018a.24.24 0 00-.245.248.24.24 0 00.245.25.24.24 0 00.244-.25.252.252 0 00-.244-.248z"/></svg>',
    minimax: '<svg ' + _svgStyle + ' viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><path fill="currentColor" d="M16.278 2c1.156 0 2.093.927 2.093 2.07v12.501a.74.74 0 00.744.709.74.74 0 00.743-.709V9.099a2.06 2.06 0 012.071-2.049A2.06 2.06 0 0124 9.1v6.561a.649.649 0 01-.652.645.649.649 0 01-.653-.645V9.1a.762.762 0 00-.766-.758.762.762 0 00-.766.758v7.472a2.037 2.037 0 01-2.048 2.026 2.037 2.037 0 01-2.048-2.026v-12.5a.785.785 0 00-.788-.753.785.785 0 00-.789.752l-.001 15.904A2.037 2.037 0 0113.441 22a2.037 2.037 0 01-2.048-2.026V18.04c0-.356.292-.645.652-.645.36 0 .652.289.652.645v1.934c0 .263.142.506.372.638.23.131.514.131.744 0a.734.734 0 00.372-.638V4.07c0-1.143.937-2.07 2.093-2.07zm-5.674 0c1.156 0 2.093.927 2.093 2.07v11.523a.648.648 0 01-.652.645.648.648 0 01-.652-.645V4.07a.785.785 0 00-.789-.78.785.785 0 00-.789.78v14.013a2.06 2.06 0 01-2.07 2.048 2.06 2.06 0 01-2.071-2.048V9.1a.762.762 0 00-.766-.758.762.762 0 00-.766.758v3.8a2.06 2.06 0 01-2.071 2.049A2.06 2.06 0 010 12.9v-1.378c0-.357.292-.646.652-.646.36 0 .653.29.653.646V12.9c0 .418.343.757.766.757s.766-.339.766-.757V9.099a2.06 2.06 0 012.07-2.048 2.06 2.06 0 012.071 2.048v8.984c0 .419.343.758.767.758.423 0 .766-.339.766-.758V4.07c0-1.143.937-2.07 2.093-2.07z"/></svg>',
    proxy: '<svg ' + _svgStyle + ' viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><path fill="currentColor" d="M12 2l3.09 6.26L22 9.27l-5 4.87 1.18 6.88L12 17.77l-6.18 3.25L7 14.14 2 9.27l6.91-1.01L12 2z"/></svg>'
  };

  function getModelFamily(id) {
    const lower = id.toLowerCase();
    if (lower.startsWith('claude-') || lower.startsWith('anthropic')) return 'claude';
    if (lower.startsWith('gpt-') || lower === 'o1' || lower.startsWith('o1-') || lower.startsWith('o3-') || lower.startsWith('o4-')) return 'openai';
    if (lower.startsWith('deepseek')) return 'deepseek';
    if (lower.startsWith('qwen') || lower.startsWith('qwq') || lower.startsWith('qvq')) return 'qwen';
    if (lower.startsWith('glm') || lower.startsWith('chatglm') || lower.startsWith('zhipu') || lower.startsWith('codegeex')) return 'zhipu';
    if (lower.startsWith('minimax') || lower.startsWith('abab')) return 'minimax';
    if (lower.startsWith('mistral') || lower.startsWith('mixtral') || lower.startsWith('codestral')) return 'mistral';
    if (lower.startsWith('gemini') || lower.startsWith('gemma')) return 'gemini';
    if (lower.startsWith('llama') || lower.startsWith('meta-') || lower.startsWith('codellama')) return 'meta';
    if (lower === 'auto' || lower.startsWith('auto')) return 'proxy';
    return 'other';
  }

  function getModelFamilyLabel(family) {
    const labels = {
      claude: 'Claude (Anthropic)',
      openai: 'OpenAI',
      deepseek: 'DeepSeek',
      qwen: 'Qwen (Alibaba)',
      zhipu: 'GLM (Zhipu)',
      minimax: 'MiniMax',
      mistral: 'Mistral AI',
      gemini: 'Gemini (Google)',
      meta: 'LLaMA (Meta)',
      proxy: 'Proxy Aliases',
      other: currentLang === 'zh' ? '其他模型' : 'Other'
    };
    return labels[family] || family;
  }

  function getModelFamilyColor(family) {
    const colors = {
      claude: '#d97757',
      openai: '#10a37f',
      deepseek: '#4d6bfe',
      qwen: '#615ced',
      zhipu: '#3859ff',
      minimax: '#e1474f',
      mistral: '#ff7000',
      gemini: '#4285f4',
      meta: '#0668e1',
      proxy: '#888888',
      other: '#6b7280'
    };
    return colors[family] || '#6b7280';
  }

  function buildModelsGroupedHtml(models, thinkingSuffix) {
    if (models.length === 0) {
      return '<div class="api-view-loading">' + escapeHtml(t('api.noModels')) + '</div>';
    }

    // Group models by family
    const groups = {};
    const familyOrder = ['claude', 'openai', 'deepseek', 'qwen', 'zhipu', 'minimax', 'mistral', 'gemini', 'meta', 'proxy', 'other'];
    for (const m of models) {
      const family = getModelFamily(m.id || '');
      if (!groups[family]) groups[family] = [];
      groups[family].push(m);
    }

    let html = '';
    for (const family of familyOrder) {
      if (!groups[family] || groups[family].length === 0) continue;
      const familyModels = groups[family];
      const color = getModelFamilyColor(family);
      const svg = MODEL_SVGS[family] || MODEL_SVGS.proxy;
      const label = getModelFamilyLabel(family);

      html += '<div class="model-group">';
      html += '<div class="model-group-header">';
      html += '<span class="model-group-icon" style="color:' + color + '">' + svg + '</span>';
      html += '<span class="model-group-title">' + escapeHtml(label) + '</span>';
      html += '<span class="model-group-count">' + familyModels.length + '</span>';
      html += '</div>';
      html += '<div class="model-group-grid">';

      for (const m of familyModels) {
        const id = m.id || '';
        const isThinking = id.endsWith(thinkingSuffix);
        const supportsImage = m.supports_image || false;

        html += '<div class="model-item">';
        html += '<div class="model-info">';
        html += '<div class="model-name">' + escapeHtml(id) + '</div>';
        html += '<div class="model-badges">';
        if (isThinking) html += '<span class="model-badge model-badge--thinking"><i class="fa-solid fa-brain"></i> thinking</span>';
        if (supportsImage) html += '<span class="model-badge model-badge--image"><i class="fa-solid fa-image"></i> vision</span>';
        html += '</div>';
        html += '</div>';
        html += '</div>';
      }

      html += '</div></div>';
    }
    return html;
  }

  async function showStatsView() {
    const title = $('apiViewTitle');
    const body = $('apiViewBody');
    title.textContent = t('api.viewStatsTitle');
    body.innerHTML = '<div class="api-view-loading"><i class="fa-solid fa-spinner fa-spin"></i> ' + escapeHtml(t('api.loading')) + '</div>';
    openDialog('apiViewModal');

    try {
      const res = await api('/status');
      if (!res.ok) throw new Error('HTTP ' + res.status);
      const d = await res.json();
      renderStatsView(body, d);
    } catch (e) {
      body.innerHTML = '<div class="api-view-error"><i class="fa-solid fa-circle-exclamation"></i> ' + escapeHtml(t('api.fetchError') + ': ' + e.message) + '</div>';
    }
  }

  function renderStatsView(container, d) {
    const version = String(d.version || currentVersion || '-').replace(/^v/i, '');
    let html = '<div class="stats-view-grid">';
    html += statsCard(t('api.statsVersion'), version, '');
    html += statsCard(t('api.statsAccounts'), d.accounts || 0, '');
    html += statsCard(t('api.statsAvailable'), d.available || 0, 'success');
    html += statsCard(t('api.statsTotalReqs'), formatNum(d.totalRequests || 0), 'info');
    html += statsCard(t('api.statsSuccessReqs'), formatNum(d.successRequests || 0), 'success');
    html += statsCard(t('api.statsFailedReqs'), formatNum(d.failedRequests || 0), 'danger');
    html += statsCard(t('api.statsTotalTokens'), formatNum(d.totalTokens || 0), '');
    html += statsCard(t('api.statsTotalCredits'), formatNumber(d.totalCredits || 0, 2), 'info');
    html += '</div>';
    if (d.uptime !== undefined) {
      html += '<div class="stats-view-uptime"><i class="fa-solid fa-clock"></i> ' + escapeHtml(t('api.statsUptime')) + ': <strong>' + escapeHtml(formatUptime(d.uptime)) + '</strong></div>';
    }
    container.innerHTML = html;
  }

  function statsCard(label, value, variant) {
    const cls = variant ? ' stats-view-item--' + variant : '';
    return '<div class="stats-view-item' + cls + '"><div class="stats-view-value">' + escapeHtml(String(value)) + '</div><div class="stats-view-label">' + escapeHtml(label) + '</div></div>';
  }

  function wireEvents() {
    bindLoginEvents();
    bindShellEvents();
    bindAccountEvents();
    bindSettingsEvents();
    bindPromptFilterEvents();
    bindMemoryEvents();
    bindTokenOptEvents();
    bindModalEvents();
    bindDetailEvents();
    bindTestEvents();
    bindConsoleEvents();
    bindForwardEvents();
    bindStatsEvents();
    bindOverviewEvents();
    bindShortcutEvents();
  }

  // Init
  async function init() {
    // Route panels are hidden at boot and shown by the router, so a scroll offset
    // the browser restored from the previous visit would land in the wrong view.
    if ('scrollRestoration' in history) history.scrollRestoration = 'manual';
    initTheme();
    await loadLocale(currentLang);
    if (currentLang !== 'en') await loadLocale('en');
    renderNav();
    applyTranslations();
    initCustomSelectObserver();
    initPrivacyMode();
    initRememberMe();
    initApiAddrSelect();
    initScrollNav();
    const yr = $('footerYear');
    if (yr) yr.textContent = new Date().getFullYear();
    wireEvents();
    if (password) tryAutoLogin();
    // Paused while the browser tab is hidden: nobody is reading the figures.
    setInterval(() => {
      if (document.hidden) return;
      if (!$('mainPage').classList.contains('hidden')) loadStats();
    }, 10000);
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
