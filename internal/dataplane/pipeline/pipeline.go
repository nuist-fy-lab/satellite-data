package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/archiveevent"
	"github.com/nuist-fy-lab/satellite-data/internal/archivepublish"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/access"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/config"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/spoolbudget"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/store"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/transfer"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
	"github.com/nuist-fy-lab/satellite-data/internal/worknotify"
)

type Runtime struct {
	providerMu sync.RWMutex
	cfg        config.Config
	store      *store.Store
	access     *access.Manager
	provider   map[string]config.Provider
	flows      map[string]*providerFlow
	events     *archiveevent.Notifier
	official   *transfer.OfficialResolver
	wg         sync.WaitGroup
}

func (r *Runtime) ArchiveRootFor(source string) (string, error) {
	p, ok := r.Provider(source)
	if !ok || !p.Enabled {
		return "", fmt.Errorf("archive provider %s unavailable", source)
	}
	if p.ArchiveRoot != "" {
		return p.ArchiveRoot, nil
	}
	return r.cfg.ArchiveRoot, nil
}

// ArchiveRelativeDir maps a task's staging directory to its publication directory.
func (r *Runtime) ArchiveRelativeDir(source, relativeDir string) string {
	if !r.cfg.ArchiveGroupGeostationary {
		return relativeDir
	}
	platform, remainder, found := strings.Cut(filepath.Clean(strings.TrimSpace(relativeDir)), string(filepath.Separator))
	if !found {
		return relativeDir
	}
	switch platform {
	case "goes16", "goes17", "goes18", "goes19":
		if source == "goes" {
			return filepath.Join("goes", remainder)
		}
	case "himawari8", "himawari9":
		if source == platform {
			return filepath.Join("himawari", remainder)
		}
	}
	return relativeDir
}

type providerFlow struct {
	sync.Mutex
	limit, minimum, initial, active, successes int
	bytes, lastBytes                           int64
	archiveBytes, lastArchiveBytes             int64
	lastSample                                 time.Time
	rate, archiveRate                          float64
	gap                                        time.Duration
	nextStart                                  time.Time
	errorRate                                  float64
	normalTransferRates                        []float64
	probeAt                                    time.Time
	probeBytes                                 int64
	probeBlockedUntil                          time.Time
	lastCongestionCut                          time.Time
	now                                        func() time.Time
}

const (
	// MODIS granules can take minutes under a slow upstream route. Scaling
	// solely after eight *completed files* deadlocks concurrency at four.
	progressProbeInterval = 45 * time.Second
	progressProbeMinBytes = 512 << 10
	congestionCutEpoch    = 10 * time.Second
	centralRetryDelay     = 2 * time.Second
)

func (f *providerFlow) clock() time.Time {
	if f != nil && f.now != nil {
		return f.now()
	}
	return time.Now()
}

func recoveryStep(limit, initial, ceiling int) int {
	if ceiling <= 8 {
		return 1
	}
	target := max(initial, ceiling/2)
	if limit < target {
		step := max(1, min(limit, target-limit))
		return min(step, max(2, ceiling/8))
	}
	return max(1, ceiling/16)
}

func (f *providerFlow) start() bool {
	f.Lock()
	defer f.Unlock()
	if f.active >= f.limit {
		return false
	}
	f.active++
	return true
}

