package transfer

import (
	"context"
	"sync"
	"time"
)

// ArchivePacer spaces read starts across all historical EarthCARE workers.
// Idle time never accumulates credit for a later burst.
type ArchivePacer struct {
	mu            sync.Mutex
	ceiling, rate int64
	next, adjust  time.Time
}

func NewArchivePacer(ceiling int64) *ArchivePacer {
	return &ArchivePacer{ceiling: ceiling, rate: min(ceiling, 8<<20), adjust: time.Now().Add(15 * time.Second)}
}

func (p *ArchivePacer) wait(ctx context.Context, n int) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		p.mu.Lock()
		now := time.Now()
		delay := p.next.Sub(now)
		if delay <= 0 {
			p.next = now.Add(time.Second * time.Duration(n) / time.Duration(p.rate))
			p.mu.Unlock()
			return nil
		}
		p.mu.Unlock()
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (p *ArchivePacer) observe(now time.Time, elapsed time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if elapsed >= 100*time.Millisecond {
		p.rate = max(p.rate/2, min(p.ceiling, 2<<20))
		p.adjust = now.Add(time.Minute)
	} else if !now.Before(p.adjust) {
		p.rate = min(p.ceiling, p.rate+(1<<20))
		p.adjust = now.Add(15 * time.Second)
	}
}

func (p *ArchivePacer) Rate() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.rate
}
