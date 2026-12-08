package fleet

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
)

type Operation struct {
	ID              string `json:"id"`
	Action          string `json:"action"`
	Status          string `json:"status"`
	MachineID       string `json:"machineId"`
	TargetAddress   string `json:"targetAddress"`
	expectedAddress string
	ObservedPower   string     `json:"observedPower,omitempty"`
	ObservedAt      *time.Time `json:"observedAt,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}

const operationColumns = "id, action, status, machine_id, target_address, expected_address, observed_power, observed_at, created_at, updated_at"

func scanOperation(row *sql.Row) (Operation, error) {
	var o Operation
	var observed sql.NullInt64
	var created, updated int64
	err := row.Scan(&o.ID, &o.Action, &o.Status, &o.MachineID, &o.TargetAddress, &o.expectedAddress, &o.ObservedPower, &observed, &created, &updated)
	if observed.Valid {
		at := time.UnixMilli(observed.Int64).UTC()
		o.ObservedAt = &at
	}
	o.CreatedAt = time.UnixMilli(created).UTC()
	o.UpdatedAt = time.UnixMilli(updated).UTC()
	return o, err
}

func (s *Service) submitPower(ctx context.Context, actor, id, key, action, expectedAddress string) (Operation, error) {
	if action != "on" && action != "off" && action != "restart" {
		return Operation{}, badRequest("choose a supported AMT power action")
	}
	key = strings.TrimSpace(key)
	if key == "" || len(key) > 160 {
		return Operation{}, badRequest("provide a valid Idempotency-Key header")
	}
	if expectedAddress != "" {
		address, err := checkAddress(expectedAddress)
		if err != nil {
			return Operation{}, err
		}
		expectedAddress = address
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	o, err := scanOperation(s.db.QueryRowContext(ctx, "SELECT "+operationColumns+" FROM operations WHERE actor=? AND idempotency_key=?", actor, key))
	switch {
	case err == nil:
		if o.Action != action || o.MachineID != id || o.expectedAddress != expectedAddress {
			return Operation{}, conflict("that idempotency key was used for a different action")
		}
		return o, nil
	case !errors.Is(err, sql.ErrNoRows):
		return Operation{}, err
	}
	if s.closing {
		return Operation{}, unavailable("fleet service is stopping")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Operation{}, err
	}
	defer tx.Rollback()
	m, err := loadMachine(ctx, tx, id)
	if err != nil {
		return Operation{}, err
	}
	if expectedAddress != "" && m.Address != expectedAddress {
		return Operation{}, conflict("the AMT address changed after this power action was confirmed")
	}
	now := s.now()
	view := machineView(m, now)
	if !slices.Contains(view.PowerActions, action) {
		return Operation{}, conflict("that action is unavailable for the current AMT power state")
	}
	if _, busy := s.jobs[id]; busy {
		return Operation{}, conflict("an AMT operation is already running for this machine")
	}
	target, profile, err := s.target(ctx, tx, m)
	if err != nil {
		return Operation{}, err
	}
	if profile.paused {
		return Operation{}, conflict("the shared AMT login needs verification")
	}

	opID, err := randomID()
	if err != nil {
		return Operation{}, err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO operations(id, actor, idempotency_key, machine_id, revision, action, status, target_address,
			expected_address, initial_power, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, 'pending', ?, ?, ?, ?, ?)`, opID, actor, key, m.ID, m.Revision,
		action, m.Address, expectedAddress, m.Power, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return Operation{}, err
	}
	m.Power = "unknown"
	m.PowerObservedAt = nil
	m.NextRetryAt = &now
	if err := saveMachine(ctx, tx, m); err != nil {
		return Operation{}, err
	}
	if err := audit(ctx, tx, now, actor, m.ID, "power:"+action, "pending"); err != nil {
		return Operation{}, err
	}
	if err := tx.Commit(); err != nil {
		return Operation{}, err
	}
	o = Operation{ID: opID, MachineID: id, Action: action, Status: "pending", TargetAddress: m.Address, expectedAddress: expectedAddress, CreatedAt: now, UpdatedAt: now}
	s.jobs[id] = deviceJob{id: opID, actor: actor, mutation: true, revision: m.Revision}
	s.wg.Add(1)
	go s.dispatchPower(o, actor, target, profile)
	return o, nil
}

