package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExampleConfigsValid(t *testing.T) {
	cfgPath := filepath.Join("..", "..", "deploy", "config.example.json")
	cfg, err := LoadNodeConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadNodeConfig(%s): %v", cfgPath, err)
	}
	if cfg.NodeID != "vps-1" || len(cfg.Peers) != 2 {
		t.Fatalf("unexpected example node config: node=%q peers=%d", cfg.NodeID, len(cfg.Peers))
	}

	evPath := filepath.Join("..", "..", "deploy", "event-sheet.example.json")
	store, err := NewEventStore(evPath, cfg.NodeID)
	if err != nil {
		t.Fatalf("NewEventStore(%s): %v", evPath, err)
	}
	sheet := store.Get()
	if len(sheet.SignalGroups) < 5 {
		t.Fatalf("expected bidirectional example groups, got %d", len(sheet.SignalGroups))
	}
	if err := ValidateEventSheet(sheet); err != nil {
		t.Fatalf("ValidateEventSheet failed: %v", err)
	}
}

func TestCrossGroupChannelAndPortConflictValidation(t *testing.T) {
	base := func() EventSheet {
		return EventSheet{
			EventName: "Conflict Test",
			Sites:     SitesConfig{Venue: "A", Hub: "B"},
			SignalGroups: []SignalGroupConfig{
				{
					ID: "g1", Name: "讯道 1", Direction: "venue_to_hub", RedundancyType: "single",
					Legs: []LegConfig{{Role: "single", NodeID: "vps-1", ChannelID: "srt-cam1", Mode: "srt-relay", InPort: 20001, OutPort: 21001}},
				},
				{
					ID: "g2", Name: "讯道 2", Direction: "venue_to_hub", RedundancyType: "single",
					Legs: []LegConfig{{Role: "single", NodeID: "vps-1", ChannelID: "srt-cam2", Mode: "srt-relay", InPort: 20002, OutPort: 21002}},
				},
			},
		}
	}

	// Valid distinct channels & ports on same node
	if err := ValidateEventSheet(base()); err != nil {
		t.Fatalf("expected valid sheet, got: %v", err)
	}

	// Same node + same channel across two different signals -> must fail
	dupChan := base()
	dupChan.SignalGroups[1].Legs[0].ChannelID = "srt-cam1"
	if err := ValidateEventSheet(dupChan); err == nil {
		t.Fatalf("expected error on duplicate channel across signals")
	}

	// Same node + same port across two different signals -> must fail
	dupPort := base()
	dupPort.SignalGroups[1].Legs[0].InPort = 20001
	if err := ValidateEventSheet(dupPort); err == nil {
		t.Fatalf("expected error on duplicate port across signals on same node")
	}

	// Same node + in_port colliding with another group's out_port -> must fail
	crossPort := base()
	crossPort.SignalGroups[1].Legs[0].InPort = 21001
	if err := ValidateEventSheet(crossPort); err == nil {
		t.Fatalf("expected error on in_port colliding with out_port on same node")
	}

	// Different nodes using same channel & ports -> must succeed
	diffNode := base()
	diffNode.SignalGroups[1].Legs[0].NodeID = "vps-2"
	diffNode.SignalGroups[1].Legs[0].ChannelID = "srt-cam1"
	diffNode.SignalGroups[1].Legs[0].InPort = 20001
	diffNode.SignalGroups[1].Legs[0].OutPort = 21001
	if err := ValidateEventSheet(diffNode); err != nil {
		t.Fatalf("expected different nodes to allow same channel/port, got: %v", err)
	}

	// Retired Mode B (udp-passthrough) must be rejected in V4
	modeB := base()
	modeB.SignalGroups[1].Legs[0] = LegConfig{
		Role: "single", NodeID: "vps-1", ChannelID: "srt-pass1", Mode: "udp-passthrough",
		InPort: 31111, OutPort: 20001, TargetAddr: "203.0.113.10:20001",
	}
	if err := ValidateEventSheet(modeB); err == nil {
		t.Fatalf("expected retired udp-passthrough mode to be rejected")
	}
}

