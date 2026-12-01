package relaytee

import (
	"math"
	"testing"
	"time"
)

func buildPATPacket(pmtPID uint16) []byte {
	pkt := make([]byte, tsPacketSize)
	pkt[0] = tsSyncByte
	pkt[1] = 0x40 // PUSI=1, PID=0x0000
	pkt[2] = 0x00
	pkt[3] = 0x10 // payload only
	pkt[4] = 0x00 // pointer_field
	sec := pkt[5:]
	sec[0] = 0x00 // table_id PAT
	sec[1] = 0xB0
	sec[2] = 13 // section_length (5 header + 4 prog + 4 CRC)
	sec[5] = 0xC1
	// program 1 -> pmtPID
	sec[8] = 0x00
	sec[9] = 0x01
	sec[10] = 0xE0 | byte((pmtPID>>8)&0x1F)
	sec[11] = byte(pmtPID & 0xFF)
	return pkt
}

func buildPMTPacket(pmtPID, videoPID, audioPID uint16) []byte {
	pkt := make([]byte, tsPacketSize)
	pkt[0] = tsSyncByte
	pkt[1] = 0x40 | byte((pmtPID>>8)&0x1F)
	pkt[2] = byte(pmtPID & 0xFF)
	pkt[3] = 0x10
	pkt[4] = 0x00
	sec := pkt[5:]
	sec[0] = 0x02 // table_id PMT
	sec[1] = 0xB0
	sec[2] = 23 // 9 header + 5 video + 5 audio + 4 CRC
	sec[5] = 0xC1
	sec[10] = 0xF0
	sec[11] = 0x00 // program_info_length = 0
	// H.264 video
	sec[12] = 0x1B
	sec[13] = 0xE0 | byte((videoPID>>8)&0x1F)
	sec[14] = byte(videoPID & 0xFF)
	sec[15] = 0xF0
	sec[16] = 0x00
	// AAC audio
	sec[17] = 0x0F
	sec[18] = 0xE0 | byte((audioPID>>8)&0x1F)
	sec[19] = byte(audioPID & 0xFF)
	sec[20] = 0xF0
	sec[21] = 0x00
	return pkt
}

func buildPESPacket(pid uint16, streamID byte, pts uint64) []byte {
	pkt := make([]byte, tsPacketSize)
	pkt[0] = tsSyncByte
	pkt[1] = 0x40 | byte((pid>>8)&0x1F)
	pkt[2] = byte(pid & 0xFF)
	pkt[3] = 0x10
	pay := pkt[4:]
	pay[0] = 0x00
	pay[1] = 0x00
	pay[2] = 0x01
	pay[3] = streamID
	pay[6] = 0x80
	pay[7] = 0x80 // PTS present
	pay[8] = 5
	pay[9] = 0x21 | byte((pts>>29)&0x0E)
	pay[10] = byte((pts >> 22) & 0xFF)
	pay[11] = 0x01 | byte((pts>>14)&0xFE)
	pay[12] = byte((pts >> 7) & 0xFF)
	pay[13] = 0x01 | byte((pts<<1)&0xFE)
	return pkt
}

func TestTSFPSMeterMeasuresExactAndVariableRates(t *testing.T) {
	var meter tsFPSMeter
	const (
		pmtPID   uint16 = 0x1000
		videoPID uint16 = 0x0100
		audioPID uint16 = 0x0101
	)

	nowNS := int64(1_000_000_000_000)
	pat := buildPATPacket(pmtPID)
	pmt := buildPMTPacket(pmtPID, videoPID, audioPID)
	meter.Observe(append(append([]byte{}, pat...), pmt...), nowNS)

	// 1. Feed 210 frames at 59.94 fps (16,683,333 ns per frame; exact 90kHz step = 1501.5) alongside audio packets
	var ptsBase uint64 = 90000
	for i := 0; i < 210; i++ {
		nowNS += 16_683_333
		pts := ptsBase + uint64(i*3003/2)
		dgram := append(buildPESPacket(videoPID, 0xE0, pts), buildPESPacket(audioPID, 0xC0, pts)...)
		// Duplicate-PTS slice must NOT double-count
		dgram = append(dgram, buildPESPacket(videoPID, 0xE0, pts)...)
		meter.Observe(dgram, nowNS)
	}
	got5994 := meter.FPS(nowNS)
	if math.Abs(got5994-59.94) > 0.05 {
		t.Fatalf("59.94 fps stream measured %.2f, want ~59.94", got5994)
	}

	// 2. Shift encoder to 60.00 fps for 3.5 seconds -> meter tracks shift to 60.00
	pts := ptsBase + uint64(210*3003/2)
	for i := 0; i < 210; i++ {
		nowNS += 16_666_667
		pts += 1500
		meter.Observe(buildPESPacket(videoPID, 0xE0, pts), nowNS)
	}
	got60 := meter.FPS(nowNS)
	if math.Abs(got60-60.0) > 0.05 {
		t.Fatalf("60 fps stream measured %.2f, want ~60.00", got60)
	}

	// 3. Shift to 50.00 fps for 3.5 seconds -> tracks drop cleanly
	for i := 0; i < 180; i++ {
		nowNS += 20_000_000
		pts += 1800
		meter.Observe(buildPESPacket(videoPID, 0xE0, pts), nowNS)
	}
	got50 := meter.FPS(nowNS)
	if math.Abs(got50-50.0) > 0.05 {
		t.Fatalf("50 fps stream measured %.2f, want ~50.00", got50)
	}

	// 4. Stream goes silent > 3s -> decays to 0
	if stale := meter.FPS(nowNS + int64(4*time.Second)); stale != 0 {
		t.Fatalf("stale FPS = %.2f, want 0", stale)
	}
}

