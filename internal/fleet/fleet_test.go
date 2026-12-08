package fleet

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
	"github.com/anandr90/amtcommander-public/internal/simulator"
)

type testDriver struct {
	kvm   func(context.Context, amt.Target, bool) (amt.Capabilities, error)
	probe func(context.Context, amt.Target) (amt.Observation, error)
	power func(context.Context, amt.Target, string) error
}

func (d testDriver) Probe(ctx context.Context, target amt.Target) (amt.Observation, error) {
	return d.probe(ctx, target)
}

func (d testDriver) EnableKVM(ctx context.Context, t amt.Target, allow bool) (amt.Capabilities, error) {
	return d.kvm(ctx, t, allow)
}

func (d testDriver) Power(ctx context.Context, target amt.Target, action string) error {
	return d.power(ctx, target, action)
}

func testOptions(t *testing.T, driver amt.Driver) Options {
	t.Helper()
	return Options{
		Driver: driver, DBPath: filepath.Join(t.TempDir(), "fleet.db"),
		Key: bytes.Repeat([]byte{27}, 32), DisableScheduler: true,
		Actor: func(r *http.Request) string { return r.Header.Get("Test-Actor") },
	}
}

func openTest(t *testing.T, options Options) *Service {
	t.Helper()
	s, err := Open(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func request(t *testing.T, mux http.Handler, method, path, actor, body string, wantStatus int, output any) string {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Test-Actor", actor)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, r)
	if response.Code != wantStatus {
		t.Fatalf("%s %s got HTTP %d, want %d: %s", method, path, response.Code, wantStatus, response.Body.String())
	}
	if output != nil {
		if err := json.Unmarshal(response.Body.Bytes(), output); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	return response.Body.String()
}

func TestHTTPEnrollmentPendingAndCredentialStorage(t *testing.T) {
	ctx := context.Background()
	options := testOptions(t, simulator.New())
	s := openTest(t, options)
	mux := http.NewServeMux()
	s.Register(mux, nil)
	password := rand.Text()
	request(t, mux, http.MethodGet, "/api/machines", "", "", http.StatusUnauthorized, nil)
	var p Profile
	metadata := request(t, mux, http.MethodPost, "/api/profiles", "operator", `{"name":"Lab","username":"admin","password":"`+password+`"}`, http.StatusCreated, &p)
	if strings.Contains(metadata, password) || p.Username != "admin" {
		t.Fatalf("unexpected profile metadata: %s", metadata)
	}
	var check checkResult
	request(t, mux, http.MethodPost, "/api/machine-checks", "operator", `{"address":" PENDING.EXAMPLE.TEST. ","profileId":"`+p.ID+`"}`, http.StatusOK, &check)
	if check.Result != "unreachable" || check.Power != "unknown" || check.Capabilities.Desktop {
		t.Fatalf("unexpected pending check: %+v", check)
	}
	saveBody := `{"checkId":"` + check.CheckID + `"}`
	request(t, mux, http.MethodPost, "/api/machines", "different-operator", saveBody, http.StatusConflict, nil)
	var m Machine
	request(t, mux, http.MethodPost, "/api/machines", "operator", saveBody, http.StatusCreated, &m)
	if m.Status != "pending" || m.Address != "pending.example.test" || m.NextRetryAt == nil {
		t.Fatalf("unexpected saved machine: %+v", m)
	}
	request(t, mux, http.MethodPost, "/api/machines", "operator", saveBody, http.StatusConflict, nil)
	request(t, mux, http.MethodPost, "/api/machine-checks", "operator", `{"address":"PENDING.example.test","profileId":"`+p.ID+`"}`, http.StatusConflict, nil)
	request(t, mux, http.MethodDelete, "/api/profiles/"+p.ID, "operator", "", http.StatusConflict, nil)

	var retry struct{ AttemptID string }
	request(t, mux, http.MethodPost, "/api/machines/"+m.ID+"/retry", "operator", "", http.StatusAccepted, &retry)
	if retry.AttemptID == "" {
		t.Fatal("retry returned no attempt ID")
	}
	ready := waitMachine(t, s, m.ID, func(m Machine) bool { return m.Status == "verified" })
	if ready.Power != "on" || ready.LastSuccessAt == nil || !ready.Capabilities.Desktop || !ready.CapabilitiesCurrent || ready.Inventory["uuid"] == "" {
		t.Fatalf("missing verified observations: %+v", ready)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := os.ReadFile(options.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(database, []byte(password)) {
		t.Fatal("plaintext AMT password found in database")
	}
	reopened := openTest(t, options)
	target, err := reopened.Resolve(ctx, m.ID)
	if err != nil || target.Password != password || !target.Capabilities.Desktop {
		t.Fatalf("persisted target verification or credential was lost: %v", err)
	}

	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	options.TrustRevision = "replacement-trust-bundle"
	trustChanged := openTest(t, options)
	if _, err := trustChanged.Resolve(ctx, m.ID); err == nil {
		t.Fatal("old AMT verification accepted after trust change")
	}
	pending := waitMachine(t, trustChanged, m.ID, func(m Machine) bool { return m.Status == "pending" })
	if pending.Power != "unknown" || pending.LastKnownPower != "on" || pending.Inventory["uuid"] == "" {
		t.Fatalf("trust change lost labeled observation history or trusted old power: %+v", pending)
	}
}

func enroll(t *testing.T, s *Service, input checkInput) Machine {
	t.Helper()
	draft, err := s.checkDraft(context.Background(), "operator", input)
	if err != nil || draft.CheckID == "" {
		t.Fatalf("check draft: %v, result %q", err, draft.Result)
	}
	m, err := s.commitDraft(context.Background(), "operator", input.MachineID, draft.CheckID)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestEnrollmentPreservesFirmwareUUIDCase(t *testing.T) {
	const uuid = "AAECAwQFBgcICQoLDA0ODw=="
	ctx := context.Background()
	driver := testDriver{probe: func(context.Context, amt.Target) (amt.Observation, error) {
		return amt.Observation{Power: "on", Inventory: map[string]string{"uuid": uuid}}, nil
	}}
	opts := testOptions(t, driver)
	s := openTest(t, opts)
	m := enroll(t, s, checkInput{Address: "node.example.test", Username: "operator", Password: "example"})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openTest(t, opts)
	target, err := reopened.Resolve(ctx, m.ID)
	if err != nil || target.ExpectedUUID != uuid {
		t.Fatalf("resolved UUID %q, err %v", target.ExpectedUUID, err)
	}
}

func waitMachine(t *testing.T, s *Service, id string, predicate func(Machine) bool) Machine {
	t.Helper()
	end := time.Now().Add(3 * time.Second)
	var previous Machine
	for time.Now().Before(end) {
		snap, err := s.Snapshot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range snap.Machines {
			if m.ID == id {
				previous = m
				if predicate(m) {
					return m
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("machine did not reach expected state: %+v", previous)
	return Machine{}
}

func waitIdle(t *testing.T, s *Service) {
	t.Helper()
	end := time.Now().Add(3 * time.Second)
	for time.Now().Before(end) {
		s.mu.Lock()
		count := len(s.jobs)
		s.mu.Unlock()
		if count == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("fleet operation did not finish")
}

func TestManualRetryJoinsAndStaleBindingCannotPublish(t *testing.T) {
	ctx := context.Background()
	entered := make(chan struct{})
	release := make(chan struct{})
	var originalCalls atomic.Int32
	driver := testDriver{
		probe: func(ctx context.Context, target amt.Target) (amt.Observation, error) {
			switch {
			case target.Password == "new-machine-password":
				return amt.Observation{Power: "off", Inventory: map[string]string{"uuid": "shared-device-id"}}, nil
			case originalCalls.Add(1) == 1:
				return amt.Observation{}, &amt.Failure{Kind: "unreachable"}
			default:
				close(entered)
				select {
				case <-ctx.Done():
					return amt.Observation{}, ctx.Err()
				case <-release:
				}
				return amt.Observation{Power: "on", Inventory: map[string]string{"uuid": "shared-device-id"}}, nil
			}
		},
	}
	s := openTest(t, testOptions(t, driver))
	p, err := s.saveProfile(ctx, "operator", "", profileInput{Name: "Lab", Username: "admin", Password: "original-password"})
	if err != nil {
		t.Fatal(err)
	}
	m := enroll(t, s, checkInput{Address: "pending.example.test", ProfileID: p.ID})
	draft, err := s.checkDraft(ctx, "operator", checkInput{
		MachineID: m.ID, Address: m.Address, Username: "override", Password: "new-machine-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.queueProbe(ctx, "operator", m.ID)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("probe did not start")
	}
	b, err := s.queueProbe(ctx, "another-operator", m.ID)
	if err != nil || b != a || b == "" {
		t.Fatalf("retry IDs did not coalesce: %q, %q, %v", a, b, err)
	}
	override, err := s.commitDraft(ctx, "operator", m.ID, draft.CheckID)
	if err != nil || override.Power != "off" || override.ProfileID != "" {
		t.Fatalf("override did not verify: %+v, %v", override, err)
	}
	close(release)
	waitIdle(t, s)
	got := waitMachine(t, s, m.ID, func(m Machine) bool { return m.Power == "off" })
	if got.Status != "verified" || originalCalls.Load() != 2 {
		t.Fatalf("stale or duplicate attempt changed configuration: %+v calls=%d", got, originalCalls.Load())
	}
	target, err := s.Resolve(ctx, m.ID)
	if err != nil || target.Username != "override" || target.Password != "new-machine-password" {
		t.Fatalf("effective override was lost: %v", err)
	}
	if err := s.removeProfile(ctx, "operator", p.ID); err != nil {
		t.Fatal(err)
	}
}

func TestProfileRejectionPausesFanoutAndPreservesOverrides(t *testing.T) {
	ctx := context.Background()
	var rejectedCalls atomic.Int32
	driver := testDriver{
		probe: func(_ context.Context, target amt.Target) (amt.Observation, error) {
			if target.Password == "rejected-replacement" {
				rejectedCalls.Add(1)
				return amt.Observation{}, &amt.Failure{Kind: "auth"}
			}
			return amt.Observation{Power: "on"}, nil
		},
	}
	s := openTest(t, testOptions(t, driver))
	profile, err := s.saveProfile(ctx, "operator", "", profileInput{Name: "Lab", Username: "admin", Password: "original"})
	if err != nil {
		t.Fatal(err)
	}
	enroll(t, s, checkInput{Address: "node-01.example.test", ProfileID: profile.ID})
	enroll(t, s, checkInput{Address: "node-02.example.test", ProfileID: profile.ID})
	override := enroll(t, s, checkInput{Address: "node-03.example.test", Username: "override", Password: "override"})
	draft, err := s.checkDraft(ctx, "operator", checkInput{Address: "node-04.example.test", ProfileID: profile.ID})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := s.saveProfile(ctx, "operator", profile.ID, profileInput{Name: "Lab", Username: "admin", Password: "rejected-replacement"})
	if err != nil || updated.MachineCount != 2 {
		t.Fatalf("wrong affected machine count: %+v, %v", updated, err)
	}
	if _, err := s.commitDraft(ctx, "operator", "", draft.CheckID); err == nil {
		t.Fatal("shared login revision changed but an old draft committed")
	}
	for range 3 {
		s.pollDue()
		waitIdle(t, s)
	}
	if rejectedCalls.Load() != 1 {
		t.Fatalf("rejected credentials reached %d endpoints", rejectedCalls.Load())
	}
	profiles, err := s.profiles(ctx)
	if err != nil || len(profiles) != 1 || !profiles[0].Paused {
		t.Fatalf("rejected shared login did not pause: %+v, %v", profiles, err)
	}
	target, err := s.Resolve(ctx, override.ID)
	if err != nil || target.Password != "override" {
		t.Fatalf("profile replacement affected machine override: %v", err)
	}
}

func TestPowerDeduplicationAndReadOnlyReconciliation(t *testing.T) {
	ctx := context.Background()
	release := make(chan struct{})
	var dispatches atomic.Int32
	var off atomic.Bool
	driver := testDriver{
		probe: func(context.Context, amt.Target) (amt.Observation, error) {
			power := "on"
			if off.Load() {
				power = "off"
			}
			return amt.Observation{Power: power}, nil
		},
		power: func(ctx context.Context, _ amt.Target, _ string) error {
			dispatches.Add(1)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-release:
			}
			return &amt.Failure{Kind: "unreachable"}
		},
	}
	options := testOptions(t, driver)
	s := openTest(t, options)
	m := enroll(t, s, checkInput{Address: "power.example.test", Username: "operator", Password: "fixture"})
	if _, err := s.submitPower(ctx, "operator", m.ID, "one-power-intent", "off", "previous.example.test"); err == nil {
		t.Fatal("power action was admitted for a different management address")
	}
	got, err := s.submitPower(ctx, "operator", m.ID, "one-power-intent", "off", m.Address)
	if err != nil || got.Status != "pending" || got.TargetAddress != m.Address {
		t.Fatalf("power claim failed: %+v, %v", got, err)
	}
	duplicate, err := s.submitPower(ctx, "operator", m.ID, "one-power-intent", "off", m.Address)
	if err != nil || duplicate.ID != got.ID {
		t.Fatalf("duplicate power request returned a different operation: %+v, %v", duplicate, err)
	}
	if _, err := s.submitPower(ctx, "operator", m.ID, "one-power-intent", "restart", m.Address); err == nil {
		t.Fatal("a changed payload reused the original idempotency key")
	}
	close(release)
	waitIdle(t, s)
	unknown, err := s.submitPower(ctx, "operator", m.ID, "one-power-intent", "off", m.Address)
	if err != nil || unknown.Status != "unknown" || dispatches.Load() != 1 {
		t.Fatalf("ambiguous write was retried or marked certain: %+v, %v, sends %d", unknown, err, dispatches.Load())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openTest(t, options)
	off.Store(true)
	reopened.pollDue()
	waitIdle(t, reopened)
	observed, err := reopened.submitPower(ctx, "operator", m.ID, "one-power-intent", "off", m.Address)
	if err != nil || observed.ID != got.ID || observed.Status != "confirmed" || observed.ObservedPower != "off" || dispatches.Load() != 1 {
		t.Fatalf("reconciliation did not confirm via read-only observation: %+v, %v, sends %d", observed, err, dispatches.Load())
	}
}

func TestStartupDoesNotDispatchDurablePendingPower(t *testing.T) {
	ctx := context.Background()
	simulator := simulator.New()
	var dispatches atomic.Int32
	options := testOptions(t, testDriver{
		probe: simulator.Probe,
		power: func(context.Context, amt.Target, string) error {
			dispatches.Add(1)
			return errors.New("unexpected dispatch")
		},
	})
	s := openTest(t, options)
	m := enroll(t, s, checkInput{Address: "crash.example.test", Username: "operator", Password: "fixture"})
	now := s.now().UnixMilli()
	_, err := s.db.Exec(`
		INSERT INTO operations(id, actor, idempotency_key, machine_id, revision, action, status, initial_power, created_at, updated_at)
		VALUES('durable-before-crash','operator','crash-intent',?,1,'restart','pending','on',?,?)`, m.ID, now, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openTest(t, options)
	got, err := reopened.submitPower(ctx, "operator", m.ID, "crash-intent", "restart", "")
	if err != nil || got.ID != "durable-before-crash" || got.Status != "unknown" || dispatches.Load() != 0 {
		t.Fatalf("restart lost durable power receipt: %+v, %v, sends %d", got, err, dispatches.Load())
	}
	if _, err := reopened.queueProbe(ctx, "operator", m.ID); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, reopened)
	afterRead, err := reopened.submitPower(ctx, "operator", m.ID, "crash-intent", "restart", "")
	if err != nil || afterRead.Status != "unknown" || afterRead.ObservedPower != "on" || dispatches.Load() != 0 {
		t.Fatalf("an on reading claimed a restart completed: %+v, %v, sends %d", afterRead, err, dispatches.Load())
	}
}

func TestRotateEncryptionKeyWithoutChangingDeviceRevision(t *testing.T) {
	ctx := context.Background()
	options := testOptions(t, simulator.New())
	options.KeyID = "first"
	s := openTest(t, options)
	machine := enroll(t, s, checkInput{Address: "key.example.test", Username: "operator", Password: rand.Text()})
	first, err := s.Resolve(ctx, machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	oldKey := options.Key
	options.KeyID = "second"
	options.Key = bytes.Repeat([]byte{91}, 32)
	if unavailable, err := Open(options); err == nil {
		_ = unavailable.Close()
		t.Fatal("existing credential became readable without the old key")
	}
	options.Keys = map[string][]byte{"first": oldKey}
	rotating := openTest(t, options)
	if err := rotating.Close(); err != nil {
		t.Fatal(err)
	}
	options.Keys = nil
	reopened := openTest(t, options)
	rotated, err := reopened.Resolve(ctx, machine.ID)
	if err != nil || rotated.Password != first.Password || rotated.Revision != first.Revision {
		t.Fatalf("rewrapping changed the device credential or its revision: %v", err)
	}
}
