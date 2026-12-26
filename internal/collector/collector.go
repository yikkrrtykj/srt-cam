package collector

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/yikkrrtykj/srt-cam/internal/config"
	"github.com/yikkrrtykj/srt-cam/internal/diagnosis"
	"github.com/yikkrrtykj/srt-cam/internal/model"
)

// Collector gathers local host metrics and native Rust srt-engine telemetry via loopback HTTP API.
type Collector struct {
	cfg          config.NodeConfig
	docker       *DockerClient
	host         *HostCollector
	engineClient *http.Client

	mu           sync.Mutex
	prevRestarts map[string]int
	engineDelta  *EngineDeltaTracker
	demoStopped  map[string]bool
	demoStart    time.Time
}

// New creates a Collector for the local VPS node.
func New(cfg config.NodeConfig) *Collector {
	engineTransport := http.DefaultTransport.(*http.Transport).Clone()
	engineTransport.MaxIdleConnsPerHost = 16
	return &Collector{
		cfg:          cfg,
		docker:       NewDockerClient(cfg.DockerSocket),
		host:         NewHostCollector(cfg.NodeID),
		engineClient: &http.Client{Timeout: 500 * time.Millisecond, Transport: engineTransport},
		prevRestarts: make(map[string]int),
		engineDelta:  NewEngineDeltaTracker(),
		demoStopped:  make(map[string]bool),
		demoStart:    time.Now(),
	}
}

// UpdateThresholds hot-reloads diagnostic thresholds safely from the web alert settings page.
func (c *Collector) UpdateThresholds(th config.ThresholdConfig) {
	c.mu.Lock()
	c.cfg.Thresholds = th
	c.mu.Unlock()
}

// UpdateLocalMeta hot-reloads display_name, region, and public_ip safely from the web UI.
func (c *Collector) UpdateLocalMeta(displayName, region, publicIP string) {
	c.mu.Lock()
	c.cfg.DisplayName = displayName
	c.cfg.Region = region
	c.cfg.PublicIP = publicIP
	c.mu.Unlock()
}

func (c *Collector) localMeta() (displayName, region, publicIP string) {
	c.mu.Lock()
	displayName = c.cfg.DisplayName
	region = c.cfg.Region
	publicIP = c.cfg.PublicIP
	c.mu.Unlock()
	return
}

func (c *Collector) currentThresholds() config.ThresholdConfig {
	c.mu.Lock()
	th := c.cfg.Thresholds
	c.mu.Unlock()
	return th
}

// RestartLocalChannel safely restarts a single local container by channel ID.
func (c *Collector) RestartLocalChannel(ctx context.Context, channelID string) error {
	if c.cfg.DemoMode {
		return nil
	}
	return c.docker.Restart(ctx, channelID, 5)
}

// SetLocalChannelPower starts or stops a single local channel container.
func (c *Collector) SetLocalChannelPower(ctx context.Context, channelID string, start bool) error {
	if c.cfg.DemoMode {
		c.mu.Lock()
		if start {
			delete(c.demoStopped, channelID)
		} else {
			c.demoStopped[channelID] = true
		}
		c.mu.Unlock()
		return nil
	}
	if start {
		return c.docker.Start(ctx, channelID)
	}
	return c.docker.Stop(ctx, channelID, 5)
}

// ChannelLogs fetches recent timestamped container stdout/stderr logs for one local channel.
func (c *Collector) ChannelLogs(ctx context.Context, channelID string, sinceSec, tail int) (string, error) {
	if sinceSec <= 0 {
		sinceSec = 1800
	}
	if tail <= 0 {
		tail = 300
	}
	if tail > 1000 {
		tail = 1000
	}
	if c.cfg.DemoMode {
		return demoLogsText(c.cfg.NodeID, channelID, time.Now()), nil
	}
	return c.docker.RecentLogs(ctx, channelID, sinceSec, tail)
}

