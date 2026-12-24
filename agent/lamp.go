package main

// Lamp engine: four 16-bit PWM channels (red, green, blue, white), perceptual fades,
// colour temperature built from red+green+white (no blue below the white point),
// and the sunrise / sunset / night-light effects.

import (
	"context"
	"math"
	"os"
	"strconv"
	"sync"
	"time"
)

const gamma = 2.2

type Vec [4]float64 // R, G, B, W as linear light, 0..1

func lerpVec(a, b Vec, t float64) Vec {
	var o Vec
	for i := range o {
		o[i] = a[i] + (b[i]-a[i])*t
	}
	return o
}

func (v Vec) scale(s float64) Vec {
	for i := range v {
		v[i] *= s
	}
	return v
}

// KelvinPoint is one calibration point: channel weights (linear light) for a colour temperature.
type KelvinPoint struct {
	K    float64 `json:"k"`
	RGBW Vec     `json:"rgbw"`
}

type LampConfig struct {
	Paths      [4]string     `json:"paths"`
	MaxPWM     [4]float64    `json:"max_pwm"`   // per-channel full-scale count (calibration)
	OffValue   int           `json:"off_value"` // count written for "off"
	MinOn      int           `json:"min_on"`    // lowest count that is visibly on
	PowerCap   float64       `json:"power_cap"` // limit on the sum of all four counts (thermal headroom, from the stock table)
	Kelvin     []KelvinPoint `json:"kelvin"`
	NightRGBW  Vec           `json:"night_rgbw"` // legacy deep-red level
	Reading    LampState     `json:"reading"`    // saved reading-light preset (color_temp or rgbw + bri)
	SunriseEnd float64       `json:"sunrise_end_kelvin"`
	SunriseMax float64       `json:"sunrise_max_brightness"` // 0..1 perceptual
}

func defaultLampConfig() LampConfig {
	return LampConfig{
		Paths: [4]string{"/sys/class/leds/Red/brightness", "/sys/class/leds/Green/brightness",
			"/sys/class/leds/Blue/brightness", "/sys/class/leds/White/brightness"},
		// Full-scale counts follow the highest values the stock firmware ever drives (staticLight.cfg):
		// red 51868, green 52945, white 65535; blue is limited to 65535/3.5 in stock colour mode.
		MaxPWM: [4]float64{52000, 53000, 18700, 65535},
		// The stock firmware never writes 0 (that disables the PWM channel); 1 means zero duty.
		OffValue: 1, MinOn: 2, PowerCap: 120000,
		// Warm white on this lamp is red+green; the white LED is cool and only joins higher up.
		// Starting points derived from the stock white table, to be tuned by eye.
		Kelvin: []KelvinPoint{
			{1000, Vec{1, 0.05, 0, 0}},
			{1300, Vec{1, 0.15, 0, 0}},
			{1600, Vec{1, 0.30, 0, 0}},
			{1900, Vec{1, 0.48, 0, 0}},
			{2200, Vec{1, 0.65, 0, 0.01}},
			{2700, Vec{1, 0.90, 0, 0.12}},
			{3000, Vec{1, 1, 0, 0.26}},
			{4000, Vec{0.7, 0.72, 0, 0.6}},
			{5000, Vec{0.45, 0.47, 0, 0.85}},
			{6500, Vec{0.27, 0.28, 0, 1}},
		},
		NightRGBW:  Vec{0.00015, 0, 0, 0},
		Reading:    LampState{Mode: "color_temp", Kelvin: 2200, Bri: 0.25},
		SunriseEnd: 3000, SunriseMax: 1,
	}
}

type LampState struct {
	On     bool    `json:"on"`
	Bri    float64 `json:"bri"`  // 0..1 perceptual
	Mode   string  `json:"mode"` // "rgbw" or "color_temp"
	RGBW   Vec     `json:"rgbw"` // 0..1 as sent by the controller (gamma-encoded)
	Kelvin float64 `json:"kelvin"`
	Effect string  `json:"effect"`
}

