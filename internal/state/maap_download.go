package state

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nuist-fy-lab/satellite-data/internal/downloadfilter"
	"github.com/nuist-fy-lab/satellite-data/internal/maapbaseline"
)

// Most recent Available Baselines by product at 2026-12-16, from
// https://portal.maap.eo.esa.int/ini/EarthCARE/baseline/ec_baselines.html
// The local official index is archive-range limited and can lag new releases.
var maapTimeline = map[string][]string{
	"ACM_CAP_2B": {"BA", "BC", "BD"},
	"ACM_CLP_2B": {"BA", "BB"},
	"ACM_COM_2B": {"BA", "BC", "BD"},
	"ACM_RT__2B": {"BA", "BC", "BD"},
	"AC__CLP_2B": {"BB", "CA", "CB"},
	"AC__TC__2B": {"BA", "BC", "BD"},
	"ALL_3D__2B": {"BA", "BC", "BD"},
	"ALL_DF__2B": {"BA", "BC", "BD"},
	"ALL_RAD_2B": {"BA", "BB"},
	"AM__ACD_2B": {"BC", "BD", "CA"},
	"AM__CTH_2B": {"BC", "BD", "CA"},
	"ATL_AER_2A": {"BD", "BE", "CA"},
	"ATL_ALD_2A": {"BC", "BD", "CA"},
	"ATL_CLA_2A": {"CB"},
	"ATL_CTH_2A": {"BC", "BD", "CA"},
	"ATL_EBD_2A": {"BD", "BE", "CA"},
	"ATL_FM__2A": {"BD", "BE", "CA"},
	"ATL_ICE_2A": {"BD", "BE", "CA"},
	"ATL_NOM_1B": {"BE", "BF", "CA"},
	"ATL_TC__2A": {"BD", "BE", "CA"},
	"AUX_JSG_1D": {"BA", "BC", "CA"},
	"BBR_NOM_1B": {"BA", "BC", "CA"},
	"BBR_SNG_1B": {"BA", "BC", "CA"},
	"BMA_FLX_2B": {"BD", "BE", "CA"},
	"BM__RAD_2B": {"BC", "BD", "CA"},
	"CPR_APC_2A": {"BC", "BD", "BE"},
	"CPR_CD__2A": {"BC", "BD", "BE"},
	"CPR_CLD_2A": {"BB", "BC", "BD"},
	"CPR_CLP_2A": {"BB", "CA", "CB"},
	"CPR_ECO_2A": {"BA", "CB", "CC"},
	"CPR_FMR_2A": {"BC", "BD", "BE"},
	"CPR_NOM_1B": {"DA", "DB", "EA"},
	"CPR_TC__2A": {"BC", "BD", "BE"},
	"MSI_AOT_2A": {"BA", "BC", "CA"},
	"MSI_CLP_2A": {"BA", "CA"},
	"MSI_CM__2A": {"BC", "BD", "CA"},
	"MSI_COP_2A": {"BC", "BD", "CA"},
	"MSI_NOM_1B": {"BC", "BD", "CA"},
	"MSI_RGR_1C": {"BC", "BD", "CA"},
}

func maapType(key string) string {
	series, product, ok := strings.Cut(key, "_MAAP:")
	if !ok || !strings.HasPrefix(series, "earthcare:") {
		return ""
	}
	return product
}

// Combine all access collections, but never use G-Portal product versions.
// Prefer the live timeline. Supplement the bundled fallback with newer indexed codes.
func (s *Store) MAAPDownloadBaselines(key string) []string {
	typ := maapType(key)
	if typ == "" {
		return nil
	}
	if live := s.MAAPTimeline.Snapshot(); live != nil {
		if revisions, ok := live.Products[typ]; ok {
			codes := make([]string, len(revisions))
			for i, r := range revisions {
				codes[i] = r.Code
			}
			return codes
		}
	}
	codes := slices.Clone(maapTimeline[typ])
	if summary := s.earthcareBaselines.Load(); summary != nil {
		for collection, indexed := range *summary {
			if maapType(collection) == typ {
				for _, code := range indexed {
					// Older releases absent from Available Baselines can be withdrawn.
					if known := maapTimeline[typ]; len(known) == 0 || code > known[len(known)-1] {
						codes = append(codes, code)
					}
				}
			}
		}
	}
	slices.Sort(codes)
	codes = slices.Compact(codes)
	return codes[max(0, len(codes)-maapbaseline.DownloadLimit):]
}

// Pin the window on submission so every discovery chunk uses the same policy.
func (s *Store) DownloadSelection(source, key string, input downloadfilter.Selection) (downloadfilter.Selection, error) {
	sel, err := input.Normalize(source, key)
	sel.AllowedBaselines = nil
	if err != nil || source != "earthcare" || maapType(key) == "" {
		return sel, err
	}
	codes := s.MAAPDownloadBaselines(key)
	if len(codes) == 0 {
		return sel, errors.New("MAAP 产品尚无可确认的处理基线，请先更新官方索引")
	}
	if sel.ProcessingBaseline == "" {
		sel.AllowedBaselines = codes
	} else if !slices.Contains(codes, sel.ProcessingBaseline) {
		return sel, fmt.Errorf("%s 仅允许下载处理基线 %s", maapType(key), strings.Join(codes, "、"))
	}
	return sel, nil
}
