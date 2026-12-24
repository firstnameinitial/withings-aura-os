package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ---- alarms -------------------------------------------------------------

var dayNames = [7]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

func (al Alarm) onDay(t time.Time) bool {
	if al.Days == "" {
		return true
	}
	return strings.Contains(al.Days, dayNames[int(t.Weekday())])
}

// next returns today's ring time for the alarm (ok=false if not scheduled today).
func (al Alarm) today(now time.Time) (time.Time, bool) {
	hm, err := time.Parse("15:04", al.Time)
	if err != nil || !al.Enabled || !al.onDay(now) {
		return time.Time{}, false
	}
	return time.Date(now.Year(), now.Month(), now.Day(), hm.Hour(), hm.Minute(), 0, 0, now.Location()), true
}

func (a *App) ring(i int) {
	a.mu.Lock()
	a.ringing, a.ringStart = true, time.Now()
	al := a.st.Alarms[i]
	vol := a.st.AlarmVolume
	a.mu.Unlock()
	a.pub("alarm/ringing", "ON", true)
	_ = al
	mode := a.wakeMode()
	if src := a.alarmPart(a.wakeFolder(i)); src != "" && mode != "light only" {
		a.mu.Lock()
		rose := time.Since(a.rampAt) < 5*time.Second
		a.mu.Unlock()
		switch {
		case a.audio.Playing() == src:
			a.audio.SetOwn(src, vol) // it rose with the wake light: just carry on at full
		case rose:
			a.audio.PlayAt(src, true, 0, 0, vol) // the lead-in rose to full: no dip
		default:
			a.audio.PlayAt(src, true, 4*time.Second, 0, vol)
		}
	}
	if !a.lamp.State().On {
		a.wakeLight(30 * time.Second)
	}
}

func (a *App) stopRing() bool {
	a.mu.Lock()
	was := a.ringing
	a.ringing = false
	a.mu.Unlock()
	if was {
		if a.audio != nil {
			a.audio.Stop()
		}
		a.pub("alarm/ringing", "OFF", true)
	}
	return was
}

func (a *App) dismiss() {
	a.stopRing()
}

// allOff stops everything running on the Aura: lamp, Aura audio/programmes, AirPlay, ringing alarm, and any active wake-up.
func (a *App) allOff() {
	was := a.stopRing()
	if a.cancelWake() {
		was = true
	}
	a.cancelWindDown()
	a.cancelNap()
	a.previewToken(false)
	a.previewToken(true)
	a.pub("preview_sound/state", "stop", true)
	if a.audio != nil {
		a.audio.Stop()
	}
	airplayStop()
	if a.lamp != nil {
		a.lamp.Apply(func(s *LampState) { s.On = false }, 120*time.Millisecond)
	}
	if was && a.disp != nil {
		a.flash([4]byte{' ', 'O', 'F', 'F'}, 0.5)
	}
}

func (a *App) clockLoop() {
	for {
		now := time.Now().In(a.loc)
		day := now.Format("2006-01-02")
		a.mu.Lock()
		st := a.st
		ringing, ringStart := a.ringing, a.ringStart
		a.mu.Unlock()
		if now.Year() >= 2024 { // never act on an unset clock
			for i, al := range st.Alarms {
				t, ok := al.today(now)
				if !ok {
					continue
				}
				sun := t.Add(-time.Duration(st.SunriseMin) * time.Minute)
				a.mu.Lock()
				doSun := st.SunriseMin > 0 && now.After(sun) && now.Before(t) && a.firedSun[i] != day
				doRing := !now.Before(t) && now.Sub(t) < 2*time.Minute && a.firedRing[i] != day
				if doSun {
					a.firedSun[i] = day
					a.wakeAlarm = i
				}
				if doRing {
					a.firedRing[i] = day
					a.wakeAlarm = -1
				}
				if doSun || doRing {
					a.saveFired()
				}
				a.mu.Unlock()
				if doSun || doRing {
					a.mu.Lock()
					a.napWake = false
					a.mu.Unlock()
				}
				if doSun {
					a.startLeadIn(a.wakeFolder(i), t.Sub(now))
					a.wakeLight(t.Sub(now))
				}
				if doRing {
					a.ring(i)
				}
			}
			if ringing && time.Since(ringStart) > 30*time.Minute { // nobody home: stop, and do not leave the lamp burning all day
				a.dismiss()
				a.lamp.Apply(func(s *LampState) { s.On = false }, 30*time.Second)
				logf("alarm: nobody stopped it in 30 min, sound and light off")
			}
			if now.Second() == 0 {
				a.publishNextAlarm()
			}
		}
		a.napTick(now)
		if pr := a.programme(); pr != a.lastProg {
			a.lastProg = pr
			a.pub("programme/state", pr, true)
		}
		// clock display
		a.mu.Lock()
		hold := time.Now().Before(a.holdDisp)
		a.mu.Unlock()
		if hold {
			// a short message is on the display
		} else if st.ClockOn && now.Year() >= 2024 {
			lvl := float64(st.ClockLevel) / 100
			if st.ClockLevel == 0 {
				a.mu.Lock()
				lux := a.lux
				a.mu.Unlock()
				lvl = clamp01(0.02 + math.Log10(1+lux)/3.2)
			}
			a.disp.Show(now.Hour(), now.Minute(), !airplayActive() || now.Second()%2 == 0, lvl)
		} else {
			a.disp.Off()
		}
		time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
	}
}

