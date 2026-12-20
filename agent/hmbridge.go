package main

// Health Mate bridge: the Withings app controls the Aura through the Withings cloud.
// Stock xmppd (cloud chat link) and wppBridged run in the legacy chroot; wppBridged hands each app message to
// /tmp/wpp_datagram.sock, which the stock wppd/timed used to serve. aurad serves that socket instead and
// translates the WPP commands to its own alarms and programmes, so aurad stays the only source of truth.
// aurad never serves /tmp/wpp_stream.sock, so wppBridged's LAN port (TCP 7685) relays nothing.

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	hmRoot   = "/media/legacy/root"
	hmSock   = hmRoot + "/tmp/wpp_datagram.sock"
	hmBoard  = hmRoot + "/etc/config/board/"
	hmMaxAlm = 2 // aurad has two alarms; GET_NB_MAX_ALARM tells the app so
)

// WPP command ids (appendix A of the spec) and argument types (appendix B).
const (
	wCmdError          = 0x0100
	wProbe             = 0x0101
	wDisconnect        = 0x0110
	wConnectReason     = 0x0111
	wSetupOK           = 0x0113
	wSetAlarm          = 0x0124
	wGetAlarm          = 0x0125
	wUpdateAlarm       = 0x0129
	wGetNbMaxAlarm     = 0x012A
	wTimeSet           = 0x0501
	wStartProgram      = 0x0903
	wStopProgram       = 0x0904
	wSetProgSettings   = 0x0905
	wGetProgSettings   = 0x0906
	wGetStatus         = 0x0907
	wStartPreview      = 0x0908
	wGetProgList       = 0x0909
	wSetClockMode      = 0x090A
	wStopPreview       = 0x090B
	wSetLampStatus     = 0x090D
	wGetLampStatus     = 0x090E
	wSetWsdSettings    = 0x090F
	wGetWsdSettings    = 0x0910
	wPauseProgram      = 0x0911
	wSetResponsive     = 0x0917
	wGetResponsive     = 0x0918
	wGetAlarmEnabled   = 0x091A
	wSetAlarmEnabled   = 0x091B
	wGetAlarmDelay     = 0x091C
	wSendEnvMeasure    = 0x0922
	tNull              = 0x0100
	tProbeReply        = 0x0101
	tCmdError          = 0x0110
	tConnectReason     = 0x0118
	tAlarmID           = 0x0126
	tNbAlarm           = 0x0127
	tUint32            = 0x0206
	tTimeSetReply      = 0x0502
	tAlarm             = 0x0512
	tWsmPrivate        = 0x080B
	tProgramID         = 0x0908
	tProgramInfo       = 0x0909
	tLampState         = 0x090C
	tClockDisplay      = 0x090D
	tStatus            = 0x0907
	tSubstatus         = 0x090F
	tColorRGB          = 0x0914
	tResponsiveMode    = 0x0915
	tProgramSetting    = 0x0916
	tProgramType       = 0x0917
	tReturnCode        = 0x0918
	tAlarmEnabled      = 0x0919
	tSubprogram        = 0x091D
	tWsdProgSettings   = 0x0906
	progNap, progSleep = 2, 3
	progWake           = 4
)

type wTLV struct {
	t uint16
	v []byte
}

func wPacket(cmd uint16, tlvs ...wTLV) []byte {
	var p bytes.Buffer
	for _, t := range tlvs {
		binary.Write(&p, binary.BigEndian, t.t)
		binary.Write(&p, binary.BigEndian, uint16(len(t.v)))
		p.Write(t.v)
	}
	var b bytes.Buffer
	b.WriteByte(1)
	binary.Write(&b, binary.BigEndian, cmd)
	binary.Write(&b, binary.BigEndian, uint16(p.Len()))
	b.Write(p.Bytes())
	// FRAG frame, mode 0: sync 01, single-frame 01, big-endian length
	f := []byte{1, 1, byte(b.Len() >> 8), byte(b.Len())}
	return append(f, b.Bytes()...)
}

func u8(v int) []byte  { return []byte{byte(v)} }
func u16(v int) []byte { return []byte{byte(v >> 8), byte(v)} }
func u32(v uint32) []byte {
	return []byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}
}
func wStr(s string) []byte {
	if len(s) > 64 {
		s = s[:64]
	}
	return append([]byte{byte(len(s))}, s...)
}
func setting(key int, val string) wTLV {
	return wTLV{tProgramSetting, append([]byte{byte(key)}, wStr(val)...)}
}

