import { setupPopovers } from './popover.js';
import { setupMasonries } from './masonry.js';
import { throttledDebounce, isElementVisible, openURLInNewTab } from './utils.js';
import { elem, find, findAll } from './templating.js';
import {
    initLabLayout,
    preserveLabLayoutAttrs,
    reconcileLabLayoutAfterDelta,
    isLabLayoutInteracting,
} from './lab-layout.js';

let initialLabState = "";

const AUTH_RELOAD_GUARD_KEY = "glance-lab-auth-reload-at";
const AUTH_RELOAD_GUARD_MS = 10_000;

function isFullHTMLDocument(text) {
    const trimmed = (text || "").trimStart();
    return /^<!doctype\s+html\b/i.test(trimmed) || /^<html[\s>]/i.test(trimmed);
}

function tryAuthReload() {
    try {
        const now = Date.now();
        const prev = Number(sessionStorage.getItem(AUTH_RELOAD_GUARD_KEY) || "0");
        if (prev && now - prev < AUTH_RELOAD_GUARD_MS) {
            return false;
        }
        sessionStorage.setItem(AUTH_RELOAD_GUARD_KEY, String(now));
    } catch (_) {
        return false;
    }
    window.location.reload();
    return true;
}

async function fetchPageContent(pageData) {
    const response = await fetch(`${pageData.baseURL}/api/pages/${pageData.slug}/content/${location.search}`, {
        cache: "no-store",
        redirect: "manual",
        headers: {
            "X-Glance-Page-Content": "1",
        },
    });

    if (response.type === "opaqueredirect" || response.redirected || response.status === 401 || response.status === 403) {
        if (tryAuthReload()) {
            return null;
        }
        throw new Error(`Authentication required (HTTP ${response.status || 302})`);
    }

    if (!response.ok) {
        throw new Error(`Failed to load page content (HTTP ${response.status})`);
    }

    const content = await response.text();
    if (isFullHTMLDocument(content)) {
        if (tryAuthReload()) {
            return null;
        }
        throw new Error("Unexpected HTML document returned for page content");
    }

    try {
        sessionStorage.removeItem(AUTH_RELOAD_GUARD_KEY);
    } catch (_) {}

    initialLabState = response.headers.get("X-Lab-State") || "";
    return content;
}

function setupCarousels() {
    const carouselElements = document.getElementsByClassName("carousel-container");

    if (carouselElements.length == 0) {
        return;
    }

    for (let i = 0; i < carouselElements.length; i++) {
        const carousel = carouselElements[i];
        carousel.classList.add("show-right-cutoff");
        const itemsContainer = carousel.getElementsByClassName("carousel-items-container")[0];

        const determineSideCutoffs = () => {
            if (itemsContainer.scrollLeft != 0) {
                carousel.classList.add("show-left-cutoff");
            } else {
                carousel.classList.remove("show-left-cutoff");
            }

            if (Math.ceil(itemsContainer.scrollLeft) + itemsContainer.clientWidth < itemsContainer.scrollWidth) {
                carousel.classList.add("show-right-cutoff");
            } else {
                carousel.classList.remove("show-right-cutoff");
            }
        }

        const determineSideCutoffsRateLimited = throttledDebounce(determineSideCutoffs, 20, 100);

        itemsContainer.addEventListener("scroll", determineSideCutoffsRateLimited);
        window.addEventListener("resize", determineSideCutoffsRateLimited);

        afterContentReady(determineSideCutoffs);
    }
}

const minuteInSeconds = 60;
const hourInSeconds = minuteInSeconds * 60;
const dayInSeconds = hourInSeconds * 24;
const monthInSeconds = dayInSeconds * 30.4;
const yearInSeconds = dayInSeconds * 365;

function timestampToRelativeTime(timestamp) {
    let delta = Math.round((Date.now() / 1000) - timestamp);
    let suffix = "前";

    if (delta < 0) {
        delta = -delta;
        suffix = "后";
    }

    if (delta < 45) {
        return suffix === "后" ? "即将" : "刚刚";
    }
    if (delta < minuteInSeconds) {
        return "1分钟" + suffix;
    }
    if (delta < hourInSeconds) {
        return Math.floor(delta / minuteInSeconds) + "分钟" + suffix;
    }
    if (delta < dayInSeconds) {
        return Math.floor(delta / hourInSeconds) + "小时" + suffix;
    }
    if (delta < monthInSeconds) {
        return Math.floor(delta / dayInSeconds) + "天" + suffix;
    }
    if (delta < yearInSeconds) {
        return Math.floor(delta / monthInSeconds) + "个月" + suffix;
    }

    return Math.floor(delta / yearInSeconds) + "年" + suffix;
}

function updateRelativeTimeForElements(elements)
{
    for (let i = 0; i < elements.length; i++)
    {
        const element = elements[i];
        const timestamp = element.dataset.dynamicRelativeTime;

        if (timestamp === undefined)
            continue

        element.textContent = timestampToRelativeTime(timestamp);
    }
}

function setupSearchBoxes() {
    const searchWidgets = document.getElementsByClassName("search");

    if (searchWidgets.length == 0) {
        return;
    }

    for (let i = 0; i < searchWidgets.length; i++) {
        const widget = searchWidgets[i];
        const defaultSearchUrl = widget.dataset.defaultSearchUrl;
        const target = widget.dataset.target || "_blank";
        const newTab = widget.dataset.newTab === "true";
        const inputElement = widget.getElementsByClassName("search-input")[0];
        const bangElement = widget.getElementsByClassName("search-bang")[0];
        const bangs = widget.querySelectorAll(".search-bangs > input");
        const bangsMap = {};
        const kbdElement = widget.getElementsByTagName("kbd")[0];
        let currentBang = null;
        let lastQuery = "";

        for (let j = 0; j < bangs.length; j++) {
            const bang = bangs[j];
            bangsMap[bang.dataset.shortcut] = bang;
        }

        const handleKeyDown = (event) => {
            if (event.key == "Escape") {
                inputElement.blur();
                return;
            }

            if (event.key == "Enter") {
                const input = inputElement.value.trim();
                let query;
                let searchUrlTemplate;

                if (currentBang != null) {
                    query = input.slice(currentBang.dataset.shortcut.length + 1);
                    searchUrlTemplate = currentBang.dataset.url;
                } else {
                    query = input;
                    searchUrlTemplate = defaultSearchUrl;
                }
                if (query.length == 0 && currentBang == null) {
                    return;
                }

                const url = searchUrlTemplate.replace("!QUERY!", encodeURIComponent(query));

                if (newTab && !event.ctrlKey || !newTab && event.ctrlKey) {
                    window.open(url, target).focus();
                } else {
                    window.location.href = url;
                }

                lastQuery = query;
                inputElement.value = "";
                changeCurrentBang(null);

                return;
            }

            if (event.key == "ArrowUp" && lastQuery.length > 0) {
                inputElement.value = lastQuery;
                return;
            }
        };

        const changeCurrentBang = (bang) => {
            currentBang = bang;
            bangElement.textContent = bang != null ? bang.dataset.title : "";
        }

        const handleInput = (event) => {
            const value = event.target.value.trim();
            if (value in bangsMap) {
                changeCurrentBang(bangsMap[value]);
                return;
            }

            const words = value.split(" ");
            if (words.length >= 2 && words[0] in bangsMap) {
                changeCurrentBang(bangsMap[words[0]]);
                return;
            }

            changeCurrentBang(null);
        };

        inputElement.addEventListener("focus", () => {
            document.addEventListener("keydown", handleKeyDown);
            document.addEventListener("input", handleInput);
        });
        inputElement.addEventListener("blur", () => {
            document.removeEventListener("keydown", handleKeyDown);
            document.removeEventListener("input", handleInput);
        });

        document.addEventListener("keydown", (event) => {
            if (['INPUT', 'TEXTAREA'].includes(document.activeElement.tagName)) return;
            if (event.code != "KeyS") return;
            if (event.ctrlKey || event.metaKey || event.altKey) return;

            inputElement.focus();
            event.preventDefault();
        });

        kbdElement.addEventListener("mousedown", () => {
            requestAnimationFrame(() => inputElement.focus());
        });
    }
}

function setupDynamicRelativeTime() {
    const elements = document.querySelectorAll("[data-dynamic-relative-time]");
    const updateInterval = 60 * 1000;
    let lastUpdateTime = Date.now();

    updateRelativeTimeForElements(elements);

    const updateElementsAndTimestamp = () => {
        updateRelativeTimeForElements(elements);
        lastUpdateTime = Date.now();
    };

    const scheduleRepeatingUpdate = () => setInterval(updateElementsAndTimestamp, updateInterval);

    if (document.hidden === undefined) {
        scheduleRepeatingUpdate();
        return;
    }

    let timeout = scheduleRepeatingUpdate();

    document.addEventListener("visibilitychange", () => {
        if (document.hidden) {
            clearTimeout(timeout);
            return;
        }

        const delta = Date.now() - lastUpdateTime;

        if (delta >= updateInterval) {
            updateElementsAndTimestamp();
            timeout = scheduleRepeatingUpdate();
            return;
        }

        timeout = setTimeout(() => {
            updateElementsAndTimestamp();
            timeout = scheduleRepeatingUpdate();
        }, updateInterval - delta);
    });
}