type Lamp struct {
	cfg LampConfig
	mu  sync.Mutex
	st  LampState
	f   [4]*os.File
	out [4]int // last counts written

	cur, from, to  Vec // linear light
	fromP, toP     Vec // precomputed cube-root perceptual fade endpoints
	fadeStart      time.Time
	fadeDur        time.Duration
	kick          chan struct{}
	cancelFx      context.CancelFunc
	held          bool // active wake effect started on an already-lit lamp
	OnChange      func(LampState)
	dry           bool
}

func NewLamp(cfg LampConfig, st LampState, dry bool) *Lamp {
	l := &Lamp{cfg: cfg, st: st, kick: make(chan struct{}, 1), dry: dry}
	if l.st.Mode == "" {
		l.st = LampState{Bri: 0.4, Mode: "color_temp", Kelvin: 2200, RGBW: Vec{1, 0.3, 0, 0}}
	}
	l.st.On, l.st.Effect = false, ""
	for i := range l.out {
		l.out[i] = -1
	}
	if !dry {
		for i, p := range cfg.Paths {
			f, err := os.OpenFile(p, os.O_WRONLY, 0)
			if err != nil {
				logf("lamp: %v", err)
				continue
			}
			l.f[i] = f
		}
	}
	go l.run()
	return l
}

func (l *Lamp) kelvin(k float64) Vec {
	pts := l.cfg.Kelvin
	if len(pts) == 0 {
		return Vec{1, 0.3, 0, 0}
	}
	if k <= pts[0].K {
		return pts[0].RGBW
	}
	for i := 1; i < len(pts); i++ {
		if k <= pts[i].K {
			t := (k - pts[i-1].K) / (pts[i].K - pts[i-1].K)
			return lerpVec(pts[i-1].RGBW, pts[i].RGBW, t)
		}
	}
	return pts[len(pts)-1].RGBW
}

// target returns the linear-light output for the logical state.
func (l *Lamp) target(s LampState) Vec {
	if !s.On {
		return Vec{}
	}
	var c Vec
	if s.Mode == "color_temp" {
		c = l.kelvin(s.Kelvin)
	} else {
		m := 0.0
		for i := range c {
			c[i] = math.Pow(clamp01(s.RGBW[i]), gamma)
			m = math.Max(m, c[i])
		}
		if m == 0 {
			c = Vec{1, 1, 1, 1}
			m = 1
		}
		c = c.scale(1 / m)
	}
	return c.scale(math.Pow(clamp01(s.Bri), gamma))
}

func clamp01(x float64) float64 { return math.Max(0, math.Min(1, x)) }

func (l *Lamp) write(v Vec, target Vec) {
	if l.cfg.PowerCap > 0 {
		sum := 0.0
		for i := range v {
			sum += clamp01(v[i]) * l.cfg.MaxPWM[i]
		}
		if sum > l.cfg.PowerCap {
			v = v.scale(l.cfg.PowerCap / sum)
		}
	}
	var buf [16]byte
	for i := range v {
		n := int(math.Round(clamp01(v[i]) * l.cfg.MaxPWM[i]))
		if v[i] > 0 && target[i] > 0 && n < l.cfg.MinOn {
			n = l.cfg.MinOn
		}
		if v[i] <= 0 || n <= l.cfg.OffValue {
			n = l.cfg.OffValue
		}
		if n == l.out[i] {
			continue
		}
		l.out[i] = n
		if l.f[i] != nil {
			b := append(strconv.AppendInt(buf[:0], int64(n), 10), '\n')
			l.f[i].WriteAt(b, 0)
		}
	}
}

func (l *Lamp) run() {
	t := time.NewTicker(10 * time.Millisecond)
	t.Stop()
	defer t.Stop()
	active := true
	first := true
	for {
		if first {
			first = false
		} else if !active {
			t.Stop()
			<-l.kick
			t.Reset(10 * time.Millisecond)
		} else {
			select {
			case <-t.C:
			case <-l.kick:
			}
		}
		l.mu.Lock()
		p := 1.0
		if l.fadeDur > 0 {
			p = clamp01(float64(time.Since(l.fadeStart)) / float64(l.fadeDur))
		}
		for i := range l.cur {
			// Cubic perceptual interpolation (gamma = 3) with precomputed endpoints:
			// smooth down to single PWM counts near zero and zero math.Pow calls per tick.
			x := l.fromP[i] + (l.toP[i]-l.fromP[i])*p
			l.cur[i] = x * x * x
		}
		v, to := l.cur, l.to
		active = p < 1
		l.mu.Unlock()
		l.write(v, to)
	}
}

