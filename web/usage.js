(() => {
  'use strict';

  const $ = (id) => document.getElementById(id);
  const qsa = (sel, root) => Array.from((root || document).querySelectorAll(sel));
  // The public brand is the same in every language, so it is not a locale string.
  const BRAND = 'VibeCC';
  // The browser bar follows the page background of the applied theme.
  const THEME_COLOR = { light: '#fafafa', dark: '#050505' };
  const SUPPORTED = ['zh', 'en', 'vi'];
  const LOCALES = { en: 'en-US', vi: 'vi-VN', zh: 'zh-CN' };
  const RANGES = ['LIVE', '1H', '6H', '24H', '7D', '30D', 'CUSTOM'];
  // Named ranges are rolling windows, so a live event belongs in them.
  const RANGE_SECONDS = { LIVE: 3600, '1H': 3600, '6H': 6 * 3600, '24H': 86400, '7D': 7 * 86400, '30D': 30 * 86400 };
  // Chart metrics. Each is drawn from the /usage points on the client, so a new
  // metric never needs a server change.
  const METRICS = ['requests', 'tokens', 'cache', 'latency', 'ttfb', 'success_rate', 'credits'];
  // Links shared before the redesign named the old per-field metrics.
  const LEGACY_METRIC = {
    requests_attempted: 'requests', requests_quota_consumed: 'requests',
    input_tokens: 'tokens', output_tokens: 'tokens', total_tokens: 'tokens'
  };
  const ENDPOINTS = { openai: 'OpenAI', claude: 'Claude', responses: 'Responses' };
  const MAX_RANGE_SEC = 365 * 24 * 3600;
  const MAX_DEDUPE = 2048;
  const RECONCILE_MS = 45000;
  const SESSION_RETRY_MS = 5000;
  const SSE = {
    CONNECTING: 'CONNECTING',
    LIVE: 'LIVE',
    RECONNECTING: 'RECONNECTING',
    OFFLINE: 'OFFLINE',
    SESSION_EXPIRED: 'SESSION_EXPIRED'
  };

  // Every translated string is named by its full key here. Building a key from a
  // runtime value ('portal.sse.' + state) is how a raw key once reached the
  // screen; full keys can be checked against the locale files.
  const SSE_LABEL = {
    CONNECTING: 'portal.sse.connecting',
    LIVE: 'portal.sse.live',
    RECONNECTING: 'portal.sse.reconnecting',
    OFFLINE: 'portal.sse.offline',
    SESSION_EXPIRED: 'portal.sse.expired'
  };
  const RANGE_LABEL = {
    LIVE: 'portal.range.live', '1H': 'portal.range.1h', '6H': 'portal.range.6h', '24H': 'portal.range.24h',
    '7D': 'portal.range.7d', '30D': 'portal.range.30d', CUSTOM: 'portal.range.custom'
  };
  const SCOPE_LABEL = {
    LIVE: 'portal.scope.1h', '1H': 'portal.scope.1h', '6H': 'portal.scope.6h', '24H': 'portal.scope.24h',
    '7D': 'portal.scope.7d', '30D': 'portal.scope.30d', CUSTOM: 'portal.scope.custom'
  };
  // Keys are the server's request results (PublicEvent.result): the stored
  // outcome, or "incomplete" for an answer a limit cut short. The order is the
  // filter's order.
  const STATUS_LABEL = {
    success: 'portal.success', incomplete: 'portal.incomplete', refused: 'portal.refused',
    failed: 'portal.failed', cancelled: 'portal.cancelled', rejected: 'portal.rejected'
  };
  // Refusal categories the provider names (Anthropic stop_details.category).
  // An unknown category is shown as sent.
  const REFUSAL_LABEL = {
    cyber: 'portal.refusal.cyber', bio: 'portal.refusal.bio', frontier_llm: 'portal.refusal.frontier_llm',
    reasoning_extraction: 'portal.refusal.reasoning_extraction', general_harms: 'portal.refusal.general_harms'
  };
  const KEY_STATUS_LABEL = {
    active: 'portal.status.active', disabled: 'portal.status.disabled',
    expired: 'portal.status.expired', exhausted: 'portal.status.exhausted'
  };
  const PERIOD_LABEL = {
    lifetime: 'portal.totals.lifetime', daily: 'portal.totals.daily',
    weekly: 'portal.totals.weekly', monthly: 'portal.totals.monthly'
  };
  const ERROR_LABEL = {
    validation_error: 'portal.error.validation_error',
    authentication_failed: 'portal.error.authentication_failed',
    api_key_disabled: 'portal.error.api_key_disabled',
    api_key_expired: 'portal.error.api_key_expired',
    model_not_allowed: 'portal.error.model_not_allowed',
    request_quota_exceeded: 'portal.error.request_quota_exceeded',
    token_quota_exceeded: 'portal.error.token_quota_exceeded',
    credit_quota_exceeded: 'portal.error.credit_quota_exceeded',
    model_not_priced: 'portal.error.model_not_priced',
    insufficient_quota: 'portal.error.insufficient_quota',
    no_available_accounts: 'portal.error.no_available_accounts',
    provider_rate_limited: 'portal.error.provider_rate_limited',
    provider_error: 'portal.error.provider_error',
    provider_timeout: 'portal.error.provider_timeout',
    provider_unavailable: 'portal.error.provider_unavailable',
    provider_rejected: 'portal.error.provider_rejected',
    client_cancelled: 'portal.error.client_cancelled',
    server_timeout: 'portal.error.server_timeout',
    internal_error: 'portal.error.internal_error',
    unsettled_reservation: 'portal.error.unsettled_reservation'
  };
  const API_ERROR_LABEL = {
    network: 'portal.err.network',
    invalid_range: 'portal.err.invalid_range',
    range_too_large: 'portal.err.range_too_large',
    invalid_cursor: 'portal.err.invalid_cursor',
    invalid_metric: 'portal.err.invalid_metric',
    invalid_filter: 'portal.err.invalid_filter',
    invalid_api_key: 'portal.err.invalid_api_key',
    api_key_disabled: 'portal.err.api_key_disabled',
    api_key_expired: 'portal.err.api_key_expired',
    portal_session_expired: 'portal.err.portal_session_expired'
  };
  const METRIC_LABEL = {
    requests: 'portal.metric.requests', tokens: 'portal.metric.tokens', cache: 'portal.metric.cache',
    latency: 'portal.metric.latency', ttfb: 'portal.metric.ttfb', success_rate: 'portal.metric.success_rate',
    credits: 'portal.metric.credits'
  };
  const BUCKET_LABEL = {
    '1m': 'portal.bucket.1m', '5m': 'portal.bucket.5m', '15m': 'portal.bucket.15m', '1h': 'portal.bucket.1h'
  };

  const dict = {};
  // A language picked on any of the app's pages is kept. Until then the page
  // follows the browser's preferred languages, in order, and falls back to
  // English.
  function browserLang() {
    const prefs = navigator.languages && navigator.languages.length ? navigator.languages : [navigator.language];
    for (const tag of prefs) {
      const l = String(tag || '').slice(0, 2).toLowerCase();
      if (SUPPORTED.includes(l)) return l;
    }
    return 'en';
  }
  let lang = localStorage.getItem('kiro_lang');
  if (!SUPPORTED.includes(lang)) lang = browserLang();

  function t(key, ...args) {
    let text = dict[key] || key;
    args.forEach((arg, idx) => { text = String(text).replace('{' + idx + '}', arg); });
    return text;
  }

  const locale = () => LOCALES[lang] || 'en-US';

  const EYE = '<svg class="ico-eye" viewBox="0 0 24 24" aria-hidden="true"><path fill="currentColor" d="M12 5c5.2 0 9.3 3.4 10.6 7-1.3 3.6-5.4 7-10.6 7S2.7 15.6 1.4 12C2.7 8.4 6.8 5 12 5zm0 2C8.1 7 4.9 9.3 3.6 12 4.9 14.7 8.1 17 12 17s7.1-2.3 8.4-5C19.1 9.3 15.9 7 12 7zm0 2.2a2.8 2.8 0 1 1 0 5.6 2.8 2.8 0 0 1 0-5.6z"/></svg>';
  const EYE_OFF = '<svg class="ico-eye" viewBox="0 0 24 24" aria-hidden="true"><path fill="currentColor" d="M2.1 3.5 3.5 2.1 21.9 20.5 20.5 21.9l-3.1-3.1A11.4 11.4 0 0 1 12 19C6.8 19 2.7 15.6 1.4 12c.6-1.6 1.7-3.1 3.2-4.3L2.1 3.5zM12 7c3.9 0 7.1 2.3 8.4 5-.6 1.4-1.6 2.6-2.9 3.6l-1.8-1.8A3.8 3.8 0 0 0 12 8.2c-.3 0-.6 0-.9.1L9.1 6.3C10 7.1 11 7 12 7zm-3.8 5.2 4.6 4.6A3.8 3.8 0 0 1 8.2 12.2z"/></svg>';
  const ICON_COPY = '<svg viewBox="0 0 24 24" aria-hidden="true"><path fill="currentColor" d="M8 3h10a3 3 0 0 1 3 3v10h-2V6a1 1 0 0 0-1-1H8V3zM5 7h10a2 2 0 0 1 2 2v11a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V9a2 2 0 0 1 2-2zm0 2v11h10V9H5z"/></svg>';
  const ICON_CHECK = '<svg viewBox="0 0 24 24" aria-hidden="true"><path fill="currentColor" d="M9.5 16.2 5.3 12l-1.4 1.4 5.6 5.6L20.1 8.4 18.7 7z"/></svg>';
  const ICON_BOLT = '<svg viewBox="0 0 24 24" aria-hidden="true"><path fill="currentColor" d="M13 2 4 14h6l-1 8 9-12h-6z"/></svg>';

  function applyI18n() {
    qsa('[data-i18n]').forEach((el) => { el.textContent = t(el.dataset.i18n); });
    qsa('[data-i18n-placeholder]').forEach((el) => { el.placeholder = t(el.dataset.i18nPlaceholder); });
    qsa('[data-i18n-aria-label]').forEach((el) => { el.setAttribute('aria-label', t(el.dataset.i18nAriaLabel)); });
    const toggle = $('gateKeyToggle');
    if (toggle) {
      const shown = toggle.dataset.shown === 'true';
      toggle.setAttribute('aria-label', shown ? t('portal.hideKey') : t('portal.showKey'));
    }
    document.title = t('portal.title') + ' · ' + BRAND;
    document.documentElement.lang = lang;
  }

  async function loadI18n() {
    try {
      const res = await fetch('/locales/' + lang + '.json?v=' + Date.now(), { cache: 'no-store' });
      if (res.ok) {
        Object.keys(dict).forEach((k) => { delete dict[k]; });
        Object.assign(dict, await res.json());
      }
    } catch (e) { /* keep keys */ }
    applyI18n();
    fillLangSelects();
  }

  function applyTheme() {
    const pref = localStorage.getItem('kiro_theme') || 'system';
    const dark = pref === 'dark' || (pref === 'system' && window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches);
    document.documentElement.classList.toggle('dark', dark);
    qsa('meta[name="theme-color"]').forEach((m) => { m.content = THEME_COLOR[dark ? 'dark' : 'light']; });
  }

  function fillLangSelects() {
    ['gateLang', 'dashLang'].forEach((id) => {
      const el = $(id);
      if (!el) return;
      el.innerHTML = SUPPORTED.map((l) => '<option value="' + l + '"' + (l === lang ? ' selected' : '') + '>' + escapeHtml(t('lang.' + l)) + '</option>').join('');
    });
  }

  function escapeHtml(s) {
    return String(s == null ? '' : s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  }

  function show(el, on) {
    if (el) el.classList.toggle('hidden', !on);
  }

  function banner(id, msg) {
    const el = $(id);
    if (!el) return;
    if (!msg) { show(el, false); return; }
    el.textContent = msg;
    show(el, true);
  }

  let noticeTimer = null;
  function notice(msg) {
    const el = $('notice');
    clearTimeout(noticeTimer);
    if (!msg) { show(el, false); return; }
    el.textContent = msg;
    show(el, true);
    noticeTimer = setTimeout(() => show(el, false), 10000);
  }

  async function api(path, opts) {
    opts = opts || {};
    opts.credentials = 'same-origin';
    opts.headers = Object.assign({ 'Accept': 'application/json' }, opts.headers || {});
    if (opts.body && !opts.headers['Content-Type']) opts.headers['Content-Type'] = 'application/json';
    return fetch('/portal/api' + path, opts);
  }

  // ---------- URL state ----------

  function readQuery() {
    const u = new URLSearchParams(location.search);
    const q = {
      range: (u.get('range') || 'LIVE').toUpperCase(),
      from: u.get('from') || '',
      to: u.get('to') || '',
      model: u.get('model') || '',
      endpoint: u.get('endpoint') || '',
      status: u.get('status') || '',
      streaming: u.get('streaming') || '',
      error_code: u.get('error_code') || '',
      metric: u.get('metric') || 'requests'
    };
    if (RANGES.indexOf(q.range) < 0) q.range = 'LIVE';
    q.metric = LEGACY_METRIC[q.metric] || q.metric;
    if (METRICS.indexOf(q.metric) < 0) q.metric = 'requests';
    return q;
  }

  function writeQuery(q) {
    const u = new URLSearchParams();
    Object.keys(q).forEach((k) => {
      if (q[k] && !(k === 'metric' && q[k] === 'requests') && !(k === 'range' && q[k] === 'LIVE')) u.set(k, q[k]);
    });
    history.replaceState(null, '', location.pathname + (u.toString() ? '?' + u.toString() : ''));
  }

  function filterQuery(includeRange) {
    const q = state.query;
    const u = new URLSearchParams();
    if (includeRange) {
      u.set('range', q.range);
      if (q.range === 'CUSTOM') {
        u.set('from', q.from);
        u.set('to', q.to);
      }
    }
    if (q.model) u.set('model', q.model);
    if (q.endpoint) u.set('endpoint', q.endpoint);
    if (q.status) u.set('status', q.status);
    if (q.streaming) u.set('streaming', q.streaming);
    if (q.error_code) u.set('error_code', q.error_code);
    return u.toString();
  }

  function hasFilters() {
    const q = state.query;
    return !!(q.model || q.endpoint || q.status || q.streaming || q.error_code);
  }

  function localToUnix(v) {
    if (!v) return 0;
    const n = new Date(v).getTime();
    if (Number.isNaN(n)) return 0;
    return Math.floor(n / 1000);
  }

  function unixToLocal(sec) {
    if (!sec) return '';
    const d = new Date(Number(sec) * 1000);
    const p = (n) => String(n).padStart(2, '0');
    return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + 'T' + p(d.getHours()) + ':' + p(d.getMinutes());
  }

  function validateCustom(fromS, toS) {
    const from = localToUnix(fromS);
    const to = localToUnix(toS);
    if (!from || !to) return t('portal.err.invalid_date');
    if (from >= to) return t('portal.err.fromTo');
    if (to - from > MAX_RANGE_SEC) return t('portal.err.rangeTooLarge');
    return '';
  }

  // ---------- Formatting ----------

  // fmtNum writes an exact count in the page language (tooltips, small counts).
  function fmtNum(n) {
    if (n == null) return t('portal.na');
    return Number(n).toLocaleString(locale());
  }

  // fmtCompact writes a large count as K/M/B/T like the admin UI: one decimal
  // for K and M, two for B and T. Counts under 1,000 stay exact.
  const UNITS = ['K', 'M', 'B', 'T'];
  const UNIT_DIGITS = [1, 1, 2, 2];
  function fmtCompact(n) {
    if (n == null) return t('portal.na');
    n = Number(n) || 0;
    let v = Math.abs(n);
    if (v < 1000) return String(Math.round(n * 100) / 100);
    v /= 1000;
    let i = 0;
    while (i < UNITS.length - 1 && v >= 1000 - 0.5 / 10 ** UNIT_DIGITS[i]) { v /= 1000; i++; }
    return (n < 0 ? '-' : '') + v.toFixed(UNIT_DIGITS[i]) + UNITS[i];
  }

  // fmtMs writes a duration: 850 ms, 34.1s, then minutes and hours once the
  // seconds would reach 60, so a long stream reads 4m 31s rather than 270618 ms.
  function fmtMs(v) {
    if (v == null) return t('portal.na');
    const ms = Number(v);
    if (Math.abs(ms) < 1000) return Math.round(ms) + ' ms';
    const secs = ms / 1000;
    if (secs < 59.95) return secs.toFixed(1) + 's';
    const total = Math.round(secs);
    const h = Math.floor(total / 3600);
    const m = Math.floor(total % 3600 / 60);
    return h ? h + 'h ' + m + 'm' : m + 'm ' + total % 60 + 's';
  }

  function fmtPct(ratio) {
    if (ratio == null || !Number.isFinite(ratio)) return t('portal.na');
    const p = ratio * 100;
    return (p >= 99.95 || p === 0 ? Math.round(p) : p.toFixed(1)) + '%';
  }

  function toDate(v) {
    if (v == null || v === '') return null;
    const d = typeof v === 'number' ? new Date(v * 1000) : new Date(v);
    return Number.isNaN(d.getTime()) ? null : d;
  }

  function fmtDateTime(v) {
    const d = toDate(v);
    return d ? d.toLocaleString(locale(), { dateStyle: 'medium', timeStyle: 'medium' }) : t('portal.na');
  }

  function fmtClock(d, seconds) {
    const o = { hour: '2-digit', minute: '2-digit', hour12: false };
    if (seconds) o.second = '2-digit';
    return d.toLocaleTimeString(locale(), o);
  }

  function fmtShortDate(d) {
    return d.toLocaleDateString(locale(), { day: 'numeric', month: 'short' });
  }

  function sameDay(a, b) { return a.toDateString() === b.toDateString(); }

  function ago(ms) {
    if (!ms) return '';
    const s = Math.max(0, Math.round((Date.now() - ms) / 1000));
    if (s < 5) return t('portal.justNow');
    if (s < 60) return t('portal.secondsAgo', s);
    if (s < 3600) return t('portal.minutesAgo', Math.floor(s / 60));
    if (s < 86400) return t('portal.hoursAgo', Math.floor(s / 3600));
    return t('portal.daysAgo', Math.floor(s / 86400));
  }

  // ---------- State ----------

  const state = {
    query: readQuery(),
    summary: null,
    series: null,
    events: [],
    nextCursor: '',
    hasMore: false,
    retentionDays: 0,
    sse: SSE.CONNECTING,
    lastEventId: 0,
    seen: new Map(),
    models: new Set(),
    source: null,
    clock: null,
    reconcile: null
  };

  function remember(id) {
    if (!id) return true;
    const key = String(id);
    if (state.seen.has(key)) return false;
    state.seen.set(key, true);
    if (state.seen.size > MAX_DEDUPE) state.seen.delete(state.seen.keys().next().value);
    return true;
  }

  function eventInRange(ev) {
    const q = state.query;
    if (q.range === 'CUSTOM' && q.from && q.to) {
      const ts = Date.parse(ev.timestamp);
      if (Number.isNaN(ts)) return false;
      const sec = Math.floor(ts / 1000);
      return sec >= Number(q.from) && sec <= Number(q.to);
    }
    return true;
  }

  function hasCredits() {
    const s = state.summary || {};
    return (s.creditLimit || 0) > 0 || (s.creditsUsed || 0) > 0;
  }

  // ---------- Controls ----------

  function opt(value, label) {
    return '<option value="' + escapeHtml(value) + '">' + escapeHtml(label) + '</option>';
  }

  function fillControls() {
    const q = state.query;
    $('rangeBar').innerHTML = RANGES.map((r) => '<button type="button" data-range="' + r + '" aria-pressed="' + (q.range === r) + '"' +
      (r === 'LIVE' ? ' class="live-chip"' : '') + '>' + escapeHtml(t(RANGE_LABEL[r])) + '</button>').join('');
    show($('customRange'), q.range === 'CUSTOM');
    if (q.range === 'CUSTOM') {
      $('customFrom').value = unixToLocal(q.from);
      $('customTo').value = unixToLocal(q.to);
    }
    $('filterModel').value = q.model;
    $('filterStatus').innerHTML = opt('', t('portal.filter.allStatuses')) +
      Object.keys(STATUS_LABEL).map((s) => opt(s, t(STATUS_LABEL[s]))).join('');
    $('filterStatus').value = q.status;
    $('filterEndpoint').innerHTML = opt('', t('portal.filter.allEndpoints')) +
      Object.keys(ENDPOINTS).map((e) => opt(e, ENDPOINTS[e])).join('');
    $('filterEndpoint').value = q.endpoint;
    $('filterStreaming').innerHTML = opt('', t('portal.filter.allModes')) +
      opt('true', t('portal.streaming.yes')) + opt('false', t('portal.streaming.no'));
    $('filterStreaming').value = q.streaming;
    $('filterError').innerHTML = opt('', t('portal.filter.allErrors')) +
      Object.keys(ERROR_LABEL).map((c) => opt(c, t(ERROR_LABEL[c]))).join('');
    $('filterError').value = q.error_code;
    [['filterModel', q.model], ['filterStatus', q.status], ['filterEndpoint', q.endpoint],
      ['filterStreaming', q.streaming], ['filterError', q.error_code]].forEach(([id, v]) => $(id).classList.toggle('active', !!v));
    show($('clearFilters'), hasFilters());
    fillMetricBar();
  }

  function fillMetricBar() {
    if (state.query.metric === 'credits' && !hasCredits()) state.query.metric = 'requests';
    $('metricBar').innerHTML = METRICS.filter((m) => m !== 'credits' || hasCredits()).map((m) =>
      '<button type="button" data-metric="' + m + '" aria-pressed="' + (state.query.metric === m) + '">' +
      escapeHtml(t(METRIC_LABEL[m])) + '</button>').join('');
  }

  function fillModelOptions() {
    $('modelOptions').innerHTML = Array.from(state.models).sort().map((m) => '<option value="' + escapeHtml(m) + '"></option>').join('');
  }

  // ---------- Header, live state, key totals ----------

  // renderLive shows the connection state only. When the key was last used is
  // in the header, which a live event updates.
  function renderLive() {
    const dot = $('liveDot');
    dot.className = 'live-dot';
    if (state.sse === SSE.LIVE) dot.classList.add('ok');
    else if (state.sse === SSE.RECONNECTING || state.sse === SSE.CONNECTING) dot.classList.add('warn');
    else dot.classList.add('err');
    $('liveLabel').textContent = t(SSE_LABEL[state.sse] || SSE_LABEL.CONNECTING);
  }

  function renderHeader() {
    const s = state.summary || {};
    $('dashName').textContent = s.name || '—';
    $('dashMasked').textContent = s.keyMasked || '';
    const st = s.status || '';
    const pill = $('dashStatus');
    pill.textContent = KEY_STATUS_LABEL[st] ? t(KEY_STATUS_LABEL[st]) : st;
    pill.className = 'status-pill ' + st;
    show(pill, !!st);
    const last = toDate(s.lastUsedAt);
    const lastEl = $('dashLastUsed');
    lastEl.textContent = last ? t('portal.lastUsedAt', ago(last.getTime())) : t('portal.neverUsed');
    lastEl.title = last ? fmtDateTime(s.lastUsedAt) : '';
    $('dashExpiry').textContent = s.expiresAt ? t('portal.expires', fmtDateTime(s.expiresAt)) : '';
    $('dashReset').textContent = s.nextReset ? t('portal.nextReset', fmtDateTime(s.nextReset)) : '';
  }

  // quotaItem draws one limited counter as used / limit with a bar.
  function quotaItem(label, used, limit, fmt) {
    const ratio = limit > 0 ? Math.min(1, (used || 0) / limit) : 0;
    const cls = ratio >= 1 ? ' full' : ratio >= 0.8 ? ' warn' : '';
    return '<span class="quota" title="' + escapeHtml(fmtNum(used || 0) + ' / ' + fmtNum(limit)) + '">' +
      '<span>' + escapeHtml(label) + '</span>' +
      '<span class="quota-bar' + cls + '" role="img" aria-label="' + escapeHtml(fmtPct(ratio)) + '"><i style="width:' + (ratio * 100).toFixed(1) + '%"></i></span>' +
      '<b>' + escapeHtml(fmt(used || 0) + ' / ' + fmt(limit)) + '</b></span>';
  }

  function stat(value, label, title) {
    return '<span class="tot"' + (title ? ' title="' + escapeHtml(title) + '"' : '') + '><b>' + escapeHtml(value) + '</b><span>' + escapeHtml(label) + '</span></span>';
  }

  function renderTotals() {
    const s = state.summary;
    if (!s) return;
    $('totalsTitle').textContent = t(PERIOD_LABEL[s.resetPolicy] || PERIOD_LABEL.lifetime);
    const parts = [];
    const reqUsed = s.requestsQuotaConsumed != null ? s.requestsQuotaConsumed : s.requestsUsed;
    if (s.requestLimit > 0) parts.push(quotaItem(t('portal.totals.requestQuota'), reqUsed, s.requestLimit, fmtCompact));
    else parts.push(stat(fmtCompact(s.requestsAttempted || 0), t('portal.totals.requests'), fmtNum(s.requestsAttempted || 0)));
    parts.push(stat(fmtPct(s.successRate), t('portal.totals.success')));
    if (s.tokenLimit > 0) parts.push(quotaItem(t('portal.totals.tokenQuota'), s.tokensUsed, s.tokenLimit, fmtCompact));
    else parts.push(stat(fmtCompact(s.tokensUsed || 0), t('portal.totals.tokens'), fmtNum(s.tokensUsed || 0)));
    if (s.creditLimit > 0) parts.push(quotaItem(t('portal.totals.creditQuota'), s.creditsUsed, s.creditLimit, fmtCompact));
    else if (s.creditsUsed > 0) parts.push(stat(fmtCompact(s.creditsUsed), t('portal.totals.credits'), fmtNum(s.creditsUsed)));
    if (!(s.requestLimit > 0) && !(s.tokenLimit > 0) && !(s.creditLimit > 0)) {
      parts.push('<span class="muted">' + escapeHtml(t('portal.totals.noLimit')) + '</span>');
    }
    $('totalsBody').innerHTML = parts.join('');
    renderCredit();
  }

  // ---------- Range figures (KPI tiles) ----------

  // rangeTotals adds the /usage points up. Averages are weighted by the count
  // each bucket's average was taken over, so the result equals the average of
  // the requests themselves.
  function rangeTotals() {
    const a = {
      attempted: 0, quota: 0, ok: 0, refused: 0, failed: 0, cancelled: 0, rejected: 0, input: 0, output: 0, total: 0, credits: 0,
      latSum: 0, latN: 0, ttfbSum: 0, ttfbN: 0, read: 0, write: 0, cacheIn: 0
    };
    ((state.series && state.series.points) || []).forEach((p) => {
      const quota = p.requestsQuotaConsumed || 0;
      a.attempted += p.requestsAttempted || 0;
      a.quota += quota;
      a.ok += p.requestsSuccess || 0;
      a.refused += p.requestsRefused || 0;
      a.failed += p.requestsFailed || 0;
      a.cancelled += p.requestsCancelled || 0;
      a.rejected += p.requestsRejected || 0;
      a.input += p.inputTokens || 0;
      a.output += p.outputTokens || 0;
      a.total += p.totalTokens || 0;
      a.credits += p.credits || 0;
      if (p.avgLatencyMs != null && quota) { a.latSum += p.avgLatencyMs * quota; a.latN += quota; }
      const tn = p.ttfbSamples != null ? p.ttfbSamples : quota;
      if (p.avgTtfbMs != null && tn) { a.ttfbSum += p.avgTtfbMs * tn; a.ttfbN += tn; }
      a.read += p.cacheReadTokens || 0;
      a.write += p.cacheWriteTokens || 0;
      a.cacheIn += p.cacheInputTokens || 0;
    });
    return a;
  }

  function chip(cls, label, value) {
    return '<span><i class="dot ' + cls + '"></i>' + escapeHtml(label) + ' <b>' + escapeHtml(value) + '</b></span>';
  }

  function shareBar(parts, label) {
    const sum = parts.reduce((x, p) => x + p[1], 0);
    if (!sum) return '<div class="share" aria-hidden="true"></div>';
    return '<div class="share" role="img" aria-label="' + escapeHtml(label) + '">' +
      parts.filter((p) => p[1] > 0).map((p) => '<i class="' + p[0] + '" style="flex-grow:' + p[1] + '"></i>').join('') + '</div>';
  }

  function kpi(label, valueHtml, subHtml, na) {
    return '<div class="kpi"><div class="kpi-label"><span>' + escapeHtml(label) + '</span></div>' +
      '<div class="kpi-value' + (na ? ' na' : '') + '">' + valueHtml + '</div>' +
      (subHtml ? '<div class="kpi-sub-wrap">' + subHtml + '</div>' : '') + '</div>';
  }

  function scopeLabel() {
    const q = state.query;
    if (q.range === 'CUSTOM' && q.from && q.to) {
      const f = toDate(Number(q.from));
      const e = toDate(Number(q.to));
      if (f && e) return t('portal.scope.custom', fmtShortDate(f) + ' ' + fmtClock(f), fmtShortDate(e) + ' ' + fmtClock(e));
    }
    return t(SCOPE_LABEL[q.range] || SCOPE_LABEL['24H']);
  }

  function renderKpis() {
    const a = rangeTotals();
    const scope = scopeLabel();
    const tiles = [];

    // Requests, with the outcome split; success rate is over requests that
    // reached a provider (rejected ones never did). A refused request reached
    // one and did not succeed.
    const settled = a.ok + a.refused + a.failed + a.cancelled;
    const outcomes = [['c-ok', a.ok], ['c-refused', a.refused], ['c-fail', a.failed], ['c-cancel', a.cancelled], ['c-rej', a.rejected]];
    const reqChips = [chip('c-ok', t('portal.success'), fmtCompact(a.ok))];
    if (a.refused) reqChips.push(chip('c-refused', t('portal.refused'), fmtCompact(a.refused)));
    if (a.failed) reqChips.push(chip('c-fail', t('portal.failed'), fmtCompact(a.failed)));
    if (a.cancelled) reqChips.push(chip('c-cancel', t('portal.cancelled'), fmtCompact(a.cancelled)));
    if (a.rejected) reqChips.push(chip('c-rej', t('portal.rejected'), fmtCompact(a.rejected)));
    tiles.push(kpi(t('portal.kpi.requests'),
      '<span title="' + escapeHtml(fmtNum(a.attempted)) + '">' + escapeHtml(fmtCompact(a.attempted)) + '</span>' + (settled ? '<small>' + escapeHtml(t('portal.kpi.successRate', fmtPct(a.ok / settled))) + '</small>' : ''),
      shareBar(outcomes, reqChips.map((c) => c.replace(/<[^>]+>/g, '')).join(', ')) + '<div class="kpi-sub">' + reqChips.join('') + '</div>'));

    // Tokens.
    const tokSub = [chip('c-in', t('portal.kpi.input'), fmtCompact(a.input)), chip('c-out', t('portal.kpi.output'), fmtCompact(a.output))];
    tiles.push(kpi(t('portal.kpi.tokens'), '<span title="' + escapeHtml(fmtNum(a.total)) + '">' + escapeHtml(fmtCompact(a.total)) + '</span>',
      shareBar([['c-in', a.input], ['c-out', a.output]], '') + '<div class="kpi-sub">' + tokSub.join('') + '</div>'));

    // Cache: read share of the input of requests whose upstream reported cache.
    if (a.cacheIn > 0) {
      const unc = Math.max(0, a.cacheIn - a.read - a.write);
      const cacheChips = [chip('c-read', t('portal.cache.read'), fmtCompact(a.read)), chip('c-write', t('portal.cache.write'), fmtCompact(a.write)),
        chip('c-unc', t('portal.cache.uncached'), fmtCompact(unc))];
      tiles.push(kpi(t('portal.kpi.cache'), escapeHtml(fmtPct(a.read / a.cacheIn)),
        shareBar([['c-read', a.read], ['c-write', a.write], ['c-unc', unc]], cacheChips.map((c) => c.replace(/<[^>]+>/g, '')).join(', ')) +
        '<div class="kpi-sub">' + cacheChips.join('') + '</div>'));
    } else {
      tiles.push(kpi(t('portal.kpi.cache'), escapeHtml(t('portal.na')),
        '<div class="kpi-sub">' + escapeHtml(t(a.attempted ? 'portal.kpi.noCache' : 'portal.kpi.noRequests')) + '</div>', true));
    }

    // Latency.
    const lat = a.latN ? a.latSum / a.latN : null;
    const ttfb = a.ttfbN ? a.ttfbSum / a.ttfbN : null;
    tiles.push(kpi(t('portal.kpi.latency'), escapeHtml(fmtMs(lat)),
      '<div class="kpi-sub"><span>' + escapeHtml(t('portal.kpi.ttfb')) + ' <b>' + escapeHtml(fmtMs(ttfb)) + '</b></span></div>', lat == null));

    $('kpis').innerHTML = tiles.join('');
    $('kpis').setAttribute('aria-label', t('portal.summary') + ' — ' + scope);
    qsa('.kpi-label', $('kpis')).forEach((el) => { el.insertAdjacentHTML('beforeend', '<em>' + escapeHtml(scope) + '</em>'); });
    renderCredit();
  }

  // ---------- Credit card ----------

  // Credits are the billing unit, so every key gets this card: what the
  // selected range cost, the balance of the current quota period, and which
  // models used the credits.
  const MODEL_ROWS = 5;
  const ICON_CREDIT = '<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="9" fill="none" stroke="currentColor" stroke-width="2"/><path d="M15 9.5a3.5 3.5 0 1 0 0 5" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"/></svg>';
  const ICON_WARN = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 3 2 20h20L12 3z" fill="none" stroke="currentColor" stroke-width="2" stroke-linejoin="round"/><path d="M12 10v4M12 17v.5" stroke="currentColor" stroke-width="2" stroke-linecap="round"/></svg>';

  // listPrice is the published price a buyer converts credits with, or null
  // while no price book is published.
  function listPrice() {
    const p = state.summary && state.summary.creditPrice;
    return p && Number(p.unitPrice) > 0 ? p : null;
  }

  function creditUnit() {
    const p = listPrice();
    return (p && p.unitName) || t('portal.credit.unit');
  }

  // fmtMoney uses the currency's own decimals (VND has none). A positive amount
  // that would round to zero keeps two significant digits instead.
  function fmtMoney(v, currency) {
    v = Number(v) || 0;
    try {
      const nf = new Intl.NumberFormat(locale(), { style: 'currency', currency: currency || 'VND' });
      const digits = nf.resolvedOptions().maximumFractionDigits;
      if (v > 0 && v < 0.5 * Math.pow(10, -digits)) {
        return new Intl.NumberFormat(locale(), { style: 'currency', currency: currency || 'VND', maximumSignificantDigits: 2 }).format(v);
      }
      return nf.format(v);
    } catch (e) {
      return fmtNum(Math.round(v)) + ' ' + (currency || '');
    }
  }

  function creditRangeHtml(a, unit) {
    const price = listPrice();
    const charged = a.ok + a.failed + a.cancelled;
    let html = '<div class="kpi-label"><span class="credit-title"><span class="credit-icon">' + ICON_CREDIT + '</span>' +
        '<span id="creditTitle">' + escapeHtml(t('portal.credit.title')) + '</span></span><em>' + escapeHtml(scopeLabel()) + '</em></div>' +
      '<div class="credit-value"><span title="' + escapeHtml(fmtNum(a.credits) + ' ' + unit) + '">' + escapeHtml(fmtCompact(a.credits)) + '</span>' +
        '<small>' + escapeHtml(unit) + '</small></div>';
    if (price) {
      html += '<p class="credit-money" title="' + escapeHtml(t('portal.credit.moneyHint', fmtMoney(price.unitPrice, price.currency), unit)) + '">' +
        escapeHtml(t('portal.credit.money', fmtMoney(a.credits * price.unitPrice / 1e6, price.currency))) + '</p>';
    }
    // Charged requests are the ones that reached a provider; rejected ones
    // never cost credits.
    html += '<p class="credit-line">' + escapeHtml(charged
      ? t('portal.credit.avg', fmtCompact(a.credits / charged), unit)
      : t('portal.kpi.noRequests')) + '</p>';
    return html;
  }

  // creditQuotaHtml shows the key's balance for its current quota period. The
  // warning and exhausted states carry an icon and a sentence, not only colour.
  function creditQuotaHtml(s, unit) {
    const limit = Number(s.creditLimit) || 0;
    const spent = Number(s.creditsUsed) || 0;
    const period = t(PERIOD_LABEL[s.resetPolicy] || PERIOD_LABEL.lifetime);
    let html = '<div class="credit-label"><span>' + escapeHtml(t('portal.credit.quota')) + '</span><em>' + escapeHtml(period) + '</em></div>';
    if (!(limit > 0)) {
      return html + '<p class="credit-nolimit">' + escapeHtml(t('portal.totals.noLimit')) + '</p>' +
        '<p class="credit-line" title="' + escapeHtml(fmtNum(spent) + ' ' + unit) + '">' + escapeHtml(t('portal.credit.used', fmtCompact(spent) + ' ' + unit)) + '</p>';
    }
    const ratio = Math.min(1, spent / limit);
    const level = spent >= limit ? 'full' : ratio >= 0.8 ? 'warn' : '';
    const left = Math.max(0, limit - spent);
    html += '<div class="credit-meter' + (level ? ' ' + level : '') + '" role="img" aria-label="' + escapeHtml(t('portal.credit.usedPct', fmtPct(ratio))) + '">' +
        '<i style="width:' + (ratio * 100).toFixed(1) + '%"></i></div>' +
      '<p class="credit-left"><span title="' + escapeHtml(fmtNum(left) + ' / ' + fmtNum(limit) + ' ' + unit) + '">' +
        escapeHtml(t('portal.credit.left', fmtCompact(left), fmtCompact(limit) + ' ' + unit)) + '</span>' +
        '<span>' + escapeHtml(t('portal.credit.usedPct', fmtPct(ratio))) + '</span></p>';
    if (level) {
      html += '<p class="credit-state ' + level + '" role="status">' + ICON_WARN +
        '<span>' + escapeHtml(t(level === 'full' ? 'portal.credit.out' : 'portal.credit.low')) + '</span></p>';
    }
    if (s.nextReset) html += '<p class="credit-line">' + escapeHtml(t('portal.nextReset', fmtDateTime(s.nextReset))) + '</p>';
    return html;
  }

  function creditModelsHtml(unit) {
    const series = state.series || {};
    const rows = Array.isArray(series.byModel) ? series.byModel : [];
    const total = rows.reduce((sum, r) => sum + (Number(r.credits) || 0), 0);
    let html = '<div class="credit-label"><span>' + escapeHtml(t('portal.credit.byModel')) + '</span></div>';
    if (!rows.length) {
      html += '<p class="credit-line">' + escapeHtml(t('portal.credit.noModels')) + '</p>';
    } else {
      html += '<ul class="credit-models">' + rows.slice(0, MODEL_ROWS).map((r) => {
        const c = Number(r.credits) || 0;
        const share = total > 0 ? c / total : 0;
        const width = share > 0 ? Math.max(share * 100, 1.5) : 0;
        return '<li title="' + escapeHtml(t('portal.credit.modelHint', fmtNum(c), unit, fmtNum(r.requests || 0))) + '">' +
          '<span class="cm-name">' + escapeHtml(r.model || t('portal.na')) + '</span>' +
          '<span class="cm-pct">' + escapeHtml(fmtPct(share)) + '</span>' +
          '<span class="cm-val">' + escapeHtml(fmtCompact(c)) + '</span>' +
          '<span class="cm-bar" aria-hidden="true"><i style="width:' + width.toFixed(1) + '%"></i></span></li>';
      }).join('') + '</ul>';
      if (rows.length > MODEL_ROWS) html += '<p class="credit-line">' + escapeHtml(t('portal.credit.more', rows.length - MODEL_ROWS)) + '</p>';
    }
    // The breakdown comes from raw events; when they do not reach back to the
    // range start the page says where the figures begin.
    const from = Number(series.from) || 0;
    const byFrom = Number(series.byModelFrom) || 0;
    if (from && byFrom > from) html += '<p class="credit-note">' + escapeHtml(t('portal.credit.partial', fmtDateTime(byFrom))) + '</p>';
    return html;
  }

  function renderCredit() {
    const host = $('credit');
    if (!host) return;
    const s = state.summary;
    if (!s) { host.innerHTML = ''; return; }
    const unit = creditUnit();
    host.innerHTML = '<div class="credit-grid">' +
      '<div class="credit-sec cs-range">' + creditRangeHtml(rangeTotals(), unit) + '</div>' +
      '<div class="credit-sec cs-quota">' + creditQuotaHtml(s, unit) + '</div>' +
      '<div class="credit-sec cs-models">' + creditModelsHtml(unit) + '</div></div>';
  }

  // ---------- Chart ----------

  // segmentsFor returns the stacked parts of one bar for the chosen metric.
  function segmentsFor(metric, cacheSeen) {
    const n = (v) => (v == null ? 0 : Number(v) || 0);
    switch (metric) {
      case 'requests':
        return [
          { cls: 'c-ok', label: t('portal.success'), value: (p) => n(p.requestsSuccess) },
          { cls: 'c-refused', label: t('portal.refused'), value: (p) => n(p.requestsRefused) },
          { cls: 'c-fail', label: t('portal.failed'), value: (p) => n(p.requestsFailed) },
          { cls: 'c-cancel', label: t('portal.cancelled'), value: (p) => n(p.requestsCancelled) },
          { cls: 'c-rej', label: t('portal.rejected'), value: (p) => n(p.requestsRejected) }
        ];
      case 'tokens':
        return cacheSeen ? [
          { cls: 'c-read', label: t('portal.cache.read'), value: (p) => n(p.cacheReadTokens) },
          { cls: 'c-in', label: t('portal.cache.active'), value: (p) => Math.max(0, n(p.inputTokens) - n(p.cacheReadTokens)) },
          { cls: 'c-out', label: t('portal.kpi.output'), value: (p) => n(p.outputTokens) }
        ] : [
          { cls: 'c-in', label: t('portal.kpi.input'), value: (p) => n(p.inputTokens) },
          { cls: 'c-out', label: t('portal.kpi.output'), value: (p) => n(p.outputTokens) }
        ];
      case 'cache':
        return [{ cls: 'c-read', label: t('portal.cache.hit'), value: (p) => (n(p.cacheInputTokens) ? n(p.cacheReadTokens) * 100 / n(p.cacheInputTokens) : null) }];
      case 'latency':
        return [{ cls: 'c-lat', label: t('portal.metric.latency'), value: (p) => p.avgLatencyMs }];
      case 'ttfb':
        return [{ cls: 'c-lat', label: t('portal.metric.ttfb'), value: (p) => p.avgTtfbMs }];
      case 'success_rate':
        return [{
          cls: 'c-ok', label: t('portal.metric.success_rate'), value: (p) => {
            const settled = n(p.requestsSuccess) + n(p.requestsRefused) + n(p.requestsFailed) + n(p.requestsCancelled);
            return settled ? n(p.requestsSuccess) * 100 / settled : null;
          }
        }];
      case 'credits':
        return [{ cls: 'c-lat', label: t('portal.metric.credits'), value: (p) => n(p.credits) }];
      default:
        return [];
    }
  }

  function metricFormat(metric) {
    if (metric === 'latency' || metric === 'ttfb') return fmtMs;
    if (metric === 'cache' || metric === 'success_rate') return (v) => (v == null ? t('portal.na') : Math.round(v * 10) / 10 + '%');
    return fmtCompact;
  }

  // niceTop rounds the tallest bar up to 1, 1.5, 2, 3, 4, 5, 6 or 8 times a power
  // of ten, so the top and middle labels are round numbers.
  function niceTop(max) {
    if (!(max > 0)) return 1;
    const p = Math.pow(10, Math.floor(Math.log10(max)));
    for (const m of [1, 1.5, 2, 3, 4, 5, 6, 8]) {
      if (m * p >= max) return m * p;
    }
    return 10 * p;
  }

  const TICK_STEPS = [1, 2, 5, 10, 15, 30, 60, 120, 180, 360, 720, 1440, 2880, 10080].map((m) => m * 60);

  // timeTicks picks the bars to label: those starting on a round local time, at
  // the smallest spacing that gives at most six labels.
  function timeTicks(points, bucket) {
    const n = points.length;
    for (const step of TICK_STEPS) {
      if (step < bucket) continue;
      const idx = [];
      points.forEach((p, i) => {
        const local = p.t - new Date(p.t * 1000).getTimezoneOffset() * 60;
        if (local % step === 0) idx.push(i);
      });
      if (idx.length > 6) continue;
      if (idx.length >= 2) return idx;
      break;
    }
    return Array.from(new Set([0, 0.25, 0.5, 0.75, 1].map((f) => Math.min(n - 1, Math.round(f * (n - 1))))));
  }

  function tickLabel(sec, withDate) {
    const d = new Date(sec * 1000);
    return withDate ? fmtShortDate(d) + (d.getHours() || d.getMinutes() ? ' ' + fmtClock(d) : '') : fmtClock(d);
  }

  const chart = { points: [], segs: [], fmt: null, bucket: 60, withDate: false, active: -1 };

  function renderChart() {
    const host = $('chart');
    const series = state.series;
    const metric = state.query.metric;
    const meta = [];
    if (series && series.resolution && BUCKET_LABEL[series.resolution]) meta.push(t(BUCKET_LABEL[series.resolution]));
    if (series && series.truncated) meta.push(t('portal.truncated'));
    $('chartMeta').textContent = meta.join(' · ');
    qsa('button', $('metricBar')).forEach((b) => b.setAttribute('aria-pressed', String(b.dataset.metric === metric)));

    const points = (series && series.points) || [];
    const cacheSeen = points.some((p) => (p.cacheInputTokens || 0) > 0);
    const segs = segmentsFor(metric, cacheSeen);
    const totals = points.map((p) => segs.reduce((s, g) => s + Math.max(0, Number(g.value(p)) || 0), 0));
    const anyRequests = points.some((p) => (p.requestsAttempted || 0) > 0);
    if (!points.length || !anyRequests || (metric === 'cache' && !cacheSeen)) {
      const msg = !anyRequests ? t('portal.chart.empty') : t('portal.kpi.noCache');
      host.innerHTML = '<div class="chart-empty">' + escapeHtml(msg) + '</div>';
      chart.points = [];
      return;
    }
    const fmt = metricFormat(metric);
    const fixed = metric === 'cache' || metric === 'success_rate';
    const top = fixed ? 100 : niceTop(Math.max(...totals));
    const n = points.length;
    const bucket = (series && series.bucketSeconds) || 60;
    const withDate = !sameDay(new Date(points[0].t * 1000), new Date(points[n - 1].t * 1000));
    const W = 1000;
    const slot = W / n;
    const bw = Math.max(0.6, slot * 0.78);
    let bars = '';
    points.forEach((p, i) => {
      let y = 100;
      segs.forEach((g) => {
        const v = Math.max(0, Number(g.value(p)) || 0);
        if (!v) return;
        const h = Math.max(0.8, v / top * 100);
        y -= h;
        bars += '<rect class="bc-seg ' + g.cls + '" x="' + (i * slot + (slot - bw) / 2).toFixed(2) + '" y="' + y.toFixed(2) +
          '" width="' + bw.toFixed(2) + '" height="' + h.toFixed(2) + '"></rect>';
      });
    });
    const ticks = timeTicks(points, bucket).map((i) => {
      const at = (i + 0.5) / n;
      const edge = at < 0.06 ? ' class="start"' : at > 0.94 ? ' class="end"' : '';
      return '<span' + edge + ' style="left:' + (at * 100).toFixed(2) + '%">' + escapeHtml(tickLabel(points[i].t, withDate)) + '</span>';
    }).join('');
    const legend = segs.length > 1
      ? '<div class="bc-legend">' + segs.filter((g) => points.some((p) => (Number(g.value(p)) || 0) > 0))
        .map((g) => '<span><i class="dot ' + g.cls + '"></i>' + escapeHtml(g.label) + '</span>').join('') + '</div>'
      : '';
    host.innerHTML =
      '<div class="bc">' +
        '<div class="bc-y"><span>' + escapeHtml(fmt(top)) + '</span><span>' + escapeHtml(fmt(top / 2)) + '</span><span>' + escapeHtml(fmt(0)) + '</span></div>' +
        '<div class="bc-plot" tabindex="0" role="group" aria-roledescription="chart" aria-label="' + escapeHtml(t(METRIC_LABEL[metric]) + ' — ' + scopeLabel()) + '">' +
          '<div class="bc-grid" style="top:0"></div><div class="bc-grid" style="top:50%"></div>' +
          '<div class="bc-hover" hidden></div>' +
          '<svg class="bc-svg" viewBox="0 0 ' + W + ' 100" preserveAspectRatio="none" aria-hidden="true">' + bars + '</svg>' +
          '<div class="bc-tip" role="tooltip" hidden></div>' +
        '</div>' +
        '<div class="bc-x">' + ticks + '</div>' + legend +
      '</div>';
    Object.assign(chart, { points, segs, fmt, bucket, withDate, active: -1 });
  }

  function chartTip(i) {
    const p = chart.points[i];
    const start = new Date(p.t * 1000);
    const end = new Date((p.t + chart.bucket) * 1000);
    const head = (chart.withDate || chart.bucket >= 86400 ? fmtShortDate(start) + ' ' : '') + fmtClock(start) + ' – ' + fmtClock(end);
    const rows = chart.segs.map((g) => {
      const v = g.value(p);
      return '<div class="bc-tip-row"><span><i class="dot ' + g.cls + '"></i>' + escapeHtml(g.label) + '</span><b>' +
        escapeHtml(v == null ? t('portal.na') : chart.fmt(v)) + '</b></div>';
    }).join('');
    const req = '<div class="bc-tip-row"><span>' + escapeHtml(t('portal.kpi.requests')) + '</span><b>' + escapeHtml(fmtCompact(p.requestsAttempted || 0)) + '</b></div>';
    return '<strong>' + escapeHtml(head) + '</strong>' + rows + (state.query.metric === 'requests' ? '' : req);
  }

  function chartShow(i) {
    const host = $('chart');
    const plot = host.querySelector('.bc-plot');
    const tip = host.querySelector('.bc-tip');
    const hover = host.querySelector('.bc-hover');
    if (!plot || !tip || !hover || !chart.points.length) return;
    if (chart.active === i && !tip.hidden) return;
    chart.active = i;
    const n = chart.points.length;
    tip.innerHTML = chartTip(i);
    tip.hidden = false;
    hover.hidden = false;
    hover.style.left = (i * 100 / n).toFixed(3) + '%';
    hover.style.width = Math.max(100 / n, 0.4).toFixed(3) + '%';
    const w = plot.clientWidth;
    const center = (i + 0.5) * w / n;
    tip.style.left = Math.max(0, Math.min(w - tip.offsetWidth, center - tip.offsetWidth / 2)) + 'px';
  }

  function chartHide() {
    chart.active = -1;
    const host = $('chart');
    const tip = host.querySelector('.bc-tip');
    const hover = host.querySelector('.bc-hover');
    if (tip) tip.hidden = true;
    if (hover) hover.hidden = true;
  }

  function bindChart() {
    const host = $('chart');
    const indexAt = (e) => {
      const plot = e.target.closest && e.target.closest('.bc-plot');
      if (!plot || !chart.points.length) return -1;
      const r = plot.getBoundingClientRect();
      return Math.max(0, Math.min(chart.points.length - 1, Math.floor((e.clientX - r.left) / r.width * chart.points.length)));
    };
    host.addEventListener('pointermove', (e) => {
      const i = indexAt(e);
      if (i < 0) chartHide(); else chartShow(i);
    });
    host.addEventListener('pointerleave', chartHide);
    host.addEventListener('keydown', (e) => {
      if (!chart.points.length || (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight')) return;
      e.preventDefault();
      const cur = chart.active < 0 ? chart.points.length - 1 : chart.active + (e.key === 'ArrowRight' ? 1 : -1);
      chartShow(Math.max(0, Math.min(chart.points.length - 1, cur)));
    });
    host.addEventListener('focusout', chartHide);
  }

  // ---------- Request history ----------

  // inCell renders the input figure. Without cache figures it is the plain
  // input total. With them it reads like the admin Activity table: the total is
  // struck once a cache read is involved, the hit rate sits beside it, and below
  // are the input actually processed this turn and any cache write.
  function inCell(ev) {
    const total = ev.inputTokens;
    const read = ev.cacheReadTokens;
    const write = ev.cacheWriteTokens;
    const est = ev.usageEstimated ? '<span class="est" title="' + escapeHtml(t('portal.estimated')) + '">~</span>' : '';
    if (read == null && write == null) {
      return est + '<span title="' + escapeHtml(fmtNum(total)) + '">' + escapeHtml(fmtCompact(total)) + '</span>';
    }
    const r = read || 0;
    const w = write || 0;
    const rest = Math.max(0, (total || 0) - r - w);
    const active = Math.max(0, (total || 0) - r);
    const hit = total > 0 && read != null ? Math.round(r * 100 / total) : null;
    const lines = [t('portal.cache.total') + ': ' + fmtNum(total)];
    if (read != null) lines.push(t('portal.cache.read') + ': ' + fmtNum(r));
    if (write != null) lines.push(t('portal.cache.write') + ': ' + fmtNum(w));
    lines.push(t(read != null && write != null ? 'portal.cache.uncached' : 'portal.cache.other') + ': ' + fmtNum(rest));
    if (hit != null) lines.push(t('portal.cache.hit') + ': ' + hit + '%');
    lines.push('', t('portal.cache.active') + ': ' + fmtNum(active) + ' — ' + t('portal.cache.activeHint'));
    const sr = (key) => '<span class="sr-only">' + escapeHtml(t(key)) + ' </span>';
    return '<span class="in-cell" title="' + escapeHtml(lines.join('\n')) + '">' +
      '<span class="in-head"><span class="in-total' + (r > 0 ? ' old' : '') + '">' + sr('portal.cache.total') + est + escapeHtml(fmtCompact(total)) + '</span>' +
        (hit != null ? '<span class="in-hit">' + sr('portal.cache.hit') + hit + '%</span>' : '') + '</span>' +
      '<span class="in-sub"><span class="in-active">' + sr('portal.cache.active') + ICON_BOLT + escapeHtml(fmtCompact(active)) + '</span>' +
        (w > 0 ? '<span class="in-write">+' + escapeHtml(fmtCompact(w)) + ' ' + escapeHtml(t('portal.cache.writeShort')) + '</span>' : '') + '</span>' +
      '</span>';
  }

  function rowHtml(ev, fresh) {
    const d = toDate(ev.timestamp);
    const id = ev.requestId || '';
    // The time opens the request drawer; it is the row's keyboard handle (the
    // whole row is also clickable).
    const clock = d ? fmtClock(d, true) : t('portal.na');
    const time = '<button type="button" class="ev-open cell-time" title="' + escapeHtml(d ? fmtDateTime(ev.timestamp) : '') + '" aria-label="' +
        escapeHtml(t('portal.req.open', clock, id.slice(0, 8))) + '">' + escapeHtml(clock) + '</button>' +
      (d && !sameDay(d, new Date()) ? '<span class="cell-sub">' + escapeHtml(fmtShortDate(d)) + '</span>' : '');
    const req = id
      ? '<span class="req"><code title="' + escapeHtml(id) + '">' + escapeHtml(id.slice(0, 8)) + '</code>' +
        '<button type="button" class="copy-btn" data-copy="' + escapeHtml(id) + '" title="' + escapeHtml(t('portal.copyId')) + '" aria-label="' +
        escapeHtml(t('portal.copyId') + ' ' + id) + '">' + ICON_COPY + '</button></span>'
      : escapeHtml(t('portal.na'));
    const model = ev.model || ev.effectiveModel || ev.clientModel || '';
    const route = [ENDPOINTS[ev.endpoint] || ev.endpoint || '', ev.streaming ? t('portal.streaming.yes') : t('portal.streaming.no')].filter(Boolean).join(' · ');
    const st = resultOf(ev);
    const errSub = resultSub(ev);
    const ttfb = ev.ttfbMs != null ? '<span class="cell-sub">' + escapeHtml(t('portal.kpi.ttfb')) + ' ' + escapeHtml(fmtMs(ev.ttfbMs)) + '</span>' : '';
    return '<tr class="ev-row' + (fresh ? ' fresh' : '') + '" data-ev="' + escapeHtml(eventKey(ev)) + '">' +
      '<td>' + time + '</td>' +
      '<td>' + req + '</td>' +
      '<td><span class="model">' + escapeHtml(model || t('portal.na')) + '</span><span class="cell-sub">' + escapeHtml(route) + '</span></td>' +
      '<td><span class="st st-' + escapeHtml(st) + '">' + escapeHtml(STATUS_LABEL[st] ? t(STATUS_LABEL[st]) : st) + '</span>' +
        (errSub ? '<span class="cell-sub" title="' + escapeHtml(errSub) + '">' + escapeHtml(errSub) + '</span>' : '') + '</td>' +
      '<td class="num">' + inCell(ev) + '</td>' +
      '<td class="num"><span title="' + escapeHtml(fmtNum(ev.outputTokens)) + '">' + escapeHtml(fmtCompact(ev.outputTokens)) + '</span></td>' +
      '<td class="num col-credits">' + creditCell(ev) + '</td>' +
      '<td class="num">' + escapeHtml(fmtMs(ev.latencyMs)) + ttfb + '</td>' +
      '</tr>';
  }

  // resultOf is the request's result as the server classified it; rows from
  // before results were recorded fall back to the stored outcome.
  function resultOf(ev) {
    return ev.result || ev.status || '';
  }

  // resultSub is the line under a result: why a refusal or a cut-short answer
  // ended, else the error or the HTTP status of a request that did not succeed.
  function resultSub(ev) {
    const st = resultOf(ev);
    if (st === 'refused') {
      const cat = ev.refusalCategory || '';
      return cat ? (REFUSAL_LABEL[cat] ? t(REFUSAL_LABEL[cat]) : cat) : t('portal.refusal.unspecified');
    }
    if (st === 'incomplete') return t('portal.incompleteSub');
    const err = ev.errorCode ? (ERROR_LABEL[ev.errorCode] ? t(ERROR_LABEL[ev.errorCode]) : ev.errorCode) : '';
    return err || (st !== 'success' && ev.statusCode ? 'HTTP ' + ev.statusCode : '');
  }

  function emptyRow() {
    return '<tr><td colspan="8" class="empty">' + escapeHtml(t(hasFilters() ? 'portal.emptyFiltered' : 'portal.empty')) + '</td></tr>';
  }

  function renderEvents() {
    $('eventTable').classList.toggle('no-credits', !hasCredits());
    $('eventRows').innerHTML = state.events.length ? state.events.map((ev) => rowHtml(ev, false)).join('') : emptyRow();
    show($('loadMore'), !!state.hasMore);
    renderRetention();
    renderMixLegend();
  }

  function prependEvent(ev) {
    const rows = $('eventRows');
    if (state.events.length === 1) rows.innerHTML = '';
    rows.insertAdjacentHTML('afterbegin', rowHtml(ev, true));
    renderMixLegend();
  }

  // ---------- Credit breakdown ----------

  // The server attaches ev.credit only when re-pricing the request with the
  // price book version that charged it gives exactly the stored credits, so
  // everything below is display arithmetic on the server's figures.
  //
  // The bar groups the kinds a buyer reads in the Input cell, with the same
  // colours: cache read (the struck grey total), uncached input (the green
  // bolt), cache write (the blue "+write") and output.
  const MIX = ['input', 'cacheRead', 'cacheWrite', 'output'];
  const MIX_OF = { input: 'input', cacheRead: 'cacheRead', cacheWrite5m: 'cacheWrite', cacheWrite1h: 'cacheWrite', output: 'output' };

  function eventKey(ev) {
    return String(ev.eventId || ev.requestId || '');
  }

  // creditMix sums the explanation's lines into the bar's groups. Shares use
  // weighted units; the multiplier scales every group alike.
  function creditMix(c) {
    const units = {};
    let total = 0;
    (c.lines || []).forEach((l) => {
      const g = MIX_OF[l.kind];
      const u = Number(l.units) || 0;
      if (!g || !(u > 0)) return;
      units[g] = (units[g] || 0) + u;
      total += u;
    });
    if (!(total > 0)) return [];
    const m = Number(c.multiplier) || 0;
    return MIX.filter((g) => units[g] > 0).map((g) => ({ group: g, share: units[g] / total, credits: units[g] * m }));
  }

  function mixBarHtml(parts, cls) {
    return '<span class="mix ' + cls + '" aria-hidden="true">' + parts.map((p) =>
      '<i class="mix-' + p.group + '" style="width:' + (p.share * 100).toFixed(3) + '%"></i>').join('') + '</span>';
  }

  function fmtDec(v, digits) {
    return Number(v || 0).toLocaleString(locale(), { maximumFractionDigits: digits == null ? 2 : digits });
  }

  // fmtShare keeps a used kind from reading as 0%.
  function fmtShare(share) {
    return share > 0 && share < 0.0005 ? '<0.1%' : fmtPct(share);
  }

  function mixSummary(parts) {
    return parts.map((p) => t('portal.mix.' + p.group) + ' ' + fmtShare(p.share)).join(' · ');
  }

  function creditCell(ev) {
    const n = escapeHtml(fmtNum(ev.credits || 0));
    if (ev.creditsWaived) {
      const spared = ev.credit && ev.credit.waived ? Number(ev.credit.credits) || 0 : 0;
      const tip = t('portal.waivedHint') + (spared ? '\n' + t('portal.waivedAmount', fmtNum(spared)) : '');
      return '<span class="cr-cell" title="' + escapeHtml(tip) + '"><span class="cr-num">' + n + '</span>' +
        '<span class="cr-waived">' + (spared ? '<s>' + escapeHtml(fmtCompact(spared)) + '</s> ' : '') + escapeHtml(t('portal.waived')) + '</span></span>';
    }
    const parts = ev.credit && ev.credits > 0 ? creditMix(ev.credit) : [];
    if (!parts.length) return '<span class="cr-num">' + n + '</span>';
    const tip = parts.map((p) => t('portal.mix.' + p.group) + ': ' + fmtShare(p.share) + ' (' + fmtDec(p.credits, 0) + ')').join('\n');
    return '<span class="cr-cell" title="' + escapeHtml(tip + '\n' + t('portal.req.clickHint')) + '">' +
      '<span class="cr-num">' + n + '</span>' + mixBarHtml(parts, 'mix-row') +
      '<span class="sr-only">' + escapeHtml(mixSummary(parts)) + '</span></span>';
  }

  // One legend for the whole table, shown once any row has a breakdown.
  function renderMixLegend() {
    const el = $('mixLegend');
    if (!el) return;
    const on = hasCredits() && state.events.some((ev) => ev.credit && ev.credits > 0);
    show(el, on);
    if (!on) return;
    el.innerHTML = '<span class="mix-legend-title">' + escapeHtml(t('portal.mix.legend')) + '</span>' +
      MIX.map((g) => '<span class="mix-key"><i class="mix-' + g + '"></i>' + escapeHtml(t('portal.mix.' + g)) + '</span>').join('') +
      '<span class="mix-hint">' + escapeHtml(t('portal.req.clickHint')) + '</span>';
  }

  // ---------- Request drawer ----------

  const drawer = { key: '', trigger: null };

  function findEvent(key) {
    return state.events.find((ev) => eventKey(ev) === key) || null;
  }

  function openDetail(key, trigger) {
    const ev = findEvent(key);
    if (!ev) return;
    drawer.key = key;
    drawer.trigger = trigger || document.activeElement;
    renderDetail();
    show($('reqDrawer'), true);
    document.body.classList.add('drawer-open');
    $('reqClose').focus();
  }

  function closeDetail() {
    if (!drawer.key) return;
    const key = drawer.key;
    drawer.key = '';
    show($('reqDrawer'), false);
    document.body.classList.remove('drawer-open');
    let back = drawer.trigger;
    drawer.trigger = null;
    // A re-render (language, sync, credits appearing) replaces the rows, so
    // find the request's time button again rather than lose focus.
    if (!back || !document.contains(back)) {
      back = qsa('#eventRows tr.ev-row').find((r) => r.dataset.ev === key);
      back = back ? back.querySelector('.ev-open') : null;
    }
    if (back && back.focus) back.focus();
  }

  function renderDetail() {
    const ev = drawer.key ? findEvent(drawer.key) : null;
    if (!ev) { closeDetail(); return; }
    $('reqBody').innerHTML = detailHtml(ev);
  }

  function dlRow(label, value) {
    return '<div class="dl-row"><dt>' + escapeHtml(label) + '</dt><dd>' + value + '</dd></div>';
  }

  function detailHtml(ev) {
    const id = ev.requestId || '';
    const st = resultOf(ev);
    const sub = resultSub(ev);
    const model = ev.model || ev.effectiveModel || ev.clientModel || t('portal.na');
    let modelVal = '<span class="model">' + escapeHtml(model) + '</span>';
    if (ev.clientModel && ev.clientModel !== model) {
      modelVal += '<span class="cell-sub">' + escapeHtml(t('portal.req.requested', ev.clientModel)) + '</span>';
    }
    const route = [ENDPOINTS[ev.endpoint] || ev.endpoint || '', ev.streaming ? t('portal.streaming.yes') : t('portal.streaming.no')].filter(Boolean).join(' · ');
    let html = '<dl class="req-meta">' +
      dlRow(t('portal.req.time'), escapeHtml(fmtDateTime(ev.timestamp))) +
      dlRow(t('portal.col.request'), id
        ? '<span class="req"><code class="req-id">' + escapeHtml(id) + '</code><button type="button" class="copy-btn" data-copy="' + escapeHtml(id) +
          '" title="' + escapeHtml(t('portal.copyId')) + '" aria-label="' + escapeHtml(t('portal.copyId') + ' ' + id) + '">' + ICON_COPY + '</button></span>'
        : escapeHtml(t('portal.na'))) +
      dlRow(t('portal.col.model'), modelVal + (route ? '<span class="cell-sub">' + escapeHtml(route) + '</span>' : '')) +
      dlRow(t('portal.col.status'), '<span class="st st-' + escapeHtml(st) + '">' + escapeHtml(STATUS_LABEL[st] ? t(STATUS_LABEL[st]) : st) + '</span>' +
        (sub ? '<span class="cell-sub">' + escapeHtml(sub) + '</span>' : '') +
        (ev.stopReason ? '<span class="cell-sub">' + escapeHtml(t('portal.req.stopReason', ev.stopReason)) + '</span>' : '')) +
      dlRow(t('portal.col.latency'), escapeHtml(fmtMs(ev.latencyMs)) +
        (ev.ttfbMs != null ? '<span class="cell-sub">' + escapeHtml(t('portal.kpi.ttfb')) + ' ' + escapeHtml(fmtMs(ev.ttfbMs)) + '</span>' : '')) +
      '</dl>';
    html += tokensHtml(ev);
    if (hasCredits() || ev.credits > 0 || ev.creditsWaived) html += creditDetailHtml(ev);
    return html;
  }

  // tokensHtml lists the request's exact token counts. Input includes the
  // cache figures, so they are shown as its parts.
  function tokensHtml(ev) {
    const read = ev.cacheReadTokens;
    const write = ev.cacheWriteTokens;
    const row = (label, v, cls) => '<tr' + (cls ? ' class="' + cls + '"' : '') + '><th scope="row">' + escapeHtml(label) + '</th><td class="num">' + escapeHtml(fmtNum(v)) + '</td></tr>';
    let rows = row(t('portal.req.inputTotal'), ev.inputTokens || 0, '');
    if (read != null || write != null) {
      const r = read || 0;
      const w = write || 0;
      if (read != null) rows += row(t('portal.cache.read'), r, 'sub');
      if (write != null) rows += row(t('portal.cache.write'), w, 'sub');
      rows += row(t('portal.cache.uncached'), Math.max(0, (ev.inputTokens || 0) - r - w), 'sub');
    }
    rows += row(t('portal.col.out'), ev.outputTokens || 0, '');
    return '<section class="req-sec"><h3>' + escapeHtml(t('portal.req.tokens')) +
      (ev.usageEstimated ? ' <span class="est" title="' + escapeHtml(t('portal.estimated')) + '">~</span>' : '') + '</h3>' +
      '<table class="req-table"><tbody>' + rows + '</tbody></table></section>';
  }

  function creditDetailHtml(ev) {
    const c = ev.credit;
    let html = '<section class="req-sec"><h3>' + escapeHtml(t('portal.req.credits')) +
      (c ? '<span class="req-ver">' + escapeHtml(t('portal.req.version', c.version)) + '</span>' : '') + '</h3>';
    if (!c) {
      const msg = ev.creditsWaived ? t('portal.req.waivedNote') : ev.credits > 0 ? t('portal.req.noBreakdown') : t('portal.req.free');
      return html + '<p class="req-total"><span>' + escapeHtml(t('portal.req.charged')) + '</span><b>' + escapeHtml(fmtNum(ev.credits || 0)) + '</b></p>' +
        '<p class="req-note">' + escapeHtml(msg) + '</p></section>';
    }
    const parts = creditMix(c);
    if (parts.length) {
      const top = parts.reduce((a, b) => (b.share > a.share ? b : a));
      html += '<p class="req-lead">' + escapeHtml(t('portal.req.mainCost', t('portal.mix.' + top.group), fmtShare(top.share))) + '</p>' +
        mixBarHtml(parts, 'mix-big') +
        '<ul class="mix-list">' + parts.map((p) =>
          '<li><i class="mix-' + p.group + '"></i><span>' + escapeHtml(t('portal.mix.' + p.group)) + '</span><b>' + escapeHtml(fmtShare(p.share)) + '</b></li>').join('') + '</ul>';
    }
    const sum = (c.lines || []).reduce((a, l) => a + (Number(l.units) || 0), 0);
    const line = (l) => '<tr><th scope="row">' + escapeHtml(t('portal.kind.' + l.kind)) + '</th><td class="num">' + escapeHtml(fmtNum(l.tokens)) +
      '</td><td class="num muted">× ' + escapeHtml(fmtDec(l.weight, 4)) + '</td><td class="num">' + escapeHtml(fmtDec(l.units)) + '</td></tr>';
    const rounding = (Number(c.credits) || 0) - (Number(c.raw) || 0);
    html += '<table class="req-table calc"><thead><tr><th>' + escapeHtml(t('portal.req.kind')) + '</th><th class="num">' + escapeHtml(t('portal.req.tokensCol')) +
      '</th><th class="num">' + escapeHtml(t('portal.req.weight')) + '</th><th class="num">' + escapeHtml(t('portal.req.units')) + '</th></tr></thead><tbody>' +
      (c.lines || []).map(line).join('') +
      '<tr class="sum"><th scope="row" colspan="3">' + escapeHtml(t('portal.req.subtotal')) + '</th><td class="num">' + escapeHtml(fmtDec(sum)) + '</td></tr>' +
      '<tr><th scope="row" colspan="2">' + escapeHtml(t('portal.req.multiplier', c.model)) + '</th><td class="num muted">× ' + escapeHtml(fmtDec(c.multiplier, 4)) +
        '</td><td class="num">' + escapeHtml(fmtDec(c.raw)) + '</td></tr>' +
      (rounding > 0.005 ? '<tr><th scope="row" colspan="3">' + escapeHtml(t('portal.req.rounding')) + '</th><td class="num">+' + escapeHtml(fmtDec(rounding)) + '</td></tr>' : '') +
      '</tbody></table>';
    if (c.waived) {
      // The usage priced as it would have been charged, then waived.
      return html + '<p class="req-total"><span>' + escapeHtml(t('portal.req.priced')) + '</span><b class="struck">' + escapeHtml(fmtNum(c.credits)) + '</b></p>' +
        '<p class="req-total"><span>' + escapeHtml(t('portal.req.charged')) + '</span><b>' + escapeHtml(fmtNum(ev.credits || 0)) + '</b></p>' +
        '<p class="req-note">' + escapeHtml(t('portal.req.waivedNote')) + '</p></section>';
    }
    html += '<p class="req-total"><span>' + escapeHtml(t('portal.req.charged')) + '</span><b>' + escapeHtml(fmtNum(c.credits)) + '</b></p>';
    if (c.unitPrice > 0) {
      html += '<p class="req-money">' + escapeHtml(t('portal.req.money', fmtMoney(c.credits * c.unitPrice / 1e6, c.currency),
        fmtMoney(c.unitPrice, c.currency), c.version)) + '</p>';
    }
    return html + '<p class="req-note">' + escapeHtml(t('portal.req.formula')) + '</p></section>';
  }

  function trapDrawerFocus(e) {
    const panel = $('reqDrawer').querySelector('.drawer-panel');
    const f = qsa('button, [href], [tabindex]:not([tabindex="-1"])', panel).filter((el) => !el.disabled && el.offsetParent !== null);
    if (!f.length) return;
    const first = f[0];
    const last = f[f.length - 1];
    // Focus can fall outside (a click on plain text in the panel); bring it back.
    if (!panel.contains(document.activeElement)) { e.preventDefault(); (e.shiftKey ? last : first).focus(); }
    else if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
    else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
  }

  function renderRetention() {
    $('historyNote').textContent = state.retentionDays ? t('portal.retentionHistory', state.retentionDays) : '';
  }

  async function copyText(text) {
    try {
      if (navigator.clipboard && window.isSecureContext) {
        await navigator.clipboard.writeText(text);
        return true;
      }
    } catch (e) { /* fall back below */ }
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.setAttribute('readonly', '');
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    let ok = false;
    try { ok = document.execCommand('copy'); } catch (e) { ok = false; }
    document.body.removeChild(ta);
    return ok;
  }

  async function onCopyClick(btn) {
    const ok = await copyText(btn.dataset.copy || '');
    const msg = ok ? t('portal.copied') : t('portal.copyFailed');
    $('copyLive').textContent = msg;
    btn.title = msg;
    if (!ok) return;
    btn.classList.add('done');
    btn.innerHTML = ICON_CHECK;
    clearTimeout(btn._reset);
    btn._reset = setTimeout(() => {
      btn.classList.remove('done');
      btn.innerHTML = ICON_COPY;
      btn.title = t('portal.copyId');
    }, 1500);
  }

  // ---------- Live updates ----------

  function emptyPoint(t0) {
    return {
      t: t0, requestsAttempted: 0, requestsQuotaConsumed: 0, requestsSuccess: 0, requestsRefused: 0, requestsFailed: 0,
      requestsCancelled: 0, requestsRejected: 0, inputTokens: 0, outputTokens: 0, totalTokens: 0, credits: 0,
      successRate: null, avgLatencyMs: null, avgTtfbMs: null, ttfbSamples: 0,
      cacheReadTokens: 0, cacheWriteTokens: 0, cacheInputTokens: 0
    };
  }

  // applyEventToSeries folds one live event into the short-range series, keeping
  // the window and the averages the way the server computes them.
  function applyEventToSeries(ev) {
    const series = state.series;
    const span = RANGE_SECONDS[state.query.range];
    if (!series || !series.bucketSeconds || !span || !series.points) return;
    const ts = Date.parse(ev.timestamp);
    if (Number.isNaN(ts)) return;
    const bs = series.bucketSeconds;
    const bucket = Math.floor(ts / 1000 / bs) * bs;
    const pts = series.points;
    let p = pts.find((x) => x.t === bucket);
    if (!p) {
      if (pts.length && bucket < pts[0].t) return;
      let last = pts.length ? pts[pts.length - 1].t : bucket - bs;
      while (last + bs <= bucket) { last += bs; pts.push(emptyPoint(last)); }
      p = pts[pts.length - 1];
      const cut = Math.floor(Date.now() / 1000) - span;
      while (pts.length && pts[0].t + bs <= cut) pts.shift();
    }
    const rejected = ev.status === 'rejected';
    const quotaBefore = p.requestsQuotaConsumed || 0;
    p.requestsAttempted = (p.requestsAttempted || 0) + 1;
    if (!rejected) {
      p.requestsQuotaConsumed = quotaBefore + 1;
      if (ev.latencyMs != null) p.avgLatencyMs = ((p.avgLatencyMs || 0) * quotaBefore + Number(ev.latencyMs)) / (quotaBefore + 1);
    }
    if (ev.status === 'success') p.requestsSuccess = (p.requestsSuccess || 0) + 1;
    if (ev.status === 'refused') p.requestsRefused = (p.requestsRefused || 0) + 1;
    if (ev.status === 'failed') p.requestsFailed = (p.requestsFailed || 0) + 1;
    if (ev.status === 'cancelled') p.requestsCancelled = (p.requestsCancelled || 0) + 1;
    if (rejected) p.requestsRejected = (p.requestsRejected || 0) + 1;
    if (ev.ttfbMs != null) {
      const tn = p.ttfbSamples != null ? p.ttfbSamples : quotaBefore;
      p.avgTtfbMs = ((p.avgTtfbMs || 0) * tn + Number(ev.ttfbMs)) / (tn + 1);
      p.ttfbSamples = tn + 1;
    }
    p.inputTokens = (p.inputTokens || 0) + (ev.inputTokens || 0);
    p.outputTokens = (p.outputTokens || 0) + (ev.outputTokens || 0);
    p.totalTokens = (p.totalTokens || 0) + (ev.totalTokens || 0);
    p.credits = (p.credits || 0) + (ev.credits || 0);
    if (ev.cacheReadTokens != null || ev.cacheWriteTokens != null) {
      p.cacheReadTokens = (p.cacheReadTokens || 0) + (ev.cacheReadTokens || 0);
      p.cacheWriteTokens = (p.cacheWriteTokens || 0) + (ev.cacheWriteTokens || 0);
      p.cacheInputTokens = (p.cacheInputTokens || 0) + (ev.inputTokens || 0);
    }
  }

  // applyEventToModels folds one live event into the per-model credit
  // breakdown. Like the server, it keys a row by the requested model and leaves
  // rejected requests out.
  function applyEventToModels(ev) {
    const series = state.series;
    if (!series || !RANGE_SECONDS[state.query.range] || ev.status === 'rejected') return;
    const name = ev.clientModel || ev.effectiveModel || ev.model;
    if (!name) return;
    if (!Array.isArray(series.byModel)) series.byModel = [];
    let row = series.byModel.find((r) => r.model === name);
    if (!row) {
      row = { model: name, requests: 0, credits: 0, inputTokens: 0, outputTokens: 0, totalTokens: 0 };
      series.byModel.push(row);
    }
    row.requests += 1;
    row.credits += Number(ev.credits) || 0;
    row.inputTokens += ev.inputTokens || 0;
    row.outputTokens += ev.outputTokens || 0;
    row.totalTokens += ev.totalTokens || 0;
    series.byModel.sort((x, y) => (y.credits - x.credits) || (y.requests - x.requests) || (x.model < y.model ? -1 : x.model > y.model ? 1 : 0));
  }

  function applyEventToSummary(ev) {
    const s = state.summary;
    if (!s) return;
    s.requestsAttempted = (s.requestsAttempted || 0) + 1;
    if (ev.status !== 'rejected') {
      s.requestsQuotaConsumed = (s.requestsQuotaConsumed || 0) + 1;
      s.requestsUsed = s.requestsQuotaConsumed;
    }
    if (ev.status === 'success') s.requestsSuccess = (s.requestsSuccess || 0) + 1;
    if (ev.status === 'refused') s.requestsRefused = (s.requestsRefused || 0) + 1;
    if (ev.status === 'failed') s.requestsFailed = (s.requestsFailed || 0) + 1;
    if (ev.status === 'cancelled') s.requestsCancelled = (s.requestsCancelled || 0) + 1;
    if (ev.status === 'rejected') s.requestsRejected = (s.requestsRejected || 0) + 1;
    s.tokensUsed = (s.tokensUsed || 0) + (ev.totalTokens || 0);
    s.creditsUsed = (s.creditsUsed || 0) + (ev.credits || 0);
    // A replayed event can be older than the last use already shown.
    const ts = Date.parse(ev.timestamp);
    s.lastUsedAt = Math.max(Number(s.lastUsedAt) || 0, Math.floor((Number.isNaN(ts) ? Date.now() : ts) / 1000));
    // Same rule as the server's summary: every request that consumed quota,
    // refused ones included, is in the denominator.
    const consumed = (s.requestsSuccess || 0) + (s.requestsRefused || 0) + (s.requestsFailed || 0) + (s.requestsCancelled || 0);
    s.successRate = consumed ? (s.requestsSuccess || 0) / consumed : 0;
  }

  function ingestEvent(ev) {
    if (!ev || !remember(ev.eventId)) return;
    if (ev.eventId && ev.eventId > state.lastEventId) state.lastEventId = ev.eventId;
    applyEventToSummary(ev);
    renderHeader();
    renderTotals();
    if (eventInRange(ev)) {
      state.events.unshift(ev);
      prependEvent(ev);
      const m = ev.model || ev.effectiveModel || ev.clientModel;
      if (m && !state.models.has(m)) { state.models.add(m); fillModelOptions(); }
      applyEventToSeries(ev);
      applyEventToModels(ev);
      renderKpis();
      renderChart();
    }
    renderLive();
  }

  // ---------- Data loading ----------

  async function readJSON(res) {
    try { return await res.json(); } catch (e) { return {}; }
  }

  function errMessage(d, fallback) {
    const key = d && API_ERROR_LABEL[d.code];
    if (key && dict[key]) return t(key);
    return (d && d.error) || fallback;
  }

  async function refreshSummary() {
    const res = await api('/summary');
    if (res.status === 401) return expireSession();
    if (!res.ok) {
      banner('dashError', errMessage(await readJSON(res), t('portal.err.network')));
      return;
    }
    const before = hasCredits();
    state.summary = await res.json();
    renderHeader();
    renderTotals();
    if (before !== hasCredits()) { fillMetricBar(); renderKpis(); renderEvents(); }
  }

  async function refreshUsage() {
    const res = await api('/usage?' + filterQuery(true));
    if (res.status === 401) return expireSession();
    const d = await readJSON(res);
    if (!res.ok) {
      banner('dashError', errMessage(d, t('portal.err.network')));
      state.series = null;
    } else {
      banner('dashError', '');
      state.series = d;
    }
    renderKpis();
    renderChart();
  }

  async function refreshEvents(reset) {
    if (reset) {
      state.events = [];
      state.nextCursor = '';
      state.hasMore = false;
      state.seen.clear();
    }
    const cur = state.nextCursor && !reset ? '&cursor=' + encodeURIComponent(state.nextCursor) : '';
    const res = await api('/events?' + filterQuery(true) + '&limit=50' + cur);
    if (res.status === 401) return expireSession();
    const d = await readJSON(res);
    if (!res.ok) {
      banner('dashError', errMessage(d, t('portal.err.network')));
      renderEvents();
      return;
    }
    (d.items || []).forEach((ev) => {
      if (!remember(ev.eventId)) return;
      if (ev.eventId && ev.eventId > state.lastEventId) state.lastEventId = ev.eventId;
      const m = ev.model || ev.effectiveModel || ev.clientModel;
      if (m) state.models.add(m);
      state.events.push(ev);
    });
    state.nextCursor = d.nextCursor || '';
    state.hasMore = !!d.hasMore;
    state.retentionDays = (d.dataRetention && d.dataRetention.rawEventsDays) || 0;
    renderRetention();
    fillModelOptions();
    renderEvents();
  }

  async function loadMore() {
    if (!state.hasMore || !state.nextCursor) return;
    $('loadMore').disabled = true;
    try { await refreshEvents(false); } finally { $('loadMore').disabled = false; }
  }

  async function refreshAll() {
    await refreshSummary();
    await Promise.all([refreshUsage(), refreshEvents(true)]);
  }

  function refreshRange() {
    state.seen.clear();
    refreshUsage();
    refreshEvents(true);
    openStream();
  }

  // ---------- Session ----------

  function resetSessionState() {
    closeStream();
    state.sse = SSE.CONNECTING;
    state.summary = null;
    state.series = null;
    state.events = [];
    state.nextCursor = '';
    state.hasMore = false;
    state.lastEventId = 0;
    state.seen.clear();
    state.models.clear();
    renderCredit();
  }

  function showGate(msg) {
    closeDetail();
    show($('dash'), false);
    show($('gate'), true);
    banner('gateError', msg || '');
  }

  function expireSession() {
    closeStream();
    state.sse = SSE.SESSION_EXPIRED;
    renderLive();
    showGate(t('portal.sessionExpired'));
  }

  function closeStream() {
    if (state.source) {
      state.source.close();
      state.source = null;
    }
  }

  function openStream() {
    closeStream();
    if (state.sse === SSE.SESSION_EXPIRED) return;
    state.sse = SSE.CONNECTING;
    renderLive();
    const parts = [];
    const qs = filterQuery(false);
    if (qs) parts.push(qs);
    if (state.lastEventId) parts.push('after=' + encodeURIComponent(state.lastEventId));
    const es = new EventSource('/portal/api/events/stream' + (parts.length ? '?' + parts.join('&') : ''));
    state.source = es;
    es.addEventListener('request', (e) => {
      let ev;
      try { ev = JSON.parse(e.data); } catch (err) { return; }
      ingestEvent(ev);
    });
    es.addEventListener('sync_required', (e) => {
      let body = {};
      try { body = JSON.parse(e.data); } catch (err) { body = {}; }
      if (body.highWater) state.lastEventId = body.highWater;
      notice(t('portal.syncRequired'));
      refreshAll();
    });
    // The server ends the stream when its session check fails. A transient
    // store error fails that check too, so confirm with /me before signing out.
    es.addEventListener('session', () => confirmSession(es));
    es.onopen = () => {
      state.sse = SSE.LIVE;
      renderLive();
    };
    es.onerror = () => {
      if (state.sse === SSE.SESSION_EXPIRED || state.source !== es) return;
      state.sse = navigator.onLine === false ? SSE.OFFLINE : SSE.RECONNECTING;
      renderLive();
    };
  }

  async function confirmSession(es) {
    if (state.source !== es) return;
    closeStream();
    let me = null;
    try { me = await api('/me'); } catch (e) { me = null; }
    if (me && me.status === 401) { expireSession(); return; }
    if (me && me.ok) { openStream(); return; }
    state.sse = SSE.RECONNECTING;
    renderLive();
    setTimeout(() => { if (!state.source && state.sse === SSE.RECONNECTING) openStream(); }, SESSION_RETRY_MS);
  }

  // enterDash starts a fresh session view. A previous session's state (an
  // expired stream above all) must not leak in, or the live feed never reopens.
  async function enterDash() {
    resetSessionState();
    show($('gate'), false);
    show($('dash'), true);
    banner('dashError', '');
    fillControls();
    renderLive();
    const me = await api('/me');
    if (!me.ok) {
      showGate(me.status === 401 ? '' : t('portal.err.network'));
      return false;
    }
    await refreshAll();
    fillControls();
    openStream();
    if (!state.clock) {
      // Keeps the relative "last used" time current.
      state.clock = setInterval(() => {
        if (!$('dash').classList.contains('hidden')) renderHeader();
      }, 15000);
    }
    if (!state.reconcile) {
      state.reconcile = setInterval(() => {
        if (state.sse === SSE.SESSION_EXPIRED || $('dash').classList.contains('hidden')) return;
        refreshSummary();
        if (RANGE_SECONDS[state.query.range]) refreshUsage();
      }, RECONCILE_MS);
    }
    return true;
  }

  // ---------- Wiring ----------

  function applyFiltersFromControls() {
    state.query.model = $('filterModel').value.trim();
    state.query.endpoint = $('filterEndpoint').value;
    state.query.status = $('filterStatus').value;
    state.query.streaming = $('filterStreaming').value;
    state.query.error_code = $('filterError').value;
    writeQuery(state.query);
    fillControls();
    refreshRange();
  }

  function setRange(range) {
    state.query.range = range;
    if (range !== 'CUSTOM') {
      state.query.from = '';
      state.query.to = '';
    }
    writeQuery(state.query);
    fillControls();
    if (range === 'CUSTOM') {
      if (!$('customFrom').value) $('customFrom').value = unixToLocal(Math.floor(Date.now() / 1000) - 86400);
      if (!$('customTo').value) $('customTo').value = unixToLocal(Math.floor(Date.now() / 1000));
      return;
    }
    refreshRange();
  }

  function applyCustom() {
    const err = validateCustom($('customFrom').value, $('customTo').value);
    if (err) { banner('dashError', err); return; }
    state.query.range = 'CUSTOM';
    state.query.from = String(localToUnix($('customFrom').value));
    state.query.to = String(localToUnix($('customTo').value));
    writeQuery(state.query);
    banner('dashError', '');
    refreshRange();
  }

  function wire() {
    $('gateBtn').onclick = async () => {
      banner('gateError', '');
      const key = $('gateKey').value.trim();
      if (!key) { banner('gateError', t('portal.keyRequired')); return; }
      const rememberKey = !!($('gateRemember') && $('gateRemember').checked);
      localStorage.setItem('kiro_portal_remember', rememberKey ? '1' : '0');
      $('gateBtn').disabled = true;
      let res;
      try {
        res = await api('/session', { method: 'POST', body: JSON.stringify({ key, remember: rememberKey }) });
      } catch (e) {
        $('gateBtn').disabled = false;
        banner('gateError', t('portal.err.network'));
        return;
      }
      const d = await readJSON(res);
      $('gateBtn').disabled = false;
      $('gateKey').value = '';
      if (!res.ok) { banner('gateError', errMessage(d, t('portal.err.invalid_api_key'))); return; }
      enterDash();
    };
    $('gateKey').addEventListener('keydown', (e) => {
      if (e.key === 'Enter') $('gateBtn').click();
    });
    const keyToggle = $('gateKeyToggle');
    if (keyToggle) {
      keyToggle.addEventListener('click', () => {
        const f = $('gateKey');
        const willShow = f.type === 'password';
        f.type = willShow ? 'text' : 'password';
        keyToggle.dataset.shown = String(willShow);
        keyToggle.setAttribute('aria-label', willShow ? t('portal.hideKey') : t('portal.showKey'));
        keyToggle.innerHTML = willShow ? EYE_OFF : EYE;
      });
    }
    $('signOutBtn').onclick = async () => {
      try { await api('/session', { method: 'DELETE' }); } catch (e) { /* the cookie is cleared server-side when reachable */ }
      resetSessionState();
      state.sse = SSE.OFFLINE;
      if ($('gateKey')) $('gateKey').value = '';
      showGate('');
    };
    $('rangeBar').addEventListener('click', (e) => {
      const btn = e.target.closest('[data-range]');
      if (btn) setRange(btn.getAttribute('data-range'));
    });
    $('metricBar').addEventListener('click', (e) => {
      const btn = e.target.closest('[data-metric]');
      if (!btn) return;
      state.query.metric = btn.dataset.metric;
      writeQuery(state.query);
      renderChart();
    });
    $('customApply').onclick = applyCustom;
    $('filterModel').addEventListener('change', applyFiltersFromControls);
    ['filterEndpoint', 'filterStatus', 'filterStreaming', 'filterError'].forEach((id) => { $(id).onchange = applyFiltersFromControls; });
    $('clearFilters').onclick = () => {
      Object.assign(state.query, { model: '', endpoint: '', status: '', streaming: '', error_code: '' });
      writeQuery(state.query);
      fillControls();
      refreshRange();
    };
    $('loadMore').onclick = loadMore;
    $('eventRows').addEventListener('click', (e) => {
      const btn = e.target.closest('.copy-btn');
      if (btn) { onCopyClick(btn); return; }
      // A text selection (copying a figure) is not a request to open the row.
      if (!e.target.closest('.ev-open') && String(window.getSelection ? window.getSelection() : '')) return;
      const row = e.target.closest('tr.ev-row');
      if (row) openDetail(row.dataset.ev, e.target.closest('.ev-open') || row.querySelector('.ev-open'));
    });
    $('reqDrawer').addEventListener('click', (e) => {
      const btn = e.target.closest('.copy-btn[data-copy]');
      if (btn) { onCopyClick(btn); return; }
      if (e.target.closest('[data-close]')) closeDetail();
    });
    document.addEventListener('keydown', (e) => {
      if (!drawer.key) return;
      if (e.key === 'Escape') { e.preventDefault(); closeDetail(); }
      else if (e.key === 'Tab') trapDrawerFocus(e);
    });
    bindChart();
    const onLang = async (e) => {
      lang = e.target.value;
      localStorage.setItem('kiro_lang', lang);
      await loadI18n();
      fillControls();
      renderHeader();
      renderTotals();
      renderKpis();
      renderChart();
      renderEvents();
      if (drawer.key) renderDetail();
      renderLive();
    };
    $('gateLang').onchange = onLang;
    $('dashLang').onchange = onLang;
    window.addEventListener('popstate', () => {
      state.query = readQuery();
      fillControls();
      if (!$('dash').classList.contains('hidden')) refreshRange();
    });
    window.addEventListener('online', () => { if (state.sse !== SSE.SESSION_EXPIRED && state.source) openStream(); });
    window.addEventListener('offline', () => { if (state.source) { state.sse = SSE.OFFLINE; renderLive(); } });
  }

  async function boot() {
    applyTheme();
    await loadI18n();
    fillControls();
    wire();
    const rememberEl = $('gateRemember');
    if (rememberEl) rememberEl.checked = localStorage.getItem('kiro_portal_remember') === '1';
    if (new URLSearchParams(location.search).get('error') === 'invalid') {
      banner('gateError', t('portal.invalid'));
    }
    let me = null;
    try { me = await api('/me'); } catch (e) { me = null; }
    if (me && me.ok) {
      enterDash();
      return;
    }
    show($('dash'), false);
    show($('gate'), true);
  }

  boot();
})();
