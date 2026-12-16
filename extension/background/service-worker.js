const CONFIG_KEY = "rbxWtConfig";
const LOGS_KEY = "rbxWtLogs";
const MAX_LOGS = 40;
const RULESET_ID = "csp_relax";

const DEFAULT_CONFIG = {
  enabled: true,
  promptOnLoad: true,
  showOverlay: true,
  relayUrl: "",
  authToken: "",
  transportMode: "auto", // "auto" | "ws" | "http"
  interceptMode: "roblox", // "roblox" | "all"
  debugLogs: false
};

async function getConfig() {
  const stored = await chrome.storage.local.get(CONFIG_KEY);
  return { ...DEFAULT_CONFIG, ...(stored[CONFIG_KEY] || {}) };
}

async function setConfig(partial) {
  const current = await getConfig();
  const next = { ...current, ...partial };
  await chrome.storage.local.set({ [CONFIG_KEY]: next });
  await syncBrowserState(next);
  return next;
}

async function syncBrowserState(cfg) {
  try {
    if (cfg.enabled) {
      await chrome.declarativeNetRequest.updateEnabledRulesets({
        enableRulesetIds: [RULESET_ID]
      });
      await chrome.action.setBadgeText({ text: cfg.relayUrl ? "ON" : "SET" });
      await chrome.action.setBadgeBackgroundColor({
        color: cfg.relayUrl ? "#10b981" : "#3b82f6"
      });
    } else {
      await chrome.declarativeNetRequest.updateEnabledRulesets({
        disableRulesetIds: [RULESET_ID]
      });
      await chrome.action.setBadgeText({ text: "OFF" });
      await chrome.action.setBadgeBackgroundColor({ color: "#64748b" });
    }
  } catch (err) {
    console.warn("[RbxWTFixer SW] syncBrowserState error:", err);
  }
}

async function appendLog(entry) {
  try {
    const res = await chrome.storage.session.get(LOGS_KEY);
    const logs = Array.isArray(res[LOGS_KEY]) ? res[LOGS_KEY] : [];
    logs.push({
      ts: new Date().toISOString(),
      ...entry
    });
    if (logs.length > MAX_LOGS) {
      logs.splice(0, logs.length - MAX_LOGS);
    }
    await chrome.storage.session.set({ [LOGS_KEY]: logs });
  } catch (err) {
    console.warn("[RbxWTFixer SW] appendLog error:", err);
  }
}

async function testRelayHealth(relayUrl, authToken) {
  if (!relayUrl) {
    return { ok: false, error: "Relay URL is empty." };
  }
  let cleanBase;
  try {
    const u = new URL(relayUrl);
    cleanBase = u.origin;
  } catch {
    return { ok: false, error: "Invalid Relay URL." };
  }

  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), 8000);
  const t0 = Date.now();
  try {
    const healthUrl = authToken
      ? `${cleanBase}/health?token=${encodeURIComponent(authToken)}`
      : `${cleanBase}/health`;
    const resp = await fetch(healthUrl, {
      method: "GET",
      mode: "cors",
      credentials: "omit",
      cache: "no-store",
      signal: controller.signal
    });
    const rttMs = Date.now() - t0;
    const text = await resp.text();
    let data = null;
    try {
      data = JSON.parse(text);
    } catch {
      // ignore non-JSON (e.g. Codespaces interstitial HTML if port is private)
    }
    if (!resp.ok || !data || data.ok !== true) {
      return {
        ok: false,
        status: resp.status,
        rttMs,
        error:
          resp.status === 200 && !data
            ? "Received HTML instead of JSON. Open the relay link in a tab first or set Codespace port 8080 visibility to Public."
            : `HTTP ${resp.status} from ${cleanBase}/health`
      };
    }
    return { ok: true, status: resp.status, rttMs, data };
  } catch (err) {
    return {
      ok: false,
      error: err && err.name === "AbortError" ? "Health check timed out (8s)" : String(err)
    };
  } finally {
    clearTimeout(timer);
  }
}

chrome.runtime.onInstalled.addListener(async () => {
  const existing = await chrome.storage.local.get(CONFIG_KEY);
  const cfg = existing[CONFIG_KEY]
    ? { ...DEFAULT_CONFIG, ...existing[CONFIG_KEY] }
    : { ...DEFAULT_CONFIG };
  await chrome.storage.local.set({ [CONFIG_KEY]: cfg });
  await syncBrowserState(cfg);
});

chrome.runtime.onStartup.addListener(async () => {
  const cfg = await getConfig();
  await syncBrowserState(cfg);
});

chrome.runtime.onMessage.addListener((message, _sender, sendResponse) => {
  (async () => {
    try {
      switch (message && message.type) {
        case "GET_STATE": {
          const cfg = await getConfig();
          const sess = await chrome.storage.session.get(LOGS_KEY);
          sendResponse({
            ok: true,
            config: cfg,
            logs: Array.isArray(sess[LOGS_KEY]) ? sess[LOGS_KEY] : []
          });
          return;
        }
        case "SAVE_CONFIG": {
          const next = await setConfig(message.config || {});
          sendResponse({ ok: true, config: next });
          return;
        }
        case "SAVE_FROM_PROMPT": {
          const next = await setConfig({
            relayUrl: message.relayUrl || "",
            authToken: message.authToken || ""
          });
          await appendLog({
            level: "info",
            event: "prompt_saved",
            detail: `Saved relay URL from page prompt: ${next.relayUrl || "(cleared)"}`
          });
          sendResponse({ ok: true, config: next });
          return;
        }
        case "TEST_RELAY": {
          const result = await testRelayHealth(message.relayUrl, message.authToken);
          sendResponse(result);
          return;
        }
        case "TELEMETRY_EVENT": {
          if (message.entry) {
            await appendLog(message.entry);
          }
          sendResponse({ ok: true });
          return;
        }
        case "CLEAR_LOGS": {
          await chrome.storage.session.set({ [LOGS_KEY]: [] });
          sendResponse({ ok: true });
          return;
        }
        default:
          sendResponse({ ok: false, error: "Unknown message type" });
      }
    } catch (err) {
      sendResponse({ ok: false, error: String(err) });
    }
  })();
  return true;
});
