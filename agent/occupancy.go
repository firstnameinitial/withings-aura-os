package main

// Room activity from sound. The microphone is read continuously in 100 ms blocks (8 kHz mono, nothing stored or
// sent: only levels). A slowly adapting noise floor tracks the room's own background (fridge hum, heating, traffic);
// a block louder than floor + threshold is an activity sound. Enough activity seconds within a minute switch
// "Room activity (sound)" on; it stays on for the hold time after the last one. While the Aura plays sound itself the
// microphone is not read (its own speaker would count as activity), and the state is left as it is.

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"os/exec"
	"time"
)

type micState struct {
	secMean, secMax float64   // last full second: mean level, loudest 100 ms block (dBFS)
	at              time.Time // when that second ended
	peakAcc         float64   // loudest block since the sensor loop last took it
	hasPeak         bool      // peakAcc holds a reading (0 dBFS is a real value, not "none")
	floor           float64   // adaptive noise floor (dBFS), 0 = not yet known
	rawFloor        float64   // the same for the unfiltered signal (diagnostics only)
	loudRaw, loudHP float64   // loudest second above its floor in the last minute, unfiltered vs filtered (dB)
	loudAt          time.Time
	events          []time.Time
	lastActive      time.Time
	on, measuring   bool
	started         time.Time // when the microphone last started listening
}

func init() {
	intDefs = append(intDefs,
		intDef{"occ_threshold", "Sound activity: above background by", "dB", 3, 30, 10, "mdi:waveform", 1},
		intDef{"occ_events", "Sound activity: sounds per minute needed", "", 1, 20, 3, "mdi:counter", 1},
		intDef{"occ_hold", "Sound activity: stays on for", "min", 1, 60, 15, "mdi:timer-sand", 1},
		intDef{"occ_highpass", "Sound activity: ignore sound below", "Hz", 0, 2000, 500, "mdi:sine-wave", 1})
}

// highPass is a 2nd-order Butterworth high-pass (RBJ biquad). Sound from another floor (TV, music, voices
// downstairs) arrives mostly as bass because floors absorb the higher frequencies; sound made in the room
// itself is full-range. The activity detector listens only above the cut-off.
type highPass struct {
	hz                 int
	b0, b1, b2, a1, a2 int64 // Q20 fixed-point coefficients
	x1, x2, y1, y2     int64 // Q10 fixed-point filter state
}

const (
	hpCoeffShift = 20
	hpStateShift = 10
)

func (h *highPass) set(hz int, fs float64) {
	if hz == h.hz {
		return
	}
	*h = highPass{hz: hz}
	if hz <= 0 {
		return
	}
	w := 2 * math.Pi * float64(hz) / fs
	c, al := math.Cos(w), math.Sin(w)/(2*0.7071) // Q = 1/sqrt(2)
	a0 := 1 + al
	scale := float64(int64(1) << hpCoeffShift)
	h.b0 = int64(math.Round((1 + c) / 2 / a0 * scale))
	h.b1 = int64(math.Round(-(1 + c) / a0 * scale))
	h.b2 = int64(math.Round((1 + c) / 2 / a0 * scale))
	h.a1 = int64(math.Round(-2 * c / a0 * scale))
	h.a2 = int64(math.Round((1 - al) / a0 * scale))
}

// blockDBHP is blockDB after the high-pass; with the filter off it is blockDB.
func (h *highPass) blockDB(b []byte) float64 {
	if h.hz <= 0 {
		return blockDB(b)
	}
	n := len(b) / 2
	if n == 0 {
		return -120
	}
	var sum int64
	b0, b1, b2, a1, a2 := h.b0, h.b1, h.b2, h.a1, h.a2
	x1, x2, y1, y2 := h.x1, h.x2, h.y1, h.y2
	for i := 0; i < n; i++ {
		x := int64(int16(binary.LittleEndian.Uint16(b[2*i:]))) << hpStateShift
		y := (b0*x + b1*x1 + b2*x2 - a1*y1 - a2*y2) >> hpCoeffShift
		x2, x1, y2, y1 = x1, x, y1, y
		ys := y >> 6 // Q4: keeps 1/16 LSB precision without overflowing int64 sum of squares
		sum += ys * ys
	}
	h.x1, h.x2, h.y1, h.y2 = x1, x2, y1, y2
	rms := math.Sqrt(float64(sum)/float64(n)) / 16.0
	if rms < 1 {
		rms = 1
	}
	return 20 * math.Log10(rms/32768)
}

