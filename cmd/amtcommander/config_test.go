package main

import (
	"bytes"
	"encoding/base64"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSimulatorRetainsStorageKeyAndBindsLoopback(t *testing.T) {
	for _, k := range []string{"AMTC_MODE", "AMTC_TRANSPORT", "AMTC_LISTEN", "AMTC_METRICS_LISTEN", "AMTC_ORIGIN", "AMTC_KEY_FILE", "AMTC_GRAFANA_URL"} {
		t.Setenv(k, "")
	}
	t.Setenv("AMTC_STATE_DIR", t.TempDir())
	first, err := readSettings()
	if err != nil {
		t.Fatal(err)
	}
	again, err := readSettings()
	if err != nil || !bytes.Equal(first.key, again.key) || len(first.key) != 32 {
		t.Fatal("simulator key changed", err)
	}
	t.Setenv("AMTC_LISTEN", "0.0.0.0:8234")
	if _, err := readSettings(); err == nil {
		t.Fatal("simulator accepted non-loopback listener")
	}
}

func TestVersionedKeyring(t *testing.T) {
	dir := t.TempDir()
	for _, k := range []string{"AMTC_MODE", "AMTC_TRANSPORT", "AMTC_LISTEN", "AMTC_METRICS_LISTEN", "AMTC_ORIGIN", "AMTC_GRAFANA_URL"} {
		t.Setenv(k, "")
	}
	t.Setenv("AMTC_STATE_DIR", dir)
	path := filepath.Join(dir, "keys")
	t.Setenv("AMTC_KEY_FILE", path)
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{42}, 32))
	if err := os.WriteFile(path, []byte(`{"active":"one","keys":{"one":"`+key+`"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := readSettings()
	if err != nil || s.activeKey != "one" || len(s.keys["one"]) != 32 {
		t.Fatal("invalid versioned keyring", err)
	}
}

func TestLiveTransportSettings(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "keys")
	if err := os.WriteFile(key, []byte(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{42}, 32))), 0600); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"AMTC_MODE": "live", "AMTC_STATE_DIR": dir, "AMTC_KEY_FILE": key,
		"AMTC_PROXY_CIDRS": "192.0.2.0/24", "AMTC_NETWORKS": "198.51.100.0/24",
		"AMTC_ORIGIN": "https://amt.example.test", "AMTC_GRAFANA_URL": "",
		"AMTC_TRANSPORT": "", "AMTC_CA_FILE": "",
	} {
		t.Setenv(name, value)
	}
	if _, err := readSettings(); err == nil || !strings.Contains(err.Error(), "AMTC_CA_FILE") {
		t.Fatalf("default live mode accepted missing CA, got %v", err)
	}
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AMTC_CA_FILE", ca)
	tls, err := readSettings()
	if err != nil || tls.transport != "tls" || tls.tls == nil || tls.trustRevision == "" {
		t.Fatalf("default TLS configuration: mode=%q, error=%v", tls.transport, err)
	}
	t.Setenv("AMTC_TRANSPORT", "legacy")
	t.Setenv("AMTC_CA_FILE", "")
	legacy, err := readSettings()
	if err != nil || legacy.transport != "legacy" || legacy.tls != nil || legacy.trustRevision == "" || legacy.trustRevision == tls.trustRevision {
		t.Fatalf("explicit legacy configuration: mode=%q, error=%v", legacy.transport, err)
	}
	t.Setenv("AMTC_ORIGIN", "http://amt.example.test")
	if _, err := readSettings(); err == nil {
		t.Fatal("legacy device transport allowed an unprotected browser origin")
	}
	t.Setenv("AMTC_ORIGIN", "https://amt.example.test")
	t.Setenv("AMTC_PROXY_CIDRS", "")
	if _, err := readSettings(); err == nil {
		t.Fatal("legacy mode accepted a missing trusted proxy configuration")
	}
	t.Setenv("AMTC_PROXY_CIDRS", "192.0.2.0/24")
	t.Setenv("AMTC_KEY_FILE", "")
	if _, err := readSettings(); err == nil {
		t.Fatal("legacy mode accepted a missing credential storage key")
	}
	t.Setenv("AMTC_KEY_FILE", key)
	t.Setenv("AMTC_TRANSPORT", "auto")
	if _, err := readSettings(); err == nil {
		t.Fatal("an unsupported automatic transport was accepted")
	}
}

func TestTelemetrySettings(t *testing.T) {
	none, err := telemetrySettings("", "")
	if err != nil || none != nil {
		t.Fatal("optional telemetry should be disabled")
	}
	path := filepath.Join(t.TempDir(), "mapping.json")
	if _, err := telemetrySettings("", path); err == nil {
		t.Fatal("unusable mapping accepted")
	}
	if _, err := telemetrySettings("https://metrics.example.test", path); err == nil {
		t.Fatal("missing configured mapping accepted")
	}
	if _, err := telemetrySettings("https://metrics.example.test", ""); err != nil {
		t.Fatal("AMT-only setup failed", err)
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := telemetrySettings("https://metrics.example.test", path); err == nil {
		t.Fatal("invalid mapping accepted")
	}
	if err := os.WriteFile(path, []byte(`{"machine-id":{"job":"node","instance":"host.example.test:9100","interface":"eth0"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := telemetrySettings("https://metrics.example.test", path); err != nil {
		t.Fatal("valid mapping rejected", err)
	}
}
