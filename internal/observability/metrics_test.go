package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
	"github.com/anandr90/amtcommander-public/internal/fleet"
)

type testDriver struct{}

func (testDriver) Probe(_ context.Context, target amt.Target) (amt.Observation, error) {
	const inventoryValue = "sensitive-inventory-example"
	switch target.Address {
	case "node-off.example.test":
		return amt.Observation{Power: "off"}, nil
	case "node-sleep.example.test":
		return amt.Observation{Power: "sleep"}, nil
	case "node-unknown.example.test":
		return amt.Observation{}, nil
	case "node-unreachable.example.test":
		return amt.Observation{}, &amt.Failure{Kind: "unreachable", Message: "sensitive-driver-error-example"}
	default:
		return amt.Observation{Power: "on", Inventory: map[string]string{"model": inventoryValue}}, nil
	}
}

func (testDriver) EnableKVM(context.Context, amt.Target, bool) (amt.Capabilities, error) {
	panic("unexpected write")
}
func (testDriver) Power(context.Context, amt.Target, string) error { return nil }

func TestScrapeFreshUnknownAndStalePower(t *testing.T) {
	now := time.Unix(1760000000, 125000000)
	service, err := fleet.Open(fleet.Options{
		DBPath: filepath.Join(t.TempDir(), "fleet.db"), Key: bytes.Repeat([]byte{33}, 32),
		Driver: testDriver{}, Now: func() time.Time { return now }, DisableScheduler: true,
		Actor: func(*http.Request) string { return "sensitive-operator-example" },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })

	api := http.NewServeMux()
	service.Register(api, nil)
	on := enroll(t, api, "node-on.example.test")
	off := enroll(t, api, "node-off.example.test")
	sleep := enroll(t, api, "node-sleep.example.test")
	unknown := enroll(t, api, "node-unknown.example.test")
	unreachable := enroll(t, api, "node-unreachable.example.test")
	metrics := Handler(service.Snapshot)

	scrape := scrapeBody(t, metrics)
	assertContains(t, scrape, `amtcommander_machine_power_state{machine_id="`+on+`"} 1`)
	assertContains(t, scrape, `amtcommander_machine_power_state{machine_id="`+off+`"} 0`)
	assertContains(t, scrape, `amtcommander_machine_power_state{machine_id="`+sleep+`"} 2`)
	assertMissing(t, scrape, `amtcommander_machine_power_state{machine_id="`+unknown+`"}`)
	assertMissing(t, scrape, `amtcommander_machine_power_state{machine_id="`+unreachable+`"}`)
	assertContains(t, scrape, `amtcommander_machine_status{machine_id="`+on+`",status="verified"} 1`)
	assertContains(t, scrape, `amtcommander_machine_last_result{machine_id="`+unreachable+`",result="unreachable"} 1`)
	assertContains(t, scrape, `amtcommander_machine_last_attempt_timestamp_seconds{machine_id="`+unreachable+`"} 1760000000.125`)
	assertMissing(t, scrape, `amtcommander_machine_last_success_timestamp_seconds{machine_id="`+unreachable+`"}`)
	assertContains(t, scrape, `amtcommander_machine_last_success_timestamp_seconds{machine_id="`+unknown+`"} 1760000000.125`)
	assertContains(t, scrape, `# TYPE amtcommander_requests_total counter`)
	assertContains(t, scrape, `amtcommander_requests_total{operation="probe",source="draft",outcome="success"} 4`)
	assertContains(t, scrape, `amtcommander_requests_total{operation="probe",source="draft",outcome="unreachable"} 1`)
	assertContains(t, scrape, `amtcommander_poll_in_flight 0`)
	for _, internalValue := range []string{"sensitive-", "example.test"} {
		assertMissing(t, scrape, internalValue)
	}

	now = now.Add(4 * time.Minute)
	scrape = scrapeBody(t, metrics)
	for _, machineID := range []string{on, off, sleep, unknown, unreachable} {
		assertMissing(t, scrape, `amtcommander_machine_power_state{machine_id="`+machineID+`"}`)
	}
	assertContains(t, scrape, `amtcommander_machine_last_result{machine_id="`+on+`",result="success"} 1`)
	assertContains(t, scrape, `amtcommander_machine_last_success_timestamp_seconds{machine_id="`+on+`"} 1760000000.125`)
}

func TestScrapeLimitsLabelsAndHidesSnapshotErrors(t *testing.T) {
	snapshot := fleet.MetricsSnapshot{
		Machines: []fleet.Machine{{ID: "opaque-id", Status: "private-status", LastResult: "private-result"}},
		Requests: []fleet.RequestMetric{
			{Operation: "probe", Source: "private-source", Outcome: "success", Count: 1},
			{Operation: "probe", Source: "scheduled", Outcome: "private-outcome", Count: 2},
			{Operation: "power", Source: "operator", Outcome: "rejected", Count: 3},
			{Operation: "enable-kvm", Source: "operator", Outcome: "success", Count: 1},
		},
		PollInFlight: 2,
	}
	metrics := Handler(func(context.Context) (fleet.MetricsSnapshot, error) { return snapshot, nil })
	scrape := scrapeBody(t, metrics)
	assertMissing(t, scrape, "private-")
	assertContains(t, scrape, `amtcommander_machine_status{machine_id="opaque-id",status="unknown"} 1`)
	assertContains(t, scrape, `amtcommander_machine_last_result{machine_id="opaque-id",result="unknown"} 1`)
	assertContains(t, scrape, `amtcommander_requests_total{operation="power",source="operator",outcome="rejected"} 3`)
	assertContains(t, scrape, `amtcommander_requests_total{operation="enable-kvm",source="operator",outcome="success"} 1`)
	assertContains(t, scrape, `amtcommander_poll_in_flight 2`)

	failedMetrics := Handler(func(context.Context) (fleet.MetricsSnapshot, error) {
		return fleet.MetricsSnapshot{}, errors.New("private-snapshot-error")
	})
	response := httptest.NewRecorder()
	failedMetrics.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed scrape HTTP %d, want 503", response.Code)
	}
	assertMissing(t, response.Body.String(), "private-snapshot-error")
}

func enroll(t *testing.T, handler http.Handler, address string) string {
	t.Helper()
	post := func(path, body string, wantStatus int, output any) {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		if response.Code != wantStatus {
			t.Fatalf("POST %s: HTTP %d, want %d: %s", path, response.Code, wantStatus, response.Body.String())
		}
		if err := json.Unmarshal(response.Body.Bytes(), output); err != nil {
			t.Fatal(err)
		}
	}
	var check struct{ CheckID string }
	post("/api/machine-checks", `{"address":"`+address+`","name":"sensitive-host-name-example","username":"sensitive-user-example","password":"sensitive-password-example"}`, http.StatusOK, &check)
	var machine fleet.Machine
	post("/api/machines", `{"checkId":"`+check.CheckID+`"}`, http.StatusCreated, &machine)
	return machine.ID
}

func scrapeBody(t *testing.T, handler http.Handler) string {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "text/plain; version=0.0.4; charset=utf-8" {
		t.Fatalf("scrape HTTP %d, Content-Type %q", response.Code, response.Header().Get("Content-Type"))
	}
	return response.Body.String()
}

func assertContains(t *testing.T, body, value string) {
	t.Helper()
	if !strings.Contains(body, value+"\n") {
		t.Errorf("scrape omitted %q", value)
	}
}

func assertMissing(t *testing.T, body, value string) {
	t.Helper()
	if strings.Contains(body, value) {
		t.Errorf("scrape unexpectedly contains %q", value)
	}
}