func (l *Lamp) fadeTo(v Vec, d time.Duration) { // caller holds mu
	l.from, l.to = l.cur, v
	for i := range l.from {
		l.fromP[i] = math.Cbrt(clamp01(l.from[i]))
		l.toP[i] = math.Cbrt(clamp01(l.to[i]))
	}
	l.fadeStart, l.fadeDur = time.Now(), d
	select {
	case l.kick <- struct{}{}:
	default:
	}
}

func (l *Lamp) stopFx() { // caller holds mu
	if l.cancelFx != nil {
		l.cancelFx()
		l.cancelFx = nil
	}
	l.st.Effect = ""
	l.held = false
}

func (l *Lamp) notify() { // caller holds mu
	if l.OnChange != nil {
		s := l.st
		go l.OnChange(s)
	}
}

func (l *Lamp) State() LampState {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.st
}

// Apply changes the logical state (cancelling any effect) and fades to it.
func (l *Lamp) Apply(mod func(*LampState), d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopFx()
	mod(&l.st)
	l.fadeTo(l.target(l.st), d)
	l.notify()
}

// KeepOn cancels any running effect while keeping the lamp lit: if the lamp was already steady on
// (or holding its pre-sunrise light), that light stays; otherwise it switches to the given default light.
func (l *Lamp) KeepOn(defaultK, defaultBri float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	keep := l.st.On && (l.st.Effect == "" || l.held)
	l.stopFx()
	if !keep {
		l.st.On, l.st.Mode, l.st.Kelvin, l.st.Bri = true, "color_temp", defaultK, defaultBri
	}
	l.fadeTo(l.target(l.st), 250*time.Millisecond)
	l.notify()
}

func (l *Lamp) Toggle() {
	l.Apply(func(s *LampState) {
		s.On = !s.On
		if s.On && s.Bri < 0.004 {
			s.Bri = 0.3
		}
	}, 400*time.Millisecond)
}

// sunriseAt returns colour and level (linear light) for progress p in 0..1:
// deep red, then orange and amber, then warm white. Never any blue.
func (l *Lamp) sunriseAt(p float64) Vec {
	p = clamp01(p)
	var c Vec
	const split, k0 = 0.3, 1100.0
	if p < split {
		c = lerpVec(Vec{1, 0, 0, 0}, l.kelvin(k0), p/split)
	} else {
		q := math.Pow((p-split)/(1-split), 1.5)
		c = l.kelvin(k0 + (l.cfg.SunriseEnd-k0)*q)
	}
	peak := math.Pow(clamp01(l.cfg.SunriseMax), gamma)
	floor := 2.5 / 52000
	return c.scale(floor + (peak-floor)*math.Pow(p, 3))
}

// level is the total drive of a colour, to compare how bright two lights are.
func level(v Vec) float64 { return v[0] + v[1] + v[2] + v[3] }