func (f *providerFlow) pace(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		f.Lock()
		wait := time.Until(f.nextStart)
		if wait <= 0 {
			f.nextStart = time.Now().Add(f.gap)
			f.Unlock()
			return nil
		}
		f.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (f *providerFlow) cooldown(delay time.Duration) {
	if delay <= 0 {
		return
	}
	f.Lock()
	defer f.Unlock()
	if until := time.Now().Add(min(delay, time.Hour)); until.After(f.nextStart) {
		f.nextStart = until
	}
}

func (f *providerFlow) finish(success, congested bool, ceiling int) {
	f.finishAt(f.clock(), success, congested, ceiling)
}

func (f *providerFlow) finishAt(now time.Time, success, congested bool, ceiling int) {
	f.Lock()
	defer f.Unlock()
	f.active--
	if congested {
		f.errorRate = f.errorRate*0.8 + 0.2
		if ceiling > 8 && f.errorRate > 0.5 {
			f.errorRate = 0.5
		}
		if f.errorRate >= 0.2 {
			if ceiling <= 8 || f.lastCongestionCut.IsZero() || now.Sub(f.lastCongestionCut) >= congestionCutEpoch {
				f.limit = max(max(1, f.minimum), f.limit/2)
				f.gap = min(5*time.Second, max(100*time.Millisecond, f.gap*2))
				if next := now.Add(f.gap); next.After(f.nextStart) {
					f.nextStart = next
				}
				if ceiling > 8 {
					f.lastCongestionCut = now
				}
			}
		}
		f.successes = 0
		// True provider congestion (429/5xx or timeout), unlike a slow but
		// progressing stream, prevents immediate upward exploration.
		f.probeBlockedUntil = now.Add(3 * progressProbeInterval)
		f.probeAt, f.probeBytes = now, f.bytes
	} else if success {
		if ceiling > 8 {
			f.errorRate *= 0.7
		} else {
			f.errorRate *= 0.8
		}
		f.successes++
		required := 8
		if ceiling > 8 && f.limit < max(f.initial, ceiling/2) {
			required = min(8, max(2, f.limit))
		}
		if f.successes >= required && f.errorRate < 0.1 {
			f.limit = min(ceiling, f.limit+recoveryStep(f.limit, f.initial, ceiling))
			f.gap = max(100*time.Millisecond, f.gap*4/5)
			f.successes = 0
		}
	}
}

func (f *providerFlow) addBytes(n int64) {
	f.Lock()
	f.bytes += n
	f.Unlock()
}

func (f *providerFlow) addArchiveBytes(n int64) {
	f.Lock()
	f.archiveBytes += n
	f.Unlock()
}

// probeProgress performs additive concurrency exploration without waiting for
// whole-file completion. It observes *aggregate useful bytes*, is capped by
// configured concurrency and backs off after real upstream congestion.
// No active transfer is ever cancelled to adjust the limit.
func (f *providerFlow) probeProgress(now time.Time, ceiling int) (oldLimit, newLimit int, rate float64) {
	f.Lock()
	defer f.Unlock()
	if f.probeAt.IsZero() {
		f.probeAt, f.probeBytes = now, f.bytes
		return f.limit, f.limit, 0
	}
	elapsed := now.Sub(f.probeAt)
	if elapsed < progressProbeInterval {
		return f.limit, f.limit, 0
	}
	progress := max(int64(0), f.bytes-f.probeBytes)
	f.probeBytes, f.probeAt = f.bytes, now
	oldLimit, newLimit = f.limit, f.limit
	if elapsed > 0 {
		rate = float64(progress) / elapsed.Seconds()
	}
	if now.Before(f.probeBlockedUntil) || f.active < f.limit || progress < progressProbeMinBytes {
		return oldLimit, newLimit, rate
	}
	// A long, progressing download is evidence of recovery even before it
	// completes. Decay only once per useful probe interval after cooldown;
	// otherwise a congestion EWMA at 0.2 can block probes indefinitely.
	f.errorRate *= 0.8
	if f.errorRate >= 0.2 || f.limit >= ceiling {
		return oldLimit, newLimit, rate
	}
	f.limit = min(ceiling, f.limit+recoveryStep(f.limit, f.initial, ceiling))
	f.gap = max(100*time.Millisecond, f.gap*4/5)
	f.successes = 0
	return oldLimit, f.limit, rate
}

func (f *providerFlow) observeTransferRate(bytes int64, elapsed time.Duration, floor int64) {
	if bytes <= 0 || elapsed < 5*time.Second {
		return
	}
	rate := float64(bytes) / elapsed.Seconds()
	if rate < float64(floor) {
		return
	}
	f.Lock()
	defer f.Unlock()
	f.normalTransferRates = append(f.normalTransferRates, rate)
	if len(f.normalTransferRates) > 16 {
		f.normalTransferRates = append([]float64(nil), f.normalTransferRates[len(f.normalTransferRates)-16:]...)
	}
}

func (f *providerFlow) lowThroughputThreshold(policy config.LowThroughputPolicy) int64 {
	threshold := policy.FloorBytesPerSecond
	if policy.BaselineFraction <= 0 {
		return threshold
	}
	f.Lock()
	rates := append([]float64(nil), f.normalTransferRates...)
	f.Unlock()
	if len(rates) == 0 {
		return threshold
	}
	sort.Float64s(rates)
	var baseline float64
	middle := len(rates) / 2
	if len(rates)%2 == 0 {
		baseline = (rates[middle-1] + rates[middle]) / 2
	} else {
		baseline = rates[middle]
	}
	adaptive := int64(baseline * policy.BaselineFraction)
	if adaptive > threshold {
		threshold = adaptive
	}
	return threshold
}

func (f *providerFlow) snapshot() (limit, active int, rate, archiveRate float64) {
	f.Lock()
	defer f.Unlock()
	now := f.clock()
	if elapsed := now.Sub(f.lastSample); !f.lastSample.IsZero() && elapsed >= time.Second {
		f.rate = float64(f.bytes-f.lastBytes) / elapsed.Seconds()
		f.archiveRate = float64(f.archiveBytes-f.lastArchiveBytes) / elapsed.Seconds()
		f.lastSample, f.lastBytes = now, f.bytes
		f.lastArchiveBytes = f.archiveBytes
	}
	return f.limit, f.active, f.rate, f.archiveRate
}

func New(cfg config.Config, state *store.Store, accessManager *access.Manager) (*Runtime, error) {
	if state == nil || accessManager == nil {
		return nil, errors.New("pipeline requires store and access manager")
	}
	providers := make(map[string]config.Provider, len(cfg.Providers))
	flows := make(map[string]*providerFlow, len(cfg.Providers))
	for _, item := range cfg.Providers {
		if strings.TrimSpace(item.SourceID) == "" {
			return nil, errors.New("provider source id is empty")
		}
		if _, exists := providers[item.SourceID]; exists {
			return nil, fmt.Errorf("duplicate provider %q", item.SourceID)
		}
		providers[item.SourceID] = item
		minimum := max(1, min(item.MinimumTransferConcurrency, item.TransferConcurrency))
		initial := max(minimum, min(item.InitialTransferConcurrency, item.TransferConcurrency))
		flows[item.SourceID] = &providerFlow{limit: initial, minimum: minimum, initial: initial,
			gap: 200 * time.Millisecond, lastSample: time.Now(), probeAt: time.Now()}
	}
	return &Runtime{
		cfg: cfg, store: state, access: accessManager, provider: providers, flows: flows,
		events:   archiveevent.New(cfg.ArchiveEventSocket, state),
		official: transfer.NewOfficialResolver(),
	}, nil
}

func (r *Runtime) Run(ctx context.Context) {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		r.events.Run(ctx)
	}()
	for _, item := range r.providerSnapshot() {
		r.wg.Add(1)
		go r.providerSupervisor(ctx, item.SourceID)
	}
}

