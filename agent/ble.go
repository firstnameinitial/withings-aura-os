package main

// Bluetooth LE scanner, offered to Home Assistant as an ESPHome-style Bluetooth proxy (passive, raw
// advertisements, plaintext native API). Reads the controller through a raw HCI socket; no bluetoothd needed.

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

type bleAdv struct {
	addr     uint64
	addrType uint32
	rssi     int32
	data     []byte
}

type bleHub struct {
	mu   sync.Mutex
	subs map[chan bleAdv]bool
	seen uint64
}

func (h *bleHub) pub(a bleAdv) {
	h.mu.Lock()
	h.seen++
	for c := range h.subs {
		select {
		case c <- a:
		default: // slow client: drop
		}
	}
	h.mu.Unlock()
}

func hciCmd(fd int, ogf, ocf uint16, params []byte) error {
	op := ogf<<10 | ocf
	b := append([]byte{0x01, byte(op), byte(op >> 8), byte(len(params))}, params...)
	_, err := syscall.Write(fd, b)
	time.Sleep(50 * time.Millisecond)
	return err
}

// scan opens hci<dev> and feeds advertising reports to the hub until an error occurs.
func (h *bleHub) scan(dev int, interval, window uint16) error {
	fd, err := syscall.Socket(31 /*AF_BLUETOOTH*/, syscall.SOCK_RAW, 1 /*BTPROTO_HCI*/)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	sa := [6]byte{31, 0, byte(dev), byte(dev >> 8), 0, 0} // family, dev, channel raw
	if _, _, e := syscall.RawSyscall(syscall.SYS_BIND, uintptr(fd), uintptr(unsafe.Pointer(&sa[0])), 6); e != 0 {
		return fmt.Errorf("bind hci%d: %v", dev, e)
	}
	// filter: HCI event packets, LE meta event (0x3E) only (sizeof(struct hci_ufilter) == 16 with alignment padding)
	var flt [16]byte
	binary.LittleEndian.PutUint32(flt[0:], 1<<4)
	binary.LittleEndian.PutUint32(flt[8:], 1<<(0x3E-32))
	if _, _, e := syscall.RawSyscall6(syscall.SYS_SETSOCKOPT, uintptr(fd), 0 /*SOL_HCI*/, 2 /*HCI_FILTER*/, uintptr(unsafe.Pointer(&flt[0])), 16, 0); e != 0 {
		return fmt.Errorf("hci filter: %v", e)
	}
	hciCmd(fd, 0x08, 0x000C, []byte{0, 0}) // scan off (ignore result)
	p := []byte{0 /*passive*/, byte(interval), byte(interval >> 8), byte(window), byte(window >> 8), 0, 0}
	if err := hciCmd(fd, 0x08, 0x000B, p); err != nil {
		return err
	}
	if err := hciCmd(fd, 0x08, 0x000C, []byte{1, 0}); err != nil { // on, keep duplicates
		return err
	}
	tv := syscall.Timeval{Sec: 60}
	syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv)
	buf := make([]byte, 512)
	for {
		n, err := syscall.Read(fd, buf)
		if err == syscall.EINTR { // a signal (the Go runtime sends them) interrupted the read: just read again
			continue
		}
		if err != nil {
			return err // includes 60 s of silence: restart the scan
		}
		b := buf[:n]
		if n < 5 || b[0] != 0x04 || b[1] != 0x3E || b[3] != 0x02 {
			continue
		}
		num := int(b[4])
		q := b[5:]
		for i := 0; i < num && len(q) >= 9; i++ {
			dl := int(q[8])
			if len(q) < 9+dl+1 {
				break
			}
			var addr uint64
			for j := 5; j >= 0; j-- {
				addr = addr<<8 | uint64(q[2+j])
			}
			d := make([]byte, dl)
			copy(d, q[9:9+dl])
			h.pub(bleAdv{addr: addr, addrType: uint32(q[1]), rssi: int32(int8(q[9+dl])) + bleRSSIOffset.Load(), data: d})
			q = q[10+dl:]
		}
	}
}

// bleRSSIOffset corrects the signal strength this radio reports. The BCM4330 firmware reports advertising
// RSSI far too high (up to +13 dBm, typically -30 for devices across the house), so distances came out far too short.
var bleRSSIOffset atomic.Int32

// ---- protobuf, just enough -------------------------------------------------

func pbVarint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}
func pbUint(b []byte, f int, v uint64) []byte { return pbVarint(pbVarint(b, uint64(f)<<3), v) }
func pbBytes(b []byte, f int, v []byte) []byte {
	return append(pbVarint(pbVarint(b, uint64(f)<<3|2), uint64(len(v))), v...)
}
func pbStr(b []byte, f int, s string) []byte { return pbBytes(b, f, []byte(s)) }
func pbSint(b []byte, f int, v int32) []byte {
	return pbUint(b, f, uint64(uint32(v<<1)^uint32(v>>31)))
}

func espWrite(w io.Writer, typ int, payload []byte) error {
	b := pbVarint([]byte{0}, uint64(len(payload)))
	b = pbVarint(b, uint64(typ))
	_, err := w.Write(append(b, payload...))
	return err
}

