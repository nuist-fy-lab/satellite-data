package indexer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/archiveevent"
	"github.com/nuist-fy-lab/satellite-data/internal/archivepublish"
	"github.com/nuist-fy-lab/satellite-data/internal/earthcarearchive"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/goes"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

type Indexer struct {
	registry        *provider.Registry
	store           *state.Store
	archiveRoot     string
	sharedRoots     [3]string
	catalogWrite    sync.Mutex
	localWake       chan struct{}
	officialRuntime officialConfigRuntime
	archiveDays     archiveDayCache
	// DayLister fills the product timelines. Set it before Run.
	DayLister dayLister
}

var earthCAREDate = regexp.MustCompile(`_(\d{8})T(?:\d{6}Z|\d{4}_)`)

func New(registry *provider.Registry, store *state.Store, archiveRoot string, sharedRoots ...string) *Indexer {
	indexer := &Indexer{registry: registry, store: store, archiveRoot: filepath.Clean(archiveRoot), localWake: make(chan struct{}, 1)}
	for index, root := range sharedRoots {
		if index >= len(indexer.sharedRoots) {
			break
		}
		if strings.TrimSpace(root) != "" {
			indexer.sharedRoots[index] = filepath.Clean(root)
		}
	}
	return indexer
}

func (i *Indexer) TriggerLocalScan() {
	if i == nil || i.localWake == nil {
		return
	}
	select {
	case i.localWake <- struct{}{}:
	default:
	}
}

func (i *Indexer) RecordArchiveEvent(ctx context.Context, event archiveevent.Event) error {
	path := filepath.Clean(event.ArchivePath)
	if len(event.SHA256) != 64 || filepath.Base(path) != event.Filename {
		return errors.New("invalid archive event")
	}
	if _, err := hex.DecodeString(event.SHA256); err != nil {
		return err
	}
	// Consume delayed notifications for removed companions without re-indexing them.
	if event.SourceID == "earthcare" && sourceaccess.ExcludedEarthCAREAsset(event.Filename, event.ReferenceURL, "") {
		return nil
	}
	if event.AdoptedLocal && (event.SourceID != "earthcare" || event.ReferenceURL == "" || event.AssetID == "" || event.Size <= 0) {
		return errors.New("invalid EarthCARE local archive event")
	}
	assetID, err := i.verifyOfficialCorrespondence(ctx, event)
	if err != nil {
		return err
	}
	root := i.archiveRoot
	switch event.SourceID {
	case "earthcare":
		if i.sharedRoots[0] != "" {
			root = i.sharedRoots[0]
		}
	case "era5":
		if i.sharedRoots[1] != "" {
			root = i.sharedRoots[1]
		}
	case "himawari8", "himawari9":
		if i.sharedRoots[2] != "" {
			if rel, relErr := filepath.Rel(i.sharedRoots[2], path); relErr == nil && rel != "." && rel != ".." &&
				!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
				root = i.sharedRoots[2]
			}
		}
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return errors.New("archive event path outside configured root")
	}
	// Daily ERA5 GRIB is temporary input. A delayed event may arrive
	// after conversion and cleanup; never publish it as local inventory.
	if event.SourceID == "era5" && strings.HasPrefix(rel, ".cds-staging"+string(filepath.Separator)) {
		return nil
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	resolvedRel, err := filepath.Rel(resolvedRoot, resolvedPath)
	if err != nil || resolvedRel == "." || resolvedRel == ".." || strings.HasPrefix(resolvedRel, ".."+string(filepath.Separator)) || filepath.IsAbs(resolvedRel) {
		return errors.New("archive event resolves outside configured root")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("archive event file is not regular")
	}
	if event.ReferenceURL != "" && info.Size() != event.Size {
		return errors.New("archive event file differs from the official asset size")
	}
	v := archivepublish.Version(path)
	if event.Proof != nil {
		if event.SourceID != "earthcare" || event.Size != info.Size() || v.Inode == 0 || event.Proof.Version != v || event.Proof.SHA256 != event.SHA256 {
			return errors.New("archive event file version mismatch")
		}
	} else if event.SourceID != "earthcare" || v.Digest() != strings.ToLower(event.SHA256) {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		hash := sha256.New()
		_, err = io.Copy(hash, f)
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if hex.EncodeToString(hash.Sum(nil)) != strings.ToLower(event.SHA256) {
			return errors.New("archive event SHA-256 mismatch")
		}
	}
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if (v.Inode != 0 && !v.Matches(path)) || !os.SameFile(info, current) || info.Size() != current.Size() || info.ModTime() != current.ModTime() {
		return errors.New("archive file changed during event verification")
	}
	if event.SourceID == "earthcare" {
		v.Remember(strings.ToLower(event.SHA256))
	}
	if event.AdoptedLocal {
		return i.store.RecordEarthCARELocalArchiveFile(ctx, path, info.Size(), info.ModTime().UnixNano(), event.SHA256,
			event.CollectionID, event.GranuleID, assetID)
	}
	if err := i.store.RecordVerifiedArchiveFile(ctx, path, info.Size(), info.ModTime().UnixNano(), event.SHA256,
		event.SourceID, event.CollectionID, event.GranuleID, assetID); err != nil {
		return err
	}
	// A backlog can contain thousands of exact EarthCARE references.
	// Publish those together on the periodic scan instead of waking it
	// once per file.
	if event.ReferenceURL == "" || event.RefreshInventory {
		i.TriggerLocalScan()
	}
	return nil
}

