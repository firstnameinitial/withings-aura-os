package main

// Minimal MQTT 3.1.1 client (QoS 0 publish, QoS 0 subscribe, LWT, keepalive, auto-reconnect).

import (
	"bufio"
	"errors"
	"io"
	"log"
	"net"
	"sync"
	"time"
)

type MQTT struct {
	Addr, ClientID, User, Pass string
	WillTopic, WillPayload     string
	OnConnect                  func()
	OnMessage                  func(topic string, payload []byte)

	mu   sync.Mutex
	conn net.Conn
	subs []string
}

func mqStr(s string) []byte {
	b := []byte{byte(len(s) >> 8), byte(len(s))}
	return append(b, s...)
}

func mqPacket(hdr byte, body []byte) []byte {
	out := []byte{hdr}
	n := len(body)
	for {
		d := byte(n % 128)
		n /= 128
		if n > 0 {
			d |= 0x80
		}
		out = append(out, d)
		if n == 0 {
			break
		}
	}
	return append(out, body...)
}

func (m *MQTT) Connected() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conn != nil
}

func (m *MQTT) write(p []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conn == nil {
		return errors.New("mqtt: not connected")
	}
	m.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err := m.conn.Write(p)
	return err
}

func (m *MQTT) Publish(topic string, payload []byte, retain bool) {
	hdr := byte(0x30)
	if retain {
		hdr |= 1
	}
	body := append(mqStr(topic), payload...)
	m.write(mqPacket(hdr, body)) // errors surface in the read loop
}

func (m *MQTT) Subscribe(filter string) {
	m.mu.Lock()
	m.subs = append(m.subs, filter)
	m.mu.Unlock()
}

func (m *MQTT) session() error {
	c, err := net.DialTimeout("tcp", m.Addr, 10*time.Second)
	if err != nil {
		return err
	}
	defer func() {
		m.mu.Lock()
		m.conn = nil
		m.mu.Unlock()
		c.Close()
	}()
	flags := byte(0x02) // clean session
	body := append(mqStr("MQTT"), 4)
	payload := mqStr(m.ClientID)
	if m.WillTopic != "" {
		flags |= 0x04 | 0x20 // will, will retain
		payload = append(payload, mqStr(m.WillTopic)...)
		payload = append(payload, mqStr(m.WillPayload)...)
	}
	if m.User != "" {
		flags |= 0x80
		payload = append(payload, mqStr(m.User)...)
		if m.Pass != "" {
			flags |= 0x40
			payload = append(payload, mqStr(m.Pass)...)
		}
	}
	const keepalive = 30
	body = append(body, flags, 0, keepalive)
	body = append(body, payload...)
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Write(mqPacket(0x10, body)); err != nil {
		return err
	}
	r := bufio.NewReader(c)
	ack := make([]byte, 4)
	if _, err := io.ReadFull(r, ack); err != nil {
		return err
	}
	if ack[0] != 0x20 || ack[3] != 0 {
		return errors.New("mqtt: connection refused by broker")
	}
	c.SetDeadline(time.Time{})
	m.mu.Lock()
	m.conn = c
	subs := append([]string(nil), m.subs...)
	m.mu.Unlock()
	for i, s := range subs {
		b := []byte{0, byte(i + 1)}
		b = append(b, mqStr(s)...)
		b = append(b, 0)
		m.write(mqPacket(0x82, b))
	}
	if m.OnConnect != nil {
		go m.OnConnect()
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		t := time.NewTicker(keepalive / 2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				m.write([]byte{0xC0, 0})
			}
		}
	}()
	for {
		c.SetReadDeadline(time.Now().Add(keepalive * 2 * time.Second))
		h, err := r.ReadByte()
		if err != nil {
			return err
		}
		n, err := readRemaining(r)
		if err != nil {
			return err
		}
		if n < 0 || n > 1<<20 {
			return errors.New("mqtt: oversized packet")
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(r, buf); err != nil {
			return err
		}
		if h&0xF0 == 0x30 && n >= 2 {
			tl := int(buf[0])<<8 | int(buf[1])
			if 2+tl > n {
				continue
			}
			off := 2 + tl
			if h&0x06 != 0 { // qos>0 carries a packet id
				off += 2
			}
			if off <= n && m.OnMessage != nil {
				m.OnMessage(string(buf[2:2+tl]), buf[off:])
			}
		}
	}
}

func (m *MQTT) Run() {
	for {
		err := m.session()
		log.Printf("mqtt: %v; retrying in 5s", err)
		time.Sleep(5 * time.Second)
	}
}

// readRemaining reads an MQTT remaining-length varint: at most 4 bytes, else an error instead of an int overflow
// A malformed packet with more than 4 remaining-length bytes is refused instead of overflowing.
func readRemaining(r io.ByteReader) (int, error) {
	n, mult := 0, 1
	for i := 0; i < 4; i++ {
		d, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		n += int(d&0x7f) * mult
		mult *= 128
		if d&0x80 == 0 {
			return n, nil
		}
	}
	return 0, errors.New("mqtt: malformed remaining length")
}