function setupGroups() {
    const groups = document.getElementsByClassName("widget-type-group");

    if (groups.length == 0) {
        return;
    }

    for (let g = 0; g < groups.length; g++) {
        const group = groups[g];
        const titles = group.getElementsByClassName("widget-header")[0].children;
        const tabs = group.getElementsByClassName("widget-group-contents")[0].children;
        let current = 0;

        for (let t = 0; t < titles.length; t++) {
            const title = titles[t];

            if (title.dataset.titleUrl !== undefined) {
                title.addEventListener("mousedown", (event) => {
                    if (event.button != 1) {
                        return;
                    }

                    openURLInNewTab(title.dataset.titleUrl, false);
                    event.preventDefault();
                });
            }

            title.addEventListener("click", () => {
                if (t == current) {
                    if (title.dataset.titleUrl !== undefined) {
                        openURLInNewTab(title.dataset.titleUrl);
                    }

                    return;
                }

                for (let i = 0; i < titles.length; i++) {
                    titles[i].classList.remove("widget-group-title-current");
                    titles[i].setAttribute("aria-selected", "false");
                    tabs[i].classList.remove("widget-group-content-current");
                    tabs[i].setAttribute("aria-hidden", "true");
                }

                if (current < t) {
                    tabs[t].dataset.direction = "right";
                } else {
                    tabs[t].dataset.direction = "left";
                }

                current = t;

                title.classList.add("widget-group-title-current");
                title.setAttribute("aria-selected", "true");
                tabs[t].classList.add("widget-group-content-current");
                tabs[t].setAttribute("aria-hidden", "false");
            });
        }
    }
}

function setupLazyImages() {
    const images = document.querySelectorAll("img[loading=lazy]");

    if (images.length == 0) {
        return;
    }

    function imageFinishedTransition(image) {
        image.classList.add("finished-transition");
    }

    afterContentReady(() => {
        setTimeout(() => {
            for (let i = 0; i < images.length; i++) {
                const image = images[i];

                if (image.complete) {
                    image.classList.add("cached");
                    setTimeout(() => imageFinishedTransition(image), 1);
                } else {
                    // TODO: also handle error event
                    image.addEventListener("load", () => {
                        image.classList.add("loaded");
                        setTimeout(() => imageFinishedTransition(image), 400);
                    });
                }
            }
        }, 1);
    });
}

function attachExpandToggleButton(collapsibleContainer) {
    const showMoreText = "Show more";
    const showLessText = "Show less";

    let expanded = false;
    const button = document.createElement("button");
    const icon = document.createElement("span");
    icon.classList.add("expand-toggle-button-icon");
    const textNode = document.createTextNode(showMoreText);
    button.classList.add("expand-toggle-button");
    button.append(textNode, icon);
    button.addEventListener("click", () => {
        expanded = !expanded;

        if (expanded) {
            collapsibleContainer.classList.add("container-expanded");
            button.classList.add("container-expanded");
            textNode.nodeValue = showLessText;
            return;
        }

        const topBefore = button.getClientRects()[0].top;

        collapsibleContainer.classList.remove("container-expanded");
        button.classList.remove("container-expanded");
        textNode.nodeValue = showMoreText;

        const topAfter = button.getClientRects()[0].top;

        if (topAfter > 0)
            return;

        window.scrollBy({
            top: topAfter - topBefore,
            behavior: "instant"
        });
    });

    collapsibleContainer.after(button);

    return button;
};


function setupCollapsibleLists() {
    const collapsibleLists = document.querySelectorAll(".list.collapsible-container");

    if (collapsibleLists.length == 0) {
        return;
    }

    for (let i = 0; i < collapsibleLists.length; i++) {
        const list = collapsibleLists[i];

        if (list.dataset.collapseAfter === undefined) {
            continue;
        }

        const collapseAfter = parseInt(list.dataset.collapseAfter);

        if (collapseAfter == -1) {
            continue;
        }

        if (list.children.length <= collapseAfter) {
            continue;
        }

        attachExpandToggleButton(list);

        for (let c = collapseAfter; c < list.children.length; c++) {
            const child = list.children[c];
            child.classList.add("collapsible-item");
            child.style.animationDelay = ((c - collapseAfter) * 20).toString() + "ms";
        }
    }
}

function setupCollapsibleGrids() {
    const collapsibleGridElements = document.querySelectorAll(".cards-grid.collapsible-container");

    if (collapsibleGridElements.length == 0) {
        return;
    }

    for (let i = 0; i < collapsibleGridElements.length; i++) {
        const gridElement = collapsibleGridElements[i];

        if (gridElement.dataset.collapseAfterRows === undefined) {
            continue;
        }

        const collapseAfterRows = parseInt(gridElement.dataset.collapseAfterRows);

        if (collapseAfterRows == -1) {
            continue;
        }

        const getCardsPerRow = () => {
            return parseInt(getComputedStyle(gridElement).getPropertyValue('--cards-per-row'));
        };

        const button = attachExpandToggleButton(gridElement);

        let cardsPerRow;

        const resolveCollapsibleItems = () => requestAnimationFrame(() => {
            const hideItemsAfterIndex = cardsPerRow * collapseAfterRows;

            if (hideItemsAfterIndex >= gridElement.children.length) {
                button.style.display = "none";
            } else {
                button.style.removeProperty("display");
            }

            let row = 0;

            for (let i = 0; i < gridElement.children.length; i++) {
                const child = gridElement.children[i];

                if (i >= hideItemsAfterIndex) {
                    child.classList.add("collapsible-item");
                    child.style.animationDelay = (row * 40).toString() + "ms";

                    if (i % cardsPerRow + 1 == cardsPerRow) {
                        row++;
                    }
                } else {
                    child.classList.remove("collapsible-item");
                    child.style.removeProperty("animation-delay");
                }
            }
        });

        const observer = new ResizeObserver(() => {
            if (!isElementVisible(gridElement)) {
                return;
            }

            const newCardsPerRow = getCardsPerRow();

            if (cardsPerRow == newCardsPerRow) {
                return;
            }

            cardsPerRow = newCardsPerRow;
            resolveCollapsibleItems();
        });

        afterContentReady(() => observer.observe(gridElement));
    }
}

const contentReadyCallbacks = [];

function afterContentReady(callback) {
    contentReadyCallbacks.push(callback);
}

const weekDayNames = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday'];
const monthNames = ['January', 'February', 'March', 'April', 'May', 'June', 'July', 'August', 'September', 'October', 'November', 'December'];

function makeSettableTimeElement(element, hourFormat) {
    const fragment = document.createDocumentFragment();
    const hour = document.createElement('span');
    const minute = document.createElement('span');
    const amPm = document.createElement('span');
    fragment.append(hour, document.createTextNode(':'), minute);

    if (hourFormat == '12h') {
        fragment.append(document.createTextNode(' '), amPm);
    }

    element.append(fragment);

    return (date) => {
        const hours = date.getHours();

        if (hourFormat == '12h') {
            amPm.textContent = hours < 12 ? 'AM' : 'PM';
            hour.textContent = hours % 12 || 12;
        } else {
            hour.textContent = hours < 10 ? '0' + hours : hours;
        }

        const minutes = date.getMinutes();
        minute.textContent = minutes < 10 ? '0' + minutes : minutes;
    };
};

function timeInZone(now, zone) {
    let timeInZone;

    try {
        timeInZone = new Date(now.toLocaleString('en-US', { timeZone: zone }));
    } catch (e) {
        // TODO: indicate to the user that this is an invalid timezone
        console.error(e);
        timeInZone = now
    }

    const diffInMinutes = Math.round((timeInZone.getTime() - now.getTime()) / 1000 / 60);

    return { time: timeInZone, diffInMinutes: diffInMinutes };
}

function zoneDiffText(diffInMinutes) {
    if (diffInMinutes == 0) {
        return "";
    }

    const sign = diffInMinutes < 0 ? "-" : "+";
    const signText = diffInMinutes < 0 ? "behind" : "ahead";

    diffInMinutes = Math.abs(diffInMinutes);

    const hours = Math.floor(diffInMinutes / 60);
    const minutes = diffInMinutes % 60;
    const hourSuffix = hours == 1 ? "" : "s";

    if (minutes == 0) {
        return { text: `${sign}${hours}h`, title: `${hours} hour${hourSuffix} ${signText}` };
    }

    if (hours == 0) {
        return { text: `${sign}${minutes}m`, title: `${minutes} minutes ${signText}` };
    }

    return { text: `${sign}${hours}h~`, title: `${hours} hour${hourSuffix} and ${minutes} minutes ${signText}` };
}

function setupClocks() {
    const clocks = document.getElementsByClassName('clock');

    if (clocks.length == 0) {
        return;
    }

    const updateCallbacks = [];

    for (var i = 0; i < clocks.length; i++) {
        const clock = clocks[i];
        const hourFormat = clock.dataset.hourFormat;
        const localTimeContainer = clock.querySelector('[data-local-time]');
        const localDateElement = localTimeContainer.querySelector('[data-date]');
        const localWeekdayElement = localTimeContainer.querySelector('[data-weekday]');
        const localYearElement = localTimeContainer.querySelector('[data-year]');
        const timeZoneContainers = clock.querySelectorAll('[data-time-in-zone]');

        const setLocalTime = makeSettableTimeElement(
            localTimeContainer.querySelector('[data-time]'),
            hourFormat
        );

        updateCallbacks.push((now) => {
            setLocalTime(now);
            localDateElement.textContent = now.getDate() + ' ' + monthNames[now.getMonth()];
            localWeekdayElement.textContent = weekDayNames[now.getDay()];
            localYearElement.textContent = now.getFullYear();
        });

        for (var z = 0; z < timeZoneContainers.length; z++) {
            const timeZoneContainer = timeZoneContainers[z];
            const diffElement = timeZoneContainer.querySelector('[data-time-diff]');

            const setZoneTime = makeSettableTimeElement(
                timeZoneContainer.querySelector('[data-time]'),
                hourFormat
            );

            updateCallbacks.push((now) => {
                const { time, diffInMinutes } = timeInZone(now, timeZoneContainer.dataset.timeInZone);
                setZoneTime(time);
                const { text, title } = zoneDiffText(diffInMinutes);
                diffElement.textContent = text;
                diffElement.title = title;
            });
        }
    }

    const updateClocks = () => {
        const now = new Date();

        for (var i = 0; i < updateCallbacks.length; i++)
            updateCallbacks[i](now);

        setTimeout(updateClocks, (60 - now.getSeconds()) * 1000);
    };

    updateClocks();
}

