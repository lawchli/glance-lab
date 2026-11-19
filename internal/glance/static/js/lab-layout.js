const STORAGE_KEY_BASE = "lab-layout-v2";
const LEGACY_STORAGE_KEY_BASE = "lab-layout-v1";
const CATS_STORAGE_KEY_BASE = "lab-cats";
const ALL_SECTIONS = ["hw", "sessions", "portal", "lab"];

const DRAG_THRESHOLD_PX = 6;
const TOUCH_SCROLL_CANCEL_PX = 8;
const TOUCH_LONG_PRESS_MS = 340;
const FILTER_LONG_PRESS_MS = 450;

const CLIENT_WIDGET_CLASSES = [
    "is-lab-collapsed",
    "is-lab-hidden",
    "is-lab-filtered-out",
    "is-lab-widget-dragging",
    "is-lab-span-2",
];

let layoutController = null;

function getViewportTier() {
    const w = window.innerWidth || document.documentElement.clientWidth || 1200;
    if (w <= 760) return "mobile";
    if (w < 1400) return "tablet";
    return "desktop";
}

function getDefaultColsForTier(tier) {
    if (tier === "mobile") return 1;
    if (tier === "tablet") return 2;
    return 3;
}

function getPageSlug() {
    const slug = (typeof pageData !== "undefined" && pageData && pageData.slug)
        ? String(pageData.slug).trim().toLowerCase()
        : "";
    return slug || "lab";
}

function getStorageKey() {
    const slug = getPageSlug();
    return slug === "lab" ? STORAGE_KEY_BASE : `${STORAGE_KEY_BASE}:${slug}`;
}

function getLegacyStorageKey() {
    const slug = getPageSlug();
    return slug === "lab" ? LEGACY_STORAGE_KEY_BASE : `${LEGACY_STORAGE_KEY_BASE}:${slug}`;
}

function getCatsStorageKey() {
    const slug = getPageSlug();
    return slug === "lab" ? CATS_STORAGE_KEY_BASE : `${CATS_STORAGE_KEY_BASE}:${slug}`;
}

function getWidgetKey(widgetEl) {
    if (!widgetEl || !widgetEl.dataset) return "";
    return (
        widgetEl.dataset.labLayoutKey ||
        widgetEl.dataset.labWidgetKey ||
        (widgetEl.dataset.labWidgetId ? `id-${widgetEl.dataset.labWidgetId}` : "")
    );
}

function getWidgetTitle(widgetEl) {
    const h2 = widgetEl?.querySelector(".widget-header h2");
    const txt = (h2?.textContent || "").trim();
    return txt || getWidgetKey(widgetEl) || "组件";
}

function uniqueValidKeys(list, validSet) {
    if (!Array.isArray(list)) return [];
    const seen = new Set();
    const out = [];
    for (let i = 0; i < list.length; i++) {
        const k = String(list[i] || "").trim();
        if (!k || seen.has(k) || !validSet.has(k)) continue;
        seen.add(k);
        out.push(k);
    }
    return out;
}

function normalizeSpans(rawSpans, validSet) {
    const out = {};
    if (!rawSpans || typeof rawSpans !== "object") return out;
    for (const [k, v] of Object.entries(rawSpans)) {
        if (!validSet.has(k)) continue;
        const n = Number(v);
        if (n === 1 || n === 2) {
            out[k] = n;
        }
    }
    return out;
}

function reconcileContainerWidgets(containerEl, orderedWidgetEls) {
    if (!containerEl) return;
    for (let i = 0; i < orderedWidgetEls.length; i++) {
        const el = orderedWidgetEls[i];
        if (containerEl.children[i] !== el) {
            containerEl.insertBefore(el, containerEl.children[i] || null);
        }
    }
}

export function isLabLayoutInteracting() {
    if (!layoutController) return false;
    return layoutController.isInteracting();
}

export function preserveLabLayoutAttrs(targetEl, srcEl) {
    if (!targetEl || targetEl.nodeType !== 1) return false;
    const isWidget = targetEl.classList.contains("widget");
    if (isWidget) {
        for (let i = 0; i < CLIENT_WIDGET_CLASSES.length; i++) {
            const cls = CLIENT_WIDGET_CLASSES[i];
            if (targetEl.classList.contains(cls)) {
                srcEl.classList.add(cls);
            }
        }
        if (targetEl.classList.contains("is-lab-hidden") || targetEl.classList.contains("is-lab-filtered-out")) {
            srcEl.setAttribute("aria-hidden", "true");
        }
        if (targetEl.dataset.labSpan) {
            srcEl.dataset.labSpan = targetEl.dataset.labSpan;
        }
        const spanProp = targetEl.style.getPropertyValue("--lab-span");
        if (spanProp) {
            srcEl.style.setProperty("--lab-span", spanProp);
        }
        if (targetEl.style.gridRowEnd) {
            srcEl.style.gridRowEnd = targetEl.style.gridRowEnd;
        }
        if (targetEl.style.minHeight && !srcEl.style.minHeight) {
            srcEl.style.minHeight = targetEl.style.minHeight;
        }
    }
    if (targetEl.classList.contains("lab-wctrl-collapse")) {
        const exp = targetEl.getAttribute("aria-expanded");
        if (exp !== null) srcEl.setAttribute("aria-expanded", exp);
        const title = targetEl.getAttribute("title");
        if (title !== null) srcEl.setAttribute("title", title);
        const label = targetEl.getAttribute("aria-label");
        if (label !== null) srcEl.setAttribute("aria-label", label);
    }
    if (targetEl.classList.contains("lab-wctrl-span")) {
        srcEl.textContent = targetEl.textContent;
    }
    if (targetEl.classList.contains("lab-wctrl-btn") && targetEl.hasAttribute("disabled")) {
        srcEl.setAttribute("disabled", "");
    }
    return isWidget;
}

export function reconcileLabLayoutAfterDelta() {
    if (layoutController) {
        layoutController.applyLayout({ fromDelta: true });
    }
}

