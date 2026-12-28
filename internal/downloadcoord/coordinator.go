package downloadcoord

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/downloader"
	"github.com/nuist-fy-lab/satellite-data/internal/earthcarearchive"
	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/producttime"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
	"github.com/nuist-fy-lab/satellite-data/internal/slotaxis"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
	"github.com/nuist-fy-lab/satellite-data/internal/worknotify"
)

type Coordinator struct {
	registry   *provider.Registry
	store      *state.Store
	downloader *downloader.Client
	onDemand   OnDemandOrders
	daily      *era5daily.Runtime
	sizes      era5SizeCache
	wg         sync.WaitGroup
}

func (c *Coordinator) ConfigureERA5Daily(runtime *era5daily.Runtime) { c.daily = runtime }

func New(registry *provider.Registry, store *state.Store, client *downloader.Client, onDemand ...OnDemandOrders) (*Coordinator, error) {
	if registry == nil || store == nil || client == nil {
		return nil, errors.New("download coordinator requires registry, store and downloader client")
	}
	c := &Coordinator{registry: registry, store: store, downloader: client}
	if len(onDemand) > 0 {
		c.onDemand = onDemand[0]
	}
	return c, nil
}

func (c *Coordinator) Run(ctx context.Context) {
	for _, providerID := range sourceaccess.IDs() {
		c.wg.Go(func() {
			c.discoveryLoop(ctx, providerID, func(ctx context.Context) (state.DownloadRequest, bool, error) {
				return c.store.ClaimDownloadRequest(ctx, providerID)
			})
		})
	}
	if c.daily != nil && c.onDemand != nil {
		for _, collection := range []string{era5daily.SingleCollection, era5daily.PressureCollection} {
			c.wg.Go(func() {
				c.discoveryLoop(ctx, collection, func(ctx context.Context) (state.DownloadRequest, bool, error) {
					return c.store.ClaimERA5DailyRequest(ctx, collection)
				})
			})
		}
		c.runERA5Batches(ctx)
	}
	c.wg.Go(func() { c.monitorLoop(ctx) })
}

func ProviderForSource(sourceID string) (string, bool) {
	switch sourceID {
	case "goes16", "goes17", "goes18", "goes19":
		return "goes", true
	case "modis", "viirs", "mtg", "iasi", "iasi-ng", "earthcare", "calipso", "cloudsat", "gpm", "sentinel", "era5", "cams":
		return sourceID, true
	case "himawari8", "himawari9":
		return sourceID, true
	default:
		return "", false
	}
}

func (c *Coordinator) discoveryLoop(ctx context.Context, providerID string, claim func(context.Context) (state.DownloadRequest, bool, error)) {
	timer := worknotify.NewWaiter(c.store.DiscoveryWork(providerID))
	defer timer.Stop()
	for timer.Wait(ctx) {
		request, ok, err := claim(ctx)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				slog.Warn("claim download discovery", "provider", providerID, "error", err)
			}
			timer.Reset(500 * time.Millisecond)
			continue
		}
		if !ok {
			timer.Idle(2 * time.Second)
			continue
		}
		if err := c.advanceDiscovery(ctx, request); err != nil {
			var response *copernicus.HTTPError
			invalidInputs := errors.As(err, &response) && (response.Status == 400 || response.Status == 422)
			if errors.Is(err, copernicus.ErrSubmissionUncertain) || errors.Is(err, copernicus.ErrInvalidRequest) || invalidInputs {
				_ = c.store.FailDownloadOrder(context.WithoutCancel(ctx), request.ID, err)
				timer.Reset(25 * time.Millisecond)
				continue
			}
			delay := discoveryRetryDelay(request.FailureCount + 1)
			_ = c.store.RetryDownloadDiscovery(context.WithoutCancel(ctx), request.ID, err, delay)
			slog.Warn("advance download discovery", "provider", providerID, "request", request.ID, "error", err)
			timer.Reset(25 * time.Millisecond)
			continue
		}
		timer.Reset(10 * time.Millisecond)
	}
}

