// Package session brokers direct AMT redirection for an authenticated operator.
package session

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
)

const (
	ticketTTL   = 15 * time.Second
	leaseTTL    = 40 * time.Second
	maxDuration = 30 * time.Minute
	maxSessions = 32
	subprotocol = "amt-console-v1"
	browserKey  = "amt-console-browser"
	idLength    = 32
)

type Options struct {
	Resolve     func(context.Context, string) (amt.Target, error)
	Actor       func(*http.Request) string
	Simulated   bool
	Legacy      bool
	TLSConfig   *tls.Config
	DialContext func(context.Context, string, string) (net.Conn, error)
	Origin      string
}

type owner struct {
	actor   string
	browser string
}

type phase int

const (
	starting phase = iota
	waitingConsent
	waitingSocket
	active
	closing
)

type session struct {
	id     string
	mode   string
	owner  owner
	target amt.Target
	ctx    context.Context
	cancel context.CancelFunc

	// Mutable fields are guarded by Broker.mu.
	phase    phase
	working  bool // an HTTP operation or the socket owns cleanup on cancellation
	expires  time.Time
	hardStop time.Time
	prompt   bool
	peer     devicePeer
	attempts int
	ticket   string
}

type Broker struct {
	opts   Options
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu          sync.Mutex
	closed      bool
	sessions    map[string]*session
	perMachine  map[string]*session
	needNeutral map[string]neutralInput
}

func New(opts Options) *Broker {
	ctx, cancel := context.WithCancel(context.Background())
	b := &Broker{
		opts: opts, ctx: ctx, cancel: cancel,
		sessions: make(map[string]*session), perMachine: make(map[string]*session),
		needNeutral: make(map[string]neutralInput),
	}
	b.wg.Add(1)
	go b.expire()
	return b
}

func (b *Broker) Close() {
	b.mu.Lock()
	b.closed = true
	b.cancel()
	var finalize []*session
	for _, s := range b.sessions {
		if b.stopLocked(s) {
			finalize = append(finalize, s)
		}
	}
	b.mu.Unlock()
	for _, s := range finalize {
		go b.finish(s)
	}
	b.wg.Wait()
}

// EndMachineSessions revokes a deleted enrollment, including any unclaimed ticket.
func (b *Broker) EndMachineSessions(id string) {
	b.mu.Lock()
	s := b.perMachine[id]
	finalize := s != nil && b.stopLocked(s)
	b.mu.Unlock()
	if finalize {
		go b.finish(s)
	}
}

func (b *Broker) expire() {
	defer b.wg.Done()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-b.ctx.Done():
			return
		case now := <-tick.C:
			b.mu.Lock()
			for _, s := range b.sessions {
				if !now.Before(s.expires) && b.stopLocked(s) {
					go b.finish(s)
				}
			}
			b.mu.Unlock()
		}
	}
}

func (b *Broker) stopLocked(s *session) bool {
	s.cancel()
	if s.working || s.phase == closing {
		return false
	}
	s.working = true
	s.phase = closing
	return true
}

func (b *Broker) finish(s *session) {
	s.cancel()
	b.mu.Lock()
	s.phase = closing
	prompt := s.prompt
	b.mu.Unlock()

	if prompt {
		b.cancelConsent(s.target, s.peer)
	}
	b.mu.Lock()
	delete(b.sessions, s.id)
	delete(b.perMachine, s.target.ID)
	b.mu.Unlock()
	b.audit(s, "closed")
	b.wg.Done()
}

func (b *Broker) audit(s *session, outcome string) {
	slog.Info("AMT console session", "actor", s.owner.actor, "machine", s.target.ID, "mode", s.mode, "outcome", outcome)
}

func (b *Broker) alive(s *session) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return s.ctx.Err() == nil && time.Now().Before(s.expires)
}

func (b *Broker) validTarget(ctx context.Context, s *session) bool {
	target, err := b.opts.Resolve(ctx, s.target.ID)
	if err != nil || (s.mode == desktop && !target.Capabilities.Desktop) || (s.mode == serial && !target.Capabilities.Serial) {
		return false
	}
	// Changes to the other console or to explanatory labels do not change the
	// identity, credential, or enrollment revision to which the session is bound.
	original := s.target
	original.Capabilities, target.Capabilities = amt.Capabilities{}, amt.Capabilities{}
	return target == original
}

func encodeID(data [16]byte) string { return hex.EncodeToString(data[:]) }