func wParse(p []byte) (cmd uint16, tlvs []wTLV, ok bool) {
	if len(p) < 5 || p[0] != 1 {
		return 0, nil, false
	}
	cmd = binary.BigEndian.Uint16(p[1:])
	n := int(binary.BigEndian.Uint16(p[3:]))
	if len(p) < 5+n {
		return cmd, nil, false
	}
	b := p[5 : 5+n]
	for len(b) >= 4 {
		t, l := binary.BigEndian.Uint16(b), int(binary.BigEndian.Uint16(b[2:]))
		if len(b) < 4+l {
			return cmd, tlvs, false
		}
		tlvs = append(tlvs, wTLV{t, b[4 : 4+l]})
		b = b[4+l:]
	}
	return cmd, tlvs, true
}

func boardVal(key string) string {
	b, _ := os.ReadFile(hmBoard + key)
	s := strings.TrimSpace(string(b))
	if i := strings.IndexByte(s, ':'); i >= 0 {
		s = s[i+1:]
	}
	return s
}

func init() {
	swDefs = append(swDefs, swDef{"healthmate", "Health Mate app control", "mdi:cellphone-link", true})
}

// hmLoop keeps the socket served while the legacy chroot is up (its /tmp is a tmpfs that comes and goes).
func (a *App) hmLoop() {
	for {
		if a.opt("healthmate") == 1 && withingsRunning() {
			if _, err := os.Stat(hmRoot + "/tmp/resolv.conf"); err == nil {
				a.hmServe()
			}
		}
		time.Sleep(10 * time.Second)
	}
}

const legacyGID = 1100 // group of the unprivileged Withings daemons in the legacy chroot

func (a *App) hmServe() {
	os.Remove(hmSock) // a stale socket from the stock wppd or an earlier run
	l, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: hmSock, Net: "unixpacket"})
	if err != nil {
		logf("healthmate: listen: %v", err)
		return
	}
	// the Withings daemons run as uid/gid 1100 (legacy.sh LEGACY_UID/GID): let that group connect
	os.Chown(hmSock, 0, legacyGID)
	os.Chmod(hmSock, 0660)
	logf("healthmate: serving %s", hmSock)
	fi, _ := os.Stat(hmSock)
	done := make(chan struct{})
	go func() { // close when the chroot's /tmp goes away or the bridge is switched off
		for {
			time.Sleep(10 * time.Second)
			cur, err := os.Stat(hmSock)
			if err != nil || !os.SameFile(fi, cur) || a.opt("healthmate") != 1 || !withingsRunning() {
				l.Close()
				close(done)
				return
			}
		}
	}()
	for {
		c, err := l.AcceptUnix()
		if err != nil {
			break
		}
		go a.hmConn(c)
	}
	<-done
	logf("healthmate: stopped serving")
}

func (a *App) hmConn(c *net.UnixConn) {
	defer c.Close()
	buf := make([]byte, 2048)
	for {
		n, err := c.Read(buf)
		if err != nil || n == 0 {
			return
		}
		d := buf[:n]
		if n == 18 && bytes.HasPrefix(d, []byte("OO:")) { // peer id written once per XMPP peer
			continue
		}
		for len(d) >= 4 && d[0] == 1 && d[1] == 1 {
			l := int(binary.BigEndian.Uint16(d[2:]))
			if len(d) < 4+l {
				break
			}
			for _, out := range a.hmHandle(d[4 : 4+l]) {
				if _, err := c.Write(out); err != nil {
					return
				}
			}
			d = d[4+l:]
		}
	}
}

func wErr(cmd uint16, code int32) [][]byte {
	v := append(u16(int(cmd)), u32(uint32(code))...)
	return [][]byte{wPacket(wCmdError, wTLV{tCmdError, v})}
}