export function initLabLayout(pageContentElement) {
    if (!pageContentElement) return null;

    const columnsWrap = pageContentElement.querySelector(":scope > .page-columns");
    const columnEls = columnsWrap
        ? Array.from(columnsWrap.querySelectorAll(":scope > .page-column"))
        : [];
    const headWidgetsWrap = pageContentElement.querySelector(":scope > .head-widgets");
    const headWidgetEls = headWidgetsWrap
        ? Array.from(headWidgetsWrap.querySelectorAll(":scope > .widget"))
        : [];

    if (columnEls.length === 0 && headWidgetEls.length === 0) {
        layoutController = null;
        return null;
    }

    const widgetMap = new Map();
    const defaultCols = [];

    for (let c = 0; c < columnEls.length; c++) {
        const colWidgets = Array.from(columnEls[c].querySelectorAll(":scope > .widget"));
        const colKeys = [];
        for (let i = 0; i < colWidgets.length; i++) {
            const el = colWidgets[i];
            const key = getWidgetKey(el);
            if (!key || widgetMap.has(key)) continue;
            const defaultSpan = Number(el.dataset.labDefaultSpan || el.dataset.labSpan) === 2 ? 2 : 1;
            el.dataset.labDefaultSpan = String(defaultSpan);
            colKeys.push(key);
            widgetMap.set(key, {
                key,
                el,
                defaultCol: c,
                defaultSpan,
                section: el.dataset.labSection || "",
                isHead: false,
            });
        }
        defaultCols.push(colKeys);
    }

    for (let i = 0; i < headWidgetEls.length; i++) {
        const el = headWidgetEls[i];
        const key = getWidgetKey(el);
        if (!key || widgetMap.has(key)) continue;
        const defaultSpan = Number(el.dataset.labDefaultSpan || el.dataset.labSpan) === 2 ? 2 : 1;
        el.dataset.labDefaultSpan = String(defaultSpan);
        widgetMap.set(key, {
            key,
            el,
            defaultCol: -1,
            defaultSpan,
            section: el.dataset.labSection || "",
            isHead: true,
        });
    }

    // Interleave YAML columns row-by-row for balanced CSS Grid default order across 2 & 3 cols
    const defaultGridOrder = [];
    const maxColLen = defaultCols.reduce((m, col) => Math.max(m, col.length), 0);
    for (let r = 0; r < maxColLen; r++) {
        for (let c = 0; c < defaultCols.length; c++) {
            if (r < defaultCols[c].length) {
                defaultGridOrder.push(defaultCols[c][r]);
            }
        }
    }

    // Mobile default priority: col 0 (hw/tb/tmux) -> col 2 (usage/agents/live) -> col 1 (services/training/experiments)
    let defaultMobileOrder;
    if (defaultCols.length === 3) {
        defaultMobileOrder = [...defaultCols[0], ...defaultCols[2], ...defaultCols[1]];
    } else {
        defaultMobileOrder = defaultCols.flat();
    }

    const validKeySet = new Set(widgetMap.keys());
    const validColKeySet = new Set(defaultGridOrder);

    function cloneDefaultProfile(tier) {
        return {
            cols: getDefaultColsForTier(tier),
            order: tier === "mobile" ? [...defaultMobileOrder] : [...defaultGridOrder],
            spans: {},
            collapsed: [],
            hidden: [],
        };
    }

    function normalizeOrder(rawOrder, fallbackOrder) {
        if (!Array.isArray(rawOrder)) return [...fallbackOrder];
        const seen = new Set();
        const order = [];
        for (let i = 0; i < rawOrder.length; i++) {
            const k = String(rawOrder[i] || "").trim();
            if (!k || seen.has(k) || !validColKeySet.has(k)) continue;
            seen.add(k);
            order.push(k);
        }
        for (let i = 0; i < fallbackOrder.length; i++) {
            const k = fallbackOrder[i];
            if (!seen.has(k)) {
                order.push(k);
                seen.add(k);
            }
        }
        return order;
    }

    function normalizeProfile(raw, tier) {
        const def = cloneDefaultProfile(tier);
        if (!raw || typeof raw !== "object") return def;

        let cols = def.cols;
        if (tier !== "mobile" && (raw.cols === 2 || raw.cols === 3)) {
            cols = raw.cols;
        }
        return {
            cols,
            order: normalizeOrder(raw.order, def.order),
            spans: normalizeSpans(raw.spans, validColKeySet),
            collapsed: uniqueValidKeys(raw.collapsed, validKeySet),
            hidden: uniqueValidKeys(raw.hidden, validKeySet),
        };
    }

    function migrateLegacyV1() {
        try {
            const rawV1 = localStorage.getItem(getLegacyStorageKey());
            if (!rawV1) return null;
            const parsed = JSON.parse(rawV1);
            const desktopOrder = [];
            if (Array.isArray(parsed?.desktop?.cols)) {
                const cols = parsed.desktop.cols;
                const maxLen = cols.reduce((m, c) => Math.max(m, Array.isArray(c) ? c.length : 0), 0);
                for (let r = 0; r < maxLen; r++) {
                    for (let c = 0; c < cols.length; c++) {
                        if (Array.isArray(cols[c]) && r < cols[c].length) {
                            desktopOrder.push(cols[c][r]);
                        }
                    }
                }
            }
            return {
                version: 2,
                desktop: normalizeProfile({
                    cols: 3,
                    order: desktopOrder.length ? desktopOrder : undefined,
                    collapsed: parsed?.desktop?.collapsed,
                    hidden: parsed?.desktop?.hidden,
                }, "desktop"),
                tablet: normalizeProfile({
                    cols: 2,
                    order: desktopOrder.length ? desktopOrder : undefined,
                    collapsed: parsed?.desktop?.collapsed,
                    hidden: parsed?.desktop?.hidden,
                }, "tablet"),
                mobile: normalizeProfile(parsed?.mobile, "mobile"),
            };
        } catch (_) {
            return null;
        }
    }

    function loadState() {
        const storageKey = getStorageKey();
        try {
            const raw = localStorage.getItem(storageKey);
            if (!raw) {
                const migrated = migrateLegacyV1();
                if (migrated) return migrated;
                return {
                    version: 2,
                    desktop: cloneDefaultProfile("desktop"),
                    tablet: cloneDefaultProfile("tablet"),
                    mobile: cloneDefaultProfile("mobile"),
                };
            }
            const parsed = JSON.parse(raw);
            return {
                version: 2,
                desktop: normalizeProfile(parsed?.desktop, "desktop"),
                tablet: normalizeProfile(parsed?.tablet, "tablet"),
                mobile: normalizeProfile(parsed?.mobile, "mobile"),
            };
        } catch (_) {
            return {
                version: 2,
                desktop: cloneDefaultProfile("desktop"),
                tablet: cloneDefaultProfile("tablet"),
                mobile: cloneDefaultProfile("mobile"),
            };
        }
    }

    function loadCats() {
        try {
            const raw = JSON.parse(localStorage.getItem(getCatsStorageKey()) || "null");
            const ok = Array.isArray(raw) ? raw.filter(c => ALL_SECTIONS.includes(c)) : [];
            return ok.length ? ok : [...ALL_SECTIONS];
        } catch (_) {
            return [...ALL_SECTIONS];
        }
    }

    function saveCats(next) {
        try {
            localStorage.setItem(getCatsStorageKey(), JSON.stringify(next));
        } catch (_) {}
    }

    let state = loadState();
    let cats = loadCats();
    let editMode = false;
    let dragState = null;
    let suppressNextHeaderClick = false;
    let menuAnchorWidgetKey = null;
    let menuOpenerBtn = null;
    let rowSpanRaf = 0;

    const layoutBtn = document.getElementById("lab-layout-btn");
    const hiddenBadge = document.getElementById("lab-layout-hidden-badge");
    const layoutBar = document.getElementById("lab-layout-bar");
    const liveRegion = document.getElementById("lab-layout-live");
    const colsSwitch = document.getElementById("lab-cols-switch");
    const sectionTabs = document.getElementById("lab-section-tabs");

    // Reuse or create singleton floating widget action menu on document.body
    let wMenu = document.getElementById("lab-wmenu");
    if (!wMenu) {
        wMenu = document.createElement("div");
        wMenu.id = "lab-wmenu";
        wMenu.className = "lab-wmenu";
        wMenu.setAttribute("role", "menu");
        wMenu.hidden = true;
        document.body.appendChild(wMenu);
    }

    function saveState() {
        try {
            localStorage.setItem(getStorageKey(), JSON.stringify({
                version: 2,
                desktop: state.desktop,
                tablet: state.tablet,
                mobile: state.mobile,
            }));
        } catch (_) {}
    }

    function activeProfile(tier = getViewportTier()) {
        return state[tier] || state.desktop;
    }

    function announce(msg) {
        if (!liveRegion || !msg) return;
        liveRegion.textContent = "";
        requestAnimationFrame(() => {
            liveRegion.textContent = msg;
        });
    }

    function arraysEqual(a, b) {
        if (a.length !== b.length) return false;
        for (let i = 0; i < a.length; i++) {
            if (a[i] !== b[i]) return false;
        }
        return true;
    }

    function isModeCustomized(tier = getViewportTier()) {
        const prof = activeProfile(tier);
        const def = cloneDefaultProfile(tier);
        if (prof.cols !== def.cols) return true;
        if (prof.collapsed.length > 0 || prof.hidden.length > 0) return true;
        if (Object.keys(prof.spans || {}).length > 0) return true;
        return !arraysEqual(prof.order, def.order);
    }

    function refreshWidgetElements() {
        for (const [key, meta] of widgetMap.entries()) {
            const freshEl = pageContentElement.querySelector(`[data-lab-layout-key="${key}"]`) ||
                pageContentElement.querySelector(`[data-lab-widget-key="${key}"]`);
            if (freshEl) {
                meta.el = freshEl;
                meta.section = freshEl.dataset.labSection || meta.section;
            }
        }
    }

    function getRawSpan(key) {
        const prof = activeProfile();
        const override = prof.spans?.[key];
        if (override === 1 || override === 2) return override;
        return widgetMap.get(key)?.defaultSpan || 1;
    }

    // ----------------------------------------------------------------------
    // Category Filter UI & Application
    // ----------------------------------------------------------------------
    function syncSectionTabsUI() {
        const isFiltered = cats.length < ALL_SECTIONS.length;
        document.documentElement.classList.toggle("is-lab-filtered", isFiltered);
        if (!sectionTabs) return;
        const btns = sectionTabs.querySelectorAll("[data-lab-view]");
        for (let i = 0; i < btns.length; i++) {
            const btn = btns[i];
            const key = btn.dataset.labView;
            const on = cats.includes(key);
            btn.classList.toggle("is-active", isFiltered && on);
            btn.classList.toggle("is-dimmed", isFiltered && !on);
            btn.setAttribute("aria-pressed", String(isFiltered && on));
        }
    }

    function setCats(next) {
        const clean = ALL_SECTIONS.filter(c => next.includes(c));
        cats = clean.length > 0 ? clean : [...ALL_SECTIONS];
        saveCats(cats);
        applyLayout();
        document.dispatchEvent(new CustomEvent("lab:cats", { detail: [...cats] }));
    }

    function soloCat(c) {
        if (!ALL_SECTIONS.includes(c)) return;
        const next = (cats.length === 1 && cats[0] === c) ? ALL_SECTIONS : [c];
        setCats(next);
        const label = sectionTabs?.querySelector(`[data-lab-view="${c}"]`)?.textContent?.trim() || c;
        announce(next.length === ALL_SECTIONS.length ? "已显示全部组件" : `只看${label}`);
    }

    function toggleCat(c) {
        if (!ALL_SECTIONS.includes(c)) return;
        const on = cats.includes(c);
        if (on && cats.length === 1) return; // keep at least one
        setCats(on ? cats.filter(x => x !== c) : [...cats, c]);
    }

    if (sectionTabs) {
        const btns = sectionTabs.querySelectorAll("[data-lab-view]");
        for (let i = 0; i < btns.length; i++) {
            const b = btns[i];
            const cat = b.dataset.labView;
            let timer = 0;
            let fired = false;
            let downX = 0;
            let downY = 0;
            b.title = "点击只看此类，再点看全部；长按或 Ctrl/Cmd+点击可多选";

            b.addEventListener("pointerdown", e => {
                if (e.pointerType === "mouse" && e.button !== 0) return;
                fired = false;
                downX = e.clientX;
                downY = e.clientY;
                clearTimeout(timer);
                timer = setTimeout(() => {
                    fired = true;
                    toggleCat(cat);
                    navigator.vibrate?.(10);
                }, FILTER_LONG_PRESS_MS);
            });
            b.addEventListener("pointermove", e => {
                if (timer && Math.hypot(e.clientX - downX, e.clientY - downY) > 10) {
                    clearTimeout(timer);
                    timer = 0;
                }
            });
            for (const ev of ["pointerup", "pointerleave", "pointercancel"]) {
                b.addEventListener(ev, () => {
                    clearTimeout(timer);
                    timer = 0;
                });
            }
            b.addEventListener("contextmenu", e => e.preventDefault());
            b.addEventListener("click", e => {
                e.preventDefault();
                if (fired) {
                    fired = false;
                    return;
                }
                if (e.metaKey || e.ctrlKey || e.shiftKey) {
                    toggleCat(cat);
                } else {
                    soloCat(cat);
                }
            });
        }
    }

    // ----------------------------------------------------------------------
    // CSS Grid Masonry Row Span Computation (No Blank Row Voids)
    // ----------------------------------------------------------------------
    function updateGridRowSpans() {
        rowSpanRaf = 0;
        if (!columnsWrap) return;
        const tier = getViewportTier();
        const prof = activeProfile(tier);
        const activeCols = tier === "mobile" ? 1 : prof.cols;
        if (activeCols <= 1) {
            for (const meta of widgetMap.values()) {
                meta.el?.style.removeProperty("grid-row-end");
            }
            return;
        }
        const style = getComputedStyle(columnsWrap);
        const rowUnit = parseFloat(style.gridAutoRows) || 4;
        const rowGap = parseFloat(style.rowGap) || 4;
        const colGap = parseFloat(style.columnGap) || 20;
        const step = rowUnit + rowGap;
        if (step <= 0) return;

        for (const meta of widgetMap.values()) {
            const el = meta.el;
            if (!el) continue;
            if (el.classList.contains("is-lab-hidden") || el.classList.contains("is-lab-filtered-out") ||
                (dragState?.active && dragState.widget === el)) {
                el.style.removeProperty("grid-row-end");
                continue;
            }
            const h = el.getBoundingClientRect().height;
            if (h <= 0) continue;
            const span = Math.max(1, Math.ceil((h + colGap) / step));
            const nextVal = `span ${span}`;
            if (el.style.gridRowEnd !== nextVal) {
                el.style.gridRowEnd = nextVal;
            }
        }

        if (dragState?.active && dragState.placeholder && dragState.placeholder.isConnected) {
            const ph = dragState.placeholder;
            const phH = ph.getBoundingClientRect().height || 84;
            const phSpan = Math.max(1, Math.ceil((phH + colGap) / step));
            ph.style.gridRowEnd = `span ${phSpan}`;
        }
    }

    function scheduleGridRowSpans() {
        if (rowSpanRaf) return;
        rowSpanRaf = requestAnimationFrame(updateGridRowSpans);
    }

    // ----------------------------------------------------------------------
    // Column Switcher & Layout Bar
    // ----------------------------------------------------------------------
    function syncColsSwitchUI(tier, activeCols) {
        if (!colsSwitch) return;
        colsSwitch.hidden = tier === "mobile";
        const btns = colsSwitch.querySelectorAll("[data-lab-cols]");
        for (let i = 0; i < btns.length; i++) {
            const btn = btns[i];
            const n = Number(btn.dataset.labCols);
            const active = n === activeCols;
            btn.classList.toggle("is-active", active);
            btn.setAttribute("aria-pressed", String(active));
        }
    }

    function renderLayoutBar(tier, activeCols) {
        if (!layoutBar) return;
        const prof = activeProfile(tier);
        const hiddenKeys = prof.hidden;
        const customized = isModeCustomized(tier);

        if (hiddenBadge) {
            if (hiddenKeys.length > 0) {
                hiddenBadge.textContent = String(hiddenKeys.length);
                hiddenBadge.hidden = false;
            } else {
                hiddenBadge.hidden = true;
            }
        }

        if (layoutBtn) {
            layoutBtn.setAttribute("aria-pressed", editMode ? "true" : "false");
            layoutBtn.classList.toggle("is-active", editMode);
            layoutBtn.classList.toggle("has-hidden", hiddenKeys.length > 0);
        }

        document.documentElement.classList.toggle("is-lab-layout-edit", editMode);

        if (!editMode && hiddenKeys.length === 0) {
            layoutBar.hidden = true;
            layoutBar.replaceChildren();
            return;
        }

        layoutBar.hidden = false;
        const frag = document.createDocumentFragment();

        const left = document.createElement("div");
        left.className = "lab-layout-bar-main";

        if (editMode) {
            const tip = document.createElement("span");
            tip.className = "lab-layout-bar-tip";
            tip.textContent = tier === "mobile"
                ? "编辑布局：长按标题栏拖动排序，或用按钮调整"
                : "编辑布局：拖动标题栏换位（触屏长按拿起），点 1× / 2× 改宽度";
            left.appendChild(tip);
        } else {
            const notice = document.createElement("span");
            notice.className = "lab-layout-bar-tip lab-num";
            notice.textContent = `已隐藏 ${hiddenKeys.length} 个组件`;
            left.appendChild(notice);
        }

        if (hiddenKeys.length > 0) {
            const hiddenWrap = document.createElement("div");
            hiddenWrap.className = "lab-layout-hidden-list";
            for (let i = 0; i < hiddenKeys.length; i++) {
                const k = hiddenKeys[i];
                const meta = widgetMap.get(k);
                const title = meta ? getWidgetTitle(meta.el) : k;
                const chip = document.createElement("button");
                chip.type = "button";
                chip.className = "lab-layout-unhide-chip";
                chip.dataset.labUnhide = k;
                chip.textContent = `显示 ${title}`;
                chip.title = `恢复显示 ${title}`;
                hiddenWrap.appendChild(chip);
            }
            left.appendChild(hiddenWrap);
        }

        const actions = document.createElement("div");
        actions.className = "lab-layout-bar-actions";

        if (editMode && tier !== "mobile") {
            const colsWrap = document.createElement("div");
            colsWrap.className = "lab-layout-bar-cols";
            for (const n of [2, 3]) {
                const b = document.createElement("button");
                b.type = "button";
                b.className = `lab-layout-col-btn lab-num${activeCols === n ? " is-active" : ""}`;
                b.dataset.labCols = String(n);
                b.textContent = `${n}栏`;
                colsWrap.appendChild(b);
            }
            actions.appendChild(colsWrap);
        }

        if (customized) {
            const resetBtn = document.createElement("button");
            resetBtn.type = "button";
            resetBtn.className = "lab-layout-reset-btn";
            resetBtn.id = "lab-layout-reset";
            resetBtn.textContent = "恢复默认";
            actions.appendChild(resetBtn);
        }

        if (editMode) {
            const doneBtn = document.createElement("button");
            doneBtn.type = "button";
            doneBtn.className = "lab-layout-done-btn";
            doneBtn.id = "lab-layout-done";
            doneBtn.textContent = "完成";
            actions.appendChild(doneBtn);
        }

        frag.append(left, actions);
        layoutBar.replaceChildren(frag);
    }

    // ----------------------------------------------------------------------
    // Core Layout Application
    // ----------------------------------------------------------------------
    function applyLayout(opts = {}) {
        if (opts.fromDelta) {
            refreshWidgetElements();
        }
        const tier = getViewportTier();
        const prof = activeProfile(tier);
        const activeCols = tier === "mobile" ? 1 : prof.cols;
        const collapsedSet = new Set(prof.collapsed);
        const hiddenSet = new Set(prof.hidden);
        const isFiltered = cats.length < ALL_SECTIONS.length;

        document.documentElement.classList.toggle("is-lab-mobile-layout", tier === "mobile");
        document.documentElement.dataset.labTier = tier;

        syncSectionTabsUI();
        syncColsSwitchUI(tier, activeCols);

        if (columnsWrap) {
            columnsWrap.style.setProperty("--lab-cols", String(activeCols));
            columnsWrap.classList.toggle("is-lab-grid", activeCols >= 2);
        }

        // 1. Place all column widgets into columnEls[0] in unified prof.order
        if (!dragState?.active && columnEls.length > 0) {
            const orderedEls = [];
            for (let i = 0; i < prof.order.length; i++) {
                const meta = widgetMap.get(prof.order[i]);
                if (meta) orderedEls.push(meta.el);
            }
            reconcileContainerWidgets(columnEls[0], orderedEls);
            for (let c = 0; c < columnEls.length; c++) {
                columnEls[c].classList.toggle("is-lab-col-empty", c > 0);
            }
        }

        // 2. Apply visibility, collapse, filter, span, and compute visible neighbor order
        const visibleOrder = [];
        for (let i = 0; i < prof.order.length; i++) {
            const key = prof.order[i];
            const meta = widgetMap.get(key);
            if (!meta) continue;
            const isHidden = hiddenSet.has(key);
            const sec = meta.section || meta.el?.dataset.labSection || "";
            const isFilteredOut = isFiltered && (!sec || !cats.includes(sec));
            if (!isHidden && !isFilteredOut) {
                visibleOrder.push(key);
            }
        }

        const prevMap = new Map();
        const nextMap = new Map();
        for (let i = 0; i < visibleOrder.length; i++) {
            prevMap.set(visibleOrder[i], i > 0);
            nextMap.set(visibleOrder[i], i < visibleOrder.length - 1);
        }

        const singleVisible = activeCols >= 2 && visibleOrder.length === 1;
        if (columnsWrap) {
            columnsWrap.classList.toggle("is-lab-single-visible", singleVisible);
        }

        for (const [key, meta] of widgetMap.entries()) {
            const el = meta.el;
            if (!el) continue;
            const isCollapsed = collapsedSet.has(key);
            const isHidden = hiddenSet.has(key);
            const sec = meta.section || el.dataset.labSection || "";
            const isFilteredOut = isFiltered && (!sec || !cats.includes(sec));
            const title = getWidgetTitle(el);

            const rawSpan = getRawSpan(key);
            const appliedSpan = singleVisible ? activeCols : Math.min(rawSpan, activeCols);

            el.classList.toggle("is-lab-collapsed", isCollapsed);
            el.classList.toggle("is-lab-hidden", isHidden);
            el.classList.toggle("is-lab-filtered-out", isFilteredOut);
            el.classList.toggle("is-lab-span-2", appliedSpan >= 2);
            el.dataset.labSpan = String(rawSpan);
            el.style.setProperty("--lab-span", String(appliedSpan));

            if (isHidden || isFilteredOut) {
                el.setAttribute("aria-hidden", "true");
            } else {
                el.removeAttribute("aria-hidden");
            }

            const collapseBtn = el.querySelector(":scope > .widget-header .lab-wctrl-collapse");
            if (collapseBtn) {
                collapseBtn.setAttribute("aria-expanded", isCollapsed ? "false" : "true");
                collapseBtn.setAttribute("title", isCollapsed ? "展开" : "折叠");
                collapseBtn.setAttribute("aria-label", `${isCollapsed ? "展开" : "折叠"} ${title}`);
            }

            const spanBtn = el.querySelector(":scope > .widget-header .lab-wctrl-span");
            if (spanBtn) {
                spanBtn.textContent = `${rawSpan}×`;
                spanBtn.disabled = activeCols <= 1;
                spanBtn.setAttribute("title", rawSpan === 2 ? "当前占 2 栏，点按改为 1 栏" : "当前占 1 栏，点按改为 2 栏");
            }

            const upBtn = el.querySelector(":scope > .widget-header .lab-wctrl-up");
            if (upBtn) upBtn.disabled = !prevMap.get(key);

            const downBtn = el.querySelector(":scope > .widget-header .lab-wctrl-down");
            if (downBtn) downBtn.disabled = !nextMap.get(key);
        }

        renderLayoutBar(tier, activeCols);
        updateGridRowSpans();
        scheduleGridRowSpans();
    }

    function setColumns(n) {
        if (n !== 2 && n !== 3) return;
        const tier = getViewportTier();
        if (tier === "mobile") return;
        const prof = activeProfile(tier);
        if (prof.cols === n) return;
        prof.cols = n;
        saveState();
        applyLayout();
        announce(`已切换为 ${n} 栏布局`);
    }

    function toggleWidgetSpan(key) {
        const meta = widgetMap.get(key);
        if (!meta || meta.isHead) return;
        const tier = getViewportTier();
        if (tier === "mobile") return;
        const prof = activeProfile(tier);
        const cur = getRawSpan(key);
        const next = cur === 2 ? 1 : 2;
        if (!prof.spans) prof.spans = {};
        if (next === meta.defaultSpan) {
            delete prof.spans[key];
        } else {
            prof.spans[key] = next;
        }
        saveState();
        applyLayout();
        announce(`${getWidgetTitle(meta.el)} 已设为占 ${next} 栏`);
    }

    function toggleCollapse(key) {
        const meta = widgetMap.get(key);
        if (!meta) return;
        const prof = activeProfile();
        const idx = prof.collapsed.indexOf(key);
        const collapsing = idx === -1;
        if (collapsing) {
            prof.collapsed.push(key);
        } else {
            prof.collapsed.splice(idx, 1);
        }
        saveState();
        applyLayout();
        announce(`${getWidgetTitle(meta.el)} 已${collapsing ? "折叠" : "展开"}`);
    }

    function moveWidgetOrder(key, delta) {
        const meta = widgetMap.get(key);
        if (!meta || meta.isHead) return false;
        const tier = getViewportTier();
        const prof = activeProfile(tier);
        const hiddenSet = new Set(prof.hidden);
        const isFiltered = cats.length < ALL_SECTIONS.length;
        const list = prof.order;
        const pos = list.indexOf(key);
        if (pos === -1) return false;

        let targetPos = pos + delta;
        while (targetPos >= 0 && targetPos < list.length) {
            const candKey = list[targetPos];
            const candMeta = widgetMap.get(candKey);
            const sec = candMeta?.section || "";
            const vis = !hiddenSet.has(candKey) && (!isFiltered || (sec && cats.includes(sec)));
            if (vis) break;
            targetPos += delta;
        }
        if (targetPos < 0 || targetPos >= list.length) return false;

        list.splice(pos, 1);
        list.splice(targetPos, 0, key);
        saveState();
        applyLayout();
        announce(`${getWidgetTitle(meta.el)} 已${delta < 0 ? "前移" : "后移"}`);
        return true;
    }

    function hideWidget(key) {
        const meta = widgetMap.get(key);
        if (!meta) return;
        const prof = activeProfile();
        if (!prof.hidden.includes(key)) {
            prof.hidden.push(key);
        }
        saveState();
        applyLayout();
        announce(`${getWidgetTitle(meta.el)} 已隐藏，可在顶部布局栏恢复`);
    }

    function unhideWidget(key) {
        const meta = widgetMap.get(key);
        if (!meta) return;
        const prof = activeProfile();
        const idx = prof.hidden.indexOf(key);
        if (idx !== -1) {
            prof.hidden.splice(idx, 1);
        }
        saveState();
        applyLayout();
        announce(`已恢复显示 ${getWidgetTitle(meta.el)}`);
    }

    function resetLayoutToDefault() {
        const tier = getViewportTier();
        state[tier] = cloneDefaultProfile(tier);
        saveState();
        applyLayout();
        announce("已恢复默认布局");
    }

    // ----------------------------------------------------------------------
    // Per-Widget Action Popover Menu (#lab-wmenu)
    // ----------------------------------------------------------------------
    function closeWidgetMenu(restoreFocus = false) {
        if (wMenu.hidden) return;
        wMenu.hidden = true;
        wMenu.replaceChildren();
        if (menuOpenerBtn) {
            menuOpenerBtn.setAttribute("aria-expanded", "false");
            if (restoreFocus && menuOpenerBtn.isConnected) {
                menuOpenerBtn.focus({ preventScroll: true });
            }
        }
        menuAnchorWidgetKey = null;
        menuOpenerBtn = null;
    }

    function buildMenuItem(label, opts = {}) {
        const btn = document.createElement("button");
        btn.type = "button";
        btn.className = "lab-wmenu-item";
        if (opts.danger) btn.classList.add("is-danger");
        btn.setAttribute("role", "menuitem");
        btn.textContent = label;
        if (opts.disabled) btn.disabled = true;
        btn.addEventListener("click", () => {
            closeWidgetMenu(false);
            opts.onSelect?.();
        });
        return btn;
    }

    function openWidgetMenu(key, anchorBtn) {
        const meta = widgetMap.get(key);
        if (!meta) return;
        if (!wMenu.hidden && menuAnchorWidgetKey === key) {
            closeWidgetMenu(false);
            return;
        }
        closeWidgetMenu(false);

        const tier = getViewportTier();
        const prof = activeProfile(tier);
        const hiddenSet = new Set(prof.hidden);
        const isFiltered = cats.length < ALL_SECTIONS.length;
        const isCollapsed = prof.collapsed.includes(key);
        const visibleList = prof.order.filter(k => {
            const m = widgetMap.get(k);
            const sec = m?.section || "";
            return !hiddenSet.has(k) && (!isFiltered || (sec && cats.includes(sec)));
        });
        const visIdx = visibleList.indexOf(key);
        const canUp = visIdx > 0;
        const canDown = visIdx !== -1 && visIdx < visibleList.length - 1;
        const rawSpan = getRawSpan(key);

        const frag = document.createDocumentFragment();
        const head = document.createElement("div");
        head.className = "lab-wmenu-head";
        head.textContent = getWidgetTitle(meta.el);
        frag.appendChild(head);

        frag.appendChild(buildMenuItem(isCollapsed ? "展开此组件" : "折叠此组件", {
            onSelect: () => toggleCollapse(key),
        }));

        if (!meta.isHead) {
            if (tier !== "mobile") {
                frag.appendChild(buildMenuItem(rawSpan === 2 ? "改为占 1 栏" : "改为占 2 栏", {
                    onSelect: () => toggleWidgetSpan(key),
                }));
            }
            frag.appendChild(buildMenuItem("前移", {
                disabled: !canUp,
                onSelect: () => {
                    moveWidgetOrder(key, -1);
                    meta.el.querySelector(".lab-wctrl-menu")?.focus({ preventScroll: true });
                },
            }));
            frag.appendChild(buildMenuItem("后移", {
                disabled: !canDown,
                onSelect: () => {
                    moveWidgetOrder(key, 1);
                    meta.el.querySelector(".lab-wctrl-menu")?.focus({ preventScroll: true });
                },
            }));
        }

        const sep2 = document.createElement("div");
        sep2.className = "lab-wmenu-sep";
        frag.appendChild(sep2);

        frag.appendChild(buildMenuItem("隐藏此组件", {
            danger: true,
            onSelect: () => hideWidget(key),
        }));

        frag.appendChild(buildMenuItem(editMode ? "完成编辑" : "编辑布局", {
            onSelect: () => {
                editMode = !editMode;
                renderLayoutBar(tier, tier === "mobile" ? 1 : prof.cols);
            },
        }));

        if (isModeCustomized(tier)) {
            frag.appendChild(buildMenuItem("恢复默认", {
                onSelect: () => resetLayoutToDefault(),
            }));
        }

        wMenu.replaceChildren(frag);
        wMenu.hidden = false;
        menuAnchorWidgetKey = key;
        menuOpenerBtn = anchorBtn;
        anchorBtn.setAttribute("aria-expanded", "true");

        const rect = anchorBtn.getBoundingClientRect();
        const menuW = wMenu.offsetWidth || 184;
        const menuH = wMenu.offsetHeight || 220;
        let left = rect.right - menuW;
        if (left < 8) left = 8;
        if (left + menuW > window.innerWidth - 8) left = Math.max(8, window.innerWidth - menuW - 8);
        let top = rect.bottom + 6;
        if (top + menuH > window.innerHeight - 8 && rect.top - menuH - 6 >= 8) {
            top = rect.top - menuH - 6;
        }
        wMenu.style.left = `${Math.round(left)}px`;
        wMenu.style.top = `${Math.round(top)}px`;

        const firstEnabled = wMenu.querySelector(".lab-wmenu-item:not(:disabled)");
        firstEnabled?.focus({ preventScroll: true });
    }

    // ----------------------------------------------------------------------
    // Mouse & Touch Long-Press Drag & Drop in CSS Grid
    // ----------------------------------------------------------------------
    let autoScrollRaf = 0;

    function stopAutoScroll() {
        if (autoScrollRaf) {
            cancelAnimationFrame(autoScrollRaf);
            autoScrollRaf = 0;
        }
    }

    function tickAutoScroll() {
        if (!dragState?.active) {
            autoScrollRaf = 0;
            return;
        }
        const y = dragState.lastY;
        const edge = 68;
        let dy = 0;
        if (y < edge) {
            dy = -Math.ceil(((edge - y) / edge) * 14);
        } else if (y > window.innerHeight - edge) {
            dy = Math.ceil(((y - (window.innerHeight - edge)) / edge) * 14);
        }
        if (dy !== 0) {
            window.scrollBy(0, dy);
            updateDropPlaceholder(dragState.lastX, dragState.lastY);
        }
        autoScrollRaf = requestAnimationFrame(tickAutoScroll);
    }

    function updateDropPlaceholder(clientX, clientY) {
        if (!dragState?.placeholder || !columnEls[0]) return;
        const container = columnEls[0];
        const siblings = Array.from(container.children).filter(ch =>
            ch.classList.contains("widget") &&
            ch !== dragState.widget &&
            !ch.classList.contains("is-lab-hidden") &&
            !ch.classList.contains("is-lab-filtered-out")
        );

        let insertBefore = null;
        if (siblings.length > 0) {
            const tier = getViewportTier();
            const activeCols = tier === "mobile" ? 1 : activeProfile(tier).cols;

            // Check direct hit on a sibling widget first
            let hit = null;
            for (let i = 0; i < siblings.length; i++) {
                const r = siblings[i].getBoundingClientRect();
                if (clientX >= r.left && clientX <= r.right && clientY >= r.top && clientY <= r.bottom) {
                    hit = { el: siblings[i], rect: r, idx: i };
                    break;
                }
            }

            if (hit) {
                const r = hit.rect;
                const before = activeCols <= 1
                    ? clientY < r.top + r.height * 0.5
                    : (Number(hit.el.style.getPropertyValue("--lab-span") || 1) >= 2
                        ? clientY < r.top + r.height * 0.5
                        : (clientX < r.left + r.width * 0.5 || clientY < r.top + r.height * 0.35));
                insertBefore = before ? hit.el : (siblings[hit.idx + 1] || null);
            } else {
                // Find closest sibling by distance to card box
                let bestIdx = -1;
                let bestDist = Infinity;
                let bestRect = null;
                for (let i = 0; i < siblings.length; i++) {
                    const r = siblings[i].getBoundingClientRect();
                    const dx = clientX < r.left ? r.left - clientX : (clientX > r.right ? clientX - r.right : 0);
                    const dy = clientY < r.top ? r.top - clientY : (clientY > r.bottom ? clientY - r.bottom : 0);
                    const dist = dx * dx + dy * dy;
                    if (dist < bestDist) {
                        bestDist = dist;
                        bestIdx = i;
                        bestRect = r;
                    }
                }
                if (bestIdx !== -1 && bestRect) {
                    const before = activeCols <= 1
                        ? clientY < bestRect.top + bestRect.height * 0.5
                        : (clientY < bestRect.top || (clientY <= bestRect.bottom && clientX < bestRect.left + bestRect.width * 0.5));
                    insertBefore = before ? siblings[bestIdx] : (siblings[bestIdx + 1] || null);
                }
            }
        }

        if (dragState.lastTargetRef === insertBefore && dragState.placeholder.isConnected) {
            return;
        }
        dragState.lastTargetRef = insertBefore;

        if (insertBefore) {
            if (dragState.placeholder.nextElementSibling !== insertBefore || dragState.placeholder.parentElement !== container) {
                container.insertBefore(dragState.placeholder, insertBefore);
            }
        } else if (container.lastElementChild !== dragState.placeholder) {
            container.appendChild(dragState.placeholder);
        }
        scheduleGridRowSpans();
    }

    function preventTouchScroll(e) {
        if (dragState?.active) {
            e.preventDefault();
        }
    }

    function activateDrag(ds, clientX, clientY) {
        if (!ds || ds.active) return;
        ds.active = true;
        ds.lastX = clientX;
        ds.lastY = clientY;
        closeWidgetMenu(false);

        const rect = ds.widget.getBoundingClientRect();
        const spanProp = ds.widget.style.getPropertyValue("--lab-span") || "1";

        document.documentElement.classList.add("is-lab-dragging");
        if (ds.isTouch) {
            document.documentElement.classList.add("is-lab-touch-dragging");
            document.addEventListener("touchmove", preventTouchScroll, { passive: false });
            navigator.vibrate?.(12);
            try {
                ds.header.setPointerCapture?.(ds.pointerId);
            } catch (_) {}
        }

        const ph = document.createElement("div");
        ph.className = "lab-drop-placeholder";
        ph.style.setProperty("--lab-span", spanProp);
        ph.style.height = `${Math.min(132, Math.max(76, Math.round(rect.height * 0.45)))}px`;
        ph.textContent = "松手放到这里";
        ds.placeholder = ph;
        ds.lastTargetRef = ds.origNextSibling;

        // Swap placeholder into widget's exact slot and hide source widget for live grid preview
        if (ds.origParent) {
            ds.origParent.insertBefore(ph, ds.widget);
        }
        ds.widget.classList.add("is-lab-widget-dragging");

        const ghost = document.createElement("div");
        ghost.className = "lab-drag-ghost";
        ghost.textContent = getWidgetTitle(ds.widget);
        ghost.style.width = `${Math.min(340, Math.max(180, Math.round(rect.width)))}px`;
        document.body.appendChild(ghost);
        ds.ghost = ghost;

        const gx = Math.round(clientX - ds.offsetX);
        const gy = Math.round(clientY - ds.offsetY);
        ghost.style.transform = `translate3d(${gx}px, ${gy}px, 0)`;

        scheduleGridRowSpans();
        if (!autoScrollRaf) {
            autoScrollRaf = requestAnimationFrame(tickAutoScroll);
        }
    }

    function finishDrag(commit) {
        if (!dragState) return;
        const ds = dragState;
        dragState = null;

        if (ds.longPressTimer) {
            clearTimeout(ds.longPressTimer);
            ds.longPressTimer = 0;
        }
        stopAutoScroll();

        document.removeEventListener("pointermove", onPointerMove);
        document.removeEventListener("pointerup", onPointerUp);
        document.removeEventListener("pointercancel", onPointerCancel);
        document.removeEventListener("keydown", onDragKeyDown, true);
        document.removeEventListener("touchmove", preventTouchScroll);

        if (!ds.active) return;

        if (commit && ds.placeholder && ds.placeholder.parentElement) {
            ds.placeholder.parentElement.insertBefore(ds.widget, ds.placeholder);
            const tier = getViewportTier();
            const prof = activeProfile(tier);
            if (columnEls[0]) {
                const domOrder = Array.from(columnEls[0].querySelectorAll(":scope > .widget"))
                    .map(el => getWidgetKey(el))
                    .filter(Boolean);
                prof.order = normalizeOrder(domOrder, prof.order);
            }
            saveState();
            announce(`已移动 ${getWidgetTitle(ds.widget)}`);
        } else if (ds.origParent) {
            ds.origParent.insertBefore(ds.widget, ds.origNextSibling || null);
        }

        ds.placeholder?.remove();
        ds.ghost?.remove();
        ds.widget.classList.remove("is-lab-widget-dragging");
        document.documentElement.classList.remove("is-lab-dragging", "is-lab-touch-dragging");
        applyLayout();

        suppressNextHeaderClick = true;
        setTimeout(() => {
            suppressNextHeaderClick = false;
        }, 80);
    }

    function onPointerMove(e) {
        if (!dragState || e.pointerId !== dragState.pointerId) return;
        dragState.lastX = e.clientX;
        dragState.lastY = e.clientY;
        const dx = e.clientX - dragState.startX;
        const dy = e.clientY - dragState.startY;

        if (!dragState.active) {
            if (dragState.isTouch) {
                if (Math.hypot(dx, dy) > TOUCH_SCROLL_CANCEL_PX) {
                    finishDrag(false);
                }
                return;
            }
            if (Math.hypot(dx, dy) < DRAG_THRESHOLD_PX) return;
            activateDrag(dragState, e.clientX, e.clientY);
        }

        e.preventDefault();
        if (dragState.ghost) {
            const gx = Math.round(e.clientX - dragState.offsetX);
            const gy = Math.round(e.clientY - dragState.offsetY);
            dragState.ghost.style.transform = `translate3d(${gx}px, ${gy}px, 0)`;
        }
        updateDropPlaceholder(e.clientX, e.clientY);
    }

    function onPointerUp(e) {
        if (!dragState || e.pointerId !== dragState.pointerId) return;
        finishDrag(true);
    }

    function onPointerCancel(e) {
        if (!dragState || e.pointerId !== dragState.pointerId) return;
        finishDrag(false);
    }

    function onDragKeyDown(e) {
        if (e.key === "Escape") {
            e.preventDefault();
            e.stopPropagation();
            finishDrag(false);
        }
    }

    pageContentElement.addEventListener("pointerdown", e => {
        if (e.isPrimary === false) return;
        const isTouch = e.pointerType === "touch" || e.pointerType === "pen";
        if (!isTouch && e.button !== 0) return;
        if (e.target.closest("button, a, select, input, label, .lab-w-controls, [data-lab-wcfg]")) return;

        const header = e.target.closest(".widget-header");
        if (!header) return;
        const widget = header.closest(".page-column > .widget");
        if (!widget) return;
        const key = getWidgetKey(widget);
        if (!key) return;

        const headerRect = header.getBoundingClientRect();
        const ds = {
            key,
            widget,
            header,
            pointerId: e.pointerId,
            isTouch,
            startX: e.clientX,
            startY: e.clientY,
            lastX: e.clientX,
            lastY: e.clientY,
            offsetX: Math.min(Math.max(24, e.clientX - headerRect.left), 140),
            offsetY: isTouch ? 48 : Math.min(Math.max(12, e.clientY - headerRect.top), 24),
            headerRect,
            origParent: widget.parentElement,
            origNextSibling: widget.nextElementSibling,
            active: false,
            ghost: null,
            placeholder: null,
            lastTargetRef: null,
            longPressTimer: 0,
        };
        dragState = ds;

        if (isTouch) {
            ds.longPressTimer = setTimeout(() => {
                ds.longPressTimer = 0;
                if (dragState === ds && !ds.active) {
                    activateDrag(ds, ds.lastX, ds.lastY);
                }
            }, TOUCH_LONG_PRESS_MS);
        }

        document.addEventListener("pointermove", onPointerMove);
        document.addEventListener("pointerup", onPointerUp);
        document.addEventListener("pointercancel", onPointerCancel);
        document.addEventListener("keydown", onDragKeyDown, true);
    });

    // ----------------------------------------------------------------------
    // Click & Keyboard Handlers
    // ----------------------------------------------------------------------
    pageContentElement.addEventListener("click", e => {
        const actionBtn = e.target.closest("[data-lab-action]");
        if (actionBtn) {
            const widget = actionBtn.closest(".widget");
            const key = getWidgetKey(widget);
            if (!key) return;
            const action = actionBtn.dataset.labAction;
            switch (action) {
                case "collapse":
                    toggleCollapse(key);
                    break;
                case "move-up":
                case "move-col-left":
                    moveWidgetOrder(key, -1);
                    break;
                case "move-down":
                case "move-col-right":
                    moveWidgetOrder(key, 1);
                    break;
                case "toggle-span":
                    toggleWidgetSpan(key);
                    break;
                case "hide":
                    hideWidget(key);
                    break;
                case "menu":
                    e.stopPropagation();
                    openWidgetMenu(key, actionBtn);
                    break;
            }
            return;
        }

        if (suppressNextHeaderClick) return;
        const h2 = e.target.closest(".widget > .widget-header > h2");
        if (h2 && !e.target.closest("a")) {
            const widget = h2.closest(".widget");
            const key = getWidgetKey(widget);
            if (key) toggleCollapse(key);
        }
    });

    pageContentElement.addEventListener("keydown", e => {
        const menuBtn = e.target.closest(".lab-wctrl-menu");
        if (!menuBtn) return;
        const widget = menuBtn.closest(".widget");
        const key = getWidgetKey(widget);
        if (!key) return;

        if (e.key === "ArrowUp" || e.key === "ArrowLeft") {
            e.preventDefault();
            moveWidgetOrder(key, -1);
            menuBtn.focus({ preventScroll: true });
        } else if (e.key === "ArrowDown" || e.key === "ArrowRight") {
            e.preventDefault();
            moveWidgetOrder(key, 1);
            menuBtn.focus({ preventScroll: true });
        } else if (e.key === "Delete" || e.key === "Backspace" || e.key.toLowerCase() === "h") {
            e.preventDefault();
            hideWidget(key);
            layoutBtn?.focus({ preventScroll: true });
        }
    });

    wMenu.addEventListener("keydown", e => {
        if (e.key === "Escape") {
            e.preventDefault();
            closeWidgetMenu(true);
            return;
        }
        const items = Array.from(wMenu.querySelectorAll(".lab-wmenu-item:not(:disabled)"));
        if (items.length === 0) return;
        const idx = items.indexOf(document.activeElement);
        if (e.key === "ArrowDown") {
            e.preventDefault();
            items[(idx + 1 + items.length) % items.length].focus();
        } else if (e.key === "ArrowUp") {
            e.preventDefault();
            items[(idx - 1 + items.length) % items.length].focus();
        }
    });

    document.addEventListener("click", e => {
        if (!wMenu.hidden && !wMenu.contains(e.target) && !e.target.closest(".lab-wctrl-menu")) {
            closeWidgetMenu(false);
        }
    });

    if (colsSwitch) {
        colsSwitch.addEventListener("click", e => {
            const btn = e.target.closest("[data-lab-cols]");
            if (!btn) return;
            setColumns(Number(btn.dataset.labCols));
        });
    }

    if (layoutBtn) {
        layoutBtn.addEventListener("click", () => {
            editMode = !editMode;
            closeWidgetMenu(false);
            const tier = getViewportTier();
            const prof = activeProfile(tier);
            renderLayoutBar(tier, tier === "mobile" ? 1 : prof.cols);
        });
    }

    if (layoutBar) {
        layoutBar.addEventListener("click", e => {
            const colBtn = e.target.closest("[data-lab-cols]");
            if (colBtn) {
                setColumns(Number(colBtn.dataset.labCols));
                return;
            }
            const unhideBtn = e.target.closest("[data-lab-unhide]");
            if (unhideBtn) {
                unhideWidget(unhideBtn.dataset.labUnhide);
                return;
            }
            if (e.target.closest("#lab-layout-reset")) {
                resetLayoutToDefault();
                return;
            }
            if (e.target.closest("#lab-layout-done")) {
                editMode = false;
                const tier = getViewportTier();
                const prof = activeProfile(tier);
                renderLayoutBar(tier, tier === "mobile" ? 1 : prof.cols);
            }
        });
    }

    if (typeof ResizeObserver === "function") {
        const ro = new ResizeObserver(() => {
            scheduleGridRowSpans();
        });
        for (const meta of widgetMap.values()) {
            if (meta.el) ro.observe(meta.el);
        }
        if (columnsWrap) ro.observe(columnsWrap);
    }

    let lastTier = getViewportTier();
    window.addEventListener("resize", () => {
        const nextTier = getViewportTier();
        if (nextTier !== lastTier) {
            lastTier = nextTier;
            closeWidgetMenu(false);
            if (dragState) finishDrag(false);
            applyLayout();
        } else {
            scheduleGridRowSpans();
        }
    });

    layoutController = {
        applyLayout,
        updateGridRowSpans,
        setColumns,
        toggleWidgetSpan,
        setCats,
        isInteracting: () => Boolean(dragState?.active) || !wMenu.hidden,
        getState: () => ({ ...state, cats: [...cats] }),
    };

    // Apply immediately before #page receives .content-ready (zero flash)
    applyLayout();

    return layoutController;
}
