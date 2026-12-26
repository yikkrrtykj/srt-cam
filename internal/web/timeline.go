package web

import (
	"context"
	"errors"
	"sync"

	"github.com/yikkrrtykj/srt-cam/internal/cluster"
)

// Share only work that is still in progress. Each HTTP request has already
// passed its own auth and group/peer checks. No result survives completion.
type timelineKey struct {
	node, channel string
	from, to      int64
	peers         uint64
}

type eventWindow struct {
	group    string
	from, to int64
}

type timelineRead[V any] struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	data    V // immutable after done closes
	err     error
}

type timelineReads[K comparable, V any] struct {
	mu      sync.Mutex
	active  map[K]*timelineRead[V]
	running int // includes cancelled reads until the underlying operation returns
}

const maxTimelineReads = 32

var errTimelineBusy = errors.New("too many distinct history requests")

func (s *Server) readTimeline(ctx context.Context, key timelineKey) (cluster.PeerTimelinePayload, error) {
	node, channel, from, to := key.node, key.channel, key.from, key.to
	if node == s.cfg.NodeID {
		key.peers = 0 // local reads can also join requests from /api/peer/timeline
	}
	data, err := s.history.read(ctx, key, func(ctx context.Context) (cluster.PeerTimelinePayload, error) {
		if node != s.cfg.NodeID {
			return s.clusterMgr.QueryPeerTimeline(ctx, node, channel, from, to)
		}
		result := cluster.PeerTimelinePayload{NodeID: node, ChannelID: channel}
		var err error
		result.Channel, err = s.store.QueryChannelTimeline(ctx, node, channel, from, to, 900)
		if err == nil {
			result.Host, _ = s.store.QueryHostTimeline(ctx, node, from, to, 900)
		}
		return result, err
	})
	if node != s.cfg.NodeID && s.clusterMgr.PeerRevision() != key.peers {
		return cluster.PeerTimelinePayload{}, errors.New("peer configuration changed during history request")
	}
	return data, err
}

func (q *timelineReads[K, V]) read(ctx context.Context, key K, load func(context.Context) (V, error)) (V, error) {
	var zero V
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	q.mu.Lock()
	if q.active == nil {
		q.active = make(map[K]*timelineRead[V])
	}
	work := q.active[key]
	if work == nil {
		// Bound outstanding distinct reads independently of the two WAL readers.
		if q.running >= maxTimelineReads {
			q.mu.Unlock()
			return zero, errTimelineBusy
		}
		// A departing first caller must not cancel another caller's read.
		shared, cancel := context.WithCancel(context.WithoutCancel(ctx))
		work = &timelineRead[V]{done: make(chan struct{}), cancel: cancel}
		q.active[key] = work
		q.running++
		go func() {
			defer func() {
				cancel()
				q.mu.Lock()
				q.running--
				if q.active[key] == work {
					delete(q.active, key)
				}
				close(work.done)
				q.mu.Unlock()
			}()
			work.data, work.err = load(shared)
		}()
	}
	work.waiters++
	q.mu.Unlock()
	select {
	case <-work.done:
		return work.data, work.err
	case <-ctx.Done():
		q.mu.Lock()
		work.waiters--
		if work.waiters == 0 && q.active[key] == work {
			delete(q.active, key)
			work.cancel()
		}
		q.mu.Unlock()
		return zero, ctx.Err()
	}
}