func TestTSFPSMeterClampsBufferBurstFlush(t *testing.T) {
	var meter tsFPSMeter
	const (
		pmtPID   uint16 = 0x1000
		videoPID uint16 = 0x0100
		audioPID uint16 = 0x0101
	)
	nowNS := int64(2_000_000_000_000)
	meter.Observe(append(buildPATPacket(pmtPID), buildPMTPacket(pmtPID, videoPID, audioPID)...), nowNS)

	// Simulate SRT buffer flushing 65 frames of 60fps video (PTS step 1500 = 16.67ms)
	// in ~540ms wall time (~8.33ms per frame = 120 fps arrival rate).
	var pts uint64 = 90000
	for i := 0; i < 65; i++ {
		nowNS += 8_333_333
		pts += 1500
		meter.Observe(buildPESPacket(videoPID, 0xE0, pts), nowNS)
	}
	got := meter.FPS(nowNS)
	if math.Abs(got-60.0) > 0.2 {
		t.Fatalf("burst-flush FPS = %.2f, want ~60.00 (must not spike to 120)", got)
	}
}

func TestTSFPSMeterStableUnderJitterAndBFramesAndDetectsDrops(t *testing.T) {
	var meter tsFPSMeter
	const (
		pmtPID   uint16 = 0x1000
		videoPID uint16 = 0x0100
		audioPID uint16 = 0x0101
	)
	baseNS := int64(3_000_000_000_000)
	meter.Observe(append(buildPATPacket(pmtPID), buildPMTPacket(pmtPID, videoPID, audioPID)...), baseNS)

	// 1. 59.94 fps with 2 B-frames (decode order: P(k+2), B(k), B(k+1)) + +/-45ms TSBPD arrival jitter
	var lastNS int64
	for gop := 0; gop < 75; gop++ { // 225 frames (~3.75s)
		order := [3]int{gop*3 + 2, gop * 3, gop*3 + 1}
		for j, frameIdx := range order {
			seq := gop*3 + j
			// Heavy +/-45ms arrival jitter simulating 230-450ms WAN RTT swings
			jitterNS := int64(((seq%7)-3)*15) * int64(time.Millisecond)
			lastNS = baseNS + int64(seq)*16_683_333 + jitterNS
			pts := uint64(90000) + uint64(frameIdx*3003/2)
			meter.Observe(buildPESPacket(videoPID, 0xE0, pts), lastNS)
		}
	}
	gotSteady := meter.FPS(lastNS)
	if math.Abs(gotSteady-59.94) > 0.05 {
		t.Fatalf("jittered B-frame 59.94 fps measured %.2f, want ~59.94", gotSteady)
	}

	// 2. Drop 1 out of every 5 frames (20% real packet loss -> ~47.95 fps delivered)
	var meterDrop tsFPSMeter
	meterDrop.Observe(append(buildPATPacket(pmtPID), buildPMTPacket(pmtPID, videoPID, audioPID)...), baseNS)
	for i := 0; i < 240; i++ {
		if i%5 == 2 {
			continue // dropped frame
		}
		lastNS = baseNS + int64(i)*16_683_333
		pts := uint64(90000) + uint64(i*3003/2)
		meterDrop.Observe(buildPESPacket(videoPID, 0xE0, pts), lastNS)
	}
	gotDropped := meterDrop.FPS(lastNS)
	if gotDropped < 46.5 || gotDropped > 49.5 {
		t.Fatalf("20%% dropped 59.94 fps measured %.2f, want ~47.95", gotDropped)
	}
}
