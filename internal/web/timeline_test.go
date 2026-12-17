package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/yikkrrtykj/srt-cam/internal/cluster"
	"github.com/yikkrrtykj/srt-cam/internal/config"
	"github.com/yikkrrtykj/srt-cam/internal/model"
	"github.com/yikkrrtykj/srt-cam/internal/storage"
)

func historyServer(t *testing.T, handler http.HandlerFunc) *Server {
	t.Helper()
	peer := httptest.NewServer(handler)
	t.Cleanup(peer.Close)
	cfg := config.DefaultNodeConfig()
	cfg.NodeID = "one"
	cfg.Peers = []config.PeerNodeConfig{{NodeID: "two", APIURL: peer.URL, APIToken: "test"}}
	s, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	events, err := config.NewEventStore("", cfg.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	sheet := events.Get()
	g := &sheet.SignalGroups[0]
	g.RedundancyType = model.RedundancyDualHardware
	g.Legs[0].Role = "primary"
	backup := g.Legs[0]
	backup.NodeID, backup.Role = "two", "backup"
	g.Legs = append(g.Legs, backup)
	if err := events.Save(sheet); err != nil {
		t.Fatal(err)
	}
	return NewServer(cfg, events, s, nil, cluster.NewManager(cfg), nil, nil, nil)
}

func historyRequest(ctx context.Context, s *Server, extra string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/timeline/cam1?from=10&to=86410"+extra, nil)
	r.SetPathValue("groupID", "cam1")
	w := httptest.NewRecorder()
	s.handleTimeline(w, r, "")
	return w
}

func TestHistoryRetryTargetsOnlyConfiguredRemoteLeg(t *testing.T) {
	var calls, status atomic.Int32
	s := historyServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		if q.Get("channel_id") != "srt-cam1" || q.Get("from") != "10" || q.Get("to") != "86410" {
			t.Errorf("changed peer scope: %s", r.URL)
		}
		if code := status.Load(); code != 0 {
			w.WriteHeader(int(code))
			return
		}
		writeJSON(w, 200, cluster.PeerTimelinePayload{NodeID: "two", ChannelID: "srt-cam1"})
	})
	for _, code := range []int32{503, 429, 401, 403, 404} {
		status.Store(code)
		rec := historyRequest(t.Context(), s, "")
		var out GroupTimelineResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Legs) != 2 || out.Legs[0].Error != "" || out.Legs[1].Error == "" {
			t.Fatalf("bad partial result: %v %s", err, rec.Body)
		}
		if got := out.Legs[1].Retryable; got != (code == 503 || code == 429) || out.Legs[0].Retryable {
			t.Errorf("HTTP %d retryable=%v", code, got)
		}
	}
	status.Store(0)
	rec := historyRequest(t.Context(), s, "&retry_node=two&retry_channel=srt-cam1")
	var result GroupTimelineResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || len(result.Legs) != 1 || result.Legs[0].Leg.NodeID != "two" || result.Legs[0].Error != "" || len(result.Group.Legs) != 2 {
		t.Errorf("retry must read only the requested backup: %v", err)
	}
	before := calls.Load()
	for _, extra := range []string{"&retry_node=one&retry_channel=srt-cam1", "&retry_node=two", "&retry_channel=srt-cam1", "&retry_node=two&retry_channel=srt-cam2", "&retry_node=&retry_channel="} {
		if rc := historyRequest(t.Context(), s, extra).Code; rc != http.StatusBadRequest {
			t.Errorf("unexpected retry scope %q status %d", extra, rc)
		}
	}
	if calls.Load() != before {
		t.Fatal("invalid retry reached the peer")
	}
}

func TestConcurrentHistorySharesPeerWorkOnlyInFlight(t *testing.T) {
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	s := historyServer(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		writeJSON(w, 200, cluster.PeerTimelinePayload{NodeID: "two", ChannelID: "srt-cam1"})
	})
	done := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { done <- historyRequest(t.Context(), s, "") }()
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("history was not requested")
	}
	// Wait for the second handler to actually attach before allowing the
	// response through. Wall-clock sleeps can hide races on busy CI hosts.
	key := timelineKey{node: "two", channel: "srt-cam1", from: 10, to: 86410, peers: s.clusterMgr.PeerRevision()}
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.history.mu.Lock()
		work := s.history.active[key]
		joined := work != nil && work.waiters == 2
		s.history.mu.Unlock()
		if joined || calls.Load() > 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	for range 2 {
		if rec := <-done; rec.Code != 200 || strings.Contains(rec.Body.String(), `"error":`) {
			t.Errorf("history request failed: %s", rec.Body)
		}
	}
	if calls.Load() != 1 {
		t.Errorf("%d identical concurrent peer reads", calls.Load())
	}
	historyRequest(t.Context(), s, "")
	if calls.Load() != 2 {
		t.Errorf("expected a new read after completion, total %d", calls.Load())
	}
}

