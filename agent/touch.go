package main

// Touch surface: reads Linux input events and turns them into gestures.

import (
	"encoding/binary"
	"os"
	"strconv"
	"sync"
	"time"
)

type TouchConfig struct {
	Device     string            `json:"device"`
	Keys       map[string]string `json:"keys"` // EV_KEY code -> zone name
	AbsCode    int               `json:"abs_code"`
	AbsMin     int               `json:"abs_min"`
	AbsMax     int               `json:"abs_max"`
	AbsRelease int               `json:"abs_release"` // sentinel value meaning "finger lifted" (-1: none)
	AbsInvert  bool              `json:"abs_invert"`
	TapGapMs   int               `json:"tap_gap_ms"`
	LongMs     int               `json:"long_ms"`
	SlideMin   int               `json:"slide_min"` // movement (raw units) before a touch counts as a slide
}

func defaultTouchConfig() TouchConfig {
	return TouchConfig{Device: "/dev/input/event0", // 103 = top pad; the side strip reports 57 (1301 kernel module) or 106 (905 module) plus ABS_Y 1..254.
		Keys:    map[string]string{"103": "top", "57": "side", "106": "side"},
		AbsCode: 1, AbsMin: 1, AbsMax: 254, AbsRelease: -1, AbsInvert: true, TapGapMs: 300, LongMs: 1000, SlideMin: 30}
}

// Gesture kinds: "tap" (Count taps), "long" (press held), "long_release",
// "slide" (Delta = movement as a fraction of the slider, Pos = absolute 0..1), "slide_end".
type Gesture struct {
	Zone  string  `json:"zone"`
	Kind  string  `json:"kind"`
	Count int     `json:"count,omitempty"`
	Delta float64 `json:"delta,omitempty"`
	Pos   float64 `json:"pos,omitempty"`
}

type RawEvent struct {
	Type, Code uint16
	Value      int32
}

type Touch struct {
	cfg  TouchConfig
	Out  chan Gesture
	Raw  func(RawEvent) // optional tap on the raw stream (diagnostics)
	mu   sync.Mutex
	zone map[int]*zoneState

	sliding   bool
	slideSeen bool
	slideFrom int
	slideLast int
	slideT    *time.Timer
}

type zoneState struct {
	name     string
	down     bool
	downAt   time.Time
	taps     int
	long     bool
	tapTimer *time.Timer
	lngTimer *time.Timer
}

func NewTouch(cfg TouchConfig) *Touch {
	t := &Touch{cfg: cfg, Out: make(chan Gesture, 32), zone: map[int]*zoneState{}}
	for code, name := range cfg.Keys {
		if n, err := strconv.Atoi(code); err == nil {
			t.zone[n] = &zoneState{name: name}
		}
	}
	return t
}

func (t *Touch) emit(g Gesture) {
	select {
	case t.Out <- g:
	default:
	}
}

func (t *Touch) frac(v int) float64 {
	span := float64(t.cfg.AbsMax - t.cfg.AbsMin)
	if span <= 0 {
		return 0
	}
	f := clamp01(float64(v-t.cfg.AbsMin) / span)
	if t.cfg.AbsInvert {
		f = 1 - f
	}
	return f
}

func (t *Touch) key(code int, down bool) {
	z := t.zone[code]
	if z == nil {
		return
	}
	gap := time.Duration(t.cfg.TapGapMs) * time.Millisecond
	if down {
		z.down, z.downAt, z.long = true, time.Now(), false
		if z.tapTimer != nil {
			z.tapTimer.Stop()
		}
		if z.lngTimer != nil {
			z.lngTimer.Stop()
		}
		z.lngTimer = time.AfterFunc(time.Duration(t.cfg.LongMs)*time.Millisecond, func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			if z.down && !t.slideSeen {
				z.long = true
				t.emit(Gesture{Zone: z.name, Kind: "long", Count: z.taps + 1})
			}
		})
		return
	}
	if !z.down {
		return
	}
	z.down = false
	if z.name == "side" {
		defer t.endSlide()
	}
	if z.lngTimer != nil {
		z.lngTimer.Stop()
	}
	if z.long {
		z.taps = 0
		t.emit(Gesture{Zone: z.name, Kind: "long_release"})
		return
	}
	if t.slideSeen { // the touch was a slide, not a tap
		z.taps = 0
		return
	}
	z.taps++
	t.emit(Gesture{Zone: z.name, Kind: "press", Count: z.taps})
	z.tapTimer = time.AfterFunc(gap, func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if !z.down && z.taps > 0 {
			t.emit(Gesture{Zone: z.name, Kind: "tap", Count: z.taps})
			z.taps = 0
		}
	})
}

func (t *Touch) endSlide() {
	if t.sliding && t.slideSeen {
		t.emit(Gesture{Zone: "side", Kind: "slide_end", Pos: t.frac(t.slideLast)})
	}
	t.sliding, t.slideSeen = false, false
}

func (t *Touch) abs(v int) {
	if v == t.cfg.AbsRelease {
		t.endSlide()
		return
	}
	if !t.sliding {
		t.sliding, t.slideSeen, t.slideFrom, t.slideLast = true, false, v, v
	}
	if !t.slideSeen {
		d := v - t.slideFrom
		if d < 0 {
			d = -d
		}
		if d < t.cfg.SlideMin {
			t.slideLast = v
			goto rearm
		}
		t.slideSeen = true
		t.slideLast = t.slideFrom
	}
	if v != t.slideLast {
		t.emit(Gesture{Zone: "side", Kind: "slide", Delta: t.frac(v) - t.frac(t.slideLast), Pos: t.frac(v)})
		t.slideLast = v
	}
rearm:
	// if the driver has no release sentinel, treat 400 ms of silence as release
	if t.slideT != nil {
		t.slideT.Stop()
	}
	t.slideT = time.AfterFunc(400*time.Millisecond, func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		t.endSlide()
	})
}

func (t *Touch) Run() {
	for {
		f, err := os.Open(t.cfg.Device)
		if err != nil {
			logf("touch: %v", err)
			time.Sleep(10 * time.Second)
			continue
		}
		buf := make([]byte, 16) // struct input_event on 32-bit ARM
		for {
			if _, err := f.Read(buf); err != nil {
				logf("touch: %v", err)
				break
			}
			ev := RawEvent{binary.LittleEndian.Uint16(buf[8:]), binary.LittleEndian.Uint16(buf[10:]), int32(binary.LittleEndian.Uint32(buf[12:]))}
			if t.Raw != nil {
				t.Raw(ev)
			}
			t.mu.Lock()
			switch ev.Type {
			case 1:
				t.key(int(ev.Code), ev.Value != 0)
			case 3:
				if int(ev.Code) == t.cfg.AbsCode {
					t.abs(int(ev.Value))
				}
			}
			t.mu.Unlock()
		}
		f.Close()
		time.Sleep(2 * time.Second)
	}
}
