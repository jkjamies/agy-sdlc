// Keeps a page's scroll position, open disclosures and theme across form
// submissions and subpage round-trips, while top-bar navigation starts at the top.

document.documentElement.classList.add("js");

const storageKey = "agy-page-scroll";
const themeStorageKey = "agy-page-theme";

const readSavedTheme = () => {
	try {
		const raw = localStorage.getItem(themeStorageKey);
		if (raw === "dark" || raw === "light") {
			return raw;
		}
	} catch {
		// Private browsing or disabled storage falls back to system preference.
	}
	return null;
};

const systemTheme = () =>
	typeof window.matchMedia === "function" && window.matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark";

const applyTheme = (theme) => {
	document.documentElement.dataset.theme = theme;
	const pressed = theme === "light" ? "true" : "false";
	document.querySelectorAll(".theme-toggle").forEach((btn) => {
		btn.setAttribute("aria-pressed", pressed);
	});
};

applyTheme(readSavedTheme() ?? systemTheme());

if (typeof window.matchMedia === "function") {
	window.matchMedia("(prefers-color-scheme: light)").addEventListener("change", (ev) => {
		if (readSavedTheme() === null) {
			applyTheme(ev.matches ? "light" : "dark");
		}
	});
}

const currentView = () =>
	document.querySelector("h1")?.textContent?.trim() ?? location.pathname;

const disclosures = () =>
	Array.from(document.querySelectorAll("details"));

const readState = () => {
	try {
		const raw = sessionStorage.getItem(storageKey);
		if (raw) {
			return JSON.parse(raw);
		}
	} catch {
		// Private browsing or disabled storage leaves default scrolling.
	}
	return { restore: false, views: {} };
};

const readOpenDisclosures = () => {
	const open = [];
	const keys = [];
	let unkeyed = 0;
	disclosures().forEach((el) => {
		const key = el.dataset.disclosure;
		if (key) {
			if (el.open) {
				keys.push(key);
			}
			return;
		}
		if (el.open) {
			open.push(unkeyed);
		}
		unkeyed++;
	});
	return { open, keys, indices: true };
};

const applyDisclosures = (snap) => {
	const keySet = new Set(snap.keys);
	const idxSet = new Set(snap.open);
	let unkeyed = 0;
	disclosures().forEach((el) => {
		const key = el.dataset.disclosure;
		if (key) {
			if (keySet.has(key)) {
				el.setAttribute("open", "");
			} else {
				el.removeAttribute("open");
			}
			return;
		}
		if (snap.indices && idxSet.has(unkeyed)) {
			el.setAttribute("open", "");
		}
		unkeyed++;
	});
};

const normalizeRepoTab = (raw) => {
	if (raw === "coderabbit" || raw === "limits") {
		return raw;
	}
	return "general";
};

const activeRepoTab = (li) => {
	const active = li.querySelector('.repo-tabs [role="tab"][aria-selected="true"]');
	return normalizeRepoTab(active?.dataset.repoTab ?? "general");
};

const readAllRepoTabs = () => {
	const tabs = {};
	const list = document.getElementById("repo-list");
	if (!list) {
		return tabs;
	}
	list.querySelectorAll("li.repo-item").forEach((li) => {
		const repo = li.dataset.repo ?? "";
		if (repo !== "") {
			tabs[repo] = activeRepoTab(li);
		}
	});
	return tabs;
};

const saveRepoTabState = (opts) => {
	try {
		const state = readState();
		const view = currentView();
		const prev = state.views[view] ?? { y: 0, open: [], keys: [], panel: "", top: 0 };
		const nextTabs = { ...(prev.tabs ?? {}) };
		nextTabs[opts.repo] = opts.tab;
		state.views[view] = {
			y: prev.y,
			open: prev.open,
			keys: prev.keys,
			tabs: nextTabs,
			panel: prev.panel,
			top: prev.top,
		};
		sessionStorage.setItem(storageKey, JSON.stringify(state));
	} catch {
		// Ignore storage errors.
	}
};

const activateRepoTab = (opts) => {
	const next = normalizeRepoTab(opts.tab);
	const tabs = Array.from(opts.li.querySelectorAll('.repo-tabs [role="tab"]'));
	const panels = Array.from(opts.li.querySelectorAll('.repo-tabpanel[role="tabpanel"]'));
	tabs.forEach((btn) => {
		const on = btn.dataset.repoTab === next;
		btn.setAttribute("aria-selected", on ? "true" : "false");
		btn.tabIndex = on ? 0 : -1;
		if (on && opts.focus) {
			btn.focus();
		}
	});
	panels.forEach((panel) => {
		const on = panel.dataset.repoPanel === next;
		panel.classList.toggle("is-active", on);
		panel.hidden = !on;
	});
	opts.li.dataset.activeTab = next;
	if (opts.persist) {
		const repo = opts.li.dataset.repo ?? "";
		if (repo !== "") {
			saveRepoTabState({ repo, tab: next });
		}
	}
};

const initRepoTabs = (saved) => {
	const list = document.getElementById("repo-list");
	if (!list) {
		return;
	}
	list.querySelectorAll("li.repo-item").forEach((li) => {
		const repo = li.dataset.repo ?? "";
		const tab = repo !== "" && saved[repo] ? saved[repo] : activeRepoTab(li);
		activateRepoTab({ li, tab, focus: false, persist: false });
	});
};

const saveDisclosureState = (target) => {
	if (!(target instanceof HTMLDetailsElement)) {
		return;
	}
	try {
		const state = readState();
		const view = currentView();
		const prev = state.views[view] ?? { y: 0, open: [], keys: [], panel: "", top: 0 };
		const cur = readOpenDisclosures();
		const keySet = new Set(prev.keys ?? []);
		const key = target.dataset.disclosure;
		if (key) {
			if (target.open) {
				keySet.add(key);
			} else {
				keySet.delete(key);
			}
		} else {
			cur.keys.forEach((k) => keySet.add(k));
		}
		state.views[view] = {
			y: prev.y,
			open: cur.open,
			keys: Array.from(keySet),
			tabs: prev.tabs,
			panel: prev.panel,
			top: prev.top,
		};
		sessionStorage.setItem(storageKey, JSON.stringify(state));
	} catch {
		// Ignore storage errors.
	}
};

document.addEventListener("toggle", (ev) => {
	saveDisclosureState(ev.target);
}, true);

const saveCurrentView = (opts) => {
	try {
		const state = readState();
		const view = currentView();
		const prev = state.views[view];
		const cur = readOpenDisclosures();
		const tabs = { ...(prev?.tabs ?? {}), ...readAllRepoTabs() };
		state.views[view] = { y: window.scrollY, open: cur.open, keys: cur.keys, tabs, panel: opts.panel, top: opts.top };
		state.restore = opts.restore;
		sessionStorage.setItem(storageKey, JSON.stringify(state));
	} catch {
		// Ignore storage errors.
	}
};

const restoreCurrentView = () => {
	applyTheme(readSavedTheme() ?? systemTheme());
	const state = readState();
	const saved = state.views[currentView()];
	initRepoTabs(saved?.tabs ?? {});
	if (!state.restore) {
		if (saved && saved.keys && saved.keys.length > 0) {
			applyDisclosures({ open: [], keys: saved.keys, indices: false });
		}
		return;
	}
	state.restore = false;
	try {
		sessionStorage.setItem(storageKey, JSON.stringify(state));
	} catch {
		// Ignore storage errors.
	}
	if (!saved) {
		return;
	}
	applyDisclosures({ open: saved.open ?? [], keys: saved.keys ?? [], indices: true });
	window.scrollTo(0, saved.y);
	if (saved.panel) {
		const anchor = Array.from(document.querySelectorAll("section.panel")).find(
			(el) => el.getAttribute("aria-label") === saved.panel,
		);
		if (anchor && typeof saved.top === "number") {
			window.scrollBy(0, anchor.getBoundingClientRect().top - saved.top);
		}
	}
};

if ("scrollRestoration" in history) {
	history.scrollRestoration = readState().restore ? "manual" : "auto";
}

