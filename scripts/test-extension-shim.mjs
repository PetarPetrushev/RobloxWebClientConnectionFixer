#!/usr/bin/env node
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const rootDir = path.resolve(__dirname, "..");
const extDir = path.join(rootDir, "extension");

function readPNGDimensions(buf) {
  const sig = Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]);
  assert.ok(buf.subarray(0, 8).equals(sig), "Invalid PNG signature");
  assert.equal(buf.subarray(12, 16).toString("ascii"), "IHDR", "Missing IHDR chunk");
  return {
    width: buf.readUInt32BE(16),
    height: buf.readUInt32BE(20)
  };
}

function createMockScope(overrides = {}) {
  const createdWorkers = [];
  const blobStore = new Map();
  let blobCounter = 0;

  class MockBlob {
    constructor(parts, opts) {
      this.parts = parts;
      this.type = opts?.type || "";
    }
  }

  class MockURL extends URL {
    static createObjectURL(blob) {
      const id = `blob:https://play.roblox.com/mock-${++blobCounter}`;
      blobStore.set(id, blob.parts.join(""));
      return id;
    }
    static revokeObjectURL(id) {
      blobStore.delete(id);
    }
  }

  class MockWorker {
    constructor(scriptURL, options) {
      this.scriptURL = String(scriptURL);
      this.options = options;
      this.bootstrapSource = blobStore.get(this.scriptURL) || null;
      createdWorkers.push(this);
    }
  }

  const scope = {
    location: new URL("https://play.roblox.com/games/start?placeId=82887321543807"),
    WebSocket: globalThis.WebSocket,
    fetch: globalThis.fetch,
    BroadcastChannel: globalThis.BroadcastChannel,
    Blob: MockBlob,
    URL: MockURL,
    Worker: MockWorker,
    WebTransport: undefined,
    addEventListener: () => {},
    dispatchEvent: () => true,
    CustomEvent: class CustomEvent {
      constructor(type, init) {
        this.type = type;
        this.detail = init?.detail;
      }
    },
    ...overrides
  };
  scope.window = scope;
  return { scope, createdWorkers };
}

function loadShimCode() {
  return fs.readFileSync(path.join(extDir, "content/wt-shim.js"), "utf8");
}

function evalShimInScope(scope, config) {
  const ctx = vm.createContext({
    ...globalThis,
    globalThis: undefined,
    console,
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
    performance,
    TextEncoder,
    TextDecoder,
    ReadableStream,
    WritableStream,
    DOMException,
    Uint8Array,
    ArrayBuffer,
    btoa,
    atob,
    AbortController,
    Blob: scope.Blob,
    URL: scope.URL,
    WebSocket: scope.WebSocket,
    fetch: scope.fetch,
    BroadcastChannel: scope.BroadcastChannel,
    Worker: scope.Worker
  });
  ctx.globalThis = ctx;
  vm.runInContext(loadShimCode(), ctx);
  ctx.__rbxWtInstallShim(scope, config);
  return {
    parseRelayInput: ctx.__rbxWtParseRelayInput,
    installShim: ctx.__rbxWtInstallShim
  };
}

