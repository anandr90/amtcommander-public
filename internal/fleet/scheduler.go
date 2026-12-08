package fleet

import (
	"context"
	"errors"
	"hash/fnv"
	"strings"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
)

func failureKind(err error) string {
	if err == nil {
		return "success"
	}
	var failure *amt.Failure
	if errors.As(err, &failure) {
		switch failure.Kind {
		case "unreachable", "auth", "trust", "identity", "unsupported", "rejected", "unknown":
			return failure.Kind
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "unreachable"
	}
	return "unknown"
}

func safeObservation(observation amt.Observation, password string) amt.Observation {
	switch observation.Power {
	case "on", "off", "sleep":
	default:
		observation.Power = "unknown"
	}
	inventory := make(map[string]string, len(observation.Inventory))
	for name, value := range observation.Inventory {
		if name == "" || len(name) > 64 || len(value) > 1024 || password != "" && (strings.Contains(name, password) || strings.Contains(value, password)) {
			continue
		}
		inventory[name] = value
	}
	observation.Inventory = inventory
	return observation
}

func hardwareUUID(inventory map[string]string) string {
	// Intel GetUUID returns case-sensitive Base64. The value is an opaque identifier.
	return strings.TrimSpace(inventory["uuid"])
}

func stagger(id string, base time.Duration) time.Duration {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(id))
	return base * time.Duration(90+hash.Sum32()%21) / 100
}

func applyObservation(m *machineRecord, result string, observation amt.Observation, observedAt, now time.Time) {
	m.LastAttemptAt = &observedAt
	m.LastResult = result
	m.Power = "unknown"
	m.PowerObservedAt = nil
	m.Capabilities = amt.Capabilities{}
	m.CapabilitiesObservedAt = nil
	m.NextRetryAt = nil
	switch result {
	case "success":
		m.Status = "verified"
		m.LastSuccessAt = &observedAt
		m.Failures = 0
		m.Power = observation.Power
		if observation.Power != "unknown" {
			m.PowerObservedAt = &observedAt
			m.LastKnownPower = m.Power
			m.LastKnownPowerAt = &observedAt
		}
		m.Capabilities = observation.Capabilities
		m.CapabilitiesObservedAt = &observedAt
		if len(observation.Inventory) > 0 {
			if m.Inventory == nil {
				m.Inventory = make(map[string]string)
			}
			if m.InventoryFieldObservedAt == nil {
				m.InventoryFieldObservedAt = make(map[string]time.Time)
			}
			for key, value := range observation.Inventory {
				m.Inventory[key] = value
				m.InventoryFieldObservedAt[key] = observedAt
			}
			m.InventoryObservedAt = &observedAt
		}
		if uuid := hardwareUUID(observation.Inventory); uuid != "" {
			m.HardwareID = uuid
		}
		next := now.Add(stagger(m.ID, defaultPollInterval))
		m.NextRetryAt = &next
	case "auth", "trust", "identity":
		m.Status = "attention"
	default:
		m.Status = "pending"
		m.Failures = min(m.Failures+1, 6)
		delay := stagger(m.ID, 30*time.Second*(1<<(m.Failures-1)))
		next := now.Add(min(delay, 10*time.Minute))
		m.NextRetryAt = &next
	}
}

func (s *Service) beginRead(profileID string) bool {
	if profileID != "" && s.profileProbe[profileID] {
		return false
	}
	select {
	case s.readSlots <- struct{}{}:
		if profileID != "" {
			s.profileProbe[profileID] = true
		}
		return true
	default:
		return false
	}
}

func (s *Service) endRead(profileID string) {
	<-s.readSlots
	delete(s.profileProbe, profileID)
}

func (s *Service) updateProfilePause(ctx context.Context, db querier, id string, revision int64, result string) error {
	switch result {
	case "auth", "success":
		_, err := db.ExecContext(ctx, "UPDATE profiles SET paused=? WHERE id=? AND revision=?", result == "auth", id, revision)
		return err
	default:
		return nil
	}
}

func (s *Service) schedule() {
	defer s.wg.Done()
	ticker := time.NewTicker(schedulerInterval)
	defer ticker.Stop()
	for {
		s.pollDue()
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		case <-s.wake:
		}
	}
}

func (s *Service) pollDue() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return
	}
	now := s.now()
	s.pruneDrafts(now)
	if len(s.readSlots) == cap(s.readSlots) {
		return
	}
	machines, err := loadMachines(s.ctx, s.db, `
		SELECT m.state FROM machines m LEFT JOIN profiles p ON p.id=m.profile_id
		WHERE m.due_at<=? AND (p.paused IS NULL OR p.paused=0 OR m.manual=1)
		ORDER BY m.due_at, m.id`, now.UnixMilli())
	if err != nil {
		return
	}
	for _, m := range machines {
		if len(s.readSlots) == cap(s.readSlots) {
			break
		}
		_ = s.startProbe(s.ctx, m)
	}
}

