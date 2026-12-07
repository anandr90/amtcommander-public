package session

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
	"github.com/gorilla/websocket"
)

func TestSerialTicketAndCapture(t *testing.T) {
	var revision atomic.Int64
	b := New(Options{
		Simulated: true,
		Actor:     func(r *http.Request) string { return r.Header.Get("X-Test-Operator") },
		Resolve: func(_ context.Context, id string) (amt.Target, error) {
			return amt.Target{
				ID: id, Address: "node-01.example.test", Revision: revision.Load(),
				Capabilities: amt.Capabilities{Desktop: true, Serial: true},
			}, nil
		},
	})
	t.Cleanup(b.Close)
	mux := http.NewServeMux()
	b.Register(mux)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	request := func(method, path, operator, origin, body string, cookie *http.Cookie) *http.Response {
		t.Helper()
		r, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Origin", origin)
		r.Header.Set("X-Test-Operator", operator)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		reply, err := server.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = reply.Body.Close() })
		return reply
	}
	const path = "/api/machines/fixture/sessions"
	created := request("POST", path, "operator", server.URL, `{"mode":"serial"}`, nil)
	if created.StatusCode != http.StatusCreated || len(created.Cookies()) != 1 {
		t.Fatalf("create: %s", created.Status)
	}
	var result startup
	if err := json.NewDecoder(created.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	cookie := created.Cookies()[0]
	base := "/api/sessions/" + result.ID
	if status := request("POST", path, "other", server.URL, `{"mode":"desktop"}`, nil).StatusCode; status != http.StatusConflict {
		t.Fatalf("two modes on one machine: got %d", status)
	}
	if status := request("DELETE", base, "operator", "http://another-origin.test", "", cookie).StatusCode; status != http.StatusForbidden {
		t.Fatalf("cross-origin request: got %d", status)
	}

	dial := func(actor string, binding *http.Cookie, ticket string) (*websocket.Conn, int) {
		t.Helper()
		headers := http.Header{"Origin": {server.URL}, "X-Test-Operator": {actor}, "Cookie": {binding.Name + "=" + binding.Value}}
		dialer := websocket.Dialer{Subprotocols: []string{subprotocol, ticket}, HandshakeTimeout: time.Second}
		socket, reply, err := dialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+base+"/stream", headers)
		if err != nil && reply == nil {
			t.Fatal(err)
		}
		if reply == nil {
			return socket, http.StatusSwitchingProtocols
		}
		_ = reply.Body.Close()
		return socket, reply.StatusCode
	}
	otherCookie := *cookie
	otherCookie.Value = strings.Repeat("a", 32)
	if _, status := dial("operator", &otherCookie, result.Ticket); status != http.StatusForbidden {
		t.Fatalf("ticket opened in another browser: %d", status)
	}
	if _, status := dial("other", cookie, result.Ticket); status != http.StatusForbidden {
		t.Fatalf("ticket opened by another operator: %d", status)
	}
	socket, status := dial("operator", cookie, result.Ticket)
	if status != http.StatusSwitchingProtocols || socket == nil {
		t.Fatalf("owner could not open stream: %d", status)
	}
	defer socket.Close()
	if _, status := dial("operator", cookie, result.Ticket); status != http.StatusForbidden {
		t.Fatalf("ticket replay: %d", status)
	}
	readFrame := func(typ int) []byte {
		t.Helper()
		_ = socket.SetReadDeadline(time.Now().Add(3 * time.Second))
		kind, data, err := socket.ReadMessage()
		if err != nil || kind != typ {
			t.Fatalf("read frame: kind %d, %v", kind, err)
		}
		return data
	}
	control := func(expected string) controlMessage {
		t.Helper()
		var message controlMessage
		if err := json.Unmarshal(readFrame(websocket.TextMessage), &message); err != nil || message.Type != expected {
			t.Fatalf("expected %s, got %s (%v)", expected, message.Type, err)
		}
		return message
	}
	command := func(typ string) {
		t.Helper()
		if err := socket.WriteJSON(controlMessage{Type: typ}); err != nil {
			t.Fatal(err)
		}
	}
	input := func(token, value string) {
		t.Helper()
		if err := socket.WriteMessage(websocket.BinaryMessage, append([]byte{1}, token+value...)); err != nil {
			t.Fatal(err)
		}
	}

	control("ready")
	if data := readFrame(websocket.BinaryMessage); !bytes.Contains(data, []byte("simulator>")) {
		t.Fatalf("missing serial fixture prompt")
	}
	input(strings.Repeat("a", 32), "view-only")
	command("capture")
	first := control("control").Token
	input(first, "first capture")
	if got := string(readFrame(websocket.BinaryMessage)); got != "first capture" {
		t.Fatalf("first capture data = %q", got)
	}
	command("release")
	control("released")
	input(first, "released")
	command("capture")
	second := control("control").Token
	if second == first {
		t.Fatal("recapture reused the old input token")
	}
	input(first, "stale")
	input(second, "second capture")
	if got := string(readFrame(websocket.BinaryMessage)); got != "second capture" {
		t.Fatalf("second capture data = %q", got)
	}

	revision.Store(1)
	input(second, "must never reach an invalidated binding")
	_ = socket.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, data, err := socket.ReadMessage(); err == nil {
		t.Fatalf("old capture forwarded data after invalidation: %q", data)
	}
}

func TestExpiredTicketReleasesMachine(t *testing.T) {
	b := New(Options{})
	t.Cleanup(b.Close)
	b.mu.Lock()
	ctx, cancel := context.WithCancel(b.ctx)
	s := &session{id: "fixture", target: amt.Target{ID: "machine"}, ctx: ctx, cancel: cancel, expires: time.Now().Add(-time.Second), phase: waitingSocket}
	b.sessions[s.id] = s
	b.perMachine[s.target.ID] = s
	b.wg.Add(1)
	b.mu.Unlock()
	select {
	case <-s.ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("unclaimed ticket did not expire")
	}
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		b.mu.Lock()
		es, active := b.perMachine[s.target.ID]
		b.mu.Unlock()
		if !active {
			return
		}
		if es != s {
			t.Fatal("expired session unexpectedly replaced")
		}
	}
	t.Fatal("expired ticket kept its machine reservation")
}

func TestDesktopReleasesPressedInput(t *testing.T) {
	client, firmware := net.Pipe()
	defer client.Close()
	defer firmware.Close()
	d := &deviceStream{conn: client, mode: desktop}
	pending := neutralInput{keys: make(map[uint32]struct{})}
	pressed := []byte{4, 1, 0, 0, 0, 0, 0xff, 0xe3, 5, 1, 0, 20, 0, 30}
	expected := append(bytes.Clone(pressed), []byte{4, 0, 0, 0, 0, 0, 0xff, 0xe3, 5, 0, 0, 20, 0, 30}...)
	received := make(chan []byte, 1)
	go func() {
		data := make([]byte, len(expected))
		_, _ = io.ReadFull(firmware, data)
		received <- data
	}()
	if err := pending.desktopInput(d, pressed[:8]); err != nil {
		t.Fatal(err)
	}
	if err := pending.desktopInput(d, pressed[8:]); err != nil {
		t.Fatal(err)
	}
	if err := pending.release(d); err != nil {
		t.Fatal(err)
	}
	if data := <-received; !bytes.Equal(data, expected) {
		t.Fatalf("expected release packets %x, got %x", expected, data)
	}
}
