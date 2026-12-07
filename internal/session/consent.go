package session

import (
	"context"
	"errors"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/ips"
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/ips/optin"
)

var (
	errConsentPending = errors.New("AMT already has a consent request or session. Wait for it to end before connecting.")
	errConsentStatus  = errors.New("AMT consent policy could not be verified")
	errConsentRequest = errors.New("AMT could not start the on-site consent request")
	errConsentEnd     = errors.New("AMT ended the consent request. Connect again to request a new code.")
	errConsentCode    = errors.New("AMT rejected that code. Check the six digits shown on site.")
	errConsentNetwork = errors.New("AMT management service could not be reached")
)

// Intel's opt-in policy applies to KVM, storage redirection and boot options.
// Serial uses the firmware's independent redirection authentication.
func (b *Broker) requestConsent(ctx context.Context, target amt.Target, mode string) (time.Duration, devicePeer, error) {
	if b.opts.Simulated || mode == serial {
		return 0, devicePeer{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	ws, peer, closeConnection, err := b.openManagement(ctx, target, devicePeer{})
	if err != nil {
		return 0, devicePeer{}, err
	}
	defer closeConnection()
	service := ips.NewMessages(ws).OptInService
	response, err := service.Get()
	settings := response.Body.GetAndPutResponse
	if err != nil || settings.XMLName.Local == "" {
		return 0, devicePeer{}, errConsentStatus
	}
	switch optin.OptInRequired(settings.OptInRequired) {
	case optin.OptInRequiredNone:
		return 0, peer, nil
	case optin.OptInRequiredKVM, optin.OptInRequiredAll:
	default:
		return 0, devicePeer{}, errConsentStatus
	}
	if settings.OptInState != int(optin.NotStarted) {
		return 0, devicePeer{}, errConsentPending
	}
	if b.opts.Legacy {
		preventConsentReplay(ws)
	}
	start, err := service.StartOptIn()
	if err != nil || start.Body.StartOptInResponse.XMLName.Local == "" || start.Body.StartOptInResponse.ReturnValue != 0 {
		return 0, devicePeer{}, errConsentRequest
	}
	seconds := settings.OptInDisplayTimeout
	if seconds < 10 || seconds > 4095 {
		seconds = 120
	}
	return min(time.Duration(seconds)*time.Second, 5*time.Minute), peer, nil
}

func (b *Broker) confirmConsent(ctx context.Context, target amt.Target, prior devicePeer, code int) error {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	ws, _, closeConnection, err := b.openManagement(ctx, target, prior)
	if err != nil {
		return err
	}
	defer closeConnection()
	if b.opts.Legacy {
		preventConsentReplay(ws)
	}
	reply, err := ips.NewMessages(ws).OptInService.SendOptInCode(code)
	if err != nil || reply.Body.SendOptInCodeResponse.XMLName.Local == "" {
		return errConsentEnd
	}
	switch reply.Body.SendOptInCodeResponse.ReturnValue {
	case 0:
		return nil
	case 2057, 2066: // PT_STATUS_DATA_MISSING, PT_STATUS_INVALID_CREDENTIALS
		return errConsentCode
	default:
		return errConsentEnd
	}
}

func (b *Broker) cancelConsent(target amt.Target, prior devicePeer) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ws, _, closeConnection, err := b.openManagement(ctx, target, prior)
	if err != nil {
		return
	}
	defer closeConnection()
	if b.opts.Legacy {
		preventConsentReplay(ws)
	}
	_, _ = ips.NewMessages(ws).OptInService.CancelOptIn()
}