func (a *App) hmHandle(p []byte) [][]byte {
	cmd, tl, ok := wParse(p)
	if cmd != wGetStatus && cmd != wStopPreview {
		hx := hex.EncodeToString(p)
		if len(hx) > 240 {
			hx = hx[:240] + "..."
		}
		logf("healthmate: cmd 0x%04X (%d bytes) %s", cmd, len(p), hx)
	}
	if !ok {
		return wErr(cmd, -4)
	}
	one := func(t ...wTLV) [][]byte { return [][]byte{wPacket(cmd, t...)} }
	switch cmd {
	case wProbe:
		mfg, _ := strconv.Atoi(boardVal("mfgid"))
		var v []byte
		v = append(v, u16(0)...)
		v = append(v, u16(0)...)
		v = append(v, wStr("WSD")...)
		v = append(v, wStr(boardVal("mac_addr"))...)
		// the secret goes only to accounts xmppd's roster authorises, as on stock; the LAN path is not served
		v = append(v, wStr(boardVal("secret"))...)
		v = append(v, u32(12)...)
		v = append(v, wStr(fmt.Sprintf("%X", mfg))...)
		v = append(v, u32(0xFFFFFFFF)...)
		v = append(v, u32(1301)...)
		v = append(v, u32(0xFFFFFFFF)...)
		return one(wTLV{tProbeReply, v})
	case wConnectReason:
		return one(wTLV{tConnectReason, u16(0)})
	case wDisconnect, wSetupOK, wSetClockMode, wSendEnvMeasure, wSetResponsive:
		return one()
	case wTimeSet:
		return one(wTLV{tTimeSetReply, u32(0)})
	case wGetStatus:
		st, sub := a.hmStatus()
		return one(wTLV{tStatus, u8(st)}, wTLV{tSubstatus, u8(sub)}, wTLV{tSubprogram, u32(0)})
	case wGetNbMaxAlarm:
		return one(wTLV{tNbAlarm, u8(hmMaxAlm)})
	case wGetAlarmEnabled:
		return one(wTLV{tAlarmEnabled, u8(a.hmMaster())})
	case wSetAlarmEnabled:
		for _, t := range tl {
			if t.t == tAlarmEnabled && len(t.v) == 1 {
				a.hmSetMaster(int(t.v[0]))
				return one()
			}
		}
		return wErr(cmd, -4)
	case wGetAlarmDelay:
		s := uint32(0)
		if t, ok := a.nextAlarm(time.Now().In(a.loc)); ok {
			s = uint32(time.Until(t).Seconds())
		}
		return one(wTLV{tUint32, u32(s)})
	case wGetAlarm:
		a.hmResetIDs()
		return one(a.hmAlarmTLVs()...)
	case wSetAlarm:
		return one(wTLV{tReturnCode, u32(a.hmSetAlarms(tl))})
	case wUpdateAlarm:
		return one(wTLV{tReturnCode, u32(a.hmUpdateAlarm(tl))})
	case wGetProgList:
		typ := 0
		for _, t := range tl {
			if t.t == tProgramID && len(t.v) >= 1 {
				typ = int(t.v[0])
			}
		}
		var out [][]byte
		cur := a.hmProgFolder(typ, 1)
		for _, f := range a.soundDirs(hmPrefix(typ)) {
			id := hmFolderID(f)
			if id <= 0 || hmPrefix(typ) == "" {
				continue
			}
			sel := 0
			if f == cur {
				sel = 1
			}
			out = append(out, wPacket(cmd, wTLV{tProgramInfo, []byte{byte(typ), byte(id), byte(sel), 1, 0}}))
		}
		return append(out, wPacket(cmd, wTLV{tNull, nil}))
	case wGetProgSettings:
		prog, sub, legacy := -1, uint32(0), -1
		for _, t := range tl {
			switch {
			case t.t == tProgramType && len(t.v) == 5:
				prog, sub = int(t.v[0]), binary.BigEndian.Uint32(t.v[1:])
			case t.t == tProgramID && len(t.v) == 2:
				legacy = int(t.v[0])
			}
		}
		if prog < 0 && legacy >= 0 {
			v, b, id := a.hmProgValues(legacy, 1)
			return one(wTLV{tWsdProgSettings, []byte{byte(v), byte(b), byte(legacy), byte(id)}})
		}
		if prog == progWake && (sub < 1 || sub > hmMaxAlm) {
			return one() // stock: "current alarm" when none is running -> no settings
		}
		v, b, id := a.hmProgValues(prog, int(sub))
		return one(setting(1, strconv.Itoa(v)), setting(2, strconv.Itoa(b)), setting(3, strconv.Itoa(id)))
	case wSetProgSettings:
		prog, sub := -1, uint32(0)
		for _, t := range tl {
			if t.t == tProgramType && len(t.v) == 5 {
				prog, sub = int(t.v[0]), binary.BigEndian.Uint32(t.v[1:])
				continue
			}
			if t.t == tProgramSetting && prog >= 0 && len(t.v) >= 2 {
				a.hmApplySetting(prog, int(sub), int(t.v[0]), string(t.v[2:2+min(int(t.v[1]), len(t.v)-2)]))
			}
		}
		return one()
	case wStartPreview:
		for _, t := range tl {
			if t.t == tProgramID && len(t.v) == 2 {
				if f := hmPrefix(int(t.v[0])); f != "" {
					a.hmPreviewAt = time.Now()
					a.command("preview_sound/set", fmt.Sprintf("%s%d", f, t.v[1]))
				}
			}
		}
		return one()
	case wStopPreview:
		// the app sends this constantly (every screen change): stop only a preview the app itself started
		if !a.hmPreviewAt.IsZero() && time.Since(a.hmPreviewAt) < 5*time.Minute {
			a.hmPreviewAt = time.Time{}
			a.command("preview_sound/set", "stop")
		}
		return one()
	case wStartProgram:
		for _, t := range tl {
			if t.t == tProgramID && len(t.v) == 2 {
				switch int(t.v[0]) {
				case progSleep:
					a.command("sleep/set", "")
				case progNap:
					a.command("nap/set", "")
				default:
					a.doAction("default light")
				}
			}
		}
		return one()
	case wStopProgram, wPauseProgram:
		a.command("stop/set", "")
		return one()
	case wGetWsdSettings:
		a.mu.Lock()
		on, lvl := a.st.ClockOn, a.st.ClockLevel
		a.mu.Unlock()
		return one(wTLV{tClockDisplay, []byte{b2u(on), byte(lvl)}}, wTLV{tWsmPrivate, u8(0)})
	case wSetWsdSettings:
		for _, t := range tl {
			if t.t == tClockDisplay && len(t.v) == 2 {
				a.command("clock/set", onoff(t.v[0] != 0))
				a.command("clock_level/set", strconv.Itoa(int(t.v[1])))
			}
		}
		return one()
	case wGetLampStatus:
		return one(wTLV{tColorRGB, make([]byte, 6)}, wTLV{tLampState, u8(int(b2u(a.lamp.State().On)))})
	case wSetLampStatus:
		for _, t := range tl {
			if t.t == tLampState && len(t.v) == 1 {
				a.command("lamp/set", fmt.Sprintf(`{"state":"%s"}`, onoff(t.v[0] != 0)))
			}
		}
		return one()
	case wGetResponsive:
		return one(wTLV{tColorRGB, make([]byte, 6)}, wTLV{tResponsiveMode, u8(0)})
	}
	return wErr(cmd, -3) // Wi-Fi, firmware update, reboot, Bluetooth keys, sleep pad: not offered
}