async function runStaticChecks() {
  console.log("[1/4] Checking manifest.json, rules/csp_relax.json, and PNG icons...");
  const manifest = JSON.parse(fs.readFileSync(path.join(extDir, "manifest.json"), "utf8"));
  assert.equal(manifest.manifest_version, 3);
  assert.ok(manifest.permissions.includes("storage"));
  assert.ok(manifest.permissions.includes("declarativeNetRequest"));
  assert.deepEqual(manifest.host_permissions, ["https://play.roblox.com/*"]);
  assert.equal(manifest.content_scripts.length, 2);
  assert.equal(manifest.content_scripts[0].world, "MAIN");
  assert.equal(manifest.content_scripts[0].run_at, "document_start");
  assert.ok(manifest.content_scripts[0].js.includes("content/overlay.js"), "MAIN scripts must include content/overlay.js");
  assert.ok(fs.existsSync(path.join(extDir, "content/overlay.js")), "Missing extension/content/overlay.js");
  assert.equal(manifest.content_scripts[1].world, "ISOLATED");
  assert.equal(manifest.content_scripts[1].run_at, "document_start");

  for (const [sizeStr, relPath] of Object.entries(manifest.icons)) {
    const size = Number(sizeStr);
    const full = path.join(extDir, relPath);
    assert.ok(fs.existsSync(full), `Missing icon file ${full}`);
    const dims = readPNGDimensions(fs.readFileSync(full));
    assert.deepEqual(dims, { width: size, height: size }, `Icon ${relPath} dimensions mismatch`);
  }

  const rules = JSON.parse(fs.readFileSync(path.join(extDir, "rules/csp_relax.json"), "utf8"));
  assert.equal(rules.length, 1);
  assert.equal(rules[0].action.type, "modifyHeaders");
  const removedHeaders = rules[0].action.responseHeaders.map((h) => h.header);
  assert.deepEqual(removedHeaders, ["content-security-policy", "content-security-policy-report-only"]);

  // Ensure popup HTML has zero inline scripts or inline handlers and includes showOverlay toggle
  const popupHtml = fs.readFileSync(path.join(extDir, "popup/popup.html"), "utf8");
  assert.ok(!/<script(?![^>]*\bsrc=)/i.test(popupHtml), "popup.html must not contain inline <script>");
  assert.ok(!/\son[a-z]+\s*=/i.test(popupHtml), "popup.html must not contain inline on* handlers");
  assert.ok(popupHtml.includes('id="showOverlay"'), "popup.html must contain showOverlay toggle");
}

async function runParseAndWorkerHookChecks() {
  console.log("[2/4] Checking parseRelayInput and Roblox stub.js Worker interception...");
  const { scope, createdWorkers } = createMockScope();
  const { parseRelayInput } = evalShimInScope(scope, {
    enabled: true,
    relayUrl: "https://demo-8080.app.github.dev",
    authToken: "tok123",
    transportMode: "auto"
  });

  assert.deepEqual({ ...parseRelayInput("https://my-cs-8080.app.github.dev/?token=abc") }, {
    relayUrl: "https://my-cs-8080.app.github.dev",
    authToken: "abc"
  });
  assert.deepEqual({ ...parseRelayInput("wss://my-cs-8080.app.github.dev/") }, {
    relayUrl: "https://my-cs-8080.app.github.dev",
    authToken: ""
  });
  assert.deepEqual({ ...parseRelayInput("my-cs-8080.app.github.dev") }, {
    relayUrl: "https://my-cs-8080.app.github.dev",
    authToken: ""
  });
  assert.deepEqual({ ...parseRelayInput("localhost:8080/?token=dev") }, {
    relayUrl: "http://localhost:8080",
    authToken: "dev"
  });

  // Roblox stub.js Worker hook
  const engineUrl = "https://setup.rbxcdn.com/webclient/version-1731910c86384bae-RobloxWebClient/WebClient.js";
  const stubUrl = `https://play.roblox.com/58233e50/assets/webclient/stub.js?src=${encodeURIComponent(engineUrl)}`;
  const worker = new scope.Worker(stubUrl, { name: "em-pthread" });
  assert.equal(createdWorkers.length, 1);
  assert.equal(worker.options.name, "em-pthread");
  assert.ok(worker.bootstrapSource, "Expected Blob bootstrap source");
  assert.ok(
    worker.bootstrapSource.includes(`importScripts(${JSON.stringify(engineUrl)})`),
    "Expected Blob bootstrap to importScripts the extracted CDN WebClient.js URL directly"
  );

  // Verify the Blob bootstrap executes cleanly inside an isolated Worker VM context with zero ReferenceErrors!
  let importedScript = null;
  const workerCtx = vm.createContext({
    console,
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
    performance,
    TextEncoder,
    TextDecoder,
    ReadableStream,
    WritableStream,
    DOMException,
    Uint8Array,
    ArrayBuffer,
    btoa,
    atob,
    AbortController,
    URL,
    Blob: scope.Blob,
    WebSocket: globalThis.WebSocket,
    fetch: globalThis.fetch,
    BroadcastChannel: globalThis.BroadcastChannel,
    location: new URL("blob:https://play.roblox.com/11111111-2222-3333-4444-555555555555"),
    importScripts: (u) => {
      importedScript = u;
    }
  });
  workerCtx.self = workerCtx;
  workerCtx.globalThis = workerCtx;
  vm.runInContext(worker.bootstrapSource, workerCtx);
  assert.equal(importedScript, engineUrl);
  assert.equal(typeof workerCtx.WebTransport, "function", "Expected WebTransport installed inside Worker scope");

  // Verify untrusted stub src is rejected
  assert.throws(() => {
    new scope.Worker("https://play.roblox.com/assets/webclient/stub.js?src=https://evil.example.com/bad.js");
  }, /Refusing untrusted engine script/);
}

