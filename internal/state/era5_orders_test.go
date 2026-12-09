package state

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
)

func TestERA5DailyOrdersWaitForOverlappingArchiveWriter(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	ctx := t.Context()
	tryOrder := func(collection string, from time.Time, inputs map[string]json.RawMessage) DownloadRequest {
		order, err := s.EnqueueERA5Order(ctx, collection, from, from.AddDate(0, 0, 2), inputs)
		if err != nil {
			t.Fatal(err)
		}
		return order
	}
	inputs := map[string]json.RawMessage{"variable": json.RawMessage(` ["boundary_layer_height"] `), era5daily.Mode: json.RawMessage(`true`)}
	first := tryOrder(era5daily.SingleCollection, start, inputs)
	second := tryOrder(era5daily.SingleCollection, start, inputs)
	pressure := tryOrder(era5daily.PressureCollection, start, map[string]json.RawMessage{
		"variable": json.RawMessage(`["specific_humidity"]`), "pressure_level": json.RawMessage(`["850"]`), era5daily.Mode: json.RawMessage(`true`),
	})
	disjoint := tryOrder(era5daily.SingleCollection, first.End, inputs)
	claim := func(collection string, want int64) {
		t.Helper()
		if order, ok, err := s.ClaimERA5DailyRequest(ctx, collection); err != nil || ok != (want != 0) || order.ID != want {
			t.Fatalf("claim for %s: %d, %v, %v, want %d", collection, order.ID, ok, err, want)
		}
	}
	if _, ok, err := s.ClaimDownloadRequest(ctx, "era5"); err != nil || ok {
		t.Fatalf("ordinary ERA5 worker claimed a daily request: %v, %v", ok, err)
	}
	claim(first.CollectionID, first.ID)
	claim(disjoint.CollectionID, disjoint.ID)
	claim(first.CollectionID, 0)
	claim(pressure.CollectionID, pressure.ID)
	if err := s.PrepareOnDemandPart(ctx, first, copernicus.Submission{CollectionID: first.CollectionID, Inputs: inputs}, first.End); err != nil {
		t.Fatal(err)
	}
	if err := s.SetOnDemandPartStage(ctx, first.ID, "upstream_queued", "blh-job"); err != nil {
		t.Fatal(err)
	}
	if available, err := s.ERA5DailyCDSSlot(ctx, disjoint); err != nil || available {
		t.Fatalf("disjoint period received a second CDS slot for the same collection: %t, %v", available, err)
	}
	if available, err := s.ERA5DailyCDSSlot(ctx, pressure); err != nil || !available {
		t.Fatalf("different collection did not receive a CDS slot: %t, %v", available, err)
	}
	if err := s.PrepareOnDemandPart(ctx, disjoint, copernicus.Submission{CollectionID: disjoint.CollectionID, Inputs: inputs}, disjoint.End); err != nil {
		t.Fatal(err)
	}
	remainder := map[string]json.RawMessage{"variable": inputs["variable"], "time": json.RawMessage(`["06:00","12:00"]`)}
	if err := s.RecordERA5DailyGEERetry(ctx, disjoint, remainder); err != nil {
		t.Fatal(err)
	}
	remainder["time"] = json.RawMessage(`["12:00"]`)
	if err := s.RecordERA5DailyGEERetry(ctx, disjoint, remainder); err != nil {
		t.Fatal(err)
	}
	retained, err := s.OnDemandOrderPart(ctx, disjoint)
	if err != nil || retained.Stage != "awaiting_cds" || string(retained.Submission.Inputs["time"]) != `["12:00"]` {
		t.Fatalf("fallback did not retain only the missing hour: %+v, %v", retained, err)
	}
	submission := copernicus.Submission{CollectionID: pressure.CollectionID, Inputs: map[string]json.RawMessage{
		"variable": json.RawMessage(`["specific_humidity"]`),
	}}
	if err := s.PrepareOnDemandPart(ctx, pressure, submission, pressure.End); err != nil {
		t.Fatal(err)
	}
	if err := s.SetOnDemandPartStage(ctx, pressure.ID, "upstream_queued", "q-job"); err != nil {
		t.Fatal(err)
	}
	status, err := s.RecentERA5Orders(ctx, "")
	if err != nil || len(status) != 4 || status[1].ID != pressure.ID || status[1].Stage != "upstream_queued" {
		t.Fatalf("ERA5 queue lost upstream state: %+v, %v", status, err)
	}
	if err := s.AdvanceERA5DailyOrder(ctx, first, start.AddDate(0, 0, 1), 1); err != nil {
		t.Fatal(err)
	}
	active, err := s.ActiveDownloadRequests(ctx, 10)
	if err != nil || len(active) != 0 {
		t.Fatalf("daily orders enter the generic transfer monitor: %+v, %v", active, err)
	}
	if err := s.UpdateDownloadTransferState(ctx, DownloadTransferRequest{ID: first.ID}, DownloadTransferSummary{}); err != nil {
		t.Fatal(err)
	}
	first, err = s.DownloadRequest(ctx, first.ID)
	if err != nil || first.FilesDone != 1 {
		t.Fatalf("transfer monitor overwrote daily progress: %+v, %v", first, err)
	}
	if err := s.AdvanceERA5DailyOrder(ctx, first, first.End, 2); err != nil {
		t.Fatal(err)
	}
	claim(second.CollectionID, second.ID)
	complete, err := s.DownloadRequest(ctx, first.ID)
	if err != nil || complete.State != "done" || complete.FilesDone != 2 {
		t.Fatalf("daily order lost archive progress: %+v, %v", complete, err)
	}
}