if (document.readyState === "loading") {
	document.addEventListener("DOMContentLoaded", restoreCurrentView);
} else {
	restoreCurrentView();
}

const normalizeRepoView = (raw) => {
	if (raw === "starred" || raw === "all") {
		return raw;
	}
	return "setup";
};

const setHiddenField = (sync) => {
	let field = sync.form.elements.namedItem(sync.name);
	if (sync.val === "") {
		if (field instanceof HTMLInputElement && field.type === "hidden") {
			field.remove();
		}
		return;
	}
	if (!(field instanceof HTMLInputElement)) {
		const created = document.createElement("input");
		created.type = "hidden";
		created.name = sync.name;
		sync.form.appendChild(created);
		field = created;
	}
	if (field instanceof HTMLInputElement && field.type === "hidden") {
		field.value = sync.val;
	}
};

const syncReposPanel = () => {
	const panel = document.getElementById("repos");
	const list = document.getElementById("repo-list");
	if (!panel || !list) {
		return;
	}
	const view = normalizeRepoView(panel.dataset.repoActiveView ?? "setup");
	const acctSelect = document.getElementById("repo-account-filter");
	const account = acctSelect instanceof HTMLSelectElement ? acctSelect.value.trim() : (panel.dataset.repoActiveAccount ?? "");
	panel.dataset.repoActiveAccount = account;
	const input = document.getElementById("repo-q");
	const rawQuery = input instanceof HTMLInputElement ? input.value.trim() : "";
	const q = rawQuery.toLowerCase();
	const items = Array.from(list.querySelectorAll("li.repo-item"));

	let allTotal = 0;
	let setupTotal = 0;
	let starredTotal = 0;
	let shown = 0;

	items.forEach((li) => {
		const isStarred = li.dataset.starred === "1";
		const isNeedsAccount = li.dataset.needsAccount === "1" || li.dataset.ambiguous === "1" || (li.dataset.account ?? "") === "";
		const isSetUp = isStarred || li.dataset.tickets === "1" || li.dataset.coderabbitOff === "1" || li.dataset.coderabbitDeepOff === "1" || li.dataset.coderabbitVerify === "1" || li.dataset.baseSetup === "1";
		const inAccount = account === ""
			? true
			: account === "_needs-account"
				? isNeedsAccount
				: (li.dataset.account ?? "") === account;
		if (inAccount) {
			allTotal++;
			if (isStarred) {
				starredTotal++;
			}
			if (isSetUp || (account === "_needs-account" && isNeedsAccount)) {
				setupTotal++;
			}
		}
		const inView = view === "all"
			? true
			: view === "starred"
				? isStarred
				: (isSetUp || (account === "_needs-account" && isNeedsAccount) || li.dataset.keepVisible === "1");
		const hay = li.dataset.search ?? "";
		const visible = inAccount && inView && (q === "" || hay.includes(q));
		li.hidden = !visible;
		if (visible) {
			shown++;
		}
	});

	const setupPill = panel.querySelector('[data-repo-view="setup"] .pill-num');
	if (setupPill) {
		setupPill.textContent = String(setupTotal);
	}
	const starredPill = panel.querySelector('[data-repo-view="starred"] .pill-num');
	if (starredPill) {
		starredPill.textContent = String(starredTotal);
	}
	const allPill = panel.querySelector('[data-repo-view="all"] .pill-num');
	if (allPill) {
		allPill.textContent = String(allTotal);
	}
	panel.querySelectorAll("a[data-repo-view]").forEach((a) => {
		if (a.dataset.repoView === view) {
			a.setAttribute("aria-current", "true");
		} else {
			a.removeAttribute("aria-current");
		}
		const u = new URL(a.href, location.origin);
		if (account !== "") {
			u.searchParams.set("account", account);
		} else {
			u.searchParams.delete("account");
		}
		if (rawQuery !== "") {
			u.searchParams.set("q", rawQuery);
		} else {
			u.searchParams.delete("q");
		}
		a.href = u.pathname + u.search + u.hash;
	});

	if (input instanceof HTMLInputElement) {
		input.placeholder = view === "starred" ? "Filter starred repos…" : view === "all" ? "Filter all repos…" : "Filter set-up repos…";
	}
	const shownBadge = document.getElementById("repo-shown-count");
	if (shownBadge) {
		shownBadge.textContent = String(shown) + " shown";
	}
	const empty = document.getElementById("repo-empty");
	const emptyText = document.getElementById("repo-empty-text");
	if (empty && emptyText) {
		empty.hidden = shown > 0;
		if (shown === 0) {
			const kind = view === "starred" ? "starred " : view === "setup" ? "set-up " : "";
			if (rawQuery !== "") {
				emptyText.textContent = "No " + kind + 'repo matches "' + rawQuery + '".';
			} else if (account === "_needs-account") {
				emptyText.textContent = "No repositories currently need an account.";
			} else if (account !== "") {
				emptyText.textContent = "No " + kind + 'repos for "' + account + '"' + (view === "setup" ? " yet: switch to All to pick some." : ".");
			} else if (view === "starred") {
				emptyText.textContent = "No starred repos yet: star one to keep it at the top.";
			} else {
				emptyText.textContent = "No repos are set up yet: switch to All to pick some.";
			}
		}
	}

	const clearLink = panel.querySelector(".repo-clear");
	if (clearLink) {
		clearLink.hidden = rawQuery === "" && account === "";
		const cu = new URL(location.pathname, location.origin);
		if (view !== "setup") {
			cu.searchParams.set("repos", view);
		}
		clearLink.href = cu.pathname + cu.search + "#repos";
	}

	const reposParam = view === "setup" ? "" : view;
	panel.querySelectorAll("form").forEach((form) => {
		setHiddenField({ form, name: "repos", val: reposParam });
		if (!form.classList.contains("repo-search")) {
			setHiddenField({ form, name: "account_filter", val: account });
			setHiddenField({ form, name: "q", val: rawQuery });
		}
	});

	const cur = new URL(location.href);
	if (reposParam !== "") {
		cur.searchParams.set("repos", reposParam);
	} else {
		cur.searchParams.delete("repos");
	}
	if (account !== "") {
		cur.searchParams.set("account", account);
	} else {
		cur.searchParams.delete("account");
	}
	if (rawQuery !== "") {
		cur.searchParams.set("q", rawQuery);
	} else {
		cur.searchParams.delete("q");
	}
	history.replaceState(null, "", cur.pathname + cur.search + cur.hash);
};

const reorderRepoItems = (list) => {
	const items = Array.from(list.querySelectorAll("li.repo-item"));
	const before = new Map();
	const reduced = typeof window.matchMedia === "function" && window.matchMedia("(prefers-reduced-motion: reduce)").matches;
	if (!reduced) {
		items.forEach((li) => {
			if (!li.hidden) {
				before.set(li, li.getBoundingClientRect().top);
			}
		});
	}
	const focused = document.activeElement instanceof HTMLElement && list.contains(document.activeElement)
		? document.activeElement
		: null;
	items.sort((a, b) => {
		const sa = a.dataset.starred === "1" ? 0 : 1;
		const sb = b.dataset.starred === "1" ? 0 : 1;
		if (sa !== sb) {
			return sa - sb;
		}
		return Number(a.dataset.order ?? "0") - Number(b.dataset.order ?? "0");
	});
	for (let i = 0; i < items.length; i++) {
		const want = items[i];
		const cur = list.children.item(i);
		if (want && cur !== want) {
			list.insertBefore(want, cur);
		}
	}
	if (focused && document.activeElement !== focused) {
		focused.focus({ preventScroll: true });
	}
	if (!reduced) {
		before.forEach((oldTop, li) => {
			if (li instanceof HTMLLIElement && !li.hidden) {
				const dy = Number(oldTop) - li.getBoundingClientRect().top;
				if (Math.abs(dy) > 1 && typeof li.animate === "function") {
					li.animate([{ transform: "translateY(" + String(dy) + "px)" }, { transform: "translateY(0)" }], {
						duration: 200,
						easing: "cubic-bezier(0.22, 1, 0.36, 1)",
					});
				}
			}
		});
	}
};

