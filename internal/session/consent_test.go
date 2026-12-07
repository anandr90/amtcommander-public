package session

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
)

func TestFirmwareConsentUsesVerifiedWSMan(t *testing.T) {
	cert, roots := fixtureCertificate(t)
	var stage atomic.Int32
	var mutations atomic.Int32
	firmware := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/wsman" || r.Method != http.MethodPost {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") == "" {
			w.Header().Set("WWW-Authenticate", `Digest realm="fixture",nonce="test",qop="auth"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Digest ") {
			http.Error(w, "Digest is required", http.StatusUnauthorized)
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "could not read request", http.StatusBadRequest)
			return
		}
		var body string
		switch {
		case strings.Contains(string(data), "GetUuid"):
			body = "<GetUuid_OUTPUT><UUID>" + fixtureUUID + "</UUID></GetUuid_OUTPUT>"
		case strings.Contains(string(data), "StartOptIn_INPUT"):
			mutations.Add(1)
			stage.Store(2)
			body = "<StartOptIn_OUTPUT><ReturnValue>0</ReturnValue></StartOptIn_OUTPUT>"
		case strings.Contains(string(data), "SendOptInCode_INPUT"):
			mutations.Add(1)
			result := 2066
			if strings.Contains(string(data), "<h:OptInCode>246802</h:OptInCode>") && stage.Load() == 2 {
				stage.Store(3)
				result = 0
			}
			body = fmt.Sprintf("<SendOptInCode_OUTPUT><ReturnValue>%d</ReturnValue></SendOptInCode_OUTPUT>", result)
		case strings.Contains(string(data), "CancelOptIn_INPUT"):
			mutations.Add(1)
			stage.Store(0)
			body = "<CancelOptIn_OUTPUT><ReturnValue>0</ReturnValue></CancelOptIn_OUTPUT>"
		default:
			body = fmt.Sprintf("<IPS_OptInService><Name>Intel(r) AMT OptIn Service</Name><OptInRequired>1</OptInRequired><OptInState>%d</OptInState><OptInDisplayTimeout>100</OptInDisplayTimeout></IPS_OptInService>", stage.Load())
		}
		_, _ = io.WriteString(w, "<Envelope><Body>"+body+"</Body></Envelope>")
	}))
	firmware.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	firmware.StartTLS()
	defer firmware.Close()
	dialer := new(net.Dialer)
	b := New(Options{
		TLSConfig: &tls.Config{RootCAs: roots},
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if !strings.HasSuffix(address, ":16993") {
				return nil, fmt.Errorf("invalid WS-Man endpoint")
			}
			return dialer.DialContext(ctx, network, firmware.Listener.Addr().String())
		},
	})
	defer b.Close()

	ctx := context.Background()
	target := amt.Target{Address: "node-01.example.test", ExpectedUUID: fixtureUUID, Username: "fixture-operator", Password: "fixture-only"}
	wrong := target
	wrong.Address = "other.example.test"
	if _, _, err := b.requestConsent(ctx, wrong, desktop); err != errTrust || mutations.Load() != 0 {
		t.Fatalf("consent on wrong TLS identity: %v", err)
	}
	if ttl, _, err := b.requestConsent(ctx, target, serial); err != nil || ttl != 0 || mutations.Load() != 0 {
		t.Fatalf("unexpected desktop policy mutation for serial: %v, %v", ttl, err)
	}
	ttl, peer, err := b.requestConsent(ctx, target, desktop)
	if err != nil || ttl != 100*time.Second {
		t.Fatalf("start firmware consent: %v, %v", ttl, err)
	}
	if _, _, err := b.requestConsent(ctx, target, desktop); err != errConsentPending {
		t.Fatalf("a preexisting consent request was reused: %v", err)
	}
	if err := b.confirmConsent(ctx, target, peer, 246801); err != errConsentCode {
		t.Fatalf("expected rejected code, got %v", err)
	}
	if err := b.confirmConsent(ctx, target, peer, 246802); err != nil || stage.Load() != 3 {
		t.Fatalf("expected confirmed consent, got %v", err)
	}
	b.cancelConsent(target, peer)
	if stage.Load() != 0 || mutations.Load() != 4 {
		t.Fatalf("consent cleanup: stage %d, mutated %d times", stage.Load(), mutations.Load())
	}
}
