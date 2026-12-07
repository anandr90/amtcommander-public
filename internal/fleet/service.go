// Package fleet stores AMT machine configuration and manages verified device operations.
package fleet

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
)

const (
	defaultPollInterval = 60 * time.Second
	defaultFreshness    = 180 * time.Second
	defaultProbeTimeout = 5 * time.Second
	defaultPowerTimeout = 10 * time.Second
	schedulerInterval   = time.Second
	draftTTL            = 5 * time.Minute
	maxDrafts           = 128
	maxReadWorkers      = 4
)

type Options struct {
	Driver           amt.Driver
	DBPath           string
	Key              []byte
	KeyID            string
	Keys             map[string][]byte
	TrustRevision    string
	Actor            func(*http.Request) string
	Now              func() time.Time
	DisableScheduler bool
}

type Machine struct {
	ID                       string               `json:"id"`
	Name                     string               `json:"name"`
	Address                  string               `json:"address"`
	ProfileID                string               `json:"profileId,omitempty"`
	ProfilePaused            bool                 `json:"profilePaused,omitempty"`
	Status                   string               `json:"status"`
	LastResult               string               `json:"lastResult"`
	Power                    string               `json:"power"`
	CapabilitiesCurrent      bool                 `json:"capabilitiesCurrent"`
	Capabilities             amt.Capabilities     `json:"capabilities"`
	Inventory                map[string]string    `json:"inventory,omitempty"`
	LastAttemptAt            *time.Time           `json:"lastAttemptAt"`
	LastSuccessAt            *time.Time           `json:"lastSuccessAt"`
	NextRetryAt              *time.Time           `json:"nextRetryAt"`
	LastKnownPower           string               `json:"lastKnownPower,omitempty"`
	LastKnownPowerAt         *time.Time           `json:"lastKnownPowerAt,omitempty"`
	PowerObservedAt          *time.Time           `json:"powerObservedAt,omitempty"`
	CapabilitiesObservedAt   *time.Time           `json:"capabilitiesObservedAt,omitempty"`
	InventoryObservedAt      *time.Time           `json:"inventoryObservedAt,omitempty"`
	InventoryFieldObservedAt map[string]time.Time `json:"inventoryFieldObservedAt,omitempty"`
	PowerActions             []string             `json:"powerActions"`
}

type Profile struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Username     string `json:"username"`
	MachineCount int    `json:"machineCount"`
	Paused       bool   `json:"paused,omitempty"`
}

type profileRecord struct {
	Profile
	revision int64
	paused   bool
}

type machineRecord struct {
	Machine
	Revision         int64
	OverrideRevision int64
	TrustRevision    string
	HardwareID       string
	ActiveAttemptID  string
	AttemptActor     string
	AttemptSource    string
	Failures         int
}

type RequestMetric struct {
	Operation string
	Source    string
	Outcome   string
	Count     uint64
}

type MetricsSnapshot struct {
	Machines     []Machine
	Requests     []RequestMetric
	PollInFlight int
}

type metricKey struct {
	operation string
	source    string
	outcome   string
}

type deviceJob struct {
	id       string
	source   string
	actor    string
	revision int64
	power    bool
}

type Service struct {
	db       *sql.DB
	driver   amt.Driver
	keys     keyring
	actor    func(*http.Request) string
	clock    func() time.Time
	trust    string
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	close    sync.Once
	closeErr error

	// The mutex serializes durable mutation and admission to device operations.
	// Driver calls run outside it, with revision fencing when their results return.
	mu           sync.Mutex
	closing      bool
	jobs         map[string]deviceJob
	drafts       map[string]checkedDraft
	profileProbe map[string]bool
	requests     map[metricKey]uint64
	readSlots    chan struct{}
	wake         chan struct{}
}

func Open(options Options) (*Service, error) {
	if options.Driver == nil || options.Actor == nil {
		return nil, errors.New("fleet driver and operator identity callback are required")
	}
	keys, err := makeKeyring(options)
	if err != nil {
		return nil, err
	}
	db, err := openDB(options.DBPath)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{
		db: db, keys: keys, driver: options.Driver, actor: options.Actor, clock: options.Now, trust: options.TrustRevision,
		ctx: ctx, cancel: cancel, jobs: make(map[string]deviceJob), drafts: make(map[string]checkedDraft),
		profileProbe: make(map[string]bool), requests: make(map[metricKey]uint64),
		readSlots: make(chan struct{}, maxReadWorkers), wake: make(chan struct{}, 1),
	}
	if s.clock == nil {
		s.clock = time.Now
	}
	if s.trust == "" {
		s.trust = "1"
	}
	if err := s.recover(ctx); err != nil {
		cancel()
		_ = db.Close()
		return nil, err
	}
	if !options.DisableScheduler {
		s.wg.Add(1)
		go s.schedule()
	}
	return s, nil
}

func (s *Service) Close() error {
	s.close.Do(func() {
		s.mu.Lock()
		s.closing = true
		clear(s.drafts)
		s.cancel()
		s.mu.Unlock()
		s.wg.Wait()
		s.closeErr = s.db.Close()
	})
	return s.closeErr
}

func (s *Service) now() time.Time { return s.clock().UTC() }

