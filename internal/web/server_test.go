package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/yikkrrtykj/srt-cam/internal/auth"
	"github.com/yikkrrtykj/srt-cam/internal/cluster"
	"github.com/yikkrrtykj/srt-cam/internal/config"
	"github.com/yikkrrtykj/srt-cam/internal/model"
	"github.com/yikkrrtykj/srt-cam/internal/storage"
)

func TestAPIAuthOverviewRestartAndEventSheet(t *testing.T) {
	hash, err := auth.HashPassword("test-pass-123")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultNodeConfig()
	cfg.Auth.Username = "admin"
	cfg.Auth.PasswordHash = hash
	cfg.Auth.SessionSecret = "0123456789abcdef0123456789abcdef"
	cfg.ClusterToken = "peer-secret"

	st, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	evStore, err := config.NewEventStore("", cfg.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	authMgr := auth.NewManager(cfg.Auth, cfg.ClusterToken)
	clusterMgr := cluster.NewManager(cfg)

	restarted := ""
	srv := NewServer(cfg, evStore, st, authMgr, clusterMgr, func(_ context.Context, cid string) error {
		restarted = cid
		return nil
	}, nil, nil)

	local := model.NodeLiveStatus{
		NodeID: cfg.NodeID, DisplayName: cfg.DisplayName, Online: true,
		Channels: map[string]model.ChannelSample{
			"srt-cam1": {NodeID: cfg.NodeID, ChannelID: "srt-cam1", Mode: model.ModeSRTRelay, ProcessState: "running", FaultCode: model.FaultHealthy},
		},
	}
	srv.UpdateSnapshot(local, evStore.Get())
	handler := srv.Handler()

	// Unauthenticated overview must return 401
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated overview = %d, want 401", rec.Code)
	}

	// Login
	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "test-pass-123"})
	recLogin := httptest.NewRecorder()
	handler.ServeHTTP(recLogin, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(loginBody)))
	if recLogin.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", recLogin.Code, recLogin.Body.String())
	}
	cookie := recLogin.Result().Cookies()[0]

	// Authenticated overview
	reqOv := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	reqOv.AddCookie(cookie)
	recOv := httptest.NewRecorder()
	handler.ServeHTTP(recOv, reqOv)
	if recOv.Code != http.StatusOK {
		t.Fatalf("overview failed: %d", recOv.Code)
	}

	// Safe restart rejects mismatched confirm_channel_id
	badRestart, _ := json.Marshal(map[string]string{"confirm_channel_id": "wrong"})
	reqBad := httptest.NewRequest(http.MethodPost, "/api/v1/channels/vps-1/srt-cam1/restart", bytes.NewReader(badRestart))
	reqBad.AddCookie(cookie)
	recBad := httptest.NewRecorder()
	handler.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest || restarted != "" {
		t.Fatalf("expected 400 on mismatched confirm, got %d restarted=%q", recBad.Code, restarted)
	}

	// Safe restart succeeds with exact confirm_channel_id and writes audit log
	okRestart, _ := json.Marshal(map[string]string{"confirm_channel_id": "srt-cam1"})
	reqOK := httptest.NewRequest(http.MethodPost, "/api/v1/channels/vps-1/srt-cam1/restart", bytes.NewReader(okRestart))
	reqOK.AddCookie(cookie)
	recOK := httptest.NewRecorder()
	handler.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK || restarted != "srt-cam1" {
		t.Fatalf("expected restart srt-cam1, got code=%d restarted=%q", recOK.Code, restarted)
	}

	// Toggle expected_active
	toggleBody := bytes.NewBufferString(`{"expected_active":true}`)
	reqTog := httptest.NewRequest(http.MethodPatch, "/api/v1/signal-groups/cam1/expected-active", toggleBody)
	reqTog.AddCookie(cookie)
	recTog := httptest.NewRecorder()
	handler.ServeHTTP(recTog, reqTog)
	if recTog.Code != http.StatusOK {
		t.Fatalf("toggle expected_active failed: %d %s", recTog.Code, recTog.Body.String())
	}
	if !evStore.Get().SignalGroups[0].ExpectedActive {
		t.Fatalf("expected cam1 ExpectedActive=true")
	}

	// Channel logs endpoint with hide_stats=1 filtering
	srv.SetLogsFunc(func(_ context.Context, _ string, _, _ int) (string, error) {
		return "2026-11-26T20:00:01Z Accepted SRT source connection\n" +
			"2026-11-26T20:00:02Z {\"sid\":1,\"link\":{\"rtt\":45}}\n" +
			"2026-11-26T20:00:03Z RCV-DROPPED 2 packets\n", nil
	})
	reqLog := httptest.NewRequest(http.MethodGet, "/api/v1/channels/vps-1/srt-cam1/logs?hide_stats=1", nil)
	reqLog.AddCookie(cookie)
	recLog := httptest.NewRecorder()
	handler.ServeHTTP(recLog, reqLog)
	if recLog.Code != http.StatusOK {
		t.Fatalf("logs endpoint failed: %d %s", recLog.Code, recLog.Body.String())
	}
	var logResp ChannelLogsResponse
	if err := json.Unmarshal(recLog.Body.Bytes(), &logResp); err != nil {
		t.Fatal(err)
	}
	if logResp.TotalLines != 3 || len(logResp.Lines) != 2 || logResp.Lines[0].Level != "connect" || logResp.Lines[1].Level != "error" {
		t.Fatalf("unexpected logs response: %+v", logResp)
	}

	// Thumbnail returns 204 when not configured in production mode
	reqThumbEmpty := httptest.NewRequest(http.MethodGet, "/api/v1/channels/vps-1/srt-cam1/thumbnail", nil)
	reqThumbEmpty.AddCookie(cookie)
	recThumbEmpty := httptest.NewRecorder()
	handler.ServeHTTP(recThumbEmpty, reqThumbEmpty)
	if recThumbEmpty.Code != http.StatusNoContent {
		t.Fatalf("empty thumbnail = %d, want 204", recThumbEmpty.Code)
	}

	// Thumbnail returns 200 image/jpeg when ThumbnailFunc serves bytes
	srv.SetThumbnailFunc(func(_ string) ([]byte, string, bool) {
		return []byte{0xFF, 0xD8, 0xFF}, "image/jpeg", true
	})
	reqThumb := httptest.NewRequest(http.MethodGet, "/api/v1/channels/vps-1/srt-cam1/thumbnail", nil)
	reqThumb.AddCookie(cookie)
	recThumb := httptest.NewRecorder()
	handler.ServeHTTP(recThumb, reqThumb)
	if recThumb.Code != http.StatusOK || recThumb.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("thumbnail = (%d, %q), want (200, image/jpeg)", recThumb.Code, recThumb.Header().Get("Content-Type"))
	}

	// GET /api/v1/alerts/config returns sanitized initial defaults
	reqAC := httptest.NewRequest(http.MethodGet, "/api/v1/alerts/config", nil)
	reqAC.AddCookie(cookie)
	recAC := httptest.NewRecorder()
	handler.ServeHTTP(recAC, reqAC)
	if recAC.Code != http.StatusOK {
		t.Fatalf("GET alerts/config = %d %s", recAC.Code, recAC.Body.String())
	}
	var acView AlertConfigView
	if err := json.Unmarshal(recAC.Body.Bytes(), &acView); err != nil {
		t.Fatal(err)
	}
	if acView.Feishu.Enabled || acView.Feishu.WebhookConfigured {
		t.Fatalf("unexpected initial alert config: %+v", acView)
	}

	// PUT /api/v1/alerts/config rejects enabling without webhook
	badAC := bytes.NewBufferString(`{"feishu":{"enabled":true,"debounce_sec":10,"cooldown_sec":180,"watchdog_sec":20},"thresholds":{"min_flow_mbps":0.1,"high_rtt_ms":250}}`)
	reqBadAC := httptest.NewRequest(http.MethodPut, "/api/v1/alerts/config", badAC)
	reqBadAC.AddCookie(cookie)
	recBadAC := httptest.NewRecorder()
	handler.ServeHTTP(recBadAC, reqBadAC)
	if recBadAC.Code != http.StatusBadRequest {
		t.Fatalf("PUT alerts/config without webhook = %d, want 400", recBadAC.Code)
	}

	// Reject insecure http:// and loopback/private webhook URLs by default (SSRF protection)
	for _, badURL := range []string{"http://open.feishu.cn/open-apis/bot/v2/hook/abc", "https://127.0.0.1/hook", "https://10.0.0.1/hook"} {
		body, _ := json.Marshal(map[string]any{"feishu": map[string]any{"enabled": true, "webhook_url": badURL}})
		reqSSRF := httptest.NewRequest(http.MethodPut, "/api/v1/alerts/config", bytes.NewReader(body))
		reqSSRF.AddCookie(cookie)
		recSSRF := httptest.NewRecorder()
		handler.ServeHTTP(recSSRF, reqSSRF)
		if recSSRF.Code != http.StatusBadRequest {
			t.Fatalf("PUT alerts/config SSRF URL %q = %d, want 400", badURL, recSSRF.Code)
		}
	}

	// Reject negative thresholds
	negBody := bytes.NewBufferString(`{"feishu":{"enabled":false},"thresholds":{"high_rtt_ms":-5}}`)
	reqNeg := httptest.NewRequest(http.MethodPut, "/api/v1/alerts/config", negBody)
	reqNeg.AddCookie(cookie)
	recNeg := httptest.NewRecorder()
	handler.ServeHTTP(recNeg, reqNeg)
	if recNeg.Code != http.StatusBadRequest {
		t.Fatalf("PUT alerts/config negative threshold = %d, want 400", recNeg.Code)
	}

	// Block cross-origin browser state mutations (CSRF protection)
	reqCSRF := httptest.NewRequest(http.MethodPost, "/api/v1/alerts/test", nil)
	reqCSRF.Host = "cam.example.com"
	reqCSRF.Header.Set("Origin", "https://evil.example")
	reqCSRF.Header.Set("Sec-Fetch-Site", "cross-site")
	reqCSRF.AddCookie(cookie)
	recCSRF := httptest.NewRecorder()
	handler.ServeHTTP(recCSRF, reqCSRF)
	if recCSRF.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST alerts/test = %d, want 403", recCSRF.Code)
	}

	// Reject restart/logs on unconfigured container names
	reqUnconfRestart := httptest.NewRequest(http.MethodPost, "/api/v1/channels/vps-1/srt-camd/restart", bytes.NewBufferString(`{"confirm_channel_id":"srt-camd"}`))
	reqUnconfRestart.AddCookie(cookie)
	recUnconfRestart := httptest.NewRecorder()
	handler.ServeHTTP(recUnconfRestart, reqUnconfRestart)
	if recUnconfRestart.Code != http.StatusNotFound {
		t.Fatalf("restart unconfigured container srt-camd = %d, want 404", recUnconfRestart.Code)
	}
	reqUnconfLogs := httptest.NewRequest(http.MethodGet, "/api/v1/channels/vps-1/caddy/logs", nil)
	reqUnconfLogs.AddCookie(cookie)
	recUnconfLogs := httptest.NewRecorder()
	handler.ServeHTTP(recUnconfLogs, reqUnconfLogs)
	if recUnconfLogs.Code != http.StatusNotFound {
		t.Fatalf("logs unconfigured container caddy = %d, want 404", recUnconfLogs.Code)
	}

	// Local mock Feishu webhook server verifies live hot-reload + secret masking
	srv.allowLocalWebhookForTest = true
	feishuHits := 0
	mockFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		feishuHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer mockFeishu.Close()

	var savedFeishu config.FeishuConfig
	var savedTh config.ThresholdConfig
	srv.SetAlertConfigCallback(true, func(f config.FeishuConfig, th config.ThresholdConfig) error {
		savedFeishu = f
		savedTh = th
		return nil
	})

	putPayload := map[string]any{
		"feishu": map[string]any{
			"enabled":            true,
			"webhook_url":        mockFeishu.URL + "/open-apis/bot/v2/hook/secret-token-123456",
			"secret":             "my-sign-secret",
			"debounce_sec":       12,
			"cooldown_sec":       120,
			"watchdog_sec":       25,
			"dashboard_base_url": "https://cam.example.com/",
		},
		"thresholds": map[string]any{
			"min_flow_mbps":        0.25,
			"high_rtt_ms":          180,
			"high_loss_per_sample": 15,
			"high_retrans":         25,
			"high_nak_lost":        15,
			"udp_buf_drop_trigger": 5,
		},
	}
	putBytes, _ := json.Marshal(putPayload)
	reqPutAC := httptest.NewRequest(http.MethodPut, "/api/v1/alerts/config", bytes.NewReader(putBytes))
	reqPutAC.AddCookie(cookie)
	recPutAC := httptest.NewRecorder()
	handler.ServeHTTP(recPutAC, reqPutAC)
	if recPutAC.Code != http.StatusOK {
		t.Fatalf("PUT alerts/config = %d %s", recPutAC.Code, recPutAC.Body.String())
	}
	var updatedView AlertConfigView
	if err := json.Unmarshal(recPutAC.Body.Bytes(), &updatedView); err != nil {
		t.Fatal(err)
	}
	if !updatedView.Feishu.Enabled || !updatedView.Feishu.WebhookConfigured || !updatedView.Feishu.SecretConfigured || !updatedView.Persistent {
		t.Fatalf("unexpected updated view: %+v", updatedView)
	}
	if updatedView.Feishu.WebhookMasked != mockFeishu.URL+"/open-apis/bot/v2/hook/****123456" {
		t.Fatalf("webhook masking mismatch: got %q", updatedView.Feishu.WebhookMasked)
	}
	if savedFeishu.DebounceSec != 12 || savedTh.HighRTTMs != 180 {
		t.Fatalf("callback did not receive updated values: %+v %+v", savedFeishu, savedTh)
	}

	// A thresholds-only PUT must not change alert delivery settings.
	beforeFeishu := savedFeishu
	reqThreshold := httptest.NewRequest(http.MethodPut, "/api/v1/alerts/config", bytes.NewBufferString(`{"thresholds":{"high_rtt_ms":195}}`))
	reqThreshold.AddCookie(cookie)
	recThreshold := httptest.NewRecorder()
	handler.ServeHTTP(recThreshold, reqThreshold)
	if recThreshold.Code != http.StatusOK || savedTh.HighRTTMs != 195 || savedFeishu != beforeFeishu {
		t.Fatalf("threshold-only update changed alert settings: status=%d rtt=%v enabled=%t dashboard=%q", recThreshold.Code, savedTh.HighRTTMs, savedFeishu.Enabled, savedFeishu.DashboardBaseURL)
	}

	// Zero disables RTT diagnosis; the dashboard must see 0 instead of a 250 ms fallback.
	for _, want := range []float64{0, 195} {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/alerts/config",
			bytes.NewBufferString(fmt.Sprintf(`{"thresholds":{"high_rtt_ms":%v}}`, want)))
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || savedTh.HighRTTMs != want {
			t.Fatalf("PUT high_rtt_ms=%v: status=%d saved=%v", want, rec.Code, savedTh.HighRTTMs)
		}
		reqOv := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
		reqOv.AddCookie(cookie)
		recOv := httptest.NewRecorder()
		handler.ServeHTTP(recOv, reqOv)
		var ov struct {
			HighRTTMs *float64 `json:"high_rtt_ms"`
		}
		if err := json.Unmarshal(recOv.Body.Bytes(), &ov); err != nil || ov.HighRTTMs == nil {
			t.Fatalf("overview without high_rtt_ms: %v", err)
		}
		if *ov.HighRTTMs != want {
			t.Fatalf("overview high_rtt_ms = %v, want %v", *ov.HighRTTMs, want)
		}
		if got := srv.UpdateSnapshot(model.NodeLiveStatus{NodeID: "vps-1"}, evStore.Get()).HighRTTMs; got != want {
			t.Fatalf("refreshed overview high_rtt_ms = %v, want %v", got, want)
		}
	}

	// Explicit false and an empty URL still disable notifications and remove links.
	reqDisable := httptest.NewRequest(http.MethodPut, "/api/v1/alerts/config", bytes.NewBufferString(`{"feishu":{"enabled":false,"dashboard_base_url":""}}`))
	reqDisable.AddCookie(cookie)
	recDisable := httptest.NewRecorder()
	handler.ServeHTTP(recDisable, reqDisable)
	if recDisable.Code != http.StatusOK || savedFeishu.Enabled || savedFeishu.DashboardBaseURL != "" || savedTh.HighRTTMs != 195 {
		t.Fatal("explicit disable or URL removal failed, or changed the RTT threshold")
	}

	// Partial update omitting webhook_url & secret keeps existing secrets intact
	partialBytes := bytes.NewBufferString(`{"feishu":{"enabled":true,"debounce_sec":15,"cooldown_sec":120,"watchdog_sec":25,"dashboard_base_url":"https://cam.example.com"},"thresholds":{"min_flow_mbps":0.25,"high_rtt_ms":200,"high_loss_per_sample":15,"high_retrans":25,"high_nak_lost":15,"udp_buf_drop_trigger":5}}`)
	reqPartial := httptest.NewRequest(http.MethodPut, "/api/v1/alerts/config", partialBytes)
	reqPartial.AddCookie(cookie)
	recPartial := httptest.NewRecorder()
	handler.ServeHTTP(recPartial, reqPartial)
	if recPartial.Code != http.StatusOK || savedFeishu.Secret != "my-sign-secret" || savedFeishu.DebounceSec != 15 {
		t.Fatalf("partial update broke secrets: code=%d feishu=%+v", recPartial.Code, savedFeishu)
	}

	// POST /api/v1/alerts/test now delivers to the newly saved webhook
	reqTest := httptest.NewRequest(http.MethodPost, "/api/v1/alerts/test", nil)
	reqTest.AddCookie(cookie)
	recTest := httptest.NewRecorder()
	handler.ServeHTTP(recTest, reqTest)
	if recTest.Code != http.StatusOK || feishuHits != 1 {
		t.Fatalf("POST alerts/test = %d (hits=%d) body=%s", recTest.Code, feishuHits, recTest.Body.String())
	}

	// Node & Peer management APIs
	var latestPeers []config.PeerNodeConfig
	srv.SetNodesConfigCallback(func(displayName, region, publicIP string, peers []config.PeerNodeConfig) error {
		latestPeers = peers
		return nil
	})

	reqLocal := httptest.NewRequest(http.MethodPut, "/api/v1/nodes/local", bytes.NewBufferString(`{"display_name":"新加坡主节点","region":"Singapore","public_ip":"198.51.100.11"}`))
	reqLocal.AddCookie(cookie)
	recLocal := httptest.NewRecorder()
	handler.ServeHTTP(recLocal, reqLocal)
	if recLocal.Code != http.StatusOK {
		t.Fatalf("PUT nodes/local = %d %s", recLocal.Code, recLocal.Body.String())
	}

	reqAddPeer := httptest.NewRequest(http.MethodPost, "/api/v1/nodes/peers", bytes.NewBufferString(`{"node_id":"vps-2","display_name":"香港备节点","region":"HongKong","public_ip":"198.51.100.12","api_url":"https://vps2.example.org/","api_token":"peer-secret"}`))
	reqAddPeer.AddCookie(cookie)
	recAddPeer := httptest.NewRecorder()
	handler.ServeHTTP(recAddPeer, reqAddPeer)
	if recAddPeer.Code != http.StatusOK || len(latestPeers) != 1 || latestPeers[0].APIToken != "peer-secret" {
		t.Fatalf("POST nodes/peers = %d peers=%+v body=%s", recAddPeer.Code, latestPeers, recAddPeer.Body.String())
	}

	reqDelPeer := httptest.NewRequest(http.MethodDelete, "/api/v1/nodes/peers/vps-2", nil)
	reqDelPeer.AddCookie(cookie)
	recDelPeer := httptest.NewRecorder()
	handler.ServeHTTP(recDelPeer, reqDelPeer)
	if recDelPeer.Code != http.StatusOK || len(latestPeers) != 0 {
		t.Fatalf("DELETE nodes/peers/vps-2 = %d peers=%+v", recDelPeer.Code, latestPeers)
	}

	// EventSheet rejects 2 primary legs or duplicate server+channel
	dupSheet := `{"event_name":"test","sites":{"venue":"A","hub":"B"},"signal_groups":[{"id":"g1","name":"CAM1","direction":"venue_to_hub","redundancy_type":"dual_hardware","expected_active":true,"legs":[{"role":"primary","node_id":"vps-1","channel_id":"srt-cam1","mode":"srt-relay","in_port":21111,"out_port":11111},{"role":"primary","node_id":"vps-1","channel_id":"srt-cam2","mode":"srt-relay","in_port":21112,"out_port":11112}]}]}`
	reqDup := httptest.NewRequest(http.MethodPut, "/api/v1/event-sheet", bytes.NewBufferString(dupSheet))
	reqDup.AddCookie(cookie)
	recDup := httptest.NewRecorder()
	handler.ServeHTTP(recDup, reqDup)
	if recDup.Code != http.StatusBadRequest {
		t.Fatalf("PUT duplicate primary roles = %d, want 400", recDup.Code)
	}

	// Stream power switch + live-stop safety guard + running edit lock
	var powerOps []string
	srv.SetPowerFunc(func(_ context.Context, cid string, start bool) error {
		if start {
			powerOps = append(powerOps, "start:"+cid)
		} else {
			powerOps = append(powerOps, "stop:"+cid)
		}
		return nil
	})

	// Make cam1 appear actively flowing (12.5 Mb/s) -> stopping without force must return 409
	localFlowing := model.NodeLiveStatus{
		NodeID: cfg.NodeID, DisplayName: cfg.DisplayName, Online: true,
		Channels: map[string]model.ChannelSample{
			"srt-cam1": {NodeID: cfg.NodeID, ChannelID: "srt-cam1", Mode: model.ModeSRTRelay, ProcessState: "running", SrcConnected: true, SrcMbps: 12.5, FaultCode: model.FaultHealthy},
		},
	}
	srv.UpdateSnapshot(localFlowing, evStore.Get())

	reqStopNoForce := httptest.NewRequest(http.MethodPatch, "/api/v1/signal-groups/cam1/enabled", bytes.NewBufferString(`{"enabled":false,"force":false}`))
	reqStopNoForce.AddCookie(cookie)
	recStopNoForce := httptest.NewRecorder()
	handler.ServeHTTP(recStopNoForce, reqStopNoForce)
	if recStopNoForce.Code != http.StatusConflict {
		t.Fatalf("stop flowing stream without force = %d, want 409 (%s)", recStopNoForce.Code, recStopNoForce.Body.String())
	}

	// While cam1 is running, renaming is allowed but changing channel/port returns 409
	curSheet := evStore.Get()
	curSheet.SignalGroups[0].Name = "主机位 PGM"
	renameBody, _ := json.Marshal(curSheet)
	reqRename := httptest.NewRequest(http.MethodPut, "/api/v1/event-sheet", bytes.NewReader(renameBody))
	reqRename.AddCookie(cookie)
	recRename := httptest.NewRecorder()
	handler.ServeHTTP(recRename, reqRename)
	if recRename.Code != http.StatusOK {
		t.Fatalf("rename running stream = %d, want 200 (%s)", recRename.Code, recRename.Body.String())
	}

	badLockSheet := evStore.Get()
	badLockSheet.SignalGroups[0].Legs[0].InPort = 20099
	badLockBody, _ := json.Marshal(badLockSheet)
	reqBadLock := httptest.NewRequest(http.MethodPut, "/api/v1/event-sheet", bytes.NewReader(badLockBody))
	reqBadLock.AddCookie(cookie)
	recBadLock := httptest.NewRecorder()
	handler.ServeHTTP(recBadLock, reqBadLock)
	if recBadLock.Code != http.StatusConflict {
		t.Fatalf("modify port on running stream = %d, want 409 (%s)", recBadLock.Code, recBadLock.Body.String())
	}

	// Stopping with force=true stops container and unlocks transport editing
	reqStopForce := httptest.NewRequest(http.MethodPatch, "/api/v1/signal-groups/cam1/enabled", bytes.NewBufferString(`{"enabled":false,"force":true}`))
	reqStopForce.AddCookie(cookie)
	recStopForce := httptest.NewRecorder()
	handler.ServeHTTP(recStopForce, reqStopForce)
	if recStopForce.Code != http.StatusOK {
		t.Fatalf("force stop stream = %d, want 200 (%s)", recStopForce.Code, recStopForce.Body.String())
	}

	unlockedSheet := evStore.Get()
	unlockedSheet.SignalGroups[0].Legs[0].InPort = 20099
	unlockedBody, _ := json.Marshal(unlockedSheet)
	reqUnlocked := httptest.NewRequest(http.MethodPut, "/api/v1/event-sheet", bytes.NewReader(unlockedBody))
	reqUnlocked.AddCookie(cookie)
	recUnlocked := httptest.NewRecorder()
	handler.ServeHTTP(recUnlocked, reqUnlocked)
	if recUnlocked.Code != http.StatusOK {
		t.Fatalf("modify port on stopped stream = %d, want 200 (%s)", recUnlocked.Code, recUnlocked.Body.String())
	}

	// Peer channel-power endpoint accepts Bearer cluster token
	reqPeerPow := httptest.NewRequest(http.MethodPost, "/api/peer/channel-power", bytes.NewBufferString(`{"channel_id":"srt-cam1","action":"start","operator":"admin"}`))
	reqPeerPow.Header.Set("Authorization", "Bearer peer-secret")
	reqPeerPow.Header.Set(cluster.PeerNodeHeader, cfg.NodeID)
	recPeerPow := httptest.NewRecorder()
	handler.ServeHTTP(recPeerPow, reqPeerPow)
	if recPeerPow.Code != http.StatusOK {
		t.Fatalf("peer channel-power = %d, want 200 (%s)", recPeerPow.Code, recPeerPow.Body.String())
	}
	if len(powerOps) != 2 || powerOps[0] != "stop:srt-cam1" || powerOps[1] != "start:srt-cam1" {
		t.Fatalf("unexpected powerOps: %+v", powerOps)
	}
}

