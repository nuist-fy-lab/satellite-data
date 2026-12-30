package state

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/downloadfilter"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/producttime"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
	"github.com/nuist-fy-lab/satellite-data/internal/slotaxis"
)

type CapacityEstimate struct {
	Product string `json:"product"`
	Bytes   *int64 `json:"bytes"`
	Basis   string `json:"basis"`
}

type capacityRates struct {
	meanBytes, filesPerDay, filesPerGranule float64
	basis                                   string
	// Counts per nominal UTC minute across the sampled days.
	minutes map[int]int
}

type capacityProfile struct {
	product      model.Product
	schedule     producttime.Profile
	catalogDaily float64
	bands        map[int]capacityRates
}

type capacityProfiles struct {
	measured map[string]capacityProfile
	lookup   map[string]capacityProfile
}

type capacitySample struct {
	files, sized, bytes int64
	minutes             map[int]int
}

func (s *capacitySample) add(size int64, minute int) {
	s.files++
	if size > 0 {
		s.sized++
		s.bytes += size
	}
	if minute >= 0 {
		if s.minutes == nil {
			s.minutes = make(map[int]int)
		}
		s.minutes[minute]++
	}
}

// RefreshCapacityProfiles builds the lookup away from HTTP requests. It samples
// a few days of existing official metadata and only uses indexed archive sizes
// if the official catalogue did not report sizes. A failed read retains the
// prior profile for that product.
func (s *Store) RefreshCapacityProfiles(ctx context.Context) error {
	readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	products, err := s.DownloadTaskProducts(readCtx)
	cancel()
	if err != nil {
		return err
	}
	if len(products) == 0 {
		return errors.New("waiting for product catalogue")
	}
	previous := s.capacityProfiles.Load()
	measured := make(map[string]capacityProfile, len(products))
	var refreshErr error
	for _, product := range products {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if copernicus.SupportsSource(product.SourceID) {
			continue
		}
		product = provider.NormalizeProduct(product)
		readCtx, cancel = context.WithTimeout(ctx, 5*time.Second)
		profile, err := s.readCapacityProfile(readCtx, product)
		cancel()
		if err != nil {
			refreshErr = fmt.Errorf("read %s: %w", product.ProductKey, err)
			if previous != nil {
				if prior, ok := previous.measured[product.ProductKey]; ok {
					profile = prior
				}
			}
		}
		measured[product.ProductKey] = profile
	}
	// Select peers from measured profiles only. Each product keeps its own
	// selection rules and can borrow a size or frequency independently.
	lookup := make(map[string]capacityProfile, len(measured))
	for key, profile := range measured {
		profile.bands = capacityWithPeers(profile, measured)
		lookup[key] = profile
	}
	s.capacityProfiles.Store(&capacityProfiles{measured: measured, lookup: lookup})
	return refreshErr
}

