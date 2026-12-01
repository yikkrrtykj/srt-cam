package relaytee

import (
	"math"
	"sync/atomic"
	"time"
)

const (
	tsPacketSize     = 188
	tsSyncByte       = 0x47
	fpsRingSize      = 512
	fpsTargetWindow  = int64(2 * time.Second)
	fpsMinWindow     = int64(500 * time.Millisecond)
	fpsGapReset      = int64(2 * time.Second)
	fpsStaleDuration = int64(3 * time.Second)

	ptsModulus       = uint64(1) << 33
	ptsHalfModulus   = uint64(1) << 32
	ptsBurstMarginNS = int64(120 * time.Millisecond)
	ptsMaxSpanNS     = int64(10 * time.Second)
)

type frameMark struct {
	wallNS int64
	pts    uint64
	hasPTS bool
}

// tsFPSMeter inspects forwarded MPEG-TS datagrams inline with zero allocations and zero locks
// on the live forwarding path, counting real video PES frames over a 2-second sliding window.
// Only one goroutine (forwardLoop) calls Observe; readers call FPS concurrently via atomics.
type tsFPSMeter struct {
	pmtPID     uint16
	videoPID   uint16
	hasLastPTS bool
	lastPTS    uint64

	ring      [fpsRingSize]frameMark
	ringHead  int
	ringCount int

	fpsBits     atomic.Uint64
	lastFrameNS atomic.Int64
}

// Observe scans a UDP datagram containing MPEG-TS packets and updates the live measured FPS.
func (m *tsFPSMeter) Observe(payload []byte, nowNS int64) {
	n := len(payload)
	if n < tsPacketSize {
		return
	}
	for off := 0; off+tsPacketSize <= n; {
		if payload[off] != tsSyncByte {
			// Resync if datagram has an unexpected prefix or misalignment
			found := -1
			for j := off + 1; j+tsPacketSize <= n; j++ {
				if payload[j] == tsSyncByte {
					found = j
					break
				}
			}
			if found < 0 {
				return
			}
			off = found
		}
		m.inspectPacket(payload[off:off+tsPacketSize], nowNS)
		off += tsPacketSize
	}
}

// FPS returns the live measured video frame rate, or 0 if no video frames arrived recently.
func (m *tsFPSMeter) FPS(nowNS int64) float64 {
	last := m.lastFrameNS.Load()
	if last == 0 || nowNS-last > fpsStaleDuration {
		return 0
	}
	return math.Float64frombits(m.fpsBits.Load())
}

func (m *tsFPSMeter) inspectPacket(pkt []byte, nowNS int64) {
	// Fast path: ignore all continuation packets without Payload Unit Start Indicator (PUSI).
	if (pkt[1] & 0x40) == 0 {
		return
	}
	afc := (pkt[3] >> 4) & 0x03
	if afc != 1 && afc != 3 {
		return
	}
	payOff := 4
	if afc == 3 {
		payOff = 5 + int(pkt[4])
		if payOff >= tsPacketSize {
			return
		}
	}
	pay := pkt[payOff:]
	if len(pay) < 4 {
		return
	}

	pid := (uint16(pkt[1]&0x1F) << 8) | uint16(pkt[2])

	// 1. PAT (PID 0x0000): discover PMT PID
	if pid == 0x0000 {
		m.parsePAT(pay)
		return
	}
	// 2. PMT: discover authoritative video elementary stream PID
	if m.pmtPID != 0 && pid == m.pmtPID {
		m.parsePMT(pay)
		return
	}
	// 3. Video PES header (00 00 01 E0..EF)
	if pay[0] == 0x00 && pay[1] == 0x00 && pay[2] == 0x01 && pay[3] >= 0xE0 && pay[3] <= 0xEF {
		if m.videoPID == 0 {
			m.videoPID = pid
		}
		if pid == m.videoPID {
			var pts uint64
			hasPTS := false
			// Deduplicate multi-slice PES packets sharing the same 33-bit PTS
			if len(pay) >= 14 && (pay[7]&0x80) != 0 {
				pts = parsePTS(pay[9:14])
				hasPTS = true
				if m.hasLastPTS && pts == m.lastPTS {
					return
				}
				m.hasLastPTS = true
				m.lastPTS = pts
			}
			m.recordFrame(nowNS, pts, hasPTS)
		}
	}
}

func (m *tsFPSMeter) parsePAT(pay []byte) {
	ptr := int(pay[0])
	secStart := 1 + ptr
	if secStart+12 > len(pay) {
		return
	}
	sec := pay[secStart:]
	if sec[0] != 0x00 {
		return
	}
	secLen := (int(sec[1]&0x0F) << 8) | int(sec[2])
	end := 3 + secLen - 4
	if end > len(sec) {
		end = len(sec)
	}
	for i := 8; i+4 <= end; i += 4 {
		progNum := (uint16(sec[i]) << 8) | uint16(sec[i+1])
		if progNum != 0 {
			pmtPID := (uint16(sec[i+2]&0x1F) << 8) | uint16(sec[i+3])
			if pmtPID != 0 {
				m.pmtPID = pmtPID
			}
			return
		}
	}
}

