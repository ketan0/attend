// background.js — polls attendd for the latest rule + status snapshot and
// stores it in chrome.storage.local. The content script reads from there at
// page load time. Polling cadence is intentionally cheap; immediate enforcement
// happens on document_start, so a slow poll is fine.
//
// Injections (persistent userscript-style page modifications) are reconciled
// against chrome.userScripts after every successful poll:
//   - JS payloads → chrome.userScripts.register (inline code, native match
//     patterns and run-at). Requires the user to enable Developer Mode in
//     chrome://extensions one-time.
//   - CSS payloads → chrome.scripting.insertCSS, dispatched from
//     webNavigation.onCommitted (CSS can't be statically registered with
//     inline content).

importScripts("match.js");

const DAEMON_URL = "http://127.0.0.1:7723";
const USER_SCRIPT_PREFIX = "attend_inj_";

async function poll() {
  try {
    const resp = await fetch(`${DAEMON_URL}/v1/status`, { cache: "no-store" });
    if (!resp.ok) return;
    const data = await resp.json();
    await chrome.storage.local.set({
      rules: data.effective_rules || data.rules || [],
      activeNow: data.active_now || [],
      paused: !!data.paused,
      injections: data.injections || [],
      polledAt: Date.now(),
    });
    await reconcileUserScripts(data.injections || []);
  } catch (e) {
    // Daemon may be down or unreachable. Leave the cache as-is so blocks
    // from the last successful poll still apply (fail-closed for the user's
    // benefit).
  }
}

// reconcileUserScripts unregisters every attend-owned userScript and
// re-registers the current set. Cheap (Chrome handles it in-process) and
// avoids a stateful diff.
async function reconcileUserScripts(injections) {
  if (!chrome.userScripts) return; // browser without userScripts API
  const jsInjections = injections.filter(function (i) { return i.js && i.js.trim() !== ""; });

  let existing = [];
  try {
    existing = await chrome.userScripts.getScripts();
  } catch (e) {
    // getScripts throws when Developer Mode is off — same condition that
    // would block register(). Surface once per session and bail.
    logDevModeIfNeeded(e);
    return;
  }

  const stale = existing
    .filter(function (s) { return s.id.startsWith(USER_SCRIPT_PREFIX); })
    .map(function (s) { return s.id; });
  if (stale.length) {
    try {
      await chrome.userScripts.unregister({ ids: stale });
    } catch (e) {
      console.warn("attend: unregister userScripts failed", e);
    }
  }

  if (jsInjections.length === 0) return;

  const scripts = jsInjections.map(function (i) {
    const world = i.world === "ISOLATED" ? "USER_SCRIPT" : "MAIN";
    return {
      id: USER_SCRIPT_PREFIX + i.id,
      matches: i.match,
      excludeMatches: i.exclude || [],
      js: [{ code: i.js }],
      runAt: i.run_at || "document_idle",
      world: world,
      allFrames: !!i.all_frames,
    };
  });

  try {
    await chrome.userScripts.register(scripts);
  } catch (e) {
    logDevModeIfNeeded(e);
    console.warn("attend: register userScripts failed", e);
  }
}

let devModeWarned = false;
function logDevModeIfNeeded(err) {
  if (devModeWarned) return;
  const msg = String(err && err.message || err || "");
  if (msg.toLowerCase().includes("developer mode")) {
    devModeWarned = true;
    console.warn(
      "attend: chrome.userScripts requires Developer Mode. " +
      "Enable it at chrome://extensions (toggle, top-right) to use JS injections."
    );
  }
}

// CSS dispatcher: insertCSS doesn't have a static-registration form for
// inline strings, so we apply it on every navigation commit. Fast enough
// that most users won't see a flash.
chrome.webNavigation.onCommitted.addListener(async function (details) {
  if (details.frameId !== 0) return; // top frame for now; allFrames TODO
  let store;
  try {
    store = await chrome.storage.local.get("injections");
  } catch (_) { return; }
  const injections = (store.injections || []).filter(function (i) {
    return i.css && i.css.trim() !== "";
  });
  if (injections.length === 0) return;

  for (const inj of injections) {
    if (!attendMatch.injectionMatches(inj, details.url)) continue;
    try {
      await chrome.scripting.insertCSS({
        target: { tabId: details.tabId, allFrames: !!inj.all_frames },
        css: inj.css,
      });
    } catch (e) {
      // Privileged URLs (chrome://, about:) reject. Silently skip.
    }
  }
});

