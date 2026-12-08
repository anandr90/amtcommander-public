// Package device connects to provisioned Intel AMT endpoints using WS-Man.
package device

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
	amtmsg "github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/amt"
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/cim"
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/cim/power"
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/client"
)

type Driver struct {
	Transport *http.Transport
	Legacy    bool
}

type requestTransport struct {
	ctx  context.Context
	next http.RoundTripper
}

var errDigestRequired = errors.New("AMT authorization requires Digest")

func (r requestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	if auth := req.Header.Get("Authorization"); auth != "" && !strings.HasPrefix(auth, "Digest ") {
		return nil, errDigestRequired
	}
	res, err := r.next.RoundTrip(req.Clone(r.ctx))
	if err == nil && res.StatusCode == http.StatusUnauthorized && !strings.HasPrefix(res.Header.Get("WWW-Authenticate"), "Digest ") {
		_ = res.Body.Close()
		return nil, errDigestRequired
	}
	return res, err
}

// NewWSMan keeps Digest challenge handling in the toolkit and supplies a bounded,
// caller-controlled transport. Redirecting a management request would change its target.
func NewWSMan(ctx context.Context, t amt.Target, transport http.RoundTripper) *client.Target {
	return newWSMan(ctx, t, transport, true)
}

// NewLegacyWSMan uses HTTP Digest on the legacy management port.
func NewLegacyWSMan(ctx context.Context, t amt.Target, transport http.RoundTripper) *client.Target {
	return newWSMan(ctx, t, transport, false)
}

func (d Driver) wsman(ctx context.Context, t amt.Target, transport http.RoundTripper) *client.Target {
	if d.Legacy {
		return NewLegacyWSMan(ctx, t, transport)
	}
	return NewWSMan(ctx, t, transport)
}

func newWSMan(ctx context.Context, t amt.Target, transport http.RoundTripper, useTLS bool) *client.Target {
	c := client.NewWsman(client.Parameters{Target: t.Address, Username: t.Username, Password: t.Password, UseTLS: useTLS, UseDigest: true, Transport: requestTransport{ctx, transport}})
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

// oneDispatch permits exactly one outbound request. The toolkit may request a
// retry after an ambiguous transport failure. Only the caller may submit a new intent.
type oneDispatch struct {
	next http.RoundTripper
	used bool
}

func (o *oneDispatch) RoundTrip(req *http.Request) (*http.Response, error) {
	if o.used || !strings.HasPrefix(req.Header.Get("Authorization"), "Digest ") {
		return nil, errors.New("authenticated dispatch unavailable or already attempted")
	}
	o.used = true
	dispatch := req.Clone(req.Context())
	dispatch.GetBody = nil
	return o.next.RoundTrip(dispatch)
}

func classify(err error) *amt.Failure {
	var cert *tls.CertificateVerificationError
	var authority x509.UnknownAuthorityError
	var netErr net.Error
	switch {
	case errors.Is(err, ErrDestination):
		return &amt.Failure{Kind: "trust", Message: "Address is outside the approved AMT management networks."}
	case errors.As(err, &cert), errors.As(err, &authority):
		return &amt.Failure{Kind: "trust", Message: "AMT certificate verification failed. Check the trusted CA and management hostname."}
	case errors.Is(err, errDigestRequired), strings.Contains(err.Error(), "401 Unauthorized"), strings.Contains(err.Error(), "403 Forbidden"):
		return &amt.Failure{Kind: "auth", Message: "AMT rejected the login or its permissions."}
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr), errors.Is(err, io.EOF):
		return &amt.Failure{Kind: "unreachable", Message: "The AMT endpoint did not respond."}
	default:
		return &amt.Failure{Kind: "unknown", Message: "The AMT endpoint returned an unexpected management response."}
	}
}