func (m *tsFPSMeter) parsePMT(pay []byte) {
	ptr := int(pay[0])
	secStart := 1 + ptr
	if secStart+16 > len(pay) {
		return
	}
	sec := pay[secStart:]
	if sec[0] != 0x02 {
		return
	}
	secLen := (int(sec[1]&0x0F) << 8) | int(sec[2])
	end := 3 + secLen - 4
	if end > len(sec) {
		end = len(sec)
	}
	progInfoLen := (int(sec[10]&0x0F) << 8) | int(sec[11])
	for i := 12 + progInfoLen; i+5 <= end; {
		streamType := sec[i]
		elemPID := (uint16(sec[i+1]&0x1F) << 8) | uint16(sec[i+2])
		esInfoLen := (int(sec[i+3]&0x0F) << 8) | int(sec[i+4])
		if isVideoStreamType(streamType) && elemPID != 0 {
			if m.videoPID != elemPID {
				m.videoPID = elemPID
				m.ringCount = 0
				m.hasLastPTS = false
			}
			return
		}
		step := 5 + esInfoLen
		if step <= 0 {
			return
		}
		i += step
	}
}

func (m *tsFPSMeter) recordFrame(nowNS int64, pts uint64, hasPTS bool) {
	if m.ringCount > 0 {
		prevIdx := (m.ringHead - 1 + fpsRingSize) % fpsRingSize
		prevNS := m.ring[prevIdx].wallNS
		if nowNS < prevNS {
			nowNS = prevNS
		} else if nowNS-prevNS > fpsGapReset {
			m.ringCount = 0
		}
	}

	m.ring[m.ringHead] = frameMark{wallNS: nowNS, pts: pts, hasPTS: hasPTS}
	m.ringHead = (m.ringHead + 1) % fpsRingSize
	if m.ringCount < fpsRingSize {
		m.ringCount++
	}

	if m.ringCount < 3 {
		return
	}

	// Walk backwards to find the smallest span >= 2s (or oldest sample if >= 500ms).
	// Also track 90kHz PTS span across the window so buffer burst-flushes on reconnect
	// cannot report inflated >nominal FPS (e.g. 112 fps on a 60 fps feed).
	bestSteps := 0
	var bestDT int64
	var bestPTSSpanNS int64
	hasBasePTS := hasPTS
	basePTS := pts
	var minPTSOff, maxPTSOff int64

	for steps := 1; steps < m.ringCount; steps++ {
		idx := (m.ringHead - 1 - steps + fpsRingSize) % fpsRingSize
		mark := m.ring[idx]
		if mark.hasPTS {
			if !hasBasePTS {
				hasBasePTS = true
				basePTS = mark.pts
			} else {
				off := signedPTSDiff(mark.pts, basePTS)
				if off < minPTSOff {
					minPTSOff = off
				}
				if off > maxPTSOff {
					maxPTSOff = off
				}
			}
		}
		dt := nowNS - mark.wallNS
		if dt >= fpsMinWindow {
			bestSteps = steps
			bestDT = dt
			if hasBasePTS && maxPTSOff > minPTSOff {
				bestPTSSpanNS = (maxPTSOff - minPTSOff) * 100_000 / 9
			} else {
				bestPTSSpanNS = 0
			}
			if dt >= fpsTargetWindow {
				break
			}
		}
	}
	if bestSteps < 2 || bestDT < fpsMinWindow {
		return
	}

	effDT := bestDT
	// Only clamp genuine burst-flushes exceeding B-frame reorder depth (~120ms).
	if bestPTSSpanNS > bestDT+ptsBurstMarginNS && bestPTSSpanNS <= ptsMaxSpanNS {
		effDT = bestPTSSpanNS
	}

	fps := float64(bestSteps) / (float64(effDT) / 1e9)
	if fps < 1.0 || fps > 240.0 {
		return
	}
	fps = math.Round(fps*100) / 100
	m.fpsBits.Store(math.Float64bits(fps))
	m.lastFrameNS.Store(nowNS)
}

func signedPTSDiff(a, b uint64) int64 {
	d := (a - b) & (ptsModulus - 1)
	if d >= ptsHalfModulus {
		return int64(d) - int64(ptsModulus)
	}
	return int64(d)
}

func isVideoStreamType(st byte) bool {
	switch st {
	case 0x01, // MPEG-1 Video
		0x02, // MPEG-2 Video
		0x10, // MPEG-4 Part 2
		0x1B, // H.264 / AVC
		0x24, // H.265 / HEVC
		0x42, // AVS
		0xEA: // VC-1
		return true
	default:
		return false
	}
}

func parsePTS(b []byte) uint64 {
	return (uint64(b[0]&0x0E) << 29) |
		(uint64(b[1]) << 22) |
		(uint64(b[2]&0xFE) << 14) |
		(uint64(b[3]) << 7) |
		(uint64(b[4]) >> 1)
}
