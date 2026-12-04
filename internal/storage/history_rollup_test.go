package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/yikkrrtykj/srt-cam/internal/model"
)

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