func (i *Indexer) verifyOfficialCorrespondence(ctx context.Context, event archiveevent.Event) (string, error) {
	switch event.SourceID {
	case "earthcare":
		if event.ReferenceURL != "" {
			matched, err := i.store.MatchOfficialArchiveAsset(ctx, event.CollectionID, event.GranuleID, event.Filename, event.ReferenceURL, event.Size)
			if err != nil {
				return "", err
			}
			if matched && event.AssetID != "" {
				return event.AssetID, nil
			}
		}
		if i.registry == nil {
			return "", errors.New("EarthCARE catalogue is unavailable")
		}
		match := earthCAREDate.FindStringSubmatch(event.Filename)
		if match == nil {
			return "", errors.New("EarthCARE filename has no official acquisition date")
		}
		day, err := time.Parse("20060102", match[1])
		if err != nil {
			return "", err
		}
		provider, err := i.registry.Provider("earthcare")
		if err != nil {
			return "", err
		}
		assets, err := i.archiveDays.lookup(ctx, provider, event.CollectionID, day)
		if err != nil {
			return "", fmt.Errorf("official EarthCARE catalogue lookup: %w", err)
		}
		for _, asset := range assets[event.GranuleID] {
			if asset.Name == event.Filename && (event.ReferenceURL == "" ||
				(asset.URL == event.ReferenceURL && asset.ID == event.AssetID && asset.Size == event.Size)) {
				return asset.ID, nil
			}
		}
		return "", errors.New("archive file has no matching official EarthCARE collection/item/asset")
	case "era5", "cams":
		job, ok := strings.CutPrefix(event.GranuleID, event.SourceID+":")
		if !ok || job == "" || filepath.Base(filepath.Dir(event.ArchivePath)) != safeJobPath(job) {
			return "", errors.New("archive has no matching Copernicus job directory")
		}
		assetID, matched, err := i.store.OnDemandResultEvidence(ctx, event.TaskID, event.SourceID, job, event.CollectionID, event.Filename)
		if err != nil {
			return "", err
		}
		if !matched {
			return "", errors.New("archive has no matching official Copernicus job result")
		}
		return assetID, nil
	}
	return event.Filename, nil
}

var unsafeJobPathChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func safeJobPath(job string) string {
	return strings.Trim(unsafeJobPathChars.ReplaceAllString(strings.Trim(strings.TrimSpace(job), "."), "_"), "_")
}

func (i *Indexer) Run(ctx context.Context) {
	go i.catalogLoop(ctx)
	go i.automaticCalendarLoop(ctx)
	go i.capacityLoop(ctx)
	go i.earthcareBaselineLoop(ctx)
	go i.maapListingLoop(ctx)
	i.timelineLoops(ctx)
	go i.archiveCapacityLoop(ctx)
	i.officialRuntime.ctx = ctx
	i.officialRuntime.path = officialIndexConfigPath()
	cfg := i.initialOfficialConfig()
	if loaded, err := readOfficialIndexConfig(i.officialRuntime.path); err == nil {
		cfg = loaded
	}
	i.applyOfficialConfig(cfg)
	go i.officialConfigLoop(ctx)
	if strings.TrimSpace(i.archiveRoot) != "" {
		go i.localLoop(ctx)
	}
}

func (i *Indexer) archiveCapacityLoop(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		count, err := i.store.RefreshCalendarArchiveCapacity(ctx)
		delay := 5 * time.Minute
		if err != nil && ctx.Err() == nil {
			slog.Warn("refresh calendar archive capacity", "error", err)
			delay = time.Minute
		}
		if count > 0 {
			slog.Info("calendar archive capacity updated", "product_years", count)
		}
		timer.Reset(delay)
	}
}

