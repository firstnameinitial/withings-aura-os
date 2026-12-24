package main

// Home Assistant MQTT discovery (single device payload).

import "fmt"

func (a *App) publishDiscovery() {
	p := a.cfg.Prefix
	id := a.cfg.DeviceID
	t := func(s string) string { return p + "/" + s }
	cmps := map[string]any{}
	add := func(key, platform string, m map[string]any) {
		if m == nil { // tells Home Assistant to drop an entity an older version announced
			cmps[key] = map[string]any{"p": platform}
			return
		}
		m["p"] = platform
		m["unique_id"] = id + "_" + key
		cmps[key] = m
	}
	add("lamp", "light", map[string]any{
		"name": "Lamp", "schema": "json", "command_topic": t("lamp/set"), "state_topic": t("lamp/state"),
		"brightness": true, "supported_color_modes": []string{"color_temp", "rgbw"},
		"color_temp_kelvin": true, "min_kelvin": 1000, "max_kelvin": 6500,
		"effect": true, "effect_list": []string{"none", "sunrise", "sunrise_oem", "sunset", "reading"},
	})
	add("reading_light", "light", map[string]any{
		"name": "Reading light", "schema": "json", "command_topic": t("reading_light/set"), "state_topic": t("reading_light/state"),
		"brightness": true, "supported_color_modes": []string{"color_temp", "rgbw"},
		"color_temp_kelvin": true, "min_kelvin": 1000, "max_kelvin": 6500, "icon": "mdi:book-open-variant",
	})
	num := func(key, name, unit string, min, max int, icon string) {
		step := 1
		if unit == "K" {
			step = 50
		}
		add(key, "number", map[string]any{"name": name, "command_topic": t(key + "/set"), "state_topic": t(key + "/state"),
			"min": min, "max": max, "step": step, "mode": "slider", "unit_of_measurement": unit, "icon": icon, "entity_category": "config"})
	}
	add("volume", "number", map[string]any{"name": "Volume", "command_topic": t("volume/set"), "state_topic": t("volume/state"),
		"min": 0, "max": 100, "step": 1, "icon": "mdi:volume-high"})
	num("alarm_volume", "Alarm volume", "%", 0, 100, "mdi:volume-high")
	num("sunrise_minutes", "Sunrise length", "min", 0, 90, "mdi:weather-sunset-up")
	num("effect_minutes", "Sunset length", "min", 1, 90, "mdi:weather-sunset-down")
	add("snooze_minutes", "number", nil) // removed in 0.6.15
	num("sunrise_kelvin", "Sunrise end colour", "K", 1500, 6500, "mdi:thermometer")
	num("sunrise_brightness", "Sunrise peak brightness", "%", 1, 100, "mdi:brightness-7")
	add("night_level", "number", nil)        // replaced by reading_light in 0.6.18
	add("reading_kelvin", "number", nil)     // replaced by reading_light in 0.6.18
	add("reading_brightness", "number", nil) // replaced by reading_light in 0.6.18
	num("clock_level", "Clock brightness (0 = auto)", "%", 0, 100, "mdi:brightness-6")
	sw := func(key, name, icon string) {
		add(key, "switch", map[string]any{"name": name, "command_topic": t(key + "/set"), "state_topic": t(key + "/state"), "icon": icon, "entity_category": "config"})
	}
	sw("clock", "Clock display", "mdi:clock-digital")
	sw("local_touch", "Built-in touch actions", "mdi:gesture-tap")
	btn := func(key, name, icon string) {
		add(key, "button", map[string]any{"name": name, "command_topic": t(key + "/set"), "icon": icon})
	}
	btn("stop", "Stop programme and sound", "mdi:stop")
	btn("sleep", "Sleep now", "mdi:sleep")
	add("snooze", "button", nil) // removed in 0.6.15
	btn("dismiss", "Dismiss alarm", "mdi:alarm-off")
	btn("test_alarm", "Test alarm", "mdi:alarm-check")
	add("play", "text", map[string]any{"name": "Play (file or URL)", "command_topic": t("play/set"), "state_topic": t("playing/state"), "icon": "mdi:play"})
	add("ringing", "binary_sensor", map[string]any{"name": "Alarm ringing", "state_topic": t("alarm/ringing"), "icon": "mdi:alarm-bell"})
	add("illuminance", "sensor", map[string]any{"name": "Illuminance", "state_topic": t("sensor/illuminance"), "device_class": "illuminance", "unit_of_measurement": "lx", "state_class": "measurement"})
	add("temperature", "sensor", map[string]any{"name": "Temperature", "state_topic": t("sensor/temperature"), "device_class": "temperature", "unit_of_measurement": "°C", "state_class": "measurement"})
	add("sound", "sensor", map[string]any{"name": "Sound level", "state_topic": t("sensor/sound"), "unit_of_measurement": "dBFS", "state_class": "measurement", "icon": "mdi:waveform"})
	var types []string
	for _, z := range []string{"top", "side"} {
		for _, k := range []string{"tap", "tap_1", "tap_2", "tap_3", "tap_4", "tap_5", "long", "long_release", "slide_end"} {
			types = append(types, z+"_"+k)
		}
	}
	add("touch", "event", map[string]any{"name": "Touch", "state_topic": t("touch/event"), "event_types": types, "icon": "mdi:gesture-tap"})
	for i := 1; i <= len(a.st.Alarms); i++ {
		b := fmt.Sprintf("alarm/%d/", i)
		k := fmt.Sprintf("alarm%d_", i)
		n := fmt.Sprintf("Alarm %d ", i)
		add(k+"enabled", "switch", map[string]any{"name": n + "enabled", "command_topic": t(b + "enabled/set"), "state_topic": t(b + "enabled/state"), "icon": "mdi:alarm"})
		add(k+"time", "text", map[string]any{"name": n + "time", "command_topic": t(b + "time/set"), "state_topic": t(b + "time/state"), "pattern": "^([01][0-9]|2[0-3]):[0-5][0-9]$", "icon": "mdi:clock-outline"})
		_ = k
	}
	a.discoverExt(add, t)
	a.discoverWithings(add, t)
	a.discoverOccupancy(add, t)
	payload := map[string]any{
		"dev":                map[string]any{"ids": []string{id}, "name": a.cfg.DeviceName, "mf": "Withings (own firmware)", "mdl": "Aura WSD01", "sw": "aurad " + version},
		"o":                  map[string]any{"name": "aurad", "sw": version},
		"availability_topic": t("status"),
		"cmps":               cmps,
	}
	if a.mq != nil {
		b := mustJSON(payload)
		a.mq.Publish("homeassistant/device/"+id+"/config", b, true)
	}
}
