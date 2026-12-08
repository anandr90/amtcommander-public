package device

import (
	"context"
	"encoding/xml"
	"fmt"
	"strings"

	"github.com/anandr90/amtcommander-public/internal/amt"
	amtmsg "github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/amt"
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/cim"
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/cim/kvm"
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/client"
)

// Intel requires the four immutable instance keys when updating ListenerEnabled.
// Sending only these keys and the listener flag leaves the SOL and IDER state
// and other firmware settings outside of the write.
type listenerEnableRequest struct {
	XMLName       xml.Name `xml:"h:AMT_RedirectionService"`
	H             string   `xml:"xmlns:h,attr"`
	Name          string   `xml:"h:Name"`
	CreationClass string   `xml:"h:CreationClassName"`
	SystemName    string   `xml:"h:SystemName"`
	SystemClass   string   `xml:"h:SystemCreationClassName"`
	Enabled       bool     `xml:"h:ListenerEnabled"`
}

// EnableKVM enables the network KVM access point and, if separately authorized,
// the listener shared by all redirection modes.
func (d Driver) EnableKVM(ctx context.Context, t amt.Target, allowListener bool) (amt.Capabilities, error) {
	ws, closeConn, err := d.verifiedMutationWSMan(ctx, t)
	if err != nil {
		return amt.Capabilities{}, err
	}
	defer closeConn()
	cm, am := cim.NewMessages(ws), amtmsg.NewMessages(ws)
	s := newConsoleServices(ws, cm, am)

	bios, err := s.getMEBx()
	if err != nil {
		return amt.Capabilities{}, kvmReadFailure(err, "Could not read KVM permission from AMT.")
	}
	switch firmwareSwitch(bios.MEBx) {
	case "disabled":
		return amt.Capabilities{}, &amt.Failure{Kind: "rejected", Message: "KVM is disabled in Intel MEBx. Enable it on the device before continuing."}
	case "unknown":
		return amt.Capabilities{}, kvmUnconfirmed("AMT did not explicitly report that MEBx permits KVM.")
	}
	desktop, err := s.getKVM()
	if err != nil {
		return amt.Capabilities{}, kvmReadFailure(err, "Could not read the AMT KVM interface state.")
	}
	if state := strings.TrimSpace(desktop.KVMState); state != "3" && !kvmIsEnabled(desktop) {
		return amt.Capabilities{}, kvmUnconfirmed("AMT did not report a recognized KVM interface state.")
	}
	listener, err := s.getRedirection()
	if err != nil {
		return amt.Capabilities{}, kvmReadFailure(err, "Could not read the shared AMT redirection listener.")
	}
	originalRedirection := strings.TrimSpace(listener.RedirectionState)
	switch originalRedirection {
	case "32768", "32769", "32770", "32771":
	default:
		return amt.Capabilities{}, kvmUnconfirmed("AMT did not report a recognized SOL and storage redirection state.")
	}
	switch firmwareSwitch(listener.Listener) {
	case "unknown":
		return amt.Capabilities{}, kvmUnconfirmed("AMT did not report whether the shared redirection listener is enabled.")
	case "disabled":
		if !allowListener {
			return amt.Capabilities{}, &amt.Failure{Kind: "rejected", Message: "Confirm enabling the shared AMT redirection listener before continuing."}
		}
		if !listenerHasKeys(listener) {
			return amt.Capabilities{}, kvmUnconfirmed("AMT did not report the shared redirection listener's instance keys.")
		}
	}

	if !kvmIsEnabled(desktop) {
		reply, err := dispatchOnce(ws, func() (kvm.Response, error) {
			return cm.KVMRedirectionSAP.RequestStateChange(kvm.RedirectionSAPEnable)
		})
		if err != nil {
			return amt.Capabilities{}, kvmWriteFailure(err, "enable the KVM interface", "")
		}
		if err := kvmEnableReceipt(reply.XMLOutput); err != nil {
			return amt.Capabilities{}, err
		}
		desktop, err = s.getKVM()
		if err != nil || !kvmIsEnabled(desktop) {
			return amt.Capabilities{}, kvmUnconfirmed("AMT accepted the KVM change, but the KVM interface is not confirmed enabled. Refresh the firmware state before trying again.")
		}
		// Intel requires the KVM interface to be enabled before changing the
		// listener. Read its latest state after confirming the KVM transition.
		listener, err = s.getRedirection()
		if err != nil || strings.TrimSpace(listener.RedirectionState) != originalRedirection {
			return amt.Capabilities{}, kvmUnconfirmed("The KVM interface is enabled, but the SOL and storage redirection state could not be reconfirmed.")
		}
	}

	switch firmwareSwitch(listener.Listener) {
	case "enabled":
		return classifyConsoles(listener, desktop, bios), nil
	case "disabled":
		if !allowListener || !listenerHasKeys(listener) {
			return amt.Capabilities{}, kvmUnconfirmed("The KVM interface is enabled, but the shared redirection listener still needs confirmation.")
		}
	default:
		return amt.Capabilities{}, kvmUnconfirmed("The KVM interface is enabled, but the shared redirection listener state is unknown.")
	}

	req := &listenerEnableRequest{
		Name: listener.RedirectionName, CreationClass: listener.CreationClass,
		SystemName: listener.SystemName, SystemClass: listener.SystemClass, Enabled: true,
	}
	if _, err := dispatchOnce(ws, func() (consoleReply, error) { return s.redirection.Put(req) }); err != nil {
		return amt.Capabilities{}, kvmWriteFailure(err, "enable the shared redirection listener", "The KVM interface is enabled. ")
	}
	listener, err = s.getRedirection()
	if err != nil || firmwareSwitch(listener.Listener) != "enabled" || strings.TrimSpace(listener.RedirectionState) != originalRedirection {
		return amt.Capabilities{}, kvmUnconfirmed("The KVM interface is enabled, but the shared listener and unchanged SOL and storage settings could not be confirmed.")
	}

	return classifyConsoles(listener, desktop, bios), nil
}