chrome.runtime.onInstalled.addListener(poll);
chrome.runtime.onStartup.addListener(poll);

// chrome.alarms wakes the service worker reliably, unlike setInterval.
chrome.alarms.create("attend-poll", { periodInMinutes: 0.5 });
chrome.alarms.onAlarm.addListener((alarm) => {
  if (alarm.name === "attend-poll") poll();
});

// Per-tab ring buffer of network captures from xnet.js.
// Map<tabId, Array<{url, status, body, ts}>> (max 10 entries per tab).
const tabCaptures = new Map();
const captureWaiters = new Map(); // tabId -> Array<function(item)>

function recordCapture(tabId, item) {
  let buf = tabCaptures.get(tabId);
  if (!buf) {
    buf = [];
    tabCaptures.set(tabId, buf);
  }
  buf.push(item);
  if (buf.length > 10) {
    buf.shift();
  }
  const waiters = captureWaiters.get(tabId);
  if (waiters && waiters.length > 0) {
    for (const cb of [...waiters]) {
      try {
        cb(item);
      } catch (_) {}
    }
  }
}

chrome.tabs.onRemoved.addListener((tabId) => {
  tabCaptures.delete(tabId);
  captureWaiters.delete(tabId);
});

// Allow content scripts to request a fresh poll (e.g. after passing a
// challenge so the cooldown is current), or relay network captures.
chrome.runtime.onMessage.addListener((msg, sender, sendResponse) => {
  if (msg && msg.type === "attend-poll-now") {
    poll().then(() => sendResponse({ ok: true }));
    return true; // async response
  }
  if (msg && msg.type === "intent.check") {
    checkIntent(msg.target, msg.reason).then(sendResponse);
    return true; // async response
  }
  if (msg && msg.type === "net.captured") {
    const tabId = sender && sender.tab && sender.tab.id;
    if (tabId) {
      recordCapture(tabId, {
        url: msg.url || "",
        status: msg.status || 0,
        body: msg.body || "",
        ts: Date.now(),
      });
    }
  }
});

// --- page-job consumer ------------------------------------------------------
//
// The CLI submits ephemeral RPC jobs to attendd; the daemon brokers them to
// the extension via long-poll on /v1/page/jobs/next. We keep one outstanding
// long-poll open at all times, dispatch by job.kind, and post the result.
//
// Service workers can be terminated when idle, but an outstanding fetch keeps
// the SW alive, so this loop self-sustains. On SW restart, onStartup /
// onInstalled / the alarm wake us up and we re-enter the loop.

let pageJobLoopRunning = false;
async function ensurePageJobLoop() {
  if (pageJobLoopRunning) return;
  pageJobLoopRunning = true;
  try {
    while (true) {
      let job;
      try {
        const resp = await fetch(`${DAEMON_URL}/v1/page/jobs/next?wait=25s`);
        if (resp.status === 204) continue;
        if (!resp.ok) {
          await sleep(2000);
          continue;
        }
        job = await resp.json();
      } catch (e) {
        await sleep(2000);
        continue;
      }
      const result = await runPageJob(job).catch((e) => ({
        ok: false,
        error: String(e && e.message || e),
      }));
      try {
        await fetch(`${DAEMON_URL}/v1/page/jobs/${job.id}/result`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(result),
        });
      } catch (e) {
        // Daemon went away mid-flight; nothing to do — caller will time out.
      }
    }
  } finally {
    pageJobLoopRunning = false;
  }
}

function sleep(ms) { return new Promise((r) => setTimeout(r, ms)); }

