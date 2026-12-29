package earthcare

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/earthcarearchive"
	"github.com/nuist-fy-lab/satellite-data/internal/maapbaseline"
)

// listingFields keeps only what a baseline preview needs. The start time is
// requested because Level 1 item names can differ from it.
const listingFields = "id,properties.start_datetime,-assets,-links,-geometry"

// listingPage holds a full day of every current collection in one response.
const listingPage = "5000"

// MAAPCollections lists the ESA MAAP collection identifiers.
func (p *Provider) MAAPCollections(ctx context.Context) ([]string, error) {
	catalogue, err := p.Collections(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range catalogue {
		if series := c.Metadata["stac_collection"]; c.Metadata["distributor"] == "ESA MAAP" && series != "" {
			out = append(out, series)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// CountMAAP returns how many items of any product touch the interval.
func (p *Provider) CountMAAP(ctx context.Context, collection string, from, until time.Time) (int, error) {
	page, err := p.listingPage(ctx, listingURL(collection, from, until, "1"))
	return page.NumberMatched, err
}

// ListMAAPDay reports the product, start and processing baseline of every item
// that starts on one UTC day.
func (p *Provider) ListMAAPDay(ctx context.Context, collection string, day time.Time) ([]maapbaseline.Item, error) {
	until := day.AddDate(0, 0, 1)
	var out []maapbaseline.Item
	matched, returned, skipped := 0, 0, 0
	for next := listingURL(collection, day, until, listingPage); next != ""; {
		page, err := p.listingPage(ctx, next)
		if err != nil {
			return nil, err
		}
		matched = page.NumberMatched
		returned += len(page.Features)
		for _, f := range page.Features {
			start, ok := propertyTime(f.Properties, "start_datetime")
			channel, code := earthcarearchive.FileEdition(f.ID)
			// ECA_EXBC_<ten character product type>_...
			if !ok || channel != earthcarearchive.MAAP || len(f.ID) < 20 || f.ID[19] != '_' {
				skipped++
				continue
			}
			if !start.Before(day) && start.Before(until) {
				out = append(out, maapbaseline.Item{Product: f.ID[9:19], Observation: maapbaseline.Observation(start, f.ID), Code: code})
			}
		}
		if len(page.Features) == 0 {
			break
		}
		next = nextLink(page.Links)
	}
	if returned != matched {
		return nil, fmt.Errorf("ESA MAAP listed %d of %d items", returned, matched)
	}
	if skipped > 0 {
		slog.Warn("unrecognised ESA MAAP items", "collection", collection, "day", day.Format(time.DateOnly), "items", skipped)
	}
	return out, nil
}

func listingURL(collection string, from, until time.Time, limit string) string {
	return catalogBase + "/search?" + url.Values{
		"collections": {collection},
		"datetime":    {from.UTC().Format(time.RFC3339) + "/" + until.UTC().Format(time.RFC3339)},
		"limit":       {limit},
		"fields":      {listingFields},
	}.Encode()
}

func (p *Provider) listingPage(ctx context.Context, target string) (stacPage, error) {
	var page stacPage
	resp, err := p.getMAAP(ctx, target)
	if err != nil {
		return page, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return page, fmt.Errorf("ESA MAAP listing returned HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		return page, fmt.Errorf("decode ESA MAAP listing: %w", err)
	}
	return page, nil
}
