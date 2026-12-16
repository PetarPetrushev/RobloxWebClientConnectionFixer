(() => {
  function parseRelayInput(raw) {
    const trimmed = String(raw || "").trim();
    if (!trimmed) {
      return { relayUrl: "", authToken: "" };
    }
    let normalized = trimmed;
    if (!/^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//.test(normalized)) {
      const isLocal = /^(localhost|127\.0\.0\.1|\[::1\])(:|\/|$)/i.test(normalized);
      normalized = (isLocal ? "http://" : "https://") + normalized;
    }
    normalized = normalized.replace(/^wss:\/\//i, "https://").replace(/^ws:\/\//i, "http://");
    const u = new URL(normalized);
    const token =
      u.searchParams.get("token") ||
      u.searchParams.get("auth") ||
      "";
    return {
      relayUrl: u.origin,
      authToken: token
    };
  }

  function installShim(scope, initialConfig) {
    const VERSION = "1.0.0";
    const CHANNEL_NAME = "__rbx_wt_fixer_cfg";
    const STATS_CHANNEL_NAME = "__rbx_wt_fixer_stats";
    const STATS_INTERVAL_MS = 500;
    let sessionSeq = 0;

    const FRAME_OPEN = 0x01;
    const FRAME_OPEN_OK = 0x02;
    const FRAME_OPEN_ERR = 0x03;
    const FRAME_CLOSE = 0x04;
    const FRAME_DATAGRAM = 0x10;
    const FRAME_STREAM_OPEN = 0x20;
    const FRAME_STREAM_DATA = 0x21;
    const FRAME_STREAM_FIN = 0x22;
    const FRAME_STREAM_RESET = 0x23;
    const FRAME_STREAM_STOP_SENDING = 0x24;
    const FRAME_PING = 0x30;
    const FRAME_PONG = 0x31;

    const STREAM_KIND_UNI = 0x00;
    const STREAM_KIND_BIDI = 0x01;
    const MAX_STREAM_CHUNK = 16384;
    const CONGESTION_BYTES_LIMIT = 262144;
    const STREAM_BACKPRESSURE_LIMIT = 524288;
    const DGRAM_INCOMING_HWM = 64;
    const DEFAULT_MAX_DATAGRAM_SIZE = 1140;
    const HTTP_BATCH_DELAY_MS = 2;
    const HTTP_BATCH_MAX_BYTES = 16384;
    const WS_CONNECT_TIMEOUT_MS = 8000;

    const ALLOWED_ENGINE_PREFIXES = [
      "https://setup.rbxcdn.com/webclient/",
      "https://s3.amazonaws.com/setup.sitetest1.robloxlabs.com/webclient/",
      "https://s3.amazonaws.com/setup.sitetest2.robloxlabs.com/webclient/",
      "https://s3.amazonaws.com/setup.sitetest3.robloxlabs.com/webclient/"
    ];

    const encoder = new TextEncoder();
    const decoder = new TextDecoder();

    function localParseRelay(raw) {
      const trimmed = String(raw || "").trim();
      if (!trimmed) return { relayUrl: "", authToken: "" };
      let s = trimmed;
      if (!/^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//.test(s)) {
        const isLocal = /^(localhost|127\.0\.0\.1|\[::1\])(:|\/|$)/i.test(s);
        s = (isLocal ? "http://" : "https://") + s;
      }
      s = s.replace(/^wss:\/\//i, "https://").replace(/^ws:\/\//i, "http://");
      const u = new URL(s);
      return {
        relayUrl: u.origin,
        authToken: u.searchParams.get("token") || u.searchParams.get("auth") || ""
      };
    }

    const state = {
      config: {
        enabled: true,
        promptOnLoad: true,
        showOverlay: true,
        relayUrl: "",
        authToken: "",
        transportMode: "auto",
        interceptMode: "roblox",
        debugLogs: false,
        sessionBypass: false,
        __baseHref: "",
        __tabId: "",
        ...(initialConfig || {})
      }
    };

    function normalizeConfig(cfg) {
      if (!cfg) return;
      const preservedTabId = state.config.__tabId;
      const merged = { ...state.config, ...cfg };
      if (!merged.__tabId && preservedTabId) {
        merged.__tabId = preservedTabId;
      }
      if (merged.relayUrl) {
        try {
          const parsed = localParseRelay(merged.relayUrl);
          merged.relayUrl = parsed.relayUrl;
          if (!merged.authToken && parsed.authToken) {
            merged.authToken = parsed.authToken;
          }
        } catch {
          // keep as-is if invalid
        }
      }
      state.config = merged;
    }
    normalizeConfig(initialConfig);

    function logDebug(...args) {
      if (state.config.debugLogs && typeof console !== "undefined") {
        console.log("[RbxWTFixer]", ...args);
      }
    }

    function emitTelemetry(level, event, detail) {
      try {
        if (typeof scope.dispatchEvent === "function" && typeof scope.CustomEvent === "function" && scope.window === scope) {
          scope.dispatchEvent(
            new scope.CustomEvent("__rbxWtFixerTelemetry", {
              detail: JSON.stringify({ level, event, detail })
            })
          );
        }
      } catch {
        // ignore in workers
      }
    }

    // Keep main world and all same-origin Blob workers synchronized when config updates.
    const BroadcastCh = scope.BroadcastChannel || globalThis.BroadcastChannel;
    let bc = null;
    if (typeof BroadcastCh === "function") {
      try {
        bc = new BroadcastCh(CHANNEL_NAME);
        if (typeof bc.unref === "function") {
          bc.unref();
        }
        bc.onmessage = (ev) => {
          if (ev && ev.data && ev.data.type === "CONFIG") {
            normalizeConfig(ev.data.config);
          }
        };
      } catch {
        bc = null;
      }
    }

    let statsBc = null;
    if (typeof BroadcastCh === "function") {
      try {
        statsBc = new BroadcastCh(STATS_CHANNEL_NAME);
        if (typeof statsBc.unref === "function") {
          statsBc.unref();
        }
      } catch {
        statsBc = null;
      }
    }

    function publishStats(payload) {
      if (statsBc) {
        try {
          statsBc.postMessage(payload);
          return;
        } catch {
          // fallback to CustomEvent in main window
        }
      }
      try {
        if (typeof scope.dispatchEvent === "function" && typeof scope.CustomEvent === "function" && scope.window === scope) {
          scope.dispatchEvent(new scope.CustomEvent("__rbxWtFixerStats", { detail: payload }));
        }
      } catch {
        // ignore
      }
    }

    if (scope.__rbxWtShimInstalled) {
      if (bc) {
        try {
          bc.postMessage({ type: "CONFIG", config: state.config });
        } catch {
          // ignore
        }
      }
      return;
    }
    scope.__rbxWtShimInstalled = true;

    if (typeof scope.addEventListener === "function" && scope.window === scope) {
      scope.addEventListener("__rbxWtFixerConfigFromExt", (ev) => {
        try {
          const next = typeof ev.detail === "string" ? JSON.parse(ev.detail) : ev.detail;
          // Preserve sessionBypass only if user explicitly canceled prompt for this tab load.
          const keepBypass = state.config.sessionBypass && next && next.relayUrl === state.config.relayUrl;
          normalizeConfig({ ...next, sessionBypass: keepBypass });
          if (bc) {
            bc.postMessage({ type: "CONFIG", config: state.config });
          }
        } catch {
          // ignore
        }
      });
    }

    function shouldIntercept(rawUrl) {
      const cfg = state.config;
      if (!cfg.enabled || cfg.sessionBypass || !cfg.relayUrl) {
        return false;
      }
      let target;
      try {
        const base =
          cfg.__baseHref ||
          (scope.location && scope.location.href && !scope.location.href.startsWith("blob:")
            ? scope.location.href
            : "https://play.roblox.com/");
        target = new URL(String(rawUrl), base);
      } catch {
        return false;
      }
      if (target.protocol !== "https:") {
        return false;
      }
      // Never intercept connections aimed at the relay server itself.
      try {
        const relayOrigin = new URL(cfg.relayUrl).origin;
        if (target.origin === relayOrigin) {
          return false;
        }
      } catch {
        return false;
      }
      if (cfg.interceptMode === "all") {
        return true;
      }
      const host = target.hostname.toLowerCase();
      return (
        host === "roblox.com" ||
        host.endsWith(".roblox.com") ||
        host.endsWith(".robloxlabs.com") ||
        host.endsWith(".qdmux.roblox.net")
      );
    }

    function encodeFrameRaw(type, streamId, payload) {
      const p = payload ? toUint8(payload) : null;
      const plen = p ? p.byteLength : 0;
      const out = new Uint8Array(5 + plen);
      out[0] = type & 0xff;
      out[1] = (streamId >>> 24) & 0xff;
      out[2] = (streamId >>> 16) & 0xff;
      out[3] = (streamId >>> 8) & 0xff;
      out[4] = streamId & 0xff;
      if (plen > 0) {
        out.set(p, 5);
      }
      return out;
    }

    function encodeFrameLengthPrefixed(type, streamId, payload) {
      const raw = encodeFrameRaw(type, streamId, payload);
      const out = new Uint8Array(4 + raw.byteLength);
      const total = raw.byteLength;
      out[0] = (total >>> 24) & 0xff;
      out[1] = (total >>> 16) & 0xff;
      out[2] = (total >>> 8) & 0xff;
      out[3] = total & 0xff;
      out.set(raw, 4);
      return out;
    }

    function decodeFrameRaw(buf) {
      const u8 = buf instanceof Uint8Array ? buf : new Uint8Array(buf);
      if (u8.byteLength < 5) {
        throw new Error("RBXWT frame too short");
      }
      const type = u8[0];
      const streamId = ((u8[1] << 24) | (u8[2] << 16) | (u8[3] << 8) | u8[4]) >>> 0;
      const payload = u8.subarray(5);
      return { type, streamId, payload };
    }

    class FrameAccumulator {
      constructor() {
        this.buf = new Uint8Array(0);
      }
      push(chunk) {
        const u8 = toUint8(chunk);
        if (u8.byteLength === 0) return [];
        let buf;
        if (this.buf.byteLength === 0) {
          buf = u8;
        } else {
          buf = new Uint8Array(this.buf.byteLength + u8.byteLength);
          buf.set(this.buf, 0);
          buf.set(u8, this.buf.byteLength);
        }

        const frames = [];
        let offset = 0;
        while (buf.byteLength - offset >= 4) {
          const len =
            ((buf[offset] << 24) |
              (buf[offset + 1] << 16) |
              (buf[offset + 2] << 8) |
              buf[offset + 3]) >>>
            0;
          if (len < 5 || len > 1048576 + 5) {
            throw new Error("Invalid RBXWT HTTP stream frame length: " + len);
          }
          if (buf.byteLength - offset < 4 + len) {
            break;
          }
          frames.push(decodeFrameRaw(buf.subarray(offset + 4, offset + 4 + len)));
          offset += 4 + len;
        }
        if (offset === buf.byteLength) {
          this.buf = new Uint8Array(0);
        } else if (offset > 0) {
          this.buf = buf.slice(offset);
        } else if (buf === u8) {
          this.buf = u8.slice();
        } else {
          this.buf = buf;
        }
        return frames;
      }
    }

    function toUint8(data) {
      if (data instanceof Uint8Array) return data;
      if (data instanceof ArrayBuffer) return new Uint8Array(data);
      if (ArrayBuffer.isView(data)) {
        return new Uint8Array(data.buffer, data.byteOffset, data.byteLength);
      }
      if (typeof data === "string") return encoder.encode(data);
      throw new TypeError("Expected binary buffer or Uint8Array");
    }

    function bytesToBase64(bytes) {
      const u8 = toUint8(bytes);
      let bin = "";
      for (let i = 0; i < u8.byteLength; i++) {
        bin += String.fromCharCode(u8[i]);
      }
      return btoa(bin);
    }

    function encodeUint32(v) {
      const u = v >>> 0;
      return new Uint8Array([(u >>> 24) & 0xff, (u >>> 16) & 0xff, (u >>> 8) & 0xff, u & 0xff]);
    }

    function encodeClosePayload(code, reason) {
      const rb = reason ? encoder.encode(String(reason)) : new Uint8Array(0);
      const clipped = rb.byteLength > 1024 ? rb.subarray(0, 1024) : rb;
      const out = new Uint8Array(4 + clipped.byteLength);
      out.set(encodeUint32(code >>> 0), 0);
      out.set(clipped, 4);
      return out;
    }

    function decodeClosePayload(payload) {
      if (!payload || payload.byteLength === 0) {
        return { closeCode: 0, reason: "" };
      }
      if (payload.byteLength < 4) {
        return { closeCode: 0, reason: "" };
      }
      const closeCode =
        ((payload[0] << 24) | (payload[1] << 16) | (payload[2] << 8) | payload[3]) >>> 0;
      const reason = decoder.decode(payload.subarray(4));
      return { closeCode, reason };
    }

    function extractCertHashes(options) {
      const hashes = options && options.serverCertificateHashes;
      if (!Array.isArray(hashes) || hashes.length === 0) {
        return [];
      }
      const out = [];
      for (const item of hashes) {
        if (!item) continue;
        const alg = String(item.algorithm || "").toLowerCase();
        if (alg && alg !== "sha-256") continue;
        if (item.value) {
          out.push(bytesToBase64(item.value));
        }
      }
      return out;
    }

    class FakeWebTransportError extends Error {
      constructor(message, source = "session", streamErrorCode = null) {
        super(message || "WebTransport error");
        this.name = "WebTransportError";
        this.source = source;
        this.streamErrorCode = streamErrorCode;
      }
    }

    class WsLink {
      constructor(relayUrl, authToken) {
        this.relayUrl = relayUrl;
        this.authToken = authToken;
        this.ws = null;
        this.kind = "ws";
        this.framesSent = 0;
        this.framesReceived = 0;
        this.httpRequests = 0;
      }

      bufferedBytes() {
        return this.ws ? (this.ws.bufferedAmount || 0) : 0;
      }

      connect(openReq, onFrame, onUnexpectedClose) {
        const WS = scope.WebSocket || globalThis.WebSocket;
        if (typeof WS !== "function") {
          return Promise.reject(new FakeWebTransportError("WebSocket is unavailable", "session"));
        }
        return new Promise((resolve, reject) => {
          let settled = false;
          let handshakeSucceeded = false;
          let wsBase = this.relayUrl.replace(/^http:/i, "ws:").replace(/^https:/i, "wss:");
          if (this.authToken) {
            wsBase += `/v1/wt?token=${encodeURIComponent(this.authToken)}`;
          } else {
            wsBase += "/v1/wt";
          }

          let ws;
          try {
            ws = new WS(wsBase);
            ws.binaryType = "arraybuffer";
          } catch (err) {
            const initErr = new FakeWebTransportError(
              `WebSocket init failed: ${err && err.message ? err.message : err}`,
              "session"
            );
            initErr.__transportFallbackEligible = true;
            reject(initErr);
            return;
          }
          this.ws = ws;

          const timer = setTimeout(() => {
            if (!settled) {
              settled = true;
              try {
                ws.close();
              } catch {
                // ignore
              }
              const err = new FakeWebTransportError("Relay WebSocket handshake timed out", "session");
              err.__transportFallbackEligible = true;
              reject(err);
            }
          }, WS_CONNECT_TIMEOUT_MS);

          ws.onopen = () => {
            try {
              const raw = encodeFrameRaw(FRAME_OPEN, 0, encoder.encode(JSON.stringify(openReq)));
              ws.send(raw);
              this.httpRequests++;
              this.framesSent++;
            } catch (err) {
              if (!settled) {
                settled = true;
                clearTimeout(timer);
                const werr = new FakeWebTransportError(String(err), "session");
                werr.__transportFallbackEligible = true;
                reject(werr);
              }
            }
          };

          const handleBytes = (bytes) => {
            try {
              const frame = decodeFrameRaw(bytes);
              this.framesReceived++;
              if (!settled) {
                clearTimeout(timer);
                if (frame.type === FRAME_OPEN_OK) {
                  settled = true;
                  handshakeSucceeded = true;
                  let info = { maxDatagramSize: DEFAULT_MAX_DATAGRAM_SIZE };
                  try {
                    info = { ...info, ...JSON.parse(decoder.decode(frame.payload)) };
                  } catch {
                    // ignore
                  }
                  resolve(info);
                  return;
                }
                if (frame.type === FRAME_OPEN_ERR) {
                  settled = true;
                  let ep = { message: "Opening handshake failed.", source: "session", streamErrorCode: null };
                  try {
                    ep = { ...ep, ...JSON.parse(decoder.decode(frame.payload)) };
                  } catch {
                    // ignore
                  }
                  const err = new FakeWebTransportError(ep.message, ep.source || "session", ep.streamErrorCode ?? null);
                  if (ep.name) err.name = ep.name;
                  // Server explicitly rejected request (auth, SSRF, or upstream); do not retry via HTTP fallback.
                  err.__transportFallbackEligible = false;
                  reject(err);
                  return;
                }
              }
              onFrame(frame);
            } catch (err) {
              logDebug("WS message decode error", err);
            }
          };

          ws.onmessage = (ev) => {
            if (ev.data instanceof ArrayBuffer) {
              handleBytes(new Uint8Array(ev.data));
              return;
            }
            if (ev.data instanceof Uint8Array) {
              handleBytes(ev.data);
              return;
            }
            if (typeof Blob !== "undefined" && ev.data instanceof Blob) {
              ev.data
                .arrayBuffer()
                .then((buf) => handleBytes(new Uint8Array(buf)))
                .catch((err) => logDebug("WS Blob decode error", err));
            }
          };

          ws.onerror = () => {
            if (!settled) {
              settled = true;
              clearTimeout(timer);
              const err = new FakeWebTransportError("Relay WebSocket connection failed", "session");
              err.__transportFallbackEligible = true;
              reject(err);
            }
          };

          ws.onclose = () => {
            clearTimeout(timer);
            if (!settled) {
              settled = true;
              const err = new FakeWebTransportError("Relay WebSocket closed during handshake", "session");
              err.__transportFallbackEligible = true;
              reject(err);
              return;
            }
            if (handshakeSucceeded) {
              onUnexpectedClose();
            }
          };
        });
      }

      sendFrame(type, streamId, payload) {
        if (!this.ws || this.ws.readyState !== 1) return false;
        if (type === FRAME_DATAGRAM && this.bufferedBytes() > CONGESTION_BYTES_LIMIT) {
          return false;
        }
        try {
          this.ws.send(encodeFrameRaw(type, streamId, payload));
          this.framesSent++;
          return true;
        } catch {
          return false;
        }
      }

      close(closeCode, reason) {
        try {
          if (this.ws && this.ws.readyState === 1) {
            this.ws.send(encodeFrameRaw(FRAME_CLOSE, 0, encodeClosePayload(closeCode, reason)));
            this.framesSent++;
          }
        } catch {
          // ignore
        }
        try {
          if (this.ws && (this.ws.readyState === 0 || this.ws.readyState === 1)) {
            this.ws.close(1000, "closed");
          }
        } catch {
          // ignore
        }
      }
    }

    class HttpLink {
      constructor(relayUrl, authToken) {
        this.relayUrl = relayUrl;
        this.authToken = authToken;
        this.sid = "";
        this.abortCtrl = new AbortController();
        this.queue = [];
        this.queuedBytes = 0;
        this.flushTimer = null;
        this.inFlight = false;
        this.inFlightBytes = 0;
        this.consecutiveErrors = 0;
        this._onUnexpectedClose = null;
        this.closed = false;
        this.kind = "http";
        this.framesSent = 0;
        this.framesReceived = 0;
        this.httpRequests = 0;
      }

      bufferedBytes() {
        return this.queuedBytes + this.inFlightBytes;
      }

      tokenQuery(prefix) {
        if (!this.authToken) return "";
        return `${prefix}token=${encodeURIComponent(this.authToken)}`;
      }

      async connect(openReq, onFrame, onUnexpectedClose) {
        const fetchFn = scope.fetch || globalThis.fetch;
        if (typeof fetchFn !== "function") {
          throw new FakeWebTransportError("fetch is unavailable", "session");
        }
        const openUrl = `${this.relayUrl}/v1/wt/http/open${this.tokenQuery("?")}`;
        let resp;
        try {
          this.httpRequests++;
          resp = await fetchFn(openUrl, {
            method: "POST",
            mode: "cors",
            credentials: "omit",
            headers: { "Content-Type": "text/plain" },
            body: JSON.stringify(openReq),
            signal: this.abortCtrl.signal
          });
        } catch (err) {
          throw new FakeWebTransportError(`HTTPS relay request failed: ${err && err.message ? err.message : err}`, "session");
        }

        const text = await resp.text();
        let data = {};
        try {
          data = JSON.parse(text);
        } catch {
          // non-JSON
        }
        if (!resp.ok || !data.sessionId) {
          const err = new FakeWebTransportError(
            data.message || `HTTPS relay open failed (HTTP ${resp.status})`,
            data.source || "session",
            data.streamErrorCode ?? null
          );
          if (data.name) err.name = data.name;
          throw err;
        }

        this.sid = data.sessionId;
        const downUrl = `${this.relayUrl}/v1/wt/http/down?sid=${encodeURIComponent(this.sid)}${this.tokenQuery("&")}`;
        let downResp;
        try {
          this.httpRequests++;
          downResp = await fetchFn(downUrl, {
            method: "GET",
            mode: "cors",
            credentials: "omit",
            cache: "no-store",
            signal: this.abortCtrl.signal
          });
        } catch (err) {
          this.close(0, "down stream connect failed");
          throw new FakeWebTransportError(`HTTPS downstream connect failed: ${err}`, "session");
        }

        if (!downResp.ok || !downResp.body) {
          this.close(0, "down stream rejected");
          throw new FakeWebTransportError(`HTTPS downstream rejected (HTTP ${downResp.status})`, "session");
        }

        this._onUnexpectedClose = onUnexpectedClose;
        const reader = downResp.body.getReader();
        const acc = new FrameAccumulator();
        (async () => {
          try {
            while (!this.closed) {
              const { done, value } = await reader.read();
              if (done) break;
              const frames = acc.push(value);
              for (const f of frames) {
                this.framesReceived++;
                onFrame(f);
              }
            }
          } catch (err) {
            if (!this.closed) {
              logDebug("HTTP downstream read ended", err);
            }
          } finally {
            if (!this.closed) {
              this._triggerUnexpectedClose();
            }
          }
        })();

        return { maxDatagramSize: data.maxDatagramSize || DEFAULT_MAX_DATAGRAM_SIZE };
      }

      _triggerUnexpectedClose() {
        if (this.closed) return;
        this.closed = true;
        if (this.flushTimer) {
          clearTimeout(this.flushTimer);
          this.flushTimer = null;
        }
        this.queue = [];
        this.queuedBytes = 0;
        this.inFlightBytes = 0;
        try {
          this.abortCtrl.abort();
        } catch {
          // ignore
        }
        const cb = this._onUnexpectedClose;
        this._onUnexpectedClose = null;
        if (typeof cb === "function") {
          cb();
        }
      }

      sendFrame(type, streamId, payload) {
        if (this.closed || !this.sid) return false;
        if (type === FRAME_DATAGRAM && this.bufferedBytes() > CONGESTION_BYTES_LIMIT) {
          return false;
        }
        const encoded = encodeFrameLengthPrefixed(type, streamId, payload);
        this.queue.push(encoded);
        this.queuedBytes += encoded.byteLength;
        this.framesSent++;
        if (!this.inFlight) {
          if (this.queuedBytes >= HTTP_BATCH_MAX_BYTES) {
            if (this.flushTimer) {
              clearTimeout(this.flushTimer);
              this.flushTimer = null;
            }
            this._pumpUpload();
          } else if (!this.flushTimer) {
            this.flushTimer = setTimeout(() => {
              this.flushTimer = null;
              this._pumpUpload();
            }, HTTP_BATCH_DELAY_MS);
          }
        }
        return true;
      }

      async _pumpUpload() {
        if (this.closed || this.inFlight || this.queue.length === 0 || !this.sid) return;
        this.inFlight = true;
        const fetchFn = scope.fetch || globalThis.fetch;
        const upUrl = `${this.relayUrl}/v1/wt/http/up?sid=${encodeURIComponent(this.sid)}${this.tokenQuery("&")}`;

        try {
          while (!this.closed && this.queue.length > 0 && this.sid) {
            if (this.flushTimer) {
              clearTimeout(this.flushTimer);
              this.flushTimer = null;
            }
            let batchBytes = 0;
            let count = 0;
            while (count < this.queue.length) {
              const nextLen = this.queue[count].byteLength;
              if (count > 0 && batchBytes + nextLen > 262144) {
                break;
              }
              batchBytes += nextLen;
              count++;
            }
            const chunks = this.queue.splice(0, count);
            this.queuedBytes = Math.max(0, this.queuedBytes - batchBytes);

            let body;
            if (chunks.length === 1) {
              body = chunks[0];
            } else {
              body = new Uint8Array(batchBytes);
              let offset = 0;
              for (const c of chunks) {
                body.set(c, offset);
                offset += c.byteLength;
              }
            }
            this.inFlightBytes = body.byteLength;

            try {
              this.httpRequests++;
              const resp = await fetchFn(upUrl, {
                method: "POST",
                mode: "cors",
                credentials: "omit",
                headers: { "Content-Type": "text/plain" },
                body,
                signal: this.abortCtrl.signal
              });
              if (!resp || !resp.ok) {
                const status = resp ? resp.status : 0;
                if (status === 401 || status === 403 || status === 404) {
                  this._triggerUnexpectedClose();
                  return;
                }
                this.consecutiveErrors++;
                if (this.consecutiveErrors >= 5) {
                  this._triggerUnexpectedClose();
                  return;
                }
                await new Promise((r) => setTimeout(r, 50));
              } else {
                this.consecutiveErrors = 0;
              }
            } catch (err) {
              if (this.closed) return;
              logDebug("HTTP upstream post failed", err);
              this.consecutiveErrors++;
              if (this.consecutiveErrors >= 5) {
                this._triggerUnexpectedClose();
                return;
              }
              await new Promise((r) => setTimeout(r, 50));
            } finally {
              this.inFlightBytes = 0;
            }
          }
        } finally {
          this.inFlight = false;
          this.inFlightBytes = 0;
        }
      }

      close(closeCode, reason) {
        if (this.closed) return;
        this.closed = true;
        this._onUnexpectedClose = null;
        if (this.flushTimer) {
          clearTimeout(this.flushTimer);
          this.flushTimer = null;
        }
        this.queue = [];
        this.queuedBytes = 0;
        this.inFlightBytes = 0;

        const sid = this.sid;
        if (sid) {
          const fetchFn = scope.fetch || globalThis.fetch;
          const closeUrl = `${this.relayUrl}/v1/wt/http/close?sid=${encodeURIComponent(sid)}${this.tokenQuery("&")}`;
          try {
            this.httpRequests++;
            fetchFn(closeUrl, {
              method: "POST",
              mode: "cors",
              credentials: "omit",
              keepalive: true,
              headers: { "Content-Type": "text/plain" },
              body: JSON.stringify({ closeCode: closeCode >>> 0, reason: String(reason || "") })
            }).catch(() => {});
          } catch {
            // ignore
          }
        }
        try {
          this.abortCtrl.abort();
        } catch {
          // ignore
        }
      }
    }

    const OrigWebTransport = scope.WebTransport;

    class ProxyWebTransport {
      constructor(url, options) {
        const base =
          state.config.__baseHref ||
          (scope.location && scope.location.href && !scope.location.href.startsWith("blob:")
            ? scope.location.href
            : "https://play.roblox.com/");
        let parsedUrl;
        try {
          parsedUrl = new URL(String(url), base);
        } catch {
          throw new DOMException(`The URL '${url}' is invalid.`, "SyntaxError");
        }
        if (parsedUrl.protocol !== "https:") {
          throw new DOMException(`The URL's scheme must be 'https'.`, "SyntaxError");
        }

        if (!shouldIntercept(parsedUrl.href)) {
          if (typeof OrigWebTransport !== "function") {
            throw new FakeWebTransportError("Native WebTransport is unavailable and relay is not active", "session");
          }
          return new OrigWebTransport(parsedUrl.href, options);
        }

        const cfg = { ...state.config };
        this._url = parsedUrl.href;
        this._options = options || {};
        this._link = null;
        this._closedState = "open"; // "open" | "closing" | "closed"
        this._nextClientStreamId = 0; // even IDs: 0, 2, 4...
        this._outStreams = new Map();
        this._inStreams = new Map();
        this._pingTimer = null;
        this._statsTimer = null;
        this._pendingPings = new Map();
        this._maxDatagramSize = DEFAULT_MAX_DATAGRAM_SIZE;

        this._sessionId = "s_" + (++sessionSeq) + "_" + Math.random().toString(36).slice(2, 6);
        this._targetHost = parsedUrl.host;
        this._relayUrl = cfg.relayUrl;
        this._status = "connecting";
        this._activeTransport = "";
        this._lastError = "";
        this._streamsOpened = 0;
        this._finalFramesSent = 0;
        this._finalFramesReceived = 0;
        this._finalHttpRequests = 0;

        this._stats = {
          lastRtt: 0,
          smoothedRtt: 0,
          minRtt: 0,
          rttVariation: 0,
          estimatedSendRate: null,
          packetsSent: 0,
          bytesSent: 0,
          bytesSentOverhead: 0,
          packetsReceived: 0,
          bytesReceived: 0,
          packetsLost: 0,
          bytesLost: 0,
          datagrams: {
            droppedIncoming: 0,
            expiredIncoming: 0,
            expiredOutgoing: 0,
            lostOutgoing: 0
          }
        };

        this.ready = new Promise((res, rej) => {
          this._resolveReady = res;
          this._rejectReady = rej;
        });
        this.closed = new Promise((res, rej) => {
          this._resolveClosed = res;
          this._rejectClosed = rej;
        });

        this._inUniController = null;
        this.incomingUnidirectionalStreams = new ReadableStream({
          start: (ctrl) => {
            this._inUniController = ctrl;
          }
        });

        this._inBidiController = null;
        this.incomingBidirectionalStreams = new ReadableStream({
          start: (ctrl) => {
            this._inBidiController = ctrl;
          }
        });

        this._dgramReadController = null;
        const dgramReadable = new ReadableStream(
          {
            start: (ctrl) => {
              this._dgramReadController = ctrl;
            }
          },
          { highWaterMark: DGRAM_INCOMING_HWM }
        );

        const makeDatagramWritable = () =>
          new WritableStream({
            write: async (chunk) => {
              if (this._closedState !== "open" || !this._link) {
                this._stats.datagrams.lostOutgoing++;
                throw new FakeWebTransportError("WebTransport session is not open", "session");
              }
              const bytes = toUint8(chunk);
              if (bytes.byteLength > this._maxDatagramSize) {
                this._stats.datagrams.lostOutgoing++;
                this._stats.packetsLost++;
                this._stats.bytesLost += bytes.byteLength;
                return;
              }
              const ok = this._link.sendFrame(FRAME_DATAGRAM, 0, bytes);
              if (!ok) {
                if (this._closedState !== "open" || !this._link) {
                  this._stats.datagrams.lostOutgoing++;
                  throw new FakeWebTransportError("WebTransport session is not open", "session");
                }
                this._stats.datagrams.lostOutgoing++;
                this._stats.packetsLost++;
                this._stats.bytesLost += bytes.byteLength;
                return;
              }
              this._stats.packetsSent++;
              this._stats.bytesSent += bytes.byteLength;
            }
          });

        const selfWT = this;
        this.datagrams = {
          get maxDatagramSize() {
            return selfWT._maxDatagramSize;
          },
          readable: dgramReadable,
          writable: makeDatagramWritable(),
          createWritable: () => makeDatagramWritable()
        };

        this._startConnection(cfg);
      }

      async _startConnection(cfg) {
        this._emitStats();

        const origin =
          (scope.location && scope.location.origin && scope.location.origin !== "null"
            ? scope.location.origin
            : "") || "https://play.roblox.com";

        const openReq = {
          url: this._url,
          origin,
          token: cfg.authToken || "",
          serverCertificateHashes: extractCertHashes(this._options),
          allowPooling: Boolean(this._options.allowPooling),
          requireUnreliable: Boolean(this._options.requireUnreliable)
        };

        emitTelemetry("info", "wt_intercept", `Intercepted ${this._url} (mode=${cfg.transportMode})`);
        logDebug("Opening relayed WebTransport:", this._url, "via", cfg.relayUrl, "mode=", cfg.transportMode);

        const modes =
          cfg.transportMode === "ws"
            ? ["ws"]
            : cfg.transportMode === "http"
              ? ["http"]
              : ["ws", "http"];

        let lastErr = null;
        for (let i = 0; i < modes.length; i++) {
          if (this._closedState !== "open") {
            return;
          }
          const mode = modes[i];
          const link = mode === "ws"
            ? new WsLink(cfg.relayUrl, cfg.authToken)
            : new HttpLink(cfg.relayUrl, cfg.authToken);

          try {
            const info = await link.connect(
              openReq,
              (frame) => this._handleFrame(frame),
              () => {
                if (this._link === link) {
                  this._handleUnexpectedLinkDrop();
                }
              }
            );
            if (this._closedState !== "open") {
              link.close(0, "");
              return;
            }
            this._link = link;
            this._maxDatagramSize = info.maxDatagramSize || DEFAULT_MAX_DATAGRAM_SIZE;
            this._status = "active";
            this._activeTransport = mode;
            this._lastError = "";
            this._startPingLoop();
            this._startStatsLoop();
            this._emitStats();
            emitTelemetry("info", "wt_ready", `Connected via ${mode.toUpperCase()} (${cfg.relayUrl})`);
            this._resolveReady();
            return;
          } catch (err) {
            lastErr = err;
            const canFallback =
              mode === "ws" &&
              modes.length > 1 &&
              err &&
              err.__transportFallbackEligible !== false;
            if (canFallback) {
              emitTelemetry("warn", "wt_fallback", `WSS handshake failed (${err.message}); retrying Pure HTTPS fallback`);
              logDebug("WSS failed, falling back to Pure HTTPS:", err.message);
              continue;
            }
            break;
          }
        }

        if (this._closedState === "open") {
          this._closedState = "closed";
          const finalErr = lastErr instanceof Error
            ? lastErr
            : new FakeWebTransportError(String(lastErr || "Opening handshake failed."), "session");
          this._status = "error";
          this._lastError = finalErr.message;
          this._emitStats();
          emitTelemetry("error", "wt_error", finalErr.message);
          this._rejectReady(finalErr);
          this._rejectClosed(finalErr);
          this._cleanupStreams(finalErr);
        }
      }

      _startPingLoop() {
        const sendPing = () => {
          if (this._closedState !== "open" || !this._link) return;
          const id = (Date.now() >>> 0);
          this._pendingPings.set(id, performance.now());
          if (this._pendingPings.size > 16) {
            const oldestKey = this._pendingPings.keys().next().value;
            this._pendingPings.delete(oldestKey);
          }
          const buf = new Uint8Array(8);
          buf[4] = (id >>> 24) & 0xff;
          buf[5] = (id >>> 16) & 0xff;
          buf[6] = (id >>> 8) & 0xff;
          buf[7] = id & 0xff;
          this._link.sendFrame(FRAME_PING, 0, buf);
        };
        this._pingTimer = setInterval(sendPing, 2000);
        if (this._pingTimer && typeof this._pingTimer.unref === "function") {
          this._pingTimer.unref();
        }
        sendPing();
      }

      _startStatsLoop() {
        if (this._statsTimer) {
          clearInterval(this._statsTimer);
        }
        this._statsTimer = setInterval(() => this._emitStats(), STATS_INTERVAL_MS);
        if (this._statsTimer && typeof this._statsTimer.unref === "function") {
          this._statsTimer.unref();
        }
      }

      _emitStats() {
        const link = this._link;
        publishStats({
          type: "STATS",
          tabId: state.config.__tabId || "",
          sessionId: this._sessionId,
          status: this._status,
          transport: this._activeTransport,
          relayUrl: this._relayUrl,
          targetHost: this._targetHost,
          ts: Date.now(),
          lastRtt: this._stats.lastRtt,
          smoothedRtt: this._stats.smoothedRtt,
          minRtt: this._stats.minRtt,
          rttVariation: this._stats.rttVariation,
          bytesSent: this._stats.bytesSent,
          bytesReceived: this._stats.bytesReceived,
          packetsSent: this._stats.packetsSent,
          packetsReceived: this._stats.packetsReceived,
          framesSent: link ? link.framesSent : this._finalFramesSent,
          framesReceived: link ? link.framesReceived : this._finalFramesReceived,
          httpRequests: link ? link.httpRequests : this._finalHttpRequests,
          streamsOpened: this._streamsOpened,
          droppedOutgoing: this._stats.datagrams.lostOutgoing,
          droppedIncoming: this._stats.datagrams.droppedIncoming,
          error: this._lastError
        });
      }

      _handleFrame(frame) {
        if (this._closedState === "closed") return;
        switch (frame.type) {
          case FRAME_PONG: {
            if (frame.payload && frame.payload.byteLength >= 8) {
              const p = frame.payload;
              const id = ((p[4] << 24) | (p[5] << 16) | (p[6] << 8) | p[7]) >>> 0;
              const sentAt = this._pendingPings.get(id);
              if (sentAt !== undefined) {
                this._pendingPings.delete(id);
                const rtt = Math.max(0.1, performance.now() - sentAt);
                this._stats.lastRtt = rtt;
                const prev = this._stats.smoothedRtt;
                this._stats.smoothedRtt = prev === 0 ? rtt : prev * 0.8 + rtt * 0.2;
                this._stats.rttVariation = Math.abs(rtt - this._stats.smoothedRtt);
                if (this._stats.minRtt === 0 || rtt < this._stats.minRtt) {
                  this._stats.minRtt = rtt;
                }
              }
            }
            return;
          }
          case FRAME_DATAGRAM: {
            const ctrl = this._dgramReadController;
            if (!ctrl || (typeof ctrl.desiredSize === "number" && ctrl.desiredSize <= 0)) {
              this._stats.datagrams.droppedIncoming++;
              return;
            }
            const copy = new Uint8Array(frame.payload);
            this._stats.packetsReceived++;
            this._stats.bytesReceived += copy.byteLength;
            try {
              ctrl.enqueue(copy);
            } catch {
              this._stats.datagrams.droppedIncoming++;
            }
            return;
          }
          case FRAME_STREAM_OPEN: {
            this._streamsOpened++;
            const kind = frame.payload && frame.payload.byteLength > 0 ? frame.payload[0] : STREAM_KIND_UNI;
            const streamId = frame.streamId;
            let readCtrl = null;
            const readable = new ReadableStream({
              start: (c) => {
                readCtrl = c;
              },
              cancel: () => {
                this._inStreams.delete(streamId);
                this._link?.sendFrame(FRAME_STREAM_STOP_SENDING, streamId, encodeUint32(0));
              }
            });
            this._inStreams.set(streamId, { controller: readCtrl, closed: false });
            if (kind === STREAM_KIND_BIDI) {
              this._outStreams.set(streamId, { open: true, stopped: false, stopCode: 0, controller: null });
              const writable = this._makeOutStreamWritable(streamId);
              try {
                this._inBidiController?.enqueue({ readable, writable });
              } catch {
                // ignore
              }
            } else {
              try {
                this._inUniController?.enqueue(readable);
              } catch {
                // ignore
              }
            }
            return;
          }
          case FRAME_STREAM_DATA: {
            const rec = this._inStreams.get(frame.streamId);
            if (rec && !rec.closed) {
              const copy = new Uint8Array(frame.payload);
              this._stats.bytesReceived += copy.byteLength;
              try {
                rec.controller.enqueue(copy);
              } catch {
                // ignore
              }
            }
            return;
          }
          case FRAME_STREAM_FIN: {
            const rec = this._inStreams.get(frame.streamId);
            if (rec && !rec.closed) {
              rec.closed = true;
              this._inStreams.delete(frame.streamId);
              try {
                rec.controller.close();
              } catch {
                // ignore
              }
            }
            return;
          }
          case FRAME_STREAM_RESET: {
            const rec = this._inStreams.get(frame.streamId);
            const code =
              frame.payload && frame.payload.byteLength >= 4
                ? ((frame.payload[0] << 24) | (frame.payload[1] << 16) | (frame.payload[2] << 8) | frame.payload[3]) >>> 0
                : 0;
            if (rec && !rec.closed) {
              rec.closed = true;
              this._inStreams.delete(frame.streamId);
              try {
                rec.controller.error(new FakeWebTransportError("Stream reset by peer", "stream", code));
              } catch {
                // ignore
              }
            }
            return;
          }
          case FRAME_STREAM_STOP_SENDING: {
            const code =
              frame.payload && frame.payload.byteLength >= 4
                ? ((frame.payload[0] << 24) | (frame.payload[1] << 16) | (frame.payload[2] << 8) | frame.payload[3]) >>> 0
                : 0;
            const out = this._outStreams.get(frame.streamId);
            if (out) {
              this._outStreams.delete(frame.streamId);
              out.open = false;
              out.stopped = true;
              out.stopCode = code;
              if (out.controller) {
                try {
                  out.controller.error(new FakeWebTransportError("Stream stopped by peer", "stream", code));
                } catch {
                  // ignore
                }
              }
            }
            return;
          }
          case FRAME_CLOSE: {
            const info = decodeClosePayload(frame.payload);
            this._finishClean(info.closeCode, info.reason);
            return;
          }
          case FRAME_OPEN_ERR: {
            let ep = { message: "WebTransport session error", source: "session", streamErrorCode: null };
            try {
              ep = { ...ep, ...JSON.parse(decoder.decode(frame.payload)) };
            } catch {
              // ignore
            }
            const err = new FakeWebTransportError(ep.message, ep.source || "session", ep.streamErrorCode ?? null);
            this._finishError(err);
          }
        }
      }

      _handleUnexpectedLinkDrop() {
        if (this._closedState === "closed") return;
        this._finishError(new FakeWebTransportError("Relay connection closed unexpectedly", "session"));
      }

      _finishClean(closeCode, reason) {
        if (this._closedState === "closed") return;
        this._closedState = "closed";
        this._status = "closed";
        this._lastError = "";
        this._stopTimersAndLink(closeCode, reason, false);
        this._emitStats();
        emitTelemetry("info", "wt_closed", `Closed cleanly (code=${closeCode}, reason=${reason || ""})`);
        this._resolveClosed({ closeCode: closeCode >>> 0, reason: String(reason || "") });
        this._cleanupStreams(null);
      }

      _finishError(err) {
        if (this._closedState === "closed") return;
        this._closedState = "closed";
        this._status = "error";
        this._lastError = err && err.message ? err.message : "Connection error";
        this._stopTimersAndLink(0, "", false);
        this._emitStats();
        this._rejectReady(err);
        this._rejectClosed(err);
        this._cleanupStreams(err);
      }

      _stopTimersAndLink(closeCode, reason, sendCloseFrame) {
        if (this._pingTimer) {
          clearInterval(this._pingTimer);
          this._pingTimer = null;
        }
        if (this._statsTimer) {
          clearInterval(this._statsTimer);
          this._statsTimer = null;
        }
        if (this._link) {
          const link = this._link;
          if (sendCloseFrame) {
            link.close(closeCode, reason);
          } else {
            try {
              if (link.kind === "http") link.abortCtrl.abort();
              else if (link.ws && link.ws.readyState <= 1) link.ws.close(1000, "closed");
            } catch {
              // ignore
            }
          }
          this._finalFramesSent = link.framesSent || 0;
          this._finalFramesReceived = link.framesReceived || 0;
          this._finalHttpRequests = link.httpRequests || 0;
          this._link = null;
        }
      }

      _cleanupStreams(err) {
        for (const [, rec] of this._inStreams) {
          if (!rec.closed) {
            rec.closed = true;
            try {
              if (err) rec.controller.error(err);
              else rec.controller.close();
            } catch {
              // ignore
            }
          }
        }
        this._inStreams.clear();
        this._outStreams.clear();
        try {
          if (err) {
            this._dgramReadController?.error(err);
            this._inUniController?.error(err);
            this._inBidiController?.error(err);
          } else {
            this._dgramReadController?.close();
            this._inUniController?.close();
            this._inBidiController?.close();
          }
        } catch {
          // ignore
        }
      }

      _makeOutStreamWritable(streamId) {
        return new WritableStream({
          start: (ctrl) => {
            const st = this._outStreams.get(streamId);
            if (st) st.controller = ctrl;
          },
          write: async (chunk) => {
            const st = this._outStreams.get(streamId);
            if (this._closedState !== "open" || !this._link || !st || !st.open) {
              throw new FakeWebTransportError("Stream is closed or stopped", "stream", st ? st.stopCode || 0 : 0);
            }
            const u8 = toUint8(chunk);
            for (let off = 0; off < u8.byteLength; off += MAX_STREAM_CHUNK) {
              while (
                this._closedState === "open" &&
                this._link &&
                st.open &&
                typeof this._link.bufferedBytes === "function" &&
                this._link.bufferedBytes() > STREAM_BACKPRESSURE_LIMIT
              ) {
                await new Promise((r) => setTimeout(r, 5));
              }
              if (this._closedState !== "open" || !this._link || !st.open) {
                throw new FakeWebTransportError("Stream is closed or stopped", "stream", st.stopCode || 0);
              }
              const slice = u8.subarray(off, Math.min(u8.byteLength, off + MAX_STREAM_CHUNK));
              const ok = this._link.sendFrame(FRAME_STREAM_DATA, streamId, slice);
              if (!ok) {
                throw new FakeWebTransportError("Stream write failed", "stream", st.stopCode || 0);
              }
              this._stats.bytesSent += slice.byteLength;
            }
          },
          close: async () => {
            const st = this._outStreams.get(streamId);
            this._outStreams.delete(streamId);
            if (st && st.open) {
              st.open = false;
              this._link?.sendFrame(FRAME_STREAM_FIN, streamId, null);
            }
          },
          abort: async () => {
            const st = this._outStreams.get(streamId);
            this._outStreams.delete(streamId);
            if (st && st.open) {
              st.open = false;
              this._link?.sendFrame(FRAME_STREAM_RESET, streamId, encodeUint32(0));
            }
          }
        });
      }

      async createUnidirectionalStream() {
        await this.ready;
        if (this._closedState !== "open" || !this._link) {
          throw new FakeWebTransportError("WebTransport session is closed", "session");
        }
        const id = this._nextClientStreamId;
        this._nextClientStreamId += 2;
        this._streamsOpened++;
        this._outStreams.set(id, { open: true, stopped: false, stopCode: 0, controller: null });
        this._link.sendFrame(FRAME_STREAM_OPEN, id, new Uint8Array([STREAM_KIND_UNI]));
        return this._makeOutStreamWritable(id);
      }

      async createBidirectionalStream() {
        await this.ready;
        if (this._closedState !== "open" || !this._link) {
          throw new FakeWebTransportError("WebTransport session is closed", "session");
        }
        const id = this._nextClientStreamId;
        this._nextClientStreamId += 2;
        this._streamsOpened++;
        let readCtrl = null;
        const readable = new ReadableStream({
          start: (c) => {
            readCtrl = c;
          },
          cancel: () => {
            this._inStreams.delete(id);
            this._link?.sendFrame(FRAME_STREAM_STOP_SENDING, id, encodeUint32(0));
          }
        });
        this._inStreams.set(id, { controller: readCtrl, closed: false });
        this._outStreams.set(id, { open: true, stopped: false, stopCode: 0, controller: null });
        this._link.sendFrame(FRAME_STREAM_OPEN, id, new Uint8Array([STREAM_KIND_BIDI]));
        return {
          readable,
          writable: this._makeOutStreamWritable(id)
        };
      }

      close(closeInfo) {
        if (this._closedState !== "open") return;
        const closeCode = closeInfo && typeof closeInfo.closeCode === "number" ? closeInfo.closeCode >>> 0 : 0;
        const reason = closeInfo && typeof closeInfo.reason === "string" ? closeInfo.reason : "";
        const hadLink = Boolean(this._link);
        this._closedState = "closed";
        this._status = "closed";
        this._lastError = "";
        this._stopTimersAndLink(closeCode, reason, true);
        this._emitStats();
        if (!hadLink) {
          this._rejectReady(new FakeWebTransportError("WebTransport closed before ready", "session"));
        }
        this._resolveClosed({ closeCode, reason });
        this._cleanupStreams(null);
      }

      async getStats() {
        return {
          ...this._stats,
          datagrams: { ...this._stats.datagrams }
        };
      }
    }

    scope.WebTransport = ProxyWebTransport;
    if (typeof scope.WebTransportError !== "function") {
      scope.WebTransportError = FakeWebTransportError;
    }

    // Wrap Worker so Emscripten pthreads and Roblox stub.js workers also receive the WebTransport shim.
    const OrigWorker = scope.Worker;
    if (typeof OrigWorker === "function") {
      const BlobCtor = scope.Blob || globalThis.Blob;
      const URLCtor = scope.URL || globalThis.URL;

      function WrappedWorker(scriptURL, options) {
        const raw = String(scriptURL);
        if (raw.startsWith("data:") || !state.config.enabled || state.config.sessionBypass) {
          return new OrigWorker(scriptURL, options);
        }

        const base =
          state.config.__baseHref ||
          (scope.location && scope.location.href && !scope.location.href.startsWith("blob:")
            ? scope.location.href
            : "https://play.roblox.com/");
        let absUrl;
        try {
          absUrl = new URL(raw, base);
        } catch {
          return new OrigWorker(scriptURL, options);
        }

        let targetScript = absUrl.href;
        // Roblox stub.js reads self.location.search.get("src"), which is empty inside a Blob Worker!
        // Extract src, verify against Roblox's CDN allowlist, and load it directly after installing our shim.
        if (absUrl.pathname.endsWith("/stub.js") && absUrl.searchParams.has("src")) {
          const srcParam = absUrl.searchParams.get("src");
          const candidate = new URL(srcParam, absUrl.href).href;
          if (!ALLOWED_ENGINE_PREFIXES.some((prefix) => candidate.startsWith(prefix))) {
            throw new Error(`[RbxWTFixer] Refusing untrusted engine script from ${candidate}`);
          }
          targetScript = candidate;
        }

        const isModule = options && options.type === "module";
        const cfgSnap = {
          ...state.config,
          __baseHref: base
        };
        const loaderExpr = isModule
          ? `import ${JSON.stringify(targetScript)};`
          : `importScripts(${JSON.stringify(targetScript)});`;
        const bootstrap = `(${installShim.toString()})(self, ${JSON.stringify(cfgSnap)});\n${loaderExpr}\n`;

        const blob = new BlobCtor([bootstrap], { type: "text/javascript" });
        const blobUrl = URLCtor.createObjectURL(blob);
        const worker = new OrigWorker(blobUrl, options);
        const revokeTimer = setTimeout(() => {
          try {
            URLCtor.revokeObjectURL(blobUrl);
          } catch {
            // ignore
          }
        }, 30000);
        if (revokeTimer && typeof revokeTimer.unref === "function") {
          revokeTimer.unref();
        }
        return worker;
      }

      WrappedWorker.prototype = OrigWorker.prototype;
      scope.Worker = WrappedWorker;
    }
  }

  globalThis.__rbxWtParseRelayInput = parseRelayInput;
  globalThis.__rbxWtInstallShim = installShim;
})();
