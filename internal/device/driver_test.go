package device

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/anandr90/amtcommander-public/internal/amt"
)

func TestAllowlist(t *testing.T) {
	a, err := ParseNetworks("192.0.2.0/24, 2001:db8::/64")
	if err != nil {
		t.Fatal(err)
	}
	for ip, want := range map[string]bool{"192.0.2.1": true, "2001:db8::7": true, "::ffff:192.0.2.1": true, "127.0.0.1": false, "169.254.169.254": false, "203.0.113.1": false} {
		if a.permits(netip.MustParseAddr(ip)) != want {
			t.Errorf("unexpected allowlist decision for %s", ip)
		}
	}
}

func TestAllowlistUsesOnlySelectedTransportPorts(t *testing.T) {
	a, err := ParseNetworks("192.0.2.0/24")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, test := range []struct {
		dial        func(context.Context, string, string) (net.Conn, error)
		management  string
		redirection string
	}{
		{a.DialContext, "16993", "16995"},
		{a.DialLegacyContext, "16992", "16994"},
	} {
		for _, port := range []string{"16992", "16993", "16994", "16995", "443"} {
			_, err := test.dial(ctx, "tcp", net.JoinHostPort("192.0.2.1", port))
			want := error(ErrDestination)
			if port == test.management || port == test.redirection {
				want = context.Canceled
			}
			if !errors.Is(err, want) {
				t.Errorf("management port %s dialing %s: got %v, want %v", test.management, port, err, want)
			}
		}
	}
}

func TestPowerResponseRequiresMethodReturnValue(t *testing.T) {
	for _, tc := range []struct {
		xml   string
		valid bool
		code  int
	}{
		{"<Envelope><Body><Other><ReturnValue>0</ReturnValue></Other></Body></Envelope>", false, 0},
		{"<Envelope><Body><RequestPowerStateChange_OUTPUT/></Body></Envelope>", false, 0},
		{"<Envelope><Body><RequestPowerStateChange_OUTPUT><ReturnValue>4096</ReturnValue></RequestPowerStateChange_OUTPUT></Body></Envelope>", true, 4096},
	} {
		got, ok := powerReturnCode(tc.xml)
		if ok != tc.valid || got != tc.code {
			t.Errorf("receipt (%d,%v) for %s", got, ok, tc.xml)
		}
	}
}

func TestTLSAndAmbiguousPowerReceipt(t *testing.T) {
	const uuid = "AAECAwQFBgcICQoLDA0ODw=="
	var writes atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Digest ") {
			w.Header().Set("WWW-Authenticate", `Digest realm="Intel AMT", nonce="sample", qop="auth"`)
			w.WriteHeader(401)
			return
		}
		request, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		body := string(request)
		switch {
		case strings.Contains(body, "GetUuid") || strings.Contains(body, "GetUUID"):
			body = "<GetUuid_OUTPUT><UUID>" + uuid + "</UUID></GetUuid_OUTPUT>"
		case strings.Contains(body, "RequestPowerStateChange_INPUT"):
			writes.Add(1)
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		case strings.Contains(body, "Enumerate") && strings.Contains(body, "CIM_AssociatedPowerManagementService"):
			body = "<EnumerateResponse><EnumerationContext>1</EnumerationContext></EnumerateResponse>"
		case strings.Contains(body, "Pull") && strings.Contains(body, "CIM_AssociatedPowerManagementService"):
			body = "<PullResponse><Items><CIM_AssociatedPowerManagementService><PowerState>2</PowerState></CIM_AssociatedPowerManagementService></Items></PullResponse>"
		default:
			http.Error(w, "Unsupported optional class", http.StatusNotFound)
			return
		}
		fmt.Fprintf(w, "<Envelope><Body>%s</Body></Envelope>", body)
	}))
	defer server.Close()
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		if !strings.HasSuffix(address, ":16993") {
			t.Errorf("TLS mode attempted unexpected port: %s", address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}}
	defer tr.CloseIdleConnections()
	d := Driver{Transport: tr}
	tgt := amt.Target{Address: "example.com", Username: "admin", Password: "fixture"}
	obs, err := d.Probe(context.Background(), tgt)
	if err != nil || obs.Power != "on" {
		t.Fatalf("probe: %+v, %v", obs, err)
	}
	if obs.Inventory["uuid"] != uuid {
		t.Fatal("firmware UUID lost in probe")
	}
	for _, invalid := range []string{"", "malformed", "aAECAwQFBgcICQoLDA0ODw==", "AAAAAAAAAAAAAAAAAAAAAA==", "/////////////////////w=="} {
		tgt.ExpectedUUID = invalid
		err := d.Power(context.Background(), tgt, "restart")
		failure, ok := err.(*amt.Failure)
		if !ok || failure.Kind != "identity" || writes.Load() != 0 {
			t.Fatalf("dispatched with a missing or different identity: %q, %v", invalid, err)
		}
	}
	tgt.ExpectedUUID = uuid
	err = d.Power(context.Background(), tgt, "restart")
	if err == nil || writes.Load() != 1 {
		t.Fatalf("ambiguous action was replayed: writes=%d, err=%v", writes.Load(), err)
	}
	tgt.Address = "wrong.example.test"
	_, err = d.Probe(context.Background(), tgt)
	f, ok := err.(*amt.Failure)
	if !ok || f.Kind != "trust" {
		t.Fatalf("expected name mismatch, got %v", err)
	}
}

