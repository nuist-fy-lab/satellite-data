package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
)

func TestERA5DailyOrdersScheduleAlongsideOverlappingOrders(t *testing.T) {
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
	claim(second.CollectionID, second.ID)
	claim(disjoint.CollectionID, disjoint.ID)
	claim(first.CollectionID, 0)
	claim(pressure.CollectionID, pressure.ID)
	if err := s.PrepareOnDemandPart(ctx, first, copernicus.Submission{CollectionID: first.CollectionID, Inputs: inputs}, first.End); err != nil {
		t.Fatal(err)
	}
	if err := s.SetOnDemandPartStage(ctx, first.ID, "upstream_queued", "blh-job"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecoverDownloadRequests(ctx); err != nil {
		t.Fatal(err)
	}
	plan, err := s.ERA5Plan(ctx, first)
	if err != nil || len(plan.Parts) != 1 || plan.Parts[0].JobID != "blh-job" {
		t.Fatalf("legacy CDS job was not recovered: %+v %v", plan, err)
	}
	claim(first.CollectionID, first.ID)
	claim(second.CollectionID, second.ID)
	claim(disjoint.CollectionID, disjoint.ID)
	claim(pressure.CollectionID, pressure.ID)
	reserve := func(order DownloadRequest) {
		t.Helper()
		part := OnDemandPart{Start: order.Start, End: order.End, Stage: "pending",
			Submission: copernicus.Submission{CollectionID: order.CollectionID, Inputs: inputs}}
		if ok, err := s.ReserveERA5Batch(ctx, order, part); err != nil || !ok {
			t.Fatalf("could not reserve a CDS batch: %t %v", ok, err)
		}
	}
	reserve(disjoint)
	if ok, err := s.ReserveERA5Batch(ctx, pressure, OnDemandPart{Stage: "pending", Start: pressure.Start, End: pressure.End}); err != nil || ok {
		t.Fatalf("third waiting reservation admitted: %t %v", ok, err)
	}
	next, ok, err := s.ClaimERA5Batch(ctx, "submit")
	if err != nil || !ok || next.Order.ID != disjoint.ID {
		t.Fatalf("next CDS job not admitted: %+v %v", next, err)
	}
	if err := s.CheckpointERA5Submission(ctx, &next, next.End); err != nil {
		t.Fatal(err)
	}
	next.Stage, next.JobID = "upstream_queued", "second-queued"
	if err := s.UpdateERA5Batch(ctx, next, 0); err != nil {
		t.Fatal(err)
	}
	job, ok, err := s.ClaimERA5Batch(ctx, "poll")
	if err != nil || !ok || job.JobID != "blh-job" {
		t.Fatal(job, err)
	}
	job.Stage = "upstream_running"
	if err := s.UpdateERA5Batch(ctx, job, 0); err != nil {
		t.Fatal(err)
	}
	reserve(second)
	if ok, err := s.ReserveERA5Batch(ctx, pressure, OnDemandPart{Stage: "pending", Start: pressure.Start, End: pressure.End}); err != nil || ok {
		t.Fatalf("fourth upstream reservation admitted: %t %v", ok, err)
	}
	third, ok, err := s.ClaimERA5Batch(ctx, "submit")
	if err != nil || !ok || third.Order.ID != second.ID {
		t.Fatalf("third upstream slot did not submit: %+v %v", third, err)
	}
	if err := s.CheckpointERA5Submission(ctx, &third, third.End); err != nil {
		t.Fatal(err)
	}
	third.Stage, third.JobID = "upstream_queued", "third-queued"
	if err := s.UpdateERA5Batch(ctx, third, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE era5_daily_batches SET stage='upstream_running' WHERE id=?`, next.ID); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ReserveERA5Batch(ctx, pressure, OnDemandPart{Stage: "pending", Start: pressure.Start, End: pressure.End}); err != nil || ok {
		t.Fatalf("total upstream limit ignored with two running and one queued: %t %v", ok, err)
	}
	if err := s.AdvanceERA5Plan(ctx, first, first.End, first.End, 1, 0); err != nil {
		t.Fatal(err)
	}
	incomplete, err := s.DownloadRequest(ctx, first.ID)
	if err != nil || incomplete.State == "done" || incomplete.FilesDone != 0 {
		t.Fatalf("planning was counted as verified archive progress: %+v %v", incomplete, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE era5_daily_batches SET stage='done' WHERE request_id=?`, first.ID); err != nil {
		t.Fatal(err)
	}
	claim(first.CollectionID, first.ID)
	if err := s.AdvanceERA5Plan(ctx, first, first.End, first.End, 1, 0); err != nil {
		t.Fatal(err)
	}
	complete, err := s.DownloadRequest(ctx, first.ID)
	if err != nil || complete.State != "done" || complete.FilesDone != 2 {
		t.Fatalf("daily order lost archive progress: %+v, %v", complete, err)
	}
	reserve(pressure)
	batch, ok, err := s.ClaimERA5Batch(ctx, "submit")
	if err != nil || !ok || batch.Order.ID != pressure.ID {
		t.Fatalf("failed to claim the pressure batch: %+v %t %v", batch, ok, err)
	}
	if err := s.CheckpointERA5Submission(ctx, &batch, batch.End); err != nil {
		t.Fatal(err)
	}
	batch.Stage, batch.JobID = "upstream_queued", "q-job"
	if err := s.UpdateERA5Batch(ctx, batch, 0); err != nil {
		t.Fatal(err)
	}
	status, err := s.RecentERA5Orders(ctx, "")
	if err != nil || len(status) != 4 || status[1].ID != pressure.ID || status[1].Stage != "upstream_queued" {
		t.Fatalf("ERA5 queue lost upstream state: %+v, %v", status, err)
	}

}

func TestERA5CDSQueueLimitPersistsAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetERA5CDSQueueLimit(t.Context(), 3); err != nil {
		s.Close()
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
	status, err := s.ERA5PipelineStatus(t.Context(), "")
	if err != nil || status.CDSQueueLimit != 3 || status.CDSLimit != 4 {
		t.Fatal(status, err)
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

func TestERA5PipelineIndependentCapacityAndRecovery(t *testing.T) {
	for _, name := range []string{"SQLite", "PostgreSQL"} {
		t.Run(name, func(t *testing.T) {
			if name == "PostgreSQL" {
				dsn := os.Getenv("SATELLITE_TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("a disposable PostgreSQL instance is required")
				}
				t.Setenv("SATELLITED_POSTGRES_DSN", dsn)
			}
			path := filepath.Join(t.TempDir(), "state.db")
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			var orders []DownloadRequest
			t.Cleanup(func() {
				if _, err := s.writer.Exec(`DELETE FROM era5_cds_settings WHERE id=1`); err != nil {
					t.Error(err)
				}
				for _, order := range orders {
					if _, err := s.writer.Exec(`DELETE FROM download_requests WHERE id=?`, order.ID); err != nil {
						t.Error(err)
					}
				}
				s.Close()
			})
			start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
			for _, collection := range []string{era5daily.SingleCollection, era5daily.PressureCollection} {
				inputs := map[string]json.RawMessage{
					era5daily.Mode: json.RawMessage(`true`), "variable": json.RawMessage(`["skin_temperature"]`),
				}
				if collection == era5daily.PressureCollection {
					inputs["variable"] = json.RawMessage(`["specific_humidity"]`)
					inputs["pressure_level"] = json.RawMessage(`["850"]`)
				}
				order, err := s.EnqueueERA5Order(ctx, collection, start, start.AddDate(0, 0, 40), inputs)
				if err != nil {
					t.Fatal(err)
				}
				orders = append(orders, order)
				claimed, ok, err := s.ClaimERA5DailyRequest(ctx, collection)
				if err != nil || !ok || claimed.ID != order.ID {
					t.Fatalf("could not claim %s: %t, %v", collection, ok, err)
				}
			}
			var workers sync.WaitGroup
			var admitted atomic.Int32
			for _, order := range orders {
				workers.Go(func() {
					inputs, err := s.OnDemandInputs(ctx, order.ID)
					if err != nil {
						t.Error(err)
						return
					}
					for day := range 40 {
						at := start.AddDate(0, 0, day)
						part := OnDemandPart{Start: at, End: at.AddDate(0, 0, 1), Stage: "pending",
							Submission: copernicus.Submission{CollectionID: order.CollectionID, Inputs: inputs}}
						ok, err := s.ReserveERA5Batch(ctx, order, part)
						if err != nil {
							t.Error(err)
							return
						}
						if ok {
							admitted.Add(1)
						}
					}
				})
			}
			workers.Wait()
			if got := admitted.Load(); got != ERA5QueueLimit {
				t.Fatalf("admitted %d batches before the first started, want %d", got, ERA5QueueLimit)
			}
			pressure := orders[1]
			inputs, err := s.OnDemandInputs(ctx, pressure.ID)
			if err != nil {
				t.Fatal(err)
			}
			for i := range ERA5GEEBatchLimit + 1 {
				at := start.Add(time.Duration(i) * time.Hour)
				part := OnDemandPart{Start: at, End: at.AddDate(0, 0, 1), Stage: "gee_pending",
					Submission: copernicus.Submission{CollectionID: pressure.CollectionID, Inputs: inputs}}
				if ok, err := s.ReserveERA5Batch(ctx, pressure, part); err != nil || ok != (i < ERA5GEEBatchLimit) {
					t.Fatalf("GEE admission %d with full CDS: %t %v", i+1, ok, err)
				}
			}
			pipeline, err := s.ERA5PipelineStatus(ctx, "")
			if err != nil || pipeline.CDSLimit != ERA5BatchLimit || pipeline.CDSInFlight != ERA5QueueLimit || pipeline.GEEInFlight != ERA5GEEBatchLimit {
				t.Fatalf("pipeline status %+v: %v", pipeline, err)
			}

			claim := func(phase string) ERA5Batch {
				t.Helper()
				batch, ok, err := s.ClaimERA5Batch(ctx, phase)
				if err != nil || !ok {
					t.Fatalf("claim %s: %t %v", phase, ok, err)
				}
				return batch
			}
			fallback := claim("gee")
			fallback.Stage = "cds_wait"
			if err := s.UpdateERA5Batch(ctx, fallback, 0); err != nil {
				t.Fatal(err)
			}
			plan, err := s.ERA5Plan(ctx, pressure)
			if err != nil || plan.CDSAvailable || !plan.CDSWaiting {
				t.Fatal("full queue must hold the GEE fallback", plan, err)
			}
			queued := claim("submit")
			if err := s.CheckpointERA5Submission(ctx, &queued, queued.End); err != nil {
				t.Fatal(err)
			}
			queued.Stage, queued.JobID = "upstream_queued", "accepted-job"
			if err := s.UpdateERA5Batch(ctx, queued, 0); err != nil {
				t.Fatal(err)
			}
			other := claim("submit")
			if other.Stage != "pending" || other.ID == queued.ID {
				t.Fatalf("second pending reservation did not submit: %+v", other)
			}
			if limits, err := s.SetERA5CDSQueueLimit(ctx, 1); err != nil || limits.Queue != 1 || limits.Upstream != 2 {
				t.Fatal(limits, err)
			}
			if err := s.CheckpointERA5Submission(ctx, &other, other.End); !errors.Is(err, ErrERA5AdmissionFull) {
				t.Fatalf("submission ignored lowered limit after claim: %v", err)
			}
			if err := s.UpdateERA5Batch(ctx, other, 0); err != nil {
				t.Fatal(err)
			}
			if _, ok, err := s.ClaimERA5Batch(ctx, "submit"); err != nil || ok {
				t.Fatal("reduced queue admitted another submission", ok, err)
			}
			if _, err := s.SetERA5CDSQueueLimit(ctx, ERA5QueueLimit); err != nil {
				t.Fatal(err)
			}
			if resumed := claim("submit"); resumed.ID != other.ID {
				t.Fatalf("increasing the limit did not resume the waiting reservation: %+v", resumed)
			} else {
				other = resumed
			}
			other.Stage = "failed"
			if err := s.UpdateERA5Batch(ctx, other, 0); err != nil {
				t.Fatal(err)
			}
			if err := s.RecoverDownloadRequests(ctx); err != nil {
				t.Fatal(err)
			}
			restored := claim("poll")
			if restored.ID != queued.ID || restored.JobID != queued.JobID {
				t.Fatalf("lost accepted CDS job: %+v", restored)
			}
			pipeline, err = s.ERA5PipelineStatus(ctx, "")
			if err != nil || pipeline.CDSInFlight != 1 || pipeline.CDSWaiting != 1 || pipeline.Preparing != 1 {
				t.Fatalf("pipeline status %+v: %v", pipeline, err)
			}
			restored.Stage = "upstream_running"
			if err := s.UpdateERA5Batch(ctx, restored, 0); err != nil {
				t.Fatal(err)
			}
			plan, err = s.ERA5Plan(ctx, restored.Order)
			if err != nil || !plan.CDSAvailable || !plan.CDSWaiting {
				t.Fatal("running job must allow a waiting batch", plan, err)
			}
			restored = claim("poll")
			restored.Stage = "result_ready"
			restored.SubmittedAt = formatTime(start)
			restored.RunningAt = formatTime(start.Add(time.Minute))
			restored.ReadyAt = formatTime(start.Add(2 * time.Minute))
			if err := s.UpdateERA5Batch(ctx, restored, 0); err != nil {
				t.Fatal(err)
			}
			// Releasing the upstream slot must not wait for download or merge.
			ready := claim("result")
			if ready.ERA5Timing != restored.ERA5Timing {
				t.Fatal("lost official timestamps")
			}
			ready.Stage = "downloading"
			if err := s.UpdateERA5Batch(ctx, ready, 0); err != nil {
				t.Fatal(err)
			}
			pipeline, err = s.ERA5PipelineStatus(ctx, "")
			if err != nil || pipeline.CDSInFlight != 0 || pipeline.Downloading != 1 {
				t.Fatal(pipeline, err)
			}
			for day := 1; day <= 31; day++ {
				at := fallback.Start.AddDate(0, 0, day)
				if _, err := s.writer.ExecContext(ctx, `INSERT INTO era5_daily_batches(request_id,start_ts,end_ts,inputs_json,stage)
					SELECT request_id,?,?,inputs_json,'cds_wait' FROM era5_daily_batches WHERE id=?`, formatTime(at), formatTime(at.AddDate(0, 0, 1)), fallback.ID); err != nil {
					t.Fatal(err)
				}
			}
			uncertain := claim("submit")
			if uncertain.ID != fallback.ID || !uncertain.Start.Equal(fallback.Start) {
				t.Fatalf("wrong fallback: %+v", uncertain)
			}
			if !uncertain.End.Equal(start.AddDate(0, 1, 0)) {
				t.Fatalf("wrong month boundary: %v", uncertain.End)
			}
			if err := s.CheckpointERA5Submission(ctx, &uncertain, uncertain.Start.AddDate(0, 0, 5)); err != nil {
				t.Fatal(err)
			}
			if err := s.RecoverDownloadRequests(ctx); err != nil {
				t.Fatal(err)
			}
			restored = claim("submit")
			if restored.ID != uncertain.ID || restored.Stage != "submitting" || !restored.End.Equal(uncertain.Start.AddDate(0, 0, 5)) {
				t.Fatalf("lost uncertain submission checkpoint: %+v", restored)
			}
			pipeline, err = s.ERA5PipelineStatus(ctx, "")
			if err != nil || pipeline.CDSWaiting != 2 || pipeline.GEEInFlight != ERA5GEEBatchLimit-1 {
				t.Fatalf("lost remainder: %+v: %v", pipeline, err)
			}
			for _, job := range []string{"ready-2", "ready-3"} {
				if _, err := s.writer.ExecContext(ctx, `INSERT INTO era5_daily_batches(request_id,start_ts,end_ts,inputs_json,stage,job_id) SELECT request_id,start_ts,end_ts,inputs_json,'result_ready',? FROM era5_daily_batches WHERE id=?`, job, ready.ID); err != nil {
					t.Fatal(err)
				}
			}
			second := claim("result")
			if _, ok, err := s.ClaimERA5Batch(ctx, "result"); err != nil || ok {
				t.Fatal("third transfer admitted", err)
			}
			transfer := claim("transfer")
			transfer.Stage = "archiving"
			transfer.DownloadStartedAt = formatTime(start.Add(3 * time.Minute))
			transfer.DownloadFinishedAt = formatTime(start.Add(4 * time.Minute))
			if err := s.UpdateERA5Batch(ctx, transfer, 0); err != nil {
				t.Fatal(err)
			}
			if third := claim("result"); third.ID == second.ID {
				t.Fatal("duplicate transfer")
			}
			archive := claim("archive")
			archive.Stage = "done"
			archive.ArchivedAt = formatTime(start.Add(5 * time.Minute))
			if err := s.UpdateERA5Batch(ctx, archive, 0); err != nil {
				t.Fatal(err)
			}
			history, err := s.ERA5CDSTimings(ctx, archive.Order)
			if err != nil || len(history) != 3 || history[0].ERA5Timing != archive.ERA5Timing || history[0].Stage != "done" {
				t.Fatal(history, err)
			}
			// Simulate a crash after recording the downloader task but before saving the stage.
			if err := s.RecordOnDemandResult(ctx, second.Order.ID, 93693, second.JobID, second.Order.CollectionID, "asset", "result.nc", 1024); err != nil {
				t.Fatal(err)
			}
			if err := s.RecoverDownloadRequests(ctx); err != nil {
				t.Fatal(err)
			}
			if resumed := claim("transfer"); resumed.ID != second.ID || resumed.Stage != "transfer_queued" {
				t.Fatal("lost transfer after restart", resumed.ID, resumed.Stage)
			}
			if next := claim("result"); next.ID == second.ID {
				t.Fatal("re-enqueued existing transfer")
			}
		})
	}
}

func TestRejectedERA5Split(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	start := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 5)
	inputs := map[string]json.RawMessage{era5daily.Mode: json.RawMessage("true"), "variable": json.RawMessage(`["geopotential"]`), "pressure_level": json.RawMessage(`["850"]`)}
	order, err := s.EnqueueERA5Order(ctx, era5daily.PressureCollection, start, end, inputs)
	if err != nil {
		t.Fatal(err)
	}
	b := ERA5Batch{Order: order}
	b.Start, b.End, b.Submission.Inputs = start, end, inputs
	err = s.writer.QueryRowContext(ctx, `INSERT INTO era5_daily_batches(request_id,start_ts,end_ts,inputs_json,stage,claimed) VALUES(?,?,?,'{}','submitting',1) RETURNING id`, order.ID, formatTime(start), formatTime(end)).Scan(&b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SplitRejectedERA5Batch(ctx, &b); err != nil {
		t.Fatal(err)
	}
	if err = s.UpdateERA5Batch(ctx, b, 0); err != nil {
		t.Fatal(err)
	}
	parts, err := s.ERA5OrderBatches(ctx, order)
	if err != nil || len(parts) != 2 || parts[0].Stage != "pending" || parts[1].Stage != "cds_wait" || !parts[0].End.Equal(parts[1].Start) || !parts[1].End.Equal(end) {
		t.Fatal(parts, err)
	}
	for i, days := range []string{`["02","03"]`, `["04","05","06"]`} {
		in := parts[i].Submission.Inputs
		if string(in["day"]) != days || string(in["pressure_level"]) != `["850"]` {
			t.Fatal(in)
		}
	}
}

func TestRejectedERA5VariablesBeforeDates(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	start := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 1)
	inputs := map[string]json.RawMessage{era5daily.Mode: json.RawMessage("true"), "variable": json.RawMessage(`["specific_humidity","relative_humidity","temperature","u_component_of_wind"]`), "pressure_level": json.RawMessage(`["850"]`)}
	order, err := s.EnqueueERA5Order(ctx, era5daily.PressureCollection, start, end, inputs)
	if err != nil {
		t.Fatal(err)
	}
	b := ERA5Batch{Order: order}
	b.Start, b.End, b.Submission.Inputs = start, end, inputs
	err = s.writer.QueryRowContext(ctx, `INSERT INTO era5_daily_batches(request_id,start_ts,end_ts,inputs_json,stage,claimed) VALUES(?,?,?,'{}','submitting',1) RETURNING id`, order.ID, formatTime(start), formatTime(end)).Scan(&b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SplitRejectedERA5Batch(ctx, &b); err != nil {
		t.Fatal(err)
	}
	if err = s.UpdateERA5Batch(ctx, b, 0); err != nil {
		t.Fatal(err)
	}
	parts, err := s.ERA5OrderBatches(ctx, order)
	if err != nil || len(parts) != 2 {
		t.Fatal(parts, err)
	}
	for i, want := range []string{`["specific_humidity","relative_humidity"]`, `["temperature","u_component_of_wind"]`} {
		part := parts[i]
		if !part.Start.Equal(start) || !part.End.Equal(end) || string(part.Submission.Inputs["variable"]) != want || string(part.Submission.Inputs["day"]) != `["02"]` {
			t.Fatal(part)
		}
	}
}

func TestERA5CalendarActivityScope(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	start := time.Date(2024, 2, 28, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 2)
	inputs := map[string]json.RawMessage{era5daily.Mode: json.RawMessage("true"), "variable": json.RawMessage(`["specific_humidity","temperature"]`), "pressure_level": json.RawMessage(`["850"]`)}
	_, err = s.EnqueueERA5OrderOwned(ctx, "alice", era5daily.PressureCollection, start, end, inputs)
	if err != nil {
		t.Fatal(err)
	}
	order, ok, err := s.ClaimERA5DailyRequest(ctx, era5daily.PressureCollection)
	if err != nil || !ok {
		t.Fatal(err)
	}
	ok, err = s.ReserveERA5Batch(ctx, order, OnDemandPart{Stage: "pending", Start: start, End: end, Submission: copernicus.Submission{Inputs: inputs}})
	if err != nil || !ok {
		t.Fatal(err)
	}
	check := func(owner string, from time.Time, n int) {
		t.Helper()
		items, err := s.ERA5CalendarActivity(ctx, owner, from, end.AddDate(0, 0, 1))
		if err != nil || len(items) != n {
			t.Fatalf("%+v %v", items, err)
		}
		if n > 0 && (!items[0].Start.Equal(from) || !items[0].End.Equal(end) || len(items[0].Variables) != 2 || items[0].Levels[0] != "850") {
			t.Fatal(items)
		}
	}
	check("alice", start, 0)
	if _, err = s.writer.Exec("UPDATE era5_daily_batches SET stage='downloading' WHERE request_id=?", order.ID); err != nil {
		t.Fatal(err)
	}
	check("bob", start, 0)
	check("alice", start, 1)
	check("", start.AddDate(0, 0, 1), 1)
	check("", end, 0)
}

func TestERA5RequestSizes(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	start := time.Date(2025, 9, 1, 0, 0, 0, 0, time.UTC)
	inputs := func(format, variables string) map[string]json.RawMessage {
		return map[string]json.RawMessage{era5daily.Mode: json.RawMessage("true"), "variable": json.RawMessage(variables), "pressure_level": json.RawMessage(`["500","850"]`), "area": json.RawMessage(`[90,-180,-90,179.75]`), "data_format": json.RawMessage(format)}
	}
	order, err := s.EnqueueERA5Order(ctx, era5daily.PressureCollection, start, start.AddDate(0, 4, 0), inputs(`"grib"`, `["geopotential"]`))
	if err != nil {
		t.Fatal(err)
	}
	insert := func(stage, job, format, variables string, end time.Time) ERA5Batch {
		t.Helper()
		b := ERA5Batch{Order: order}
		b.Start, b.End, b.Submission.Inputs = start, end, inputs(format, variables)
		raw, _ := json.Marshal(b.Submission.Inputs)
		if err := s.writer.QueryRowContext(ctx, `INSERT INTO era5_daily_batches(request_id,start_ts,end_ts,inputs_json,stage,job_id,claimed) VALUES(?,?,?,?,?,?,1) RETURNING id`,
			order.ID, formatTime(start), formatTime(end), string(raw), stage, job).Scan(&b.ID); err != nil {
			t.Fatal(err)
		}
		return b
	}
	check := func(want ERA5RequestSizes) {
		t.Helper()
		if got, err := s.ERA5RequestSizes(ctx, era5daily.PressureCollection); err != nil || got != want {
			t.Fatal(got, want, err)
		}
	}
	check(ERA5RequestSizes{})
	month := start.AddDate(0, 1, 0)
	insert("upstream_queued", "a", `"grib"`, `["geopotential"]`, month)
	insert("failed", "b", `"grib"`, `["geopotential","temperature"]`, month)
	insert("done", "c", `"netcdf"`, `["geopotential","temperature"]`, month)
	insert("pending", "", `"grib"`, `["geopotential","temperature"]`, month)
	check(ERA5RequestSizes{Accepted: 30 * 24 * 2})

	// A size found locally is not a CDS rejection.
	local := insert("submitting", "", `"grib"`, `["geopotential"]`, start.AddDate(0, 4, 0))
	if err := s.SplitOversizedERA5Batch(ctx, &local); err != nil {
		t.Fatal(err)
	}
	check(ERA5RequestSizes{Accepted: 1440})
	if !local.Start.Equal(start) || !local.End.Equal(start.AddDate(0, 2, 0)) || string(local.Submission.Inputs["month"]) != `["09","10"]` {
		t.Fatal(local)
	}
	var end, raw, stage string
	if err := s.db.QueryRowContext(ctx, `SELECT end_ts,inputs_json,stage FROM era5_daily_batches WHERE start_ts=?`, formatTime(start.AddDate(0, 2, 0))).Scan(&end, &raw, &stage); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	second := map[string][]string{}
	for _, key := range []string{"year", "month", "day"} {
		var values []string
		if err := json.Unmarshal(fields[key], &values); err != nil {
			t.Fatal(err)
		}
		second[key] = values
	}
	if end != formatTime(start.AddDate(0, 4, 0)) || stage != "cds_wait" || strings.Join(second["year"], ",") != "2025" || strings.Join(second["month"], ",") != "11,12" || len(second["day"]) != 31 {
		t.Fatal(end, stage, second)
	}

	big := insert("submitting", "", `"grib"`, `["geopotential","temperature","divergence"]`, month)
	if err := s.SplitRejectedERA5Batch(ctx, &big); err != nil {
		t.Fatal(err)
	}
	check(ERA5RequestSizes{Accepted: 1440, Rejected: 4320})
	small := insert("submitting", "", `"grib"`, `["geopotential","temperature"]`, month)
	if err := s.SplitRejectedERA5Batch(ctx, &small); err != nil {
		t.Fatal(err)
	}
	check(ERA5RequestSizes{Accepted: 1440, Rejected: 2880})
	again := insert("submitting", "", `"grib"`, `["geopotential","temperature","divergence"]`, month)
	if err := s.SplitRejectedERA5Batch(ctx, &again); err != nil {
		t.Fatal(err)
	}
	check(ERA5RequestSizes{Accepted: 1440, Rejected: 2880})
	if other, err := s.ERA5RequestSizes(ctx, era5daily.SingleCollection); err != nil || other != (ERA5RequestSizes{}) {
		t.Fatal(other, err)
	}
	if _, err := s.writer.ExecContext(ctx, `UPDATE era5_cds_rejections SET rejected_at=?`, formatTime(time.Now().AddDate(0, 0, -31))); err != nil {
		t.Fatal(err)
	}
	check(ERA5RequestSizes{Accepted: 1440})
	stale := insert("submitting", "", `"grib"`, `["geopotential","temperature","divergence"]`, month)
	if err := s.SplitRejectedERA5Batch(ctx, &stale); err != nil {
		t.Fatal(err)
	}
	check(ERA5RequestSizes{Accepted: 1440, Rejected: 4320})
}