func (c *Coordinator) advanceDiscovery(ctx context.Context, request state.DownloadRequest) error {
	if copernicus.SupportsSource(request.SourceID) {
		return c.advanceOnDemand(ctx, request)
	}
	p, err := c.registry.Provider(request.SourceID)
	if err != nil {
		return err
	}
	_, product, err := c.store.ProductSource(ctx, request.CollectionID)
	if err != nil {
		return fmt.Errorf("resolve product metadata: %w", err)
	}
	regional := (request.SourceID == "himawari8" || request.SourceID == "himawari9") &&
		(request.CollectionID == request.SourceID+":AHI-L1b-Japan" || request.CollectionID == request.SourceID+":AHI-L1b-Target")
	chunkEnd := request.Cursor.Add(discoveryChunk(request.ProviderID))
	if regional {
		chunkEnd = request.Cursor.UTC().Truncate(10 * time.Minute).Add(10 * time.Minute)
	}
	if chunkEnd.After(request.End) {
		chunkEnd = request.End
	}
	if !chunkEnd.After(request.Cursor) {
		return c.store.AdvanceDownloadRequest(ctx, request.ID, request.End, 0, nil, true)
	}
	var sceneTimes []string
	if len(request.Selection.Scenes) > 0 {
		next, found := request.Selection.NextSceneDay(request.Cursor, request.End)
		if !found {
			return c.store.AdvanceDownloadRequest(ctx, request.ID, request.End, 0, nil, true)
		}
		sceneTimes, _ = request.Selection.TimesForDay(next.Format(time.DateOnly))
		if next.After(request.Cursor) {
			return c.store.AdvanceDownloadRequest(ctx, request.ID, next, 0, nil, false)
		}
		if !regional {
			chunkEnd = next.AddDate(0, 0, 1)
			if chunkEnd.After(request.End) {
				chunkEnd = request.End
			}
		} else if !sceneInWindow(sceneTimes, next, request.Cursor, chunkEnd) {
			return c.store.AdvanceDownloadRequest(ctx, request.ID, chunkEnd, 0, nil, !chunkEnd.Before(request.End))
		}
	}
	axis := slotaxis.Resolve(request.SourceID, request.CollectionID, product.Cadence)
	timeProfile := producttime.Resolve(product)
	if timeProfile.Kind != "scan" {
		axis.CadenceMinutes = 0
	}
	searchStart, searchEnd := request.Cursor, chunkEnd
	if len(request.Selection.Times) > 0 || len(request.Selection.Scenes) > 0 {
		searchStart = searchStart.Add(-axis.Max)
		searchEnd = searchEnd.Add(axis.Max)
	}
	queryCtx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	granules, err := p.Search(queryCtx, model.Query{
		CollectionID:       request.CollectionID,
		Start:              searchStart,
		End:                searchEnd,
		RelatedCollections: request.Selection.RelatedCollections,
		BaselineMode:       request.Selection.BaselineMode,
		BaselineSchedule:   request.Selection.BaselineSchedule,
		AllowedBaselines:   request.Selection.AllowedBaselines,
		ProcessingBaseline: request.Selection.ProcessingBaseline,
		ProcessingVersion:  request.Selection.ProcessingVersion,
	})
	cancel()
	if err != nil {
		return err
	}
	times := request.Selection.Times
	if len(request.Selection.Scenes) > 0 {
		times = sceneTimes
	}
	coverage := len(times) == 0 && len(request.Selection.Scenes) == 0
	isGOES := strings.HasPrefix(request.SourceID, "goes")
	scanMode := func(granule model.Granule) string {
		if isGOES {
			return granule.Metadata["scan_mode"]
		}
		return ""
	}
	matchesAsset := func(asset model.Asset) bool {
		if request.SourceID == "earthcare" && sourceaccess.ExcludedEarthCAREAsset(asset.Name, asset.URL, asset.MediaType) {
			return false
		}
		return request.Selection.MatchesAsset(request.SourceID, request.CollectionID, asset.Name)
	}
	observations := make(map[string][]time.Time)
	if !coverage {
		// Estimate the scan phase using only the selected bands in each mode.
		for _, granule := range granules {
			for _, asset := range granule.Assets {
				if matchesAsset(asset) {
					mode := scanMode(granule)
					observations[mode] = append(observations[mode], granule.Start)
					break
				}
			}
		}
	}
	tolerances := make(map[string]time.Duration, len(observations))
	refs := make([]state.DownloaderTaskRef, 0, min(128, len(granules)))
	selected := 0
	for _, granule := range granules {
		var match bool
		if coverage {
			match = producttime.OwnsCoverage(granule.Start, granule.End, request.Start, request.Cursor, chunkEnd)
			if len(request.Selection.GranuleIDs) > 0 {
				match = match && selectedGranule(request.Selection.GranuleIDs, granule)
			}
		} else {
			mode := scanMode(granule)
			actualAxis := axis.WithGOESMode(request.SourceID, request.CollectionID, mode)
			scanTimes := observations[mode]
			tolerance, ok := tolerances[mode]
			if !ok {
				tolerance = actualAxis.Tolerance(scanTimes)
				tolerances[mode] = tolerance
			}
			var nominal time.Time
			nominal, match = actualAxis.MatchWithin(granule.Start, times, scanTimes, tolerance)
			match = match && !nominal.Before(request.Cursor) && nominal.Before(chunkEnd)
			if len(request.Selection.Scenes) > 0 && nominal.Format(time.DateOnly) != request.Cursor.Format(time.DateOnly) {
				continue
			}
		}
		if !match {
			continue
		}
		collection := request.CollectionID
		if request.Selection.RelatedCollections && granule.CollectionID != "" {
			collection = granule.CollectionID
		}
		matched := false
		for _, asset := range granule.Assets {
			if !matchesAsset(asset) {
				continue
			}
			relativeDir, layoutErr := archiveRelativeDirForAsset(request.SourceID, product, granule, asset)
			if layoutErr != nil {
				return layoutErr
			}
			matched = true
			spec := downloader.TaskSpec{
				SourceID:     request.ProviderID,
				CollectionID: collection,
				GranuleID:    granule.ID,
				AssetID:      asset.ID,
				Name:         asset.Name,
				URL:          asset.URL,
				AuthRef:      asset.AuthRef,
				RelativeDir:  relativeDir,
				Size:         asset.Size,
				ETag:         asset.ETag,
				MediaType:    asset.MediaType,
			}
			var task downloader.Task
			candidate, available, lookupErr := c.store.FindVerifiedArchiveAsset(ctx,
				spec.SourceID, spec.CollectionID, spec.GranuleID, spec.AssetID, spec.Name)
			if lookupErr == nil && !available && spec.SourceID == "earthcare" {
				candidate, available, lookupErr = c.store.FindVerifiedArchiveAlias(ctx,
					spec.SourceID, spec.CollectionID, spec.GranuleID, spec.Name, spec.URL)
			}
			if lookupErr != nil {
				return lookupErr
			}
			if available {
				var adopted bool
				task, adopted, err = c.downloader.AdoptVerified(ctx, spec, candidate.Path, candidate.SHA256)
				if err == nil && adopted {
					slog.Info("reuse verified local satellite archive",
						"source", spec.SourceID, "collection", spec.CollectionID, "task", task.ID)
				}
				if err != nil {
					// A stale index is a cache miss, never a reason to fail an
					// entire order. In particular, never trust filename/size
					// alone or mark a task completed on the centre side.
					slog.Warn("verified archive reuse rejected; download normally",
						"source", spec.SourceID, "filename", spec.Name, "error", err)
					task, _, err = c.downloader.Enqueue(ctx, spec)
				}
			} else {
				task, _, err = c.downloader.Enqueue(ctx, spec)
			}
			if err != nil {
				return err
			}
			refs = append(refs, state.DownloaderTaskRef{ID: task.ID, Key: task.Key, Filename: task.Name})
		}
		if matched {
			selected++
		}
	}
	return c.store.AdvanceDownloadRequest(ctx, request.ID, chunkEnd, selected, refs, !chunkEnd.Before(request.End))
}

