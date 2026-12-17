package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"

	"github.com/yikkrrtykj/srt-cam/internal/model"
)

func neumaierAdd(sum, comp, x float64) (float64, float64) {
	t := sum + x
	if math.Abs(sum) >= math.Abs(x) {
		comp += (sum - t) + x
	} else {
		comp += (x - t) + sum
	}
	return t, comp
}

func faultCodeRank(code string) int {
	switch model.FaultCode(code) {
	case model.FaultCloudProcessDown, model.FaultUpstreamOffline, model.FaultDownstreamOffline:
		return 5
	case model.FaultCloudUDPBufDrop, model.FaultAppEgressError, model.FaultTSContinuityError:
		return 4
	case model.FaultUpstreamDegraded, model.FaultDownstreamDegraded, model.FaultPathMemberDegraded, model.FaultCloudProcessRestarted:
		return 3
	case model.FaultNodeUnreachable, model.FaultStatsStale, model.FaultNoNativeStats, model.FaultTunnelLOWarning:
		return 2
	default:
		return 1
	}
}

type legEvidenceAcc struct {
	singleSamples     int
	comparableSamples int
	idleSamples       int
	groupSamples      int
	groupDropSamples  int
	hasGroupDropPkts  bool
	groupDropPkts     int64
	hasSingleLost     bool
	singleLost        int64
	hasSingleRetrans  bool
	singleRetrans     int64
	hasSingleDropped  bool
	singleDropped     int64
	hasSingleBelated  bool
	singleBelated     int64
	tsObservedSamples int
	tsSamples         int
	tsSum             model.TSIntervalCounters
}

func (a *legEvidenceAcc) add(
	nativeValid bool,
	contractVersion int,
	isIngest bool,
	connected bool,
	mbps float64,
	packets, lost, retrans, dropped, extraMetric, bytes, protoPackets int64,
	bonding *model.BondingGroupStatus,
	legStats *model.LegTelemetry,
	ts *model.TSContinuitySample,
) {
	isGroup := bonding != nil && bonding.Enabled
	status := ""
	if legStats != nil {
		status = legStats.Status
	}
	single := nativeValid && !isGroup && (status == "ok" ||
		(contractVersion == 0 && (status == "" || status == "unsupported") && packets > 0))
	if single {
		a.singleSamples++
		if status == "ok" && contractVersion == 1 {
			a.comparableSamples++
		}
	}
	if status == "unavailable" && nativeValid && contractVersion == 1 && !isGroup &&
		!connected && mbps == 0 && packets == 0 && bytes == 0 &&
		lost == 0 && retrans == 0 && dropped == 0 && extraMetric == 0 && protoPackets == 0 {
		a.idleSamples++
	}
	if nativeValid && isGroup {
		a.groupSamples++
		if contractVersion == 1 && bonding.Valid && bonding.NativeGroup.Valid && bonding.NativeGroup.Supported &&
			bonding.NativeGroup.GroupDropPkts != nil && *bonding.NativeGroup.GroupDropPkts >= 0 {
			a.groupDropSamples++
			a.hasGroupDropPkts = true
			a.groupDropPkts += *bonding.NativeGroup.GroupDropPkts
		}
	}
	if single || (nativeValid && !isGroup && lost > 0) {
		a.hasSingleLost = true
		a.singleLost += lost
	}
	if single || (nativeValid && !isGroup && retrans > 0) {
		a.hasSingleRetrans = true
		a.singleRetrans += retrans
	}
	if single || (nativeValid && !isGroup && dropped > 0) {
		a.hasSingleDropped = true
		a.singleDropped += dropped
	}
	if isIngest && (single || (nativeValid && !isGroup && extraMetric > 0)) {
		a.hasSingleBelated = true
		a.singleBelated += extraMetric
	}
	if nativeValid && ts != nil {
		if ts.HasTSLock && ts.TSPackets > 0 {
			a.tsObservedSamples++
		}
		a.tsSamples++
		a.tsSum.TSPackets += ts.TSPackets
		a.tsSum.SyncErrors += ts.SyncErrors
		a.tsSum.TEIErrors += ts.TEIErrors
		a.tsSum.DuplicatePackets += ts.DuplicatePackets
		a.tsSum.DiscontinuityEvents += ts.DiscontinuityEvents
		a.tsSum.AdaptationOnlyPkts += ts.AdaptationOnlyPkts
		a.tsSum.NullPackets += ts.NullPackets
		a.tsSum.NonTSPayloads += ts.NonTSPayloads
		a.tsSum.PartialTSBytes += ts.PartialTSBytes
	}
}