func TestERA5OrderPersistsInputsAndPreSubmissionCheckpoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	inputs := map[string]json.RawMessage{"variable": json.RawMessage(`["2m_temperature"]`)}
	order, err := s.EnqueueERA5Order(t.Context(), "era5:reanalysis-era5-single-levels", first, first.AddDate(0, 0, 2), inputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ClaimDownloadRequest(t.Context(), "era5"); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := s.PrepareOnDemandPart(t.Context(), order, copernicus.Submission{CollectionID: order.CollectionID, Inputs: inputs}, first.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetOnDemandPartStage(t.Context(), order.ID, "submitting", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.RecoverDownloadRequests(t.Context()); err != nil {
		t.Fatal(err)
	}
	part, err := s.OnDemandOrderPart(t.Context(), order)
	if err != nil || part.Stage != "submitting" || part.JobID != "" {
		t.Fatalf("lost uncertainty checkpoint: %+v %v", part, err)
	}
	restored, err := s.OnDemandInputs(t.Context(), order.ID)
	if err != nil || string(restored["variable"]) != `["2m_temperature"]` {
		t.Fatal("lost selection inputs")
	}
	if err := s.PrepareOnDemandPart(t.Context(), order, part.Submission, part.End); err != nil {
		t.Fatal(err)
	}
	part, _ = s.OnDemandOrderPart(t.Context(), order)
	if part.Stage != "submitting" {
		t.Fatal("preparing same part reset the submission checkpoint")
	}
}

func TestERA5OrderAndInputsCommitAtomically(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.Exec(`CREATE TRIGGER reject_order_inputs BEFORE INSERT ON era5_order_inputs BEGIN SELECT RAISE(ABORT,'fixture failure'); END`); err != nil {
		t.Fatal(err)
	}
	first := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := s.EnqueueERA5Order(t.Context(), "era5:reanalysis-era5-single-levels", first, first.AddDate(0, 0, 1), map[string]json.RawMessage{"variable": json.RawMessage(`["2m_temperature"]`)}); err == nil {
		t.Fatal("failed input transaction succeeded")
	}
	items, err := s.DownloadRequests(t.Context(), 50)
	if err != nil || len(items) != 0 {
		t.Fatal("partial order remained after failed transaction")
	}
}

func TestERA5ResultManifestLinksOfficialJobToDownloaderTask(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	order, err := s.EnqueueERA5Order(t.Context(), "era5:reanalysis-era5-single-levels", first, first.AddDate(0, 0, 1), map[string]json.RawMessage{"variable": json.RawMessage(`["2m_temperature"]`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordOnDemandResult(t.Context(), order.ID, 3693, "job-1", order.CollectionID, "result-1", "file.nc", 25171); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		taskID            int64
		source, job, name string
		want              bool
	}{
		{3693, "era5", "job-1", "file.nc", true},
		{3694, "era5", "job-1", "file.nc", false},
		{3693, "era5", "job-2", "file.nc", false},
		{3693, "era5", "job-1", "other.nc", false},
		{3693, "cams", "job-1", "file.nc", false},
	} {
		_, match, err := s.OnDemandResultEvidence(t.Context(), item.taskID, item.source, item.job, order.CollectionID, item.name)
		if err != nil || match != item.want {
			t.Errorf("task %d job %s source %s file %s => %t (%v), want %t", item.taskID, item.job, item.source, item.name, match, err, item.want)
		}
	}
}