func (s *Store) readCapacityProfile(ctx context.Context, p model.Product) (capacityProfile, error) {
	out := capacityProfile{product: p, schedule: producttime.Resolve(p), catalogDaily: catalogGranulesPerDay(p), bands: make(map[int]capacityRates)}
	out.product.Metadata = nil
	bands := downloadfilter.ForProduct(p.SourceID, p.ProductKey)
	var selection downloadfilter.Selection
	axis := slotaxis.Resolve(p.SourceID, p.ProductKey, p.Cadence)
	var official, local [100]capacitySample
	days, granules := 0, 0
	lastDay, lastStamp, lastID := "", "", ""
	rows, err := s.db.QueryContext(ctx, `
		SELECT d.day,a.slot_ts,a.granule_id,a.filename,a.size
		FROM (SELECT day FROM official_days WHERE product_key=? AND state='present'
		      ORDER BY day DESC LIMIT 3) d
		JOIN official_assets a ON a.product_key=? AND substr(a.slot_ts,1,10)=d.day
		ORDER BY d.day,a.slot_ts,a.granule_id`, p.ProductKey, p.ProductKey)
	if err != nil {
		return out, err
	}
	minute := -1
	for rows.Next() {
		var day, stamp, id, name string
		var size int64
		if err := rows.Scan(&day, &stamp, &id, &name, &size); err != nil {
			rows.Close()
			return out, err
		}
		if !selection.MatchesAsset(p.SourceID, p.ProductKey, name) {
			continue
		}
		if day != lastDay {
			days++
			lastDay = day
		}
		if stamp != lastStamp || id != lastID {
			granules++
			lastStamp, lastID = stamp, id
			if !out.schedule.IsPeriod() {
				minute = sampleClockMinute(axis, p, out.schedule.Kind == "scan", stamp, name)
			}
		}
		official[0].add(size, minute)
		if band := bands.BandForAsset(name); band != 0 {
			official[band].add(size, minute)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}

	needArchive := official[0].sized == 0
	if bands != nil {
		for _, band := range bands.Bands {
			needArchive = needArchive || official[band.Number].sized == 0
		}
	}
	if needArchive {
		rows, err = s.db.QueryContext(ctx, `
			SELECT filename, size FROM local_slots WHERE product_key=? AND state='ok' AND size>0
			ORDER BY slot_ts DESC LIMIT 256`, p.ProductKey)
		if err != nil {
			return out, err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			var size int64
			if err := rows.Scan(&name, &size); err != nil {
				return out, err
			}
			if !selection.MatchesAsset(p.SourceID, p.ProductKey, name) {
				continue
			}
			local[0].add(size, -1)
			if band := bands.BandForAsset(name); band != 0 {
				local[band].add(size, -1)
			}
		}
		if err := rows.Err(); err != nil {
			return out, err
		}
	}

	for band, sample := range official {
		if band != 0 && sample.files == 0 && local[band].files == 0 {
			continue
		}
		rate := capacityRates{minutes: sample.minutes}
		if days > 0 {
			rate.filesPerDay = float64(sample.files) / float64(days)
			rate.filesPerGranule = float64(sample.files) / float64(granules)
		}
		if sample.sized > 0 {
			rate.meanBytes, rate.basis = float64(sample.bytes)/float64(sample.sized), "official_samples"
		} else if local[band].sized > 0 {
			rate.meanBytes, rate.basis = float64(local[band].bytes)/float64(local[band].sized), "archive_samples"
			if bands == nil && granules == 0 {
				// Ordinary archive products publish one file per granule in
				// the absence of evidence of a segmented or banded product.
				rate.filesPerGranule = 1
			}
		}
		out.bands[band] = rate
	}
	return out, nil
}

func sampleClockMinute(axis slotaxis.Axis, p model.Product, scan bool, stamp, name string) int {
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return -1
	}
	if scan && strings.HasPrefix(p.SourceID, "goes") {
		if _, suffix, ok := strings.Cut(name, "-M"); ok && len(suffix) > 0 {
			axis = axis.WithGOESMode(p.SourceID, p.ProductKey, suffix[:1])
		}
	}
	if scan {
		if nominal, ok := axis.NominalWithin(at, axis.Max); ok {
			at = nominal
		}
	}
	return at.Hour()*60 + at.Minute()
}

func capacityWithPeers(profile capacityProfile, measured map[string]capacityProfile) map[int]capacityRates {
	bands := []int{0}
	if definition := downloadfilter.ForProduct(profile.product.SourceID, profile.product.ProductKey); definition != nil {
		for _, band := range definition.Bands {
			bands = append(bands, band.Number)
		}
	}
	result := make(map[int]capacityRates, len(bands))
	for _, band := range bands {
		rate := profile.bands[band]
		if rate.meanBytes == 0 {
			if peer, basis, ok := nearestCapacitySample(profile, band, measured, false); ok {
				rate.meanBytes, rate.basis = peer.meanBytes, basis
			} else if band != 0 && result[0].meanBytes > 0 {
				rate.meanBytes, rate.basis = result[0].meanBytes, "catalog_samples"
			}
		}
		if rate.filesPerDay == 0 && rate.meanBytes > 0 {
			if peer, basis, ok := nearestCapacitySample(profile, band, measured, true); ok {
				rate.filesPerDay, rate.filesPerGranule, rate.minutes = peer.filesPerDay, peer.filesPerGranule, peer.minutes
				if rate.basis != "catalog_samples" {
					rate.basis = basis
				}
			}
			if band == 0 && !profile.schedule.IsPeriod() && profile.schedule.Kind != "scan" {
				if profile.catalogDaily > 0 {
					// CMR products with a catalogue count expose one
					// downloadable data file per granule in this project.
					rate.filesPerGranule = 1
					rate.filesPerDay = profile.catalogDaily
					rate.minutes = nil
					rate.basis = "catalog_samples"
				}
			}
			if rate.filesPerGranule == 0 && (profile.schedule.IsPeriod() || profile.schedule.Kind == "scan") {
				rate.filesPerGranule = 1
				rate.basis = "catalog_samples"
			}
		}
		result[band] = rate
	}
	return result
}

