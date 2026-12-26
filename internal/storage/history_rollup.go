package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/yikkrrtykj/srt-cam/internal/model"
)

// The rollup is disposable and versioned. Invalidation is in the same SQLite
// transaction as the raw change, including writes by an older control plane.
const historySchema = `
CREATE TABLE IF NOT EXISTS history_rollup_v1 (
	node_id TEXT NOT NULL,
	channel_id TEXT NOT NULL,
	bucket_ts INTEGER NOT NULL,
	bucket_seconds INTEGER NOT NULL,
	sample_json BLOB,
	PRIMARY KEY (node_id, channel_id, bucket_ts, bucket_seconds)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS history_revision_v1 (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	revision INTEGER NOT NULL
);
INSERT OR IGNORE INTO history_revision_v1 VALUES (1, 0);
CREATE TRIGGER IF NOT EXISTS history_rollup_insert_v1 AFTER INSERT ON channel_samples BEGIN
	UPDATE history_revision_v1 SET revision = revision + 1 WHERE id = 1;
	DELETE FROM history_rollup_v1
	WHERE node_id = NEW.node_id AND channel_id = NEW.channel_id
		AND bucket_ts BETWEEN NEW.ts - 95 AND NEW.ts AND NEW.ts < bucket_ts + bucket_seconds;
END;
CREATE TRIGGER IF NOT EXISTS history_rollup_delete_v1 AFTER DELETE ON channel_samples BEGIN
	UPDATE history_revision_v1 SET revision = revision + 1 WHERE id = 1;
	DELETE FROM history_rollup_v1
	WHERE node_id = OLD.node_id AND channel_id = OLD.channel_id
		AND bucket_ts BETWEEN OLD.ts - 95 AND OLD.ts AND OLD.ts < bucket_ts + bucket_seconds;
END;
CREATE TRIGGER IF NOT EXISTS history_rollup_update_v1 AFTER UPDATE ON channel_samples BEGIN
	UPDATE history_revision_v1 SET revision = revision + 1 WHERE id = 1;
	DELETE FROM history_rollup_v1
	WHERE node_id = OLD.node_id AND channel_id = OLD.channel_id
		AND bucket_ts BETWEEN OLD.ts - 95 AND OLD.ts AND OLD.ts < bucket_ts + bucket_seconds;
	DELETE FROM history_rollup_v1
	WHERE node_id = NEW.node_id AND channel_id = NEW.channel_id
		AND bucket_ts BETWEEN NEW.ts - 95 AND NEW.ts AND NEW.ts < bucket_ts + bucket_seconds;
END;
`

const historyRevisionSQL = "SELECT revision FROM history_revision_v1 WHERE id = 1"

type historyKey struct {
	node, channel string
}

type historyWorker struct {
	requests chan map[historyKey]int64
	demand   chan historyDemand
	cancel   context.CancelFunc
	done     chan struct{}

	// In worker order, at most one running and one queued cold fill. Readers
	// share completion, never the original request's range or snapshot.
	mu    sync.Mutex
	fills []historyDemand
}

type historyDemand struct {
	key              historyKey
	from, to, bucket int64
	refresh          []int64
	deadline         time.Time
	done             chan struct{}
}

func historyLookback(bucket int64) int64 {
	switch bucket {
	case 3, 4:
		return 3600
	case 95, 96:
		return 86400
	default:
		return 0
	}
}

func (s *Store) startHistoryWorker() {
	ctx, cancel := context.WithCancel(context.Background())
	h := &historyWorker{
		requests: make(chan map[historyKey]int64, 1),
		demand:   make(chan historyDemand, 1),
		cancel:   cancel, done: make(chan struct{}),
	}
	s.history = h
	go func() {
		defer close(h.done)
		// The normal collector sends the complete list of local channels each tick.
		// A queued tick is enough to keep the background work bounded.
		last := make(map[historyKey]int64)
		for {
			select {
			case <-ctx.Done():
				return
			case job := <-h.demand:
				s.fillRequestedHistory(ctx, job)
			case batch := <-h.requests:
				for key, latest := range batch {
					if latest < last[key]+30 {
						continue
					}
					var ok = true
					for _, bucket := range []int64{4, 96, 3, 95} {
						from := max(0, latest-historyLookback(bucket)-bucket)
						if err := s.warmHistory(ctx, key, from, latest-1, bucket, 20*time.Millisecond); err != nil {
							ok = false // A later telemetry tick retries incomplete work.
						}
					}
					if ok {
						last[key] = latest
					}
				}
				if len(last) > 64 {
					clear(last)
				}
			}
		}
	}()
}