func (s *Service) queueProbe(ctx context.Context, actor, id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return "", unavailable("fleet service is stopping")
	}
	m, err := loadMachine(ctx, s.db, id)
	if err != nil {
		return "", err
	}
	if job, exists := s.jobs[id]; exists && job.revision == m.Revision {
		switch {
		case job.source == "draft":
			return "", conflict("a draft machine check is already running")
		case !job.mutation:
			return job.id, nil
		}
	}
	if m.ActiveAttemptID != "" {
		return m.ActiveAttemptID, nil
	}
	m.ActiveAttemptID, err = randomID()
	if err != nil {
		return "", err
	}
	m.AttemptSource = "manual"
	m.AttemptActor = actor
	now := s.now()
	m.NextRetryAt = &now
	if err := saveMachine(ctx, s.db, m); err != nil {
		return "", err
	}
	_ = s.startProbe(s.ctx, m)
	s.signal()
	return m.ActiveAttemptID, nil
}

func (s *Service) startProbe(ctx context.Context, m machineRecord) error {
	if _, busy := s.jobs[m.ID]; busy {
		return nil
	}
	if m.ProfileID != "" {
		if s.profileProbe[m.ProfileID] {
			return nil
		}
		p, err := lookupProfile(ctx, s.db, m.ProfileID)
		if err != nil {
			return err
		}
		if p.paused && m.AttemptSource != "manual" {
			return nil
		}
	}
	target, profile, err := s.target(ctx, s.db, m)
	if err != nil {
		return err
	}
	if !s.beginRead(m.ProfileID) {
		return nil
	}
	if m.ActiveAttemptID == "" {
		m.ActiveAttemptID, err = randomID()
		if err != nil {
			s.endRead(m.ProfileID)
			return err
		}
		m.AttemptSource = "scheduled"
		m.AttemptActor = "scheduler"
	}
	now := s.now()
	m.LastAttemptAt = &now
	m.NextRetryAt = nil
	if err := saveMachine(ctx, s.db, m); err != nil {
		s.endRead(m.ProfileID)
		return err
	}
	job := deviceJob{id: m.ActiveAttemptID, source: m.AttemptSource, actor: m.AttemptActor, revision: m.Revision}
	s.jobs[m.ID] = job
	s.wg.Add(1)
	go s.finishProbe(m, target, profile, job)
	return nil
}

func (s *Service) finishProbe(m machineRecord, target amt.Target, profile profileRecord, job deviceJob) {
	defer s.wg.Done()
	ctx, cancel := context.WithTimeout(s.ctx, defaultProbeTimeout)
	observation, probeErr := s.driver.Probe(ctx, target)
	cancel()
	observation = safeObservation(observation, target.Password)
	result := failureKind(probeErr)
	if result == "unsupported" || result == "rejected" {
		result = "unknown"
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.endRead(m.ProfileID)
	delete(s.jobs, m.ID)
	s.signal()
	s.count("probe", job.source, result)
	if s.closing {
		return
	}
	if err := s.recordProbe(s.ctx, m, profile, job, result, observation); err != nil {
		// Keep an interrupted read reclaimable in this process. Startup also
		// recovers the durable claim if this attempt could not be rescheduled.
		current, loadErr := loadMachine(s.ctx, s.db, m.ID)
		if loadErr == nil && current.ActiveAttemptID == job.id {
			due := s.now().Add(schedulerInterval)
			current.NextRetryAt = &due
			_ = saveMachine(s.ctx, s.db, current)
		}
	}
}

func (s *Service) recordProbe(ctx context.Context, m machineRecord, profile profileRecord, job deviceJob, result string, observation amt.Observation) error {
	now := s.now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := loadMachine(ctx, tx, m.ID)
	if err != nil {
		return err
	}
	if current.Revision != job.revision || current.ActiveAttemptID != job.id {
		return nil
	}
	if result == "success" {
		err = sameIdentity(ctx, tx, current, current.Address, hardwareUUID(observation.Inventory))
		var problem *apiProblem
		if errors.As(err, &problem) {
			result = "identity"
		} else if err != nil {
			return err
		}
	}
	if m.ProfileID != "" {
		if err := s.updateProfilePause(ctx, tx, profile.ID, profile.revision, result); err != nil {
			return err
		}
	}
	attemptAt := now
	if current.LastAttemptAt != nil {
		attemptAt = *current.LastAttemptAt
	}
	applyObservation(&current, result, observation, now, now)
	current.LastAttemptAt = &attemptAt
	current.ActiveAttemptID = ""
	current.AttemptActor = ""
	current.AttemptSource = ""
	if err := saveMachine(ctx, tx, current); err != nil {
		return err
	}
	if result == "success" {
		if err := reconcileOperations(ctx, tx, current, now); err != nil {
			return err
		}
	}
	if err := audit(ctx, tx, now, job.actor, m.ID, "machine-probe", result); err != nil {
		return err
	}
	return tx.Commit()
}
