package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"
)

var version = "0.6.18"

func logf(f string, a ...any) { log.Printf(f, a...) }

type SensorConfig struct {
	LuxPath     string   `json:"lux_path"`
	LuxDiv      float64  `json:"lux_div"`
	TempPath    string   `json:"temp_path"`
	TempDiv     float64  `json:"temp_div"`
	TempOffset  float64  `json:"temp_offset"`
	SoundCmd    []string `json:"sound_cmd"`    // prints raw S16LE mono samples on stdout
	MicControls []string `json:"mic_controls"` // mixer controls that follow the microphone gain setting
	IntervalSec int      `json:"interval_sec"`
}

type Config struct {
	MQTTAddr    string        `json:"mqtt_addr"`
	MQTTUser    string        `json:"mqtt_user"`
	MQTTPass    string        `json:"mqtt_pass"`
	Prefix      string        `json:"prefix"`
	DeviceName  string        `json:"device_name"`
	DeviceID    string        `json:"device_id"`
	TZ          string        `json:"tz"`
	HTTPAddr    string        `json:"http_addr"` // empty = no local debug API
	StateFile   string        `json:"state_file"`
	SoundsDir   string        `json:"sounds_dir"`
	MPDAddr     string        `json:"mpd_addr"` // speaker as an MPD server for Home Assistant; empty = off
	MPDPass     string        `json:"mpd_pass"`
	BLEAddr     string        `json:"ble_addr"` // Bluetooth proxy for Home Assistant (ESPHome native API, plaintext); empty = off
	RecoveryCmd string        `json:"recovery_cmd"`
	Lamp        LampConfig    `json:"lamp"`
	Touch       TouchConfig   `json:"touch"`
	Audio       AudioConfig   `json:"audio"`
	Sensors     SensorConfig  `json:"sensors"`
	Display     DisplayConfig `json:"display"`
}

func defaultConfig() Config {
	return Config{
		Prefix: "aura", DeviceName: "Aura", DeviceID: "aura", TZ: "Europe/London",
		RecoveryCmd: "ubirename /dev/ubi0 rescue_firmware next_firmware && sync && reboot",
		StateFile:   "/data/aurad-state.json", SoundsDir: "/media/sounds",
		Lamp: defaultLampConfig(), Touch: defaultTouchConfig(), Audio: defaultAudioConfig(),
		Sensors: SensorConfig{
			LuxPath: "/sys/bus/i2c/devices/0-0029/lux", LuxDiv: 1000,
			TempPath: "/sys/bus/i2c/devices/0-004f/temperature", TempDiv: 10000,
			SoundCmd:    []string{"arecord", "-q", "-f", "S16_LE", "-r", "8000", "-c", "1", "-t", "raw", "-d", "1"},
			IntervalSec: 30, MicControls: []string{"Mic PGA"},
		},
		Display: defaultDisplayConfig(),
	}
}

type Alarm struct {
	Enabled bool   `json:"enabled"`
	Time    string `json:"time"` // HH:MM local
	Days    string `json:"days"` // e.g. "mon,tue,wed,thu,fri"; empty = every day
	Sound   string `json:"sound"`
}

type State struct {
	Lamp        LampState         `json:"lamp"`
	Reading     LampState         `json:"reading"`
	Volume      int               `json:"volume"`
	Alarms      [2]Alarm          `json:"alarms"`
	SunriseMin  int               `json:"sunrise_min"`
	EffectMin   int               `json:"effect_min"`
	ClockOn     bool              `json:"clock_on"`
	ClockLevel  int               `json:"clock_level"` // 0 = automatic from ambient light, 1..100 fixed
	LocalTouch  bool              `json:"local_touch"` // built-in touch actions on/off (events are always published)
	AlarmVolume int               `json:"alarm_volume"`
	SunriseK    int               `json:"sunrise_kelvin"`     // colour the sunrise ends on
	SunriseBri  int               `json:"sunrise_brightness"` // 1..100, peak of the sunrise
	NightLevel  int               `json:"night_level"`        // 1..100
	SleepSound  string            `json:"sleep_sound"`
	Opt         map[string]int    `json:"opt"`
	Sel         map[string]string `json:"sel"`
}

