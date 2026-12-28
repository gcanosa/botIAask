// CSRF: the backend requires an X-CSRF-Token header on every mutating
// request. Wrapping fetch here means every existing POST/PUT/PATCH/DELETE
// call site gets the header for free, with no per-callsite changes.
let csrfToken = null;
async function ensureCSRFToken() {
    if (csrfToken) return csrfToken;
    try {
        const res = await fetch('/api/csrf-token');
        if (res.ok) csrfToken = (await res.json()).csrf_token;
    } catch (e) { /* not logged in yet */ }
    return csrfToken;
}
(function installCSRFFetch() {
    const nativeFetch = window.fetch.bind(window);
    window.fetch = async function (input, init) {
        init = init || {};
        const method = (init.method || 'GET').toUpperCase();
        const mutating = ['POST', 'PUT', 'PATCH', 'DELETE'].includes(method);
        const url = typeof input === 'string' ? input : (input && input.url) || '';
        let sentToken = null;
        if (mutating) {
            sentToken = await ensureCSRFToken();
            if (sentToken) {
                init.headers = Object.assign({}, init.headers, { 'X-CSRF-Token': sentToken });
            }
        }
        let res = await nativeFetch(input, init);
        if (res.status === 401) csrfToken = null; // stale/expired, refetch next attempt
        // The server keeps one CSRF token per session, so another tab (or an expired token)
        // can invalidate ours: refresh once and retry instead of failing the user's action.
        if (mutating && sentToken && (res.status === 401 || res.status === 403) && !url.includes('/api/login')) {
            csrfToken = null;
            const fresh = await ensureCSRFToken();
            if (fresh && fresh !== sentToken) {
                init.headers = Object.assign({}, init.headers, { 'X-CSRF-Token': fresh });
                res = await nativeFetch(input, init);
            }
        }
        return res;
    };
})();

let logCatalog = null;
let logState = {
    channelLabel: null,
    channelNetwork: null,
    network: null, // network shown in the channel list (sidebar picker)
    joined: false,
    debug: false, // viewing the bot's process log (logs/debug) instead of a channel
    selectedDate: null,
    eventSource: null,
    stickToBottom: true,
    calendarMonth: null,
};
let logPanelListenersBound = false;
let currentStatsSource = null;
let activityChart = null;
let cryptoMarketChart = null;
let cryptoChartRange = '1w';
let forexChartRange = '1w';
const cryptoChartColors = ['#38bdf8', '#c084fc', '#22c55e', '#f472b6', '#fbbf24', '#a78bfa', '#2dd4bf', '#fb7185', '#94a3b8', '#e879f9'];
let lastIsAdmin = false;
let lastStaffAdmin = false;
const PROGTODO_SORT_STORAGE_KEY = 'botIAask_progtodo_sort';
let lastProgtodoItems = null;
let lastProgtodoStaff = false;
let weatherIntervalId = null;
let lastWeatherRefreshMinutes = null;

const VALID_THEMES = ['dark', 'light', 'mono'];
const UI_THEME_STORAGE_KEY = 'botIAask_ui_theme';

// Stroke icons (24×24, width 2) — same as sidebar .nav-link svg; .row-action__icon → 20×20
const _icon24 = (paths) => `<svg class="row-action__icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${paths}</svg>`;
const rowIcons = {
    download: _icon24('<path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"></path><polyline points="7 10 12 15 17 10"></polyline><line x1="12" y1="15" x2="12" y2="3"></line>'),
    view: _icon24('<path d="M1 12s4-8 11-8 11 8 11 8-4 8-11 8-11-8-11-8z"></path><circle cx="12" cy="12" r="3"></circle>'),
    trash: _icon24('<polyline points="3 6 5 6 21 6"></polyline><path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6m3 0V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2"></path><line x1="10" y1="11" x2="10" y2="17"></line><line x1="14" y1="11" x2="14" y2="17"></line>'),
    archive: _icon24('<polyline points="21 8 21 16 3 16 3 8"></polyline><line x1="1" y1="8" x2="23" y2="8"></line><path d="M10 3h4a2 2 0 0 1 2 2v1H8V5a2 2 0 0 1 2-2z"></path>'),
    check: _icon24('<polyline points="20 6 9 17 4 12"></polyline>'),
    x: _icon24('<line x1="18" y1="6" x2="6" y2="18"></line><line x1="6" y1="6" x2="18" y2="18"></line>'),
    linkOut: _icon24('<path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"></path><polyline points="15 3 21 3 21 9"></polyline><line x1="10" y1="14" x2="21" y2="3"></line>'),
    copy: _icon24('<rect x="9" y="9" width="13" height="13" rx="2" ry="2"></rect><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"></path>'),
    /** Article / feed page (distinct from short URL link) */
    globe: _icon24('<circle cx="12" cy="12" r="10"></circle><line x1="2" y1="12" x2="22" y2="12"></line><path d="M12 2a15.3 15.3 0 0 1 4 10 15.3 15.3 0 0 1-4 10 15.3 15.3 0 0 1-4-10 15.3 15.3 0 0 1 4-10z"></path>'),
    /** Shortened / companion URL */
    linkChain: _icon24('<path d="M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71"></path><path d="M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71"></path>'),
};

/** Open-Meteo icon kinds → Meteocons (Bas Milius, MIT; embedded under /static/weather/). night=true picks the moon variant. */
function weatherIconHTML(kind, night) {
    const day = {
        clear: 'clear-day', night_clear: 'clear-night', partly: 'partly-cloudy-day', cloud: 'cloudy', fog: 'fog',
        rain: 'rain', snow: 'snow', shower: 'partly-cloudy-day-rain', thunder: 'thunderstorms-rain',
    };
    const moon = { clear: 'clear-night', partly: 'partly-cloudy-night', shower: 'partly-cloudy-night-rain' };
    const k = kind != null ? String(kind) : 'cloud';
    const name = (night && moon[k]) || day[k] || 'cloudy';
    return `<img class="weather-icon-svg" src="/static/weather/${name}.svg" alt="" decoding="async">`;
}

/** Max/min °C as themed pills (matches IRC red/blue pattern on the web). */
function weatherTempPillsHTML(maxC, minC) {
    const hi = Math.round(Number(maxC));
    const lo = Math.round(Number(minC));
    return `<span class="weather-temp-pill weather-temp-pill--max">${hi}°</span><span class="weather-daily__temps-sep" aria-hidden="true">/</span><span class="weather-temp-pill weather-temp-pill--min">${lo}°</span>`;
}

/**
 * One short label for the condition (Sunny, Cloudy, Windy, …). Icon kind is from the API; wind can promote "Windy" for fair-weather days.
 * @param {string} kind
 * @param {{ isDay?: number, windKmh?: number | null, daily?: boolean }} [opts]
 */
function weatherKindToShortLabel(kind, opts) {
    const k = kind != null ? String(kind) : 'cloud';
    const daily = opts && opts.daily;
    const isDay = !(opts && opts.isDay === 0);
    const w = opts && opts.windKmh != null && opts.windKmh !== '' ? Number(opts.windKmh) : NaN;
    if (!daily && !Number.isNaN(w) && w >= 32) {
        if (k === 'clear' || k === 'partly' || k === 'cloud' || k === 'night_clear') {
            return 'Windy';
        }
    }
    if (k === 'clear') {
        return isDay ? 'Sunny' : 'Clear';
    }
    if (k === 'night_clear') {
        return 'Clear';
    }
    const m = {
        partly: 'Partly cloudy',
        cloud: 'Cloudy',
        fog: 'Foggy',
        rain: 'Rainy',
        snow: 'Snowy',
        shower: 'Showers',
        thunder: 'Thunderstorms',
    };
    return m[k] || 'Cloudy';
}

async function fetchServerWeather() {
    const elLoad = document.getElementById('server-weather-loading');
    const elErr = document.getElementById('server-weather-error');
    const elBody = document.getElementById('server-weather-body');
    if (!elLoad || !elErr || !elBody) return;
    elErr.classList.add('hidden');
    elLoad.classList.remove('hidden');
    elBody.classList.add('hidden');
    try {
        const res = await fetch('/api/weather');
        const data = await res.json();
        elLoad.classList.add('hidden');
        if (!data.ok) {
            elErr.textContent = data.message || 'Weather unavailable';
            elErr.classList.remove('hidden');
            return;
        }
        const place = document.getElementById('server-weather-place');
        if (place) {
            const tz = data.timezone ? ` · ${data.timezone}` : '';
            place.textContent = (data.location || '—') + tz;
        }
        const c = data.current;
        if (c) {
            const t = document.getElementById('server-weather-temp');
            if (t) t.textContent = Math.round(c.temp_c) + '°C';
            const labelEl = document.getElementById('server-weather-label');
            if (labelEl) {
                const short = weatherKindToShortLabel(c.icon, { isDay: c.is_day, windKmh: c.wind_kmh });
                labelEl.textContent = short;
            }
            const heroI = document.getElementById('server-weather-hero-icon');
            if (heroI) heroI.innerHTML = weatherIconHTML(c.icon, c.is_day === 0);
            const heroExtras = document.getElementById('server-weather-hero-extras');
            if (heroExtras) {
                heroExtras.innerHTML = '';
                const hasFeels = c.apparent_c != null && Number.isFinite(Number(c.apparent_c));
                const rh = c.humidity != null ? Number(c.humidity) : NaN;
                const hasRh = Number.isFinite(rh) && rh >= 0 && rh <= 100;
                if (hasFeels) {
                    const p = document.createElement('p');
                    p.textContent = `Feels like ${Math.round(Number(c.apparent_c))}°C`;
                    heroExtras.appendChild(p);
                }
                if (hasRh) {
                    const p = document.createElement('p');
                    p.textContent = `Humidity ${Math.round(rh)}%`;
                    heroExtras.appendChild(p);
                }
            }
            const meta = document.getElementById('server-weather-meta');
            if (meta) {
                const bits = [];
                if (c.wind_kmh != null && Number.isFinite(Number(c.wind_kmh))) {
                    bits.push(`Wind ${Math.round(Number(c.wind_kmh))} km/h`);
                }
                meta.textContent = bits.length ? bits.join(' · ') : '—';
            }
        }
        const todayR = document.getElementById('server-weather-today-range');
        if (todayR) {
            if (Array.isArray(data.daily) && data.daily[0] && Number.isFinite(Number(data.daily[0].max_c)) && Number.isFinite(Number(data.daily[0].min_c))) {
                const t0 = data.daily[0];
                todayR.innerHTML = `<p class="weather-today__label">Today</p><div class="weather-today__row">${weatherTempPillsHTML(t0.max_c, t0.min_c)}</div>`;
                todayR.classList.remove('hidden');
            } else {
                todayR.innerHTML = '';
                todayR.classList.add('hidden');
            }
        }
        const dailyEl = document.getElementById('server-weather-daily');
        if (dailyEl && Array.isArray(data.daily)) {
            dailyEl.innerHTML = data.daily
                .map((d) => {
                    const short = weatherKindToShortLabel(d.icon, { daily: true });
                    return `<div class="weather-daily__cell" role="listitem">
                        <div class="weather-daily__icon">${weatherIconHTML(d.icon)}</div>
                        <div class="weather-daily__word">${financeEscapeHtml(short)}</div>
                        <div class="weather-daily__dow">${financeEscapeHtml(d.weekday || '')}</div>
                        <div class="weather-daily__temps">${weatherTempPillsHTML(d.max_c, d.min_c)}</div>
                        ${d.pop > 0 ? `<div class="weather-daily__pop">Rain ${d.pop}%</div>` : '<div class="weather-daily__pop">&nbsp;</div>'}
                    </div>`;
                })
                .join('');
        }
        const fetchEl = document.getElementById('server-weather-fetched');
        if (fetchEl && data.fetched_at) {
            try {
                const dt = new Date(data.fetched_at);
                fetchEl.textContent = 'Updated ' + dt.toLocaleString();
            } catch {
                fetchEl.textContent = '';
            }
        }
        elBody.classList.remove('hidden');
    } catch (e) {
        console.error('weather', e);
        elLoad.classList.add('hidden');
        elErr.textContent = 'Could not load weather';
        elErr.classList.remove('hidden');
    }
}

function newsSourceAbbrevFromKey(key) {
    let out = '';
    for (const c of String(key)) {
        if (/[a-z0-9]/i.test(c)) {
            out += c.toUpperCase();
            if (out.length >= 3) break;
        }
    }
    return out || '?';
}

function isSafeImageSrc(url) {
    if (url == null || String(url).trim() === '') return false;
    try {
        const u = new URL(String(url).trim());
        return u.protocol === 'http:' || u.protocol === 'https:';
    } catch {
        return false;
    }
}

/** Normalized, attribute-safe image URL (new URL().href percent-encodes quotes/spaces) or ''. */
function safeImageHref(url) {
    return isSafeImageSrc(url) ? new URL(String(url).trim()).href : '';
}

/** RSS source key from API + optional icon URL from feed → mark before title */
function newsSourceBadgeFor(source, sourceIcon) {
    const s = source != null ? String(source).trim() : '';
    if (s === 'hacker-news') {
        return '<span class="news-source-badge news-source-badge--hn" title="Hacker News" aria-label="Source: Hacker News"><span class="news-hn-y" aria-hidden="true">Y</span></span>';
    }
    if (!s) {
        return '';
    }
    const abbr = newsSourceAbbrevFromKey(s);
    const displaySource = s.split(/[-_]+/).filter(Boolean).map((w) => w[0].toUpperCase() + w.slice(1).toLowerCase()).join(' ') || s;
    const titleAttr = financeEscapeHtml(displaySource);
    if (isSafeImageSrc(sourceIcon)) {
        const srcAttr = JSON.stringify(safeImageHref(sourceIcon)).replace(/&/g, '&amp;').replace(/</g, '&lt;');
        return `<span class="news-source-badge news-source-badge--img" title="${titleAttr}" aria-label="Source: ${titleAttr}"><img class="news-source-badge__img" src=${srcAttr} alt="" width="20" height="20" loading="lazy" decoding="async" /></span>`;
    }
    const abbrH = financeEscapeHtml(abbr);
    return `<span class="news-source-badge news-source-badge--txt" title="${titleAttr}" aria-label="Source: ${titleAttr}"><span class="news-source-badge__txt" aria-hidden="true">${abbrH}</span></span>`;
}

function normalizeTheme(t, fallback = 'light') {
    return VALID_THEMES.includes(t) ? t : fallback;
}

function readGuestTheme() {
    try {
        return normalizeTheme(localStorage.getItem(UI_THEME_STORAGE_KEY), 'light');
    } catch {
        return 'light';
    }
}

let appliedTheme = null;

function applyTheme(theme) {
    const t = normalizeTheme(theme, 'light');
    if (t === appliedTheme) return; // every status poll lands here
    appliedTheme = t;
    document.documentElement.setAttribute('data-theme', t);
    if (typeof Chart !== 'undefined') {
        Chart.defaults.color = csVar('--chart-tick');
        Chart.defaults.borderColor = csVar('--chart-grid');
        Chart.defaults.font.family = getComputedStyle(document.body).fontFamily;
        Chart.defaults.datasets.bar.maxBarThickness = 26;
    }
    syncActivityChartColors();
    if (csState.bound && document.getElementById('panel-chanstats').classList.contains('active')) fetchChanStats();
    // A chart copies the scale defaults when it is built, so the finance charts are rebuilt.
    if (cryptoMarketChart) {
        cryptoMarketChart.destroy();
        cryptoMarketChart = null;
        clearForexChartsGrid();
        if (document.getElementById('panel-finance').classList.contains('active')) {
            fetchCryptoChart();
            fetchForexChart();
        }
    }
}

function syncThemeSelectFromState(isAuthenticated, serverTheme) {
    const sel = document.getElementById('theme-select');
    if (!sel) return;
    sel.disabled = false;
    const t = isAuthenticated
        ? normalizeTheme(serverTheme, 'dark')
        : readGuestTheme();
    sel.value = t;
    applyTheme(t);
}

const MOBILE_SIDEBAR_MAX_WIDTH = 1024;

function isMobileNavLayout() {
    return window.innerWidth <= MOBILE_SIDEBAR_MAX_WIDTH;
}

function updateMobileSidebarAria() {
    const sidebar = document.getElementById('sidebar');
    const toggle = document.getElementById('sidebar-toggle');
    if (!sidebar) return;
    if (isMobileNavLayout()) {
        const open = sidebar.classList.contains('open');
        sidebar.inert = !open; // off screen: not focusable, not announced
        if (toggle) {
            toggle.setAttribute('aria-expanded', open ? 'true' : 'false');
            toggle.setAttribute('aria-label', open ? 'Close menu' : 'Open menu');
        }
    } else {
        sidebar.inert = false;
        if (toggle) {
            toggle.setAttribute('aria-expanded', 'false');
            toggle.setAttribute('aria-label', 'Open menu');
        }
    }
}

function openSidebar() {
    if (!isMobileNavLayout()) return;
    const sidebar = document.getElementById('sidebar');
    const backdrop = document.getElementById('sidebar-backdrop');
    if (!sidebar) return;
    sidebar.classList.add('open');
    backdrop?.classList.remove('hidden');
    backdrop?.setAttribute('aria-hidden', 'false');
    document.body.style.overflow = 'hidden';
    updateMobileSidebarAria();
}

function closeSidebar() {
    const sidebar = document.getElementById('sidebar');
    const backdrop = document.getElementById('sidebar-backdrop');
    if (isMobileNavLayout() && sidebar?.contains(document.activeElement)) document.getElementById('sidebar-toggle')?.focus();
    sidebar?.classList.remove('open');
    backdrop?.classList.add('hidden');
    backdrop?.setAttribute('aria-hidden', 'true');
    document.body.style.overflow = '';
    updateMobileSidebarAria();
}

function toggleSidebar() {
    const sidebar = document.getElementById('sidebar');
    if (sidebar?.classList.contains('open')) {
        closeSidebar();
    } else {
        openSidebar();
    }
}

function closeSidebarIfMobile() {
    if (isMobileNavLayout()) closeSidebar();
}

// Routing logic
function showPanel(panelId) {
    if (!document.getElementById(`panel-${panelId}`)) panelId = 'dashboard';
    // Update links
    document.querySelectorAll('.nav-link').forEach(link => {
        link.classList.toggle('active', link.getAttribute('href') === `#${panelId}`);
    });

    // Update panels
    document.querySelectorAll('.panel').forEach(panel => {
        panel.classList.toggle('active', panel.id === `panel-${panelId}`);
    });

    // Specific panel initializers
    if (panelId === 'bookmarks') fetchBookmarks(1);
    if (panelId === 'pastes') {
        fetchApprovedPastes(1);
        fetchPendingPastes();
    }
    if (panelId === 'uploads') {
        fetchUploadSettings();
        fetchPendingFiles();
        fetchApprovedFiles(1);
    }
    if (panelId === 'news') fetchNews(1);
    if (panelId === 'admin') {
        adminTabShow();
        fetchUsers();
        fetchIRCNetworks();
        fetchIRCConfigAdmins();
        fetchWeatherSettings();
        fetchLoggerSettings();
        fetchAISettings();
    }
    if (panelId === 'dashboard') {
         if (!activityChart) initChart();
         fetchHistory(currentTimeframe);
         fetchServerWeather();
    }
    if (panelId === 'finance') fetchFinance();
    if (panelId === 'chanstats') initChanStats();
    if (panelId === 'logs') {
        fetchLogCatalog();
        bindLogsPanelListeners();
    }
    if (panelId === 'todos') fetchProgrammerTodos();
    if (panelId === 'changelog') loadChangelog();
    if (panelId === 'github') fetchGitHubRepos();
    if (panelId === 'reddit') fetchReddit();
    if (panelId === 'lurkquest') fetchLurkQuest();

    closeSidebarIfMobile();
}

// Handle browser navigation
window.addEventListener('hashchange', () => {
    const hash = window.location.hash.substring(1) || 'dashboard';
    showPanel(hash);
});
// The link of the panel already shown fires no hashchange: reload that panel instead.
document.addEventListener('click', (e) => {
    const a = e.target.closest('a[href^="#"]');
    if (a && a.hash && a.hash === window.location.hash) showPanel(a.hash.slice(1));
});

// Initialization
document.addEventListener('DOMContentLoaded', () => {
    const initialHash = window.location.hash.substring(1) || 'dashboard';
    showPanel(initialHash);

    document.getElementById('pending-approvals-goto-pastes')?.addEventListener('click', () => {
        window.location.hash = 'pastes';
    });
    document.getElementById('pending-approvals-goto-uploads')?.addEventListener('click', () => {
        window.location.hash = 'uploads';
    });
    document.getElementById('irc-autojoin-persist')?.addEventListener('change', ircAutojoinPersistToggled);
    ircAutojoinPersistToggled();

    document.getElementById('sidebar-backdrop')?.addEventListener('click', closeSidebar);
    window.addEventListener('resize', () => {
        if (!isMobileNavLayout()) closeSidebar();
        else updateMobileSidebarAria();
    });
    document.addEventListener('keydown', (e) => {
        if (e.key !== 'Escape') return;
        if (document.getElementById('sidebar')?.classList.contains('open')) {
            closeSidebar();
        }
    });
    updateMobileSidebarAria();

    applyWeatherRefreshPolling(30);
    let statusIntervalId = null;
    const applyStatusPolling = () => {
        if (statusIntervalId) {
            clearInterval(statusIntervalId);
            statusIntervalId = null;
        }
        // Fast refresh while the tab is visible (IRC up/down, auth, pending counts).
        // Throttle in background to avoid idle tabs hammering the server.
        const ms = document.hidden ? 60000 : 5000;
        statusIntervalId = setInterval(fetchStatus, ms);
        fetchStatus();
    };
    applyStatusPolling();
    document.addEventListener('visibilitychange', applyStatusPolling);
    
    // Refresh the panel on screen; a hidden tab polls nothing.
    const panelShown = (id) => !document.hidden && document.getElementById('panel-' + id).classList.contains('active');
    setInterval(() => {
        if (panelShown('finance')) fetchFinance();
    }, 60000);
    setInterval(() => {
        if (panelShown('news')) fetchNews(newsPage);
        // not while an urgency <select> is open: the re-render would close it
        if (panelShown('todos') && !document.activeElement?.closest('#programmer-todos-list')) fetchProgrammerTodos();
    }, 30000);
    setInterval(() => {
        if (lastStaffAdmin && panelShown('pastes')) {
            fetchPendingPastes();
            fetchApprovedPastes(pastePage);
        }
        if (lastStaffAdmin && panelShown('uploads')) {
            fetchPendingFiles();
            fetchApprovedFiles(filePage);
        }
    }, 5000);

    document.querySelectorAll('.crypto-range-btn:not(.forex-range-btn)').forEach((btn) => {
        btn.addEventListener('click', () => {
            const r = btn.getAttribute('data-range');
            document.querySelectorAll('.crypto-range-btn:not(.forex-range-btn)').forEach((b) => b.classList.remove('active'));
            btn.classList.add('active');
            fetchCryptoChart(r);
        });
    });
    document.querySelectorAll('.forex-range-btn').forEach((btn) => {
        btn.addEventListener('click', () => {
            const r = btn.getAttribute('data-range');
            document.querySelectorAll('.forex-range-btn').forEach((b) => b.classList.remove('active'));
            btn.classList.add('active');
            fetchForexChart(r);
        });
    });

    const progtodoSort = document.getElementById('progtodo-sort');
    if (progtodoSort) {
        try {
            const stored = sessionStorage.getItem(PROGTODO_SORT_STORAGE_KEY);
            if (stored && [...progtodoSort.options].some((o) => o.value === stored)) {
                progtodoSort.value = stored;
            }
        } catch (e) {
            /* ignore */
        }
        progtodoSort.addEventListener('change', onProgtodoSortChange);
    }
    updateProgtodoAddButtonVisibility();
});

async function fetchStatus() {
    try {
        const res = await fetch('/api/status');
        if (!res.ok) throw new Error('Status fetch failed');
        const data = await res.json();
        const adminChanged = lastIsAdmin !== !!data.is_admin;
        lastIsAdmin = !!data.is_admin;
        lastStaffAdmin = data.staff_admin != null ? !!data.staff_admin : !!data.is_admin;
        updateProgtodoAddButtonVisibility();
        if (data.stats_interval_seconds != null && Number.isFinite(data.stats_interval_seconds) && data.stats_interval_seconds > 0) {
            statsIntervalSec = Math.max(1, Math.floor(data.stats_interval_seconds));
        }

        let wMin = data.weather_refresh_minutes;
        if (!Number.isFinite(wMin) || wMin < 1) wMin = 30;
        applyWeatherRefreshPolling(wMin);

        const appVersionEl = document.getElementById('app-version');
        if (appVersionEl && data.version) {
            appVersionEl.textContent = 'v' + String(data.version);
        }
        renderStatTiles(data);
        
        // Features
        updateNewsStatus(data.rss_enabled, data.is_admin);
        updateStatsStatus(data.stats_enabled, data.is_admin);
        updateGitHubStatus(data.github_enabled, data.is_admin);
        setFeatureSwitch('reddit', !!data.reddit_enabled);
        const actEmpty = document.getElementById('activity-chart-empty');
        if (activityChart && actEmpty && !actEmpty.classList.contains('hidden') && currentTimeframe) {
            setActivityChartEmptyHint(currentTimeframe, activityChart.data.labels.length);
        }
        
        // State updates
        updateAdminView(data.is_admin);
        if (!data.is_admin && document.querySelector('#admin-nav .nav-link.active')) {
            window.location.hash = 'dashboard'; // signed out on an admin page
        } else if (adminChanged) {
            // the panel was drawn before we knew who is signed in: redraw it with the right columns
            const active = document.querySelector('.panel.active');
            if (active) showPanel(active.id.replace('panel-', ''));
        }
        updateIRCAuthStatus(data.irc_authenticated, data.authenticated_networks, data.total_networks);
        syncThemeSelectFromState(!!data.is_admin, data.ui_theme);

        const pendBanner = document.getElementById('pending-approvals-banner');
        const pendText = document.getElementById('pending-approvals-banner-text');
        const pendActions = document.getElementById('pending-approvals-actions');
        const btnPastes = document.getElementById('pending-approvals-goto-pastes');
        const btnUploads = document.getElementById('pending-approvals-goto-uploads');
        if (pendBanner && pendText) {
            const pp = data.pending_pastes ?? 0;
            const pu = data.pending_uploads ?? 0;
            const staff = data.staff_admin != null ? !!data.staff_admin : !!data.is_admin;
            if (staff && (pp > 0 || pu > 0)) {
                pendText.textContent = `Reminder: ${pp} pending paste(s) and ${pu} pending file upload(s) awaiting approval.`;
                pendBanner.classList.remove('hidden');
                if (pendActions) {
                    pendActions.classList.remove('hidden');
                    if (btnPastes) btnPastes.classList.toggle('hidden', pp <= 0);
                    if (btnUploads) btnUploads.classList.toggle('hidden', pu <= 0);
                }
            } else {
                pendBanner.classList.add('hidden');
                if (pendActions) pendActions.classList.add('hidden');
            }
        }
        
        const statusText = document.getElementById('status-text');
        const statusBadge = document.getElementById('status-badge');
        const connectedNets = data.connected_networks;
        const totalNets = data.total_networks;
        statusBadge.classList.remove('badge-online', 'badge-warning');
        if (typeof totalNets === 'number' && totalNets > 0 && connectedNets < totalNets) {
            // Partial outage: some but not all configured networks are up — distinct from
            // both "Operational" and "IRC disconnected" so it isn't reported as fully healthy.
            statusText.textContent = connectedNets + '/' + totalNets + ' networks connected';
            statusBadge.classList.add('badge-warning');
        } else if (data.connected) {
            statusText.textContent = 'Operational';
            statusBadge.classList.add('badge-online');
        } else {
            statusText.textContent = 'IRC disconnected';
        }

        if (data.needs_password_change && data.is_admin) {
            showForcePassword();
        }

        if (data.irc_admin_nicknames != null || data.web_admin_usernames != null) {
            updateAdminsUI(data.irc_admin_nicknames || [], data.web_admin_usernames || []);
        }
    } catch (e) {
        console.error("Status check failed", e);
        document.getElementById('status-text').textContent = 'Disconnected';
        document.getElementById('status-badge').classList.remove('badge-online');
    }
}

function applyWeatherRefreshPolling(minutes) {
    let m = minutes;
    if (!Number.isFinite(m) || m < 1) m = 30;
    m = Math.max(1, Math.floor(m));
    if (lastWeatherRefreshMinutes === m) return;
    lastWeatherRefreshMinutes = m;
    if (weatherIntervalId) {
        clearInterval(weatherIntervalId);
        weatherIntervalId = null;
    }
    weatherIntervalId = setInterval(fetchServerWeather, m * 60 * 1000);
}

