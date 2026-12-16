# Roblox Web Client Connection Fixer

Play the official Roblox Web Client (`https://play.roblox.com`) on networks whose firewall blocks **QUIC / UDP** or non-443 tunnel ports (which causes `net::ERR_TUNNEL_CONNECTION_FAILED` and Roblox error codes `279` / `256`).

This repository includes:
1. **A Manifest V3 Chrome Extension** ([`extension/`](extension/)) that overrides `WebTransport` (including `serverCertificateHashes` certificate pinning) and Emscripten pthread `Worker`s so all Roblox game traffic travels over **standard TCP HTTPS (port 443)**.
2. **A Lightweight Go Relay Server** ([`relay/`](relay/)) designed to launch with one command inside a **GitHub Codespace** (or Docker / VPS), dialing Roblox's `*.qdmux.roblox.com` QUIC/HTTP3 servers on your behalf.

---

## How It Works

```text
Chrome (play.roblox.com)
  │  WebTransport + serverCertificateHashes (main window & pthread Workers)
  ▼
Chrome Extension Shim (TCP :443)
  │  Primary:  WSS binary frames   (wss://<your-relay>/v1/wt)
  │  Fallback: Pure HTTPS streams  (https://<your-relay>/v1/wt/http/*)
  ▼
Go Relay Server (GitHub Codespace / VPS / Docker)
  │  SSRF & *.qdmux.roblox.com allowlist + SHA-256 cert pinning
  │  Chromium-exact HTTP/3 WebTransport draft-02 client
  ▼
Roblox Game Server (*.qdmux.roblox.com:<port>)
```

---

## Quick Start (GitHub Codespaces — No Server Setup Needed)

### 1. Start Your Relay in a GitHub Codespace
1. **Fork** this repository to your GitHub account.
2. On your forked repo, click **Code → Codespaces → Create codespace on main**.
3. Wait for the Codespace container to finish setting up, then run in the terminal:
   ```bash
   ./start-relay.sh
   ```
   *(Optional: run `./start-relay.sh --auth` to require a shared secret token in your link.)*
4. The script automatically sets port `8080` visibility to **Public** and prints a link like:
   ```text
   https://<your-codespace>-8080.app.github.dev
   ```
5. **Open that link in Chrome once** — this dismisses GitHub Codespaces' one-time preview page and opens the relay status dashboard where you can click **Copy Relay Link**.

> **Note:** If automatic port visibility fails, open the **PORTS** tab in VS Code → right-click port `8080` → **Port Visibility → Public**.

### 2. Install the Chrome Extension
1. Download the repository to your computer (on GitHub, click **Code → Download ZIP** and unzip it, or `git clone` it).
2. Open `chrome://extensions` in Chrome.
3. Turn on **Developer mode** (top-right toggle).
4. Click **Load unpacked** and select the [`extension/`](extension/) folder inside the unzipped repository.

### 3. Play Roblox Over Standard HTTPS
1. Open `https://play.roblox.com/games/start?placeId=...` (or click **Play in browser** on any Roblox game).
2. A prompt appears asking for your Relay Server Link — **paste the link you copied** and click **OK**.
   - Your link (and optional `?token=...`) is saved automatically for future sessions.
   - Leave the prompt blank or click **Cancel** anytime to connect directly without the relay for that page load.

---

## Extension Controls (Popup)

Click the extension icon in Chrome's toolbar to configure or inspect live traffic:
- **Enable Connection Fixer**: Toggle interception and `play.roblox.com` CSP relaxation on or off.
- **Prompt for Relay Link on Roblox Load**: Toggle the startup `prompt()` dialog (keep off once your link is saved, or leave on to swap links easily).
- **Show In-Game Status Overlay**: Toggle the floating in-game HUD on `play.roblox.com` displaying active proxy state (`PROXY ACTIVE` / `WSS` / `HTTPS`), live ping/jitter, proxied requests, traffic transferred, and live throughput (draggable & collapsible).
- **Relay Server Link & Auth Token**: Paste any relay URL (including `https://.../?token=...`, which auto-extracts the token).
- **Transport Mode**:
  - **Auto (Default)**: Tries **WebSocket over TLS (`wss://...:443/v1/wt`)** first for lowest latency; if blocked by a proxy, transparently falls back to **Pure HTTPS Streaming** (`/v1/wt/http/*`).
  - **WebSocket (WSS)**: Forces `wss://` on port `443`.
  - **Pure HTTPS Stream**: Uses only standard HTTPS `GET`/`POST` requests (zero `Upgrade: websocket` header).
- **Test Relay**: Pings `/health` over HTTPS and displays round-trip latency and active sessions.
- **Recent Diagnostics**: Live log of intercepted `WebTransport` targets, chosen transport mode, and errors.

---

## `./start-relay.sh` CLI Options

| Flag | Description |
|---|---|
| `--port <N>` | Port to listen on (default: `8080`) |
| `--auth` | Require a shared secret token (auto-generated and saved in `.relay-token`) |
| `--token <SECRET>` | Use an explicit shared secret token |
| `--tunnel` | Start a Cloudflare Quick Tunnel (`trycloudflare.com`) when running locally |
| `-h`, `--help` | Show help message |

---

## Alternative Self-Hosting Options

### Docker / VPS
```bash
cd relay
docker compose up -d --build
```
Put Caddy, Nginx, or Cloudflare Tunnel in front of port `8080` so Chrome connects over `https://`.

### Local Machine + Cloudflare Quick Tunnel
```bash
./start-relay.sh --tunnel
```
*(Requires [`cloudflared`](https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/) installed.)*

---

## Troubleshooting

- **Codespaces login redirect / HTML returned by "Test Relay"**: Ensure port `8080` is set to **Public** in the Codespace **PORTS** tab, and open the relay link once in a normal Chrome tab to dismiss the Codespaces preview warning.
- **Firewall blocks WebSocket upgrades**: Leave Transport Mode on **Auto (WSS → HTTPS)** or switch it to **Pure HTTPS Stream** in the extension popup.
- **Codespace stopped or restarted**: Open your Codespace again, re-run `./start-relay.sh`, and paste the printed link if your Codespace URL changed.
- **No `WebTransport` interception in DevTools**: Verify **Enable Connection Fixer** is toggled on in the popup, reload the `play.roblox.com` tab after installing/toggling, and enable **Verbose DevTools Console Logs** to see `[RbxWTFixer]` traces.

---

## Security

- **Host Allowlist**: By default, the relay only dials `*.qdmux.roblox.com`, `*.qdmux.roblox.net`, and `*.roblox.com` (`ALLOWED_HOST_SUFFIXES`).
- **SSRF Protection**: Target hostnames are DNS-resolved and checked against loopback, RFC 1918 private, link-local, multicast, and CGNAT IP ranges before dialing.
- **Certificate Pinning**: Roblox's ephemeral `serverCertificateHashes` (SHA-256) are forwarded to the relay and verified in constant time during the upstream QUIC TLS 1.3 handshake.
- **Optional Auth Token**: Run `./start-relay.sh --auth` (or set `RELAY_AUTH_TOKEN`) to require a bearer/query token so others cannot use your relay.

---

## Development & Verification

```bash
# Run all Go unit & end-to-end integration tests (with race detector)
cd relay && go test -v -race ./...

# Run standalone JavaScript extension shim & manifest checks
node scripts/test-extension-shim.mjs
```