type App struct {
	napEnd      time.Time
	longAt      time.Time
	napSun      bool
	napLead     bool
	wQueue      int
	leadTok     int
	leadActive  bool
	leadSrc     string
	windTok     int
	wakeAlarm   int // alarm index whose sunrise/lead-in is running (-1 = none)
	rampAt      time.Time // last step of a wake sound rising with the light
	napWake     bool
	sceneN      int
	prevTok     int
	prevSnd     int
	hmPreviewAt time.Time // when the Health Mate app last started a preview
	lampHot     time.Time
	baseInvert  bool
	lastProg    string
	cfg         Config
	mu          sync.Mutex
	st          State
	loc         *time.Location
	lamp        *Lamp
	audio       *Audio
	touch       *Touch
	disp        Display
	mq          *MQTT
	dry         bool

	ringing   bool
	firedSun  [2]string
	firedRing [2]string
	ringStart   time.Time
	holdDisp    time.Time
	saveT       *time.Timer
	lux, temp   float64
	sound       float64
	mic         micState
}

func (a *App) topic(s string) string { return a.cfg.Prefix + "/" + s }

func (a *App) pub(sub string, v any, retain bool) {
	if a.mq == nil {
		return
	}
	var b []byte
	switch x := v.(type) {
	case string:
		b = []byte(x)
	case []byte:
		b = x
	default:
		b, _ = json.Marshal(v)
	}
	a.mq.Publish(a.topic(sub), b, retain)
}

func (a *App) save() { // caller holds a.mu
	if a.saveT != nil {
		a.saveT.Stop()
	}
	a.saveT = time.AfterFunc(5*time.Second, func() {
		a.mu.Lock()
		a.st.Lamp = a.lamp.State()
		b, _ := json.MarshalIndent(a.st, "", " ")
		a.mu.Unlock()
		if a.cfg.StateFile == "" {
			return
		}
		tmp := a.cfg.StateFile + ".tmp"
		if err := os.WriteFile(tmp, b, 0600); err == nil {
			os.Rename(tmp, a.cfg.StateFile)
		}
	})
}

func onoff(b bool) string {
	if b {
		return "ON"
	}
	return "OFF"
}

func (a *App) publishLamp(s LampState) {
	m := map[string]any{"state": onoff(s.On), "brightness": int(s.Bri*255 + 0.5)}
	if s.Mode == "color_temp" {
		m["color_mode"] = "color_temp"
		m["color_temp"] = int(s.Kelvin)
	} else {
		m["color_mode"] = "rgbw"
		m["color"] = map[string]int{"r": int(s.RGBW[0]*255 + .5), "g": int(s.RGBW[1]*255 + .5), "b": int(s.RGBW[2]*255 + .5), "w": int(s.RGBW[3]*255 + .5)}
	}
	if s.Effect != "" {
		m["effect"] = s.Effect
	} else {
		m["effect"] = "none"
	}
	a.pub("lamp/state", m, true)
	a.publishReading(s)
}

func (a *App) publishReading(lampState LampState) {
	r := a.lamp.Reading()
	m := map[string]any{"state": onoff(lampState.On && lampState.Effect == "reading"), "brightness": int(r.Bri*255 + 0.5)}
	if r.Mode == "color_temp" {
		m["color_mode"] = "color_temp"
		m["color_temp"] = int(r.Kelvin)
	} else {
		m["color_mode"] = "rgbw"
		m["color"] = map[string]int{"r": int(r.RGBW[0]*255 + .5), "g": int(r.RGBW[1]*255 + .5), "b": int(r.RGBW[2]*255 + .5), "w": int(r.RGBW[3]*255 + .5)}
	}
	a.pub("reading_light/state", m, true)
}

