package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	webassets "github.com/yikkrrtykj/srt-cam/web"

	"github.com/yikkrrtykj/srt-cam/internal/auth"
	"github.com/yikkrrtykj/srt-cam/internal/cluster"
	"github.com/yikkrrtykj/srt-cam/internal/collector"
	"github.com/yikkrrtykj/srt-cam/internal/config"
	"github.com/yikkrrtykj/srt-cam/internal/diagnosis"
	"github.com/yikkrrtykj/srt-cam/internal/model"
	"github.com/yikkrrtykj/srt-cam/internal/notify"
	"github.com/yikkrrtykj/srt-cam/internal/preview"
	"github.com/yikkrrtykj/srt-cam/internal/storage"
	"github.com/yikkrrtykj/srt-cam/internal/web"
)

func updateDiskNodeConfig(cfgPath string, mutate func(*config.NodeConfig)) error {
	if cfgPath == "" {
		return nil
	}
	diskCfg, err := config.LoadNodeConfig(cfgPath)
	if err != nil {
		return err
	}
	mutate(&diskCfg)
	return config.SaveNodeConfig(cfgPath, diskCfg)
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "hash-password" {
		runHashPassword(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "check-config" {
		runCheckConfig(os.Args[2:])
		return
	}

	cfgPath := flag.String("config", "", "path to node config.json")
	eventsPath := flag.String("events", "", "path to event-sheet.json")
	listenOverride := flag.String("listen", "", "override HTTP listen address (e.g. 127.0.0.1:8080)")
	demoMode := flag.Bool("demo", false, "run offline demo mode with simulated 3-VPS bidirectional failover")
	flag.Parse()

	cfg := config.DefaultNodeConfig()
	if *cfgPath != "" {
		loaded, err := config.LoadNodeConfig(*cfgPath)
		if err != nil {
			log.Fatalf("STOP: %v", err)
		}
		cfg = loaded
	}
	if *listenOverride != "" {
		cfg.ListenAddr = *listenOverride
	}
	if *demoMode {
		cfg.DemoMode = true
		if *cfgPath == "" {
			cfg.DBPath = ":memory:"
			cfg.DisplayName = "VPS-1 (主节点·电信优化)"
			cfg.Region = "Singapore"
			cfg.PublicIP = "198.51.100.11"
			cfg.Peers = []config.PeerNodeConfig{
				{NodeID: "vps-2", DisplayName: "VPS-2 (备节点·公网)", Region: "HongKong", PublicIP: "198.51.100.12"},
				{NodeID: "vps-3", DisplayName: "VPS-3 (备节点·联通优化)", Region: "Tokyo", PublicIP: "198.51.100.13"},
			}
		}
	}

	evStore, err := config.NewEventStore(*eventsPath, cfg.NodeID)
	if err != nil {
		log.Fatalf("STOP: %v", err)
	}

	store, err := storage.Open(cfg.DBPath)
	if err != nil {
		log.Fatalf("STOP: open storage: %v", err)
	}
	defer store.Close()

	if closed, err := store.CloseOrphanFaultEvents(context.Background(), time.Now().Unix()); err != nil {
		log.Printf("[srt-camd] close orphan fault events error: %v", err)
	} else if closed > 0 {
		log.Printf("[srt-camd] closed %d orphan fault events from previous run", closed)
	}

	if cfg.DemoMode {
		seedDemoHistory(context.Background(), store, cfg, evStore.Get())
	}

	col := collector.New(cfg)
	clusterMgr := cluster.NewManager(cfg)
	authMgr := auth.NewManager(cfg.Auth, cfg.ClusterToken)
	alertMgr := notify.NewAlertManager(cfg.NodeID, cfg.IsPrimaryMonitor, cfg.Feishu, store, nil)
	defer alertMgr.Close()
	previewMgr := preview.NewManager(cfg.Previews)

	srv := web.NewServer(
		cfg,
		evStore,
		store,
		authMgr,
		clusterMgr,
		col.RestartLocalChannel,
		web.NewFeishuTestFunc(cfg),
		webassets.Dist,
	)
	srv.SetLogsFunc(col.ChannelLogs)
	srv.SetPowerFunc(col.SetLocalChannelPower)
	refreshCh := make(chan struct{}, 1)
	srv.SetRefreshFunc(func() {
		select {
		case refreshCh <- struct{}{}:
		default:
		}
	})
	srv.SetThumbnailFunc(func(channelID string) ([]byte, string, bool) {
		previewMgr.Touch(channelID)
		snap, ok := previewMgr.Snapshot(channelID, 30*time.Second)
		if !ok {
			return nil, "", false
		}
		return snap.Data, snap.ContentType, true
	})
	srv.SetAlertConfigCallback(*cfgPath != "", func(feishu config.FeishuConfig, th config.ThresholdConfig) error {
		if err := updateDiskNodeConfig(*cfgPath, func(diskCfg *config.NodeConfig) {
			diskCfg.Feishu = feishu
			diskCfg.Thresholds = th
		}); err != nil {
			return err
		}
		alertMgr.UpdateConfig(feishu)
		col.UpdateThresholds(th)
		return nil
	})
	srv.SetNodesConfigCallback(func(displayName, region, publicIP string, peers []config.PeerNodeConfig) error {
		if err := updateDiskNodeConfig(*cfgPath, func(diskCfg *config.NodeConfig) {
			diskCfg.DisplayName = displayName
			diskCfg.Region = region
			diskCfg.PublicIP = publicIP
			diskCfg.Peers = peers
		}); err != nil {
			return err
		}
		col.UpdateLocalMeta(displayName, region, publicIP)
		clusterMgr.UpdatePeers(peers)
		return nil
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	initialSheet, lastEventRev := evStore.GetWithRevision()
	previewMgr.SyncEventSheet(cfg.NodeID, initialSheet)
	previewMgr.Start(ctx)

	// Run initial sample immediately so first page load has complete live data
	runCycle(ctx, cfg, evStore, &lastEventRev, col, clusterMgr, store, alertMgr, previewMgr, srv)

	var bgWG sync.WaitGroup
	// Background telemetry & alert loop
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		ticker := time.NewTicker(time.Duration(cfg.SampleIntervalSec) * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-refreshCh:
				runCycle(ctx, cfg, evStore, &lastEventRev, col, clusterMgr, store, alertMgr, previewMgr, srv)
			case <-ticker.C:
				runCycle(ctx, cfg, evStore, &lastEventRev, col, clusterMgr, store, alertMgr, previewMgr, srv)
			}
		}
	}()

	// Decoupled retention pruning goroutine so slow cleanup never stalls 2s telemetry collection.
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		pruneTicker := time.NewTicker(1 * time.Hour)
		defer pruneTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-pruneTicker.C:
				cutoff := time.Now().Add(-time.Duration(cfg.RetentionDays) * 24 * time.Hour).Unix()
				if n, err := store.PruneOlderThan(ctx, cutoff); err != nil {
					if ctx.Err() == nil {
						log.Printf("[srt-camd] prune error: %v", err)
					}
				} else if n > 0 {
					log.Printf("[srt-camd] pruned %d telemetry rows older than %d days", n, cfg.RetentionDays)
				}
			}
		}
	}()

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}

	log.Printf("[srt-camd] node=%s listen=http://%s demo=%v auth=%v feishu=%v peers=%d",
		cfg.NodeID, cfg.ListenAddr, cfg.DemoMode, authMgr.IsAuthEnabled(), cfg.Feishu.Enabled, len(cfg.Peers))

	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("STOP: http server error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("[srt-camd] shutting down control plane (data-plane relay containers untouched)")
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutCtx)
	bgWG.Wait()
	alertMgr.Close()
}

