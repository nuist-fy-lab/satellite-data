package state

import (
	"errors"
	"strings"
	"time"
)

// Only these static stage names enter the SQL fragments. Workers claim
// from the same routing table used for post-commit notifications.
var era5Stages = map[string][]string{
	"gee":      {"gee_pending"},
	"submit":   {"pending", "submitting", "cds_wait"},
	"cancel":   {"cancel_requested"},
	"poll":     {"submitted", "upstream_queued", "upstream_running"},
	"result":   {"result_ready"},
	"transfer": {"transfer_queued", "downloading", "waiting_auth", "verifying"},
	"archive":  {"archiving"},
	"cleanup":  {"cleanup"},
}

func era5StageList(phase string) string {
	stages := era5Stages[phase]
	if len(stages) == 0 {
		return ""
	}
	return "'" + strings.Join(stages, "','") + "'"
}

var era5Phases = func() map[string]string {
	phases := make(map[string]string)
	for phase, stages := range era5Stages {
		for _, stage := range stages {
			if phases[stage] != "" {
				panic("multiple ERA5 workers own " + stage)
			}
			phases[stage] = phase
		}
	}
	return phases
}()

// Validate worker results. Admission, submission checkpointing, splitting
// rejected requests and crash recovery have their own transactional guards.
func validERA5Transition(from, to string) bool {
	phase := era5Phases[from]
	if phase == "" {
		return false
	}
	if from == to || to == "failed" {
		return true
	}
	next := era5Phases[to]
	switch phase {
	case "gee":
		return to == "done" || to == "cds_wait"
	case "submit":
		return from == "submitting" && (next == "poll" || to == "result_ready" || to == "pending")
	case "cancel":
		return to == "cds_wait" || to == "result_ready"
	case "poll":
		return next == "poll" || to == "result_ready"
	case "result":
		return next == "transfer"
	case "transfer":
		return next == "transfer" || to == "archiving"
	case "archive":
		return to == "cleanup" || to == "done"
	case "cleanup":
		return to == "done"
	}
	return false
}

var ErrERA5Transition = errors.New("invalid ERA5 worker transition")

func (s *Store) notifyERA5Result(b ERA5Batch, delay time.Duration) {
	from, to := era5Phases[b.claimStage], era5Phases[b.Stage]
	if to != "" && delay <= 0 {
		s.work.batches.Notify(to)
	}
	if b.Stage == "upstream_running" && b.claimStage != b.Stage {
		s.work.batches.Notify("submit")
		s.work.discovery.Notify(b.Order.CollectionID)
	}
	// Releasing an upstream or transfer slot can unblock another order.
	if (from == "poll" || from == "cancel" || from == "submit") && (to == "result" || to == "") {
		s.work.batches.Notify("submit")
	}
	if from == "transfer" && to != "transfer" {
		s.work.batches.Notify("result")
	}
	if to == "" || from == "gee" && to == "submit" || to == "result" && from != "result" {
		s.work.discovery.Notify(b.Order.CollectionID)
	}
}
