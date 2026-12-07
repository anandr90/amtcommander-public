package session

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"time"
)

//go:embed demo-screen.png
var demoPNG []byte

func simulate(address, mode string) net.Conn {
	browserSide, firmwareSide := net.Pipe()
	go func() {
		defer firmwareSide.Close()
		if mode == serial {
			_ = simulateSerial(address, firmwareSide)
		} else {
			_ = simulateDesktop(firmwareSide)
		}
	}()
	return browserSide
}

func simulateSerial(address string, conn net.Conn) error {
	if _, err := readBytes(conn, 24); err != nil {
		return err
	}
	settings := make([]byte, 23)
	settings[0] = 0x21
	if _, err := conn.Write(settings); err != nil {
		return err
	}
	if _, err := readBytes(conn, 14); err != nil {
		return err
	}
	var seq uint32
	send := func(data []byte) error {
		header := make([]byte, 10, len(data)+10)
		header[0] = 0x2a
		binary.LittleEndian.PutUint32(header[4:], seq)
		binary.LittleEndian.PutUint16(header[8:], uint16(len(data)))
		seq++
		_, err := conn.Write(append(header, data...))
		return err
	}
	if err := send([]byte(fmt.Sprintf("AMTCommander simulated serial console\r\n%s\r\n\r\nTyped input appears here.\r\n\r\nsimulator> ", address))); err != nil {
		return err
	}
	for {
		header, err := readBytes(conn, 8)
		if err != nil {
			return err
		}
		if header[0] == 0x2b {
			continue
		}
		if header[0] != 0x28 {
			return errProtocol
		}
		length, err := readBytes(conn, 2)
		if err != nil {
			return err
		}
		data, err := readBytes(conn, int(binary.LittleEndian.Uint16(length)))
		if err != nil {
			return err
		}
		var echo []byte
		for _, ch := range data {
			switch {
			case ch == '\r':
				echo = append(echo, []byte("\r\nsimulator> ")...)
			case ch == 0x08 || ch == 0x7f:
				echo = append(echo, '\b', ' ', '\b')
			case ch >= 0x20:
				echo = append(echo, ch)
			}
		}
		if len(echo) != 0 {
			if err := send(echo); err != nil {
				return err
			}
		}
	}
}

func simulateDesktop(conn net.Conn) error {
	frame, err := png.Decode(bytes.NewReader(demoPNG))
	if err != nil {
		return err
	}
	bounds := frame.Bounds()
	if _, err := readBytes(conn, 8); err != nil {
		return err
	}
	banner := append([]byte{0x41, 0, 0, 0, 0, 0, 0, 0}, "RFB 003.008\n"...)
	if _, err := conn.Write(banner); err != nil {
		return err
	}
	if _, err := readBytes(conn, 12); err != nil {
		return err
	}
	if _, err := conn.Write([]byte{1, 1}); err != nil {
		return err
	}
	if _, err := readBytes(conn, 1); err != nil {
		return err
	}
	if _, err := conn.Write(make([]byte, 4)); err != nil {
		return err
	}
	if _, err := readBytes(conn, 1); err != nil {
		return err
	}
	name := "AMTCommander simulator"
	init := make([]byte, 24, 24+len(name))
	binary.BigEndian.PutUint16(init, uint16(bounds.Dx()))
	binary.BigEndian.PutUint16(init[2:], uint16(bounds.Dy()))
	copy(init[4:], rfbPixelFormat[4:])
	binary.BigEndian.PutUint32(init[20:], uint32(len(name)))
	if _, err := conn.Write(append(init, name...)); err != nil {
		return err
	}

	first, dirty := true, false
	var buttons byte
	pulseTick := time.NewTicker(150 * time.Millisecond)
	defer pulseTick.Stop()
	input := make(chan []byte)
	done := make(chan struct{})
	defer close(done)
	go func() {
		defer close(input)
		for {
			packet, err := readRFBClientPacket(conn)
			if err != nil {
				return
			}
			select {
			case input <- packet:
			case <-done:
				return
			}
		}
	}()

	pending := false
	lastPulse := false
	for {
		select {
		case packet, ok := <-input:
			if !ok {
				return nil
			}
			switch packet[0] {
			case 3:
				pending = true
			case 4:
				if packet[1] == 1 {
					dirty = true
				}
			case 5:
				if packet[1] != 0 && packet[1] != buttons {
					dirty = true
				}
				buttons = packet[1]
			}
		case <-pulseTick.C:
		}
		if !pending || (!first && !dirty) {
			continue
		}
		var pixels []byte
		if first {
			pixels = framebuffer(frame, bounds, false)
		} else {
			lastPulse = !lastPulse
			pixels = framebuffer(frame, image.Rect(49, 332, 65, 348), lastPulse)
		}
		if _, err := conn.Write(pixels); err != nil {
			return err
		}
		first, dirty, pending = false, false, false
	}
}

func readRFBClientPacket(conn io.Reader) ([]byte, error) {
	var op [1]byte
	if _, err := io.ReadFull(conn, op[:]); err != nil {
		return nil, err
	}
	sizes := map[byte]int{0: 19, 2: 3, 3: 9, 4: 7, 5: 5}
	size, ok := sizes[op[0]]
	if !ok {
		return nil, errProtocol
	}
	body, err := readBytes(conn, size)
	if err != nil {
		return nil, err
	}
	if op[0] == 2 {
		if _, err := readBytes(conn, int(binary.BigEndian.Uint16(body[1:]))*4); err != nil {
			return nil, err
		}
	}
	return append(op[:], body...), nil
}

func framebuffer(frame image.Image, region image.Rectangle, pulse bool) []byte {
	const tile = 64
	count := ((region.Dx() + tile - 1) / tile) * ((region.Dy() + tile - 1) / tile)
	data := make([]byte, 4, 4+count*12+region.Dx()*region.Dy())
	binary.BigEndian.PutUint16(data[2:], uint16(count))
	for y := region.Min.Y; y < region.Max.Y; y += tile {
		for x := region.Min.X; x < region.Max.X; x += tile {
			width, height := min(tile, region.Max.X-x), min(tile, region.Max.Y-y)
			for _, value := range []int{x, y, width, height} {
				data = binary.BigEndian.AppendUint16(data, uint16(value))
			}
			data = binary.BigEndian.AppendUint32(data, 0)
			for row := y; row < y+height; row++ {
				for col := x; col < x+width; col++ {
					c := frame.At(col, row)
					if pulse {
						c = color.RGBA{R: 255, G: 236, B: 140, A: 255}
					}
					r, g, b, _ := c.RGBA()
					data = append(data, byte((r>>13)<<5|(g>>13)<<2|(b>>14)))
				}
			}
		}
	}
	return data
}