const findRepoItem = (name) => {
	const list = document.getElementById("repo-list");
	if (!list || name === "") {
		return null;
	}
	return Array.from(list.querySelectorAll("li.repo-item")).find(
		(el) => el.dataset.repo === name,
	) ?? null;
};

const clearAsyncProblems = () => {
	for (const el of Array.from(document.querySelectorAll(".async-problem"))) {
		el.remove();
	}
};

const showProblemBanner = (pb) => {
	clearAsyncProblems();
	const text = pb.msg.trim() || "Couldn't save that change; reload and try again.";
	const next = document.createElement("p");
	next.className = "banner problem";
	next.setAttribute("role", "alert");
	next.textContent = text;
	const cur = document.querySelector("main > p.banner");
	if (cur) {
		cur.replaceWith(next);
	} else {
		document.querySelector("main p.lede")?.insertAdjacentElement("afterend", next);
	}
	if (!pb.near || !pb.near.isConnected) {
		return;
	}
	const local = document.createElement("p");
	local.className = "problem async-problem";
	local.textContent = text;
	const repoBody = pb.near.matches("li.repo") ? pb.near.querySelector(":scope > div") : null;
	if (repoBody) {
		repoBody.appendChild(local);
		return;
	}
	const panelAnchor = pb.near.matches("section.panel")
		? (pb.near.querySelector(":scope > .onoff") ?? pb.near.querySelector(":scope > .panel-head"))
		: null;
	if (panelAnchor) {
		panelAnchor.insertAdjacentElement("afterend", local);
		return;
	}
	pb.near.insertAdjacentElement("afterend", local);
};

const clearProblemBanner = () => {
	clearAsyncProblems();
	const cur = document.querySelector("main > p.banner.problem");
	if (cur) {
		cur.remove();
	}
};

const applyStarDom = (st) => {
	const name = st.li.dataset.repo ?? "";
	st.li.dataset.starred = st.starred ? "1" : "0";
	const form = st.li.querySelector("form.repo-star-form");
	const btn = form?.querySelector("button.star");
	const onInput = form?.elements.namedItem("on");
	if (onInput instanceof HTMLInputElement) {
		onInput.value = st.starred ? "0" : "1";
	}
	if (btn) {
		btn.classList.toggle("on", st.starred);
		btn.setAttribute("aria-pressed", st.starred ? "true" : "false");
		const label = (st.starred ? "Unstar " : "Star ") + name;
		btn.title = label;
		const vh = btn.querySelector(".vh");
		if (vh) {
			vh.textContent = label;
		}
	}
	const tags = st.li.querySelector(".tags");
	const existing = tags?.querySelector(".starred-tag");
	if (st.starred && tags && !existing) {
		const badge = document.createElement("span");
		badge.className = "tag starred-tag";
		const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
		svg.setAttribute("class", "i");
		svg.setAttribute("aria-hidden", "true");
		svg.setAttribute("focusable", "false");
		const use = document.createElementNS("http://www.w3.org/2000/svg", "use");
		use.setAttribute("href", "#i-star");
		svg.appendChild(use);
		badge.appendChild(svg);
		badge.appendChild(document.createTextNode("starred"));
		tags.prepend(badge);
	} else if (!st.starred && existing) {
		existing.remove();
	}
};

const encodeFormBody = (opts) => {
	const body = new URLSearchParams();
	new FormData(opts.form).forEach((val, key) => {
		if (typeof val === "string") {
			body.append(key, val);
		}
	});
	if (opts.sub instanceof HTMLButtonElement && opts.sub.name) {
		body.append(opts.sub.name, opts.sub.value);
	}
	return body.toString();
};

const clearKeepVisible = () => {
	const list = document.getElementById("repo-list");
	if (!list) {
		return;
	}
	list.querySelectorAll("li.repo-item").forEach((li) => {
		delete li.dataset.keepVisible;
	});
};

const isJiraActive = () =>
	document.getElementById("repos")?.dataset.jiraActive === "1";

const syncRepoSourcesUi = (li) => {
	const ticketsOn = li.dataset.tickets === "1";
	const jiraOn = isJiraActive();
	const tag = li.querySelector(".repo-sources-tag");
	if (tag) {
		if (ticketsOn && jiraOn) {
			tag.className = "tag repo-sources-tag ok";
			tag.textContent = "Sources: GitHub + Jira";
		} else if (ticketsOn) {
			tag.className = "tag repo-sources-tag ok";
			tag.textContent = "Sources: GitHub";
		} else if (jiraOn) {
			tag.className = "tag repo-sources-tag brand";
			tag.textContent = "Sources: Jira";
		} else {
			tag.className = "tag repo-sources-tag";
			tag.textContent = "No ticket intake";
		}
	}
	const hint = li.querySelector(".repo-intake-hint");
	if (hint) {
		if (ticketsOn && jiraOn) {
			hint.textContent = "Taking GitHub issues from this repo. Jira is enabled globally and routes matching tickets here.";
		} else if (ticketsOn) {
			hint.textContent = "Taking GitHub issues from this repo. Global Jira intake is currently off.";
		} else if (jiraOn) {
			hint.textContent = "GitHub issues are off for this repo. Jira is enabled globally and routes matching tickets here.";
		} else {
			hint.textContent = "GitHub issues are off for this repo, and global Jira intake is off.";
		}
	}
};

const syncAllRepoSourcesUi = () => {
	const list = document.getElementById("repo-list");
	if (!list) {
		return;
	}
	list.querySelectorAll("li.repo-item").forEach((li) => {
		syncRepoSourcesUi(li);
	});
};

const applyTicketsDom = (st) => {
	st.li.dataset.tickets = st.on ? "1" : "0";
	const form = st.li.querySelector("form.repo-tickets-form");
	const btn = form?.querySelector("button.switch");
	const onInput = form?.elements.namedItem("on");
	if (onInput instanceof HTMLInputElement) {
		onInput.value = st.on ? "0" : "1";
	}
	if (btn) {
		btn.classList.toggle("on", st.on);
		btn.setAttribute("aria-checked", st.on ? "true" : "false");
		const vh = btn.querySelector(".vh");
		if (vh) {
			vh.textContent = st.on ? " Stop taking its GitHub issues" : " Take its GitHub issues";
		}
	}
	syncRepoSourcesUi(st.li);
};

const syncCoderabbitUi = (li) => {
	const reviewOff = li.dataset.coderabbitOff === "1";
	const deepOn = li.dataset.coderabbitDeepOff !== "1";
	const verifyOn = li.dataset.coderabbitVerify === "1";
	const tag = li.querySelector(".repo-coderabbit-tag");
	if (tag) {
		if (reviewOff) {
			tag.className = "tag repo-coderabbit-tag warn";
			tag.textContent = verifyOn ? "CodeRabbit: Verify only (drafts)" : "CodeRabbit: Off (drafts)";
		} else if (!deepOn) {
			tag.className = "tag repo-coderabbit-tag warn";
			tag.textContent = verifyOn ? "CodeRabbit: Standard + Verify" : "CodeRabbit: Standard";
		} else {
			tag.className = "tag repo-coderabbit-tag ok";
			tag.textContent = verifyOn ? "CodeRabbit: Deep + Verify" : "CodeRabbit: Deep";
		}
	}
	const reviewHint = li.querySelector(".repo-cr-review-hint");
	if (reviewHint) {
		reviewHint.textContent = reviewOff
			? "Off: verified changes open as drafts for you."
			: "Local CLI review before push (skipped on low-risk and resolve tasks) + Ready PR review.";
	}
	const deepCard = li.querySelector(".repo-deep-card");
	if (deepCard) {
		deepCard.classList.toggle("is-disabled", reviewOff);
	}
	const limits = li.querySelector(".repo-cr-limits");
	if (limits) {
		limits.classList.toggle("is-dimmed", reviewOff);
	}
	const form = li.querySelector("form.repo-coderabbit-deep-form");
	const btn = form?.querySelector("button.switch");
	const onInput = form?.elements.namedItem("on");
	if (onInput instanceof HTMLInputElement) {
		onInput.value = deepOn ? "0" : "1";
	}
	if (btn) {
		btn.disabled = reviewOff;
		btn.classList.toggle("on", deepOn);
		btn.setAttribute("aria-checked", deepOn ? "true" : "false");
		const vh = btn.querySelector(".vh");
		if (vh) {
			vh.textContent = deepOn ? " Turn CodeRabbit CLI deep review off" : " Turn CodeRabbit CLI deep review on";
		}
	}
	const hint = li.querySelector(".repo-deep-hint");
	if (hint) {
		if (reviewOff) {
			const mono = document.createElement("span");
			mono.className = "mono";
			mono.textContent = "--deep";
			hint.replaceChildren(
				document.createTextNode("Enable Review on this repo to configure "),
				mono,
				document.createTextNode("."),
			);
		} else if (!deepOn) {
			hint.textContent = "Off: local CLI review runs standard diff-focused review.";
		} else {
			hint.textContent = "Full PR policy on local CLI review (turn off for noisy legacy repos).";
		}
	}
};