func (i *Indexer) capacityLoop(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		delay := 15 * time.Minute
		if err := i.store.RefreshCapacityProfiles(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("refresh capacity samples", "error", err)
			delay = time.Minute
		}
		timer.Reset(delay)
	}
}

func (i *Indexer) earthcareBaselineLoop(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		query, cancel := context.WithTimeout(ctx, time.Minute)
		err := i.store.RefreshEarthCAREBaselines(query)
		cancel()
		delay := 30 * time.Minute
		if err != nil && ctx.Err() == nil {
			slog.Warn("refresh EarthCARE processing versions", "error", err)
			delay = 5 * time.Minute
		}
		timer.Reset(delay)
	}
}

// Automatic calendar maintenance is an internal, bounded low-priority job,
// independent from browser requests or ChatGPT cloud tasks. Catalogue and
// local archive updates already recount affected days immediately; this loop
// fills any gaps and heals stale derived summaries after process restarts.
func (i *Indexer) automaticCalendarLoop(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		passCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		result, err := i.store.AutoMaintainCalendar(passCtx, time.Now().UTC())
		cancel()
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				slog.Warn("automatic calendar indexing/recalculation", "error", err)
			}
			timer.Reset(time.Minute)
			continue
		}
		if result.IndexedDaysQueued > 0 || result.CoverageDaysRecounted > 0 {
			slog.Info("calendar autonomously indexed/recounted",
				"tracked_years", result.TrackedYears,
				"days_queued", result.IndexedDaysQueued,
				"days_recounted", result.CoverageDaysRecounted)
		}
		timer.Reset(10 * time.Minute)
	}
}

func (i *Indexer) catalogLoop(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			failures := i.refreshCatalogs(ctx)
			delay := 6 * time.Hour
			if failures > 0 {
				delay = 30 * time.Second
			}
			timer.Reset(delay)
		}
	}
}

func (i *Indexer) refreshCatalogs(ctx context.Context) int {
	providers := i.registry.Providers()
	sem := make(chan struct{}, 4)
	results := make(chan bool, len(providers))
	var wg sync.WaitGroup
	for _, p := range providers {
		p := p
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				results <- false
				return
			}
			defer func() { <-sem }()
			refreshCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
			collections, err := p.Collections(refreshCtx)
			cancel()
			if err != nil {
				slog.Warn("refresh official product catalog", "source", p.Source().ID, "error", err)
				_ = i.store.CatalogError(context.Background(), p.Source().ID, err)
				results <- false
				return
			}
			source := p.Source()
			products := make([]model.Product, 0, len(collections))
			for _, collection := range collections {
				products = append(products, provider.ProductFromCollection(source, collection))
			}
			i.catalogWrite.Lock()
			persistCtx, persistCancel := context.WithTimeout(ctx, 30*time.Second)
			err = i.store.UpsertProducts(persistCtx, source.ID, products)
			persistCancel()
			i.catalogWrite.Unlock()
			if err != nil {
				slog.Warn("persist official product catalog", "source", source.ID, "error", err)
				_ = i.store.CatalogError(context.Background(), source.ID, err)
				results <- false
				return
			}
			slog.Info("official product catalog refreshed", "source", source.ID, "products", len(products))
			results <- true
		}()
	}
	wg.Wait()
	close(results)
	failures := 0
	for ok := range results {
		if !ok {
			failures++
		}
	}
	return failures
}

