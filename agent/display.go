package main

// 7-segment clock: ROHM BU16501KS2 matrix LED driver on I2C bus 0, address 0x74.
// ROHM BU16501KS2 register map (hardware interop; see THIRD_PARTY_NOTICES.md).

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sync"
	"syscall"
)

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

type Display interface {
	Show(hour, min int, colon bool, level float64)
	Text(glyphs [4]byte, level float64)
	Off()
}

type DisplayConfig struct {
	Bus     int  `json:"bus"`
	Addr    int  `json:"addr"`
	Hour12  bool `json:"hour12"`
	Enabled bool `json:"enabled"`
}

func defaultDisplayConfig() DisplayConfig { return DisplayConfig{Bus: 0, Addr: 0x74, Enabled: true} }

type nullDisplay struct{}

func (nullDisplay) Show(int, int, bool, float64) {}
func (nullDisplay) Text([4]byte, float64)        {}
func (nullDisplay) Off()                         {}

// segment masks: bit0=a bit1=f bit2=b bit3=g bit4=e bit5=c bit6=d
var font = map[byte]byte{'0': 0x77, '1': 0x24, '2': 0x5D, '3': 0x6D, '4': 0x2E, '5': 0x6B, '6': 0x7B, '7': 0x25,
	'8': 0x7F, '9': 0x6F, ' ': 0x00, 'O': 0x77, 'N': 0x37, 'F': 0x1B, '-': 0x08, 'd': 0x7C,
	'A': 0x3F, 'I': 0x24, 'r': 0x18, 'P': 0x1F}

type buDisplay struct {
	cfg    DisplayConfig
	mu     sync.Mutex
	f      *os.File
	inited bool
	regs   [0x15]int // last value written to pattern registers 0x01..0x14 (-1 unknown)
	pwm    int
}

func NewDisplay(cfg DisplayConfig, dry bool) Display {
	if dry || !cfg.Enabled {
		return nullDisplay{}
	}
	return &buDisplay{cfg: cfg, pwm: -1}
}

func (d *buDisplay) w(reg, val byte) error {
	_, err := d.f.Write([]byte{reg, val})
	return err
}

func (d *buDisplay) open() error {
	if d.inited {
		return nil
	}
	if d.f == nil {
		f, err := os.OpenFile(fmt.Sprintf("/dev/i2c-%d", d.cfg.Bus), os.O_RDWR, 0)
		if err != nil {
			return err
		}
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 0x0703, uintptr(d.cfg.Addr)); e != 0 {
			f.Close()
			return e
		}
		d.f = f
	}
	for _, p := range [][2]byte{{0x7F, 0}, {0x21, 0}, {0x01, 0x08}, {0x11, 0x1F}, {0x12, 0}, {0x2D, 0x04}, {0x7F, 0}, {0x20, 0}, {0x7F, 1}} {
		if err := d.w(p[0], p[1]); err != nil {
			return err
		}
	}
	for i := range d.regs {
		d.regs[i] = -1
	}
	d.pwm = -1
	d.inited = true
	return nil
}

// frame writes the 20 pattern registers (only those that changed) and the global PWM.
func (d *buDisplay) frame(want [0x15]int, pwm int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	err := d.open()
	if err == nil && pwm != d.pwm {
		if err = d.w(0x7F, 0); err == nil {
			if err = d.w(0x20, byte(pwm)); err == nil {
				d.pwm = pwm
			}
		}
	}
	if err == nil {
		changed := false
		for r := 1; r <= 0x14 && err == nil; r++ {
			if want[r] != d.regs[r] {
				if !changed {
					err = d.w(0x7F, 1)
					changed = err == nil
				}
				if err == nil {
					if err = d.w(byte(r), byte(want[r])); err == nil {
						d.regs[r] = want[r]
					}
				}
			}
		}
		if changed && err == nil {
			if err = d.w(0x7F, 0); err == nil {
				err = d.w(0x30, 1)
			}
		}
	}
	if err != nil {
		if d.inited {
			logf("display: %v", err)
		}
		d.inited = false // re-initialise on the next frame
	}
}

func (d *buDisplay) render(glyphs [4]byte, colon, am, pm bool, level float64) {
	var want [0x15]int
	cur := 1 + int(math.Round(14*clamp01(level)))
	pwm := 1 + int(math.Round(62*math.Pow(clamp01(level), 1.5)))
	set := func(line, sw int) {
		r := 4*line + 1 + sw/2
		if sw%2 == 0 {
			want[r] |= cur
		} else {
			want[r] |= cur << 4
		}
	}
	for i, g := range glyphs { // glyphs[0] is the leftmost digit = LED line 3
		m := font[g]
		for s := 0; s < 7; s++ {
			if m&(1<<s) != 0 {
				set(3-i, s)
			}
		}
	}
	if am {
		set(4, 0)
	}
	if pm {
		set(4, 1)
	}
	if colon {
		set(4, 2)
	}
	d.frame(want, pwm)
}

func (d *buDisplay) Show(hour, min int, colon bool, level float64) {
	am, pm := false, false
	g := [4]byte{}
	if d.cfg.Hour12 {
		am, pm = hour < 12, hour >= 12
		hour %= 12
		if hour == 0 {
			hour = 12
		}
		g[0] = ' '
		if hour >= 10 {
			g[0] = '1'
		}
	} else {
		g[0] = byte('0' + hour/10)
	}
	g[1], g[2], g[3] = byte('0'+hour%10), byte('0'+min/10), byte('0'+min%10)
	d.render(g, colon, am, pm, level)
}

func (d *buDisplay) Text(g [4]byte, level float64) { d.render(g, false, false, false, level) }

func (d *buDisplay) Off() { d.frame([0x15]int{}, 0) }