func listenerHasKeys(r consoleReply) bool {
	return r.RedirectionName == amtRedirectionName && r.CreationClass == "AMT_RedirectionService" &&
		strings.TrimSpace(r.SystemName) != "" && r.SystemClass == "CIM_ComputerSystem"
}

func kvmIsEnabled(r consoleReply) bool {
	switch strings.TrimSpace(r.KVMState) {
	case "2", "6":
		return true
	default:
		return false
	}
}

func kvmEnableReceipt(body string) error {
	var reply struct {
		Value *kvm.ReturnValue `xml:"Body>RequestStateChange_OUTPUT>ReturnValue"`
	}
	if err := xml.Unmarshal([]byte(body), &reply); err != nil || reply.Value == nil {
		return kvmUnconfirmed("AMT did not return a KVM enable receipt. Refresh the firmware state before trying again.")
	}
	switch *reply.Value {
	case kvm.ReturnValueCompletedNoError, kvm.ReturnValueMethodParametersChecked:
		return nil
	case kvm.ReturnValueTimeout:
		return kvmUnconfirmed("AMT reported a timeout while enabling KVM. Refresh the firmware state before trying again.")
	default:
		return &amt.Failure{Kind: "rejected", Message: fmt.Sprintf("AMT rejected the KVM change (code %d).", *reply.Value)}
	}
}

func dispatchOnce[T any](ws *client.Target, dispatch func() (T, error)) (T, error) {
	transport := ws.Transport
	ws.Transport = &oneDispatch{next: transport}
	defer func() { ws.Transport = transport }()
	return dispatch()
}

func kvmReadFailure(err error, message string) error {
	if classify(err).Kind == "auth" {
		return &amt.Failure{Kind: "rejected", Message: "The AMT login was verified, but firmware denied access to the KVM settings."}
	}
	return kvmUnconfirmed(message)
}

func kvmWriteFailure(err error, action, prefix string) error {
	if classify(err).Kind == "auth" {
		return &amt.Failure{Kind: "rejected", Message: prefix + "Firmware denied permission to " + action + "."}
	}
	return kvmUnconfirmed(prefix + "AMT did not confirm the request to " + action + ". Refresh the firmware state before trying again.")
}

func kvmUnconfirmed(message string) error {
	return &amt.Failure{Kind: "unknown", Message: message}
}