func blockDB(b []byte) float64 {
	n := len(b) / 2
	if n == 0 {
		return -120
	}
	var acc, sum int64
	for i := 0; i < n; i++ {
		acc += int64(int16(binary.LittleEndian.Uint16(b[2*i:])))
	}
	mean := acc / int64(n)
	for i := 0; i < n; i++ {
		v := int64(int16(binary.LittleEndian.Uint16(b[2*i:]))) - mean
		sum += v * v
	}
	rms := math.Sqrt(float64(sum) / float64(n))
	if rms < 1 {
		rms = 1
	}
	return 20 * math.Log10(rms/32768)
}

// micWanted: the microphone is on and the Aura is quiet itself.
func (a *App) micWanted() bool {
	a.mu.Lock()
	ringing := a.ringing
	a.mu.Unlock()
	return a.opt("mic") == 1 && a.audio.Playing() == "" && !airplayActive() && !ringing
}

func (a *App) micLoop() {
	c := a.cfg.Sensors.SoundCmd
	if len(c) == 0 {
		return
	}
	// the configured one-shot command, made continuous: drop its "-d <seconds>"
	var args []string
	for i := 1; i < len(c); i++ {
		if c[i] == "-d" && i+1 < len(c) {
			i++
			continue
		}
		args = append(args, c[i])
	}
	go a.occTicker()
	for {
		if !a.micWanted() {
			a.setMeasuring(false)
			time.Sleep(time.Second)
			continue
		}
		// let the speaker's tail die away before listening again
		time.Sleep(2 * time.Second)
		if !a.micWanted() {
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		cmd := exec.CommandContext(ctx, c[0], args...)
		out, err := cmd.StdoutPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			logf("mic: %v", err)
			cancel()
			time.Sleep(10 * time.Second)
			continue
		}
		a.mu.Lock()
		a.mic.started = time.Now()
		a.mu.Unlock()
		a.setMeasuring(true)
		r := bufio.NewReaderSize(out, 4096)
		blk := make([]byte, 1600) // 100 ms
		var pow, mx, hpow, hmx float64
		var hp highPass
		nb := 0
		skip := 3 // the first blocks after start carry a click
		for a.micWanted() {
			if _, err := io.ReadFull(r, blk); err != nil {
				break
			}
			if !a.micWanted() { // a sound started while this block was recorded: drop it
				break
			}
			if skip > 0 {
				skip--
				continue
			}
			hp.set(a.opt("occ_highpass"), 8000)
			db := blockDB(blk)
			hdb := hp.blockDB(blk)
			pow += math.Pow(10, db/10)
			hpow += math.Pow(10, hdb/10)
			if nb == 0 || db > mx {
				mx = db
			}
			if nb == 0 || hdb > hmx {
				hmx = hdb
			}
			nb++
			if nb == 10 {
				a.micSecond(10*math.Log10(pow/10), mx, 10*math.Log10(hpow/10), hmx)
				pow, hpow, nb = 0, 0, 0
			}
		}
		cancel()
		_ = cmd.Wait()
		a.setMeasuring(false)
	}
}

func (a *App) setMeasuring(m bool) {
	a.mu.Lock()
	ch := a.mic.measuring != m
	a.mic.measuring = m
	a.mu.Unlock()
	if ch {
		a.occPublish()
	}
}

