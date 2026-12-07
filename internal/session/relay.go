package session

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	maxKeysHeld    = 32
	maxSerialInput = 1024
)

type controlMessage struct {
	Type  string `json:"type"`
	Token string `json:"token,omitempty"`
	Error string `json:"error,omitempty"`
}

type neutralInput struct {
	keys    map[uint32]struct{}
	pointer [6]byte
}

func (n *neutralInput) desktopInput(d *deviceStream, data []byte) error {
	switch {
	case len(data) == 8 && data[0] == 4 && data[1] <= 1 && data[2] == 0 && data[3] == 0:
		key := binary.BigEndian.Uint32(data[4:])
		_, held := n.keys[key]
		if !held && len(n.keys) >= maxKeysHeld {
			return nil
		}
		if data[1] == 1 {
			n.keys[key] = struct{}{}
		}
		if err := d.input(data); err != nil {
			return err
		}
		if data[1] == 0 {
			delete(n.keys, key)
		}
	case len(data) == 6 && data[0] == 5 && data[1] <= 31:
		if data[1] != 0 {
			copy(n.pointer[:], data)
		}
		if err := d.input(data); err != nil {
			return err
		}
		copy(n.pointer[:], data)
	}
	return nil
}

func (n *neutralInput) release(d *deviceStream) error {
	// Keep a copy of the possibly held input as we write. A failed write
	// leaves it available for a later neutralization on the same endpoint.
	packets := make([]byte, 0, len(n.keys)*8+6)
	for key := range n.keys {
		packets = append(packets, 4, 0, 0, 0)
		packets = binary.BigEndian.AppendUint32(packets, key)
	}
	if n.pointer[1] != 0 {
		pointer := n.pointer
		pointer[1] = 0
		packets = append(packets, pointer[:]...)
	}
	if len(packets) == 0 {
		return nil
	}
	if err := d.input(packets); err != nil {
		return err
	}
	clear(n.keys)
	n.pointer[1] = 0
	return nil
}

func (b *Broker) run(s *session, ws *websocket.Conn) {
	end := func(code int, message string) {
		_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, message), time.Now().Add(250*time.Millisecond))
		_ = ws.Close()
	}
	stop := context.AfterFunc(s.ctx, func() { end(websocket.CloseGoingAway, "Console session ended") })
	defer stop()

	d, err := b.connect(s.ctx, s.target, s.mode, s.peer)
	if err != nil {
		b.audit(s, "device unavailable")
		end(websocket.CloseInternalServerErr, err.Error())
		return
	}
	defer d.conn.Close()
	if !b.validTarget(s.ctx, s) || !b.alive(s) {
		end(websocket.ClosePolicyViolation, "Machine verification changed")
		return
	}

	var captureToken string
	neutral := neutralInput{keys: make(map[uint32]struct{})}
	neutralKey := s.target.ID + "\x00" + s.target.Address + "\x00" + s.target.ExpectedUUID
	defer func() {
		// Socket read has ended and there is no writer of new input.
		if err := neutral.release(d); err != nil {
			b.mu.Lock()
			b.needNeutral[neutralKey] = neutral
			b.mu.Unlock()
		}
	}()

	ws.SetReadLimit(maxSerialInput + idLength + 8)
	write := socketWriter{conn: ws}
	if err := write.control(controlMessage{Type: "ready"}); err != nil {
		return
	}
	if len(d.init) != 0 {
		if err := write.frame(websocket.BinaryMessage, d.init); err != nil {
			return
		}
	}

	b.audit(s, "connected")
	go b.readDevice(s, d, &write)
	if s.mode == serial {
		go serialKeepAlive(s, d)
	}

	var view viewState
	for b.alive(s) {
		kind, data, err := ws.ReadMessage()
		if err != nil || !b.alive(s) {
			return
		}
		switch kind {
		case websocket.TextMessage:
			var request controlMessage
			if json.Unmarshal(data, &request) != nil {
				return
			}
			switch request.Type {
			case "capture":
				if !b.validTarget(s.ctx, s) {
					return
				}
				if d.mode == desktop {
					if !view.requested {
						if write.control(controlMessage{Type: "control_error", Error: "Wait for the desktop before taking control."}) != nil {
							return
						}
						continue
					}
					if err := b.resetPrior(d, neutralKey); err != nil {
						_ = write.control(controlMessage{Type: "control_error", Error: "Remote input could not be released. Reconnect before taking control."})
						return
					}
				}
				if !b.alive(s) {
					return
				}
				if captureToken == "" {
					captureToken, err = randomID()
					if err != nil {
						return
					}
					b.audit(s, "control acquired")
				}
				if write.control(controlMessage{Type: "control", Token: captureToken}) != nil {
					return
				}
			case "release":
				if captureToken != "" {
					captureToken = ""
					if neutral.release(d) != nil {
						return
					}
					b.audit(s, "control released")
				}
				if write.control(controlMessage{Type: "released"}) != nil {
					return
				}
			default:
				return
			}
		case websocket.BinaryMessage:
			if len(data) == 0 {
				return
			}
			switch data[0] {
			case 0: // read-only RFB display controls
				if d.mode != desktop || view.send(d, data[1:]) != nil {
					return
				}
			case 1: // captured input, scoped to one capture on this socket
				if captureToken == "" || len(data) <= 1+idLength ||
					subtle.ConstantTimeCompare(data[1:1+idLength], []byte(captureToken)) != 1 {
					continue
				}
				if !b.validTarget(s.ctx, s) || !b.alive(s) {
					b.audit(s, "binding changed")
					end(websocket.ClosePolicyViolation, "Machine verification changed")
					return
				}
				payload := data[1+idLength:]
				if d.mode == desktop {
					err = neutral.desktopInput(d, payload)
				} else if len(payload) <= maxSerialInput {
					err = d.input(payload)
				}
				if err != nil {
					return
				}
			default:
				return
			}
		}
	}
}

