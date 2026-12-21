package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/egress"
	"github.com/nuist-fy-lab/satellite-data/internal/sourceaccess"
)

type Provider struct {
	SourceID                   string
	ArchiveRoot                string
	Enabled                    bool
	InitialTransferConcurrency int
	TransferConcurrency        int
	VerifyConcurrency          int
	RequestTimeout             time.Duration
	LowThroughput              LowThroughputPolicy
	RecycleSlowSegments        bool
	AuthRef                    string
}

type LowThroughputPolicy struct {
	Profile             string
	Enabled             bool
	StartupGrace        time.Duration
	Window              time.Duration
	Sustain             time.Duration
	FloorBytesPerSecond int64
	BaselineFraction    float64
}

type Config struct {
	SocketPath                string
	DBPath                    string
	CentralSocket             string
	DownloadRoot              string
	TransfersPaused           bool
	ArchiveRoot               string
	ArchiveGroupGeostationary bool
	ArchiveGroupWritable      bool
	ArchiveEventSocket        string
	Providers                 []Provider
	EgressConfigError         error
	EgressUniqueIPs           int
}

func Load() Config {
	home, _ := os.UserHomeDir()
	state := filepath.Join(home, ".local", "state", "satellite-data-downloader")
	runtime := runtimeRoot(home)
	providers := []Provider{
		provider("goes", true, 4, 8, 3*time.Minute),
		provider("himawari8", true, 1, 1, 3*time.Minute),
		provider("himawari9", true, 1, 1, 3*time.Minute),
		// Begin with 4 and let AIMD expand to 8 when LAADS stays healthy.
		provider("modis", true, 4, 8, 5*time.Minute),
		provider("viirs", true, 4, 4, 5*time.Minute),
		provider("mtg", true, 2, 2, 10*time.Minute),
		provider("iasi", true, 2, 2, 10*time.Minute),
		provider("iasi-ng", true, 2, 2, 10*time.Minute),
		// MAAP HTTP assets use the shared ranged-transfer path. JAXA SFTP
		// assets remain single-stream because segmentSizeFor excludes SFTP.
		// CRM measurements are stable with two 64 MiB HTTP ranges. More
		// concurrent EarthCARE streams time out on MAAP, so keep this source
		// at a provider-wide ceiling instead of multiplying by every egress IP.
		provider("earthcare", true, 2, 2, 10*time.Minute),
		provider("calipso", true, 3, 3, 10*time.Minute),
		provider("gpm", true, 2, 2, 30*time.Minute),
		provider("sentinel", true, 2, 2, time.Hour),
		provider("cloudsat", true, 2, 2, 10*time.Minute),
		provider("era5", true, 2, 2, 10*time.Minute),
		provider("cams", true, 2, 2, 10*time.Minute),
	}
	cfg := Config{
		SocketPath:                expandHomeToken(env("SATDOWN_SOCKET", filepath.Join(runtime, "satellite-data-downloader", "downloader.sock")), home),
		DBPath:                    expandHomeToken(env("SATDOWN_DB", filepath.Join(state, "downloader.sqlite3")), home),
		CentralSocket:             expandHomeToken(env("SATDOWN_CENTRAL_SOCKET", filepath.Join(runtime, "satellite-data", "central.sock")), home),
		DownloadRoot:              expandHomeToken(env("SATDOWN_DOWNLOAD_ROOT", filepath.Join(state, "delivery")), home),
		TransfersPaused:           envBool("SATDOWN_TRANSFERS_PAUSED", false),
		ArchiveRoot:               expandHomeToken(env("SATDOWN_ARCHIVE_ROOT", defaultArchiveRoot(home)), home),
		ArchiveGroupGeostationary: envBool("SATDOWN_ARCHIVE_GROUP_GEOSTATIONARY", false),
		ArchiveGroupWritable:      envBool("SATDOWN_ARCHIVE_GROUP_WRITABLE", true),
		ArchiveEventSocket:        expandHomeToken(env("SATDOWN_ARCHIVE_EVENT_SOCKET", filepath.Join(runtime, "satellite-data", "archive-events.sock")), home),
		Providers:                 providers,
	}
	// Each distinct observed NAT public IP contributes its own transfer slots.
	// Duplicate WANs sharing an IP contribute no additional concurrency. The
	// centre independently enforces the per-IP limits during every fetch.
	if path := strings.TrimSpace(os.Getenv("SATELLITE_DOWNLOAD_EGRESS_FILE")); path != "" {
		pool, err := egress.Load(path)
		if err != nil {
			cfg.EgressConfigError = err
			return cfg
		}
		cfg.EgressUniqueIPs = pool.UniquePublicIPs()
		for idx := range cfg.Providers {
			p := &cfg.Providers[idx]
			// CDSE limits parallel downloads by account across IPs.
			if p.SourceID == "sentinel" || p.SourceID == "earthcare" {
				continue
			}
			// Existing source-specific values are per-IP budgets. Do not inflate
			// the verification pool or retry/scheduler rates.
			perIP := min(p.TransferConcurrency, pool.Limit(p.SourceID))
			p.TransferConcurrency = min(128, perIP*cfg.EgressUniqueIPs)
			p.InitialTransferConcurrency = min(p.TransferConcurrency, p.InitialTransferConcurrency*cfg.EgressUniqueIPs)
			if p.SourceID == "modis" && cfg.EgressUniqueIPs > 1 {
				// The egress pool already ranks MODIS routes by measured speed.
				// A provider-wide baseline overweights its fast routes and
				// cancels useful downloads on slower ones.
				p.LowThroughput.BaselineFraction = 0
			}
		}
	}
	return cfg
}

