package era5daily

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed archive.py
var script string

type Runtime struct {
	FailureLog string
	logMu      sync.Mutex
	Root       string
	Legacy     string
	Python     string

	mu        sync.Mutex
	gee       map[int64]*GEEProgress
	calendar  atomic.Pointer[CalendarSnapshot]
	indexMu   sync.Mutex
	indexPath string
}

type Batch struct {
	Caps      []int      `json:"caps,omitempty"`
	GRIB      bool       `json:"grib,omitempty"`
	Through   string     `json:"through,omitempty"`
	Start     string     `json:"start"`
	End       string     `json:"end"`
	Variable  Variable   `json:"variable"`
	Variables []Variable `json:"variables,omitempty"`
	Hours     []int      `json:"hours"`
	Levels    []int      `json:"levels"`
}

func (b Batch) Fields() []Variable {
	if len(b.Variables) > 0 {
		return b.Variables
	}
	return []Variable{b.Variable}
}

func (r *Runtime) run(ctx context.Context, action string, input any, result any) error {
	data, err := json.Marshal(input)
	if err != nil {
		return err
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(data, &payload); err != nil {
		return err
	}
	payload["action"], _ = json.Marshal(action)
	payload["root"], _ = json.Marshal(r.Root)
	payload["archive_levels"], _ = json.Marshal(PressureLevels)
	events := r.Calendar() != nil && (action == "cds" || action == "gee" || action == "plan")
	if events {
		payload["calendar_events"] = json.RawMessage("true")
	}
	data, _ = json.Marshal(payload)
	command := exec.CommandContext(ctx, r.Python, "-c", script)
	command.Stdin = bytes.NewReader(data)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	var output []byte
	if events {
		stream, e := command.StdoutPipe()
		if e != nil {
			return e
		}
		if e = command.Start(); e != nil {
			return e
		}
		scanner := bufio.NewScanner(stream)
		scanner.Buffer(nil, 16<<20)
		for scanner.Scan() {
			var message struct {
				Update calendarFiles `json:"update"`
			}
			if e = json.Unmarshal(scanner.Bytes(), &message); e != nil {
				break
			}
			if message.Update != nil {
				r.applyDays(message.Update)
				continue
			}
			output = append([]byte(nil), scanner.Bytes()...)
		}
		stream.Close()
		err = errors.Join(e, scanner.Err(), command.Wait())
	} else {
		output, err = command.Output()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("ERA5 daily %s failed: %.300s (%w)", action, strings.TrimSpace(stderr.String()), err)
	}
	return json.Unmarshal(output, result)
}

type ReservedBatch struct {
	External bool   `json:"external,omitempty"`
	Start    string `json:"start"`
	End      string `json:"end"`
	Variable string `json:"variable"`
	Hours    []int  `json:"hours"`
	Levels   []int  `json:"levels"`
}

type Sample struct {
	Fields                            int
	Queue, Process, Download, Archive float64
}

type RunningJob struct {
	Fields         int
	Elapsed, Queue float64
}

type QueuedJob struct {
	Fields  int
	Elapsed float64
}

type Capacity struct {
	UpstreamLimit, QueueLimit int
	Running                   []RunningJob
	Queued                    []QueuedJob
	Months                    int
	Samples                   []Sample
}

func (r *Runtime) Plan(ctx context.Context, start, end time.Time, selection Selection, reserved []ReservedBatch, provider string, capacity *Capacity) (Batch, error) {
	var batch Batch
	err := r.run(ctx, "plan", struct {
		Start     string          `json:"start"`
		End       string          `json:"end"`
		Legacy    string          `json:"legacy"`
		Selection Selection       `json:"selection"`
		Reserved  []ReservedBatch `json:"reserved,omitempty"`
		Provider  string          `json:"provider"`
		Capacity  *Capacity       `json:"capacity,omitempty"`
	}{start.Format(time.DateOnly), end.Format(time.DateOnly), r.Legacy, selection, reserved, provider, capacity}, &batch)
	return batch, err
}

func (r *Runtime) MissingHours(ctx context.Context, batch *Batch) ([]int, error) {
	var hours struct {
		Hours []int
		Caps  []int
	}
	err := r.run(ctx, "missing_hours", batch, &hours)
	batch.Caps = hours.Caps
	return hours.Hours, err
}

func (r *Runtime) MergeCDS(ctx context.Context, batch Batch, file string) (int, error) {
	var results struct{ Written int }
	err := r.run(ctx, "cds", struct {
		Batch
		File string `json:"file"`
	}{batch, file}, &results)
	return results.Written, err
}

func (r *Runtime) MergeGEE(ctx context.Context, batch Batch, files map[int]string) (int, error) {
	var results struct{ Written int }
	err := r.run(ctx, "gee", struct {
		Batch
		Rasters map[int]string `json:"rasters"`
	}{batch, files}, &results)
	return results.Written, err
}
