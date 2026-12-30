package daylist

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/objectstore"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/cloudsat"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/sentinel"
)

const (
	NOAA     = "noaa"
	NASA     = "nasa"
	EUMETSAT = "eumetsat"
	CDSE     = "cdse"
	DPC      = "dpc"
	// MAAP products use the local EarthCARE listing.
	MAAP = "maap"
)

// Archive names the official archive that lists a product by day. It is empty
// for reanalysis, which is generated on request, and for JAXA G-Portal, which
// the site currently has switched off.
func Archive(p model.Product) string {
	switch source := p.SourceID; {
	case strings.HasPrefix(source, "goes"), strings.HasPrefix(source, "himawari"):
		return NOAA
	case source == "modis", source == "viirs", source == "gpm", source == "calipso":
		return NASA
	case source == "mtg", source == "iasi", source == "iasi-ng":
		return EUMETSAT
	case source == "sentinel":
		return CDSE
	case source == "cloudsat":
		return DPC
	case source == "earthcare" && strings.Contains(p.ProductKey, "_MAAP:"):
		return MAAP
	}
	return ""
}

type Lister struct {
	http    *http.Client
	objects *objectstore.Client
	backoff time.Duration
}

func New(client *http.Client) *Lister {
	if client == nil {
		client = &http.Client{Timeout: time.Minute}
	}
	return &Lister{http: client, objects: objectstore.NewClient(client), backoff: 2 * time.Second}
}

// Days lists the days from first to last that hold data.
func (l *Lister) Days(ctx context.Context, p model.Product, first, last int) (Runs, error) {
	var runs Runs
	var err error
	switch Archive(p) {
	case NOAA:
		runs, err = l.noaa(ctx, p, first, last)
	case NASA:
		runs, err = l.nasa(ctx, p, first, last)
	case EUMETSAT:
		runs, err = l.eumetsat(ctx, p, first, last)
	case CDSE:
		runs, err = l.cdse(ctx, p, first, last)
	case DPC:
		runs, err = l.dpc(ctx, p, first, last)
	default:
		err = fmt.Errorf("no day listing for %s", p.ProductKey)
	}
	return runs.Clip(first, last), err
}

// NOAA archives nest days as year/day-of-year or year/month/day.
func (l *Lister) noaa(ctx context.Context, p model.Product, first, last int) (Runs, error) {
	bucket := "noaa-" + p.SourceID
	days := map[int]bool{}
	years, err := l.folders(ctx, bucket, p.OfficialID+"/")
	if err != nil {
		return nil, err
	}
	for _, year := range years {
		// Files written before the satellite clock was set sit in the year 2000.
		if year < 2015 || !overlaps(year, 1, 12, first, last) {
			continue
		}
		prefix := fmt.Sprintf("%s/%04d/", p.OfficialID, year)
		page, err := l.list(ctx, bucket, prefix)
		if err != nil {
			return nil, err
		}
		for _, name := range page {
			n, err := strconv.Atoi(name)
			switch {
			case err != nil:
			case len(name) == 3:
				days[Day(time.Date(year, 1, n, 0, 0, 0, 0, time.UTC))] = true
			case len(name) == 2 && overlaps(year, n, n, first, last):
				inMonth, err := l.folders(ctx, bucket, prefix+name+"/")
				if err != nil {
					return nil, err
				}
				for _, day := range inMonth {
					days[Day(time.Date(year, time.Month(n), day, 0, 0, 0, 0, time.UTC))] = true
				}
			}
		}
	}
	return FromDays(days), nil
}

func (l *Lister) folders(ctx context.Context, bucket, prefix string) ([]int, error) {
	names, err := l.list(ctx, bucket, prefix)
	var out []int
	for _, name := range names {
		if n, err := strconv.Atoi(name); err == nil {
			out = append(out, n)
		}
	}
	return out, err
}

func (l *Lister) list(ctx context.Context, bucket, prefix string) ([]string, error) {
	var out []string
	for token := ""; ; {
		var page objectstore.Page
		if err := l.retry(ctx, func() (err error) {
			page, err = l.objects.ListS3(ctx, bucket, prefix, "/", token)
			return err
		}); err != nil {
			return nil, err
		}
		for _, folder := range page.Prefixes {
			out = append(out, strings.TrimSuffix(strings.TrimPrefix(folder, prefix), "/"))
		}
		if token = page.NextToken; token == "" {
			return out, nil
		}
	}
}

