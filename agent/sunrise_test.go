package main

import (
	"testing"
	"time"
)

// A wake light started while the lamp is lit keeps that light, then hands over to the brighter wake curve.
func TestSunriseKeepsLitLamp(t *testing.T) {
	cfg := defaultConfig().Lamp
	l := NewLamp(cfg, LampState{}, true)
	l.Apply(func(s *LampState) { s.On, s.Mode, s.Kelvin, s.Bri = true, "color_temp", 3750, 0.8 }, 0)
	time.Sleep(300 * time.Millisecond)
	l.mu.Lock()
	lit := l.cur
	l.mu.Unlock()
	if level(lit) <= 0 {
		t.Fatalf("lamp not lit: %v", lit)
	}
	l.Effect("sunrise", 4*time.Second)
	min := 1e9
	for i := 0; i < 18; i++ { // until 3.6 s of 4 s
		time.Sleep(200 * time.Millisecond)
		l.mu.Lock()
		c := l.cur
		l.mu.Unlock()
		if level(c) < min {
			min = level(c)
		}
	}
	if min < 0.98*level(lit) {
		t.Fatalf("went darker during the wake light: min %.4f, lit %.4f", min, level(lit))
	}
	time.Sleep(800 * time.Millisecond)
	st := l.State()
	l.mu.Lock()
	end := l.cur
	l.mu.Unlock()
	t.Logf("lit %.4f  min %.4f  end %.4f  state %+v", level(lit), min, level(end), st)
	if level(end) < level(lit) {
		t.Fatalf("end darker than the held light")
	}
}

// From off, the wake light still starts dark (unchanged).
func TestSunriseFromOffStartsDark(t *testing.T) {
	l := NewLamp(defaultConfig().Lamp, LampState{}, true)
	l.Effect("sunrise", 10*time.Second)
	time.Sleep(500 * time.Millisecond)
	l.mu.Lock()
	c := l.cur
	l.mu.Unlock()
	if level(c) > 0.01 {
		t.Fatalf("from off it should start near dark, got %.4f", level(c))
	}
}
