package device

import (
	"encoding/xml"
	"strings"

	"github.com/anandr90/amtcommander-public/internal/amt"
	amtmsg "github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/amt"
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/base"
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/cim"
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/client"
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/ips"
)

const (
	amtRedirectionName = "Intel(r) AMT Redirection Service"
	kvmAccessPointName = "KVM Redirection Service Access Point"
	kvmSettingsID      = "Intel(r) KVM Redirection Settings"
)

// Decode only the settings the console needs. An omitted field must remain
// distinguishable from an explicit false. Never persist the raw SOAP reply.
type consoleReply struct {
	*client.Message
	XMLName          xml.Name `xml:"Envelope"`
	Listener         string   `xml:"Body>AMT_RedirectionService>ListenerEnabled"`
	RedirectionState string   `xml:"Body>AMT_RedirectionService>EnabledState"`
	KVMState         string   `xml:"Body>CIM_KVMRedirectionSAP>EnabledState"`
	MEBx             string   `xml:"Body>IPS_KVMRedirectionSettingData>EnabledByMEBx"`
	RedirectionName  string   `xml:"Body>AMT_RedirectionService>Name"`
	CreationClass    string   `xml:"Body>AMT_RedirectionService>CreationClassName"`
	SystemName       string   `xml:"Body>AMT_RedirectionService>SystemName"`
	SystemClass      string   `xml:"Body>AMT_RedirectionService>SystemCreationClassName"`
}

type consoleServices struct {
	redirection base.WSManService[consoleReply]
	kvm         base.WSManService[consoleReply]
	bios        base.WSManService[consoleReply]
}

func newConsoleServices(c *client.Target, cm cim.Messages, am amtmsg.Messages) consoleServices {
	return consoleServices{
		redirection: base.WSManService[consoleReply]{Base: am.RedirectionService.Base},
		kvm:         base.WSManService[consoleReply]{Base: cm.KVMRedirectionSAP.Base},
		bios:        base.WSManService[consoleReply]{Base: ips.NewMessages(c).KVMRedirectionSettingData.Base},
	}
}

func (s consoleServices) getKVM() (consoleReply, error) {
	r, err := s.kvm.GetByName(kvmAccessPointName)
	if err != nil {
		return s.kvm.Get()
	}
	return r, nil
}

func (s consoleServices) getMEBx() (consoleReply, error) {
	r, err := s.bios.GetByInstanceID(kvmSettingsID)
	if err != nil {
		return s.bios.Get()
	}
	return r, nil
}

func (s consoleServices) getRedirection() (consoleReply, error) {
	r, err := s.redirection.GetByName(amtRedirectionName)
	if err != nil {
		return s.redirection.Get()
	}
	return r, nil
}

func consoleCapabilities(c *client.Target, cm cim.Messages, am amtmsg.Messages) amt.Capabilities {
	s := newConsoleServices(c, cm, am)
	r, err := s.redirection.Get()
	if err != nil {
		r = consoleReply{}
	}
	k, err := s.getKVM()
	if err != nil {
		k = consoleReply{}
	}
	m, err := s.getMEBx()
	if err != nil {
		m = consoleReply{}
	}
	return classifyConsoles(r, k, m)
}

func firmwareSwitch(v string) string {
	switch strings.TrimSpace(v) {
	case "true", "1":
		return "enabled"
	case "false", "0":
		return "disabled"
	default:
		return "unknown"
	}
}

func classifyConsoles(r, k, m consoleReply) amt.Capabilities {
	listener := firmwareSwitch(r.Listener)
	gate := func() string {
		switch listener {
		case "disabled":
			return "listener-disabled"
		case "enabled":
			return "enabled"
		default:
			return "unknown"
		}
	}
	desktop, serial := "unknown", "unknown"
	switch strings.TrimSpace(k.KVMState) {
	case "2", "6":
		desktop = gate() // Active or enabled and idle.
	case "3":
		desktop = "disabled"
	}
	if firmwareSwitch(m.MEBx) == "disabled" {
		desktop = "disabled-in-mebx"
	}
	switch strings.TrimSpace(r.RedirectionState) {
	case "32770", "32771":
		serial = gate()
	case "32768", "32769":
		serial = "disabled"
	}
	return amt.Capabilities{Desktop: desktop == "enabled", Serial: serial == "enabled", DesktopStatus: desktop, SerialStatus: serial, ListenerStatus: listener}
}