func TestGzipAndStaticCaching(t *testing.T) {
	cfg := config.DefaultNodeConfig()
	cfg.NodeID = "vps-1"
	st, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	evStore, err := config.NewEventStore("", cfg.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	authMgr := auth.NewManager(cfg.Auth, "")
	clusterMgr := cluster.NewManager(cfg)

	assets := fstest.MapFS{
		"dist/index.html":        &fstest.MapFile{Data: []byte("<html><body>SRT-CAM</body></html>")},
		"dist/assets/app-123.js": &fstest.MapFile{Data: []byte(strings.Repeat("console.log('hello');", 200))},
	}
	srv := NewServer(cfg, evStore, st, authMgr, clusterMgr, nil, nil, assets)
	handler := srv.Handler()

	// 1. JSON API compressed with gzip
	reqAPI := httptest.NewRequest(http.MethodGet, "/api/v1/auth/status", nil)
	reqAPI.Header.Set("Accept-Encoding", "gzip")
	recAPI := httptest.NewRecorder()
	handler.ServeHTTP(recAPI, reqAPI)
	if recAPI.Code != http.StatusOK || recAPI.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("auth/status gzip failed: code=%d enc=%q", recAPI.Code, recAPI.Header().Get("Content-Encoding"))
	}
	gr, err := gzip.NewReader(recAPI.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	plain, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || !strings.Contains(string(plain), `"node_id":"vps-1"`) {
		t.Fatalf("unexpected gunzipped API body: %q err=%v", string(plain), err)
	}

	// 2. Hashed /assets/* file gets immutable cache + gzip
	reqJS := httptest.NewRequest(http.MethodGet, "/assets/app-123.js", nil)
	reqJS.Header.Set("Accept-Encoding", "gzip")
	recJS := httptest.NewRecorder()
	handler.ServeHTTP(recJS, reqJS)
	if recJS.Code != http.StatusOK || recJS.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("assets gzip failed: code=%d enc=%q", recJS.Code, recJS.Header().Get("Content-Encoding"))
	}
	if cc := recJS.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("assets Cache-Control = %q, want immutable", cc)
	}

	// 3. /favicon.ico returns 204 without gzip body
	reqFav := httptest.NewRequest(http.MethodGet, "/favicon.ico", nil)
	reqFav.Header.Set("Accept-Encoding", "gzip")
	recFav := httptest.NewRecorder()
	handler.ServeHTTP(recFav, reqFav)
	if recFav.Code != http.StatusNoContent || recFav.Header().Get("Content-Encoding") != "" || recFav.Body.Len() != 0 {
		t.Fatalf("favicon = code=%d enc=%q len=%d, want 204 empty", recFav.Code, recFav.Header().Get("Content-Encoding"), recFav.Body.Len())
	}

	// 4. Thumbnail endpoint bypasses gzip cleanly
	srv.SetThumbnailFunc(func(channelID string) ([]byte, string, bool) {
		return []byte{0xff, 0xd8, 0xff, 0xe0}, "image/jpeg", true
	})
	reqThumb := httptest.NewRequest(http.MethodGet, "/api/v1/channels/vps-1/srt-cam1/thumbnail", nil)
	reqThumb.Header.Set("Accept-Encoding", "gzip")
	recThumb := httptest.NewRecorder()
	handler.ServeHTTP(recThumb, reqThumb)
	if recThumb.Code != http.StatusOK || recThumb.Header().Get("Content-Encoding") != "" {
		t.Fatalf("thumbnail should bypass gzip: code=%d enc=%q", recThumb.Code, recThumb.Header().Get("Content-Encoding"))
	}

	// 5. SSE endpoint bypasses gzip, supports http.Flusher, and immediately sends initial overview
	sseCtx, sseCancel := context.WithCancel(context.Background())
	sseCancel()
	reqSSE := httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil).WithContext(sseCtx)
	reqSSE.Header.Set("Accept-Encoding", "gzip")
	recSSE := httptest.NewRecorder()
	handler.ServeHTTP(recSSE, reqSSE)
	if recSSE.Code != http.StatusOK || recSSE.Header().Get("Content-Encoding") != "" ||
		!strings.HasPrefix(recSSE.Header().Get("Content-Type"), "text/event-stream") ||
		!strings.Contains(recSSE.Body.String(), "event: overview") {
		t.Fatalf("SSE stream failed: code=%d enc=%q ct=%q body=%q",
			recSSE.Code, recSSE.Header().Get("Content-Encoding"), recSSE.Header().Get("Content-Type"), recSSE.Body.String())
	}

	// 6. GET / inlines bootstrap JSON (auth + overview + high_rtt_ms) with private no-store and Server-Timing
	local := model.NodeLiveStatus{NodeID: cfg.NodeID, DisplayName: cfg.DisplayName, Online: true}
	cfg.Thresholds.HighRTTMs = 380
	srvWithRTT := NewServer(cfg, evStore, st, authMgr, clusterMgr, nil, nil, assets)
	srvWithRTT.UpdateSnapshot(local, evStore.Get())
	reqRoot := httptest.NewRequest(http.MethodGet, "/", nil)
	reqRoot.Header.Set("Accept-Encoding", "gzip")
	recRoot := httptest.NewRecorder()
	srvWithRTT.Handler().ServeHTTP(recRoot, reqRoot)
	if recRoot.Code != http.StatusOK || recRoot.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("GET / failed: code=%d enc=%q", recRoot.Code, recRoot.Header().Get("Content-Encoding"))
	}
	if !strings.Contains(recRoot.Header().Get("Cache-Control"), "no-store") || recRoot.Header().Get("Server-Timing") == "" {
		t.Fatalf("GET / headers missing no-store or Server-Timing: cc=%q st=%q",
			recRoot.Header().Get("Cache-Control"), recRoot.Header().Get("Server-Timing"))
	}
	grRoot, err := gzip.NewReader(recRoot.Body)
	if err != nil {
		t.Fatalf("gunzip root: %v", err)
	}
	rootHTML, _ := io.ReadAll(grRoot)
	_ = grRoot.Close()
	htmlStr := string(rootHTML)
	if !strings.Contains(htmlStr, `id="__srt_cam_boot__"`) || !strings.Contains(htmlStr, `"high_rtt_ms":380`) {
		t.Fatalf("GET / missing bootstrap payload or high_rtt_ms: %s", htmlStr)
	}

	// 7. When auth is enabled and request has no session cookie, GET / MUST NOT leak overview
	hash, err := auth.HashPassword("test-pass-123")
	if err != nil {
		t.Fatal(err)
	}
	cfgAuth := cfg
	cfgAuth.Auth.Username = "admin"
	cfgAuth.Auth.PasswordHash = hash
	cfgAuth.Auth.SessionSecret = "0123456789abcdef0123456789abcdef"
	srvAuth := NewServer(cfgAuth, evStore, st, auth.NewManager(cfgAuth.Auth, ""), clusterMgr, nil, nil, assets)
	srvAuth.UpdateSnapshot(local, evStore.Get())
	recUnauth := httptest.NewRecorder()
	srvAuth.Handler().ServeHTTP(recUnauth, httptest.NewRequest(http.MethodGet, "/", nil))
	if recUnauth.Code != http.StatusOK {
		t.Fatalf("unauthenticated GET / = %d, want 200", recUnauth.Code)
	}
	unauthHTML := recUnauth.Body.String()
	if !strings.Contains(unauthHTML, `"authenticated":false`) || strings.Contains(unauthHTML, `"overview"`) {
		t.Fatalf("unauthenticated GET / leaked overview or missed auth state: %s", unauthHTML)
	}
}

