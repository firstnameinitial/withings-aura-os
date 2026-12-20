package main

// The "already fired today" marks for each alarm's wake light and ring, persisted on /data so that restarting
// aurad does not start a wake light or ring an alarm a second time inside the ring window.

import (
	"encoding/json"
	"os"
	"path/filepath"
)

type firedMarks struct {
	Sun  [2]string `json:"sun"`
	Ring [2]string `json:"ring"`
}

func (a *App) firedFile() string {
	if a.cfg.StateFile == "" || a.dry {
		return ""
	}
	return filepath.Join(filepath.Dir(a.cfg.StateFile), "aurad-fired.json")
}

// loadFired restores the marks at start (caller holds mu or runs before the loops start).
func (a *App) loadFired() {
	f := a.firedFile()
	if f == "" {
		return
	}
	var m firedMarks
	if b, err := os.ReadFile(f); err == nil && json.Unmarshal(b, &m) == nil {
		a.firedSun, a.firedRing = m.Sun, m.Ring
	}
}

// saveFired writes the marks at once (caller holds mu; a few bytes, at most a few times a day).
func (a *App) saveFired() {
	f := a.firedFile()
	if f == "" {
		return
	}
	b, _ := json.Marshal(firedMarks{a.firedSun, a.firedRing})
	if os.WriteFile(f+".tmp", b, 0600) == nil {
		os.Rename(f+".tmp", f)
	}
}