func (l *Lister) nasa(ctx context.Context, p model.Product, first, last int) (Runs, error) {
	query := url.Values{
		"concept_id": {p.Metadata["concept_id"]},
		"start_date": {Date(max(first, Day(time.Date(1978, 1, 1, 0, 0, 0, 0, time.UTC)))).Format(time.RFC3339)},
		"end_date":   {Date(last + 1).Format(time.RFC3339)},
		"interval":   {"day"},
	}
	if query.Get("concept_id") == "" {
		return nil, fmt.Errorf("%s has no CMR concept", p.ProductKey)
	}
	var reply []struct {
		Intervals [][3]int64 `json:"intervals"`
	}
	if err := l.json(ctx, "https://cmr.earthdata.nasa.gov/search/granules/timeline?"+query.Encode(), &reply); err != nil {
		return nil, err
	}
	var ranges [][2]int
	for _, collection := range reply {
		for _, span := range collection.Intervals {
			// The end is exclusive.
			if from, to := int(span[0]/86400), int((span[1]-1)/86400); from <= to {
				ranges = append(ranges, [2]int{from, to})
			}
		}
	}
	return Merge(ranges...), nil
}

func (l *Lister) eumetsat(ctx context.Context, p model.Product, first, last int) (Runs, error) {
	root := "https://api.eumetsat.int/data/browse/1.0.0/collections/" + url.QueryEscape(p.OfficialID) + "/dates"
	children := func(path, rel string) ([]int, error) {
		var reply struct {
			Links []struct {
				Title string `json:"title"`
				Rel   string `json:"rel"`
			} `json:"links"`
		}
		if err := l.json(ctx, root+path+"?format=json", &reply); err != nil {
			return nil, err
		}
		var out []int
		for _, link := range reply.Links {
			if n, err := strconv.Atoi(link.Title); err == nil && link.Rel == rel {
				out = append(out, n)
			}
		}
		return out, nil
	}
	days := map[int]bool{}
	years, err := children("", "collection/year")
	if err != nil {
		return nil, err
	}
	for _, year := range years {
		if !overlaps(year, 1, 12, first, last) {
			continue
		}
		months, err := children(fmt.Sprintf("/%04d", year), "year/month")
		if err != nil {
			return nil, err
		}
		for _, month := range months {
			if !overlaps(year, month, month, first, last) {
				continue
			}
			inMonth, err := children(fmt.Sprintf("/%04d/%02d", year, month), "month/day")
			if err != nil {
				return nil, err
			}
			for _, day := range inMonth {
				days[Day(time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC))] = true
			}
		}
	}
	return FromDays(days), nil
}

type span struct {
	ContentDate struct{ Start, End time.Time }
}

// The Sentinel catalogue has no summary by day. One request asks for the same
// few minutes of every day in a month, which finds most days at once. The days
// still missing are then asked for in full.
func (l *Lister) cdse(ctx context.Context, p model.Product, first, last int) (Runs, error) {
	filter, ok := sentinel.Filter(p.ProductKey)
	if !ok {
		return nil, fmt.Errorf("unknown Sentinel product %s", p.ProductKey)
	}
	search := func(top int, sample string, windows ...string) ([]span, error) {
		query := url.Values{
			"$filter": {filter + sample + " and Online eq true and (" + strings.Join(windows, " or ") + ")"},
			"$select": {"ContentDate"},
			"$top":    {strconv.Itoa(top)},
		}
		if top > 1 {
			query.Set("$orderby", "ContentDate/Start asc")
		}
		var reply struct{ Value []span }
		err := l.json(ctx, "https://catalogue.dataspace.copernicus.eu/odata/v1/Products?"+query.Encode(), &reply)
		return reply.Value, err
	}
	window := func(day int, from, length time.Duration) string {
		at := Date(day).Add(from)
		return "(ContentDate/Start ge " + at.Format("2006-01-02T15:04:05.000Z") + " and ContentDate/Start lt " +
			at.Add(length).Format("2006-01-02T15:04:05.000Z") + ")"
	}
	// Sorting a whole archive to find its first file takes the server more than a
	// minute for some products, so look for the first year holding any file.
	first = max(first, Day(time.Date(2014, 1, 1, 0, 0, 0, 0, time.UTC)))
	for ; first <= last; first += 365 {
		found, err := search(1, "", window(first, 0, time.Duration(min(365, last+1-first))*24*time.Hour))
		if err != nil {
			return nil, err
		}
		if len(found) > 0 {
			break
		}
	}
	days := map[int]bool{}
	mark := func(items []span) {
		for _, item := range items {
			from := Day(item.ContentDate.Start)
			days[from] = true
			// Composites cover several days.
			if item.ContentDate.End.Sub(item.ContentDate.Start) >= 24*time.Hour {
				for day := from + 1; Date(day).Before(item.ContentDate.End); day++ {
					days[day] = true
				}
			}
		}
	}
	type step struct {
		from, length time.Duration
		top          int
		sample       string
	}
	steps := []step{{12 * time.Hour, 10 * time.Minute, 1000, ""}, {12 * time.Hour, 105 * time.Minute, 1000, ""}, {0, 24 * time.Hour, 200, ""}}
	if strings.HasPrefix(p.ProductKey, "sentinel:2:") {
		// Thousands of tiles share a few start times. One 100 km square of every
		// grid zone still passes under the satellites each day.
		steps = []step{{0, 24 * time.Hour, 1000, " and contains(Name,'NA_2')"}, steps[2]}
	}
	for month := first; month <= last; month += 30 {
		for _, step := range steps {
			for at := month; ; {
				var windows []string
				for day := at; day < month+30 && day <= last; day++ {
					if !days[day] {
						windows = append(windows, window(day, step.from, step.length))
					}
				}
				if len(windows) == 0 {
					break
				}
				items, err := search(step.top, step.sample, windows...)
				if err != nil {
					return nil, err
				}
				mark(items)
				if len(items) < step.top {
					break
				}
				at = Day(items[len(items)-1].ContentDate.Start) + 1
			}
		}
	}
	return FromDays(days), nil
}

