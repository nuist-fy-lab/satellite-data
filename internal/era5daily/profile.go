// Package era5daily defines the shared ERA5 daily NetCDF archive.
package era5daily

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"
)

const (
	Mode               = "archive_daily"
	SingleCollection   = "era5:reanalysis-era5-single-levels"
	PressureCollection = "era5:reanalysis-era5-pressure-levels"
)

var Area = [4]float64{90, -180, -90, 179.75}
var legacyArea = [4]float64{60, -180, -60, 179.75}
var PressureLevels = []int{100, 200, 300, 400, 450, 500, 550, 600, 650, 700, 750, 775, 800, 825, 850, 875, 900, 925, 950, 975, 1000}

type Variable struct {
	ID       string `json:"id"`
	Code     string `json:"code"`
	CF       string `json:"cf"`
	Upstream string `json:"upstream"`
	Units    string `json:"units"`
	Label    string `json:"label"`
	Band     string `json:"band"`
	Pressure bool   `json:"pressure"`
}

var Variables = []Variable{
	{"boundary_layer_height", "BLH", "BLH", "blh", "m", "边界层高度", "boundary_layer_height", false},
	{"convective_available_potential_energy", "CAPE", "CAPE", "cape", "J kg**-1", "对流有效位能", "convective_available_potential_energy", false},
	{"convective_inhibition", "CIN", "CIN", "cin", "J kg**-1", "对流抑制能量", "convective_inhibition", false},
	{"k_index", "KIN", "kx", "kx", "K", "K 指数", "k_index", false},
	{"total_column_water_vapour", "TCWV", "TCWV", "tcwv", "kg m**-2", "总水汽含量", "total_column_water_vapour", false},
	{"total_column_water", "TCW", "TCW", "tcw", "kg m**-2", "总水含量", "total_column_water", false},
	{"surface_pressure", "SP", "SP", "sp", "Pa", "地表气压", "surface_pressure", false},
	{"skin_temperature", "SKT", "SKT", "skt", "K", "地表温度", "skin_temperature", false},
	{"2m_dewpoint_temperature", "D2M", "D2M", "d2m", "K", "2 米露点", "dewpoint_temperature_2m", false},
	{"2m_temperature", "T2M", "T2M", "t2m", "K", "2 米气温", "temperature_2m", false},
	{"specific_humidity", "Q", "Q", "q", "kg kg**-1", "比湿", "specific_humidity", true},
	{"relative_humidity", "R", "R", "r", "%", "相对湿度", "relative_humidity", true},
	{"temperature", "T", "T", "t", "K", "温度", "temperature", true},
	{"u_component_of_wind", "U", "U", "u", "m s**-1", "纬向风", "u_component_of_wind", true},
	{"v_component_of_wind", "V", "V", "v", "m s**-1", "经向风", "v_component_of_wind", true},
	{"vertical_velocity", "W", "W", "w", "Pa s**-1", "垂直压力速度", "vertical_velocity", true},
	{"geopotential", "Z", "Z", "z", "m**2 s**-2", "位势", "", true},
	{"divergence", "D", "D", "d", "s**-1", "散度", "divergence", true},
}

type Selection struct {
	Variables []Variable `json:"variables"`
	Hours     []int      `json:"hours"`
	Levels    []int      `json:"levels"`
}

func Enabled(inputs map[string]json.RawMessage) bool { return string(inputs[Mode]) == "true" }

func ForCollection(collection string) (pressure bool, ok bool) {
	return collection == PressureCollection, collection == SingleCollection || collection == PressureCollection
}

func Parse(collection string, inputs map[string]json.RawMessage) (Selection, error) {
	var pick Selection
	pressure, ok := ForCollection(collection)
	if !ok {
		return pick, errors.New("daily archive requires hourly ERA5 single or pressure levels")
	}
	var area []float64
	if raw, ok := inputs["area"]; ok && (json.Unmarshal(raw, &area) != nil || (!slices.Equal(area, Area[:]) && !slices.Equal(area, legacyArea[:]))) {
		return pick, errors.New("daily archive uses the standard global grid")
	}
	var format string
	if raw, ok := inputs["data_format"]; ok && (json.Unmarshal(raw, &format) != nil || format != "netcdf" && format != "grib") {
		return pick, errors.New("daily archive requires GRIB or NetCDF")
	}
	var types []string
	if raw, ok := inputs["product_type"]; ok && (json.Unmarshal(raw, &types) != nil || len(types) != 1 || types[0] != "reanalysis") {
		return pick, errors.New("daily archive requires ERA5 deterministic reanalysis")
	}
	var ids []string
	if json.Unmarshal(inputs["variable"], &ids) != nil || len(ids) == 0 {
		return pick, errors.New("select at least one daily archive variable")
	}
	for _, id := range ids {
		index := slices.IndexFunc(Variables, func(v Variable) bool { return v.ID == id && v.Pressure == pressure })
		if index < 0 {
			return pick, fmt.Errorf("variable %q is outside the daily ERA5 archive profile", id)
		}
		if !slices.Contains(pick.Variables, Variables[index]) {
			pick.Variables = append(pick.Variables, Variables[index])
		}
	}
	var times []string
	if raw, ok := inputs["time"]; ok && (json.Unmarshal(raw, &times) != nil || len(times) == 0) {
		return pick, errors.New("select at least one UTC hour")
	}
	for _, value := range times {
		t, err := time.Parse("15:04", value)
		if err != nil || t.Minute() != 0 || t.Format("15:04") != value {
			return pick, errors.New("daily archive requires whole UTC hours")
		}
		pick.Hours = append(pick.Hours, t.Hour())
	}
	if len(pick.Hours) == 0 {
		for hour := range 24 {
			pick.Hours = append(pick.Hours, hour)
		}
	}
	slices.Sort(pick.Hours)
	pick.Hours = slices.Compact(pick.Hours)
	if pressure {
		var levels []string
		if json.Unmarshal(inputs["pressure_level"], &levels) != nil || len(levels) == 0 {
			return pick, errors.New("select pressure levels for the daily archive")
		}
		for _, level := range levels {
			value, _ := strconv.Atoi(level)
			if !slices.Contains(PressureLevels, value) {
				return pick, fmt.Errorf("pressure level %q is outside the daily ERA5 archive profile", level)
			}
			pick.Levels = append(pick.Levels, value)
		}
		slices.Sort(pick.Levels)
		pick.Levels = slices.Compact(pick.Levels)
	} else {
		pick.Levels = []int{0}
	}
	return pick, nil
}
