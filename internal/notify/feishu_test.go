package notify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yikkrrtykj/srt-cam/internal/config"
	"github.com/yikkrrtykj/srt-cam/internal/model"
	"github.com/yikkrrtykj/srt-cam/internal/storage"
)

type fakeSender struct {
	mu    sync.Mutex
	cards []FeishuCard
}

func (f *fakeSender) Send(_ context.Context, card FeishuCard) error {
	f.mu.Lock()
	f.cards = append(f.cards, card)
	f.mu.Unlock()
	return nil
}

func (f *fakeSender) snapshot() []FeishuCard {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]FeishuCard, len(f.cards))
	copy(out, f.cards)
	return out
}

func TestAlertDebounceEscalationAndRecovery(t *testing.T) {
	st, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	fake := &fakeSender{}
	am := NewAlertManager("vps-1", true, config.FeishuConfig{
		Enabled:     true,
		DebounceSec: 10,
		CooldownSec: 180,
		WatchdogSec: 20,
	}, st, fake)
	defer am.Close()

	ctx := context.Background()
	t0 := time.Date(2026, 11, 26, 20, 0, 0, 0, time.UTC)

	degraded := model.SignalGroupLiveView{
		ID:             "ob-pgm",
		Name:           "OB-PGM",
		DirectionLabel: "上海制作中心 → 海外现场",
		ExpectedActive: true,
		Severity:       model.SeverityDegradedProtected,
		Summary:        "主路电信入站无流，备路观测到转发流量",
		ProtectedBy:    "备路[vps-2/备用公网]",
		Legs: []model.LegLiveView{
			{Role: "primary", NodeID: "vps-1", ChannelID: "srt-cam5", NodeOnline: true, Sample: model.ChannelSample{FaultCode: model.FaultUpstreamOffline, FaultLayer: "upstream"}},
		},
	}

	unknown := degraded
	unknown.Severity = model.SeverityTelemetryUnknown
	unknown.ProtectedBy = ""
	unknown.Summary = "节点管理遥测不可达"
	am.Evaluate(ctx, t0.Add(-time.Minute), "测试场次", []model.SignalGroupLiveView{unknown}, true)
	_ = am.Flush(ctx)
	if cards := fake.snapshot(); len(cards) != 0 {
		t.Fatalf("missing telemetry opened an alert: %+v", cards)
	}

	// t0 and t0+5s: inside 10s debounce -> zero alerts
	am.Evaluate(ctx, t0, "测试场次", []model.SignalGroupLiveView{degraded}, true)
	am.Evaluate(ctx, t0.Add(5*time.Second), "测试场次", []model.SignalGroupLiveView{degraded}, true)
	_ = am.Flush(ctx)
	if cards := fake.snapshot(); len(cards) != 0 {
		t.Fatalf("expected 0 alerts during debounce, got %d", len(cards))
	}

	// t0+11s: debounce crossed -> orange degraded card + fault_event persisted
	am.Evaluate(ctx, t0.Add(11*time.Second), "测试场次", []model.SignalGroupLiveView{degraded}, true)
	_ = am.Flush(ctx)
	cards := fake.snapshot()
	if len(cards) != 1 || cards[0].Template != "orange" {
		t.Fatalf("expected 1 orange card, got %+v", cards)
	}

	cardText := cards[0].Title + strings.Join(cards[0].Lines, "\n")
	if strings.Contains(cardText, "在播") || strings.Contains(cardText, "接管") ||
		!strings.Contains(cardText, "观测到通流的转发路径") || !strings.Contains(cardText, "连续性**：未知") {
		t.Fatalf("unexpected protection wording: %s", cardText)
	}

	// t0+20s: escalate to CRITICAL_OUTAGE -> immediate red card despite cooldown & severity updated in SQLite
	critical := degraded
	critical.Severity = model.SeverityCriticalOutage
	critical.ProtectedBy = ""
	critical.Summary = "主备双路全断"
	am.Evaluate(ctx, t0.Add(20*time.Second), "测试场次", []model.SignalGroupLiveView{critical}, true)
	_ = am.Flush(ctx)
	cards = fake.snapshot()
	if len(cards) != 2 || cards[1].Template != "red" {
		t.Fatalf("expected escalation red card, got %+v", cards)
	}

	am.Evaluate(ctx, t0.Add(30*time.Second), "测试场次", []model.SignalGroupLiveView{unknown}, true)
	_ = am.Flush(ctx)
	evs, err := st.QueryFaultEvents(ctx, "ob-pgm", t0.Unix()-10, t0.Unix()+100, 10)
	if len(fake.snapshot()) != 2 || err != nil || len(evs) != 1 || evs[0].EndTS != 0 || evs[0].Severity != model.SeverityCriticalOutage {
		t.Fatalf("missing telemetry altered an active incident or escalation not saved: cards=%+v events=%+v err=%v", fake.snapshot(), evs, err)
	}

	// t0+40s: recover -> green card + fault_event closed in SQLite
	healthy := degraded
	healthy.Severity = model.SeverityHealthy
	healthy.Summary = "主备双路全部正常通流"
	am.Evaluate(ctx, t0.Add(40*time.Second), "测试场次", []model.SignalGroupLiveView{healthy}, true)
	_ = am.Flush(ctx)
	cards = fake.snapshot()
	if len(cards) != 3 || cards[2].Template != "green" || !strings.Contains(cards[2].Title, "[恢复]") {
		t.Fatalf("expected green recovery card, got %+v", cards)
	}

	evs, err = st.QueryFaultEvents(ctx, "ob-pgm", t0.Unix()-10, t0.Unix()+100, 10)
	if err != nil || len(evs) != 1 || evs[0].EndTS != t0.Add(40*time.Second).Unix() {
		t.Fatalf("expected 1 closed fault_event in sqlite, got %+v err=%v", evs, err)
	}
}