// ---- touch --------------------------------------------------------------

func (a *App) gestureLoop() {
	for g := range a.touch.Out {
		a.handleGesture(g)
	}
}

func (a *App) handleGesture(g Gesture) {
	name := g.Zone + "_" + g.Kind
	if g.Kind == "tap" {
		name += "_" + strconv.Itoa(g.Count)
	} else if g.Kind == "press" {
		name = g.Zone + "_tap"
	}
	if g.Kind != "slide" {
		a.pub("touch/event", fmt.Sprintf(`{"event_type":%q}`, name), false)
	} else {
		a.pub("touch/slide", fmt.Sprintf(`{"delta":%.3f,"pos":%.3f}`, g.Delta, g.Pos), false)
	}
	// Physical recovery: hold the top pad for 20 s to go back to the fallback firmware at the next start.
	if g.Zone == "top" && g.Kind == "long" {
		a.longAt = time.Now()
	}
	if g.Zone == "top" && g.Kind == "long_release" && !a.longAt.IsZero() && time.Since(a.longAt) > 19*time.Second {
		if a.disp != nil {
			a.flash([4]byte{'-', '-', '-', '-'}, 1)
		}
		logf("recovery gesture: switching to fallback firmware")
		if err := exec.Command("sh", "-c", a.cfg.RecoveryCmd).Run(); err != nil {
			logf("recovery: %v", err)
		}
		return
	}
	a.mu.Lock()
	local, ringing := a.st.LocalTouch, a.ringing
	a.mu.Unlock()
	// Top 2nd+ tap acts immediately on release (off, whatever is on), without waiting the tap gap.
	// The 1st tap waits for the tap gap below so a double tap never flashes the lamp on first.
	if g.Zone == "top" && g.Kind == "press" {
		if g.Count >= 2 && (ringing || local) {
			a.allOff()
		}
		return
	}
	if g.Kind == "press" {
		return
	}
	if ringing { // while the alarm rings, tap/double-tap always work locally (no snooze; top_long stays HA all-house-off only)
		switch {
		case g.Kind == "tap" && g.Count == 1:
			a.dismiss()
			if a.lamp != nil {
				a.lamp.KeepOn(float64(a.opt("touch_kelvin")), a.readingBri())
			}
			if a.disp != nil {
				a.flash([4]byte{' ', 'O', 'F', 'F'}, 0.5)
			}
		case g.Kind == "tap" && g.Count >= 2:
			if g.Zone != "top" { // top already fired on 2nd press
				a.allOff()
			}
		}
		return
	}
	if !local {
		return
	}
	switch {
	case g.Kind == "tap" && g.Count == 1:
		if a.wakeActive() {
			a.cancelWake()
			if a.lamp != nil {
				a.lamp.KeepOn(float64(a.opt("touch_kelvin")), a.readingBri())
			}
			if a.disp != nil {
				a.flash([4]byte{' ', 'O', 'F', 'F'}, 0.5)
			}
			break
		}
		if g.Zone == "top" {
			if a.sel("top_tap_on") != "as it last was" {
				a.doAction("default light") // one tap always gives the default light
				break
			}
			a.cancelNap()
			a.lamp.Apply(func(s *LampState) {
				s.On, s.Effect = true, ""
				if s.Bri < 0.004 {
					s.Bri = 0.3
				}
			}, 200*time.Millisecond)
		} else if g.Zone == "side" {
			a.doAction(a.sel("side_tap"))
		}
	case g.Zone == "side" && g.Kind == "tap" && g.Count >= 2:
		a.doAction(a.sel("side_double"))
	case g.Zone == "side" && g.Kind == "long":
		a.doAction(a.sel("side_hold"))
	case g.Kind == "slide":
		if a.audio != nil && a.audio.Playing() != "" && !a.lamp.State().On {
			a.audio.SetVolume(a.audio.Volume() + int(math.Round(g.Delta*100)))
			break
		}
		k, b := float64(a.opt("touch_kelvin")), a.readingBri()
		a.lamp.Apply(func(s *LampState) {
			if !s.On || s.Effect != "" { // from off: the default light, then brighter / dimmer
				if !s.On {
					s.Bri = b
				}
				s.On, s.Effect, s.Mode, s.Kelvin = true, "", "color_temp", k
			}
			s.Bri = math.Max(0.004, clamp01(s.Bri+g.Delta))
		}, 60*time.Millisecond)
	}
}