const applyCoderabbitDom = (st) => {
	st.li.dataset.coderabbitOff = st.on ? "0" : "1";
	const form = st.li.querySelector("form.repo-coderabbit-form");
	const btn = form?.querySelector("button.switch");
	const onInput = form?.elements.namedItem("on");
	if (onInput instanceof HTMLInputElement) {
		onInput.value = st.on ? "0" : "1";
	}
	if (btn) {
		btn.classList.toggle("on", st.on);
		btn.setAttribute("aria-checked", st.on ? "true" : "false");
		const vh = btn.querySelector(".vh");
		if (vh) {
			vh.textContent = st.on ? " Turn CodeRabbit review off" : " Turn CodeRabbit review on";
		}
	}
	syncCoderabbitUi(st.li);
};

const applyCoderabbitDeepDom = (st) => {
	st.li.dataset.coderabbitDeepOff = st.on ? "0" : "1";
	syncCoderabbitUi(st.li);
};

const applyCoderabbitVerifyDom = (st) => {
	st.li.dataset.coderabbitVerify = st.on ? "1" : "0";
	const form = st.li.querySelector("form.repo-coderabbit-verify-form");
	const btn = form?.querySelector("button.switch");
	const onInput = form?.elements.namedItem("on");
	if (onInput instanceof HTMLInputElement) {
		onInput.value = st.on ? "0" : "1";
	}
	if (btn) {
		btn.classList.toggle("on", st.on);
		btn.setAttribute("aria-checked", st.on ? "true" : "false");
		const vh = btn.querySelector(".vh");
		if (vh) {
			vh.textContent = st.on ? " Turn CodeRabbit verify off" : " Turn CodeRabbit verify on";
		}
	}
	syncCoderabbitUi(st.li);
};

const repoSettingFields = [
	"account",
	"base",
	"model",
	"max_check_fixes",
	"minor_threshold",
	"max_tokens",
	"max_duration",
	"spend_tokens",
	"spend_reviews",
];

const applyScheduleDom = (st) => {
	const idInput = st.form.elements.namedItem("id");
	const id = idInput instanceof HTMLInputElement ? idInput.value : "";
	const btn = st.form.querySelector("button.switch");
	const onInput = st.form.elements.namedItem("on");
	if (onInput instanceof HTMLInputElement) {
		onInput.value = st.on ? "0" : "1";
	}
	if (btn) {
		btn.classList.toggle("on", st.on);
		btn.setAttribute("aria-checked", st.on ? "true" : "false");
		const label = btn.querySelector(".switch-label");
		if (label) {
			label.textContent = st.on ? "On" : "Off";
		}
		const vh = btn.querySelector(".vh");
		if (vh) {
			vh.textContent = " Turn schedule " + id + (st.on ? " off" : " on");
		}
	}
	const badge = st.form.previousElementSibling;
	if (badge && badge.classList.contains("state")) {
		badge.className = st.on ? "state ok" : "state";
		badge.textContent = st.on ? "on" : "off";
	}
};

const syncJiraPreviewRemove = (form) => {
	if (!(form instanceof HTMLFormElement) || !form.id.startsWith("jira-remove-")) {
		return;
	}
	const live = form.closest("section")?.querySelector("form.fields");
	if (!(live instanceof HTMLFormElement)) {
		return;
	}
	const srcSite = live.elements.namedItem("site");
	const dstSite = form.elements.namedItem("site");
	if (srcSite instanceof HTMLInputElement && dstSite instanceof HTMLInputElement) {
		dstSite.value = srcSite.value;
	}
	const preview = form.elements.namedItem("preview");
	if (!(preview instanceof HTMLInputElement)) {
		return;
	}
	for (const name of ["email", "cloud_id", "add_project"]) {
		const src = live.elements.namedItem(name);
		const dst = form.elements.namedItem(name);
		if (src instanceof HTMLInputElement && dst instanceof HTMLInputElement) {
			dst.value = src.value;
		}
	}
	const dstProjects = form.elements.namedItem("projects");
	if (dstProjects instanceof HTMLInputElement) {
		dstProjects.value = Array.from(live.querySelectorAll('input[name="projects"]:checked'))
			.map((el) => (el instanceof HTMLInputElement ? el.value : ""))
			.filter(Boolean)
			.join("\n");
	}
};

const repoSearchDebounceMs = 150;
let repoSearchTimer = 0;

const flushRepoSearch = () => {
	if (repoSearchTimer !== 0) {
		window.clearTimeout(repoSearchTimer);
		repoSearchTimer = 0;
	}
	syncReposPanel();
};

document.addEventListener("input", (ev) => {
	const target = ev.target;
	if (target instanceof HTMLInputElement && target.id === "repo-q") {
		window.clearTimeout(repoSearchTimer);
		repoSearchTimer = window.setTimeout(() => {
			repoSearchTimer = 0;
			clearKeepVisible();
			syncReposPanel();
		}, repoSearchDebounceMs);
	}
});

document.addEventListener("change", (ev) => {
	const target = ev.target;
	if (target instanceof HTMLSelectElement && target.id === "repo-account-filter") {
		clearKeepVisible();
		flushRepoSearch();
	}
});