async function setupCalendars() {
    const elems = document.getElementsByClassName("calendar");
    if (elems.length == 0) return;

    // TODO: implement prefetching, currently loads as a nasty waterfall of requests
    const calendar = await import ('./calendar.js');

    for (let i = 0; i < elems.length; i++)
        calendar.default(elems[i]);
}

async function setupTodos() {
    const elems = Array.from(document.getElementsByClassName("todo"));
    if (elems.length == 0) return;

    const todo = await import ('./todo.js');

    for (let i = 0; i < elems.length; i++){
        todo.default(elems[i]);
    }
}

function setupTruncatedElementTitles() {
    const elements = document.querySelectorAll(".text-truncate, .single-line-titles .title, .text-truncate-2-lines, .text-truncate-3-lines");

    if (elements.length == 0) {
        return;
    }

    for (let i = 0; i < elements.length; i++) {
        const element = elements[i];
        if (element.getAttribute("title") === null)
            element.title = element.innerText.trim().replace(/\s+/g, " ");
    }
}

async function changeTheme(key, onChanged) {
    const themeStyleElem = find("#theme-style");

    const response = await fetch(`${pageData.baseURL}/api/set-theme/${key}`, {
        method: "POST",
    });

    if (response.status != 200) {
        alert("Failed to set theme: " + response.statusText);
        return;
    }
    const newThemeStyle = await response.text();

    const tempStyle = elem("style")
        .html("* { transition: none !important; }")
        .appendTo(document.head);

    themeStyleElem.html(newThemeStyle);
    document.documentElement.setAttribute("data-theme", key);
    document.documentElement.setAttribute("data-scheme", response.headers.get("X-Scheme"));
    typeof onChanged == "function" && onChanged();
    setTimeout(() => { tempStyle.remove(); }, 10);
}

function initThemePicker() {
    const themeChoicesInMobileNav = find(".mobile-navigation .theme-choices");
    if (!themeChoicesInMobileNav) return;

    const themeChoicesInHeader = find(".header-container .theme-choices");

    if (themeChoicesInHeader) {
        themeChoicesInHeader.replaceWith(
            themeChoicesInMobileNav.cloneNode(true)
        );
    }

    const presetElems = findAll(".theme-choices .theme-preset");
    let themePreviewElems = document.getElementsByClassName("current-theme-preview");
    let isLoading = false;

    function syncThemePreset() {
        presetElems.forEach((e) => {
            const isActive = e.dataset.key == pageData.theme;
            e.classList.toggle("current", isActive);
            e.setAttribute("aria-pressed", isActive ? "true" : "false");
        });
    }
    syncThemePreset();

    presetElems.forEach((presetElement) => {
        const themeKey = presetElement.dataset.key;

        if (themeKey === undefined) {
            return;
        }

        if (themeKey == pageData.theme) {
            presetElement.classList.add("current");
        }

        presetElement.addEventListener("click", () => {
            if (themeKey == pageData.theme) return;
            if (isLoading) return;

            isLoading = true;
            changeTheme(themeKey, function() {
                isLoading = false;
                pageData.theme = themeKey;
                syncThemePreset();

                Array.from(themePreviewElems).forEach((preview) => {
                    const button = preview.querySelector(".theme-preset");
                    const clone = presetElement.cloneNode(true);

                    clone.removeAttribute("aria-pressed");
                    clone.setAttribute("aria-label", "Change theme");

                    button.replaceWith(clone);
                });
            });
        });
    });
}

function setupDynamicHostLinks(root = document) {
    const host = window.location.hostname;
    if (!host || host === "127.0.0.1" || host === "localhost") {
        return;
    }
    const links = root.querySelectorAll("[data-dynamic-host-url]");
    for (let i = 0; i < links.length; i++) {
        const a = links[i];
        try {
            const u = new URL(a.dataset.dynamicHostUrl, window.location.origin);
            u.hostname = host;
            a.href = u.toString();
        } catch (_) {
            // Keep original href
        }
    }
}

function setupLabThemeSwitcher() {
    const switcher = document.getElementById("lab-theme-switcher");
    const btn = document.getElementById("lab-theme-btn");
    const menu = document.getElementById("lab-theme-menu");
    if (!switcher || !btn || !menu) return;

    const themes = Array.isArray(window.__labThemes) ? window.__labThemes : [];
    const bySlug = Object.create(null);
    for (let i = 0; i < themes.length; i++) {
        bySlug[themes[i].slug] = themes[i];
    }

    const swatchEl = document.getElementById("lab-theme-btn-swatch");
    const labelEl = document.getElementById("lab-theme-btn-label");
    const optButtons = menu.querySelectorAll(".lab-theme-opt[data-theme-slug]");

    function syncUI(slug) {
        const meta = bySlug[slug] || bySlug["high-contrast"] || themes[0];
        if (meta && swatchEl) {
            swatchEl.style.setProperty("--sw-bg", meta.bg);
            swatchEl.style.setProperty("--sw-card", meta.card);
            swatchEl.style.setProperty("--sw-accent", meta.accent);
        }
        if (meta && labelEl) {
            labelEl.textContent = meta.name;
        }
        for (let i = 0; i < optButtons.length; i++) {
            const opt = optButtons[i];
            const active = opt.dataset.themeSlug === (meta?.slug || slug);
            opt.classList.toggle("is-active", active);
            opt.setAttribute("aria-selected", active ? "true" : "false");
        }
    }

    // Migrate removed "default" storage cleanly onto "high-contrast"
    try {
        if ((localStorage.getItem("lab-theme") || "").trim().toLowerCase() === "default") {
            localStorage.setItem("lab-theme", "high-contrast");
            document.cookie = "lab_theme=high-contrast; path=/; max-age=31536000; SameSite=Lax";
        }
    } catch (_) {}

    // Reconcile SSR DOM with any theme applied by the <head> localStorage bootstrap
    const initialSlug = document.documentElement.getAttribute("data-lab-theme") || "high-contrast";
    syncUI(initialSlug);
    // Clear any temporary inline bg color set by the <head> bootstrap once CSS is active
    requestAnimationFrame(() => {
        document.documentElement.style.removeProperty("background-color");
    });

    function openMenu() {
        menu.hidden = false;
        btn.setAttribute("aria-expanded", "true");
        switcher.classList.add("is-open");
    }

    function closeMenu() {
        if (menu.hidden) return;
        menu.hidden = true;
        btn.setAttribute("aria-expanded", "false");
        switcher.classList.remove("is-open");
    }

    btn.addEventListener("click", (e) => {
        e.stopPropagation();
        if (menu.hidden) {
            openMenu();
        } else {
            closeMenu();
        }
    });

    document.addEventListener("click", (e) => {
        if (!switcher.contains(e.target)) {
            closeMenu();
        }
    });

    document.addEventListener("keydown", (e) => {
        if (e.key === "Escape" && !menu.hidden) {
            closeMenu();
            btn.focus();
        }
    });

    let switchSeq = 0;

    function commitThemeDOM(meta, newLink, oldLink) {
        const noTrans = document.createElement("style");
        noTrans.textContent = "*, *::before, *::after { transition: none !important; }";
        document.head.appendChild(noTrans);

        document.documentElement.setAttribute("data-lab-theme", meta.slug);
        document.documentElement.setAttribute("data-scheme", meta.scheme);
        document.documentElement.style.removeProperty("background-color");
        pageData.labTheme = meta.slug;

        const cs = document.querySelector('meta[name="color-scheme"]');
        if (cs) cs.setAttribute("content", meta.scheme);
        const tc = document.querySelector('meta[name="theme-color"]');
        if (tc) tc.setAttribute("content", meta.bg);

        if (oldLink && oldLink !== newLink) {
            oldLink.remove();
        }
        if (newLink) {
            newLink.id = "lab-theme-css";
        }

        syncUI(meta.slug);

        // Force reflow while transitions are disabled, then restore
        void document.documentElement.offsetHeight;
        requestAnimationFrame(() => noTrans.remove());
    }

    function applyLabTheme(slug) {
        const meta = bySlug[slug];
        if (!meta) return;

        const seq = ++switchSeq;
        const currentSlug = document.documentElement.getAttribute("data-lab-theme") || "high-contrast";

        try {
            localStorage.setItem("lab-theme", meta.slug);
        } catch (_) {}
        try {
            document.cookie = "lab_theme=" + encodeURIComponent(meta.slug) + "; path=/; max-age=31536000; SameSite=Lax";
        } catch (_) {}

        // If user explicitly chooses a theme while on a ?theme= preview URL, clear the query param
        try {
            const url = new URL(window.location.href);
            if (url.searchParams.has("theme")) {
                url.searchParams.delete("theme");
                window.history.replaceState(null, "", url.toString());
            }
        } catch (_) {}

        if (meta.slug === currentSlug) {
            syncUI(meta.slug);
            closeMenu();
            return;
        }

        const oldLink = document.getElementById("lab-theme-css");
        if (!meta.cssUrl) {
            commitThemeDOM(meta, null, oldLink);
            closeMenu();
            return;
        }

        const newLink = document.createElement("link");
        newLink.rel = "stylesheet";
        newLink.href = meta.cssUrl;

        let settled = false;
        const finish = () => {
            if (settled) return;
            settled = true;
            if (seq !== switchSeq) {
                newLink.remove();
                return;
            }
            commitThemeDOM(meta, newLink, oldLink);
        };

        newLink.addEventListener("load", finish, { once: true });
        newLink.addEventListener("error", finish, { once: true });
        document.head.appendChild(newLink);
        setTimeout(finish, 400);
        closeMenu();
    }

    for (let i = 0; i < optButtons.length; i++) {
        optButtons[i].addEventListener("click", () => {
            applyLabTheme(optButtons[i].dataset.themeSlug);
        });
    }
}

const LAB_REFRESH_STORAGE_KEY = "lab-refresh";
const LAB_REFRESH_COOKIE_NAME = "lab_refresh";