func TestBuildSignalGroupViewsMissingPeerTelemetry(t *testing.T) {
	sheet := config.EventSheet{SignalGroups: []config.SignalGroupConfig{{
		ID: "camera", ExpectedActive: true, RedundancyType: model.RedundancyDualHardware,
		Legs: []config.LegConfig{
			{Role: "primary", NodeID: "primary", ChannelID: "srt-cam1"},
			{Role: "backup", NodeID: "backup", ChannelID: "srt-cam1"},
		},
	}}}
	for _, tc := range []struct {
		name string
		node model.NodeLiveStatus
		code model.FaultCode
	}{
		{"API unavailable", model.NodeLiveStatus{Error: "HTTP 503"}, model.FaultNodeUnreachable},
		{"channel missing", model.NodeLiveStatus{Online: true}, model.FaultNoNativeStats},
		{"snapshot expired", model.NodeLiveStatus{Online: true, Error: "stale"}, model.FaultNoNativeStats},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodes := map[string]model.NodeLiveStatus{
				"primary": {
					Online: true,
					Channels: map[string]model.ChannelSample{
						"srt-cam1": {FaultCode: model.FaultUpstreamOffline},
					},
				},
				"backup": tc.node,
			}
			group := BuildSignalGroupViews(sheet, nodes)[0]
			if group.Severity != model.SeverityTelemetryUnknown || group.ProtectedBy != "" ||
				group.ProductionSwitch != "unknown" || group.MediaContinuity != "unknown" ||
				group.Legs[1].Sample.FaultCode != tc.code || group.Legs[1].NodeOnline != tc.node.Online {
				t.Fatalf("unexpected group after %s: %+v", tc.name, group)
			}
		})
	}
}