func espRead(r *bufio.Reader) (int, []byte, error) {
	z, err := r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	if z != 0 {
		return 0, nil, fmt.Errorf("not plaintext framing")
	}
	ln, err := binary.ReadUvarint(r)
	if err != nil {
		return 0, nil, err
	}
	typ, err := binary.ReadUvarint(r)
	if err != nil || ln > 65536 {
		return 0, nil, fmt.Errorf("bad frame")
	}
	p := make([]byte, ln)
	_, err = io.ReadFull(r, p)
	return int(typ), p, err
}

func (a *App) espServe(c net.Conn, h *bleHub, mac, btmac string) {
	defer c.Close()
	r := bufio.NewReader(c)
	var wmu sync.Mutex
	send := func(typ int, p []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		c.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return espWrite(c, typ, p)
	}
	var sub chan bleAdv
	defer func() {
		if sub != nil {
			h.mu.Lock()
			delete(h.subs, sub)
			h.mu.Unlock()
		}
	}()
	name := a.cfg.DeviceID + "-ble"
	for {
		c.SetReadDeadline(time.Now().Add(150 * time.Second))
		typ, _, err := espRead(r)
		if err != nil {
			return
		}
		switch typ {
		case 1: // Hello
			p := pbUint(nil, 1, 1)
			p = pbUint(p, 2, 10)
			p = pbStr(p, 3, "aurad "+version)
			p = pbStr(p, 4, name)
			err = send(2, p)
		case 3: // Connect (no password)
			err = send(4, nil)
		case 5: // Disconnect
			send(6, nil)
			return
		case 7: // Ping
			err = send(8, nil)
		case 9: // DeviceInfo
			p := pbStr(nil, 2, name)
			p = pbStr(p, 3, mac)
			p = pbStr(p, 4, "2026.11.0")
			p = pbStr(p, 5, "aurad "+version)
			p = pbStr(p, 6, "Withings Aura WSD01")
			p = pbStr(p, 12, "Withings (own firmware)")
			p = pbStr(p, 13, a.cfg.DeviceName+" Bluetooth")
			p = pbUint(p, 15, 1|32) // passive scan, raw advertisements
			p = pbStr(p, 18, btmac)
			err = send(10, p)
		case 11: // ListEntities
			err = send(19, nil)
		case 80: // connections free
			err = send(81, pbUint(pbUint(nil, 1, 0), 2, 0))
		case 66: // subscribe advertisements
			if sub != nil {
				break
			}
			sub = make(chan bleAdv, 256)
			h.mu.Lock()
			h.subs[sub] = true
			h.mu.Unlock()
			go func(ch chan bleAdv) {
				tk := time.NewTicker(100 * time.Millisecond)
				defer tk.Stop()
				var batch []byte
				n := 0
				for {
					select {
					case ad := <-ch:
						m := pbUint(nil, 1, ad.addr)
						m = pbSint(m, 2, ad.rssi)
						m = pbUint(m, 3, uint64(ad.addrType))
						m = pbBytes(m, 4, ad.data)
						batch = pbBytes(batch, 1, m)
						n++
						if n < 16 {
							continue
						}
					case <-tk.C:
						if n == 0 {
							continue
						}
					}
					if send(93, batch) != nil {
						c.Close()
						return
					}
					batch, n = nil, 0
				}
			}(sub)
		}
		if err != nil {
			return
		}
	}
}

// runBLE starts the scanner and the proxy server.
func (a *App) runBLE(addr string) {
	h := &bleHub{subs: map[chan bleAdv]bool{}}
	go func() {
		for {
			err := h.scan(0, 0x00A0, 0x0030) // 100 ms interval, 30 ms window: leaves air time for WiFi on the shared chip
			logf("ble: scan stopped: %v", err)
			time.Sleep(15 * time.Second)
		}
	}()
	go func() {
		var last uint64
		for {
			time.Sleep(60 * time.Second)
			h.mu.Lock()
			n := h.seen
			h.mu.Unlock()
			a.pub("sensor/ble_adverts", fmt.Sprintf("%d", n-last), true)
			last = n
		}
	}()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		logf("ble: %v", err)
		return
	}
	mac, btmac := "00:00:00:00:00:00", "00:00:00:00:00:00"
	if ifc, err := net.InterfaceByName("wlan0"); err == nil {
		mac = fmt.Sprintf("%X", []byte(ifc.HardwareAddr))
		s := ""
		for i, b := range ifc.HardwareAddr {
			if i > 0 {
				s += ":"
			}
			s += fmt.Sprintf("%02X", b)
		}
		mac = s
		hb := append([]byte{}, ifc.HardwareAddr...)
		hb[5]++ // the chip's Bluetooth address is the WiFi address plus one
		btmac = fmt.Sprintf("%02X:%02X:%02X:%02X:%02X:%02X", hb[0], hb[1], hb[2], hb[3], hb[4], hb[5])
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			time.Sleep(time.Second)
			continue
		}
		go a.espServe(c, h, mac, btmac)
	}
}
