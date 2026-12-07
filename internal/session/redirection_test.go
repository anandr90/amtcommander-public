package session

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/client"
)

func fixtureCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"node-01.example.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		BasicConstraintsValid: true, IsCA: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: cert}, roots
}

const fixtureUUID = "AAECAwQFBgcICQoLDA0ODw=="

type fixturePeerConn struct{ net.Conn }

func (fixturePeerConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 16995}
}

func TestRedirectionBindsVerifiedTLSAndUUIDBeforeAuthentication(t *testing.T) {
	cert, roots := fixtureCertificate(t)
	alternate, _ := fixtureCertificate(t)
	both := roots.Clone()
	both.AddCert(alternate.Leaf)
	for _, tc := range []struct {
		name, hostname string
		wantedUUID     string
		roots          *x509.CertPool
		redirection    tls.Certificate
		result         error
		tryRaw         bool
	}{
		{"matching SAN, UUID and peer", "node-01.example.test", fixtureUUID, roots, cert, nil, true},
		{"different SAN", "other.example.test", fixtureUUID, roots, cert, errTrust, false},
		{"IP without IP SAN", "127.0.0.1", fixtureUUID, roots, cert, errTrust, false},
		{"unknown root", "node-01.example.test", fixtureUUID, x509.NewCertPool(), cert, errTrust, false},
		{"different valid leaf for same SAN", "node-01.example.test", fixtureUUID, both, alternate, errPeer, true},
		{"untrusted leaf for same SAN", "node-01.example.test", fixtureUUID, roots, alternate, errTrust, true},
		{"different UUID for same valid peer", "node-01.example.test", "aAECAwQFBgcICQoLDA0ODw==", roots, cert, errIdentity, false},
		{"missing enrolled UUID", "node-01.example.test", "", roots, cert, errIdentityMissing, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			management := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") == "" {
					w.Header().Set("WWW-Authenticate", `Digest realm="fixture",nonce="test",qop="auth"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = io.WriteString(w, "<Envelope><Body><GetUuid_OUTPUT><UUID>"+fixtureUUID+"</UUID></GetUuid_OUTPUT></Body></Envelope>")
			}))
			management.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
			management.StartTLS()
			defer management.Close()
			serverResult := make(chan error, 1)
			rawDials := 0
			dialer := net.Dialer{}
			b := New(Options{
				TLSConfig: &tls.Config{RootCAs: tc.roots},
				DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
					if network == "tcp" && address == net.JoinHostPort(tc.hostname, "16993") {
						return dialer.DialContext(ctx, network, management.Listener.Addr().String())
					}
					if network != "tcp" || address != net.JoinHostPort(tc.hostname, "16995") {
						return nil, fmt.Errorf("unexpected destination %s", address)
					}
					rawDials++
					local, remote := net.Pipe()
					go func() {
						defer remote.Close()
						firmware := tls.Server(remote, &tls.Config{Certificates: []tls.Certificate{tc.redirection}})
						defer firmware.Close()
						_ = firmware.SetDeadline(time.Now().Add(5 * time.Second))
						preamble, err := readBytes(firmware, 8)
						if tc.result != nil {
							if len(bytes.Trim(preamble, "\x00")) != 0 || err == nil {
								serverResult <- fmt.Errorf("redirection traffic reached a rejected device")
							} else {
								serverResult <- nil
							}
							return
						}
						if err != nil || !bytes.Equal(preamble, []byte{0x10, 1, 0, 0, 'K', 'V', 'M', 'R'}) {
							serverResult <- fmt.Errorf("bad redirection preamble: %w", err)
							return
						}
						if err := serveDigestFixture(firmware); err != nil {
							serverResult <- err
							return
						}
						serverResult <- simulateDesktop(firmware)
					}()
					return fixturePeerConn{local}, nil
				},
			})
			defer b.Close()
			d, err := b.connect(context.Background(), amt.Target{
				Address: tc.hostname, ExpectedUUID: tc.wantedUUID, Username: "fixture-service-operator", Password: "fixture-password",
			}, desktop, devicePeer{})
			if err != tc.result {
				t.Fatalf("connection error = %v; wanted %v", err, tc.result)
			}
			if tc.result == nil {
				if d == nil || !bytes.Contains(d.init, []byte("AMTCommander simulator")) {
					t.Fatal("matched TLS and UUID did not open a KVM stream")
				}
				_ = d.conn.Close()
			}
			if (rawDials == 1) != tc.tryRaw {
				t.Fatalf("unexpected number of raw dials: %d", rawDials)
			}
			if !tc.tryRaw {
				return
			}
			select {
			case err := <-serverResult:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(7 * time.Second):
				t.Fatal("TLS fixture did not terminate")
			}
		})
	}
}

func serveDigestFixture(conn io.ReadWriter) error {
	// Deliberately fragment the hello and command responses across TLS writes.
	send := func(data []byte) error {
		if _, err := conn.Write(data[:1]); err != nil {
			return err
		}
		_, err := conn.Write(data[1:])
		return err
	}
	if err := send(append([]byte{0x11}, make([]byte, 12)...)); err != nil {
		return err
	}
	if _, err := readBytes(conn, 9); err != nil {
		return err
	}
	if err := send([]byte{0x14, 0, 0, 0, 0, 1, 0, 0, 0, 4}); err != nil {
		return err
	}
	readFields := func() ([]string, error) {
		header, err := readBytes(conn, 9)
		if err != nil || header[0] != 0x13 || header[4] != 4 {
			return nil, errProtocol
		}
		fields, err := readBytes(conn, int(binary.LittleEndian.Uint32(header[5:])))
		if err != nil {
			return nil, err
		}
		var result []string
		for len(fields) > 0 {
			size := int(fields[0])
			if size >= len(fields) {
				return nil, errProtocol
			}
			result = append(result, string(fields[1:1+size]))
			fields = fields[1+size:]
		}
		return result, nil
	}
	fields, err := readFields()
	if err != nil || len(fields) != 8 || fields[0] != "fixture-service-operator" || fields[3] != digestURI {
		return fmt.Errorf("bad initial digest fields")
	}
	data := []byte{5, 'r', 'e', 'a', 'l', 'm', 5, 'n', 'o', 'n', 'c', 'e', 4, 'a', 'u', 't', 'h'}
	if err := send(append([]byte{0x14, 1, 0, 0, 4, byte(len(data)), 0, 0, 0}, data...)); err != nil {
		return err
	}
	fields, err = readFields()
	if err != nil || len(fields) != 8 || fields[1] != "realm" || fields[2] != "nonce" || fields[3] != digestURI || fields[5] != "00000001" || fields[7] != "auth" || strings.Contains(strings.Join(fields, " "), "fixture-password") {
		return fmt.Errorf("bad completed digest fields")
	}
	challenge := client.AuthChallenge{
		Username: fields[0], Password: "fixture-password", Realm: "realm", Nonce: "nonce",
		CNonce: fields[4], NonceCount: 1, Qop: "auth",
	}
	if proof := challenge.ComputeDigestHash("POST", digestURI, challenge.GetFormattedNonceData(challenge.Nonce)); proof != fields[6] {
		return fmt.Errorf("incorrect digest proof")
	}
	return send([]byte{0x14, 0, 0, 0, 4, 0, 0, 0, 0})
}
