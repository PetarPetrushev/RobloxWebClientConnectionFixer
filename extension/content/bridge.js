(() => {
  const CONFIG_KEY = "rbxWtConfig";
  const LOCAL_STORAGE_KEY = "__rbx_wt_fixer_cfg";

  function writeLocalMirror(cfg) {
    try {
      localStorage.setItem(LOCAL_STORAGE_KEY, JSON.stringify(cfg));
    } catch {
      // ignore if sandboxed
    }
  }

  function pushConfigToMainWorld(cfg) {
    writeLocalMirror(cfg);
    window.dispatchEvent(
      new CustomEvent("__rbxWtFixerConfigFromExt", {
        detail: JSON.stringify(cfg)
      })
    );
  }

  async function consumePendingPromptSave() {
    try {
      const root = document.documentElement;
      if (!root) return false;
      const raw = root.getAttribute("data-rbx-wt-prompt-save");
      if (!raw) return false;
      root.removeAttribute("data-rbx-wt-prompt-save");
      const parsed = JSON.parse(raw);
      if (parsed && typeof parsed.relayUrl === "string") {
        const resp = await chrome.runtime.sendMessage({
          type: "SAVE_FROM_PROMPT",
          relayUrl: parsed.relayUrl,
          authToken: parsed.authToken || ""
        });
        if (resp && resp.config) {
          writeLocalMirror(resp.config);
        }
        return true;
      }
    } catch {
      // ignore malformed payload
    }
    return false;
  }

  window.addEventListener("__rbxWtFixerSaveFromPrompt", async (ev) => {
    try {
      const detail = typeof ev.detail === "string" ? JSON.parse(ev.detail) : ev.detail;
      if (!detail) return;
      document.documentElement?.removeAttribute("data-rbx-wt-prompt-save");
      const resp = await chrome.runtime.sendMessage({
        type: "SAVE_FROM_PROMPT",
        relayUrl: detail.relayUrl || "",
        authToken: detail.authToken || ""
      });
      if (resp && resp.config) {
        writeLocalMirror(resp.config);
      }
    } catch {
      // ignore
    }
  });

  window.addEventListener("__rbxWtFixerTelemetry", async (ev) => {
    try {
      const entry = typeof ev.detail === "string" ? JSON.parse(ev.detail) : ev.detail;
      if (!entry) return;
      await chrome.runtime.sendMessage({ type: "TELEMETRY_EVENT", entry });
    } catch {
      // ignore
    }
  });

  chrome.storage.onChanged.addListener((changes, areaName) => {
    if (areaName !== "local" || !changes[CONFIG_KEY]) return;
    const next = changes[CONFIG_KEY].newValue;
    if (next) {
      pushConfigToMainWorld(next);
    }
  });

  (async () => {
    const savedPrompt = await consumePendingPromptSave();
    const stored = await chrome.storage.local.get(CONFIG_KEY);
    if (stored && stored[CONFIG_KEY]) {
      const cfg = stored[CONFIG_KEY];
      writeLocalMirror(cfg);
      if (!savedPrompt) {
        pushConfigToMainWorld(cfg);
      }
    }
  })();
})();
