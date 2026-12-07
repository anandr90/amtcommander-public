package simulator

import (
	"context"
	"github.com/anandr90/amtcommander-public/internal/amt"
	"testing"
)

func TestPendingFixtureAndPower(t *testing.T) {
	d := New()
	ctx := context.Background()
	target := amt.Target{Address: "pending.example.test", Username: "user", Password: "sample"}
	if _, err := d.Probe(ctx, target); err == nil {
		t.Fatal("expected pending on first observation")
	}
	obs, err := d.Probe(ctx, target)
	if err != nil || obs.Power != "on" || !obs.Capabilities.Serial {
		t.Fatalf("recovery: %+v, %v", obs, err)
	}
	if err = d.Power(ctx, target, "off"); err != nil {
		t.Fatal(err)
	}
	obs, err = d.Probe(ctx, target)
	if err != nil || obs.Power != "off" {
		t.Fatal("off must remain reachable")
	}
}
