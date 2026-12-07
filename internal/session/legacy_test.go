package session

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
)

var legacyFixtureTarget = amt.Target{
	Address: "node-01.example.test", ExpectedUUID: fixtureUUID,
	Username: "fixture-service-operator", Password: "fixture-password",
}

const legacyChallenge = `Digest realm="fixture",nonce="test",qop="auth"`

// The fixture checks the response independently of the DMT Digest implementation.
func legacyDigest(header string) bool {
	params, ok := strings.CutPrefix(header, "Digest ")
	if !ok {
		return false
	}
	fields := make(map[string]string)
	for _, field := range strings.Split(params, ",") {
		key, value, _ := strings.Cut(strings.TrimSpace(field), "=")
		fields[key] = strings.Trim(value, `"`)
	}
	if fields["username"] != legacyFixtureTarget.Username || fields["realm"] != "fixture" ||
		fields["nonce"] != "test" || fields["uri"] != "/wsman" || fields["qop"] != "auth" ||
		len(fields["nc"]) != 8 || fields["cnonce"] == "" {
		return false
	}
	hash := func(s string) string { return fmt.Sprintf("%x", md5.Sum([]byte(s))) }
	a1 := hash(legacyFixtureTarget.Username + ":fixture:" + legacyFixtureTarget.Password)
	a2 := hash("POST:/wsman")
	proof := hash(strings.Join([]string{a1, "test", fields["nc"], fields["cnonce"], "auth", a2}, ":"))
	return fields["response"] == proof
}

func legacyChallengeResponse(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", legacyChallenge)
	w.Header().Set("Connection", "close")
	w.WriteHeader(http.StatusUnauthorized)
}

type differingIPConn struct{ net.Conn }

func (differingIPConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 2), Port: 16994}
}

func TestExplicitLegacyConsoleTransport(t *testing.T) {
	for _, tc := range []struct {
		name, mode, observedUUID                   string
		rawBasicOnly, rawOtherIP, otherChallengeIP bool
		wantErr                                    error
		wantRaw                                    bool
	}{
		{name: "desktop", mode: desktop, observedUUID: fixtureUUID, wantRaw: true},
		{name: "serial", mode: serial, observedUUID: fixtureUUID, wantRaw: true},
		{name: "UUID mismatch", mode: desktop, observedUUID: "aAECAwQFBgcICQoLDA0ODw==", wantErr: errIdentity},
		{name: "redirection IP mismatch", mode: desktop, observedUUID: fixtureUUID, rawOtherIP: true, wantErr: errPeer, wantRaw: true},
		{name: "Basic redirection rejected", mode: desktop, observedUUID: fixtureUUID, rawBasicOnly: true, wantErr: errDenied, wantRaw: true},
		{name: "changed Digest reconnect IP", mode: desktop, observedUUID: fixtureUUID, otherChallengeIP: true, wantErr: errIdentityMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var digests atomic.Int32
			management := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/wsman" || r.TLS != nil {
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				if r.Header.Get("Authorization") == "" {
					legacyChallengeResponse(w)
					return
				}
				if !legacyDigest(r.Header.Get("Authorization")) {
					http.Error(w, "unexpected authorization", http.StatusForbidden)
					return
				}
				digests.Add(1)
				_, _ = io.WriteString(w, "<Envelope><Body><GetUuid_OUTPUT><UUID>"+tc.observedUUID+"</UUID></GetUuid_OUTPUT></Body></Envelope>")
			}))
			defer management.Close()

			var mu sync.Mutex
			var addresses []string
			serverResult := make(chan error, 1)
			dialer := net.Dialer{}
			b := New(Options{
				Legacy: true,
				DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
					mu.Lock()
					addresses = append(addresses, address)
					mu.Unlock()
					switch address {
					case legacyFixtureTarget.Address + ":16992", "127.0.0.1:16992":
						conn, err := dialer.DialContext(ctx, network, management.Listener.Addr().String())
						if err == nil && tc.otherChallengeIP && address == "127.0.0.1:16992" {
							return differingIPConn{conn}, nil
						}
						return conn, err
					case "127.0.0.1:16994":
						local, remote := net.Pipe()
						go func() {
							defer remote.Close()
							_ = remote.SetDeadline(time.Now().Add(3 * time.Second))
							serverResult <- serveLegacyRedirectionFixture(remote, tc.mode, tc.rawBasicOnly, tc.rawOtherIP)
						}()
						if tc.rawOtherIP {
							return differingIPConn{local}, nil
						}
						return fixturePeerConn{local}, nil
					default:
						return nil, fmt.Errorf("unexpected destination %s", address)
					}
				},
			})
			defer b.Close()
			d, err := b.connect(context.Background(), legacyFixtureTarget, tc.mode, devicePeer{})
			if err != tc.wantErr {
				t.Fatalf("connect returned %v, want %v", err, tc.wantErr)
			}
			if d != nil {
				if tc.mode == desktop && !bytes.Contains(d.init, []byte("AMTCommander simulator")) {
					t.Fatal("desktop did not receive a verified framebuffer handshake")
				}
				if tc.mode == serial {
					data, err := d.output(make([]byte, 64*1024))
					if err != nil || !bytes.Contains(data, []byte("simulator>")) {
						t.Fatalf("serial fixture output: %q, %v", data, err)
					}
				}
				_ = d.conn.Close()
			}
			want := []string{legacyFixtureTarget.Address + ":16992", "127.0.0.1:16992"}
			if tc.wantRaw {
				want = append(want, "127.0.0.1:16994")
			}
			mu.Lock()
			observed := slices.Clone(addresses)
			mu.Unlock()
			if !slices.Equal(observed, want) {
				t.Fatalf("dials %v, want %v", observed, want)
			}
			if tc.otherChallengeIP {
				if digests.Load() != 0 {
					t.Fatal("Digest was sent after the peer IP changed")
				}
			} else if digests.Load() != 1 {
				t.Fatalf("expected one authenticated UUID read, got %d", digests.Load())
			}
			if tc.wantRaw {
				select {
				case err := <-serverResult:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(4 * time.Second):
					t.Fatal("redirection fixture held the connection open")
				}
			}
		})
	}
}