document.addEventListener("submit", (ev) => {
	const form = ev.target;
	if (form instanceof HTMLFormElement && form.classList.contains("repo-search")) {
		ev.preventDefault();
		clearKeepVisible();
		flushRepoSearch();
		return;
	}
	if (form instanceof HTMLFormElement && form.classList.contains("repo-star-form") && typeof window.fetch === "function") {
		const li = form.closest("li.repo-item");
		const list = document.getElementById("repo-list");
		const repoName = li instanceof HTMLLIElement ? (li.dataset.repo ?? "") : "";
		if (li instanceof HTMLLIElement && list && repoName !== "") {
			ev.preventDefault();
			if (form.dataset.busy === "1") {
				return;
			}
			form.dataset.busy = "1";
			li.dataset.mutSeq = String(Number(li.dataset.mutSeq ?? "0") + 1);
			const prev = li.dataset.starred === "1";
			const next = !prev;
			const body = encodeFormBody({ form, sub: ev.submitter });
			applyStarDom({ li, starred: next });
			reorderRepoItems(list);
			flushRepoSearch();
			void fetch(form.action, {
				method: "POST",
				headers: {
					"Content-Type": "application/x-www-form-urlencoded;charset=UTF-8",
					"X-Requested-With": "fetch",
				},
				body,
			}).then(async (res) => {
				const msg = !res.ok ? await res.text() : "";
				const curLi = findRepoItem(repoName) ?? li;
				const curForm = curLi.querySelector("form.repo-star-form") ?? form;
				delete curForm.dataset.busy;
				delete form.dataset.busy;
				if (!res.ok) {
					applyStarDom({ li: curLi, starred: prev });
					const curList = document.getElementById("repo-list");
					if (curList) {
						reorderRepoItems(curList);
					}
					syncReposPanel();
					showProblemBanner({ msg, near: curLi });
					return;
				}
				clearProblemBanner();
			}).catch(() => {
				const curLi = findRepoItem(repoName) ?? li;
				const curForm = curLi.querySelector("form.repo-star-form") ?? form;
				delete curForm.dataset.busy;
				delete form.dataset.busy;
				applyStarDom({ li: curLi, starred: prev });
				const curList = document.getElementById("repo-list");
				if (curList) {
					reorderRepoItems(curList);
				}
				syncReposPanel();
				showProblemBanner({ msg: "", near: curLi });
			});
			return;
		}
	}
	if (form instanceof HTMLFormElement && form.classList.contains("repo-tickets-form") && typeof window.fetch === "function") {
		const li = form.closest("li.repo-item");
		const repoName = li instanceof HTMLLIElement ? (li.dataset.repo ?? "") : "";
		if (li instanceof HTMLLIElement && repoName !== "") {
			ev.preventDefault();
			if (form.dataset.busy === "1") {
				return;
			}
			form.dataset.busy = "1";
			li.dataset.mutSeq = String(Number(li.dataset.mutSeq ?? "0") + 1);
			const prev = li.dataset.tickets === "1";
			const next = !prev;
			const body = encodeFormBody({ form, sub: ev.submitter });
			if (!li.hidden) {
				li.dataset.keepVisible = "1";
			}
			applyTicketsDom({ li, on: next });
			flushRepoSearch();
			void fetch(form.action, {
				method: "POST",
				headers: {
					"Content-Type": "application/x-www-form-urlencoded;charset=UTF-8",
					"X-Requested-With": "fetch",
				},
				body,
			}).then(async (res) => {
				const msg = !res.ok ? await res.text() : "";
				const curLi = findRepoItem(repoName) ?? li;
				const curForm = curLi.querySelector("form.repo-tickets-form") ?? form;
				delete curForm.dataset.busy;
				delete form.dataset.busy;
				if (!res.ok) {
					applyTicketsDom({ li: curLi, on: prev });
					syncReposPanel();
					showProblemBanner({ msg, near: curLi });
					return;
				}
				clearProblemBanner();
			}).catch(() => {
				const curLi = findRepoItem(repoName) ?? li;
				const curForm = curLi.querySelector("form.repo-tickets-form") ?? form;
				delete curForm.dataset.busy;
				delete form.dataset.busy;
				applyTicketsDom({ li: curLi, on: prev });
				syncReposPanel();
				showProblemBanner({ msg: "", near: curLi });
			});
			return;
		}
	}
	if (form instanceof HTMLFormElement && form.classList.contains("repo-coderabbit-form") && typeof window.fetch === "function") {
		const li = form.closest("li.repo-item");
		const repoName = li instanceof HTMLLIElement ? (li.dataset.repo ?? "") : "";
		if (li instanceof HTMLLIElement && repoName !== "") {
			ev.preventDefault();
			if (form.dataset.busy === "1") {
				return;
			}
			form.dataset.busy = "1";
			li.dataset.mutSeq = String(Number(li.dataset.mutSeq ?? "0") + 1);
			const prev = li.dataset.coderabbitOff !== "1";
			const next = !prev;
			const body = encodeFormBody({ form, sub: ev.submitter });
			if (!li.hidden) {
				li.dataset.keepVisible = "1";
			}
			applyCoderabbitDom({ li, on: next });
			flushRepoSearch();
			void fetch(form.action, {
				method: "POST",
				headers: {
					"Content-Type": "application/x-www-form-urlencoded;charset=UTF-8",
					"X-Requested-With": "fetch",
				},
				body,
			}).then(async (res) => {
				const msg = !res.ok ? await res.text() : "";
				const curLi = findRepoItem(repoName) ?? li;
				const curForm = curLi.querySelector("form.repo-coderabbit-form") ?? form;
				delete curForm.dataset.busy;
				delete form.dataset.busy;
				if (!res.ok) {
					applyCoderabbitDom({ li: curLi, on: prev });
					syncReposPanel();
					showProblemBanner({ msg, near: curLi });
					return;
				}
				clearProblemBanner();
			}).catch(() => {
				const curLi = findRepoItem(repoName) ?? li;
				const curForm = curLi.querySelector("form.repo-coderabbit-form") ?? form;
				delete curForm.dataset.busy;
				delete form.dataset.busy;
				applyCoderabbitDom({ li: curLi, on: prev });
				syncReposPanel();
				showProblemBanner({ msg: "", near: curLi });
			});
			return;
		}
	}
	if (form instanceof HTMLFormElement && form.classList.contains("repo-coderabbit-deep-form") && typeof window.fetch === "function") {
		const li = form.closest("li.repo-item");
		const repoName = li instanceof HTMLLIElement ? (li.dataset.repo ?? "") : "";
		if (li instanceof HTMLLIElement && repoName !== "") {
			ev.preventDefault();
			if (form.dataset.busy === "1" || li.dataset.coderabbitOff === "1") {
				return;
			}
			form.dataset.busy = "1";
			li.dataset.mutSeq = String(Number(li.dataset.mutSeq ?? "0") + 1);
			const prev = li.dataset.coderabbitDeepOff !== "1";
			const next = !prev;
			const body = encodeFormBody({ form, sub: ev.submitter });
			if (!li.hidden) {
				li.dataset.keepVisible = "1";
			}
			applyCoderabbitDeepDom({ li, on: next });
			flushRepoSearch();
			void fetch(form.action, {
				method: "POST",
				headers: {
					"Content-Type": "application/x-www-form-urlencoded;charset=UTF-8",
					"X-Requested-With": "fetch",
				},
				body,
			}).then(async (res) => {
				const msg = !res.ok ? await res.text() : "";
				const curLi = findRepoItem(repoName) ?? li;
				const curForm = curLi.querySelector("form.repo-coderabbit-deep-form") ?? form;
				delete curForm.dataset.busy;
				delete form.dataset.busy;
				if (!res.ok) {
					applyCoderabbitDeepDom({ li: curLi, on: prev });
					syncReposPanel();
					showProblemBanner({ msg, near: curLi });
					return;
				}
				clearProblemBanner();
			}).catch(() => {
				const curLi = findRepoItem(repoName) ?? li;
				const curForm = curLi.querySelector("form.repo-coderabbit-deep-form") ?? form;
				delete curForm.dataset.busy;
				delete form.dataset.busy;
				applyCoderabbitDeepDom({ li: curLi, on: prev });
				syncReposPanel();
				showProblemBanner({ msg: "", near: curLi });
			});
			return;
		}
	}
	if (form instanceof HTMLFormElement && form.classList.contains("repo-coderabbit-verify-form") && typeof window.fetch === "function") {
		const li = form.closest("li.repo-item");
		const repoName = li instanceof HTMLLIElement ? (li.dataset.repo ?? "") : "";
		if (li instanceof HTMLLIElement && repoName !== "") {
			ev.preventDefault();
			if (form.dataset.busy === "1") {
				return;
			}
			form.dataset.busy = "1";
			li.dataset.mutSeq = String(Number(li.dataset.mutSeq ?? "0") + 1);
			const prev = li.dataset.coderabbitVerify === "1";
			const next = !prev;
			const body = encodeFormBody({ form, sub: ev.submitter });
			if (!li.hidden) {
				li.dataset.keepVisible = "1";
			}
			applyCoderabbitVerifyDom({ li, on: next });
			flushRepoSearch();
			void fetch(form.action, {
				method: "POST",
				headers: {
					"Content-Type": "application/x-www-form-urlencoded;charset=UTF-8",
					"X-Requested-With": "fetch",
				},
				body,
			}).then(async (res) => {
				const msg = !res.ok ? await res.text() : "";
				const curLi = findRepoItem(repoName) ?? li;
				const curForm = curLi.querySelector("form.repo-coderabbit-verify-form") ?? form;
				delete curForm.dataset.busy;
				delete form.dataset.busy;
				if (!res.ok) {
					applyCoderabbitVerifyDom({ li: curLi, on: prev });
					syncReposPanel();
					showProblemBanner({ msg, near: curLi });
					return;
				}
				clearProblemBanner();
			}).catch(() => {
				const curLi = findRepoItem(repoName) ?? li;
				const curForm = curLi.querySelector("form.repo-coderabbit-verify-form") ?? form;
				delete curForm.dataset.busy;
				delete form.dataset.busy;
				applyCoderabbitVerifyDom({ li: curLi, on: prev });
				syncReposPanel();
				showProblemBanner({ msg: "", near: curLi });
			});
			return;
		}
	}
	if (form instanceof HTMLFormElement && form.classList.contains("schedule-on-form") && typeof window.fetch === "function") {
		const btn = form.querySelector("button.switch");
		const schedLi = form.closest("li.repo");
		if (btn) {
			ev.preventDefault();
			if (form.dataset.busy === "1") {
				return;
			}
			form.dataset.busy = "1";
			const prev = btn.getAttribute("aria-checked") === "true";
			const next = !prev;
			const body = encodeFormBody({ form, sub: ev.submitter });
			applyScheduleDom({ form, on: next });
			void fetch(form.action, {
				method: "POST",
				headers: {
					"Content-Type": "application/x-www-form-urlencoded;charset=UTF-8",
					"X-Requested-With": "fetch",
				},
				body,
			}).then(async (res) => {
				try {
					if (!res.ok) {
						const msg = await res.text();
						applyScheduleDom({ form, on: prev });
						showProblemBanner({ msg, near: schedLi ?? form });
						return;
					}
					clearProblemBanner();
				} finally {
					delete form.dataset.busy;
				}
			}).catch(() => {
				delete form.dataset.busy;
				applyScheduleDom({ form, on: prev });
				showProblemBanner({ msg: "", near: schedLi ?? form });
			});
			return;
		}
	}
	if (form instanceof HTMLFormElement && form.classList.contains("repo-infer-form") && typeof window.fetch === "function" && typeof window.DOMParser === "function") {
		const li = form.closest("li.repo-item");
		const repoName = li instanceof HTMLLIElement ? (li.dataset.repo ?? "") : "";
		if (li instanceof HTMLLIElement && repoName !== "") {
			ev.preventDefault();
			if (form.dataset.busy === "1") {
				return;
			}
			form.dataset.busy = "1";
			const startSeq = Number(li.dataset.mutSeq ?? "0");
			const hadBusyToggle = ["repo-star-form", "repo-tickets-form", "repo-coderabbit-form", "repo-coderabbit-deep-form", "repo-coderabbit-verify-form"].some(
				(cls) => li.querySelector("form." + cls)?.dataset.busy === "1",
			);
			const subBtn = ev.submitter instanceof HTMLButtonElement
				? ev.submitter
				: document.querySelector('button[form="' + form.id + '"]');
			if (subBtn) {
				subBtn.disabled = true;
			}
			const body = encodeFormBody({ form, sub: null });
			void fetch(form.action, {
				method: "POST",
				headers: {
					"Content-Type": "application/x-www-form-urlencoded;charset=UTF-8",
				},
				body,
			}).then(async (res) => {
				const html = await res.text();
				delete form.dataset.busy;
				const doc = new DOMParser().parseFromString(html, "text/html");
				const nextLi = Array.from(doc.querySelectorAll("li.repo-item")).find(
					(el) => el.dataset.repo === repoName,
				);
				const nextBanner = doc.querySelector("main > p.banner");
				const isProblem = !res.ok || Boolean(nextBanner?.classList.contains("problem"));
				const curBanner = document.querySelector("main > p.banner");
				if (!isProblem && nextBanner) {
					clearAsyncProblems();
					nextBanner.setAttribute("role", "status");
					if (curBanner) {
						curBanner.replaceWith(nextBanner);
					} else {
						document.querySelector("main p.lede")?.insertAdjacentElement("afterend", nextBanner);
					}
				}
				const nextAgy = Array.from(doc.querySelectorAll("section.panel")).find(
					(el) => el.getAttribute("aria-label") === "agy's rules",
				);
				const curAgy = Array.from(document.querySelectorAll("section.panel")).find(
					(el) => el.getAttribute("aria-label") === "agy's rules",
				);
				if (nextAgy && curAgy) {
					curAgy.replaceWith(nextAgy);
				}
				if (nextLi && li.isConnected) {
					const curSeq = Number(li.dataset.mutSeq ?? "0");
					const isOpen = Boolean(li.querySelector("details.more")?.hasAttribute("open"));
					const curTab = activeRepoTab(li);
					const curKeep = li.dataset.keepVisible ?? "";
					const curFields = new Map();
					for (const name of repoSettingFields) {
						const field = li.querySelector('[form^="repo-settings-"][name="' + name + '"]');
						if (field instanceof HTMLInputElement || field instanceof HTMLSelectElement) {
							curFields.set(name, field.value);
						}
					}
					let hasBusyToggle = false;
					for (const cls of ["repo-star-form", "repo-tickets-form", "repo-coderabbit-form", "repo-coderabbit-deep-form", "repo-coderabbit-verify-form"]) {
						if (li.querySelector("form." + cls)?.dataset.busy === "1") {
							hasBusyToggle = true;
							const dstForm = nextLi.querySelector("form." + cls);
							if (dstForm) {
								dstForm.dataset.busy = "1";
							}
						}
					}
					if (isOpen) {
						nextLi.querySelector("details.more")?.setAttribute("open", "");
					} else {
						nextLi.querySelector("details.more")?.removeAttribute("open");
					}
					activateRepoTab({ li: nextLi, tab: curTab, focus: false, persist: false });
					if (curKeep !== "") {
						nextLi.dataset.keepVisible = curKeep;
					}
					nextLi.dataset.mutSeq = String(curSeq);
					if (curSeq !== startSeq || hadBusyToggle || hasBusyToggle) {
						applyStarDom({ li: nextLi, starred: li.dataset.starred === "1" });
						applyTicketsDom({ li: nextLi, on: li.dataset.tickets === "1" });
						applyCoderabbitDom({ li: nextLi, on: li.dataset.coderabbitOff !== "1" });
						applyCoderabbitDeepDom({ li: nextLi, on: li.dataset.coderabbitDeepOff !== "1" });
						applyCoderabbitVerifyDom({ li: nextLi, on: li.dataset.coderabbitVerify === "1" });
					} else {
						syncRepoSourcesUi(nextLi);
					}
					curFields.forEach((val, name) => {
						const dst = nextLi.querySelector('[form^="repo-settings-"][name="' + String(name) + '"]');
						if ((dst instanceof HTMLInputElement || dst instanceof HTMLSelectElement) && typeof val === "string") {
							dst.value = val;
						}
					});
					const findRestoreFocus = () => {
						const active = document.activeElement;
						if (!(active instanceof HTMLElement) || !li.contains(active)) {
							return null;
						}
						if (active.id) {
							return Array.from(nextLi.querySelectorAll("[id]")).find(
								(el) => el.id === active.id,
							) ?? null;
						}
						for (const sel of [
							'button[form^="repo-infer-"]',
							'button[form^="repo-settings-"]',
							"form.repo-star-form button",
							"form.repo-tickets-form button",
							"form.repo-coderabbit-form button",
							"form.repo-coderabbit-deep-form button",
							"form.repo-coderabbit-verify-form button",
							"details.more > summary",
						]) {
							if (active.matches(sel)) {
								return nextLi.querySelector(sel);
							}
						}
						return null;
					};
					const restoreFocus = findRestoreFocus();
					li.replaceWith(nextLi);
					const list = document.getElementById("repo-list");
					if (list) {
						reorderRepoItems(list);
					}
					syncReposPanel();
					if (restoreFocus && !nextLi.hidden) {
						restoreFocus.focus({ preventScroll: true });
					}
					if (isProblem) {
						showProblemBanner({ msg: nextBanner?.textContent ?? (!res.ok ? html : ""), near: nextLi });
					}
				} else {
					if (subBtn) {
						subBtn.disabled = false;
					}
					showProblemBanner({ msg: nextBanner?.textContent ?? (!res.ok ? html : ""), near: findRepoItem(repoName) ?? li });
				}
			}).catch(() => {
				delete form.dataset.busy;
				if (subBtn) {
					subBtn.disabled = false;
				}
				showProblemBanner({ msg: "", near: findRepoItem(repoName) ?? li });
			});
			return;
		}
	}
	if (form instanceof HTMLFormElement && typeof window.fetch === "function" && typeof window.DOMParser === "function") {
		const switchBtn = form.querySelector('button.switch[role="switch"]');
		const panel = form.closest("section.panel");
		const panelLabel = panel?.getAttribute("aria-label") ?? "";
		if (switchBtn && panel && panelLabel) {
			ev.preventDefault();
			if (form.dataset.busy === "1") {
				return;
			}
			form.dataset.busy = "1";
			const prev = switchBtn.getAttribute("aria-checked") === "true";
			const body = encodeFormBody({ form, sub: ev.submitter });
			switchBtn.classList.toggle("on", !prev);
			switchBtn.setAttribute("aria-checked", !prev ? "true" : "false");
			void fetch(form.action, {
				method: "POST",
				headers: {
					"Content-Type": "application/x-www-form-urlencoded;charset=UTF-8",
				},
				body,
			}).then(async (res) => {
				const html = await res.text();
				delete form.dataset.busy;
				const doc = new DOMParser().parseFromString(html, "text/html");
				const nextPanel = Array.from(doc.querySelectorAll("section.panel")).find(
					(el) => el.getAttribute("aria-label") === panelLabel,
				);
				const nextBanner = doc.querySelector("p.banner.problem");
				if (res.ok && nextPanel && !nextBanner) {
					clearProblemBanner();
					const wasFocused = document.activeElement === switchBtn;
					if (panelLabel === "Jira" || panelLabel === "Teams") {
						const curHead = panel.querySelector(":scope > .panel-head");
						const nextHead = nextPanel.querySelector(":scope > .panel-head");
						if (curHead && nextHead) {
							curHead.replaceWith(nextHead);
						}
						const curOnOff = panel.querySelector(":scope > .onoff");
						const nextOnOff = nextPanel.querySelector(":scope > .onoff");
						if (curOnOff && nextOnOff) {
							curOnOff.replaceWith(nextOnOff);
						} else if (curOnOff) {
							curOnOff.remove();
						} else if (nextOnOff) {
							panel.querySelector(":scope > .panel-head")?.insertAdjacentElement("afterend", nextOnOff);
						}
						if (panelLabel === "Jira") {
							const curRepos = document.getElementById("repos");
							const nextRepos = doc.getElementById("repos");
							if (curRepos && nextRepos) {
								curRepos.dataset.jiraActive = nextRepos.dataset.jiraActive ?? "0";
								syncAllRepoSourcesUi();
							}
						}
						if (wasFocused) {
							panel.querySelector('button.switch[role="switch"]')?.focus({ preventScroll: true });
						}
					} else {
						panel.replaceWith(nextPanel);
						if (wasFocused) {
							nextPanel.querySelector('button.switch[role="switch"]')?.focus({ preventScroll: true });
						}
					}
				} else {
					switchBtn.classList.toggle("on", prev);
					switchBtn.setAttribute("aria-checked", prev ? "true" : "false");
					showProblemBanner({ msg: nextBanner?.textContent ?? (!res.ok ? html : ""), near: panel });
				}
			}).catch(() => {
				delete form.dataset.busy;
				switchBtn.classList.toggle("on", prev);
				switchBtn.setAttribute("aria-checked", prev ? "true" : "false");
				showProblemBanner({ msg: "", near: panel });
			});
			return;
		}
	}
	syncJiraPreviewRemove(form);
	const anchor = form instanceof HTMLFormElement ? form.closest("section.panel") : null;
	saveCurrentView({
		restore: true,
		panel: anchor?.getAttribute("aria-label") ?? "",
		top: anchor ? anchor.getBoundingClientRect().top : 0,
	});
});

