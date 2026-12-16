const els = {
  enabled: document.getElementById("enabled"),
  promptOnLoad: document.getElementById("promptOnLoad"),
  showOverlay: document.getElementById("showOverlay"),
  relayUrl: document.getElementById("relayUrl"),
  authToken: document.getElementById("authToken"),
  transportMode: document.getElementById("transportMode"),
  interceptMode: document.getElementById("interceptMode"),
  debugLogs: document.getElementById("debugLogs"),
  saveBtn: document.getElementById("saveBtn"),
  testBtn: document.getElementById("testBtn"),
  clearLogsBtn: document.getElementById("clearLogsBtn"),
  statusPill: document.getElementById("status-pill"),
  feedback: document.getElementById("feedback"),
  logsList: document.getElementById("logsList")
};

function parseRelayInput(raw) {
  const trimmed = String(raw || "").trim();
  if (!trimmed) return { relayUrl: "", authToken: "" };
  let normalized = trimmed;
  if (!/^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//.test(normalized)) {
    const isLocal = /^(localhost|127\.0\.0\.1|\[::1\])(:|\/|$)/i.test(normalized);
    normalized = (isLocal ? "http://" : "https://") + normalized;
  }
  normalized = normalized.replace(/^wss:\/\//i, "https://").replace(/^ws:\/\//i, "http://");
  const u = new URL(normalized);
  const token = u.searchParams.get("token") || u.searchParams.get("auth") || "";
  return { relayUrl: u.origin, authToken: token };
}

function showFeedback(text, isError = false) {
  els.feedback.textContent = text;
  els.feedback.className = `feedback ${isError ? "feedback-err" : "feedback-ok"}`;
  els.feedback.hidden = false;
}

function updatePill(enabled) {
  els.statusPill.textContent = enabled ? "Active" : "Disabled";
  els.statusPill.className = `pill ${enabled ? "pill-on" : "pill-off"}`;
}

function renderLogs(logs) {
  els.logsList.replaceChildren();
  if (!Array.isArray(logs) || logs.length === 0) {
    const empty = document.createElement("div");
    empty.className = "log-empty";
    empty.textContent = "No events captured yet. Open play.roblox.com to start.";
    els.logsList.appendChild(empty);
    return;
  }

  for (const item of [...logs].reverse()) {
    const div = document.createElement("div");
    let cls = "log-item";
    if (item.level === "warn") cls += " log-item-warn";
    else if (item.level === "error") cls += " log-item-error";
    div.className = cls;

    const time = item.ts ? new Date(item.ts).toLocaleTimeString() : "";
    div.textContent = `[${time}] ${item.detail || item.event || ""}`;
    els.logsList.appendChild(div);
  }
}

function readFormConfig() {
  let relayUrl = els.relayUrl.value.trim();
  let authToken = els.authToken.value.trim();
  if (relayUrl) {
    const parsed = parseRelayInput(relayUrl);
    relayUrl = parsed.relayUrl;
    if (parsed.authToken) {
      authToken = parsed.authToken;
      els.authToken.value = authToken;
    }
    els.relayUrl.value = relayUrl;
  }
  return {
    enabled: els.enabled.checked,
    promptOnLoad: els.promptOnLoad.checked,
    showOverlay: els.showOverlay.checked,
    relayUrl,
    authToken,
    transportMode: els.transportMode.value,
    interceptMode: els.interceptMode.value,
    debugLogs: els.debugLogs.checked
  };
}

function applyConfigToForm(cfg) {
  els.enabled.checked = Boolean(cfg.enabled);
  els.promptOnLoad.checked = Boolean(cfg.promptOnLoad);
  els.showOverlay.checked = cfg.showOverlay !== false;
  els.relayUrl.value = cfg.relayUrl || "";
  els.authToken.value = cfg.authToken || "";
  els.transportMode.value = cfg.transportMode || "auto";
  els.interceptMode.value = cfg.interceptMode || "roblox";
  els.debugLogs.checked = Boolean(cfg.debugLogs);
  updatePill(Boolean(cfg.enabled));
}

async function loadState() {
  const resp = await chrome.runtime.sendMessage({ type: "GET_STATE" });
  if (resp && resp.ok) {
    applyConfigToForm(resp.config);
    renderLogs(resp.logs);
  }
}

async function saveConfig() {
  try {
    const cfg = readFormConfig();
    const resp = await chrome.runtime.sendMessage({ type: "SAVE_CONFIG", config: cfg });
    if (resp && resp.ok) {
      updatePill(cfg.enabled);
      showFeedback("Settings saved.");
    } else {
      showFeedback(resp?.error || "Failed to save settings.", true);
    }
  } catch (err) {
    showFeedback(err.message || "Invalid Relay URL.", true);
  }
}

els.enabled.addEventListener("change", saveConfig);
els.promptOnLoad.addEventListener("change", saveConfig);
els.showOverlay.addEventListener("change", saveConfig);
els.saveBtn.addEventListener("click", saveConfig);

els.testBtn.addEventListener("click", async () => {
  let cfg;
  try {
    cfg = readFormConfig();
  } catch (err) {
    showFeedback(err.message || "Invalid Relay URL.", true);
    return;
  }
  if (!cfg.relayUrl) {
    showFeedback("Enter a Relay Server Link first.", true);
    return;
  }
  showFeedback("Testing relay /health endpoint...");
  const resp = await chrome.runtime.sendMessage({
    type: "TEST_RELAY",
    relayUrl: cfg.relayUrl,
    authToken: cfg.authToken
  });
  if (resp && resp.ok) {
    const sessions = resp.data?.activeSessions ?? 0;
    showFeedback(`Connected! (${resp.rttMs} ms, active sessions: ${sessions})`);
  } else {
    showFeedback(resp?.error || "Relay health check failed.", true);
  }
});

els.clearLogsBtn.addEventListener("click", async () => {
  await chrome.runtime.sendMessage({ type: "CLEAR_LOGS" });
  renderLogs([]);
});

(async () => {
  try {
    await loadState();
  } catch (err) {
    showFeedback(String(err), true);
  }
})();
