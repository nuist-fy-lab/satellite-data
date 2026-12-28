package copernicus

import (
	"encoding/json"
	"testing"
	"time"
)

func TestOrderPlansEveryDatasetWithoutClientScheduling(t *testing.T) {
	first := time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)
	for _, dataset := range datasets[ERA5] {
		t.Run(dataset.id, func(t *testing.T) {
			inputs := map[string]json.RawMessage{}
			for _, key := range []string{"variable", "year", "month", "day", "time", "pressure_level", "product_type", "area", "data_format", "download_format"} {
				inputs[key] = json.RawMessage(`{"schema":{"type":"array"}}`)
			}
			if dataset.id == "reanalysis-era5-land" {
				inputs["year"] = json.RawMessage(`{"schema":{"type":"string"}}`)
				inputs["month"] = inputs["year"]
			}
			base := map[string]json.RawMessage{"variable": json.RawMessage(`["temperature"]`), "area": json.RawMessage(`[26,119,21,124]`)}
			if dataset.level == "pressure-levels" {
				base["pressure_level"] = json.RawMessage(`["850"]`)
			}
			part, next, err := PlanOrderPart(ERA5, "era5:"+dataset.id, first, first.AddDate(0, 2, 0), base, Process{ID: dataset.id, Inputs: inputs})
			if err != nil {
				t.Fatal(err)
			}
			if part.CollectionID != "era5:"+dataset.id || string(part.Inputs["data_format"]) != `"netcdf"` {
				t.Fatalf("bad plan: %+v", part)
			}
			if dataset.cadence == "monthly" {
				if !next.Equal(first.AddDate(0, 1, 0)) || part.Inputs["day"] != nil {
					t.Fatal("monthly plan created daily dates")
				}
			} else if !next.Equal(first.AddDate(0, 1, 0)) {
				t.Fatal("small hourly request should cover the month")
			}
			if dataset.id == "reanalysis-era5-land" && string(part.Inputs["year"]) != `"2024"` {
				t.Fatal("ERA5-Land scalar year schema ignored")
			}
		})
	}
}

func TestOrderRejectsSecretAndAmbiguousDateInputs(t *testing.T) {
	first := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, inputs := range []map[string]json.RawMessage{
		{"variable": json.RawMessage(`["2m_temperature"]`), "token": json.RawMessage(`"fixture"`)},
		{"variable": json.RawMessage(`["2m_temperature"]`), "year": json.RawMessage(`["2024"]`)},
		{"variable": json.RawMessage(`["2m_temperature"]`), "area": json.RawMessage(`[10,110,20,100]`)},
		{"variable": json.RawMessage(`[]`)},
	} {
		if err := ValidateOrder(ERA5, "era5:reanalysis-era5-single-levels", first, first.AddDate(0, 0, 1), inputs); err == nil {
			t.Fatal("accepted invalid order inputs")
		}
	}
}