async function runStabilityRegressionChecks() {
  console.log("[2.5/4] Checking datagram writer survival, incoming cap, stream cleanup, and HTTP coalescing...");

  const FRAME_OPEN = 0x01;
  const FRAME_OPEN_OK = 0x02;
  const FRAME_CLOSE = 0x04;
  const FRAME_DATAGRAM = 0x10;
  const FRAME_STREAM_OPEN = 0x20;
  const FRAME_STREAM_STOP_SENDING = 0x24;

  function makeRawFrame(type, streamId, payload) {
    const p = payload ? Buffer.from(payload) : Buffer.alloc(0);
    const buf = Buffer.alloc(5 + p.length);
    buf[0] = type;
    buf.writeUInt32BE(streamId >>> 0, 1);
    if (p.length > 0) p.copy(buf, 5);
    return buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength);
  }

  let wsInstance = null;
  const sentFrames = [];
  class FakeWebSocket {
    constructor() {
      this.readyState = 0;
      this.bufferedAmount = 0;
      this.binaryType = "blob";
      wsInstance = this;
      setTimeout(() => {
        this.readyState = 1;
        this.onopen?.();
      }, 2);
    }
    send(raw) {
      const u8 = new Uint8Array(raw);
      const type = u8[0];
      const streamId = ((u8[1] << 24) | (u8[2] << 16) | (u8[3] << 8) | u8[4]) >>> 0;
      const payload = u8.slice(5);
      if (type === FRAME_OPEN) {
        setTimeout(() => {
          this.onmessage?.({
            data: makeRawFrame(FRAME_OPEN_OK, 0, JSON.stringify({ maxDatagramSize: 1140 }))
          });
        }, 2);
        return;
      }
      sentFrames.push({ type, streamId, payload });
      if (type === FRAME_CLOSE) {
        this.readyState = 3;
      }
    }
    close() {
      this.readyState = 3;
    }
  }

  const { scope } = createMockScope({ WebSocket: FakeWebSocket });
  const receivedStats = [];
  const statsSub = new globalThis.BroadcastChannel("__rbx_wt_fixer_stats");
  statsSub.unref?.();
  statsSub.onmessage = (ev) => {
    if (ev && ev.data && ev.data.tabId === "tab-stats-1") {
      receivedStats.push(ev.data);
    }
  };

  evalShimInScope(scope, {
    enabled: true,
    relayUrl: "https://relay.example.com",
    authToken: "",
    transportMode: "ws",
    interceptMode: "roblox",
    __tabId: "tab-stats-1"
  });

  const wt = new scope.WebTransport("https://mock.qdmux.roblox.com:60451/wt");
  await wt.ready;

  // 1. Cached datagramWriter survives congestion spikes & oversized datagrams (never transitions to errored)
  const cachedWriter = wt.datagrams.writable.getWriter();
  wsInstance.bufferedAmount = 300000; // > CONGESTION_BYTES_LIMIT (262144)
  for (let i = 0; i < 5; i++) {
    await cachedWriter.write(new Uint8Array([1, 2, i]));
  }
  await cachedWriter.write(new Uint8Array(wt.datagrams.maxDatagramSize + 100));

  let stats = await wt.getStats();
  assert.ok(stats.datagrams.lostOutgoing >= 6, `Expected lostOutgoing >= 6, got ${stats.datagrams.lostOutgoing}`);

  // Drain congestion and reuse THE EXACT SAME cachedWriter
  wsInstance.bufferedAmount = 0;
  await cachedWriter.write(new Uint8Array([9, 8, 7]));
  const transmittedDgrams = sentFrames.filter((f) => f.type === FRAME_DATAGRAM);
  assert.equal(transmittedDgrams.length, 1, "Cached writer must still send after transient congestion/oversize drop");
  assert.deepEqual([...transmittedDgrams[0].payload], [9, 8, 7]);

  // 2. Incoming datagram queue cap drops excess frames when unconsumed
  const dgramPkt = makeRawFrame(FRAME_DATAGRAM, 0, [42, 43, 44]);
  for (let i = 0; i < 150; i++) {
    wsInstance.onmessage({ data: dgramPkt });
  }
  stats = await wt.getStats();
  assert.ok(stats.datagrams.droppedIncoming > 0, `Expected droppedIncoming > 0, got ${stats.datagrams.droppedIncoming}`);

  // 3. _outStreams cleans up after close(), abort(), and STOP_SENDING
  for (let i = 0; i < 10; i++) {
    const s = await wt.createUnidirectionalStream();
    const w = s.getWriter();
    await w.write(new Uint8Array([i]));
    await w.close();
  }
  for (let i = 0; i < 5; i++) {
    const s = await wt.createUnidirectionalStream();
    const w = s.getWriter();
    await w.abort();
  }
  for (let i = 0; i < 5; i++) {
    const s = await wt.createUnidirectionalStream();
    const w = s.getWriter();
    const openFrame = sentFrames.filter((f) => f.type === FRAME_STREAM_OPEN).at(-1);
    const closedPromise = assert.rejects(w.closed, /Stream stopped by peer/);
    const codeBuf = Buffer.alloc(4);
    codeBuf.writeUInt32BE(77, 0);
    wsInstance.onmessage({ data: makeRawFrame(FRAME_STREAM_STOP_SENDING, openFrame.streamId, codeBuf) });
    await closedPromise;
  }
  assert.equal(wt._outStreams.size, 0, `Expected _outStreams.size === 0, got ${wt._outStreams.size}`);
  wt.close({ closeCode: 0, reason: "" });

  await new Promise((r) => setTimeout(r, 20));
  statsSub.close();
  const activeEv = receivedStats.find((s) => s.status === "active");
  assert.ok(activeEv, "Expected at least one active STATS event over BroadcastChannel");
  assert.equal(activeEv.transport, "ws");
  const closedEv = [...receivedStats].reverse().find((s) => s.status === "closed");
  assert.ok(closedEv, "Expected closed STATS event over BroadcastChannel");
  assert.ok(closedEv.bytesSent > 0, `Expected closed bytesSent > 0, got ${closedEv.bytesSent}`);
  assert.ok(closedEv.framesSent > 0, `Expected closed framesSent > 0, got ${closedEv.framesSent}`);
  assert.ok(closedEv.framesReceived > 0, `Expected closed framesReceived > 0, got ${closedEv.framesReceived}`);

  // 4. HttpLink single-in-flight coalescing under burst
  let inFlight = 0;
  let maxConcurrent = 0;
  let upPosts = 0;
  const mockFetch = async (url, opts) => {
    const u = String(url);
    if (u.includes("/v1/wt/http/open")) {
      return {
        ok: true,
        status: 200,
        text: async () => JSON.stringify({ sessionId: "coalesce-sid-1", maxDatagramSize: 1140 })
      };
    }
    if (u.includes("/v1/wt/http/down")) {
      return {
        ok: true,
        status: 200,
        body: {
          getReader: () => ({
            read: () =>
              new Promise((resolve) => {
                if (opts?.signal?.aborted) {
                  resolve({ done: true });
                  return;
                }
                opts?.signal?.addEventListener("abort", () => resolve({ done: true }), { once: true });
              })
          })
        }
      };
    }
    if (u.includes("/v1/wt/http/up")) {
      inFlight++;
      maxConcurrent = Math.max(maxConcurrent, inFlight);
      upPosts++;
      await new Promise((r) => setTimeout(r, 40));
      inFlight--;
      return { ok: true, status: 204 };
    }
    if (u.includes("/v1/wt/http/close")) {
      return { ok: true, status: 204 };
    }
    throw new Error("Unexpected mockFetch URL: " + u);
  };

  const { scope: httpScope } = createMockScope({ fetch: mockFetch });
  evalShimInScope(httpScope, {
    enabled: true,
    relayUrl: "https://relay.example.com",
    authToken: "",
    transportMode: "http",
    interceptMode: "roblox"
  });
  const wtHttp = new httpScope.WebTransport("https://mock.qdmux.roblox.com:60451/wt");
  await wtHttp.ready;
  const httpWriter = wtHttp.datagrams.writable.getWriter();
  for (let i = 0; i < 25; i++) {
    await httpWriter.write(new Uint8Array([i, i + 1]));
    if (i % 5 === 0) {
      await new Promise((r) => setTimeout(r, 1));
    }
  }
  const waitStart = Date.now();
  while (Date.now() - waitStart < 1000) {
    if (upPosts >= 1 && inFlight === 0 && wtHttp._link.queuedBytes === 0) {
      await new Promise((r) => setTimeout(r, 20));
      if (inFlight === 0 && wtHttp._link.queuedBytes === 0) break;
    }
    await new Promise((r) => setTimeout(r, 10));
  }
  wtHttp.close({ closeCode: 0, reason: "" });
  assert.equal(maxConcurrent, 1, `Expected maxConcurrent HTTP /up POSTs === 1, got ${maxConcurrent}`);
  assert.ok(upPosts >= 1 && upPosts <= 4, `Expected coalesced /up POSTs in [1..4], got ${upPosts}`);
}

