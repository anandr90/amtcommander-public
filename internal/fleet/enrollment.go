package fleet

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"strings"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
)

type checkInput struct {
	MachineID string `json:"machineId"`
	Name      string `json:"name"`
	Address   string `json:"address"`
	ProfileID string `json:"profileId"`
	Username  string `json:"username"`
	Password  string `json:"password"`
}

type checkResult struct {
	amt.Observation
	CheckID string `json:"checkId"`
	Result  string `json:"result"`
}

type checkedDraft struct {
	actor           string
	expires         time.Time
	at              time.Time
	machineID       string
	machineRevision int64
	name            string
	address         string
	profileID       string
	profileRevision int64
	credentials     login
	newOverride     bool
	result          checkResult
}

func checkAddress(input string) (string, error) {
	address := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(input), "."))
	if ip, err := netip.ParseAddr(address); err == nil && ip.Zone() == "" {
		return ip.Unmap().String(), nil
	}
	if address == "" || len(address) > 253 {
		return "", badRequest("enter an AMT hostname or IP address")
	}
	for _, label := range strings.Split(address, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", badRequest("enter an AMT hostname or IP address")
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return "", badRequest("enter an AMT hostname or IP address")
			}
		}
	}
	return address, nil
}

func (s *Service) checkDraft(ctx context.Context, actor string, input checkInput) (checkResult, error) {
	address, err := checkAddress(input.Address)
	if err != nil {
		return checkResult{}, err
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = address
	}
	if len(name) > 120 {
		return checkResult{}, badRequest("machine name is too long")
	}
	id, err := randomID()
	if err != nil {
		return checkResult{}, err
	}
	s.mu.Lock()
	draft, target, err := s.beginDraft(ctx, actor, id, name, address, input)
	s.mu.Unlock()
	if err != nil {
		return checkResult{}, err
	}
	defer s.wg.Done()

	probeCtx, cancel := context.WithTimeout(ctx, defaultProbeTimeout)
	stop := context.AfterFunc(s.ctx, cancel)
	observation, probeErr := s.driver.Probe(probeCtx, target)
	stop()
	cancel()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.endRead(draft.profileID)
	if draft.machineID != "" {
		delete(s.jobs, draft.machineID)
	}
	s.signal()
	if s.closing || ctx.Err() != nil {
		return checkResult{}, unavailable("the machine check was interrupted")
	}
	result := failureKind(probeErr)
	if result == "unsupported" || result == "rejected" {
		result = "unknown"
	}
	s.count("probe", "draft", result)
	now := s.now()
	draft.at = now
	draft.expires = now.Add(draftTTL)
	draft.result = checkResult{Result: result, Observation: amt.Observation{Power: "unknown"}}
	if draft.profileID != "" {
		if err := s.updateProfilePause(ctx, s.db, draft.profileID, draft.profileRevision, result); err != nil {
			return checkResult{}, err
		}
	}
	if err := audit(ctx, s.db, now, actor, address, "machine-check", result); err != nil {
		return checkResult{}, err
	}
	if result != "success" && result != "unreachable" {
		return draft.result, nil
	}
	if err := s.checkDraftRevision(ctx, s.db, draft); err != nil {
		return checkResult{}, err
	}
	if result == "success" {
		draft.result.Observation = safeObservation(observation, target.Password)
	}
	m := machineRecord{}
	if draft.machineID != "" {
		m, err = loadMachine(ctx, s.db, draft.machineID)
		if err != nil {
			return checkResult{}, err
		}
	}
	if err = sameIdentity(ctx, s.db, m, address, hardwareUUID(draft.result.Inventory)); err != nil {
		return checkResult{}, err
	}
	s.pruneDrafts(now)
	if len(s.drafts) >= maxDrafts {
		return checkResult{}, unavailable("too many machine checks are waiting to be saved")
	}
	draft.result.CheckID = id
	s.drafts[id] = draft
	return draft.result, nil
}

