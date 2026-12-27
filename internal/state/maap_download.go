package state

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nuist-fy-lab/satellite-data/internal/downloadfilter"
	"github.com/nuist-fy-lab/satellite-data/internal/maapbaseline"
)

func maapType(key string) string {
	series, product, ok := strings.Cut(key, "_MAAP:")
	if !ok || !strings.HasPrefix(series, "earthcare:") {
		return ""
	}
	return product
}

// Use ESA deployment order, including every available revision. Products not
// covered by the chart (e.g. auxiliary data) depend on the official STAC index.
func (s *Store) maapRevisions(key string, snap *maapbaseline.Snapshot) []maapbaseline.Revision {
	typ := maapType(key)
	if typ == "" {
		return nil
	}
	if revs, ok := snap.Revisions(typ); ok {
		return revs
	}
	var codes []string
	if summary := s.earthcareBaselines.Load(); summary != nil {
		for k, list := range *summary {
			if maapType(k) == typ {
				codes = append(codes, list...)
			}
		}
	}
	slices.Sort(codes)
	var revs []maapbaseline.Revision
	for _, code := range slices.Compact(codes) {
		revs = append(revs, maapbaseline.Revision{Code: code})
	}
	return revs
}

func codesFor(revs []maapbaseline.Revision) []string {
	codes := make([]string, len(revs))
	for i, r := range revs {
		codes[i] = r.Code
	}
	return codes
}

func (s *Store) MAAPDownloadBaselines(key string) []string {
	if maapType(key) == "" {
		return nil
	}
	return codesFor(s.maapRevisions(key, s.MAAPTimeline.Snapshot()))
}

func (s *Store) DownloadSelection(source, key string, input downloadfilter.Selection) (downloadfilter.Selection, error) {
	return selectDownload(source, key, input, s.maapRevisions(key, s.MAAPTimeline.Snapshot()))
}

func selectDownload(source, key string, input downloadfilter.Selection, revs []maapbaseline.Revision) (downloadfilter.Selection, error) {
	sel, err := input.Normalize(source, key)
	sel.AllowedBaselines = nil
	sel.BaselineSchedule = nil
	if err != nil || source != "earthcare" || maapType(key) == "" {
		return sel, err
	}
	codes := codesFor(revs)
	if len(codes) == 0 {
		return sel, errors.New("MAAP 产品尚无可确认的处理基线，请先更新官方索引")
	}
	if sel.ProcessingBaseline != "" {
		sel.BaselineMode = "uniform"
		sel.ProcessingBaselines = []string{sel.ProcessingBaseline}
		sel.ProcessingBaseline = ""
	}
	if sel.BaselineMode == "" {
		sel.BaselineMode = "latest"
	}
	sel.AllowedBaselines = codes
	if sel.BaselineMode == "uniform" {
		for _, code := range sel.ProcessingBaselines {
			if !slices.Contains(codes, code) {
				return sel, fmt.Errorf("%s 仅允许下载处理基线 %s", maapType(key), strings.Join(codes, "、"))
			}
		}
		sel.AllowedBaselines = sel.ProcessingBaselines
	}
	return sel, nil
}