func serveLegacyRedirectionFixture(conn net.Conn, mode string, basicOnly, unexpectedIP bool) error {
	preamble, err := readBytes(conn, 8)
	if unexpectedIP {
		if err == io.EOF && bytes.Equal(preamble, make([]byte, 8)) {
			return nil
		}
		return fmt.Errorf("redirection reached a different IP")
	}
	want := []byte{0x10, 1, 0, 0, 'K', 'V', 'M', 'R'}
	if mode == serial {
		want = []byte{0x10, 0, 0, 0, 'S', 'O', 'L', ' '}
	}
	if err != nil || !bytes.Equal(preamble, want) {
		return fmt.Errorf("unexpected redirection preamble")
	}
	if basicOnly {
		hello := append([]byte{0x11}, make([]byte, 12)...)
		if _, err := conn.Write(hello); err != nil {
			return err
		}
		if _, err := readBytes(conn, 9); err != nil {
			return err
		}
		if _, err := conn.Write([]byte{0x14, 0, 0, 0, 0, 1, 0, 0, 0, 1}); err != nil {
			return err
		}
		if _, err := readBytes(conn, 9); err == io.EOF {
			return nil
		}
		return fmt.Errorf("unsupported AMT authentication was attempted")
	}
	if err := serveDigestFixture(conn); err != nil {
		return err
	}
	if mode == serial {
		err = simulateSerial(legacyFixtureTarget.Address, conn)
		if err == io.EOF {
			return nil
		}
		return err
	}
	return simulateDesktop(conn)
}

func TestLegacyManagementRejectsBasicAndRedirect(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var requests atomic.Int32
			firmware := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Header.Get("Authorization") != "" {
					t.Error("sent credentials after Basic or redirect")
				}
				w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
				w.Header().Set("Location", "http://unrelated.example.test/wsman")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "<Envelope><Body><GetUuid_OUTPUT><UUID>"+fixtureUUID+"</UUID></GetUuid_OUTPUT></Body></Envelope>")
			}))
			defer firmware.Close()
			b := New(Options{Legacy: true, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				if address != legacyFixtureTarget.Address+":16992" {
					t.Errorf("unexpected dial after rejected management response: %s", address)
					return nil, errNetwork
				}
				return (&net.Dialer{}).DialContext(ctx, network, firmware.Listener.Addr().String())
			}})
			defer b.Close()
			if _, err := b.connect(context.Background(), legacyFixtureTarget, desktop, devicePeer{}); err == nil || requests.Load() != 1 {
				t.Fatalf("Basic or redirect attempted another request: %v, %d requests", err, requests.Load())
			}
		})
	}
}

func TestLegacyConsentDoesNotReplayARejectedMutation(t *testing.T) {
	var mutations atomic.Int32
	firmware := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			legacyChallengeResponse(w)
			return
		}
		body, err := io.ReadAll(r.Body)
		start := strings.Contains(string(body), "StartOptIn_INPUT")
		if start {
			mutations.Add(1)
		}
		if err != nil || !legacyDigest(r.Header.Get("Authorization")) {
			http.Error(w, "expected Digest-authenticated request", http.StatusForbidden)
			return
		}
		var response string
		switch {
		case strings.Contains(string(body), "GetUuid"):
			response = "<GetUuid_OUTPUT><UUID>" + fixtureUUID + "</UUID></GetUuid_OUTPUT>"
		case start:
			w.Header().Set("WWW-Authenticate", `Digest realm="fixture",nonce="replacement",qop="auth",stale="true"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		default:
			response = "<IPS_OptInService><Name>Intel(r) AMT OptIn Service</Name><OptInRequired>1</OptInRequired><OptInState>0</OptInState></IPS_OptInService>"
		}
		_, _ = io.WriteString(w, "<Envelope><Body>"+response+"</Body></Envelope>")
	}))
	defer firmware.Close()
	b := New(Options{Legacy: true, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, firmware.Listener.Addr().String())
	}})
	defer b.Close()
	if _, _, err := b.requestConsent(context.Background(), legacyFixtureTarget, desktop); err != errConsentRequest || mutations.Load() != 1 {
		t.Fatalf("legacy consent dispatch: %v, %d authenticated mutations", err, mutations.Load())
	}
}

func TestConsoleTransportDoesNotFallBack(t *testing.T) {
	_, roots := fixtureCertificate(t)
	for _, tc := range []struct {
		name, port string
		legacy     bool
	}{
		{"default TLS", "16993", false},
		{"explicit legacy", "16992", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dials []string
			b := New(Options{
				Legacy:    tc.legacy,
				TLSConfig: &tls.Config{RootCAs: roots},
				DialContext: func(_ context.Context, _, address string) (net.Conn, error) {
					dials = append(dials, address)
					return nil, errNetwork
				},
			})
			defer b.Close()
			if _, err := b.connect(context.Background(), legacyFixtureTarget, desktop, devicePeer{}); err != errNetwork {
				t.Fatalf("unavailable management connection returned %v", err)
			}
			want := []string{legacyFixtureTarget.Address + ":" + tc.port}
			if !slices.Equal(dials, want) {
				t.Fatalf("dials %v, want %v", dials, want)
			}
		})
	}
}