func (d Driver) Probe(ctx context.Context, t amt.Target) (amt.Observation, error) {
	c := d.wsman(ctx, t, d.Transport)
	cm, am := cim.NewMessages(c), amtmsg.NewMessages(c)
	en, err := cm.AssociatedPowerManagementService.Enumerate()
	if err != nil {
		return amt.Observation{}, classify(err)
	}
	read, err := cm.AssociatedPowerManagementService.Pull(en.Body.EnumerateResponse.EnumerationContext)
	if err != nil {
		return amt.Observation{}, classify(err)
	}
	states := read.Body.PullResponse.AssociatedPowerManagementServiceItems
	if len(states) == 0 || !c.IsAuthenticated() {
		return amt.Observation{}, &amt.Failure{Kind: "unknown", Message: "A verified AMT power response was unavailable."}
	}
	obs := amt.Observation{Power: "unknown", Inventory: map[string]string{}}
	switch states[0].PowerState {
	case 2:
		obs.Power = "on"
	case 3, 4, 7:
		obs.Power = "sleep"
	case 6, 8:
		obs.Power = "off"
	}
	id, err := am.SetupAndConfigurationService.GetUUID()
	if err != nil {
		return amt.Observation{}, classify(err)
	}
	deviceID, ok := firmwareID(id.Body.GetUuid_OUTPUT.UUID)
	if !ok {
		return amt.Observation{}, &amt.Failure{Kind: "identity", Message: "Firmware did not report a usable hardware UUID."}
	}
	obs.Inventory["uuid"] = deviceID
	// Optional classes vary by firmware. A missing class leaves the other reported facts usable.
	obs.Capabilities = consoleCapabilities(c, cm, am)
	if r, err := am.GeneralSettings.Get(); err == nil {
		v := r.Body.GetResponse
		if v.HostName != "" {
			obs.Inventory["hostname"] = v.HostName
		}
	}
	if en, err := cm.Processor.Enumerate(); err == nil {
		if r, err := cm.Processor.Pull(en.Body.EnumerateResponse.EnumerationContext); err == nil && len(r.Body.PullResponse.PackageItems) > 0 {
			cpu := r.Body.PullResponse.PackageItems[0]
			if cpu.ElementName != "" {
				obs.Inventory["processor"] = cpu.ElementName
			}
		}
	}
	if en, err := cm.PhysicalMemory.Enumerate(); err == nil {
		if r, err := cm.PhysicalMemory.Pull(en.Body.EnumerateResponse.EnumerationContext); err == nil && r.Body.PullResponse.EnumerationContext == "" {
			var size int64
			for _, memory := range r.Body.PullResponse.MemoryItems {
				size += int64(memory.Capacity)
			}
			if size > 0 {
				obs.Inventory["installed memory"] = fmt.Sprintf("%.1f GiB", float64(size)/(1<<30))
			}
		}
	}
	if en, err := cm.SoftwareIdentity.Enumerate(); err == nil {
		if r, err := cm.SoftwareIdentity.Pull(en.Body.EnumerateResponse.EnumerationContext); err == nil {
			for _, sw := range r.Body.PullResponse.SoftwareIdentityItems {
				if strings.Contains(strings.ToUpper(sw.InstanceID), "AMT") && sw.VersionString != "" {
					obs.Inventory["firmware"] = sw.VersionString
					break
				}
			}
		}
	}
	return obs, nil
}

// GetUUID encodes a 16-byte hardware identifier as case-sensitive Base64.
func firmwareID(value string) (string, bool) {
	decoded, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(value))
	if err != nil || len(decoded) != 16 {
		return "", false
	}
	zero, erased := true, true
	for _, b := range decoded {
		zero = zero && b == 0
		erased = erased && b == 0xff
	}
	if zero || erased {
		return "", false
	}
	return base64.StdEncoding.EncodeToString(decoded), true
}

func (d Driver) Power(ctx context.Context, t amt.Target, action string) error {
	actions := map[string]power.PowerState{"on": power.PowerOn, "off": power.PowerOffHard, "restart": power.MasterBusReset}
	value, ok := actions[action]
	if !ok {
		return &amt.Failure{Kind: "unsupported", Message: "Unsupported power action."}
	}
	c, closeConn, err := d.verifiedMutationWSMan(ctx, t)
	if err != nil {
		return err
	}
	defer closeConn()
	cm := cim.NewMessages(c)
	c.Transport = &oneDispatch{next: c.Transport}
	response, err := cm.PowerManagementService.RequestPowerStateChange(value)
	if err != nil {
		return &amt.Failure{Kind: "unknown", Message: "Firmware response unavailable; the action may have been received."}
	}
	code, ok := powerReturnCode(response.XMLOutput)
	if !ok {
		return &amt.Failure{Kind: "unknown", Message: "Firmware did not return a power action receipt."}
	}
	if code != 0 && code != 4096 {
		return &amt.Failure{Kind: "rejected", Message: fmt.Sprintf("Firmware rejected the action (code %d).", code)}
	}
	return nil
}

