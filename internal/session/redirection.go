package session

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/anandr90/amtcommander-public/internal/amt"
	"github.com/device-management-toolkit/go-wsman-messages/v2/pkg/wsman/client"
)

const (
	desktop = "desktop"
	serial  = "serial"

	dialTimeout  = 8 * time.Second
	writeTimeout = 2 * time.Second
	digestURI    = "/RedirectionService"
)

var (
	errProtocol = errors.New("AMT returned an unexpected console response")
	errDenied   = errors.New("AMT declined the console connection")
	errTrust    = errors.New("AMT console certificate could not be verified")
	errNetwork  = errors.New("AMT console is unreachable")
)

type deviceStream struct {
	conn     net.Conn
	reader   *bufio.Reader
	mode     string
	init     []byte
	writeMu  sync.Mutex
	sequence uint32
}

func (b *Broker) connect(ctx context.Context, target amt.Target, mode string, prior devicePeer) (*deviceStream, error) {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	var conn net.Conn
	var err error
	if b.opts.Simulated {
		conn = simulate(target.Address, mode)
	} else {
		_, managementPeer, closeManagement, err := b.openManagement(ctx, target, prior)
		if err != nil {
			return nil, err
		}
		closeManagement()
		host, port := target.Address, client.RedirectionTLSPort
		if b.opts.Legacy {
			host, port = managementPeer.ip.String(), client.RedirectionNonTLSPort
		}
		redirect, err := b.dialAMT(ctx, host, port)
		if err != nil {
			return nil, err
		}
		peer, err := peerOf(redirect, b.opts.Legacy)
		if err != nil || managementPeer != peer {
			_ = redirect.Close()
			return nil, errPeer
		}
		conn = redirect
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	stream := &deviceStream{conn: conn, reader: bufio.NewReader(conn), mode: mode}
	if b.opts.Simulated || stream.authenticate(target.Username, target.Password) == nil {
		err = stream.start()
	} else {
		err = errDenied
	}
	if !stop() || err != nil {
		_ = conn.Close()
		if err != errProtocol && err != errDenied {
			err = errNetwork
		}
		return nil, err
	}
	return stream, nil
}

func (b *Broker) clientTLS(host string) (*tls.Config, error) {
	if b.opts.TLSConfig == nil || b.opts.TLSConfig.InsecureSkipVerify {
		return nil, errTrust
	}
	config := b.opts.TLSConfig.Clone()
	config.ServerName = host
	config.MinVersion = max(config.MinVersion, tls.VersionTLS12)
	config.NextProtos = nil
	return config, nil
}

func (b *Broker) dialAMT(ctx context.Context, host, port string) (net.Conn, error) {
	if b.opts.DialContext == nil {
		return nil, errors.New("AMT console network is not configured")
	}
	var config *tls.Config
	if !b.opts.Legacy {
		var err error
		config, err = b.clientTLS(host)
		if err != nil {
			return nil, err
		}
	}
	raw, err := b.opts.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		return nil, errNetwork
	}
	if config == nil {
		return raw, nil
	}
	conn := tls.Client(raw, config)
	if err := conn.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		var verification *tls.CertificateVerificationError
		if errors.As(err, &verification) {
			return nil, errTrust
		}
		return nil, errNetwork
	}
	return conn, nil
}

// The redirection command framing follows Intel DMT UI Toolkit and Console.
// Only the typed digest challenge is handled here. Browser frames never take
// part in the handshake and receive neither the challenge nor the credentials.
func (d *deviceStream) authenticate(username, password string) error {
	start := []byte{0x10, 0, 0, 0, 'S', 'O', 'L', ' '}
	if d.mode == desktop {
		start = []byte{0x10, 1, 0, 0, 'K', 'V', 'M', 'R'}
	}
	if err := d.write(start); err != nil {
		return err
	}
	reply, err := readBytes(d.reader, 4)
	if err != nil || reply[0] != 0x11 || reply[1] != 0 {
		return errDenied
	}
	info, err := readBytes(d.reader, 9)
	if err != nil {
		return err
	}
	if _, err := d.reader.Discard(int(info[8])); err != nil {
		return err
	}

	if err := d.write([]byte{0x13, 0, 0, 0, 0, 0, 0, 0, 0}); err != nil {
		return err
	}
	status, options, err := d.authReply(0)
	if err != nil || status != 0 || !bytes.Contains(options, []byte{4}) {
		return errDenied
	}
	if err := d.writeAuth(username, "", "", digestURI, "", "", "", ""); err != nil {
		return err
	}
	status, data, err := d.authReply(4)
	if err != nil || status != 1 {
		return errDenied
	}
	fields, err := digestFields(data)
	if err != nil {
		return err
	}
	var qop string
	for _, option := range strings.Split(fields[2], ",") {
		if strings.TrimSpace(option) == "auth" {
			qop = "auth"
			break
		}
	}
	if qop == "" {
		return errDenied
	}
	cnonce, err := randomID()
	if err != nil {
		return err
	}
	challenge := client.AuthChallenge{
		Username: username, Password: password, Realm: fields[0], Nonce: fields[1],
		Qop: qop, CNonce: cnonce, NonceCount: 1,
	}
	response := challenge.ComputeDigestHash("POST", digestURI, challenge.GetFormattedNonceData(challenge.Nonce))
	if err := d.writeAuth(username, fields[0], fields[1], digestURI, cnonce, "00000001", response, qop); err != nil {
		return err
	}
	if status, _, err := d.authReply(4); err != nil || status != 0 {
		return errDenied
	}
	return nil
}

