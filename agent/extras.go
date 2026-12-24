package main

// 0.4.0: previews, light/sound mode per programme, configurable side-pad actions.

import (
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func modeOpts(*App) []string { return []string{"light and sound", "light only", "sound only"} }
func actionOpts(*App) []string {
	return []string{"nothing", "default light", "reading light", "lamp off", "next light scene", "lamp on/off", "alarm 1 on/off", "sleep programme", "nap", "sleep sound on/off"}
}

func init() {
	selDefs = append(selDefs,
		selDef{"wake_mode", "Wake-up uses", "mdi:alarm-light", "light and sound", modeOpts},
		selDef{"sleep_mode", "Sleep programme uses", "mdi:sleep", "light and sound", modeOpts},
		selDef{"nap_mode", "Nap uses", "mdi:sleep", "light and sound", modeOpts},
		selDef{"top_tap_on", "Top tap turns on", "mdi:gesture-tap", "default light", func(*App) []string { return []string{"default light", "as it last was"} }},
		selDef{"side_tap", "Side tap does", "mdi:gesture-tap", "default light", actionOpts},
		selDef{"side_double", "Side double tap does", "mdi:gesture-double-tap", "lamp off", actionOpts},
		selDef{"side_hold", "Side hold does", "mdi:gesture-tap-hold", "alarm 1 on/off", actionOpts},
	)
	intDefs = append(intDefs, intDef{"preview_seconds", "Preview length", "s", 10, 180, 45, "mdi:timer-play-outline", 1},
		intDef{"ble_rssi_offset", "Bluetooth signal correction", "dB", -90, 0, -50, "mdi:bluetooth-settings", 1},
		intDef{"temp_correction", "Temperature correction", "°C", -200, 50, -90, "mdi:thermometer-minus", 10})
}

var sceneKelvin = []float64{2200, 1800, 2700, 3500, 5000}

func (a *App) wakeMode() string {
	a.mu.Lock()
	nap := a.napWake
	a.mu.Unlock()
	if nap {
		return a.sel("nap_mode")
	}
	return a.sel("wake_mode")
}

// doAction runs one of the assignable touch actions.
// readingBri is the reading light's set brightness (0..1); 0 in old settings meant "last", now 50 %.
func (a *App) readingBri() float64 {
	b := float64(a.opt("touch_brightness")) / 100
	if b <= 0 {
		b = 0.8
	}
	return b
}

func (a *App) doAction(name string) {
	switch name {
	case "default light": // one tap always gives the default light (also undoes a slide)
		k, b := float64(a.opt("touch_kelvin")), a.readingBri()
		a.cancelNap()
		a.lamp.Apply(func(s *LampState) { s.On, s.Effect, s.Mode, s.Kelvin, s.Bri = true, "", "color_temp", k, b }, 250*time.Millisecond)
	case "lamp off":
		a.allOff()
	case "next light scene":
		a.sceneN = (a.sceneN + 1) % len(sceneKelvin)
		k := sceneKelvin[a.sceneN]
		if !a.lamp.State().On { // from off, start with the first scene
			a.sceneN, k = 0, sceneKelvin[0]
		}
		a.lamp.Apply(func(s *LampState) {
			s.On, s.Effect, s.Mode, s.Kelvin = true, "", "color_temp", k
			if s.Bri < 0.004 {
				s.Bri = 0.3
			}
		}, 500*time.Millisecond)
	case "reading light", "night light":
		if a.lamp.State().Effect == "reading" {
			a.lamp.Apply(func(s *LampState) { s.On, s.Effect = false, "" }, 400*time.Millisecond)
		} else {
			a.lamp.Effect("reading", 0)
		}
	case "lamp on/off":
		a.lamp.Toggle()
	case "alarm 1 on/off":
		a.mu.Lock()
		on := !a.st.Alarms[0].Enabled
		a.mu.Unlock()
		a.command("alarm/1/enabled/set", onoff(on))
		if on {
			a.flash([4]byte{' ', 'O', 'N', ' '}, 0.6)
		} else {
			a.flash([4]byte{' ', 'O', 'F', 'F'}, 0.6)
		}
	case "sleep programme":
		a.sleepNow()
	case "nap":
		a.napNow()
	case "sleep sound on/off":
		if a.audio.Playing() != "" {
			a.audio.Stop()
			return
		}
		src := a.soundOf("sleep_sound")
		if src == "" {
			if l := a.sounds("SLEEP_"); len(l) > 1 {
				src = a.resolveSound(soundFolder(l[1], "SLEEP_"))
			}
		}
		if src != "" {
			a.audio.PlayAt(src, true, 3*time.Second, 0, a.opt("sleep_volume"))
		}
	}
}

func (a *App) allSounds() []string {
	out := []string{"stop"}
	for _, k := range kindNames {
		for _, f := range a.soundDirs(k[0]) {
			out = append(out, k[1]+": "+soundLabel(f))
		}
	}
	return out
}

// Light and sound previews are cancelled separately, so listening to a sound does not leave a light preview on.
func (a *App) previewToken(sound bool) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if sound {
		a.prevSnd++
		return a.prevSnd
	}
	a.prevTok++
	return a.prevTok
}

func (a *App) previewLive(tok int, sound bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if sound {
		return a.prevSnd == tok && !a.ringing
	}
	return a.prevTok == tok && !a.ringing
}

