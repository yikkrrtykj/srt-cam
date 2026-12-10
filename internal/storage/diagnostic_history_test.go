package storage

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/yikkrrtykj/srt-cam/internal/model"
)

func TestDiagnosticHistoryAcrossRawAndRollup(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "observations.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	start := int64(1728000000)
	samples := []model.ChannelSample{
		{Timestamp: start + 5, NodeID: "n", ChannelID: "c", FaultCode: model.FaultUpstreamOffline,
			DiagnosticObservations: model.DiagnosticObservations{
				"input_interruption":  {FirstTS: start + 5, LastTS: start + 5},
				"output_interruption": {FirstTS: start + 5, LastTS: start + 5},
			}},
		{Timestamp: start + 6, NodeID: "n", ChannelID: "c", FaultCode: model.FaultCloudProcessDown,
			DiagnosticObservations: model.DiagnosticObservations{
				"output_interruption": {FirstTS: start + 6, LastTS: start + 6},
				"relay_interruption":  {FirstTS: start + 6, LastTS: start + 6},
			}},
		{Timestamp: start + 7, NodeID: "n", ChannelID: "c", FaultCode: model.FaultHealthy},
	}
	if err := st.InsertSamples(ctx, model.HostSample{Timestamp: start, NodeID: "n"}, samples); err != nil {
		t.Fatal(err)
	}
	raw, err := st.QueryChannelTimeline(ctx, "n", "c", start, start+12, 900)
	if err != nil || len(raw) != len(samples) || raw[0].DiagnosticObservations["input_interruption"].FirstTS != start+5 {
		t.Fatalf("raw observation persistence: %v %+v", err, raw)
	}
	for _, width := range []int64{3600, 86400} {
		points, err := st.QueryChannelTimeline(ctx, "n", "c", start, start+width, 900)
		if err != nil || len(points) != 1 {
			t.Fatalf("width %d: %v, got %d points", width, err, len(points))
		}
		p := points[0]
		out := p.DiagnosticObservations["output_interruption"]
		if p.TimelineBucket.LatestTS != start+7 || p.TimelineBucket.FaultTS != start+6 ||
			out.FirstTS != start+5 || out.LastTS != start+6 ||
			p.DiagnosticObservations["input_interruption"].FirstTS != start+5 ||
			p.DiagnosticObservations["relay_interruption"].FirstTS != start+6 {
			t.Fatalf("width %d lost direction or used bucket stale time: %+v %+v", width, p.TimelineBucket, p.DiagnosticObservations)
		}
	}
}