func sceneInWindow(times []string, day, start, end time.Time) bool {
	for _, value := range times {
		clock, err := time.Parse("15:04", value)
		if err != nil {
			clock, err = time.Parse("15:04:05", value)
		}
		if err != nil {
			continue
		}
		at := day.Add(time.Duration(clock.Hour())*time.Hour + time.Duration(clock.Minute())*time.Minute + time.Duration(clock.Second())*time.Second)
		if !at.Before(start) && at.Before(end) {
			return true
		}
	}
	return false
}

func (c *Coordinator) monitorLoop(ctx context.Context) {
	waiter := worknotify.NewWaiter(c.store.MonitorWork())
	defer waiter.Stop()
	var after int64
	for waiter.Wait(ctx) {
		requests, err := c.store.ActiveDownloadRequestsAfter(ctx, after, 100)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				slog.Warn("list active download requests", "error", err)
			}
			waiter.Reset(time.Second)
			continue
		}
		if len(requests) == 0 {
			after = 0
			waiter.Idle(2 * time.Second)
			continue
		}
		for _, request := range requests {
			if err := c.refreshRequest(ctx, request); err != nil && !errors.Is(err, context.Canceled) {
				slog.Debug("refresh downloader request status", "request", request.ID, "error", err)
			}
		}
		after = requests[len(requests)-1].ID
		waiter.Reset(500 * time.Millisecond)
	}
}

