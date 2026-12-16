#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RELAY_DIR="${ROOT_DIR}/relay"
BIN_PATH="${RELAY_DIR}/bin/rbx-wt-relay"
TOKEN_FILE="${ROOT_DIR}/.relay-token"

PORT="${PORT:-8080}"
USE_AUTH=0
AUTH_TOKEN="${RELAY_AUTH_TOKEN:-}"
USE_TUNNEL=0

usage() {
  cat <<'EOF'
Usage: ./start-relay.sh [options]

Starts the Roblox Web Client HTTPS-to-WebTransport relay server.
In GitHub Codespaces, automatically exposes the port publicly and prints your relay link.

Options:
  --port <N>       Port to listen on (default: 8080)
  --auth           Require a shared secret token (auto-generated in .relay-token)
  --token <SECRET> Use an explicit shared secret token
  --tunnel         Also start a Cloudflare Quick Tunnel (trycloudflare.com)
  -h, --help       Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --port)
      PORT="${2:?missing value for --port}"
      shift 2
      ;;
    --auth)
      USE_AUTH=1
      shift
      ;;
    --token)
      AUTH_TOKEN="${2:?missing value for --token}"
      USE_AUTH=1
      shift 2
      ;;
    --tunnel)
      USE_TUNNEL=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if ! command -v go >/dev/null 2>&1; then
  echo "Error: Go is not installed. Please install Go 1.24+ or run inside the Codespace." >&2
  exit 1
fi

mkdir -p "${RELAY_DIR}/bin"
NEED_BUILD=0
if [[ ! -x "${BIN_PATH}" ]]; then
  NEED_BUILD=1
elif find "${RELAY_DIR}" -name '*.go' -newer "${BIN_PATH}" | grep -q .; then
  NEED_BUILD=1
fi

if [[ "${NEED_BUILD}" -eq 1 ]]; then
  echo "[start-relay] Building relay binary..."
  (cd "${RELAY_DIR}" && go build -trimpath -o "${BIN_PATH}" ./cmd/relay)
fi

if [[ "${USE_AUTH}" -eq 1 && -z "${AUTH_TOKEN}" ]]; then
  if [[ -f "${TOKEN_FILE}" ]]; then
    AUTH_TOKEN="$(tr -d '[:space:]' < "${TOKEN_FILE}")"
  fi
  if [[ -z "${AUTH_TOKEN}" ]]; then
    if command -v openssl >/dev/null 2>&1; then
      AUTH_TOKEN="$(openssl rand -hex 16)"
    else
      AUTH_TOKEN="$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')"
    fi
    printf '%s\n' "${AUTH_TOKEN}" > "${TOKEN_FILE}"
    chmod 600 "${TOKEN_FILE}"
  fi
fi

export LISTEN_ADDR=":${PORT}"
export RELAY_AUTH_TOKEN="${AUTH_TOKEN}"

LINK_SUFFIX=""
if [[ -n "${AUTH_TOKEN}" ]]; then
  LINK_SUFFIX="/?token=${AUTH_TOKEN}"
fi

if [[ "${CODESPACES:-}" == "true" && -n "${CODESPACE_NAME:-}" ]]; then
  DOMAIN="${GITHUB_CODESPACES_PORT_FORWARDING_DOMAIN:-app.github.dev}"
  PUBLIC_URL="https://${CODESPACE_NAME}-${PORT}.${DOMAIN}"
  export RELAY_PUBLIC_URL="${PUBLIC_URL}"

  echo ""
  echo "========================================================================"
  echo "  Roblox Web Client HTTPS Relay (GitHub Codespaces)"
  echo "========================================================================"
  echo "  Relay Link : ${PUBLIC_URL}${LINK_SUFFIX}"
  if [[ -n "${AUTH_TOKEN}" ]]; then
    echo "  Auth Token : ${AUTH_TOKEN}"
  fi
  echo ""
  echo "  NEXT STEPS:"
  echo "  1. Open the Relay Link above in Chrome once (unlocks port & shows Copy button)."
  echo "  2. Open https://play.roblox.com/games/start?placeId=... with the extension."
  echo "  3. Paste the Relay Link into the prompt!"
  echo "========================================================================"
  echo ""

  # Once the server answers /health locally, attempt to set Codespace port visibility to public.
  (
    for _ in $(seq 1 30); do
      if curl -sf "http://127.0.0.1:${PORT}/health" >/dev/null 2>&1; then
        break
      fi
      sleep 0.5
    done
    if command -v gh >/dev/null 2>&1; then
      ok=0
      for attempt in 1 2 3; do
        if gh codespace ports visibility "${PORT}:public" -c "${CODESPACE_NAME}" >/dev/null 2>&1; then
          ok=1
          break
        fi
        sleep 2
      done
      if [[ "${ok}" -eq 1 ]]; then
        echo "[start-relay] Codespace port ${PORT} visibility set to PUBLIC."
      else
        echo "[start-relay] Note: Could not auto-set port ${PORT} to public via gh CLI." >&2
        echo "[start-relay] Please open the PORTS tab -> right-click port ${PORT} -> Port Visibility -> Public." >&2
      fi
    else
      echo "[start-relay] Note: gh CLI not found. Please set port ${PORT} visibility to Public in the PORTS tab." >&2
    fi
  ) &
elif [[ "${USE_TUNNEL}" -eq 1 ]]; then
  if ! command -v cloudflared >/dev/null 2>&1; then
    echo "Error: --tunnel requested, but cloudflared is not installed." >&2
    exit 1
  fi
  echo "[start-relay] Starting Cloudflare Quick Tunnel to http://127.0.0.1:${PORT}..."
  (
    sleep 1
    exec cloudflared tunnel --url "http://127.0.0.1:${PORT}"
  ) &
else
  LOCAL_URL="http://localhost:${PORT}"
  export RELAY_PUBLIC_URL="${LOCAL_URL}"
  echo ""
  echo "========================================================================"
  echo "  Roblox Web Client Relay (Local Mode)"
  echo "========================================================================"
  echo "  Relay URL : ${LOCAL_URL}${LINK_SUFFIX}"
  if [[ -n "${AUTH_TOKEN}" ]]; then
    echo "  Auth Token: ${AUTH_TOKEN}"
  fi
  echo "========================================================================"
  echo ""
fi

exec "${BIN_PATH}"