function normalizeLabRefresh(raw) {
    const v = String(raw ?? "").trim().toLowerCase();
    switch (v) {
        case "1s":
        case "1":
        case "1000":
        case "1000ms":
            return { key: "1s", ms: 1000, label: "1 秒" };
        case "2s":
        case "2":
        case "2000":
        case "2000ms":
            return { key: "2s", ms: 2000, label: "2 秒" };
        case "5s":
        case "5":
        case "5000":
        case "5000ms":
            return { key: "5s", ms: 5000, label: "5 秒" };
        case "10s":
        case "10":
        case "10000":
        case "10000ms":
            return { key: "10s", ms: 10000, label: "10 秒" };
        case "30s":
        case "30":
        case "30000":
        case "30000ms":
            return { key: "30s", ms: 30000, label: "30 秒" };
        case "off":
        case "pause":
        case "paused":
        case "0":
        case "0s":
        case "0ms":
        case "none":
        case "false":
        case "暂停":
            return { key: "off", ms: 0, label: "暂停" };
        default:
            return { key: "1s", ms: 1000, label: "1 秒" };
    }
}

function readCookieValue(name) {
    const prefix = name + "=";
    const part = document.cookie.split("; ").find(p => p.startsWith(prefix));
    if (!part) return "";
    try {
        return decodeURIComponent(part.slice(prefix.length));
    } catch (_) {
        return part.slice(prefix.length);
    }
}

function writeLabRefreshCookie(key) {
    try {
        document.cookie = LAB_REFRESH_COOKIE_NAME + "=" + encodeURIComponent(key) +
            "; path=/; max-age=31536000; SameSite=Lax" +
            (location.protocol === "https:" ? "; Secure" : "");
    } catch (_) {}
}

function readLabRefreshPreference() {
    try {
        const params = new URLSearchParams(window.location.search);
        if (params.has("refresh")) {
            return normalizeLabRefresh(params.get("refresh"));
        }
    } catch (_) {}

    let stored = "";
    try {
        stored = localStorage.getItem(LAB_REFRESH_STORAGE_KEY) || localStorage.getItem(LAB_REFRESH_COOKIE_NAME) || "";
    } catch (_) {}

    if (!stored) {
        stored = readCookieValue(LAB_REFRESH_COOKIE_NAME);
    }

    const pref = normalizeLabRefresh(stored || "1s");
    try {
        localStorage.setItem(LAB_REFRESH_STORAGE_KEY, pref.key);
    } catch (_) {}
    writeLabRefreshCookie(pref.key);
    return pref;
}

function saveLabRefreshPreference(raw) {
    const pref = normalizeLabRefresh(raw);
    try {
        localStorage.setItem(LAB_REFRESH_STORAGE_KEY, pref.key);
        localStorage.setItem(LAB_REFRESH_COOKIE_NAME, pref.key);
    } catch (_) {}
    writeLabRefreshCookie(pref.key);
    return pref;
}

let currentLabRefresh = readLabRefreshPreference();
let triggerImmediateLabRefresh = null;

function updateLiveIndicator(ok) {
    const dot = document.getElementById("lab-live-dot");
    const text = document.getElementById("lab-live-time");
    if (!dot || !text) return;

    if (currentLabRefresh.ms <= 0) {
        dot.className = "lab-status-dot lab-status-idle";
        text.textContent = "已暂停";
        return;
    }

    if (ok) {
        dot.className = "lab-status-dot lab-status-ok";
        const now = new Date();
        const hours24 = now.getHours();
        const period = hours24 < 12 ? "上午" : "下午";
        const hours12 = hours24 % 12 || 12;
        const mm = String(now.getMinutes()).padStart(2, "0");
        const ss = String(now.getSeconds()).padStart(2, "0");
        text.textContent = `${period} ${hours12}:${mm}:${ss}`;
    } else {
        dot.className = "lab-status-dot lab-status-warn";
        text.textContent = "同步延迟";
    }
}

function updateLabPreferences(key, update) {
    const name = "lab_prefs=";
    const cookie = document.cookie.split("; ").find(part => part.startsWith(name));
    let preferences;
    try {
        preferences = JSON.parse(decodeURIComponent(cookie?.slice(name.length) || "{}"));
    } catch {
        preferences = {};
    }
    preferences = { w: Object.assign(Object.create(null), preferences?.w) };
    const value = update(preferences.w[key] || {});
    if (value) preferences.w[key] = value;
    else delete preferences.w[key];
    const encoded = encodeURIComponent(JSON.stringify(preferences));
    if (encoded.length > 3900) return false;
    document.cookie = name + encoded + "; path=" + (pageData.baseURL || "/") +
        "; max-age=31536000; SameSite=Lax" + (location.protocol === "https:" ? "; Secure" : "");
    return true;
}

function setupLabTrainingSelection(pageContentElement) {
    pageContentElement.addEventListener("change", event => {
        const target = event.target;
        if (!target.matches("[data-lab-training-run], [data-lab-training-tag]")) return;
        const controls = target.closest("[data-lab-training-slot]");
        const key = controls.closest("[data-lab-widget-key]").dataset.labWidgetKey;
        const run = controls.querySelector("[data-lab-training-run]").value;
        if (!run) return;
        const selected = JSON.parse(run);
        selected.tag = controls.querySelector("[data-lab-training-tag]").value;
        const slot = controls.dataset.labTrainingSlot;
        const saved = updateLabPreferences(key, value => ({ ...value, t: { ...value.t, [slot]: selected } }));
        if (saved) {
            if (typeof triggerImmediateLabRefresh === "function") {
                target.blur();
                triggerImmediateLabRefresh(true);
            } else {
                location.reload();
            }
        } else {
            const feedback = controls.querySelector("[role=status]");
            feedback.textContent = "浏览器设置已满，请先恢复部分组件的配置。";
        }
    });
}

function setupLabWidgetSettings(pageContentElement) {
    const labels = {
        default: "默认布局", bar: "计量条", graph: "曲线", text: "文字",
        gauge: "环形仪表", heatmap: "热图", compact: "紧凑", detailed: "详细",
    };
    const dialog = elem("dialog").classes("lab-settings");
    dialog.setAttribute("aria-label", "显示设置");
    document.body.append(dialog);
    let opener;

    function selectField(label, values, selected) {
        const field = elem("label").classes("lab-settings-field");
        const select = elem("select");
        select.setAttribute("aria-label", label);
        for (const [value, text] of values) {
            select.add(new Option(text, value, false, value === selected));
        }
        field.append(label, select);
        return [field, select];
    }

    dialog.addEventListener("close", () => {
        opener?.setAttribute("aria-expanded", "false");
        if (opener?.isConnected) opener.focus({ preventScroll: true });
    });

    pageContentElement.addEventListener("click", event => {
        const button = event.target.closest("[data-lab-wcfg]");
        if (!button || dialog.open) return;
        const settings = JSON.parse(button.dataset.labWcfg);
        const form = elem("form");
        const title = elem("h3");
        title.textContent = settings.title;
        const [modeField, mode] = selectField("样式", settings.modes.map(m => [m, labels[m]]), settings.mode);
        form.append(title, modeField);

        let history;
        if (settings.histories) {
            const [field, select] = selectField("时间范围", settings.histories.map(h => [h, h]), settings.history);
            history = select;
            form.append(field);
        }
        const metrics = [];
        for (const item of settings.metrics || []) {
            const row = elem("div").classes("lab-settings-metric");
            const label = elem("label");
            const visible = elem("input");
            visible.type = "checkbox";
            visible.checked = item.v;
            label.append(visible, " ", item.l);
            const [, select] = selectField(item.l + "样式",
                [["default", "默认"], ...item.a.map(m => [m, labels[m]])], item.m || "default");
            row.append(label, select);
            form.append(row);
            metrics.push({ key: item.k, visible, mode: select });
        }

        const feedback = elem("p").classes("lab-settings-feedback");
        feedback.setAttribute("aria-live", "polite");
        if (settings.preview) feedback.textContent = "当前网址正在预览设置，不会覆盖本地保存。";
        const actions = elem("div").classes("lab-settings-actions");
        const reset = elem("button");
        const cancel = elem("button");
        const submit = elem("button");
        reset.type = cancel.type = "button";
        reset.textContent = "恢复默认";
        cancel.textContent = "取消";
        submit.textContent = "保存";
        reset.addEventListener("click", () => {
            if (updateLabPreferences(settings.key, () => null)) {
                dialog.close();
                if (typeof triggerImmediateLabRefresh === "function") triggerImmediateLabRefresh(true);
                else location.reload();
            }
        });
        cancel.addEventListener("click", () => dialog.close());
        actions.append(reset, cancel, submit);
        form.append(feedback, actions);
        form.addEventListener("submit", event => {
            event.preventDefault();
            const show = metrics.filter(item => item.visible.checked).map(item => item.key);
            if (metrics.length && !show.length) {
                feedback.textContent = "请至少保留一个指标。";
                return;
            }
            const value = { d: mode.value };
            if (history) value.h = history.value;
            if (metrics.length) {
                value.s = show;
                value.m = Object.fromEntries(metrics.map(item => [item.key, item.mode.value]));
            }
            if (updateLabPreferences(settings.key, previous => ({ ...previous, ...value }))) {
                dialog.close();
                if (typeof triggerImmediateLabRefresh === "function") triggerImmediateLabRefresh(true);
                else location.reload();
            } else {
                feedback.textContent = "浏览器设置已满，请先恢复部分组件的配置。";
            }
        });
        dialog.replaceChildren(form);
        opener = button;
        opener.setAttribute("aria-expanded", "true");
        dialog.showModal();
    });
}