func demoLogsText(nodeID, channelID string, now time.Time) string {
	t := func(offsetSec int) string {
		return now.Add(-time.Duration(offsetSec) * time.Second).UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf(`%s [srt-engine] started srt-engine/4.0.1 (libsrt 1.5.4) channel=%s ingest=0.0.0.0:20001 egress=listener://0.0.0.0:21001 bonding=Auto api=http://127.0.0.1:28001 queue_cap=512 enc=false
%s [srt-engine] ingest connected peer=198.51.100.41 group=true mode=broadcast rcvbuf=33554432/33554432 (capped=false)
%s [srt-engine] egress connected peer=203.0.113.21 group=true mode=backup sndbuf=33554432/33554432 (capped=false) flushed_stale=0
%s [srt-engine] egress session ended: SRT error 6001 (sys=0): async send buffer full (node=%s)
%s [srt-engine] egress connected peer=203.0.113.21 group=true mode=backup sndbuf=33554432/33554432 (capped=false) flushed_stale=2`,
		t(1400), channelID,
		t(1395),
		t(1394),
		t(460), nodeID,
		t(455),
	)
}

// CollectOnce gathers one synchronized snapshot of the local host and all local channels
// referenced in the event sheet (plus default srt-cam1..10 if configured locally).
func (c *Collector) CollectOnce(ctx context.Context, sheet config.EventSheet) (model.NodeLiveStatus, []model.ChannelSample) {
	if c.cfg.DemoMode {
		return c.collectDemo(sheet)
	}

	now := time.Now()
	hostSample := c.host.Sample()
	hostSample.Timestamp = now.Unix()

	// Build local channel lookup from event sheet
	type localLeg struct {
		cid string
		grp config.SignalGroupConfig
		leg config.LegConfig
	}
	legIndex := make(map[string]int, 12)
	entries := make([]localLeg, 0, 12)
	portsToCheck := make(map[int]bool, 24)

	for _, grp := range sheet.SignalGroups {
		for _, leg := range grp.Legs {
			if leg.NodeID != c.cfg.NodeID {
				continue
			}
			item := localLeg{cid: leg.ChannelID, grp: grp, leg: leg}
			if idx, exists := legIndex[leg.ChannelID]; exists {
				entries[idx] = item
			} else {
				legIndex[leg.ChannelID] = len(entries)
				entries = append(entries, item)
			}
			if leg.InPort > 0 {
				portsToCheck[leg.InPort] = true
			}
			if leg.OutPort > 0 {
				portsToCheck[leg.OutPort] = true
			}
		}
	}

	// Ensure default srt-cam1..10 are still observable even if omitted from custom event sheet
	for i := 1; i <= 10; i++ {
		cid := fmt.Sprintf("srt-cam%d", i)
		if _, exists := legIndex[cid]; !exists {
			portsToCheck[20000+i] = true
			portsToCheck[21000+i] = true
			legIndex[cid] = len(entries)
			entries = append(entries, localLeg{
				cid: cid,
				grp: config.SignalGroupConfig{ID: cid, Name: fmt.Sprintf("CAM%d", i), ExpectedActive: false},
				leg: config.LegConfig{
					Role:      "single",
					NodeID:    c.cfg.NodeID,
					ChannelID: cid,
					Mode:      model.ModeSRTRelay,
					InPort:    20000 + i,
					OutPort:   21000 + i,
				},
			})
		}
	}

	udpPeers := InspectLocalUDPPeers(portsToCheck)

	// Inspect container state sequentially over the single keep-alive Unix socket so
	// healthy ticks finish in a few ms without thundering-herd contention, while a
	// stalled runtime daemon surfaces as collector staleness rather than fresh empty ticks.
	type inspectResult struct {
		info ContainerInfo
		err  error
	}
	inspected := make([]inspectResult, len(entries))
	for i, entry := range entries {
		info, err := c.docker.Inspect(ctx, entry.cid)
		inspected[i] = inspectResult{info: info, err: err}
	}

	// Poll native srt-engine HTTP endpoints concurrently across running containers so one
	// slow or wedged engine does not block telemetry collection for the remaining channels.
	collected := make([]model.ChannelSample, len(entries))
	var wg sync.WaitGroup
	for i, entry := range entries {
		res := inspected[i]
		if res.err == nil && res.info.Running && config.EngineAPIPort(entry.leg.InPort) > 0 {
			wg.Add(1)
			go func(idx int, e localLeg, info ContainerInfo) {
				defer wg.Done()
				collected[idx] = c.collectRelay(ctx, now, e.cid, e.leg, info, nil, udpPeers)
			}(i, entry, res.info)
			continue
		}
		collected[i] = c.collectRelay(ctx, now, entry.cid, entry.leg, res.info, res.err, udpPeers)
	}
	wg.Wait()

	thresholds := c.currentThresholds()
	channelsMap := make(map[string]model.ChannelSample, len(entries))
	samples := make([]model.ChannelSample, 0, len(entries))

	c.mu.Lock()
	prevRestarts := make([]int, len(entries))
	for i, entry := range entries {
		prevR, seen := c.prevRestarts[entry.cid]
		if inspected[i].err != nil {
			if seen {
				prevRestarts[i] = prevR
			} else {
				prevRestarts[i] = -1
			}
			continue
		}
		rc := collected[i].RestartCount
		if !seen {
			prevR = rc
		}
		prevRestarts[i] = prevR
		c.prevRestarts[entry.cid] = rc
	}
	c.mu.Unlock()

	for i, entry := range entries {
		sample := collected[i]
		cctx := diagnosis.ChannelContext{
			SignalName:     entry.grp.Name,
			DirectionLabel: sheet.DirectionLabel(entry.grp.Direction),
			Carrier:        entry.leg.Carrier,
			SrcDevice:      entry.leg.SrcDevice,
			DstDevice:      entry.leg.DstDevice,
			StreamDisabled: !entry.grp.IsEnabled(),
			ExpectedActive: entry.grp.ExpectedActive,
			PrevRestarts:   prevRestarts[i],
		}
		diagnosis.DiagnoseSample(&sample, hostSample, cctx, thresholds)

		channelsMap[entry.cid] = sample
		samples = append(samples, sample)
	}

	displayName, region, publicIP := c.localMeta()
	status := model.NodeLiveStatus{
		NodeID:      c.cfg.NodeID,
		DisplayName: displayName,
		Region:      region,
		PublicIP:    publicIP,
		Online:      true,
		UpdatedAt:   now.Unix(),
		Host:        hostSample,
		Channels:    channelsMap,
	}
	return status, samples
}

func applyUDPPeer(udpPeers map[int]PortPeerInfo, port int, peerIP *string, hasLO, hasWAN *bool) {
	p, ok := udpPeers[port]
	if !ok {
		return
	}
	if *peerIP == "" {
		*peerIP = p.PeerIP
	}
	if p.PathMedium == "LO" {
		*hasLO = true
	} else {
		*hasWAN = true
	}
}

func (c *Collector) collectRelay(
	ctx context.Context,
	now time.Time,
	cid string,
	leg config.LegConfig,
	info ContainerInfo,
	inspectErr error,
	udpPeers map[int]PortPeerInfo,
) model.ChannelSample {
	sample := model.ChannelSample{
		Timestamp:  now.Unix(),
		NodeID:     c.cfg.NodeID,
		ChannelID:  cid,
		Mode:       model.ModeSRTRelay,
		PathMedium: "-",
	}

	if inspectErr != nil {
		sample.ProcessState = info.Status
		sample.StatsStatus = "unavailable"
		return sample
	}
	sample.ProcessState = info.Status
	sample.RestartCount = info.RestartCount
	if info.Running && !info.StartedAt.IsZero() {
		sample.UptimeSec = int64(now.Sub(info.StartedAt).Seconds())
	}

	if info.Running {
		if apiPort := config.EngineAPIPort(leg.InPort); apiPort > 0 {
			baseURL := fmt.Sprintf("http://127.0.0.1:%d", apiPort)
			stats, err := FetchEngineStats(ctx, c.engineClient, baseURL)
			sample.FetchedAtMs = time.Now().UnixMilli()
			switch {
			case errors.Is(err, errInvalidEngineStats), err == nil && stats.ChannelID != cid:
				sample.StatsStatus = "invalid"
			case err != nil:
				sample.StatsStatus = "unavailable"
			default:
				c.mu.Lock()
				c.engineDelta.Apply(cid, stats, &sample)
				c.mu.Unlock()
			}
		} else {
			sample.FetchedAtMs = now.UnixMilli()
			sample.StatsStatus = "unsupported"
		}
	} else {
		sample.StatsStatus = "unavailable"
		c.mu.Lock()
		c.engineDelta.Reset(cid)
		c.mu.Unlock()
	}

	// Detect LO/WAN path medium from peer IPs and /proc/net/udp without log scraping.
	hasLO := false
	hasWAN := false
	if sample.SrcPeerIP != "" {
		classifyIPMedium(sample.SrcPeerIP, &hasLO, &hasWAN)
	}
	if sample.DstPeerIP != "" {
		classifyIPMedium(sample.DstPeerIP, &hasLO, &hasWAN)
	}
	applyUDPPeer(udpPeers, leg.InPort, &sample.SrcPeerIP, &hasLO, &hasWAN)
	applyUDPPeer(udpPeers, leg.OutPort, &sample.DstPeerIP, &hasLO, &hasWAN)
	switch {
	case hasWAN && hasLO:
		sample.PathMedium = "WAN+LO"
	case hasLO:
		sample.PathMedium = "LO"
	case hasWAN:
		sample.PathMedium = "WAN"
	}

	return sample
}

func floatPtr(v float64) *float64 { return &v }
func int64Ptr(v int64) *int64     { return &v }

// collectDemo generates realistic bidirectional broadcast telemetry (including a periodic
// primary-path dip protected by a healthy backup path) for offline preview and UI testing.
func (c *Collector) collectDemo(sheet config.EventSheet) (model.NodeLiveStatus, []model.ChannelSample) {
	now := time.Now()
	nowMs := now.UnixMilli()
	elapsed := now.Sub(c.demoStart).Seconds()
	cycle := int(elapsed) % 120 // 2-minute demo loop

	hostSample := model.HostSample{
		Timestamp:       now.Unix(),
		NodeID:          c.cfg.NodeID,
		CPUPercent:      14.0 + 4.0*math.Sin(elapsed/15.0),
		MemPercent:      31.5,
		NetRxMbps:       48.2 + 2.1*math.Cos(elapsed/10.0),
		NetTxMbps:       48.0 + 2.0*math.Cos(elapsed/10.0),
		UDPRcvbufErrors: 0,
		Load1:           0.42,
	}

	channelsMap := make(map[string]model.ChannelSample)
	var samples []model.ChannelSample

	for idx, grp := range sheet.SignalGroups {
		for _, leg := range grp.Legs {
			if leg.NodeID != c.cfg.NodeID {
				continue
			}
			baseRate := 12.0 + float64(idx%4)*1.8
			jitter := 0.35 * math.Sin(elapsed/5.0+float64(idx))
			srcPeerIP := fmt.Sprintf("198.51.100.%d", 41+idx)
			dstPeerIP := leg.TargetAddr
			if dstPeerIP == "" {
				dstPeerIP = fmt.Sprintf("203.0.113.%d", 21+idx)
			}
			if grp.Direction == model.DirectionHubToVenue {
				srcPeerIP = fmt.Sprintf("203.0.113.%d", 21+idx)
				dstPeerIP = fmt.Sprintf("198.51.100.%d", 51+idx)
			}

			c.mu.Lock()
			stopped := !grp.IsEnabled() || c.demoStopped[leg.ChannelID]
			c.mu.Unlock()

			procState := "running"
			uptime := 86400*4 + int64(elapsed)
			if stopped {
				procState = "exited"
				uptime = 0
			}

			s := model.ChannelSample{
				Timestamp:             now.Unix(),
				NodeID:                c.cfg.NodeID,
				ChannelID:             leg.ChannelID,
				Mode:                  model.ModeSRTRelay,
				ProcessState:          procState,
				RestartCount:          0,
				UptimeSec:             uptime,
				EngineVersion:         "srt-engine/4.0.1",
				InstanceID:            fmt.Sprintf("demo000000000000000000000000%04d", idx+1),
				SampledAtMs:           nowMs - 120,
				FetchedAtMs:           nowMs,
				StatsAgeMs:            120,
				StatsStatus:           "ok",
				EgressRemoteRcvStatus: "unsupported",
				HasNativeStats:        !stopped,
				PathMedium:            "WAN",
				SrcBufReqBytes:        33554432,
				SrcBufEffBytes:        33554432,
				DstBufReqBytes:        33554432,
				DstBufEffBytes:        33554432,
				QueueCap:              512,
				AppConservationOK:     true,
			}

			if !stopped && grp.ExpectedActive {
				s.SrcPeerIP = srcPeerIP
				s.DstPeerIP = dstPeerIP
				s.SrcConnected = true
				s.DstConnected = true
				s.SrcMbps = baseRate + jitter
				s.IngestLogicalMbps = s.SrcMbps
				s.IngestPathMbps = s.SrcMbps
				s.DstMbps = baseRate + jitter
				s.EgressLogicalMbps = s.DstMbps
				s.EgressPathMbps = s.DstMbps
				s.SrcPackets = int64(s.SrcMbps * 180)
				s.DstPackets = int64(s.DstMbps * 180)
				s.AppRxOKPkts = s.SrcPackets
				s.AppSentPkts = s.DstPackets
				s.SrcBytes = int64(s.SrcMbps * 250000)
				s.DstBytes = int64(s.DstMbps * 250000)
				s.AppRxOKBytes = s.SrcBytes
				s.AppSentBytes = s.DstBytes
				s.QueueDepth = 2
				s.QueuePeak = 6
				s.SrcRTTMs = 38.0 + 4.0*math.Sin(elapsed/7.0+float64(idx))
				s.DstRTTMs = 46.0 + 5.0*math.Cos(elapsed/9.0+float64(idx))
				s.SrcBufMs = 44.0 + 6.0*math.Sin(elapsed/8.0+float64(idx))
				s.DstBufMs = 15.0 + 3.0*math.Cos(elapsed/9.0+float64(idx))
				s.SrcTSBPDMs = 250
				s.SrcLinkBWMbps = 45.0 + 4.5*math.Sin(elapsed/18.0+float64(idx))
				s.DstLinkBWMbps = 42.0 + 3.5*math.Cos(elapsed/20.0+float64(idx))
				s.SrcMaxBWMbps = 1000
				s.DstMaxBWMbps = 1000
				s.IngestTS = &model.TSContinuitySample{
					TSPackets:  s.SrcPackets * 7,
					ActivePIDs: 4,
					HasTSLock:  true,
				}
				s.EgressTS = &model.TSContinuitySample{
					TSPackets:  s.DstPackets * 7,
					ActivePIDs: 4,
					HasTSLock:  true,
				}
				s.EngineLatency = &model.EngineLatencySample{
					QueueWait: model.LatencyMetricSample{
						SamplesTotal:  s.AppSentPkts,
						WindowSamples: 512,
						P50Ms:         floatPtr(0.08),
						P95Ms:         floatPtr(0.24),
						P99Ms:         floatPtr(0.41),
						MaxMs:         floatPtr(0.85),
					},
					SrtSend: model.LatencyMetricSample{
						SamplesTotal:  s.AppSentPkts,
						WindowSamples: 512,
						P50Ms:         floatPtr(0.05),
						P95Ms:         floatPtr(0.14),
						P99Ms:         floatPtr(0.28),
						MaxMs:         floatPtr(0.62),
					},
					IngestToEgress: model.LatencyMetricSample{
						SamplesTotal:  s.AppSentPkts,
						WindowSamples: 512,
						P50Ms:         floatPtr(0.15),
						P95Ms:         floatPtr(0.39),
						P99Ms:         floatPtr(0.64),
						MaxMs:         floatPtr(1.24),
					},
					QueuePeak: 6,
				}
				if idx%2 == 0 {
					s.VideoFPS = 59.94
				} else {
					s.VideoFPS = 50
				}
				s.VideoResolution = "1920x1080"
				s.VideoCodec = "H.264"
				s.AudioCodec = "AAC"
				s.AudioSampleRate = 48000
				s.AudioChannels = "stereo"
				if idx%3 == 0 {
					s.AudioBitrateKbps = 256
					s.AudioTracks = 2
					s.AudioDetail = "音轨 #1: AAC · 48 kHz · stereo · 256 kb/s\n音轨 #2: AAC · 48 kHz · stereo · 192 kb/s"
				} else {
					s.AudioBitrateKbps = 192
					s.AudioTracks = 1
					s.AudioDetail = "音轨 #1: AAC · 48 kHz · stereo · 192 kb/s"
				}

				if grp.ID == "id-pgm" {
					s.SrcLost = 3
					s.SrcRetrans = 3
					s.SrcDropped = 0
					s.DstLost = 2
					s.DstRetrans = 2
					s.DstDropped = 0
				}
				if grp.ID == "cam2" {
					s.SrcRTTMs = 52.0 + 2.0*math.Sin(elapsed/6.0)
				}

				// Simulate dual-direction native SRT Bonding + primary path degradation & failover window
				if grp.ID == "en-pgm" && leg.Role == "primary" {
					if cycle >= 25 && cycle < 40 {
						s.SrcRetrans = 24
						s.SrcDropped = 2
					} else if cycle >= 40 && cycle <= 62 {
						s.SrcMbps = 0
						s.IngestLogicalMbps = 0
						s.IngestPathMbps = 0
						s.DstMbps = 0
						s.EgressLogicalMbps = 0
						s.EgressPathMbps = 0
						s.SrcPackets = 0
						s.DstPackets = 0
						s.AppRxOKPkts = 0
						s.AppSentPkts = 0
						s.SrcBytes = 0
						s.DstBytes = 0
						s.AppRxOKBytes = 0
						s.AppSentBytes = 0
						s.QueueDepth = 0
						s.SrcRetrans = 0
						s.SrcDropped = 0
						s.SrcConnected = false
					}
					if s.SrcConnected {
						s.IngestPathMbps = s.SrcMbps * 2.0
						inMembers := []model.BondingMemberStatus{
							{
								SocketID:    101,
								Token:       101,
								Status:      "running",
								PeerIP:      srcPeerIP,
								Weight:      2,
								SampledAtMs: nowMs - 120,
								Valid:       true,
								Mbps:        s.SrcMbps,
								RTTMs:       s.SrcRTTMs,
								RTTValid:    true,
								Lost:        s.SrcLost,
								Retrans:     s.SrcRetrans,
								Dropped:     s.SrcDropped,
								Belated:     int64Ptr(0),
							},
							{
								SocketID:    102,
								Token:       102,
								Status:      "running",
								PeerIP:      "198.51.100.42",
								Weight:      1,
								SampledAtMs: nowMs - 120,
								Valid:       true,
								Mbps:        s.SrcMbps,
								RTTMs:       s.SrcRTTMs + 6.5,
								RTTValid:    true,
								Lost:        0,
								Retrans:     0,
								Dropped:     0,
								Belated:     int64Ptr(0),
							},
						}
						s.IngestBonding = &model.BondingGroupStatus{
							Enabled:     true,
							Direction:   "ingest",
							Mode:        "broadcast",
							GroupID:     10001,
							GroupState:  "connected",
							SampledAtMs: nowMs - 120,
							Valid:       true,
							NativeGroup: model.GroupNativeStatsStatus{
								Supported:            true,
								UniquePkts:           s.SrcPackets,
								UniqueBytes:          s.SrcBytes,
								UniqueMbps:           s.SrcMbps,
								GroupDropPkts:        int64Ptr(s.SrcDropped),
								GroupDropBytes:       int64Ptr(s.SrcDropped * 1360),
								RemoteRcvStatsStatus: "local_receiver",
								RemoteRcvDropPkts:    int64Ptr(s.SrcDropped),
							},
							PathTotalMbps:    s.IngestPathMbps,
							PathTotalPkts:    s.SrcPackets * 2,
							PathTotalBytes:   s.SrcBytes * 2,
							PathTotalLost:    s.SrcLost,
							PathTotalRetrans: s.SrcRetrans,
							PathTotalDropped: s.SrcDropped,
							Members:          inMembers,
						}
						s.BondingMode = "broadcast"
						s.BondingMembers = inMembers

						outMembers := []model.BondingMemberStatus{
							{
								SocketID:    201,
								Token:       201,
								Status:      "running",
								PeerIP:      dstPeerIP,
								Weight:      2,
								SampledAtMs: nowMs - 120,
								Valid:       true,
								Mbps:        s.DstMbps,
								RTTMs:       s.DstRTTMs,
								RTTValid:    true,
								Lost:        0,
								Retrans:     0,
								Dropped:     0,
							},
							{
								SocketID:    202,
								Token:       202,
								Status:      "idle",
								PeerIP:      "203.0.113.22",
								Weight:      1,
								SampledAtMs: nowMs - 120,
								Valid:       true,
								Mbps:        0,
								RTTMs:       s.DstRTTMs + 8.0,
								RTTValid:    true,
								Lost:        0,
								Retrans:     0,
								Dropped:     0,
							},
						}
						s.EgressBonding = &model.BondingGroupStatus{
							Enabled:     true,
							Direction:   "egress",
							Mode:        "backup",
							GroupID:     20001,
							GroupState:  "connected",
							SampledAtMs: nowMs - 120,
							Valid:       true,
							NativeGroup: model.GroupNativeStatsStatus{
								Supported:            true,
								UniquePkts:           s.DstPackets,
								UniqueBytes:          s.DstBytes,
								UniqueMbps:           s.DstMbps,
								GroupDropPkts:        int64Ptr(0),
								GroupDropBytes:       int64Ptr(0),
								RemoteRcvStatsStatus: "unsupported",
							},
							PathTotalMbps:    s.DstMbps,
							PathTotalPkts:    s.DstPackets,
							PathTotalBytes:   s.DstBytes,
							PathTotalLost:    0,
							PathTotalRetrans: 0,
							PathTotalDropped: 0,
							Members:          outMembers,
						}
					}
				}
				if grp.ID == "ob-pgm" && leg.Role == "primary" && cycle >= 40 && cycle <= 62 {
					s.DstRTTMs = 340.0 + 35.0*math.Sin(elapsed)
					s.DstBufMs = 195.0 + 18.0*math.Sin(elapsed)
					s.DstLost = 38
					s.DstRetrans = 42
					s.DstDropped = 6
				}
				if grp.ID == "map" && leg.Role == "primary" {
					s.PathMedium = "LO"
				}
			}

			cctx := diagnosis.ChannelContext{
				SignalName:     grp.Name,
				DirectionLabel: sheet.DirectionLabel(grp.Direction),
				Carrier:        leg.Carrier,
				SrcDevice:      leg.SrcDevice,
				DstDevice:      leg.DstDevice,
				StreamDisabled: !grp.IsEnabled(),
				ExpectedActive: grp.ExpectedActive,
				PrevRestarts:   0,
			}
			diagnosis.DiagnoseSample(&s, hostSample, cctx, c.currentThresholds())

			channelsMap[leg.ChannelID] = s
			samples = append(samples, s)
		}
	}

	displayName, region, publicIP := c.localMeta()
	return model.NodeLiveStatus{
		NodeID:      c.cfg.NodeID,
		DisplayName: displayName,
		Region:      region,
		PublicIP:    publicIP,
		Online:      true,
		UpdatedAt:   now.Unix(),
		Host:        hostSample,
		Channels:    channelsMap,
	}, samples
}