func (i *Indexer) officialLoop(ctx context.Context, worker int) {
	idle := time.NewTimer(0)
	defer idle.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-idle.C:
		}
		batch, err := i.store.ClaimBatch(ctx, i.officialBatchDays())
		if err != nil {
			slog.Warn("claim official slot work", "worker", worker, "error", err)
			idle.Reset(2 * time.Second)
			continue
		}
		if len(batch.Days) == 0 {
			idle.Reset(time.Second)
			continue
		}
		sourceID, _, err := i.store.ProductSource(ctx, batch.Product)
		if err != nil {
			_ = i.store.MarkBatchError(ctx, batch, err)
			idle.Reset(time.Second)
			continue
		}
		p, err := i.registry.Provider(sourceID)
		if err != nil {
			_ = i.store.MarkBatchError(ctx, batch, err)
			idle.Reset(time.Second)
			continue
		}
		start, _ := time.Parse(time.DateOnly, batch.Days[0])
		last, _ := time.Parse(time.DateOnly, batch.Days[len(batch.Days)-1])
		end := last.AddDate(0, 0, 1)
		regional := state.IsRegionalOfficialProduct(batch.Product)
		if regional {
			start, end, err = i.store.RegionalOfficialWindow(ctx, batch)
			if err != nil {
				_ = i.store.MarkBatchError(ctx, batch, err)
				idle.Reset(time.Second)
				continue
			}
		}
		queryCtx, cancel := context.WithTimeout(ctx, 4*time.Minute)
		granules, queryErr := p.Search(queryCtx, model.Query{
			CollectionID: batch.Product,
			Start:        start,
			End:          end,
		})
		cancel()
		if queryErr != nil {
			slog.Warn("index official slots", "worker", worker, "product", batch.Product, "start", batch.Days[0], "end", batch.Days[len(batch.Days)-1], "error", queryErr)
			_ = i.store.MarkBatchError(ctx, batch, queryErr)
			idle.Reset(time.Second)
			continue
		}
		if regional {
			_, err = i.store.SaveRegionalOfficialWindow(ctx, batch, start, granules)
		} else {
			err = i.store.SaveOfficialBatch(ctx, batch, granules)
		}
		if err != nil {
			slog.Warn("persist official slots", "worker", worker, "product", batch.Product, "error", err)
			_ = i.store.MarkBatchError(ctx, batch, err)
			idle.Reset(time.Second)
			continue
		}
		if !regional {
			slog.Info("official slots indexed", "worker", worker, "product", batch.Product, "days", len(batch.Days), "granules", len(granules))
		}
		idle.Reset(50 * time.Millisecond)
	}
}

func (i *Indexer) localLoop(ctx context.Context) {
	i.scanLocal(ctx)
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-i.localWake:
			i.scanLocal(ctx)
		case <-ticker.C:
			i.scanLocal(ctx)
		}
	}
}

func (i *Indexer) scanLocal(ctx context.Context) {
	observed := 0
	var scanErr error
	i.store.BeginArchiveScan()
	defer func() { i.store.FinishArchiveScan(observed, scanErr) }()
	if err := os.MkdirAll(i.archiveRoot, 0o777); err != nil {
		scanErr = err
		slog.Warn("create local archive root", "root", i.archiveRoot, "error", err)
		return
	}
	roots := i.roots()
	warnings := make([]string, 0)
	goesDays := make(map[state.ArchiveProductDay]*goesArchiveDay)
	earthCARE := make(map[state.ArchiveProductDay]struct{})
	changed, err := i.store.ReplaceLocalFileScan(ctx, roots, func(add func(state.ScannedLocalFile) error) ([]string, error) {
		for _, root := range roots {
			err := i.walkArchiveRoot(ctx, root, root != i.archiveRoot, func(file state.ScannedLocalFile) error {
				if err := add(file); err != nil {
					return err
				}
				observed++
				if observed%128 == 0 {
					i.store.ArchiveScanProgress(observed)
				}
				return nil
			}, &warnings)
			if err != nil {
				return nil, err
			}
		}
		return warnings, nil
	}, func(file state.LocalFile) {
		i.collectGOESArchiveDay(goesDays, file)
		if day, ok := i.earthCAREArchiveDay(file); ok {
			earthCARE[day] = struct{}{}
		}
	})
	if err != nil {
		scanErr = err
		if !errors.Is(err, context.Canceled) {
			slog.Warn("scan local archive", "root", i.archiveRoot, "error", err)
		}
		return
	}
	if changed {
		slog.Info("local archive index refreshed", "files", observed, "unreadable_directories", len(warnings))
	}
	days := make([]state.ArchiveDay, 0, len(goesDays))
	for _, day := range goesDays {
		day.Fingerprint = hex.EncodeToString(day.digest.Sum(nil))
		days = append(days, day.ArchiveDay)
	}
	sort.Slice(days, func(a, b int) bool {
		if days[a].Product == days[b].Product {
			return days[a].Day < days[b].Day
		}
		return days[a].Product < days[b].Product
	})
	queued, recounted, err := i.store.ReconcileGOESArchiveDays(ctx, days)
	if err != nil {
		scanErr = err
		slog.Warn("reconcile GOES archive dates", "error", err)
	} else if queued > 0 || recounted > 0 {
		slog.Info("GOES archive dates reconciled", "official_days_queued", queued, "days_recounted", recounted)
	}
	if i.sharedRoots[0] != "" {
		days := make([]state.ArchiveProductDay, 0, len(earthCARE))
		for day := range earthCARE {
			days = append(days, day)
		}
		sort.Slice(days, func(a, b int) bool {
			if days[a].Day == days[b].Day {
				return days[a].ProductType < days[b].ProductType
			}
			return days[a].Day < days[b].Day
		})
		queued, err := i.store.QueueEarthCAREOfficialDays(ctx, days)
		if err != nil {
			scanErr = err
			slog.Warn("queue historical EarthCARE official catalog lookup", "error", err)
		} else if queued > 0 {
			slog.Info("queued official EarthCARE dates for historical archive", "days", queued)
		}
	}
}