document.addEventListener("invalid", (ev) => {
	const target = ev.target;
	if (!(target instanceof HTMLElement)) {
		return;
	}
	const panel = target.closest(".repo-tabpanel");
	const li = target.closest("li.repo-item");
	const tabName = panel instanceof HTMLElement ? (panel.dataset.repoPanel ?? "") : "";
	if (li instanceof HTMLLIElement && tabName !== "") {
		const details = li.querySelector("details.repo-settings");
		if (details instanceof HTMLDetailsElement && !details.open) {
			details.open = true;
		}
		activateRepoTab({ li, tab: tabName, focus: false, persist: true });
	}
}, true);

document.addEventListener("keydown", (ev) => {
	const target = ev.target;
	if (!(target instanceof HTMLButtonElement) || !target.matches('.repo-tabs [role="tab"]')) {
		return;
	}
	const li = target.closest("li.repo-item");
	if (!(li instanceof HTMLLIElement)) {
		return;
	}
	const tabs = Array.from(li.querySelectorAll('.repo-tabs [role="tab"]'));
	const idx = tabs.indexOf(target);
	if (idx < 0 || tabs.length === 0) {
		return;
	}
	let nextIdx = -1;
	if (ev.key === "ArrowRight") {
		nextIdx = (idx + 1) % tabs.length;
	} else if (ev.key === "ArrowLeft") {
		nextIdx = (idx - 1 + tabs.length) % tabs.length;
	} else if (ev.key === "Home") {
		nextIdx = 0;
	} else if (ev.key === "End") {
		nextIdx = tabs.length - 1;
	}
	if (nextIdx < 0) {
		return;
	}
	const nextBtn = tabs[nextIdx];
	if (nextBtn && nextBtn.dataset.repoTab) {
		ev.preventDefault();
		activateRepoTab({ li, tab: nextBtn.dataset.repoTab, focus: true, persist: true });
	}
});

