package main

import (
	"encoding/hex"
	"testing"
)

// Wire encodings verified against stock WPP framing.
func TestWPPEncodingMatchesStock(t *testing.T) {
	cases := []struct {
		name string
		got  []byte
		want string
	}{
		{"empty GET_ALARM reply", wPacket(wGetAlarm), "010100050101250000"},
		{"STOP_PREVIEW reply", wPacket(wStopPreview), "0101000501090b0000"},
		{"CONNECT_REASON", wPacket(wConnectReason, wTLV{tConnectReason, u16(0)}), "0101000b0101110006011800020000"},
		{"NB_MAX 10", wPacket(wGetNbMaxAlarm, wTLV{tNbAlarm, u8(10)}), "0101000a01012a0005012700010a"},
		{"ALARM_ENABLED", wPacket(wGetAlarmEnabled, wTLV{tAlarmEnabled, u8(1)}), "0101000a01091a00050919000101"},
		{"RETURN_CODE", wPacket(wSetAlarm, wTLV{tReturnCode, u32(0)}), "0101000d01012400080918000400000000"},
		{"GET_STATUS", wPacket(wGetStatus, wTLV{tStatus, u8(0)}, wTLV{tSubstatus, u8(0xFF)}, wTLV{tSubprogram, u32(0)}),
			"0101001701090700120907000100090f0001ff091d000400000000"},
		{"program info", wPacket(wGetProgList, wTLV{tProgramInfo, []byte{4, 1, 0, 1, 0}}), "0101000e0109090009090900050401000100"},
		{"list end", wPacket(wGetProgList, wTLV{tNull, nil}), "01010009010909000401000000"},
		{"settings", wPacket(wGetProgSettings, setting(1, "100"), setting(2, "100"), setting(3, "0")),
			"0101001e010906001909160005010331303009160005020331303009160003030130"},
	}
	for _, c := range cases {
		if h := hex.EncodeToString(c.got); h != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, h, c.want)
		}
	}
}

func TestWPPParseUpdate(t *testing.T) {
	p := wPacket(wUpdateAlarm,
		wTLV{tAlarmID, u8(2)},
		wTLV{tAlarm, []byte{7, 0, 0x80 | daysToMask("mon,tue,wed,thu,fri"), 0, 0, 0, 15}},
		setting(1, "50"),
		setting(2, "80"),
		setting(3, "2"),
	)[4:]
	cmd, tl, ok := wParse(p)
	if !ok || cmd != wUpdateAlarm || len(tl) != 5 || tl[0].t != tAlarmID || tl[0].v[0] != 2 {
		t.Fatalf("parse: ok=%v cmd=%x tl=%v", ok, cmd, tl)
	}
	list, ok := hmCollect(tl[1:])
	if !ok || len(list) != 1 || len(list[0].sets) != 3 {
		t.Fatalf("collect: %v %v", ok, list)
	}
	r := list[0].rec
	if r[0] != 7 || r[1] != 0 || r[2]&0x80 == 0 || maskToDays(r[2]) != "mon,tue,wed,thu,fri" || r[6] != 15 {
		t.Fatalf("alarm: %v days %s", r, maskToDays(r[2]))
	}
	if daysToMask("mon,tue,wed,thu,fri") != 0x3E || maskToDays(0xFF) != "daily" || daysToMask("") != 0x7F {
		t.Fatal("day masks")
	}
	// a setting before any alarm is rejected, as on stock
	if _, ok := hmCollect([]wTLV{setting(1, "5")}); ok {
		t.Fatal("setting before alarm accepted")
	}
}
