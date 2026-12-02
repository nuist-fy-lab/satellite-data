package viirs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

const cloudPropertiesCollection = "C1643492740-LAADS"
const cloudPropertiesPath = "/allData/5111/CLDPROP_L2_VIIRS_SNPP/"

var cloudFile = regexp.MustCompile(`^(CLDPROP_L2_VIIRS_SNPP\.A([0-9]{4})([0-9]{3})\.[0-9]{4}\.011)\.[0-9]{13}\.nc$`)

type archiveFile struct {
	Name         string
	Size         int64
	ResourceType string
	Status       string
}

// CMR can retain an obsolete production timestamp after LAADS replaces a swath.
func (p *Provider) cloudDay(ctx context.Context, day string) (map[string]archiveFile, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://ladsweb.modaps.eosdis.nasa.gov/api/v2/content/details"+cloudPropertiesPath+day, nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("LAADS cloud properties %s: HTTP %d", day, resp.StatusCode)
	}
	var listing struct {
		Content []archiveFile
		Count   *int `json:"file_count"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&listing); err != nil {
		return nil, err
	}
	if listing.Count == nil || *listing.Count != len(listing.Content) {
		return nil, fmt.Errorf("incomplete LAADS cloud properties directory for %s", day)
	}
	files := make(map[string]archiveFile)
	for _, f := range listing.Content {
		m := cloudFile.FindStringSubmatch(f.Name)
		if m != nil && m[2]+"/"+m[3] == day && f.ResourceType == "File" && f.Status == "Online" && f.Size > 0 && f.Name > files[m[1]].Name {
			files[m[1]] = f
		}
	}
	return files, nil
}

func (p *Provider) currentCloudProperties(ctx context.Context, granules []model.Granule) ([]model.Granule, error) {
	days := make(map[string]map[string]archiveFile)
	groups := make(map[string][]model.Granule)
	result := make([]model.Granule, 0, len(granules))
	for _, g := range granules {
		m := cloudFile.FindStringSubmatch(g.Assets[0].Name)
		if m == nil {
			result = append(result, g)
			continue
		}
		day := m[2] + "/" + m[3]
		if days[day] == nil {
			files, err := p.cloudDay(ctx, day)
			if err != nil {
				return nil, err
			}
			days[day] = files
		}
		f, ok := days[day][m[1]]
		if !ok {
			// No confirmed replacement. Keep the original observation and its identity.
			result = append(result, g)
			continue
		}
		groups[f.Name] = append(groups[f.Name], g)
	}
	for name, records := range groups {
		g := records[0]
		aliases := make([]string, 0, len(records)+1)
		archiveID := "viirs:laads:" + name
		aliases = append(aliases, archiveID)
		for _, r := range records {
			aliases = append(aliases, r.ID)
			if r.Assets[0].Name == name {
				g = r
			}
		}
		if g.Assets[0].Name != name {
			g.ID = archiveID
			delete(g.Metadata, "concept_id")
			g.Assets[0].ID = strings.TrimPrefix(archiveID, "viirs:")
		}
		sort.Strings(aliases)
		g.Metadata["granule_aliases"] = strings.Join(aliases, " ")
		m := cloudFile.FindStringSubmatch(name)
		day := m[2] + "/" + m[3]
		g.Assets[0].Name = name
		g.Assets[0].Size = days[day][m[1]].Size
		g.Assets[0].URL = "https://ladsweb.modaps.eosdis.nasa.gov/archive" + cloudPropertiesPath + day + "/" + name
		result = append(result, g)
	}
	return result, nil
}
