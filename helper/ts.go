package main

import "encoding/binary"

// A simple MPEG-TS muxer: one program, H.264 and AAC.

const (
	tsPacketSize = 188
	pidPAT       = 0
	pidPMT       = 0x1000
	pidVideo     = 0x100
	pidAudio     = 0x101

	tablesInterval = 100_000 // µs, how often PAT and PMT are repeated
	pcrLead        = 200_000 // µs, how far the PCR clock is behind the presentation timestamps
)

// unit is one encoded frame: video in Annex B or sound in ADTS.
type unit struct {
	video bool
	key   bool
	pts   int64 // µs
	data  []byte
}

// muxer builds the stream of one connection. A key frame has to come first,
// the time of the stream is counted from it.
type muxer struct {
	started    bool
	base       int64
	lastTables int64
	counters   map[uint16]byte
	out        []byte
}

func newMuxer() *muxer { return &muxer{counters: map[uint16]byte{}} }

// write returns the packets of one frame. Everything before the first key frame is dropped.
func (m *muxer) write(u unit) []byte {
	if !m.started {
		if !u.key {
			return nil
		}
		m.started, m.base = true, u.pts
		m.lastTables = -tablesInterval
	}
	t := u.pts - m.base
	if t < 0 {
		return nil
	}
	m.out = nil
	if u.key || t-m.lastTables >= tablesInterval {
		m.writeTable(pidPAT, patSection)
		m.writeTable(pidPMT, pmtSection)
		m.lastTables = t
	}
	pts := to90k(t + pcrLead)
	if u.video {
		m.writePES(pidVideo, pesPacket(0xE0, pts, withAUD(u.data), true), int64(to90k(t)), u.key)
	} else {
		m.writePES(pidAudio, pesPacket(0xC0, pts, u.data, false), -1, false)
	}
	return m.out
}

func to90k(us int64) uint64 { return uint64(us * 9 / 100) }

func (m *muxer) header(pid uint16, start, adaptation bool) []byte {
	h := []byte{0x47, byte(pid >> 8), byte(pid), 0x10 | m.counters[pid]}
	m.counters[pid] = (m.counters[pid] + 1) & 0x0F
	if start {
		h[1] |= 0x40
	}
	if adaptation {
		h[3] |= 0x20
	}
	return h
}

func (m *muxer) writeTable(pid uint16, section []byte) {
	p := append(m.header(pid, true, false), 0) // 0: the table starts at once
	p = append(p, section...)
	for len(p) < tsPacketSize {
		p = append(p, 0xFF)
	}
	m.out = append(m.out, p...)
}

// writePES cuts a PES into packets. pcr < 0 means no PCR.
func (m *muxer) writePES(pid uint16, pes []byte, pcr int64, random bool) {
	for first := true; len(pes) > 0; first = false {
		var field []byte // the adaptation field without its length byte
		if first && pcr >= 0 {
			flags := byte(0x10)
			if random {
				flags |= 0x40
			}
			// 33 bits of PCR, 6 reserved, 9 bits of extension (zero).
			field = append(field, flags, byte(pcr>>25), byte(pcr>>17), byte(pcr>>9), byte(pcr>>1), byte(pcr<<7)|0x7E, 0)
		}
		room := tsPacketSize - 4
		if field != nil {
			room -= 1 + len(field)
		}
		hasField := field != nil
		if missing := room - len(pes); missing > 0 {
			if !hasField {
				hasField = true
				missing-- // length byte
				if missing > 0 {
					field = append(field, 0) // flags
					missing--
				}
			}
			for ; missing > 0; missing-- {
				field = append(field, 0xFF)
			}
		}
		m.out = append(m.out, m.header(pid, first, hasField)...)
		if hasField {
			m.out = append(m.out, byte(len(field)))
			m.out = append(m.out, field...)
		}
		n := min(len(pes), tsPacketSize-len(m.out)%tsPacketSize)
		m.out = append(m.out, pes[:n]...)
		pes = pes[n:]
	}
}

func pesPacket(stream byte, pts uint64, data []byte, video bool) []byte {
	p := make([]byte, 0, 14+len(data))
	p = append(p, 0, 0, 1, stream)
	length := 0 // the length may be left out for video
	if !video {
		length = 8 + len(data)
	}
	p = binary.BigEndian.AppendUint16(p, uint16(length))
	p = append(p, 0x84, 0x80, 5, // aligned to a frame, only PTS is present
		0x21|byte(pts>>29)&0x0E, byte(pts>>22), 0x01|byte(pts>>14), byte(pts>>7), 0x01|byte(pts<<1))
	return append(p, data...)
}

// withAUD adds an access unit delimiter if the encoder did not.
func withAUD(b []byte) []byte {
	if len(b) > 4 && (b[2] == 1 && b[3]&0x1F == 9 || b[3] == 1 && b[4]&0x1F == 9) {
		return b
	}
	return append([]byte{0, 0, 0, 1, 9, 0xF0}, b...)
}

var (
	patSection = withCRC([]byte{
		0x00, 0xB0, 13, 0, 1, 0xC1, 0, 0,
		0, 1, 0xE0 | pidPMT>>8, pidPMT & 0xFF,
	})
	pmtSection = withCRC([]byte{
		0x02, 0xB0, 23, 0, 1, 0xC1, 0, 0,
		0xE0 | pidVideo>>8, pidVideo & 0xFF, 0xF0, 0, // PCR goes with the video
		0x1B, 0xE0 | pidVideo>>8, pidVideo & 0xFF, 0xF0, 0, // H.264
		0x0F, 0xE0 | pidAudio>>8, pidAudio & 0xFF, 0xF0, 0, // AAC ADTS
	})
)

// CRC-32/MPEG-2: the standard library has only the reflected variant.
func withCRC(section []byte) []byte {
	crc := uint32(0xFFFFFFFF)
	for _, b := range section {
		crc ^= uint32(b) << 24
		for range 8 {
			if crc&0x80000000 != 0 {
				crc = crc<<1 ^ 0x04C11DB7
			} else {
				crc <<= 1
			}
		}
	}
	return binary.BigEndian.AppendUint32(section, crc)
}