func (s *Service) dispatchPower(o Operation, actor string, target amt.Target, profile profileRecord) {
	defer s.wg.Done()
	ctx, cancel := context.WithTimeout(s.ctx, defaultPowerTimeout)
	err := s.driver.Power(ctx, target, o.Action)
	cancel()

	result := failureKind(err)
	status := "unknown"
	switch result {
	case "success":
		status = "accepted"
	case "auth", "trust", "identity", "unsupported", "rejected":
		status = "failed"
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.jobs, o.MachineID)
	s.count("power", "operator", result)
	s.signal()

	ctx, cancel = context.WithTimeout(context.Background(), defaultProbeTimeout)
	defer cancel()
	if s.recordPowerDispatch(ctx, o, actor, target, profile, status, result) != nil {
		// The durable pending claim is already reserved. Its receipt is treated
		// as uncertain after restart and is never used to redispatch.
		return
	}
}

func (s *Service) recordPowerDispatch(ctx context.Context, o Operation, actor string, target amt.Target, profile profileRecord, status, result string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.now()
	_, err = tx.ExecContext(ctx, "UPDATE operations SET status=?, updated_at=? WHERE id=? AND status='pending'", status, now.UnixMilli(), o.ID)
	if err != nil {
		return err
	}
	if result == "auth" || result == "trust" || result == "identity" {
		m, err := loadMachine(ctx, tx, o.MachineID)
		if err != nil {
			return err
		}
		if m.Revision == target.Revision {
			lastAttempt := m.LastAttemptAt
			applyObservation(&m, result, amt.Observation{}, now, now)
			m.LastAttemptAt = lastAttempt
			if m.ActiveAttemptID != "" {
				m.NextRetryAt = &now
			}
			if err := saveMachine(ctx, tx, m); err != nil {
				return err
			}
			if profile.ID != "" {
				if err := s.updateProfilePause(ctx, tx, profile.ID, profile.revision, result); err != nil {
					return err
				}
			}
		}
	}
	if err := audit(ctx, tx, now, actor, o.MachineID, "power:"+o.Action, status); err != nil {
		return err
	}
	return tx.Commit()
}

func reconcileOperations(ctx context.Context, db querier, m machineRecord, now time.Time) error {
	if m.Power != "on" && m.Power != "off" {
		return nil
	}
	const reconciliationWindow = time.Minute
	var id, action, status, initial, actor string
	err := db.QueryRowContext(ctx, `
		SELECT id, action, status, initial_power, actor FROM operations
		WHERE machine_id=? AND revision=? AND created_at>=?
		ORDER BY rowid DESC LIMIT 1`, m.ID, m.Revision, now.Add(-reconciliationWindow).UnixMilli()).Scan(&id, &action, &status, &initial, &actor)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || status != "accepted" && status != "unknown" {
		return err
	}

	// Only a new state matching an on/off intent supplies confirming evidence.
	// A reset can leave the same observed state and has no boot witness here.
	nextStatus := status
	if action == m.Power && initial != m.Power {
		nextStatus = "confirmed"
	}
	_, err = db.ExecContext(ctx, "UPDATE operations SET status=?, observed_power=?, observed_at=?, updated_at=? WHERE id=?",
		nextStatus, m.Power, now.UnixMilli(), now.UnixMilli(), id)
	if err != nil || nextStatus == status {
		return err
	}
	return audit(ctx, db, now, actor, m.ID, "power:"+action, nextStatus)
}
