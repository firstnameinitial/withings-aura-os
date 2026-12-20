package main

import (
	"bufio"
	"bytes"
	"testing"
)

func TestAllowedSource(t *testing.T) {
	a := &App{cfg: Config{SoundsDir: "/media/usr/share/sequences"}}
	ok := []string{"http://192.0.2.10:8123/api/tts_proxy/x.mp3", "https://example.com/a.mp3", "SLEEP_4",
		"/media/usr/share/sequences/SLEEP_4/v3_audio_main_part_1.mp3"}
	bad := []string{"file:///etc/shadow", "/etc/shadow", "/data/aurad.json", "/media/usr/share/sequences/../../../data/x",
		"ftp://x/y", "../../data/aurad.json", "http://x/\na"}
	for _, s := range ok {
		if !a.allowedSource(s) {
			t.Errorf("refused %q", s)
		}
	}
	for _, s := range bad {
		if a.allowedSource(s) {
			t.Errorf("allowed %q", s)
		}
	}
}

// A remaining length of more than 4 bytes is refused instead of overflowing.
func TestMQTTVarintClamp(t *testing.T) {
	if _, err := readRemaining(bufio.NewReader(bytes.NewReader([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0x7f}))); err == nil {
		t.Fatal("malformed length accepted")
	}
	if n, err := readRemaining(bufio.NewReader(bytes.NewReader([]byte{0xc1, 0x02}))); err != nil || n != 321 {
		t.Fatalf("valid length: %d %v", n, err)
	}
}