func TestEAC4ExampleFitsLeapMonthAndUsesADSFormat(t *testing.T) {
	first := time.Date(2020, 2, 1, 0, 0, 0, 0, time.UTC)
	april := first.AddDate(0, 2, 0)
	levels := []string{"1", "2", "3", "5", "7", "10", "20", "30", "50", "70", "100", "150", "200", "250", "300", "400", "500", "600", "700", "800", "850", "900", "925", "950", "1000"}
	surface := []string{"black_carbon_aerosol_optical_depth_550nm", "dust_aerosol_optical_depth_550nm", "organic_matter_aerosol_optical_depth_550nm", "sea_salt_aerosol_optical_depth_550nm", "sulphate_aerosol_optical_depth_550nm", "total_aerosol_optical_depth_550nm", "particulate_matter_1um", "particulate_matter_2.5um", "particulate_matter_10um"}
	pressure := []string{"dust_aerosol_0.03-0.55um_mixing_ratio", "dust_aerosol_0.55-0.9um_mixing_ratio", "dust_aerosol_0.9-20um_mixing_ratio", "sea_salt_aerosol_0.03-0.5um_mixing_ratio", "sea_salt_aerosol_0.5-5um_mixing_ratio", "sea_salt_aerosol_5-20um_mixing_ratio", "hydrophilic_black_carbon_aerosol_mixing_ratio", "hydrophobic_black_carbon_aerosol_mixing_ratio", "hydrophilic_organic_matter_aerosol_mixing_ratio", "hydrophobic_organic_matter_aerosol_mixing_ratio", "sulphate_aerosol_mixing_ratio"}
	process := Process{
		ID: EAC4,
		Inputs: map[string]json.RawMessage{
			"variable": {}, "pressure_level": {}, "date": adsDateField, "time": {}, "area": {},
			"data_format": json.RawMessage(`{"schema":{"type":"string","enum":["grib","netcdf_zip"]}}`),
		},
		VariablesByLevel: map[string][]string{"single": surface, "pressure_level": pressure},
		constraints:      []levelConstraint{{Variables: surface}, {Variables: pressure, Pressure: levels}},
	}
	for _, test := range []struct {
		name      string
		variables []string
		levels    []string
	}{
		{"surface", surface, nil},
		{"pressure", pressure, levels},
		{"mixed", []string{surface[0], pressure[0]}, levels},
	} {
		t.Run(test.name, func(t *testing.T) {
			variables, _ := json.Marshal(test.variables)
			inputs := map[string]json.RawMessage{"variable": variables, "area": json.RawMessage(`[26,119,21,124]`), "data_format": json.RawMessage(`"netcdf"`)}
			if test.levels != nil {
				inputs["pressure_level"], _ = json.Marshal(test.levels)
			}
			part, next, err := PlanOrderPart(CAMS, CAMS+":"+EAC4, first, april, inputs, process)
			if test.name == "mixed" {
				if err == nil {
					t.Fatal("mixed vertical coordinates were planned")
				}
				return
			}
			if err != nil || !next.Equal(first.AddDate(0, 1, 0)) || string(part.Inputs["date"]) != `["2020-02-01/2020-02-29"]` {
				t.Fatalf("leap month plan %#v next=%v err=%v", part, next, err)
			}
			if string(part.Inputs["time"]) != `["00:00","03:00","06:00","09:00","12:00","15:00","18:00","21:00"]` ||
				string(part.Inputs["data_format"]) != `"netcdf_zip"` || part.Inputs["download_format"] != nil || part.Inputs["year"] != nil {
				t.Fatalf("wrong ADS request fields: %v", part.Inputs)
			}
		})
	}
}