// verifiedMutationWSMan authenticates and checks the enrolled UUID on a fresh
// connection. Subsequent reads, writes and readback are pinned to that socket.
func (d Driver) verifiedMutationWSMan(ctx context.Context, t amt.Target) (*client.Target, func(), error) {
	expected, ok := firmwareID(t.ExpectedUUID)
	if !ok {
		return nil, nil, &amt.Failure{Kind: "identity", Message: "No verified AMT hardware identity is available."}
	}
	if d.Transport == nil || d.Transport.DialContext == nil {
		return nil, nil, &amt.Failure{Kind: "unknown", Message: "The AMT management connection is not configured."}
	}
	tr, transport := d.mutationTransport()
	c := d.wsman(ctx, t, transport)
	id, err := amtmsg.NewMessages(c).SetupAndConfigurationService.GetUUID()
	transport.reconnect.Store(false)
	if err != nil {
		tr.CloseIdleConnections()
		return nil, nil, classify(err)
	}
	observed, ok := firmwareID(id.Body.GetUuid_OUTPUT.UUID)
	if !ok || observed != expected {
		tr.CloseIdleConnections()
		return nil, nil, &amt.Failure{Kind: "identity", Message: "The current AMT hardware identity differs from the enrolled machine."}
	}
	if !c.IsAuthenticated() {
		tr.CloseIdleConnections()
		return nil, nil, &amt.Failure{Kind: "auth", Message: "AMT authentication could not be confirmed."}
	}
	return c, tr.CloseIdleConnections, nil
}

type digestChallenge struct {
	next           http.RoundTripper
	allowReconnect bool
	reconnect      atomic.Bool
}

func (d *digestChallenge) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := d.next.RoundTrip(req)
	if d.allowReconnect && err == nil && res.StatusCode == http.StatusUnauthorized && res.Close &&
		req.Header.Get("Authorization") == "" && strings.HasPrefix(res.Header.Get("WWW-Authenticate"), "Digest ") {
		d.reconnect.Store(true)
	}
	return res, err
}

func (d Driver) mutationTransport() (*http.Transport, *digestChallenge) {
	tr := d.Transport.Clone()
	tr.Proxy = nil
	tr.DialTLSContext = nil
	tr.DialTLS = nil
	dial := tr.DialContext
	challenge := &digestChallenge{next: tr, allowReconnect: d.Legacy}
	var dialed atomic.Bool
	var peer netip.AddrPort
	errClosed := errors.New("the verified AMT connection closed")
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if dialed.CompareAndSwap(false, true) {
			conn, err := dial(ctx, network, addr)
			if err == nil && d.Legacy {
				peer, _ = netip.ParseAddrPort(conn.RemoteAddr().String())
			}
			return conn, err
		}
		// Some firmware closes the unauthenticated connection after its Digest
		// challenge. Allow one reconnect, to the same IP, before the identity read.
		if !d.Legacy || !challenge.reconnect.CompareAndSwap(true, false) || !peer.IsValid() {
			return nil, errClosed
		}
		_, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		conn, err := dial(ctx, network, net.JoinHostPort(peer.Addr().String(), port))
		if err != nil {
			return nil, err
		}
		current, _ := netip.ParseAddrPort(conn.RemoteAddr().String())
		if !current.IsValid() || current.Addr().Unmap() != peer.Addr().Unmap() {
			_ = conn.Close()
			return nil, errClosed
		}
		return conn, nil
	}
	return tr, challenge
}

func powerReturnCode(body string) (int, bool) {
	var reply struct {
		Value *int `xml:"Body>RequestPowerStateChange_OUTPUT>ReturnValue"`
	}
	if err := xml.Unmarshal([]byte(body), &reply); err != nil || reply.Value == nil {
		return 0, false
	}
	return *reply.Value, true
}

func Transport(ca *tls.Config, dial func(context.Context, string, string) (net.Conn, error)) *http.Transport {
	return &http.Transport{TLSClientConfig: ca, DialContext: dial, IdleConnTimeout: 30 * time.Second, MaxIdleConns: 16, MaxIdleConnsPerHost: 2, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 8 * time.Second}
}
