package main

import (
	"path/filepath"
	"testing"
)

// The fired marks survive a restart (a new App reading the same state directory).
func TestFiredMarksPersist(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{StateFile: filepath.Join(dir, "aurad-state.json")}
	a := &App{cfg: cfg}
	a.firedSun[1], a.firedRing[1] = "2026-12-19", "2026-12-19"
	a.saveFired()
	b := &App{cfg: cfg}
	b.loadFired()
	if b.firedSun[1] != "2026-12-19" || b.firedRing[1] != "2026-12-19" || b.firedRing[0] != "" {
		t.Fatalf("marks not restored: %+v %+v", b.firedSun, b.firedRing)
	}
}
