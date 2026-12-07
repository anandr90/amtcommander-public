package session

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"

	"github.com/anandr90/amtcommander-public/internal/amt"
	"github.com/anandr90/amtcommander-public/internal/device"
	amtmsg "github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/amt"
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/client"
)

var (
	errIdentityMissing = errors.New("AMT hardware identity has not been verified for this machine")
	errIdentity        = errors.New("The AMT hardware identity differs from the verified machine")
	errPeer            = errors.New("AMT management and console connections reached different network peers")
)

type devicePeer struct {
	ip   netip.Addr
	leaf [sha256.Size]byte
}

func peerOf(conn net.Conn, legacy bool) (devicePeer, error) {
	host, _, err := net.SplitHostPort(conn.RemoteAddr().String())
	if err != nil {
		return devicePeer{}, errPeer
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return devicePeer{}, errPeer
	}
	peer := devicePeer{ip: ip.Unmap()}
	if legacy {
		return peer, nil
	}
	secured, ok := conn.(*tls.Conn)
	if !ok {
		return devicePeer{}, errTrust
	}
	state := secured.ConnectionState()
	if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 {
		return devicePeer{}, errTrust
	}
	peer.leaf = sha256.Sum256(state.PeerCertificates[0].Raw)
	return peer, nil
}

func parseUUID(value string) ([16]byte, error) {
	var result [16]byte
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil || len(decoded) != len(result) {
		return result, errIdentityMissing
	}
	copy(result[:], decoded)
	unset := [16]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
	if result == ([16]byte{}) || result == unset {
		return result, errIdentityMissing
	}
	return result, nil
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type boundedBody struct {
	io.Reader
	io.Closer
}

// openManagement checks the enrolled UUID before admitting a console or consent
// operation. Legacy firmware may close its initial unauthenticated Digest
// challenge. That one reconnect stays on the same allowlisted TCP address.
func (b *Broker) openManagement(ctx context.Context, target amt.Target, prior devicePeer) (*client.Target, devicePeer, func(), error) {
	expected, err := parseUUID(target.ExpectedUUID)
	if err != nil {
		return nil, devicePeer{}, nil, err
	}
	scheme, port, host := "https", client.TLSPort, target.Address
	if b.opts.Legacy {
		scheme, port = "http", client.NonTLSPort
		if prior.ip.IsValid() {
			host = prior.ip.String()
		}
	}
	conn, err := b.dialAMT(ctx, host, port)
	if err != nil {
		return nil, devicePeer{}, nil, err
	}
	peer, err := peerOf(conn, b.opts.Legacy)
	if err != nil || (prior.ip.IsValid() && prior != peer) {
		_ = conn.Close()
		return nil, devicePeer{}, nil, errPeer
	}

	address := net.JoinHostPort(target.Address, port)
	var used, challengeClosed, reconnected atomic.Bool
	dial := func(ctx context.Context, _, actual string) (net.Conn, error) {
		if actual != address {
			return nil, errConsentNetwork
		}
		if used.CompareAndSwap(false, true) {
			return conn, nil
		}
		if !b.opts.Legacy || !challengeClosed.Load() || !reconnected.CompareAndSwap(false, true) {
			return nil, errConsentNetwork
		}
		reconnect, err := b.dialAMT(ctx, peer.ip.String(), port)
		if err != nil {
			return nil, err
		}
		current, err := peerOf(reconnect, true)
		if err != nil || current != peer {
			_ = reconnect.Close()
			return nil, errPeer
		}
		return reconnect, nil
	}
	transport := &http.Transport{MaxResponseHeaderBytes: 32 * 1024}
	if b.opts.Legacy {
		transport.DialContext = dial
	} else {
		transport.DialTLSContext = dial
	}
	closeConnection := func() {
		transport.CloseIdleConnections()
		_ = conn.Close()
	}
	bound := transportFunc(func(r *http.Request) (*http.Response, error) {
		authorization := r.Header.Get("Authorization")
		if r.URL.Scheme != scheme || r.URL.Host != address || r.URL.Path != client.WSManPath {
			return nil, errConsentNetwork
		}
		response, err := transport.RoundTrip(r)
		if err != nil {
			// Keep the DMT client from retrying a possibly dispatched consent request.
			return nil, errConsentNetwork
		}
		if response.StatusCode >= 300 && response.StatusCode < 400 {
			_ = response.Body.Close()
			return nil, errConsentNetwork
		}
		if b.opts.Legacy && authorization == "" && response.StatusCode == http.StatusUnauthorized &&
			response.Close && strings.HasPrefix(response.Header.Get("WWW-Authenticate"), "Digest ") {
			challengeClosed.Store(true)
		}
		response.Body = boundedBody{io.LimitReader(response.Body, 1<<20), response.Body}
		return response, nil
	})
	newWSMan := device.NewWSMan
	if b.opts.Legacy {
		newWSMan = device.NewLegacyWSMan
	}
	ws := newWSMan(ctx, target, bound)
	reply, err := amtmsg.NewMessages(ws).SetupAndConfigurationService.GetUUID()
	if err != nil || !ws.IsAuthenticated() {
		closeConnection()
		return nil, devicePeer{}, nil, errIdentityMissing
	}
	observed, err := parseUUID(reply.Body.GetUuid_OUTPUT.UUID)
	if err != nil || expected != observed {
		closeConnection()
		return nil, devicePeer{}, nil, errIdentity
	}
	return ws, peer, closeConnection, nil
}

// A legacy consent mutation is sent once with the Digest state established by
// the UUID read. The toolkit may otherwise resubmit it on a new 401 challenge.
func preventConsentReplay(ws *client.Target) {
	base := ws.Transport
	sent := false
	ws.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if sent || !strings.HasPrefix(r.Header.Get("Authorization"), "Digest ") {
			return nil, errConsentNetwork
		}
		sent = true
		req := r.Clone(r.Context())
		req.GetBody = nil
		return base.RoundTrip(req)
	})
}
