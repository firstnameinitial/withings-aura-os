package main

import (
	"path/filepath"
	"testing"
	"time"
)

func newTestApp(t *testing.T) *App {
	t.Helper()
	cfg := defaultConfig()
	cfg.StateFile = filepath.Join(t.TempDir(), "aurad-state.json")
	cfg.Audio.VolumeCmd = nil
	a := &App{
		cfg:       cfg,
		dry:       true,
		loc:       time.UTC,
		wakeAlarm: -1,
	}
	a.st = State{
		Volume:      50,
		SunriseMin:  25,
		EffectMin:   15,
		LocalTouch:  true,
		AlarmVolume: 90,
		Alarms: [2]Alarm{
			{Enabled: false, Time: "07:00", Days: "mon,tue,wed,thu,fri"},
			{Enabled: true, Time: "08:30", Days: "sat,sun"},
		},
		Opt: map[string]int{"touch_brightness": 80, "touch_kelvin": 3750, "sleep_volume": 60},
		Sel: map[string]string{
			"top_tap_on":  "default light",
			"side_tap":    "default light",
			"side_double": "lamp off",
			"side_hold":   "alarm 1 on/off",
		},
	}
	a.lamp = NewLamp(cfg.Lamp, LampState{}, true)
	a.audio = NewAudio(cfg.Audio, 50)
	return a
}

func TestStopCommandClearsRingingAndSuppressesWake(t *testing.T) {
	a := newTestApp(t)
	a.ringing = true
	a.wakeAlarm = 1
	a.command("stop/set", "")
	if a.ringing {
		t.Fatalf("stop/set left ringing=true")
	}
	day := time.Now().UTC().Format("2006-01-02")
	if a.firedRing[1] != day {
		t.Fatalf("stop/set did not suppress today's alarm ring: got %q want %q", a.firedRing[1], day)
	}
}

func TestRingingTapDismissesKeepsLightAndDoubleTapAllOff(t *testing.T) {
	a := newTestApp(t)
	a.lamp.Apply(func(s *LampState) { s.On, s.Mode, s.Kelvin, s.Bri = true, "color_temp", 3750, 0.53 }, 0)
	time.Sleep(50 * time.Millisecond)
	a.ringing = true

	// top_long must NOT dismiss a ringing alarm (purely HA all-house-lights-off)
	a.handleGesture(Gesture{Zone: "top", Kind: "long"})
	if !a.ringing {
		t.Fatalf("top_long dismissed ringing alarm")
	}

	// Single tap dismisses (no snooze) and keeps the 53% light on
	a.handleGesture(Gesture{Zone: "top", Kind: "tap", Count: 1})
	if a.ringing {
		t.Fatalf("single tap did not dismiss alarm")
	}
	st := a.lamp.State()
	if !st.On || st.Bri < 0.50 || st.Bri > 0.56 {
		t.Fatalf("single tap while ringing altered lamp: %+v", st)
	}

	// Double tap on top press while ringing dismisses AND turns lamp off
	a.ringing = true
	a.handleGesture(Gesture{Zone: "top", Kind: "press", Count: 2})
	if a.ringing || a.lamp.State().On {
		t.Fatalf("top double press while ringing left ringing=%v lampOn=%v", a.ringing, a.lamp.State().On)
	}

	// Side triple tap also acts as double-tap off
	a.lamp.Apply(func(s *LampState) { s.On = true }, 0)
	a.ringing = true
	a.handleGesture(Gesture{Zone: "side", Kind: "tap", Count: 3})
	if a.ringing || a.lamp.State().On {
		t.Fatalf("side triple tap while ringing left ringing=%v lampOn=%v", a.ringing, a.lamp.State().On)
	}
}

