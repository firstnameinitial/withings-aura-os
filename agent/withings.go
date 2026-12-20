package main

// Withings upload: the original Withings daemons run in a sandbox (see legacy/ in the project). aurad only starts and
// stops them and reports what they are doing. The switch is remembered (opt "withings"): on means also started at boot.

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	withingsScript = "/data/legacy/legacy.sh"
	withingsRoot   = "/media/legacy/root"
)

func withingsRunning() bool {
	b, err := os.ReadFile("/run/legacy/logevent.pid")
	if err != nil {
		return false
	}
	_, err = os.Stat("/proc/" + strings.TrimSpace(string(b)))
	return err == nil
}

func withingsConf(key string) string {
	b, _ := os.ReadFile(withingsRoot + "/etc/config/" + key)
	s := strings.TrimRight(string(b), "\x00\n")
	if i := strings.IndexByte(s, ':'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// withingsQueue counts the readings waiting to be sent, per kind (12 = temperature, 56 = light).
func withingsQueue() (temp, light, other int, ok bool) {
	out, err := exec.Command("chroot", withingsRoot, "/usr/bin/sqlite3", "/etc/userfs/measure.db",
		"select type,count(*) from (select type from measure union all select type from rawMeasure) group by type; select 'pad',count(*) from vasistas_v2;").Output()
	if err != nil {
		return
	}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(l, "|")
		if len(f) != 2 {
			continue
		}
		n, _ := strconv.Atoi(f[1])
		switch f[0] {
		case "12":
			temp = n
		case "56":
			light = n
		default:
			other += n
		}
	}
	return temp, light, other, true
}

func (a *App) withingsCommand(payload string) {
	if _, err := os.Stat(withingsScript); err != nil {
		a.pub("withings/status", "not installed", true)
		return
	}
	verb, on := "stop", 0
	if payload == "ON" {
		verb, on = "start", 1
		a.pub("withings/status", "starting", true)
	}
	a.mu.Lock()
	if a.st.Opt == nil {
		a.st.Opt = map[string]int{}
	}
	a.st.Opt["withings"] = on
	a.save()
	a.mu.Unlock()
	go func() {
		if out, err := exec.Command("sh", withingsScript, verb).CombinedOutput(); err != nil {
			logf("withings %s: %v: %s", verb, err, lastLine(string(out)))
		}
		a.withingsPublish()
	}()
}

func lastLine(s string) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	return l[len(l)-1]
}

func (a *App) withingsPublish() {
	run := withingsRunning()
	a.pub("withings/state", onoff(run), true)
	status := "off"
	if run {
		status = "running, sending room data"
		// runtime/ws_paired=0 does NOT mean "no account"; acceptance is judged by the queue emptying.
	}
	a.pub("withings/status", status, true)
	if !run {
		return
	}
	t, l, o, ok := withingsQueue()
	if !ok {
		return
	}
	n := t + l + o
	a.pub("withings/queue", strconv.Itoa(n), true)
	a.pub("withings/detail", fmt.Sprintf(`{"temperature_readings_waiting":%d,"light_readings_waiting":%d,"other_waiting":%d,"sends":"room temperature and room light; no sleep data without the pad; sound level is not sent","schedule":"first send 10 minutes after start, then about every 3 hours"}`, t, l, o), true)
	a.mu.Lock()
	sent := a.wQueue > 0 && n < a.wQueue
	a.wQueue = n
	a.mu.Unlock()
	if sent { // the queue shrank: the server accepted a batch
		a.pub("withings/last_upload", time.Now().UTC().Format(time.RFC3339), true)
	}
}

func (a *App) withingsLoop() {
	a.mu.Lock()
	boot := a.st.Opt["withings"] == 1
	a.mu.Unlock()
	if boot && !withingsRunning() {
		time.Sleep(time.Minute) // let WiFi and the clock settle first
		a.withingsCommand("ON")
	}
	for {
		a.withingsPublish()
		time.Sleep(time.Minute)
	}
}

func (a *App) discoverWithings(add func(key, platform string, m map[string]any), t func(string) string) {
	add("withings", "switch", map[string]any{"name": "Withings upload", "command_topic": t("withings/set"), "state_topic": t("withings/state"), "icon": "mdi:cloud-upload"})
	add("withings_status", "sensor", map[string]any{"name": "Withings upload status", "state_topic": t("withings/status"), "icon": "mdi:cloud-check-outline"})
	add("withings_queue", "sensor", map[string]any{"name": "Withings readings waiting", "state_topic": t("withings/queue"), "json_attributes_topic": t("withings/detail"),
		"state_class": "measurement", "icon": "mdi:tray-full"})
	add("withings_last_upload", "sensor", map[string]any{"name": "Withings last upload", "state_topic": t("withings/last_upload"), "device_class": "timestamp", "icon": "mdi:cloud-upload-outline"})
}