function updateAdminView(isAdmin) {
    const adminNav = document.getElementById('admin-nav');
    const adminBadge = document.getElementById('admin-badge');
    const loginBtn = document.getElementById('login-btn');
    const logoutBtn = document.getElementById('logout-btn');
    const pendingSec = document.getElementById('pending-pastes-section');
    const pendingFilesSec = document.getElementById('pending-files-section');
    const uploadSettingsCard = document.getElementById('upload-settings-card');

    if (isAdmin) {
        adminNav.classList.remove('hidden');
        adminBadge.classList.remove('hidden');
        loginBtn.classList.add('hidden');
        logoutBtn.classList.remove('hidden');
        if (pendingSec) pendingSec.classList.toggle('hidden', !lastStaffAdmin);
        if (pendingFilesSec) pendingFilesSec.classList.toggle('hidden', !lastStaffAdmin);
        if (uploadSettingsCard) uploadSettingsCard.classList.toggle('hidden', !lastStaffAdmin);
        document.getElementById('irc-networks-wrap')?.classList.remove('hidden');
        document.getElementById('irc-autojoin-wrap')?.classList.remove('hidden');
        document.getElementById('irc-config-admins-wrap')?.classList.remove('hidden');
        document.getElementById('irc-access-wrap')?.classList.remove('hidden');
        document.getElementById('irc-youtube-wrap')?.classList.remove('hidden');
        document.getElementById('irc-guard-wrap')?.classList.remove('hidden');
        document.getElementById('admin-fetch-btn')?.classList.remove('hidden');
        document.getElementById('admin-rss-settings-btn')?.classList.remove('hidden');
        document.getElementById('news-admin-header')?.classList.remove('hidden');
        document.getElementById('bookmarks-admin-header')?.classList.remove('hidden');
        document.getElementById('admin-github-settings-btn')?.classList.remove('hidden');
        document.getElementById('github-admin-header')?.classList.remove('hidden');
        document.getElementById('github-admin-add')?.classList.remove('hidden');
        if (window.location.hash === '#admin') {
            fetchIRCNetworks();
            fetchIRCConfigAdmins();
            fetchWeatherSettings();
            fetchLoggerSettings();
            fetchAISettings();
        }
    } else {
        adminNav.classList.add('hidden');
        adminBadge.classList.add('hidden');
        loginBtn.classList.remove('hidden');
        logoutBtn.classList.add('hidden');
        if (pendingSec) pendingSec.classList.add('hidden');
        if (pendingFilesSec) pendingFilesSec.classList.add('hidden');
        if (uploadSettingsCard) uploadSettingsCard.classList.add('hidden');
        document.getElementById('irc-networks-wrap')?.classList.add('hidden');
        document.getElementById('irc-autojoin-wrap')?.classList.add('hidden');
        document.getElementById('irc-config-admins-wrap')?.classList.add('hidden');
        document.getElementById('irc-access-wrap')?.classList.add('hidden');
        document.getElementById('irc-youtube-wrap')?.classList.add('hidden');
        document.getElementById('irc-guard-wrap')?.classList.add('hidden');
        document.getElementById('admin-fetch-btn')?.classList.add('hidden');
        document.getElementById('admin-rss-settings-btn')?.classList.add('hidden');
        document.getElementById('news-admin-header')?.classList.add('hidden');
        document.getElementById('bookmarks-admin-header')?.classList.add('hidden');
        document.getElementById('rss-admin-settings')?.classList.add('hidden');
        document.getElementById('admin-github-settings-btn')?.classList.add('hidden');
        document.getElementById('github-admin-header')?.classList.add('hidden');
        document.getElementById('github-admin-add')?.classList.add('hidden');
        document.getElementById('github-admin-settings')?.classList.add('hidden');
        document.getElementById('github-webhook-help')?.classList.add('hidden');
    }
}

function updateIRCAuthStatus(authenticated, authenticatedNets, totalNets) {
    const badge = document.getElementById('irc-auth-badge');
    const text = document.getElementById('irc-auth-text');
    if (!authenticated) {
        badge.classList.add('hidden');
        return;
    }
    badge.classList.remove('hidden');
    if (typeof totalNets === 'number' && totalNets > 1 && authenticatedNets < totalNets) {
        // ANY-network "authenticated" true doesn't mean every network is — show the split
        // so a stale/partial SASL state doesn't read as fully identified.
        text.textContent = 'Identified (' + authenticatedNets + '/' + totalNets + ')';
    } else {
        text.textContent = 'Identified';
    }
}

// LOGS SYSTEM (catalog, calendar, SSE / history)
function bindLogsPanelListeners() {
    if (logPanelListenersBound) return;
    logPanelListenersBound = true;

    document.getElementById('logs-channel-filter')?.addEventListener('input', () => renderLogChannelList());
    document.getElementById('logs-network-filter')?.addEventListener('change', (e) => {
        logState.network = e.target.value;
        try { localStorage.setItem('logsNetwork', logState.network); } catch (_) {}
        renderLogChannelList();
    });
    document.getElementById('logs-close-view')?.addEventListener('click', closeLogsView);

    const calToggle = document.getElementById('log-calendar-toggle');
    const calPop = document.getElementById('log-calendar-popover');
    calToggle?.addEventListener('click', (e) => {
        e.stopPropagation();
        // On phones the popover is a fixed bottom sheet; the card's backdrop-filter would make
        // "fixed" relative to the card, so it's hosted on <body> there.
        if (calPop) (window.matchMedia('(max-width: 640px)').matches ? document.body : calToggle.parentElement).appendChild(calPop);
        calPop?.classList.toggle('hidden');
        const expanded = calPop && !calPop.classList.contains('hidden');
        calToggle.setAttribute('aria-expanded', expanded ? 'true' : 'false');
        if (expanded) renderLogCalendar();
    });
    document.getElementById('log-cal-prev')?.addEventListener('click', () => {
        if (!logState.calendarMonth) return;
        logState.calendarMonth = new Date(logState.calendarMonth.getFullYear(), logState.calendarMonth.getMonth() - 1, 1);
        renderLogCalendar();
    });
    document.getElementById('log-cal-next')?.addEventListener('click', () => {
        if (!logState.calendarMonth) return;
        logState.calendarMonth = new Date(logState.calendarMonth.getFullYear(), logState.calendarMonth.getMonth() + 1, 1);
        renderLogCalendar();
    });

    document.addEventListener('click', () => {
        calPop?.classList.add('hidden');
        calToggle?.setAttribute('aria-expanded', 'false');
    });
    calPop?.addEventListener('click', (e) => e.stopPropagation());

    document.getElementById('log-jump-latest')?.addEventListener('click', () => {
        logState.stickToBottom = true;
        scrollLogToEnd();
        document.getElementById('log-jump-latest')?.classList.add('hidden');
    });

    const scrollEl = document.getElementById('log-scroll');
    scrollEl?.addEventListener('scroll', () => {
        if (!scrollEl) return;
        const nearBottom = scrollEl.scrollHeight - scrollEl.scrollTop - scrollEl.clientHeight < 80;
        logState.stickToBottom = nearBottom;
        document.getElementById('log-jump-latest')?.classList.toggle('hidden', nearBottom);
    });
}

function parseISODate(s) {
    const p = String(s).split('-').map(Number);
    if (p.length !== 3 || p.some((n) => !Number.isFinite(n))) return null;
    return new Date(p[0], p[1] - 1, p[2]);
}

function dateISOLocal(d) {
    const y = d.getFullYear();
    const m = String(d.getMonth() + 1).padStart(2, '0');
    const day = String(d.getDate()).padStart(2, '0');
    return `${y}-${m}-${day}`;
}

async function fetchLogCatalog() {
    try {
        const res = await fetch('/api/logs/catalog');
        if (!res.ok) throw new Error('catalog failed');
        logCatalog = await res.json();
        const hint = document.getElementById('logs-retention-hint');
        if (hint && logCatalog.calendar) {
            const c = logCatalog.calendar;
            hint.textContent =
                c.rotation_days > 0
                    ? `Retention window: ${c.min_date} → ${c.max_date} (local)`
                    : `All log files on disk (local today ${c.server_local_today})`;
        }
        renderLogChannelList();
        if (logState.channelLabel) renderLogCalendar();
    } catch (e) {
        console.error('log catalog', e);
    }
}

function getLogChannelEntry(label, network) {
    if (!logCatalog?.channels) return null;
    return logCatalog.channels.find((c) => c.label === label && c.network === network) || null;
}

function renderLogChannelList() {
    const host = document.getElementById('logs-channel-groups');
    if (!host || !logCatalog?.channels) return;
    const q = (document.getElementById('logs-channel-filter')?.value || '').trim().toLowerCase();

    // One network at a time; entries with no recoverable network (pre-multi-network logs) go under "Other".
    const chans = logCatalog.channels.filter((c) => !c.debug);
    const debugEntries = logCatalog.channels.filter((c) => c.debug);
    const nets = [...new Set(chans.map((c) => c.network || ''))].sort((a, b) => (a === '') - (b === '') || a.localeCompare(b));
    if (logState.network == null) {
        try { logState.network = localStorage.getItem('logsNetwork'); } catch (_) {}
    }
    if (!nets.includes(logState.network)) logState.network = nets[0] ?? '';
    const sel = document.getElementById('logs-network-filter');
    if (sel) {
        sel.innerHTML = nets.map((n) => `<option value="${financeEscapeHtml(n)}">${financeEscapeHtml(n || 'Other')}</option>`).join('');
        sel.value = logState.network;
        sel.classList.toggle('hidden', nets.length < 2);
    }

    const inNet = chans.filter((c) => (c.network || '') === logState.network && (!q || c.label.toLowerCase().includes(q)));
    const joined = inNet.filter((c) => c.joined);
    const other = inNet.filter((c) => !c.joined);

    const mkRow = (c) => {
        const row = document.createElement('button');
        row.type = 'button';
        const active = logState.channelLabel === c.label && logState.channelNetwork === c.network;
        row.className = 'logs-channel-row mono' + (active ? ' active' : '');
        row.innerHTML = `<span>${financeEscapeHtml(c.label)}</span><span class="logs-channel-meta">${
            c.debug
                ? '<span class="log-badge log-badge-disk">Admin</span>'
                : c.joined
                ? '<span class="log-badge log-badge-live"><span class="dot pulse"></span>Live</span>'
                : '<span class="log-badge log-badge-disk">Disk</span>'
        }</span>`;
        row.addEventListener('click', () => selectLogChannel(c.label, c.network, c.joined, c.debug));
        return row;
    };

    host.innerHTML = '';
    const addGroup = (title, items) => {
        if (!items.length) return;
        const wrap = document.createElement('div');
        const t = document.createElement('div');
        t.className = 'logs-group-title';
        t.textContent = title;
        wrap.appendChild(t);
        items.forEach((c) => wrap.appendChild(mkRow(c)));
        host.appendChild(wrap);
    };
    addGroup('Bot', debugEntries);
    addGroup('Joined', joined);
    addGroup('Not joined (within retention)', other);
    if (!host.children.length) {
        host.innerHTML = '<p class="section-subtitle">No channels match.</p>';
    }
}

function selectLogChannel(label, network, joined, debug = false) {
    logState.channelLabel = label;
    logState.channelNetwork = network;
    logState.joined = joined;
    logState.debug = debug;
    if (logCatalog?.calendar?.server_local_today) {
        logState.selectedDate = logCatalog.calendar.server_local_today;
    }
    logState.calendarMonth = parseISODate(logState.selectedDate) || new Date();

    document.getElementById('logs-viewer-placeholder')?.classList.add('hidden');
    document.getElementById('logs-viewer')?.classList.remove('hidden');
    renderLogChannelList();
    updateLogToolbarBadges();
    updateLogDateLabel();
    reloadLogsForSelection();
}

function updateLogToolbarBadges() {
    const el = document.getElementById('logs-view-badges');
    if (!el) return;
    const today = logCatalog?.calendar?.server_local_today;
    const hist = logState.selectedDate && today && logState.selectedDate < today;
    const parts = [];
    if (logState.debug) {
        parts.push('<span class="log-badge log-badge-disk">Process log</span>');
    } else if (logState.joined) {
        parts.push('<span class="log-badge log-badge-live"><span class="dot pulse"></span>Joined</span>');
    } else {
        parts.push('<span class="log-badge log-badge-disk">Not joined</span>');
    }
    if (hist) {
        parts.push('<span class="log-badge log-badge-disk">Historical</span>');
    } else if (logState.selectedDate === today) {
        parts.push('<span class="log-badge log-badge-live"><span class="dot pulse"></span>Today</span>');
    }
    el.innerHTML = parts.join('');
    const title = document.getElementById('logs-view-title');
    if (title) title.textContent = logState.channelLabel ? `${logState.channelLabel}${logState.channelNetwork ? ' · ' + logState.channelNetwork : ''}` : '—';
}

function updateLogDateLabel() {
    const el = document.getElementById('log-selected-date-label');
    if (el) el.textContent = logState.selectedDate || '—';
}

function closeLogsView() {
    teardownLogStream();
    logState.channelLabel = null;
    logState.channelNetwork = null;
    logState.joined = false;
    logState.debug = false;
    logState.selectedDate = null;
    logState.stickToBottom = true;
    document.getElementById('logs-viewer')?.classList.add('hidden');
    document.getElementById('logs-viewer-placeholder')?.classList.remove('hidden');
    document.getElementById('log-scroll').innerHTML = '';
    renderLogChannelList();
}

function teardownLogStream() {
    if (logState.eventSource) {
        logState.eventSource.close();
        logState.eventSource = null;
    }
}

// mIRC palette for color codes 00–15; 16–98 (extended) render uncolored.
const IRC_COLORS = ['#ffffff', '#000000', '#00007f', '#009300', '#ff0000', '#7f0000', '#9c009c', '#fc7f00',
    '#ffff00', '#00fc00', '#009393', '#00ffff', '#0000fc', '#ff00ff', '#7f7f7f', '#d2d2d2'];
const IRC_FMT_RE = /\x03(?:(\d{1,2})(?:,(\d{1,2}))?)?|\x04(?:([0-9a-fA-F]{6})(?:,([0-9a-fA-F]{6}))?)?|[\x02\x0f\x11\x16\x1d\x1e\x1f]/g;

// ircFormat turns an IRC line with mIRC control codes (color, bold, italic, underline,
// strikethrough, reset) into DOM nodes. Text only goes through textContent, never innerHTML.
function ircFormat(text) {
    const frag = document.createDocumentFragment();
    const st = { fg: null, bg: null, b: false, i: false, u: false, s: false, rev: false };
    let last = 0;
    const emit = (chunk) => {
        if (!chunk) return;
        let fg = st.fg, bg = st.bg;
        if (st.rev) [fg, bg] = [bg || 'var(--bg-card)', fg || 'currentColor'];
        if (!fg && !bg && !st.b && !st.i && !st.u && !st.s) {
            frag.append(chunk);
            return;
        }
        const span = document.createElement('span');
        span.textContent = chunk;
        if (fg) span.style.color = fg;
        if (bg) span.style.backgroundColor = bg;
        if (st.b) span.style.fontWeight = '700';
        if (st.i) span.style.fontStyle = 'italic';
        const deco = [st.u && 'underline', st.s && 'line-through'].filter(Boolean).join(' ');
        if (deco) span.style.textDecoration = deco;
        frag.append(span);
    };
    for (const m of text.matchAll(IRC_FMT_RE)) {
        emit(text.slice(last, m.index));
        last = m.index + m[0].length;
        switch (m[0][0]) {
            case '\x03':
            case '\x04': {
                const hex = m[0][0] === '\x04';
                const fg = hex ? m[3] : m[1];
                if (fg == null) { st.fg = st.bg = null; break; }
                st.fg = hex ? '#' + fg : IRC_COLORS[+fg] || null;
                const bg = hex ? m[4] : m[2];
                if (bg != null) st.bg = hex ? '#' + bg : IRC_COLORS[+bg] || null;
                break;
            }
            case '\x02': st.b = !st.b; break;
            case '\x1d': st.i = !st.i; break;
            case '\x1f': st.u = !st.u; break;
            case '\x1e': st.s = !st.s; break;
            case '\x16': st.rev = !st.rev; break;
            case '\x0f': Object.assign(st, { fg: null, bg: null, b: false, i: false, u: false, s: false, rev: false }); break;
            default: break; // \x11 monospace: already monospace
        }
    }
    emit(text.slice(last));
    return frag;
}

function makeLogLine(text) {
    const line = document.createElement('div');
    line.className = 'log-line';
    if (logState.debug) {
        if (/panic|fatal|error|fail/i.test(text)) line.style.color = 'var(--error)';
        else if (/reconnect|disconnect|retry|restart|signal/i.test(text)) line.style.color = 'var(--accent)';
    } else if (text.includes('***') && text.includes('joined')) line.style.color = 'var(--success)';
    else if (text.includes('***') && (text.includes('left') || text.includes('quit'))) line.style.color = 'var(--error)';
    else if (text.includes('* ') && !text.includes('***')) line.style.color = 'var(--accent)';
    line.appendChild(ircFormat(text));
    return line;
}

function appendLogLine(text) {
    const scrollEl = document.getElementById('log-scroll');
    if (!scrollEl) return;
    scrollEl.appendChild(makeLogLine(text));
    if (logState.stickToBottom) scrollLogToEnd();
}

function scrollLogToEnd() {
    const scrollEl = document.getElementById('log-scroll');
    if (!scrollEl) return;
    requestAnimationFrame(() => {
        scrollEl.scrollTop = scrollEl.scrollHeight;
        requestAnimationFrame(() => {
            scrollEl.scrollTop = scrollEl.scrollHeight;
        });
    });
}

function reloadLogsForSelection() {
    if (!logState.channelLabel || !logState.selectedDate) return;
    teardownLogStream();
    const scrollEl = document.getElementById('log-scroll');
    if (scrollEl) scrollEl.innerHTML = '';
    logState.stickToBottom = true;
    document.getElementById('log-jump-latest')?.classList.add('hidden');

    const today = logCatalog?.calendar?.server_local_today;
    updateLogToolbarBadges();

    const params = new URLSearchParams(
        logState.debug
            ? { debug: '1', date: logState.selectedDate }
            : { channel: logState.channelLabel, network: logState.channelNetwork || '', date: logState.selectedDate }
    );
    if (logState.selectedDate === today) {
        const url = `/api/logs/stream?${params}`;
        const source = new EventSource(url);
        logState.eventSource = source;
        source.onmessage = (e) => {
            appendLogLine(e.data);
        };
        source.onerror = () => {
            /* browser reconnects EventSource; avoid noisy logs */
        };
    } else {
        (async () => {
            try {
                const res = await fetch(`/api/logs/history?${params}`);
                if (!res.ok) {
                    appendLogLine('[ERROR] Failed to load history');
                    return;
                }
                const data = await res.json();
                const lines = Array.isArray(data.lines) ? data.lines : [];
                const frag = document.createDocumentFragment();
                lines.forEach((t) => frag.appendChild(makeLogLine(String(t))));
                scrollEl?.appendChild(frag);
                if (data.truncated) {
                    const note = document.createElement('div');
                    note.className = 'log-line';
                    note.style.color = 'var(--text-muted)';
                    note.textContent = '[… truncated to last ' + lines.length + ' lines …]';
                    scrollEl?.appendChild(note);
                }
                scrollLogToEnd();
            } catch (e) {
                console.error(e);
                appendLogLine('[ERROR] History fetch failed');
            }
        })();
    }
}

function renderLogCalendar() {
    if (!logCatalog?.calendar || !logState.channelLabel) return;
    const { min_date, max_date, server_local_today } = logCatalog.calendar;
    const minD = parseISODate(min_date);
    const maxD = parseISODate(max_date);
    if (!logState.calendarMonth) logState.calendarMonth = parseISODate(server_local_today) || new Date();

    const monthLabel = document.getElementById('log-cal-month-label');
    if (monthLabel) {
        monthLabel.textContent = logState.calendarMonth.toLocaleString(undefined, { month: 'long', year: 'numeric' });
    }

    const foot = document.getElementById('log-cal-footnote');
    if (foot) {
        foot.textContent = `Selectable days: ${min_date} — ${max_date} (server local). Dots = log file on disk.`;
    }

    const prev = document.getElementById('log-cal-prev');
    const next = document.getElementById('log-cal-next');
    const firstOfMonth = new Date(logState.calendarMonth.getFullYear(), logState.calendarMonth.getMonth(), 1);
    const firstDow = firstOfMonth.getDay();
    const daysInMonth = new Date(logState.calendarMonth.getFullYear(), logState.calendarMonth.getMonth() + 1, 0).getDate();

    const prevLast = new Date(logState.calendarMonth.getFullYear(), logState.calendarMonth.getMonth(), 0);
    const nextFirst = new Date(logState.calendarMonth.getFullYear(), logState.calendarMonth.getMonth() + 1, 1);
    if (prev) {
        prev.disabled = !!(minD && prevLast < new Date(minD.getFullYear(), minD.getMonth(), minD.getDate()));
    }
    if (next) {
        next.disabled = !!(maxD && nextFirst > new Date(maxD.getFullYear(), maxD.getMonth(), maxD.getDate()));
    }

    const entry = getLogChannelEntry(logState.channelLabel, logState.channelNetwork);
    const hasLogSet = new Set(entry?.dates_with_logs || []);

    const grid = document.getElementById('log-cal-grid');
    if (!grid) return;
    grid.innerHTML = '';

    const pad = firstDow;
    for (let i = 0; i < pad; i++) {
        const x = document.createElement('div');
        x.className = 'log-cal-cell';
        x.style.visibility = 'hidden';
        grid.appendChild(x);
    }

    for (let day = 1; day <= daysInMonth; day++) {
        const d = new Date(logState.calendarMonth.getFullYear(), logState.calendarMonth.getMonth(), day);
        const iso = dateISOLocal(d);
        const btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'log-cal-cell';
        btn.textContent = String(day);

        const inRange = (!minD || d >= new Date(minD.getFullYear(), minD.getMonth(), minD.getDate())) &&
            (!maxD || d <= new Date(maxD.getFullYear(), maxD.getMonth(), maxD.getDate()));
        if (!inRange) {
            btn.disabled = true;
        } else {
            btn.addEventListener('click', () => {
                logState.selectedDate = iso;
                logState.calendarMonth = d;
                document.getElementById('log-calendar-popover')?.classList.add('hidden');
                document.getElementById('log-calendar-toggle')?.setAttribute('aria-expanded', 'false');
                updateLogDateLabel();
                updateLogToolbarBadges();
                reloadLogsForSelection();
            });
        }

        if (iso === server_local_today) btn.classList.add('today');
        if (iso === logState.selectedDate) btn.classList.add('selected');
        if (hasLogSet.has(iso)) btn.classList.add('has-log');

        grid.appendChild(btn);
    }
}

// renderStatTiles fills the Command Center tiles from /api/status.
function renderStatTiles(data) {
    document.getElementById('uptime').textContent = data.uptime || '--';
    const start = data.start_time ? new Date(data.start_time) : null;
    const startOK = start && !isNaN(start);
    document.getElementById('uptime-since').textContent = startOK
        ? 'since ' + start.toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' })
        : '\u00a0';

    const nets = data.networks || [];
    const up = nets.filter((n) => n.connected).length;
    const badge = document.getElementById('net-summary');
    badge.textContent = nets.length ? `${up}/${nets.length} online` : 'none';
    badge.dataset.state = !nets.length || up === 0 ? 'down' : (up < nets.length ? 'partial' : 'up');
    document.getElementById('server').innerHTML = nets.length
        ? nets.map((n) => `<li class="net-list__row">
                <span class="net-list__dot" data-on="${n.connected ? '1' : '0'}" title="${n.connected ? 'connected' : 'offline'}"></span>
                <span class="net-list__name">${financeEscapeHtml(n.name)}</span>
                <span class="net-list__nick mono">${financeEscapeHtml(n.nickname || 'Bot')}</span>
                <span class="net-list__chans mono" title="channels">${n.connected ? (n.channel_count || 0) + ' ch' : 'offline'}</span>
            </li>`).join('')
        : '<li class="net-list__row net-list__empty">No networks configured</li>';

    const reqs = Number(data.ai_requests) || 0;
    document.getElementById('ai_requests').textContent = reqs.toLocaleString();
    const hours = startOK ? (Date.now() - start.getTime()) / 3600000 : 0;
    document.getElementById('ai_requests-rate').textContent = hours >= 1
        ? `≈ ${(reqs / hours).toFixed(reqs / hours < 10 ? 1 : 0)} per hour since start`
        : 'since start';
    document.getElementById('ai_model').textContent = data.ai_model || 'Unknown';
    const model = document.getElementById('ai_model');
    model.title = data.ai_model || '';
}

// setFeatureSwitch reflects a feature's state on its switch; only admins can flip it.
function setFeatureSwitch(key, enabled) {
    const btn = document.getElementById(key + '-toggle');
    const state = document.getElementById(key + '-indicator');
    if (!btn || !state) return;
    btn.setAttribute('aria-checked', enabled ? 'true' : 'false');
    btn.disabled = !lastIsAdmin;
    state.textContent = enabled ? 'On' : 'Off';
    document.getElementById('feature-readonly')?.classList.toggle('hidden', !!lastIsAdmin);
}

function updateNewsStatus(enabled) {
    setFeatureSwitch('news', enabled);
}

async function toggleNews() {
    try {
        const res = await fetch('/api/rss/toggle', { method: 'POST' });
        const data = await res.json();
        updateNewsStatus(data.rss_enabled);
    } catch (e) {
        console.error("Failed to toggle news", e);
    }
}

function updateGitHubStatus(enabled) {
    setFeatureSwitch('github', enabled);
}

async function toggleGitHub() {
    try {
        const res = await fetch('/api/github/toggle', { method: 'POST' });
        const data = await res.json();
        updateGitHubStatus(data.github_enabled);
    } catch (e) {
        console.error("Failed to toggle GitHub monitor", e);
    }
}

// FINANCE
// safeHref returns an HTML-escaped URL for href attributes, or '#' unless it is http(s):
// stops javascript:/data: URLs coming from RSS feeds or IRC users from running on click.
function safeHref(u) {
    const s = String(u == null ? '' : u).trim();
    return /^https?:\/\//i.test(s) ? financeEscapeHtml(s) : '#';
}