func (a *legEvidenceAcc) finalizeEvidence(contractVersion, sampleCount, nativeCount int) model.TimelineLegEvidence {
	ev := model.TimelineLegEvidence{
		SingleSamples:     a.singleSamples,
		ComparableSamples: a.comparableSamples,
		GroupSamples:      a.groupSamples,
		GroupDropSamples:  a.groupDropSamples,
		TSObservedSamples: a.tsObservedSamples,
	}
	if contractVersion == 1 && nativeCount == sampleCount && a.groupSamples == 0 && a.comparableSamples < sampleCount {
		v := a.idleSamples
		ev.IdleSamples = &v
	}
	if a.hasGroupDropPkts {
		v := a.groupDropPkts
		ev.GroupDropPkts = &v
	}
	if a.hasSingleLost {
		v := a.singleLost
		ev.SingleLost = &v
	}
	if a.hasSingleRetrans {
		v := a.singleRetrans
		ev.SingleRetrans = &v
	}
	if a.hasSingleDropped {
		v := a.singleDropped
		ev.SingleDropped = &v
	}
	if a.hasSingleBelated {
		v := a.singleBelated
		ev.SingleBelated = &v
	}
	return ev
}

func (a *legEvidenceAcc) finalizeTS(ccSum int64) *model.TSIntervalCounters {
	if a.tsSamples == 0 && ccSum == 0 {
		return nil
	}
	ts := a.tsSum
	ts.CCErrors = ccSum
	return &ts
}

type streamBucketAcc struct {
	bucketTS int64
	active   bool

	sampleCount            int
	nativeCount            int
	appConservationSamples int
	firstInstance          string
	changedInstance        bool
	minContract            int
	maxContract            int

	hasStatsCount int
	srcMbpsSum    float64
	srcMbpsComp   float64
	dstMbpsSum    float64
	dstMbpsComp   float64
	srcRTTMax     float64
	dstRTTMax     float64

	srcPackets    int64
	srcLost       int64
	srcRetrans    int64
	srcDropped    int64
	srcBelated    int64
	srcBytes      int64
	srcReconnects int64
	peakSrcLost   int64
	peakSrcDrop   int64

	dstPackets    int64
	dstLost       int64
	dstRetrans    int64
	dstDropped    int64
	dstNAKCount   int64
	dstBytes      int64
	dstReconnects int64
	peakDstDrop   int64

	appSentPkts            int64
	appSendErrs            int64
	appQueueDrops          int64
	appRxOKPkts            int64
	appRxOKBytes           int64
	appSentBytes           int64
	appSendErrBytes        int64
	appQueueDropBytes      int64
	appReconnectFlushPkts  int64
	appReconnectFlushBytes int64
	appRxErrors            int64
	appConnectErrors       int64
	shutdownPkts           int64
	shutdownBytes          int64
	srcProtocolPackets     int64
	dstProtocolPackets     int64

	queuePeak int
	ingestCC  int64
	egressCC  int64
	peakCC    int64

	ingest legEvidenceAcc
	egress legEvidenceAcc

	qdcSamples int
	qdcSum     model.QueueDropClasses
	ccSamples  int
	ccSum      model.ConnectionCounts

	boundedSamples   int
	hasOpenBounds    bool
	openBounds       model.RelayIntervalBounds
	hasPrevBounds    bool
	prevBounds       model.RelayIntervalBounds
	closeBounds      model.RelayIntervalBounds
	brokenBoundaries bool
	anyMismatch      bool

	intervalSamples int
	intervalSum     model.AppIntervalAccounting

	diagObs model.DiagnosticObservations

	bestFaultRank int
	faultTS       int64
	faultCode     string
	faultLayer    string
	faultSummary  string

	latest    model.ChannelSample
	latestExt v4ExtBlob
}

func (b *streamBucketAcc) reset(bucketTS int64) {
	*b = streamBucketAcc{bucketTS: bucketTS, active: true}
}