func (a *App) publishAll() {
	a.pub("status", "online", true)
	a.publishLamp(a.lamp.State())
	a.mu.Lock()
	st := a.st
	ringing := a.ringing
	a.mu.Unlock()
	a.pub("volume/state", strconv.Itoa(a.audio.Volume()), true)
	a.pub("alarm_volume/state", strconv.Itoa(st.AlarmVolume), true)
	a.pub("playing/state", orNone(a.audio.Playing()), true)
	a.pub("sunrise_minutes/state", strconv.Itoa(st.SunriseMin), true)
	a.pub("effect_minutes/state", strconv.Itoa(st.EffectMin), true)
	a.pub("sunrise_kelvin/state", strconv.Itoa(st.SunriseK), true)
	a.pub("sunrise_brightness/state", strconv.Itoa(st.SunriseBri), true)
	a.pub("night_level/state", strconv.Itoa(st.NightLevel), true)
	a.pub("clock/state", onoff(st.ClockOn), true)
	a.pub("clock_level/state", strconv.Itoa(st.ClockLevel), true)
	a.pub("local_touch/state", onoff(st.LocalTouch), true)
	a.pub("alarm/ringing", onoff(ringing), true)
	a.publishExt()
	a.publishNextAlarm()
	for i, al := range st.Alarms {
		p := fmt.Sprintf("alarm/%d/", i+1)
		a.pub(p+"enabled/state", onoff(al.Enabled), true)
		a.pub(p+"time/state", al.Time, true)
		a.pub(p+"days/state", orNone(al.Days), true)
		a.pub(p+"sound/state", orNone(al.Sound), true)
	}
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// command handles one inbound command (from MQTT or the local debug API).
func (a *App) command(sub string, payload string) {
	payload = strings.TrimSpace(payload)
	if a.airplayCommand(sub, payload) {
		return
	}
	if a.extCommand(sub, payload) {
		return
	}
	num := func() int { f, _ := strconv.ParseFloat(payload, 64); return int(f + 0.5) }
	switch sub {
	case "lamp/set":
		a.lampCommand(payload)
	case "reading_light/set":
		a.readingLightCommand(payload)
	case "volume/set":
		a.audio.SetVolume(num())
		a.mu.Lock()
		a.st.Volume = a.audio.SpeakerVolume() // not a preview's level (bug to 0.5.9)
		a.save()
		a.mu.Unlock()
	case "play/set":
		var p struct {
			Src  string `json:"src"`
			Loop bool   `json:"loop"`
			Fade int    `json:"fade"`
		}
		if json.Unmarshal([]byte(payload), &p) != nil || p.Src == "" {
			p.Src = payload
		}
		if !a.allowedSource(p.Src) {
			logf("play: refused %q", p.Src)
			return
		}
		a.audio.Play(a.resolveSound(p.Src), p.Loop, time.Duration(p.Fade)*time.Second)
	case "stop/set":
		a.previewToken(false)
		a.previewToken(true)
		a.cancelWake()
		a.cancelWindDown()
		a.pub("preview_sound/state", "stop", true)
		a.dismiss()
		a.audio.Stop()
		airplayStop()
		a.cancelNap()
		if fx := a.lamp.State().Effect; fx == "sunset" || strings.HasPrefix(fx, "sunrise") {
			a.lamp.Apply(func(s *LampState) { s.On = false }, time.Second)
		}
	case "dismiss/set":
		a.dismiss()
	case "test_alarm/set":
		a.mu.Lock()
		a.napWake = false
		a.mu.Unlock()
		a.ring(0)
	case "sleep/set":
		a.sleepNow()
	case "sunrise_minutes/set", "effect_minutes/set", "clock_level/set", "alarm_volume/set",
		"sunrise_kelvin/set", "sunrise_brightness/set", "night_level/set":
		a.mu.Lock()
		n := num()
		switch sub {
		case "sunrise_minutes/set":
			a.st.SunriseMin = n
		case "effect_minutes/set":
			a.st.EffectMin = n
		case "clock_level/set":
			a.st.ClockLevel = n
		case "alarm_volume/set":
			a.st.AlarmVolume = n
		case "sunrise_kelvin/set":
			a.st.SunriseK = n
		case "sunrise_brightness/set":
			a.st.SunriseBri = n
		case "night_level/set":
			a.st.NightLevel = n
		}
		a.lamp.Tune(float64(a.st.SunriseK), float64(a.st.SunriseBri)/100, float64(a.st.NightLevel))
		a.save()
		a.mu.Unlock()
		a.pub(strings.TrimSuffix(sub, "set")+"state", strconv.Itoa(n), true)
	case "clock/set", "local_touch/set":
		on := payload == "ON"
		a.mu.Lock()
		if sub == "clock/set" {
			a.st.ClockOn = on
		} else {
			a.st.LocalTouch = on
		}
		a.save()
		a.mu.Unlock()
		a.pub(strings.TrimSuffix(sub, "set")+"state", onoff(on), true)
	default:
		var idx int
		var field string
		if n, _ := fmt.Sscanf(strings.ReplaceAll(sub, "/", " "), "alarm %d %s set", &idx, &field); n == 2 && idx >= 1 && idx <= len(a.st.Alarms) {
			a.mu.Lock()
			al := &a.st.Alarms[idx-1]
			out := payload
			switch field {
			case "enabled":
				al.Enabled = payload == "ON"
				out = onoff(al.Enabled)
			case "time":
				if _, err := time.Parse("15:04", payload); err == nil {
					al.Time = payload
				}
				out = al.Time
			case "days":
				if payload == "none" || payload == "daily" {
					payload = ""
				}
				al.Days = strings.ToLower(strings.ReplaceAll(payload, " ", ""))
				out = orNone(al.Days)
			case "sound":
				if payload == "none" {
					payload = ""
				}
				al.Sound = payload
				out = orNone(al.Sound)
			}
			a.firedSun[idx-1], a.firedRing[idx-1] = "", ""
			if a.wakeAlarm == idx-1 {
				a.wakeAlarm = -1
			}
			a.saveFired()
			a.save()
			a.mu.Unlock()
			a.publishNextAlarm()
			a.pub(fmt.Sprintf("alarm/%d/%s/state", idx, field), out, true)
		}
	}
}

// allowedSource: what MPD and play/set may play: an http(s) URL (HA media, TTS), a sound name, or a file under the
// sounds folder. Other schemes and any other absolute path are refused (audit 19 Dec: root mpg123 on any file/URL).
func (a *App) allowedSource(s string) bool {
	l := strings.ToLower(s)
	switch {
	case strings.HasPrefix(l, "http://"), strings.HasPrefix(l, "https://"):
		return !strings.ContainsAny(s, "\x00\n\r")
	case strings.Contains(s, "://"):
		return false
	case strings.HasPrefix(s, "/"):
		c := filepath.Clean(s)
		return strings.HasPrefix(c, filepath.Clean(a.cfg.SoundsDir)+"/")
	}
	return !strings.Contains(s, "..")
}

func (a *App) resolveSound(s string) string {
	if strings.Contains(s, "://") || strings.HasPrefix(s, "/") {
		return s
	}
	return a.cfg.SoundsDir + "/" + soundFolder(s, "")
}

func (a *App) readingLightCommand(payload string) {
	var c struct {
		State      string   `json:"state"`
		Brightness *float64 `json:"brightness"`
		ColorTemp  *float64 `json:"color_temp"`
		Color      *struct {
			R, G, B, W float64
		} `json:"color"`
		Transition *float64 `json:"transition"`
	}
	if err := json.Unmarshal([]byte(payload), &c); err != nil {
		c.State = payload
	}
	fade := 300 * time.Millisecond
	if c.Transition != nil {
		fade = time.Duration(*c.Transition * float64(time.Second))
	}
	hasTune := c.Brightness != nil || c.ColorTemp != nil || c.Color != nil
	if c.State == "OFF" && !hasTune {
		if a.lamp.State().Effect == "reading" {
			a.lamp.Apply(func(s *LampState) { s.On, s.Effect = false, "" }, fade)
		} else {
			a.publishReading(a.lamp.State())
		}
		return
	}
	r := a.lamp.SetReading(func(s *LampState) {
		if c.Brightness != nil {
			s.Bri = clamp01(*c.Brightness / 255)
		}
		if c.ColorTemp != nil {
			s.Mode = "color_temp"
			if *c.ColorTemp < 600 {
				s.Kelvin = 1e6 / *c.ColorTemp
			} else {
				s.Kelvin = *c.ColorTemp
			}
		}
		if c.Color != nil {
			s.Mode = "rgbw"
			s.RGBW = Vec{c.Color.R / 255, c.Color.G / 255, c.Color.B / 255, c.Color.W / 255}
		}
	}, true, fade)
	a.mu.Lock()
	a.st.Reading = r
	a.save()
	a.mu.Unlock()
}

func (a *App) lampCommand(payload string) {
	var c struct {
		State      string   `json:"state"`
		Brightness *float64 `json:"brightness"`
		ColorTemp  *float64 `json:"color_temp"`
		Color      *struct {
			R, G, B, W float64
		} `json:"color"`
		Effect     string   `json:"effect"`
		Transition *float64 `json:"transition"`
	}
	if err := json.Unmarshal([]byte(payload), &c); err != nil {
		c.State = payload // plain ON / OFF
	}
	a.mu.Lock()
	effMin := a.st.EffectMin
	sunMin := a.st.SunriseMin
	a.save()
	a.mu.Unlock()
	if c.Effect != "" && c.Effect != "none" && c.State != "OFF" {
		d := time.Duration(effMin) * time.Minute
		if strings.HasPrefix(c.Effect, "sunrise") {
			d = time.Duration(sunMin) * time.Minute
		}
		if c.Transition != nil && *c.Transition > 0 {
			d = time.Duration(*c.Transition * float64(time.Second))
		}
		a.lamp.Effect(c.Effect, d)
		return
	}
	d := 500 * time.Millisecond
	if c.Transition != nil {
		d = time.Duration(*c.Transition * float64(time.Second))
	}
	a.lamp.Apply(func(s *LampState) {
		if c.State == "ON" {
			s.On = true
		} else if c.State == "OFF" {
			s.On = false
		}
		if c.Brightness != nil {
			s.Bri = clamp01(*c.Brightness / 255)
		}
		if c.ColorTemp != nil {
			s.Mode, s.Kelvin = "color_temp", *c.ColorTemp
		}
		if c.Color != nil {
			s.Mode = "rgbw"
			s.RGBW = Vec{c.Color.R / 255, c.Color.G / 255, c.Color.B / 255, c.Color.W / 255}
		}
	}, d)
}

func main() {
	cfgPath := flag.String("config", "/etc/aurad.json", "config file (JSON, optional)")
	dry := flag.Bool("dry", false, "do not touch hardware")
	dump := flag.Bool("dump-config", false, "print the effective config and exit")
	flag.Parse()
	log.SetFlags(log.Ltime)
	cfg := defaultConfig()
	if b, err := os.ReadFile(*cfgPath); err == nil {
		if err := json.Unmarshal(b, &cfg); err != nil {
			log.Fatalf("config: %v", err)
		}
	}
	if *dump {
		b, _ := json.MarshalIndent(cfg, "", "  ")
		fmt.Println(string(b))
		return
	}
	a := &App{cfg: cfg, dry: *dry, wakeAlarm: -1}
	a.st = State{Volume: 40, SunriseMin: 25, EffectMin: 15, ClockOn: true, LocalTouch: true, AlarmVolume: 35,
		SunriseK: 3000, SunriseBri: 100, NightLevel: 15,
		Alarms: [2]Alarm{{Time: "07:00", Days: "mon,tue,wed,thu,fri"}, {Time: "08:30", Days: "sat,sun"}}}
	if b, err := os.ReadFile(cfg.StateFile); err == nil {
		json.Unmarshal(b, &a.st)
	}
	a.loadFired()
	var err error
	if a.loc, err = time.LoadLocation(cfg.TZ); err != nil {
		a.loc = time.UTC
	}
	a.lamp = NewLamp(cfg.Lamp, a.st.Lamp, *dry)
	a.lamp.Tune(float64(a.st.SunriseK), float64(a.st.SunriseBri)/100, float64(a.st.NightLevel))
	if a.st.Reading.Bri > 0 {
		a.lamp.SetReading(func(s *LampState) { *s = a.st.Reading }, false, 0)
	}
	a.lamp.OnChange = func(s LampState) {
		a.publishLamp(s)
		a.mu.Lock()
		a.save()
		a.mu.Unlock()
	}
	a.audio = NewAudio(cfg.Audio, a.st.Volume)
	a.audio.OnChange = func(p string, v int) {
		a.pub("playing/state", orNone(p), true)
		a.pub("volume/state", strconv.Itoa(v), true)
	}
	a.disp = NewDisplay(cfg.Display, *dry)
	if cfg.MQTTAddr != "" {
		a.mq = &MQTT{Addr: cfg.MQTTAddr, ClientID: cfg.DeviceID, User: cfg.MQTTUser, Pass: cfg.MQTTPass,
			WillTopic: a.topic("status"), WillPayload: "offline"}
		a.mq.Subscribe(a.topic("+/set"))
		a.mq.Subscribe(a.topic("alarm/+/+/set"))
		a.mq.OnConnect = func() { a.publishDiscovery(); a.publishAll() }
		a.mq.OnMessage = func(t string, p []byte) { a.command(strings.TrimPrefix(t, cfg.Prefix+"/"), string(p)) }
		go a.mq.Run()
	}
	if !*dry {
		a.touch = NewTouch(cfg.Touch)
		a.touch.Raw = func(e RawEvent) {
			if e.Type != 0 {
				a.pub("touch/raw", fmt.Sprintf(`{"type":%d,"code":%d,"value":%d}`, e.Type, e.Code, e.Value), false)
			}
		}
		a.baseInvert = cfg.Touch.AbsInvert
		a.applyExt("")
		go a.touch.Run()
		go a.gestureLoop()
		go a.sensorLoop()
		go a.micLoop()
	}
	go a.clockLoop()
	if !a.dry {
		go a.withingsLoop()
		go a.hmLoop()
	}
	if cfg.HTTPAddr != "" {
		http.HandleFunc("/cmd", func(w http.ResponseWriter, r *http.Request) {
			a.command(r.FormValue("topic"), r.FormValue("payload"))
			fmt.Fprintln(w, "ok")
		})
		http.HandleFunc("/state", func(w http.ResponseWriter, r *http.Request) {
			a.mu.Lock()
			m := map[string]any{"state": a.st, "lamp": a.lamp.State(), "pwm": a.lamp.out, "ringing": a.ringing,
				"lux": a.lux, "temp": a.temp, "sound": a.sound, "playing": a.audio.Playing(), "airplay": airplayActive(), "version": version}
			a.mu.Unlock()
			json.NewEncoder(w).Encode(m)
		})
		addr := cfg.HTTPAddr
		if h, port, err := net.SplitHostPort(addr); err != nil || h != "127.0.0.1" && h != "localhost" && h != "::1" {
			addr = "127.0.0.1:" + port // the debug API has no authentication: never on the network (audit 19 Dec)
			logf("http: %q is not loopback, using %s", cfg.HTTPAddr, addr)
		}
		go func() { logf("http: %v", http.ListenAndServe(addr, nil)) }()
	}
	if cfg.BLEAddr != "" && !*dry {
		go a.runBLE(cfg.BLEAddr)
	}
	if cfg.MPDAddr != "" {
		go a.runMPD(cfg.MPDAddr, cfg.MPDPass)
	}
	logf("aurad %s started", version)
	select {}
}