// jsq encodes a value for embedding inside a single-quoted JS string in an inline handler:
// encodeURIComponent leaves ' unescaped, which would break out of the string.
function jsq(v) {
    return encodeURIComponent(String(v == null ? '' : v)).replace(/'/g, '%27');
}

function financeEscapeHtml(str) {
    if (str == null) return '';
    return String(str)
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/"/g, '&quot;')
        .replace(/'/g, '&#39;');
}

const CRYPTO_GLYPHS = { BTC: '₿', ETH: 'Ξ', USDT: '₮', DOGE: 'Ð' };

function forexMeta(key) {
    const meta = {
        eur_usd: { label: 'EUR / USD', flags: ['eu', 'us'] },
        usd_ars: { label: 'USD / ARS', flags: ['us', 'ar'], hint: 'Official' },
        usd_ars_blue: { label: 'USD / ARS', flags: ['us', 'ar'], hint: 'Blue' },
        eur_ars: { label: 'EUR / ARS', flags: ['eu', 'ar'] },
    };
    if (meta[key]) return meta[key];
    return {
        label: key.replace(/_/g, ' / ').toUpperCase(),
        flags: [],
    };
}

function normalizeForexObject(raw) {
    if (raw == null || typeof raw !== 'object' || Array.isArray(raw)) {
        return {};
    }
    const out = {};
    Object.entries(raw).forEach(([k, v]) => {
        const n = typeof v === 'number' ? v : Number(v);
        if (Number.isFinite(n)) {
            out[k] = n;
        }
    });
    return out;
}

const FOREX_PANEL_ORDER = ['eur_usd', 'usd_ars', 'usd_ars_blue', 'eur_ars'];

function sortForexEntries(entries) {
    const rank = new Map(FOREX_PANEL_ORDER.map((k, i) => [k, i]));
    return [...entries].sort(([a], [b]) => {
        const ra = rank.has(a) ? rank.get(a) : FOREX_PANEL_ORDER.length;
        const rb = rank.has(b) ? rank.get(b) : FOREX_PANEL_ORDER.length;
        if (ra !== rb) return ra - rb;
        return a.localeCompare(b);
    });
}

async function fetchFinance() {
    let data;
    try {
        const res = await fetch('/api/finance');
        data = await res.json();
    } catch (e) {
        console.error('Finance fetch error', e);
        return;
    }

    const cryptoDiv = document.getElementById('crypto-prices');
    const cryptoUpdate = document.getElementById('crypto-last-update');
    const forexDiv = document.getElementById('forex-rates');
    const forexUpdate = document.getElementById('forex-last-update');

    try {
        if (cryptoUpdate) {
            if (data.crypto_last_update && data.crypto_last_update !== '0001-01-01T00:00:00Z') {
                cryptoUpdate.textContent = `Updated: ${new Date(data.crypto_last_update).toLocaleTimeString()}`;
            } else {
                cryptoUpdate.textContent = '';
            }
        }

        if (cryptoDiv) {
            const cryptoList = Array.isArray(data.crypto) ? data.crypto : [];
            if (cryptoList.length) {
                cryptoDiv.innerHTML = cryptoList.map((c) => {
                    const up = Number(c.change_24h) >= 0;
                    const sym = financeEscapeHtml(c.symbol);
                    const name = financeEscapeHtml(c.name || '');
                    const price = Number(c.price);
                    const chg = Number(c.change_24h);
                    const priceStr = Number.isFinite(price) ? price.toLocaleString() : '—';
                    const chgStr = Number.isFinite(chg) ? Math.abs(chg).toFixed(1) : '0.0';
                    return `
                <div class="finance-row finance-row-crypto">
                    <div class="finance-row-left">
                        <span class="finance-icon-slot" aria-hidden="true">${CRYPTO_GLYPHS[sym.toUpperCase()] || sym.charAt(0).toUpperCase()}</span>
                        <div class="finance-labels">
                            <span class="finance-symbol mono">${sym.toUpperCase()}</span>
                            <span class="finance-name">${name}</span>
                        </div>
                    </div>
                    <div class="finance-row-right">
                        <span class="finance-price mono">$${priceStr}</span>
                        <span class="finance-change-pill mono ${up ? 'price-up' : 'price-down'}">${up ? '▲' : '▼'} ${chgStr}%</span>
                    </div>
                </div>`;
                }).join('');
            } else {
                cryptoDiv.innerHTML = '';
            }
        }
    } catch (e) {
        console.error('Finance crypto render error', e);
    }

    try {
        if (forexUpdate) {
            if (data.forex_last_update) {
                forexUpdate.textContent = `Updated: ${new Date(data.forex_last_update).toLocaleTimeString()}`;
            } else {
                forexUpdate.textContent = '';
            }
        }

        if (forexDiv) {
            const fx = normalizeForexObject(data.forex);
            const chg24 = normalizeForexObject(data.forex_change_24h);
            const entries = sortForexEntries(Object.entries(fx));
            if (entries.length) {
                forexDiv.innerHTML = entries.map(([k, v]) => {
                    const m = forexMeta(k);
                    const flagsHtml = m.flags.length
                        ? m.flags.map((f) => `<span class="fi fi-${f} fis finance-flag" aria-hidden="true"></span>`).join('')
                        : '';
                    const hint = m.hint ? `<span class="finance-hint">${financeEscapeHtml(m.hint)}</span>` : '';
                    const chg = Number(chg24[k]);
                    const hasChg = Number.isFinite(chg);
                    const up = chg >= 0;
                    const pill = hasChg
                        ? `<span class="finance-change-pill mono ${up ? 'price-up' : 'price-down'}">${up ? '▲' : '▼'} ${Math.abs(chg).toFixed(1)}%</span>`
                        : '';
                    return `
                <div class="finance-row finance-row-forex">
                    <div class="finance-row-left">
                        <div class="finance-flags">${flagsHtml}</div>
                        <div class="finance-labels">
                            <span class="finance-forex-pair mono">${financeEscapeHtml(m.label)}</span>
                            ${hint}
                        </div>
                    </div>
                    <div class="finance-row-right">
                        <span class="finance-price mono">$${v.toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 })}</span>
                        ${pill}
                    </div>
                </div>`;
                }).join('');
            } else {
                forexDiv.innerHTML = '<div class="finance-row finance-row-forex"><span class="finance-price mono">Rates unavailable (retrying...)</span></div>';
            }
        }
    } catch (e) {
        console.error('Finance forex render error', e);
    }

    const financePanel = document.getElementById('panel-finance');
    if (financePanel && financePanel.classList.contains('active')) {
        fetchCryptoChart();
        fetchForexChart();
    }
}

function formatCryptoChartLabel(ms) {
    const d = new Date(ms);
    if (cryptoChartRange === '6h' || cryptoChartRange === '1d') {
        return d.toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
    }
    return d.toLocaleDateString([], { month: 'short', day: 'numeric' });
}

function formatForexChartLabel(ms) {
    const d = new Date(ms);
    if (forexChartRange === '6h' || forexChartRange === '1d') {
        return d.toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
    }
    return d.toLocaleDateString([], { month: 'short', day: 'numeric' });
}

function clearForexChartsGrid() {
    const grid = document.getElementById('forex-charts-grid');
    if (!grid) return;
    grid.querySelectorAll('canvas').forEach((c) => {
        const ch = typeof Chart !== 'undefined' && Chart.getChart ? Chart.getChart(c) : null;
        if (ch) ch.destroy();
    });
    grid.innerHTML = '';
}

async function fetchCryptoChart(range) {
    if (range) {
        cryptoChartRange = range;
    }
    const subEl = document.getElementById('crypto-chart-subtitle');
    const canvas = document.getElementById('cryptoMarketChart');
    if (!canvas) return;

    try {
        const res = await fetch(`/api/finance/crypto-chart?range=${encodeURIComponent(cryptoChartRange)}`);
        if (!res.ok) {
            if (subEl) {
                subEl.textContent = 'Chart unavailable (upstream rate limit or error). Try again in a minute.';
            }
            if (cryptoMarketChart) {
                cryptoMarketChart.data.labels = [];
                cryptoMarketChart.data.datasets = [];
                cryptoMarketChart.update();
            }
            return;
        }
        const data = await res.json();
        if (subEl) {
            subEl.textContent = data.subtitle || '';
        }

        const labels = (data.labels || []).map(formatCryptoChartLabel);
        const datasets = (data.series || []).map((s, i) => ({
            label: s.symbol,
            data: (s.values || []).map((v) => (v == null ? null : v)),
            borderColor: cryptoChartColors[i % cryptoChartColors.length],
            backgroundColor: 'transparent',
            tension: 0.3,
            pointRadius: 0,
            borderWidth: 1.5,
            spanGaps: true,
        }));

        if (!cryptoMarketChart) {
            cryptoMarketChart = new Chart(canvas.getContext('2d'), {
                type: 'line',
                data: { labels, datasets },
                options: {
                    responsive: true,
                    maintainAspectRatio: false,
                    interaction: { mode: 'index', intersect: false },
                    scales: {
                        x: {
                            ticks: { maxRotation: 45, maxTicksLimit: 10 },
                        },
                        y: {
                            ticks: { callback: (v) => `${v}%` },
                        },
                    },
                    plugins: {
                        legend: {
                            display: true,
                            position: 'bottom',
                            labels: { boxWidth: 10, padding: 8, font: { size: 10 } },
                        },
                        tooltip: {
                            callbacks: {
                                label(ctx) {
                                    const v = ctx.parsed.y;
                                    if (v == null) return `${ctx.dataset.label}: —`;
                                    return `${ctx.dataset.label}: ${v.toFixed(2)}%`;
                                },
                            },
                        },
                    },
                },
            });
        } else {
            cryptoMarketChart.data.labels = labels;
            cryptoMarketChart.data.datasets = datasets;
            cryptoMarketChart.update();
        }
    } catch (e) {
        console.error('Crypto chart fetch error', e);
    }
}

async function fetchForexChart(range) {
    if (range) {
        forexChartRange = range;
    }
    const subEl = document.getElementById('forex-chart-subtitle');
    const grid = document.getElementById('forex-charts-grid');
    if (!grid) return;

    try {
        const res = await fetch(`/api/finance/forex-chart?range=${encodeURIComponent(forexChartRange)}`);
        if (!res.ok) {
            if (subEl) {
                subEl.textContent = 'Chart unavailable.';
            }
            clearForexChartsGrid();
            return;
        }
        const data = await res.json();
        if (subEl) {
            subEl.textContent = data.subtitle || '';
        }

        const labelsMs = Array.isArray(data.labels) ? data.labels.map((t) => Number(t)) : [];
        const series = Array.isArray(data.series) ? data.series : [];

        clearForexChartsGrid();

        if (!labelsMs.length || !series.length) {
            return;
        }

        const xMin = Math.min(...labelsMs);
        const xMax = Math.max(...labelsMs);

        series.forEach((s, i) => {
            const vals = s.values || [];
            const points = [];
            for (let j = 0; j < labelsMs.length && j < vals.length; j++) {
                const v = vals[j];
                if (v == null || typeof v !== 'number' || !Number.isFinite(v)) continue;
                points.push({ x: labelsMs[j], y: v });
            }
            if (points.length < 2) return;

            const m = forexMeta(s.symbol);
            const titleText = m.hint ? `${m.label} (${m.hint})` : (m.label || s.symbol);

            const cell = document.createElement('div');
            cell.className = 'forex-mini-chart-cell';
            cell.setAttribute('data-forex-key', s.symbol);

            const h = document.createElement('h4');
            h.className = 'forex-mini-chart-title';
            h.textContent = titleText;

            const wrap = document.createElement('div');
            wrap.className = 'forex-mini-chart-canvas-wrap';

            const canvas = document.createElement('canvas');
            wrap.appendChild(canvas);
            cell.appendChild(h);
            cell.appendChild(wrap);
            grid.appendChild(cell);

            const color = cryptoChartColors[i % cryptoChartColors.length];

            new Chart(canvas.getContext('2d'), {
                type: 'line',
                data: {
                    datasets: [
                        {
                            label: titleText,
                            data: points,
                            borderColor: color,
                            backgroundColor: 'transparent',
                            tension: 0.3,
                            pointRadius: 0,
                            borderWidth: 1.5,
                            spanGaps: true,
                        },
                    ],
                },
                options: {
                    responsive: true,
                    maintainAspectRatio: false,
                    parsing: false,
                    interaction: { mode: 'index', intersect: false },
                    scales: {
                        x: {
                            type: 'linear',
                            min: xMin,
                            max: xMax,
                            ticks: {
                                maxRotation: 45,
                                maxTicksLimit: 5,
                                callback(val) {
                                    return formatForexChartLabel(val);
                                },
                            },
                        },
                        y: {
                            ticks: {
                                callback: (v) =>
                                    typeof v === 'number'
                                        ? v.toLocaleString(undefined, { maximumFractionDigits: 4 })
                                        : v,
                            },
                        },
                    },
                    plugins: {
                        legend: { display: false },
                        tooltip: {
                            callbacks: {
                                title(items) {
                                    const x = items[0]?.parsed?.x;
                                    return x != null ? new Date(x).toLocaleString() : '';
                                },
                                label(ctx) {
                                    const v = ctx.parsed.y;
                                    if (v == null) return `${ctx.dataset.label}: —`;
                                    return `${ctx.dataset.label}: ${v.toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 4 })}`;
                                },
                            },
                        },
                    },
                },
            });
        });
    } catch (e) {
        console.error('Forex chart fetch error', e);
        clearForexChartsGrid();
    }
}

let currentTimeframe = '1h';
let statsEnabledState = false;
/** Snapshot period from server (stats.interval), for empty-chart messaging */
let statsIntervalSec = 60;

const ACTIVITY_CHART_RANGES = {
    '1h':  { title: 'Last hour',     maxTicks: 8,  maxRot: 0,  minRot: 0  },
    '6h':  { title: 'Last 6 hours',  maxTicks: 9,  maxRot: 0,  minRot: 0  },
    '1d':  { title: 'Last 24 hours', maxTicks: 10, maxRot: 35, minRot: 0  },
    '5d':  { title: 'Last 5 days',   maxTicks: 10, maxRot: 40, minRot: 0  },
    '1m':  { title: 'Last month',    maxTicks: 8,  maxRot: 45, minRot: 0  },
    '6m':  { title: 'Last 6 months', maxTicks: 8,  maxRot: 45, minRot: 0  },
    '1y':  { title: 'Last year',     maxTicks: 12, maxRot: 45, minRot: 0  },
};

function syncTimeframeSelectorUI(tf) {
    document.querySelectorAll('#timeframe-selector button').forEach((b) => {
        const on = b.dataset.time === tf;
        b.classList.toggle('active', on);
        b.setAttribute('aria-pressed', on ? 'true' : 'false');
    });
    const sub = document.getElementById('activity-chart-subtitle');
    if (sub) {
        const r = ACTIVITY_CHART_RANGES[tf] || ACTIVITY_CHART_RANGES['1h'];
        sub.textContent = r.title;
    }
}

function formatActivityChartLabel(d, tf) {
    const t = d instanceof Date ? d : new Date(d);
    if (Number.isNaN(t.getTime())) return '';
    switch (tf) {
        case '1h':
            return t.toLocaleString([], { hour: '2-digit', minute: '2-digit' });
        case '6h':
            return t.toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
        case '1d':
            return t.toLocaleString([], { weekday: 'short', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
        case '5d':
            return t.toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit' });
        case '1m':
            return t.toLocaleString([], { month: 'short', day: 'numeric' });
        case '6m':
            return t.toLocaleString([], { month: 'short', day: 'numeric' });
        case '1y':
            return t.toLocaleString([], { month: 'short', year: 'numeric' });
        default:
            return t.toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
    }
}

function activityChartLiveMaxPoints() {
    return 60;
}

function applyActivityChartScales(tf) {
    if (!activityChart) return;
    const st = getComputedStyle(document.documentElement);
    const tick = (st.getPropertyValue('--chart-tick').trim() || '#94a3b8');

    const r = ACTIVITY_CHART_RANGES[tf] || ACTIVITY_CHART_RANGES['1h'];

    activityChart.options.scales.x.ticks = {
        ...activityChart.options.scales.x.ticks,
        color: tick,
        autoSkip: true,
        maxTicksLimit: r.maxTicks,
        maxRotation: r.maxRot,
        minRotation: r.minRot,
    };
    activityChart.options.scales.y.beginAtZero = true;
    activityChart.options.scales.y.ticks = {
        ...(activityChart.options.scales.y.ticks || {}),
        color: tick,
    };
}

function syncActivityChartColors() {
    if (!activityChart) return;
    const st = getComputedStyle(document.documentElement);
    const primary = (st.getPropertyValue('--chart-line-a').trim() || '#38bdf8');
    const accent = (st.getPropertyValue('--chart-line-b').trim() || '#c084fc');
    const grid = st.getPropertyValue('--chart-grid').trim() || 'rgba(255,255,255,0.05)';
    const tick = st.getPropertyValue('--chart-tick').trim() || '#94a3b8';
    const fillA = st.getPropertyValue('--chart-fill-a').trim() || 'rgba(56, 189, 248, 0.1)';
    const fillB = st.getPropertyValue('--chart-fill-b').trim() || 'rgba(192, 132, 252, 0.1)';
    activityChart.data.datasets[0].borderColor = primary;
    activityChart.data.datasets[0].backgroundColor = fillA;
    activityChart.data.datasets[1].borderColor = accent;
    activityChart.data.datasets[1].backgroundColor = fillB;
    activityChart.options.scales.y.grid = { color: grid };
    activityChart.options.scales.y.ticks.color = tick;
    applyActivityChartScales(currentTimeframe);
    activityChart.update('none');
}

function refreshStatsStreamState() {
    if (!statsEnabledState || !lastIsAdmin || currentTimeframe !== '1h') {
        stopStatsStream();
        return;
    }
    startStatsStream();
}

function updateStatsStatus(enabled, isAdmin) {
    statsEnabledState = enabled;
    setFeatureSwitch('stats', enabled);
    if (enabled) {
        refreshStatsStreamState();
    } else {
        stopStatsStream();
    }
    const emptyEl = document.getElementById('activity-chart-empty');
    if (activityChart && emptyEl && !emptyEl.classList.contains('hidden') && currentTimeframe) {
        setActivityChartEmptyHint(currentTimeframe, activityChart.data.labels.length);
    }
}

async function toggleStats() {
    const res = await fetch('/api/stats/toggle', { method: 'POST' });
    if (!res.ok) return;
    const data = await res.json();
    updateStatsStatus(data.stats_enabled, true);
}

function initChart() {
    const ctx = document.getElementById('activityChart').getContext('2d');
    activityChart = new Chart(ctx, {
        type: 'line',
        data: {
            labels: [],
            datasets: [
                { label: 'Msgs', data: [], borderColor: '#38bdf8', backgroundColor: 'rgba(56, 189, 248, 0.1)', fill: true, tension: 0.4 },
                { label: 'AI', data: [], borderColor: '#c084fc', backgroundColor: 'rgba(192, 132, 252, 0.1)', fill: true, tension: 0.4 }
            ]
        },
        options: {
            responsive: true, maintainAspectRatio: false,
            scales: {
                y: { beginAtZero: true, grid: { color: 'rgba(255,255,255,0.05)' }, ticks: { color: '#94a3b8' } },
                x: { grid: { display: false }, ticks: { color: '#94a3b8' } }
            },
            plugins: { legend: { display: false } }
        }
    });
    syncActivityChartColors();
}

function setActivityChartError(msg) {
    const el = document.getElementById('activity-chart-error');
    const empty = document.getElementById('activity-chart-empty');
    if (!el) return;
    if (empty) empty.classList.add('hidden');
    if (msg) {
        el.textContent = msg;
        el.classList.remove('hidden');
    } else {
        el.textContent = '';
        el.classList.add('hidden');
    }
}

function formatStatsIntervalPhrase(sec) {
    const s = Math.max(1, Math.floor(sec || 60));
    if (s < 60) return `${s} second${s === 1 ? '' : 's'}`;
    if (s % 3600 === 0) {
        const h = s / 3600;
        return `${h} hour${h === 1 ? '' : 's'}`;
    }
    if (s % 60 === 0) {
        const m = s / 60;
        return `${m} minute${m === 1 ? '' : 's'}`;
    }
    return `${s} seconds`;
}

function setActivityChartEmptyHint(tf, pointCount) {
    const empty = document.getElementById('activity-chart-empty');
    if (!empty) return;
    if (pointCount > 0) {
        empty.classList.add('hidden');
        return;
    }
    const rangeLabel = (tf || '1h').toUpperCase();
    const iv = formatStatsIntervalPhrase(statsIntervalSec);

    if (!statsEnabledState) {
        empty.textContent = `No data in this view (${rangeLabel}). Turn Statistics on under Feature Control to record activity. The chart will stay empty until then.`;
        empty.classList.remove('hidden');
        return;
    }

    empty.textContent = `Collecting… new snapshot about every ${iv} (see config stats.interval). This range (${rangeLabel}) has no rows yet — wait for the next snapshot or pick a longer window. The chart below is empty until data exists.`;
    empty.classList.remove('hidden');
}

async function fetchHistory(tf) {
    if (!document.getElementById('activityChart')) return;
    currentTimeframe = tf;
    syncTimeframeSelectorUI(tf);
    if (!activityChart) initChart();
    if (!activityChart) return;

    setActivityChartError('');
    try {
        const res = await fetch(`/api/stats/history?timeframe=${encodeURIComponent(tf)}`, { credentials: 'same-origin' });
        if (!res.ok) {
            activityChart.data.labels = [];
            activityChart.data.datasets[0].data = [];
            activityChart.data.datasets[1].data = [];
            activityChart._seenTs = new Set();
            const empty = document.getElementById('activity-chart-empty');
            if (empty) empty.classList.add('hidden');
            activityChart.update();
            setActivityChartError(`Could not load activity history (HTTP ${res.status}).`);
            console.error('Stats history HTTP', res.status);
            refreshStatsStreamState();
            return;
        }
        const raw = await res.json();
        const data = Array.isArray(raw) ? raw : [];

        activityChart.data.labels = data.map(e => formatActivityChartLabel(new Date(e.timestamp), tf));
        activityChart.data.datasets[0].data = data.map(e => e.messages);
        activityChart.data.datasets[1].data = data.map(e => e.ai_requests);
        activityChart._seenTs = new Set(data.map(e => new Date(e.timestamp).getTime()));
        setActivityChartEmptyHint(tf, data.length);
        syncActivityChartColors();
        activityChart.update();
        refreshStatsStreamState();
    } catch (err) {
        activityChart.data.labels = [];
        activityChart.data.datasets[0].data = [];
        activityChart.data.datasets[1].data = [];
        activityChart._seenTs = new Set();
        const empty = document.getElementById('activity-chart-empty');
        if (empty) empty.classList.add('hidden');
        activityChart.update();
        setActivityChartError('Could not load activity history. Check the network and try again.');
        console.error('Stats history fetch error', err);
        refreshStatsStreamState();
    }
}

function startStatsStream() {
    if (currentTimeframe !== '1h' || !statsEnabledState || !lastIsAdmin) return;
    if (currentStatsSource) return;
    currentStatsSource = new EventSource('/api/stats/stream');
    currentStatsSource.onmessage = (e) => {
        if (!activityChart || currentTimeframe !== '1h') return;
        let entry;
        try {
            entry = JSON.parse(e.data);
        } catch {
            return;
        }
        const ts = new Date(entry.timestamp).getTime();
        if (Number.isNaN(ts)) return;
        if (activityChart._seenTs && activityChart._seenTs.has(ts)) return;
        if (!activityChart._seenTs) activityChart._seenTs = new Set();
        activityChart._seenTs.add(ts);

        activityChart.data.labels.push(formatActivityChartLabel(new Date(entry.timestamp), '1h'));
        activityChart.data.datasets[0].data.push(entry.messages);
        activityChart.data.datasets[1].data.push(entry.ai_requests);

        const limit = activityChartLiveMaxPoints();
        if (activityChart.data.labels.length > limit) {
            activityChart.data.labels.shift();
            activityChart.data.datasets.forEach(d => d.data.shift());
        }
        setActivityChartEmptyHint('1h', activityChart.data.labels.length);
        activityChart.update('none');
    };
}

function stopStatsStream() { if (currentStatsSource) { currentStatsSource.close(); currentStatsSource = null; } }

// BOOKMARKS
let bookmarkPage = 1;
let searchTimeout = null;

async function fetchBookmarks(page) {
    if (page < 1) page = 1;
    bookmarkPage = page;
    
    const searchInput = document.getElementById('bookmark-search');
    const q = searchInput ? searchInput.value : '';
    
    try {
        const res = await fetch(`/api/bookmarks?page=${page}&q=${encodeURIComponent(q)}`);
        const data = await res.json();
        
        document.getElementById('bookmarks-count').textContent = `${data.total_count} items`;
        const list = document.getElementById('bookmarks-list');
        
        if (!data.bookmarks || data.bookmarks.length === 0) {
            const span = lastIsAdmin ? 4 : 3;
            list.innerHTML = `<tr><td colspan="${span}" class="empty">No bookmarks found matching your search.</td></tr>`;
            return;
        }

        list.innerHTML = data.bookmarks.map(b => `
            <tr>
                <td class="strong">${financeEscapeHtml(b.nickname)}</td>
                <td>
                    <div class="cell-row">
                        <a href="${safeHref(b.url)}" target="_blank" rel="noopener noreferrer" class="plain-link">
                            ${financeEscapeHtml(b.url.length > 50 ? b.url.substring(0, 47) + '...' : b.url)}
                        </a>
                        <button type="button" onclick="copyBookmarkUrl(decodeURIComponent('${jsq(b.url)}'))" title="Copy URL" class="row-action" aria-label="Copy URL">
                            ${rowIcons.copy}
                        </button>
                    </div>
                </td>
                <td class="ta-r muted nowrap">${new Date(b.timestamp).toLocaleDateString()}</td>
                ${lastIsAdmin ? `
                <td class="ta-r">
                    <div class="row-action-group">
                        <button type="button" onclick="deleteBookmark(${b.id})" class="row-action row-action--danger" title="Delete" aria-label="Delete bookmark">${rowIcons.trash}</button>
                    </div>
                </td>` : '<td class="hidden"></td>'}
            </tr>
        `).join('');
        
        // Update pagination buttons state
        document.getElementById('prev-page').disabled = page <= 1;
        document.getElementById('next-page').disabled = page >= data.total_pages;
        
    } catch (e) {
        console.error("Failed to fetch bookmarks", e);
    }
}

async function deleteBookmark(id) {
    if (!confirm('Delete this bookmark?')) return;
    const res = await fetch(`/api/bookmarks?id=${encodeURIComponent(id)}`, { method: 'DELETE' });
    if (res.ok) fetchBookmarks(bookmarkPage);
}

async function copyBookmarkUrl(url) {
    try {
        await navigator.clipboard.writeText(url);
    } catch (e) {
        console.error('Copy failed', e);
    }
}

function debounceSearch() {
    clearTimeout(searchTimeout);
    searchTimeout = setTimeout(() => fetchBookmarks(1), 300);
}

function changeBookmarkPage(d) {
    const target = bookmarkPage + d;
    if (target < 1) return;
    fetchBookmarks(target);
}

function formatApprovedAtSqlNull(approvedAt) {
    if (!approvedAt || !approvedAt.Valid || !approvedAt.Time) return 'N/A';
    return new Date(approvedAt.Time).toLocaleString();
}

function formatSubmittedAt(createdAt) {
    if (!createdAt) return 'N/A';
    return new Date(createdAt).toLocaleString();
}

/** @returns {{ html: string, rowMuted: boolean }} */
function publicExpiryCell(p) {
    const days = Number(p.expires_in_days ?? p.ExpiresInDays ?? 0);
    const iso = p.expires_at || p.ExpiresAt;
    const expired = !!(p.is_expired ?? p.IsExpired);
    if (!days) {
        return { html: '<span class="muted">Never</span>', rowMuted: false };
    }
    if (!iso) {
        return { html: '—', rowMuted: expired };
    }
    const dt = new Date(iso);
    const label = Number.isNaN(dt.getTime()) ? String(iso) : dt.toLocaleString();
    const safe = financeEscapeHtml(label);
    if (expired) {
        return {
            html: `<span class="text-error strong">Expired</span><div class="cell-sub">${safe}</div>`,
            rowMuted: true,
        };
    }
    return { html: `<span>${safe}</span>`, rowMuted: false };
}

function hideUploadDetail() {
    document.getElementById('upload-detail-modal')?.classList.add('hidden');
    document.getElementById('modal-overlay')?.classList.add('hidden');
}

async function openUploadDetail(ticketId) {
    ['login-modal', 'adduser-modal', 'force-password-modal', 'progtodo-add-modal'].forEach((id) => {
        document.getElementById(id)?.classList.add('hidden');
    });
    document.getElementById('modal-overlay')?.classList.remove('hidden');
    document.getElementById('upload-detail-modal')?.classList.remove('hidden');
    const body = document.getElementById('upload-detail-body');
    const actions = document.getElementById('upload-detail-actions');
    body.innerHTML = '<p class="muted">Loading…</p>';
    actions.innerHTML = '';
    try {
        const res = await fetch(`/api/uploads/detail?ticketID=${encodeURIComponent(ticketId)}&t=${Date.now()}`);
        if (res.status === 401) {
            body.innerHTML = '<p class="muted">Log in to view full detail.</p>';
            return;
        }
        if (!res.ok) {
            body.innerHTML = '<p class="text-error">Could not load detail.</p>';
            return;
        }
        const d = await res.json();
        const host = d.client_host ? financeEscapeHtml(String(d.client_host)) : '—';
        const md5 = d.md5_hex ? financeEscapeHtml(String(d.md5_hex)) : '—';
        const sha = d.sha256_hex ? financeEscapeHtml(String(d.sha256_hex)) : '—';
        const when = d.approved_at ? new Date(d.approved_at).toLocaleString() : 'N/A';
        const expDays = Number(d.expires_in_days) || 0;
        let expiryBlock = '';
        if (!expDays) {
            expiryBlock = `<dt>Expires (public)</dt><dd><span class="muted">Never</span></dd>`;
        } else if (d.expires_at) {
            const expWhen = new Date(d.expires_at).toLocaleString();
            const safeExp = financeEscapeHtml(expWhen);
            if (d.is_expired) {
                const staffHint = lastStaffAdmin ? ' <span class="muted small">Staff can still open.</span>' : '';
                expiryBlock = `<dt>Expires (public)</dt><dd><span class="text-error strong">Expired</span> <span class="mono">${safeExp}</span>${staffHint}</dd>`;
            } else {
                expiryBlock = `<dt>Expires (public)</dt><dd><span class="mono">${safeExp}</span></dd>`;
            }
        }
        const sz = formatFileSize(d.size_bytes);
        const fn = financeEscapeHtml(String(d.display_filename || '—'));
        const ref = financeEscapeHtml(String(d.public_ref || '—'));
        const pasteKind = !d.is_file ? financeEscapeHtml(pasteKindLabel(d)) : '';
        const statusLine = d.status && d.status !== 'approved'
            ? `<dt>Status</dt><dd>${financeEscapeHtml(String(d.status))}</dd>`
            : '';
        body.innerHTML = `<dl class="detail-list">
            ${statusLine}
            <dt>Ticket</dt><dd><span class="mono">${financeEscapeHtml(String(d.ticket_id))}</span></dd>
            <dt>Ref</dt><dd><span class="mono">${ref}</span></dd>
            <dt>Title</dt><dd>${financeEscapeHtml(String(d.title || '—'))}</dd>
            ${!d.is_file ? `<dt>Kind</dt><dd>${pasteKind}</dd>` : ''}
            <dt>File</dt><dd><span class="mono">${fn}</span></dd>
            <dt>Size</dt><dd>${sz}</dd>
            <dt>Nickname</dt><dd>${financeEscapeHtml(String(d.username || '—'))}</dd>
            <dt>Host / IP</dt><dd><span class="mono">${host}</span></dd>
            <dt>Published</dt><dd>${when}</dd>
            ${expiryBlock}
            ${d.is_file ? `<dt>Downloads</dt><dd>${Number(d.download_count) || 0}</dd>` : ''}
            <dt>MD5</dt><dd class="mono hash">${md5}</dd>
            <dt>SHA-256</dt><dd class="mono hash">${sha}</dd></dl>
            ${d.is_file && d.status === 'approved' ? `
            ${lastStaffAdmin ? `<label class="check">
                    <input type="checkbox" id="upload-detail-public" ${d.is_public ? 'checked' : ''} onchange="setUploadIsPublic('${ticketId}', this.checked)">
                    <span>Public: anyone can download via <span class="mono">/f/…</span> and see this file on the dashboard without logging in. Off = staff-only.</span>
                </label>` : `<p class="muted small">${d.is_public ? 'Public file, downloadable via <span class="mono">/f/…</span> without an account.' : 'Staff-only file.'}</p>`}` : ''}`;
        let btns = '';
        if (d.is_file && d.download_path) {
            btns += `<a href="${financeEscapeHtml(d.download_path)}" target="_blank" rel="noopener" class="row-action row-action--primary" title="Download" aria-label="Download">${rowIcons.download}</a>`;
            if (lastStaffAdmin && d.can_compress) {
                btns += `<button type="button" class="row-action" title="Compress to .tgz" aria-label="Compress to .tgz" onclick="compressUploadFile('${ticketId}')">${rowIcons.archive}</button>`;
            }
        } else if (d.is_file && d.is_expired && !lastStaffAdmin) {
            btns += `<span class="row-action is-off" title="This file has expired for public access">${rowIcons.download}</span>`;
        } else if (d.view_path) {
            btns += `<a href="${financeEscapeHtml(d.view_path)}" target="_blank" rel="noopener" class="row-action row-action--primary" title="View" aria-label="View">${rowIcons.view}</a>`;
        } else if (!d.is_file && d.is_expired && !lastStaffAdmin) {
            btns += `<span class="row-action is-off" title="This paste has expired for public access">${rowIcons.view}</span>`;
        }
        if (lastStaffAdmin) {
            btns += `<button type="button" class="row-action row-action--danger" title="Delete" aria-label="Delete" onclick="deletePasteFromDetail('${ticketId}')">${rowIcons.trash}</button>`;
        }
        actions.innerHTML = btns;
    } catch (e) {
        console.error(e);
        body.innerHTML = '<p class="text-error">Error loading detail.</p>';
    }
}

async function compressUploadFile(ticketId) {
    try {
        const res = await fetch(`/api/uploads/files/compress?ticketID=${encodeURIComponent(ticketId)}&t=${Date.now()}`, { method: 'POST' });
        if (res.ok) {
            await fetchApprovedFiles(filePage);
            await openUploadDetail(ticketId);
        } else {
            const t = await res.text();
            alert(t || 'Compress failed');
        }
    } catch (e) {
        console.error(e);
        alert('Compress failed');
    }
}

async function setUploadIsPublic(ticketId, isPublic) {
    try {
        const res = await fetch('/api/uploads/public', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ ticket_id: ticketId, is_public: isPublic }),
        });
        if (!res.ok) {
            alert((await res.text()) || 'Update failed');
            await openUploadDetail(ticketId);
            return;
        }
        await fetchApprovedFiles(filePage);
    } catch (e) {
        console.error(e);
        alert('Update failed');
        await openUploadDetail(ticketId);
    }
}

async function deletePasteFromDetail(ticketId) {
    if (!confirm('Delete this item?')) return;
    try {
        const res = await fetch(`/api/pastes/delete?ticketID=${encodeURIComponent(ticketId)}&t=${Date.now()}`, { method: 'DELETE' });
        if (res.ok) {
            hideUploadDetail();
            await fetchApprovedPastes(pastePage);
            await fetchApprovedFiles(filePage);
        } else {
            alert('Delete failed');
        }
    } catch (e) {
        console.error(e);
    }
}

// PASTES
function pasteKindLabel(p) {
    const k = p.paste_kind != null && String(p.paste_kind).trim() !== '' ? p.paste_kind
        : (p.PasteKind != null && String(p.PasteKind).trim() !== '' ? p.PasteKind : '');
    return k || 'plain text';
}

let pastePage = 1;
async function fetchApprovedPastes(page) {
    pastePage = page;
    const res = await fetch(`/api/pastes?page=${page}&t=${Date.now()}`);
    if (!res.ok) return;
    const data = await res.json();
    document.getElementById('pastes-count').textContent = `${data.total_count} items`;
    document.getElementById('pastes-list').innerHTML = data.pastes.map(p => {
        const tid = p.ticket_id || p.TicketID;
        const title = p.title || p.Title;
        const user = p.username || p.Username;
        const kind = financeEscapeHtml(pasteKindLabel(p));
        const host = (p.client_host || p.ClientHost) ? financeEscapeHtml(String(p.client_host || p.ClientHost)) : '—';
        const sz = formatFileSize(p.size_bytes ?? p.SizeBytes);
        const pub = formatApprovedAtSqlNull(p.approved_at || p.ApprovedAt);
        const exp = publicExpiryCell(p);
        return `
            <tr class="${exp.rowMuted ? 'row-expired' : ''}">
                <td>
                    <button type="button" onclick="openUploadDetail('${tid}')" class="link-btn mono">${tid}</button>
                </td>
                <td>${kind}</td>
                <td>${financeEscapeHtml(String(title))}</td>
                <td>${sz}</td>
                <td class="strong">${financeEscapeHtml(String(user))}</td>
                <td class="mono">${host}</td>
                <td>${pub}</td>
                <td>${exp.html}</td>
                <td class="ta-r">
                    <div class="row-action-group">
                        <a href="/p/${tid}" target="_blank" rel="noopener" class="row-action row-action--primary" title="View paste" aria-label="View paste">${rowIcons.view}</a>
                        ${lastStaffAdmin ? `<button type="button" class="row-action row-action--danger" title="Delete" aria-label="Delete" onclick="deletePaste('${tid}')">${rowIcons.trash}</button>` : ''}
                    </div>
                </td>
            </tr>
        `;
    }).join('') || '<tr><td colspan="9" class="empty">No approved pastes yet</td></tr>';

    const totalPages = Math.max(0, Number(data.total_pages) || 0);
    const prevBtn = document.getElementById('pastes-prev-page');
    const nextBtn = document.getElementById('pastes-next-page');
    if (prevBtn) prevBtn.disabled = page <= 1;
    if (nextBtn) nextBtn.disabled = totalPages === 0 || page >= totalPages;
}

function changePastePage(d) {
    if (pastePage + d < 1) return;
    fetchApprovedPastes(pastePage + d);
}

async function fetchPendingPastes() {
    const res = await fetch(`/api/pastes/pending?t=${Date.now()}`);
    if (!res.ok) return;
    const data = await res.json();
    document.getElementById('pending-pastes-list').innerHTML = data.map(p => {
        const tid = p.ticket_id || p.TicketID;
        const title = p.title || p.Title;
        const user = p.username || p.Username;
        const kind = financeEscapeHtml(pasteKindLabel(p));
        const host = (p.client_host || p.ClientHost) ? financeEscapeHtml(String(p.client_host || p.ClientHost)) : '—';
        const sz = formatFileSize(p.size_bytes ?? p.SizeBytes);
        const sub = formatSubmittedAt(p.created_at || p.CreatedAt);
        return `
            <tr>
                <td>
                    <button type="button" onclick="openUploadDetail('${tid}')" class="link-btn mono">${tid}</button>
                </td>
                <td>${kind}</td>
                <td>
                    <div>${financeEscapeHtml(String(title))}</div>
                    <div class="cell-sub">Submitted: ${sub}</div>
                </td>
                <td>${sz}</td>
                <td>${financeEscapeHtml(String(user))}</td>
                <td class="mono">${host}</td>
                <td>${sub}</td>
                <td class="ta-r">
                    <div class="row-action-group">
                        <button type="button" class="row-action row-action--success" title="Approve" aria-label="Approve" onclick="approvePaste('${tid}')">${rowIcons.check}</button>
                        <button type="button" class="row-action row-action--danger" title="Reject" aria-label="Reject" onclick="rejectPaste('${tid}')">${rowIcons.x}</button>
                    </div>
                </td>
            </tr>
        `;
    }).join('') || '<tr><td colspan="8" class="empty">No pending approvals</td></tr>';
}

// FILE UPLOADS (!upload)
let filePage = 1;

function formatFileSize(bytes) {
    const n = Number(bytes);
    if (!Number.isFinite(n) || n < 0) return '—';
    if (n < 1024) return `${n} B`;
    if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
    return `${(n / (1024 * 1024)).toFixed(1)} MB`;
}

async function fetchUploadSettings() {
    if (!lastStaffAdmin) return;
    try {
        const res = await fetch('/api/uploads/settings');
        if (!res.ok) return;
        const data = await res.json();
        const el = document.getElementById('uploads-max-mb');
        if (el && data.max_file_mb != null) el.value = data.max_file_mb;
    } catch (e) {
        console.error('upload settings', e);
    }
}

async function saveUploadSettings() {
    const el = document.getElementById('uploads-max-mb');
    const status = document.getElementById('upload-settings-status');
    if (!el) return;
    const mb = parseInt(el.value, 10);
    if (!Number.isFinite(mb) || mb < 1 || mb > 2048) {
        status.textContent = 'Invalid (1–2048)';
        status.style.color = 'var(--error)';
        return;
    }
    status.textContent = 'Saving...';
    status.style.color = 'var(--text-muted)';
    try {
        const res = await fetch('/api/uploads/settings', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ max_file_mb: mb }),
        });
        if (res.ok) {
            status.textContent = 'Saved';
            status.style.color = 'var(--success)';
            setTimeout(() => { status.textContent = ''; }, 2500);
        } else {
            status.textContent = 'Save failed';
            status.style.color = 'var(--error)';
        }
    } catch (e) {
        status.textContent = 'Error';
        status.style.color = 'var(--error)';
    }
}

