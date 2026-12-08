package device

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/xml"
	"errors"
	"fmt"
	"maps"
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
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/wsmantesting"
)

const (
	kvmTestUUID   = "AAECAwQFBgcICQoLDA0ODw=="
	kvmTestCIMURI = wsmantesting.CIMResourceURIBase + "CIM_KVMRedirectionSAP"
	kvmTestIPSURI = wsmantesting.IPSResourceURIBase + "IPS_KVMRedirectionSettingData"
	kvmTestAMTURI = wsmantesting.AMTResourceURIBase + "AMT_RedirectionService"
)

type kvmTestRequest struct {
	Action    string `xml:"Header>Action"`
	Resource  string `xml:"Header>ResourceURI"`
	Selectors []struct {
		Name  string `xml:"Name,attr"`
		Value string `xml:",chardata"`
	} `xml:"Header>SelectorSet>Selector"`
	Change struct {
		XMLName xml.Name
		State   int `xml:"RequestedState"`
	} `xml:"Body>RequestStateChange_INPUT"`
	Listener struct {
		XMLName xml.Name
		Fields  []struct {
			XMLName xml.Name
			Value   string `xml:",chardata"`
		} `xml:",any"`
	} `xml:"Body>AMT_RedirectionService"`
}

type kvmScenario struct {
	name                    string
	legacy                  bool
	bios                    string
	state                   string
	listener                string
	features                string
	allowListener           bool
	missingKeys             bool
	expectedUUID            string
	denyRead                bool
	closeOnIdentity         bool
	closeOnKVM              bool
	rechallenge             bool
	receipt                 string
	kvmUnchanged            bool
	listenerUnchanged       bool
	listenerChangesFeatures bool
	wantWrites              []string
	wantFailure             string
	wantMessage             string
}

