package fleet

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

type apiProblem struct {
	status  int
	message string
}

func (p *apiProblem) Error() string { return p.message }

func badRequest(message string) error { return &apiProblem{http.StatusBadRequest, message} }
func conflict(message string) error   { return &apiProblem{http.StatusConflict, message} }
func unavailable(message string) error {
	return &apiProblem{http.StatusServiceUnavailable, message}
}

type route func(http.ResponseWriter, *http.Request, string) error

func (s *Service) route(handle route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		actor := strings.TrimSpace(s.actor(r))
		if actor == "" || len(actor) > 255 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
			return
		}
		if err := handle(w, r, actor); err != nil {
			var problem *apiProblem
			status, message := http.StatusInternalServerError, "could not complete the fleet operation"
			switch {
			case errors.As(err, &problem):
				status, message = problem.status, problem.message
			case errors.Is(err, sql.ErrNoRows):
				status, message = http.StatusNotFound, "fleet record not found"
			case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
				status, message = http.StatusServiceUnavailable, "fleet operation interrupted"
			}
			writeJSON(w, status, map[string]string{"error": message})
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func readJSON(w http.ResponseWriter, r *http.Request, value any) error {
	reader := http.MaxBytesReader(w, r.Body, 16*1024)
	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return badRequest("invalid fleet request body")
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		return badRequest("invalid fleet request body")
	}
	return nil
}