async function runOverlayUnitChecks() {
  console.log("[2.75/4] Checking Shadow DOM in-game overlay formatting, stats ingestion, and config toggles...");

  class MockEl {
    constructor(tag) {
      this.tagName = String(tag).toUpperCase();
      this.id = "";
      this.className = "";
      this.style = {};
      this.hidden = false;
      this.attributes = new Map();
      this.dataset = {};
      this.children = [];
      this._text = "";
      this.shadowRoot = null;
      this.adoptedStyleSheets = [];
      this._listeners = new Map();
      this.offsetWidth = 244;
      this.offsetHeight = 160;
      const self = this;
      this.classList = {
        _list() {
          return self.className ? self.className.trim().split(/\s+/) : [];
        },
        contains(c) {
          return this._list().includes(c);
        },
        add(...cs) {
          const set = new Set(this._list());
          for (const c of cs) set.add(c);
          self.className = [...set].join(" ");
        },
        remove(...cs) {
          const set = new Set(this._list());
          for (const c of cs) set.delete(c);
          self.className = [...set].join(" ");
        },
        toggle(c, force) {
          const has = this.contains(c);
          const next = force === undefined ? !has : Boolean(force);
          if (next) this.add(c);
          else this.remove(c);
          return next;
        }
      };
    }
    get textContent() {
      if (this.children.length === 0) return this._text;
      return this._text + this.children.map((c) => c.textContent).join("");
    }
    set textContent(v) {
      this._text = String(v ?? "");
    }
    setAttribute(k, v) {
      const str = String(v);
      this.attributes.set(k, str);
      if (k === "id") this.id = str;
      if (k === "class") this.className = str;
      if (k.startsWith("data-")) {
        const camel = k.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase());
        this.dataset[camel] = str;
      }
    }
    getAttribute(k) {
      if (k === "id") return this.id || null;
      if (k === "class") return this.className || null;
      if (k.startsWith("data-")) {
        const camel = k.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase());
        if (camel in this.dataset) return this.dataset[camel];
      }
      return this.attributes.get(k) ?? null;
    }
    appendChild(node) {
      if (node && node.tagName === "#FRAGMENT") {
        for (const ch of node.children) this.children.push(ch);
        node.children = [];
        return node;
      }
      this.children.push(node);
      return node;
    }
    append(...nodes) {
      for (const n of nodes) this.appendChild(n);
    }
    attachShadow() {
      this.shadowRoot = new MockEl("#SHADOW-ROOT");
      return this.shadowRoot;
    }
    cloneNode(deep) {
      const copy = new MockEl(this.tagName);
      copy.id = this.id;
      copy.className = this.className;
      copy.hidden = this.hidden;
      copy._text = this._text;
      for (const [k, v] of this.attributes) copy.attributes.set(k, v);
      copy.dataset = { ...this.dataset };
      if (deep) {
        for (const ch of this.children) copy.children.push(ch.cloneNode(true));
      }
      return copy;
    }
    querySelector(sel) {
      const roleMatch = sel.match(/^\[data-role="([^"]+)"\]$/);
      const classMatch = sel.match(/^\.([a-zA-Z0-9_-]+)$/);
      const visit = (node) => {
        for (const ch of node.children) {
          if (roleMatch && ch.getAttribute("data-role") === roleMatch[1]) return ch;
          if (classMatch && ch.classList.contains(classMatch[1])) return ch;
          const found = visit(ch);
          if (found) return found;
        }
        return null;
      };
      return visit(this);
    }
    addEventListener(t, fn) {
      if (!this._listeners.has(t)) this._listeners.set(t, []);
      this._listeners.get(t).push(fn);
    }
    dispatchEvent(ev) {
      for (const fn of this._listeners.get(ev.type) || []) fn(ev);
      return true;
    }
    blur() {}
    getBoundingClientRect() {
      return { left: 100, top: 16, width: 244, height: 160 };
    }
    showPopover() {
      this._popoverOpen = true;
    }
    hidePopover() {
      this._popoverOpen = false;
    }
    matches(sel) {
      if (sel === ":popover-open") return Boolean(this._popoverOpen);
      return false;
    }
  }

  class MockTemplate extends MockEl {
    constructor() {
      super("template");
      this.content = new MockEl("#fragment");
    }
    set innerHTML(html) {
      const root = this.content;
      root.children = [];
      const stack = [root];
      const re = /<\/([a-zA-Z0-9-]+)>|<([a-zA-Z0-9-]+)([^>]*)>|([^<]+)/g;
      let m;
      while ((m = re.exec(String(html))) !== null) {
        if (m[1]) {
          if (stack.length > 1) stack.pop();
        } else if (m[2]) {
          const el = new MockEl(m[2]);
          const attrRe = /([a-zA-Z0-9-]+)="([^"]*)"/g;
          let am;
          while ((am = attrRe.exec(m[3])) !== null) {
            el.setAttribute(am[1], am[2]);
          }
          stack[stack.length - 1].children.push(el);
          stack.push(el);
        } else if (m[4]) {
          if (m[4].trim()) stack[stack.length - 1]._text += m[4];
        }
      }
    }
  }

  const announced = [];
  const docEl = new MockEl("html");
  const bodyEl = new MockEl("body");
  docEl.appendChild(bodyEl);
  const docListeners = new Map();
  const winListeners = new Map();
  const storageMap = new Map();

  const mockDocument = {
    readyState: "complete",
    documentElement: docEl,
    body: bodyEl,
    pointerLockElement: null,
    ariaNotify: (msg) => announced.push(msg),
    createElement: (tag) => (String(tag).toLowerCase() === "template" ? new MockTemplate() : new MockEl(tag)),
    addEventListener: (t, fn) => {
      if (!docListeners.has(t)) docListeners.set(t, []);
      docListeners.get(t).push(fn);
    },
    dispatchEvent: (ev) => {
      for (const fn of docListeners.get(ev.type) || []) fn(ev);
    }
  };

  class MockCSSStyleSheet {
    replaceSync(text) {
      this.css = text;
    }
  }

  const overlayCtx = vm.createContext({
    console,
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
    URL,
    BroadcastChannel: globalThis.BroadcastChannel,
    CSSStyleSheet: MockCSSStyleSheet,
    CustomEvent: class CustomEvent {
      constructor(type, init) {
        this.type = type;
        this.detail = init?.detail;
      }
    },
    innerWidth: 1280,
    innerHeight: 720,
    localStorage: {
      getItem: (k) => (storageMap.has(k) ? storageMap.get(k) : null),
      setItem: (k, v) => storageMap.set(k, String(v))
    },
    document: mockDocument,
    addEventListener: (t, fn) => {
      if (!winListeners.has(t)) winListeners.set(t, []);
      winListeners.get(t).push(fn);
    },
    dispatchEvent: (ev) => {
      for (const fn of winListeners.get(ev.type) || []) fn(ev);
    },
    __rbxWtOverlayInit: {
      tabId: "tab-overlay-1",
      config: {
        enabled: true,
        showOverlay: true,
        relayUrl: "https://demo-8080.app.github.dev",
        transportMode: "auto",
        sessionBypass: false
      }
    }
  });
  overlayCtx.window = overlayCtx;
  overlayCtx.top = overlayCtx;
  overlayCtx.globalThis = overlayCtx;

  const overlaySrc = fs.readFileSync(path.join(extDir, "content/overlay.js"), "utf8");
  vm.runInContext(overlaySrc, overlayCtx);

  const api = overlayCtx.__rbxWtOverlay;
  assert.ok(api, "Expected window.__rbxWtOverlay to be initialized");
  assert.equal(api.formatBytes(1536), "1.5 KB");
  assert.equal(api.formatCount(2400), "2.4k");

  let st = api.getState();
  assert.equal(st.visible, true);
  assert.equal(st.snapshot.statusLabel, "PROXY READY");

  const host = docEl.children.find((c) => c.id === "__rbx-wt-fixer-hud-host");
  assert.ok(host && host.shadowRoot, "Expected Shadow DOM host attached");
  const hud = host.shadowRoot.querySelector(".hud");
  assert.ok(hud && hud._popoverOpen, "Expected overlay promoted via showPopover()");

  const pub = new globalThis.BroadcastChannel("__rbx_wt_fixer_stats");
  pub.unref?.();
  pub.postMessage({
    type: "STATS",
    tabId: "tab-overlay-1",
    sessionId: "sess-ov-1",
    status: "active",
    transport: "ws",
    relayUrl: "https://demo-8080.app.github.dev",
    targetHost: "mock.qdmux.roblox.com:60451",
    ts: Date.now(),
    lastRtt: 38,
    smoothedRtt: 42,
    minRtt: 35,
    rttVariation: 4,
    bytesSent: 150000,
    bytesReceived: 900000,
    packetsSent: 120,
    packetsReceived: 300,
    framesSent: 420,
    framesReceived: 580,
    httpRequests: 1,
    streamsOpened: 6,
    droppedOutgoing: 0,
    droppedIncoming: 0,
    error: ""
  });
  // Verify stats from another tab are ignored
  pub.postMessage({
    type: "STATS",
    tabId: "tab-other-99",
    sessionId: "sess-other",
    status: "active",
    transport: "http",
    bytesSent: 999999999,
    bytesReceived: 999999999,
    framesSent: 999999,
    framesReceived: 999999
  });

  await new Promise((r) => setTimeout(r, 30));
  pub.close();

  st = api.getState();
  assert.equal(st.snapshot.statusLabel, "PROXY ACTIVE");
  assert.equal(st.snapshot.badge, "WSS");
  assert.equal(Math.round(st.snapshot.rttMs), 42);
  assert.equal(st.snapshot.totalBytes, 1050000);
  assert.equal(st.snapshot.totalFrames, 1000);
  assert.equal(hud.querySelector('[data-role="statusLabel"]').textContent, "PROXY ACTIVE");
  assert.equal(hud.querySelector('[data-role="pingVal"]').textContent, "42 ms");
  assert.equal(hud.querySelector('[data-role="trafficVal"]').textContent, "1.00 MB");
  assert.equal(hud.querySelector('[data-role="reqVal"]').textContent, "1.0k");
  assert.ok(announced.some((m) => m.includes("active")), "Expected discrete state transition ariaNotify");

  // Toggle collapse
  hud.querySelector('[data-role="collapseBtn"]').dispatchEvent({ type: "click", detail: 0 });
  assert.equal(api.getState().collapsed, true);

  // Hide and re-show via popup config event
  overlayCtx.dispatchEvent(
    new overlayCtx.CustomEvent("__rbxWtFixerConfigFromExt", {
      detail: JSON.stringify({ enabled: true, showOverlay: false, relayUrl: "https://demo-8080.app.github.dev" })
    })
  );
  assert.equal(api.getState().visible, false);
  assert.equal(hud.hidden, true);

  overlayCtx.dispatchEvent(
    new overlayCtx.CustomEvent("__rbxWtFixerConfigFromExt", {
      detail: JSON.stringify({ enabled: true, showOverlay: true, relayUrl: "https://demo-8080.app.github.dev" })
    })
  );
  assert.equal(api.getState().visible, true);
  assert.equal(hud.hidden, false);
}

