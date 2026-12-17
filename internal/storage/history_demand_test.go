package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/yikkrrtykj/srt-cam/internal/model"
)

func TestHistoryColdDayFillsOnlyCompleteRequestedBuckets(t *testing.T) {
	// Each resolution starts from a cold database, with its own bounded
	// lifetime. The peer case should not inherit time spent running the
	// browser case's raw reference scans under the race detector.
	to := time.Now().Unix()/96*96 - 7
	t.Run("browser_96s", func(t *testing.T) { checkColdDay(t, to-86400, to, 96) })
	t.Run("peer_95s", func(t *testing.T) { checkColdDay(t, to-86399, to, 95) })
}

func checkColdDay(t *testing.T, lo, to, width int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := openStore(filepath.Join(t.TempDir(), "cold.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	from := to - 86400
	if got := timelineBucketWidth(lo, to, 900); got != width {
		t.Fatalf("bucket width = %d, want %d", got, width)
	}
	key := historyKey{"node", "bench"}
	var rows []model.ChannelSample
	for ts := from - 100; ts <= to+100; ts += 41 {
		point := timelineSample(ts, key.channel)
		point.SrcPackets = ts%120 + 1
		rows = append(rows, point)
	}
	if err := s.InsertSamples(ctx, model.HostSample{Timestamp: to, NodeID: key.node}, rows); err != nil {
		t.Fatal(err)
	}
	s.startHistoryWorker() // Simulate a restart with raw data but no collector ticks.
	check := func() {
		t.Helper()
		got, err := s.QueryChannelTimeline(ctx, key.node, key.channel, lo, to, 900)
		if err != nil {
			t.Fatalf("rollup query: %v", err)
		}
		raw, err := s.queryChannelTimeline(ctx, key.node, key.channel, lo, to, 900, historyBucketsSQL)
		if err != nil {
			t.Fatalf("raw reference: %v", err)
		}
		a, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a, b) {
			t.Errorf("warm and raw differ at [%d,%d]", lo, to)
		}
		var unrelated int
		if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM history_rollup_v1 WHERE bucket_seconds<>? OR bucket_ts<? OR bucket_ts+bucket_seconds>?", width, lo, to+1).Scan(&unrelated); err != nil || unrelated != 0 {
			t.Errorf("cached partial or unrelated buckets: %d %v", unrelated, err)
		}
	}
	check()
	first, last := fullHistoryBuckets(lo, to, width)
	var n int64
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM history_rollup_v1 WHERE bucket_seconds=?", width).Scan(&n); err != nil || n != (last-first)/width+1 {
		t.Errorf("%ds full buckets after cold query = %d, want %d: %v", width, n, (last-first)/width+1, err)
	}
	// Simulate a late write by an older controller. Reuse must honor the
	// SQLite trigger even if only a single bucket has changed.
	result, err := s.db.ExecContext(ctx, "UPDATE channel_samples SET src_packets=999 WHERE ts BETWEEN ? AND ?", first, first+width-1)
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := result.RowsAffected(); err != nil || rows == 0 {
		t.Fatalf("late write changed %d samples: %v", rows, err)
	}
	check()
}