func (b *streamBucketAcc) add(row *model.ChannelSample, ext *v4ExtBlob, inCC, outCC int64, rawFaultCode string) {
	nativeValid := row.HasNativeStats && (ext.StatsStatus == "" || ext.StatsStatus == "ok") && !ext.StatsStale
	contractVersion := ext.ProtocolCountersVersion

	if b.sampleCount == 0 {
		b.minContract = contractVersion
		b.maxContract = contractVersion
		b.peakSrcLost = row.SrcLost
		b.peakSrcDrop = row.SrcDropped
		b.peakDstDrop = row.DstDropped
		b.queuePeak = row.QueuePeak
		if nativeValid {
			b.peakCC = inCC + outCC
		}
	} else {
		if contractVersion < b.minContract {
			b.minContract = contractVersion
		}
		if contractVersion > b.maxContract {
			b.maxContract = contractVersion
		}
		if row.SrcLost > b.peakSrcLost {
			b.peakSrcLost = row.SrcLost
		}
		if row.SrcDropped > b.peakSrcDrop {
			b.peakSrcDrop = row.SrcDropped
		}
		if row.DstDropped > b.peakDstDrop {
			b.peakDstDrop = row.DstDropped
		}
		if row.QueuePeak > b.queuePeak {
			b.queuePeak = row.QueuePeak
		}
		cc := int64(0)
		if nativeValid {
			cc = inCC + outCC
		}
		if cc > b.peakCC {
			b.peakCC = cc
		}
	}

	b.sampleCount++
	if nativeValid {
		b.nativeCount++
		if ext.AppConservationKnown {
			b.appConservationSamples++
		}
		if contractVersion == 1 {
			b.srcProtocolPackets += ext.SrcProtocolPackets
			b.dstProtocolPackets += ext.DstProtocolPackets
		}
		b.ingestCC += inCC
		b.egressCC += outCC
	}

	if row.InstanceID != "" {
		if b.firstInstance == "" {
			b.firstInstance = row.InstanceID
		} else if row.InstanceID != b.firstInstance {
			b.changedInstance = true
		}
	}

	if row.HasNativeStats {
		if b.hasStatsCount == 0 {
			b.srcRTTMax = row.SrcRTTMs
			b.dstRTTMax = row.DstRTTMs
		} else {
			if row.SrcRTTMs > b.srcRTTMax {
				b.srcRTTMax = row.SrcRTTMs
			}
			if row.DstRTTMs > b.dstRTTMax {
				b.dstRTTMax = row.DstRTTMs
			}
		}
		b.hasStatsCount++
		b.srcMbpsSum, b.srcMbpsComp = neumaierAdd(b.srcMbpsSum, b.srcMbpsComp, row.SrcMbps)
		b.dstMbpsSum, b.dstMbpsComp = neumaierAdd(b.dstMbpsSum, b.dstMbpsComp, row.DstMbps)
	}

	b.srcPackets += row.SrcPackets
	b.srcLost += row.SrcLost
	b.srcRetrans += row.SrcRetrans
	b.srcDropped += row.SrcDropped
	b.srcBelated += row.SrcBelated
	b.srcBytes += row.SrcBytes
	b.srcReconnects += row.SrcReconnects

	b.dstPackets += row.DstPackets
	b.dstLost += row.DstLost
	b.dstRetrans += row.DstRetrans
	b.dstDropped += row.DstDropped
	b.dstNAKCount += row.DstNAKCount
	b.dstBytes += row.DstBytes
	b.dstReconnects += row.DstReconnects

	b.appSentPkts += row.AppSentPkts
	b.appSendErrs += row.AppSendErrs
	b.appQueueDrops += row.AppQueueDrops
	b.appRxOKPkts += row.AppRxOKPkts
	b.appRxOKBytes += row.AppRxOKBytes
	b.appSentBytes += row.AppSentBytes
	b.appSendErrBytes += row.AppSendErrBytes
	b.appQueueDropBytes += row.AppQueueDropBytes
	b.appReconnectFlushPkts += row.AppReconnectFlushPkts
	b.appReconnectFlushBytes += row.AppReconnectFlushBytes
	b.appRxErrors += row.AppRxErrors
	b.appConnectErrors += row.AppConnectErrors
	b.shutdownPkts += ext.AppShutdownDropPkts
	b.shutdownBytes += ext.AppShutdownDropBytes

	b.ingest.add(
		nativeValid, contractVersion, true, row.SrcConnected, row.SrcMbps,
		row.SrcPackets, row.SrcLost, row.SrcRetrans, row.SrcDropped, row.SrcBelated, row.SrcBytes, ext.SrcProtocolPackets,
		ext.IngestBonding, ext.IngestStats, ext.IngestTS,
	)
	b.egress.add(
		nativeValid, contractVersion, false, row.DstConnected, row.DstMbps,
		row.DstPackets, row.DstLost, row.DstRetrans, row.DstDropped, row.DstNAKCount, row.DstBytes, ext.DstProtocolPackets,
		ext.EgressBonding, ext.EgressStats, ext.EgressTS,
	)

	if qdc := ext.QueueDropClasses; qdc != nil {
		b.qdcSamples++
		b.qdcSum.WaitingPkts += qdc.WaitingPkts
		b.qdcSum.WaitingBytes += qdc.WaitingBytes
		b.qdcSum.ConnectedPkts += qdc.ConnectedPkts
		b.qdcSum.ConnectedBytes += qdc.ConnectedBytes
		b.qdcSum.UnknownPkts += qdc.UnknownPkts
		b.qdcSum.UnknownBytes += qdc.UnknownBytes
	}
	if cc := ext.ConnectionChanges; cc != nil {
		b.ccSamples++
		b.ccSum.SourceSuccess += cc.SourceSuccess
		b.ccSum.SourceReconnect += cc.SourceReconnect
		b.ccSum.DestinationSuccess += cc.DestinationSuccess
		b.ccSum.DestinationReconnect += cc.DestinationReconnect
	}

	if rib := ext.RelayIntervalBounds; rib != nil {
		b.boundedSamples++
		if b.sampleCount == 1 {
			b.openBounds = *rib
			b.hasOpenBounds = true
		}
		if b.hasPrevBounds &&
			(b.prevBounds.ToMs != rib.FromMs || b.prevBounds.ClosePkts != rib.OpenPkts || b.prevBounds.CloseBytes != rib.OpenBytes) {
			b.brokenBoundaries = true
		}
		b.prevBounds = *rib
		b.hasPrevBounds = true
		b.closeBounds = *rib
		if rib.AnyMismatch {
			b.anyMismatch = true
		}
	} else {
		if b.hasPrevBounds {
			b.brokenBoundaries = true
		}
		b.hasPrevBounds = false
	}

	if aia := ext.AppIntervalAccounting; aia != nil {
		b.intervalSamples++
		b.intervalSum.PendingDeltaPkts += aia.PendingDeltaPkts
		b.intervalSum.PendingDeltaBytes += aia.PendingDeltaBytes
		b.intervalSum.PktImbalance += aia.PktImbalance
		b.intervalSum.ByteImbalance += aia.ByteImbalance
		if aia.PktImbalance != 0 || aia.ByteImbalance != 0 {
			b.anyMismatch = true
		}
	}

	if len(ext.DiagnosticObservations) > 0 {
		if b.diagObs == nil {
			b.diagObs = make(model.DiagnosticObservations, len(ext.DiagnosticObservations))
		}
		for code, span := range ext.DiagnosticObservations {
			if prev, ok := b.diagObs[code]; ok {
				span.FirstTS = min(prev.FirstTS, span.FirstTS)
				span.LastTS = max(prev.LastTS, span.LastTS)
			}
			b.diagObs[code] = span
		}
	}

	rank := faultCodeRank(rawFaultCode)
	if rank >= b.bestFaultRank {
		b.bestFaultRank = rank
		b.faultTS = row.Timestamp
		b.faultCode = rawFaultCode
		b.faultLayer = row.FaultLayer
		b.faultSummary = row.FaultSummary
	}

	b.latest = *row
	b.latestExt = *ext
}