// Effect starts a named effect: "sunrise", "sunrise_oem", "sunset" or "reading".
func (l *Lamp) Effect(name string, dur time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopFx()
	switch name {
	case "reading", "night":
		r := l.readingLocked()
		l.st.On, l.st.Effect, l.st.Mode, l.st.Kelvin, l.st.RGBW, l.st.Bri = true, "reading", r.Mode, r.Kelvin, r.RGBW, r.Bri
		l.fadeTo(l.target(l.st), 400*time.Millisecond)
		l.notify()
		return
	case "sunrise", "sunset", "sunrise_oem":
	default:
		l.notify()
		return
	}
	if dur <= 0 {
		dur = 20 * time.Minute
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.cancelFx = cancel
	// A wake light that starts while the lamp is already lit (no effect running) keeps that light until the
	// wake curve is brighter, then blends into it over 5 % of the run: it never goes dark first.
	held := l.st.On && l.st.Effect == "" && name != "sunset" && level(l.cur) > 0
	l.st.On, l.st.Effect, l.held = true, name, held
	start := l.cur
	cross := -1.0 // progress at which the wake curve passed the held light
	l.notify()
	go func() {
		const step = 200 * time.Millisecond
		t0 := time.Now()
		tk := time.NewTicker(step)
		defer tk.Stop()
		for {
			p := clamp01(float64(time.Since(t0)) / float64(dur))
			var v Vec
			if name == "sunrise" {
				v = l.sunriseAt(p)
			} else if name == "sunrise_oem" {
				// the stock wake light: blue, with cool white joining in
				peak := math.Pow(clamp01(l.cfg.SunriseMax), gamma)
				v = Vec{0, 0.12 * p, 1, 0.5 * p * p}.scale(2.5/52000 + (peak-2.5/52000)*p*p)
			}
			if held && name != "sunset" {
				if cross < 0 && level(v) >= level(start) {
					cross = p
				}
				if cross < 0 {
					v = start
				} else if b := (p - cross) / 0.05; b < 1 {
					v = lerpVec(start, v, b)
				}
			}
			if name == "sunset" {
				// sunset: slide from the current light to deep red while dimming to nothing
				lvl := math.Pow(1-p, 3)
				red := Vec{start[0] + start[1] + start[3], 0, 0, 0}
				if red[0] > 1 {
					red[0] = 1
				}
				v = lerpVec(start, red, math.Min(1, p*1.6)).scale(lvl)
			}
			l.mu.Lock()
			if ctx.Err() != nil {
				l.mu.Unlock()
				return
			}
			l.fadeTo(v, step)
			if p >= 1 {
				l.cancelFx = nil
				l.st.Effect = ""
				l.held = false
				if held && cross < 0 {
					// the held light stayed brighter than the whole wake curve: it is still what is shown
				} else if name == "sunrise_oem" {
					l.st.Mode, l.st.RGBW, l.st.Bri = "rgbw", Vec{0, 0.38, 1, 0.73}, l.cfg.SunriseMax
				} else if name == "sunrise" {
					l.st.Mode, l.st.Kelvin, l.st.Bri = "color_temp", l.cfg.SunriseEnd, l.cfg.SunriseMax
				} else {
					l.st.On = false
					l.fadeTo(Vec{}, step)
				}
				l.notify()
				l.mu.Unlock()
				cancel()
				return
			}
			l.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
			}
		}
	}()
}

// Flash is the last-resort wake alert: warm white pulses until cancelled by any command.
func (l *Lamp) Raw(v Vec, d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fadeTo(v, d)
}

// Tune changes the sunrise end point, sunrise peak and night-light level at run time.
func (l *Lamp) Tune(endKelvin, maxBri, night float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if endKelvin >= 1000 {
		l.cfg.SunriseEnd = endKelvin
	}
	if maxBri > 0 {
		l.cfg.SunriseMax = clamp01(maxBri)
	}
	if night > 0 { // 1..100 -> roughly 1..4000 counts of deep red (0.6.1: was 400 max, invisible in a lit room)
		l.cfg.NightRGBW = Vec{math.Pow(night/100, 2) * 4000 / l.cfg.MaxPWM[0], 0, 0, 0}
	}
}

func (l *Lamp) readingLocked() LampState {
	r := l.cfg.Reading
	if r.Mode != "rgbw" {
		r.Mode = "color_temp"
	}
	if r.Kelvin < 1000 {
		r.Kelvin = 2200
	}
	if r.Bri <= 0 {
		r.Bri = 0.25
	}
	r.Bri = clamp01(r.Bri)
	return r
}

func (l *Lamp) Reading() LampState {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.readingLocked()
}

// SetReading updates the saved reading-light preset; if show is true, also turns the lamp to it.
func (l *Lamp) SetReading(fn func(*LampState), show bool, fade time.Duration) LampState {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.readingLocked()
	if fn != nil {
		fn(&r)
	}
	r.Bri = clamp01(r.Bri)
	if r.Bri <= 0 {
		r.Bri = 0.01
	}
	if r.Kelvin < 1000 {
		r.Kelvin = 2200
	}
	l.cfg.Reading = r
	if show {
		l.stopFx()
		l.st.On, l.st.Effect, l.st.Mode, l.st.Kelvin, l.st.RGBW, l.st.Bri = true, "reading", r.Mode, r.Kelvin, r.RGBW, r.Bri
		l.fadeTo(l.target(l.st), fade)
		l.notify()
	}
	return r
}
