package session

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/websocket"
)

type startup struct {
	ID        string    `json:"id"`
	State     string    `json:"state"`
	Ticket    string    `json:"ticket,omitempty"`
	ExpiresAt time.Time `json:"expiresAt"`
	Simulated bool      `json:"simulated"`
}

func (b *Broker) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/machines/{id}/sessions", b.create)
	mux.HandleFunc("POST /api/sessions/{id}/consent", b.submitConsent)
	mux.HandleFunc("POST /api/sessions/{id}/renew", b.renew)
	mux.HandleFunc("DELETE /api/sessions/{id}", b.disconnect)
	mux.HandleFunc("GET /api/sessions/{id}/stream", b.socket)
}

func (b *Broker) create(w http.ResponseWriter, r *http.Request) {
	operator, ok := b.authorize(w, r, true)
	if !ok {
		return
	}
	var request struct {
		Mode string `json:"mode"`
	}
	if !decodeRequest(w, r, &request) || (request.Mode != desktop && request.Mode != serial) {
		sendError(w, http.StatusBadRequest, "Choose Desktop or Serial.")
		return
	}
	target, err := b.opts.Resolve(r.Context(), r.PathValue("id"))
	if err != nil || target.ID == "" {
		sendError(w, http.StatusConflict, "Verify this machine before connecting.")
		return
	}
	if (request.Mode == desktop && !target.Capabilities.Desktop) || (request.Mode == serial && !target.Capabilities.Serial) {
		sendError(w, http.StatusConflict, "This console is unavailable on the selected machine.")
		return
	}

	if !b.opts.Simulated {
		if _, err := parseUUID(target.ExpectedUUID); err != nil {
			sendError(w, http.StatusConflict, err.Error())
			return
		}
	}

	id, errID := randomID()
	ticket, errTicket := randomID()
	if errID != nil || errTicket != nil {
		sendError(w, http.StatusServiceUnavailable, "Could not create a console session.")
		return
	}
	b.mu.Lock()
	if b.perMachine[target.ID] != nil {
		b.mu.Unlock()
		sendError(w, http.StatusConflict, "This machine already has an open console session.")
		return
	}
	if b.closed || len(b.sessions) >= maxSessions {
		b.mu.Unlock()
		sendError(w, http.StatusServiceUnavailable, "The console is currently busy.")
		return
	}
	ctx, cancel := context.WithCancel(b.ctx)
	now := time.Now()
	s := &session{
		id: id, mode: request.Mode, owner: operator, target: target, ctx: ctx, cancel: cancel, working: true,
		expires: now.Add(2 * dialTimeout), hardStop: now.Add(maxDuration), ticket: ticket,
	}
	b.sessions[id] = s
	b.perMachine[target.ID] = s
	b.wg.Add(1)
	b.mu.Unlock()

	callCtx, done := requestContext(r.Context(), s.ctx)
	if !b.validTarget(callCtx, s) {
		done()
		b.finish(s)
		sendError(w, http.StatusConflict, "Machine verification changed. Connect again.")
		return
	}
	consentTTL, peer, err := b.requestConsent(callCtx, target, request.Mode)
	done()
	b.mu.Lock()
	s.prompt = consentTTL > 0
	s.peer = peer
	if err != nil || s.ctx.Err() != nil || r.Context().Err() != nil {
		b.mu.Unlock()
		b.finish(s)
		if err != nil {
			sendError(w, http.StatusConflict, err.Error())
		}
		return
	}
	s.working = false
	result := b.admitLocked(s, consentTTL)
	b.mu.Unlock()
	b.audit(s, result.State)
	sendJSON(w, http.StatusCreated, result)
}