async function fetchApprovedFiles(page) {
    if (page < 1) page = 1;
    filePage = page;
    const res = await fetch(`/api/uploads/files?page=${page}&t=${Date.now()}`);
    if (!res.ok) return;
    const data = await res.json();
    document.getElementById('files-count').textContent = `${data.total_count} items`;
    document.getElementById('files-list').innerHTML = (data.files || []).map((p) => {
        const tid = p.ticket_id || p.TicketID;
        const title = p.title || p.Title;
        const user = p.username || p.Username;
        const fname = p.original_filename || p.OriginalFilename || '—';
        const sz = formatFileSize(p.size_bytes ?? p.SizeBytes);
        const dl = p.download_count ?? p.DownloadCount ?? 0;
        const host = (p.client_host || p.ClientHost) ? financeEscapeHtml(String(p.client_host || p.ClientHost)) : '—';
        const pub = formatApprovedAtSqlNull(p.approved_at || p.ApprovedAt);
        const pubTick = (p.is_public === true || p.IsPublic === true) ? '✓' : '—';
        const exp = publicExpiryCell(p);
        const expired = !!(p.is_expired ?? p.IsExpired);
        const canDlPublic = lastStaffAdmin || !expired;
        const dlCtrl = canDlPublic
            ? `<a href="/f/${tid}" target="_blank" rel="noopener" class="row-action row-action--primary" title="Download" aria-label="Download">${rowIcons.download}</a>`
            : `<span class="row-action is-off" title="Expired — not available publicly">${rowIcons.download}</span>`;
        return `
            <tr class="${exp.rowMuted ? 'row-expired' : ''}">
                <td>
                    <button type="button" onclick="openUploadDetail('${tid}')" class="link-btn mono">${tid}</button>
                </td>
                <td>
                    <div>${financeEscapeHtml(String(title))}</div>
                    <div class="cell-sub">${dl} download(s) · ${financeEscapeHtml(String(fname))}</div>
                </td>
                <td>${sz}</td>
                <td class="strong">${financeEscapeHtml(String(user))}</td>
                <td class="mono">${host}</td>
                <td>${pub}</td>
                <td>${exp.html}</td>
                <td class="ta-c text-success" title="Public = visible without login">${pubTick}</td>
                <td class="ta-r">
                    <div class="row-action-group">
                        ${dlCtrl}
                        ${lastStaffAdmin ? `<button type="button" class="row-action row-action--danger" title="Delete" aria-label="Delete" onclick="deletePaste('${tid}')">${rowIcons.trash}</button>` : ''}
                    </div>
                </td>
            </tr>
        `;
    }).join('') || '<tr><td colspan="9" class="empty">No approved files yet</td></tr>';
    document.getElementById('files-prev-page').disabled = page <= 1;
    document.getElementById('files-next-page').disabled = page >= data.total_pages;
}

function changeFilePage(d) {
    if (filePage + d < 1) return;
    fetchApprovedFiles(filePage + d);
}

async function fetchPendingFiles() {
    const res = await fetch(`/api/uploads/files/pending?t=${Date.now()}`);
    if (!res.ok) return;
    const data = await res.json();
    document.getElementById('pending-files-list').innerHTML = data.map((p) => {
        const tid = p.ticket_id || p.TicketID;
        const title = p.title || p.Title;
        const user = p.username || p.Username;
        const fname = p.original_filename || p.OriginalFilename || '—';
        const sz = formatFileSize(p.size_bytes ?? p.SizeBytes);
        const host = (p.client_host || p.ClientHost) ? financeEscapeHtml(String(p.client_host || p.ClientHost)) : '—';
        const sub = formatSubmittedAt(p.created_at || p.CreatedAt);
        return `
            <tr>
                <td>
                    <button type="button" onclick="openUploadDetail('${tid}')" class="link-btn mono">${tid}</button>
                </td>
                <td>
                    <div>${financeEscapeHtml(String(title))}</div>
                    <div class="cell-sub">${financeEscapeHtml(String(fname))}</div>
                </td>
                <td>${sz}</td>
                <td>${financeEscapeHtml(String(user))}</td>
                <td class="mono">${host}</td>
                <td>${sub}</td>
                <td class="ta-r">
                    <div class="row-action-group">
                        <button type="button" class="row-action row-action--success" title="Approve" aria-label="Approve" onclick="approvePaste('${tid}')">${rowIcons.check}</button>
                        <button type="button" class="row-action row-action--danger" title="Reject" aria-label="Reject" onclick="rejectPaste('${tid}')">${rowIcons.x}</button>
                    </div>
                </td>
            </tr>
        `;
    }).join('') || '<tr><td colspan="7" class="empty">No pending file uploads</td></tr>';
}

// NEWS
let newsPage = 1;
let newsSearchTimeout = null;

async function fetchNews(page) {
    if (page < 1) page = 1;
    newsPage = page;
    const q = document.getElementById('news-search').value;
    try {
        const res = await fetch(`/api/rss/news?page=${page}&q=${encodeURIComponent(q)}`);
        const data = await res.json();
        
        const fetchInfo = document.getElementById('news-fetch-info');
        if (data.last_fetch && data.last_fetch !== '0001-01-01T00:00:00Z') {
            fetchInfo.textContent = `Last fetched: ${new Date(data.last_fetch).toLocaleString()}`;
        }

        const list = document.getElementById('news-list');
        if (!data.news || data.news.length === 0) {
            list.innerHTML = '<tr class="news-row news-row--empty"><td colspan="3" class="news-empty empty">No news found.</td></tr>';
            return;
        }

        list.innerHTML = data.news.map(n => `
            <tr class="news-row">
                <td class="news-td news-td--title">
                    <div class="news-item-head">
                        <div class="news-item-head__main">
                            ${newsSourceBadgeFor(n.Source, n.SourceIcon)}
                            <div class="news-item-head__title">${financeEscapeHtml(n.Title)}</div>
                        </div>
                        <div class="row-action-group">
                            <a href="${safeHref(n.Link)}" target="_blank" rel="noopener" class="row-action row-action--primary" title="Open article" aria-label="Open article">${rowIcons.globe}</a>
                            ${n.ShortLink ? `<a href="${safeHref(n.ShortLink)}" target="_blank" rel="noopener" class="row-action row-action--accent" title="Short link" aria-label="Short link">${rowIcons.linkChain}</a>` : ''}
                        </div>
                    </div>
                </td>
                <td class="news-td news-td--date ta-r muted nowrap" data-label="Date">
                    ${new Date(n.PubDate).toLocaleDateString()} ${new Date(n.PubDate).toLocaleTimeString([], {hour: '2-digit', minute:'2-digit'})}
                </td>
                ${lastIsAdmin ? `
                <td class="news-td news-td--actions ta-r" data-label="Actions">
                    <div class="row-action-group">
                        <button type="button" class="row-action row-action--danger" title="Delete" aria-label="Delete news item" onclick="deleteNews(decodeURIComponent('${jsq(n.GUID)}'))">${rowIcons.trash}</button>
                    </div>
                </td>` : '<td class="news-td news-td--actions hidden"></td>'}
            </tr>
        `).join('');

        document.getElementById('news-prev-page').disabled = page <= 1;
        document.getElementById('news-next-page').disabled = page >= data.total_pages;

    } catch (e) { console.error("News fetch failed", e); }
}

async function forceFetchNews() {
    const btn = document.getElementById('admin-fetch-btn');
    btn.disabled = true;
    btn.textContent = 'Fetching...';
    try {
        await fetch('/api/rss/fetch', { method: 'POST' });
        setTimeout(() => {
            btn.disabled = false;
            btn.textContent = 'Fetch Now';
            fetchNews(1);
            const rssCard = document.getElementById('rss-admin-settings');
            if (rssCard && !rssCard.classList.contains('hidden')) fetchRSSSettings();
        }, 2000);
    } catch (e) {
        btn.disabled = false;
        btn.textContent = 'Fetch Now';
    }
}

async function deleteNews(guid) {
    if (!confirm('Delete this news entry?')) return;
    const res = await fetch(`/api/rss/news?guid=${encodeURIComponent(guid)}`, { method: 'DELETE' });
    if (res.ok) fetchNews(newsPage);
}

function debounceNewsSearch() {
    clearTimeout(newsSearchTimeout);
    newsSearchTimeout = setTimeout(() => fetchNews(1), 300);
}

function changeNewsPage(d) {
    if (newsPage + d < 1) return;
    fetchNews(newsPage + d);
}

// AUTH & ADMIN
function showLogin() {
    ['adduser-modal', 'force-password-modal', 'progtodo-add-modal', 'upload-detail-modal'].forEach((id) => {
        document.getElementById(id)?.classList.add('hidden');
    });
    resetLoginForm();
    document.getElementById('modal-overlay').classList.remove('hidden');
    document.getElementById('login-modal').classList.remove('hidden');
    document.getElementById('login-username').focus();
}
function hideLogin() {
    resetLoginForm();
    document.getElementById('modal-overlay').classList.add('hidden');
    document.getElementById('login-modal').classList.add('hidden');
}

function resetLoginForm() {
    document.getElementById('login-modal').reset();
    setLoginError('');
    setLoginBusy(false);
    setLoginPasswordVisible(false);
    document.getElementById('login-caps').classList.add('hidden');
}
function setLoginError(msg) {
    const el = document.getElementById('login-error');
    el.textContent = msg;
    el.classList.toggle('hidden', !msg);
}
function setLoginBusy(busy) {
    const btn = document.getElementById('login-submit');
    btn.disabled = busy;
    btn.classList.toggle('is-loading', busy);
    document.getElementById('login-submit-label').textContent = busy ? 'Signing in…' : 'Sign in';
}
function setLoginPasswordVisible(visible) {
    const input = document.getElementById('login-password');
    const toggle = document.getElementById('login-pw-toggle');
    input.type = visible ? 'text' : 'password';
    toggle.setAttribute('aria-pressed', String(visible));
    toggle.setAttribute('aria-label', visible ? 'Hide password' : 'Show password');
    toggle.querySelector('.icon-eye').classList.toggle('hidden', visible);
    toggle.querySelector('.icon-eye-off').classList.toggle('hidden', !visible);
}

async function login(ev) {
    if (ev) ev.preventDefault();
    const uEl = document.getElementById('login-username');
    const pEl = document.getElementById('login-password');
    const u = uEl.value.trim();
    const p = pEl.value;
    if (!u || !p) {
        setLoginError('Enter your username and password.');
        (u ? pEl : uEl).focus();
        return;
    }
    setLoginError('');
    setLoginBusy(true);
    try {
        const res = await fetch('/api/login', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ username: u, password: p })
        });
        if (res.ok) {
            hideLogin();
            fetchStatus();
            return;
        }
        let msg = res.status === 401 ? 'Invalid username or password.' : `Sign-in failed (HTTP ${res.status}).`;
        if (res.status === 429) {
            msg = (await res.text()).trim() || 'Too many attempts. Try again later.';
        }
        setLoginError(msg);
        pEl.value = '';
        pEl.focus();
    } catch (e) {
        setLoginError('Cannot reach the server. Check your connection and try again.');
    } finally {
        setLoginBusy(false);
    }
}

(function initLoginForm() {
    const form = document.getElementById('login-modal');
    const overlay = document.getElementById('modal-overlay');
    if (!form || !overlay) return;
    document.getElementById('login-pw-toggle').addEventListener('click', () => {
        const input = document.getElementById('login-password');
        setLoginPasswordVisible(input.type === 'password');
        input.focus();
    });
    const caps = document.getElementById('login-caps');
    const pw = document.getElementById('login-password');
    const syncCaps = (e) => caps.classList.toggle('hidden', !(e.getModifierState && e.getModifierState('CapsLock')));
    pw.addEventListener('keydown', syncCaps);
    pw.addEventListener('keyup', syncCaps);
    pw.addEventListener('blur', () => caps.classList.add('hidden'));
    form.addEventListener('keydown', (e) => { if (e.key === 'Escape') hideLogin(); });
    // Click on the dimmed backdrop (not on the card) closes the dialog.
    overlay.addEventListener('mousedown', (e) => {
        if (e.target === overlay && !form.classList.contains('hidden')) hideLogin();
    });
})();

async function logout() { await fetch('/api/logout', { method: 'POST' }); location.reload(); }

function showRehashToast(message, isError) {
    const el = document.getElementById('rehash-toast');
    if (!el) return;
    el.textContent = message;
    el.style.background = isError ? 'var(--error, #dc2626)' : 'var(--primary, #0ea5e9)';
    el.style.color = '#fff';
    el.classList.remove('hidden');
    if (window._rehashToastTimer) clearTimeout(window._rehashToastTimer);
    window._rehashToastTimer = setTimeout(() => el.classList.add('hidden'), 4500);
}

async function rehashConfigFromDisk() {
    try {
        const res = await fetch('/api/rehash', { method: 'POST', credentials: 'same-origin' });
        const text = await res.text();
        if (!res.ok) throw new Error(text || res.statusText);
        showRehashToast('Configuration reloaded. Logged-in IRC admins were notified.', false);
    } catch (e) {
        showRehashToast('Rehash failed: ' + e.message, true);
    }
}

/** @type {{ name: string, has_password: boolean, announce_rss: boolean, auto_join: boolean }[]} */
let lastIrcAutojoinChannels = [];
/** @type {{ name: string, has_password: boolean }[]} */
let lastIrcSessionChannels = [];
/** @type {Map<string, { revealed: boolean, password: string }>} */
const ircAutojoinKeyState = new Map();

/** @type {{ name: string, enabled: boolean, server: string, port: number, use_ssl: boolean, nickname: string, sasl_enabled: boolean, channel_count: number, connected: boolean, authenticated: boolean }[]} */
let lastIRCNetworks = [];
let selectedIRCNetwork = '';
let editingIRCNetwork = null;
/** '' = global admin.admins list (every network); otherwise a network name (that network's own admins list). */
let selectedIRCConfigAdminNetwork = '';

// Admin page tabs: cards carry data-admin-group; the chosen tab is remembered per browser.
function adminTabShow(tab) {
    if (!tab) {
        try { tab = localStorage.getItem('adminTab'); } catch (_) {}
    }
    if (!['general', 'irc', 'users'].includes(tab)) tab = 'general';
    try { localStorage.setItem('adminTab', tab); } catch (_) {}
    document.querySelectorAll('[data-admin-tab]').forEach((b) => {
        const on = b.dataset.adminTab === tab;
        b.classList.toggle('active', on);
        b.setAttribute('aria-selected', on ? 'true' : 'false');
    });
    document.querySelectorAll('[data-admin-group]').forEach((c) => c.classList.toggle('admin-tab-off', c.dataset.adminGroup !== tab));
}
document.querySelectorAll('[data-admin-tab]').forEach((b) => b.addEventListener('click', () => adminTabShow(b.dataset.adminTab)));

function ircNetworksSetStatus(msg, isError) {
    const el = document.getElementById('irc-networks-status');
    if (!el) return;
    el.textContent = msg || '';
    el.style.color = isError ? 'var(--error, #f87171)' : 'var(--text-muted)';
}

async function fetchIRCNetworks() {
    if (!lastIsAdmin) return;
    ircNetworksSetStatus('');
    try {
        const res = await fetch('/api/irc/networks', { credentials: 'same-origin' });
        if (res.status === 401) return;
        if (!res.ok) {
            ircNetworksSetStatus((await res.text()) || res.statusText, true);
            return;
        }
        const data = await res.json();
        lastIRCNetworks = data.networks || [];
        if (!selectedIRCNetwork || !lastIRCNetworks.some((n) => n.name === selectedIRCNetwork)) {
            selectedIRCNetwork = lastIRCNetworks.length ? lastIRCNetworks[0].name : '';
        }
        ircNetworksRender();
        await fetchIRCAutojoin();
    } catch (e) {
        ircNetworksSetStatus(String(e), true);
        console.error('fetchIRCNetworks', e);
    }
}

function ircNetworksRender() {
    const sel = document.getElementById('irc-autojoin-network');
    if (sel) {
        sel.innerHTML = lastIRCNetworks.map((n) => `<option value="${ircAutojoinEsc(n.name)}" ${n.name === selectedIRCNetwork ? 'selected' : ''}>${ircAutojoinEsc(n.name)}</option>`).join('');
    }
    const adminsSel = document.getElementById('irc-config-admins-network');
    if (adminsSel) {
        const opts = [`<option value="" ${selectedIRCConfigAdminNetwork === '' ? 'selected' : ''}>All networks</option>`]
            .concat(lastIRCNetworks.map((n) => `<option value="${ircAutojoinEsc(n.name)}" ${n.name === selectedIRCConfigAdminNetwork ? 'selected' : ''}>${ircAutojoinEsc(n.name)}</option>`));
        adminsSel.innerHTML = opts.join('');
    }
    const accessSel = document.getElementById('irc-access-network');
    if (accessSel) {
        const cur = accessSel.value || selectedIRCNetwork;
        accessSel.innerHTML = lastIRCNetworks.map((n) => `<option value="${ircAutojoinEsc(n.name)}" ${n.name === cur ? 'selected' : ''}>${ircAutojoinEsc(n.name)}</option>`).join('');
        fetchIRCAccess();
    }
    const ytSel = document.getElementById('irc-youtube-network');
    if (ytSel) {
        const cur = ytSel.value || selectedIRCNetwork;
        ytSel.innerHTML = lastIRCNetworks.map((n) => `<option value="${ircAutojoinEsc(n.name)}" ${n.name === cur ? 'selected' : ''}>${ircAutojoinEsc(n.name)}</option>`).join('');
        fetchIRCYouTube();
    }
    const guardSel = document.getElementById('irc-guard-network');
    if (guardSel) {
        const cur = guardSel.value || selectedIRCNetwork;
        guardSel.innerHTML = lastIRCNetworks.map((n) => `<option value="${ircAutojoinEsc(n.name)}" ${n.name === cur ? 'selected' : ''}>${ircAutojoinEsc(n.name)}</option>`).join('');
        fetchIRCGuard();
    }
    ircAuthPopulate();
    const tbody = document.getElementById('irc-networks-list');
    if (!tbody) return;
    if (!lastIRCNetworks.length) {
        tbody.innerHTML = '<tr><td colspan="7" class="empty">No networks configured.</td></tr>';
        return;
    }
    tbody.innerHTML = lastIRCNetworks.map((n) => {
        const nameE = encodeURIComponent(n.name);
        const status = !n.enabled ? 'Disabled' : n.connected ? (n.authenticated ? 'Connected, logged in' : 'Connected') : 'Offline';
        const statusColor = !n.enabled ? 'var(--text-muted)' : n.connected ? 'var(--success, #34d399)' : 'var(--error, #f87171)';
        const login = !n.sasl_enabled ? 'None' : n.sasl_mechanism === 'external' ? 'Certificate' : 'Password';
        const secure = n.use_ssl ? (n.tls_skip_verify ? ' 🔒⚠' : ' 🔒') : '';
        const secureTitle = n.use_ssl ? (n.tls_skip_verify ? 'Secure connection, certificate not verified' : 'Secure connection') : 'Not encrypted';
        const canRemove = lastIRCNetworks.length > 1;
        return `<tr>
            <td class="strong">${ircAutojoinEsc(n.name)}</td>
            <td class="mono nowrap" title="${secureTitle}">${ircAutojoinEsc(n.server)}:${n.port}${secure}</td>
            <td>${ircAutojoinEsc(n.nickname)}</td>
            <td title="${n.sasl_username ? ircAutojoinEsc(n.sasl_username) : ''}">${login}</td>
            <td class="nowrap" style="color: ${statusColor}">● ${status}</td>
            <td class="ta-c">${n.channel_count}</td>
            <td class="ta-r nowrap">
                <button type="button" class="btn btn-ghost btn-sm" data-netedit="${nameE}">Edit</button>
                <button type="button" class="btn btn-ghost row-action--danger btn-sm" data-netrm="${nameE}" ${canRemove ? '' : 'disabled title="At least one network is required"'}>Remove</button>
            </td>
        </tr>`;
    }).join('');
    tbody.querySelectorAll('button[data-netedit]').forEach((btn) => {
        const name = decodeURIComponent(btn.getAttribute('data-netedit') || '');
        btn.addEventListener('click', () => ircNetworkEditStart(name));
    });
    tbody.querySelectorAll('button[data-netrm]').forEach((btn) => {
        const name = decodeURIComponent(btn.getAttribute('data-netrm') || '');
        btn.addEventListener('click', () => ircNetworkRemove(name));
    });
}

function ircAutojoinNetworkChange() {
    const sel = document.getElementById('irc-autojoin-network');
    selectedIRCNetwork = sel ? sel.value : '';
    fetchIRCAutojoin();
}

const IRC_NET_LOGIN_HINTS = {
    none: 'The bot connects without an account. Fine for most channels; pick a login method if the network or a channel requires a registered nick.',
    plain: 'The bot logs in to its registered account while connecting. Use the account name and password you registered with NickServ.',
    external: 'The bot logs in with a client certificate instead of a password. Needs a secure connection and a certificate (see "Client certificate" below).',
};

