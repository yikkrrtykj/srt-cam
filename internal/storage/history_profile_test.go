package storage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/yikkrrtykj/srt-cam/internal/model"
)

// BenchmarkHistoryQualification measures the three supported qualification windows.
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
	for _, window := range []int64{300, 3600, span} {
		b.Run(fmt.Sprintf("%ds", window), func(b *testing.B) {
			b.ReportAllocs()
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


func TestHistoryQueryPlan(t *testing.T) {
	if os.Getenv("SRT_HISTORY_QUALIFY") == "" {
		t.Skip("qualification report")
	}
	s, err := Open(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var version string
	if err := s.db.QueryRow("SELECT sqlite_version()").Scan(&version); err != nil {
		t.Fatal(err)
	}
	t.Logf("SQLite %s", version)
	const from, to = timelineFixtureStart, timelineFixtureStart + 86399
	for _, q := range []struct {
		name string
		sql  string
		args []any
	}{
		{"raw", channelRowsSQL, []any{"node", "bench", from, to}},
		{"bucket", channelBucketsSQL, []any{95, 95, "node", "bench", from, to}},
	} {
		rows, err := s.db.Query("EXPLAIN QUERY PLAN " + q.sql, q.args...)
		if err != nil {
			t.Fatal(err)
		}
		t.Log(q.name)
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			t.Logf("%d %d %s", id, parent, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
}