func (r *Runtime) providerSupervisor(ctx context.Context, source string) {
	defer r.wg.Done()
	transferWorkers, verifyWorkers := 0, 0
	transferTicker := time.NewTicker(250 * time.Millisecond)
	probeTicker := time.NewTicker(5 * time.Second)
	defer transferTicker.Stop()
	defer probeTicker.Stop()
	for {
		item, ok := r.Provider(source)
		if !ok {
			return
		}
		transferLimit := 0
		if !r.cfg.TransfersPaused && item.Enabled {
			transferLimit = item.TransferConcurrency
		}
		for transferWorkers < transferLimit {
			worker := transferWorkers
			transferWorkers++
			r.wg.Add(1)
			go func(worker int) {
				defer r.wg.Done()
				r.transferLoop(ctx, source, worker)
			}(worker)
		}
		verifyLimit := 0
		if item.Enabled {
			verifyLimit = item.VerifyConcurrency
		}
		for verifyWorkers < verifyLimit {
			worker := verifyWorkers
			verifyWorkers++
			r.wg.Add(1)
			go func(worker int) {
				defer r.wg.Done()
				r.verifyLoop(ctx, source, worker)
			}(worker)
		}
		select {
		case <-ctx.Done():
			return
		case now := <-probeTicker.C:
			if item.Enabled && item.TransferConcurrency > 1 {
				before, after, rate := r.flows[source].probeProgress(now, item.TransferConcurrency)
				if after > before {
					slog.Info("adaptive concurrency grows on useful in-flight progress", "provider", source, "from", before, "to", after, "ceiling", item.TransferConcurrency, "aggregate_bytes_per_second", rate)
				}
			}
		case <-transferTicker.C:
		}
	}
}