function getMorphNodeKey(el) {
    if (!el || el.nodeType !== 1) return "";
    const ds = el.dataset;
    if (ds) {
        if (ds.labWidgetId) return "w:" + ds.labWidgetId;
        if (ds.labWidgetKey) return "wk:" + ds.labWidgetKey;
        if (ds.labPart) return "p:" + ds.labPart;
        if (ds.labDockerRow) return "dr:" + ds.labDockerRow;
        if (ds.labDetail) return "d:" + ds.labDetail;
        if (ds.labTrainingSlot !== undefined) return "ts:" + ds.labTrainingSlot;
    }
    if (el.id) return "id:" + el.id;
    return "";
}

function syncElementAttributes(targetEl, srcEl) {
    preserveLabLayoutAttrs(targetEl, srcEl);
    const isDetails = targetEl.tagName === "DETAILS";
    const targetAttrs = targetEl.attributes;
    for (let i = targetAttrs.length - 1; i >= 0; i--) {
        const name = targetAttrs[i].name;
        if (isDetails && name === "open") continue;
        if (!srcEl.hasAttribute(name)) {
            targetEl.removeAttribute(name);
        }
    }
    const srcAttrs = srcEl.attributes;
    for (let i = 0; i < srcAttrs.length; i++) {
        const attr = srcAttrs[i];
        if (isDetails && attr.name === "open") continue;
        if (targetEl.getAttribute(attr.name) !== attr.value) {
            targetEl.setAttribute(attr.name, attr.value);
        }
    }
}

function morphElement(targetEl, srcEl) {
    if (!targetEl || !srcEl) return;
    if (targetEl.tagName !== srcEl.tagName) {
        targetEl.replaceWith(srcEl.cloneNode(true));
        return;
    }
    if (targetEl.tagName === "DETAILS") {
        const wasOpen = targetEl.open;
        syncElementAttributes(targetEl, srcEl);
        morphChildren(targetEl, srcEl);
        if (targetEl.open !== wasOpen) {
            targetEl.open = wasOpen;
        }
        return;
    }
    if (targetEl.tagName === "SELECT") {
        if (document.activeElement === targetEl) return;
        const prevVal = targetEl.value;
        syncElementAttributes(targetEl, srcEl);
        morphChildren(targetEl, srcEl);
        if (prevVal && !srcEl.querySelector("option[selected]")) {
            for (let i = 0; i < targetEl.options.length; i++) {
                if (targetEl.options[i].value === prevVal) {
                    targetEl.value = prevVal;
                    break;
                }
            }
        }
        return;
    }

    const savedTop = targetEl.scrollTop;
    const savedLeft = targetEl.scrollLeft;

    syncElementAttributes(targetEl, srcEl);
    morphChildren(targetEl, srcEl);

    if (savedTop > 0 || savedLeft > 0) {
        targetEl.scrollTop = savedTop;
        targetEl.scrollLeft = savedLeft;
    }
}

function morphChildren(targetParent, srcParent) {
    for (let n = targetParent.firstChild; n; ) {
        const next = n.nextSibling;
        if (n.nodeType === 8) targetParent.removeChild(n);
        n = next;
    }

    const keyedMap = new Map();
    for (let c = targetParent.firstElementChild; c; c = c.nextElementSibling) {
        const k = getMorphNodeKey(c);
        if (k) keyedMap.set(k, c);
    }

    const srcNodes = [];
    for (let n = srcParent.firstChild; n; n = n.nextSibling) {
        if (n.nodeType !== 8) srcNodes.push(n);
    }

    for (let i = 0; i < srcNodes.length; i++) {
        const srcNode = srcNodes[i];
        const curNode = targetParent.childNodes[i] || null;

        if (srcNode.nodeType === 3) {
            if (curNode && curNode.nodeType === 3) {
                if (curNode.nodeValue !== srcNode.nodeValue) {
                    curNode.nodeValue = srcNode.nodeValue;
                }
            } else {
                targetParent.insertBefore(srcNode.cloneNode(false), curNode);
            }
            continue;
        }

        if (srcNode.nodeType === 1) {
            const key = getMorphNodeKey(srcNode);
            const matched = key ? keyedMap.get(key) : null;
            if (matched) {
                keyedMap.delete(key);
                if (matched !== curNode) {
                    targetParent.insertBefore(matched, curNode);
                }
                morphElement(matched, srcNode);
            } else if (curNode && curNode.nodeType === 1 && curNode.tagName === srcNode.tagName && !getMorphNodeKey(curNode)) {
                morphElement(curNode, srcNode);
            } else {
                targetParent.insertBefore(srcNode.cloneNode(true), curNode);
            }
            continue;
        }
    }

    while (targetParent.childNodes.length > srcNodes.length) {
        targetParent.removeChild(targetParent.lastChild);
    }
}

function morphInnerHTML(targetEl, htmlStr) {
    const tpl = document.createElement("template");
    tpl.innerHTML = htmlStr;
    const savedTop = targetEl.scrollTop;
    const savedLeft = targetEl.scrollLeft;
    morphChildren(targetEl, tpl.content);
    if (savedTop > 0 || savedLeft > 0) {
        targetEl.scrollTop = savedTop;
        targetEl.scrollLeft = savedLeft;
    }
}

function detailsKeyForElement(details, index) {
    const widget = details.closest("[data-lab-widget-key], [data-lab-widget-id]");
    const wKey = widget?.dataset.labWidgetKey || widget?.dataset.labWidgetId || "";
    const label = details.dataset.labDetail || details.querySelector("summary")?.textContent.trim() || index;
    return wKey + ":" + label;
}

function snapshotInteractiveState(rootEl) {
    const detailsState = new Map();
    rootEl.querySelectorAll("details").forEach((details, index) => {
        const scroller = details.querySelector(".lab-output-full, .lab-log-pre, .lab-event-list, .lab-tmux-tail, .lab-docker-logs");
        detailsState.set(detailsKeyForElement(details, index), {
            open: details.open,
            top: scroller ? scroller.scrollTop : 0,
            left: scroller ? scroller.scrollLeft : 0,
        });
    });

    const scrollables = [];
    rootEl.querySelectorAll(".lab-output-full, .lab-log-pre, .lab-tmux-tail, .lab-docker-logs, .hide-scrollbars, [data-lab-part]").forEach(el => {
        if (el.scrollTop > 0 || el.scrollLeft > 0) {
            scrollables.push({
                part: el.dataset.labPart || "",
                detail: el.closest("details")?.dataset.labDetail || "",
                cls: el.className,
                top: el.scrollTop,
                left: el.scrollLeft,
            });
        }
    });

    return { detailsState, scrollables };
}

function restoreInteractiveState(rootEl, snapshot) {
    if (!snapshot) return;
    rootEl.querySelectorAll("details").forEach((details, index) => {
        const state = snapshot.detailsState.get(detailsKeyForElement(details, index));
        if (!state) return;
        if (details.open !== state.open) {
            details.open = state.open;
        }
        const scroller = details.querySelector(".lab-output-full, .lab-log-pre, .lab-event-list, .lab-tmux-tail, .lab-docker-logs");
        if (scroller && state.open && (state.top > 0 || state.left > 0)) {
            scroller.scrollTop = state.top;
            scroller.scrollLeft = state.left;
        }
    });

    for (let i = 0; i < snapshot.scrollables.length; i++) {
        const item = snapshot.scrollables[i];
        let target = null;
        if (item.part) {
            target = rootEl.querySelector(`[data-lab-part="${item.part}"]`);
        } else if (item.detail) {
            const det = rootEl.querySelector(`details[data-lab-detail="${item.detail}"]`);
            target = det?.querySelector(".lab-output-full, .lab-log-pre, .lab-tmux-tail, .lab-docker-logs");
        }
        if (target) {
            target.scrollTop = item.top;
            target.scrollLeft = item.left;
        }
    }
}

function findPartInWidget(widgetEl, partKey) {
    const candidates = widgetEl.querySelectorAll("[data-lab-part]");
    for (let i = 0; i < candidates.length; i++) {
        if (candidates[i].dataset.labPart === partKey) {
            return candidates[i];
        }
    }
    return null;
}

function applyLabDeltaToDOM(pageContentElement, widgets) {
    if (!Array.isArray(widgets) || widgets.length === 0) return false;

    const savedWinX = window.scrollX;
    const savedWinY = window.scrollY;
    const lockedWidgets = [];
    let anyMutated = false;

    for (let i = 0; i < widgets.length; i++) {
        const w = widgets[i];
        let widgetEl = pageContentElement.querySelector(`[data-lab-widget-id="${w.id}"]`);
        if (!widgetEl && w.key) {
            widgetEl = pageContentElement.querySelector(`[data-lab-widget-key="${w.key}"]`);
        }
        if (!widgetEl) continue;

        const prevHeight = widgetEl.offsetHeight;
        if (prevHeight > 0) {
            widgetEl.style.minHeight = prevHeight + "px";
            lockedWidgets.push(widgetEl);
        }

        const snap = snapshotInteractiveState(widgetEl);

        if (w.parts && typeof w.parts === "object") {
            const entries = Object.entries(w.parts);
            for (let j = 0; j < entries.length; j++) {
                const [partKey, partHTML] = entries[j];
                const partEl = findPartInWidget(widgetEl, partKey);
                if (partEl) {
                    morphInnerHTML(partEl, partHTML);
                    anyMutated = true;
                }
            }
        } else if (typeof w.html === "string" && w.html.trim() !== "") {
            const tpl = document.createElement("template");
            tpl.innerHTML = w.html.trim();
            const newWidgetEl = tpl.content.firstElementChild;
            if (newWidgetEl) {
                morphElement(widgetEl, newWidgetEl);
                anyMutated = true;
            }
        }

        restoreInteractiveState(widgetEl, snap);
        syncLabTmuxAfterDelta(widgetEl);
        syncLabDockerAfterDelta(widgetEl);
        updateRelativeTimeForElements(widgetEl.querySelectorAll("[data-dynamic-relative-time]"));
        setupDynamicHostLinks(widgetEl);
    }

    if (anyMutated) {
        reconcileLabLayoutAfterDelta();
        setupTruncatedElementTitles();
    }

    if (window.scrollY !== savedWinY || window.scrollX !== savedWinX) {
        window.scrollTo(savedWinX, savedWinY);
    }

    if (lockedWidgets.length > 0) {
        requestAnimationFrame(() => {
            for (let i = 0; i < lockedWidgets.length; i++) {
                lockedWidgets[i].style.removeProperty("min-height");
            }
            if (window.scrollY !== savedWinY || window.scrollX !== savedWinX) {
                window.scrollTo(savedWinX, savedWinY);
            }
        });
    }

    return anyMutated;
}