func TestValidateEditLock(t *testing.T) {
	cur := EventSheet{
		EventName: "Lock Test",
		Sites:     SitesConfig{Venue: "A", Hub: "B"},
		SignalGroups: []SignalGroupConfig{
			{
				ID: "live", Name: "PGM", Direction: "venue_to_hub", RedundancyType: "single",
				Enabled: BoolPtr(true), ExpectedActive: true,
				Legs: []LegConfig{{Role: "single", NodeID: "vps-1", ChannelID: "srt-cam1", Mode: "srt-relay", Carrier: "电信", InPort: 20001, OutPort: 21001}},
			},
			{
				ID: "stopped", Name: "CAM2", Direction: "venue_to_hub", RedundancyType: "single",
				Enabled: BoolPtr(false), ExpectedActive: false,
				Legs: []LegConfig{{Role: "single", NodeID: "vps-1", ChannelID: "srt-cam2", Mode: "srt-relay", Carrier: "公网", InPort: 20002, OutPort: 21002}},
			},
		},
	}

	// Allowed: renaming running stream, changing remarks/alarm, and editing stopped stream's port/channel
	okNext := cur
	okNext.SignalGroups = []SignalGroupConfig{
		{
			ID: "live", Name: "主机位 PGM", Direction: "hub_to_venue", RedundancyType: "single",
			Enabled: BoolPtr(true), ExpectedActive: false, Notes: "已改备注",
			Legs: []LegConfig{{Role: "single", NodeID: "vps-1", ChannelID: "srt-cam1", Mode: "srt-relay", Carrier: "联通备注", InPort: 20001, OutPort: 21001}},
		},
		{
			ID: "stopped", Name: "CAM2", Direction: "venue_to_hub", RedundancyType: "single",
			Enabled: BoolPtr(false), ExpectedActive: false,
			Legs: []LegConfig{{Role: "single", NodeID: "vps-1", ChannelID: "srt-cam3", Mode: "srt-relay", Carrier: "公网", InPort: 20003, OutPort: 21003}},
		},
	}
	if err := ValidateEditLock(cur, okNext); err != nil {
		t.Fatalf("expected metadata edit on running + transport edit on stopped to succeed, got: %v", err)
	}

	// Blocked: changing running stream's channel/port
	badPort := cur
	badPort.SignalGroups = []SignalGroupConfig{
		{
			ID: "live", Name: "PGM", Direction: "venue_to_hub", RedundancyType: "single",
			Enabled: BoolPtr(true), ExpectedActive: true,
			Legs: []LegConfig{{Role: "single", NodeID: "vps-1", ChannelID: "srt-cam4", Mode: "srt-relay", Carrier: "电信", InPort: 20004, OutPort: 21004}},
		},
		cur.SignalGroups[1],
	}
	if err := ValidateEditLock(cur, badPort); err == nil {
		t.Fatalf("expected error when modifying channel/port of running stream")
	}

	// Blocked: deleting running stream
	badDel := cur
	badDel.SignalGroups = []SignalGroupConfig{cur.SignalGroups[1]}
	if err := ValidateEditLock(cur, badDel); err == nil {
		t.Fatalf("expected error when deleting running stream")
	}

	// Allowed: deleting stopped stream
	okDel := cur
	okDel.SignalGroups = []SignalGroupConfig{cur.SignalGroups[0]}
	if err := ValidateEditLock(cur, okDel); err != nil {
		t.Fatalf("expected deleting stopped stream to succeed, got: %v", err)
	}
}