function ircNetLoginChanged() {
    const v = (document.getElementById('irc-net-login') || {}).value || 'none';
    document.getElementById('irc-net-login-plain')?.classList.toggle('hidden', v !== 'plain');
    const hint = document.getElementById('irc-net-login-hint');
    if (hint) hint.textContent = IRC_NET_LOGIN_HINTS[v] || '';
}

// ircNetworkFormFill loads n (or blank defaults when n is null) into the add/edit form and shows it.
function ircNetworkFormFill(n) {
    const set = (id, v) => { const el = document.getElementById(id); if (el) el[typeof v === 'boolean' ? 'checked' : 'value'] = v; };
    set('irc-net-name', n ? n.name : '');
    set('irc-net-server', n ? n.server : '');
    set('irc-net-port', n ? String(n.port) : '6697');
    set('irc-net-ssl', n ? !!n.use_ssl : true);
    set('irc-net-tls-skip-verify', n ? !!n.tls_skip_verify : false);
    set('irc-net-bot-mode', n ? !!n.bot_mode : false);
    set('irc-net-enabled', n ? n.enabled !== false : true);
    set('irc-net-nick', n ? n.nickname : '');
    set('irc-net-quit-message', n ? n.quit_message || '' : '');
    set('irc-net-login', !n || !n.sasl_enabled ? 'none' : n.sasl_mechanism === 'external' ? 'external' : 'plain');
    set('irc-net-sasl-username', n ? n.sasl_username || '' : '');
    set('irc-net-sasl-password', '');
    set('irc-auth-network', n ? n.name : '');
    const nameEl = document.getElementById('irc-net-name');
    if (nameEl) nameEl.disabled = !!n;
    const pwHint = document.getElementById('irc-net-sasl-password-hint');
    if (pwHint) pwHint.textContent = n ? 'Leave blank to keep the saved password. Stored encrypted, never shown again.' : 'Stored encrypted, never shown again.';
    document.getElementById('irc-net-form-title').textContent = n ? `Edit network "${n.name}"` : 'Add network';
    document.getElementById('irc-net-save-btn').textContent = n ? 'Save changes' : 'Add network';
    document.getElementById('irc-net-account-tools')?.classList.toggle('hidden', !n);
    const out = document.getElementById('irc-auth-replies');
    if (out) out.textContent = '';
    ircNetLoginChanged();
    ircAuthRender();
    const form = document.getElementById('irc-net-form');
    form?.classList.remove('hidden');
    document.getElementById('irc-net-add-btn')?.classList.add('hidden');
    ircNetworksSetStatus('');
}

function ircNetworkFormOpen() {
    editingIRCNetwork = null;
    ircNetworkFormFill(null);
    document.getElementById('irc-net-form')?.scrollIntoView({ behavior: 'smooth', block: 'start' });
    document.getElementById('irc-net-name')?.focus({ preventScroll: true });
}

function ircNetworkEditStart(name) {
    const n = lastIRCNetworks.find((x) => x.name === name);
    if (!n) return;
    editingIRCNetwork = name;
    ircNetworkFormFill(n);
    document.getElementById('irc-net-form')?.scrollIntoView({ behavior: 'smooth', block: 'start' });
}

function ircNetworkEditCancel() {
    editingIRCNetwork = null;
    document.getElementById('irc-net-form')?.classList.add('hidden');
    document.getElementById('irc-net-add-btn')?.classList.remove('hidden');
    ircNetworksSetStatus('');
}

async function ircNetworkAdd() {
    const nameEl = document.getElementById('irc-net-name');
    const serverEl = document.getElementById('irc-net-server');
    const portEl = document.getElementById('irc-net-port');
    const sslEl = document.getElementById('irc-net-ssl');
    const tlsSkipEl = document.getElementById('irc-net-tls-skip-verify');
    const enabledEl = document.getElementById('irc-net-enabled');
    const nickEl = document.getElementById('irc-net-nick');
    const quitEl = document.getElementById('irc-net-quit-message');
    const login = (document.getElementById('irc-net-login') || {}).value || 'none';
    const saslUserEl = document.getElementById('irc-net-sasl-username');
    const saslPassEl = document.getElementById('irc-net-sasl-password');
    if (!nameEl || !serverEl || !portEl || !nickEl) return;
    const editing = editingIRCNetwork;
    const body = {
        name: nameEl.value.trim(),
        enabled: enabledEl ? enabledEl.checked : true,
        server: serverEl.value.trim(),
        port: parseInt(portEl.value, 10) || 0,
        use_ssl: sslEl ? sslEl.checked : true,
        tls_skip_verify: tlsSkipEl ? tlsSkipEl.checked : false,
        bot_mode: (document.getElementById('irc-net-bot-mode') || {}).checked || false,
        nickname: nickEl.value.trim(),
        quit_message: quitEl ? quitEl.value.trim() : '',
    };
    const saslEnabled = login !== 'none';
    const saslPassword = saslPassEl ? saslPassEl.value : '';
    // On edit, always send sasl so enabling/disabling and username changes persist; a blank
    // password means "keep the one already stored" (server-side, see handleIRCNetworkEdit) —
    // the password is never read back so there's nothing to round-trip here. On add there's
    // no existing password to preserve, so only send it when SASL is actually being set up.
    if (editing || saslEnabled || saslPassword) {
        body.sasl = { enabled: saslEnabled, username: saslUserEl ? saslUserEl.value.trim() : '', password: saslPassword, mechanism: login === 'external' ? 'external' : 'plain' };
    }
    ircNetworksSetStatus('');
    try {
        const res = await fetch(editing ? '/api/irc/networks/edit' : '/api/irc/networks', {
            method: editing ? 'PUT' : 'POST',
            credentials: 'same-origin',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(body),
        });
        if (res.status === 409) {
            ircNetworksSetStatus('A network with that name already exists.', true);
            return;
        }
        if (!res.ok) {
            ircNetworksSetStatus((await res.text()) || 'Save failed', true);
            return;
        }
        ircNetworkEditCancel();
        await fetchIRCNetworks();
        ircNetworksSetStatus(editing ? `Saved "${editing}".` : `Added "${body.name}". The bot is connecting now.`);
    } catch (e) {
        ircNetworksSetStatus(String(e), true);
    }
}

async function ircNetworkRemove(name) {
    ircNetworksSetStatus('');
    try {
        const res = await fetch('/api/irc/networks?' + new URLSearchParams({ name }), {
            method: 'DELETE',
            credentials: 'same-origin',
        });
        if (!res.ok) {
            ircNetworksSetStatus((await res.text()) || 'Remove failed', true);
            return;
        }
        if (selectedIRCNetwork === name) selectedIRCNetwork = '';
        await fetchIRCNetworks();
    } catch (e) {
        ircNetworksSetStatus(String(e), true);
    }
}

function ircAutojoinPersistToggled() {
    const p = document.getElementById('irc-autojoin-persist');
    const aj = document.getElementById('irc-autojoin-aj');
    if (!aj) return;
    aj.disabled = !!p && !p.checked;
}

function ircAutojoinSetStatus(msg, isError) {
    const el = document.getElementById('irc-autojoin-status');
    if (!el) return;
    el.textContent = msg || '';
    el.style.color = isError ? 'var(--error, #f87171)' : 'var(--text-muted)';
}

function ircAutojoinEsc(s) {
    return String(s)
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;');
}

async function fetchIRCAutojoin() {
    if (!lastIsAdmin) return;
    ircAutojoinSetStatus('');
    try {
        const res = await fetch('/api/irc/channels?' + new URLSearchParams({ network: selectedIRCNetwork }), { credentials: 'same-origin' });
        if (res.status === 401) return;
        if (!res.ok) {
            ircAutojoinSetStatus(await res.text() || res.statusText, true);
            return;
        }
        const data = await res.json();
        lastIrcAutojoinChannels = data.channels || [];
        lastIrcSessionChannels = data.session_channels || [];
        ircAutojoinRender();
    } catch (e) {
        ircAutojoinSetStatus(String(e), true);
        console.error('fetchIRCAutojoin', e);
    }
}

function ircAutojoinRender() {
    const tbody = document.getElementById('irc-autojoin-list');
    const stBody = document.getElementById('irc-autojoin-session-list');
    if (!tbody) return;
    const rows = lastIrcAutojoinChannels;
    if (!rows.length) {
        tbody.innerHTML = '<tr><td colspan="5" class="empty">No channels saved in config yet. Uncheck &quot;Save to config&quot; to join for this session only.</td></tr>';
    } else {
        tbody.innerHTML = rows.map((ch) => {
            const name = ch.name;
            const nameE = encodeURIComponent(name);
            const st = ircAutojoinKeyState.get(name);
            const revealed = st && st.revealed;
            const aj = ch.auto_join !== false;
            let keyCol = '—';
            if (ch.has_password) {
                if (revealed && st && st.password != null) {
                    keyCol = `<code class="select-all">${ircAutojoinEsc(st.password)}</code> <button type="button" class="btn btn-ghost btn-sm" data-khide="${nameE}">Hide</button>`;
                } else {
                    keyCol = `<span>••••••</span> <button type="button" class="btn btn-ghost btn-sm" data-kshow="${nameE}">Show</button>`;
                }
            }
            return `<tr>
            <td>${ircAutojoinEsc(name)}</td>
            <td>${keyCol}</td>
            <td class="ta-c">
                <input type="checkbox" class="irc-autojoin-aj" data-aj="${nameE}" ${aj ? 'checked' : ''} title="If off, the bot parts and will not rejoin on startup or rehash until you turn it back on" />
            </td>
            <td class="ta-c">
                <input type="checkbox" class="irc-autojoin-ann" data-chan="${nameE}" ${ch.announce_rss ? 'checked' : ''} title="Add/remove this channel in rss.channels" />
            </td>
            <td class="ta-r">
                <button type="button" class="btn btn-ghost row-action--danger btn-sm" data-ircrm="${nameE}">Remove</button>
            </td>
        </tr>`;
        }).join('');

        tbody.querySelectorAll('button[data-kshow]').forEach((btn) => {
            const name = decodeURIComponent(btn.getAttribute('data-kshow') || '');
            btn.addEventListener('click', () => ircAutojoinRevealKey(name));
        });
        tbody.querySelectorAll('button[data-khide]').forEach((btn) => {
            const name = decodeURIComponent(btn.getAttribute('data-khide') || '');
            btn.addEventListener('click', () => {
                ircAutojoinKeyState.set(name, { revealed: false, password: '' });
                ircAutojoinRender();
            });
        });
        tbody.querySelectorAll('.irc-autojoin-ann').forEach((el) => {
            el.addEventListener('change', ircAutojoinOnAnnounceChange);
        });
        tbody.querySelectorAll('.irc-autojoin-aj').forEach((el) => {
            el.addEventListener('change', ircAutojoinOnAutojoinChange);
        });
        tbody.querySelectorAll('button[data-ircrm]').forEach((btn) => {
            const name = decodeURIComponent(btn.getAttribute('data-ircrm') || '');
            btn.addEventListener('click', () => ircAutojoinRemove(name));
        });
    }
    if (stBody) {
        const srows = lastIrcSessionChannels;
        if (!srows.length) {
            stBody.innerHTML = '<tr><td colspan="3" class="empty">No session-only joins. Uncheck &quot;Save to config&quot; and use Join / add to join without YAML.</td></tr>';
        } else {
            stBody.innerHTML = srows.map((ch) => {
                const name = ch.name;
                const nameE = encodeURIComponent(name);
                const st = ircAutojoinKeyState.get('session:' + name);
                const revealed = st && st.revealed;
                let keyCol = '—';
                if (ch.has_password) {
                    if (revealed && st && st.password != null) {
                        keyCol = `<code class="select-all">${ircAutojoinEsc(st.password)}</code> <button type="button" class="btn btn-ghost btn-sm" data-skhide="${nameE}">Hide</button>`;
                    } else {
                        keyCol = `<span>••••••</span> <button type="button" class="btn btn-ghost btn-sm" data-skshow="${nameE}">Show</button>`;
                    }
                }
                return `<tr>
                <td>${ircAutojoinEsc(name)}</td>
                <td>${keyCol}</td>
                <td class="ta-r">
                    <button type="button" class="btn btn-ghost row-action--danger btn-sm" data-ircrmp="${nameE}">Part &amp; forget</button>
                </td>
            </tr>`;
            }).join('');

            stBody.querySelectorAll('button[data-skshow]').forEach((btn) => {
                const name = decodeURIComponent(btn.getAttribute('data-skshow') || '');
                btn.addEventListener('click', () => ircAutojoinRevealSessionKey(name));
            });
            stBody.querySelectorAll('button[data-skhide]').forEach((btn) => {
                const name = decodeURIComponent(btn.getAttribute('data-skhide') || '');
                btn.addEventListener('click', () => {
                    ircAutojoinKeyState.delete('session:' + name);
                    ircAutojoinRender();
                });
            });
            stBody.querySelectorAll('button[data-ircrmp]').forEach((btn) => {
                const name = decodeURIComponent(btn.getAttribute('data-ircrmp') || '');
                btn.addEventListener('click', () => ircAutojoinRemoveSession(name));
            });
        }
    }
}

async function ircAutojoinOnAutojoinChange(ev) {
    const el = ev.target;
    const name = decodeURIComponent(el.getAttribute('data-aj') || '');
    const want = el.checked;
    ircAutojoinSetStatus('');
    try {
        const res = await fetch('/api/irc/channels/autojoin', {
            method: 'PUT',
            credentials: 'same-origin',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ network: selectedIRCNetwork, name, auto_join: want }),
        });
        if (!res.ok) {
            el.checked = !want;
            ircAutojoinSetStatus((await res.text()) || 'Update failed', true);
            return;
        }
        const ch = lastIrcAutojoinChannels.find((c) => c.name === name);
        if (ch) ch.auto_join = want;
    } catch (e) {
        el.checked = !want;
        ircAutojoinSetStatus(String(e), true);
    }
}

async function ircAutojoinRevealKey(name) {
    ircAutojoinSetStatus('');
    try {
        const res = await fetch('/api/irc/channels/reveal', {
            method: 'POST',
            credentials: 'same-origin',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ network: selectedIRCNetwork, name }),
        });
        if (!res.ok) {
            ircAutojoinSetStatus((await res.text()) || 'Reveal failed', true);
            return;
        }
        const data = await res.json();
        ircAutojoinKeyState.set(name, { revealed: true, password: data.password == null ? '' : String(data.password) });
        ircAutojoinRender();
    } catch (e) {
        ircAutojoinSetStatus(String(e), true);
    }
}

async function ircAutojoinRevealSessionKey(name) {
    ircAutojoinSetStatus('');
    try {
        const res = await fetch('/api/irc/channels/reveal', {
            method: 'POST',
            credentials: 'same-origin',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ network: selectedIRCNetwork, name }),
        });
        if (!res.ok) {
            ircAutojoinSetStatus((await res.text()) || 'Reveal failed', true);
            return;
        }
        const data = await res.json();
        ircAutojoinKeyState.set('session:' + name, { revealed: true, password: data.password == null ? '' : String(data.password) });
        ircAutojoinRender();
    } catch (e) {
        ircAutojoinSetStatus(String(e), true);
    }
}

async function ircAutojoinOnAnnounceChange(ev) {
    const el = ev.target;
    const name = decodeURIComponent(el.getAttribute('data-chan') || '');
    const want = el.checked;
    ircAutojoinSetStatus('');
    try {
        const res = await fetch('/api/irc/channels/announce', {
            method: 'PUT',
            credentials: 'same-origin',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ network: selectedIRCNetwork, name, announce: want }),
        });
        if (!res.ok) {
            el.checked = !want;
            ircAutojoinSetStatus((await res.text()) || 'Update failed', true);
            return;
        }
        const ch = lastIrcAutojoinChannels.find((c) => c.name === name);
        if (ch) ch.announce_rss = want;
    } catch (e) {
        el.checked = !want;
        ircAutojoinSetStatus(String(e), true);
    }
}

async function ircAutojoinRemove(name) {
    ircAutojoinSetStatus('');
    try {
        const res = await fetch('/api/irc/channels?' + new URLSearchParams({ network: selectedIRCNetwork, name }), {
            method: 'DELETE',
            credentials: 'same-origin',
        });
        if (!res.ok) {
            ircAutojoinSetStatus((await res.text()) || 'Remove failed', true);
            return;
        }
        ircAutojoinKeyState.delete(name);
        await fetchIRCAutojoin();
    } catch (e) {
        ircAutojoinSetStatus(String(e), true);
    }
}

async function ircAutojoinRemoveSession(name) {
    ircAutojoinSetStatus('');
    try {
        const res = await fetch('/api/irc/channels/session?' + new URLSearchParams({ network: selectedIRCNetwork, name }), {
            method: 'DELETE',
            credentials: 'same-origin',
        });
        if (!res.ok) {
            ircAutojoinSetStatus((await res.text()) || 'Part failed', true);
            return;
        }
        ircAutojoinKeyState.delete('session:' + name);
        await fetchIRCAutojoin();
    } catch (e) {
        ircAutojoinSetStatus(String(e), true);
    }
}

async function ircAutojoinAdd() {
    const nameEl = document.getElementById('irc-autojoin-name');
    const keyEl = document.getElementById('irc-autojoin-key');
    if (!nameEl) return;
    const name = nameEl.value.trim();
    const password = keyEl ? keyEl.value : '';
    const persist = document.getElementById('irc-autojoin-persist') ? document.getElementById('irc-autojoin-persist').checked : true;
    const autoJoin = document.getElementById('irc-autojoin-aj') ? document.getElementById('irc-autojoin-aj').checked : true;
    ircAutojoinSetStatus('');
    const body = { network: selectedIRCNetwork, name, password: password || '' };
    if (!persist) {
        body.session_only = true;
    } else {
        body.auto_join = autoJoin;
    }
    try {
        const res = await fetch('/api/irc/channels', {
            method: 'POST',
            credentials: 'same-origin',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(body),
        });
        if (res.status === 409) {
            ircAutojoinSetStatus('Channel is already in the list (config or this session).', true);
            return;
        }
        if (!res.ok) {
            ircAutojoinSetStatus((await res.text()) || 'Add failed', true);
            return;
        }
        nameEl.value = '';
        if (keyEl) keyEl.value = '';
        const pEl = document.getElementById('irc-autojoin-persist');
        const aEl = document.getElementById('irc-autojoin-aj');
        if (pEl) pEl.checked = true;
        if (aEl) aEl.checked = true;
        ircAutojoinPersistToggled();
        await fetchIRCAutojoin();
    } catch (e) {
        ircAutojoinSetStatus(String(e), true);
    }
}

async function fetchUsers() {
    const res = await fetch('/api/users');
    if (!res.ok) return;
    const users = await res.json();
    const fmtLogin = (u) => {
        if (!u.last_login) return '—';
        try {
            const d = new Date(u.last_login);
            return isNaN(d.getTime()) ? '—' : d.toLocaleString();
        } catch (_) {
            return '—';
        }
    };
    document.getElementById('users-list').innerHTML = users.map(u => `
        <tr>
            <td>${u.id}</td>
            <td>${financeEscapeHtml(u.username)}</td>
            <td><span class="badge badge-admin">${financeEscapeHtml(u.role)}</span></td>
            <td class="muted">${fmtLogin(u)}</td>
            <td class="ta-r">
                <div class="row-action-group">
                    <button type="button" class="row-action row-action--danger" title="Delete user" aria-label="Delete user" onclick="deleteUser(${u.id})">${rowIcons.trash}</button>
                </div>
            </td>
        </tr>
    `).join('');
}

function ircConfigAdminsSetStatus(msg, isErr) {
    const el = document.getElementById('irc-config-admins-status');
    if (!el) return;
    el.textContent = msg || '';
    el.style.color = isErr ? 'var(--error)' : 'var(--text-muted)';
}

function ircConfigAdminsNetworkChange() {
    const sel = document.getElementById('irc-config-admins-network');
    selectedIRCConfigAdminNetwork = sel ? sel.value : '';
    fetchIRCConfigAdmins();
}

async function fetchIRCConfigAdmins() {
    const tbody = document.getElementById('irc-config-admins-list');
    if (!tbody) return;
    try {
        const qs = selectedIRCConfigAdminNetwork ? '?network=' + encodeURIComponent(selectedIRCConfigAdminNetwork) : '';
        const res = await fetch('/api/config/irc-admins' + qs);
        if (!res.ok) throw new Error(await res.text());
        const data = await res.json();
        const masks = data.hostmasks || [];
        window._ircConfigAdminMasks = masks.slice();
        const esc = (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/"/g, '&quot;');
        tbody.innerHTML = masks.length ? masks.map((h, i) =>
            `<tr>
                <td class="mono">${esc(h)}</td>
                <td class="ta-r">
                    <button type="button" class="btn btn-ghost btn-sm row-action--danger" onclick="removeIRCConfigAdmin(${i})">Remove</button>
                </td>
            </tr>`).join('') : `<tr><td colspan="2" class="empty">No hostmasks in config.</td></tr>`;
        ircConfigAdminsSetStatus('');
    } catch (e) {
        ircConfigAdminsSetStatus(String(e), true);
    }
}

async function addIRCConfigAdmin() {
    const input = document.getElementById('irc-config-admin-hostmask');
    if (!input) return;
    const hostmask = String(input.value || '').trim();
    if (!hostmask) {
        ircConfigAdminsSetStatus('Enter a hostmask.', true);
        return;
    }
    try {
        const res = await fetch('/api/config/irc-admins', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ hostmask, network: selectedIRCConfigAdminNetwork }),
        });
        if (res.status === 409) {
            ircConfigAdminsSetStatus('That hostmask is already listed.', true);
            return;
        }
        if (!res.ok) {
            ircConfigAdminsSetStatus((await res.text()) || 'Add failed', true);
            return;
        }
        input.value = '';
        ircConfigAdminsSetStatus('Saved to config and applied.');
        await fetchIRCConfigAdmins();
    } catch (e) {
        ircConfigAdminsSetStatus(String(e), true);
    }
}

async function removeIRCConfigAdmin(index) {
    const masks = window._ircConfigAdminMasks;
    if (!masks || index < 0 || index >= masks.length) {
        ircConfigAdminsSetStatus('List out of date; refresh.', true);
        await fetchIRCConfigAdmins();
        return;
    }
    const hostmask = masks[index];
    const encodedHostmask = encodeURIComponent(hostmask);
    const qs = selectedIRCConfigAdminNetwork ? '&network=' + encodeURIComponent(selectedIRCConfigAdminNetwork) : '';
    try {
        const res = await fetch('/api/config/irc-admins?hostmask=' + encodedHostmask + qs, { method: 'DELETE' });
        if (res.status === 404) {
            ircConfigAdminsSetStatus('Hostmask not found (reload list).', true);
            await fetchIRCConfigAdmins();
            return;
        }
        if (!res.ok) {
            ircConfigAdminsSetStatus((await res.text()) || 'Remove failed', true);
            return;
        }
        ircConfigAdminsSetStatus('Removed and applied.');
        await fetchIRCConfigAdmins();
    } catch (e) {
        ircConfigAdminsSetStatus(String(e), true);
    }
}

function ircAccessSetStatus(msg, isErr) {
    const el = document.getElementById('irc-access-status');
    if (!el) return;
    el.textContent = msg || '';
    el.style.color = isErr ? 'var(--error)' : 'var(--text-muted)';
}

const ircAccessLevelLabel = { op: 'Auto-op', voice: 'Auto-voice', kick: 'Auto-kick' };

async function fetchIRCAccess() {
    const tbody = document.getElementById('irc-access-list');
    const network = document.getElementById('irc-access-network')?.value || '';
    if (!tbody || !network) return;
    try {
        const res = await fetch('/api/irc/access?network=' + encodeURIComponent(network));
        if (!res.ok) throw new Error(await res.text());
        const entries = (await res.json()).entries || [];
        window._ircAccessEntries = entries;
        const esc = financeEscapeHtml;
        tbody.innerHTML = entries.length ? entries.map((e, i) =>
            `<tr>
                <td>${esc(e.channel)}</td>
                <td>${esc(e.mask)}</td>
                <td>${esc(ircAccessLevelLabel[e.level] || e.level)}</td>
                <td class="muted">${esc(e.reason || '')}</td>
                <td class="ta-r">
                    <button type="button" class="btn btn-ghost btn-sm row-action--danger" onclick="removeIRCAccess(${i})">Remove</button>
                </td>
            </tr>`).join('') : `<tr><td colspan="5" class="empty">No access entries on this network.</td></tr>`;
        ircAccessSetStatus('');
    } catch (e) {
        ircAccessSetStatus(String(e), true);
    }
}

async function addIRCAccess() {
    const val = (id) => String(document.getElementById(id)?.value || '').trim();
    const body = { network: val('irc-access-network'), channel: val('irc-access-channel'), mask: val('irc-access-mask'), level: val('irc-access-level'), reason: val('irc-access-reason') };
    if (!body.channel || !body.mask) {
        ircAccessSetStatus('Enter a channel and a mask.', true);
        return;
    }
    try {
        const res = await fetch('/api/irc/access', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
        if (!res.ok) {
            ircAccessSetStatus((await res.text()) || 'Add failed', true);
            return;
        }
        document.getElementById('irc-access-mask').value = '';
        document.getElementById('irc-access-reason').value = '';
        ircAccessSetStatus('Saved to config and applied.');
        await fetchIRCAccess();
    } catch (e) {
        ircAccessSetStatus(String(e), true);
    }
}

async function removeIRCAccess(index) {
    const e = (window._ircAccessEntries || [])[index];
    const network = document.getElementById('irc-access-network')?.value || '';
    if (!e) return fetchIRCAccess();
    try {
        const qs = '?network=' + encodeURIComponent(network) + '&channel=' + encodeURIComponent(e.channel) + '&mask=' + encodeURIComponent(e.mask);
        const res = await fetch('/api/irc/access' + qs, { method: 'DELETE' });
        if (!res.ok) {
            ircAccessSetStatus((await res.text()) || 'Remove failed', true);
        } else {
            ircAccessSetStatus('Removed and applied.');
        }
        await fetchIRCAccess();
    } catch (err) {
        ircAccessSetStatus(String(err), true);
    }
}

function ircYouTubeSetStatus(msg, isErr) {
    const el = document.getElementById('irc-youtube-status');
    if (!el) return;
    el.textContent = msg || '';
    el.style.color = isErr ? 'var(--error)' : 'var(--text-muted)';
}

// Rows: "All channels" (*), then every configured channel plus any extra enabled one, as checkboxes.
function renderIRCYouTube(data) {
    const box = document.getElementById('irc-youtube-list');
    if (!box) return;
    const enabled = data.channels || [];
    window._ircYouTubeEnabled = enabled;
    const on = (c) => enabled.some((e) => e.toLowerCase() === c.toLowerCase());
    const rows = ['*'].concat(data.known || []);
    enabled.forEach((c) => { if (!rows.some((r) => r.toLowerCase() === c.toLowerCase())) rows.push(c); });
    window._ircYouTubeRows = rows;
    const esc = financeEscapeHtml;
    box.innerHTML = rows.map((c, i) =>
        `<label class="check">
            <input type="checkbox" ${on(c) ? 'checked' : ''} onchange="toggleIRCYouTube(${i}, this.checked)">
            ${c === '*' ? '<strong>All channels on this network</strong>' : esc(c)}
        </label>`).join('');
}

async function fetchIRCYouTube() {
    const network = document.getElementById('irc-youtube-network')?.value || '';
    if (!network) return;
    try {
        const res = await fetch('/api/irc/youtube?network=' + encodeURIComponent(network));
        if (!res.ok) throw new Error(await res.text());
        renderIRCYouTube(await res.json());
        ircYouTubeSetStatus('');
    } catch (e) {
        ircYouTubeSetStatus(String(e), true);
    }
}

async function saveIRCYouTube(channels) {
    const network = document.getElementById('irc-youtube-network')?.value || '';
    try {
        const res = await fetch('/api/irc/youtube', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ network, channels }) });
        if (!res.ok) {
            ircYouTubeSetStatus((await res.text()) || 'Save failed', true);
            return fetchIRCYouTube();
        }
        renderIRCYouTube(await res.json());
        ircYouTubeSetStatus('Saved to config and applied.');
    } catch (e) {
        ircYouTubeSetStatus(String(e), true);
    }
}

function toggleIRCYouTube(index, checked) {
    const c = (window._ircYouTubeRows || [])[index];
    if (!c) return;
    const rest = (window._ircYouTubeEnabled || []).filter((e) => e.toLowerCase() !== c.toLowerCase());
    saveIRCYouTube(checked ? rest.concat([c]) : rest);
}

function addIRCYouTube() {
    const input = document.getElementById('irc-youtube-channel');
    const c = String(input?.value || '').trim();
    if (!c) {
        ircYouTubeSetStatus('Enter a channel.', true);
        return;
    }
    input.value = '';
    saveIRCYouTube((window._ircYouTubeEnabled || []).concat([c]));
}