// One worker, one queued request. A cold peer may time out before the first
// fill completes. Keep the bounded fill useful for the next reader, but never
// retain a request's snapshot or a reader connection while waiting.
func (s *Store) fillRequestedHistory(ctx context.Context, job historyDemand) {
	defer s.history.finishDemand(job)
	ctx, cancel := context.WithDeadline(ctx, job.deadline)
	defer cancel()
	// A failed or interrupted fill is safe: the new read snapshot below uses
	// raw observations for every missing bucket.
	if len(job.refresh) > 0 {
		// Only complete, already cached buckets can be upgraded. Recompute
		// nearby obsolete records together, with the usual revision guard.
		for len(job.refresh) > 0 {
			first := job.refresh[0]
			n := 1
			for n < len(job.refresh) && job.refresh[n] < first+historyBatchSize*job.bucket {
				n++
			}
			if err := s.warmHistoryBatch(ctx, job.key, first, job.refresh[n-1], job.bucket, true); err != nil {
				return
			}
			job.refresh = job.refresh[n:]
		}
		return
	}
	_ = s.warmHistory(ctx, job.key, job.from, job.to, job.bucket, 0)
}

func (h *historyWorker) finishDemand(job historyDemand) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, active := range h.fills {
		if active.done == job.done {
			h.fills = slices.Delete(h.fills, i, i+1)
			break
		}
	}
	close(job.done)
}

func (s *Store) queueHistoryWarm(samples []model.ChannelSample) {
	if s.history == nil || len(samples) == 0 {
		return
	}
	// An already queued collector tick will be followed by future ticks.
	if len(s.history.requests) != 0 {
		return
	}
	batch := make(map[historyKey]int64)
	for _, sample := range samples {
		key := historyKey{node: sample.NodeID, channel: sample.ChannelID}
		if sample.Timestamp > batch[key] {
			batch[key] = sample.Timestamp
		}
	}
	select {
	case s.history.requests <- batch:
	default:
	}
}

// Only a complete aligned bucket may be reused. Edge fragments must be read
// from raw observations because the V4.0.2 accounting covers the requested slice.
func fullHistoryBuckets(from, to, bucket int64) (int64, int64) {
	first := from
	if rem := first % bucket; rem != 0 {
		first += bucket - rem
	}
	last := ((to+1)/bucket - 1) * bucket
	return first, last
}