async function runPageJob(job) {
  switch (job.kind) {
    case "tabs.list":
      return await jobTabsList();
    case "tabs.open":
      return await jobTabsOpen(job.payload || {});
    case "tabs.close":
      return await jobTabsClose(job.payload || {});
    case "window.focus":
      return await jobWindowFocus(job.payload || {});
    case "window.unfocus":
      return await jobWindowUnfocus(job.payload || {});
    case "page.dump":
      return await jobPageDump(job.payload || {});
    case "page.exec":
      return await jobPageExec(job.payload || {});
    case "page.scroll":
      return await jobPageScroll(job.payload || {});
    case "page.capture":
      return await jobPageCapture(job.payload || {});
    case "page.captures":
      return await jobPageCaptures(job.payload || {});
    default:
      return { ok: false, error: "unknown job kind: " + job.kind };
  }
}

async function jobTabsList() {
  const tabs = await chrome.tabs.query({});
  const out = tabs.map(function (t) {
    return {
      tab_id: t.id,
      url: t.url || "",
      title: t.title || "",
      active: !!t.active,
      window_id: t.windowId,
    };
  });
  return { ok: true, value: out };
}

// getWindowLeft attempts to place the window on the right side of the screen
// via chrome.system.display, falling back to 0.
async function getWindowLeft(width = 900) {
  try {
    if (chrome.system && chrome.system.display && chrome.system.display.getInfo) {
      const displays = await chrome.system.display.getInfo();
      if (displays && displays.length > 0) {
        const bounds = displays[0].bounds;
        if (bounds && bounds.width) {
          return Math.max(0, bounds.width - 920);
        }
      }
    }
  } catch (_) {}
  return 0;
}

// isFeedTab returns true if the tab is currently at Twitter/X's home feed.
function isFeedTab(tab) {
  if (!tab) return false;
  return attendMatch.isFeedUrl(tab.url) || attendMatch.isFeedUrl(tab.pendingUrl);
}

// waitForTabComplete listens for chrome.tabs.onUpdated until the specified
// tab transitions to status === "complete", or rejects if closed / timed out.
function waitForTabComplete(tabId, timeoutMs = 300000) {
  let cleanup;
  let timer;
  const promise = new Promise((resolve, reject) => {
    function onUpdated(updatedTabId, changeInfo, tab) {
      if (updatedTabId === tabId && changeInfo.status === "complete") {
        cleanup();
        resolve(tab);
      }
    }
    function onRemoved(removedTabId) {
      if (removedTabId === tabId) {
        cleanup();
        reject(new Error(`tab ${tabId} was closed before loading completed`));
      }
    }
    cleanup = function () {
      if (timer) clearTimeout(timer);
      chrome.tabs.onUpdated.removeListener(onUpdated);
      chrome.tabs.onRemoved.removeListener(onRemoved);
    };
    timer = setTimeout(() => {
      cleanup();
      reject(new Error(`timed out waiting for tab ${tabId} to complete loading`));
    }, timeoutMs);

    chrome.tabs.onUpdated.addListener(onUpdated);
    chrome.tabs.onRemoved.addListener(onRemoved);
  });
  return { promise, cancel: cleanup };
}

async function jobTabsOpen(payload) {
  const url = payload.url;
  if (!url || typeof url !== "string" || !url.trim()) {
    throw new Error("url is required");
  }
  const tabId = payload.tab_id ? Number(payload.tab_id) : 0;
  const background = !!payload.background;
  const openInWindow = !!payload.window;
  const focus = !!payload.focus;

  let targetTabId;

  if (tabId) {
    const existing = await chrome.tabs.get(tabId);
    if (isFeedTab(existing)) {
      throw new Error("cannot navigate feed tab (x.com/home)");
    }
    targetTabId = tabId;
    const waiter = waitForTabComplete(targetTabId);
    try {
      await chrome.tabs.update(targetTabId, { url: url });
      await waiter.promise;
    } catch (e) {
      waiter.cancel();
      throw e;
    }
  } else if (openInWindow) {
    const left = await getWindowLeft(900);
    const win = await chrome.windows.create({
      url: url,
      focused: false,
      type: "normal",
      width: 900,
      height: 1200,
      left: left,
      top: 0,
    });
    let newTabId;
    if (win.tabs && win.tabs.length > 0) {
      newTabId = win.tabs[0].id;
    } else {
      const tabs = await chrome.tabs.query({ windowId: win.id });
      newTabId = tabs[0] ? tabs[0].id : null;
    }
    if (!newTabId) {
      throw new Error("failed to get tab id for created window");
    }
    targetTabId = newTabId;
    const waiter = waitForTabComplete(targetTabId);
    try {
      await waiter.promise;
    } catch (e) {
      waiter.cancel();
      throw e;
    }
  } else {
    const createdTab = await chrome.tabs.create({
      url: url,
      active: !background,
    });
    targetTabId = createdTab.id;
    if (createdTab.status === "complete" && (createdTab.url === url || url === "about:blank")) {
      // Tab load was already complete synchronously.
    } else {
      const waiter = waitForTabComplete(targetTabId);
      try {
        await waiter.promise;
      } catch (e) {
        waiter.cancel();
        throw e;
      }
    }
  }

  const finalTab = await chrome.tabs.get(targetTabId);

  if (focus) {
    try {
      await chrome.windows.update(finalTab.windowId, { focused: true, drawAttention: false });
    } catch (_) {}
    try {
      await chrome.tabs.update(targetTabId, { active: true });
    } catch (_) {}
  }

  return {
    ok: true,
    value: {
      tab_id: finalTab.id,
      window_id: finalTab.windowId,
      url: finalTab.url || "",
      title: finalTab.title || "",
    },
  };
}

