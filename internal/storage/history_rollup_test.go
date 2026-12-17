package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/yikkrrtykj/srt-cam/internal/model"
)

func TestHistoryIdleEvidenceAndOlderRollups(t *testing.T) {
	ctx := context.Background()
	s, err := openStore(filepath.Join(t.TempDir(), "idle.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const width = int64(96)
	start := (time.Now().Unix()/width - 6) * width
	key := historyKey{"node", "idle"}
	var samples []model.ChannelSample
	for i := range 5 {
		healthy := timelineSample(start+int64(i)*width, key.channel)
		healthy.SrcLost = 4
		gap := timelineSample(healthy.Timestamp+2, key.channel)
		gap.SrcConnected, gap.DstConnected = false, false
		gap.SrcPackets, gap.SrcProtocolPackets, gap.SrcMbps = 0, 0, 0
		gap.DstPackets, gap.DstProtocolPackets, gap.DstMbps = 0, 0, 0
		gap.IngestStats.Status, gap.EgressStats.Status = "unavailable", "unavailable"
		switch i {
		case 1:
			gap.SrcPackets, gap.SrcProtocolPackets, gap.SrcBytes, gap.SrcLost = 900, 900, 1184400, 10
		case 2:
			gap.EgressStats.Status = "stale"
		case 3:
			gap.IngestStats.Status, gap.DstNAKCount = "invalid", 1
		case 4:
			gap.SrcConnected, gap.DstBytes = true, 1
		}
		samples = append(samples, healthy, gap)
	}
	if err := s.InsertSamples(ctx, model.HostSample{Timestamp: start, NodeID: key.node}, samples); err != nil {
		t.Fatal(err)
	}
	end := start + 5*width - 1
	check := func(stage string) {
		t.Helper()
		got, err := s.queryHistoryRollups(ctx, key.node, key.channel, start, end, width)
		if err != nil || len(got) != 5 {
			t.Fatalf("%s: rows=%d err=%v", stage, len(got), err)
		}
		for i, want := range [][2]int{{1, 1}, {0, 1}, {1, 0}, {0, 0}, {0, 0}} {
			b := got[i].TimelineBucket
			in, out := b.IngestEvidence, b.EgressEvidence
			if in.ComparableSamples != 1 || out.ComparableSamples != 1 || in.IdleSamples == nil || out.IdleSamples == nil ||
				*in.IdleSamples != want[0] || *out.IdleSamples != want[1] {
				t.Fatalf("%s: bucket %d lost independent coverage: in=%+v out=%+v", stage, i, in, out)
			}
		}
		if lost := got[1].TimelineBucket.IngestEvidence.SingleLost; lost == nil || *lost != 14 {
			t.Fatalf("%s: positive loss evidence lost", stage)
		}
	}
	check("raw")
	if err := s.warmHistory(ctx, key, start, end, width, 0); err != nil {
		t.Fatal(err)
	}
	check("warm")
	// A pre-upgrade rollup does not say which noncomparable samples were idle.
	if _, err := s.db.ExecContext(ctx, `UPDATE history_rollup_v1 SET sample_json = CAST(json_remove(
		CAST(sample_json AS TEXT), '$.timeline_bucket.ingest_evidence.idle_samples',
		'$.timeline_bucket.egress_evidence.idle_samples') AS BLOB) WHERE bucket_ts < ?`, end-width); err != nil {
		t.Fatal(err)
	}
	check("read-only fallback")
	s.startHistoryWorker()
	check("upgrade")
	var upgraded int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM history_rollup_v1 WHERE
		json_type(CAST(sample_json AS TEXT), '$.timeline_bucket.ingest_evidence.idle_samples') = 'integer' AND
		json_type(CAST(sample_json AS TEXT), '$.timeline_bucket.egress_evidence.idle_samples') = 'integer'`).Scan(&upgraded); err != nil || upgraded != 5 {
		t.Fatalf("old cache still needs raw fallback: %d/5 upgraded, %v", upgraded, err)
	}
	check("hot after upgrade")
	// An overlapping request may have queued the same repair before the
	// first one finished. Its turn on the worker must be a no-op.
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_duplicate BEFORE INSERT ON history_rollup_v1
		BEGIN SELECT RAISE(ABORT, 'duplicate cache rewrite'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.warmHistoryBatch(ctx, key, start, end-width+1, width, true); err != nil {
		t.Errorf("queued refresh rewrote current buckets: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER reject_duplicate`); err != nil {
		t.Fatal(err)
	}
	// Preserve the right key and timestamp but lose all coverage metadata.
	if _, err := s.db.ExecContext(ctx, `UPDATE history_rollup_v1 SET sample_json = CAST(json_set(
		CAST(sample_json AS TEXT), '$.timeline_bucket', json('{}')) AS BLOB) WHERE bucket_ts = ?`, start); err != nil {
		t.Fatal(err)
	}
	check("empty metadata")
}

func TestHistoryRollupParityAndInvalidation(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "timeline.db")
	s, err := openStore(path, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	const start = timelineFixtureStart
	var samples []model.ChannelSample
	for i := 0; i <= 1800; i++ {
		ts := start + int64(i)*2
		if i%23 >= 12 && i%23 < 16 {
			continue
		}
		row := timelineSample(ts, "bench")
		row.AppConservationKnown = true
		row.RelayIntervalBounds = &model.RelayIntervalBounds{FromMs: (ts - 2) * 1000, ToMs: ts * 1000}
		row.QueueDropClasses = &model.QueueDropClasses{WaitingPkts: int64(i % 5)}
		row.AppIntervalAccounting = &model.AppIntervalAccounting{}
		if i%4 == 0 {
			row.IngestBonding = timelineGroup(i/31+1, int64(i%7))
		}
		if i%7 == 0 {
			row.EgressTS = &model.TSContinuitySample{HasTSLock: true, TSPackets: 100, CCErrors: int64(i % 5)}
			row.FaultCode = model.FaultTSContinuityError
			row.FaultSummary = fmt.Sprint(i)
		}
		if i%13 == 0 {
			row.HasNativeStats, row.StatsStale, row.StatsStatus = false, true, "stale"
		}
		if i%17 == 0 {
			row.InstanceID = "new"
		}
		samples = append(samples, row)
	}
	if err := s.InsertSamples(ctx, model.HostSample{Timestamp: start, NodeID: "node"}, samples); err != nil {
		t.Fatal(err)
	}
	key := historyKey{"node", "bench"}
	check := func(from, to int64) {
		t.Helper()
		want, err := s.queryChannelTimeline(ctx, key.node, key.channel, from, to, 900, channelBucketsSQL)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.QueryChannelTimeline(ctx, key.node, key.channel, from, to, 900)
		if err != nil {
			t.Fatal(err)
		}
		if len(want) != len(got) {
			t.Fatalf("expected %d points, got %d", len(want), len(got))
		}
		for i := range want {
			a, err := json.Marshal(want[i])
			if err != nil {
				t.Fatal(err)
			}
			b, err := json.Marshal(got[i])
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(a, b) {
				t.Fatalf("history differs at bucket %d\nwant %s\ngot %s", want[i].Timestamp, a, b)
			}
		}
	}

	check(start, start+3600) // No preaggregation yet.
	if err := s.warmHistory(ctx, key, start, start+3600, 4, 0); err != nil {
		t.Fatal(err)
	}
	var covered int
	if err := s.db.QueryRow("SELECT count(*) FROM history_rollup_v1").Scan(&covered); err != nil || covered != 900 {
		t.Fatalf("expected 900 completed rollups, got %d: %v", covered, err)
	}
	check(start, start+3600)
	check(start+1, start+3601)
	check(start+5, start+3605)

	late := timelineSample(start+4, key.channel)
	late.SrcPackets = 699
	if err := s.InsertSamples(ctx, model.HostSample{Timestamp: start + 3602, NodeID: key.node}, []model.ChannelSample{late}); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow("SELECT count(*) FROM history_rollup_v1 WHERE bucket_ts = ?", late.Timestamp).Scan(&covered); err != nil || covered != 0 {
		t.Fatalf("late insertion left a stale derived bucket: %d %v", covered, err)
	}
	check(start, start+3600)

	// A new process can use the remaining durable entries.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = openStore(path, false)
	if err != nil {
		t.Fatal(err)
	}
	check(start+1, start+3601)
	if _, err := s.PruneOlderThan(ctx, start+11); err != nil {
		t.Fatal(err)
	}
	check(start+1, start+3601)
}