type threddsFolder struct {
	Name string `xml:"name,attr"`
	Refs []struct {
		Name string `xml:"name,attr"`
	} `xml:"catalogRef"`
	Datasets []threddsFolder `xml:"dataset"`
}

func (t threddsFolder) names() (folders, files []string) {
	for _, ref := range t.Refs {
		folders = append(folders, ref.Name)
	}
	for _, dataset := range t.Datasets {
		inner, leaves := dataset.names()
		folders, files = append(folders, inner...), append(files, leaves...)
	}
	if len(t.Refs)+len(t.Datasets) == 0 {
		files = append(files, t.Name)
	}
	return folders, files
}

func (l *Lister) dpc(ctx context.Context, p model.Product, first, last int) (Runs, error) {
	root := "https://dpc-thredds.cira.colostate.edu/thredds/catalog/cloudsat-data/" + url.PathEscape(p.OfficialID)
	open := func(path string) (folders, files []string, err error) {
		var reply threddsFolder
		err = l.get(ctx, root+path+"/catalog.xml", func(body io.Reader) error { return xml.NewDecoder(body).Decode(&reply) })
		folders, files = reply.names()
		return folders, files, err
	}
	years, _, err := open("")
	if err != nil {
		return nil, err
	}
	// Climatologies come as files per month, season or year. Use the finest.
	for _, period := range []string{"monthly", "seasonal", "annual"} {
		for _, folder := range years {
			if folder != period {
				continue
			}
			_, files, err := open("/" + period)
			if err != nil {
				return nil, err
			}
			var ranges [][2]int
			for _, file := range files {
				if from, to, ok := cloudsat.DerivedPeriod(file, p.OfficialID); ok {
					ranges = append(ranges, [2]int{Day(from), Day(to) - 1})
				}
			}
			return Merge(ranges...), nil
		}
	}
	days := map[int]bool{}
	for _, name := range years {
		year, err := strconv.Atoi(name)
		if err != nil || !overlaps(year, 1, 12, first, last) {
			continue
		}
		inYear, _, err := open("/" + name)
		if err != nil {
			return nil, err
		}
		for _, name := range inYear {
			if n, err := strconv.Atoi(name); err == nil {
				days[Day(time.Date(year, 1, n, 0, 0, 0, 0, time.UTC))] = true
			}
		}
	}
	return FromDays(days), nil
}

// overlaps tells whether some of the months hold days from first to last.
func overlaps(year, from, to, first, last int) bool {
	return Day(time.Date(year, time.Month(to)+1, 1, 0, 0, 0, 0, time.UTC)) > first &&
		Day(time.Date(year, time.Month(from), 1, 0, 0, 0, 0, time.UTC)) <= last
}

func (l *Lister) json(ctx context.Context, endpoint string, into any) error {
	return l.get(ctx, endpoint, func(body io.Reader) error { return json.NewDecoder(body).Decode(into) })
}

var errRejected = errors.New("request rejected")

func (l *Lister) get(ctx context.Context, endpoint string, read func(io.Reader) error) error {
	return l.retry(ctx, func() error {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		response, err := l.http.Do(request)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			err := fmt.Errorf("%s returned HTTP %d", request.URL.Host, response.StatusCode)
			if response.StatusCode < 500 && response.StatusCode != http.StatusTooManyRequests {
				return errors.Join(errRejected, err)
			}
			return err
		}
		return read(io.LimitReader(response.Body, 32<<20))
	})
}

func (l *Lister) retry(ctx context.Context, do func() error) error {
	for attempt := 1; ; attempt++ {
		err := do()
		if err == nil || attempt == 4 || errors.Is(err, errRejected) || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(l.backoff << (2 * (attempt - 1))):
		}
	}
}