func TestWebhookSenderRejectsJSONErrorAndRedirects(t *testing.T) {
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":19024,"msg":"Key Words Not Found"}`))
	}))
	defer errSrv.Close()
	if err := NewWebhookSender(errSrv.URL, "").Send(context.Background(), FeishuCard{Title: "t"}); err == nil || !strings.Contains(err.Error(), "19024") {
		t.Fatalf("expected Feishu JSON code error, got %v", err)
	}

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/", http.StatusFound)
	}))
	defer redirSrv.Close()
	if err := NewWebhookSender(redirSrv.URL, "").Send(context.Background(), FeishuCard{Title: "t"}); err == nil {
		t.Fatal("expected redirect response to be rejected")
	}
}

func TestBackupWatchdogDeterministicLeader(t *testing.T) {
	fake2 := &fakeSender{}
	am2 := NewAlertManager("vps-2", false, config.FeishuConfig{Enabled: true, DebounceSec: 0, CooldownSec: 60, WatchdogSec: 5}, nil, fake2)
	defer am2.Close()
	fake3 := &fakeSender{}
	am3 := NewAlertManager("vps-3", false, config.FeishuConfig{Enabled: true, DebounceSec: 0, CooldownSec: 60, WatchdogSec: 5}, nil, fake3)
	defer am3.Close()

	grp := []model.SignalGroupLiveView{{ID: "cam1", Name: "CAM1", ExpectedActive: true, Severity: model.SeverityCriticalOutage}}
	t0 := time.Now()
	online := []string{"vps-2", "vps-3"}
	am2.EvaluateWithOnlineNodes(context.Background(), t0, "e", grp, false, online)
	am3.EvaluateWithOnlineNodes(context.Background(), t0, "e", grp, false, online)
	am2.EvaluateWithOnlineNodes(context.Background(), t0.Add(6*time.Second), "e", grp, false, online)
	am3.EvaluateWithOnlineNodes(context.Background(), t0.Add(6*time.Second), "e", grp, false, online)
	_ = am2.Flush(context.Background())
	_ = am3.Flush(context.Background())

	if len(fake2.snapshot()) != 1 {
		t.Fatalf("expected lowest online node vps-2 to send alert, got %d", len(fake2.snapshot()))
	}
	if len(fake3.snapshot()) != 0 {
		t.Fatalf("expected non-leader vps-3 to suppress alert, got %d", len(fake3.snapshot()))
	}
}

// gatedSender blocks the first card of every signal until the test releases it, like a slow webhook.
type gatedSender struct {
	fakeSender
	release chan struct{}
	started chan string
}

func (g *gatedSender) Send(ctx context.Context, card FeishuCard) error {
	if !strings.Contains(card.Title, "[恢复]") {
		g.started <- card.Title
		<-g.release
	}
	return g.fakeSender.Send(ctx, card)
}

func TestSlowWebhookKeepsCardOrderPerSignal(t *testing.T) {
	gate := &gatedSender{release: make(chan struct{}), started: make(chan string, 8)}
	am := NewAlertManager("vps-1", true, config.FeishuConfig{Enabled: true, CooldownSec: 180}, nil, gate)
	defer am.Close()
	ctx := context.Background()
	t0 := time.Now()
	view := func(sev model.GroupSeverity) []model.SignalGroupLiveView {
		return []model.SignalGroupLiveView{{ID: "cam1", Name: "CAM1", ExpectedActive: true, Severity: sev}}
	}

	am.Evaluate(ctx, t0, "e", view(model.SeverityDegradedSingle), true)
	<-gate.started // the first card is now stuck inside the webhook call
	am.Evaluate(ctx, t0.Add(2*time.Second), "e", view(model.SeverityCriticalOutage), true)
	am.Evaluate(ctx, t0.Add(4*time.Second), "e", view(model.SeverityHealthy), true)
	time.Sleep(100 * time.Millisecond) // an unordered worker would deliver the recovery here
	if early := gate.snapshot(); len(early) != 0 {
		t.Fatalf("card overtook a pending one of the same signal: %s", early[0].Title)
	}
	close(gate.release)
	_ = am.Flush(ctx)

	var got []string
	for _, c := range gate.snapshot() {
		got = append(got, c.Template)
	}
	if strings.Join(got, ",") != "orange,red,green" {
		t.Fatalf("delivery order = %v, want outage, escalation, recovery", got)
	}
}

func TestSlowWebhookForOneSignalDoesNotBlockTheOtherQueue(t *testing.T) {
	blocked, other := "cam1", ""
	for _, id := range []string{"cam2", "cam3", "cam4", "cam5"} {
		if dispatchIndex(id) != dispatchIndex(blocked) {
			other = id
			break
		}
	}
	if other == "" {
		t.Fatal("common signal ids must spread over both dispatch queues")
	}
	gate := &gatedSender{release: make(chan struct{}), started: make(chan string, 8)}
	am := NewAlertManager("vps-1", true, config.FeishuConfig{Enabled: true, CooldownSec: 180}, nil, gate)
	defer am.Close()
	defer close(gate.release)
	bad := func(id string) model.SignalGroupLiveView {
		return model.SignalGroupLiveView{ID: id, Name: id, ExpectedActive: true, Severity: model.SeverityCriticalOutage}
	}
	am.Evaluate(context.Background(), time.Now(), "e", []model.SignalGroupLiveView{bad(blocked), bad(other)}, true)
	for i := 0; i < 2; i++ {
		select {
		case <-gate.started:
		case <-time.After(2 * time.Second):
			t.Fatal("a slow card for one signal blocked the other queue")
		}
	}
}