document.addEventListener("click", (ev) => {
	const target = ev.target;
	if (!(target instanceof Element)) {
		return;
	}
	const tabBtn = target.closest('.repo-tabs [role="tab"]');
	if (tabBtn instanceof HTMLButtonElement) {
		const li = tabBtn.closest("li.repo-item");
		if (li instanceof HTMLLIElement && tabBtn.dataset.repoTab) {
			activateRepoTab({ li, tab: tabBtn.dataset.repoTab, focus: false, persist: true });
			return;
		}
	}
	const toggle = target.closest(".theme-toggle");
	if (toggle) {
		const next = document.documentElement.dataset.theme === "light" ? "dark" : "light";
		applyTheme(next);
		try {
			localStorage.setItem(themeStorageKey, next);
		} catch {
			// Ignore storage errors in private browsing.
		}
		return;
	}
	const viewLink = target.closest("a[data-repo-view]");
	if (viewLink instanceof HTMLAnchorElement) {
		const panel = document.getElementById("repos");
		if (panel) {
			ev.preventDefault();
			clearKeepVisible();
			panel.dataset.repoActiveView = normalizeRepoView(viewLink.dataset.repoView ?? "setup");
			flushRepoSearch();
			return;
		}
	}
	const clearLink = target.closest("a.repo-clear");
	if (clearLink instanceof HTMLAnchorElement) {
		const input = document.getElementById("repo-q");
		const acctSelect = document.getElementById("repo-account-filter");
		if (input instanceof HTMLInputElement || acctSelect instanceof HTMLSelectElement) {
			ev.preventDefault();
			if (input instanceof HTMLInputElement) {
				input.value = "";
			}
			if (acctSelect instanceof HTMLSelectElement) {
				acctSelect.value = "";
			}
			clearKeepVisible();
			flushRepoSearch();
			if (input instanceof HTMLInputElement) {
				input.focus();
			}
			return;
		}
	}
	const link = target.closest("a");
	if (!link || link.closest(".views") || link.closest(".brand")) {
		return;
	}
	saveCurrentView({ restore: Boolean(link.closest(".crumb")), panel: "", top: 0 });
});

const liveRefreshMs = 5000;
const idleRefreshMs = 10000;
let liveTimer = 0;
let liveIntervalMs = 0;
let liveBusy = false;

const desiredRefreshMs = (main) => {
	if (!main) {
		return 0;
	}
	if (main.dataset.live === "1") {
		return liveRefreshMs;
	}
	if (main.dataset.idleRefresh === "1") {
		return idleRefreshMs;
	}
	return 0;
};

const stopLiveRefresh = () => {
	if (liveTimer !== 0) {
		window.clearInterval(liveTimer);
		liveTimer = 0;
		liveIntervalMs = 0;
	}
};

