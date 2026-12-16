(() => {
  const LOCAL_STORAGE_KEY = "__rbx_wt_fixer_cfg";

  let cfg = {
    enabled: true,
    promptOnLoad: true,
    showOverlay: true,
    relayUrl: "",
    authToken: "",
    transportMode: "auto",
    interceptMode: "roblox",
    debugLogs: false,
    sessionBypass: false
  };

  try {
    const raw = localStorage.getItem(LOCAL_STORAGE_KEY);
    if (raw) {
      cfg = { ...cfg, ...JSON.parse(raw) };
    }
  } catch {
    // ignore storage errors
  }

  const tabId = "tab_" + Date.now().toString(36) + "_" + Math.random().toString(36).slice(2, 10);
  const parseRelay = globalThis.__rbxWtParseRelayInput;
  const installShim = globalThis.__rbxWtInstallShim;

  if (window === window.top && cfg.enabled && cfg.promptOnLoad) {
    const prefill = cfg.relayUrl
      ? cfg.authToken
        ? `${cfg.relayUrl}/?token=${encodeURIComponent(cfg.authToken)}`
        : cfg.relayUrl
      : "";

    const answer = window.prompt(
      "Roblox Connection Fixer — Paste your Relay Server Link (leave blank or Cancel for direct connection):",
      prefill
    );

    if (answer !== null && answer.trim() !== "") {
      try {
        const parsed = parseRelay ? parseRelay(answer) : { relayUrl: answer.trim(), authToken: "" };
        if (parsed.relayUrl) {
          cfg.relayUrl = parsed.relayUrl;
          cfg.authToken = parsed.authToken || "";
          cfg.sessionBypass = false;

          const toPersist = { ...cfg };
          delete toPersist.sessionBypass;
          try {
            localStorage.setItem(LOCAL_STORAGE_KEY, JSON.stringify(toPersist));
          } catch {
            // ignore
          }
          const savePayload = JSON.stringify({
            relayUrl: cfg.relayUrl,
            authToken: cfg.authToken,
            ts: Date.now()
          });
          document.documentElement?.setAttribute("data-rbx-wt-prompt-save", savePayload);
          window.dispatchEvent(new CustomEvent("__rbxWtFixerSaveFromPrompt", { detail: savePayload }));
        }
      } catch (err) {
        console.warn("[RbxWTFixer] Invalid relay URL entered in prompt:", err);
      }
    } else {
      cfg.sessionBypass = true;
    }
  }

  const finalCfg = {
    ...cfg,
    __baseHref: window.location.href,
    __tabId: tabId
  };

  if (window === window.top) {
    window.__rbxWtOverlayInit = {
      config: finalCfg,
      tabId
    };
  }

  if (typeof installShim === "function") {
    installShim(window, finalCfg);
  }
})();
