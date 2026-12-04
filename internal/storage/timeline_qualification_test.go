package storage

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/yikkrrtykj/srt-cam/internal/model"
)

func TestTimelineBondingAndMixedProtocolEvidence(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	var samples []model.ChannelSample
	ingressDrops, egressDrops := []int64{12, 8, 5, 0}, []int64{5, 8, 12, 0}
	for i := range ingressDrops {
		ts := timelineFixtureStart + int64(i)
		bonding := timelineSample(ts, "bonding")
		bonding.IngestBonding = timelineGroup(12+i/2, ingressDrops[i])
		bonding.EgressBonding = timelineGroup(20+i/2, egressDrops[i])
		if i == 2 {
			bonding.InstanceID = "instance-b"
		}
		if i == 3 {
			bonding.InstanceID = "instance-b"
		}
		samples = append(samples, bonding)

		mixed := timelineSample(ts, "mixed")
		switch i {
		case 0:
			mixed.ProtocolCountersVersion = 0
			mixed.SrcLost, mixed.SrcRetrans = 9, 11
			mixed.IngestStats = &model.LegTelemetry{Status: "unsupported"}
		case 1:
			mixed.IngestBonding = timelineGroup(45, 7)
			mixed.SrcDropped = 7 // Compatibility field also carries the group event.
		case 2:
			mixed.SrcLost, mixed.SrcRetrans, mixed.SrcDropped = 3, 4, 1
			mixed.EgressBonding = timelineGroup(46, 70)
			mixed.EgressBonding.NativeGroup.Valid = false
		case 3:
			mixed.SrcLost, mixed.SrcRetrans = 1, 2
			mixed.EgressBonding = timelineGroup(47, 6)
		}
		samples = append(samples, mixed)
	}
	if err := store.InsertSamples(ctx, model.HostSample{Timestamp: timelineFixtureStart, NodeID: "node"}, samples); err != nil {
		t.Fatal(err)
	}
	for _, span := range []int64{3600, 86400} {
		t.Run(fmt.Sprint(span), func(t *testing.T) {
			query := func(channel string) model.ChannelSample {
				t.Helper()
				rows, err := store.QueryChannelTimeline(ctx, "node", channel, timelineFixtureStart, timelineFixtureStart+span, 300)
				if err != nil || len(rows) != 1 || rows[0].TimelineBucket == nil {
					t.Fatalf("expected a downsampled bucket for %s, rows=%d err=%v", channel, len(rows), err)
				}
				return rows[0]
			}
			group := query("bonding")
			for _, evidence := range []model.TimelineLegEvidence{group.TimelineBucket.IngestEvidence, group.TimelineBucket.EgressEvidence} {
				if evidence.GroupDropSamples != 4 || evidence.GroupDropPkts == nil || *evidence.GroupDropPkts != 25 ||
					evidence.ComparableSamples != 0 || evidence.SingleDropped != nil {
					t.Fatalf("group should sum four observed deltas, got %+v", evidence)
				}
			}
			if !group.TimelineBucket.InstanceChanged || group.IngestBonding.GroupID != 13 ||
				*group.IngestBonding.NativeGroup.GroupDropPkts != 0 || *group.EgressBonding.NativeGroup.GroupDropPkts != 0 {
				t.Fatal("latest snapshot and engine-boundary metadata must remain independent of interval totals")
			}
			mixed := query("mixed")
			in, out := mixed.TimelineBucket.IngestEvidence, mixed.TimelineBucket.EgressEvidence
			if mixed.ProtocolCountersVersion != 0 || in.SingleSamples != 3 || in.ComparableSamples != 2 ||
				in.SingleLost == nil || *in.SingleLost != 13 || in.SingleRetrans == nil || *in.SingleRetrans != 17 ||
				in.SingleDropped == nil || *in.SingleDropped != 1 || in.GroupDropPkts == nil || *in.GroupDropPkts != 7 ||
				out.GroupSamples != 2 || out.GroupDropSamples != 1 || out.GroupDropPkts == nil || *out.GroupDropPkts != 6 {
				t.Fatalf("mixed version, mode or partial group data lost its evidence: in=%+v out=%+v version=%d", in, out, mixed.ProtocolCountersVersion)
			}
		})
	}
}

func TestTimelineRetainsPartialProtocolAndTSBeforeMissingSamples(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	const start = timelineFixtureStart
	for _, channel := range []string{"partial-error", "partial-clean", "unsupported"} {
		rows := make([]model.ChannelSample, 4)
		for i := range rows {
			row := timelineSample(start+int64(i), channel)
			if i%2 == 1 {
				row.HasNativeStats = false
				row.StatsStatus = "unavailable"
			} else {
				row.SrcLost = 2
				row.DstLost = 1
				row.EgressStats = &model.LegTelemetry{Status: "unavailable"}
				if channel != "unsupported" {
					row.IngestTS = &model.TSContinuitySample{TSPackets: 100, HasTSLock: true}
				}
			}
			if channel == "partial-error" && i == 0 {
				row.IngestTS.CCErrors = 3
			}
			rows[i] = row
		}
		if err := store.InsertSamples(ctx, model.HostSample{Timestamp: start, NodeID: "node"}, rows); err != nil {
			t.Fatal(err)
		}
		got, err := store.QueryChannelTimeline(ctx, "node", channel, start, start+3600, 300)
		if err != nil || len(got) != 1 {
			t.Fatalf("%s: rows=%d, error=%v", channel, len(got), err)
		}
		sample := got[0]
		bucket := sample.TimelineBucket
		ev := bucket.IngestEvidence
		if sample.HasNativeStats || bucket.NativeSamples != 2 || ev.ComparableSamples != 2 ||
			ev.SingleLost == nil || *ev.SingleLost != 4 || bucket.Samples != 4 {
			t.Fatalf("%s: earlier observations did not survive the missing representative: %+v", channel, bucket)
		}
		out := bucket.EgressEvidence
		if out.SingleSamples != 0 || out.SingleLost == nil || *out.SingleLost != 2 || out.SingleDropped != nil {
			t.Fatalf("%s: one known positive metric must not invent a zero for another: %+v", channel, out)
		}
		if channel == "unsupported" {
			if ev.TSObservedSamples != 0 || bucket.IngestTS != nil {
				t.Fatalf("unsupported TS must remain unknown: %+v", bucket)
			}
		} else {
			wantErrors := int64(0)
			if channel == "partial-error" {
				wantErrors = 3
			}
			if ev.TSObservedSamples != 2 || bucket.IngestTS == nil || bucket.IngestTS.TSPackets != 200 ||
				bucket.IngestTS.CCErrors != wantErrors || sample.IngestTS != nil {
				t.Fatalf("%s: historical TS was obscured by the latest missing sample: %+v", channel, bucket)
			}
		}
	}
}
