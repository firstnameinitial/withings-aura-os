package main

// AirPlay: shairport-sync (classic AirPlay, started by /etc/init.d/S62airplay) plays straight into the shared
// speaker (dmix) with its own software volume, so the HA speaker volume (codec DAC) stays the master level.
// Its play hooks tell aurad when a stream starts and ends (debug API, 127.0.0.1): the microphone pauses as it does
// for the Aura's own sounds, and the HA speaker shows "AirPlay" as playing. Stop from HA ends the AirPlay session.
// AirPlay takes the speaker over from the Aura's background sounds (wake lead-in, sleep/nap sound, preview): they
// stop when a stream starts (the light programme goes on), because their own volume drives the codec DAC and would
// set the music's level too. A ringing alarm is left alone. While AirPlay plays, the wake lead-in sound does not start.

import (
	"os"
	"os/exec"
	"sync"
	"time"
)

var airplay struct {
	mu sync.Mutex
	on bool
	at time.Time
}

// The play hook leaves this flag while a stream plays, so a restarted aurad picks the state up again.
const airplayFlag = "/run/airplay/active" // /run/airplay is owned by the unprivileged airplay user

func init() {
	if _, err := os.Stat(airplayFlag); err == nil {
		airplay.on, airplay.at = true, time.Now()
	}
}

func airplayActive() bool {
	airplay.mu.Lock()
	defer airplay.mu.Unlock()
	return airplay.on
}

func airplaySince() time.Time {
	airplay.mu.Lock()
	defer airplay.mu.Unlock()
	return airplay.at
}

// airplayStop ends the running AirPlay session by restarting the receiver (it has no remote-control interface here).
func airplayStop() {
	if !airplayActive() {
		return
	}
	logf("airplay: stop requested, restarting receiver")
	os.Remove(airplayFlag)
	go exec.Command("/etc/init.d/S62airplay", "restart").Run()
	airplay.mu.Lock()
	airplay.on = false
	airplay.mu.Unlock()
}

func (a *App) airplayCommand(sub, payload string) bool {
	if sub != "airplay/set" {
		return false
	}
	airplay.mu.Lock()
	switch payload {
	case "start":
		airplay.on, airplay.at = true, time.Now()
	case "stop":
		airplay.on = false
	}
	on := airplay.on
	airplay.mu.Unlock()
	logf("airplay: %s", payload)
	if on {
		a.mu.Lock()
		ringing := a.ringing
		a.mu.Unlock()
		if p := a.audio.Playing(); p != "" && !ringing {
			logf("airplay: stopping the Aura's own sound %s", p)
			a.previewToken(false)
			a.previewToken(true)
			a.cancelLeadIn()
			a.cancelWindDown()
			a.pub("preview_sound/state", "stop", true)
			a.audio.Stop()
		}
	}
	if on {
		if a.disp != nil {
			a.flash([4]byte{'A', 'I', 'r', 'P'}, 0.5)
		}
		a.pub("airplay/state", "ON", true)
	} else {
		a.pub("airplay/state", "OFF", true)
	}
	return true
}