func defaultArchiveRoot(home string) string {
	if root := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); root != "" {
		return filepath.Join(root, "satellite-data", "archive")
	}
	if home == "" {
		return "archive"
	}
	return filepath.Join(home, ".local", "share", "satellite-data", "archive")
}

func expandHomeToken(value, home string) string {
	if home != "" && strings.HasPrefix(value, "%h/") {
		return filepath.Join(home, strings.TrimPrefix(value, "%h/"))
	}
	return value
}

func runtimeRoot(home string) string {
	if value := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); value != "" {
		return value
	}
	return filepath.Join(home, ".local", "state")
}

func provider(source string, enabled bool, initialTransfers, maxTransfers int, timeout time.Duration) Provider {
	access, _ := sourceaccess.ForRoute(source)
	prefix := "SATDOWN_" + strings.ToUpper(strings.ReplaceAll(source, "-", "_"))
	transferConcurrency := envInt(prefix+"_TRANSFER_CONCURRENCY", maxTransfers, 1, 128)
	// Some LAADS connections remain slow but keep making useful progress.
	// Recycling *every* MODIS connection every two minutes forces fresh TCP
	// slow starts and prevents long granules from ever finishing. Prefer
	// capped adaptive concurrency exploration and ordinary timeout handling.
	lowThroughputDefault := source == "goes" || source == "era5" || source == "earthcare"
	profile := "default"
	grace, window, sustain := 30*time.Second, 30*time.Second, 45*time.Second
	floor, fraction := int64(64<<10), 0.15
	if source == "modis" {
		// Both arms use the same adaptive concurrency and transfer pipeline.
		profile = strings.ToLower(env(prefix+"_LOW_THROUGHPUT_PROFILE", "conservative"))
		if profile != "normal" {
			profile = "conservative"
		}
		if profile == "normal" {
			grace, window, sustain = 45*time.Second, 30*time.Second, 45*time.Second
			floor, fraction = 128<<10, 0.25
		} else {
			grace, window, sustain = 90*time.Second, 60*time.Second, 120*time.Second
			floor, fraction = 64<<10, 0.12
		}
	}
	if source == "earthcare" {
		// Recycle stalled MAAP objects quickly enough to keep both CRM slots
		// available for useful large-file transfers.
		grace, window, sustain = 20*time.Second, 20*time.Second, 20*time.Second
		floor = 512 << 10
	}
	return Provider{
		SourceID:                   source,
		ArchiveRoot:                strings.TrimSpace(os.Getenv(prefix + "_ARCHIVE_ROOT")),
		Enabled:                    envBool(prefix+"_ENABLED", enabled),
		InitialTransferConcurrency: envInt(prefix+"_INITIAL_TRANSFER_CONCURRENCY", min(initialTransfers, transferConcurrency), 1, transferConcurrency),
		TransferConcurrency:        transferConcurrency,
		VerifyConcurrency:          envInt(prefix+"_VERIFY_CONCURRENCY", 10, 1, 32),
		RequestTimeout:             envDuration(prefix+"_REQUEST_TIMEOUT", timeout),
		RecycleSlowSegments:        envBool(prefix+"_RECYCLE_SLOW_SEGMENTS", source == "modis" || source == "viirs" || source == "earthcare"),
		LowThroughput: LowThroughputPolicy{
			Profile:             profile,
			Enabled:             envBool(prefix+"_LOW_THROUGHPUT_ENABLED", lowThroughputDefault),
			StartupGrace:        envDuration(prefix+"_LOW_THROUGHPUT_STARTUP_GRACE", grace),
			Window:              envDuration(prefix+"_LOW_THROUGHPUT_WINDOW", window),
			Sustain:             envDuration(prefix+"_LOW_THROUGHPUT_SUSTAIN", sustain),
			FloorBytesPerSecond: envInt64(prefix+"_LOW_THROUGHPUT_FLOOR_BPS", floor, 1, 1<<40),
			BaselineFraction:    envFloat(prefix+"_LOW_THROUGHPUT_BASELINE_FRACTION", fraction, 0.01, 1),
		},
		AuthRef: access.DefaultCredentialKind(),
	}
}

func env(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func envBool(name string, fallback bool) bool {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}
func envInt(name string, fallback, minimum, maximum int) int {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < minimum || parsed > maximum {
		return fallback
	}
	return parsed
}
func envInt64(name string, fallback, minimum, maximum int64) int64 {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed < minimum || parsed > maximum {
		return fallback
	}
	return parsed
}
func envFloat(name string, fallback, minimum, maximum float64) float64 {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil || parsed < minimum || parsed > maximum {
		return fallback
	}
	return parsed
}
func envDuration(name string, fallback time.Duration) time.Duration {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}
