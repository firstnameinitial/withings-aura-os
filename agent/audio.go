package main

// Audio: plays files or HTTP streams through mpg123/aplay and sets the codec volume.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type AudioConfig struct {
	// Shell commands; "$1" is the file or URL. MP3 is decoded by mpg123 and handed to aplay,
	// because mpg123 cannot open the shared (dmix) device itself on this codec.
	Mp3Cmd    string   `json:"mp3_cmd"`
	WavCmd    string   `json:"wav_cmd"`
	DirCmd    string   `json:"dir_cmd"`    // a folder of MP3 parts, played in name order
	VolumeCmd []string `json:"volume_cmd"` // %s is replaced by the level in dB
	MinDB     float64  `json:"min_db"`     // level at volume 1
	MaxDB     float64  `json:"max_db"`     // level at volume 100
}

func defaultAudioConfig() AudioConfig {
	return AudioConfig{
		Mp3Cmd:    `mpg123 -q -k "${2:-0}" -s --stereo -e s16 -r 44100 "$1" | aplay -q -t raw -f S16_LE -r 44100 -c 2`,
		WavCmd:    `aplay -q "$1"`,
		DirCmd:    `cat "$1"/*.mp3 | mpg123 -q -s --stereo -e s16 -r 44100 - | aplay -q -t raw -f S16_LE -r 44100 -c 2`,
		VolumeCmd: []string{"amixer", "-q", "-c", "0", "sset", "DAC", "--", "%sdB"},
		MinDB:     -50, MaxDB: -4}
}

type Audio struct {
	cfg      AudioConfig
	mu       sync.Mutex
	hwMu     sync.Mutex // serialises amixer calls without holding mu (never lock hwMu inside mu)
	vol      int        // the speaker volume, for anything played without its own volume
	cur      int        // the volume of the sound playing now, -1 = the speaker volume
	cancel   context.CancelFunc
	playing  string
	OnChange func(playing string, vol int)
}

func NewAudio(cfg AudioConfig, vol int) *Audio { return &Audio{cfg: cfg, vol: vol, cur: -1} }

func (a *Audio) notify() {
	if a.OnChange != nil {
		go a.OnChange(a.playing, a.eff())
	}
}

// eff is the volume you hear now: the sound's own volume while one with its own is playing, else the speaker volume.
func (a *Audio) eff() int {
	if a.cur >= 0 && a.playing != "" {
		return a.cur
	}
	return a.vol
}

func (a *Audio) Volume() int { a.mu.Lock(); defer a.mu.Unlock(); return a.eff() }

// SetOwn changes the own volume of the sound now playing (for fades tied to the light); no effect if src is not playing.
func (a *Audio) SetOwn(src string, v int) {
	if v < 1 {
		v = 1
	}
	if v > 100 {
		v = 100
	}
	a.mu.Lock()
	if a.playing != src || a.cur == v {
		a.mu.Unlock()
		return
	}
	a.cur = v
	a.notify()
	a.mu.Unlock()
	a.hwMu.Lock()
	defer a.hwMu.Unlock()
	a.mu.Lock()
	ok := a.playing == src && a.cur == v
	a.mu.Unlock()
	if ok {
		a.setHWLocked(v)
	}
}

// SpeakerVolume is the speaker's own setting, never a playing sound's own volume
func (a *Audio) SpeakerVolume() int { a.mu.Lock(); defer a.mu.Unlock(); return a.vol }

// endOwn clears the per-sound volume and returns the speaker volume to restore (-1 if none). Caller holds mu.
func (a *Audio) endOwn() int {
	if a.cur >= 0 {
		a.cur = -1
		return a.vol
	}
	return -1
}

// restoreHW applies a deferred speaker volume from endOwn without holding mu.
func (a *Audio) restoreHW(vol int) {
	if vol < 0 {
		return
	}
	a.hwMu.Lock()
	defer a.hwMu.Unlock()
	a.mu.Lock()
	ok := a.cur < 0 && a.vol == vol
	a.mu.Unlock()
	if ok {
		a.setHWLocked(vol)
	}
}

