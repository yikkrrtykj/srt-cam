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
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := openStore(filepath.Join(t.TempDir(), "cold.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	to := time.Now().Unix()/96*96 - 7
	from := to - 86400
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
	check := func(lo, hi int64) {
		t.Helper()
		got, err := s.QueryChannelTimeline(ctx, key.node, key.channel, lo, hi, 900)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := s.queryChannelTimeline(ctx, key.node, key.channel, lo, hi, 900, historyBucketsSQL)
		if err != nil {
			t.Fatal(err)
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
			t.Errorf("warm and raw differ at [%d,%d]", lo, hi)
		}
	}
	for _, lo := range []int64{from, from + 1} {
		check(lo, to)
		width := timelineBucketWidth(lo, to, 900)
		first, last := fullHistoryBuckets(lo, to, width)
		var n int64
		if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM history_rollup_v1 WHERE bucket_seconds=?", width).Scan(&n); err != nil || n != (last-first)/width+1 {
			t.Errorf("%ds full buckets after cold query = %d, want %d: %v", width, n, (last-first)/width+1, err)
		}
		// Simulate a late write by an older controller. Reuse must honor the
		// SQLite trigger even if only a single bucket has changed.
		if _, err := s.db.ExecContext(ctx, "UPDATE channel_samples SET src_packets=999 WHERE ts BETWEEN ? AND ?", first, first+width-1); err != nil {
			t.Fatal(err)
		}
		check(lo, to)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM history_rollup_v1 WHERE bucket_ts<? OR bucket_ts+bucket_seconds>?", from, to+1).Scan(&n); err != nil || n != 0 {
		t.Errorf("cached partial or unrelated buckets: %d %v", n, err)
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
	close(job.done)
}
