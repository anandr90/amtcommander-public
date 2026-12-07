// Package simulator is a local-only implementation of the device boundary.
package simulator

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"

	"github.com/anandr90/amtcommander-public/internal/amt"
)

type Driver struct {
	mu    sync.Mutex
	power map[string]string
	seen  map[string]int
}

func New() *Driver { return &Driver{power: make(map[string]string), seen: make(map[string]int)} }

func (d *Driver) Probe(ctx context.Context, t amt.Target) (amt.Observation, error) {
	if err := ctx.Err(); err != nil {
		return amt.Observation{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.seen[t.Address]++
	switch {
	case strings.EqualFold(t.Address, "offline.example.test"), strings.EqualFold(t.Address, "pending.example.test") && d.seen[t.Address] == 1:
		return amt.Observation{}, &amt.Failure{Kind: "unreachable", Message: "The simulated AMT endpoint is unreachable."}
	case strings.EqualFold(t.Address, "untrusted.example.test"):
		return amt.Observation{}, &amt.Failure{Kind: "trust", Message: "The simulated certificate is untrusted."}
	case t.Username == "" || t.Password == "" || t.Password == "rejected":
		return amt.Observation{}, &amt.Failure{Kind: "auth", Message: "The simulated device rejected the login."}
	}
	state := d.power[t.Address]
	if state == "" {
		state = "on"
	}
	return amt.Observation{
		Power: state, Capabilities: amt.Capabilities{Desktop: true, Serial: true},
		Inventory: map[string]string{"model": "Simulated Intel AMT machine", "firmware": "Simulator", "uuid": fmt.Sprintf("%x", sha256.Sum256([]byte(t.Address)))},
	}, nil
}

func (d *Driver) Power(ctx context.Context, t amt.Target, action string) error {
	if _, err := d.Probe(ctx, t); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch action {
	case "on", "restart":
		d.power[t.Address] = "on"
	case "off":
		d.power[t.Address] = "off"
	default:
		return &amt.Failure{Kind: "unsupported", Message: "Unsupported power action."}
	}
	return nil
}