// The 5s status poll re-runs fetchIRCNetworks, which re-fetches and re-renders every admin card, so a
// card with editable inputs must not be rebuilt under the admin's hands: mark its container
// data-keep-edits and render through setHTMLKeepEdits. A poll render is skipped once the admin typed
// in it; a save/network switch passes force=true. A skipped render must not touch any state tied to
// the DOM (row index lists, etc.): only update it when this returns true.
document.addEventListener('input', (e) => {
    const box = e.target.closest?.('[data-keep-edits]');
    if (box) box.dataset.dirty = '1';
});
function setHTMLKeepEdits(el, html, force) {
    if (!force && el.dataset.dirty) return false;
    delete el.dataset.dirty;
    el.innerHTML = html;
    return true;
}

function ircGuardSetStatus(msg, isErr) {
    const el = document.getElementById('irc-guard-status');
    if (!el) return;
    el.textContent = msg || '';
    el.style.color = isErr ? 'var(--error)' : 'var(--text-muted)';
}

// One row per configured channel plus any extra guarded one; unguarded rows keep their inputs
// (default joins, +m off) so ticking "Guard" saves what is shown.
function renderIRCGuard(data, force) {
    const tbody = document.getElementById('irc-guard-list');
    if (!tbody) return;
    const guards = data.guards || [];
    const max = data.max_joins || 50;
    const def = data.default_joins || 5;
    const defEvery = data.default_interval || 30;
    const defMin = data.default_min_limit ?? 30;
    const find = (c) => guards.find((g) => g.channel.toLowerCase() === c.toLowerCase());
    const rows = (data.known || []).slice();
    guards.forEach((g) => { if (!rows.some((r) => r.toLowerCase() === g.channel.toLowerCase())) rows.push(g.channel); });
    const esc = financeEscapeHtml;
    const html = !rows.length ? '<tr><td colspan="6" class="empty">No channels configured on this network.</td></tr>' : rows.map((c, i) => {
        const g = find(c);
        return `<tr>
            <td>${esc(c)}</td>
            <td><input type="checkbox" id="irc-guard-on-${i}" ${g ? 'checked' : ''} onchange="saveIRCGuard()" aria-label="Guard ${esc(c)}"></td>
            <td><input type="number" id="irc-guard-joins-${i}" min="1" max="${max}" value="${g ? g.joins : def}" class="input input--num" onchange="if (document.getElementById('irc-guard-on-${i}').checked) saveIRCGuard()" aria-label="Joins per interval for ${esc(c)}"></td>
            <td><input type="number" id="irc-guard-every-${i}" min="${data.min_interval || 5}" max="${data.max_interval || 600}" value="${g && g.interval ? g.interval : defEvery}" class="input input--num" onchange="if (document.getElementById('irc-guard-on-${i}').checked) saveIRCGuard()" aria-label="Check interval in seconds for ${esc(c)}"></td>
            <td><input type="number" id="irc-guard-min-${i}" min="0" value="${g && g.min_limit ? g.min_limit : ''}" placeholder="${defMin}" class="input input--num" onchange="if (document.getElementById('irc-guard-on-${i}').checked) saveIRCGuard()" aria-label="Minimum +l for ${esc(c)} (empty = network default)"></td>
            <td><input type="checkbox" id="irc-guard-mod-${i}" ${g && g.moderate ? 'checked' : ''} onchange="if (document.getElementById('irc-guard-on-${i}').checked) saveIRCGuard()" aria-label="Moderate ${esc(c)}"></td>
        </tr>`;
    }).join('');
    if (!setHTMLKeepEdits(tbody, html, force)) return;
    window._ircGuardRows = rows;
    window._ircGuardDefault = def;
}

async function fetchIRCGuard(force) {
    const network = document.getElementById('irc-guard-network')?.value || '';
    if (!network) return;
    try {
        const res = await fetch('/api/irc/guard?network=' + encodeURIComponent(network));
        if (!res.ok) throw new Error(await res.text());
        renderIRCGuard(await res.json(), force);
        ircGuardSetStatus('');
    } catch (e) {
        ircGuardSetStatus(String(e), true);
    }
}

// Collects every ticked row (plus an optional extra channel) and replaces the network's list.
async function saveIRCGuard(extra) {
    const network = document.getElementById('irc-guard-network')?.value || '';
    const guards = [];
    (window._ircGuardRows || []).forEach((c, i) => {
        if (!document.getElementById('irc-guard-on-' + i)?.checked) return;
        guards.push({
            channel: c,
            joins: parseInt(document.getElementById('irc-guard-joins-' + i)?.value, 10) || 0,
            moderate: !!document.getElementById('irc-guard-mod-' + i)?.checked,
            interval: parseInt(document.getElementById('irc-guard-every-' + i)?.value, 10) || 0,
            min_limit: parseInt(document.getElementById('irc-guard-min-' + i)?.value, 10) || 0,
        });
    });
    if (extra) guards.push(extra);
    try {
        const res = await fetch('/api/irc/guard', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ network, guards }) });
        if (!res.ok) {
            const msg = (await res.text()) || 'Save failed';
            await fetchIRCGuard(true); // reload the saved state first: it clears the status line
            return ircGuardSetStatus(msg, true);
        }
        renderIRCGuard(await res.json(), true);
        ircGuardSetStatus('Saved to config and applied.');
    } catch (e) {
        ircGuardSetStatus(String(e), true);
    }
}

function addIRCGuard() {
    const input = document.getElementById('irc-guard-channel');
    const c = String(input?.value || '').trim();
    if (!c) {
        ircGuardSetStatus('Enter a channel.', true);
        return;
    }
    input.value = '';
    saveIRCGuard({ channel: c, joins: window._ircGuardDefault || 5, moderate: false });
}

function updateAdminsUI(ircNicks, webNames) {
    const globalList = document.getElementById('admins-list');
    if (!globalList) return;
    const esc = (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/"/g, '&quot;');
    const ircBadges = (ircNicks || []).map(nick =>
        `<span class="badge badge-admin-irc mono" title="IRC admin session">${esc(nick)} <span class="admin-src-label">IRC</span></span>`
    );
    const webBadges = (webNames || []).map(name =>
        `<span class="badge badge-admin-web mono" title="Web dashboard session">${esc(name)} <span class="admin-src-label">WEB</span></span>`
    );
    globalList.innerHTML = [...ircBadges, ...webBadges].join('');
}

function showForcePassword() {
    document.getElementById('modal-overlay').classList.remove('hidden');
    document.getElementById('force-password-modal').classList.remove('hidden');
}

async function updatePassword(ev) {
    if (ev) ev.preventDefault();
    const errEl = document.getElementById('force-password-error');
    const p = document.getElementById('new-password-input').value;
    if (!p) {
        errEl.textContent = 'Enter a new password.';
        errEl.classList.remove('hidden');
        return;
    }
    const res = await fetch('/api/users/password', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ password: p })
    });
    if (res.ok) {
        document.getElementById('modal-overlay').classList.add('hidden');
        document.getElementById('force-password-modal').classList.add('hidden');
        document.getElementById('new-password-input').value = '';
        errEl.classList.add('hidden');
        fetchStatus();
    } else {
        const msg = (await res.text()).trim();
        errEl.textContent = res.status === 400 && msg ? msg : 'Update failed. Please try again.';
        errEl.classList.remove('hidden');
    }
}

async function onThemeSelectChange() {
    const sel = document.getElementById('theme-select');
    if (!sel) return;
    const v = normalizeTheme(sel.value, 'dark');
    applyTheme(v);
    if (lastIsAdmin) {
        try {
            const res = await fetch('/api/me/ui-theme', {
                method: 'PUT',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ theme: v }),
            });
            if (!res.ok) await fetchStatus();
        } catch (e) {
            console.error(e);
            await fetchStatus();
        }
    } else {
        try {
            localStorage.setItem(UI_THEME_STORAGE_KEY, v);
        } catch (e) {
            console.error(e);
        }
    }
}

// Global functions exposed to window
window.showPanel = showPanel;
window.toggleSidebar = toggleSidebar;
window.closeSidebar = closeSidebar;
window.showLogin = showLogin;
window.hideLogin = hideLogin;
window.login = login;
window.logout = logout;
window.onThemeSelectChange = onThemeSelectChange;
window.toggleStats = toggleStats;
window.toggleNews = toggleNews;
window.toggleGitHub = toggleGitHub;
window.updatePassword = updatePassword;
window.ircAutojoinAdd = ircAutojoinAdd;
window.ircAutojoinNetworkChange = ircAutojoinNetworkChange;
window.ircNetworkAdd = ircNetworkAdd;
window.addIRCConfigAdmin = addIRCConfigAdmin;
window.removeIRCConfigAdmin = removeIRCConfigAdmin;
async function deletePaste(id) {
    if(!confirm('Are you sure you want to delete this paste?')) return;
    try {
        const res = await fetch(`/api/pastes/delete?ticketID=${id}&t=${Date.now()}`, { method: 'DELETE' });
        if (res.ok) {
            await fetchApprovedPastes(pastePage);
            await fetchApprovedFiles(filePage);
        } else {
            alert('Delete failed');
        }
    } catch (e) { console.error(e); }
}

async function approvePaste(id) {
    try {
        // Optimistic UI update: find and remove the row immediately
        const btn = document.querySelector(`button[onclick*="approvePaste('${id}')"]`);
        if (btn) {
            const row = btn.closest('tr');
            if (row) row.style.opacity = '0.5'; // Visual cue that action is in progress
        }

        const res = await fetch(`/api/pastes/approve?ticketID=${id}&t=${Date.now()}`, { method: 'POST' });
        if (res.ok) {
            if (btn && btn.closest('tr')) btn.closest('tr').remove();
            await fetchPendingPastes();
            await fetchApprovedPastes(1);
            await fetchPendingFiles();
            await fetchApprovedFiles(1);
        } else {
            const err = await res.text();
            alert('Approval failed: ' + err);
            fetchPendingPastes();
            fetchPendingFiles();
        }
    } catch (e) { console.error(e); }
}

async function rejectPaste(id) {
    try {
        const btn = document.querySelector(`button[onclick*="rejectPaste('${id}')"]`);
        if (btn) {
            const row = btn.closest('tr');
            if (row) row.style.opacity = '0.5';
        }

        const res = await fetch(`/api/pastes/reject?ticketID=${id}&t=${Date.now()}`, { method: 'POST' });
        if (res.ok) {
            if (btn && btn.closest('tr')) btn.closest('tr').remove();
            await fetchPendingPastes();
            await fetchPendingFiles();
        } else {
            const err = await res.text();
            alert('Rejection failed: ' + err);
            fetchPendingPastes();
            fetchPendingFiles();
        }
    } catch (e) { console.error(e); }
}

async function deleteUser(id) {
    if(!confirm('Delete user?')) return;
    const res = await fetch(`/api/users?id=${id}&t=${Date.now()}`, { method: 'DELETE' });
    if (res.ok) fetchUsers();
}

async function addUser() {
    const u = document.getElementById('add-username').value;
    const p = document.getElementById('add-password').value;
    const res = await fetch('/api/users', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ username: u, password: p })
    });
    if (res.ok) { window.hideAddUser(); fetchUsers(); }
}

// Global functions exposed to window (re-export for late-loaded handlers)
window.showPanel = showPanel;
window.toggleSidebar = toggleSidebar;
window.closeSidebar = closeSidebar;
window.showLogin = showLogin;
window.hideLogin = hideLogin;
window.login = login;
window.logout = logout;
window.onThemeSelectChange = onThemeSelectChange;
window.toggleStats = toggleStats;
window.toggleNews = toggleNews;
window.toggleGitHub = toggleGitHub;
window.updatePassword = updatePassword;
window.forceFetchNews = forceFetchNews;
window.deleteNews = deleteNews;
window.debounceNewsSearch = debounceNewsSearch;
window.changeNewsPage = changeNewsPage;
window.changeTimeframe = (tf) => {
    fetchHistory(tf);
};
window.changeBookmarkPage = changeBookmarkPage;
window.deleteBookmark = deleteBookmark;
window.copyBookmarkUrl = copyBookmarkUrl;
window.changePastePage = changePastePage;
window.debounceSearch = debounceSearch;
window.deletePaste = deletePaste;
window.approvePaste = approvePaste;
window.rejectPaste = rejectPaste;
window.openUploadDetail = openUploadDetail;
window.hideUploadDetail = hideUploadDetail;
window.compressUploadFile = compressUploadFile;
window.setUploadIsPublic = setUploadIsPublic;
window.deletePasteFromDetail = deletePasteFromDetail;
window.changeFilePage = changeFilePage;
window.saveUploadSettings = saveUploadSettings;
window.deleteUser = deleteUser;
window.showAddUser = () => { document.getElementById('modal-overlay').classList.remove('hidden'); document.getElementById('adduser-modal').classList.remove('hidden'); };
window.hideAddUser = () => { document.getElementById('modal-overlay').classList.add('hidden'); document.getElementById('adduser-modal').classList.add('hidden'); };
window.addUser = addUser;

function formatTodoDate(iso) {
    if (iso == null || iso === '') return '—';
    try {
        const d = new Date(iso);
        return isNaN(d.getTime()) ? String(iso) : d.toLocaleString();
    } catch {
        return String(iso);
    }
}

function progtodoTimeMs(it) {
    try {
        const d = new Date(it.created_at);
        return isNaN(d.getTime()) ? 0 : d.getTime();
    } catch {
        return 0;
    }
}

function progtodoImportanceRank(imp) {
    const s = String(imp || 'medium').toLowerCase();
    if (s === 'high') return 0;
    if (s === 'low') return 2;
    return 1;
}

function progtodoCompare(a, b, mode) {
    const ta = progtodoTimeMs(a);
    const tb = progtodoTimeMs(b);
    const ia = progtodoImportanceRank(a.importance);
    const ib = progtodoImportanceRank(b.importance);
    const ra = String(a.review_status || 'pending').toLowerCase();
    const rb = String(b.review_status || 'pending').toLowerCase();
    let c = 0;
    if (mode === 'date_desc') c = tb - ta;
    else if (mode === 'date_asc') c = ta - tb;
    else if (mode === 'imp_desc') {
        c = ia - ib;
        if (c === 0) c = tb - ta;
    } else if (mode === 'imp_asc') {
        c = ib - ia;
        if (c === 0) c = tb - ta;
    } else if (mode === 'rev_pending') {
        const o = { pending: 0, approved: 1, rejected: 2 };
        c = (o[ra] ?? 9) - (o[rb] ?? 9);
        if (c === 0) c = tb - ta;
    } else if (mode === 'rev_approved') {
        const o = { approved: 0, pending: 1, rejected: 2 };
        c = (o[ra] ?? 9) - (o[rb] ?? 9);
        if (c === 0) c = tb - ta;
    } else if (mode === 'rev_rejected') {
        const o = { rejected: 0, pending: 1, approved: 2 };
        c = (o[ra] ?? 9) - (o[rb] ?? 9);
        if (c === 0) c = tb - ta;
    } else {
        c = tb - ta;
    }
    return c;
}

function getProgtodoSortMode() {
    const sel = document.getElementById('progtodo-sort');
    if (sel && sel.value) return sel.value;
    try {
        return sessionStorage.getItem(PROGTODO_SORT_STORAGE_KEY) || 'date_desc';
    } catch {
        return 'date_desc';
    }
}

function sortProgtodoItems(items, mode) {
    const copy = items.slice();
    copy.sort((a, b) => progtodoCompare(a, b, mode));
    return copy;
}

function updateProgtodoToolbarCounts(items) {
    const el = document.getElementById('programmer-todos-counts');
    if (!el) return;
    if (!items) {
        el.textContent = 'Pending approval: — · Total: —';
        return;
    }
    const pending = items.filter((it) => String(it.review_status || 'pending').toLowerCase() === 'pending').length;
    el.textContent = `Pending approval: ${pending} · Total: ${items.length}`;
}

function updateProgtodoAddButtonVisibility() {
    const btn = document.getElementById('progtodo-add-btn');
    if (btn) btn.classList.toggle('hidden', !lastStaffAdmin);
}

function onProgtodoSortChange() {
    const sel = document.getElementById('progtodo-sort');
    if (sel) {
        try {
            sessionStorage.setItem(PROGTODO_SORT_STORAGE_KEY, sel.value);
        } catch (e) {
            /* ignore */
        }
    }
    if (lastProgtodoItems) {
        const sorted = sortProgtodoItems(lastProgtodoItems, getProgtodoSortMode());
        renderProgrammerTodoRows(sorted, lastProgtodoStaff);
    }
}

function renderProgrammerTodoRows(items, staff) {
    const tbody = document.getElementById('programmer-todos-list');
    if (!tbody) return;
    if (items.length === 0) {
        const c = staff ? 6 : 5;
        tbody.innerHTML = `<tr><td colspan="${c}" class="empty">No entries yet.</td></tr>`;
        return;
    }
    tbody.innerHTML = items.map((it) => {
        const imp = String(it.importance || 'medium').toLowerCase();
        const rev = String(it.review_status || 'pending').toLowerCase();
        const isRejected = rev === 'rejected';
        const isPending = rev === 'pending';
        const strike = isRejected ? ' progtodo-row--disabled' : '';
        const bodyClass = isRejected ? 'progtodo-strike' : '';
        let info = `<span class="progtodo-badge progtodo-badge--imp progtodo-badge--imp-${imp}">${financeEscapeHtml(imp)}</span> <span class="progtodo-badge progtodo-badge--rev progtodo-badge--rev-${rev}">${financeEscapeHtml(rev)}</span>`;
        if (staff && it.admin_only) info += ' <span class="progtodo-badge progtodo-badge--priv">staff-only</span>';
        const id = String(it.id || '');
        const safeId = id.replace(/\\/g, '\\\\').replace(/'/g, "\\'");
        let actions = '';
        if (staff) {
            const reviewActions = isPending
                ? `<button type="button" class="btn btn-ghost btn-sm" onclick="onProgrammerTodoReview('${safeId}','approved')">Approve</button>
                    <button type="button" class="btn btn-ghost btn-sm" onclick="onProgrammerTodoReview('${safeId}','rejected')">Reject</button>`
                : `<span class="mono muted small nowrap" title="Review is final">${rev === 'approved' ? 'Locked · approved' : 'Locked · rejected'}</span>`;
            actions = `<td class="ta-r">
                <div class="row-action-group">
                    <select class="input input--sm" aria-label="Urgency" data-progtodo-id="${financeEscapeHtml(id)}" onchange="onProgrammerTodoImportance(this)">
                        <option value="low" ${imp === 'low' ? 'selected' : ''}>low</option>
                        <option value="medium" ${imp === 'medium' ? 'selected' : ''}>med</option>
                        <option value="high" ${imp === 'high' ? 'selected' : ''}>high</option>
                    </select>
                    ${reviewActions}
                    <button type="button" class="row-action row-action--danger" title="Delete" aria-label="Delete" onclick="deleteProgrammerTodo('${safeId}')">${rowIcons.trash}</button>
                </div>
            </td>`;
        }
        return `<tr class="${strike}">
            <td class="mono">${financeEscapeHtml(id)}</td>
            <td class="${bodyClass}">${financeEscapeHtml(it.body || '')}</td>
            <td class="mono progtodo-col-nick">${financeEscapeHtml(it.author_nick || '')}</td>
            <td class="mono nowrap">${financeEscapeHtml(formatTodoDate(it.created_at))}</td>
            <td>${info}</td>
            ${actions}
        </tr>`;
    }).join('');
}

function showAddProgrammerTodo() {
    if (!lastStaffAdmin) return;
    ['login-modal', 'adduser-modal', 'force-password-modal', 'upload-detail-modal'].forEach((id) => {
        document.getElementById(id)?.classList.add('hidden');
    });
    const errEl = document.getElementById('progtodo-add-error');
    if (errEl) {
        errEl.classList.add('hidden');
        errEl.textContent = '';
    }
    document.getElementById('modal-overlay')?.classList.remove('hidden');
    document.getElementById('progtodo-add-modal')?.classList.remove('hidden');
}

function hideAddProgrammerTodo() {
    document.getElementById('progtodo-add-modal')?.classList.add('hidden');
    document.getElementById('modal-overlay')?.classList.add('hidden');
}

async function submitAddProgrammerTodo() {
    const errEl = document.getElementById('progtodo-add-error');
    const bodyEl = document.getElementById('progtodo-add-body');
    const text = (bodyEl && bodyEl.value ? String(bodyEl.value) : '').trim();
    if (errEl) {
        errEl.classList.add('hidden');
        errEl.textContent = '';
    }
    if (!text) {
        if (errEl) {
            errEl.textContent = 'Summary is required.';
            errEl.classList.remove('hidden');
        }
        return;
    }
    const adminOnly = !!document.getElementById('progtodo-add-admin-only')?.checked;
    const importance = document.getElementById('progtodo-add-importance')?.value || 'medium';
    try {
        const res = await fetch('/api/programmer-todos', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            credentials: 'same-origin',
            body: JSON.stringify({ body: text, admin_only: adminOnly, importance }),
        });
        if (!res.ok) {
            const t = await res.text();
            throw new Error(t || 'Failed to add');
        }
        if (bodyEl) bodyEl.value = '';
        const cb = document.getElementById('progtodo-add-admin-only');
        if (cb) cb.checked = false;
        const impsel = document.getElementById('progtodo-add-importance');
        if (impsel) impsel.value = 'medium';
        hideAddProgrammerTodo();
        await fetchProgrammerTodos();
    } catch (e) {
        if (errEl) {
            errEl.textContent = e && e.message ? String(e.message) : 'Failed to add';
            errEl.classList.remove('hidden');
        }
    }
}

async function fetchProgrammerTodos() {
    const tbody = document.getElementById('programmer-todos-list');
    const errEl = document.getElementById('programmer-todos-error');
    if (!tbody) return;
    try {
        const res = await fetch('/api/programmer-todos', { credentials: 'same-origin' });
        if (!res.ok) {
            const errText = (await res.text() || '').trim();
            const msg = errText || `HTTP ${res.status}`;
            throw new Error(res.status === 503 ? (errText || 'Programmer TODO database not available') : msg);
        }
        const data = await res.json();
        const items = Array.isArray(data.items) ? data.items : [];
        const staff = data.staff === true;
        lastProgtodoItems = items;
        lastProgtodoStaff = staff;
        if (errEl) {
            errEl.classList.add('hidden');
            errEl.textContent = '';
        }
        const th = document.getElementById('programmer-todos-actions-th');
        if (th) th.classList.toggle('hidden', !staff);
        updateProgtodoToolbarCounts(items);
        updateProgtodoAddButtonVisibility();
        const mode = getProgtodoSortMode();
        const sorted = sortProgtodoItems(items, mode);
        renderProgrammerTodoRows(sorted, staff);
    } catch (e) {
        lastProgtodoItems = null;
        updateProgtodoToolbarCounts(null);
        if (errEl) {
            const detail = e && e.message ? String(e.message) : 'Could not load.';
            errEl.textContent = `Could not load programmer TODOs. ${detail}`;
            errEl.classList.remove('hidden');
        }
        tbody.innerHTML = '';
    }
}

function onProgrammerTodoImportance(sel) {
    const id = sel && sel.getAttribute('data-progtodo-id');
    const importance = sel && sel.value;
    if (!id || !importance) return;
    patchProgrammerTodo(id, { importance });
}

function onProgrammerTodoReview(id, review_status) {
    patchProgrammerTodo(id, { review_status });
}

async function patchProgrammerTodo(id, fields) {
    const body = { id, ...fields };
    try {
        const res = await fetch('/api/programmer-todos', {
            method: 'PATCH',
            headers: { 'Content-Type': 'application/json' },
            credentials: 'same-origin',
            body: JSON.stringify(body),
        });
        if (!res.ok) {
            const t = await res.text();
            throw new Error(t || 'Update failed');
        }
        await fetchProgrammerTodos();
    } catch (e) {
        console.error(e);
        alert(e.message || 'Update failed');
    }
}

async function deleteProgrammerTodo(id) {
    if (!id || !window.confirm('Delete this TODO entry?')) return;
    try {
        const res = await fetch(`/api/programmer-todos?id=${encodeURIComponent(id)}`, {
            method: 'DELETE',
            credentials: 'same-origin',
        });
        if (!res.ok) {
            const t = await res.text();
            throw new Error(t || 'Delete failed');
        }
        await fetchProgrammerTodos();
    } catch (e) {
        console.error(e);
        alert(e.message || 'Delete failed');
    }
}

window.fetchProgrammerTodos = fetchProgrammerTodos;
window.onProgrammerTodoImportance = onProgrammerTodoImportance;
window.onProgrammerTodoReview = onProgrammerTodoReview;
window.deleteProgrammerTodo = deleteProgrammerTodo;
window.showAddProgrammerTodo = showAddProgrammerTodo;
window.hideAddProgrammerTodo = hideAddProgrammerTodo;
window.submitAddProgrammerTodo = submitAddProgrammerTodo;

async function fetchWeatherSettings() {
    if (!lastIsAdmin) return;
    try {
        const res = await fetch('/api/weather/settings');
        if (!res.ok) return;
        const data = await res.json();
        const el = document.getElementById('weather-refresh-minutes');
        if (el && data.weather_refresh_minutes != null) {
            el.value = data.weather_refresh_minutes;
        }
    } catch (e) {
        console.error('weather settings', e);
    }
}

function rotationDaysToDisplay(d) {
    const n = Number(d);
    if (!Number.isFinite(n) || n < 0) return { value: 0, unit: 'days' };
    if (n === 0) return { value: 0, unit: 'days' };
    if (n % 365 === 0) return { value: n / 365, unit: 'years' };
    if (n % 30 === 0) return { value: n / 30, unit: 'months' };
    return { value: n, unit: 'days' };
}

function displayToRotationDays(value, unit) {
    const v = parseInt(String(value), 10);
    if (!Number.isFinite(v) || v < 0) return NaN;
    const days = unit === 'years' ? v * 365 : unit === 'months' ? v * 30 : v;
    if (days > 3650) return NaN;
    return days;
}

async function fetchLoggerSettings() {
    if (!lastIsAdmin) return;
    try {
        const res = await fetch('/api/logger/settings');
        if (!res.ok) return;
        const data = await res.json();
        if (data.rotation_days == null) return;
        const disp = rotationDaysToDisplay(data.rotation_days);
        const valEl = document.getElementById('logger-retention-value');
        const unitEl = document.getElementById('logger-retention-unit');
        if (valEl) valEl.value = disp.value;
        if (unitEl) unitEl.value = disp.unit;
    } catch (e) {
        console.error('logger settings', e);
    }
}

async function saveLoggerSettings() {
    const status = document.getElementById('logger-settings-status');
    if (status) {
        status.textContent = 'Saving...';
        status.style.color = 'var(--text-muted)';
    }
    const valEl = document.getElementById('logger-retention-value');
    const unitEl = document.getElementById('logger-retention-unit');
    const unit = unitEl ? unitEl.value : 'days';
    const days = displayToRotationDays(valEl ? valEl.value : '', unit);
    if (!Number.isFinite(days)) {
        if (status) {
            status.textContent = 'Use a non-negative amount; total must not exceed 3650 days.';
            status.style.color = 'var(--error)';
        }
        return;
    }
    try {
        const res = await fetch('/api/logger/settings', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ rotation_days: days })
        });
        if (res.ok) {
            if (status) {
                status.textContent = 'Saved.';
                status.style.color = 'var(--success)';
                setTimeout(() => { status.textContent = ''; }, 3000);
            }
            await fetchLogCatalog();
        } else {
            const t = await res.text();
            if (status) {
                status.textContent = t || 'Save failed';
                status.style.color = 'var(--error)';
            }
        }
    } catch (e) {
        if (status) {
            status.textContent = 'Error: ' + e.message;
            status.style.color = 'var(--error)';
        }
    }
}

// LLM card state. The admin panel re-runs fetchAISettings on every status poll, so the form keeps
// what the admin is editing: the URL is only refilled while untouched, the model pick (aiPicked)
// wins over the active one until Save, and the model list is fetched once (or on Refresh).
let aiActiveModel = '';
let aiLoadedURL = null;
let aiPicked = null;
let aiModels = null;

async function fetchAISettings() {
    if (!lastIsAdmin) return;
    try {
        const res = await fetch('/api/ai/settings');
        if (!res.ok) return;
        const data = await res.json();
        const urlEl = document.getElementById('ai-lm-studio-url');
        if (urlEl && data.lm_studio_url != null && (aiLoadedURL === null || urlEl.value === aiLoadedURL)) {
            urlEl.value = data.lm_studio_url;
            aiLoadedURL = data.lm_studio_url;
        }
        aiActiveModel = data.model || '';
        if (aiModels === null) await fetchAIModels(false);
        else aiRenderModels();
    } catch (e) {
        console.error('ai settings', e);
    }
}

// fetchAIModels loads /api/ai/models for the URL in the form (saved or not).
async function fetchAIModels(announce) {
    const status = document.getElementById('ai-settings-status');
    const urlEl = document.getElementById('ai-lm-studio-url');
    const u = urlEl ? String(urlEl.value).trim() : '';
    try {
        const res = await fetch('/api/ai/models' + (u ? '?url=' + encodeURIComponent(u) : ''));
        if (!res.ok) throw new Error((await res.text()) || ('HTTP ' + res.status));
        aiModels = (await res.json()).models || [];
        if (announce && status) {
            status.textContent = aiModels.length + ' model(s) available.';
            status.style.color = 'var(--success)';
        }
    } catch (e) {
        aiModels = [];
        if (status) {
            status.textContent = 'Model list: ' + e.message;
            status.style.color = 'var(--error)';
        }
    }
    aiRenderModels();
}

