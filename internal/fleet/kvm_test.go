package fleet

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
	"github.com/anandr90/amtcommander-public/internal/simulator"
)

func TestEnableKVMRoute(t *testing.T) {
	s := openTest(t, testOptions(t, simulator.New()))
	mux := http.NewServeMux()
	s.Register(mux, nil)
	host := enroll(t, s, checkInput{Address: "kvm-disabled.example.test", Username: "operator", Password: "sample"})
	path := "/api/machines/" + host.ID + "/kvm/enable"
	body := `{"expectedAddress":"kvm-disabled.example.test","allowListener":true}`
	request(t, mux, "POST", path, "", body, 401, nil)
	request(t, mux, "POST", path, "operator", strings.ReplaceAll(body, "true", "false"), 409, nil)
	request(t, mux, "POST", path, "operator", strings.ReplaceAll(body, "kvm-disabled.example.test", "wrong.example.test"), 409, nil)
	var m Machine
	request(t, mux, "POST", path, "operator", body, 200, &m)
	if !m.CapabilitiesCurrent || !m.Capabilities.Desktop || !m.Capabilities.Serial || m.ID != host.ID {
		t.Fatalf("unexpected KVM readback: %+v", m)
	}
	// A repeated confirmed operation only needs a fresh read of already enabled settings.
	request(t, mux, "POST", path, "operator", strings.ReplaceAll(body, "true", "false"), 200, nil)
	var count int
	if err := s.db.QueryRow("SELECT count(*) FROM audit WHERE action='enable-kvm' AND outcome='success' AND actor='operator' AND target=?", host.ID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("audit count %d, error %v", count, err)
	}
}

func TestUnconfirmedKVMIsNotAdvertisedOrReplayed(t *testing.T) {
	ctx := context.Background()
	started, release := make(chan struct{}), make(chan struct{})
	driver := testDriver{probe: func(context.Context, amt.Target) (amt.Observation, error) {
		return amt.Observation{Power: "on", Inventory: map[string]string{"uuid": "fixture-id"}, Capabilities: amt.Capabilities{DesktopStatus: "disabled", ListenerStatus: "enabled"}}, nil
	}, kvm: func(ctx context.Context, target amt.Target, allow bool) (amt.Capabilities, error) {
		if target.ExpectedUUID != "fixture-id" || allow {
			t.Error("wrong write target or listener approval")
		}
		close(started)
		select {
		case <-ctx.Done():
			return amt.Capabilities{}, ctx.Err()
		case <-release:
		}
		return amt.Capabilities{Desktop: true}, nil // incomplete firmware evidence
	}}
	s := openTest(t, testOptions(t, driver))
	mux := http.NewServeMux()
	s.Register(mux, nil)
	m := enroll(t, s, checkInput{Address: "kvm.example.test", Username: "operator", Password: "sample"})
	path := "/api/machines/" + m.ID + "/kvm/enable"
	body := `{"expectedAddress":"kvm.example.test","allowListener":false}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Test-Actor", "operator")
	done := make(chan struct{})
	go func() { defer close(done); mux.ServeHTTP(rec, req) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("KVM dispatch did not start")
	}
	request(t, mux, "POST", path, "operator", body, 409, nil)
	request(t, mux, "DELETE", "/api/machines/"+m.ID, "operator", `{"expectedAddress":"kvm.example.test","expectedName":"`+m.Name+`"}`, 409, nil)
	close(release)
	<-done
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "did not confirm") {
		t.Fatalf("response %d: %s", rec.Code, rec.Body)
	}
	mr, err := loadMachine(ctx, s.db, m.ID)
	if err != nil || mr.Capabilities.Desktop || mr.CapabilitiesObservedAt != nil || mr.NextRetryAt == nil {
		t.Fatalf("unconfirmed readiness or missing read-only retry: %+v, %v", mr.Capabilities, err)
	}
	request(t, mux, "POST", path, "operator", body, 409, nil)
}

func TestEnableKVMRequiresCurrentRemotelyConfigurableMachine(t *testing.T) {
	for _, kind := range []string{"mebx", "unknown-listener", "stale", "paused", "pending"} {
		t.Run(kind, func(t *testing.T) {
			s := openTest(t, testOptions(t, simulator.New()))
			mux := http.NewServeMux()
			s.Register(mux, nil)
			p, err := s.saveProfile(context.Background(), "operator", "", profileInput{Name: "test", Username: "operator", Password: "sample"})
			if err != nil {
				t.Fatal(err)
			}
			m := enroll(t, s, checkInput{Address: "kvm-disabled.example.test", ProfileID: p.ID})
			ctx := context.Background()
			rec, err := loadMachine(ctx, s.db, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "mebx":
				rec.Capabilities.DesktopStatus = "disabled-in-mebx"
			case "unknown-listener":
				rec.Capabilities.ListenerStatus = "unknown"
			case "pending":
				rec.Status = "pending"
			case "stale":
				at := s.now().Add(-2 * defaultFreshness)
				rec.CapabilitiesObservedAt = &at
			case "paused":
				if _, err = s.db.Exec("UPDATE profiles SET paused=1 WHERE id=?", p.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err = saveMachine(ctx, s.db, rec); err != nil {
				t.Fatal(err)
			}
			request(t, mux, "POST", "/api/machines/"+m.ID+"/kvm/enable", "operator", `{"expectedAddress":"kvm-disabled.example.test","allowListener":true}`, 409, nil)
		})
	}
}
