package storage

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/yikkrrtykj/srt-cam/internal/model"
)

const timelineFixtureStart int64 = 1728000000

func timelineSample(ts int64, channel string) model.ChannelSample {
	return model.ChannelSample{
		Timestamp: ts, NodeID: "node", ChannelID: channel, Mode: model.ModeSRTRelay, ProcessState: "running",
		InstanceID: "instance-a", HasNativeStats: true, StatsStatus: "ok", ProtocolCountersVersion: 1,
		IngestStats: &model.LegTelemetry{Status: "ok"}, EgressStats: &model.LegTelemetry{Status: "ok"},
		SrcConnected: true, DstConnected: true, SrcPackets: 100, DstPackets: 100,
		SrcProtocolPackets: 100, DstProtocolPackets: 100, SrcMbps: 20, DstMbps: 20,
	}
}

func timelineGroup(id int, drops int64) *model.BondingGroupStatus {
	return &model.BondingGroupStatus{
		Enabled: true, Valid: true, GroupID: id, PathTotalDropped: 1000,
		NativeGroup: model.GroupNativeStatsStatus{Supported: true, Valid: true, GroupDropPkts: &drops},
	}
}

// BenchmarkTimelineQueryQualification is copied to the reviewed base for a same-host comparison.
func BenchmarkTimelineQueryQualification(b *testing.B) {
	ctx := context.Background()
	store, err := Open(filepath.Join(b.TempDir(), "telemetry.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { store.Close() })
	const start, span = timelineFixtureStart, int64(86400)
	samples := make([]model.ChannelSample, 0, span/2)
	for offset := int64(0); offset < span; offset += 2 {
		entry := timelineSample(start+offset, "bench")
		entry.SrcLost, entry.DstLost = 1, 2
		entry.IngestTS = &model.TSContinuitySample{TSPackets: 1700, HasTSLock: true}
		entry.EgressTS = entry.IngestTS
		if offset%6 == 0 {
			entry.EgressBonding = timelineGroup(7, 1)
		}
		entry.AppConservationKnown = true
		entry.AppIntervalAccounting = &model.AppIntervalAccounting{}
		entry.RelayIntervalBounds = &model.RelayIntervalBounds{FromMs: (entry.Timestamp - 2) * 1000, ToMs: entry.Timestamp * 1000}
		samples = append(samples, entry)
	}
	if err := store.InsertSamples(ctx, model.HostSample{Timestamp: start, NodeID: "node"}, samples); err != nil {
		b.Fatal(err)
	}
	for _, window := range []int64{3600, span} {
		b.Run(fmt.Sprintf("%ds", window), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				rows, err := store.QueryChannelTimeline(ctx, "node", "bench", start, start+window-1, 900)
				if err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				var packets int64
				for _, r := range rows {
					packets += r.SrcPackets
				}
				if packets != window/2*100 {
					b.Fatalf("%ds packet total=%d", window, packets)
				}
				b.StartTimer()
			}
		})
	}
}
