package main

// Display names for the OEM sound programmes. The names are the titles Withings put in the files' own tags
// (and showed in its app); the words in brackets say what the programme sounds like.

import (
	"os"
	"sort"
	"strings"
)

var soundNames = map[string]string{
	"SLEEP_1": "Moonlight Waves (ocean)", "SLEEP_2": "Siren's Whisper (deep drone)", "SLEEP_3": "Celestial Piano", "SLEEP_4": "Cloud Flakes (singing bowls)",
	"NAP_1": "Celestial Piano", "NAP_2": "Cotton Cloud (soft bells)", "NAP_3": "Deep Smile (ambient)", "NAP_4": "Sacred Forest (night forest)",
	"WAKEUP_1": "Cloud Flakes (rising bells)", "WAKEUP_2": "Desert Wave (ambient)", "WAKEUP_3": "Moss Forest (forest morning)", "WAKEUP_4": "Morning Smile (upbeat)",
	"RETAIL_1": "Shop demo",
}

var kindNames = [][2]string{{"SLEEP_", "Sleep"}, {"NAP_", "Nap"}, {"WAKEUP_", "Wake"}, {"RETAIL_", "Other"}}

func soundLabel(folder string) string {
	if n, ok := soundNames[folder]; ok {
		return n
	}
	return folder
}

// soundFolder turns a label (or a folder name) back into the folder. prefix narrows it to one kind, "" = any.
// "Sleep: Moonlight Waves (ocean)" style labels from the audition list are accepted too.
func soundFolder(s, prefix string) string {
	for _, k := range kindNames {
		if strings.HasPrefix(s, k[1]+": ") {
			s, prefix = strings.TrimPrefix(s, k[1]+": "), k[0]
		}
	}
	for f, n := range soundNames {
		if n == s && strings.HasPrefix(f, prefix) {
			return f
		}
	}
	return s
}

// soundDirs lists the programme folders that actually hold audio.
func (a *App) soundDirs(prefix string) []string {
	var out []string
	es, _ := os.ReadDir(a.cfg.SoundsDir)
	for _, e := range es {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		if m, _ := os.ReadDir(a.cfg.SoundsDir + "/" + e.Name()); len(m) == 0 {
			continue
		}
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

func soundPrefixOf(key string) string {
	switch {
	case strings.HasPrefix(key, "sleep"):
		return "SLEEP_"
	case strings.HasPrefix(key, "nap"):
		return "NAP_"
	case strings.HasPrefix(key, "alarm"):
		return "WAKEUP_"
	}
	return ""
}

// A programme folder holds one to three parts:
//
//	sleep:  1 part  (20 min, fades out)
//	wake:   part 1 = quiet lead-in that rises from silence (made to run with the sunrise), part 2 = the alarm loop
//	nap:    part 1 = fall asleep, part 2 = lead-in (3 min 20 s, starts silent), part 3 = the alarm loop
func (a *App) soundParts(folder string) []string {
	dir := a.cfg.SoundsDir + "/" + folder
	es, _ := os.ReadDir(dir)
	var out []string
	for _, e := range es {
		if strings.HasSuffix(e.Name(), ".mp3") {
			out = append(out, dir+"/"+e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func (a *App) firstPart(folder string) string {
	if p := a.soundParts(folder); len(p) > 0 {
		return p[0]
	}
	return ""
}

// listenPart is the part to play when a programme is just listened to.
func (a *App) listenPart(folder string) string {
	if strings.HasPrefix(folder, "WAKEUP_") {
		return a.alarmPart(folder)
	}
	return a.firstPart(folder)
}

func (a *App) alarmPart(folder string) string {
	if p := a.soundParts(folder); len(p) > 0 {
		return p[len(p)-1]
	}
	return ""
}

// leadIn returns the quiet lead-in part and its length in seconds ("" if the programme has none).
func (a *App) leadIn(folder string) (string, int) {
	p := a.soundParts(folder)
	switch {
	case strings.HasPrefix(folder, "WAKEUP_") && len(p) >= 2:
		if folder == "WAKEUP_4" {
			return p[0], 906
		}
		return p[0], 960
	case strings.HasPrefix(folder, "NAP_") && len(p) >= 3:
		return p[1], 200
	}
	return "", 0
}

// selFolder is the folder chosen in a sound setting ("" = off).
func (a *App) selFolder(key string) string {
	s := a.sel(key)
	if s == "" || s == "off" || s == "none" {
		return ""
	}
	return soundFolder(s, soundPrefixOf(key))
}
