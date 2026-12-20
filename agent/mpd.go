package main

// A minimal MPD-protocol server, so Home Assistant's stock "Music Player Daemon" integration gives the
// speaker a real media_player entity (play a URL, text-to-speech, stop, volume). One queue slot only.

import (
	"bufio"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

type mpdServer struct {
	a     *App
	pass  string
	mu    sync.Mutex
	queue string // the one queued URL or file
	t0    time.Time
}

func mpdArgs(line string) []string {
	var out []string
	var cur strings.Builder
	inQ, esc, has := false, false, false
	for _, r := range line {
		switch {
		case esc:
			cur.WriteRune(r)
			esc = false
		case r == '\\' && inQ:
			esc = true
		case r == '"':
			inQ, has = !inQ, true
		case (r == ' ' || r == '\t') && !inQ:
			if has || cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
				has = false
			}
		default:
			cur.WriteRune(r)
		}
	}
	if has || cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func (m *mpdServer) snapshot() string {
	return m.a.audio.Playing() + "|" + strconv.Itoa(m.a.audio.Volume()) + "|" + strconv.FormatBool(airplayActive())
}

func (m *mpdServer) playing() bool {
	m.mu.Lock()
	q := m.queue
	m.mu.Unlock()
	return q != "" && m.a.audio.Playing() == m.a.resolveSound(q)
}

// run executes one command and returns the response body (without the final OK) or an ACK line.
func (m *mpdServer) run(args []string, authed *bool) (body string, ack string) {
	cmd := strings.ToLower(args[0])
	arg := func(i int) string {
		if len(args) > i {
			return args[i]
		}
		return ""
	}
	if cmd == "password" {
		if m.pass == "" || arg(1) == m.pass {
			*authed = true
			return "", ""
		}
		return "", "ACK [3@0] {password} incorrect password"
	}
	if !*authed && cmd != "ping" && cmd != "close" {
		return "", fmt.Sprintf("ACK [4@0] {%s} you don't have permission for \"%s\"", cmd, cmd)
	}
	m.mu.Lock()
	q := m.queue
	m.mu.Unlock()
	ap := airplayActive() && !m.playing()
	song := func() string {
		if ap {
			return "file: airplay\nTitle: AirPlay\nPos: 0\nId: 1\n"
		}
		if q == "" {
			return ""
		}
		name := q
		if i := strings.LastIndex(q, "/"); i >= 0 && i < len(q)-1 {
			name = q[i+1:]
		}
		return fmt.Sprintf("file: %s\nTitle: %s\nPos: 0\nId: 1\n", q, name)
	}
	switch cmd {
	case "ping", "noidle", "repeat", "random", "single", "consume", "crossfade", "seekcur", "seek", "seekid",
		"replay_gain_mode", "subscribe", "unsubscribe", "enableoutput", "disableoutput", "update", "binarylimit", "tagtypes":
	case "status":
		st := "stop"
		el := ""
		if m.playing() {
			st = "play"
			el = fmt.Sprintf("song: 0\nsongid: 1\nelapsed: %.3f\ntime: %d:0\n", time.Since(m.t0).Seconds(), int(time.Since(m.t0).Seconds()))
		} else if ap {
			st = "play"
			el = fmt.Sprintf("song: 0\nsongid: 1\nelapsed: %.3f\n", time.Since(airplaySince()).Seconds())
		}
		n := 0
		if q != "" || ap {
			n = 1
		}
		body = fmt.Sprintf("volume: %d\nrepeat: 0\nrandom: 0\nsingle: 0\nconsume: 0\nplaylist: 1\nplaylistlength: %d\nmixrampdb: 0\nstate: %s\n%s",
			m.a.audio.Volume(), n, st, el)
	case "currentsong", "playlistinfo", "playlistid", "plchanges":
		body = song()
	case "stats":
		body = "artists: 0\nalbums: 0\nsongs: 0\nuptime: 1\ndb_playtime: 0\ndb_update: 0\nplaytime: 0\n"
	case "outputs":
		body = "outputid: 0\noutputname: Aura speaker\nplugin: alsa\noutputenabled: 1\n"
	case "urlhandlers":
		body = "handler: http://\nhandler: https://\n"
	case "commands":
		for _, c := range []string{"add", "addid", "clear", "close", "commands", "currentsong", "idle", "noidle", "next", "notcommands", "outputs",
			"password", "pause", "ping", "play", "playid", "playlistinfo", "previous", "setvol", "stats", "status", "stop", "urlhandlers", "volume"} {
			body += "command: " + c + "\n"
		}
	case "notcommands", "listplaylists", "decoders", "channels", "readmessages", "list", "lsinfo", "listall", "find", "search":
	case "clear":
		m.mu.Lock()
		m.queue = ""
		m.mu.Unlock()
		if m.playing() {
			m.a.audio.Stop()
		}
	case "add", "addid":
		if arg(1) == "" {
			return "", fmt.Sprintf("ACK [2@0] {%s} wrong number of arguments", cmd)
		}
		if !m.a.allowedSource(arg(1)) {
			return "", fmt.Sprintf("ACK [4@0] {%s} only http(s) URLs and Aura sounds can be played", cmd)
		}
		m.mu.Lock()
		m.queue = arg(1)
		m.mu.Unlock()
		if cmd == "addid" {
			body = "Id: 1\n"
		}
	case "play", "playid":
		if q == "" {
			return "", fmt.Sprintf("ACK [50@0] {%s} No such song", cmd)
		}
		m.t0 = time.Now()
		m.a.audio.Play(m.a.resolveSound(q), false, 0)
	case "stop", "next", "previous":
		if m.playing() {
			m.a.audio.Stop()
		} else if ap && cmd == "stop" {
			airplayStop()
		}
	case "pause":
		if ap && arg(1) != "0" {
			airplayStop()
		} else if m.playing() && arg(1) != "0" {
			m.a.audio.Stop()
		} else if !m.playing() && arg(1) != "1" && q != "" {
			m.t0 = time.Now()
			m.a.audio.Play(m.a.resolveSound(q), false, 0)
		}
	case "setvol", "volume":
		n, err := strconv.Atoi(arg(1))
		if err != nil {
			return "", fmt.Sprintf("ACK [2@0] {%s} Integer expected", cmd)
		}
		if cmd == "volume" {
			n += m.a.audio.Volume()
		}
		m.a.command("volume/set", strconv.Itoa(n))
	default:
		return "", fmt.Sprintf("ACK [5@0] {} unknown command \"%s\"", cmd)
	}
	return body, ""
}

func (m *mpdServer) serve(c net.Conn) {
	defer c.Close()
	authed := m.pass == ""
	w := bufio.NewWriter(c)
	w.WriteString("OK MPD 0.23.5\n")
	w.Flush()
	lines := make(chan string)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(c)
		sc.Buffer(make([]byte, 0, 4096), 65536)
		for sc.Scan() {
			lines <- strings.TrimRight(sc.Text(), "\r")
		}
	}()
	var list []string
	inList, listOK := false, false
	for line := range lines {
		args := mpdArgs(line)
		if len(args) == 0 {
			continue
		}
		cmd := strings.ToLower(args[0])
		switch {
		case cmd == "close":
			return
		case cmd == "command_list_begin", cmd == "command_list_ok_begin":
			inList, listOK, list = true, cmd == "command_list_ok_begin", nil
			continue
		case cmd == "command_list_end" && inList:
			inList = false
			failed := false
			for _, l := range list {
				body, ack := m.run(mpdArgs(l), &authed)
				if ack != "" {
					w.WriteString(ack + "\n")
					failed = true
					break
				}
				w.WriteString(body)
				if listOK {
					w.WriteString("list_OK\n")
				}
			}
			if !failed {
				w.WriteString("OK\n")
			}
		case inList:
			list = append(list, line)
			continue
		case cmd == "idle":
			if !authed {
				w.WriteString("ACK [4@0] {idle} you don't have permission for \"idle\"\n")
				break
			}
			snap := m.snapshot()
			tk := time.NewTicker(500 * time.Millisecond)
		wait:
			for {
				select {
				case l, ok := <-lines:
					if !ok {
						tk.Stop()
						return
					}
					if strings.TrimSpace(l) == "noidle" {
						break wait
					}
				case <-tk.C:
					if s := m.snapshot(); s != snap {
						w.WriteString("changed: player\nchanged: mixer\n")
						break wait
					}
				}
			}
			tk.Stop()
			w.WriteString("OK\n")
		default:
			body, ack := m.run(args, &authed)
			if ack != "" {
				w.WriteString(ack + "\n")
			} else {
				w.WriteString(body + "OK\n")
			}
		}
		if w.Flush() != nil {
			return
		}
	}
}

func (a *App) runMPD(addr, pass string) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		logf("mpd: %v", err)
		return
	}
	m := &mpdServer{a: a, pass: pass}
	for {
		c, err := ln.Accept()
		if err != nil {
			time.Sleep(time.Second)
			continue
		}
		go m.serve(c)
	}
}