async function jobWindowFocus(payload) {
  const tabId = payload.tab_id ? Number(payload.tab_id) : 0;
  if (!tabId) {
    throw new Error("tab_id is required");
  }
  const tab = await chrome.tabs.get(tabId);
  await chrome.windows.update(tab.windowId, { focused: true, drawAttention: false });
  await chrome.tabs.update(tabId, { active: true });
  return {
    ok: true,
    value: {
      tab_id: tab.id,
      window_id: tab.windowId,
      focused: true,
    },
  };
}

async function jobWindowUnfocus(payload) {
  const tabId = payload.tab_id ? Number(payload.tab_id) : 0;
  if (!tabId) {
    throw new Error("tab_id is required");
  }
  const tab = await chrome.tabs.get(tabId);
  // On macOS, {focused: false} may be a no-op if no other window claims focus,
  // but it issues the platform unfocus call without minimizing.
  await chrome.windows.update(tab.windowId, { focused: false });
  return {
    ok: true,
    value: {
      tab_id: tab.id,
      window_id: tab.windowId,
      focused: false,
    },
  };
}

async function jobTabsClose(payload) {
  const tabId = payload.tab_id ? Number(payload.tab_id) : 0;
  if (!tabId) {
    throw new Error("tab_id is required");
  }
  const tab = await chrome.tabs.get(tabId);
  if (isFeedTab(tab)) {
    throw new Error("cannot close feed tab (x.com/home)");
  }
  await chrome.tabs.remove(tabId);
  return {
    ok: true,
    value: {
      tab_id: tabId,
      closed: true,
    },
  };
}

async function jobPageScroll(payload) {
  const tabSelector = payload.tab || (payload.tab_id ? { tab_id: payload.tab_id } : {});
  const tab = await resolveTab(tabSelector);
  const toBottom = !!payload.to_bottom;
  const by = typeof payload.by === "number" ? payload.by : 1200;

  const results = await chrome.scripting.executeScript({
    target: { tabId: tab.id },
    world: "MAIN",
    func: function (byPixels, scrollBottom) {
      if (scrollBottom) {
        window.scrollTo(0, document.body.scrollHeight);
      } else {
        window.scrollBy(0, byPixels);
      }
      return {
        scroll_y: Math.round(window.scrollY || window.pageYOffset || 0),
        scroll_height: Math.round(document.body.scrollHeight || document.documentElement.scrollHeight || 0),
      };
    },
    args: [by, toBottom],
  });

  const res = (results && results[0] && results[0].result) || {};
  return {
    ok: true,
    value: {
      tab_id: tab.id,
      scroll_y: typeof res.scroll_y === "number" ? res.scroll_y : 0,
      scroll_height: typeof res.scroll_height === "number" ? res.scroll_height : 0,
    },
  };
}