type goesArchiveDay struct {
	state.ArchiveDay
	digest hash.Hash
}

func (i *Indexer) collectGOESArchiveDay(days map[state.ArchiveProductDay]*goesArchiveDay, file state.LocalFile) {
	if file.State != "ok" || !strings.HasPrefix(file.Filename, "OR_") {
		return
	}
	rel, err := filepath.Rel(i.archiveRoot, file.Path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return
	}
	product, at, ok := goes.ArchiveIdentity(file.Filename)
	if !ok {
		return
	}
	key := state.ArchiveProductDay{ProductType: product, Day: at.Format(time.DateOnly)}
	item := days[key]
	if item == nil {
		item = &goesArchiveDay{ArchiveDay: state.ArchiveDay{Product: key.ProductType, Day: key.Day}, digest: sha256.New()}
		days[key] = item
	}
	item.Filenames = append(item.Filenames, file.Filename)
	_, _ = fmt.Fprintf(item.digest, "%s\x00%d\x00%d\x00%s\x00%s\x00", file.Path, file.Size, file.MtimeNS, file.State, file.Detail)
}

func (i *Indexer) earthCAREArchiveDay(file state.LocalFile) (state.ArchiveProductDay, bool) {
	root := i.sharedRoots[0]
	if root == "" || file.State == "error" || sourceaccess.ExcludedEarthCAREFilename(file.Filename) {
		return state.ArchiveProductDay{}, false
	}
	rel, err := filepath.Rel(root, file.Path)
	if err != nil || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return state.ArchiveProductDay{}, false
	}
	if filepath.Base(rel) != file.Filename {
		return state.ArchiveProductDay{}, false
	}
	directory := filepath.ToSlash(filepath.Dir(rel))
	identity := file.Filename
	if item := earthcarearchive.MAAPItemID(directory); item != "" {
		identity = item
	}
	match := earthCAREDate.FindStringSubmatch(identity)
	if match == nil {
		return state.ArchiveProductDay{}, false
	}
	day, err := time.Parse("20060102", match[1])
	if err != nil || day.Format("20060102") != match[1] {
		return state.ArchiveProductDay{}, false
	}
	product, ok := earthcarearchive.Product(directory, file.Filename, day)
	if !ok {
		return state.ArchiveProductDay{}, false
	}
	channel, _ := earthcarearchive.FileEdition(identity)
	if channel == "" || (strings.HasPrefix(directory, "EarthCARE/MAAP/") && channel != earthcarearchive.MAAP) {
		return state.ArchiveProductDay{}, false
	}
	return state.ArchiveProductDay{ProductType: product, Day: day.Format(time.DateOnly), Distributor: channel}, true
}

func (i *Indexer) roots() []string {
	roots := []string{i.archiveRoot}
	for _, root := range i.sharedRoots {
		if root != "" && root != i.archiveRoot {
			roots = append(roots, root)
		}
	}
	return roots
}

