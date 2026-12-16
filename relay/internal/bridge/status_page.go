package bridge

import (
	"crypto/subtle"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func (h *Handler) handleStatusPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	uptime := time.Since(h.startTime).Truncate(time.Second)
	sessions := h.activeSessions.Load()

	// Determine public base URL safely.
	baseURL := h.cfg.PublicURL
	if baseURL == "" && r.Host != "" {
		scheme := "https"
		if fp := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))); fp == "http" || fp == "https" {
			scheme = fp
		} else if r.TLS == nil && (strings.HasPrefix(r.Host, "localhost:") || strings.HasPrefix(r.Host, "127.0.0.1:")) {
			scheme = "http"
		}
		baseURL = scheme + "://" + r.Host
	}

	// Never leak AuthToken to unauthenticated visitors!
	// Only embed ?token=... in the copyable link if auth is disabled or the request presented the valid token.
	authEnabled := h.cfg.AuthToken != ""
	qToken := r.URL.Query().Get("token")
	tokenMatched := authEnabled && qToken != "" && subtle.ConstantTimeCompare([]byte(qToken), []byte(h.cfg.AuthToken)) == 1

	copyLink := baseURL
	tokenNotice := `<span class="badge badge-ok">Public Relay (No Token Required)</span>`
	if authEnabled {
		if tokenMatched {
			if baseURL != "" {
				copyLink = baseURL + "/?token=" + url.QueryEscape(h.cfg.AuthToken)
			}
			tokenNotice = `<span class="badge badge-ok">Authenticated Link Ready</span>`
		} else {
			tokenNotice = `<span class="badge badge-warn">Token Required &mdash; Check Terminal Output</span>`
		}
	}

	escapedCopyLink := html.EscapeString(copyLink)
	escapedSuffixes := html.EscapeString(strings.Join(h.cfg.AllowedHostSuffixes, ", "))

	page := fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Roblox Web Client HTTPS Relay</title>