async function resolveTab(selector) {
  selector = selector || {};
  if (selector.tab_id) {
    return await chrome.tabs.get(selector.tab_id);
  }
  if (selector.url_pattern) {
    const matches = await chrome.tabs.query({ url: selector.url_pattern });
    if (!matches.length) throw new Error("no tab matches url_pattern: " + selector.url_pattern);
    return matches[0];
  }
  // Default: active tab in the focused window.
  const active = await chrome.tabs.query({ active: true, lastFocusedWindow: true });
  if (!active.length) {
    // Fall back to active in any window.
    const any = await chrome.tabs.query({ active: true });
    if (!any.length) throw new Error("no active tab found");
    return any[0];
  }
  return active[0];
}

async function jobPageDump(payload) {
  const tab = await resolveTab(payload.tab);
  const results = await chrome.scripting.executeScript({
    target: { tabId: tab.id },
    world: "MAIN",
    func: function () { return document.documentElement.outerHTML; },
  });
  const html = (results[0] && typeof results[0].result === "string") ? results[0].result : "";
  return {
    ok: true,
    value: {
      tab_id: tab.id,
      url: tab.url || "",
      title: tab.title || "",
      html: html,
    },
  };
}

async function jobPageExec(payload) {
  const tab = await resolveTab(payload.tab);
  const code = String(payload.code || "");
  if (!code) return { ok: false, error: "page.exec requires non-empty code" };
  // chrome.userScripts uses "USER_SCRIPT" rather than "ISOLATED" for its
  // non-MAIN realm; we translate so the CLI flag matches the rest of attend.
  const world = payload.world === "ISOLATED" ? "USER_SCRIPT" : "MAIN";

  if (!chrome.userScripts || !chrome.userScripts.execute) {
    return {
      ok: false,
      error: "chrome.userScripts.execute is unavailable. Requires Chrome 135+ " +
        "with Developer Mode AND 'Allow User Scripts' both enabled.",
    };
  }

  // Wrap the user's expression so it gets a return value back. Multi-
  // statement code should self-IIFE: '(() => { ...; return x })()'. We
  // ship the code as a userScript source string (not via eval inside a
  // shipped function), which is what lets it work on strict-CSP pages —
  // userScripts run with their own CSP, not the host page's.
  const wrapped = "(function(){return (" + code + ");})()";

  let results;
  try {
    results = await chrome.userScripts.execute({
      target: { tabId: tab.id },
      world: world,
      js: [{ code: wrapped }],
    });
  } catch (e) {
    return { ok: false, error: String(e && e.message || e) };
  }
  const first = results[0] || {};
  if (first.error) {
    return { ok: false, error: String(first.error.message || first.error) };
  }
  return {
    ok: true,
    value: {
      tab_id: tab.id,
      url: tab.url || "",
      value: first.result === undefined ? null : first.result,
    },
  };
}

async function jobPageCapture(payload) {
  const url = payload.url;
  if (!url || typeof url !== "string" || !url.trim()) {
    throw new Error("url is required");
  }
  const match = payload.match;
  if (!match || typeof match !== "string" || !match.trim()) {
    throw new Error("match is required");
  }
  let regex;
  try {
    regex = new RegExp(match);
  } catch (e) {
    throw new Error("invalid match regex: " + e.message);
  }

  const timeoutMs =
    typeof payload.timeout_ms === "number" && payload.timeout_ms > 0
      ? payload.timeout_ms
      : 25000;
  const keepTab = !!payload.keep_tab;
  const tabId = payload.tab_id ? Number(payload.tab_id) : 0;

  let targetTabId;
  const startTime = Date.now();

  if (tabId) {
    targetTabId = tabId;
    tabCaptures.delete(targetTabId);
    await chrome.tabs.update(targetTabId, { url: url });
  } else {
    let lastWin = null;
    try {
      lastWin = await chrome.windows.getLastFocused({ windowTypes: ["normal"] });
    } catch (_) {}
    const createProps = { url: url, active: false };
    if (lastWin && lastWin.id) {
      createProps.windowId = lastWin.id;
    }
    const createdTab = await chrome.tabs.create(createProps);
    targetTabId = createdTab.id;
  }

  if (!targetTabId) {
    throw new Error("failed to get target tab id");
  }

  let matchedCapture = null;
  let seenUrls = [];
  try {
    matchedCapture = await waitForCapture(targetTabId, regex, startTime, timeoutMs);
  } finally {
    seenUrls = (tabCaptures.get(targetTabId) || []).map((c) => c.url);
    if (!keepTab && targetTabId) {
      try {
        await chrome.tabs.remove(targetTabId);
      } catch (_) {}
    }
  }

  if (matchedCapture) {
    return {
      ok: true,
      tab_id: targetTabId,
      url: matchedCapture.url,
      status: matchedCapture.status,
      body: matchedCapture.body,
      value: {
        ok: true,
        tab_id: targetTabId,
        url: matchedCapture.url,
        status: matchedCapture.status,
        body: matchedCapture.body,
      },
    };
  } else {
    return {
      ok: false,
      error: "capture timeout",
      tab_id: targetTabId,
      captured: seenUrls,
      value: {
        ok: false,
        error: "capture timeout",
        tab_id: targetTabId,
        captured: seenUrls,
      },
    };
  }
}