// previewCommand handles the preview buttons and the sound audition list.
func (a *App) previewCommand(key, payload string) bool {
	d := time.Duration(a.opt("preview_seconds")) * time.Second
	lampOffAfter := func(tok int, wait time.Duration) {
		time.Sleep(wait)
		if a.previewLive(tok, false) {
			a.audio.Stop()
			a.lamp.Apply(func(s *LampState) { s.On, s.Effect = false, "" }, 2*time.Second)
			a.pub("preview_sound/state", "stop", true)
		}
	}
	switch key {
	case "preview_sound":
		tok := a.previewToken(true)
		if payload == "stop" || payload == "" {
			a.audio.Stop()
			a.pub("preview_sound/state", "stop", true)
			return true
		}
		// Wake programmes start with minutes of near silence, so play their alarm part; sleep and nap play from the start.
		folder := soundFolder(payload, "")
		src := a.firstPart(folder)
		if strings.HasPrefix(folder, "WAKEUP") {
			src = a.alarmPart(folder)
		}
		if src == "" {
			a.pub("preview_sound/state", "stop", true)
			return true
		}
		// what you hear is what you will get: sleep and nap sounds at the sleep volume, wake sounds at the alarm volume
		v := a.opt("sleep_volume")
		if strings.HasPrefix(folder, "WAKEUP") {
			a.mu.Lock()
			v = a.st.AlarmVolume
			a.mu.Unlock()
		}
		a.audio.PlayAt(src, false, time.Second, 0, v)
		a.pub("preview_sound/state", payload, true)
		go func() {
			time.Sleep(d)
			if a.previewLive(tok, true) && a.audio.Playing() == src {
				a.audio.Stop()
				a.pub("preview_sound/state", "stop", true)
			}
		}()
	case "preview_sunrise_warm", "preview_sunrise_oem":
		tok := a.previewToken(false)
		fx := "sunrise"
		if key == "preview_sunrise_oem" {
			fx = "sunrise_oem"
		}
		a.lamp.Apply(func(s *LampState) { s.On, s.Effect = false, "" }, 0)
		time.Sleep(60 * time.Millisecond)
		a.lamp.Effect(fx, d)
		go lampOffAfter(tok, d+6*time.Second)
	case "preview_wake": // the wake-up as configured: light style, then alarm 1's sound for 15 s
		tok := a.previewToken(false)
		a.mu.Lock()
		a.napWake = false
		a.mu.Unlock()
		a.lamp.Apply(func(s *LampState) { s.On, s.Effect = false, "" }, 0)
		time.Sleep(60 * time.Millisecond)
		a.wakeLight(d)
		go func() {
			if a.sel("wake_mode") != "sound only" {
				time.Sleep(d)
			}
			if !a.previewLive(tok, false) {
				return
			}
			if src := a.alarmPart(a.selFolder("alarm1_sound")); src != "" && a.sel("wake_mode") != "light only" {
				a.mu.Lock()
				v := a.st.AlarmVolume
				a.mu.Unlock()
				a.audio.PlayAt(src, false, 5*time.Second, 0, v)
			}
			lampOffAfter(tok, 15*time.Second)
		}()
	case "preview_sleep": // the sleep programme squeezed into the preview length
		tok := a.previewToken(false)
		a.cancelNap()
		a.windDown(d, a.soundOf("sleep_sound"), true, a.sel("sleep_mode"))
		go lampOffAfter(tok, d+2*time.Second)
	case "preview_reading", "preview_night":
		a.previewToken(false)
		a.lamp.Effect("reading", 0)
	case "preview_touch":
		a.previewToken(false)
		k, b := float64(a.opt("touch_kelvin")), a.readingBri()
		a.lamp.Apply(func(s *LampState) { s.On, s.Effect, s.Mode, s.Kelvin, s.Bri = true, "", "color_temp", k, b }, 500*time.Millisecond)
	default:
		return false
	}
	return true
}

func (a *App) discoverPreview(add func(key, platform string, m map[string]any), t func(string) string) {
	add("preview_volume", "number", nil) // 0.5.0 only: previews now play at the volume they will really have
	add("preview_sound", "select", map[string]any{"name": "Listen to sound", "command_topic": t("preview_sound/set"), "state_topic": t("preview_sound/state"),
		"options": a.allSounds(), "icon": "mdi:ear-hearing"})
	add("preview_night", "button", nil) // replaced by preview_reading in 0.6.17
	for _, b := range [][3]string{
		{"preview_wake", "Preview wake-up", "mdi:alarm-light"},
		{"preview_sleep", "Preview sleep programme", "mdi:weather-sunset-down"},
		{"preview_sunrise_warm", "Preview warm sunrise", "mdi:weather-sunset-up"},
		{"preview_sunrise_oem", "Preview OEM blue sunrise", "mdi:weather-sunset-up"},
		{"preview_reading", "Show reading light", "mdi:book-open-variant"},
		{"preview_touch", "Show default light", "mdi:gesture-swipe-vertical"},
	} {
		add(b[0], "button", map[string]any{"name": b[1], "command_topic": t(b[0] + "/set"), "icon": b[2]})
	}
}

var reLevel = regexp.MustCompile(`(?m)^level=(-?\d+)`)
var reBssid = regexp.MustCompile(`(?m)^bssid=([0-9a-f:]+)`)

// wifiSignalScan: this driver reports no live signal, so use the level of our access point in the last scan.
func wifiSignalScan() (int, bool) {
	cli := func(args ...string) []byte {
		out, _ := exec.Command("wpa_cli", append([]string{"-p", "/run/wpa_supplicant", "-i", "wlan0"}, args...)...).Output()
		return out
	}
	m := reBssid.FindSubmatch(cli("status"))
	if m == nil {
		return 0, false
	}
	l := reLevel.FindSubmatch(cli("bss", string(m[1])))
	if l == nil {
		return 0, false
	}
	n, _ := strconv.Atoi(string(l[1]))
	return n, n < 0
}
