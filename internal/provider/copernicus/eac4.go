package copernicus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

type levelConstraint struct {
	Variables []string `json:"variable"`
	Pressure  []string `json:"pressure_level"`
	Model     []string `json:"model_level"`
}

func (c levelConstraint) levels() (string, []string) {
	if len(c.Pressure) > 0 {
		return "pressure_level", c.Pressure
	}
	if len(c.Model) > 0 {
		return "model_level", c.Model
	}
	return "single", nil
}

func (p *Provider) loadEAC4Constraints(ctx context.Context, process *Process) error {
	var collection catalogCollection
	if err := p.request(ctx, http.MethodGet, p.base+"/catalogue/v1/collections/"+EAC4, nil, "", &collection); err != nil {
		return err
	}
	if collection.ID != EAC4 {
		return errors.New("ADS catalogue returned an invalid EAC4 collection")
	}
	for _, link := range collection.Links {
		if link.Rel != "constraints" {
			continue
		}
		u, err := url.Parse(link.Href)
		if err != nil || !IsObjectStoreURL(u) || !strings.HasSuffix(u.Path, ".json") {
			return errors.New("ADS returned an invalid EAC4 constraints URL")
		}
		if err := p.request(ctx, http.MethodGet, u.String(), nil, "", &process.constraints); err != nil {
			return err
		}
		break
	}
	process.VariablesByLevel = make(map[string][]string)
	for _, row := range process.constraints {
		key, _ := row.levels()
		process.VariablesByLevel[key] = append(process.VariablesByLevel[key], row.Variables...)
	}
	for key, values := range process.VariablesByLevel {
		slices.Sort(values)
		process.VariablesByLevel[key] = slices.Compact(values)
	}
	if len(process.VariablesByLevel["single"]) == 0 || len(process.VariablesByLevel["pressure_level"]) == 0 || len(process.VariablesByLevel["model_level"]) == 0 {
		return errors.New("ADS returned incomplete EAC4 constraints")
	}
	return nil
}

// ADS publishes date ranges in its download form and API examples. The
// processing API's schema currently omits this supported input.
var adsDateField = json.RawMessage(`{"title":"Date range","schema":{"type":"array","items":{"type":"string"}}}`)

func validateEAC4Variables(process Process, variables, pressure, model []string) error {
	key, levels := "single", []string(nil)
	if len(pressure) > 0 {
		key, levels = "pressure_level", pressure
	} else if len(model) > 0 {
		key, levels = "model_level", model
	}
	for _, variable := range variables {
		if !slices.Contains(process.VariablesByLevel[key], variable) {
			return fmt.Errorf("%w: CAMS variables must match the selected vertical coordinate", ErrInvalidRequest)
		}
		for _, level := range levels {
			if !slices.ContainsFunc(process.constraints, func(row levelConstraint) bool {
				rowKey, rowLevels := row.levels()
				return rowKey == key && slices.Contains(rowLevels, level) && slices.Contains(row.Variables, variable)
			}) {
				return fmt.Errorf("%w: a CAMS variable is unavailable at a selected level", ErrInvalidRequest)
			}
		}
	}
	return nil
}
