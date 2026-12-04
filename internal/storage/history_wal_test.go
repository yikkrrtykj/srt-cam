package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/yikkrrtykj/srt-cam/internal/model"
)

func TestHistoryReadPool(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := Open(filepath.Join(t.TempDir(), "history test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.reader == s.db || s.reader.Stats().MaxOpenConnections != 2 || s.db.Stats().MaxOpenConnections != 1 {
		t.Fatal("reader and writer pools are not separately bounded")
	}
	var mode string
	if err := s.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("expected WAL, got %q: %v", mode, err)
	}
	if _, err := s.reader.ExecContext(ctx, "CREATE TABLE unexpected_writer (x INTEGER)"); err == nil {
		t.Fatal("reader connection allowed a write")
	}
	readers := make([]*sql.Tx, 0, 2)
	for range 2 {
		tx, err := s.reader.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM channel_samples").Scan(&n); err != nil || n != 0 {
			t.Fatalf("could not pin the initial reader snapshot: %d %v", n, err)
		}
		readers = append(readers, tx)
	}
	short, stop := context.WithTimeout(ctx, 35*time.Millisecond)
	defer stop()
	if _, err := s.QueryChannelTimeline(short, "node", "camera", 0, timelineFixtureStart, 900); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected the third request to wait for a reader and cancel, got %v", err)
	}
	sample := timelineSample(timelineFixtureStart, "camera")
	if err := s.InsertSamples(ctx, model.HostSample{NodeID: "node", Timestamp: sample.Timestamp}, []model.ChannelSample{sample}); err != nil {
		t.Fatalf("write was blocked by two held read transactions: %v", err)
	}
	for _, tx := range readers {
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM channel_samples").Scan(&n); err != nil || n != 0 {
			t.Fatalf("held reader changed snapshots: %d %v", n, err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.QueryChannelTimeline(ctx, "node", "camera", sample.Timestamp, sample.Timestamp, 900)
	if err != nil || len(got) != 1 {
		t.Fatalf("a new reader could not see the committed sample: %v %v", got, err)
	}
}