func TestSignalStatsResetAndExactTimelineBounds(t *testing.T) {
	hash, err := auth.HashPassword("test-pass-123")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultNodeConfig()
	cfg.Auth.Username = "admin"
	cfg.Auth.PasswordHash = hash
	cfg.Auth.SessionSecret = "0123456789abcdef0123456789abcdef"

	st, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	evStore, err := config.NewEventStore("", cfg.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	authMgr := auth.NewManager(cfg.Auth, "")
	clusterMgr := cluster.NewManager(cfg)
	srv := NewServer(cfg, evStore, st, authMgr, clusterMgr, nil, nil, nil)

	const preTS int64 = 1700000100
	if err := st.InsertSamples(t.Context(), model.HostSample{NodeID: cfg.NodeID, Timestamp: preTS}, []model.ChannelSample{
		{NodeID: cfg.NodeID, ChannelID: "srt-cam1", Timestamp: preTS, Mode: model.ModeSRTRelay, ProcessState: "running", HasNativeStats: true, SrcMbps: 10},
	}); err != nil {
		t.Fatal(err)
	}
	srv.UpdateSnapshot(model.NodeLiveStatus{
		NodeID: cfg.NodeID, DisplayName: cfg.DisplayName, Online: true,
		Channels: map[string]model.ChannelSample{
			"srt-cam1": {NodeID: cfg.NodeID, ChannelID: "srt-cam1", Timestamp: preTS, Mode: model.ModeSRTRelay, ProcessState: "running", FaultCode: model.FaultHealthy},
		},
	}, evStore.Get())

	handler := srv.Handler()
	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "test-pass-123"})
	recLogin := httptest.NewRecorder()
	handler.ServeHTTP(recLogin, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(loginBody)))
	if recLogin.Code != http.StatusOK {
		t.Fatalf("login failed: %d", recLogin.Code)
	}
	cookie := recLogin.Result().Cookies()[0]

	// Subscribe to SSE before reset so immediate push is verified.
	sseCh := make(chan []byte, 4)
	srv.sseMu.Lock()
	srv.sseSubs[sseCh] = struct{}{}
	srv.sseMu.Unlock()
	defer func() {
		srv.sseMu.Lock()
		delete(srv.sseSubs, sseCh)
		srv.sseMu.Unlock()
	}()

	// Unknown signal group -> 404
	req404 := httptest.NewRequest(http.MethodPost, "/api/v1/signal-groups/missing/stats-reset", nil)
	req404.AddCookie(cookie)
	rec404 := httptest.NewRecorder()
	handler.ServeHTTP(rec404, req404)
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("missing group status = %d, want 404", rec404.Code)
	}

	// Malformed JSON -> 400
	reqBad := httptest.NewRequest(http.MethodPost, "/api/v1/signal-groups/cam1/stats-reset", bytes.NewBufferString("{bad"))
	reqBad.AddCookie(cookie)
	recBad := httptest.NewRecorder()
	handler.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("bad json status = %d, want 400", recBad.Code)
	}

	// Set reset with empty body
	reqSet := httptest.NewRequest(http.MethodPost, "/api/v1/signal-groups/cam1/stats-reset", nil)
	reqSet.AddCookie(cookie)
	recSet := httptest.NewRecorder()
	handler.ServeHTTP(recSet, reqSet)
	if recSet.Code != http.StatusOK {
		t.Fatalf("set stats reset failed: %d %s", recSet.Code, recSet.Body.String())
	}
	var setResp struct {
		OK           bool   `json:"ok"`
		GroupID      string `json:"group_id"`
		StatsResetTS int64  `json:"stats_reset_ts"`
	}
	if err := json.Unmarshal(recSet.Body.Bytes(), &setResp); err != nil {
		t.Fatal(err)
	}
	if !setResp.OK || setResp.GroupID != "cam1" || setResp.StatsResetTS < preTS {
		t.Fatalf("unexpected set response: %+v", setResp)
	}

	// Verify immediate SSE push contains stats_reset_ts
	select {
	case raw := <-sseCh:
		var ov OverviewResponse
		if err := json.Unmarshal(raw, &ov); err != nil {
			t.Fatal(err)
		}
		if len(ov.Groups) == 0 || ov.Groups[0].StatsResetTS != setResp.StatsResetTS {
			t.Fatalf("SSE overview missing stats_reset_ts: %+v", ov.Groups)
		}
	default:
		t.Fatal("expected immediate SSE broadcast on stats reset")
	}

	// Verify GET /api/v1/overview reflects stats_reset_ts
	reqOv := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	reqOv.AddCookie(cookie)
	recOv := httptest.NewRecorder()
	handler.ServeHTTP(recOv, reqOv)
	var ovResp OverviewResponse
	if err := json.Unmarshal(recOv.Body.Bytes(), &ovResp); err != nil {
		t.Fatal(err)
	}
	if ovResp.Groups[0].StatsResetTS != setResp.StatsResetTS {
		t.Fatalf("overview stats_reset_ts = %d, want %d", ovResp.Groups[0].StatsResetTS, setResp.StatsResetTS)
	}

	// Verify exact from==to timeline query returns exact bounds without falling back to T-300
	exactTS := setResp.StatsResetTS + 1
	reqTL := httptest.NewRequest(http.MethodGet, "/api/v1/timeline/cam1?from="+itoa(exactTS)+"&to="+itoa(exactTS), nil)
	reqTL.AddCookie(cookie)
	recTL := httptest.NewRecorder()
	handler.ServeHTTP(recTL, reqTL)
	if recTL.Code != http.StatusOK {
		t.Fatalf("exact timeline failed: %d %s", recTL.Code, recTL.Body.String())
	}
	var tlResp GroupTimelineResponse
	if err := json.Unmarshal(recTL.Body.Bytes(), &tlResp); err != nil {
		t.Fatal(err)
	}
	if tlResp.FromTS != exactTS || tlResp.ToTS != exactTS || len(tlResp.Legs[0].Samples) != 0 {
		t.Fatalf("expected exact empty timeline [%d,%d], got [%d,%d] samples=%d",
			exactTS, exactTS, tlResp.FromTS, tlResp.ToTS, len(tlResp.Legs[0].Samples))
	}

	// Verify from = resetTS+1 excludes pre-reset sample (preTS) while history remains intact
	if err := st.InsertSamples(t.Context(), model.HostSample{NodeID: cfg.NodeID, Timestamp: preTS + 1}, []model.ChannelSample{
		{NodeID: cfg.NodeID, ChannelID: "srt-cam1", Timestamp: preTS + 1, Mode: model.ModeSRTRelay, ProcessState: "running", HasNativeStats: true, SrcMbps: 11},
	}); err != nil {
		t.Fatal(err)
	}
	full, err := st.QueryChannelTimeline(t.Context(), cfg.NodeID, "srt-cam1", preTS-10, preTS+10, 100)
	if err != nil || len(full) != 2 {
		t.Fatalf("reset deleted history samples: got %d err=%v", len(full), err)
	}
	// Querying starting at preTS+1 excludes preTS
	reqPost := httptest.NewRequest(http.MethodGet, "/api/v1/timeline/cam1?from="+itoa(preTS+1)+"&to="+itoa(preTS+1), nil)
	reqPost.AddCookie(cookie)
	recPost := httptest.NewRecorder()
	handler.ServeHTTP(recPost, reqPost)
	var postResp GroupTimelineResponse
	if err := json.Unmarshal(recPost.Body.Bytes(), &postResp); err != nil {
		t.Fatal(err)
	}
	if len(postResp.Legs[0].Samples) != 1 || postResp.Legs[0].Samples[0].Timestamp != preTS+1 {
		t.Fatalf("unexpected post-reset samples: %+v", postResp.Legs[0].Samples)
	}

	// Clear reset
	reqClear := httptest.NewRequest(http.MethodPost, "/api/v1/signal-groups/cam1/stats-reset", bytes.NewBufferString(`{"clear":true}`))
	reqClear.AddCookie(cookie)
	recClear := httptest.NewRecorder()
	handler.ServeHTTP(recClear, reqClear)
	if recClear.Code != http.StatusOK {
		t.Fatalf("clear stats reset failed: %d %s", recClear.Code, recClear.Body.String())
	}
	select {
	case raw := <-sseCh:
		var ov OverviewResponse
		if err := json.Unmarshal(raw, &ov); err != nil {
			t.Fatal(err)
		}
		if ov.Groups[0].StatsResetTS != 0 {
			t.Fatalf("expected cleared SSE stats_reset_ts=0, got %d", ov.Groups[0].StatsResetTS)
		}
	default:
		t.Fatal("expected immediate SSE broadcast on stats reset clear")
	}

	// Audit entries recorded for both actions
	audits, err := st.QueryAudit(t.Context(), 10)
	if err != nil {
		t.Fatal(err)
	}
	var sawReset, sawClear bool
	for _, a := range audits {
		if a.Action == "reset_stats" {
			sawReset = true
		}
		if a.Action == "clear_stats_reset" {
			sawClear = true
		}
	}
	if !sawReset || !sawClear {
		t.Fatalf("missing expected audit logs: sawReset=%v sawClear=%v entries=%+v", sawReset, sawClear, audits)
	}
}