func (b *Broker) resetPrior(d *deviceStream, key string) error {
	b.mu.Lock()
	prior, exists := b.needNeutral[key]
	b.mu.Unlock()
	if !exists {
		return nil
	}
	if err := prior.release(d); err != nil {
		return err
	}
	b.mu.Lock()
	delete(b.needNeutral, key)
	b.mu.Unlock()
	return nil
}

type viewState struct {
	formatted bool
	encodings bool
	requested bool
}

var rfbPixelFormat = []byte{0, 0, 0, 0, 8, 8, 0, 1, 0, 7, 0, 7, 0, 3, 5, 2, 0, 0, 0, 0}

func (v *viewState) send(d *deviceStream, data []byte) error {
	if len(data) == 0 {
		return errProtocol
	}
	switch data[0] {
	case 0:
		if v.formatted || v.requested || !bytes.Equal(data, rfbPixelFormat) {
			return errProtocol
		}
		v.formatted = true
	case 2:
		if v.encodings || v.requested || !safeEncodings(data) {
			return errProtocol
		}
		v.encodings = true
	case 3:
		if len(data) != 10 || data[1] > 1 || !v.formatted || !v.encodings {
			return errProtocol
		}
		if !v.requested {
			data[1] = 0 // The initial framebuffer must be a complete frame.
		}
		v.requested = true
	default:
		return errProtocol
	}
	return d.write(data)
}

func safeEncodings(data []byte) bool {
	if len(data) < 8 || len(data) > 20 || int(binary.BigEndian.Uint16(data[2:]))*4 != len(data)-4 {
		return false
	}
	for i := 4; i < len(data); i += 4 {
		switch binary.BigEndian.Uint32(data[i:]) {
		case 0, 1092, 0xffffff21:
		default:
			return false
		}
	}
	return true
}

func (b *Broker) readDevice(s *session, d *deviceStream, write *socketWriter) {
	defer s.cancel()
	buf := make([]byte, 64*1024)
	for b.alive(s) {
		data, err := d.output(buf)
		if err != nil || !b.alive(s) {
			return
		}
		if len(data) != 0 && write.frame(websocket.BinaryMessage, data) != nil {
			return
		}
	}
}

func serialKeepAlive(s *session, d *deviceStream) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			if d.keepAlive() != nil {
				s.cancel()
				return
			}
		}
	}
}

type socketWriter struct {
	conn *websocket.Conn
	mu   sync.Mutex
}

func (w *socketWriter) control(msg controlMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return w.frame(websocket.TextMessage, data)
}

func (w *socketWriter) frame(kind int, data []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return err
	}
	return w.conn.WriteMessage(kind, data)
}