function setupLabAutoRefresh(pageContentElement) {
    let inFlight = false;
    let activeTickPromise = null;
    let queuedForcedPromise = null;
    let lastRefreshAt = Date.now();
    let timerId = null;
    let labState = initialLabState || "";

    const selectEl = document.getElementById("lab-refresh-select");
    if (selectEl) {
        selectEl.value = currentLabRefresh.key;
        selectEl.addEventListener("change", () => {
            currentLabRefresh = saveLabRefreshPreference(selectEl.value);
            selectEl.value = currentLabRefresh.key;
            if (currentLabRefresh.ms <= 0) {
                if (timerId !== null) {
                    clearTimeout(timerId);
                    timerId = null;
                }
                updateLiveIndicator(true);
            } else {
                tick(false);
            }
        });
    }

    function scheduleNext() {
        if (timerId !== null) {
            clearTimeout(timerId);
            timerId = null;
        }
        if (document.hidden || currentLabRefresh.ms <= 0) {
            return;
        }
        timerId = setTimeout(() => tick(false), currentLabRefresh.ms);
    }

    function triggerForcedAfterCurrent() {
        if (!queuedForcedPromise) {
            const waitTarget = activeTickPromise;
            queuedForcedPromise = (async () => {
                try {
                    if (waitTarget) {
                        await waitTarget;
                    }
                } finally {
                    queuedForcedPromise = null;
                }
                if (!document.hidden) {
                    return tick(true);
                }
            })();
        }
        return queuedForcedPromise;
    }

    async function tick(forceFullCheck = false) {
        if (timerId !== null) {
            clearTimeout(timerId);
            timerId = null;
        }
        if (document.hidden) {
            scheduleNext();
            return;
        }
        if (inFlight) {
            if (forceFullCheck) {
                return triggerForcedAfterCurrent();
            }
            scheduleNext();
            return;
        }
        if (!forceFullCheck) {
            if (currentLabRefresh.ms <= 0) {
                updateLiveIndicator(true);
                return;
            }
            if (document.querySelector(".lab-settings[open]") ||
                document.activeElement?.matches(".lab-training-controls select, #lab-refresh-select") ||
                isLabLayoutInteracting()) {
                scheduleNext();
                return;
            }
            const sel = window.getSelection && window.getSelection();
            if (sel && sel.toString().length > 0) {
                scheduleNext();
                return;
            }
        }

        inFlight = true;
        const run = (async () => {
            try {
                const headers = {};
                if (labState && !forceFullCheck) {
                    headers["X-Lab-State"] = labState;
                }
                const response = await fetch(`${pageData.baseURL}/api/lab/pages/${pageData.slug}/delta/${location.search}`, {
                    headers,
                    cache: "no-store",
                    redirect: "manual",
                });
                if (!response.ok) {
                    updateLiveIndicator(false);
                    return;
                }
                const delta = await response.json();
                if (delta && typeof delta.state === "string" && delta.state !== "") {
                    labState = delta.state;
                }
                if (delta && Array.isArray(delta.widgets) && delta.widgets.length > 0) {
                    applyLabDeltaToDOM(pageContentElement, delta.widgets);
                }
                lastRefreshAt = Date.now();
                updateLiveIndicator(true);
            } catch (_) {
                updateLiveIndicator(false);
            } finally {
                inFlight = false;
                activeTickPromise = null;
                scheduleNext();
            }
        })();
        activeTickPromise = run;
        return run;
    }

    triggerImmediateLabRefresh = (force = true) => tick(force);

    updateLiveIndicator(true);
    scheduleNext();

    document.addEventListener("visibilitychange", () => {
        if (document.hidden) {
            if (timerId !== null) {
                clearTimeout(timerId);
                timerId = null;
            }
        } else if (currentLabRefresh.ms > 0) {
            // Immediately refresh once when returning to visible tab / unlocking phone screen
            tick(false);
        }
    });

    window.addEventListener("pageshow", event => {
        if (event.persisted && !document.hidden && currentLabRefresh.ms > 0) {
            tick(false);
        }
    });
}

const labTmuxSelectedPanes = new Map();

async function loadLabTmuxPaneTail(card, session, pane, btn) {
    const pre = card.querySelector("[data-lab-tmux-tail]");
    if (!pre || !session) return;
    const prevText = pre.textContent;
    if (!labTmuxSelectedPanes.has(session) && !prevText) {
        pre.textContent = "加载中…";
    }
    try {
        const params = new URLSearchParams({ session, lines: "30" });
        if (pane) params.set("pane", pane);
        const res = await fetch(`${pageData.baseURL}/api/lab/tmux/tail?${params.toString()}`, { cache: "no-store" });
        if (!res.ok) return;
        const data = await res.json();
        const activePane = data.pane || pane || "";
        const text = Array.isArray(data.tail) && data.tail.length ? data.tail.join("\n") : "暂无输出";
        labTmuxSelectedPanes.set(session, { pane: activePane, text, fetchedAt: Date.now() });
        if (card.isConnected) {
            pre.textContent = text;
            if (activePane) {
                for (const b of card.querySelectorAll("[data-lab-tmux-pane]")) {
                    b.classList.toggle("is-active", b.dataset.labTmuxPane === activePane);
                }
            }
        }
    } catch (_) {
        if (card.isConnected && !pre.textContent) pre.textContent = prevText || "加载失败";
    }
}

function syncLabTmuxAfterDelta(widgetEl) {
    if (!widgetEl || labTmuxSelectedPanes.size === 0) return;
    for (const card of widgetEl.querySelectorAll(".lab-tmux-card[data-lab-tmux-session]")) {
        const session = card.dataset.labTmuxSession;
        const saved = labTmuxSelectedPanes.get(session);
        if (!saved) continue;
        const pre = card.querySelector("[data-lab-tmux-tail]");
        if (pre && saved.text) pre.textContent = saved.text;
        if (saved.pane) {
            for (const b of card.querySelectorAll("[data-lab-tmux-pane]")) {
                b.classList.toggle("is-active", b.dataset.labTmuxPane === saved.pane);
            }
        }
        if (card.open && Date.now() - saved.fetchedAt > 4000) {
            loadLabTmuxPaneTail(card, session, saved.pane);
        }
    }
}

function setupLabTmuxInteraction(pageContentElement) {
    pageContentElement.addEventListener("click", event => {
        const btn = event.target.closest("[data-lab-tmux-pane]");
        if (!btn) return;
        const card = btn.closest(".lab-tmux-card");
        if (!card) return;
        const session = btn.dataset.labTmuxSession || card.dataset.labTmuxSession;
        const pane = btn.dataset.labTmuxPane;
        for (const b of card.querySelectorAll("[data-lab-tmux-pane]")) {
            b.classList.toggle("is-active", b === btn);
        }
        loadLabTmuxPaneTail(card, session, pane, btn);
    });

    pageContentElement.addEventListener("toggle", event => {
        const card = event.target;
        if (!card?.matches?.(".lab-tmux-card[open]")) return;
        const session = card.dataset.labTmuxSession;
        const saved = labTmuxSelectedPanes.get(session);
        const activeBtn = card.querySelector(".lab-tmux-pane-btn.is-active");
        const pane = saved?.pane || activeBtn?.dataset.labTmuxPane || "";
        loadLabTmuxPaneTail(card, session, pane, activeBtn);
    }, true);
}

const labDockerLogCache = new Map();
const labDockerBusy = new Map();
const labDockerConfirm = new Map();
const labDockerFeedback = new Map();
let labDockerRoot = null;
const LAB_DOCKER_ACTION_LABELS = {
    start: "启动",
    stop: "停止",
    restart: "重启",
    pause: "暂停",
    unpause: "恢复",
};

function findLabDockerCard(id, root = labDockerRoot || document) {
    if (!id || !root?.querySelector) return null;
    return root.querySelector(`.lab-docker-card[data-lab-docker-id="${CSS.escape(id)}"]`);
}

function setLabDockerActionButtonsDisabled(card, disabled) {
    if (!card) return;
    for (const b of card.querySelectorAll("[data-lab-docker-action]")) {
        b.disabled = Boolean(disabled);
    }
}

function applyLabDockerFeedback(card, id) {
    if (!card || !id) return;
    const feedback = card.querySelector("[data-lab-docker-feedback]");
    if (!feedback) return;

    if (labDockerBusy.has(id)) {
        feedback.classList.remove("is-error");
        feedback.textContent = "执行中…";
        return;
    }

    const armed = labDockerConfirm.get(id);
    if (armed) {
        const label = LAB_DOCKER_ACTION_LABELS[armed.action] || armed.action;
        feedback.classList.remove("is-error");
        feedback.textContent = `再次点击确认${label}`;
        return;
    }

    const entry = labDockerFeedback.get(id);
    if (entry) {
        if (entry.expiresAt > Date.now()) {
            feedback.classList.toggle("is-error", Boolean(entry.isError));
            feedback.textContent = entry.text;
            return;
        }
        clearTimeout(entry.timer);
        labDockerFeedback.delete(id);
    }

    feedback.classList.remove("is-error");
    feedback.textContent = "";
}

