package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultOfficialIndexWorkers = 20
	defaultQueryConcurrency     = 20
	defaultQueryGap             = 50 * time.Millisecond
	defaultOfficialBatchDays    = 7
	minOfficialIndexWorkers     = 1
	maxOfficialIndexWorkers     = 64
	minQueryConcurrency         = 1
	maxQueryConcurrency         = 64
	minOfficialBatchDays        = 1
	maxOfficialBatchDays        = 31
)

type officialIndexConfig struct {
	Workers          int           `json:"workers"`
	QueryConcurrency int           `json:"query_concurrency"`
	BatchDays        int           `json:"batch_days"`
	QueryGap         time.Duration `json:"-"`
	QueryGapMillis   int           `json:"query_gap_ms"`
}

func defaultOfficialIndexConfig() officialIndexConfig {
	return officialIndexConfig{
		Workers:          defaultOfficialIndexWorkers,
		QueryConcurrency: defaultQueryConcurrency,
		QueryGap:         defaultQueryGap,
		QueryGapMillis:   int(defaultQueryGap / time.Millisecond),
		BatchDays:        defaultOfficialBatchDays,
	}
}

func normalizeOfficialIndexConfig(cfg officialIndexConfig) officialIndexConfig {
	if cfg.Workers == 0 {
		cfg.Workers = defaultOfficialIndexWorkers
	}
	if cfg.QueryConcurrency == 0 {
		cfg.QueryConcurrency = defaultQueryConcurrency
	}
	if cfg.BatchDays == 0 {
		cfg.BatchDays = defaultOfficialBatchDays
	}
	if cfg.QueryGapMillis == 0 && cfg.QueryGap == 0 {
		cfg.QueryGap = defaultQueryGap
	} else if cfg.QueryGap == 0 {
		cfg.QueryGap = time.Duration(cfg.QueryGapMillis) * time.Millisecond
	}
	cfg.Workers = max(minOfficialIndexWorkers, min(maxOfficialIndexWorkers, cfg.Workers))
	cfg.QueryConcurrency = max(minQueryConcurrency, min(maxQueryConcurrency, cfg.QueryConcurrency))
	cfg.BatchDays = max(minOfficialBatchDays, min(maxOfficialBatchDays, cfg.BatchDays))
	cfg.QueryGap = max(0, min(5*time.Second, cfg.QueryGap))
	cfg.QueryGapMillis = int(cfg.QueryGap / time.Millisecond)
	return cfg
}

func officialIndexConfigPath() string {
	if path := strings.TrimSpace(os.Getenv("SATELLITED_INDEX_CONFIG")); path != "" {
		return path
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "satellite-data", "indexer.json")
}

func readOfficialIndexConfig(path string) (officialIndexConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return officialIndexConfig{}, err
	}
	cfg := defaultOfficialIndexConfig()
	if err := json.Unmarshal(data, &cfg); err != nil {
		return officialIndexConfig{}, err
	}
	return normalizeOfficialIndexConfig(cfg), nil
}

func parseOptionalPositiveInt(name string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}

type officialConfigRuntime struct {
	mu      sync.Mutex
	ctx     context.Context
	cancels []context.CancelFunc
	nextID  int
	config  officialIndexConfig
	path    string
}

func (i *Indexer) officialBatchDays() int {
	i.officialRuntime.mu.Lock()
	defer i.officialRuntime.mu.Unlock()
	if i.officialRuntime.config.BatchDays > 0 {
		return i.officialRuntime.config.BatchDays
	}
	return defaultOfficialBatchDays
}

func (i *Indexer) initialOfficialConfig() officialIndexConfig {
	cfg := defaultOfficialIndexConfig()
	cfg.Workers = parseOptionalPositiveInt("SATELLITED_INDEX_WORKERS", cfg.Workers)
	cfg.QueryConcurrency = parseOptionalPositiveInt("SATELLITED_INDEX_QUERY_CONCURRENCY", cfg.QueryConcurrency)
	if value := strings.TrimSpace(os.Getenv("SATELLITED_INDEX_QUERY_GAP_MS")); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil {
			cfg.QueryGapMillis = parsed
			cfg.QueryGap = time.Duration(parsed) * time.Millisecond
		}
	}
	return normalizeOfficialIndexConfig(cfg)
}

func (i *Indexer) reloadOfficialConfig() error {
	cfg, err := readOfficialIndexConfig(i.officialRuntime.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	i.applyOfficialConfig(cfg)
	return nil
}

func (i *Indexer) applyOfficialConfig(cfg officialIndexConfig) {
	cfg = normalizeOfficialIndexConfig(cfg)
	i.officialRuntime.mu.Lock()
	if i.officialRuntime.config == cfg {
		i.officialRuntime.mu.Unlock()
		return
	}
	i.officialRuntime.config = cfg
	for len(i.officialRuntime.cancels) < cfg.Workers {
		workerCtx, cancel := context.WithCancel(i.officialRuntime.ctx)
		worker := i.officialRuntime.nextID
		i.officialRuntime.nextID++
		i.officialRuntime.cancels = append(i.officialRuntime.cancels, cancel)
		go i.officialLoop(workerCtx, worker)
	}
	for len(i.officialRuntime.cancels) > cfg.Workers {
		last := len(i.officialRuntime.cancels) - 1
		i.officialRuntime.cancels[last]()
		i.officialRuntime.cancels = i.officialRuntime.cancels[:last]
	}
	i.officialRuntime.mu.Unlock()
	i.registry.ReloadSearchConfig(cfg.QueryConcurrency, cfg.QueryGap)
}

func (i *Indexer) officialConfigLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := i.reloadOfficialConfig(); err != nil {
				slog.Warn("reload official index configuration", "path", i.officialRuntime.path, "error", err)
			}
		}
	}
}
