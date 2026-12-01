package collector

import (
	"encoding/binary"
	"strconv"
	"testing"
	"time"
)

func TestParseSRTLogsNativeFixtureAndStaleness(t *testing.T) {
	now := time.Date(2026, 10, 22, 1, 40, 10, 0, time.UTC)
	logs := "" +
		"2026-10-22T01:39:55Z Accepted SRT source connection from 198.51.100.20:51234\n" +
		"2026-10-22T01:39:56Z Accepted SRT target connection from 127.0.0.1:49876\n" +
		`2026-10-22T01:40:05Z {"sid":101,"link":{"rtt":190},"recv":{"packets":3000,"packetsLost":23,"packetsRetransmitted":20,"packetsDropped":3,"msTsbPdDelay":1000,"mbitRate":6.3},"send":{"packets":0}}` + "\n" +
		`2026-10-22T01:40:06Z {"sid":202,"link":{"rtt":69},"recv":{"packets":0},"send":{"packets":3000,"packetsLost":5,"packetsRetransmitted":5,"packetsDropped":0,"mbitRate":6.4}}` + "\n"

	got := ParseSRTLogs(logs, now, 20*time.Second)
	if !got.HasNativeStats {
		t.Fatalf("expected HasNativeStats=true")
	}
	if got.SrcMbps != 6.3 || got.SrcRTTMs != 190 || got.SrcDropped != 3 || got.SrcTSBPDMs != 1000 {
		t.Fatalf("unexpected source metrics: %+v", got)
	}
	if got.DstMbps != 6.4 || got.DstRTTMs != 69 || got.DstLost != 5 {
		t.Fatalf("unexpected target metrics: %+v", got)
	}
	if got.PathMedium != "WAN+LO" {
		t.Fatalf("PathMedium = %q, want WAN+LO", got.PathMedium)
	}

	// Advance time past stale window -> rates & RTT must decay to 0 so outages aren't hidden
	stale := ParseSRTLogs(logs, now.Add(45*time.Second), 20*time.Second)
	if stale.SrcMbps != 0 || stale.DstMbps != 0 || stale.SrcRTTMs != 0 {
		t.Fatalf("expected stale Mbps/RTT to decay to 0, got src=%.2f dst=%.2f rtt=%.1f", stale.SrcMbps, stale.DstMbps, stale.SrcRTTMs)
	}
}

func TestParseSRTLogsSinceDeduplicatesAndSums(t *testing.T) {
	t1 := time.Date(2026, 10, 22, 1, 40, 5, 0, time.UTC)
	t2 := t1.Add(1 * time.Second)
	t3 := t1.Add(2 * time.Second)
	logs := "" +
		`2026-10-22T01:40:05Z {"sid":101,"link":{"rtt":190,"bandwidth":48.5},"recv":{"packets":250,"packetsLost":2,"packetsRetransmitted":2,"packetsDropped":0,"msTsbPdDelay":1000,"mbitRate":3.1},"send":{"packets":0}}` + "\n" +
		`2026-10-22T01:40:06Z {"sid":101,"link":{"rtt":192,"bandwidth":49.0},"recv":{"packets":250,"packetsLost":3,"packetsRetransmitted":2,"packetsDropped":1,"msTsbPdDelay":1000,"mbitRate":3.4},"send":{"packets":0}}` + "\n" +
		`2026-10-22T01:40:07Z {"sid":101,"link":{"rtt":191,"bandwidth":50.2},"recv":{"packets":250,"packetsLost":1,"packetsRetransmitted":1,"packetsDropped":0,"msTsbPdDelay":1000,"mbitRate":3.5},"send":{"packets":0}}` + "\n"

	// Cursor at t1 -> must sum ONLY t2 + t3 (packets=500, lost=4, retrans=3, dropped=1)
	delta := ParseSRTLogsSince(logs, t3.Add(time.Second), 30*time.Second, t1, time.Time{})
	if delta.SrcPackets != 500 || delta.SrcLost != 4 || delta.SrcRetrans != 3 || delta.SrcDropped != 1 {
		t.Fatalf("unexpected delta after t1: %+v", delta)
	}
	if delta.SrcMbps != 3.5 || delta.SrcLinkBWMbps != 50.2 || !delta.SrcLastTS.Equal(t3) {
		t.Fatalf("unexpected live rates: mbps=%.2f bw=%.2f ts=%v", delta.SrcMbps, delta.SrcLinkBWMbps, delta.SrcLastTS)
	}

	// Re-polling same log with cursor at t3 -> packet deltas must be 0, while live rate remains 3.5
	repeat := ParseSRTLogsSince(logs, t3.Add(3*time.Second), 30*time.Second, t3, time.Time{})
	if repeat.SrcPackets != 0 || repeat.SrcLost != 0 || repeat.SrcRetrans != 0 || repeat.SrcDropped != 0 {
		t.Fatalf("expected zero duplicate deltas on repeat poll, got %+v", repeat)
	}
	if repeat.SrcMbps != 3.5 || repeat.SrcRTTMs != 191 || !repeat.SrcConnected {
		t.Fatalf("expected live rate preserved between reports, got %+v", repeat)
	}
	_ = t2
}