const shouldPauseLiveRefresh = () => {
	if (document.visibilityState === "hidden") {
		return true;
	}
	if (document.querySelector("dialog[open]") !== null || document.querySelector("form[data-busy]") !== null) {
		return true;
	}
	const active = document.activeElement;
	if (active instanceof HTMLInputElement || active instanceof HTMLTextAreaElement || active instanceof HTMLSelectElement) {
		return true;
	}
	if (active instanceof HTMLElement && active.isContentEditable) {
		return true;
	}
	const sel = window.getSelection();
	return Boolean(sel && sel.toString().length > 0);
};

const unkeyedDetails = (root) =>
	Array.from(root.querySelectorAll("details")).filter((el) => !el.dataset.disclosure);

const readFocusedSummary = (root) => {
	const active = document.activeElement;
	if (!(active instanceof HTMLElement) || !root.contains(active)) {
		return null;
	}
	const summary = active.closest("summary");
	const details = summary?.closest("details");
	if (!summary || !details || !root.contains(details)) {
		return null;
	}
	const key = details.dataset.disclosure ?? "";
	if (key) {
		return { key, unkeyedIndex: -1 };
	}
	const idx = unkeyedDetails(root).indexOf(details);
	return idx >= 0 ? { key: "", unkeyedIndex: idx } : null;
};

const findSummaryDetails = (opts) => {
	if (opts.target.key) {
		return Array.from(opts.root.querySelectorAll("details")).find(
			(el) => el.dataset.disclosure === opts.target.key,
		) ?? null;
	}
	if (opts.target.unkeyedIndex >= 0) {
		return unkeyedDetails(opts.root)[opts.target.unkeyedIndex] ?? null;
	}
	return null;
};

const restoreFocusedSummary = (opts) => {
	const details = findSummaryDetails(opts);
	const summary = details ? Array.from(details.children).find((el) => el.tagName === "SUMMARY") : null;
	if (summary instanceof HTMLElement) {
		summary.focus({ preventScroll: true });
	}
};

const readFocusedStage = (root) => {
	const active = document.activeElement;
	if (!(active instanceof HTMLElement) || !root.contains(active)) {
		return "";
	}
	const stage = active.closest("a.wf-stage");
	if (!stage || !root.contains(stage)) {
		return "";
	}
	return Array.from(stage.classList).find((cls) => cls.startsWith("wf-col-")) ?? "";
};

const restoreFocusedStage = (opts) => {
	if (!opts.col) {
		return;
	}
	const next = opts.root.querySelector("a.wf-stage." + opts.col);
	if (next) {
		next.focus({ preventScroll: true });
	}
};

const formRecordID = (form) =>
	form.querySelector('input[name="id"]')?.defaultValue ?? "";

const matchingAnchors = (opts) =>
	Array.from(opts.root.querySelectorAll("a[href]")).filter(
		(el) => (el.getAttribute("href") ?? "") === opts.target.href,
	);

const matchingFormButtons = (opts) =>
	Array.from(opts.root.querySelectorAll("button")).filter((el) => {
		const form = el.form ?? el.closest("form");
		if (!(form instanceof HTMLFormElement)) {
			return false;
		}
		return (form.getAttribute("action") ?? "") === opts.target.action && formRecordID(form) === opts.target.formID;
	});

const readFocusedControl = (root) => {
	const active = document.activeElement;
	if (!(active instanceof HTMLElement) || active === root || !root.contains(active)) {
		return null;
	}
	if (active.id) {
		return { kind: "id", id: active.id, href: "", action: "", formID: "", index: 0 };
	}
	const anchor = active.closest("a[href]");
	if (anchor instanceof HTMLAnchorElement && root.contains(anchor)) {
		const href = anchor.getAttribute("href") ?? "";
		const target = { kind: "href", id: "", href, action: "", formID: "", index: 0 };
		const idx = matchingAnchors({ root, target }).indexOf(anchor);
		return idx >= 0 ? { kind: "href", id: "", href, action: "", formID: "", index: idx } : null;
	}
	const button = active.closest("button");
	if (button instanceof HTMLButtonElement && root.contains(button)) {
		const form = button.form ?? button.closest("form");
		if (form instanceof HTMLFormElement) {
			const action = form.getAttribute("action") ?? "";
			const formID = formRecordID(form);
			const target = { kind: "button", id: "", href: "", action, formID, index: 0 };
			const idx = matchingFormButtons({ root, target }).indexOf(button);
			return idx >= 0 ? { kind: "button", id: "", href: "", action, formID, index: idx } : null;
		}
	}
	return null;
};

const findFocusedControl = (opts) => {
	if (opts.target.kind === "id" && opts.target.id) {
		return Array.from(opts.root.querySelectorAll("[id]")).find(
			(el) => el.id === opts.target.id,
		) ?? null;
	}
	if (opts.target.kind === "href" && opts.target.href) {
		const anchors = matchingAnchors(opts);
		return anchors[opts.target.index] ?? anchors[0] ?? null;
	}
	if (opts.target.kind === "button" && opts.target.action) {
		const buttons = matchingFormButtons(opts);
		return buttons[opts.target.index] ?? buttons[0] ?? null;
	}
	return null;
};

const restoreFocusedControl = (opts) => {
	const next = findFocusedControl(opts);
	if (next) {
		next.focus({ preventScroll: true });
	}
};

const refreshLive = () => {
	const main = document.getElementById("content");
	if (desiredRefreshMs(main) === 0) {
		stopLiveRefresh();
		return;
	}
	if (liveBusy || shouldPauseLiveRefresh()) {
		return;
	}
	liveBusy = true;
	fetch(location.href, { credentials: "same-origin" }).then((res) => {
		if (!res.ok) {
			return "";
		}
		return res.text();
	}).then((html) => {
		liveBusy = false;
		if (!html || shouldPauseLiveRefresh()) {
			return;
		}
		const doc = new DOMParser().parseFromString(html, "text/html");
		const nextMain = doc.getElementById("content");
		const curMain = document.getElementById("content");
		if (!nextMain || !curMain) {
			return;
		}
		const snap = readOpenDisclosures();
		const focusedSummary = readFocusedSummary(curMain);
		const focusedStage = readFocusedStage(curMain);
		const focusedControl = readFocusedControl(curMain);
		const y = window.scrollY;
		const typed = new Map();
		curMain.querySelectorAll("input[id]").forEach((el) => {
			if (el instanceof HTMLInputElement && el.value !== el.defaultValue) {
				typed.set(el.id, el.value);
			}
		});
		curMain.replaceWith(nextMain);
		typed.forEach((value, id) => {
			const field = document.getElementById(id);
			if (field instanceof HTMLInputElement) {
				field.value = value;
			}
		});
		applyDisclosures(snap);
		const curBeat = document.querySelector(".bar .beat");
		const nextBeat = doc.querySelector(".bar .beat");
		if (curBeat && nextBeat) {
			curBeat.replaceWith(nextBeat);
		}
		window.scrollTo(0, y);
		if (focusedSummary) {
			restoreFocusedSummary({ root: nextMain, target: focusedSummary });
		} else if (focusedStage) {
			restoreFocusedStage({ root: nextMain, col: focusedStage });
		} else if (focusedControl) {
			restoreFocusedControl({ root: nextMain, target: focusedControl });
		}
		startLiveRefresh();
	}).catch(() => {
		liveBusy = false;
	});
};

const startLiveRefresh = () => {
	const main = document.getElementById("content");
	const want = desiredRefreshMs(main);
	if (want === 0) {
		stopLiveRefresh();
		return;
	}
	if (liveTimer !== 0 && liveIntervalMs === want) {
		return;
	}
	stopLiveRefresh();
	liveIntervalMs = want;
	liveTimer = window.setInterval(refreshLive, want);
};

document.addEventListener("visibilitychange", () => {
	if (document.visibilityState === "visible") {
		refreshLive();
		startLiveRefresh();
	}
});

if (document.readyState === "loading") {
	document.addEventListener("DOMContentLoaded", startLiveRefresh);
} else {
	startLiveRefresh();
}
export {};