// aiRenderModels rebuilds the <select>: ✓ marks the active model (matched case-insensitively, as
// LM Studio does); an active model the server doesn't list is still shown so it isn't lost.
function aiRenderModels() {
    const sel = document.getElementById('ai-model-select');
    if (!sel || aiModels === null) return;
    const same = (a, b) => String(a).toLowerCase() === String(b).toLowerCase();
    const ids = aiModels.slice();
    if (aiActiveModel && !ids.some(m => same(m, aiActiveModel))) ids.unshift(aiActiveModel);
    if (!ids.length) {
        const o = document.createElement('option');
        o.value = '';
        o.textContent = 'No models on the server';
        sel.replaceChildren(o);
        return;
    }
    sel.replaceChildren(...ids.map(m => {
        const o = document.createElement('option');
        o.value = m;
        const active = same(m, aiActiveModel);
        o.textContent = (active ? '✓ ' : '\u2003') + m + (active ? '  (active)' : '') + (aiModels.includes(m) ? '' : '  (not on server)');
        return o;
    }));
    const want = aiPicked ?? aiActiveModel;
    sel.value = ids.find(m => same(m, want)) || ids[0];
}

function aiModelPicked() {
    const sel = document.getElementById('ai-model-select');
    if (sel) aiPicked = sel.value;
}

async function saveAISettings() {
    const status = document.getElementById('ai-settings-status');
    if (status) {
        status.textContent = 'Saving...';
        status.style.color = 'var(--text-muted)';
    }
    const urlEl = document.getElementById('ai-lm-studio-url');
    const sel = document.getElementById('ai-model-select');
    const lmStudioURL = urlEl ? String(urlEl.value).trim() : '';
    const model = sel ? String(sel.value).trim() : '';
    if (!lmStudioURL || !model) {
        if (status) {
            status.textContent = 'API URL and a model are required.';
            status.style.color = 'var(--error)';
        }
        return;
    }
    try {
        const res = await fetch('/api/ai/settings', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ lm_studio_url: lmStudioURL, model })
        });
        if (res.ok) {
            aiActiveModel = model;
            aiLoadedURL = lmStudioURL;
            aiPicked = null;
            aiRenderModels();
            if (status) {
                status.textContent = 'Saved. Active model: ' + model;
                status.style.color = 'var(--success)';
                setTimeout(() => { status.textContent = ''; }, 3000);
            }
            await fetchStatus();
        } else {
            const t = await res.text();
            if (status) {
                status.textContent = t || 'Save failed';
                status.style.color = 'var(--error)';
            }
        }
    } catch (e) {
        if (status) {
            status.textContent = 'Error: ' + e.message;
            status.style.color = 'var(--error)';
        }
    }
}

async function saveWeatherSettings() {
    const status = document.getElementById('weather-settings-status');
    if (status) {
        status.textContent = 'Saving...';
        status.style.color = 'var(--text-muted)';
    }
    const el = document.getElementById('weather-refresh-minutes');
    const v = el ? parseInt(String(el.value), 10) : NaN;
    if (!Number.isFinite(v) || v < 1 || v > 10080) {
        if (status) {
            status.textContent = 'Use 1–10080 minutes.';
            status.style.color = 'var(--error)';
        }
        return;
    }
    try {
        const res = await fetch('/api/weather/settings', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ weather_refresh_minutes: v })
        });
        if (res.ok) {
            if (status) {
                status.textContent = 'Saved.';
                status.style.color = 'var(--success)';
                setTimeout(() => { status.textContent = ''; }, 3000);
            }
            await fetchStatus();
        } else {
            const t = await res.text();
            if (status) {
                status.textContent = t || 'Save failed';
                status.style.color = 'var(--error)';
            }
        }
    } catch (e) {
        if (status) {
            status.textContent = 'Error: ' + e.message;
            status.style.color = 'var(--error)';
        }
    }
}

// RSS SETTINGS
async function toggleRSSSettings() {
    const card = document.getElementById('rss-admin-settings');
    const isHidden = card.classList.contains('hidden');
    
    if (isHidden) {
        card.classList.remove('hidden');
        await fetchRSSSettings();
    } else {
        card.classList.add('hidden');
    }
}

function rssStatusAttrEsc(s) {
    return String(s == null ? '' : s)
        .replace(/&/g, '&amp;')
        .replace(/"/g, '&quot;')
        .replace(/</g, '&lt;');
}

function rssStatusBodyEsc(s) {
    return String(s == null ? '' : s)
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;');
}

function renderRssFeedStatusList(rows) {
    const ul = document.getElementById('rss-feed-status-list');
    if (!ul) return;
    if (!Array.isArray(rows) || rows.length === 0) {
        ul.innerHTML = '<li class="rss-feed-status-empty muted">No feeds configured.</li>';
        return;
    }
    ul.innerHTML = rows.map((row) => {
        const ok = !!row.ok;
        const title = ok ? 'success' : (row.error || 'error');
        const ledClass = ok ? 'rss-feed-led--ok' : 'rss-feed-led--err';
        const name = row.label || row.url || '';
        return `<li>
            <span class="rss-feed-led ${ledClass}" title="${rssStatusAttrEsc(title)}" role="img" aria-label="${rssStatusAttrEsc(title)}"></span>
            <span class="rss-feed-status-name">${rssStatusBodyEsc(name)}</span>
        </li>`;
    }).join('');
}

async function fetchRSSSettings() {
    try {
        const res = await fetch('/api/rss/settings');
        const data = await res.json();

        document.getElementById('rss-interval').value = data.interval_minutes;
        document.getElementById('rss-retention').value = data.retention_count;
        document.getElementById('rss-urls').value = (data.feed_urls || []).join('\n');
        const announce = document.getElementById('rss-announce-irc');
        if (announce) announce.checked = !!data.announce_to_irc;

        // Populate URL shortener dropdown
        const shortenerSelect = document.getElementById('rss-url-shortener');
        const availableShorteners = data.available_shorteners || [];
        const currentShortener = data.url_shortener || '';

        shortenerSelect.innerHTML = availableShorteners.map(s =>
            `<option value="${s}" ${s === currentShortener ? 'selected' : ''}>${s === 'self' ? 'self (private, this dashboard)' : (s || 'default (is.gd)')}</option>`
        ).join('');

        const sl = data.short_links || {};
        const slEn = document.getElementById('short-links-enabled');
        const slHttps = document.getElementById('short-links-https');
        const slEx = document.getElementById('short-links-example');
        if (slEn) slEn.checked = !!sl.enabled;
        if (slHttps) slHttps.checked = !!sl.https;
        const slExp = document.getElementById('short-links-expire');
        if (slExp) slExp.value = sl.expire_days || 90;
        if (slEx) slEx.textContent = data.short_link_example && data.short_link_example !== '/r/Ab3dE9x'
            ? 'Private links look like: ' + data.short_link_example
            : 'Set web.base_url in config.yaml to use the private shortener';

        renderRssFeedStatusList(data.feed_status);
    } catch (e) { console.error("Failed to fetch RSS settings", e); }
}

async function saveRSSSettings() {
    const status = document.getElementById('rss-settings-status');
    status.textContent = 'Saving...';
    status.style.color = 'var(--text-muted)';

    const interval = parseInt(document.getElementById('rss-interval').value);
    const retention = parseInt(document.getElementById('rss-retention').value);
    const urls = document.getElementById('rss-urls').value.split('\n').map(u => u.trim()).filter(u => u !== '');
    const announceEl = document.getElementById('rss-announce-irc');
    const announce_to_irc = announceEl ? announceEl.checked : true;
    const urlShortener = document.getElementById('rss-url-shortener').value;

    try {
        const res = await fetch('/api/rss/settings', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({
                interval_minutes: interval,
                retention_count: retention,
                feed_urls: urls,
                announce_to_irc,
                url_shortener: urlShortener,
                short_links: {
                    enabled: !!(document.getElementById('short-links-enabled') || {}).checked,
                    https: !!(document.getElementById('short-links-https') || {}).checked,
                    expire_days: parseInt((document.getElementById('short-links-expire') || {}).value) || 0
                }
            })
        });

        if (res.ok) {
            status.textContent = '✓ Settings saved and applied';
            status.style.color = 'var(--success)';
            setTimeout(() => { status.textContent = ''; }, 3000);
            fetchNews(1); // Refresh list in case retention reduced
            fetchRSSSettings();
        } else {
            status.textContent = '✕ Save failed';
            status.style.color = 'var(--error)';
        }
    } catch (e) {
        status.textContent = '✕ Error: ' + e.message;
        status.style.color = 'var(--error)';
    }
}

// Changelog
let changelogData = null;
let changelogSearchInput = '';
let changelogDebounceTimer = null;

async function loadChangelog() {
    const loadEl = document.getElementById('changelog-loading');
    const errEl = document.getElementById('changelog-error');
    const listEl = document.getElementById('changelog-list');

    if (!loadEl || !errEl || !listEl) return;

    errEl.classList.add('hidden');
    listEl.classList.add('hidden');
    loadEl.classList.remove('hidden');

    try {
        const res = await fetch('/api/changelog?limit=100');
        const data = await res.json();

        if (!data.commits || data.commits.length === 0) {
            errEl.textContent = 'No commits found';
            errEl.classList.remove('hidden');
            loadEl.classList.add('hidden');
            return;
        }

        changelogData = data.commits;
        renderChangelog(changelogData);
        loadEl.classList.add('hidden');
    } catch (e) {
        console.error('changelog fetch:', e);
        errEl.textContent = 'Failed to load changelog';
        errEl.classList.remove('hidden');
        loadEl.classList.add('hidden');
    }
}

function renderChangelog(commits) {
    const listEl = document.getElementById('changelog-list');
    if (!listEl) return;

    if (!commits || commits.length === 0) {
        listEl.innerHTML = '<p class="empty">No commits found</p>';
        listEl.classList.remove('hidden');
        return;
    }

    listEl.innerHTML = commits.map((commit) => {
        const shortId = commit.shortId || commit.id.substring(0, 7);
        return `
            <div class="changelog-row">
                <code class="mono">${financeEscapeHtml(shortId)}</code>
                <div>
                    <p class="changelog-row__msg">${financeEscapeHtml(commit.message)}</p>
                    <p class="cell-sub">${financeEscapeHtml(commit.author)} · ${financeEscapeHtml(new Date(commit.timestamp).toLocaleString())}</p>
                </div>
            </div>`;
    }).join('');

    listEl.classList.remove('hidden');
}

function debounceChangelogSearch() {
    if (changelogDebounceTimer) {
        clearTimeout(changelogDebounceTimer);
    }

    const searchEl = document.getElementById('changelog-search');
    if (!searchEl) return;

    changelogSearchInput = searchEl.value.toLowerCase().trim();

    changelogDebounceTimer = setTimeout(() => {
        if (!changelogData) return;

        let filtered = changelogData;
        if (changelogSearchInput) {
            filtered = changelogData.filter(c =>
                c.message.toLowerCase().includes(changelogSearchInput) ||
                c.author.toLowerCase().includes(changelogSearchInput) ||
                c.id.toLowerCase().includes(changelogSearchInput)
            );
        }

        renderChangelog(filtered);
    }, 200);
}

window.toggleRSSSettings = toggleRSSSettings;
window.saveRSSSettings = saveRSSSettings;
window.saveWeatherSettings = saveWeatherSettings;
window.saveLoggerSettings = saveLoggerSettings;
window.saveAISettings = saveAISettings;
window.loadChangelog = loadChangelog;
window.debounceChangelogSearch = debounceChangelogSearch;

// GitHub repo tracker
function githubEsc(s) {
    return String(s == null ? '' : s)
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;');
}

async function toggleGitHubSettings() {
    const card = document.getElementById('github-admin-settings');
    const isHidden = card.classList.contains('hidden');
    if (isHidden) {
        card.classList.remove('hidden');
        await fetchGitHubSettings();
    } else {
        card.classList.add('hidden');
    }
}

async function fetchGitHubSettings() {
    try {
        const res = await fetch('/api/github/settings');
        const data = await res.json();
        const enabledEl = document.getElementById('github-enabled');
        if (enabledEl) enabledEl.checked = !!data.enabled;
        const intervalEl = document.getElementById('github-interval');
        if (intervalEl) intervalEl.value = data.interval_minutes;
        const secretEl = document.getElementById('github-webhook-secret');
        if (secretEl) secretEl.value = data.webhook_secret || '';
    } catch (e) { console.error("Failed to fetch GitHub tracker settings", e); }
}

async function saveGitHubSettings() {
    const status = document.getElementById('github-settings-status');
    status.textContent = 'Saving...';
    status.style.color = 'var(--text-muted)';

    const enabled = document.getElementById('github-enabled').checked;
    const interval = parseInt(document.getElementById('github-interval').value);

    try {
        const res = await fetch('/api/github/settings', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ enabled, interval_minutes: interval, webhook_secret: document.getElementById('github-webhook-secret').value.trim() })
        });
        if (res.ok) {
            status.textContent = '✓ Settings saved and applied';
            status.style.color = 'var(--success)';
            setTimeout(() => { status.textContent = ''; }, 3000);
        } else {
            status.textContent = '✕ Save failed: ' + (await res.text());
            status.style.color = 'var(--error)';
        }
    } catch (e) {
        status.textContent = '✕ Error: ' + e.message;
        status.style.color = 'var(--error)';
    }
}

async function fetchGitHubRepos() {
    // Everyone gets the public feed; admins also get the full repo table (channels, tokens, errors).
    try {
        const res = await fetch('/api/github/public');
        if (res.ok) {
            const pub = await res.json();
            renderGitHubFeed(pub);
            if (!lastIsAdmin) renderGitHubRepoList(pub.repos || [], true);
        }
    } catch (e) { console.error("Failed to fetch GitHub activity", e); }
    if (!lastIsAdmin) return;
    try {
        const res = await fetch('/api/github/repos');
        if (!res.ok) return;
        const data = await res.json();
        renderGitHubRepoList(data.repos || []);
    } catch (e) { console.error("Failed to fetch GitHub repos", e); }
}

const githubKindLabels = { push: 'Push', pull_request: 'PR', release: 'Release', issues: 'Issue', create: 'Create', delete: 'Delete' };

function githubTimeAgo(iso) {
    const t = new Date(iso).getTime();
    if (!Number.isFinite(t)) return '';
    const m = Math.max(0, Math.round((Date.now() - t) / 60000));
    if (m < 60) return m + 'm ago';
    if (m < 1440) return Math.round(m / 60) + 'h ago';
    return Math.round(m / 1440) + 'd ago';
}

function renderGitHubFeed(pub) {
    const list = document.getElementById('github-feed');
    const state = document.getElementById('github-feed-state');
    if (!list) return;
    if (state) {
        state.textContent = pub.enabled ? 'monitoring' : 'paused';
        state.dataset.state = pub.enabled ? 'up' : 'down';
    }
    const events = pub.events || [];
    if (!events.length) {
        list.innerHTML = '<li class="gh-feed__empty">No announced activity yet for public repos.</li>';
        return;
    }
    list.innerHTML = events.map((e) => {
        const kind = githubKindLabels[e.kind] || e.kind;
        const repoUrl = 'https://github.com/' + encodeURI(e.repo);
        return `<li class="gh-feed__row">
            <span class="gh-feed__kind" data-kind="${githubEsc(e.kind)}">${githubEsc(kind)}</span>
            <div class="gh-feed__body">
                <div class="gh-feed__meta"><a href="${safeHref(repoUrl)}" target="_blank" rel="noopener noreferrer">${githubEsc(e.repo)}</a>${e.ref_id ? ` <span class="mono">${githubEsc(e.ref_id)}</span>` : ''} · <span title="${githubEsc(new Date(e.occurred_at).toLocaleString())}">${githubTimeAgo(e.occurred_at)}</span></div>
                <div class="gh-feed__msg">${githubEsc(e.message).replace(/https?:\/\/[^\s<"']+/g, (u) => `<a href="${u}" target="_blank" rel="noopener noreferrer">${u}</a>`)}</div>
            </div>
        </li>`;
    }).join('');
}

function renderGitHubRepoList(repos, publicView) {
    const tbody = document.getElementById('github-repo-list');
    if (!tbody) return;
    document.querySelectorAll('.gh-admin-col').forEach((el) => el.classList.toggle('hidden', !!publicView));
    if (!repos.length) {
        tbody.innerHTML = '<tr><td colspan="6" class="empty">No repos tracked yet.</td></tr>';
        return;
    }
    if (publicView) {
        tbody.innerHTML = repos.map((r) => {
            const fullName = `${r.owner}/${r.repo}`;
            const events = (r.event_types && r.event_types.length) ? r.event_types.join(', ') : 'all';
            return `<tr>
                <td>
                    <a href="${safeHref('https://github.com/' + encodeURI(fullName))}" target="_blank" rel="noopener noreferrer" class="plain-link strong">${githubEsc(fullName)}</a>
                    ${r.description ? `<div class="cell-sub">${githubEsc(r.description)}</div>` : ''}
                </td>
                <td>${githubEsc(events)}</td>
            </tr>`;
        }).join('');
        return;
    }
    const isAdmin = !document.getElementById('admin-github-settings-btn')?.classList.contains('hidden');
    tbody.innerHTML = repos.map((r) => {
        const fullName = `${r.owner}/${r.repo}`;
        const statusLed = r.webhook
            ? '<span class="mono small" title="events arrive by webhook, not polling">hook</span>'
            : r.ok
            ? '<span title="ok" class="text-success">●</span>'
            : `<span title="${githubEsc(r.error || 'not yet polled')}" class="text-error">●</span>`;
        const events = (r.event_types && r.event_types.length) ? r.event_types.join(', ') : 'all';
        const actions = isAdmin ? `
            <button class="btn btn-ghost btn-sm" onclick="editGitHubRepoPrompt('${githubEsc(r.owner)}','${githubEsc(r.repo)}')">Edit</button>
            <button class="btn btn-ghost btn-sm row-action--danger" onclick="deleteGitHubRepo('${githubEsc(r.owner)}','${githubEsc(r.repo)}')">Remove</button>
        ` : '';
        return `<tr>
            <td>
                <div class="strong">${githubEsc(fullName)}</div>
                ${r.cached_description ? `<div class="cell-sub">${githubEsc(r.cached_description)}</div>` : ''}
            </td>
            <td>${githubEsc((r.channels || []).join(', ') || '—')}</td>
            <td>${githubEsc(events)}</td>
            <td>${statusLed}</td>
            <td>${r.has_token ? 'private (PAT set)' : 'public'}</td>
            <td class="${isAdmin ? '' : 'hidden'} ta-r nowrap">${actions}</td>
        </tr>`;
    }).join('');
}

function githubSelectedEventTypes(prefix) {
    const types = [];
    if (document.getElementById(prefix + '-event-push')?.checked) types.push('push');
    if (document.getElementById(prefix + '-event-pr')?.checked) types.push('pull_request');
    if (document.getElementById(prefix + '-event-release')?.checked) types.push('release');
    // All three checked (the default) means "no filter" server-side; send [] rather than
    // the full list so a later addition to the event-type set doesn't require re-editing
    // every existing repo to pick up the new type.
    return types.length === 3 ? [] : types;
}

async function addGitHubRepo() {
    const status = document.getElementById('github-add-status');
    const owner = document.getElementById('github-new-owner').value.trim();
    const repo = document.getElementById('github-new-repo').value.trim();
    const channels = document.getElementById('github-new-channels').value.split(',').map(c => c.trim()).filter(c => c !== '');
    const token = document.getElementById('github-new-token').value;
    const event_types = githubSelectedEventTypes('github-new');

    if (!owner || !repo) {
        status.textContent = '✕ Owner and repo are required';
        status.style.color = 'var(--error)';
        return;
    }

    status.textContent = 'Adding...';
    status.style.color = 'var(--text-muted)';
    try {
        const res = await fetch('/api/github/repos', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ owner, repo, channels, event_types, token, webhook: !!document.getElementById('github-new-webhook')?.checked })
        });
        if (res.ok) {
            status.textContent = '✓ Repo added';
            status.style.color = 'var(--success)';
            setTimeout(() => { status.textContent = ''; }, 3000);
            document.getElementById('github-new-owner').value = '';
            document.getElementById('github-new-repo').value = '';
            document.getElementById('github-new-channels').value = '';
            document.getElementById('github-new-token').value = '';
            fetchGitHubRepos();
        } else {
            status.textContent = '✕ ' + (await res.text());
            status.style.color = 'var(--error)';
        }
    } catch (e) {
        status.textContent = '✕ Error: ' + e.message;
        status.style.color = 'var(--error)';
    }
}

async function deleteGitHubRepo(owner, repo) {
    if (!confirm(`Stop tracking ${owner}/${repo}?`)) return;
    try {
        const res = await fetch('/api/github/repos?' + new URLSearchParams({ owner, repo }), { method: 'DELETE' });
        if (res.ok) fetchGitHubRepos();
        else alert('Failed to remove: ' + (await res.text()));
    } catch (e) { alert('Error: ' + e.message); }
}

// ponytail: a prompt()-based edit flow (channels/event-types/token) rather than an inline
// edit form — the add form above already covers the common "set it up once" case, and this
// keeps the diff small. Upgrade to an inline edit row if repo edits turn out to be frequent.
async function editGitHubRepoPrompt(owner, repo) {
    const channels = prompt(`Channels for ${owner}/${repo} (comma-separated network:#channel), blank = no change:`);
    if (channels === null) return;
    const token = prompt('New Personal Access Token (blank = keep existing, "-" = clear):');
    if (token === null) return;
    const mode = prompt('Delivery: "webhook" (GitHub pushes events; needs a webhook set up on the repo) or "poll", blank = no change:');
    if (mode === null) return;

    const body = { owner, repo };
    if (mode.trim() === 'webhook' || mode.trim() === 'poll') body.webhook = mode.trim() === 'webhook';
    if (channels.trim() !== '') {
        body.channels = channels.split(',').map(c => c.trim()).filter(c => c !== '');
    }
    if (token.trim() !== '') {
        body.token = token.trim() === '-' ? '' : token.trim();
    }

    try {
        const res = await fetch('/api/github/repos/edit', {
            method: 'PATCH',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(body)
        });
        if (res.ok) fetchGitHubRepos();
        else alert('Failed to update: ' + (await res.text()));
    } catch (e) { alert('Error: ' + e.message); }
}

function toggleGitHubWebhookHelp() {
    const el = document.getElementById('github-webhook-help');
    el.classList.toggle('hidden');
    if (!el.classList.contains('hidden')) {
        document.getElementById('github-webhook-url').textContent = location.origin + '/api/github/webhook';
        el.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
    }
}

function generateGitHubWebhookSecret() {
    const b = crypto.getRandomValues(new Uint8Array(24));
    document.getElementById('github-webhook-secret').value = Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
}

window.toggleGitHubWebhookHelp = toggleGitHubWebhookHelp;
window.generateGitHubWebhookSecret = generateGitHubWebhookSecret;
window.toggleGitHubSettings = toggleGitHubSettings;
window.saveGitHubSettings = saveGitHubSettings;
window.addGitHubRepo = addGitHubRepo;
window.deleteGitHubRepo = deleteGitHubRepo;
window.editGitHubRepoPrompt = editGitHubRepoPrompt;


// ---------------------------------------------------------------------------
// Channel Stats panel (data: /api/chanstats, rolled up server-side from IRC logs)
// ---------------------------------------------------------------------------
const csState = { days: 30, net: '', chan: '', charts: {}, bound: false };
const CS_WEEKDAYS = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
const CS_MODE_NAMES = { o: 'op', h: 'halfop', v: 'voice', a: 'admin', q: 'owner', b: 'ban' };

function csVar(name) { return getComputedStyle(document.documentElement).getPropertyValue(name).trim(); }
function csRgba(color, a) {
    let c = color.replace('#', '');
    if (c.length === 3) c = c.split('').map(x => x + x).join('');
    const n = parseInt(c, 16);
    return `rgba(${(n >> 16) & 255}, ${(n >> 8) & 255}, ${n & 255}, ${a})`;
}
function csFmt(n) { return Number(n || 0).toLocaleString(); }
function csEsc(t) { const d = document.createElement('div'); d.textContent = t == null ? '' : String(t); return d.innerHTML; }
function csHour(h) { return String(h).padStart(2, '0') + ':00'; }

function csTipShow(ev, html) {
    const tip = document.getElementById('cs-tip');
    tip.innerHTML = html;
    tip.classList.remove('hidden');
    const w = tip.offsetWidth, h = tip.offsetHeight;
    tip.style.left = Math.max(8, Math.min(window.innerWidth - w - 8, ev.clientX + 14)) + 'px';
    tip.style.top = Math.max(8, Math.min(window.innerHeight - h - 8, ev.clientY + 14)) + 'px';
}
function csTipHide() { document.getElementById('cs-tip').classList.add('hidden'); }

function initChanStats() {
    if (!csState.bound) {
        csState.bound = true;
        document.getElementById('cs-range').addEventListener('click', (e) => {
            const b = e.target.closest('button[data-days]');
            if (!b) return;
            csState.days = parseInt(b.dataset.days, 10);
            document.querySelectorAll('#cs-range button').forEach(x => x.classList.toggle('active', x === b));
            fetchChanStats();
        });
        document.getElementById('cs-channels').addEventListener('click', (e) => {
            const b = e.target.closest('.cs-chip');
            if (!b) return;
            csState.net = b.dataset.net || '';
            csState.chan = b.dataset.chan || '';
            fetchChanStats();
        });
    }
    fetchChanStats();
}

async function fetchChanStats() {
    const empty = document.getElementById('cs-empty');
    const body = document.getElementById('cs-body');
    try {
        const q = new URLSearchParams({ days: csState.days, network: csState.net, channel: csState.chan });
        const res = await fetch('/api/chanstats?' + q, { credentials: 'same-origin' });
        if (res.status === 401) { empty.textContent = 'Admin login required to view channel stats.'; empty.classList.remove('hidden'); body.classList.add('hidden'); return; }
        if (!res.ok) throw new Error(await res.text());
        renderChanStats(await res.json());
    } catch (err) {
        empty.textContent = 'Could not load channel stats: ' + err.message;
        empty.classList.remove('hidden');
        body.classList.add('hidden');
    }
}

function csChart(id, cfg) {
    if (csState.charts[id]) csState.charts[id].destroy();
    csState.charts[id] = new Chart(document.getElementById(id).getContext('2d'), cfg);
}