func (a *Audio) setHW(v int) {
	a.hwMu.Lock()
	defer a.hwMu.Unlock()
	a.setHWLocked(v)
}

func (a *Audio) setHWLocked(v int) {
	if len(a.cfg.VolumeCmd) == 0 {
		return
	}
	db := -63.5 // mute
	if v > 0 {
		db = a.cfg.MinDB + (a.cfg.MaxDB-a.cfg.MinDB)*float64(v)/100
	}
	args := make([]string, len(a.cfg.VolumeCmd))
	for i, s := range a.cfg.VolumeCmd {
		if strings.Contains(s, "%s") {
			s = fmt.Sprintf(s, strconv.FormatFloat(db, 'f', 1, 64))
		}
		args[i] = s
	}
	if err := exec.Command(args[0], args[1:]...).Run(); err != nil {
		logf("audio: volume: %v", err)
	}
}

func (a *Audio) SetVolume(v int) {
	if v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	a.mu.Lock()
	if a.cur >= 0 && a.playing != "" {
		a.cur = v // changes only the sound playing now
	} else {
		a.vol = v
	}
	a.notify()
	a.mu.Unlock()
	a.setHW(v)
}

func (a *Audio) Playing() string { a.mu.Lock(); defer a.mu.Unlock(); return a.playing }

func (a *Audio) Stop() {
	a.mu.Lock()
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
	restore := -1
	if a.playing != "" {
		a.playing = ""
		restore = a.endOwn()
		a.notify()
	}
	a.mu.Unlock()
	a.restoreHW(restore)
}

// Play starts src (file path or http URL). loop repeats it; fadeIn ramps the volume up.
func (a *Audio) Play(src string, loop bool, fadeIn time.Duration) { a.PlayFrom(src, loop, fadeIn, 0) }

// PlayFrom is Play starting skip into the file (MP3 files only).
func (a *Audio) PlayFrom(src string, loop bool, fadeIn, skip time.Duration) {
	a.PlayAt(src, loop, fadeIn, skip, -1)
}

// PlayAt plays at its own volume vol (0-100), leaving the speaker volume as it is; -1 = the speaker volume.
func (a *Audio) PlayAt(src string, loop bool, fadeIn, skip time.Duration, vol int) {
	frames := strconv.Itoa(int(skip.Seconds() * 44100 / 1152))
	a.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	a.mu.Lock()
	a.cancel, a.playing = cancel, src
	if vol > 100 {
		vol = 100
	}
	a.cur = vol
	target := a.eff()
	a.notify()
	a.mu.Unlock()
	if fadeIn > 0 {
		go func() {
			// by the clock: each codec call takes ~0.2 s here, so counted steps would stretch the fade
			t0 := time.Now()
			for {
				if ctx.Err() != nil {
					return
				}
				f := float64(time.Since(t0)) / float64(fadeIn)
				if f >= 1 {
					a.setHW(target)
					return
				}
				a.setHW(int(float64(target) * f))
				time.Sleep(50 * time.Millisecond)
			}
		}()
	} else {
		a.setHW(target)
	}
	go func() {
		defer func() {
			restore := -1
			a.mu.Lock()
			if a.playing == src && ctx.Err() == nil {
				a.playing, a.cancel = "", nil
				restore = a.endOwn()
				a.notify()
			}
			a.mu.Unlock()
			a.restoreHW(restore)
		}()
		for {
			tmpl := a.cfg.Mp3Cmd
			if strings.HasSuffix(strings.ToLower(src), ".wav") {
				tmpl = a.cfg.WavCmd
			} else if fi, err := os.Stat(src); err == nil && fi.IsDir() {
				tmpl = a.cfg.DirCmd
			}
			t0 := time.Now()
			cmd := exec.CommandContext(ctx, "sh", "-c", tmpl, "sh", src, frames)
			frames = "0" // a repeat starts at the beginning
			// own process group, so stopping kills the decoder and the player together
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
			err := cmd.Run()
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				logf("audio: %s: %v", src, err)
			}
			if !loop {
				return
			}
			if time.Since(t0) < 2*time.Second { // do not spin on a broken source
				time.Sleep(5 * time.Second)
			}
		}
	}()
}