func TestLegacyPowerUsesPinnedConnectionAfterDigestChallenge(t *testing.T) {
	const uuid = "AAECAwQFBgcICQoLDA0ODw=="
	for _, scenario := range []struct {
		name, expectedUUID string
		closeAfterIdentity bool
		dropReceipt        bool
		wantWrites         int32
		wantFailure        string
	}{
		{name: "verified", expectedUUID: uuid, wantWrites: 1},
		{name: "wrong identity", expectedUUID: "aAECAwQFBgcICQoLDA0ODw==", wantFailure: "identity"},
		{name: "verified connection closes", expectedUUID: uuid, closeAfterIdentity: true, wantFailure: "unknown"},
		{name: "power receipt lost", expectedUUID: uuid, dropReceipt: true, wantWrites: 1, wantFailure: "unknown"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			var writes, dials atomic.Int32
			var verifiedPeer atomic.Value
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch auth := r.Header.Get("Authorization"); {
				case auth == "":
					w.Header().Set("Connection", "close")
					w.Header().Set("WWW-Authenticate", `Digest realm="Intel AMT", nonce="sample", qop="auth"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				case !strings.HasPrefix(auth, "Digest "), r.TLS != nil, r.URL.Path != "/wsman":
					t.Error("legacy request did not use HTTP Digest WS-Man")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				if strings.Contains(strings.ToLower(string(body)), "getuuid") {
					verifiedPeer.Store(r.RemoteAddr)
					if scenario.closeAfterIdentity {
						w.Header().Set("Connection", "close")
					}
					fmt.Fprintf(w, "<Envelope><Body><GetUuid_OUTPUT><UUID>%s</UUID></GetUuid_OUTPUT></Body></Envelope>", uuid)
					return
				}
				if strings.Contains(string(body), "RequestPowerStateChange_INPUT") {
					writes.Add(1)
					if verifiedPeer.Load() != r.RemoteAddr {
						t.Error("power command left the verified connection")
					}
					if scenario.dropReceipt {
						conn, _, err := w.(http.Hijacker).Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						_ = conn.Close()
						return
					}
					fmt.Fprint(w, "<Envelope><Body><RequestPowerStateChange_OUTPUT><ReturnValue>0</ReturnValue></RequestPowerStateChange_OUTPUT></Body></Envelope>")
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer server.Close()
			tr := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				want := "fixture.example.test:16992"
				if dials.Add(1) == 2 {
					want = "127.0.0.1:16992"
				}
				if address != want {
					t.Errorf("dial address %q, want %q", address, want)
				}
				return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
			}}
			defer tr.CloseIdleConnections()
			driver := Driver{Transport: tr, Legacy: true}
			err := driver.Power(context.Background(), amt.Target{Address: "fixture.example.test", Username: "admin", Password: "fixture", ExpectedUUID: scenario.expectedUUID}, "restart")
			var failure *amt.Failure
			if scenario.wantFailure == "" && err != nil || scenario.wantFailure != "" && (!errors.As(err, &failure) || failure.Kind != scenario.wantFailure) {
				t.Errorf("power action error %v, want failure %q", err, scenario.wantFailure)
			}
			if dials.Load() != 2 || writes.Load() != scenario.wantWrites {
				t.Errorf("saw %d dials and %d writes, want 2 dials and %d writes", dials.Load(), writes.Load(), scenario.wantWrites)
			}
		})
	}
}

func TestLegacyRejectsBasicChallenge(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Error("Basic-only endpoint received authorization")
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	tr := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}}
	defer tr.CloseIdleConnections()
	driver := Driver{Transport: tr, Legacy: true}
	_, err := driver.Probe(context.Background(), amt.Target{Address: "fixture.example.test", Username: "admin", Password: "fixture"})
	var failure *amt.Failure
	if !errors.As(err, &failure) || failure.Kind != "auth" || requests.Load() != 1 {
		t.Fatalf("Basic-only challenge: error %v, requests %d", err, requests.Load())
	}
}