function renderChanStats(d) {
    const empty = document.getElementById('cs-empty');
    const body = document.getElementById('cs-body');
    const chans = d.channels || [];
    empty.textContent = 'No channel history yet. Rollups are built from logs/ on startup and refreshed every 10 minutes.';
    empty.classList.toggle('hidden', chans.length > 0);
    body.classList.toggle('hidden', chans.length === 0);

    // channel chips; drop a stale selection
    if ((csState.chan || csState.net) && !chans.some(c => c.network === csState.net && c.channel === csState.chan)) { csState.net = ''; csState.chan = ''; }
    const multiNet = new Set(chans.map(c => c.network)).size > 1;
    const total = chans.reduce((a, c) => a + c.msgs + c.actions, 0);
    document.getElementById('cs-channels').innerHTML =
        `<button type="button" class="cs-chip ${!csState.chan ? 'active' : ''}">All channels <small>${csFmt(total)}</small></button>` +
        chans.map(c => `<button type="button" class="cs-chip ${c.network === csState.net && c.channel === csState.chan ? 'active' : ''}" data-net="${csEsc(c.network)}" data-chan="${csEsc(c.channel)}" title="${csEsc(c.network)} — busiest ${csHour(c.peak_hour)}, ${csFmt(c.joins)} joins / ${csFmt(c.parts)} parts">${csEsc(c.channel)}${multiNet ? ` <small>${csEsc(c.network)}</small>` : ''} <small>${csFmt(c.msgs + c.actions)}</small></button>`).join('');
    if (!chans.length) return;

    const daily = d.daily || [];
    const sum = (k) => daily.reduce((a, x) => a + x[k], 0);
    const msgs = sum('msgs'), actions = sum('actions');
    const hourTotal = d.hours.reduce((a, b) => a + b, 0);
    const peakH = d.hours.indexOf(Math.max(...d.hours));
    const bestDay = daily.reduce((b, x) => (x.msgs + x.actions > b.msgs + b.actions ? x : b), daily[0] || { day: '', msgs: 0, actions: 0 });
    const bestWd = bestDay.day ? CS_WEEKDAYS[new Date(bestDay.day + 'T12:00:00').getDay()] : '';
    const cmdTotal = (d.cmds || []).reduce((a, c) => a + c.count, 0);
    const modeTotal = Object.values(d.modes || {}).reduce((a, b) => a + b, 0);
    const activeDays = daily.filter(x => x.msgs + x.actions > 0).length;
    const kpi = (l, v, s) => `<div class="cs-kpi"><div class="cs-kpi__label">${l}</div><div class="cs-kpi__value">${v}</div><div class="cs-kpi__sub">${s}</div></div>`;
    document.getElementById('cs-kpis').innerHTML = [
        kpi('Messages', csFmt(msgs), `${csFmt(actions)} actions`),
        kpi('Avg / day', csFmt(Math.round((msgs + actions) / Math.max(csState.days, 1))), `${activeDays} active of ${csState.days} days`),
        kpi('Busiest hour', hourTotal ? csHour(peakH) : '—', hourTotal ? `${(100 * d.hours[peakH] / hourTotal).toFixed(1)}% of activity` : 'no data'),
        kpi('Best day', csFmt(bestDay.msgs + bestDay.actions), bestDay.day ? `${bestWd} ${bestDay.day}` : '—'),
        kpi('Joins / parts', `${csFmt(sum('joins'))} / ${csFmt(sum('parts'))}`, 'membership churn'),
        kpi('Commands', csFmt(cmdTotal), 'bot commands used'),
        kpi('Mode changes', csFmt(modeTotal), 'ops, voices, bans…'),
        kpi('Topic changes', csFmt(sum('topics')), 'in range'),
    ].join('');

    const primary = csVar('--primary') || '#38bdf8', accent = csVar('--accent') || '#c084fc';
    const grid = csVar('--chart-grid') || 'rgba(255,255,255,0.06)', tick = csVar('--chart-tick') || '#94a3b8';
    const baseScales = { y: { beginAtZero: true, grid: { color: grid }, ticks: { color: tick, precision: 0 } }, x: { grid: { display: false }, ticks: { color: tick } } };

    // busy hours
    const hmax = Math.max(1, ...d.hours);
    csChart('cs-hours', {
        type: 'bar',
        data: { labels: d.hours.map((_, h) => String(h).padStart(2, '0')), datasets: [{ data: d.hours, borderRadius: 4, backgroundColor: d.hours.map(v => csRgba(v / hmax > 0.6 ? accent : primary, 0.25 + 0.75 * v / hmax)) }] },
        options: {
            responsive: true, maintainAspectRatio: false, scales: baseScales,
            plugins: {
                legend: { display: false },
                tooltip: {
                    callbacks: {
                        title: (i) => `${csHour(i[0].dataIndex)} – ${csHour((i[0].dataIndex + 1) % 24)}`,
                        label: (i) => `${csFmt(i.raw)} messages`,
                        afterLabel: (i) => hourTotal ? `${(100 * i.raw / hourTotal).toFixed(1)}% of activity · ${(i.raw / (hourTotal / 24)).toFixed(1)}× the hourly average` : '',
                    },
                },
            },
        },
    });

    // weekday x hour heatmap (Mon..Sun)
    const order = [1, 2, 3, 4, 5, 6, 0];
    const hm = Math.max(1, ...d.heat.flat());
    let html = '<div></div>' + Array.from({ length: 24 }, (_, h) => `<div class="cs-heat__hour">${h}</div>`).join('');
    order.forEach(wd => {
        html += `<div>${CS_WEEKDAYS[wd]}</div>`;
        d.heat[wd].forEach((v, h) => {
            const bg = v ? csRgba(primary, 0.15 + 0.85 * v / hm) : 'var(--surface-ghost)';
            html += `<div class="cs-heat__cell" data-tip="&lt;b&gt;${CS_WEEKDAYS[wd]} ${csHour(h)}&lt;/b&gt;&lt;br&gt;${csFmt(v)} messages" style="background:${bg}"></div>`;
        });
    });
    const heat = document.getElementById('cs-heat');
    heat.innerHTML = html;
    heat.onmouseover = (e) => { const c = e.target.closest('.cs-heat__cell'); if (c) csTipShow(e, c.dataset.tip.replace(/&lt;/g, '<').replace(/&gt;/g, '>')); };
    heat.onmousemove = (e) => { if (e.target.closest('.cs-heat__cell')) csTipShow(e, document.getElementById('cs-tip').innerHTML); };
    heat.onmouseleave = csTipHide;

    // daily trend
    csChart('cs-daily', {
        type: 'line',
        data: {
            labels: daily.map(x => x.day.slice(5)),
            datasets: [
                { label: 'Messages', data: daily.map(x => x.msgs + x.actions), borderColor: primary, backgroundColor: csRgba(primary, 0.15), fill: true, tension: 0.35, pointRadius: daily.length > 60 ? 0 : 3, pointHoverRadius: 5 },
                { label: 'Joins', data: daily.map(x => x.joins), borderColor: accent, borderDash: [4, 4], borderWidth: 1.5, tension: 0.35, pointRadius: 0, pointHoverRadius: 4 },
            ],
        },
        options: {
            responsive: true, maintainAspectRatio: false, interaction: { mode: 'index', intersect: false }, scales: baseScales,
            plugins: {
                legend: { labels: { color: tick, usePointStyle: true, boxWidth: 8 } },
                tooltip: {
                    callbacks: {
                        title: (i) => { const x = daily[i[0].dataIndex]; return `${CS_WEEKDAYS[new Date(x.day + 'T12:00:00').getDay()]} ${x.day}`; },
                        afterBody: (i) => { const x = daily[i[0].dataIndex]; return [`${csFmt(x.msgs)} msgs · ${csFmt(x.actions)} actions`, `${csFmt(x.parts)} parts · ${csFmt(x.topics)} topic changes`]; },
                    },
                },
            },
        },
    });

    const hbar = (id, list, color, unit) => {
        csChart(id, {
            type: 'bar',
            data: { labels: list.map(x => x.name), datasets: [{ data: list.map(x => x.count), backgroundColor: csRgba(color, 0.7), borderRadius: 4 }] },
            options: {
                indexAxis: 'y', responsive: true, maintainAspectRatio: false,
                scales: { x: { beginAtZero: true, grid: { color: grid }, ticks: { color: tick, precision: 0 } }, y: { grid: { display: false }, ticks: { color: tick } } },
                plugins: { legend: { display: false }, tooltip: { callbacks: { label: (i) => `${csFmt(i.raw)} ${unit}` } } },
            },
        });
    };
    hbar('cs-nicks', d.nicks || [], primary, 'messages');
    hbar('cs-cmds', d.cmds || [], accent, 'uses');

    // modes
    const modes = Object.entries(d.modes || {}).sort((a, b) => b[1] - a[1]);
    document.getElementById('cs-modes').innerHTML = modes.length
        ? modes.map(([m, n]) => `<div class="cs-mode ${m[0] === '+' ? 'cs-mode--plus' : 'cs-mode--minus'}"><span>${csEsc(m)} ${CS_MODE_NAMES[m[1]] || ''}</span><b>${csFmt(n)}</b></div>`).join('') +
          ((d.mode_by || []).length ? `<div class="cs-modeby">Most active: ${d.mode_by.map(x => `${csEsc(x.name)} (${csFmt(x.count)})`).join(' · ')}</div>` : '')
        : '<p class="cs-none">No mode changes recorded in this range (mode logging started with this feature; older logs have none).</p>';

    // topics
    document.getElementById('cs-topics').innerHTML = (d.topics || []).length
        ? d.topics.map(t => `<div class="cs-topic">${csEsc(t.text)}<small>${csEsc(t.nick)} · ${csEsc(t.day)} ${csEsc(t.time)}</small></div>`).join('')
        : '<p class="cs-none">No topic changes recorded in this range.</p>';
}


// --- Network authentication panel: NickServ register/identify + client certificate ---
function ircAuthNetwork() {
    const el = document.getElementById('irc-auth-network');
    return el ? el.value : '';
}

function ircAuthPopulate() {
    ircAuthRender();
}

function ircAuthRender() {
    const info = document.getElementById('irc-auth-info');
    if (!info) return;
    const n = lastIRCNetworks.find((x) => x.name === ircAuthNetwork());
    if (!n) { info.textContent = ''; return; }
    const parts = [
        'Saved NickServ password: ' + (n.has_nickserv_password ? 'yes' + (n.sasl_enabled ? '' : ' (identifies automatically on connect)') : 'no'),
        'Server-side account registration: ' + (n.account_registration ? 'available' : n.connected ? 'not offered' : 'unknown while offline'),
        'Client certificate: ' + (n.cert_fingerprint ? 'SHA-256 ' + n.cert_fingerprint : 'none'),
    ];
    info.textContent = parts.join('\n');
}

async function ircAuthPost(url, body, busyMsg) {
    const out = document.getElementById('irc-auth-replies');
    if (out) out.textContent = busyMsg;
    try {
        const res = await fetch(url, {
            method: 'POST',
            credentials: 'same-origin',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(body),
        });
        if (!res.ok) {
            if (out) out.textContent = 'Error: ' + ((await res.text()) || res.status);
            return null;
        }
        return await res.json();
    } catch (e) {
        if (out) out.textContent = 'Error: ' + String(e);
        return null;
    }
}

async function ircNickServ(action) {
    const network = ircAuthNetwork();
    if (!network) return;
    const pwEl = document.getElementById('irc-auth-password');
    const emailEl = document.getElementById('irc-auth-email');
    const saveEl = document.getElementById('irc-auth-save');
    if (action === 'clear' && !confirm('Forget the stored NickServ password for ' + network + '?')) return;
    const data = await ircAuthPost('/api/irc/networks/nickserv', {
        network, action,
        password: pwEl ? pwEl.value : '',
        email: emailEl ? emailEl.value.trim() : '',
        code: (document.getElementById('irc-auth-code') || {}).value || '',
        method: (document.getElementById('irc-auth-method') || {}).value || '',
        save: saveEl ? saveEl.checked : false,
    }, action === 'register' || action === 'identify' || action === 'verify' ? 'Sent, waiting for the server’s reply…' : 'Saving…');
    if (!data) return;
    const out = document.getElementById('irc-auth-replies');
    if (out) out.textContent = data.replies && data.replies.length ? data.replies.join('\n') : (action === 'register' || action === 'identify' ? '(no reply — network may have neither NickServ nor account registration; use SASL with an existing account)' : 'Done.');
    if (pwEl) pwEl.value = '';
    await fetchIRCNetworks();
    // A successful register switches the network to SASL server-side; reflect it in the open
    // form so a later "Save changes" doesn't turn it back off.
    const fresh = lastIRCNetworks.find((x) => x.name === network);
    if (fresh && editingIRCNetwork === network) {
        document.getElementById('irc-net-login').value = !fresh.sasl_enabled ? 'none' : fresh.sasl_mechanism === 'external' ? 'external' : 'plain';
        document.getElementById('irc-net-sasl-username').value = fresh.sasl_username || '';
        ircNetLoginChanged();
    }
    ircAuthRender();
}

async function ircCert(action) {
    const network = ircAuthNetwork();
    if (!network) return;
    if (action === 'delete' && !confirm('Remove the client certificate for ' + network + '?')) return;
    const pemEl = document.getElementById('irc-auth-pem');
    const data = await ircAuthPost('/api/irc/networks/cert', { network, action, pem: pemEl ? pemEl.value : '' }, 'Working…');
    if (!data) return;
    const out = document.getElementById('irc-auth-replies');
    if (out) out.textContent = data.fingerprint ? 'Certificate set. SHA-256 fingerprint: ' + data.fingerprint : 'Done.';
    if (pemEl) pemEl.value = '';
    await fetchIRCNetworks();
    ircAuthRender();
}


// Reddit (admin panel): followed subreddits and the channels each one is announced in.
let redditTargets = [];

async function toggleReddit() {
    try {
        const res = await fetch('/api/reddit/toggle', { method: 'POST' });
        if (!res.ok) throw new Error(await res.text());
        setFeatureSwitch('reddit', !!(await res.json()).reddit_enabled);
    } catch (e) { console.error('Failed to toggle Reddit', e); }
}

// redditChannelBoxes renders one checkbox per channel: every configured channel plus any
// target already saved for this sub (so a channel missing from the network list stays visible).
function redditChannelBoxes(selected, sub) {
    const all = [...redditTargets];
    (selected || []).forEach((c) => { if (!all.some((t) => t.toLowerCase() === c.toLowerCase())) all.push(c); });
    if (!all.length) return '<span class="muted small">No channels configured.</span>';
    const on = new Set((selected || []).map((c) => c.toLowerCase()));
    const handler = sub == null ? '' : ` onchange="saveRedditChannels('${jsq(sub)}', this)"`;
    return all.map((c) => `<label class="check check--inline"><input type="checkbox" value="${financeEscapeHtml(c)}"${on.has(c.toLowerCase()) ? ' checked' : ''}${handler}> ${financeEscapeHtml(c)}</label>`).join(' ');
}

function redditChecked(container) {
    return Array.from(container.querySelectorAll('input[type=checkbox]:checked')).map((el) => el.value);
}

async function fetchReddit() {
    try {
        const res = await fetch('/api/reddit');
        if (!res.ok) return;
        const data = await res.json();
        redditTargets = data.targets || [];
        document.getElementById('reddit-enabled').checked = !!data.enabled;
        document.getElementById('reddit-interval').value = data.interval_minutes;
        const newBox = document.getElementById('reddit-new-channels');
        newBox.innerHTML = redditChannelBoxes(redditChecked(newBox), null);
        renderRedditSubs(data.subreddits || [], data.status || []);
    } catch (e) { console.error('Failed to fetch Reddit settings', e); }
}

function renderRedditSubs(subs, status) {
    const tbody = document.getElementById('reddit-sub-list');
    if (!subs.length) {
        tbody.innerHTML = '<tr><td colspan="5" class="empty">No subreddits followed yet.</td></tr>';
        return;
    }
    const st = {};
    status.forEach((x) => { st[x.name.toLowerCase()] = x; });
    tbody.innerHTML = subs.map((r) => {
        const s = st[r.name.toLowerCase()] || {};
        const led = s.ok
            ? `<span title="${financeEscapeHtml(s.last_polled_at ? 'polled ' + new Date(s.last_polled_at).toLocaleString() : 'ok')}" class="text-success">●</span>`
            : `<span title="${financeEscapeHtml(s.error || 'not yet polled')}" class="text-error">●</span> <span class="muted small">${financeEscapeHtml(s.error || 'not yet polled')}</span>`;
        return `<tr>
            <td><a href="${safeHref('https://www.reddit.com/r/' + encodeURIComponent(r.name) + '/new/')}" target="_blank" rel="noopener noreferrer" class="plain-link strong">r/${financeEscapeHtml(r.name)}</a></td>
            <td>${redditChannelBoxes(r.channels, r.name)}</td>
            <td><input type="checkbox" aria-label="Allow NSFW"${r.nsfw ? ' checked' : ''} onchange="saveRedditNSFW('${jsq(r.name)}', this)"></td>
            <td>${led}</td>
            <td class="ta-r"><button class="btn btn-ghost btn-sm row-action--danger" onclick="deleteRedditSub('${jsq(r.name)}')">Remove</button></td>
        </tr>`;
    }).join('');
}

async function redditRequest(method, url, body) {
    const res = await fetch(url, { method, headers: { 'Content-Type': 'application/json' }, body: body ? JSON.stringify(body) : undefined });
    if (!res.ok) throw new Error(await res.text());
}

async function saveRedditSettings() {
    const status = document.getElementById('reddit-settings-status');
    try {
        await redditRequest('POST', '/api/reddit', {
            enabled: document.getElementById('reddit-enabled').checked,
            interval_minutes: parseInt(document.getElementById('reddit-interval').value, 10) || 0,
        });
        status.textContent = '✓ Saved and applied';
        status.style.color = 'var(--success)';
        fetchStatus();
    } catch (e) {
        status.textContent = '✕ ' + e.message;
        status.style.color = 'var(--error)';
    }
}

async function addRedditSub() {
    const status = document.getElementById('reddit-add-status');
    const nameEl = document.getElementById('reddit-new-name');
    const name = nameEl.value.trim();
    if (!name) return;
    status.textContent = 'Adding...';
    status.style.color = 'var(--text-muted)';
    try {
        await redditRequest('POST', '/api/reddit/subs', {
            name,
            channels: redditChecked(document.getElementById('reddit-new-channels')),
            nsfw: document.getElementById('reddit-new-nsfw').checked,
        });
        status.textContent = '✓ Following';
        status.style.color = 'var(--success)';
        nameEl.value = '';
        document.getElementById('reddit-new-nsfw').checked = false;
        document.querySelectorAll('#reddit-new-channels input').forEach((el) => { el.checked = false; });
        fetchReddit();
    } catch (e) {
        status.textContent = '✕ ' + e.message;
        status.style.color = 'var(--error)';
    }
}

async function saveRedditChannels(name, box) {
    name = decodeURIComponent(name);
    try {
        await redditRequest('PATCH', '/api/reddit/subs', { name, channels: redditChecked(box.closest('td')) });
    } catch (e) {
        alert('Failed to update: ' + e.message);
        fetchReddit();
    }
}

async function saveRedditNSFW(name, box) {
    name = decodeURIComponent(name);
    try {
        await redditRequest('PATCH', '/api/reddit/subs', { name, nsfw: box.checked });
    } catch (e) {
        alert('Failed to update: ' + e.message);
        fetchReddit();
    }
}

async function deleteRedditSub(name) {
    name = decodeURIComponent(name);
    if (!confirm(`Stop following r/${name}?`)) return;
    try {
        await redditRequest('DELETE', '/api/reddit/subs?' + new URLSearchParams({ name }));
        fetchReddit();
    } catch (e) { alert('Failed to remove: ' + e.message); }
}

// LurkQuest (admin panel): the channels it runs in, and one realm at a time with its heroes.
let lurkRows = []; // channel table: {network, channel, game}
let lurkHeroes = []; // heroes of the realm shown
let lurkEditing = null; // the hero in the edit form, as it was when opened

// Number columns of the channel table. In the config 0 means "default" and -1 "off"; the inputs
// show the real value, so there 0 is off.
const lurkFields = [
    ['speed', 'Speed in percent', 1, 10000],
    ['penalty', 'Penalty in percent', 0, 1000],
    ['events', 'Events in percent', 0, 1000],
    ['board_hours', 'Hours between scoreboards', 0, 168],
];

function lurkSetStatus(id, msg, isErr) {
    const el = document.getElementById(id);
    el.textContent = msg || '';
    el.style.color = isErr ? 'var(--error)' : 'var(--text-muted)';
}

function lurkSpan(seconds) {
    const s = Math.max(0, Math.floor(seconds));
    if (s >= 86400) return `${Math.floor(s / 86400)}d ${Math.floor(s % 86400 / 3600)}h`;
    if (s >= 3600) return `${Math.floor(s / 3600)}h ${Math.floor(s % 3600 / 60)}m`;
    if (s >= 60) return `${Math.floor(s / 60)}m ${s % 60}s`;
    return s + 's';
}

async function fetchLurkQuest() {
    try {
        const res = await fetch('/api/games');
        if (!res.ok) throw new Error(await res.text());
        renderLurkChannels(await res.json());
        lurkSetStatus('lurk-channel-status', '');
        await fetchLurkRealm();
    } catch (e) {
        lurkSetStatus('lurk-channel-status', e.message, true);
    }
}

// One row per configured channel plus any other game channel, for all networks. A row that was never
// switched on is not saved; one that was keeps its settings while off (paused).
function renderLurkChannels(data) {
    const esc = financeEscapeHtml;
    const defs = data.defaults || {};
    const nets = data.networks || [];
    lurkRows = nets.flatMap((n) => {
        const rows = n.known.map((c) => ({ network: n.name, channel: c }));
        n.games.forEach((g) => {
            const row = rows.find((r) => r.channel.toLowerCase() === g.channel.toLowerCase());
            if (row) row.game = g; else rows.push({ network: n.name, channel: g.channel, game: g });
        });
        return rows;
    });
    document.getElementById('lurk-channel-list').innerHTML = !lurkRows.length ? '<tr><td colspan="7" class="empty">No channels configured.</td></tr>' : lurkRows.map((r, i) => {
        const g = r.game;
        const what = esc(r.channel + ' on ' + r.network);
        const save = `onchange="if (document.getElementById('lurk-on-${i}').checked) saveLurkChannels(lurkRows[${i}].network)"`;
        const nums = lurkFields.map(([f, label, min, max]) => {
            const v = g && g[f] ? Math.max(g[f], 0) : defs[f];
            return `<td><input type="number" id="lurk-${f}-${i}" min="${min}" max="${max}" value="${v}" class="input input--num" ${save} aria-label="${label}, ${what}"></td>`;
        }).join('');
        return `<tr>
            <td><span class="strong">${esc(r.channel)}</span> <span class="field-hint">${esc(r.network)}</span></td>
            <td><input type="checkbox" id="lurk-on-${i}" ${g && !g.paused ? 'checked' : ''} onchange="saveLurkChannels(lurkRows[${i}].network)" aria-label="Play in ${what}"></td>
            ${nums}
            <td><input type="checkbox" id="lurk-own-${i}" ${g && g.guest ? '' : 'checked'} ${save} aria-label="Full control of ${what}"></td>
        </tr>`;
    }).join('');

    const keep = (id, html) => {
        const sel = document.getElementById(id);
        const cur = sel.value;
        sel.innerHTML = html;
        if ([...sel.options].some((o) => o.value === cur)) sel.value = cur;
    };
    keep('lurk-add-network', nets.map((n) => `<option value="${esc(n.name)}">${esc(n.name)}</option>`).join(''));
    keep('lurk-event', (data.events || []).map((e) => `<option value="${esc(e)}">${esc(e)}</option>`).join(''));
    // A channel name has no spaces, a network name may: split at the last one.
    keep('lurk-realm', lurkRows.filter((r) => r.game).map((r) =>
        `<option value="${esc(r.network + ' ' + r.channel)}">${esc(r.channel)} on ${esc(r.network)}${r.game.paused ? ' (off)' : ''}</option>`).join(''));
}

async function saveLurkChannels(network, extra) {
    const games = [];
    lurkRows.forEach((r, i) => {
        if (r.network !== network) return;
        const on = document.getElementById('lurk-on-' + i).checked;
        if (!on && !r.game) return;
        const g = { channel: r.channel, paused: !on, guest: !document.getElementById('lurk-own-' + i).checked };
        lurkFields.forEach(([f]) => {
            const v = parseInt(document.getElementById(`lurk-${f}-${i}`).value, 10);
            g[f] = Number.isNaN(v) ? 0 : v || -1; // empty = default, 0 = off
        });
        games.push(g);
    });
    if (extra) games.push(extra);
    let msg = 'Saved to config and applied.';
    let failed = false;
    try {
        await redditRequest('PUT', '/api/games', { network, games });
    } catch (e) {
        msg = e.message;
        failed = true;
    }
    await fetchLurkQuest(); // also after a refusal: show what is really saved
    lurkSetStatus('lurk-channel-status', msg, failed);
}

function addLurkChannel() {
    const input = document.getElementById('lurk-add-channel');
    const channel = input.value.trim();
    if (!channel) return lurkSetStatus('lurk-channel-status', 'Enter a channel.', true);
    input.value = '';
    saveLurkChannels(document.getElementById('lurk-add-network').value, { channel });
}

function lurkSelected() {
    const v = document.getElementById('lurk-realm').value;
    const i = v.lastIndexOf(' ');
    return i < 0 ? null : { network: v.slice(0, i), channel: v.slice(i + 1) };
}

async function fetchLurkRealm() {
    const sel = lurkSelected();
    document.getElementById('lurk-realm-body').classList.toggle('hidden', !sel);
    if (!sel) return lurkSetStatus('lurk-status', 'No games yet: switch one on below.');
    try {
        const res = await fetch('/api/games/realm?' + new URLSearchParams(sel));
        if (!res.ok) throw new Error(await res.text());
        const data = await res.json();
        const now = lurkSelected(); // another realm was picked meanwhile: its own answer is coming
        if (now && now.network === sel.network && now.channel === sel.channel) renderLurkRealm(data);
    } catch (e) {
        lurkSetStatus('lurk-status', e.message, true);
    }
}

function renderLurkRealm(d) {
    const esc = financeEscapeHtml;
    const set = (id, value, sub) => {
        document.getElementById(id).textContent = value;
        document.getElementById(id + '-sub').textContent = sub;
    };
    const sum = (f) => lurkHeroes.reduce((n, h) => n + h[f], 0);
    lurkHeroes = d.heroes;
    const lead = lurkHeroes[0];
    set('lurk-heroes', lurkHeroes.length, `${lurkHeroes.filter((h) => h.as).length} lurking now`);
    set('lurk-leader', lead ? lead.nick : '--', lead ? `the ${lead.class}, level ${lead.level}` : 'Nobody has joined yet');
    set('lurk-time', lurkSpan(sum('lurked')), `${sum('wins')} fights won, ${lurkSpan(sum('fines'))} in fines`);
    set('lurk-quest', d.quest ? lurkSpan(d.quest_left) : 'None', d.quest ? `left for ${d.questers} to ${d.quest}` : 'Needs two online heroes of level 5');
    lurkSetStatus('lurk-status', !d.running ? 'On hold: the game is off or the bot is not in the channel. Heroes and quest carry on when it is back.' : d.no_ops ? 'The bot is not an operator here: topic, modes and voices are on hold, and in a moderated channel nobody hears it.' : '', d.running && d.no_ops);

    document.getElementById('lurk-hero-list').innerHTML = !lurkHeroes.length ? '<tr><td colspan="12" class="empty">No heroes yet. Players join with !lurk join &lt;class&gt;.</td></tr>' : lurkHeroes.map((h, i) => `<tr>
        <td class="ta-r">${i + 1}</td>
        <td><span class="lurk-dot" data-on="${h.as ? 1 : 0}" title="${h.as ? 'Lurking' : 'Offline'}"></span><span class="strong">${esc(h.nick)}</span> <span class="field-hint">the ${esc(h.class)}${h.as && h.as.toLowerCase() !== h.nick.toLowerCase() ? ', now as ' + esc(h.as) : ''}</span></td>
        <td class="ta-r">${h.level}</td>
        <td class="nowrap"><progress class="lurk-bar" max="100" value="${h.progress}" aria-label="Progress of ${esc(h.nick)}"></progress> ${lurkSpan(h.next)}</td>
        <td class="ta-r" title="${esc(h.items.join(', '))}">${h.gear}</td>
        <td class="ta-r" title="${esc(h.badges.join(', '))}">${h.badges.length}</td>
        <td class="ta-r nowrap">${h.wins} / ${h.losses}</td>
        <td class="ta-r nowrap">${lurkSpan(h.lurked)}</td>
        <td class="ta-r nowrap">${lurkSpan(h.fines)}</td>
        <td>${esc(h.side)}</td>
        <td class="nowrap">${h.as ? 'now' : githubTimeAgo(h.seen * 1000)}</td>
        <td class="ta-r"><button type="button" class="btn btn-ghost btn-sm" onclick="lurkEdit(${i})" aria-label="Edit ${esc(h.nick)}">Edit</button></td>
    </tr>`).join('');

    document.getElementById('lurk-news').innerHTML = d.news.slice().reverse().map((n) =>
        `<li><time class="mono">${new Date(n.at * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}</time> ${esc(n.text)}</li>`).join('') || '<li class="empty">Nothing has happened since the bot started.</li>';
}

// lurkAction changes the realm shown and redraws it; it reports whether that worked.
async function lurkAction(body, done, statusId = 'lurk-status') {
    const sel = lurkSelected();
    if (!sel) return false;
    try {
        await redditRequest('POST', '/api/games/realm', { ...sel, ...body });
    } catch (e) {
        lurkSetStatus(statusId, e.message, true);
        return false;
    }
    await fetchLurkRealm();
    lurkSetStatus('lurk-status', done);
    return true;
}

function lurkReset() {
    const sel = lurkSelected();
    if (!sel || !confirm(`Delete all heroes of ${sel.channel} on ${sel.network} and start over? This can't be undone.`)) return;
    lurkEditCancel();
    lurkAction({ action: 'reset' }, 'The realm starts over.');
}

function lurkEdit(i) {
    const h = lurkHeroes[i];
    lurkEditing = { ...h, minutes: String(Math.round(h.next / 6) / 10) };
    document.getElementById('lurk-edit-name').textContent = h.nick;
    document.getElementById('lurk-edit-host').textContent = h.host ? `${h.as ? 'Playing as ' + h.as : 'Last seen'} from ${h.host}.` : '';
    document.getElementById('lurk-edit-gear').textContent = h.items.length ? 'Wears ' + h.items.join(', ') + '.' : 'Wears nothing yet.';
    document.getElementById('lurk-edit-badges').textContent = h.badges.length ? 'Badges: ' + h.badges.join(', ') + '.' : 'No badges yet.';
    ['nick', 'account', 'class', 'side', 'level'].forEach((f) => { document.getElementById('lurk-edit-' + f).value = h[f]; });
    document.getElementById('lurk-edit-next').value = lurkEditing.minutes;
    lurkSetStatus('lurk-edit-status', '');
    const form = document.getElementById('lurk-edit');
    form.classList.remove('hidden');
    form.scrollIntoView({ block: 'nearest' });
    document.getElementById('lurk-edit-nick').focus();
}

function lurkEditCancel() {
    lurkEditing = null;
    document.getElementById('lurk-edit').classList.add('hidden');
}

async function lurkEditSave(ev) {
    ev.preventDefault();
    if (!lurkEditing) return;
    const val = (f) => document.getElementById('lurk-edit-' + f).value.trim();
    const hero = { nick: val('nick'), account: val('account'), class: val('class'), side: val('side'), level: parseInt(val('level'), 10) };
    // The clock runs on while the form is open: only send it when it was changed.
    if (val('next') !== lurkEditing.minutes) hero.next = parseFloat(val('next')) * 60;
    if (await lurkAction({ action: 'edit', nick: lurkEditing.nick, hero }, `${hero.nick} saved.`, 'lurk-edit-status')) lurkEditCancel();
}

async function lurkDelete() {
    if (!lurkEditing || !confirm(`Delete the hero ${lurkEditing.nick}? This can't be undone.`)) return;
    if (await lurkAction({ action: 'del', nick: lurkEditing.nick }, `${lurkEditing.nick} deleted.`, 'lurk-edit-status')) lurkEditCancel();
}

setInterval(() => {
    if (window.location.hash === '#lurkquest' && !document.hidden) fetchLurkRealm();
}, 10000);