func (i *Indexer) walkArchiveRoot(ctx context.Context, root string, shared bool, add func(state.ScannedLocalFile) error, warnings *[]string) error {
	if info, err := os.Lstat(root); err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("archive root is not a directory: %s", root)
	}
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		// A configured subarchive has its own verification and exclusion rules.
		if path != root && slices.Contains(i.sharedRoots[:], path) {
			return filepath.SkipDir
		}
		if walkErr != nil {
			if shared && path != root && errors.Is(walkErr, os.ErrPermission) {
				if entry == nil {
					info, err := os.Lstat(path)
					if err != nil || !info.IsDir() {
						return walkErr
					}
				} else if !entry.IsDir() {
					return walkErr
				}
				err := i.store.VisitKnownLocalFilesBelow(ctx, path, func(file state.LocalFile) error {
					if root == i.sharedRoots[0] && sourceaccess.ExcludedEarthCAREFilename(file.Filename) {
						return nil
					}
					file.State = "unverified"
					file.Detail = "directory inaccessible; previously indexed metadata only"
					if root == i.sharedRoots[1] {
						file.SourceID = "era5"
					}
					return add(state.ScannedLocalFile{LocalFile: file})
				})
				if err != nil {
					return err
				}
				*warnings = append(*warnings, path)
				slog.Warn("unreadable shared archive directory", "path", path)
				return filepath.SkipDir
			}
			return walkErr
		}
		if entry.IsDir() {
			name := entry.Name()
			if root == i.sharedRoots[0] && path != root && strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if shared && path != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_partial_quarantine") ||
				name == "transfer_logs" || name == "support" || name == "manifests" || name == "quarantine" || name == "_reorg_audit") {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() && entry.Type() != 0 {
			return nil
		}
		name := entry.Name()
		if root == i.sharedRoots[0] && sourceaccess.ExcludedEarthCAREFilename(name) {
			return nil
		}
		if strings.HasSuffix(name, ".part") || strings.Contains(name, ".part.") || strings.HasSuffix(name, ".lock") ||
			strings.HasSuffix(name, ".tmp") || strings.HasPrefix(name, ".") {
			return nil
		}
		if shared && strings.EqualFold(filepath.Ext(name), ".zip") {
			era5Result := root == i.sharedRoots[1] && strings.HasPrefix(path, filepath.Join(root, "CDS")+string(filepath.Separator))
			jaxaProduct := root == i.sharedRoots[0] && strings.HasPrefix(name, "ECA_") && earthCAREDate.MatchString(name)
			if !era5Result && !jaxaProduct {
				return nil
			}
		}
		if root == i.sharedRoots[2] && !strings.EqualFold(filepath.Ext(name), ".bz2") {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		file := state.LocalFile{Path: path, Filename: name, Size: info.Size(), MtimeNS: info.ModTime().UnixNano(), State: "ok"}
		if root == i.sharedRoots[1] {
			file.SourceID = "era5"
		}
		if shared {
			file.State, file.Detail = checkSharedFile(path, info.Size())
		}
		return add(state.ScannedLocalFile{LocalFile: file, CheckVerification: shared})
	})
}

func checkSharedFile(path string, size int64) (string, string) {
	_ = size // Length is inventory metadata, not evidence of file integrity.
	var expected []byte
	switch strings.ToLower(filepath.Ext(path)) {
	case ".bz2":
		handle, err := os.Open(path)
		if err != nil {
			return sharedFileOpenError(err)
		}
		defer handle.Close()
		var header [4]byte
		if _, err := io.ReadFull(handle, header[:]); err != nil {
			return "error", "file header is incomplete"
		}
		if string(header[:3]) != "BZh" || header[3] < '1' || header[3] > '9' {
			return "error", "invalid bzip2 header"
		}
		return "unverified", "format header checked; no authoritative checksum"
	case ".h5":
		expected = []byte{0x89, 'H', 'D', 'F', 0x0d, 0x0a, 0x1a, 0x0a}
	case ".nc":
	case ".grib":
		expected = []byte("GRIB")
	case ".zip":
		expected = []byte("PK\x03\x04")
	case ".hdr", ".eof":
		expected = []byte("<?xml")
	default:
		return "unverified", "unknown file format or no authoritative checksum"
	}
	if expected == nil {
		expected = make([]byte, 8)
	}
	handle, err := os.Open(path)
	if err != nil {
		return sharedFileOpenError(err)
	}
	defer handle.Close()
	buffer := make([]byte, len(expected))
	if _, err := io.ReadFull(handle, buffer); err != nil {
		return "error", "file header is incomplete"
	}
	if strings.EqualFold(filepath.Ext(path), ".nc") {
		if !strings.HasPrefix(string(buffer), "CDF\x01") && !strings.HasPrefix(string(buffer), "CDF\x02") && !strings.HasPrefix(string(buffer), "CDF\x05") && string(buffer) != "\x89HDF\r\n\x1a\n" {
			return "error", "invalid NetCDF header"
		}
	} else if string(buffer) != string(expected) {
		return "error", "invalid file header"
	}
	return "unverified", "format header checked; no authoritative checksum"
}

func sharedFileOpenError(err error) (string, string) {
	if errors.Is(err, fs.ErrPermission) {
		return "error", "permission denied reading file header"
	}
	return "error", "cannot read file header"
}
