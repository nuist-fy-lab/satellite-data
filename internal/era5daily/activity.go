package era5daily

import (
	"slices"
	"sync"
	"time"
)

type GEEActivity struct {
	BatchID   int64     `json:"-"`
	OrderID   int64     `json:"order_id"`
	Variable  string    `json:"variable"`
	Day       string    `json:"day"`
	StartedAt time.Time `json:"started_at"`
	Stage     string    `json:"stage"`
	Hours     int       `json:"hours"`
	Active    int       `json:"active"`
	Received  int       `json:"received"`
	Failed    int       `json:"failed"`
	Bytes     int64     `json:"bytes"`
}

// GEEProgress counts the responses of one batch on the control plane.
type GEEProgress struct {
	runtime  *Runtime
	batchID  int64
	batch    Batch
	mu       sync.Mutex
	activity GEEActivity
}

func (r *Runtime) StartGEE(orderID, batchID int64, batch Batch) (*GEEProgress, func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gee == nil {
		r.gee = make(map[int64]*GEEProgress)
	}
	progress := &GEEProgress{runtime: r, batchID: batchID, batch: batch, activity: GEEActivity{
		BatchID: batchID, OrderID: orderID, Variable: batch.Variable.Code, Day: batch.Start, StartedAt: time.Now().UTC(),
		Stage: "downloading", Hours: len(batch.Hours),
	}}
	r.gee[batchID] = progress
	return progress, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.gee, batchID)
	}
}

func (r *Runtime) GEEActivity() []GEEActivity {
	r.mu.Lock()
	defer r.mu.Unlock()
	items := make([]GEEActivity, 0, len(r.gee))
	for _, progress := range r.gee {
		progress.mu.Lock()
		items = append(items, progress.activity)
		progress.mu.Unlock()
	}
	slices.SortFunc(items, func(a, b GEEActivity) int { return a.StartedAt.Compare(b.StartedAt) })
	return items
}

func (p *GEEProgress) StartRequest() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.activity.Active++
}

func (p *GEEProgress) FinishRequest() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.activity.Active--
}

func (p *GEEProgress) FinishHour(received bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if received {
		p.activity.Received++
	} else {
		p.activity.Failed++
	}
}

func (p *GEEProgress) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.activity.Bytes += int64(len(data))
	return len(data), nil
}

func (p *GEEProgress) Archive() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.activity.Stage = "archiving"
}