func (b *streamBucketAcc) finalize() model.ChannelSample {
	out := b.latest
	latestTS := b.latest.Timestamp
	out.Timestamp = b.bucketTS

	if b.hasStatsCount > 0 {
		out.SrcMbps = (b.srcMbpsSum + b.srcMbpsComp) / float64(b.hasStatsCount)
		out.DstMbps = (b.dstMbpsSum + b.dstMbpsComp) / float64(b.hasStatsCount)
		out.SrcRTTMs = b.srcRTTMax
		out.DstRTTMs = b.dstRTTMax
	} else {
		out.SrcMbps = 0
		out.DstMbps = 0
		out.SrcRTTMs = 0
		out.DstRTTMs = 0
	}
	out.IngestLogicalMbps = out.SrcMbps
	out.EgressLogicalMbps = out.DstMbps

	out.SrcPackets = b.srcPackets
	out.SrcLost = b.srcLost
	out.SrcRetrans = b.srcRetrans
	out.SrcDropped = b.srcDropped
	out.SrcBelated = b.srcBelated
	out.SrcBytes = b.srcBytes
	out.SrcReconnects = b.srcReconnects
	out.PeakSrcLost = b.peakSrcLost
	out.PeakSrcDropped = b.peakSrcDrop

	out.DstPackets = b.dstPackets
	out.DstLost = b.dstLost
	out.DstRetrans = b.dstRetrans
	out.DstDropped = b.dstDropped
	out.DstNAKCount = b.dstNAKCount
	out.DstBytes = b.dstBytes
	out.DstReconnects = b.dstReconnects
	out.PeakDstDropped = b.peakDstDrop

	out.AppSentPkts = b.appSentPkts
	out.AppSendErrs = b.appSendErrs
	out.AppQueueDrops = b.appQueueDrops
	out.AppRxOKPkts = b.appRxOKPkts
	out.AppRxOKBytes = b.appRxOKBytes
	out.AppSentBytes = b.appSentBytes
	out.AppSendErrBytes = b.appSendErrBytes
	out.AppQueueDropBytes = b.appQueueDropBytes
	out.AppReconnectFlushPkts = b.appReconnectFlushPkts
	out.AppReconnectFlushBytes = b.appReconnectFlushBytes
	out.AppRxErrors = b.appRxErrors
	out.AppConnectErrors = b.appConnectErrors
	out.QueuePeak = b.queuePeak
	out.PeakTSCCErrors = b.peakCC

	// Apply latest-row extended fields first, then bucket-aggregated overrides.
	applyV4Ext(&b.latestExt, &out)
	out.AppShutdownDropPkts = b.shutdownPkts
	out.AppShutdownDropBytes = b.shutdownBytes
	out.SrcProtocolPackets = b.srcProtocolPackets
	out.DstProtocolPackets = b.dstProtocolPackets

	contractVersion := 0
	if b.minContract == b.maxContract {
		contractVersion = b.minContract
	}
	out.ProtocolCountersVersion = contractVersion

	if b.qdcSamples > 0 {
		qdc := b.qdcSum
		out.QueueDropClasses = &qdc
	} else {
		out.QueueDropClasses = nil
	}
	if b.ccSamples == b.sampleCount {
		cc := b.ccSum
		out.ConnectionChanges = &cc
	} else {
		out.ConnectionChanges = nil
	}
	if b.boundedSamples == b.sampleCount && !b.changedInstance && !b.brokenBoundaries && b.hasOpenBounds {
		out.RelayIntervalBounds = &model.RelayIntervalBounds{
			FromMs:      b.openBounds.FromMs,
			ToMs:        b.closeBounds.ToMs,
			OpenPkts:    b.openBounds.OpenPkts,
			ClosePkts:   b.closeBounds.ClosePkts,
			OpenBytes:   b.openBounds.OpenBytes,
			CloseBytes:  b.closeBounds.CloseBytes,
			AnyMismatch: b.anyMismatch,
		}
	} else {
		out.RelayIntervalBounds = nil
	}
	if b.intervalSamples == b.sampleCount && !b.changedInstance {
		aia := b.intervalSum
		out.AppIntervalAccounting = &aia
	} else {
		out.AppIntervalAccounting = nil
	}
	out.DiagnosticObservations = b.diagObs

	if b.faultCode == "" {
		out.FaultCode = model.FaultHealthy
		out.FaultLayer = "none"
		out.FaultSummary = b.faultSummary
	} else {
		out.FaultCode = model.FaultCode(b.faultCode)
		out.FaultLayer = b.faultLayer
		out.FaultSummary = b.faultSummary
	}

	out.TimelineBucket = &model.TimelineBucket{
		Samples:                b.sampleCount,
		NativeSamples:          b.nativeCount,
		AppConservationSamples: b.appConservationSamples,
		LatestTS:               latestTS,
		FaultTS:                b.faultTS,
		InstanceChanged:        b.changedInstance,
		IngestEvidence:         b.ingest.finalizeEvidence(contractVersion, b.sampleCount, b.nativeCount),
		EgressEvidence:         b.egress.finalizeEvidence(contractVersion, b.sampleCount, b.nativeCount),
		IngestTS:               b.ingest.finalizeTS(b.ingestCC),
		EgressTS:               b.egress.finalizeTS(b.egressCC),
	}
	return out
}

