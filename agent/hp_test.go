package main

import (
	"encoding/binary"
	"math"
	"testing"
)

func TestHighPassResponse(t *testing.T) {
	for _, f := range []float64{100, 250, 500, 1000, 2000} {
		var h highPass
		h.set(500, 8000)
		b := make([]byte, 1600)
		var db float64
		for blk := 0; blk < 5; blk++ { // let the filter settle
			for i := 0; i < 800; i++ {
				v := int16(10000 * math.Sin(2*math.Pi*f*float64(blk*800+i)/8000))
				binary.LittleEndian.PutUint16(b[2*i:], uint16(v))
			}
			db = h.blockDB(b) - blockDB(b)
		}
		t.Logf("%5.0f Hz: %6.1f dB", f, db)
	}
}