func (r *Runtime) Wait() {
	r.wg.Wait()
}

func (r *Runtime) Provider(sourceID string) (config.Provider, bool) {
	r.providerMu.RLock()
	defer r.providerMu.RUnlock()
	item, ok := r.provider[sourceID]
	return item, ok
}

func (r *Runtime) providerSnapshot() []config.Provider {
	r.providerMu.RLock()
	defer r.providerMu.RUnlock()
	out := make([]config.Provider, 0, len(r.provider))
	for _, item := range r.provider {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SourceID < out[j].SourceID })
	return out
}

func (r *Runtime) ReloadDownloadConfig() error {
	next := config.Load()
	if next.EgressConfigError != nil {
		return next.EgressConfigError
	}
	if next.DownloadConfigError != nil {
		return next.DownloadConfigError
	}
	r.providerMu.Lock()
	for source, current := range r.provider {
		updated, ok := nextProvider(next.Providers, source)
		if !ok {
			r.providerMu.Unlock()
			return fmt.Errorf("reloaded configuration removed provider %q", source)
		}
		current.Enabled = updated.Enabled
		current.DownloadParameters = updated.DownloadParameters
		r.provider[source] = current
		flow := r.flows[source]
		flow.Lock()
		flow.minimum = min(updated.MinimumTransferConcurrency, updated.TransferConcurrency)
		flow.initial = max(flow.minimum, min(updated.InitialTransferConcurrency, updated.TransferConcurrency))
		flow.limit = min(updated.TransferConcurrency, max(flow.initial, flow.limit))
		flow.limit = max(flow.minimum, flow.limit)
		flow.Unlock()
	}
	r.providerMu.Unlock()
	return nil
}

func nextProvider(providers []config.Provider, source string) (config.Provider, bool) {
	for _, item := range providers {
		if item.SourceID == source {
			return item, true
		}
	}
	return config.Provider{}, false
}

func (r *Runtime) ProviderStatuses(ctx context.Context) ([]model.ProviderStatus, error) {
	bySource, err := r.store.StateCounts(ctx)
	if err != nil {
		return nil, err
	}
	configured := r.access.ConfiguredProviders(ctx)
	providers := r.providerSnapshot()
	out := make([]model.ProviderStatus, 0, len(providers))
	for _, item := range providers {
		counts := maps.Clone(bySource[item.SourceID])
		if counts == nil {
			counts = map[string]int{}
		}
		limit, _, rate, archiveRate := r.flows[item.SourceID].snapshot()
		active := providerActiveTransfers(counts)
		status := model.ProviderStatus{
			SourceID:                   item.SourceID,
			Enabled:                    item.Enabled,
			MinimumTransferConcurrency: item.MinimumTransferConcurrency,
			InitialTransferConcurrency: item.InitialTransferConcurrency,
			TransferConcurrency:        item.TransferConcurrency,
			VerifyConcurrency:          item.VerifyConcurrency,
			RequestTimeout:             item.RequestTimeout.String(),
			SegmentSizeBytes:           item.SegmentSizeBytes,
			RecycleSlowSegments:        item.RecycleSlowSegments,
			LowThroughputProfile:       item.LowThroughput.Profile,
			LowThroughputEnabled:       item.LowThroughput.Enabled,
			AdaptiveConcurrency:        limit,
			ActiveTransfers:            active,
			BytesPerSecond:             rate,
			AuthRef:                    item.AuthRef,
			AuthConfigured:             configured[item.SourceID],
			States:                     counts,
		}
		if archiveRate > 0 || counts["archive_check"]+counts["archive_checking"] > 0 {
			status.ArchiveCheckBytesPerSecond = &archiveRate
		}
		out = append(out, status)
	}
	return out, nil
}

func providerActiveTransfers(counts map[string]int) int {
	return max(0, counts["downloading"])
}