func nearestCapacitySample(profile capacityProfile, band int, samples map[string]capacityProfile, forRate bool) (capacityRates, string, bool) {
	p := profile.product
	var best capacityRates
	bestScore, bestKey, basis := 0, "", ""
	for key, candidate := range samples {
		q, rate := candidate.product, candidate.bands[band]
		if p.ProductKey == q.ProductKey || !forRate && rate.meanBytes == 0 ||
			forRate && (rate.filesPerDay == 0 || candidate.schedule.IsPeriod() != profile.schedule.IsPeriod()) {
			continue
		}
		sameFamily := capacityFamily(p.SourceID) == capacityFamily(q.SourceID)
		sameKind := profile.schedule.Kind == candidate.schedule.Kind
		if forRate && profile.schedule.IsPeriod() && !sameKind {
			continue
		}
		score := 1
		if sameFamily {
			score += 32
		}
		if p.Instrument != "" && p.Instrument == q.Instrument {
			score += 16
		}
		if sameKind {
			score += 8
		}
		if p.Level != "" && p.Level == q.Level {
			score += 4
		}
		if p.AreaType != "" && p.AreaType == q.AreaType {
			score += 2
		}
		if p.Resolution != "" && p.Resolution == q.Resolution {
			score += 1
		}
		if sameFamily && p.DataType != "" && p.DataType == q.DataType {
			score += 64
		}
		if score > bestScore || (score == bestScore && key < bestKey) {
			bestScore, bestKey, best = score, key, rate
			basis = "catalog_samples"
			if sameFamily && sameKind {
				basis = "related_samples"
			}
			if !sameKind || p.Cadence != q.Cadence {
				best.minutes = nil
				if profile.schedule.Kind == "scan" {
					best.filesPerDay = best.filesPerGranule * float64(1440/profile.schedule.CadenceMinutes)
				}
			}
		}
	}
	return best, basis, bestScore > 0
}

func catalogGranulesPerDay(p model.Product) float64 {
	switch p.SourceID {
	case "modis", "viirs", "calipso", "gpm":
	default:
		return 0
	}
	parse := func(stamp string) (time.Time, error) {
		if len(stamp) < len(time.DateOnly) {
			return time.Time{}, errors.New("no catalogue time")
		}
		return time.Parse(time.DateOnly, stamp[:len(time.DateOnly)])
	}
	start, startErr := parse(p.Metadata["time_start"])
	end, endErr := parse(p.Metadata["time_end"])
	if p.ProductCount <= 0 || startErr != nil || endErr != nil || end.Before(start) {
		return 0
	}
	return float64(p.ProductCount) / (1 + float64(end.Unix()-start.Unix())/86400)
}

func capacityFamily(source string) string {
	family := strings.TrimRight(source, "0123456789")
	if family == "goes" || family == "himawari" {
		return family
	}
	return source
}

func (s *Store) EstimateOrderCapacity(specs []GroupProduct, start, end time.Time) []CapacityEstimate {
	lookup := s.capacityProfiles.Load()
	result := make([]CapacityEstimate, 0, len(specs))
	for _, spec := range specs {
		item := CapacityEstimate{Product: spec.Collection, Basis: "unavailable"}
		from, until := start, end
		if spec.Start != nil {
			from = *spec.Start
		}
		if spec.End != nil {
			until = *spec.End
		}
		if lookup != nil && !spec.Selection.RelatedCollections && len(spec.Selection.AllowedBaselines) == 0 && spec.Selection.ProcessingBaseline == "" && spec.Selection.ProcessingVersion == "" {
			profile := lookup.lookup[spec.Collection]
			rate := profile.bands[spec.Selection.Band]
			if rate.meanBytes > 0 {
				files := rate.fileCount(from.UTC(), until.UTC(), spec.Selection, profile.schedule)
				if files >= 0 {
					if size := capacityBytes(files * rate.meanBytes); size != nil {
						item.Bytes, item.Basis = size, rate.basis
					}
				}
			}
		}
		result = append(result, item)
	}
	return result
}

func (s *Store) EstimateReservedCapacity(product string, known, unknown int64) (*int64, int64) {
	if unknown == 0 {
		return &known, 0
	}
	if lookup := s.capacityProfiles.Load(); lookup != nil {
		if mean := lookup.lookup[product].bands[0].meanBytes; mean > 0 {
			if size := capacityBytes(float64(known) + float64(unknown)*mean); size != nil {
				return size, 0
			}
		}
	}
	if known > 0 {
		return &known, unknown
	}
	return nil, unknown
}

