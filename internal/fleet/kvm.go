package fleet

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
)

func (s *Service) enableKVM(w http.ResponseWriter, r *http.Request, actor string) error {
	var input struct {
		ExpectedAddress string `json:"expectedAddress"`
		AllowListener   bool   `json:"allowListener"`
	}
	if err := readJSON(w, r, &input); err != nil {
		return err
	}
	id := r.PathValue("id")
	target, profile, err := s.reserveKVM(r.Context(), actor, id, input.ExpectedAddress, input.AllowListener)
	if err != nil {
		return err
	}
	defer s.wg.Done()
	// A browser closing after submitting the confirmation does not cancel readback.
	ctx, cancel := context.WithTimeout(s.ctx, 20*time.Second)
	caps, deviceErr := s.driver.EnableKVM(ctx, target, input.AllowListener)
	cancel()
	if deviceErr == nil && (!caps.Desktop || caps.DesktopStatus != "enabled" || caps.ListenerStatus != "enabled") {
		deviceErr = &amt.Failure{Kind: "unknown", Message: "Firmware did not confirm KVM and its listener. Use Retry now in Details to check again."}
	}
	view, err := s.finishKVM(actor, target, profile, caps, deviceErr)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, view)
	return nil
}

func (s *Service) reserveKVM(ctx context.Context, actor, id, address string, allowListener bool) (amt.Target, profileRecord, error) {
	var target amt.Target
	var profile profileRecord
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return target, profile, unavailable("fleet service is stopping")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return target, profile, err
	}
	defer tx.Rollback()
	m, err := loadMachine(ctx, tx, id)
	if err != nil {
		return target, profile, err
	}
	if address == "" || m.Address != address {
		return target, profile, conflict("review the machine address before enabling KVM")
	}
	if _, busy := s.jobs[id]; busy || m.ActiveAttemptID != "" {
		return target, profile, conflict("an AMT operation is already in progress. Try again when it finishes")
	}
	now := s.now()
	view := machineView(m, now)
	c := view.Capabilities
	if !view.CapabilitiesCurrent || m.HardwareID == "" || (c.DesktopStatus != "disabled" && c.DesktopStatus != "listener-disabled" && c.DesktopStatus != "enabled") || (c.ListenerStatus != "enabled" && c.ListenerStatus != "disabled") {
		return target, profile, conflict("KVM needs a current, remotely configurable firmware reading. Check Details and use Retry now")
	}
	if c.ListenerStatus == "disabled" && !allowListener {
		return target, profile, conflict("confirm enabling the shared AMT redirection listener on this machine")
	}
	target, profile, err = s.target(ctx, tx, m)
	if err != nil {
		return target, profile, err
	}
	if profile.paused {
		return target, profile, conflict("the shared AMT login needs verification")
	}
	// If the process stops mid-write, the next poll reads the firmware. A write
	// is never replayed, and the old desktop flag cannot authorize a new session.
	m.Capabilities.Desktop = false
	m.Capabilities.DesktopStatus = "unknown"
	m.CapabilitiesObservedAt = nil
	m.NextRetryAt = &now
	if err = saveMachine(ctx, tx, m); err != nil {
		return target, profile, err
	}
	if err = audit(ctx, tx, now, actor, id, "enable-kvm", "requested"); err != nil {
		return target, profile, err
	}
	if err = tx.Commit(); err != nil {
		return target, profile, err
	}
	s.jobs[id] = deviceJob{actor: actor, source: "enable-kvm", revision: m.Revision, mutation: true}
	s.wg.Add(1)
	return target, profile, nil
}

func (s *Service) finishKVM(actor string, target amt.Target, profile profileRecord, caps amt.Capabilities, deviceErr error) (Machine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() { delete(s.jobs, target.ID); s.signal() }()
	result := failureKind(deviceErr)
	s.count("enable-kvm", "operator", result)
	ctx, cancel := context.WithTimeout(context.Background(), defaultProbeTimeout)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Machine{}, err
	}
	defer tx.Rollback()
	m, err := loadMachine(ctx, tx, target.ID)
	if err != nil {
		return Machine{}, err
	}
	if m.Revision != target.Revision {
		return Machine{}, conflict("the machine configuration changed while enabling KVM. Refresh its details")
	}
	now := s.now()
	switch result {
	case "success":
		m.Capabilities = caps
		m.CapabilitiesObservedAt = &now
	case "auth", "identity", "trust":
		at := m.LastAttemptAt
		applyObservation(&m, result, amt.Observation{}, now, now)
		m.LastAttemptAt = at
		if m.ActiveAttemptID != "" {
			m.NextRetryAt = &now
		}
		if profile.ID != "" {
			if err = s.updateProfilePause(ctx, tx, profile.ID, profile.revision, result); err != nil {
				return Machine{}, err
			}
		}
	}
	if err = saveMachine(ctx, tx, m); err != nil {
		return Machine{}, err
	}
	if err = audit(ctx, tx, now, actor, m.ID, "enable-kvm", result); err != nil {
		return Machine{}, err
	}
	if profile.ID != "" {
		if profile, err = lookupProfile(ctx, tx, profile.ID); err != nil {
			return Machine{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return Machine{}, err
	}
	if deviceErr != nil {
		var failure *amt.Failure
		if errors.As(deviceErr, &failure) && failure.Message != "" {
			return Machine{}, conflict(failure.Message)
		}
		return Machine{}, unavailable("firmware did not confirm KVM. Use Retry now in Details to check its state")
	}
	return pausedMachineView(machineView(m, now), profile.paused), nil
}