func TestParseSRTLogsExtendedMetricsAndReconnects(t *testing.T) {
	t0 := time.Date(2026, 10, 22, 1, 40, 0, 0, time.UTC)
	logs1 := "" +
		"2026-10-22T01:40:00Z Accepted SRT source connection from 198.51.100.20:50001\n" +
		`2026-10-22T01:40:02Z {"sid":101,"link":{"rtt":180,"bandwidth":120.5,"maxBandwidth":1000},"recv":{"packets":250,"packetsLost":2,"packetsRetransmitted":2,"packetsDropped":0,"packetsBelated":1,"bytes":340000,"msBuf":215.5,"msTsbPdDelay":1000,"mbitRate":2.8},"send":{"packets":0}}` + "\n"

	first := ParseSRTLogsWithCursors(logs1, t0.Add(3*time.Second), 30*time.Second, ParseCursors{})
	if first.SrcReconnects != 0 {
		t.Fatalf("initial connect should not count as reconnect, got %d", first.SrcReconnects)
	}
	if first.SrcBelated != 1 || first.SrcBytes != 340000 || first.SrcBufMs != 215.5 || first.SrcMaxBWMbps != 1000 {
		t.Fatalf("unexpected extended fields: %+v", first)
	}

	logs2 := logs1 +
		"2026-10-22T01:40:04Z SRT source disconnected\n" +
		"2026-10-22T01:40:06Z Accepted SRT source connection from 198.51.100.20:50002\n" +
		`2026-10-22T01:40:08Z {"sid":102,"link":{"rtt":185,"bandwidth":118.0,"maxBandwidth":1000},"recv":{"packets":250,"packetsLost":0,"packetsRetransmitted":0,"packetsDropped":0,"packetsBelated":0,"bytes":338000,"msBuf":198.0,"msTsbPdDelay":1000,"mbitRate":2.9},"send":{"packets":0}}` + "\n"

	cur := ParseCursors{
		SrcStatsTS: first.SrcLastTS,
		SrcConnTS:  first.SrcConnLastTS,
	}
	second := ParseSRTLogsWithCursors(logs2, t0.Add(9*time.Second), 30*time.Second, cur)
	if second.SrcReconnects != 1 {
		t.Fatalf("expected 1 reconnect after disconnect+accept, got %d", second.SrcReconnects)
	}
	if second.SrcBytes != 338000 || second.SrcBufMs != 198.0 {
		t.Fatalf("unexpected second poll metrics: %+v", second)
	}
}

func TestDemuxDockerStream(t *testing.T) {
	line := []byte("2026-10-22T01:40:01Z hello\n")
	frame := make([]byte, 8+len(line))
	frame[0] = 1
	binary.BigEndian.PutUint32(frame[4:8], uint32(len(line)))
	copy(frame[8:], line)

	if got := DemuxDockerStream(frame); got != string(line) {
		t.Fatalf("DemuxDockerStream = %q, want %q", got, string(line))
	}
}