// ---- sensors ------------------------------------------------------------

func readNum(path string) (float64, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
	return f, err == nil
}

// soundLevel samples the microphone briefly and returns dBFS (RMS).
func (a *App) soundLevel() (float64, bool) {
	c := a.cfg.Sensors.SoundCmd
	if len(c) == 0 {
		return 0, false
	}
	out, err := exec.Command(c[0], c[1:]...).Output()
	if err != nil || len(out) < 200 {
		return 0, false
	}
	var sum, mean float64
	n := len(out) / 2
	for i := 0; i < n; i++ {
		mean += float64(int16(binary.LittleEndian.Uint16(out[2*i:])))
	}
	mean /= float64(n)
	for i := 0; i < n; i++ {
		v := float64(int16(binary.LittleEndian.Uint16(out[2*i:]))) - mean
		sum += v * v
	}
	rms := math.Sqrt(sum / float64(n))
	if rms < 1 {
		rms = 1
	}
	return 20 * math.Log10(rms/32768), true
}

func readTemp(s SensorConfig) (float64, float64, bool) {
	if v, ok := readNum(s.TempPath); ok {
		return v, s.TempDiv, true
	}
	if matches, err := filepath.Glob("/sys/bus/i2c/devices/0-004f/hwmon/hwmon*/temp1_input"); err == nil {
		for _, p := range matches {
			if v, ok := readNum(p); ok {
				return v, 1000, true
			}
		}
	}
	return 0, 1, false
}

func (a *App) sensorLoop() {
	s := a.cfg.Sensors
	iv := 30 * time.Second
	peak := -120.0
	lastLux := -1.0
	next := time.Now()
	for {
		if v, ok := readNum(s.LuxPath); ok {
			lux := v / s.LuxDiv
			a.mu.Lock()
			a.lux = lux
			a.mu.Unlock()
			// publish at once on a marked change, otherwise on the interval
			if lastLux < 0 || math.Abs(lux-lastLux) > math.Max(2, lastLux*0.25) {
				lastLux = lux
				a.pub("sensor/illuminance", fmt.Sprintf("%.1f", lux), true)
			}
		}
		if time.Now().After(next) {
			iv = time.Duration(a.opt("sensor_interval")) * time.Second
			next = time.Now().Add(iv)
			if r, ok := a.wifiSignal(); ok {
				a.pub("sensor/wifi_signal", strconv.Itoa(r), true)
			}
			if lastLux >= 0 {
				a.pub("sensor/illuminance", fmt.Sprintf("%.1f", a.lux), true)
			}
			if raw, div, ok := readTemp(s); ok {
				// The sensor sits inside the warm housing: subtract the correction, and (as the stock firmware does)
				// hold the last value while the lamp is bright and for 15 minutes after.
				t := raw/div + s.TempOffset + float64(a.opt("temp_correction"))/10
				if ls := a.lamp.State(); ls.On && ls.Bri > 0.15 {
					a.lampHot = time.Now()
				}
				if time.Since(a.lampHot) > 15*time.Minute {
					a.mu.Lock()
					a.temp = t
					a.mu.Unlock()
					a.pub("sensor/temperature", fmt.Sprintf("%.1f", t), true)
				}
			}
			if a.opt("mic") == 1 && peak > -120 {
				a.pub("sensor/sound_peak", fmt.Sprintf("%.1f", peak), true)
			}
			peak = -120
		}
		// levels come from the continuous microphone reader (micLoop); loudest 100 ms block per interval as peak
		if a.opt("mic") == 1 {
			if db, pk, ok := a.micRead(); ok {
				if pk > peak {
					peak = pk
				}
				a.mu.Lock()
				ch := math.Abs(db-a.sound) >= 3
				if ch {
					a.sound = db
				}
				a.mu.Unlock()
				if ch {
					a.pub("sensor/sound", fmt.Sprintf("%.1f", db), true)
				}
			}
		}
		time.Sleep(2 * time.Second)
	}
}

// flash shows a short message on the clock for two seconds.
func (a *App) flash(g [4]byte, level float64) {
	a.mu.Lock()
	a.holdDisp = time.Now().Add(2 * time.Second)
	a.mu.Unlock()
	a.disp.Text(g, level)
}

// sleepNow is the sleep programme: the light sinks to deep red and out over the sunset length,
// and the chosen sleep sound fades out with it.
func (a *App) sleepNow() {
	a.cancelNap()
	a.mu.Lock()
	d := time.Duration(a.st.EffectMin) * time.Minute
	a.mu.Unlock()
	a.windDown(d, a.soundOf("sleep_sound"), true, a.sel("sleep_mode"))
}