func (r *Runtime) ValidateTask(spec model.TaskSpec) error {
	if spec.ExcludedEarthCAREAsset() {
		return sourceaccess.ErrEarthCAREExcluded
	}
	provider, ok := r.Provider(spec.SourceID)
	if !ok {
		return fmt.Errorf("unknown provider %q", spec.SourceID)
	}
	if !provider.Enabled {
		return fmt.Errorf("provider %q is disabled", spec.SourceID)
	}
	if strings.TrimSpace(spec.AuthRef) != strings.TrimSpace(provider.AuthRef) {
		return fmt.Errorf("provider %q requires auth_ref %q", spec.SourceID, provider.AuthRef)
	}
	parsed, err := url.Parse(spec.URL)
	if err != nil {
		return errors.New("invalid asset URL")
	}
	if parsed.Hostname() == sourceaccess.JAXASFTPHost || parsed.Scheme != "https" ||
		strings.HasPrefix(spec.CollectionID, sourceaccess.JAXACollectionPrefix) {
		if spec.SourceID != "earthcare" || !sourceaccess.IsJAXAAssetURL(parsed) ||
			!strings.HasPrefix(spec.CollectionID, sourceaccess.JAXACollectionPrefix) || path.Base(parsed.Path) != spec.Name {
			return errors.New("invalid JAXA G-Portal asset URL")
		}
	}
	if !allowedHost(spec.SourceID, parsed.Hostname()) {
		return fmt.Errorf("asset host %q is not allowed for provider %q", parsed.Hostname(), spec.SourceID)
	}
	if spec.SourceID == "sentinel" && !sourceaccess.IsCDSEProductURL(parsed) {
		return errors.New("invalid Copernicus Data Space product download URL")
	}
	if strings.TrimSpace(spec.Name) == "" || strings.TrimSpace(spec.CollectionID) == "" || strings.TrimSpace(spec.GranuleID) == "" {
		return errors.New("name, collection_id and granule_id are required")
	}
	if err := transfer.ValidateTaskPaths(spec.Name, spec.RelativeDir); err != nil {
		return err
	}
	if spec.Size < 0 {
		return errors.New("asset size must not be negative")
	}
	return nil
}

