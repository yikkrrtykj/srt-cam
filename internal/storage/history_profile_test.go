package storage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/yikkrrtykj/srt-cam/internal/model"
)

// BenchmarkHistoryQualification measures the three supported qualification windows.
func BenchmarkHistoryQualification(b *testing.B) {
	ctx := context.Background()
	store, err := openStore(filepath.Join(b.TempDir(), "telemetry.db"), false)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { store.Close() })
	const start, span = timelineFixtureStart, int64(86400)
	samples := make([]model.ChannelSample, 0, span/2+60)
	for offset := int64(0); offset < span+120; offset += 2 {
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
		from, to := start, start+window-1
		width := timelineBucketWidth(from, to, 900)
		if historyLookback(width) > 0 {
			if err := store.warmHistory(ctx, historyKey{"node", "bench"}, from, to, width, 0); err != nil {
				b.Fatal(err)
			}
		}
		for _, strategy := range []string{"legacy", "sql", "go-stream", "rollup", "refresh"} {
			b.Run(fmt.Sprintf("%s/%ds", strategy, window), func(b *testing.B) {
				b.ReportAllocs()
				begin, finish := from, to
				if strategy == "refresh" {
					shift := int64(60)
					if window >= 86400 {
						shift = 120
					}
					begin, finish = from+shift, to+shift
				}
				for i := 0; i < b.N; i++ {
					var packets int64
					var err error
					if strategy == "go-stream" {
						packets, err = measureGoStream(ctx, store, begin, finish)
					} else {
						var rows []model.ChannelSample
						switch strategy {
						case "legacy":
							rows, err = store.queryChannelTimeline(ctx, "node", "bench", begin, finish, 900, channelBucketsSQL)
						case "sql":
							rows, err = store.queryChannelTimeline(ctx, "node", "bench", begin, finish, 900, historyBucketsSQL)
						default:
							rows, err = store.QueryChannelTimeline(ctx, "node", "bench", begin, finish, 900)
						}
						for _, r := range rows {
							packets += r.SrcPackets
						}
					}
					if err != nil {
						b.Fatal(err)
					}
					if packets != window/2*100 {
						b.Fatalf("%ds packet total=%d", window, packets)
					}
				}
			})
		}
	}
}

// This prototype measures indexed row transfer, JSON decode and bucket
// accumulation for a subset of the contract, so it is a lower bound for Go.
func measureGoStream(ctx context.Context, store *Store, from, to int64) (int64, error) {
	rows, err := store.db.QueryContext(ctx, "SELECT ts, src_packets, v4_ext_json FROM channel_samples WHERE node_id = 'node' AND channel_id = 'bench' AND ts BETWEEN ? AND ? ORDER BY ts, rowid", from, to)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	width := max(int64(1), (to-from)/900)
	var packets, groupDrops int64
	var epoch, bucketPackets int64
	for rows.Next() {
		var ts, n int64
		var ext string
		if err := rows.Scan(&ts, &n, &ext); err != nil {
			return 0, err
		}
		if next := ts / width; next != epoch {
			packets += bucketPackets
			epoch, bucketPackets = next, 0
		}
		bucketPackets += n
		var sample model.ChannelSample
		decodeV4Ext([]byte(ext), &sample)
		if group := sample.EgressBonding; group != nil && group.NativeGroup.GroupDropPkts != nil {
			groupDrops += *group.NativeGroup.GroupDropPkts
		}
	}
	if groupDrops <= 0 {
		return 0, fmt.Errorf("fixture contained no group evidence")
	}
	return packets + bucketPackets, rows.Err()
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
		{"legacy", channelBucketsSQL, []any{95, 95, "node", "bench", from, to}},
		{"sql", historyBucketsSQL, []any{95, 95, "node", "bench", from, to}},
	} {
		rows, err := s.db.Query("EXPLAIN QUERY PLAN "+q.sql, q.args...)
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

func TestHistorySQLParity(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	start := timelineFixtureStart + 17
	var rows []model.ChannelSample
	for i := 0; i < 500; i++ {
		ts := start + int64(i)*2
		s := timelineSample(ts, "bench")
		s.SrcMbps = float64(i%17) / 3
		s.DstRTTMs = float64(i % 42)
		s.AppConservationKnown = true
		s.AppIntervalAccounting = &model.AppIntervalAccounting{}
		s.RelayIntervalBounds = &model.RelayIntervalBounds{FromMs: (ts - 2) * 1000, ToMs: ts * 1000}
		if i%3 == 0 {
			s.IngestBonding = timelineGroup(i/15+1, int64(i%7))
		}
		if i%7 == 0 {
			s.EgressTS = &model.TSContinuitySample{HasTSLock: true, TSPackets: 1800, CCErrors: int64(i % 5)}
			s.FaultCode = model.FaultTSContinuityError
			s.FaultSummary = fmt.Sprint(i)
		}
		if i%11 == 0 {
			s.ProtocolCountersVersion = 0
			s.AppIntervalAccounting, s.RelayIntervalBounds = nil, nil
		}
		if i%13 == 0 {
			s.HasNativeStats, s.StatsStale, s.StatsStatus = false, true, "stale"
			s.FaultCode = model.FaultStatsStale
		}
		if i%17 == 0 {
			s.InstanceID = "second"
		}
		if i%19 == 0 && i > 0 {
			s.Timestamp -= 2 // equal timestamp is ordered by insertion row ID
		}
		rows = append(rows, s)
	}
	if err := store.InsertSamples(ctx, model.HostSample{Timestamp: start, NodeID: "node"}, rows); err != nil {
		t.Fatal(err)
	}
	for _, window := range [][3]int64{{start, start + 400, 5}, {start + 1, start + 930, 20}, {start + 30, start + 998, 100}} {
		original, err := store.queryChannelTimeline(ctx, "node", "bench", window[0], window[1], int(window[2]), channelBucketsSQL)
		if err != nil {
			t.Fatal(err)
		}
		got, err := store.queryChannelTimeline(ctx, "node", "bench", window[0], window[1], int(window[2]), historyBucketsSQL)
		if err != nil {
			t.Fatal(err)
		}
		streamed, err := queryChannelIntervalStream(ctx, store.reader, "node", "bench", window[0], window[1], timelineBucketWidth(window[0], window[1], int(window[2])))
		if err != nil {
			t.Fatal(err)
		}
		if len(original) != len(got) || len(original) != len(streamed) {
			t.Fatalf("point count: want %d got sql=%d stream=%d", len(original), len(got), len(streamed))
		}
		for i := range original {
			if !reflect.DeepEqual(original[i], got[i]) {
				t.Fatalf("window %v point %d sql differs from V4.0.2", window, i)
			}
			if !reflect.DeepEqual(original[i], streamed[i]) {
				t.Fatalf("window %v point %d stream differs from V4.0.2\nwant: %+v\ngot:  %+v", window, i, original[i], streamed[i])
			}
		}
	}
}