function waitForCapture(tabId, regex, startTime, timeoutMs) {
  const deadline = Date.now() + timeoutMs;
  return new Promise((resolve) => {
    function checkExisting() {
      const buf = tabCaptures.get(tabId) || [];
      return buf.find((c) => c.ts >= startTime && regex.test(c.url));
    }

    const existing = checkExisting();
    if (existing) {
      resolve(existing);
      return;
    }

    let resolved = false;
    let intervalId = null;

    function onCapture(item) {
      if (resolved) return;
      if (item.ts >= startTime && regex.test(item.url)) {
        cleanup();
        resolved = true;
        resolve(item);
      }
    }

    function cleanup() {
      if (intervalId) clearInterval(intervalId);
      const list = captureWaiters.get(tabId);
      if (list) {
        const idx = list.indexOf(onCapture);
        if (idx !== -1) list.splice(idx, 1);
        if (list.length === 0) captureWaiters.delete(tabId);
      }
    }

    if (!captureWaiters.has(tabId)) {
      captureWaiters.set(tabId, []);
    }
    captureWaiters.get(tabId).push(onCapture);

    intervalId = setInterval(() => {
      if (resolved) return;
      const found = checkExisting();
      if (found) {
        cleanup();
        resolved = true;
        resolve(found);
        return;
      }
      if (Date.now() >= deadline) {
        cleanup();
        resolved = true;
        resolve(null);
      }
    }, 100);
  });
}

async function jobPageCaptures(payload) {
  const tabId = payload.tab_id ? Number(payload.tab_id) : 0;
  if (!tabId) {
    throw new Error("tab_id is required");
  }
  const buf = tabCaptures.get(tabId) || [];
  let list = buf;
  if (payload.match) {
    let regex;
    try {
      regex = new RegExp(payload.match);
    } catch (e) {
      throw new Error("invalid match regex: " + e.message);
    }
    list = list.filter((c) => regex.test(c.url));
  }
  const out = list.map((c) => ({
    url: c.url,
    status: c.status,
    ts: c.ts,
  }));
  return {
    ok: true,
    value: out,
  };
}

// Wake the job loop on every plausible service-worker resurrection.
chrome.runtime.onInstalled.addListener(ensurePageJobLoop);
chrome.runtime.onStartup.addListener(ensurePageJobLoop);
chrome.alarms.onAlarm.addListener((alarm) => {
  if (alarm.name === "attend-poll") ensurePageJobLoop();
});
// And once on script load — the import is itself a wake.
ensurePageJobLoop();

// --- intent check -------------------------------------------------------------
//
// The friction overlay asks attendd whether a typed reason is coherent
// (TypeSafe Jev, run daemon-side so the API key never reaches the browser).
// Any failure resolves as unavailable, which the overlay treats as a pass.
async function checkIntent(target, reason) {
  try {
    const resp = await fetch(`${DAEMON_URL}/v1/intent/check`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ target, reason }),
      signal: AbortSignal.timeout(8000),
    });
    if (!resp.ok) return { available: false, unavailable_reason: `daemon HTTP ${resp.status}` };
    return await resp.json();
  } catch (err) {
    return { available: false, unavailable_reason: String(err) };
  }
}
