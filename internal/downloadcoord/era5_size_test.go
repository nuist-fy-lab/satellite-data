package downloadcoord

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

type estimatingCDS struct {
	fakeCDS
	estimate  copernicus.Estimate
	err       error
	estimates int
}

func (f *estimatingCDS) Process(context.Context, string) (copernicus.Process, error) {
	inputs := map[string]json.RawMessage{}
	for _, key := range []string{"variable", "pressure_level", "year", "month", "day", "time", "product_type", "area", "data_format", "download_format"} {
		inputs[key] = json.RawMessage(`{}`)
	}
	return copernicus.Process{ID: "reanalysis-era5-pressure-levels", Inputs: inputs}, nil
}

func (f *estimatingCDS) EstimateERA5(context.Context, copernicus.Submission) (copernicus.Estimate, error) {
	f.estimates++
	return f.estimate, f.err
}

func pressureOrder(t *testing.T, months int) (*state.Store, state.DownloadRequest) {
	t.Helper()
	s, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	start := time.Date(2025, 9, 1, 0, 0, 0, 0, time.UTC)
	order, err := s.EnqueueERA5Order(t.Context(), era5daily.PressureCollection, start, start.AddDate(0, months, 0), map[string]json.RawMessage{
		era5daily.Mode: json.RawMessage(`true`), "variable": json.RawMessage(`["geopotential","temperature"]`), "pressure_level": json.RawMessage(`["500","850"]`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ClaimERA5DailyRequest(t.Context(), era5daily.PressureCollection); err != nil || !ok {
		t.Fatal(ok, err)
	}
	return s, order
}

func reservePressure(t *testing.T, s *state.Store, order state.DownloadRequest, batch era5daily.Batch) state.ERA5Batch {
	t.Helper()
	part := state.OnDemandPart{Start: order.Start, End: order.End, Stage: "pending", Submission: copernicus.Submission{
		CollectionID: order.CollectionID, Inputs: era5CDSInputs(batch)}}
	if ok, err := s.ReserveERA5Batch(t.Context(), order, part); err != nil || !ok {
		t.Fatal(ok, err)
	}
	b, ok, err := s.ClaimERA5Batch(t.Context(), "submit")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	return b
}

func pressureBatch(variables, levels int) era5daily.Batch {
	b := era5daily.Batch{Levels: era5daily.PressureLevels[:levels]}
	for _, v := range era5daily.Variables {
		if v.Pressure && len(b.Variables) < variables {
			b.Variables = append(b.Variables, v)
		}
	}
	b.Variable = b.Variables[0]
	for hour := range 24 {
		b.Hours = append(b.Hours, hour)
	}
	return b
}

func TestERA5FieldLimitGrowsOnlyOnOfficialEvidence(t *testing.T) {
	s, _ := pressureOrder(t, 1)
	pick := pressureBatch(1, 21)
	selection := era5daily.Selection{Variables: pick.Variables, Hours: pick.Hours, Levels: pick.Levels}
	month := time.Date(2025, 10, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		cds  estimatingCDS
		want int
	}{
		{"no estimate", estimatingCDS{err: errors.New("unavailable")}, era5daily.AcceptedFields},
		{"fields", estimatingCDS{estimate: copernicus.Estimate{Cost: 15624, Limit: 60000}}, 60000},
		{"other scale", estimatingCDS{estimate: copernicus.Estimate{Cost: 100, Limit: 600}}, 93744},
		{"documented ceiling", estimatingCDS{estimate: copernicus.Estimate{Cost: 1, Limit: 1000}}, copernicus.ERA5FieldLimit},
		{"below an accepted size", estimatingCDS{estimate: copernicus.Estimate{Cost: 100, Limit: 1}}, era5daily.AcceptedFields},
	} {
		c := Coordinator{store: s, onDemand: &tc.cds}
		for range 2 {
			if got, err := c.era5FieldLimit(t.Context(), era5daily.PressureCollection, selection, month); err != nil || got != tc.want {
				t.Fatalf("%s: %d %v", tc.name, got, err)
			}
		}
		if tc.cds.estimates != 1 {
			t.Fatalf("%s: estimated %d times", tc.name, tc.cds.estimates)
		}
	}
	plain := Coordinator{store: s, onDemand: &fakeCDS{}}
	if got, err := plain.era5FieldLimit(t.Context(), era5daily.PressureCollection, selection, month); err != nil || got != era5daily.AcceptedFields {
		t.Fatal(got, err)
	}
}

func TestOversizedERA5RequestIsSplitWithoutSubmission(t *testing.T) {
	s, order := pressureOrder(t, 1)
	batch := reservePressure(t, s, order, pressureBatch(8, 19))
	transfers, _, _ := fakeTransferClient(t)
	cds := &estimatingCDS{estimate: copernicus.Estimate{Cost: 109440, Limit: 60000}}
	c := Coordinator{store: s, downloader: transfers, onDemand: cds}
	if _, err := c.submitERA5Batch(t.Context(), &batch); err != nil || batch.Stage != "pending" || len(cds.submissions) != 0 {
		t.Fatal(batch.Stage, len(cds.submissions), err)
	}
	if err := s.UpdateERA5Batch(t.Context(), batch, 0); err != nil {
		t.Fatal(err)
	}
	half, ok, err := s.ClaimERA5Batch(t.Context(), "submit")
	if err != nil || !ok || half.Fields() != 4*19*24*30 {
		t.Fatal(half.Fields(), ok, err)
	}
	// This size is known to work, so CDS is not asked again.
	if _, err := c.submitERA5Batch(t.Context(), &half); err != nil || half.Stage != "submitted" || len(cds.submissions) != 1 || cds.estimates != 1 {
		t.Fatal(half.Stage, len(cds.submissions), cds.estimates, err)
	}
	if sizes, err := s.ERA5RequestSizes(t.Context(), order.CollectionID); err != nil || sizes.Rejected != 0 {
		t.Fatal(sizes, err)
	}
}

func TestRejectedERA5SizeIsNotSentAgain(t *testing.T) {
	s, order := pressureOrder(t, 1)
	batch := reservePressure(t, s, order, pressureBatch(8, 19))
	transfers, _, _ := fakeTransferClient(t)
	cds := &estimatingCDS{estimate: copernicus.Estimate{Cost: 1, Limit: 2}}
	cds.submitError = &copernicus.HTTPError{Status: http.StatusForbidden, RequestTooLarge: true}
	c := Coordinator{store: s, downloader: transfers, onDemand: cds}
	if _, err := c.submitERA5Batch(t.Context(), &batch); err != nil || batch.Stage != "pending" || len(cds.submissions) != 1 {
		t.Fatal(batch.Stage, len(cds.submissions), err)
	}
	const rejected = 8 * 19 * 24 * 30
	if sizes, err := s.ERA5RequestSizes(t.Context(), order.CollectionID); err != nil || sizes.Rejected != rejected {
		t.Fatal(sizes, err)
	}
	same := batch
	same.Submission.Inputs = era5CDSInputs(pressureBatch(8, 19))
	if tooLarge, err := c.era5TooLarge(t.Context(), &same); err != nil || !tooLarge {
		t.Fatal("the rejected size could be sent again", err)
	}
	// The estimate was wrong, so planning returns to the accepted size.
	pick := pressureBatch(1, 21)
	limit, err := c.era5FieldLimit(t.Context(), order.CollectionID, era5daily.Selection{Variables: pick.Variables, Hours: pick.Hours, Levels: pick.Levels}, order.Start)
	if err != nil || limit >= rejected {
		t.Fatal(limit, err)
	}
}

func TestMultiMonthERA5BatchIsOneRequest(t *testing.T) {
	s, order := pressureOrder(t, 4)
	batch := reservePressure(t, s, order, pressureBatch(1, 2))
	transfers, _, _ := fakeTransferClient(t)
	cds := &estimatingCDS{}
	c := Coordinator{store: s, downloader: transfers, onDemand: cds}
	if _, err := c.submitERA5Batch(t.Context(), &batch); err != nil || batch.Stage != "submitted" || !batch.End.Equal(order.End) || len(cds.submissions) != 1 {
		t.Fatal(batch, err)
	}
	if got := string(cds.submissions[0].Inputs["month"]); got != `["09","10","11","12"]` {
		t.Fatal(got)
	}
	if err := s.UpdateERA5Batch(t.Context(), batch, 0); err != nil {
		t.Fatal(err)
	}
	parts, err := s.ERA5OrderBatches(t.Context(), order)
	if err != nil || len(parts) != 1 || !parts[0].End.Equal(order.End) {
		t.Fatal(parts, err)
	}
}
