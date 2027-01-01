package main

import (
	"bytes"
	"errors"
	"log"
)

// The extension encodes frames from a canvas, and Chrome labels them with the sRGB transfer (13), although the values
// themselves are right for BT.709. The TV believes the label and shows the picture lighter. Here it becomes BT.709.

const transferBT709 = 1

var startCode = []byte{0, 0, 1}

// colorFix edits the SPS in key frames. The encoder repeats the same SPS, so it is parsed once.
type colorFix struct {
	before, after []byte
	warned        bool
}

func (f *colorFix) apply(u unit) unit {
	if !u.video || !u.key {
		return u
	}
	for at := 0; ; {
		i := bytes.Index(u.data[at:], startCode)
		if i < 0 || at+i+3 >= len(u.data) {
			return u
		}
		start := at + i + 3
		switch u.data[start] & 0x1F {
		case 1, 2, 3, 4, 5: // the picture itself follows
			return u
		case 7:
			end := len(u.data)
			if n := bytes.Index(u.data[start:], startCode); n >= 0 {
				end = start + n
			}
			// Trailing zeros belong to the next start code.
			nal := bytes.TrimRight(u.data[start:end], "\x00")
			fixed := f.fix(nal)
			if !bytes.Equal(fixed, nal) {
				u.data = bytes.Join([][]byte{u.data[:start], fixed, u.data[start+len(nal):]}, nil)
			}
			at = start + len(fixed)
		default:
			at = start
		}
	}
}

func (f *colorFix) fix(nal []byte) []byte {
	if bytes.Equal(nal, f.before) {
		return f.after
	}
	fixed, err := withTransfer(nal, transferBT709)
	if err != nil && !f.warned {
		f.warned = true
		log.Printf("the transfer label was left as it is: %v", err)
	}
	f.before = bytes.Clone(nal)
	f.after = f.before
	if err == nil {
		f.after = fixed
	}
	return f.after
}

// withTransfer returns an SPS with another transfer_characteristics. On an error returns the same one.
func withTransfer(nal []byte, value byte) ([]byte, error) {
	raw := unescape(nal)
	if !bytes.Equal(escape(raw), nal) {
		return nal, errors.New("the SPS is damaged")
	}
	at, err := transferAt(raw)
	if err != nil {
		return nal, err
	}
	for i := range 8 {
		p, mask := at+i, byte(0x80)>>((at+i)%8)
		raw[p/8] &^= mask
		if value>>(7-i)&1 == 1 {
			raw[p/8] |= mask
		}
	}
	return escape(raw), nil
}

// transferAt: the bit where transfer_characteristics starts in an SPS without escape bytes (H.264, 7.3.2.1.1 and E.1.1).
func transferAt(raw []byte) (int, error) {
	r := &bitReader{data: raw}
	r.skip(8) // NAL header
	profile := r.bits(8)
	r.skip(16) // constraints and level
	r.limited(31)
	switch profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		chroma := r.limited(3)
		if chroma == 3 {
			r.skip(1)
		}
		r.limited(6) // luma and chroma bit depth
		r.limited(6)
		r.skip(1)
		if r.flag() {
			lists := 8
			if chroma == 3 {
				lists = 12
			}
			for i := range lists {
				if !r.flag() {
					continue
				}
				if i < 6 {
					r.scalingList(16)
				} else {
					r.scalingList(64)
				}
			}
		}
	}
	r.limited(12) // log2_max_frame_num
	switch r.limited(2) {
	case 0:
		r.limited(12)
	case 1:
		r.skip(1)
		r.golomb()
		r.golomb()
		for range r.limited(255) {
			r.golomb()
		}
	}
	r.limited(16) // reference frames
	r.skip(1)
	r.golomb() // width and height
	r.golomb()
	if !r.flag() {
		r.skip(1)
	}
	r.skip(1)
	if r.flag() { // cropping
		for range 4 {
			r.golomb()
		}
	}
	if !r.flag() {
		return 0, r.failure("the SPS has no VUI")
	}
	if r.flag() && r.bits(8) == 255 { // aspect ratio
		r.skip(32)
	}
	if r.flag() { // overscan
		r.skip(1)
	}
	if !r.flag() {
		return 0, r.failure("the SPS has no colour description")
	}
	r.skip(4) // format and range
	if !r.flag() {
		return 0, r.failure("the SPS has no colour description")
	}
	r.skip(8) // colour primaries
	at := r.at
	r.skip(16) // the transfer itself and the matrix
	if r.bad {
		return 0, r.failure("")
	}
	return at, nil
}

// bitReader reads the fields of an SPS. Past the end of the data gives zeros and sets bad.
type bitReader struct {
	data []byte
	at   int
	bad  bool
}

func (r *bitReader) bits(n int) int {
	value := 0
	for range n {
		value <<= 1
		if r.at >= 8*len(r.data) {
			r.bad = true
		} else if r.data[r.at/8]>>(7-r.at%8)&1 == 1 {
			value |= 1
		}
		r.at++
	}
	return value
}

func (r *bitReader) skip(n int) { r.bits(n) }

func (r *bitReader) flag() bool { return r.bits(1) == 1 }

// golomb reads ue(v).
func (r *bitReader) golomb() int {
	zeros := 0
	for r.bits(1) == 0 {
		if zeros++; zeros > 31 || r.bad {
			r.bad = true
			return 0
		}
	}
	return 1<<zeros - 1 + r.bits(zeros)
}

// limited reads a ue(v) that has a limit in the standard.
func (r *bitReader) limited(most int) int {
	value := r.golomb()
	if value > most {
		r.bad = true
		return 0
	}
	return value
}

func (r *bitReader) scalingList(size int) {
	last, next := 8, 8
	for range size {
		if next != 0 {
			code := r.golomb() // se(v)
			delta := (code + 1) / 2
			if code%2 == 0 {
				delta = -delta
			}
			next = (last + delta + 256) & 0xFF
		}
		if next != 0 {
			last = next
		}
	}
}

// failure: if parsing went wrong earlier, its conclusions cannot be trusted.
func (r *bitReader) failure(text string) error {
	if r.bad {
		text = "the SPS could not be parsed"
	}
	return errors.New(text)
}

// unescape removes escape bytes: 00 00 03 stands for 00 00.
func unescape(nal []byte) []byte {
	raw, zeros := make([]byte, 0, len(nal)), 0
	for _, b := range nal {
		if zeros >= 2 && b == 3 {
			zeros = 0
			continue
		}
		raw = append(raw, b)
		if zeros++; b != 0 {
			zeros = 0
		}
	}
	return raw
}

func escape(raw []byte) []byte {
	nal, zeros := make([]byte, 0, len(raw)+4), 0
	for _, b := range raw {
		if zeros >= 2 && b <= 3 {
			nal, zeros = append(nal, 3), 0
		}
		nal = append(nal, b)
		if zeros++; b != 0 {
			zeros = 0
		}
	}
	return nal
}
