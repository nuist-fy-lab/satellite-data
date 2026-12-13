package state

import (
	"encoding/json"

	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
	"github.com/nuist-fy-lab/satellite-data/internal/worknotify"
)

type workQueues struct {
	discovery worknotify.Hub
	batches   worknotify.Hub
}

// DiscoveryWork is keyed by provider except for the two independent daily
// ERA5 planners, which use their collection IDs.
func (s *Store) DiscoveryWork(key string) <-chan struct{} {
	return s.work.discovery.Listen(key)
}

func (s *Store) notifyOrder(provider, collection string, inputs map[string]json.RawMessage) {
	if era5daily.Enabled(inputs) {
		provider = collection
	}
	s.work.discovery.Notify(provider)
}

func (s *Store) MonitorWork() <-chan struct{} {
	return s.work.discovery.Listen("__monitor__")
}

func (s *Store) NotifyMonitor() {
	s.work.discovery.Notify("__monitor__")
}

func (s *Store) ERA5Work(phase string) <-chan struct{} {
	return s.work.batches.Listen(phase)
}
