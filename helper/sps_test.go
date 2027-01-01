package main

import (
	"bytes"
	"encoding/hex"
	"testing"
)

// An SPS from the Mac's encoder: 1280x720, BT.709 primaries and matrix, sRGB transfer (13).
func TestTransferBecomesBT709(t *testing.T) {
	sps, _ := hex.DecodeString("27640020ac13146014016e9a80868083c20109a0")
	at, err := transferAt(unescape(sps))
	if err != nil {
		t.Fatal(err)
	}
	color := func(nal []byte) [3]int {
		r := &bitReader{data: unescape(nal), at: at - 8}
		return [3]int{r.bits(8), r.bits(8), r.bits(8)}
	}
	if got := color(sps); got != [3]int{1, 13, 1} {
		t.Fatalf("before the edit %v", got)
	}
	picture := []byte{0, 0, 1, 0x25, 0xB8, 0, 0, 1, 0x67}
	frame := func(nal []byte) []byte {
		return bytes.Join([][]byte{{0, 0, 0, 1}, nal, {0, 0, 0, 1, 0x28, 0xEE, 0x3C, 0xB0}, picture}, nil)
	}
	var f colorFix
	fixed := bytes.Clone(f.fix(sps))
	if got := color(fixed); got != [3]int{1, 1, 1} {
		t.Errorf("after the edit %v", got)
	}
	// 13 and 1 differ in two bits, everything else has to match.
	if back, err := withTransfer(fixed, 13); err != nil || !bytes.Equal(back, sps) {
		t.Errorf("more than the field changed: %x, %v", fixed, err)
	}
	if got := f.apply(unit{video: true, key: true, data: frame(sps)}); !bytes.Equal(got.data, frame(fixed)) {
		t.Errorf("the frame was put together wrong: %x", got.data)
	}
	for n := 1; n < 15; n++ { // cut off before the colour description
		if broken := sps[:n]; !bytes.Equal((&colorFix{}).fix(broken), broken) {
			t.Errorf("a damaged SPS was changed: %x", broken)
		}
	}
}