func digestFields(data []byte) ([3]string, error) {
	var fields [3]string
	for i := range fields {
		if len(data) == 0 || data[0] == 0 || int(data[0]) >= len(data) {
			return fields, errProtocol
		}
		length := int(data[0])
		fields[i] = string(data[1 : length+1])
		data = data[length+1:]
	}
	return fields, nil
}

func (d *deviceStream) authReply(typ byte) (byte, []byte, error) {
	header, err := readBytes(d.reader, 9)
	if err != nil || header[0] != 0x14 || header[4] != typ {
		return 0, nil, errProtocol
	}
	size := binary.LittleEndian.Uint32(header[5:])
	if size > 4096 {
		return 0, nil, errProtocol
	}
	payload, err := readBytes(d.reader, int(size))
	return header[1], payload, err
}

func (d *deviceStream) writeAuth(fields ...string) error {
	packet := []byte{0x13, 0, 0, 0, 4, 0, 0, 0, 0}
	for _, field := range fields {
		if len(field) > 255 {
			return errProtocol
		}
		packet = append(packet, byte(len(field)))
		packet = append(packet, field...)
	}
	binary.LittleEndian.PutUint32(packet[5:], uint32(len(packet)-9))
	return d.write(packet)
}

func (d *deviceStream) start() error {
	if d.mode == serial {
		// Request 10,000-byte transmit buffer and the SDK's standard timeouts.
		settings := []byte{0x20, 0, 0, 0, 0, 0, 0, 0, 0x10, 0x27, 100, 0, 0, 0, 0x10, 0x27, 100, 0, 0, 0, 0, 0, 0, 0}
		if err := d.writeSerialPacket(settings); err != nil {
			return err
		}
		reply, err := readBytes(d.reader, 23)
		if err != nil || reply[0] != 0x21 || reply[1] != 0 {
			return errDenied
		}
		return d.writeSerialPacket([]byte{0x27, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x1b, 0, 0, 0})
	}

	if err := d.write([]byte{0x40, 0, 0, 0, 0, 0, 0, 0}); err != nil {
		return err
	}
	reply, err := readBytes(d.reader, 8)
	if err != nil || reply[0] != 0x41 || reply[1] != 0 {
		return errDenied
	}
	return d.startRFB()
}

func (d *deviceStream) startRFB() error {
	const version = "RFB 003.008\n"
	banner, err := readBytes(d.reader, len(version))
	if err != nil || (!bytes.Equal(banner, []byte(version)) && !bytes.Equal(banner, []byte("RFB 004.000\n"))) {
		return errProtocol
	}
	if err := d.write([]byte(version)); err != nil {
		return err
	}
	count, err := d.reader.ReadByte()
	if err != nil || count == 0 {
		return errDenied
	}
	options, err := readBytes(d.reader, int(count))
	if err != nil || !bytes.Contains(options, []byte{1}) {
		return errDenied
	}
	// RFB security type None uses the redirection channel's preceding digest authentication.
	if err := d.write([]byte{1}); err != nil {
		return err
	}
	status, err := readBytes(d.reader, 4)
	if err != nil || binary.BigEndian.Uint32(status) != 0 {
		return errDenied
	}
	if err := d.write([]byte{1}); err != nil { // Shared desktop, as used by DMT.
		return err
	}
	info, err := readBytes(d.reader, 24)
	if err != nil {
		return err
	}
	width, height := binary.BigEndian.Uint16(info), binary.BigEndian.Uint16(info[2:])
	length := binary.BigEndian.Uint32(info[20:])
	if width == 0 || height == 0 || width > 8192 || height > 4320 || length > 4096 {
		return errProtocol
	}
	name, err := readBytes(d.reader, int(length))
	if err != nil {
		return err
	}
	d.init = append(info, name...)
	return nil
}

func (d *deviceStream) output(buf []byte) ([]byte, error) {
	if d.mode == desktop {
		n, err := d.reader.Read(buf)
		return buf[:n], err
	}
	for {
		kind, err := d.reader.ReadByte()
		if err != nil {
			return nil, err
		}
		switch kind {
		case 0x29:
			_, err = d.reader.Discard(9)
		case 0x2b:
			_, err = d.reader.Discard(7)
		case 0x2a:
			header, err := readBytes(d.reader, 9)
			if err != nil {
				return nil, err
			}
			size := int(binary.LittleEndian.Uint16(header[7:]))
			_, err = io.ReadFull(d.reader, buf[:size])
			return buf[:size], err
		default:
			return nil, errProtocol
		}
		if err != nil {
			return nil, err
		}
	}
}

func (d *deviceStream) input(data []byte) error {
	if d.mode == desktop {
		return d.write(data)
	}
	packet := make([]byte, 10, len(data)+10)
	packet[0] = 0x28
	binary.LittleEndian.PutUint16(packet[8:], uint16(len(data)))
	return d.writeSerialPacket(append(packet, data...))
}

func (d *deviceStream) keepAlive() error {
	return d.writeSerialPacket([]byte{0x2b, 0, 0, 0, 0, 0, 0, 0})
}

func (d *deviceStream) writeSerialPacket(data []byte) error {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	binary.LittleEndian.PutUint32(data[4:], d.sequence)
	d.sequence++
	return d.write(data)
}

func (d *deviceStream) write(data []byte) error {
	if err := d.conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return err
	}
	for len(data) > 0 {
		n, err := d.conn.Write(data)
		if err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

func randomID() (string, error) {
	var data [16]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", err
	}
	return encodeID(data), nil
}

func readBytes(reader io.Reader, size int) ([]byte, error) {
	data := make([]byte, size)
	_, err := io.ReadFull(reader, data)
	return data, err
}