// Never enqueue arbitrary old or future windows. A newly started channel may
// have hours of empty space before its first sample; that is not a cold cache.
func (s *Store) requestHistoryFill(ctx context.Context, tx *sql.Tx, job historyDemand, covered int) *historyDemand {
	lookback := historyLookback(job.bucket)
	now := time.Now()
	h := s.history
	if h == nil || lookback == 0 || job.to-job.from > lookback || job.from < now.Unix()-2*lookback ||
		job.to > now.Unix()+2 {
		return nil
	}
	start := s.db.Stats().InUse == 0
	if len(job.refresh) == 0 {
		first, last := fullHistoryBuckets(job.from, job.to, job.bucket)
		total := (last-first)/job.bucket + 1
		if lookback != 86400 || total-int64(covered) < 64 {
			return nil
		}
		start = start && int64(covered)*2 < total
		if start {
			var earliest int64
			err := tx.QueryRowContext(ctx, `SELECT ts FROM channel_samples
WHERE node_id=? AND channel_id=? AND ts BETWEEN ? AND ? ORDER BY ts LIMIT 1`,
				job.key.node, job.key.channel, first, last+job.bucket-1).Scan(&earliest)
			start = err == nil && (last-earliest+earliest%job.bucket)/job.bucket+1-int64(covered) >= 64
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if ctx.Err() != nil {
		return nil
	}
	// Two viewers can open a day a few seconds apart. A matching fill can
	// already be writing or more than half complete. Joining it needs no
	// additional writer slot and must not extend its original deadline.
	if len(job.refresh) == 0 {
		near := func(a, b int64) bool { return a >= b-job.bucket && a <= b+job.bucket }
		for _, active := range h.fills {
			if active.key == job.key && active.bucket == job.bucket && time.Now().Before(active.deadline) &&
				near(active.from, job.from) && near(active.to, job.to) {
				return &active
			}
		}
	}
	if !start || s.db.Stats().InUse != 0 {
		return nil
	}
	job.deadline = now.Add(12 * time.Second)
	job.done = make(chan struct{})
	select {
	case h.demand <- job:
		if len(job.refresh) == 0 {
			h.fills = append(h.fills, job)
		}
		return &job
	default:
		return nil
	}
}

func (s *Store) queryHistoryRollups(ctx context.Context, node, channel string, from, to, bucket int64) ([]model.ChannelSample, error) {
	first, last := fullHistoryBuckets(from, to, bucket)
	if first > last {
		return queryChannelIntervalStream(ctx, s.reader, node, channel, from, to, bucket)
	}
	key := historyKey{node, channel}
	tx, err := s.reader.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	covered, refresh, err := readHistoryRollups(ctx, tx, key, first, last, bucket)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	if job := s.requestHistoryFill(ctx, tx, historyDemand{key: key, from: from, to: to, bucket: bucket, refresh: refresh}, len(covered)); job != nil {
		if err := tx.Rollback(); err != nil {
			return nil, err
		}
		covered = nil
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-s.history.done:
			return nil, context.Canceled
		case <-job.done:
		case <-time.After(time.Until(job.deadline)):
		}
		// Re-open once. Raw gaps and valid rollups must share this snapshot.
		tx, err = s.reader.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		covered, _, err = readHistoryRollups(ctx, tx, key, first, last, bucket)
		if err != nil {
			tx.Rollback()
			return nil, err
		}
	}
	defer tx.Rollback()
	missingRuns, expected := 0, first
	for _, entry := range covered {
		if entry.start != expected {
			missingRuns++
		}
		expected = entry.start + bucket
	}
	if missingRuns > 8 {
		return queryChannelIntervalStream(ctx, tx, node, channel, from, to, bucket)
	}
	result := make([]model.ChannelSample, 0, len(covered)+2)
	cursor := from
	for i := range covered {
		entry := &covered[i]
		if entry.start > cursor {
			missed, err := queryChannelIntervalStream(ctx, tx, node, channel, cursor, entry.start-1, bucket)
			if err != nil {
				return nil, err
			}
			result = append(result, missed...)
		}
		if entry.valid {
			result = append(result, entry.point)
		}
		cursor = entry.start + bucket
	}
	if cursor <= to {
		lastPoints, err := queryChannelIntervalStream(ctx, tx, node, channel, cursor, to, bucket)
		if err != nil {
			return nil, err
		}
		result = append(result, lastPoints...)
	}
	return result, nil
}

func needsIdleEvidence(sample *model.ChannelSample) bool {
	b := sample.TimelineBucket
	if sample.ProtocolCountersVersion != 1 || b == nil || b.NativeSamples != b.Samples {
		return false
	}
	missing := func(e model.TimelineLegEvidence) bool {
		return e.GroupSamples == 0 && e.ComparableSamples < b.Samples && e.IdleSamples == nil
	}
	return missing(b.IngestEvidence) || missing(b.EgressEvidence)
}

type historyRollup struct {
	start int64
	data  []byte
}

type historyPoint struct {
	start int64
	valid bool
	point model.ChannelSample
}

func readHistoryRollups(ctx context.Context, reader timelineReader, key historyKey, first, last, bucket int64) ([]historyPoint, []int64, error) {
	rows, err := reader.QueryContext(ctx, `
SELECT bucket_ts, sample_json FROM history_rollup_v1
WHERE node_id = ? AND channel_id = ? AND bucket_seconds = ? AND bucket_ts BETWEEN ? AND ?
ORDER BY bucket_ts`, key.node, key.channel, bucket, first, last)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	capHint := 0
	if bucket > 0 && last >= first {
		est := (last-first)/bucket + 1
		if est > 1024 {
			est = 1024
		}
		capHint = int(est)
	}
	out := make([]historyPoint, 0, capHint)
	var refresh []int64
	for rows.Next() {
		var entry historyPoint
		var data sql.RawBytes
		if err := rows.Scan(&entry.start, &data); err != nil {
			return nil, nil, err
		}
		if entry.start%bucket != 0 {
			continue
		}
		if data != nil {
			p := &entry.point
			// A damaged or older ambiguous aggregate is a gap. Classify all
			// gaps before running SQL and only repair from the original samples.
			if json.Unmarshal(data, p) != nil || p.Timestamp != entry.start || p.NodeID != key.node ||
				p.ChannelID != key.channel || p.TimelineBucket == nil || p.TimelineBucket.Samples <= 0 ||
				p.TimelineBucket.LatestTS < entry.start || p.TimelineBucket.LatestTS >= entry.start+bucket ||
				needsIdleEvidence(p) {
				refresh = append(refresh, entry.start)
				continue
			}
			entry.valid = true
		}
		out = append(out, entry)
	}
	return out, refresh, rows.Err()
}

const historyBatchSize = 32

var errHistoryChanged = errors.New("history changed during rollup")

func (s *Store) warmHistory(ctx context.Context, key historyKey, from, to, bucket int64, delay time.Duration) error {
	if to < from || to >= math.MaxInt64 {
		return nil
	}
	var earliest sql.NullInt64
	err := s.reader.QueryRowContext(ctx, `SELECT MIN(ts) FROM channel_samples
WHERE node_id = ? AND channel_id = ? AND ts BETWEEN ? AND ?`, key.node, key.channel, from, to).Scan(&earliest)
	if err != nil || !earliest.Valid {
		return err
	}
	// Avoid storing empty ranges before the first actual observation.
	first, last := fullHistoryBuckets(max(from, earliest.Int64-earliest.Int64%bucket), to, bucket)
	covered, err := readHistoryRollupStarts(ctx, s.reader, key, first, last, bucket)
	if err != nil {
		return err
	}
	fillMissing := func(from, to int64) error {
		for cursor := from; cursor <= to; cursor += historyBatchSize * bucket {
			// Give a requested day priority between background batches.
			if delay > 0 && s.history != nil {
				select {
				case job := <-s.history.demand:
					s.fillRequestedHistory(ctx, job)
				default:
				}
			}
			end := min(to, cursor+(historyBatchSize-1)*bucket)
			if err := s.warmHistoryBatch(ctx, key, cursor, end, bucket, false); err != nil {
				return err
			}
			if delay > 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(delay):
				}
			}
		}
		return nil
	}
	cursor := first
	for _, stamp := range covered {
		if err := fillMissing(cursor, stamp-bucket); err != nil {
			return err
		}
		cursor = stamp + bucket
	}
	if err := fillMissing(cursor, last); err != nil {
		return err
	}
	// Cap each resolution independently, including small buckets, without
	// opening an unnecessary write transaction when nothing has expired.
	cutoff := max(0, to-2*historyLookback(bucket))
	var expired int
	if err := s.reader.QueryRowContext(ctx, `SELECT 1 FROM history_rollup_v1
WHERE node_id = ? AND channel_id = ? AND bucket_seconds = ? AND bucket_ts < ? LIMIT 1`,
		key.node, key.channel, bucket, cutoff).Scan(&expired); errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	_, err = s.db.ExecContext(ctx, `DELETE FROM history_rollup_v1
WHERE node_id = ? AND channel_id = ? AND bucket_seconds = ? AND bucket_ts < ?`,
		key.node, key.channel, bucket, cutoff)
	return err
}