func TestSignalStatsResetSkewGuardAndSnapshotPreservation(t *testing.T) {
	hash, err := auth.HashPassword("test-pass-123")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultNodeConfig()
	cfg.Auth.Username = "admin"
	cfg.Auth.PasswordHash = hash
	cfg.Auth.SessionSecret = "0123456789abcdef0123456789abcdef"

	st, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	evStore, err := config.NewEventStore("", cfg.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(cfg, evStore, st, auth.NewManager(cfg.Auth, ""), cluster.NewManager(cfg), nil, nil, nil)

	skewMs := int64(600000)
	nowSec := time.Now().Unix()
	local := model.NodeLiveStatus{
		NodeID: cfg.NodeID, DisplayName: cfg.DisplayName, Online: true,
		Channels: map[string]model.ChannelSample{
			"srt-cam1": {NodeID: cfg.NodeID, ChannelID: "srt-cam1", Timestamp: nowSec + 600, Mode: model.ModeSRTRelay, ProcessState: "running", FaultCode: model.FaultHealthy},
		},
	}
	srv.UpdateSnapshot(local, evStore.Get())
	srv.mu.Lock()
	for gi := range srv.overview.Groups {
		if srv.overview.Groups[gi].ID == "cam1" {
			for li := range srv.overview.Groups[gi].Legs {
				srv.overview.Groups[gi].Legs[li].ClockSkewMs = &skewMs
			}
		}
	}
	srv.mu.Unlock()

	handler := srv.Handler()
	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "test-pass-123"})
	recLogin := httptest.NewRecorder()
	handler.ServeHTTP(recLogin, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(loginBody)))
	cookie := recLogin.Result().Cookies()[0]

	before := time.Now().Unix()
	reqSet := httptest.NewRequest(http.MethodPost, "/api/v1/signal-groups/cam1/stats-reset", nil)
	reqSet.AddCookie(cookie)
	recSet := httptest.NewRecorder()
	handler.ServeHTTP(recSet, reqSet)
	if recSet.Code != http.StatusOK {
		t.Fatalf("set stats reset failed: %d %s", recSet.Code, recSet.Body.String())
	}
	var setResp struct {
		StatsResetTS int64 `json:"stats_reset_ts"`
	}
	if err := json.Unmarshal(recSet.Body.Bytes(), &setResp); err != nil {
		t.Fatal(err)
	}
	if setResp.StatsResetTS < before || setResp.StatsResetTS > time.Now().Unix()+2 {
		t.Fatalf("skewed leg pulled stats_reset_ts out of bounds: got %d (before=%d)", setResp.StatsResetTS, before)
	}

	sseCh := make(chan []byte, 4)
	srv.sseMu.Lock()
	srv.sseSubs[sseCh] = struct{}{}
	srv.sseMu.Unlock()
	defer func() {
		srv.sseMu.Lock()
		delete(srv.sseSubs, sseCh)
		srv.sseMu.Unlock()
	}()

	// Verify concurrent UpdateSnapshot preserves StatsResetTS in overview and SSE.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 10 {
			srv.UpdateSnapshot(local, evStore.Get())
		}
	}()
	for range 5 {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/signal-groups/cam1/stats-reset", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("concurrent reset failed: %d", rec.Code)
		}
	}
	<-done

	ov := srv.UpdateSnapshot(local, evStore.Get())
	if ov.Groups[0].StatsResetTS < setResp.StatsResetTS {
		t.Fatalf("UpdateSnapshot lost StatsResetTS: got %d, want >= %d", ov.Groups[0].StatsResetTS, setResp.StatsResetTS)
	}
	var sawSSE bool
	for {
		select {
		case raw := <-sseCh:
			var push OverviewResponse
			if err := json.Unmarshal(raw, &push); err != nil {
				t.Fatal(err)
			}
			if push.Groups[0].StatsResetTS < setResp.StatsResetTS {
				t.Fatalf("SSE pushed stale StatsResetTS: got %d, want >= %d", push.Groups[0].StatsResetTS, setResp.StatsResetTS)
			}
			sawSSE = true
		default:
			if !sawSSE {
				t.Fatal("expected SSE broadcast from UpdateSnapshot")
			}
			return
		}
	}
}

func itoa(v int64) string {
	var buf [20]byte
	i := len(buf)
	for {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
		if v == 0 {
			return string(buf[i:])
		}
	}
}

