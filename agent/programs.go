package main

// Settings added after the first release (kept in generic maps so new ones need no plumbing),
// the OEM sound programmes, the nap programme and a few extra sensors.

import (
	"fmt"
	"math"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type intDef struct {
	Key, Name, Unit string
	Min, Max, Def   int
	Icon            string
	Div             int // stored value = shown value x Div
}

func (d intDef) show(n int) string {
	if d.Div > 1 {
		return strconv.FormatFloat(float64(n)/float64(d.Div), 'f', 1, 64)
	}
	return strconv.Itoa(n)
}

var intDefs = []intDef{
	{"nap_minutes", "Nap length", "min", 5, 120, 20, "mdi:sleep", 1},
	{"nap_sunrise_minutes", "Nap wake light length", "min", 0, 15, 3, "mdi:weather-sunset-up", 1},
	{"sleep_volume", "Sleep sound volume", "%", 0, 100, 25, "mdi:volume-medium", 1},
	{"sleep_brightness", "Sleep light start brightness", "%", 1, 100, 35, "mdi:brightness-4", 1},
	{"touch_kelvin", "Default light colour", "K", 1000, 6500, 3750, "mdi:thermometer", 1},
	{"touch_brightness", "Default light brightness", "%", 1, 100, 80, "mdi:brightness-6", 1},
	{"mic_gain", "Microphone gain", "%", 0, 100, 70, "mdi:microphone", 1},
	{"sensor_interval", "Sensor interval", "s", 5, 600, 30, "mdi:timer-outline", 1},
}

type swDef struct {
	Key, Name, Icon string
	Def             bool
}

var swDefs = []swDef{
	{"mic", "Microphone (sound level)", "mdi:microphone", true},
	{"slider_invert", "Reverse side slider", "mdi:swap-vertical", false},
}

type selDef struct {
	Key, Name, Icon, Def string
	Options              func(a *App) []string
}

func (a *App) sounds(prefix string) []string {
	out := []string{"off"}
	for _, f := range a.soundDirs(prefix) {
		out = append(out, soundLabel(f))
	}
	return out
}

// slotSounds: the slot's own kind under plain names, then every other sound labelled with its kind ("Nap: ...").
func (a *App) slotSounds(prefix string) []string {
	out := a.sounds(prefix)
	for _, k := range kindNames {
		if k[0] == prefix {
			continue
		}
		for _, f := range a.soundDirs(k[0]) {
			out = append(out, k[1]+": "+soundLabel(f))
		}
	}
	return out
}

var dayMap = map[string]string{"every day": "", "weekdays": "mon,tue,wed,thu,fri", "weekends": "sat,sun",
	"mon-sat": "mon,tue,wed,thu,fri,sat", "sun-thu": "sun,mon,tue,wed,thu", "saturday": "sat", "sunday": "sun"}

func dayOptions(*App) []string {
	return []string{"every day", "weekdays", "weekends", "mon-sat", "sun-thu", "saturday", "sunday"}
}

var selDefs = []selDef{
	{"wake_style", "Wake light style", "mdi:weather-sunset-up", "warm sunrise", func(*App) []string { return []string{"warm sunrise", "OEM blue", "no light"} }},
	{"sleep_sound", "Sleep sound", "mdi:music-note", "off", func(a *App) []string { return a.slotSounds("SLEEP_") }},
	{"nap_sound", "Nap sound", "mdi:music-note", "off", func(a *App) []string { return a.slotSounds("NAP_") }},
	{"alarm1_days", "Alarm 1 days", "mdi:calendar-week", "weekdays", dayOptions},
	{"alarm2_days", "Alarm 2 days", "mdi:calendar-week", "weekends", dayOptions},
	{"alarm1_sound", "Alarm 1 sound", "mdi:music-note", "WAKEUP_1", func(a *App) []string { return a.slotSounds("WAKEUP_") }},
	{"alarm2_sound", "Alarm 2 sound", "mdi:music-note", "WAKEUP_1", func(a *App) []string { return a.slotSounds("WAKEUP_") }},
}

// opt and sel read a setting, falling back to its default. Caller must not hold a.mu.
func (a *App) opt(key string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if v, ok := a.st.Opt[key]; ok {
		return v
	}
	for _, d := range intDefs {
		if d.Key == key {
			return d.Def
		}
	}
	for _, d := range swDefs {
		if d.Key == key && d.Def {
			return 1
		}
	}
	return 0
}

func (a *App) sel(key string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	v, ok := a.st.Sel[key]
	if !ok {
		for _, d := range selDefs {
			if d.Key == key {
				v = d.Def
			}
		}
	}
	if strings.HasSuffix(key, "_sound") { // older versions stored the folder name
		if _, isFolder := soundNames[v]; isFolder && !strings.HasPrefix(v, soundPrefixOf(key)) {
			for _, k := range kindNames {
				if strings.HasPrefix(v, k[0]) {
					return k[1] + ": " + soundLabel(v)
				}
			}
		}
		v = soundLabel(v)
	}
	return v
}

// soundOf is the part of the chosen programme that plays first (fall-asleep part for sleep and nap; a wake
// programme chosen for sleep or nap plays its alarm part, since its first part is a lead-in that starts silent).
func (a *App) soundOf(key string) string {
	if f := a.selFolder(key); f != "" {
		return a.listenPart(f)
	}
	return ""
}

// wakeFolder is the programme that wakes: the nap's own when a nap ends, otherwise the alarm's.
func (a *App) wakeFolder(i int) string {
	a.mu.Lock()
	nap := a.napWake
	a.mu.Unlock()
	if nap {
		if f := a.selFolder("nap_sound"); f != "" {
			return f
		}
	}
	return a.selFolder(fmt.Sprintf("alarm%d_sound", i+1))
}

// startLeadIn starts the wake sound with the wake light, lead from now until the alarm, and raises its
// volume with the light: the sunrise's level p^3 looks like a steady p rise, and alarm_volume*p (a dB
// scale) sounds like one, so both reach full together at the alarm. Wake programmes play their quiet
// lead-in so that it ends at the alarm (skipped into if the light is shorter); other sounds loop the part
// the alarm plays, so that the alarm simply continues it.
func (a *App) startLeadIn(folder string, lead time.Duration) {
	if folder == "" || a.wakeMode() == "light only" || lead <= 0 {
		return
	}
	a.mu.Lock()
	vol := a.st.AlarmVolume
	a.leadTok++
	tok := a.leadTok
	a.mu.Unlock()
	start := time.Now()
	end := start.Add(lead)
	src, secs := a.leadIn(folder)
	loop, playAt, skip := false, start, time.Duration(0)
	if src == "" {
		src, loop = a.alarmPart(folder), true
	} else if d := time.Duration(secs) * time.Second; d < lead {
		playAt = end.Add(-d)
	} else {
		skip = d - lead
	}
	if src == "" {
		return
	}
	a.mu.Lock()
	if a.leadTok != tok {
		a.mu.Unlock()
		return
	}
	a.leadActive, a.leadSrc = true, src
	a.mu.Unlock()
	go func() {
		defer func() {
			a.mu.Lock()
			if a.leadTok == tok {
				a.leadActive, a.leadSrc = false, ""
			}
			a.mu.Unlock()
		}()
		started := false
		for {
			now := time.Now()
			a.mu.Lock()
			ok := a.leadTok == tok && !a.ringing
			a.mu.Unlock()
			if !ok || !now.Before(end) {
				return // cancelled, ringing (the alarm takes over), or over
			}
			v := int(math.Round(float64(vol) * now.Sub(start).Seconds() / lead.Seconds()))
			if !started {
				if !now.Before(playAt) {
					if airplayActive() {
						return // AirPlay has the speaker: the light rises without the sound
					}
					if p := a.audio.Playing(); p != "" && p != a.soundOf("nap_sound") {
						return // something else is playing
					}
					if v < 1 {
						v = 1
					}
					a.audio.PlayAt(src, loop, 0, skip, v)
					started = true
				}
			} else if a.audio.Playing() != src {
				return // stopped by hand
			} else {
				a.audio.SetOwn(src, v)
				a.mu.Lock()
				a.rampAt = now // the alarm starts at full, without a fade, after a rise
				a.mu.Unlock()
			}
			time.Sleep(time.Second)
		}
	}()
}

func (a *App) cancelLeadIn() {
	a.mu.Lock()
	a.leadTok++
	a.leadActive, a.leadSrc = false, ""
	a.mu.Unlock()
}

// wakeActive reports whether a sunrise or wake sound lead-in is currently running (before the alarm rings).
func (a *App) wakeActive() bool {
	a.mu.Lock()
	active := a.leadActive || a.wakeAlarm >= 0
	a.mu.Unlock()
	if !active && a.lamp != nil && strings.HasPrefix(a.lamp.State().Effect, "sunrise") {
		active = true
	}
	return active
}

// cancelWake stops an active wake lead-in / sunrise and suppresses today's ring for that alarm.
// Returns true if a wake programme was active.
func (a *App) cancelWake() bool {
	was := a.wakeActive()
	loc := a.loc
	if loc == nil {
		loc = time.UTC
	}
	now := time.Now().In(loc)
	day := now.Format("2006-01-02")
	a.mu.Lock()
	src := a.leadSrc
	a.leadTok++
	a.leadActive, a.leadSrc = false, ""
	changed := false
	if a.wakeAlarm >= 0 && a.wakeAlarm < len(a.st.Alarms) {
		a.firedRing[a.wakeAlarm] = day
		a.wakeAlarm = -1
		changed = true
	}
	if was {
		for i, al := range a.st.Alarms {
			if t, ok := al.today(now); ok && a.firedSun[i] == day && a.firedRing[i] != day && !now.After(t) {
				a.firedRing[i] = day
				changed = true
			}
		}
	}
	if changed {
		a.saveFired()
	}
	a.mu.Unlock()
	if src != "" && a.audio != nil && a.audio.Playing() == src {
		a.audio.Stop()
	}
	return was
}

func (a *App) cancelWindDown() {
	a.mu.Lock()
	a.windTok++
	a.mu.Unlock()
}

// extCommand handles the generic settings and programme buttons. Returns false if sub is not one of them.
func (a *App) extCommand(sub, payload string) bool {
	key := strings.TrimSuffix(sub, "/set")
	if a.previewCommand(key, payload) {
		return true
	}
	if key == "withings" {
		a.withingsCommand(payload)
		return true
	}
	switch key {
	case "nap":
		a.napNow()
		return true
	case "reboot":
		go func() { time.Sleep(time.Second); exec.Command("reboot").Run() }()
		return true
	}
	for _, d := range intDefs {
		if d.Key == key {
			f, _ := strconv.ParseFloat(payload, 64)
			n := int(math.Round(f * float64(d.Div)))
			if n < d.Min {
				n = d.Min
			} else if n > d.Max {
				n = d.Max
			}
			a.setOpt(key, n)
			a.pub(key+"/state", d.show(n), true)
			a.applyExt(key)
			return true
		}
	}
	for _, d := range swDefs {
		if d.Key == key {
			n := 0
			if payload == "ON" {
				n = 1
			}
			a.setOpt(key, n)
			a.pub(key+"/state", onoff(n == 1), true)
			a.applyExt(key)
			return true
		}
	}
	for _, d := range selDefs {
		if d.Key == key {
			ok := false
			for _, o := range d.Options(a) {
				ok = ok || o == payload
			}
			if ok {
				a.mu.Lock()
				if a.st.Sel == nil {
					a.st.Sel = map[string]string{}
				}
				a.st.Sel[key] = payload
				if strings.HasSuffix(key, "_days") {
					i := int(key[5] - '1')
					a.st.Alarms[i].Days = dayMap[payload]
					a.firedSun[i], a.firedRing[i] = "", ""
					a.saveFired()
				}
				a.save()
				a.mu.Unlock()
				a.publishNextAlarm()
			}
			a.pub(key+"/state", a.sel(key), true)
			return true
		}
	}
	return false
}

func (a *App) setOpt(key string, n int) {
	a.mu.Lock()
	if a.st.Opt == nil {
		a.st.Opt = map[string]int{}
	}
	a.st.Opt[key] = n
	a.save()
	a.mu.Unlock()
}

// applyExt pushes a setting into the hardware ("" = all, at start-up).
func (a *App) applyExt(key string) {
	if a.dry {
		return
	}
	if key == "" { // players left over from an earlier run of this program would keep sounding
		exec.Command("killall", "-q", "mpg123", "aplay").Run()
	}
	if key == "" || key == "mic_gain" {
		pct := a.opt("mic_gain")
		for _, c := range a.cfg.Sensors.MicControls {
			// TLV320AIC3100 Mic PGA overloads its analog modulator above raw 60 (+30 dB) due to mic bias DC;
			// map 0..100% onto the clean 0..60 range (default 70% = 42 = +21 dB, matching stock 40 / +20 dB).
			val := strconv.Itoa(pct) + "%"
			if c == "Mic PGA" {
				val = strconv.Itoa(pct * 60 / 100)
			}
			if err := exec.Command("amixer", "-q", "-c", "0", "sset", c, val).Run(); err != nil {
				logf("mic gain %s: %v", c, err)
			}
		}
	}
	if key == "" || key == "ble_rssi_offset" {
		bleRSSIOffset.Store(int32(a.opt("ble_rssi_offset")))
	}
	if (key == "" || key == "mic") && a.opt("mic") == 0 { // no stale readings while the microphone is off
		a.pub("sensor/sound", "None", true)
		a.pub("sensor/sound_peak", "None", true)
	}
	if (key == "" || key == "slider_invert") && a.touch != nil {
		a.touch.cfg.AbsInvert = a.baseInvert != (a.opt("slider_invert") == 1)
	}
}

func (a *App) publishExt() {
	for _, d := range intDefs {
		a.pub(d.Key+"/state", d.show(a.opt(d.Key)), true)
	}
	for _, d := range swDefs {
		a.pub(d.Key+"/state", onoff(a.opt(d.Key) == 1), true)
	}
	for _, d := range selDefs {
		a.pub(d.Key+"/state", a.sel(d.Key), true)
	}
	a.pub("programme/state", a.programme(), true)
	a.pub("preview_sound/state", "stop", true)
}

func (a *App) discoverExt(add func(key, platform string, m map[string]any), t func(string) string) {
	for _, d := range intDefs {
		step := 1.0 / float64(d.Div)
		if d.Unit == "K" {
			step = 50
		}
		add(d.Key, "number", map[string]any{"name": d.Name, "command_topic": t(d.Key + "/set"), "state_topic": t(d.Key + "/state"),
			"min": float64(d.Min) / float64(d.Div), "max": float64(d.Max) / float64(d.Div), "step": step, "mode": "slider", "unit_of_measurement": d.Unit, "icon": d.Icon, "entity_category": "config"})
	}
	for _, d := range swDefs {
		add(d.Key, "switch", map[string]any{"name": d.Name, "command_topic": t(d.Key + "/set"), "state_topic": t(d.Key + "/state"), "icon": d.Icon, "entity_category": "config"})
	}
	for _, d := range selDefs {
		add(d.Key, "select", map[string]any{"name": d.Name, "command_topic": t(d.Key + "/set"), "state_topic": t(d.Key + "/state"),
			"options": d.Options(a), "icon": d.Icon, "entity_category": "config"})
	}
	a.discoverPreview(add, t)
	add("sleep_light", "switch", nil) // removed in 0.4.0 (replaced by "Sleep programme uses")
	add("nap", "button", map[string]any{"name": "Nap now", "command_topic": t("nap/set"), "icon": "mdi:sleep"})
	add("reboot", "button", map[string]any{"name": "Restart", "command_topic": t("reboot/set"), "device_class": "restart", "entity_category": "config"})
	add("programme", "sensor", map[string]any{"name": "Programme", "state_topic": t("programme/state"), "icon": "mdi:playlist-play",
		"device_class": "enum", "options": []string{"idle", "sleep", "nap", "sunrise", "alarm", "reading light"}})
	add("wifi_signal", "sensor", map[string]any{"name": "WiFi signal", "state_topic": t("sensor/wifi_signal"), "device_class": "signal_strength",
		"unit_of_measurement": "dBm", "state_class": "measurement", "entity_category": "diagnostic"})
	add("sound_peak", "sensor", map[string]any{"name": "Sound peak", "state_topic": t("sensor/sound_peak"), "unit_of_measurement": "dBFS",
		"state_class": "measurement", "icon": "mdi:waveform"})
	add("ble_adverts", "sensor", map[string]any{"name": "Bluetooth adverts per minute", "state_topic": t("sensor/ble_adverts"), "state_class": "measurement", "icon": "mdi:bluetooth", "entity_category": "diagnostic"})
	add("next_alarm", "sensor", map[string]any{"name": "Next alarm", "state_topic": t("alarm/next"), "device_class": "timestamp", "icon": "mdi:alarm"})
}

// programme names what the unit is doing, for the dashboard.
func (a *App) programme() string {
	a.mu.Lock()
	ringing, nap := a.ringing, !a.napEnd.IsZero()
	a.mu.Unlock()
	fx := a.lamp.State().Effect
	switch {
	case ringing:
		return "alarm"
	case strings.HasPrefix(fx, "sunrise"):
		return "sunrise"
	case nap:
		return "nap"
	case fx == "sunset":
		return "sleep"
	case fx == "reading" || fx == "night":
		return "reading light"
	}
	return "idle"
}

// wakeLight starts the wake light in the chosen style.
func (a *App) wakeLight(d time.Duration) {
	if a.wakeMode() == "sound only" {
		return
	}
	switch a.sel("wake_style") {
	case "OEM blue":
		a.lamp.Effect("sunrise_oem", d)
	case "no light":
	default:
		a.lamp.Effect("sunrise", d)
	}
}

// napNow: light and sound sink as in the sleep programme, then wake light and alarm sound after the nap length.
func (a *App) napNow() {
	n := time.Duration(a.opt("nap_minutes")) * time.Minute
	a.mu.Lock()
	a.napEnd, a.napSun, a.napLead, a.napWake = time.Now().Add(n), false, false, true
	fade := time.Duration(a.st.EffectMin) * time.Minute
	a.mu.Unlock()
	if fade > n/2 {
		fade = n / 2
	}
	a.cancelLeadIn()
	a.windDown(fade, a.soundOf("nap_sound"), false, a.sel("nap_mode"))
}

func (a *App) cancelNap() {
	a.mu.Lock()
	a.napEnd = time.Time{}
	a.leadTok++
	a.mu.Unlock()
}

// napTick is called once a second from the clock loop.
func (a *App) napTick(now time.Time) {
	a.mu.Lock()
	end, sun := a.napEnd, a.napSun
	a.mu.Unlock()
	if end.IsZero() {
		return
	}
	a.mu.Lock()
	led := a.napLead
	a.mu.Unlock()
	lead := time.Duration(a.opt("nap_sunrise_minutes")) * time.Minute
	f := a.selFolder("nap_sound")
	// the wake sound rises with the nap wake light; with no wake light, over its own lead-in
	sndLead := lead
	if sndLead <= 0 {
		_, secs := a.leadIn(f)
		sndLead = time.Duration(secs) * time.Second
	}
	if !led && f != "" && sndLead > 0 && now.After(end.Add(-sndLead)) {
		a.mu.Lock()
		a.napLead = true
		a.mu.Unlock()
		a.startLeadIn(f, end.Sub(now))
	}
	if !sun && lead > 0 && now.After(end.Add(-lead)) {
		a.mu.Lock()
		a.napSun = true
		a.mu.Unlock()
		a.wakeLight(end.Sub(now))
	}
	if !now.Before(end) {
		a.mu.Lock()
		a.napEnd = time.Time{}
		a.mu.Unlock()
		a.ring(0)
	}
}

// windDown fades the lamp to deep red and out over d, with an optional sound that fades out with it.
func (a *App) windDown(d time.Duration, src string, loop bool, mode string) {
	a.mu.Lock()
	a.windTok++
	tok := a.windTok
	a.mu.Unlock()
	if mode == "light only" {
		src = ""
	}
	if mode != "sound only" {
		if !a.lamp.State().On {
			b := float64(a.opt("sleep_brightness")) / 100
			a.lamp.Apply(func(s *LampState) { s.On, s.Mode, s.Kelvin, s.Bri = true, "color_temp", 1900, b }, 0)
			time.Sleep(50 * time.Millisecond)
		}
		a.lamp.Effect("sunset", d)
	}
	if src == "" {
		return
	}
	a.audio.PlayAt(src, loop, 3*time.Second, 0, a.opt("sleep_volume"))
	go func() {
		// The light's level is (1-p)^3, which looks like a steady (1-p) fade; the volume scale is in dB,
		// so v0*(1-p) sounds like the same steady fade: sound and light sink together from the start.
		t0 := time.Now()
		for {
			time.Sleep(time.Second)
			a.mu.Lock()
			ok := a.windTok == tok
			a.mu.Unlock()
			if !ok || a.audio.Playing() != src {
				return // cancelled, replaced by a newer windDown, or stopped
			}
			p := time.Since(t0).Seconds() / d.Seconds()
			if p >= 1 {
				break
			}
			// read the volume each second so a change (HA or Health Mate) applies to the running fade
			a.audio.SetOwn(src, int(math.Round(float64(a.opt("sleep_volume"))*(1-p))))
		}
		a.mu.Lock()
		ok := a.windTok == tok
		a.mu.Unlock()
		if ok && a.audio.Playing() == src {
			a.audio.Stop()
		}
	}()
}

var reSignal = regexp.MustCompile(`signal: (-?\d+)`)

func (a *App) wifiSignal() (int, bool) {
	out, _ := exec.Command("iw", "dev", "wlan0", "link").Output()
	m := reSignal.FindSubmatch(out)
	if m == nil {
		return wifiSignalScan()
	}
	n, _ := strconv.Atoi(string(m[1]))
	return n, true
}

// nextAlarm returns the next ring time within a week.
func (a *App) nextAlarm(now time.Time) (time.Time, bool) {
	a.mu.Lock()
	als := a.st.Alarms
	a.mu.Unlock()
	var best time.Time
	for _, al := range als {
		for d := 0; d < 8; d++ {
			if t, ok := al.today(now.AddDate(0, 0, d)); ok && t.After(now) {
				if best.IsZero() || t.Before(best) {
					best = t
				}
				break
			}
		}
	}
	return best, !best.IsZero()
}

func (a *App) publishNextAlarm() {
	if t, ok := a.nextAlarm(time.Now().In(a.loc)); ok {
		a.pub("alarm/next", t.Format(time.RFC3339), true)
	} else {
		a.pub("alarm/next", "", true)
	}
}

var _ = fmt.Sprintf