func (r *Runtime) transferLoop(ctx context.Context, source string, worker int) {
	poll := worknotify.NewWaiter(r.store.TransferWork(source))
	defer poll.Stop()
	flow := r.flows[source]
	for {
		provider, ok := r.Provider(source)
		if !ok {
			return
		}
		if !provider.Enabled || r.cfg.TransfersPaused || worker >= provider.TransferConcurrency {
			poll.Idle(500 * time.Millisecond)
			if !poll.Wait(ctx) {
				return
			}
			continue
		}
		if !poll.Wait(ctx) {
			return
		}
		// A task can enter waiting_auth whenever the centre reports no usable
		// route. Anonymous providers such as GOES have an empty AuthRef, but
		// still depend on the centre for direct/proxy routing. Release their
		// waiting tasks as soon as the centre reports a usable route again.
		if worker == 0 {
			r.releaseWaitingAuth(ctx, provider.SourceID)
		}
		if !flow.start() {
			poll.Reset(150 * time.Millisecond)
			continue
		}
		_, statusErr := r.access.ProviderConfigured(ctx, provider.SourceID)
		centralUnavailable := errors.Is(statusErr, access.ErrCentralUnavailable)
		if centralUnavailable && provider.SourceID != "earthcare" {
			flow.finish(false, false, provider.TransferConcurrency)
			poll.Reset(centralRetryDelay)
			continue
		}

		var task model.Task
		var claimed bool
		var err error
		if centralUnavailable {
			task, claimed, err = r.store.ClaimEarthCAREArchiveCheck(ctx)
		} else {
			task, claimed, err = r.store.ClaimTransfer(ctx, provider.SourceID)
		}
		if err != nil {
			flow.finish(false, false, provider.TransferConcurrency)
			slog.Warn("claim provider transfer", "provider", provider.SourceID, "worker", worker, "error", err)
			poll.Reset(500 * time.Millisecond)
			continue
		}
		if !claimed {
			flow.finish(false, false, provider.TransferConcurrency)
			if centralUnavailable {
				poll.Reset(centralRetryDelay)
			} else {
				poll.Idle(2 * time.Second)
			}
			continue
		}
		if task.SourceID == "earthcare" && task.State == "downloading" {
			checked, checkErr := r.recheckEarthCAREClaim(ctx, task)
			if checkErr != nil {
				flow.finish(false, false, provider.TransferConcurrency)
				if err := r.store.DeferTransfer(context.WithoutCancel(ctx), task, checkErr, time.Minute); err != nil {
					slog.Warn("defer EarthCARE archive lookup", "task", task.ID, "error", err)
				}
				poll.Reset(time.Second)
				continue
			}
			task = checked
		}
		if task.State == "archive_checking" {
			r.reconcileArchive(ctx, task)
			flow.finish(false, false, provider.TransferConcurrency)
			poll.Reset(25 * time.Millisecond)
			continue
		}
		route, err := r.access.Resolve(ctx, provider.SourceID, task.CollectionID, provider.RequestTimeout)
		if err != nil {
			flow.finish(false, false, provider.TransferConcurrency)
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, access.ErrNoRoute) {
				_ = r.store.WaitForAuth(context.WithoutCancel(ctx), task.ID, fmt.Errorf("%s access route is not configured", provider.SourceID))
			} else {
				r.handleTransferError(ctx, provider, task, route, err)
			}
			poll.Reset(25 * time.Millisecond)
			continue
		}
		if err := flow.pace(ctx); err != nil {
			flow.finish(false, false, provider.TransferConcurrency)
			return
		}
		transferClient := route.Transfer.WithSegmentSize(provider.SegmentSizeBytes)
		if provider.LowThroughput.Enabled {
			transferClient = transferClient.WithLowThroughput(transfer.LowThroughputPolicy{
				StartupGrace: provider.LowThroughput.StartupGrace,
				Window:       provider.LowThroughput.Window,
				Sustain:      provider.LowThroughput.Sustain,
				Threshold: func() int64 {
					return flow.lowThroughputThreshold(provider.LowThroughput)
				},
			})
		}
		if provider.RecycleSlowSegments {
			transferClient = transferClient.WithSegmentRecycling()
		}
		if task.SourceID == "era5" {
			if err := r.store.StartERA5Download(ctx, task.ID); err != nil {
				flow.finish(false, false, provider.TransferConcurrency)
				if ctx.Err() != nil {
					return
				}
				r.scheduleTransferRetry(ctx, provider.SourceID, task, err)
				poll.Reset(time.Second)
				continue
			}
		}
		started := time.Now()
		var transferred int64
		result, err := transferClient.Download(ctx, task, r.cfg.DownloadRoot, route.Authorizer, func(n int64) {
			transferred += n
			flow.addBytes(n)
		})
		if err != nil {
			flow.finish(false, ctx.Err() == nil && providerCongested(provider, err), provider.TransferConcurrency)
			if ctx.Err() != nil {
				// Recover will requeue this claim with its partial file intact.
				return
			}
			if errors.Is(err, spoolbudget.ErrFull) {
				if deferErr := r.store.DeferTransfer(context.WithoutCancel(ctx), task, err, 30*time.Second); deferErr != nil {
					slog.Warn("defer transfer for shared staging budget", "provider", provider.SourceID, "task", task.ID, "error", deferErr)
				}
				poll.Reset(time.Second)
				continue
			}
			var lowThroughput *transfer.LowThroughputError
			if errors.As(err, &lowThroughput) {
				slog.Warn("recycle low-throughput transfer",
					"provider", provider.SourceID,
					"profile", provider.LowThroughput.Profile,
					"task", task.ID,
					"bytes_per_second", lowThroughput.BytesPerSecond,
					"threshold_bytes_per_second", lowThroughput.Threshold,
					"window", lowThroughput.Window,
					"sustained", lowThroughput.Sustained,
				)
			}
			var httpErr *transfer.HTTPError
			if errors.As(err, &httpErr) && isCongestion(err) {
				flow.cooldown(httpErr.RetryAfter)
			}
			r.handleTransferError(ctx, provider, task, route, err)
			poll.Reset(25 * time.Millisecond)
			continue
		}
		flow.observeTransferRate(transferred, time.Since(started), provider.LowThroughput.FloorBytesPerSecond)
		flow.finish(true, false, provider.TransferConcurrency)
		r.access.MarkSuccess(context.WithoutCancel(ctx), route)
		if err := r.store.MarkDownloaded(context.WithoutCancel(ctx), task, result.Path, result.Size); err != nil {
			slog.Warn("checkpoint provider transfer", "provider", provider.SourceID, "task", task.ID, "error", err)
		}
		poll.Reset(10 * time.Millisecond)
	}
}