func TestEnableKVMUsesVerifiedFirmwareAndConfirmsReadback(t *testing.T) {
	for _, tc := range []kvmScenario{
		{name: "TLS KVM only", bios: "true", state: "3", listener: "true", wantWrites: []string{"kvm"}},
		{name: "legacy enables both after a closing Digest challenge", legacy: true, bios: "1", state: "3", listener: "0",
			allowListener: true, wantWrites: []string{"kvm", "listener"}},
		{name: "listener only preserves IDER-only configuration", bios: "true", state: "6", listener: "false", features: "32769",
			allowListener: true, wantWrites: []string{"listener"}},
		{name: "already enabled", bios: "true", state: "2", listener: "true", features: "32768"},
		{name: "wrong verified UUID", bios: "true", state: "3", listener: "true", expectedUUID: "aAECAwQFBgcICQoLDA0ODw==",
			wantFailure: "identity"},
		{name: "missing enrolled UUID", bios: "true", state: "3", listener: "true", expectedUUID: "-",
			wantFailure: "identity"},
		{name: "MEBx disabled", bios: "false", state: "3", listener: "true", wantFailure: "rejected", wantMessage: "Intel MEBx"},
		{name: "MEBx unknown", state: "3", listener: "true", wantFailure: "unknown", wantMessage: "explicitly report"},
		{name: "KVM unknown", bios: "true", listener: "true", wantFailure: "unknown", wantMessage: "recognized KVM"},
		{name: "listener unknown", bios: "true", state: "3", wantFailure: "unknown", wantMessage: "whether"},
		{name: "listener not confirmed", bios: "true", state: "3", listener: "false", wantFailure: "rejected", wantMessage: "Confirm enabling"},
		{name: "listener service keys missing", bios: "true", state: "3", listener: "false", allowListener: true,
			missingKeys: true, wantFailure: "unknown", wantMessage: "instance keys"},
		{name: "read permission denied after verified UUID", bios: "true", state: "3", listener: "true", denyRead: true,
			wantFailure: "rejected", wantMessage: "login was verified"},
		{name: "cannot reconnect after a verified UUID", legacy: true, bios: "true", state: "3", listener: "true", closeOnIdentity: true,
			wantFailure: "unknown", wantMessage: "Could not read"},
		{name: "cannot replay after the KVM write closes the connection", legacy: true, bios: "true", state: "3", listener: "false",
			allowListener: true, closeOnKVM: true, wantWrites: []string{"kvm"}, wantFailure: "unknown", wantMessage: "did not confirm"},
		{name: "authenticated KVM write never retried after a new challenge", legacy: true, bios: "true", state: "3", listener: "false",
			allowListener: true, rechallenge: true, wantWrites: []string{"kvm"}, wantFailure: "unknown", wantMessage: "did not confirm"},
		{name: "KVM success receipt missing", bios: "true", state: "3", listener: "false", allowListener: true,
			receipt: "-", wantWrites: []string{"kvm"}, wantFailure: "unknown", wantMessage: "did not return a KVM enable receipt"},
		{name: "KVM rejected", bios: "true", state: "3", listener: "false", allowListener: true,
			receipt: "5", wantWrites: []string{"kvm"}, wantFailure: "rejected", wantMessage: "code 5"},
		{name: "awaiting asynchronous KVM", bios: "true", state: "3", listener: "false", allowListener: true,
			receipt: "4096", kvmUnchanged: true, wantWrites: []string{"kvm"}, wantFailure: "unknown", wantMessage: "not confirmed enabled"},
		{name: "listener write unconfirmed", bios: "true", state: "3", listener: "false", allowListener: true, listenerUnchanged: true,
			wantWrites: []string{"kvm", "listener"}, wantFailure: "unknown", wantMessage: "shared listener"},
		{name: "redirection feature readback changed", bios: "true", state: "3", listener: "false", allowListener: true,
			listenerChangesFeatures: true, wantWrites: []string{"kvm", "listener"}, wantFailure: "unknown", wantMessage: "unchanged SOL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newKVMFixture(t, tc)
			defer f.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			caps, err := f.driver.EnableKVM(ctx, f.target, tc.allowListener)
			f.mu.Lock()
			defer f.mu.Unlock()
			var failure *amt.Failure
			if tc.wantFailure == "" {
				if err != nil || !caps.Desktop || caps.DesktopStatus != "enabled" || caps.ListenerStatus != "enabled" ||
					caps.Serial != (f.features == "32770" || f.features == "32771") {
					t.Errorf("enable returned capabilities %+v, error %v", caps, err)
				}
			} else if !errors.As(err, &failure) || failure.Kind != tc.wantFailure || !strings.Contains(failure.Message, tc.wantMessage) ||
				strings.Contains(failure.Message, "synthetic confidential firmware text") {
				t.Errorf("enable error %v, want %s (%s)", err, tc.wantFailure, tc.wantMessage)
			}
			if !slices.Equal(f.writes, tc.wantWrites) {
				t.Errorf("writes %v, want %v", f.writes, tc.wantWrites)
			}
			wantDials := int32(1)
			switch {
			case tc.expectedUUID == "-":
				wantDials = 0
			case tc.legacy:
				wantDials = 2
			}
			if f.dials.Load() != wantDials {
				t.Errorf("dialed %d times, expected %d", f.dials.Load(), wantDials)
			}
		})
	}
}

type kvmFixture struct {
	mu       sync.Mutex
	server   *httptest.Server
	driver   Driver
	target   amt.Target
	t        *testing.T
	tc       kvmScenario
	dials    atomic.Int32
	verified string
	state    string
	listener string
	features string
	writes   []string
}