func TestWakeLeadInSingleTapAndDoubleTap(t *testing.T) {
	// Case A: lamp already lit at 53% before sunrise -> single tap stops wake, suppresses ring, keeps 53%
	a := newTestApp(t)
	a.lamp.Apply(func(s *LampState) { s.On, s.Mode, s.Kelvin, s.Bri = true, "color_temp", 3750, 0.53 }, 0)
	time.Sleep(100 * time.Millisecond)
	a.wakeAlarm = 1
	a.leadActive = true
	a.lamp.Effect("sunrise", 10*time.Minute)
	time.Sleep(50 * time.Millisecond)

	a.handleGesture(Gesture{Zone: "top", Kind: "tap", Count: 1})
	day := time.Now().UTC().Format("2006-01-02")
	if a.wakeActive() {
		t.Fatalf("single tap did not cancel wakeActive")
	}
	if a.firedRing[1] != day {
		t.Fatalf("single tap during sunrise did not suppress today's ring: %q", a.firedRing[1])
	}
	st := a.lamp.State()
	if !st.On || st.Effect != "" || st.Bri < 0.50 || st.Bri > 0.56 {
		t.Fatalf("held lamp not preserved on single tap: %+v", st)
	}

	// Case B: sunrise from dark -> single tap stops wake, suppresses ring, turns on default light (80%)
	b := newTestApp(t)
	b.wakeAlarm = 1
	b.leadActive = true
	b.lamp.Effect("sunrise", 10*time.Minute)
	time.Sleep(50 * time.Millisecond)

	b.handleGesture(Gesture{Zone: "side", Kind: "tap", Count: 1})
	if b.wakeActive() || b.firedRing[1] != day {
		t.Fatalf("side tap during sunrise failed: wakeActive=%v firedRing=%q", b.wakeActive(), b.firedRing[1])
	}
	st = b.lamp.State()
	if !st.On || st.Effect != "" || st.Bri < 0.79 || st.Kelvin != 3750 {
		t.Fatalf("sunrise from dark did not switch to default light: %+v", st)
	}

	// Case C: double tap during sunrise -> stops wake, suppresses ring, lamp OFF
	c := newTestApp(t)
	c.wakeAlarm = 1
	c.leadActive = true
	c.lamp.Effect("sunrise", 10*time.Minute)
	time.Sleep(50 * time.Millisecond)

	c.handleGesture(Gesture{Zone: "top", Kind: "press", Count: 2})
	if c.wakeActive() || c.firedRing[1] != day || c.lamp.State().On {
		t.Fatalf("double tap during sunrise failed: wakeActive=%v firedRing=%q lampOn=%v", c.wakeActive(), c.firedRing[1], c.lamp.State().On)
	}
}

func TestTopLongDoesNotStartSleepAndSideTripleTurnsOff(t *testing.T) {
	a := newTestApp(t)
	a.handleGesture(Gesture{Zone: "top", Kind: "long"})
	if a.programme() != "idle" || a.lamp.State().On {
		t.Fatalf("top_long started local programme=%q lampOn=%v", a.programme(), a.lamp.State().On)
	}
	a.lamp.Apply(func(s *LampState) { s.On = true }, 0)
	a.handleGesture(Gesture{Zone: "side", Kind: "tap", Count: 3})
	if a.lamp.State().On {
		t.Fatalf("side_tap_3 did not turn lamp off")
	}
}

func TestAudioSetOwnDoesNotBlockPlaying(t *testing.T) {
	cfg := defaultAudioConfig()
	cfg.VolumeCmd = []string{"sleep", "0.3"}
	au := NewAudio(cfg, 50)
	au.mu.Lock()
	au.playing = "test.mp3"
	au.cur = 40
	au.mu.Unlock()

	done := make(chan struct{})
	go func() {
		au.SetOwn("test.mp3", 39)
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	t0 := time.Now()
	p := au.Playing()
	dt := time.Since(t0)
	if p != "test.mp3" || dt > 50*time.Millisecond {
		t.Fatalf("Playing() blocked during SetOwn: p=%q dt=%v", p, dt)
	}
	<-done
}