async function runLiveE2EChecks() {
  const relayUrl = process.env.E2E_RELAY_URL;
  const wtUrl = process.env.E2E_WT_URL;
  const certHashB64 = process.env.E2E_CERT_HASH;
  const authToken = process.env.E2E_TOKEN || "";

  if (!relayUrl || !wtUrl || !certHashB64) {
    console.log("[3/4] Running Go E2E bridge test harness (TestJSExtensionShimEndToEnd)...");
    execFileSync("go", ["test", "-v", "./internal/bridge", "-run", "TestJSExtensionShimEndToEnd"], {
      cwd: path.join(rootDir, "relay"),
      stdio: "inherit"
    });
    return;
  }

  console.log("[3/4] Running live JS ProxyWebTransport E2E tests against Go relay:", relayUrl);
  const certBytes = Uint8Array.from(Buffer.from(certHashB64, "base64"));

  async function exerciseTransport(mode, optionsOverride = {}) {
    const { scope } = createMockScope(optionsOverride);
    evalShimInScope(scope, {
      enabled: true,
      relayUrl,
      authToken,
      transportMode: mode,
      interceptMode: "roblox"
    });

    // A. Wrong cert hash MUST reject ready
    const wrongBytes = new Uint8Array(32).fill(0xaa);
    const badWT = new scope.WebTransport(wtUrl, {
      serverCertificateHashes: [{ algorithm: "sha-256", value: wrongBytes }]
    });
    badWT.closed.catch(() => {});
    await assert.rejects(badWT.ready, (err) => {
      assert.equal(err.name, "WebTransportError");
      assert.equal(err.source, "session");
      return true;
    });

    // B. Valid cert hash connects, exchanges datagrams + uni + bidi streams + stats + close reason
    const wt = new scope.WebTransport(wtUrl, {
      serverCertificateHashes: [{ algorithm: "sha-256", value: certBytes }]
    });
    await wt.ready;
    assert.ok(wt.datagrams.maxDatagramSize > 0);

    // Datagram echo (also testing createWritable compat)
    const dgWriter = wt.datagrams.createWritable().getWriter();
    const dgReader = wt.datagrams.readable.getReader();
    await dgWriter.write(new TextEncoder().encode(`dgram-${mode}`));
    const dgRes = await dgReader.read();
    assert.equal(new TextDecoder().decode(dgRes.value), `dgram-${mode}`);

    // Unidirectional stream echo
    const uniStream = await wt.createUnidirectionalStream();
    const uniWriter = uniStream.getWriter();
    await uniWriter.write(new TextEncoder().encode(`uni-${mode}`));
    await uniWriter.close();

    const inUniReader = wt.incomingUnidirectionalStreams.getReader();
    const { value: srvUniReadable } = await inUniReader.read();
    const srvUniDataReader = srvUniReadable.getReader();
    const chunks = [];
    while (true) {
      const { done, value } = await srvUniDataReader.read();
      if (done) break;
      chunks.push(Buffer.from(value));
    }
    assert.equal(Buffer.concat(chunks).toString(), `uni-${mode}`);

    // Bidirectional stream echo
    const bidi = await wt.createBidirectionalStream();
    const bidiWriter = bidi.writable.getWriter();
    await bidiWriter.write(new TextEncoder().encode(`bidi-${mode}`));
    await bidiWriter.close();

    const bidiReader = bidi.readable.getReader();
    const bChunks = [];
    while (true) {
      const { done, value } = await bidiReader.read();
      if (done) break;
      bChunks.push(Buffer.from(value));
    }
    assert.equal(Buffer.concat(bChunks).toString(), `bidi-${mode}`);

    const stats = await wt.getStats();
    assert.ok(stats.packetsSent >= 1);
    assert.ok(stats.packetsReceived >= 1);

    wt.close({ closeCode: 279, reason: "RBX1:00000117" });
    const closeInfo = await wt.closed;
    assert.equal(closeInfo.closeCode, 279);
    assert.equal(closeInfo.reason, "RBX1:00000117");
  }

  await exerciseTransport("ws");
  await exerciseTransport("http");

  // C. Auto mode fallback when WebSocket is blocked by firewall -> transparent Pure HTTPS fallback!
  console.log("[4/4] Verifying Auto mode fallback when WebSocket is blocked...");
  class BlockedWebSocket {
    constructor() {
      this.readyState = 0;
      setTimeout(() => {
        this.readyState = 3;
        if (typeof this.onerror === "function") this.onerror(new Error("WS blocked by proxy"));
        if (typeof this.onclose === "function") this.onclose({ code: 1006, reason: "" });
      }, 10);
    }
    close() {
      this.readyState = 3;
    }
  }
  await exerciseTransport("auto", { WebSocket: BlockedWebSocket });
  console.log("All JS ProxyWebTransport E2E checks (WSS, Pure HTTPS, Auto fallback) PASSED!");
}

try {
  await runStaticChecks();
  await runParseAndWorkerHookChecks();
  await runStabilityRegressionChecks();
  await runOverlayUnitChecks();
  await runLiveE2EChecks();
  console.log("SUCCESS: All extension checks passed.");
  process.exit(0);
} catch (err) {
  console.error("FAILURE:", err);
  process.exit(1);
}