func (b *Broker) admitLocked(s *session, consentTTL time.Duration) startup {
	result := startup{ID: s.id, Simulated: b.opts.Simulated}
	now := time.Now()
	if consentTTL > 0 {
		s.phase = waitingConsent
		s.expires = now.Add(consentTTL)
		result.State = "consent_required"
	} else {
		s.phase = waitingSocket
		s.expires = now.Add(ticketTTL)
		result.State = "ticket"
		result.Ticket = s.ticket
	}
	result.ExpiresAt = s.expires
	return result
}

func (b *Broker) submitConsent(w http.ResponseWriter, r *http.Request) {
	operator, ok := b.authorize(w, r, false)
	if !ok {
		return
	}
	var request struct {
		Code string `json:"code"`
	}
	if !decodeRequest(w, r, &request) || len(request.Code) != 6 || !digits(request.Code) {
		sendError(w, http.StatusBadRequest, "Enter the six-digit code from the machine.")
		return
	}
	code, _ := strconv.Atoi(request.Code)
	b.mu.Lock()
	s := b.sessionLocked(r.PathValue("id"), operator)
	if s == nil || s.phase != waitingConsent || s.working {
		b.mu.Unlock()
		sendError(w, http.StatusConflict, "Consent is unavailable or has expired. Connect again.")
		return
	}
	s.working = true
	s.attempts++
	b.mu.Unlock()

	callCtx, done := requestContext(r.Context(), s.ctx)
	err := errConsentEnd
	if b.validTarget(callCtx, s) {
		err = b.confirmConsent(callCtx, s.target, s.peer, code)
	}
	done()

	b.mu.Lock()
	if s.ctx.Err() != nil || !time.Now().Before(s.expires) || r.Context().Err() != nil {
		err = errConsentEnd
	}
	switch {
	case err == nil:
		s.working = false
		result := b.admitLocked(s, 0)
		b.mu.Unlock()
		b.audit(s, "consent approved")
		sendJSON(w, http.StatusOK, result)
	case errors.Is(err, errConsentCode) && s.attempts < 3:
		s.working = false
		b.mu.Unlock()
		sendError(w, http.StatusUnprocessableEntity, err.Error())
	default:
		b.mu.Unlock()
		b.finish(s)
		if errors.Is(err, errConsentCode) {
			err = errConsentEnd
		}
		sendError(w, http.StatusConflict, err.Error())
	}
}

func (b *Broker) renew(w http.ResponseWriter, r *http.Request) {
	operator, ok := b.authorize(w, r, false)
	if !ok {
		return
	}
	id := r.PathValue("id")
	b.mu.Lock()
	s := b.sessionLocked(id, operator)
	if s == nil || s.phase != active {
		b.mu.Unlock()
		sendError(w, http.StatusGone, "The console session expired. Connect again.")
		return
	}
	b.mu.Unlock()
	if !b.validTarget(r.Context(), s) {
		b.revoke(id, operator)
		sendError(w, http.StatusConflict, "Machine verification changed. Connect again.")
		return
	}
	b.mu.Lock()
	if b.sessionLocked(id, operator) != s {
		b.mu.Unlock()
		sendError(w, http.StatusGone, "The console session expired. Connect again.")
		return
	}
	s.expires = time.Now().Add(leaseTTL)
	if s.hardStop.Before(s.expires) {
		s.expires = s.hardStop
	}
	expires := s.expires
	b.mu.Unlock()
	sendJSON(w, http.StatusOK, map[string]time.Time{"expiresAt": expires})
}