func TestParseUDPSNMP(t *testing.T) {
	sample := `Ip: Forwarding DefaultTTL
Udp: InDatagrams NoPorts InErrors OutDatagrams RcvbufErrors SndbufErrors InCsumErrors
Udp: 123456 2 7 987654 19 3 0
`
	inErr, rcvErr, sndErr := ParseUDPSNMP(sample)
	if inErr != 7 || rcvErr != 19 || sndErr != 3 {
		t.Fatalf("ParseUDPSNMP = (%d,%d,%d), want (7,19,3)", inErr, rcvErr, sndErr)
	}
}

func TestParseSRTLogsAveragesBurstyIntervals(t *testing.T) {
	// Simulate an ~8.8 Mb/s SRT stream with -stats:250 (~330,000 B per report) where
	// WAN/I-frame bursts make individual 250-packet intervals report 15-21 Mb/s.
	// 10 intervals totaling 3,300,000 bytes over exactly 3.00 seconds = 8.80 Mb/s.
	base := time.Date(2026, 11, 28, 17, 16, 50, 0, time.UTC)
	offsetsMS := []int{0, 140, 620, 770, 1210, 1360, 1820, 1970, 2410, 2870, 3000}
	mbitRates := []float64{8.5, 18.8, 5.5, 17.6, 6.0, 17.6, 5.7, 17.6, 6.0, 5.7, 20.3}
	var logs string
	for i, off := range offsetsMS {
		ts := base.Add(time.Duration(off) * time.Millisecond).Format(time.RFC3339Nano)
		logs += ts + ` {"sid":101,"link":{"rtt":190},"recv":{"packets":250,"bytes":330000,"msBuf":989,"msTsbPdDelay":1000,"mbitRate":` +
			strconv.FormatFloat(mbitRates[i], 'f', 1, 64) + `},"send":{"packets":0}}` + "\n"
	}

	got := ParseSRTLogs(logs, base.Add(4*time.Second), 30*time.Second)
	// Exact byte-averaged rate = 10 * 330,000 * 8 / 3.0 / 1e6 = 8.80 Mb/s (NOT 20.3 Mb/s!)
	if got.SrcMbps < 8.7 || got.SrcMbps > 8.9 {
		t.Fatalf("SrcMbps = %.3f, want ~8.80 (must not spike to last line 20.3)", got.SrcMbps)
	}
}

func TestParseSRTLogsBitrateResetsOnSIDChange(t *testing.T) {
	base := time.Date(2026, 11, 28, 17, 17, 0, 0, time.UTC)
	logs := "" +
		base.Format(time.RFC3339Nano) + ` {"sid":101,"link":{"rtt":190},"recv":{"packets":250,"bytes":330000,"mbitRate":8.5},"send":{"packets":0}}` + "\n" +
		// 10s later, new session SID 202 starts with 3 reports spanning 1.0s (2 * 500,000 B / 1.0s = 8.0 Mb/s)
		base.Add(10*time.Second).Format(time.RFC3339Nano) + ` {"sid":202,"link":{"rtt":190},"recv":{"packets":250,"bytes":500000,"mbitRate":12.0},"send":{"packets":0}}` + "\n" +
		base.Add(10500*time.Millisecond).Format(time.RFC3339Nano) + ` {"sid":202,"link":{"rtt":190},"recv":{"packets":250,"bytes":500000,"mbitRate":8.0},"send":{"packets":0}}` + "\n" +
		base.Add(11*time.Second).Format(time.RFC3339Nano) + ` {"sid":202,"link":{"rtt":190},"recv":{"packets":250,"bytes":500000,"mbitRate":8.0},"send":{"packets":0}}` + "\n"

	got := ParseSRTLogs(logs, base.Add(12*time.Second), 30*time.Second)
	if got.SrcMbps < 7.9 || got.SrcMbps > 8.1 {
		t.Fatalf("SrcMbps after SID change = %.3f, want ~8.00", got.SrcMbps)
	}
}