func newKVMFixture(t *testing.T, tc kvmScenario) *kvmFixture {
	f := &kvmFixture{
		t: t, tc: tc, state: tc.state, listener: tc.listener, features: tc.features,
		target: amt.Target{Address: "example.com", Username: "admin", Password: "fixture", ExpectedUUID: kvmTestUUID},
	}
	if f.features == "" {
		f.features = "32771"
	}
	if tc.expectedUUID != "" {
		f.target.ExpectedUUID = tc.expectedUUID
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if tc.legacy {
		f.server = httptest.NewServer(f)
	} else {
		f.server = httptest.NewTLSServer(f)
		tlsConfig.RootCAs = x509.NewCertPool()
		tlsConfig.RootCAs.AddCert(f.server.Certificate())
	}
	f.driver = Driver{Legacy: tc.legacy, Transport: Transport(tlsConfig, func(ctx context.Context, network, address string) (net.Conn, error) {
		attempt := f.dials.Add(1)
		want := "example.com:16993"
		if tc.legacy {
			want = "example.com:16992"
			if attempt == 2 {
				want = "127.0.0.1:16992"
			}
		}
		if address != want {
			t.Errorf("destination %q, want %q", address, want)
			return nil, errors.New("unexpected destination")
		}
		return (&net.Dialer{}).DialContext(ctx, network, f.server.Listener.Addr().String())
	})}
	return f
}

func (f *kvmFixture) Close() {
	f.driver.Transport.CloseIdleConnections()
	f.server.Close()
}

func (f *kvmFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method != http.MethodPost || r.URL.Path != "/wsman" || (r.TLS == nil) != f.tc.legacy {
		f.t.Errorf("unexpected transport to WS-Man: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if r.Header.Get("Authorization") == "" {
		if f.tc.legacy {
			w.Header().Set("Connection", "close")
		}
		w.Header().Set("WWW-Authenticate", `Digest realm="Intel AMT", nonce="sample", qop="auth"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Digest ") {
		f.t.Error("WS-Man client used an unexpected authentication scheme")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var request kvmTestRequest
	if err := xml.NewDecoder(r.Body).Decode(&request); err != nil {
		f.t.Errorf("invalid WS-Man request: %s", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if strings.HasSuffix(request.Action, "/GetUuid") {
		f.verified = r.RemoteAddr
		if f.tc.closeOnIdentity {
			w.Header().Set("Connection", "close")
		}
		f.reply(w, request.Resource, "<a:GetUuid_OUTPUT><a:UUID>"+kvmTestUUID+"</a:UUID></a:GetUuid_OUTPUT>")
		return
	}
	if f.verified == "" || f.verified != r.RemoteAddr {
		f.t.Error("request did not use the authenticated UUID connection")
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	switch {
	case request.Action == kvmTestCIMURI+"/RequestStateChange":
		f.enableKVM(w, request)
	case request.Action == wsmantesting.Put && request.Resource == kvmTestAMTURI:
		f.enableListener(w, request)
	case request.Action == wsmantesting.Get:
		f.read(w, request)
	default:
		f.t.Errorf("unexpected WS-Man action %s", request.Action)
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (f *kvmFixture) enableKVM(w http.ResponseWriter, r kvmTestRequest) {
	f.writes = append(f.writes, "kvm")
	if r.Resource != kvmTestCIMURI || r.Change.XMLName.Space != kvmTestCIMURI || r.Change.State != 2 {
		f.t.Errorf("unexpected KVM enable SOAP request: %+v", r)
	}
	if f.tc.closeOnKVM {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			f.t.Error(err)
			return
		}
		_ = conn.Close()
		return
	}
	if f.tc.rechallenge {
		w.Header().Set("WWW-Authenticate", `Digest realm="Intel AMT", nonce="replacement", qop="auth", stale="true"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if !f.tc.kvmUnchanged {
		f.state = "6"
	}
	value := "<a:ReturnValue>0</a:ReturnValue>"
	switch f.tc.receipt {
	case "-":
		value = ""
	case "":
	default:
		value = "<a:ReturnValue>" + f.tc.receipt + "</a:ReturnValue>"
	}
	f.reply(w, kvmTestCIMURI, "<a:RequestStateChange_OUTPUT>"+value+"</a:RequestStateChange_OUTPUT>")
}

func (f *kvmFixture) enableListener(w http.ResponseWriter, r kvmTestRequest) {
	f.writes = append(f.writes, "listener")
	if f.state != "6" && f.state != "2" {
		f.t.Error("listener enabled before confirming the KVM access point")
	}
	expected := map[xml.Name]string{
		{Space: kvmTestAMTURI, Local: "Name"}:                    amtRedirectionName,
		{Space: kvmTestAMTURI, Local: "CreationClassName"}:       "AMT_RedirectionService",
		{Space: kvmTestAMTURI, Local: "SystemName"}:              "Intel(r) AMT & test",
		{Space: kvmTestAMTURI, Local: "SystemCreationClassName"}: "CIM_ComputerSystem",
		{Space: kvmTestAMTURI, Local: "ListenerEnabled"}:         "true",
	}
	fields := make(map[xml.Name]string, len(r.Listener.Fields))
	for _, field := range r.Listener.Fields {
		fields[field.XMLName] = field.Value
	}
	if r.Listener.XMLName.Space != kvmTestAMTURI || len(r.Listener.Fields) != len(expected) || !maps.Equal(expected, fields) {
		f.t.Errorf("listener update included incorrect keys or unrelated fields: %v", fields)
	}
	if !f.tc.listenerUnchanged {
		f.listener = "true"
	}
	if f.tc.listenerChangesFeatures {
		f.features = "32768"
	}
	f.reply(w, kvmTestAMTURI, f.redirectBody())
}

func (f *kvmFixture) read(w http.ResponseWriter, r kvmTestRequest) {
	switch r.Resource {
	case kvmTestIPSURI:
		f.checkSelector(r, "InstanceID", kvmSettingsID)
		if f.tc.denyRead {
			http.Error(w, "synthetic confidential firmware text", http.StatusForbidden)
			return
		}
		f.reply(w, kvmTestIPSURI, "<a:IPS_KVMRedirectionSettingData>"+kvmTestProperty("EnabledByMEBx", f.tc.bios)+"</a:IPS_KVMRedirectionSettingData>")
	case kvmTestCIMURI:
		f.checkSelector(r, "Name", kvmAccessPointName)
		f.reply(w, kvmTestCIMURI, "<a:CIM_KVMRedirectionSAP>"+kvmTestProperty("EnabledState", f.state)+"</a:CIM_KVMRedirectionSAP>")
	case kvmTestAMTURI:
		f.checkSelector(r, "Name", amtRedirectionName)
		f.reply(w, kvmTestAMTURI, f.redirectBody())
	default:
		f.t.Errorf("unexpected WS-Man resource %s", r.Resource)
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (f *kvmFixture) checkSelector(r kvmTestRequest, name, value string) {
	// The client can fall back to a selectorless Get for a singleton instance.
	if len(r.Selectors) == 0 {
		return
	}
	if len(r.Selectors) != 1 || r.Selectors[0].Name != name || r.Selectors[0].Value != value {
		f.t.Errorf("unexpected WS-Man selectors %+v", r.Selectors)
	}
}

func (f *kvmFixture) redirectBody() string {
	keys := `<a:CreationClassName>AMT_RedirectionService</a:CreationClassName><a:Name>Intel(r) AMT Redirection Service</a:Name>
		<a:SystemName>Intel(r) AMT &amp; test</a:SystemName><a:SystemCreationClassName>CIM_ComputerSystem</a:SystemCreationClassName>`
	if f.tc.missingKeys {
		keys = ""
	}
	return "<a:AMT_RedirectionService>" + keys + kvmTestProperty("EnabledState", f.features) +
		kvmTestProperty("ListenerEnabled", f.listener) + "</a:AMT_RedirectionService>"
}

func (f *kvmFixture) reply(w http.ResponseWriter, uri, body string) {
	w.Header().Set("Content-Type", "application/soap+xml")
	_, _ = fmt.Fprintf(w, `<s:Envelope xmlns:s="urn:test:soap-envelope" xmlns:a="%s"><s:Body>%s</s:Body></s:Envelope>`, uri, body)
}

func kvmTestProperty(name, value string) string {
	if value == "" {
		return ""
	}
	return "<a:" + name + ">" + value + "</a:" + name + ">"
}