func (s *Store) warmHistoryBatch(ctx context.Context, key historyKey, first, last, bucket int64, refresh bool) error {
	err := s.writeHistoryBatch(ctx, key, first, last, bucket, refresh)
	if err == errHistoryChanged {
		// Retry once against a new snapshot after a live collector commit.
		err = s.writeHistoryBatch(ctx, key, first, last, bucket, refresh)
	}
	return err
}

func (s *Store) writeHistoryBatch(ctx context.Context, key historyKey, first, last, bucket int64, refresh bool) error {
	tx, err := s.reader.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	const scopedStateSQL = `SELECT COUNT(*), COALESCE(MAX(rowid), 0) FROM channel_samples WHERE node_id = ? AND channel_id = ? AND ts BETWEEN ? AND ?`
	var origFirst, origLast = first, last
	var readCount, readMaxRowID int64
	if err := tx.QueryRowContext(ctx, scopedStateSQL, key.node, key.channel, origFirst, origLast+bucket-1).Scan(&readCount, &readMaxRowID); err != nil {
		return err
	}
	var existing []int64
	if refresh {
		// A queued, overlapping range may already have been upgraded while
		// this request waited. Only replace the part that still needs proof.
		_, obsolete, err := readHistoryRollups(ctx, tx, key, first, last, bucket)
		if err != nil || len(obsolete) == 0 {
			return err
		}
		first, last = obsolete[0], obsolete[len(obsolete)-1]
	} else {
		existing, err = readHistoryRollupStarts(ctx, tx, key, first, last, bucket)
		if err != nil || len(existing) == int((last-first)/bucket+1) {
			return err
		}
	}
	// Existing entries are valid in this read snapshot. Only build contiguous
	// runs of missing buckets to keep incremental background work small.
	encoded := make([]historyRollup, 0, (last-first)/bucket+1)
	collect := func(from, to int64) error {
		if from > to {
			return nil
		}
		points, err := queryChannelIntervalStream(ctx, tx, key.node, key.channel, from, to+bucket-1, bucket)
		if err != nil {
			return err
		}
		i := 0
		for stamp := from; stamp <= to; stamp += bucket {
			entry := historyRollup{start: stamp}
			if i < len(points) && points[i].Timestamp == stamp {
				entry.data, err = json.Marshal(points[i])
				if err != nil {
					return err
				}
				i++
			}
			encoded = append(encoded, entry)
		}
		return nil
	}
	cursor := first
	for _, start := range existing {
		if err := collect(cursor, start-bucket); err != nil {
			return err
		}
		cursor = start + bucket
	}
	if err := collect(cursor, last); err != nil {
		return err
	}
	if err := tx.Rollback(); err != nil {
		return err
	}
	// Rollups are disposable. Back off promptly if the collector owns the
	// writer, even when it took the connection during the read phase.
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	w, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer w.Rollback()
	var curCount, curMaxRowID int64
	if err := w.QueryRowContext(ctx, scopedStateSQL, key.node, key.channel, origFirst, origLast+bucket-1).Scan(&curCount, &curMaxRowID); err != nil {
		return err
	}
	if curCount != readCount || curMaxRowID != readMaxRowID {
		return errHistoryChanged
	}
	stmt, err := w.PrepareContext(ctx, `INSERT OR REPLACE INTO history_rollup_v1
(node_id, channel_id, bucket_ts, bucket_seconds, sample_json) VALUES (?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, entry := range encoded {
		var payload any
		if entry.data != nil {
			payload = entry.data
		}
		if _, err := stmt.ExecContext(ctx, key.node, key.channel, entry.start, bucket, payload); err != nil {
			return err
		}
	}
	return w.Commit()
}

func readHistoryRollupStarts(ctx context.Context, reader timelineReader, key historyKey, first, last, bucket int64) ([]int64, error) {
	rows, err := reader.QueryContext(ctx, `
SELECT bucket_ts FROM history_rollup_v1
WHERE node_id = ? AND channel_id = ? AND bucket_seconds = ? AND bucket_ts BETWEEN ? AND ?
ORDER BY bucket_ts`, key.node, key.channel, bucket, first, last)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var stamp int64
		if err := rows.Scan(&stamp); err != nil {
			return nil, err
		}
		out = append(out, stamp)
	}
	return out, rows.Err()
}