func (c *Coordinator) refreshRequest(ctx context.Context, request state.DownloadTransferRequest) error {
	const pageSize = 500
	ids := make([]int64, 0, pageSize)
	var after int64
	var summary state.DownloadTransferSummary
	for {
		page, err := c.store.DownloadRequestTaskIDs(ctx, request.ID, after, ids)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			break
		}
		items, err := c.downloader.TaskStatuses(ctx, page)
		if err != nil {
			return err
		}
		summary.Add(len(page), items)
		if len(page) < pageSize {
			break
		}
		after = page[len(page)-1]
	}
	return c.store.UpdateDownloadTransferState(ctx, request, summary)
}

func discoveryChunk(providerID string) time.Duration {
	switch providerID {
	case "goes", "himawari8", "himawari9":
		return time.Hour
	case "mtg":
		return 3 * time.Hour
	case "cloudsat":
		return 24 * time.Hour
	case "gpm":
		// Leave one day of headroom below CMR's provider query window
		// for selected times that search across the chunk boundary.
		return 6 * 24 * time.Hour
	default:
		return 6 * time.Hour
	}
}

func discoveryRetryDelay(failure int) time.Duration {
	if failure < 1 {
		failure = 1
	}
	delay := 5 * time.Second
	for i := 1; i < failure && delay < 5*time.Minute; i++ {
		delay *= 2
	}
	return min(5*time.Minute, delay+time.Duration(rand.Int64N(int64(delay/2)+1)))
}

var unsafePathChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func archiveRelativeDir(sourceID string, product model.Product, at time.Time) string {
	productType := safeComponent(product.DataType)
	if productType == "" {
		productType = safeComponent(product.ProductKey)
	}
	if sourceID == "earthcare" {
		return earthcarearchive.Directory(productType, at)
	}
	if sourceID == "era5" {
		return path.Join("CDS", productType, at.UTC().Format("2006/01/02"))
	}
	level := safeComponent(provider.NormalizeLevel(product.Level))
	if level == "" {
		// Keep the directory schema stable when the official catalogue omits a level.
		level = "Unspecified"
	}
	components := []string{
		safeComponent(sourceID),
		safeComponent(product.Satellite),
		safeComponent(product.Instrument),
		level,
		safeComponent(product.DataType),
		at.UTC().Format("2006"),
		at.UTC().Format("01"),
		at.UTC().Format("02"),
	}
	out := make([]string, 0, len(components))
	for _, component := range components {
		if component != "" {
			out = append(out, component)
		}
	}
	return path.Join(out...)
}

func archiveRelativeDirForGranule(sourceID string, product model.Product, granule model.Granule) string {
	if sourceID == "iasi" || sourceID == "iasi-ng" {
		if satellite := strings.TrimSpace(granule.Metadata["satellite"]); satellite != "" {
			product.Satellite = satellite
		}
	}
	return archiveRelativeDir(sourceID, product, granule.Start)
}

func archiveRelativeDirForAsset(sourceID string, product model.Product, granule model.Granule, asset model.Asset) (string, error) {
	if sourceID == "earthcare" {
		if strings.HasPrefix(granule.CollectionID, sourceaccess.JAXACollectionPrefix) || strings.HasPrefix(granule.ID, "earthcare:gportal:") {
			directory, ok := earthcarearchive.JAXADirectory(asset.URL, asset.Name, granule.Start)
			if !ok {
				return "", fmt.Errorf("invalid G-Portal standard archive directory for %q", asset.Name)
			}
			return directory, nil
		}
		code := safeComponent(product.DataType)
		if code == "" {
			code = safeComponent(product.ProductKey)
		}
		directory, ok := earthcarearchive.MAAPDirectory(granule.ID, code, granule.Start)
		if !ok {
			return "", fmt.Errorf("invalid MAAP STAC Item ID %q", granule.ID)
		}
		return directory, nil
	}
	return archiveRelativeDirForGranule(sourceID, product, granule), nil
}

func safeComponent(value string) string {
	value = strings.Trim(strings.TrimSpace(value), ".")
	value = unsafePathChars.ReplaceAllString(value, "_")
	return strings.Trim(value, "_")
}

func selectedGranule(ids []string, g model.Granule) bool {
	contains := func(id string) bool {
		i := sort.SearchStrings(ids, id)
		return i < len(ids) && ids[i] == id
	}
	if contains(g.ID) {
		return true
	}
	for _, id := range strings.Fields(g.Metadata["granule_aliases"]) {
		if contains(id) {
			return true
		}
	}
	return false
}