func (s *Service) recover(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.keys.rewrap(ctx, tx); err != nil {
		return err
	}
	now := s.now()
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit(at, actor, target, action, outcome)
		SELECT ?, actor, machine_id, 'power:' || action, 'unknown' FROM operations WHERE status='pending'`, now.UnixMilli()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE operations SET status='unknown', updated_at=? WHERE status='pending'", now.UnixMilli()); err != nil {
		return err
	}
	machines, err := loadMachines(ctx, tx, "SELECT state FROM machines")
	if err != nil {
		return err
	}
	for _, m := range machines {
		switch {
		case m.TrustRevision != s.trust:
			m.Revision++
			m.TrustRevision = s.trust
			invalidate(&m, now)
		case m.ActiveAttemptID != "":
			m.NextRetryAt = &now
		default:
			continue
		}
		if err = saveMachine(ctx, tx, m); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func invalidate(m *machineRecord, now time.Time) {
	m.Status = "pending"
	m.LastResult = "unknown"
	m.Power = "unknown"
	m.PowerObservedAt = nil
	m.Capabilities = amt.Capabilities{}
	m.CapabilitiesObservedAt = nil
	m.NextRetryAt = &now
	m.ActiveAttemptID = ""
	m.AttemptActor = ""
	m.AttemptSource = ""
	m.Failures = 0
}

func fresh(at *time.Time, now time.Time) bool {
	return at != nil && !at.After(now) && now.Sub(*at) <= defaultFreshness
}

func machineView(m machineRecord, now time.Time) Machine {
	view := m.Machine
	verified := view.Status == "verified" && view.LastResult == "success" && fresh(view.LastSuccessAt, now)
	view.CapabilitiesCurrent = verified && fresh(view.CapabilitiesObservedAt, now)
	if !view.CapabilitiesCurrent {
		view.Capabilities = amt.Capabilities{}
	}
	if !verified {
		view.Power = "unknown"
	}
	if !fresh(view.PowerObservedAt, now) {
		view.Power = "unknown"
	}
	view.PowerActions = []string{}
	switch view.Power {
	case "on":
		view.PowerActions = []string{"off", "restart"}
	case "off":
		view.PowerActions = []string{"on"}
	}
	return view
}

func pausedMachineView(view Machine, paused bool) Machine {
	if paused {
		view.ProfilePaused = true
		view.CapabilitiesCurrent = false
		view.PowerActions = []string{}
		view.Capabilities = amt.Capabilities{}
		view.NextRetryAt = nil
	}
	return view
}

func (s *Service) pausedProfiles(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM profiles WHERE paused=1")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	results := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		results[id] = true
	}
	return results, rows.Err()
}

func (s *Service) Snapshot(ctx context.Context) (MetricsSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	machines, err := loadMachines(ctx, s.db, "SELECT state FROM machines ORDER BY id")
	if err != nil {
		return MetricsSnapshot{}, err
	}
	paused, err := s.pausedProfiles(ctx)
	if err != nil {
		return MetricsSnapshot{}, err
	}
	snapshot := MetricsSnapshot{
		Machines:     make([]Machine, 0, len(machines)),
		Requests:     make([]RequestMetric, 0, len(s.requests)),
		PollInFlight: len(s.readSlots),
	}
	now := s.now()
	for _, m := range machines {
		snapshot.Machines = append(snapshot.Machines, pausedMachineView(machineView(m, now), paused[m.ProfileID]))
	}
	for key, count := range s.requests {
		snapshot.Requests = append(snapshot.Requests, RequestMetric{
			Operation: key.operation, Source: key.source, Outcome: key.outcome, Count: count,
		})
	}
	sort.Slice(snapshot.Requests, func(i, j int) bool {
		a, b := snapshot.Requests[i], snapshot.Requests[j]
		if a.Operation != b.Operation {
			return a.Operation < b.Operation
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		return a.Outcome < b.Outcome
	})
	return snapshot, nil
}

func (s *Service) count(operation, source, outcome string) {
	s.requests[metricKey{operation, source, outcome}]++
}

func (s *Service) target(ctx context.Context, db querier, m machineRecord) (amt.Target, profileRecord, error) {
	var credentials login
	var profile profileRecord
	var err error
	if m.ProfileID == "" {
		credentials, err = s.keys.get(ctx, db, "machine:"+m.ID, m.OverrideRevision)
	} else {
		profile, err = lookupProfile(ctx, db, m.ProfileID)
		if err == nil {
			credentials, err = s.keys.get(ctx, db, "profile:"+m.ProfileID, profile.revision)
		}
	}
	if err != nil {
		return amt.Target{}, profile, err
	}
	return amt.Target{
		ID: m.ID, Address: m.Address, Revision: m.Revision, ExpectedUUID: m.HardwareID,
		Username: credentials.Username, Password: credentials.Password, Capabilities: m.Capabilities,
	}, profile, nil
}

// Resolve returns the current AMT target for backend use by the session broker.
func (s *Service) Resolve(ctx context.Context, id string) (amt.Target, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := loadMachine(ctx, s.db, id)
	if err != nil {
		return amt.Target{}, err
	}
	if s.closing || m.Status != "verified" || m.LastResult != "success" || !fresh(m.LastSuccessAt, s.now()) {
		return amt.Target{}, errors.New("machine needs fresh AMT verification")
	}
	target, profile, err := s.target(ctx, s.db, m)
	if profile.paused {
		return amt.Target{}, errors.New("the shared AMT login needs verification")
	}
	return target, err
}

func (s *Service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}