func TestHistoryNearbyDayJoinsQueuedAndRunningFill(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s, err := openStore(filepath.Join(t.TempDir(), "nearby.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	to := time.Now().Unix()/96*96 - 5
	from := to - 86400
	key := historyKey{"node", "day"}
	var rows []model.ChannelSample
	for _, ts := range []int64{from, from + 200, to - 10, to, to + 1} {
		rows = append(rows, timelineSample(ts, key.channel))
	}
	if err := s.InsertSamples(ctx, model.HostSample{Timestamp: to, NodeID: key.node}, rows); err != nil {
		t.Fatal(err)
	}
	h := &historyWorker{demand: make(chan historyDemand, 1), done: make(chan struct{})}
	s.history = h
	defer func() { s.history = nil }()
	request := func(job historyDemand, covered int) *historyDemand {
		t.Helper()
		tx, err := s.reader.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		return s.requestHistoryFill(ctx, tx, job, covered)
	}
	day := historyDemand{key: key, from: from, to: to, bucket: 96}
	current := request(day, 0)
	if current == nil {
		t.Fatal("expected a cold day request")
	}
	shifted := historyDemand{key: key, from: from + 1, to: to + 1, bucket: 96}
	joined := request(shifted, 0)
	if joined == nil || joined.done != current.done || !joined.deadline.Equal(current.deadline) {
		t.Fatal("adjacent window fell back to raw while the same fill was queued")
	}
	for _, other := range []historyDemand{
		{key: historyKey{"other", "day"}, from: from, to: to, bucket: 96},
		{key: historyKey{"node", "other"}, from: from, to: to, bucket: 96},
		{key: key, from: from + 1, to: to, bucket: 95},
		{key: key, from: from - 300, to: to - 300, bucket: 96},
		{key: key, from: from, to: to, bucket: 96, refresh: []int64{from + 5}},
	} {
		if request(other, 0) != nil {
			t.Fatalf("unrelated work joined a full queue: %+v", other)
		}
	}
	running := <-h.demand
	writer, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	joined = request(shifted, 600)
	if err := writer.Rollback(); err != nil {
		t.Fatal(err)
	}
	if joined == nil || joined.done != running.done || len(h.demand) != 0 {
		t.Fatal("a running fill must be reusable without taking another writer slot")
	}
	// An intermediate range overlaps both fills. Wait for the first one,
	// not the second job still waiting for the worker.
	distant := historyDemand{key: key, from: from - 160, to: to - 160, bucket: 96}
	if queued := request(distant, 0); queued == nil || queued.done == running.done || len(h.demand) != 1 {
		t.Fatal("expected a separate queued fill for a more distant day")
	}
	middle := historyDemand{key: key, from: from - 80, to: to - 80, bucket: 96}
	if joined := request(middle, 600); joined == nil || joined.done != running.done {
		t.Fatal("reader joined the queue instead of the running fill")
	}
	// Each reader still takes a fresh snapshot and clips its own edges.
	s.fillRequestedHistory(ctx, running)
	queued := <-h.demand
	if joined := request(middle, 600); joined == nil || joined.done != queued.done {
		t.Fatal("finishing one fill lost the queued fill")
	}
	h.finishDemand(queued)
	for _, tc := range []struct {
		window historyDemand
		first  int64
	}{{day, from}, {shifted, from + 200}} {
		window := tc.window
		points, err := s.QueryChannelTimeline(ctx, key.node, key.channel, window.from, window.to, 900)
		if err != nil || len(points) == 0 || points[0].TimelineBucket.LatestTS != tc.first ||
			points[len(points)-1].TimelineBucket.LatestTS != window.to {
			t.Fatalf("wrong edges for %d..%d: %d points, %v", window.from, window.to, len(points), err)
		}
	}
	if request(shifted, 600) != nil {
		t.Fatal("completed fill still registered")
	}
}

func TestHistoryFillAdmissionAndCancellation(t *testing.T) {
	s, err := openStore(filepath.Join(t.TempDir(), "queue.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	to := time.Now().Unix() - 5
	from := to - 86400
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	rows := []model.ChannelSample{timelineSample(from+150, "day"), timelineSample(to-120, "new"), timelineSample(from-3*86400+150, "old")}
	if err := s.InsertSamples(ctx, model.HostSample{Timestamp: to, NodeID: "node"}, rows); err != nil {
		t.Fatal(err)
	}
	// Hold the worker at the queue boundary so this test controls when a
	// cancelled HTTP request's fill completes.
	h := &historyWorker{demand: make(chan historyDemand, 1), done: make(chan struct{})}
	s.history = h
	defer func() { s.history = nil }()
	query := func(ch string, lo, hi int64) {
		t.Helper()
		points, e := s.QueryChannelTimeline(ctx, "node", ch, lo, hi, 900)
		if e != nil || len(points) != 1 {
			t.Fatalf("raw fallback %s: %v, %d rows", ch, e, len(points))
		}
		if len(h.demand) != 0 {
			t.Fatal("unexpected work queued")
		}
	}
	query("new", from, to)
	query("old", from-3*86400, to-3*86400)
	writer, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	query("day", from, to)
	if err := writer.Rollback(); err != nil {
		t.Fatal(err)
	}
	req, cancel := context.WithCancel(ctx)
	defer cancel()
	finished := make(chan error, 1)
	go func() { _, err := s.QueryChannelTimeline(req, "node", "day", from, to, 900); finished <- err }()
	var job historyDemand
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case job = <-h.demand:
	}
	// Both read slots must still be usable while this request is waiting.
	a, err := s.reader.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.reader.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	b.Close()
	cancel()
	if err := <-finished; err != context.Canceled {
		t.Fatalf("cancelled request returned %v", err)
	}
	if job.key != (historyKey{"node", "day"}) || job.bucket != 96 {
		t.Fatalf("wrong job: %+v", job)
	}
	tx, err := s.reader.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	other := s.requestHistoryFill(ctx, tx, historyDemand{key: job.key, from: from + 1, to: to + 1, bucket: 96}, 0)
	if other == nil || other.done != job.done || len(h.demand) != 0 {
		t.Fatal("cancelling the first reader discarded the shared fill")
	}
	h.finishDemand(job)
}