// Register installs the JSON fleet API. Authentication and same-origin request
// validation must also cover the application and session endpoints at ingress.
func (s *Service) Register(mux *http.ServeMux, endMachineSessions func(string)) {
	mux.HandleFunc("GET /api/profiles", s.route(s.listProfiles))
	mux.HandleFunc("POST /api/profiles", s.route(s.writeProfile))
	mux.HandleFunc("PUT /api/profiles/{id}", s.route(s.writeProfile))
	mux.HandleFunc("DELETE /api/profiles/{id}", s.route(s.deleteProfile))
	mux.HandleFunc("GET /api/machines", s.route(s.listMachines))
	mux.HandleFunc("DELETE /api/machines/{id}", s.route(func(w http.ResponseWriter, r *http.Request, actor string) error {
		var input struct {
			Name    string `json:"expectedName"`
			Address string `json:"expectedAddress"`
		}
		if err := readJSON(w, r, &input); err != nil {
			return err
		}
		id := r.PathValue("id")
		if err := s.removeMachine(r.Context(), actor, id, input.Name, input.Address); err != nil {
			return err
		}
		if endMachineSessions != nil {
			endMachineSessions(id)
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}))
	mux.HandleFunc("GET /api/machines/{id}", s.route(s.getMachine))
	mux.HandleFunc("POST /api/machines", s.route(s.writeMachine))
	mux.HandleFunc("PUT /api/machines/{id}", s.route(s.writeMachine))
	mux.HandleFunc("POST /api/machine-checks", s.route(s.runCheck))
	mux.HandleFunc("POST /api/machines/{id}/retry", s.route(s.retryMachine))
	mux.HandleFunc("POST /api/machines/{id}/kvm/enable", s.route(s.enableKVM))
	mux.HandleFunc("POST /api/machines/{id}/power-actions", s.route(s.powerAction))
	mux.HandleFunc("GET /api/operations/{id}", s.route(s.getOperation))
}

func (s *Service) listProfiles(w http.ResponseWriter, r *http.Request, _ string) error {
	profiles, err := s.profiles(r.Context())
	if err == nil {
		writeJSON(w, http.StatusOK, profiles)
	}
	return err
}

func (s *Service) writeProfile(w http.ResponseWriter, r *http.Request, actor string) error {
	var input profileInput
	if err := readJSON(w, r, &input); err != nil {
		return err
	}
	id := r.PathValue("id")
	profile, err := s.saveProfile(r.Context(), actor, id, input)
	if err == nil {
		status := http.StatusOK
		if id == "" {
			status = http.StatusCreated
		}
		writeJSON(w, status, profile)
	}
	return err
}

func (s *Service) deleteProfile(w http.ResponseWriter, r *http.Request, actor string) error {
	err := s.removeProfile(r.Context(), actor, r.PathValue("id"))
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}

func (s *Service) listMachines(w http.ResponseWriter, r *http.Request, _ string) error {
	snapshot, err := s.Snapshot(r.Context())
	if err == nil {
		writeJSON(w, http.StatusOK, snapshot.Machines)
	}
	return err
}

func (s *Service) getMachine(w http.ResponseWriter, r *http.Request, _ string) error {
	s.mu.Lock()
	m, err := loadMachine(r.Context(), s.db, r.PathValue("id"))
	var p profileRecord
	if err == nil && m.ProfileID != "" {
		p, err = lookupProfile(r.Context(), s.db, m.ProfileID)
	}
	s.mu.Unlock()
	if err == nil {
		writeJSON(w, http.StatusOK, pausedMachineView(machineView(m, s.now()), p.paused))
	}
	return err
}

func (s *Service) writeMachine(w http.ResponseWriter, r *http.Request, actor string) error {
	var input struct {
		CheckID string `json:"checkId"`
		Name    string `json:"name"`
	}
	if err := readJSON(w, r, &input); err != nil {
		return err
	}
	id := r.PathValue("id")
	var machine Machine
	var err error
	status := http.StatusOK
	switch {
	case input.CheckID != "" && input.Name == "":
		machine, err = s.commitDraft(r.Context(), actor, id, input.CheckID)
		if id == "" {
			status = http.StatusCreated
		}
	case input.CheckID == "" && input.Name != "" && id != "":
		machine, err = s.renameMachine(r.Context(), actor, id, input.Name)
	default:
		return badRequest("provide a checked configuration or change only the display name")
	}
	if err == nil {
		writeJSON(w, status, machine)
	}
	return err
}

func (s *Service) renameMachine(ctx context.Context, actor, id, input string) (Machine, error) {
	name := strings.TrimSpace(input)
	if name == "" || len(name) > 120 {
		return Machine{}, badRequest("enter a machine display name")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Machine{}, err
	}
	defer tx.Rollback()
	m, err := loadMachine(ctx, tx, id)
	if err != nil {
		return Machine{}, err
	}
	m.Name = name
	now := s.now()
	if err := saveMachine(ctx, tx, m); err != nil {
		return Machine{}, err
	}
	if err := audit(ctx, tx, now, actor, id, "rename-machine", "success"); err != nil {
		return Machine{}, err
	}
	if err := tx.Commit(); err != nil {
		return Machine{}, err
	}
	return machineView(m, now), nil
}

func (s *Service) runCheck(w http.ResponseWriter, r *http.Request, actor string) error {
	var input checkInput
	if err := readJSON(w, r, &input); err != nil {
		return err
	}
	result, err := s.checkDraft(r.Context(), actor, input)
	if err == nil {
		writeJSON(w, http.StatusOK, result)
	}
	return err
}

func (s *Service) retryMachine(w http.ResponseWriter, r *http.Request, actor string) error {
	id, err := s.queueProbe(r.Context(), actor, r.PathValue("id"))
	if err == nil {
		writeJSON(w, http.StatusAccepted, map[string]string{"attemptId": id})
	}
	return err
}

func (s *Service) powerAction(w http.ResponseWriter, r *http.Request, actor string) error {
	var input struct {
		Action          string `json:"action"`
		ExpectedAddress string `json:"expectedAddress"`
	}
	if err := readJSON(w, r, &input); err != nil {
		return err
	}
	receipt, err := s.submitPower(r.Context(), actor, r.PathValue("id"), r.Header.Get("Idempotency-Key"), input.Action, input.ExpectedAddress)
	if err == nil {
		writeJSON(w, http.StatusAccepted, receipt)
	}
	return err
}

func (s *Service) getOperation(w http.ResponseWriter, r *http.Request, actor string) error {
	s.mu.Lock()
	receipt, err := scanOperation(s.db.QueryRowContext(r.Context(), "SELECT "+operationColumns+" FROM operations WHERE id=? AND actor=?", r.PathValue("id"), actor))
	s.mu.Unlock()
	if err == nil {
		writeJSON(w, http.StatusOK, receipt)
	}
	return err
}

func (s *Service) removeMachine(ctx context.Context, actor, id, name, address string) error {
	if name == "" || address == "" {
		return badRequest("confirm the machine name and address before deleting")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	m, err := loadMachine(ctx, tx, id)
	if err != nil {
		return err
	}
	if m.Name != name || m.Address != address {
		return conflict("the machine name or address changed. Review its details before deleting")
	}
	if job, busy := s.jobs[id]; busy && job.mutation {
		return conflict("a machine operation is in progress. Wait for it to finish before deleting this machine")
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM credentials WHERE id=?", "machine:"+id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM machines WHERE id=?", id); err != nil {
		return err
	}
	if err = audit(ctx, tx, s.now(), actor, id, "delete-machine", "success"); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	for key, draft := range s.drafts {
		if draft.machineID == id {
			delete(s.drafts, key)
		}
	}
	s.signal()
	return nil
}