func b2u(b bool) byte {
	if b {
		return 1
	}
	return 0
}

func hmPrefix(prog int) string {
	switch prog {
	case progNap:
		return "NAP_"
	case progSleep:
		return "SLEEP_"
	case progWake:
		return "WAKEUP_"
	}
	return ""
}

func hmFolderID(f string) int {
	i := strings.LastIndexByte(f, '_')
	n, _ := strconv.Atoi(f[i+1:])
	return n
}

// hmProgFolder: the sound folder a programme uses (alarm n for wake-up).
func (a *App) hmProgFolder(prog, alarm int) string {
	switch prog {
	case progNap:
		return a.selFolder("nap_sound")
	case progSleep:
		return a.selFolder("sleep_sound")
	case progWake:
		if alarm < 1 || alarm > hmMaxAlm {
			alarm = 1
		}
		return a.selFolder(fmt.Sprintf("alarm%d_sound", alarm))
	}
	return ""
}

// hmProgValues: volume, brightness and content id as the app shows them. aurad keeps one alarm volume and one
// sunrise brightness for both alarms, and one volume for sleep and nap.
func (a *App) hmProgValues(prog, alarm int) (vol, bri, id int) {
	vol, bri = 100, 100
	switch prog {
	case progNap, progSleep:
		vol, bri = a.opt("sleep_volume"), a.opt("sleep_brightness")
	case progWake:
		a.mu.Lock()
		vol, bri = a.st.AlarmVolume, a.st.SunriseBri
		a.mu.Unlock()
	}
	id = a.hmContentID(prog, alarm)
	return
}