func capacityBytes(value float64) *int64 {
	if value < 0 || value >= math.MaxInt64 || math.IsNaN(value) {
		return nil
	}
	bytes := int64(math.Round(value))
	return &bytes
}

func (r capacityRates) fileCount(start, end time.Time, selection downloadfilter.Selection, profile producttime.Profile) float64 {
	if !end.After(start) {
		return 0
	}
	if len(selection.GranuleIDs) > 0 {
		if r.filesPerGranule <= 0 {
			return -1
		}
		return float64(len(selection.GranuleIDs)) * r.filesPerGranule
	}

	days := float64(end.Unix()-start.Unix()) / 86400
	switch profile.Kind {
	case "monthly":
		days = float64((end.Year()-start.Year())*12 + int(end.Month()-start.Month()))
	case "annual":
		days = float64(end.Year() - start.Year())
	case "composite":
		days /= float64(profile.Days)
	}
	if profile.IsPeriod() {
		if r.filesPerDay > 0 {
			return math.Max(1, days) * r.filesPerDay
		}
		if r.filesPerGranule > 0 {
			return math.Max(1, days) * r.filesPerGranule
		}
	}
	if profile.Kind == "scan" || len(selection.Scenes) > 0 || len(selection.Times) > 0 {
		return r.scanFileCount(start, end, selection, profile)
	}
	if r.filesPerDay <= 0 {
		return -1
	}
	if files := days * r.filesPerDay; days >= 1 || files >= 1 {
		return files
	}
	return 1 // The file being observed at that time.
}

// Use a sampled clock distribution for recurring selections; whole days use
// one computation regardless of the number of years in the request.
func (r capacityRates) scanFileCount(start, end time.Time, selection downloadfilter.Selection, profile producttime.Profile) float64 {
	cadence := profile.CadenceMinutes
	var total int
	for _, count := range r.minutes {
		total += count
	}
	filesPerDay := r.filesPerDay
	if filesPerDay == 0 && cadence > 0 {
		filesPerDay = r.filesPerGranule * float64(1440/cadence)
	}
	if filesPerDay == 0 {
		return -1
	}
	clockFiles := func(minute int, selected bool) float64 {
		if total > 0 {
			if count := r.minutes[minute]; count > 0 || !selected {
				return float64(count) * filesPerDay / float64(total)
			}
		}
		step := cadence
		if selected && profile.SelectionMinutes > 0 {
			step = profile.SelectionMinutes
		}
		if step <= 0 {
			return filesPerDay / 1440
		}
		if minute%step == 0 {
			return filesPerDay / float64(1440/step)
		}
		return 0
	}
	inDay := func(day time.Time, clocks []string, bounded bool) float64 {
		if len(clocks) == 0 && !bounded {
			return filesPerDay
		}
		within := func(second int) bool {
			at := day.Add(time.Duration(second) * time.Second)
			return !at.Before(start) && at.Before(end)
		}
		var count float64
		if len(clocks) == 0 {
			for minute := 0; minute < 1440; minute++ {
				if within(minute * 60) {
					count += clockFiles(minute, false)
				}
			}
			return count
		}
		// Each selected clock is already normalized and validated. Count
		// exact-second selections alongside ordinary HH:MM selections.
		for _, clock := range clocks {
			format := "15:04"
			if len(clock) == 8 {
				format = "15:04:05"
			}
			at, err := time.Parse(format, clock)
			if err != nil {
				continue
			}
			minute := at.Hour()*60 + at.Minute()
			if !bounded || within(minute*60+at.Second()) {
				count += clockFiles(minute, true)
			}
		}
		return math.Min(count, filesPerDay)
	}
	if len(selection.Scenes) > 0 {
		var count float64
		for day, clocks := range selection.Scenes {
			date, _ := time.Parse(time.DateOnly, day)
			count += inDay(date, clocks, true)
		}
		return count
	}
	first, last := dayFloor(start), dayFloor(end)
	if first.Equal(last) {
		return inDay(first, selection.Times, true)
	}
	daysBetween := (last.Unix()-first.Unix())/86400 - 1
	return inDay(first, selection.Times, true) + float64(daysBetween)*inDay(first, selection.Times, false) +
		inDay(last, selection.Times, true)
}
