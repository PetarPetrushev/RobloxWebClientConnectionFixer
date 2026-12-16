package bridge

import (
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/config"
	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/wtmock"
)

func TestJSExtensionShimEndToEnd(t *testing.T) {
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH")
	}

	mockWT, err := wtmock.Start()
	if err != nil {
		t.Fatalf("wtmock.Start: %v", err)
	}
	defer mockWT.Close()

	cfg := config.Default()
	cfg.AuthToken = "e2e-node-secret"
	cfg.AllowPrivateIPs = true
	cfg.DialTimeout = 8 * time.Second

	res := staticResolver{
		"mock.qdmux.roblox.com": {{IP: net.ParseIP("127.0.0.1")}},
	}
	h := NewHandler(cfg, res)
	ts := httptest.NewServer(h)
	defer func() {
		h.CloseAll()
		ts.Close()
	}()

	scriptPath, err := filepath.Abs("../../../scripts/test-extension-shim.mjs")
	if err != nil {
		t.Fatalf("filepath.Abs: %v", err)
	}

	cmd := exec.Command(nodePath, scriptPath)
	cmd.Env = append(os.Environ(),
		"E2E_RELAY_URL="+ts.URL,
		fmt.Sprintf("E2E_WT_URL=https://mock.qdmux.roblox.com:%d/wt?X%%2DRbx%%2DCapabilities=102dc9c750f0188c", mockWT.Port),
		"E2E_CERT_HASH="+mockWT.CertHashB64,
		"E2E_TOKEN="+cfg.AuthToken,
	)
	out, err := cmd.CombinedOutput()
	t.Log(string(out))
	if err != nil {
		t.Fatalf("test-extension-shim.mjs failed: %v", err)
	}
}