// hmContentID: the app's content id, 0 when aurad uses a sound of another kind (e.g. a sleep sound for an
// alarm), which the app cannot show.
func (a *App) hmContentID(prog, alarm int) int {
	f := a.hmProgFolder(prog, alarm)
	if f == "" || hmPrefix(prog) == "" || !strings.HasPrefix(f, hmPrefix(prog)) {
		return 0
	}
	return hmFolderID(f)
}

func (a *App) hmApplySetting(prog, alarm, key int, val string) {
	n, err := strconv.Atoi(strings.TrimSpace(val))
	logf("healthmate: programme %d/%d setting %d = %q", prog, alarm, key, val)
	if err != nil {
		return
	}
	switch key {
	case 1: // volume
		switch prog {
		case progNap, progSleep:
			a.command("sleep_volume/set", strconv.Itoa(n))
		case progWake:
			a.command("alarm_volume/set", strconv.Itoa(n))
		}
	case 2: // brightness: sunrise peak for alarms, start level for sleep/nap
		switch {
		case n <= 0:
		case prog == progWake:
			a.command("sunrise_brightness/set", strconv.Itoa(n))
		case prog == progSleep || prog == progNap:
			a.command("sleep_brightness/set", strconv.Itoa(n))
		}
	case 3: // content id -> sound folder
		var key string
		switch prog {
		case progNap:
			key = "nap_sound"
		case progSleep:
			key = "sleep_sound"
		case progWake:
			if alarm < 1 || alarm > hmMaxAlm {
				return
			}
			key = fmt.Sprintf("alarm%d_sound", alarm)
		default:
			return
		}
		label := "off"
		if n > 0 {
			f := fmt.Sprintf("%s%d", hmPrefix(prog), n)
			if _, err := os.Stat(a.cfg.SoundsDir + "/" + f); err != nil {
				logf("healthmate: no sound folder %s", f)
				return
			}
			label = soundLabel(f)
		}
		a.command(key+"/set", label)
	case 5: // duration, minutes [inferred unit]
		switch prog {
		case progSleep:
			a.command("effect_minutes/set", strconv.Itoa(n))
		case progNap:
			a.command("nap_minutes/set", strconv.Itoa(n))
		}
	}
}

// ---- alarms ----

var hmDays = [7]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

func daysToMask(days string) byte {
	if days == "" {
		return 0x7F
	}
	var m byte
	for i, d := range hmDays {
		if strings.Contains(days, d) {
			m |= 1 << i
		}
	}
	return m
}

func maskToDays(m byte) string {
	m &= 0x7F
	if m == 0x7F || m == 0 {
		return "daily"
	}
	var out []string
	for i := 1; i <= 7; i++ { // mon..sun order, as aurad writes them
		d := i % 7
		if m&(1<<d) != 0 {
			out = append(out, hmDays[d])
		}
	}
	return strings.Join(out, ",")
}

// hmShown: which aurad alarm slots the app sees. Slots the app deleted stay hidden while they are off.
func (a *App) hmShown() []int {
	a.mu.Lock()
	defer a.mu.Unlock()
	slots, set := a.st.Opt["hm_slots"]
	var out []int
	for i := range a.st.Alarms {
		if a.st.Alarms[i].Enabled || !set || slots&(1<<i) != 0 {
			out = append(out, i)
		}
	}
	return out
}

func (a *App) hmAlarmTLVs() []wTLV {
	var out []wTLV
	a.mu.Lock()
	sun, vol, bri := a.st.SunriseMin, a.st.AlarmVolume, a.st.SunriseBri
	als := a.st.Alarms
	a.mu.Unlock()
	for _, i := range a.hmShown() {
		al := als[i]
		h, m := 7, 0
		if t, err := time.Parse("15:04", al.Time); err == nil {
			h, m = t.Hour(), t.Minute()
		}
		w := daysToMask(al.Days)
		if al.Enabled {
			w |= 0x80
		}
		out = append(out, wTLV{tAlarm, []byte{byte(h), byte(m), w, 0, 0, 0, byte(min(sun, 255))}})
		id := a.hmContentID(progWake, i+1)
		out = append(out, setting(1, strconv.Itoa(vol)), setting(2, strconv.Itoa(bri)), setting(3, strconv.Itoa(id)))
	}
	return out
}