function setLabDockerFeedback(id, text, isError = false, ttlMs = 3500, card = null) {
    if (!id) return;
    const prev = labDockerFeedback.get(id);
    if (prev) {
        clearTimeout(prev.timer);
        labDockerFeedback.delete(id);
    }
    if (text) {
        const expiresAt = Date.now() + ttlMs;
        const timer = setTimeout(() => {
            const cur = labDockerFeedback.get(id);
            if (cur && cur.timer === timer) {
                labDockerFeedback.delete(id);
                const liveCard = findLabDockerCard(id);
                if (liveCard) {
                    applyLabDockerFeedback(liveCard, id);
                }
            }
        }, ttlMs);
        labDockerFeedback.set(id, { text, isError: Boolean(isError), expiresAt, timer });
    }
    const targetCard = findLabDockerCard(id) || (card?.isConnected ? card : null);
    if (targetCard) {
        applyLabDockerFeedback(targetCard, id);
    }
}

async function loadLabDockerLogs(card, force = false, showFeedback = force) {
    const id = card?.dataset?.labDockerId;
    const pre = card?.querySelector("[data-lab-docker-logs]");
    if (!id || !pre) return;

    const cached = labDockerLogCache.get(id);
    if (!cached && !force) {
        pre.textContent = "加载日志中…";
    }

    const widgetId = card.dataset.labDockerWidget || "";
    const lines = card.dataset.labDockerLines || "50";
    const params = new URLSearchParams({ id, lines });
    if (widgetId) params.set("widget", widgetId);

    if (showFeedback && !labDockerBusy.has(id)) {
        setLabDockerFeedback(id, "刷新日志中…", false, 5000, card);
    }

    try {
        const res = await fetch(`${pageData.baseURL}/api/lab/docker/logs?${params.toString()}`, { cache: "no-store" });
        const data = await res.json().catch(() => ({}));
        const liveCard = findLabDockerCard(id) || (card.isConnected ? card : null);
        const livePre = liveCard?.querySelector("[data-lab-docker-logs]");
        if (!res.ok) {
            if (livePre && !cached) {
                livePre.textContent = data.error || "加载日志失败";
            }
            if (showFeedback && !labDockerBusy.has(id)) {
                setLabDockerFeedback(id, data.error || "加载日志失败", true, 3500, liveCard);
            }
            return;
        }

        const text = Array.isArray(data.lines) && data.lines.length ? data.lines.join("\n") : "暂无日志";
        const wasNearBottom = livePre ? (livePre.scrollHeight - livePre.scrollTop - livePre.clientHeight < 24) : true;
        labDockerLogCache.set(id, { text, fetchedAt: Date.now() });
        if (livePre) {
            livePre.textContent = text;
            if (!cached || wasNearBottom) {
                livePre.scrollTop = livePre.scrollHeight;
            }
        }
        if (showFeedback && !labDockerBusy.has(id) && labDockerFeedback.get(id)?.text === "刷新日志中…") {
            setLabDockerFeedback(id, "", false, 0, liveCard);
        }
    } catch (_) {
        const liveCard = findLabDockerCard(id) || (card.isConnected ? card : null);
        const livePre = liveCard?.querySelector("[data-lab-docker-logs]");
        if (livePre && !cached) {
            livePre.textContent = "加载日志失败";
        }
        if (showFeedback && !labDockerBusy.has(id)) {
            setLabDockerFeedback(id, "日志请求失败", true, 3500, liveCard);
        }
    }
}

function syncLabDockerAfterDelta(widgetEl) {
    if (!widgetEl) return;
    for (const card of widgetEl.querySelectorAll(".lab-docker-card[data-lab-docker-id]")) {
        const id = card.dataset.labDockerId;
        if (!id) continue;

        const saved = labDockerLogCache.get(id);
        const pre = card.querySelector("[data-lab-docker-logs]");
        if (pre && saved?.text) {
            pre.textContent = saved.text;
        }
        if (card.open && (!saved || Date.now() - saved.fetchedAt > 5000)) {
            loadLabDockerLogs(card, false, false);
        }

        setLabDockerActionButtonsDisabled(card, labDockerBusy.has(id));

        const armed = labDockerConfirm.get(id);
        if (armed) {
            const btn = card.querySelector(`[data-lab-docker-action="${armed.action}"]`);
            if (btn) {
                btn.classList.add("is-confirm");
                btn.textContent = `确认${LAB_DOCKER_ACTION_LABELS[armed.action] || armed.action}?`;
            }
        }

        applyLabDockerFeedback(card, id);
    }
}

function clearLabDockerConfirm(card, id) {
    const armed = labDockerConfirm.get(id);
    if (armed) {
        clearTimeout(armed.timer);
        labDockerConfirm.delete(id);
    }
    if (card) {
        for (const b of card.querySelectorAll("[data-lab-docker-action]")) {
            b.classList.remove("is-confirm");
            const act = b.dataset.labDockerAction;
            if (LAB_DOCKER_ACTION_LABELS[act]) {
                b.textContent = LAB_DOCKER_ACTION_LABELS[act];
            }
        }
    }
}

function setupLabDockerInteraction(pageContentElement) {
    labDockerRoot = pageContentElement;

    pageContentElement.addEventListener("toggle", event => {
        const card = event.target;
        if (!card?.matches?.(".lab-docker-card[open]")) return;
        loadLabDockerLogs(card, false, false);
    }, true);

    pageContentElement.addEventListener("click", async event => {
        const refreshBtn = event.target.closest("[data-lab-docker-log-refresh]");
        if (refreshBtn) {
            const card = refreshBtn.closest(".lab-docker-card");
            if (card) loadLabDockerLogs(card, true, true);
            return;
        }

        const btn = event.target.closest("[data-lab-docker-action]");
        if (!btn || btn.disabled) return;
        const card = btn.closest(".lab-docker-card");
        if (!card) return;

        const id = card.dataset.labDockerId;
        const widgetId = Number(card.dataset.labDockerWidget || 0);
        const action = btn.dataset.labDockerAction;
        if (!id || !action || labDockerBusy.has(id)) return;

        const label = LAB_DOCKER_ACTION_LABELS[action] || action;

        if (btn.dataset.labDockerConfirm === "1") {
            const armed = labDockerConfirm.get(id);
            if (!armed || armed.action !== action) {
                clearLabDockerConfirm(card, id);
                btn.classList.add("is-confirm");
                btn.textContent = `确认${label}?`;
                const timer = setTimeout(() => {
                    const cur = labDockerConfirm.get(id);
                    if (!cur || cur.timer !== timer) return;
                    labDockerConfirm.delete(id);
                    const liveCard = findLabDockerCard(id, pageContentElement) || (card.isConnected ? card : null);
                    if (liveCard) {
                        clearLabDockerConfirm(liveCard, id);
                        applyLabDockerFeedback(liveCard, id);
                    }
                }, 3500);
                labDockerConfirm.set(id, { action, timer });
                applyLabDockerFeedback(card, id);
                return;
            }
            clearLabDockerConfirm(card, id);
        }

        setLabDockerFeedback(id, "", false, 0, card);
        labDockerBusy.set(id, action);
        setLabDockerActionButtonsDisabled(card, true);
        applyLabDockerFeedback(card, id);

        try {
            const res = await fetch(`${pageData.baseURL}/api/lab/docker/action`, {
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({ widget_id: widgetId, id, action }),
            });
            const data = await res.json().catch(() => ({}));
            labDockerBusy.delete(id);

            if (!res.ok) {
                const liveCard = findLabDockerCard(id, pageContentElement) || (card.isConnected ? card : null);
                setLabDockerActionButtonsDisabled(liveCard, false);
                setLabDockerFeedback(id, data.error || "操作失败", true, 4000, liveCard);
                return;
            }

            setLabDockerFeedback(id, `已${label}`, false, 3500, card);
            if (typeof triggerImmediateLabRefresh === "function") {
                await triggerImmediateLabRefresh(true);
            }
            const liveCard = findLabDockerCard(id, pageContentElement) || (card.isConnected ? card : null);
            if (liveCard && !labDockerBusy.has(id)) {
                setLabDockerActionButtonsDisabled(liveCard, false);
                applyLabDockerFeedback(liveCard, id);
            }
            if (liveCard?.open) {
                loadLabDockerLogs(liveCard, true, false);
            }
        } catch (_) {
            labDockerBusy.delete(id);
            const liveCard = findLabDockerCard(id, pageContentElement) || (card.isConnected ? card : null);
            setLabDockerActionButtonsDisabled(liveCard, false);
            setLabDockerFeedback(id, "网络请求失败", true, 4000, liveCard);
        }
    });
}

