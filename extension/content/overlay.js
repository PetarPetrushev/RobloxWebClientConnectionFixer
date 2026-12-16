(() => {
  if (typeof window === "undefined" || typeof document === "undefined" || window !== window.top) {
    return;
  }
  if (window.__rbxWtOverlayInstalled) {
    return;
  }
  window.__rbxWtOverlayInstalled = true;

  const STATS_CHANNEL_NAME = "__rbx_wt_fixer_stats";
  const LOCAL_STORAGE_KEY = "__rbx_wt_fixer_cfg";
  const UI_STORAGE_KEY = "__rbx_wt_fixer_hud_ui";
  const HOST_ID = "__rbx-wt-fixer-hud-host";
  const POLL_MS = 500;

  function formatBytes(bytes) {
    const b = Math.max(0, Number(bytes) || 0);
    if (b < 1024) return `${Math.round(b)} B`;
    if (b < 1024 * 1024) return `${(b / 1024).toFixed(b < 10240 ? 1 : 0)} KB`;
    if (b < 1024 * 1024 * 1024) return `${(b / (1024 * 1024)).toFixed(2)} MB`;
    return `${(b / (1024 * 1024 * 1024)).toFixed(2)} GB`;
  }

  function formatRate(bytesPerSec) {
    return `${formatBytes(bytesPerSec)}/s`;
  }

  function formatCount(n) {
    const v = Math.max(0, Math.round(Number(n) || 0));
    if (v < 1000) return String(v);
    if (v < 100000) return `${(v / 1000).toFixed(1)}k`;
    if (v < 1000000) return `${Math.round(v / 1000)}k`;
    return `${(v / 1000000).toFixed(2)}M`;
  }

  function extractHost(url) {
    if (!url) return "";
    try {
      return new URL(url).host;
    } catch {
      return String(url).replace(/^https?:\/\//i, "").split("/")[0];
    }
  }

  function readInitialState() {
    const init = window.__rbxWtOverlayInit;
    let cfg = {
      enabled: true,
      showOverlay: true,
      relayUrl: "",
      transportMode: "auto",
      sessionBypass: false
    };
    let tabId = "";
    if (init && init.config) {
      cfg = { ...cfg, ...init.config };
      tabId = init.tabId || init.config.__tabId || "";
    } else {
      try {
        const raw = window.localStorage?.getItem(LOCAL_STORAGE_KEY);
        if (raw) {
          cfg = { ...cfg, ...JSON.parse(raw) };
        }
      } catch {
        // ignore storage errors
      }
    }
    return { cfg, tabId };
  }

  function readUiPrefs() {
    const out = { x: null, y: null, collapsed: false };
    try {
      const raw = window.localStorage?.getItem(UI_STORAGE_KEY);
      if (raw) {
        const parsed = JSON.parse(raw);
        if (typeof parsed.x === "number" && Number.isFinite(parsed.x)) out.x = parsed.x;
        if (typeof parsed.y === "number" && Number.isFinite(parsed.y)) out.y = parsed.y;
        if (typeof parsed.collapsed === "boolean") out.collapsed = parsed.collapsed;
      }
    } catch {
      // ignore storage errors
    }
    return out;
  }

  function saveUiPrefs(prefs) {
    try {
      window.localStorage?.setItem(UI_STORAGE_KEY, JSON.stringify(prefs));
    } catch {
      // ignore storage errors
    }
  }

  const STYLES = `
    :host {
      all: initial;
    }
    *, *::before, *::after {
      box-sizing: border-box;
    }
    .sr-only {
      position: absolute;
      width: 1px;
      height: 1px;
      padding: 0;
      margin: -1px;
      overflow: hidden;
      clip: rect(0, 0, 0, 0);
      white-space: nowrap;
      border: 0;
    }
    .hud {
      position: fixed;
      inset: auto;
      top: 16px;
      right: 16px;
      margin: 0;
      padding: 0;
      width: 244px;
      max-width: calc(100vw - 16px);
      z-index: 2147483647;
      font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
      font-size: 12px;
      line-height: 1.3;
      color: #e6edf7;
      background: rgba(11, 15, 23, 0.88);
      backdrop-filter: blur(10px);
      -webkit-backdrop-filter: blur(10px);
      border: 1px solid rgba(52, 72, 102, 0.7);
      border-radius: 12px;
      box-shadow: 0 10px 28px rgba(0, 0, 0, 0.45);
      user-select: none;
      overflow: hidden;
    }
    .hud[hidden] {
      display: none !important;
    }
    .hud.pointer-locked {
      pointer-events: none;
      opacity: 0.78;
    }
    .header {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 6px;
      padding: 8px 10px;
      background: rgba(19, 26, 38, 0.92);
      border-bottom: 1px solid rgba(36, 48, 69, 0.85);
      cursor: grab;
      touch-action: none;
    }
    .header.dragging {
      cursor: grabbing;
    }
    .hud.collapsed .header {
      border-bottom: none;
      padding: 6px 10px;
    }
    .status-group {
      display: flex;
      align-items: center;
      gap: 6px;
      min-width: 0;
      flex: 1 1 auto;
    }
    .dot {
      width: 8px;
      height: 8px;
      border-radius: 50%;
      flex: 0 0 auto;
      background: #64748b;
    }
    .hud[data-state="active"] .dot {
      background: #10b981;
      box-shadow: 0 0 0 0 rgba(16, 185, 129, 0.55);
      animation: rbx-wt-pulse 2s infinite;
    }
    .hud[data-state="ready"] .dot {
      background: #3b82f6;
    }
    .hud[data-state="connecting"] .dot {
      background: #f59e0b;
    }
    .hud[data-state="error"] .dot {
      background: #ef4444;
    }
    @keyframes rbx-wt-pulse {
      0% { box-shadow: 0 0 0 0 rgba(16, 185, 129, 0.55); }
      70% { box-shadow: 0 0 0 6px rgba(16, 185, 129, 0); }
      100% { box-shadow: 0 0 0 0 rgba(16, 185, 129, 0); }
    }
    .status-label {
      font-size: 11px;
      font-weight: 700;
      letter-spacing: 0.04em;
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
    }
    .badge {
      padding: 1px 6px;
      border-radius: 999px;
      font-size: 10px;
      font-weight: 700;
      font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
      flex: 0 0 auto;
      background: rgba(100, 116, 139, 0.22);
      color: #94a3b8;
      border: 1px solid rgba(100, 116, 139, 0.4);
    }
    .hud[data-state="active"] .badge {
      background: rgba(16, 185, 129, 0.16);
      color: #34d399;
      border-color: rgba(16, 185, 129, 0.4);
    }
    .hud[data-state="ready"] .badge {
      background: rgba(59, 130, 246, 0.16);
      color: #60a5fa;
      border-color: rgba(59, 130, 246, 0.4);
    }
    .hud[data-state="connecting"] .badge {
      background: rgba(245, 158, 11, 0.16);
      color: #fbbf24;
      border-color: rgba(245, 158, 11, 0.4);
    }
    .hud[data-state="error"] .badge {
      background: rgba(239, 68, 68, 0.16);
      color: #f87171;
      border-color: rgba(239, 68, 68, 0.4);
    }
    .controls {
      display: flex;
      align-items: center;
      gap: 4px;
      flex: 0 0 auto;
    }
    .icon-btn {
      width: 20px;
      height: 20px;
      padding: 0;
      border: 1px solid rgba(52, 72, 102, 0.6);
      border-radius: 6px;
      background: rgba(9, 13, 20, 0.7);
      color: #9fb0c9;
      font-size: 13px;
      line-height: 1;
      display: inline-flex;
      align-items: center;
      justify-content: center;
      cursor: pointer;
    }
    .icon-btn:hover {
      background: rgba(39, 53, 73, 0.9);
      color: #ffffff;
    }
    .icon-btn:focus-visible {
      outline: 2px solid #3b82f6;
      outline-offset: 1px;
    }
    .mini-summary {
      display: none;
      padding: 0 10px 7px;
      font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
      font-variant-numeric: tabular-nums;
      font-size: 11px;
      color: #cbd5e1;
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
    }
    .hud.collapsed .mini-summary {
      display: block;
    }
    .hud.collapsed .body {
      display: none;
    }
    .body {
      padding: 9px 10px 8px;
      display: flex;
      flex-direction: column;
      gap: 7px;
    }
    .grid {
      display: grid;
      grid-template-columns: 1fr 1fr;
      gap: 7px;
    }
    .tile {
      background: rgba(9, 13, 20, 0.75);
      border: 1px solid rgba(36, 48, 69, 0.85);
      border-radius: 8px;
      padding: 6px 8px;
      min-width: 0;
    }
    .tile-label {
      font-size: 10px;
      font-weight: 600;
      letter-spacing: 0.03em;
      text-transform: uppercase;
      color: #8fa1bb;
      margin-bottom: 2px;
    }
    .tile-val {
      font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
      font-variant-numeric: tabular-nums;
      font-size: 13px;
      font-weight: 700;
      color: #f1f5f9;
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
    }
    .tile-val.ping-good {
      color: #34d399;
    }
    .tile-val.ping-warn {
      color: #fbbf24;
    }
    .tile-val.ping-bad {
      color: #f87171;
    }
    .tile-sub {
      margin-top: 1px;
      font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
      font-variant-numeric: tabular-nums;
      font-size: 10px;
      color: #8fa1bb;
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
    }
    .footer {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
      font-size: 10px;
      color: #8fa1bb;
      padding-top: 2px;
    }
    .relay-host {
      font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
      min-width: 0;
    }
    .drop-note {
      font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
      font-variant-numeric: tabular-nums;
      flex: 0 0 auto;
    }
    .drop-note.has-drops {
      color: #fbbf24;
    }
    @media (prefers-reduced-motion: reduce) {
      .hud[data-state="active"] .dot {
        animation: none;
      }
    }
  `;

  const TEMPLATE_HTML = `
    <aside class="hud" role="region" aria-label="Roblox Proxy Status" data-state="ready">
      <div class="sr-only" aria-live="polite" data-role="srStatus"></div>
      <div class="header" data-role="dragHandle">
        <div class="status-group">
          <span class="dot" aria-hidden="true"></span>
          <span class="status-label" data-role="statusLabel">PROXY READY</span>
          <span class="badge" data-role="transportBadge">AUTO</span>
        </div>
        <div class="controls">
          <button type="button" class="icon-btn" data-role="collapseBtn" aria-label="Collapse overlay" aria-expanded="true" title="Collapse/Expand">−</button>
          <button type="button" class="icon-btn" data-role="hideBtn" aria-label="Hide overlay" title="Hide overlay">×</button>
        </div>
      </div>
      <div class="mini-summary" data-role="miniSummary">-- ms · 0 B · 0 req</div>
      <div class="body">
        <div class="grid">
          <div class="tile">
            <div class="tile-label">Ping</div>
            <div class="tile-val" data-role="pingVal">-- ms</div>
            <div class="tile-sub" data-role="pingSub">Waiting for RTT</div>
          </div>
          <div class="tile">
            <div class="tile-label">Requests</div>
            <div class="tile-val" data-role="reqVal">0</div>
            <div class="tile-sub" data-role="reqSub">0/s</div>
          </div>
          <div class="tile">
            <div class="tile-label">Traffic</div>
            <div class="tile-val" data-role="trafficVal">0 B</div>
            <div class="tile-sub" data-role="trafficSub">↑ 0 B  ↓ 0 B</div>
          </div>
          <div class="tile">
            <div class="tile-label">Speed</div>
            <div class="tile-val" data-role="rateVal">0 B/s</div>
            <div class="tile-sub" data-role="rateSub">↑ 0 B/s  ↓ 0 B/s</div>
          </div>
        </div>
        <div class="footer">
          <span class="relay-host" data-role="relayHost">Direct connection</span>
          <span class="drop-note" data-role="dropNote">0 sess</span>
        </div>
      </div>
    </aside>
  `;

  const { cfg: initialCfg, tabId } = readInitialState();
  let cfg = initialCfg;
  let lastPopupShowOverlay = cfg.showOverlay !== false;
  let hiddenByUser = false;
  const uiPrefs = readUiPrefs();
  const sessions = new Map();

  let host = null;
  let hud = null;
  let els = null;
  let renderTimer = null;
  let lastAnnouncedState = "";

  let prevSampleTs = Date.now();
  let prevTotalBytes = 0;
  let prevSentBytes = 0;
  let prevRecvBytes = 0;
  let prevTotalFrames = 0;
  let smoothUpRate = 0;
  let smoothDnRate = 0;
  let smoothReqRate = 0;

  const textCache = Object.create(null);
  function setText(key, el, text) {
    if (!el || textCache[key] === text) return;
    textCache[key] = text;
    el.textContent = text;
  }

  function setClass(el, className) {
    if (!el || el.className === className) return;
    el.className = className;
  }

  function supportsPopover(el) {
    return Boolean(el && typeof el.showPopover === "function" && typeof el.hidePopover === "function");
  }

  function showTopLayer(el) {
    if (!supportsPopover(el)) return;
    try {
      const open = typeof el.matches === "function" && el.matches(":popover-open");
      if (!open) {
        el.showPopover();
      }
    } catch {
      try {
        el.showPopover();
      } catch {
        // ignore if detached
      }
    }
  }

  function hideTopLayer(el) {
    if (!supportsPopover(el)) return;
    try {
      el.hidePopover();
    } catch {
      // ignore
    }
  }

  function clampPosition(x, y) {
    if (x === null || y === null || !hud) return;
    const vw = window.innerWidth || 1024;
    const vh = window.innerHeight || 768;
    const w = hud.offsetWidth || 244;
    const h = hud.offsetHeight || 160;
    const cx = Math.max(8, Math.min(vw - w - 8, x));
    const cy = Math.max(8, Math.min(vh - h - 8, y));
    uiPrefs.x = Math.round(cx);
    uiPrefs.y = Math.round(cy);
    hud.style.left = `${uiPrefs.x}px`;
    hud.style.top = `${uiPrefs.y}px`;
    hud.style.right = "auto";
  }

  function applyVisibility() {
    if (!hud) return;
    const shouldShow = cfg.showOverlay !== false && !hiddenByUser;
    if (shouldShow) {
      hud.hidden = false;
      showTopLayer(hud);
      if (uiPrefs.x !== null && uiPrefs.y !== null) {
        clampPosition(uiPrefs.x, uiPrefs.y);
      }
    } else {
      hideTopLayer(hud);
      hud.hidden = true;
    }
  }

  function applyCollapsed() {
    if (!hud || !els) return;
    const collapsed = Boolean(uiPrefs.collapsed);
    hud.classList.toggle("collapsed", collapsed);
    els.collapseBtn.textContent = collapsed ? "+" : "−";
    els.collapseBtn.setAttribute("aria-expanded", collapsed ? "false" : "true");
    els.collapseBtn.setAttribute("aria-label", collapsed ? "Expand overlay" : "Collapse overlay");
  }

  function applyPointerLock() {
    if (!hud) return;
    const locked = Boolean(document.pointerLockElement);
    hud.classList.toggle("pointer-locked", locked);
  }

  function announceState(stateKey, text) {
    if (stateKey === lastAnnouncedState) return;
    lastAnnouncedState = stateKey;
    if (typeof document.ariaNotify === "function") {
      try {
        document.ariaNotify(text);
        return;
      } catch {
        // fallback to live region
      }
    }
    if (els && els.srStatus) {
      els.srStatus.textContent = text;
    }
  }

  function computeSnapshot() {
    const relayConfigured = Boolean(cfg.enabled && !cfg.sessionBypass && cfg.relayUrl);
    const list = [...sessions.values()];
    const active = list.filter((s) => s.status === "active");
    const connecting = list.filter((s) => s.status === "connecting");
    const errored = list.filter((s) => s.status === "error");

    let stateKey = "ready";
    let statusLabel = "PROXY READY";
    let badge = cfg.transportMode === "http" ? "HTTPS" : cfg.transportMode === "ws" ? "WSS" : "AUTO";

    if (!relayConfigured) {
      stateKey = "off";
      statusLabel = "DIRECT (OFF)";
      badge = "OFF";
    } else if (active.length > 0) {
      stateKey = "active";
      statusLabel = "PROXY ACTIVE";
      const hasWs = active.some((s) => s.transport === "ws");
      const hasHttp = active.some((s) => s.transport === "http");
      if (hasWs && hasHttp) badge = "WSS+HTTPS";
      else if (hasHttp) badge = "HTTPS";
      else badge = "WSS";
    } else if (connecting.length > 0) {
      stateKey = "connecting";
      statusLabel = "CONNECTING";
      badge = "...";
    } else if (errored.length > 0) {
      stateKey = "error";
      statusLabel = "PROXY ERROR";
      badge = "ERR";
    }

    let sentBytes = 0;
    let recvBytes = 0;
    let framesSent = 0;
    let framesReceived = 0;
    let httpRequests = 0;
    let streamsOpened = 0;
    let dropped = 0;

    for (const s of list) {
      sentBytes += Number(s.bytesSent) || 0;
      recvBytes += Number(s.bytesReceived) || 0;
      framesSent += Number(s.framesSent) || 0;
      framesReceived += Number(s.framesReceived) || 0;
      httpRequests += Number(s.httpRequests) || 0;
      streamsOpened += Number(s.streamsOpened) || 0;
      dropped += (Number(s.droppedOutgoing) || 0) + (Number(s.droppedIncoming) || 0);
    }

    const rttSource =
      active.find((s) => (s.smoothedRtt || s.lastRtt) > 0) ||
      [...list].reverse().find((s) => (s.smoothedRtt || s.lastRtt) > 0) ||
      null;

    const rttMs = rttSource ? (rttSource.smoothedRtt || rttSource.lastRtt || 0) : 0;
    const minRttMs = rttSource ? (rttSource.minRtt || 0) : 0;
    const jitterMs = rttSource ? (rttSource.rttVariation || 0) : 0;

    const now = Date.now();
    const dt = (now - prevSampleTs) / 1000;
    const totalBytes = sentBytes + recvBytes;
    const totalFrames = framesSent + framesReceived;

    if (dt >= 0.25) {
      const upInst = Math.max(0, sentBytes - prevSentBytes) / dt;
      const dnInst = Math.max(0, recvBytes - prevRecvBytes) / dt;
      const reqInst = Math.max(0, totalFrames - prevTotalFrames) / dt;
      smoothUpRate = upInst === 0 && smoothUpRate < 4 ? 0 : smoothUpRate * 0.45 + upInst * 0.55;
      smoothDnRate = dnInst === 0 && smoothDnRate < 4 ? 0 : smoothDnRate * 0.45 + dnInst * 0.55;
      smoothReqRate = reqInst === 0 && smoothReqRate < 0.2 ? 0 : smoothReqRate * 0.45 + reqInst * 0.55;
      prevSampleTs = now;
      prevTotalBytes = totalBytes;
      prevSentBytes = sentBytes;
      prevRecvBytes = recvBytes;
      prevTotalFrames = totalFrames;
    }

    return {
      stateKey,
      statusLabel,
      badge,
      relayHost: relayConfigured ? extractHost(cfg.relayUrl) : "Direct connection",
      activeCount: active.length,
      sessionCount: list.length,
      rttMs,
      minRttMs,
      jitterMs,
      sentBytes,
      recvBytes,
      totalBytes,
      totalFrames,
      httpRequests,
      streamsOpened,
      dropped,
      upRate: smoothUpRate,
      dnRate: smoothDnRate,
      totalRate: smoothUpRate + smoothDnRate,
      reqRate: smoothReqRate
    };
  }

  function render() {
    if (!hud || hud.hidden || !els) return;
    const snap = computeSnapshot();

    if (hud.dataset.state !== snap.stateKey) {
      hud.dataset.state = snap.stateKey;
      if (snap.stateKey === "active") {
        announceState("active", `Roblox proxy active via ${snap.badge}`);
      } else if (snap.stateKey === "error") {
        announceState("error", "Roblox proxy connection error");
      } else if (snap.stateKey === "off") {
        announceState("off", "Roblox proxy disabled, using direct connection");
      }
    }

    setText("statusLabel", els.statusLabel, snap.statusLabel);
    setText("transportBadge", els.transportBadge, snap.badge);

    const pingStr = snap.rttMs > 0 ? `${Math.round(snap.rttMs)} ms` : "-- ms";
    setText("pingVal", els.pingVal, pingStr);
    let pingCls = "tile-val";
    if (snap.rttMs > 0) {
      pingCls += snap.rttMs < 80 ? " ping-good" : snap.rttMs < 160 ? " ping-warn" : " ping-bad";
    }
    setClass(els.pingVal, pingCls);
    const pingSubStr =
      snap.rttMs > 0
        ? `min ${Math.round(snap.minRttMs || snap.rttMs)} · ±${Math.round(snap.jitterMs)} ms`
        : snap.stateKey === "off"
          ? "Relay bypassed"
          : "Waiting for RTT";
    setText("pingSub", els.pingSub, pingSubStr);

    setText("reqVal", els.reqVal, formatCount(snap.totalFrames));
    const reqRateStr = `${Math.round(snap.reqRate)}/s`;
    const reqSubStr =
      snap.httpRequests > 0 && snap.badge.includes("HTTPS")
        ? `${reqRateStr} · ${formatCount(snap.httpRequests)} HTTP`
        : `${reqRateStr} · ${snap.streamsOpened} str`;
    setText("reqSub", els.reqSub, reqSubStr);

    setText("trafficVal", els.trafficVal, formatBytes(snap.totalBytes));
    setText("trafficSub", els.trafficSub, `↑ ${formatBytes(snap.sentBytes)}  ↓ ${formatBytes(snap.recvBytes)}`);

    setText("rateVal", els.rateVal, formatRate(snap.totalRate));
    setText("rateSub", els.rateSub, `↑ ${formatRate(snap.upRate)}  ↓ ${formatRate(snap.dnRate)}`);

    setText("relayHost", els.relayHost, snap.relayHost);
    const dropStr =
      snap.dropped > 0
        ? `${snap.activeCount} sess · ${snap.dropped} drop`
        : `${snap.activeCount} active`;
    setText("dropNote", els.dropNote, dropStr);
    setClass(els.dropNote, snap.dropped > 0 ? "drop-note has-drops" : "drop-note");

    setText(
      "miniSummary",
      els.miniSummary,
      `${pingStr} · ${formatBytes(snap.totalBytes)} · ${formatCount(snap.totalFrames)} req`
    );
  }

  function handleStatsMessage(msg) {
    if (!msg || msg.type !== "STATS" || !msg.sessionId) return;
    if (tabId && msg.tabId && msg.tabId !== tabId) return;
    if (tabId && !msg.tabId) return;
    sessions.set(msg.sessionId, msg);
    render();
  }

  function setupDragging() {
    const handle = els.dragHandle;
    let dragging = false;
    let startX = 0;
    let startY = 0;
    let baseLeft = 0;
    let baseTop = 0;

    handle.addEventListener("pointerdown", (e) => {
      if (e.button !== 0) return;
      if (e.target && typeof e.target.closest === "function" && e.target.closest("button")) {
        return;
      }
      dragging = true;
      handle.classList.add("dragging");
      try {
        handle.setPointerCapture?.(e.pointerId);
      } catch {
        // ignore
      }
      const rect = hud.getBoundingClientRect();
      startX = e.clientX;
      startY = e.clientY;
      baseLeft = rect.left;
      baseTop = rect.top;
      e.preventDefault();
    });

    handle.addEventListener("pointermove", (e) => {
      if (!dragging) return;
      clampPosition(baseLeft + (e.clientX - startX), baseTop + (e.clientY - startY));
    });

    const endDrag = (e) => {
      if (!dragging) return;
      dragging = false;
      handle.classList.remove("dragging");
      try {
        if (handle.hasPointerCapture?.(e.pointerId)) {
          handle.releasePointerCapture(e.pointerId);
        }
      } catch {
        // ignore
      }
      saveUiPrefs(uiPrefs);
    };

    handle.addEventListener("pointerup", endDrag);
    handle.addEventListener("pointercancel", endDrag);
  }

  function mount() {
    if (host) return;
    const parent = document.documentElement || document.body;
    if (!parent) return;

    host = document.createElement("div");
    host.id = HOST_ID;

    let shadow = null;
    if (typeof host.attachShadow === "function") {
      shadow = host.attachShadow({ mode: "open" });
    }
    const root = shadow || host;

    if (typeof CSSStyleSheet === "function" && shadow && "adoptedStyleSheets" in shadow) {
      try {
        const sheet = new CSSStyleSheet();
        sheet.replaceSync(STYLES);
        shadow.adoptedStyleSheets = [sheet];
      } catch {
        const styleEl = document.createElement("style");
        styleEl.textContent = STYLES;
        root.appendChild(styleEl);
      }
    } else {
      const styleEl = document.createElement("style");
      styleEl.textContent = STYLES;
      root.appendChild(styleEl);
    }

    const tpl = document.createElement("template");
    if ("content" in tpl) {
      tpl.innerHTML = TEMPLATE_HTML;
      root.appendChild(tpl.content.cloneNode(true));
    } else {
      const box = document.createElement("div");
      box.innerHTML = TEMPLATE_HTML;
      while (box.firstChild) root.appendChild(box.firstChild);
    }

    hud = root.querySelector(".hud");
    if (supportsPopover(hud)) {
      hud.setAttribute("popover", "manual");
    }

    els = {
      srStatus: root.querySelector('[data-role="srStatus"]'),
      dragHandle: root.querySelector('[data-role="dragHandle"]'),
      statusLabel: root.querySelector('[data-role="statusLabel"]'),
      transportBadge: root.querySelector('[data-role="transportBadge"]'),
      collapseBtn: root.querySelector('[data-role="collapseBtn"]'),
      hideBtn: root.querySelector('[data-role="hideBtn"]'),
      miniSummary: root.querySelector('[data-role="miniSummary"]'),
      pingVal: root.querySelector('[data-role="pingVal"]'),
      pingSub: root.querySelector('[data-role="pingSub"]'),
      reqVal: root.querySelector('[data-role="reqVal"]'),
      reqSub: root.querySelector('[data-role="reqSub"]'),
      trafficVal: root.querySelector('[data-role="trafficVal"]'),
      trafficSub: root.querySelector('[data-role="trafficSub"]'),
      rateVal: root.querySelector('[data-role="rateVal"]'),
      rateSub: root.querySelector('[data-role="rateSub"]'),
      relayHost: root.querySelector('[data-role="relayHost"]'),
      dropNote: root.querySelector('[data-role="dropNote"]')
    };

    els.collapseBtn.addEventListener("click", (e) => {
      if (e.detail > 0) els.collapseBtn.blur();
      uiPrefs.collapsed = !uiPrefs.collapsed;
      applyCollapsed();
      saveUiPrefs(uiPrefs);
      if (uiPrefs.x !== null && uiPrefs.y !== null) {
        clampPosition(uiPrefs.x, uiPrefs.y);
      }
    });

    els.hideBtn.addEventListener("click", (e) => {
      if (e.detail > 0) els.hideBtn.blur();
      hiddenByUser = true;
      applyVisibility();
    });

    setupDragging();
    parent.appendChild(host);

    applyCollapsed();
    applyPointerLock();
    applyVisibility();
    render();
  }

  // Subscribe to live stats from main window + pthread Workers.
  const BroadcastCh = window.BroadcastChannel || globalThis.BroadcastChannel;
  if (typeof BroadcastCh === "function") {
    try {
      const statsBc = new BroadcastCh(STATS_CHANNEL_NAME);
      if (typeof statsBc.unref === "function") {
        statsBc.unref();
      }
      statsBc.onmessage = (ev) => {
        handleStatsMessage(ev && ev.data);
      };
    } catch {
      // ignore
    }
  }

  window.addEventListener("__rbxWtFixerStats", (ev) => {
    handleStatsMessage(ev && ev.detail);
  });

  window.addEventListener("__rbxWtFixerConfigFromExt", (ev) => {
    try {
      const next = typeof ev.detail === "string" ? JSON.parse(ev.detail) : ev.detail;
      if (!next) return;
      const prevEnabled = Boolean(cfg.enabled);
      const nextShow = next.showOverlay !== false;
      const keepBypass = cfg.sessionBypass && next.relayUrl === cfg.relayUrl;
      cfg = { ...cfg, ...next, sessionBypass: keepBypass };
      if (nextShow && !lastPopupShowOverlay) {
        hiddenByUser = false;
      } else if (next.enabled && !prevEnabled && nextShow) {
        hiddenByUser = false;
      }
      lastPopupShowOverlay = nextShow;
      applyVisibility();
      render();
    } catch {
      // ignore
    }
  });

  window.addEventListener("__rbxWtFixerSaveFromPrompt", (ev) => {
    try {
      const detail = typeof ev.detail === "string" ? JSON.parse(ev.detail) : ev.detail;
      if (!detail || !detail.relayUrl) return;
      cfg = {
        ...cfg,
        relayUrl: detail.relayUrl,
        authToken: detail.authToken || "",
        sessionBypass: false
      };
      applyVisibility();
      render();
    } catch {
      // ignore
    }
  });

  document.addEventListener("fullscreenchange", () => {
    if (!hud || hud.hidden) return;
    hideTopLayer(hud);
    showTopLayer(hud);
  });

  document.addEventListener("pointerlockchange", applyPointerLock);
  window.addEventListener("resize", () => {
    if (uiPrefs.x !== null && uiPrefs.y !== null) {
      clampPosition(uiPrefs.x, uiPrefs.y);
    }
  });

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", mount, { once: true });
  } else {
    mount();
  }

  renderTimer = setInterval(render, POLL_MS);
  if (renderTimer && typeof renderTimer.unref === "function") {
    renderTimer.unref();
  }

  window.__rbxWtOverlay = {
    setVisible: (visible) => {
      hiddenByUser = !visible;
      applyVisibility();
      render();
    },
    getState: () => ({
      visible: Boolean(hud && !hud.hidden),
      collapsed: Boolean(uiPrefs.collapsed),
      tabId,
      snapshot: computeSnapshot()
    }),
    formatBytes,
    formatRate,
    formatCount
  };
})();