type hmAlarm struct {
	rec  []byte
	sets []wTLV
}

func hmCollect(tl []wTLV) (list []hmAlarm, ok bool) {
	for _, t := range tl {
		switch t.t {
		case tAlarm:
			if len(t.v) != 7 {
				return nil, false
			}
			list = append(list, hmAlarm{rec: t.v})
		case tProgramSetting:
			if len(list) == 0 {
				return nil, false // stock rejects a setting before any alarm
			}
			list[len(list)-1].sets = append(list[len(list)-1].sets, t)
		}
	}
	return list, true
}

// hmApplyAlarm writes one app alarm into aurad slot i (0-based).
func (a *App) hmApplyAlarm(i int, al hmAlarm) {
	r := al.rec
	n := i + 1
	days := maskToDays(r[2])
	if r[3] != 0 { // one-shot date: aurad has no dated alarms, so ring on that weekday
		d := time.Date(2000+int(r[5]), time.Month(r[4]), int(r[3]), 0, 0, 0, 0, a.loc)
		days = hmDays[d.Weekday()]
		logf("healthmate: one-off alarm %s mapped to every %s", d.Format("2006-01-02"), days)
	}
	a.command(fmt.Sprintf("alarm/%d/time/set", n), fmt.Sprintf("%02d:%02d", r[0]%24, r[1]%60))
	a.command(fmt.Sprintf("alarm/%d/days/set", n), days)
	a.hmSyncDaysSel(i)
	if r[6] > 0 {
		a.command("sunrise_minutes/set", strconv.Itoa(int(r[6])))
	}
	for _, s := range al.sets {
		if len(s.v) >= 2 {
			a.hmApplySetting(progWake, n, int(s.v[0]), string(s.v[2:2+min(int(s.v[1]), len(s.v)-2)]))
		}
	}
	a.command(fmt.Sprintf("alarm/%d/enabled/set", n), onoff(r[2]&0x80 != 0))
}

// hmSyncDaysSel keeps the dashboard's day selector in step when the app's days match one of its options.
func (a *App) hmSyncDaysSel(i int) {
	a.mu.Lock()
	cur := a.st.Alarms[i].Days
	a.mu.Unlock()
	for label, d := range dayMap {
		if d == cur {
			a.mu.Lock()
			if a.st.Sel == nil {
				a.st.Sel = map[string]string{}
			}
			a.st.Sel[fmt.Sprintf("alarm%d_days", i+1)] = label
			a.save()
			a.mu.Unlock()
			a.pub(fmt.Sprintf("alarm%d_days/state", i+1), label, true)
			return
		}
	}
}

// hmSetAlarms: SET_ALARM replaces the app's whole list. The app re-sorts its list by time but keeps
// addressing alarms by their first id, so alarms keep their aurad slot:
// an incoming alarm whose time matches a slot goes there, the rest fill the remaining slots in order.
func (a *App) hmSetAlarms(tl []wTLV) uint32 {
	list, ok := hmCollect(tl)
	if !ok {
		return 0xFFFFFFFF
	}
	if len(list) > hmMaxAlm {
		logf("healthmate: %d alarms sent, aurad keeps the first %d", len(list), hmMaxAlm)
		list = list[:hmMaxAlm]
	}
	a.mu.Lock()
	als := a.st.Alarms
	a.mu.Unlock()
	shown := a.hmShown()
	slot := make([]int, len(list))
	taken := map[int]bool{}
	for k := range list {
		slot[k] = -1
		hm := fmt.Sprintf("%02d:%02d", list[k].rec[0]%24, list[k].rec[1]%60)
		for _, i := range shown {
			if !taken[i] && als[i].Time == hm {
				slot[k], taken[i] = i, true
				break
			}
		}
	}
	free := func() int {
		for _, i := range shown { // slots the app knows first, then any
			if !taken[i] {
				return i
			}
		}
		for i := range als {
			if !taken[i] {
				return i
			}
		}
		return -1
	}
	for k := range list {
		if slot[k] < 0 {
			slot[k] = free()
			taken[slot[k]] = true
		}
	}
	// app ids: a matched or reused slot keeps its id; a slot the app did not know gets the next id
	ids := a.hmIDs()
	next := 0
	for _, v := range ids {
		next = max(next, v)
	}
	for k := range list {
		if ids[slot[k]] == 0 {
			next++
			ids[slot[k]] = next
		}
	}
	for i := range ids {
		if !taken[i] {
			ids[i] = 0
		}
	}
	a.hmSaveIDs(ids)
	mask := 0
	for k, al := range list {
		a.hmApplyAlarm(slot[k], al)
		mask |= 1 << slot[k]
	}
	for i := range als { // alarms the app deleted
		if !taken[i] {
			a.command(fmt.Sprintf("alarm/%d/enabled/set", i+1), "OFF")
		}
	}
	a.setOpt("hm_slots", mask)
	return 0
}

