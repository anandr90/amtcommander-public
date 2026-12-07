package device

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anandr90/amtcommander-public/internal/amt"
	amtmsg "github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/amt"
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/cim"
)

func TestClassifyConsoles(t *testing.T) {
	for _, tt := range []struct{ name, listener, redirection, kvm, mebx, desktop, serial string }{
		{"idle", "true", "32770", "6", "true", "enabled", "enabled"},
		{"active", "1", "32771", "2", "", "enabled", "enabled"},
		{"remote disabled", "true", "32769", "3", "true", "disabled", "disabled"},
		{"local firmware block", "true", "32768", "3", "false", "disabled-in-mebx", "disabled"},
		{"listener off", "false", "32771", "6", "true", "listener-disabled", "listener-disabled"},
		{"missing listener", "", "32771", "6", "true", "unknown", "unknown"},
		{"missing fields", "", "", "", "", "unknown", "unknown"},
		{"unexpected states", "true", "9", "0", "true", "unknown", "unknown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := classifyConsoles(consoleReply{Listener: tt.listener, RedirectionState: tt.redirection}, consoleReply{KVMState: tt.kvm}, consoleReply{MEBx: tt.mebx})
			if got.DesktopStatus != tt.desktop || got.SerialStatus != tt.serial || got.Desktop != (tt.desktop == "enabled") || got.Serial != (tt.serial == "enabled") {
				t.Errorf("got %+v", got)
			}
		})
	}
}

func TestConsoleReadsUseFirmwareSelectorsAndHandleMissingSettings(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, _ := io.ReadAll(r.Body)
		q := string(req)
		if !strings.Contains(q, "/transfer/Get") {
			t.Error("expected read-only Get")
			w.WriteHeader(400)
			return
		}
		var response string
		switch {
		case strings.Contains(q, "CIM_KVMRedirectionSAP") && strings.Contains(q, "KVM Redirection Service Access Point"):
			response = "<p:CIM_KVMRedirectionSAP><p:EnabledState>6</p:EnabledState></p:CIM_KVMRedirectionSAP>"
		case strings.Contains(q, "IPS_KVMRedirectionSettingData") && strings.Contains(q, "Intel(r) KVM Redirection Settings"):
			response = "<p:IPS_KVMRedirectionSettingData><p:OptInPolicy>unrelated</p:OptInPolicy></p:IPS_KVMRedirectionSettingData>"
		case strings.Contains(q, "AMT_RedirectionService"):
			response = "<p:AMT_RedirectionService><p:EnabledState>32768</p:EnabledState><p:ListenerEnabled>true</p:ListenerEnabled></p:AMT_RedirectionService>"
		default:
			t.Error("unexpected or unkeyed query")
			w.WriteHeader(400)
			return
		}
		fmt.Fprintf(w, `<s:Envelope xmlns:s="urn:soap" xmlns:p="urn:test"><s:Body>%s</s:Body></s:Envelope>`, response)
	}))
	defer server.Close()
	tr := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}}
	defer tr.CloseIdleConnections()
	c := NewLegacyWSMan(context.Background(), amt.Target{Address: "unit.test"}, tr)
	got := consoleCapabilities(c, cim.NewMessages(c), amtmsg.NewMessages(c))
	if !got.Desktop || got.Serial || got.SerialStatus != "disabled" || got.ListenerStatus != "enabled" {
		t.Fatalf("got %+v", got)
	}
}