func TestERA5HourlyBatchesRespectMonthBoundaries(t *testing.T) {
	proc := Process{Inputs: map[string]json.RawMessage{"variable": {}, "time": {}, "day": {}, "area": {}}}
	base := map[string]json.RawMessage{"variable": json.RawMessage(`["temperature"]`)}
	first := time.Date(2020, 2, 18, 0, 0, 0, 0, time.UTC)
	end := time.Date(2020, 3, 3, 0, 0, 0, 0, time.UTC)
	collection := "era5:reanalysis-era5-single-levels"
	_, next, err := PlanOrderPart(ERA5, collection, first, end, base, proc)
	if err != nil || !next.Equal(time.Date(2020, 3, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("request crossed the calendar month: %s (%v)", next, err)
	}
	base["variable"] = json.RawMessage(`["a","b","c","d","e","f","g","h","i","j"]`)
	_, next, err = PlanOrderPart(ERA5, collection, first, end, base, proc)
	if err != nil || !next.Equal(time.Date(2020, 3, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("global grid split before month end: %s (%v)", next, err)
	}
}

func TestERA5PressureMonthPlanningAndSubmission(t *testing.T) {
	first := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	end := first.AddDate(0, 2, 0)
	collection := "era5:reanalysis-era5-pressure-levels"
	base := map[string]json.RawMessage{
		"variable":       json.RawMessage(`["temperature"]`),
		"data_format":    json.RawMessage(`"grib"`),
		"area":           json.RawMessage(`[90,-180,-90,179.75]`),
		"pressure_level": json.RawMessage(`["100","200","300","400","450","500","550","600","650","700","750","775","800","825","850","875","900","925","950","975","1000"]`),
	}
	proc := Process{Inputs: map[string]json.RawMessage{"variable": {}, "pressure_level": {}, "time": {}, "area": {}, "data_format": {}, "day": json.RawMessage(`{"schema":{"type":"array"}}`)}}
	planned, err := ERA5ArchivePartEnd(collection, first, end, base)
	if err != nil || !planned.Equal(end) {
		t.Fatal(planned, err)
	}
	planned, err = ERA5ArchivePartEnd(collection, first, end.AddDate(0, 0, 1), base)
	if err != nil || !planned.Equal(first.AddDate(0, 1, 0)) {
		t.Fatal("a partial month joined the request", planned, err)
	}
	part, next, err := PlanOrderPart(ERA5, collection, first, planned, base, proc)
	if err != nil || !next.Equal(planned) {
		t.Fatal(next, err)
	}
	for key, count := range map[string]int{"day": 31, "time": 24, "pressure_level": 21} {
		var values []string
		if err := json.Unmarshal(part.Inputs[key], &values); err != nil || len(values) != count {
			t.Fatal(key, values, err)
		}
	}
	base["variable"] = json.RawMessage(`["specific_humidity","relative_humidity","temperature","u_component_of_wind"]`)
	base["pressure_level"] = json.RawMessage(`["100","200","300","400","450","550","600","650","700","750","775","800","825","875","900","925","950","975","1000"]`)
	part, next, err = PlanOrderPart(ERA5, collection, first, planned, base, proc)
	if err != nil || !next.Equal(planned) || string(part.Inputs["variable"]) != string(base["variable"]) {
		t.Fatal(part, next, err)
	}
	proc.Inputs["day"] = json.RawMessage(`{"schema":{"type":"string"}}`)
	_, next, err = PlanOrderPart(ERA5, collection, first, planned, base, proc)
	if err != nil || !next.Equal(first.AddDate(0, 0, 1)) {
		t.Fatal(next, err)
	}
}

func TestERA5ArchiveKeepsWholeMonthsTogether(t *testing.T) {
	const collection = "era5:reanalysis-era5-pressure-levels"
	first := time.Date(2025, 9, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	base := map[string]json.RawMessage{"variable": json.RawMessage(`["geopotential"]`), "pressure_level": json.RawMessage(`["500","850"]`)}
	proc := Process{Inputs: map[string]json.RawMessage{"variable": {}, "pressure_level": {}, "time": {}, "month": {}, "day": {}}}
	part, next, err := PlanERA5Archive(collection, first, end, base, proc)
	if err != nil || !next.Equal(end) {
		t.Fatal(next, err)
	}
	var days []string
	if err := json.Unmarshal(part.Inputs["day"], &days); err != nil || len(days) != 31 || days[0] != "01" || days[30] != "31" {
		t.Fatal(days, err)
	}
	if string(part.Inputs["year"]) != `["2025"]` || string(part.Inputs["month"]) != `["09","10","11","12"]` {
		t.Fatal(string(part.Inputs["year"]), string(part.Inputs["month"]))
	}
	// Ordinary orders keep one month per request.
	if _, next, err = PlanOrderPart(ERA5, collection, first, end, base, proc); err != nil || !next.Equal(first.AddDate(0, 1, 0)) {
		t.Fatal(next, err)
	}
	for _, key := range []string{"month", "day"} {
		single := Process{Inputs: map[string]json.RawMessage{"variable": {}, "pressure_level": {}, "time": {}, "month": {}, "day": {}}}
		single.Inputs[key] = json.RawMessage(`{"schema":{"type":"string"}}`)
		if _, next, err = PlanERA5Archive(collection, first, end, base, single); err != nil || next.After(first.AddDate(0, 1, 0)) {
			t.Fatal(key, next, err)
		}
	}
	for _, tc := range []struct {
		end    time.Time
		months int
	}{{end, 4}, {end.AddDate(0, 1, 0), 0}, {end.AddDate(0, 0, -1), 0}, {first, 0}, {first.AddDate(0, 1, 0), 1}} {
		if got := ERA5WholeMonths(first, tc.end); got != tc.months {
			t.Fatal(tc.end, got)
		}
	}
}
