package maapbaseline

import (
	"slices"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

func TestObservationPlans(t *testing.T) {
	from := time.Date(2025, 11, 17, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 0, 4)
	codes := []string{"BA", "BC", "BD"}
	revs := fallback["ACM_CAP_2B"]
	days := map[string]*Day{
		"2025-11-17": {Known: true, Observations: map[string][]string{"a": {"BA"}}},
		"2025-11-18": {Known: true, Observations: map[string][]string{"a": {"BA", "BC"}, "b": {"BA"}}},
		"2025-11-19": {Known: true},
	}
	latest := Plan("latest", codes, revs, days, from, to, Policy{})
	if len(latest.Segments) != 4 || !slices.Equal(latest.Segments[1].Baselines, []string{"BA", "BC"}) || !latest.Segments[3].Unknown || !slices.Equal(latest.Segments[3].Baselines, []string{"BC"}) {
		t.Fatalf("latest %+v", latest)
	}
	fixed := Plan("uniform", codes[:2], revs, days, from, to, Policy{})
	if len(fixed.Segments) != 4 || !slices.Equal(fixed.Segments[1].Missing, []string{"BC"}) || len(fixed.Segments[2].Missing) != 2 || len(fixed.Segments[3].Missing) != 0 {
		t.Fatalf("uniform %+v", fixed)
	}
	policy := Policy{Periods: model.BaselineSchedule{{From: "2025-11-17", Code: "BA"}, {From: "2025-11-18", Code: "BC"}}}
	if !Plan("stable", codes, revs, days, from, to, policy).Blocked {
		t.Fatal("draft selectable")
	}
	policy.ReviewedOn = "2026-12-27"
	stable := Plan("stable", codes, revs, days, from, to, policy)
	if stable.Blocked || !stable.RequiresChoice || len(stable.Segments) != 4 || !slices.Equal(stable.Segments[1].Baselines, []string{"BC"}) || !slices.Equal(stable.Segments[1].Missing, []string{"BC"}) {
		t.Fatalf("stable %+v", stable)
	}
	withdrawn := Plan("stable", []string{"BA", "BD"}, revs, days, from.AddDate(0, 0, 1), to, policy)
	if !withdrawn.Blocked || !withdrawn.RequiresChoice {
		t.Fatalf("withdrawn %+v", withdrawn)
	}
}

func TestDailySyncBoundary(t *testing.T) {
	at := time.Date(2026, 12, 27, 3, 15, 0, 0, time.FixedZone("CST", 8*3600))
	if untilSync(at) != 24*time.Hour || untilSync(at.Add(-time.Minute)) != time.Minute {
		t.Fatal("wrong UTC sync time")
	}
}

// A catalog refresh must neither promote a new release nor fill a gap with it.
func TestReviewedRecommendationsSurviveNewOfficialRelease(t *testing.T) {
	for _, product := range []string{"ACM_CAP_2B", "AC__TC__2B", "ATL_CTH_2A", "AM__CTH_2B", "CPR_NOM_1B", "CPR_CLD_2A", "CPR_FMR_2A", "CPR_TC__2A", "AC__CLP_2B",
		"ATL_NOM_1B", "ATL_FM__2A", "ATL_EBD_2A", "ATL_TC__2A", "ATL_ICE_2A", "ATL_ALD_2A", "ATL_CLA_2A",
		"CPR_CD__2A", "CPR_ECO_2A", "CPR_CLP_2A", "MSI_NOM_1B", "MSI_RGR_1C", "MSI_CM__2A", "MSI_COP_2A", "MSI_AOT_2A", "MSI_CLP_2A", "BBR_NOM_1B", "BBR_SNG_1B",
		"ACM_COM_2B", "ACM_CLP_2B", "AM__ACD_2B", "ACM_RT__2B", "ALL_3D__2B", "ALL_DF__2B", "ALL_RAD_2B", "BM__RAD_2B", "BMA_FLX_2B", "AUX_JSG_1D"} {
		t.Run(product, func(t *testing.T) {
			policy := Recommendation(product)
			if policy.ReviewedOn == "" || len(policy.Periods) == 0 {
				t.Fatal("missing review")
			}
			for _, period := range policy.Periods {
				at, err := time.Parse(time.DateOnly, period.From)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.ContainsFunc(fallback[product], func(r Revision) bool { return r.Code == period.Code && r.ValidFrom <= period.From }) {
					t.Fatalf("not in official chart: %+v", period)
				}
				codes := []string{period.Code, "ZZ"}
				days := map[string]*Day{period.From: {Known: true, Observations: map[string][]string{"a": codes}}}
				p := Plan("stable", codes, nil, days, at, at.Add(time.Hour), policy)
				if p.Blocked || p.RequiresChoice || len(p.Segments) != 1 || !slices.Equal(p.Segments[0].Baselines, []string{period.Code}) {
					t.Fatalf("unexpected recommendation: %+v", p)
				}
				days[period.From].Observations["a"] = []string{"ZZ"}
				p = Plan("stable", codes, nil, days, at, at.Add(time.Hour), policy)
				if !p.Blocked || !slices.Equal(p.Segments[0].Missing, []string{period.Code}) {
					t.Fatalf("unexpected substitution: %+v", p)
				}
			}
		})
	}
}