func (b *Broker) disconnect(w http.ResponseWriter, r *http.Request) {
	operator, ok := b.authorize(w, r, false)
	if !ok {
		return
	}
	b.revoke(r.PathValue("id"), operator)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (b *Broker) revoke(id string, operator owner) {
	b.mu.Lock()
	s := b.sessions[id]
	finalize := s != nil && s.owner == operator && b.stopLocked(s)
	b.mu.Unlock()
	if finalize {
		go b.finish(s)
	}
}

func (b *Broker) socket(w http.ResponseWriter, r *http.Request) {
	operator, ok := b.authorize(w, r, false)
	if !ok {
		return
	}
	protocols := websocket.Subprotocols(r)
	if !websocket.IsWebSocketUpgrade(r) || len(protocols) != 2 || protocols[0] != subprotocol || !validID(protocols[1]) {
		sendError(w, http.StatusBadRequest, "A console ticket is required.")
		return
	}
	b.mu.Lock()
	s := b.sessionLocked(r.PathValue("id"), operator)
	if s == nil || s.phase != waitingSocket || subtle.ConstantTimeCompare([]byte(s.ticket), []byte(protocols[1])) != 1 {
		b.mu.Unlock()
		sendError(w, http.StatusForbidden, "The console ticket is invalid or expired.")
		return
	}
	s.ticket = ""
	s.phase = active
	s.working = true
	s.expires = time.Now().Add(leaseTTL)
	b.mu.Unlock()
	defer b.finish(s)

	upgrader := websocket.Upgrader{
		HandshakeTimeout: 4 * time.Second, Subprotocols: []string{subprotocol},
		CheckOrigin: b.sameOrigin,
	}
	conn, err := upgrader.Upgrade(w, r, http.Header{"Cache-Control": {"no-store"}})
	if err != nil {
		return
	}
	defer conn.Close()
	if !b.validTarget(s.ctx, s) {
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(1008, "Machine verification changed"), time.Now().Add(time.Second))
		return
	}
	b.run(s, conn)
}

func (b *Broker) sessionLocked(id string, operator owner) *session {
	s := b.sessions[id]
	if s == nil || s.owner != operator || s.ctx.Err() != nil || !time.Now().Before(s.expires) {
		return nil
	}
	return s
}

func (b *Broker) authorize(w http.ResponseWriter, r *http.Request, createBrowser bool) (owner, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !b.sameOrigin(r) {
		sendError(w, http.StatusForbidden, "Console requests must come from the app origin.")
		return owner{}, false
	}
	var p owner
	if b.opts.Actor != nil {
		p.actor = b.opts.Actor(r)
	}
	if p.actor == "" || b.opts.Resolve == nil {
		sendError(w, http.StatusUnauthorized, "Sign in to open a console session.")
		return owner{}, false
	}
	cookieName, cookiePath := browserKey, "/api"
	if !b.opts.Simulated {
		cookieName, cookiePath = "__Host-"+browserKey, "/"
	}
	if cookie, err := r.Cookie(cookieName); err == nil && validID(cookie.Value) {
		p.browser = cookie.Value
	} else if createBrowser {
		var err error
		p.browser, err = randomID()
		if err != nil {
			sendError(w, http.StatusServiceUnavailable, "Could not bind the console to this browser.")
			return owner{}, false
		}
		http.SetCookie(w, &http.Cookie{
			Name: cookieName, Value: p.browser, Path: cookiePath, HttpOnly: true,
			Secure: !b.opts.Simulated || r.TLS != nil, SameSite: http.SameSiteStrictMode,
		})
	} else {
		sendError(w, http.StatusForbidden, "This browser does not own the console session.")
		return owner{}, false
	}
	return p, true
}

func (b *Broker) sameOrigin(r *http.Request) bool {
	origin := b.opts.Origin
	if origin == "" {
		scheme := "http://"
		if r.TLS != nil {
			scheme = "https://"
		}
		origin = scheme + r.Host
	}
	return r.Header.Get("Origin") == origin
}

func validID(value string) bool {
	if len(value) != idLength {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func digits(value string) bool {
	for _, c := range value {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func requestContext(request, session context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(request)
	stop := context.AfterFunc(session, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

func decodeRequest(w http.ResponseWriter, r *http.Request, value any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return false
	}
	return decoder.Decode(new(any)) == io.EOF
}

func sendJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func sendError(w http.ResponseWriter, status int, message string) {
	sendJSON(w, status, map[string]string{"error": message})
}