func (s *Service) beginDraft(ctx context.Context, actor, id, name, address string, input checkInput) (checkedDraft, amt.Target, error) {
	draft := checkedDraft{actor: actor, machineID: input.MachineID, name: name, address: address, profileID: input.ProfileID}
	var m machineRecord
	if s.closing {
		return draft, amt.Target{}, unavailable("fleet service is stopping")
	}
	if input.MachineID != "" {
		var err error
		m, err = loadMachine(ctx, s.db, input.MachineID)
		if err != nil {
			return draft, amt.Target{}, err
		}
		draft.machineRevision = m.Revision
		if _, inFlight := s.jobs[m.ID]; inFlight {
			return draft, amt.Target{}, conflict("a machine operation is already running")
		}
	}
	if err := sameIdentity(ctx, s.db, m, address, ""); err != nil {
		return draft, amt.Target{}, err
	}

	credentials := login{Username: strings.TrimSpace(input.Username), Password: input.Password}
	switch {
	case input.ProfileID != "":
		if input.Username != "" || input.Password != "" {
			return draft, amt.Target{}, badRequest("choose either a shared login or a machine-specific login")
		}
		p, err := lookupProfile(ctx, s.db, input.ProfileID)
		if err != nil {
			return draft, amt.Target{}, err
		}
		draft.profileRevision = p.revision
		credentials, err = s.keys.get(ctx, s.db, "profile:"+p.ID, p.revision)
		if err != nil {
			return draft, amt.Target{}, err
		}
	case input.Password != "":
		if !validLogin(credentials) {
			return draft, amt.Target{}, badRequest("enter a username and password")
		}
		draft.newOverride = true
		draft.credentials = credentials
	default:
		if m.ID == "" || m.ProfileID != "" || m.OverrideRevision == 0 || m.Address != address {
			return draft, amt.Target{}, badRequest("enter a machine-specific username and password")
		}
		var err error
		credentials, err = s.keys.get(ctx, s.db, "machine:"+m.ID, m.OverrideRevision)
		if err != nil {
			return draft, amt.Target{}, err
		}
		if input.Username != "" && input.Username != credentials.Username {
			return draft, amt.Target{}, badRequest("enter the password for the new AMT username")
		}
	}

	if !s.beginRead(input.ProfileID) {
		return draft, amt.Target{}, unavailable("all AMT check workers or this shared login are busy")
	}
	if m.ID != "" {
		s.jobs[m.ID] = deviceJob{id: id, source: "draft", revision: m.Revision}
	}
	s.wg.Add(1)
	return draft, amt.Target{ID: m.ID, Address: address, Username: credentials.Username, Password: credentials.Password, Revision: m.Revision}, nil
}

func (s *Service) pruneDrafts(now time.Time) {
	for id, draft := range s.drafts {
		if !now.Before(draft.expires) {
			delete(s.drafts, id)
		}
	}
}

func validLogin(credentials login) bool {
	return credentials.Username != "" && len(credentials.Username) <= 255 &&
		credentials.Password != "" && len(credentials.Password) <= 1024 &&
		!strings.ContainsAny(credentials.Username, "\x00\r\n") && !strings.ContainsAny(credentials.Password, "\x00\r\n")
}

func (s *Service) checkDraftRevision(ctx context.Context, db querier, draft checkedDraft) error {
	if draft.machineID != "" {
		m, err := loadMachine(ctx, db, draft.machineID)
		if err != nil {
			return err
		}
		if m.Revision != draft.machineRevision {
			return conflict("the machine configuration changed during the check")
		}
	}
	if draft.profileID != "" {
		p, err := lookupProfile(ctx, db, draft.profileID)
		if errors.Is(err, sql.ErrNoRows) || err == nil && (p.revision != draft.profileRevision || p.paused && draft.result.Result == "success") {
			return conflict("the shared AMT login changed during the check")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) commitDraft(ctx context.Context, actor, machineID, checkID string) (Machine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.pruneDrafts(now)
	draft, exists := s.drafts[checkID]
	if !exists || draft.actor != actor || draft.machineID != machineID {
		return Machine{}, conflict("test this machine configuration before saving")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Machine{}, err
	}
	defer tx.Rollback()
	if err := s.checkDraftRevision(ctx, tx, draft); err != nil {
		return Machine{}, err
	}
	var m machineRecord
	if machineID != "" {
		m, err = loadMachine(ctx, tx, machineID)
		if err != nil {
			return Machine{}, err
		}
		if job, busy := s.jobs[m.ID]; busy && job.mutation {
			return Machine{}, conflict("wait for the current machine operation to finish before editing the machine configuration")
		}
	} else {
		m.ID, err = randomID()
		if err != nil {
			return Machine{}, err
		}
	}
	uuid := hardwareUUID(draft.result.Inventory)
	if err := sameIdentity(ctx, tx, m, draft.address, uuid); err != nil {
		return Machine{}, err
	}

	m.Name = draft.name
	m.Address = draft.address
	m.ProfileID = draft.profileID
	m.Revision++
	m.TrustRevision = s.trust
	if draft.newOverride {
		m.OverrideRevision++
		if err := s.keys.put(ctx, tx, "machine:"+m.ID, m.OverrideRevision, draft.credentials); err != nil {
			return Machine{}, err
		}
	} else if m.ProfileID != "" && m.OverrideRevision != 0 {
		if _, err := tx.ExecContext(ctx, "DELETE FROM credentials WHERE id=?", "machine:"+m.ID); err != nil {
			return Machine{}, err
		}
		m.OverrideRevision = 0
	}
	applyObservation(&m, draft.result.Result, draft.result.Observation, draft.at, now)
	m.ActiveAttemptID = ""
	m.AttemptActor = ""
	m.AttemptSource = ""
	if err := saveMachine(ctx, tx, m); err != nil {
		return Machine{}, err
	}
	if err := audit(ctx, tx, now, actor, m.ID, "save-machine", draft.result.Result); err != nil {
		return Machine{}, err
	}
	if err := tx.Commit(); err != nil {
		return Machine{}, err
	}
	delete(s.drafts, checkID)
	s.signal()
	return machineView(m, now), nil
}
