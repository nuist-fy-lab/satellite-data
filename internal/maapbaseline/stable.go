package maapbaseline

import (
	_ "embed"
	"encoding/json"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

// The official feed never writes this file. A human review covers the
// individual product, the observation-date boundaries and every named code.
//
//go:embed stable.json
var policyJSON []byte

type Policy struct {
	ReviewedOn string `json:"reviewed_on"`
	Reason     string `json:"reason"`
	// Evidence is "weak" when no quantitative validation or complete quality
	// statement backs the review. Empty means it is well supported.
	Evidence string                 `json:"evidence,omitempty"`
	Periods  model.BaselineSchedule `json:"periods"`
}

var policies = func() map[string]Policy {
	var data map[string]Policy
	if err := json.Unmarshal(policyJSON, &data); err != nil {
		panic(err)
	}
	for product, p := range data {
		if !productCode.MatchString(product) || len(p.Periods) == 0 || p.Reason == "" ||
			(p.Evidence != "" && p.Evidence != "weak") {
			panic("invalid MAAP policy: " + product)
		}
		if p.ReviewedOn != "" {
			if _, err := time.Parse(time.DateOnly, p.ReviewedOn); err != nil {
				panic(err)
			}
		}
		var previous string
		for _, period := range p.Periods {
			if _, err := time.Parse(time.DateOnly, period.From); err != nil || period.From <= previous || !baselineCode.MatchString(period.Code) {
				panic("invalid MAAP period: " + product)
			}
			previous = period.From
		}
	}
	return data
}()

func Recommendation(product string) Policy { return policies[product] }

// Catalog keeps the approved rationale available even when the live chart
// cannot be fetched. Do not publish draft policies in the download picker.
type Catalog struct {
	Products        map[string][]Revision `json:"products"`
	History         map[string][]Period   `json:"history,omitempty"`
	CheckedAt       *time.Time            `json:"checked_at,omitempty"`
	Stale           bool                  `json:"stale"`
	Recommendations map[string]Policy     `json:"recommendations"`
}

func (f *Feed) Catalog() Catalog {
	c := Catalog{Products: fallback, Stale: true, Recommendations: make(map[string]Policy)}
	if snap := f.Snapshot(); snap != nil {
		c.Products, c.History, c.CheckedAt, c.Stale = snap.Products, snap.History, &snap.CheckedAt, snap.Stale
	}
	for product, policy := range policies {
		if policy.ReviewedOn != "" {
			c.Recommendations[product] = policy
		}
	}
	return c
}