func runCycle(
	ctx context.Context,
	cfg config.NodeConfig,
	evStore *config.EventStore,
	lastEventRev *uint64,
	col *collector.Collector,
	clusterMgr *cluster.Manager,
	store *storage.Store,
	alertMgr *notify.AlertManager,
	previewMgr *preview.Manager,
	srv *web.Server,
) {
	sheet, rev := evStore.GetWithRevision()
	if rev != *lastEventRev {
		previewMgr.SyncEventSheet(cfg.NodeID, sheet)
		*lastEventRev = rev
	}

	var localStatus model.NodeLiveStatus
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		var samples []model.ChannelSample
		localStatus, samples = col.CollectOnce(ctx, sheet)
		if !cfg.DemoMode {
			for i := range samples {
				sample := &samples[i]
				if sample.Mode == model.ModeSRTRelay && sample.SrcConnected && sample.SrcMbps >= 0.1 {
					if meta, ok := previewMgr.VideoMeta(sample.ChannelID, 35*time.Second); ok {
						// Prefer inline PTS-exact FPS from srt-engine /v1/stats; fall back to ffmpeg probe FPS.
						if sample.VideoFPS <= 0 && meta.FPS > 0 {
							sample.VideoFPS = meta.FPS
						}
						sample.VideoResolution = meta.Resolution
						sample.VideoCodec = meta.Codec
						sample.AudioCodec = meta.AudioCodec
						sample.AudioSampleRate = meta.AudioSampleRate
						sample.AudioBitrateKbps = meta.AudioBitrateKbps
						sample.AudioChannels = meta.AudioChannels
						sample.AudioTracks = meta.AudioTracks
						sample.AudioDetail = meta.AudioDetail
						localStatus.Channels[sample.ChannelID] = *sample
					}
				}
			}
		}
		if err := store.InsertSamples(ctx, localStatus.Host, samples); err != nil && ctx.Err() == nil {
			log.Printf("[srt-camd] InsertSamples error: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		clusterMgr.PollPeers(ctx, sheet)
	}()
	wg.Wait()

	ov := srv.UpdateSnapshot(localStatus, sheet)

	var onlineNodeIDs []string
	for _, n := range ov.Nodes {
		if n.Online && n.NodeID != "" {
			onlineNodeIDs = append(onlineNodeIDs, n.NodeID)
		}
	}
	primaryHealthy := clusterMgr.CheckPrimaryHealthy(ctx)
	alertMgr.EvaluateWithOnlineNodes(ctx, time.Now(), sheet.EventName, ov.Groups, primaryHealthy, onlineNodeIDs)
}

func runHashPassword(args []string) {
	fs := flag.NewFlagSet("hash-password", flag.ExitOnError)
	pw := fs.String("password", "", "plaintext password to hash with bcrypt")
	_ = fs.Parse(args)
	if *pw == "" {
		log.Fatal("Usage: srt-camd hash-password --password 'YourStrongPassword'")
	}
	hash, err := auth.HashPassword(*pw)
	if err != nil {
		log.Fatalf("STOP: %v", err)
	}
	fmt.Println(hash)
}

func runCheckConfig(args []string) {
	fs := flag.NewFlagSet("check-config", flag.ExitOnError)
	cfgPath := fs.String("config", "", "optional path to node config.json to validate")
	eventsPath := fs.String("events", "", "path to event-sheet.json to validate")
	backup := fs.Bool("backup", false, "create a timestamped read-only backup copy before validation without modifying the original file")
	_ = fs.Parse(args)

	if *cfgPath == "" && *eventsPath == "" {
		log.Fatal("Usage: srt-camd check-config [--config /etc/srt-cam/config.json] [--events /etc/srt-cam/event-sheet.json] [--backup]")
	}

	nodeID := "vps-1"
	if *cfgPath != "" {
		if *backup {
			bak, err := config.BackupConfigFile(*cfgPath)
			if err != nil {
				log.Fatalf("STOP: backup config failed: %v", err)
			}
			fmt.Printf("Backed up node config -> %s\n", bak)
		}
		cfg, err := config.LoadNodeConfig(*cfgPath)
		if err != nil {
			log.Fatalf("INVALID node config %q: %v", *cfgPath, err)
		}
		nodeID = cfg.NodeID
		fmt.Printf("OK node config: %s (node_id=%s peers=%d)\n", *cfgPath, cfg.NodeID, len(cfg.Peers))
	}

	if *eventsPath != "" {
		if _, err := os.Stat(*eventsPath); err != nil {
			log.Fatalf("INVALID event sheet %q: %v", *eventsPath, err)
		}
		if *backup {
			bak, err := config.BackupConfigFile(*eventsPath)
			if err != nil {
				log.Fatalf("STOP: backup event sheet failed: %v", err)
			}
			fmt.Printf("Backed up event sheet -> %s\n", bak)
		}
		evStore, err := config.NewEventStore(*eventsPath, nodeID)
		if err != nil {
			log.Fatalf("INVALID event sheet %q: %v", *eventsPath, err)
		}
		sheet := evStore.Get()
		if err := config.ValidateEventSheet(sheet); err != nil {
			log.Fatalf("INVALID event sheet %q: %v", *eventsPath, err)
		}
		fmt.Printf("OK event sheet: %s (event=%q groups=%d)\n", *eventsPath, sheet.EventName, len(sheet.SignalGroups))
	}
}

// seedDemoHistory populates 20 minutes of realistic historical samples + a primary failover event
// in --demo mode so the 4-layer synchronized timeline & evidence screenshot mode are immediately rich.
func seedDemoHistory(ctx context.Context, store *storage.Store, cfg config.NodeConfig, sheet config.EventSheet) {
	now := time.Now().Unix()
	start := now - 20*60
	incidentStart := now - 8*60
	incidentEnd := now - 6*60

	for ts := start; ts <= now; ts += 5 {
		t := float64(ts)
		host := model.HostSample{
			Timestamp:       ts,
			NodeID:          cfg.NodeID,
			CPUPercent:      14.5 + 3.5*math.Sin(t/40.0),
			MemPercent:      31.5,
			NetRxMbps:       48.0 + 2.0*math.Cos(t/30.0),
			NetTxMbps:       48.0 + 2.0*math.Cos(t/30.0),
			UDPRcvbufErrors: 0,
			Load1:           0.40,
		}
		var batch []model.ChannelSample
		for idx, grp := range sheet.SignalGroups {
			for _, leg := range grp.Legs {
				if leg.NodeID != cfg.NodeID {
					continue
				}
				baseRate := 12.0 + float64(idx%4)*1.6
				srcPeerIP := fmt.Sprintf("198.51.100.%d", 41+idx)
				dstPeerIP := leg.TargetAddr
				if dstPeerIP == "" {
					dstPeerIP = fmt.Sprintf("203.0.113.%d", 21+idx)
				}
				if grp.Direction == model.DirectionHubToVenue {
					srcPeerIP = fmt.Sprintf("203.0.113.%d", 21+idx)
					dstPeerIP = fmt.Sprintf("198.51.100.%d", 51+idx)
				}
				s := model.ChannelSample{
					Timestamp:             ts,
					NodeID:                cfg.NodeID,
					ChannelID:             leg.ChannelID,
					Mode:                  leg.Mode,
					ProcessState:          "running",
					RestartCount:          0,
					UptimeSec:             86400 * 4,
					HasNativeStats:        true,
					EngineVersion:         "srt-engine/4.0.1",
					InstanceID:            fmt.Sprintf("demo000000000000000000000000%04d", idx+1),
					SampledAtMs:           ts*1000 - 120,
					FetchedAtMs:           ts * 1000,
					StoredAtMs:            ts*1000 + 20,
					StatsAgeMs:            120,
					StatsStatus:           "ok",
					EgressRemoteRcvStatus: "unsupported",
					AppConservationOK:     true,
					PathMedium:            "WAN",
					SrcBufReqBytes:        33554432,
					SrcBufEffBytes:        33554432,
					DstBufReqBytes:        33554432,
					DstBufEffBytes:        33554432,
					QueueCap:              512,
				}
				if grp.ExpectedActive {
					s.SrcPeerIP = srcPeerIP
					s.DstPeerIP = dstPeerIP
					s.SrcConnected = true
					s.DstConnected = true
					s.SrcMbps = baseRate + 0.3*math.Sin(t/15.0+float64(idx))
					s.IngestLogicalMbps = s.SrcMbps
					s.IngestPathMbps = s.SrcMbps
					s.DstMbps = s.SrcMbps
					s.EgressLogicalMbps = s.DstMbps
					s.EgressPathMbps = s.DstMbps
					s.SrcPackets = int64(s.SrcMbps * 450)
					s.DstPackets = int64(s.DstMbps * 450)
					s.SrcBytes = int64(s.SrcMbps * 625000)
					s.DstBytes = int64(s.DstMbps * 625000)
					s.AppRxOKPkts = s.SrcPackets
					s.AppRxOKBytes = s.SrcBytes
					s.AppSentPkts = s.DstPackets
					s.AppSentBytes = s.DstBytes
					s.QueuePeak = 5
					s.SrcRTTMs = 39.0 + 4.0*math.Sin(t/25.0+float64(idx))
					s.DstRTTMs = 47.0 + 5.0*math.Cos(t/28.0+float64(idx))
					s.SrcBufMs = 48.0 + 8.0*math.Sin(t/18.0+float64(idx))
					s.DstBufMs = 16.0 + 4.0*math.Cos(t/20.0+float64(idx))
					s.SrcTSBPDMs = 250
					s.SrcLinkBWMbps = 46.0 + 4.0*math.Sin(t/50.0+float64(idx))
					s.DstLinkBWMbps = 43.0 + 3.5*math.Cos(t/55.0+float64(idx))
					s.SrcMaxBWMbps = 1000
					s.DstMaxBWMbps = 1000
					if idx%2 == 0 {
						// Simulate subtle 59 / 59.94 / 60 fps encoder cadence shifts for demo chart clarity
						phase := (ts / 60) % 5
						switch phase {
						case 1:
							s.VideoFPS = 60.0
						case 3:
							s.VideoFPS = 59.0
						default:
							s.VideoFPS = 59.94
						}
					} else {
						s.VideoFPS = 50.0
					}

					if grp.ID == "id-pgm" {
						s.SrcLost = 3
						s.SrcRetrans = 3
					}
					if grp.ID == "en-pgm" && leg.Role == "primary" {
						if ts >= incidentStart-30 && ts < incidentStart {
							s.SrcRetrans = 24
							s.SrcDropped = 2
						} else if ts >= incidentStart && ts <= incidentEnd {
							s.SrcConnected = false
							s.SrcMbps = 0
							s.DstMbps = 0
							s.SrcPackets = 0
							s.DstPackets = 0
							s.SrcBytes = 0
							s.DstBytes = 0
						}
					} else if grp.ID == "ob-pgm" && leg.Role == "primary" && ts >= incidentStart && ts <= incidentEnd {
						s.DstRTTMs = 365.0 + 28.0*math.Sin(t/5.0)
						s.DstBufMs = 195.0 + 18.0*math.Sin(t/4.0)
						s.DstLost = 44
						s.DstRetrans = 48
						s.DstDropped = 7
					}
					if grp.ID == "map" && leg.Role == "primary" {
						s.PathMedium = "LO"
					}
				}
				diagnosis.DiagnoseSample(&s, host, diagnosis.ChannelContext{
					SignalName:     grp.Name,
					DirectionLabel: sheet.DirectionLabel(grp.Direction),
					Carrier:        leg.Carrier,
					SrcDevice:      leg.SrcDevice,
					DstDevice:      leg.DstDevice,
					ExpectedActive: grp.ExpectedActive,
					PrevRestarts:   0,
				}, cfg.Thresholds)
				batch = append(batch, s)
			}
		}
		_ = store.InsertSamples(ctx, host, batch)
	}

	_, _ = store.OpenFaultEvent(ctx, model.FaultEvent{
		StartTS:       incidentStart,
		EndTS:         incidentEnd,
		NodeID:        cfg.NodeID,
		SignalGroupID: "en-pgm",
		SignalName:    "EN-PGM",
		ChannelID:     "srt-cam1",
		Role:          "primary",
		Severity:      model.SeverityDegradedProtected,
		FaultCode:     model.FaultUpstreamOffline,
		FaultLayer:    "upstream",
		Summary:       "主(vps-1·电信) 入站无流 · 备(vps-3·联通) 在线 (12.2 Mb/s)",
		ProtectedBy:   "备(vps-3·联通)",
	})
	_, _ = store.OpenFaultEvent(ctx, model.FaultEvent{
		StartTS:       incidentStart,
		EndTS:         incidentEnd,
		NodeID:        cfg.NodeID,
		SignalGroupID: "ob-pgm",
		SignalName:    "OB-PGM",
		ChannelID:     "srt-cam5",
		Role:          "primary",
		Severity:      model.SeverityDegradedProtected,
		FaultCode:     model.FaultDownstreamDegraded,
		FaultLayer:    "downstream",
		Summary:       "主(vps-1·电信) 下行抖动 (RTT 380ms / 丢弃 7) · 备(vps-2·备用公网) 在线 (12.1 Mb/s)",
		ProtectedBy:   "备(vps-2·备用公网)",
	})
}
