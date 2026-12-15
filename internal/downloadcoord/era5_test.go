package downloadcoord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/downloader"
	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

type fakeCDS struct {
	submissions []copernicus.Submission
	submitError error
}

type cancellingCDS struct {
	fakeCDS
	status    string
	cancelled bool
}

func (f *cancellingCDS) Job(context.Context, string, string) (copernicus.Job, error) {
	return copernicus.Job{ID: "old", Status: f.status}, nil
}

func (f *cancellingCDS) CancelERA5Job(context.Context, string) (copernicus.Job, error) {
	f.cancelled = true
	return copernicus.Job{ID: "old", Status: "dismissed"}, f.submitError
}

func TestCancelERA5Batch(t *testing.T) {
	for _, tc := range []struct {
		status, stage string
		cancel, fail  bool
	}{
		{"accepted", "cds_wait", true, false}, {"successful", "result_ready", false, false},
		{"running", "cancel_requested", true, true}, {"rejected", "cds_wait", false, false},
	} {
		source := &cancellingCDS{status: tc.status}
		if tc.fail {
			source.submitError = errors.New("unconfirmed")
		}
		c := Coordinator{onDemand: source}
		var b state.ERA5Batch
		b.Order.SourceID = copernicus.ERA5
		b.Stage, b.JobID = "cancel_requested", "old"
		b.Submission.Inputs = map[string]json.RawMessage{"day": json.RawMessage(`["01"]`)}
		_, err := c.cancelERA5Batch(t.Context(), &b)
		if (err != nil) != tc.fail || b.Stage != tc.stage || source.cancelled != tc.cancel ||
			(b.JobID == "") != (tc.stage == "cds_wait") || (b.Submission.Inputs["day"] == nil) != (tc.stage == "cds_wait") {
			t.Fatalf("%s: %+v %v", tc.status, b, err)
		}
	}
}

func (f *fakeCDS) Process(_ context.Context, collection string) (copernicus.Process, error) {
	if collection == "cams:"+copernicus.EAC4 {
		return copernicus.Process{
			ID:               copernicus.EAC4,
			Inputs:           map[string]json.RawMessage{"variable": {}, "data_format": {}, "time": {}, "area": {}, "date": {}},
			VariablesByLevel: map[string][]string{"single": {"particulate_matter_2.5um"}},
		}, nil
	}
	inputs := map[string]json.RawMessage{}
	for _, key := range []string{"variable", "year", "month", "day", "time", "product_type", "area", "data_format", "download_format"} {
		inputs[key] = json.RawMessage(`{}`)
	}
	return copernicus.Process{ID: "reanalysis-era5-single-levels", Inputs: inputs}, nil
}
func (f *fakeCDS) Submit(_ context.Context, submission copernicus.Submission) (copernicus.Job, error) {
	f.submissions = append(f.submissions, submission)
	if f.submitError != nil {
		return copernicus.Job{}, f.submitError
	}
	return copernicus.Job{ID: fmt.Sprintf("job-%d", len(f.submissions)), Status: "accepted"}, nil
}
func (*fakeCDS) Job(_ context.Context, _, id string) (copernicus.Job, error) {
	return copernicus.Job{ID: id, Status: "successful"}, nil
}
func (*fakeCDS) Result(_ context.Context, source, id string) (model.Asset, error) {
	return model.Asset{ID: source + ":" + id, Name: "data.nc", Size: 128, MediaType: "application/x-netcdf", URL: "https://object-store.os-api.cci2.ecmwf.int/cache/file?signature=private"}, nil
}