func (r *Runtime) releaseWaitingAuth(ctx context.Context, source string) {
	release := func(key string) {
		if err := r.store.ReleaseWaitingAuth(ctx, source, key); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("release provider auth wait", "provider", source, "error", err)
		}
	}
	if source == "earthcare" {
		if configured, _ := r.access.CollectionConfigured(ctx, source, ""); configured {
			release(sourceaccess.MAAPAccessKey)
		}
		if configured, _ := r.access.CollectionConfigured(ctx, source, sourceaccess.JAXACollectionPrefix); configured {
			release(sourceaccess.JAXAAccessKey)
		}
		return
	}
	if configured, _ := r.access.ProviderConfigured(ctx, source); configured {
		release("")
	}
}

func (r *Runtime) handleTransferError(ctx context.Context, provider config.Provider, task model.Task, route access.Route, cause error) {
	if errors.Is(cause, sourceaccess.ErrEarthCAREExcluded) {
		if err := r.store.SkipEarthCARECompanion(context.WithoutCancel(ctx), task.ID); err != nil {
			slog.Warn("skip excluded EarthCARE response", "task", task.ID, "error", err)
		}
		return
	}
	if errors.Is(cause, access.ErrCentralUnavailable) {
		if err := r.store.DeferTransfer(context.WithoutCancel(ctx), task, access.ErrCentralUnavailable, centralRetryDelay); err != nil {
			slog.Warn("defer transfer after central connection failure", "provider", provider.SourceID, "task", task.ID, "error", err)
		}
		return
	}
	var httpErr *transfer.HTTPError
	if isCredentialFailure(cause) || (provider.AuthRef != "" && errors.As(cause, &httpErr) &&
		(httpErr.Status == http.StatusUnauthorized || httpErr.Status == http.StatusForbidden)) {
		r.access.MarkAuthFailure(context.WithoutCancel(ctx), route, cause.Error())
		configured, statusErr := r.access.CollectionConfigured(ctx, provider.SourceID, task.CollectionID)
		if configured || statusErr != nil {
			r.scheduleTransferRetry(ctx, provider.SourceID, task, cause)
		} else {
			_ = r.store.WaitForAuth(context.WithoutCancel(ctx), task.ID, cause)
		}
		return
	}
	if route.ProxyID != nil {
		r.access.MarkProxyFailure(context.WithoutCancel(ctx), route, cause.Error())
	}
	r.scheduleTransferRetry(ctx, provider.SourceID, task, cause)
}

func (r *Runtime) scheduleTransferRetry(ctx context.Context, source string, task model.Task, cause error) {
	if ctx.Err() != nil {
		return
	}
	now := time.Now().UTC()
	decision := transferRetryDecision(task, cause, now)
	var httpErr *transfer.HTTPError
	missing404 := errors.As(cause, &httpErr) && httpErr.Status == http.StatusNotFound
	if decision.terminal {
		slog.Warn("stop retrying unavailable or invalid download", "provider", source,
			"task", task.ID, "attempts", task.Attempts, "reason", decision.reason, "error", cause)
	}
	if err := r.store.FinishTransferFailure(context.WithoutCancel(ctx), task, cause, decision.delay, missing404, decision.terminal, now); err != nil {
		slog.Error("persist scheduled download retry", "provider", source, "task", task.ID, "error", err)
		return
	}
	if decision.terminal {
		return
	}
	slog.Info("schedule download retry", "provider", source, "task", task.ID,
		"attempt", task.Attempts, "delay", decision.delay, "error", cause)
}

func providerCongested(provider config.Provider, err error) bool {
	// EarthCARE keeps its configured floor while the failed task retries its
	// own Range checkpoint. Other sources retain the shared AIMD backoff.
	if provider.SourceID == "earthcare" {
		return false
	}
	return isCongestion(err)
}

func isCredentialFailure(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "credential") ||
		strings.Contains(strings.ToLower(err.Error()), "token") && strings.Contains(strings.ToLower(err.Error()), "not configured")
}

