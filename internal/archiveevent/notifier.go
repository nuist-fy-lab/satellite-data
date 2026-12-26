package archiveevent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/archivepublish"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/store"
)

type Notifier struct {
	socket        string
	store         *store.Store
	wake          chan struct{}
	reconcileWake chan struct{}
}

func New(socket string, state *store.Store) *Notifier {
	return &Notifier{socket: strings.TrimSpace(socket), store: state, wake: make(chan struct{}, 1), reconcileWake: make(chan struct{}, 1)}
}

func (n *Notifier) Run(ctx context.Context) {
	if n == nil || n.socket == "" {
		return
	}
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "unix", n.socket)
			},
		},
		Timeout: 10 * time.Minute,
	}
	defer client.CloseIdleConnections()
	var reconcile sync.WaitGroup
	reconcile.Go(func() { n.run(ctx, client, true) })
	n.run(ctx, client, false)
	reconcile.Wait()
}

func eventForTask(task model.Task, reconciled bool) Event {
	event := Event{
		TaskID: task.ID, SourceID: task.SourceID, CollectionID: task.CollectionID,
		GranuleID: task.GranuleID, Filename: task.Name, ArchivePath: task.ArchivePath,
		Size: task.ObservedSize, SHA256: task.SHA256,
	}
	if task.SourceID == "earthcare" && task.SHA256 != "" {
		proof := archivepublish.LocalProof(task.ArchivePath)
		if proof != nil && proof.Version.Size == task.ObservedSize && proof.SHA256 == task.SHA256 {
			event.Proof = proof
		}
	}
	// A download with an exact catalogue size can use the same indexed
	// identity check as a reconciliation. Leave older or rounded-size
	// metadata on the existing provider lookup path.
	if reconciled || (task.SourceID == "earthcare" && task.AssetID != "" && task.Size > 0 && task.ObservedSize == task.Size) {
		event.AssetID, event.ReferenceURL = task.AssetID, task.URL
		event.AdoptedLocal = reconciled && task.OfficialChecksumStatus == model.ArchiveAdoptedLocal
	}
	return event
}

func (n *Notifier) run(ctx context.Context, client *http.Client, reconciled bool) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	pendingEvents := n.store.PendingArchiveEvents
	wake := n.wake
	if reconciled {
		pendingEvents = n.store.PendingReconciledArchiveEvents
		wake = n.reconcileWake
	}
	const batchSize = 16
	for {
		pending, err := pendingEvents(ctx, batchSize)
		if err != nil && ctx.Err() == nil {
			slog.Warn("load pending archive notifications", "error", err)
		}
		for i, task := range pending {
			event := eventForTask(task, reconciled)
			// Keep ordinary downloads visible promptly once the backlog
			// drains. Full batches share the periodic inventory scan.
			event.RefreshInventory = !reconciled && event.ReferenceURL != "" && len(pending) < batchSize && i == len(pending)-1
			receiver := "http://unix/archive-event"
			if event.AdoptedLocal {
				receiver = "http://unix/earthcare-local-archive"
			}
			payload, err := json.Marshal(event)
			if err == nil {
				var req *http.Request
				req, err = http.NewRequestWithContext(ctx, http.MethodPost, receiver, bytes.NewReader(payload))
				if err == nil {
					req.Header.Set("Content-Type", "application/json")
					var resp *http.Response
					resp, err = client.Do(req)
					if err == nil {
						_ = resp.Body.Close()
						if resp.StatusCode != http.StatusNoContent {
							err = fmt.Errorf("HTTP %d", resp.StatusCode)
						}
					}
				}
			}
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				slog.Warn("archive event verification pending", "task", task.ID, "error", err)
				if err := n.store.RetryArchiveEvent(ctx, task.ID, event.AdoptedLocal, 5*time.Minute); err != nil {
					slog.Warn("schedule archive verification retry", "task", task.ID, "error", err)
				}
				continue
			}
			if err := n.store.AcknowledgeArchiveEvent(ctx, task.ID, event.AdoptedLocal); err != nil {
				slog.Warn("acknowledge archive verification", "task", task.ID, "error", err)
			}
		}
		if reconciled && err == nil && len(pending) == batchSize && ctx.Err() == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-ticker.C:
		}
	}
}

func (n *Notifier) Notify(reconciled bool) {
	if n == nil || n.socket == "" {
		return
	}
	wake := n.wake
	if reconciled {
		wake = n.reconcileWake
	}
	select {
	case wake <- struct{}{}:
	default:
		// The outbox holds the event until the centre acknowledges verification.
	}
}