// micSecond takes one second of readings: updates the floor and counts an activity sound.
// mean/max are the unfiltered level (published as the sound sensors); hmean/hmax the high-passed level the
// activity detector uses.
func (a *App) micSecond(mean, max, hmean, hmax float64) {
	thr := float64(a.opt("occ_threshold"))
	need := a.opt("occ_events")
	now := time.Now()
	a.mu.Lock()
	m := &a.mic
	m.secMean, m.secMax, m.at = mean, max, now
	if !m.hasPeak || max > m.peakAcc {
		m.peakAcc, m.hasPeak = max, true
	}
	if m.floor == 0 || hmean < m.floor {
		m.floor = hmean // quiet second: the floor follows down at once
	} else {
		m.floor += (hmean - m.floor) / 900 // and creeps up over about 15 minutes
	}
	if m.rawFloor == 0 || mean < m.rawFloor {
		m.rawFloor = mean
	} else {
		m.rawFloor += (mean - m.rawFloor) / 900
	}
	if now.Sub(m.loudAt) > time.Minute {
		m.loudRaw, m.loudHP, m.loudAt = -99, -99, now
	}
	m.loudRaw = math.Max(m.loudRaw, max-m.rawFloor)
	m.loudHP = math.Max(m.loudHP, hmax-m.floor)
	if max-m.rawFloor > thr || hmax-m.floor > thr {
		logf("mic: second raw +%.1f dB, filtered +%.1f dB (threshold %.0f)", max-m.rawFloor, hmax-m.floor, thr)
	}
	fire := false
	if hmax > m.floor+thr {
		m.events = append(m.events, now)
		if since := now.Sub(m.started); since < 10*time.Second {
			logf("mic: sound %.1f dBFS (background %.1f) %.1f s after listening resumed", max, m.floor, since.Seconds())
		}
	}
	keep := m.events[:0]
	for _, e := range m.events {
		if now.Sub(e) < time.Minute {
			keep = append(keep, e)
		}
	}
	m.events = keep
	if len(m.events) >= need {
		m.lastActive = now
		if !m.on {
			m.on, fire = true, true
		}
	}
	a.mu.Unlock()
	if fire {
		a.occPublish()
	}
}

// occTicker ends activity after the hold time and refreshes the attributes.
func (a *App) occTicker() {
	for {
		time.Sleep(10 * time.Second)
		hold := time.Duration(a.opt("occ_hold")) * time.Minute
		a.mu.Lock()
		off := a.mic.on && time.Since(a.mic.lastActive) > hold
		if off {
			a.mic.on = false
		}
		a.mu.Unlock()
		a.occPublish()
	}
}

// micRead gives the sensor loop the last second's mean level and the loudest block since it last asked.
func (a *App) micRead() (mean, peak float64, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if time.Since(a.mic.at) > 5*time.Second {
		return 0, 0, false
	}
	mean, peak = a.mic.secMean, a.mic.peakAcc
	if !a.mic.hasPeak {
		peak = -120 // nothing heard since the last read (mic paused while the lamp played): publish no peak
	}
	a.mic.peakAcc, a.mic.hasPeak = 0, false
	return mean, peak, true
}

func (a *App) occPublish() {
	a.mu.Lock()
	m := a.mic
	a.mu.Unlock()
	if a.opt("mic") == 0 {
		a.pub("occupancy/state", "None", true)
		a.pub("occupancy/attr", `{"measuring":false,"why":"microphone is off"}`, true)
		return
	}
	st := "OFF"
	if m.on {
		st = "ON"
	}
	a.pub("occupancy/state", st, true)
	at := map[string]any{"measuring": m.measuring, "sounds_last_minute": len(m.events),
		"noise_floor_dbfs": math.Round(m.floor*10) / 10, "noise_floor_unfiltered_dbfs": math.Round(m.rawFloor*10) / 10,
		"ignores_below_hz":                              a.opt("occ_highpass"),
		"loudest_last_minute_db_above_floor":            math.Round(m.loudHP*10) / 10,
		"loudest_last_minute_unfiltered_db_above_floor": math.Round(m.loudRaw*10) / 10}
	if !m.lastActive.IsZero() {
		at["last_activity"] = m.lastActive.UTC().Format(time.RFC3339)
	}
	if !m.measuring {
		at["why"] = "the Aura is playing sound itself, so the microphone is paused"
	}
	b, _ := json.Marshal(at)
	a.pub("occupancy/attr", string(b), true)
}

func (a *App) discoverOccupancy(add func(key, platform string, m map[string]any), t func(string) string) {
	add("occupancy", "binary_sensor", map[string]any{"name": "Room activity (sound)", "state_topic": t("occupancy/state"),
		"json_attributes_topic": t("occupancy/attr"), "device_class": "occupancy"})
}
