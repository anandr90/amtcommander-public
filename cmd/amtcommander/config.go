package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/anandr90/amtcommander-public/internal/device"
	"github.com/anandr90/amtcommander-public/internal/fleet"
	"github.com/anandr90/amtcommander-public/internal/gateway"
	"github.com/anandr90/amtcommander-public/internal/telemetry"
)

type settings struct {
	telemetry                                                 fleet.TelemetryReader
	access                                                    gateway.Access
	listen, metrics, stateDir, webDir, grafana, trustRevision string
	transport                                                 string
	key                                                       []byte
	activeKey                                                 string
	keys                                                      map[string][]byte
	tls                                                       *tls.Config
	networks                                                  device.Allowlist
}

func env(name, fallback string) string {
	if s := os.Getenv(name); s != "" {
		return s
	}
	return fallback
}

func readSettings() (settings, error) {
	mode := env("AMTC_MODE", "simulator")
	s := settings{listen: env("AMTC_LISTEN", "127.0.0.1:8234"), metrics: env("AMTC_METRICS_LISTEN", "127.0.0.1:9097"), webDir: env("AMTC_WEB_DIR", "web/dist"), grafana: os.Getenv("AMTC_GRAFANA_URL")}
	if mode != "simulator" && mode != "live" {
		return s, errors.New("AMTC_MODE must be simulator or live")
	}
	s.transport = env("AMTC_TRANSPORT", "tls")
	if s.transport != "tls" && s.transport != "legacy" {
		return s, errors.New("AMTC_TRANSPORT must be tls or legacy")
	}
	s.access.Simulated = mode == "simulator"
	s.access.Origin = os.Getenv("AMTC_ORIGIN")
	s.stateDir = os.Getenv("AMTC_STATE_DIR")
	if s.access.Simulated {
		for _, addr := range []string{s.listen, s.metrics} {
			h, _, err := net.SplitHostPort(addr)
			if err != nil || !net.ParseIP(h).IsLoopback() {
				return s, errors.New("simulator listeners must use numeric loopback addresses")
			}
		}
		if s.access.Origin == "" {
			s.access.Origin = "http://" + s.listen
		}
		if s.stateDir == "" {
			p, err := os.UserConfigDir()
			if err != nil {
				return s, err
			}
			s.stateDir = filepath.Join(p, "AMTCommander", "simulator")
		}
	} else {
		if s.stateDir == "" || os.Getenv("AMTC_KEY_FILE") == "" {
			return s, errors.New("live mode requires AMTC_STATE_DIR and AMTC_KEY_FILE")
		}
		var err error
		s.access.Proxies, err = gateway.Prefixes(os.Getenv("AMTC_PROXY_CIDRS"))
		if err != nil {
			return s, err
		}
		networks := os.Getenv("AMTC_NETWORKS")
		s.networks, err = device.ParseNetworks(networks)
		if err != nil {
			return s, err
		}
		var ca []byte
		if s.transport == "tls" {
			caFile := os.Getenv("AMTC_CA_FILE")
			if caFile == "" {
				return s, errors.New("TLS mode requires AMTC_CA_FILE")
			}
			ca, err = os.ReadFile(caFile)
			if err != nil {
				return s, fmt.Errorf("read AMT CA: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(ca) {
				return s, errors.New("AMTC_CA_FILE must contain a PEM certificate")
			}
			s.tls = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
		}
		hash := sha256.Sum256(append([]byte(s.transport+"\x00"+networks+"\x00"), ca...))
		s.trustRevision = hex.EncodeToString(hash[:])
	}
	u, err := url.Parse(s.access.Origin)
	if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(s.access.Simulated && u.Scheme == "http")) {
		return s, errors.New("AMTC_ORIGIN must be the exact external origin (HTTPS in live mode)")
	}
	if s.grafana != "" {
		g, err := url.Parse(strings.ReplaceAll(s.grafana, "{machineId}", "machine"))
		if err != nil || g.Scheme != "https" || g.Host == "" || g.User != nil {
			return s, errors.New("AMTC_GRAFANA_URL must be an HTTPS dashboard URL")
		}
	}
	s.telemetry, err = telemetrySettings(os.Getenv("AMTC_PROMETHEUS_URL"), os.Getenv("AMTC_PROMETHEUS_MAP_FILE"))
	if err != nil {
		return s, err
	}
	if err = os.MkdirAll(s.stateDir, 0700); err != nil {
		return s, err
	}
	keyFile := os.Getenv("AMTC_KEY_FILE")
	if keyFile == "" {
		keyFile = filepath.Join(s.stateDir, "simulator.key")
		if _, err = os.Stat(keyFile); errors.Is(err, os.ErrNotExist) {
			key := make([]byte, 32)
			if _, err = rand.Read(key); err != nil {
				return s, err
			}
			f, err := os.OpenFile(keyFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err == nil {
				_, err = f.WriteString(base64.StdEncoding.EncodeToString(key))
				cerr := f.Close()
				if err != nil {
					return s, err
				}
				if cerr != nil {
					return s, cerr
				}
			} else if !errors.Is(err, os.ErrExist) {
				return s, err
			}
		}
	}
	encoded, err := os.ReadFile(keyFile)
	if err != nil {
		return s, fmt.Errorf("read credential storage key: %w", err)
	}
	if strings.HasPrefix(strings.TrimSpace(string(encoded)), "{") {
		var ring struct {
			Active string            `json:"active"`
			Keys   map[string][]byte `json:"keys"`
		}
		if err = json.Unmarshal(encoded, &ring); err != nil || ring.Active == "" || len(ring.Keys[ring.Active]) != 32 {
			return s, errors.New("keyring requires an active ID and base64-encoded 32-byte keys")
		}
		for id, key := range ring.Keys {
			if id == "" || len(key) != 32 {
				return s, errors.New("invalid keyring entry")
			}
		}
		s.activeKey, s.keys = ring.Active, ring.Keys
		return s, nil
	}
	s.key, err = base64.StdEncoding.DecodeString(strings.TrimSpace(string(encoded)))
	if err != nil || len(s.key) != 32 {
		return s, errors.New("credential storage key must be a base64-encoded 32-byte value")
	}
	return s, nil
}

func telemetrySettings(base, path string) (fleet.TelemetryReader, error) {
	if base == "" {
		if path != "" {
			return nil, errors.New("AMTC_PROMETHEUS_MAP_FILE requires AMTC_PROMETHEUS_URL")
		}
		return nil, nil
	}
	mappings := "{}"
	if path != "" {
		f, err := os.Open(path)
		if err != nil {
			return nil, errors.New("cannot open telemetry host mappings")
		}
		defer f.Close()
		const max = 256 << 10
		b, err := io.ReadAll(io.LimitReader(f, max+1))
		if err != nil || len(b) > max || strings.TrimSpace(string(b)) == "" {
			return nil, errors.New("invalid telemetry host mapping file size")
		}
		mappings = string(b)
	}
	client, err := telemetry.New(base, mappings)
	if err != nil {
		return nil, errors.New("invalid Prometheus URL or host mappings")
	}
	return client, nil
}