func fakeTransferClient(t *testing.T) (*downloader.Client, *sync.Mutex, *[]downloader.TaskSpec) {
	t.Helper()
	sockDir, err := os.MkdirTemp("/tmp", "sat-era5-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	socket := filepath.Join(sockDir, "downloader.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	mu := &sync.Mutex{}
	specs := []downloader.TaskSpec{}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/providers":
			_ = json.NewEncoder(w).Encode(map[string]any{"providers": []downloader.ProviderStatus{
				{SourceID: "era5", Enabled: true}, {SourceID: "cams", Enabled: true},
			}})
		case "/v1/tasks":
			var spec downloader.TaskSpec
			if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
				t.Error(err)
			}
			if spec.SourceID == "era5" && spec.AuthRef != "cds" {
				t.Error("ERA5 transfer requires the centre CDS authorization reference")
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "provider requires auth_ref cds"})
				return
			}
			specs = append(specs, spec)
			_ = json.NewEncoder(w).Encode(map[string]any{"created": true, "task": downloader.Task{ID: int64(len(specs)), Key: spec.AssetID, Name: spec.Name}})
		case "/v1/tasks/status":
			var body struct {
				IDs []int64 `json:"ids"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			tasks := []downloader.Task{}
			for _, id := range body.IDs {
				tasks = append(tasks, downloader.Task{ID: id, State: "done"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tasks": tasks})
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return downloader.New(socket), mu, &specs
}

func TestOneERA5OrderSchedulesAndArchivesMultiplePartsAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2024, 1, 31, 0, 0, 0, 0, time.UTC)
	const key = "era5:reanalysis-era5-single-levels"
	if err := s.UpsertProducts(t.Context(), "era5", []model.Product{{ProductKey: key, SourceID: "era5", Instrument: "ERA5", Satellite: "ECMWF"}}); err != nil {
		t.Fatal(err)
	}
	order, err := s.EnqueueERA5Order(t.Context(), key, first, first.AddDate(0, 0, 2), map[string]json.RawMessage{"variable": json.RawMessage(`["2m_temperature"]`)})
	if err != nil {
		t.Fatal(err)
	}
	transfers, mu, specs := fakeTransferClient(t)
	cds := &fakeCDS{}
	c, err := New(provider.NewRegistry(copernicus.New(copernicus.ERA5, nil)), s, transfers, cds)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.advanceDiscovery(t.Context(), order); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.RecoverDownloadRequests(t.Context()); err != nil {
		t.Fatal(err)
	}
	c, err = New(provider.NewRegistry(copernicus.New(copernicus.ERA5, nil)), s, transfers, cds)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		order, err = s.DownloadRequest(t.Context(), order.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.advanceDiscovery(t.Context(), order); err != nil {
			t.Fatal(err)
		}
	}
	order, err = s.DownloadRequest(t.Context(), order.ID)
	if err != nil || order.State != "transferring" || order.AssetsQueued != 2 || len(cds.submissions) != 2 {
		t.Fatalf("wrong lifecycle: %+v submissions=%d err=%v", order, len(cds.submissions), err)
	}
	if string(cds.submissions[0].Inputs["day"]) != `["31"]` || string(cds.submissions[1].Inputs["day"]) != `["01"]` {
		t.Fatal("centre did not split the logical date range")
	}
	mu.Lock()
	for _, spec := range *specs {
		if spec.SourceID != "era5" || spec.AuthRef != "cds" || strings.Contains(spec.URL, "signature") || !strings.HasSuffix(spec.URL, "/download") {
			t.Errorf("unsafe transfer specification: %+v", spec)
		}
	}
	mu.Unlock()
	if err := c.refreshRequest(t.Context(), state.DownloadTransferRequest{ID: order.ID, AssetsQueued: order.AssetsQueued}); err != nil {
		t.Fatal(err)
	}
	order, _ = s.DownloadRequest(t.Context(), order.ID)
	if order.State != "done" || order.FilesDone != 2 {
		t.Fatalf("archive completion not reflected: %+v", order)
	}
	second, err := s.EnqueueERA5Order(t.Context(), key, first, first.AddDate(0, 0, 1), map[string]json.RawMessage{"variable": json.RawMessage(`["total_precipitation"]`)})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		second, err = s.DownloadRequest(t.Context(), second.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.advanceDiscovery(t.Context(), second); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*specs) != 3 || (*specs)[0].Name != (*specs)[2].Name || (*specs)[0].RelativeDir == (*specs)[2].RelativeDir {
		t.Fatal("same-day ERA5 selections can overwrite a shared result filename")
	}
}

func TestCAMSOrderResumesAndRecordsTheRequestedSlice(t *testing.T) {
	s, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	const collection = "cams:" + copernicus.EAC4
	product := model.Product{ProductKey: collection, SourceID: "cams", Satellite: "ECMWF", Instrument: "CAMS EAC4", DataType: copernicus.EAC4}
	if err := s.UpsertProducts(ctx, "cams", []model.Product{product}); err != nil {
		t.Fatal(err)
	}
	first := time.Date(2020, 2, 1, 0, 0, 0, 0, time.UTC)
	group, _, err := s.EnqueueDownloadGroup(ctx, "operator", first, first.AddDate(0, 1, 0), []state.GroupProduct{{
		Source: "cams", Provider: "cams", Collection: collection,
		Inputs: map[string]json.RawMessage{"variable": json.RawMessage(`["particulate_matter_2.5um"]`), "area": json.RawMessage(`[26,119,21,124]`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	transfers, mu, specs := fakeTransferClient(t)
	upstream := &fakeCDS{}
	request := group.Downloads[0]
	for range 2 {
		c, err := New(provider.NewRegistry(), s, transfers, upstream)
		if err != nil {
			t.Fatal(err)
		}
		if request, err = s.DownloadRequest(ctx, request.ID); err != nil {
			t.Fatal(err)
		}
		if err := c.advanceDiscovery(ctx, request); err != nil {
			t.Fatal(err)
		}
	}
	order, err := s.DownloadRequest(ctx, request.ID)
	if err != nil || order.State != "transferring" || order.AssetsQueued != 1 || len(upstream.submissions) != 1 {
		t.Fatalf("CAMS order=%+v submissions=%d err=%v", order, len(upstream.submissions), err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*specs) != 1 {
		t.Fatalf("transfer count %d", len(*specs))
	}
	spec := (*specs)[0]
	if spec.AuthRef != "ads" || spec.SourceID != "cams" ||
		spec.URL != "https://"+sourceaccess.ADSHost+"/api/retrieve/v1/jobs/job-1/download" {
		t.Fatalf("wrong ADS transfer: %+v", spec)
	}
	asset, matched, err := s.OnDemandResultEvidence(ctx, 1, "cams", "job-1", collection, spec.Name)
	if err != nil || !matched || asset != spec.AssetID {
		t.Fatalf("missing CAMS result manifest: %s %t %v", asset, matched, err)
	}
}

func TestUncertainERA5SubmissionIsNeverAutomaticallyRepeated(t *testing.T) {
	s, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	order, err := s.EnqueueERA5Order(t.Context(), "era5:reanalysis-era5-single-levels", first, first.AddDate(0, 0, 1), map[string]json.RawMessage{"variable": json.RawMessage(`["2m_temperature"]`)})
	if err != nil {
		t.Fatal(err)
	}
	transfers, _, _ := fakeTransferClient(t)
	cds := &fakeCDS{submitError: copernicus.ErrSubmissionUncertain}
	c, _ := New(provider.NewRegistry(), s, transfers, cds)
	for range 2 {
		if err := c.advanceDiscovery(t.Context(), order); !errors.Is(err, copernicus.ErrSubmissionUncertain) {
			t.Fatalf("expected uncertainty, got %v", err)
		}
	}
	if len(cds.submissions) != 1 {
		t.Fatal("uncertain CDS POST was repeated")
	}
}

func TestDailyERA5RequeuesRejectedRateLimitedSubmission(t *testing.T) {
	s, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	const collection = era5daily.SingleCollection
	inputs := map[string]json.RawMessage{"variable": json.RawMessage(`["2m_temperature"]`), era5daily.Mode: json.RawMessage(`true`)}
	order, err := s.EnqueueERA5Order(ctx, collection, start, start.AddDate(0, 0, 1), inputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ClaimERA5DailyRequest(ctx, collection); err != nil || !ok {
		t.Fatal("claim order", ok, err)
	}
	part := state.OnDemandPart{Start: order.Start, End: order.End, Stage: "pending", Submission: copernicus.Submission{
		CollectionID: collection, Inputs: map[string]json.RawMessage{"day": json.RawMessage(`["01"]`), "data_format": json.RawMessage(`"grib"`)},
	}}
	if ok, err := s.ReserveERA5Batch(ctx, order, part); err != nil || !ok {
		t.Fatal("reserve batch", ok, err)
	}
	batch, ok, err := s.ClaimERA5Batch(ctx, "submit")
	if err != nil || !ok {
		t.Fatal("claim batch", ok, err)
	}
	transfers, _, _ := fakeTransferClient(t)
	cds := &fakeCDS{submitError: &copernicus.HTTPError{Status: http.StatusTooManyRequests}}
	c := Coordinator{store: s, downloader: transfers, onDemand: cds}
	if _, err := c.submitERA5Batch(ctx, &batch); !errors.Is(err, cds.submitError) || batch.Stage != "pending" {
		t.Fatalf("rate limited submission ended in %q: %v", batch.Stage, err)
	}
	if err := s.UpdateERA5Batch(ctx, batch, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ClaimERA5Batch(ctx, "submit"); err != nil || ok {
		t.Fatal("rate limited batch became eligible before backoff elapsed", ok, err)
	}
}

func TestCDSObservationTimes(t *testing.T) {
	var b state.ERA5Batch
	observeCDSTimes(&b, copernicus.Job{Status: "running", Created: "2026-01-01T00:00:00"})
	first := b.RunningAt
	observeCDSTimes(&b, copernicus.Job{Status: "running"})
	if first == "" || first != b.RunningAt || b.SubmittedAt != "2026-01-01T00:00:00Z" {
		t.Fatal(b.ERA5Timing)
	}
	observeCDSTimes(&b, copernicus.Job{Status: "successful", Started: "2026-01-01T08:01:00+08:00", Finished: "2026-01-01T00:02:00Z"})
	if b.RunningAt != "2026-01-01T00:01:00Z" || b.ReadyAt != "2026-01-01T00:02:00Z" {
		t.Fatal(b.ERA5Timing)
	}
	var fast state.ERA5Batch
	observeCDSTimes(&fast, copernicus.Job{Status: "successful"})
	if fast.RunningAt != "" || fast.ReadyAt == "" {
		t.Fatal(fast.ERA5Timing)
	}
}

func TestDailyGRIBBatchRoundTrip(t *testing.T) {
	part := state.OnDemandPart{Stage: "upstream_queued", Submission: copernicus.Submission{Inputs: map[string]json.RawMessage{
		"data_format":    json.RawMessage(`"grib"`),
		"variable":       json.RawMessage(`["specific_humidity","relative_humidity","temperature","u_component_of_wind","v_component_of_wind","vertical_velocity","divergence"]`),
		"pressure_level": json.RawMessage(`["100","200"]`),
		"time":           json.RawMessage(`["02:00"]`),
	}}}
	const collection = "era5:reanalysis-era5-pressure-levels"
	batch, err := era5BatchSelection(collection, part)
	if err != nil {
		t.Fatal(err)
	}
	got := era5CDSInputs(batch)
	for key, want := range part.Submission.Inputs {
		if string(got[key]) != string(want) {
			t.Fatalf("%s: %s", key, got[key])
		}
	}
	part.Stage = "gee_pending"
	if _, err = era5BatchSelection(collection, part); err == nil {
		t.Fatal("accepted multi-variable GEE batch")
	}
}