func (r *Runtime) verifyLoop(ctx context.Context, source string, worker int) {
	poll := worknotify.NewWaiter(r.store.VerificationWork(source))
	defer poll.Stop()
	for {
		provider, ok := r.Provider(source)
		if !ok {
			return
		}
		if !provider.Enabled || worker >= provider.VerifyConcurrency {
			poll.Idle(500 * time.Millisecond)
			if !poll.Wait(ctx) {
				return
			}
			continue
		}
		if !poll.Wait(ctx) {
			return
		}
		task, ok, err := r.store.ClaimVerify(ctx, provider.SourceID)
		if err != nil {
			slog.Warn("claim provider verification", "provider", provider.SourceID, "worker", worker, "error", err)
			poll.Reset(500 * time.Millisecond)
			continue
		}
		if !ok {
			poll.Idle(2 * time.Second)
			continue
		}

		archiveRoot := provider.ArchiveRoot
		if archiveRoot == "" {
			archiveRoot = r.cfg.ArchiveRoot
		}
		// Metadata requests run only in verification workers, not in the
		// concurrent download hot path. A metadata outage keeps the staging
		// file intact for later verification rather than declaring success.
		var official []transfer.OfficialChecksum
		if r.official != nil {
			official, err = r.official.Resolve(ctx, task)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				slog.Warn("official checksum lookup delayed", "provider", provider.SourceID, "task", task.ID, "error", err)
				_ = r.store.RetryVerification(context.WithoutCancel(ctx), task.ID, err, retryDelay(max(task.Attempts, 1)))
				poll.Reset(25 * time.Millisecond)
				continue
			}
		}
		archiveTask := task
		archiveTask.RelativeDir = r.ArchiveRelativeDir(task.SourceID, task.RelativeDir)
		result, err := transfer.PromoteWithOfficial(archiveTask, archiveRoot, official, provider.ArchiveRoot != "" || r.cfg.ArchiveGroupWritable)
		if err != nil {
			if errors.Is(err, sourceaccess.ErrEarthCAREExcluded) {
				if skipErr := r.store.SkipEarthCARECompanion(context.WithoutCancel(ctx), task.ID); skipErr != nil {
					slog.Warn("skip excluded EarthCARE staging file", "task", task.ID, "error", skipErr)
				} else if removeErr := transfer.RemoveStaging(task.ID, task.StagingPath); removeErr != nil {
					slog.Warn("remove excluded EarthCARE staging file", "task", task.ID, "error", removeErr)
				}
				poll.Reset(25 * time.Millisecond)
				continue
			}
			var collision *transfer.CollisionError
			if errors.As(err, &collision) {
				_ = r.store.RetryVerification(context.WithoutCancel(ctx), task.ID, err, time.Hour)
				poll.Reset(25 * time.Millisecond)
				continue
			}
			var integrity *transfer.IntegrityError
			if errors.As(err, &integrity) || errors.Is(err, os.ErrNotExist) {
				_ = transfer.RemoveStaging(task.ID, task.StagingPath)
				_ = r.store.Redownload(context.WithoutCancel(ctx), task.ID, err, retryDelay(task.Attempts))
			} else {
				_ = r.store.RetryVerification(context.WithoutCancel(ctx), task.ID, err, retryDelay(task.Attempts))
			}
			poll.Reset(25 * time.Millisecond)
			continue
		}
		if err := r.store.CompleteWithOfficial(context.WithoutCancel(ctx), task.ID, result.Path, result.SHA256, result.Size, result.OfficialStatus, result.OfficialAlgorithm, result.OfficialValue); err != nil {
			slog.Warn("checkpoint provider promotion", "provider", provider.SourceID, "task", task.ID, "error", err)
		} else {
			if result.Renamed {
				archivepublish.Forget(task.StagingPath)
				_ = transfer.RemoveStaging(task.ID, task.StagingPath)
			}
			r.events.Notify(false)
		}
		poll.Reset(10 * time.Millisecond)
	}
}

func isCongestion(err error) bool {
	var httpErr *transfer.HTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.Status {
		case http.StatusRequestTimeout, http.StatusTooManyRequests,
			http.StatusInternalServerError, http.StatusBadGateway,
			http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func allowedHost(sourceID, host string) bool {
	return sourceaccess.AllowsHost(sourceID, strings.ToLower(strings.TrimSpace(host)))
}