func TestBackupConfigFileAndLegacyModeBRejection(t *testing.T) {
	dir := t.TempDir()
	origPath := filepath.Join(dir, "event-sheet.json")
	raw := []byte(`{
  "event_name": "Legacy Mode B",
  "sites": {"venue": "A", "hub": "B"},
  "signal_groups": [
    {
      "id": "p1",
      "name": "PASS-1",
      "direction": "venue_to_hub",
      "redundancy_type": "single",
      "legs": [{"role": "single", "node_id": "vps-1", "channel_id": "srt-pass1", "mode": "udp-passthrough", "in_port": 31111, "out_port": 20001}]
    }
  ]
}`)
	if err := os.WriteFile(origPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	bakPath, err := BackupConfigFile(origPath)
	if err != nil {
		t.Fatalf("BackupConfigFile failed: %v", err)
	}
	if bakPath == origPath {
		t.Fatalf("backup path must differ from original path")
	}
	bakData, err := os.ReadFile(bakPath)
	if err != nil || string(bakData) != string(raw) {
		t.Fatalf("backup content mismatch: err=%v", err)
	}

	_, err = NewEventStore(origPath, "vps-1")
	if err == nil {
		t.Fatalf("expected legacy Mode B event-sheet to be rejected")
	}
	msg := err.Error()
	for _, want := range []string{"udp-passthrough", "check-config", "v2-final"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("expected %q in migration/rollback guidance error, got: %s", want, msg)
		}
	}
	afterOrig, err := os.ReadFile(origPath)
	if err != nil || string(afterOrig) != string(raw) {
		t.Fatalf("original legacy config file must never be mutated on rejection")
	}
}

func TestBackupConfigFilePreservesRapidCopies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	var copies []string
	for _, content := range []string{"before upgrade", "candidate", "after rollback"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		copyPath, err := BackupConfigFile(path)
		if err != nil {
			t.Fatal(err)
		}
		copies = append(copies, copyPath)
	}
	for i, want := range []string{"before upgrade", "candidate", "after rollback"} {
		raw, err := os.ReadFile(copies[i])
		if err != nil || string(raw) != want {
			t.Fatalf("backup %d = %q, err=%v, want %q", i, raw, err, want)
		}
	}
}

func TestValidateChannelIDAllowlist(t *testing.T) {
	for _, bad := range []string{"srt-camd", "caddy", "../etc/passwd", "bad space", "-leading"} {
		sheet := DefaultEventSheet("vps-1")
		sheet.SignalGroups[0].Legs[0].ChannelID = bad
		if err := ValidateEventSheet(sheet); err == nil {
			t.Fatalf("expected invalid/reserved channel_id %q to fail validation", bad)
		}
	}
}

func TestHighRTTThresholdZeroSurvivesReload(t *testing.T) {
	load := func(raw string) NodeConfig {
		t.Helper()
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadNodeConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	for raw, want := range map[string]float64{
		`{"node_id":"vps-1"}`: 250,
		`{"node_id":"vps-1","thresholds":{"min_flow_mbps":0.2}}`: 250,
		`{"node_id":"vps-1","thresholds":{"high_rtt_ms":null}}`:  250,
		`{"node_id":"vps-1","thresholds":{"high_rtt_ms":-5}}`:    250,
		`{"node_id":"vps-1","thresholds":{"high_rtt_ms":0}}`:     0,
		`{"node_id":"vps-1","thresholds":{"high_rtt_ms":180}}`:   180,
	} {
		if got := load(raw).Thresholds.HighRTTMs; got != want {
			t.Errorf("%s: high_rtt_ms = %v, want %v", raw, got, want)
		}
	}

	// An unrelated settings save reloads the file, edits one field and writes it back.
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := DefaultNodeConfig()
	cfg.Thresholds.HighRTTMs = 0
	for i := 0; i < 2; i++ {
		if err := SaveNodeConfig(path, cfg); err != nil {
			t.Fatal(err)
		}
		next, err := LoadNodeConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		next.DisplayName = "renamed"
		cfg = next
	}
	if cfg.Thresholds.HighRTTMs != 0 {
		t.Fatalf("disabled RTT threshold became %v after a save and reload", cfg.Thresholds.HighRTTMs)
	}
}