// hmUpdateAlarm: ALARM_ID n (the app's id = position in the GET_ALARM list), then one alarm.
func (a *App) hmUpdateAlarm(tl []wTLV) uint32 {
	if len(tl) == 0 || tl[0].t != tAlarmID || len(tl[0].v) != 1 {
		return 0xFFFFFFFF
	}
	list, ok := hmCollect(tl[1:])
	if !ok || len(list) != 1 {
		return 0xFFFFFFFF
	}
	id := int(tl[0].v[0])
	i := -1
	for s, v := range a.hmIDs() {
		if v == id {
			i = s
		}
	}
	if i < 0 { // no mapping yet: the app's id is the position in GET_ALARM's list
		if shown := a.hmShown(); id >= 1 && id <= len(shown) {
			i = shown[id-1]
		}
	}
	if i < 0 || i >= hmMaxAlm {
		return 0xFFFFFFFF
	}
	a.hmApplyAlarm(i, list[0])
	a.mu.Lock()
	if a.st.Opt == nil {
		a.st.Opt = map[string]int{}
	}
	a.st.Opt["hm_slots"] |= 1 << i
	a.save()
	a.mu.Unlock()
	return 0
}

// App alarm ids per aurad slot (0 = the app does not know the slot). The app keeps the id it first saw
// for an alarm even after re-sorting its list.
func (a *App) hmIDs() []int {
	a.mu.Lock()
	defer a.mu.Unlock()
	ids := make([]int, len(a.st.Alarms))
	for i := range ids {
		ids[i] = a.st.Opt[fmt.Sprintf("hm_id%d", i+1)]
	}
	return ids
}

func (a *App) hmSaveIDs(ids []int) {
	for i, v := range ids {
		a.setOpt(fmt.Sprintf("hm_id%d", i+1), v)
	}
}

func (a *App) hmResetIDs() {
	ids := make([]int, hmMaxAlm)
	for k, i := range a.hmShown() {
		ids[i] = k + 1
	}
	a.hmSaveIDs(ids)
}

// The app's master switch: off remembers which alarms were on and turns them off; on restores them.
func (a *App) hmMaster() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if v, ok := a.st.Opt["hm_master"]; ok {
		return v
	}
	return 1
}

func (a *App) hmSetMaster(on int) {
	a.mu.Lock()
	als := a.st.Alarms
	saved := a.st.Opt["hm_master_saved"]
	a.mu.Unlock()
	if on == 0 {
		m := 0
		for i, al := range als {
			if al.Enabled {
				m |= 1 << i
				a.command(fmt.Sprintf("alarm/%d/enabled/set", i+1), "OFF")
			}
		}
		a.setOpt("hm_master_saved", m)
	} else if a.hmMaster() == 0 {
		for i := range als {
			if saved&(1<<i) != 0 {
				a.command(fmt.Sprintf("alarm/%d/enabled/set", i+1), "ON")
			}
		}
	}
	a.setOpt("hm_master", min(on, 1))
}

// hmStatus maps the running programme to WSD_STATUS / WSD_SUBSTATUS.
// Stock mmid maps the programme type to runtime/mmi/status:
// SLEEP(3)->1, WAKEUP(4)->2, NAP(2)->3, MOOD(1)->4, and substatus 1 while a
// programme runs; idle replies use status 0, substatus 0xFF as on stock.
// Health Mate's play/stop button follows this, so report what aurad is doing.
func (a *App) hmStatus() (int, int) {
	switch a.programme() {
	case "alarm", "sunrise":
		return 2, 1
	case "nap":
		return 3, 1
	case "sleep":
		return 1, 1
	}
	if p := a.audio.Playing(); p != "" && p == a.soundOf("sleep_sound") {
		return 1, 1 // sound-only sleep
	}
	return 0, 0xFF
}