func TestTimelineReadCancellationAndScope(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reads timelineReads[timelineKey, cluster.PeerTimelinePayload]
		key := timelineKey{node: "one", channel: "same", from: 5, to: 99}
		first, cancelFirst := context.WithCancel(t.Context())
		second, cancelLast := context.WithCancel(t.Context())
		defer cancelFirst()
		defer cancelLast()
		started := make(chan context.Context, 2)
		results := make(chan error, 2)
		release := make(chan struct{})
		wait := func(ctx context.Context) {
			_, err := reads.read(ctx, key, func(shared context.Context) (cluster.PeerTimelinePayload, error) {
				started <- shared
				<-release
				return cluster.PeerTimelinePayload{}, shared.Err()
			})
			results <- err
		}
		go wait(first)
		shared := <-started
		go wait(second)
		synctest.Wait()
		cancelFirst()
		if err := <-results; !errors.Is(err, context.Canceled) || shared.Err() != nil || len(started) != 0 {
			t.Fatal("first cancellation disturbed remaining reader")
		}
		// Node, channel, bounds and peer configuration all participate.
		for _, other := range []timelineKey{
			{"two", "same", 5, 99, 0}, {"one", "other", 5, 99, 0},
			{"one", "same", 4, 99, 0}, {"one", "same", 5, 100, 0}, {"one", "same", 5, 99, 1},
		} {
			data, err := reads.read(t.Context(), other, func(context.Context) (cluster.PeerTimelinePayload, error) {
				return cluster.PeerTimelinePayload{NodeID: other.node}, nil
			})
			if err != nil || data.NodeID != other.node {
				t.Fatal("shared an unrelated timeline")
			}
		}
		cancelLast()
		if err := <-results; !errors.Is(err, context.Canceled) || !errors.Is(shared.Err(), context.Canceled) {
			t.Fatal("abandoned read was not cancelled")
		}
		// A new caller must not join an abandoned read still unwinding.
		_, err := reads.read(t.Context(), key, func(context.Context) (cluster.PeerTimelinePayload, error) {
			return cluster.PeerTimelinePayload{}, nil
		})
		close(release)
		synctest.Wait()
		if err != nil || len(reads.active) != 0 {
			t.Fatal("abandoned read retained")
		}
	})
}

func TestTimelineReadLimitIncludesCancelledWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reads timelineReads[int, int]
		release := make(chan struct{})
		for i := range maxTimelineReads {
			ctx, cancel := context.WithCancel(t.Context())
			started := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				_, err := reads.read(ctx, i, func(context.Context) (int, error) {
					close(started)
					<-release // simulate a driver still unwinding after cancellation
					return 1, nil
				})
				done <- err
			}()
			<-started
			cancel()
			if err := <-done; err != context.Canceled {
				t.Fatal(err)
			}
		}
		load := func(context.Context) (int, error) { return 1, nil }
		if _, err := reads.read(t.Context(), 0, load); err != errTimelineBusy {
			t.Fatalf("unbounded reads: %v", err)
		}
		close(release)
		synctest.Wait()
		if n, err := reads.read(t.Context(), 0, load); err != nil || n != 1 {
			t.Fatalf("did not release slot: %d %v", n, err)
		}
	})
}

func TestTimelinePeerReconfigurationDoesNotShareOldResponse(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	s := historyServer(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		writeJSON(w, 200, cluster.PeerTimelinePayload{NodeID: "two", ChannelID: "srt-cam1"})
	})
	first := make(chan error, 1)
	request := func() error {
		_, err := s.readTimeline(t.Context(), timelineKey{"two", "srt-cam1", 10, 20, s.clusterMgr.PeerRevision()})
		return err
	}
	go func() { first <- request() }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("original request did not start")
	}
	s.clusterMgr.UpdatePeers(nil)
	err := request()
	close(release)
	if err == nil || !strings.Contains(err.Error(), "not configured") || cluster.RetryableTimelineError(err) {
		t.Errorf("removed peer still served or retried: %v", err)
	}
	if err := <-first; err == nil || !strings.Contains(err.Error(), "configuration changed") {
		t.Fatalf("accepted an old peer response after removal: %v", err)
	}
}

func TestTimelinePeerRevisionFollowsEndpointAndCredentials(t *testing.T) {
	s := historyServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, cluster.PeerTimelinePayload{NodeID: "two", ChannelID: "srt-cam1"})
	})
	first := s.UpdateSnapshot(model.NodeLiveStatus{NodeID: "one"}, s.events.Get())
	before := first.Groups[0].PeerRevision
	if before == 0 || first.Groups[1].PeerRevision != 0 {
		t.Fatal("revision should scope remote groups only")
	}
	p := s.cfg.Peers[0]
	p.DisplayName = "new label"
	s.clusterMgr.UpdatePeers([]config.PeerNodeConfig{p})
	if s.clusterMgr.PeerRevision() != before {
		t.Fatal("label change invalidated history")
	}
	p.APIToken = "changed"
	s.clusterMgr.UpdatePeers([]config.PeerNodeConfig{p})
	var out GroupTimelineResponse
	if err := json.Unmarshal(historyRequest(t.Context(), s, "").Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	after := s.clusterMgr.PeerRevision()
	if before == after || out.LiveGroup.PeerRevision != after {
		t.Fatal("history returned a stale revision between snapshots")
	}
	p.APIURL += "/new"
	s.clusterMgr.UpdatePeers([]config.PeerNodeConfig{p})
	if got := s.UpdateSnapshot(model.NodeLiveStatus{NodeID: "one"}, s.events.Get()).Groups[0].PeerRevision; got == after {
		t.Fatal("SSE failed to invalidate a changed endpoint")
	}
}