// queryChannelIntervalStream aggregates downsampled history buckets in a single O(N) streaming
// pass over index-ordered raw rows, eliminating SQLite's temp B-tree sort, JSONB translation,
// per-row json_extract loops, and per-bucket correlated joins while preserving byte-for-byte
// parity with historyBucketsSQL.
func queryChannelIntervalStream(ctx context.Context, reader timelineReader, nodeID, channelID string, fromTS, toTS, bucket int64) ([]model.ChannelSample, error) {
	if bucket <= 1 || fromTS < 0 {
		return queryChannelInterval(ctx, reader, nodeID, channelID, fromTS, toTS, bucket, historyBucketsSQL)
	}
	rows, err := reader.QueryContext(ctx, channelRowsSQL, nodeID, channelID, fromTS, toTS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var capHint int
	if toTS >= fromTS {
		est := (toTS-fromTS)/bucket + 1
		if est > 1024 {
			est = 1024
		}
		capHint = int(est)
	}
	var out []model.ChannelSample
	if capHint > 0 {
		out = make([]model.ChannelSample, 0, capHint)
	}

	var (
		c                            model.ChannelSample
		ext                          v4ExtBlob
		modeStr, fcStr               string
		srcConn, dstConn, hasStats   int
		enc, bufCap, consOK          int
		inCC, outCC                  int64
		extJSON                      sql.RawBytes
		acc                          streamBucketAcc
	)
	columns := []any{
		&c.Timestamp, &c.NodeID, &c.ChannelID, &modeStr, &c.ProcessState, &c.RestartCount, &c.UptimeSec,
		&srcConn, &c.SrcMbps, &c.SrcRTTMs, &c.SrcPackets, &c.SrcLost, &c.SrcRetrans, &c.SrcDropped, &c.SrcBelated, &c.SrcBytes, &c.SrcBufMs, &c.SrcTSBPDMs, &c.SrcLinkBWMbps, &c.SrcMaxBWMbps, &c.SrcReconnects, &c.SrcPeerIP,
		&dstConn, &c.DstMbps, &c.DstRTTMs, &c.DstPackets, &c.DstLost, &c.DstRetrans, &c.DstDropped, &c.DstNAKCount, &c.DstBytes, &c.DstBufMs, &c.DstLinkBWMbps, &c.DstMaxBWMbps, &c.DstReconnects, &c.DstPeerIP,
		&c.PathMedium, &hasStats, &enc, &c.VideoFPS, &c.AppSentPkts, &c.AppSendErrs, &c.AppQueueDrops, &bufCap, &fcStr, &c.FaultLayer, &c.FaultSummary,
		&c.InstanceID, &c.SampledAtMs, &c.FetchedAtMs, &c.StoredAtMs, &c.IngestPathMbps, &c.EgressPathMbps,
		&c.AppRxOKPkts, &c.AppRxOKBytes, &c.AppSentBytes, &c.AppSendErrBytes, &c.AppQueueDropBytes,
		&c.AppReconnectFlushPkts, &c.AppReconnectFlushBytes, &c.AppRxErrors, &c.AppConnectErrors,
		&consOK, &c.QueuePeak, &inCC, &outCC,
		&c.PeakSrcLost, &c.PeakSrcDropped, &c.PeakDstDropped, &c.PeakTSCCErrors, &extJSON,
	}

	for rows.Next() {
		c = model.ChannelSample{}
		if err := rows.Scan(columns...); err != nil {
			return nil, err
		}
		c.Mode = model.ChannelMode(modeStr)
		c.SrcConnected = srcConn != 0
		c.DstConnected = dstConn != 0
		c.HasNativeStats = hasStats != 0
		c.Encrypted = enc != 0
		c.BufCapped = bufCap != 0
		c.AppConservationOK = consOK != 0

		ext = v4ExtBlob{}
		if len(extJSON) > 0 && !(len(extJSON) == 2 && extJSON[0] == '{' && extJSON[1] == '}') {
			if json.Unmarshal(extJSON, &ext) != nil {
				ext = v4ExtBlob{}
			}
		}

		bucketTS := (c.Timestamp / bucket) * bucket
		if !acc.active {
			acc.reset(bucketTS)
		} else if bucketTS != acc.bucketTS {
			out = append(out, acc.finalize())
			acc.reset(bucketTS)
		}
		acc.add(&c, &ext, inCC, outCC, fcStr)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if acc.active {
		out = append(out, acc.finalize())
	}
	return out, nil
}