<style>
  :root {
    color-scheme: dark;
    --bg: #0b0f17;
    --card: #131a26;
    --border: #243045;
    --text: #e6edf7;
    --muted: #93a4bd;
    --accent: #3b82f6;
    --accent-hover: #2563eb;
    --ok: #10b981;
    --warn: #f59e0b;
  }
  * { box-sizing: border-box; }
  body {
    margin: 0;
    min-height: 100vh;
    font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
    background: radial-gradient(circle at top right, #182338, var(--bg) 55%%);
    color: var(--text);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 24px;
  }
  .card {
    width: 100%%;
    max-width: 680px;
    background: var(--card);
    border: 1px solid var(--border);
    border-radius: 16px;
    padding: 28px;
    box-shadow: 0 20px 50px rgba(0, 0, 0, 0.45);
  }
  .header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
    margin-bottom: 20px;
  }
  h1 {
    font-size: 20px;
    margin: 0;
    font-weight: 700;
  }
  .badge {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 5px 11px;
    border-radius: 999px;
    font-size: 12px;
    font-weight: 600;
  }
  .badge-ok { background: rgba(16, 185, 129, 0.16); color: #34d399; border: 1px solid rgba(16, 185, 129, 0.35); }
  .badge-warn { background: rgba(245, 158, 11, 0.16); color: #fbbf24; border: 1px solid rgba(245, 158, 11, 0.35); }
  .grid {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 12px;
    margin-bottom: 22px;
  }
  .stat {
    background: rgba(255, 255, 255, 0.03);
    border: 1px solid var(--border);
    border-radius: 10px;
    padding: 12px;
  }
  .stat-label { font-size: 11px; text-transform: uppercase; letter-spacing: 0.06em; color: var(--muted); }
  .stat-val { font-size: 18px; font-weight: 700; margin-top: 4px; }
  .copy-box {
    display: flex;
    gap: 10px;
    margin: 10px 0 20px;
  }
  input[type="text"] {
    flex: 1;
    min-width: 0;
    background: #090d14;
    border: 1px solid var(--border);
    border-radius: 10px;
    color: var(--text);
    padding: 12px 14px;
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 13px;
  }
  button {
    background: var(--accent);
    color: #fff;
    border: none;
    border-radius: 10px;
    padding: 0 18px;
    font-weight: 600;
    font-size: 14px;
    cursor: pointer;
    white-space: nowrap;
  }
  button:hover { background: var(--accent-hover); }
  .steps {
    background: rgba(59, 130, 246, 0.08);
    border: 1px solid rgba(59, 130, 246, 0.25);
    border-radius: 12px;
    padding: 16px 18px;
    font-size: 14px;
    line-height: 1.6;
  }
  .steps ol { margin: 8px 0 0; padding-left: 20px; }
  .meta {
    margin-top: 16px;
    font-size: 12px;
    color: var(--muted);
    display: flex;
    justify-content: space-between;
    flex-wrap: wrap;
    gap: 8px;
  }
</style>
</head>
<body>
  <main class="card">
    <div class="header">
      <div>
        <h1>Roblox Web Client HTTPS Relay</h1>
        <div style="margin-top:6px;">%s</div>
      </div>
      <span id="health-pill" class="badge badge-ok">Relay Online (v%s)</span>
    </div>

    <div class="grid">
      <div class="stat">
        <div class="stat-label">Active Sessions</div>
        <div class="stat-val" id="stat-sessions">%d</div>
      </div>
      <div class="stat">
        <div class="stat-label">Uptime</div>
        <div class="stat-val">%s</div>
      </div>
      <div class="stat">
        <div class="stat-label">Health Probe</div>
        <div class="stat-val" id="stat-rtt">Checking...</div>
      </div>
    </div>

    <label for="relay-url" style="font-size:13px;color:var(--muted);font-weight:600;">Relay Link to Paste into Roblox Prompt</label>
    <div class="copy-box">
      <input id="relay-url" type="text" readonly value="%s" />
      <button id="copy-btn" type="button">Copy Relay Link</button>
    </div>

    <div class="steps">
      <strong>How to connect:</strong>
      <ol>
        <li>Click <strong>Copy Relay Link</strong> above (opening this page also unlocked GitHub Codespaces port access for your browser).</li>
        <li>Open your Roblox experience at <code>https://play.roblox.com/games/start?placeId=...</code> with the Chrome extension installed.</li>
        <li>Paste this link into the prompt when Roblox starts &mdash; traffic tunnels over standard TCP HTTPS (port 443).</li>
      </ol>
    </div>

    <div class="meta">
      <span>Allowed Targets: <code>%s</code></span>
      <span>Transports: WSS (<code>/v1/wt</code>) + Pure HTTPS (<code>/v1/wt/http/*</code>)</span>
    </div>
  </main>

  <script>
    (function () {
      var input = document.getElementById("relay-url");
      if (!input.value) {
        input.value = window.location.origin + (window.location.search || "");
      }
      var btn = document.getElementById("copy-btn");
      btn.addEventListener("click", function () {
        input.select();
        if (navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(input.value).then(function () {
            btn.textContent = "Copied!";
            setTimeout(function () { btn.textContent = "Copy Relay Link"; }, 1800);
          });
        } else {
          document.execCommand("copy");
          btn.textContent = "Copied!";
          setTimeout(function () { btn.textContent = "Copy Relay Link"; }, 1800);
        }
      });

      var t0 = performance.now();
      fetch("/health")
        .then(function (r) { return r.json(); })
        .then(function (d) {
          var rtt = Math.max(1, Math.round(performance.now() - t0));
          document.getElementById("stat-rtt").textContent = d.ok ? (rtt + " ms") : "Error";
          if (typeof d.activeSessions === "number") {
            document.getElementById("stat-sessions").textContent = String(d.activeSessions);
          }
        })
        .catch(function () {
          document.getElementById("stat-rtt").textContent = "Offline";
        });
    })();
  </script>
</body>
</html>`,
		tokenNotice,
		html.EscapeString(Version),
		sessions,
		html.EscapeString(uptime.String()),
		escapedCopyLink,
		escapedSuffixes,
	)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(page))
}