function setupLabServicesEditor(pageContentElement) {
    const dialog = elem("dialog").classes("lab-settings", "lab-svc-dialog");
    dialog.setAttribute("aria-label", "编辑门户服务");
    document.body.append(dialog);
    let opener = null;

    dialog.addEventListener("close", () => {
        opener?.focus?.({ preventScroll: true });
    });

    function makeBtn(text, cls, onClick) {
        const b = elem("button");
        b.type = "button";
        b.textContent = text;
        if (cls) b.className = cls;
        b.addEventListener("click", onClick);
        return b;
    }

    function renderForm(state) {
        const form = elem("form");
        const heading = elem("h3");
        heading.textContent = "编辑门户服务（保存后所有设备同步生效）";
        form.append(heading);

        const body = elem("div").classes("lab-svc-editor-body");
        const feedback = elem("p").classes("lab-settings-feedback");
        feedback.setAttribute("aria-live", "polite");

        function rebuildGroups() {
            body.replaceChildren();
            if (!state.groups.length) {
                const empty = elem("p").classes("lab-muted");
                empty.textContent = "暂无分组，请点击下方“新建分组”。";
                body.append(empty);
                return;
            }
            state.groups.forEach((group, gi) => {
                const card = elem("fieldset").classes("lab-svc-editor-group");
                const head = elem("div").classes("lab-svc-editor-ghead");
                const gInput = elem("input");
                gInput.type = "text";
                gInput.maxLength = 60;
                gInput.placeholder = "分组名称（可留空）";
                gInput.value = group.title || "";
                gInput.addEventListener("input", () => { group.title = gInput.value; });

                const gActions = elem("div").classes("lab-svc-editor-gactions");
                gActions.append(
                    makeBtn("+ 添加服务", "lab-svc-mini-btn", () => {
                        group.services.push({ title: "", url: "", description: "", icon: "layout-grid", optional: false });
                        rebuildGroups();
                    }),
                    makeBtn("删分组", "lab-svc-mini-btn is-danger", () => {
                        state.groups.splice(gi, 1);
                        rebuildGroups();
                    })
                );
                head.append(gInput, gActions);
                card.append(head);

                const list = elem("div").classes("lab-svc-editor-list");
                group.services.forEach((svc, si) => {
                    const row = elem("div").classes("lab-svc-editor-row");

                    const titleIn = elem("input");
                    titleIn.type = "text";
                    titleIn.required = true;
                    titleIn.maxLength = 60;
                    titleIn.placeholder = "服务名称";
                    titleIn.value = svc.title || "";
                    titleIn.addEventListener("input", () => { svc.title = titleIn.value; });

                    const urlIn = elem("input");
                    urlIn.type = "text";
                    urlIn.required = true;
                    urlIn.placeholder = "端口或网址（如 8080 或 http://...）";
                    urlIn.value = svc.url || "";
                    urlIn.addEventListener("input", () => { svc.url = urlIn.value; });

                    const descIn = elem("input");
                    descIn.type = "text";
                    descIn.maxLength = 100;
                    descIn.placeholder = "一句话说明（可选）";
                    descIn.value = svc.description || "";
                    descIn.addEventListener("input", () => { svc.description = descIn.value; });

                    const iconSel = elem("select");
                    iconSel.setAttribute("aria-label", "图标");
                    const opts = Array.isArray(state.icons) ? [...state.icons] : [];
                    if (svc.icon && !opts.some(o => o.value === svc.icon)) {
                        opts.unshift({ value: svc.icon, label: svc.icon });
                    }
                    for (const opt of opts) {
                        iconSel.add(new Option(opt.label, opt.value, false, opt.value === (svc.icon || "layout-grid")));
                    }
                    iconSel.addEventListener("change", () => { svc.icon = iconSel.value; });

                    const optWrap = elem("label").classes("lab-svc-opt-check");
                    const optChk = elem("input");
                    optChk.type = "checkbox";
                    optChk.checked = Boolean(svc.optional);
                    optChk.addEventListener("change", () => { svc.optional = optChk.checked; });
                    optWrap.append(optChk, "按需启动");

                    const rowBtns = elem("div").classes("lab-svc-row-btns");
                    const upBtn = makeBtn("↑", "lab-svc-mini-btn", () => {
                        if (si === 0) return;
                        [group.services[si - 1], group.services[si]] = [group.services[si], group.services[si - 1]];
                        rebuildGroups();
                    });
                    upBtn.disabled = si === 0;
                    const downBtn = makeBtn("↓", "lab-svc-mini-btn", () => {
                        if (si >= group.services.length - 1) return;
                        [group.services[si + 1], group.services[si]] = [group.services[si], group.services[si + 1]];
                        rebuildGroups();
                    });
                    downBtn.disabled = si >= group.services.length - 1;
                    const delBtn = makeBtn("删", "lab-svc-mini-btn is-danger", () => {
                        group.services.splice(si, 1);
                        rebuildGroups();
                    });
                    rowBtns.append(upBtn, downBtn, delBtn);

                    row.append(titleIn, urlIn, descIn, iconSel, optWrap, rowBtns);
                    list.append(row);
                });
                card.append(list);
                body.append(card);
            });
        }

        rebuildGroups();
        form.append(body);

        const extraActions = elem("div").classes("lab-svc-editor-bar");
        extraActions.append(
            makeBtn("+ 新建分组", "lab-svc-mini-btn", () => {
                state.groups.push({
                    title: "新建分组",
                    services: [{ title: "", url: "", description: "", icon: "layout-grid", optional: false }],
                });
                rebuildGroups();
            })
        );
        form.append(extraActions, feedback);

        const actions = elem("div").classes("lab-settings-actions");
        const resetBtn = makeBtn("恢复默认", "", async () => {
            feedback.textContent = "恢复中…";
            try {
                const res = await fetch(`${pageData.baseURL}/api/lab/services`, {
                    method: "PUT",
                    headers: { "Content-Type": "application/json" },
                    body: JSON.stringify({ reset: true }),
                });
                const payload = await res.json().catch(() => ({}));
                if (!res.ok) {
                    feedback.textContent = payload.error || "恢复默认失败";
                    return;
                }
                dialog.close();
                if (typeof triggerImmediateLabRefresh === "function") triggerImmediateLabRefresh(true);
                else location.reload();
            } catch (_) {
                feedback.textContent = "网络请求失败";
            }
        });
        const cancelBtn = makeBtn("取消", "", () => dialog.close());
        const saveBtn = elem("button");
        saveBtn.type = "submit";
        saveBtn.textContent = "保存";
        actions.append(resetBtn, cancelBtn, saveBtn);
        form.append(actions);

        form.addEventListener("submit", async event => {
            event.preventDefault();
            feedback.textContent = "保存中…";
            saveBtn.disabled = true;
            try {
                const res = await fetch(`${pageData.baseURL}/api/lab/services`, {
                    method: "PUT",
                    headers: { "Content-Type": "application/json" },
                    body: JSON.stringify({ groups: state.groups }),
                });
                const payload = await res.json().catch(() => ({}));
                if (!res.ok) {
                    feedback.textContent = payload.error || "保存失败";
                    return;
                }
                dialog.close();
                if (typeof triggerImmediateLabRefresh === "function") triggerImmediateLabRefresh(true);
                else location.reload();
            } catch (_) {
                feedback.textContent = "网络请求失败";
            } finally {
                saveBtn.disabled = false;
            }
        });

        dialog.replaceChildren(form);
    }

    pageContentElement.addEventListener("click", async event => {
        const trigger = event.target.closest("[data-lab-svc-edit]");
        if (!trigger || dialog.open) return;
        opener = trigger;
        const loading = elem("p");
        loading.textContent = "加载服务配置…";
        dialog.replaceChildren(loading);
        dialog.showModal();
        try {
            const res = await fetch(`${pageData.baseURL}/api/lab/services`, { cache: "no-store" });
            if (!res.ok) throw new Error("fetch failed");
            const data = await res.json();
            const groups = Array.isArray(data.groups) ? data.groups.map(g => ({
                title: g.title || "",
                services: Array.isArray(g.services) ? g.services.map(s => ({ ...s })) : [],
            })) : [];
            renderForm({ groups, icons: data.icons || [] });
        } catch (_) {
            const errMsg = elem("p");
            errMsg.textContent = "加载失败，请重试。";
            const closeBtn = makeBtn("关闭", "", () => dialog.close());
            dialog.replaceChildren(errMsg, closeBtn);
        }
    });
}

function renderPageLoadError(pageContentElement, message) {
    const wrapper = document.createElement("div");
    wrapper.className = "widget-content-frame padding-inline-widget";
    wrapper.style.margin = "2rem auto";
    wrapper.style.maxWidth = "32rem";
    wrapper.style.padding = "1.5rem";

    const title = document.createElement("div");
    title.className = "size-h3";
    title.textContent = "页面加载失败";

    const detail = document.createElement("p");
    detail.className = "color-subdue margin-top-10";
    detail.textContent = message || "登录状态可能已失效，请刷新页面重新登录。";

    const retryBtn = document.createElement("button");
    retryBtn.type = "button";
    retryBtn.className = "lab-layout-btn margin-top-15";
    retryBtn.textContent = "刷新页面";
    retryBtn.addEventListener("click", () => {
        try {
            sessionStorage.removeItem(AUTH_RELOAD_GUARD_KEY);
        } catch (_) {}
        window.location.reload();
    });

    wrapper.append(title, detail, retryBtn);
    pageContentElement.replaceChildren(wrapper);
}

async function setupPage() {
    initThemePicker();
    setupLabThemeSwitcher();

    const pageElement = document.getElementById("page");
    const pageContentElement = document.getElementById("page-content");
    let pageContent;
    try {
        pageContent = await fetchPageContent(pageData);
    } catch (err) {
        renderPageLoadError(pageContentElement, err?.message);
        pageElement.classList.add("content-ready");
        pageElement.setAttribute("aria-busy", "false");
        return;
    }

    if (pageContent === null) {
        return;
    }

    pageContentElement.innerHTML = pageContent;

    let layoutCtrl = null;
    try {
        layoutCtrl = initLabLayout(pageContentElement);
        setupPopovers();
        setupClocks()
        await setupCalendars();
        await setupTodos();
        setupCarousels();
        setupSearchBoxes();
        setupCollapsibleLists();
        setupCollapsibleGrids();
        setupGroups();
        setupMasonries();
        setupDynamicRelativeTime();
        setupDynamicHostLinks(pageContentElement);
        setupLazyImages();
        updateLiveIndicator(true);
        if (pageData.slug === "lab" || pageContentElement.querySelector("[data-lab-widget-key]")) {
            setupLabWidgetSettings(pageContentElement);
            setupLabTrainingSelection(pageContentElement);
            setupLabTmuxInteraction(pageContentElement);
            setupLabDockerInteraction(pageContentElement);
            setupLabServicesEditor(pageContentElement);
            setupLabAutoRefresh(pageContentElement);
        }
    } finally {
        pageElement.classList.add("content-ready");
        pageElement.setAttribute("aria-busy", "false");
        layoutCtrl?.updateGridRowSpans?.();

        for (let i = 0; i < contentReadyCallbacks.length; i++) {
            contentReadyCallbacks[i]();
        }

        setTimeout(() => {
            setupTruncatedElementTitles();
        }, 50);

        setTimeout(() => {
            document.body.classList.add("page-columns-transitioned");
        }, 300);
    }
}

setupPage();
