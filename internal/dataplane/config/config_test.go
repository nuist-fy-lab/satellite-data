package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGOESAdaptiveTransferDefaults(t *testing.T) {
	t.Setenv("SATDOWN_GOES_INITIAL_TRANSFER_CONCURRENCY", "")
	t.Setenv("SATDOWN_GOES_TRANSFER_CONCURRENCY", "")
	cfg := Load()
	for _, p := range cfg.Providers {
		if p.SourceID == "goes" {
			if p.InitialTransferConcurrency != 4 || p.TransferConcurrency != 8 {
				t.Fatalf("invalid GOES defaults: %+v", p)
			}
			if !p.LowThroughput.Enabled ||
				p.LowThroughput.StartupGrace != 30*time.Second ||
				p.LowThroughput.Window != 30*time.Second ||
				p.LowThroughput.Sustain != 45*time.Second ||
				p.LowThroughput.FloorBytesPerSecond != 64<<10 ||
				p.LowThroughput.BaselineFraction != 0.15 {
				t.Fatalf("invalid GOES low-throughput defaults: %+v", p.LowThroughput)
			}
			return
		}
	}
	t.Fatal("GOES transfer worker missing")
}

func TestIASIUsesTheSharedEUMETSATCredentialRoute(t *testing.T) {
	t.Setenv("SATDOWN_IASI_ENABLED", "")
	t.Setenv("SATDOWN_IASI_TRANSFER_CONCURRENCY", "")
	for _, p := range Load().Providers {
		if p.SourceID != "iasi" {
			continue
		}
		if !p.Enabled || p.AuthRef != "eumetsat" || p.InitialTransferConcurrency != 2 || p.TransferConcurrency != 2 {
			t.Fatalf("unexpected IASI worker configuration: %+v", p)
		}
		return
	}
	t.Fatal("IASI transfer worker missing")
}

func TestIASINGUsesTheSharedEUMETSATCredentialRoute(t *testing.T) {
	t.Setenv("SATDOWN_IASI_NG_ENABLED", "")
	t.Setenv("SATDOWN_IASI_NG_TRANSFER_CONCURRENCY", "")
	for _, p := range Load().Providers {
		if p.SourceID != "iasi-ng" {
			continue
		}
		if !p.Enabled || p.AuthRef != "eumetsat" || p.InitialTransferConcurrency != 2 || p.TransferConcurrency != 2 {
			t.Fatalf("unexpected IASI-NG worker configuration: %+v", p)
		}
		return
	}
	t.Fatal("IASI-NG transfer worker missing")
}

func TestLowThroughputPolicyCanBeOverriddenPerProvider(t *testing.T) {
	t.Setenv("SATDOWN_GOES_LOW_THROUGHPUT_ENABLED", "false")
	t.Setenv("SATDOWN_GOES_LOW_THROUGHPUT_STARTUP_GRACE", "45s")
	t.Setenv("SATDOWN_GOES_LOW_THROUGHPUT_WINDOW", "20s")
	t.Setenv("SATDOWN_GOES_LOW_THROUGHPUT_SUSTAIN", "1m")
	t.Setenv("SATDOWN_GOES_LOW_THROUGHPUT_FLOOR_BPS", "131072")
	t.Setenv("SATDOWN_GOES_LOW_THROUGHPUT_BASELINE_FRACTION", "0.25")
	for _, p := range Load().Providers {
		if p.SourceID == "goes" {
			policy := p.LowThroughput
			if policy.Enabled ||
				policy.StartupGrace != 45*time.Second ||
				policy.Window != 20*time.Second ||
				policy.Sustain != time.Minute ||
				policy.FloorBytesPerSecond != 131072 ||
				policy.BaselineFraction != 0.25 {
				t.Fatalf("GOES low-throughput overrides not applied: %+v", policy)
			}
			return
		}
	}
	t.Fatal("GOES transfer worker missing")
}

func TestInitialTransferConcurrencyNeverExceedsCeiling(t *testing.T) {
	t.Setenv("SATDOWN_GOES_TRANSFER_CONCURRENCY", "3")
	t.Setenv("SATDOWN_GOES_INITIAL_TRANSFER_CONCURRENCY", "8")
	for _, p := range Load().Providers {
		if p.SourceID == "goes" {
			if p.InitialTransferConcurrency != 3 || p.TransferConcurrency != 3 {
				t.Fatalf("GOES concurrency was not clamped to ceiling: %+v", p)
			}
			return
		}
	}
	t.Fatal("GOES transfer worker missing")
}

func TestVerificationConcurrencyDefaultsToTenPerProvider(t *testing.T) {
	for _, p := range Load().Providers {
		key := "SATDOWN_" + strings.ToUpper(strings.ReplaceAll(p.SourceID, "-", "_")) + "_VERIFY_CONCURRENCY"
		t.Setenv(key, "")
	}
	for _, p := range Load().Providers {
		if p.VerifyConcurrency != 10 {
			t.Errorf("%s verification concurrency = %d, want 10", p.SourceID, p.VerifyConcurrency)
		}
	}
	t.Setenv("SATDOWN_IASI_NG_VERIFY_CONCURRENCY", "4")
	for _, p := range Load().Providers {
		want := 10
		if p.SourceID == "iasi-ng" {
			want = 4
		}
		if p.VerifyConcurrency != want {
			t.Errorf("%s verification concurrency = %d, want %d", p.SourceID, p.VerifyConcurrency, want)
		}
	}
}

func TestMODISAdaptiveFourToEightAndComparedRecyclingPolicies(t *testing.T) {
	for _, tc := range []struct {
		profile                string
		grace, window, sustain time.Duration
		floor                  int64
		fraction               float64
	}{
		{"conservative", 90 * time.Second, 60 * time.Second, 120 * time.Second, 64 << 10, 0.12},
		{"normal", 45 * time.Second, 30 * time.Second, 45 * time.Second, 128 << 10, 0.25},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			t.Setenv("SATDOWN_MODIS_LOW_THROUGHPUT_PROFILE", tc.profile)
			// The previously compared policies remain opt-in for controlled
			// experiments; mandatory low-speed recycling is unsafe during
			// sustained LAADS-wide low throughput.
			t.Setenv("SATDOWN_MODIS_LOW_THROUGHPUT_ENABLED", "true")
			t.Setenv("SATDOWN_MODIS_TRANSFER_CONCURRENCY", "")
			for _, p := range Load().Providers {
				if p.SourceID != "modis" {
					continue
				}
				if p.InitialTransferConcurrency != 4 || p.TransferConcurrency != 8 || !p.LowThroughput.Enabled ||
					p.LowThroughput.Profile != tc.profile || p.LowThroughput.StartupGrace != tc.grace ||
					p.LowThroughput.Window != tc.window || p.LowThroughput.Sustain != tc.sustain ||
					p.LowThroughput.FloorBytesPerSecond != tc.floor || p.LowThroughput.BaselineFraction != tc.fraction {
					t.Fatalf("wrong MODIS adaptive/profile config: %+v", p)
				}
				return
			}
			t.Fatal("MODIS missing")
		})
	}
}

func TestMODISDoesNotRecycleAllSlowButProgressingStreamsByDefault(t *testing.T) {
	t.Setenv("SATDOWN_MODIS_LOW_THROUGHPUT_ENABLED", "")
	for _, provider := range Load().Providers {
		if provider.SourceID == "modis" {
			if provider.LowThroughput.Enabled || provider.InitialTransferConcurrency != 4 || provider.TransferConcurrency != 8 {
				t.Fatalf("unsafe LAADS watchdog or wrong adaptive limits: %+v", provider)
			}
			return
		}
	}
	t.Fatal("MODIS source missing")
}

func TestMODISMultipleEgressRoutesUseAbsoluteThroughputFloor(t *testing.T) {
	file := filepath.Join(t.TempDir(), "egress.json")
	data := []byte(`{"routes":[
		{"id":"first","proxy":"socks5://127.0.0.1:10001","public_ip":"192.0.2.1"},
		{"id":"second","proxy":"socks5://127.0.0.1:10002","public_ip":"192.0.2.2"}
	]}`)
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SATELLITE_DOWNLOAD_EGRESS_FILE", file)
	t.Setenv("SATDOWN_MODIS_LOW_THROUGHPUT_ENABLED", "true")
	t.Setenv("SATDOWN_MODIS_LOW_THROUGHPUT_FLOOR_BPS", "8192")
	cfg := Load()
	if cfg.EgressConfigError != nil || cfg.EgressUniqueIPs != 2 {
		t.Fatalf("egress config: unique IPs=%d err=%v", cfg.EgressUniqueIPs, cfg.EgressConfigError)
	}
	for _, p := range cfg.Providers {
		if p.SourceID == "modis" {
			if !p.LowThroughput.Enabled || p.LowThroughput.FloorBytesPerSecond != 8192 || p.LowThroughput.BaselineFraction != 0 {
				t.Fatalf("MODIS must use the configured floor across distinct routes: %+v", p.LowThroughput)
			}
			return
		}
	}
	t.Fatal("MODIS source missing")
}

func TestERA5WorkerUsesCentreIPC(t *testing.T) {
	cfg := Load()
	for _, p := range cfg.Providers {
		if p.SourceID == "era5" {
			if !p.Enabled || p.InitialTransferConcurrency != 2 || p.TransferConcurrency != 2 || p.AuthRef != "cds" {
				t.Fatalf("invalid ERA5 defaults: %+v", p)
			}
			return
		}
	}
	t.Fatal("ERA5 transfer worker missing")
}

func TestArchiveSharingDefaultAndOptOut(t *testing.T) {
	t.Setenv("SATDOWN_ARCHIVE_GROUP_WRITABLE", "")
	if !Load().ArchiveGroupWritable {
		t.Fatal("default archive must allow group write and public read")
	}
	t.Setenv("SATDOWN_ARCHIVE_GROUP_WRITABLE", "false")
	if Load().ArchiveGroupWritable {
		t.Fatal("explicit private archive policy must be respected")
	}
}

func TestLoadUsesXDGRunTimeForIPC(t *testing.T) {
	home := t.TempDir()
	runtime := filepath.Join(t.TempDir(), "run")
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", runtime)
	t.Setenv("SATDOWN_SOCKET", "")
	t.Setenv("SATDOWN_CENTRAL_SOCKET", "")
	t.Setenv("SATDOWN_ARCHIVE_EVENT_SOCKET", "")

	cfg := Load()
	if want := filepath.Join(runtime, "satellite-data-downloader", "downloader.sock"); cfg.SocketPath != want {
		t.Fatalf("SocketPath=%q want %q", cfg.SocketPath, want)
	}
	if want := filepath.Join(runtime, "satellite-data", "central.sock"); cfg.CentralSocket != want {
		t.Fatalf("CentralSocket=%q want %q", cfg.CentralSocket, want)
	}
	if want := filepath.Join(runtime, "satellite-data", "archive-events.sock"); cfg.ArchiveEventSocket != want {
		t.Fatalf("ArchiveEventSocket=%q want %q", cfg.ArchiveEventSocket, want)
	}
	if want := filepath.Join(home, ".local", "state", "satellite-data-downloader", "downloader.sqlite3"); cfg.DBPath != want {
		t.Fatalf("DBPath=%q want %q", cfg.DBPath, want)
	}
}

func TestLoadFallsBackToHomeStateForIPC(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("SATDOWN_SOCKET", "")
	t.Setenv("SATDOWN_CENTRAL_SOCKET", "")
	t.Setenv("SATDOWN_ARCHIVE_EVENT_SOCKET", "")

	cfg := Load()
	root := filepath.Join(home, ".local", "state")
	if want := filepath.Join(root, "satellite-data-downloader", "downloader.sock"); cfg.SocketPath != want {
		t.Fatalf("SocketPath=%q want %q", cfg.SocketPath, want)
	}
	if want := filepath.Join(root, "satellite-data", "central.sock"); cfg.CentralSocket != want {
		t.Fatalf("CentralSocket=%q want %q", cfg.CentralSocket, want)
	}
	if want := filepath.Join(root, "satellite-data", "archive-events.sock"); cfg.ArchiveEventSocket != want {
		t.Fatalf("ArchiveEventSocket=%q want %q", cfg.ArchiveEventSocket, want)
	}
}

func TestLoadAlignsDefaultArchiveRootAndExpandsSystemdHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("SATDOWN_ARCHIVE_ROOT", "")
	t.Setenv("SATDOWN_DB", "%h/.local/state/satellite-data-downloader/downloader.sqlite3")

	cfg := Load()
	if want := filepath.Join(home, ".local", "share", "satellite-data", "archive"); cfg.ArchiveRoot != want {
		t.Fatalf("ArchiveRoot=%q want %q", cfg.ArchiveRoot, want)
	}
	if want := filepath.Join(home, ".local", "state", "satellite-data-downloader", "downloader.sqlite3"); cfg.DBPath != want {
		t.Fatalf("DBPath=%q want %q", cfg.DBPath, want)
	}
}

func TestLAADSSegmentRecycling(t *testing.T) {
	for _, source := range []string{"MODIS", "VIIRS", "ERA5", "EARTHCARE"} {
		t.Setenv("SATDOWN_"+source+"_RECYCLE_SLOW_SEGMENTS", "")
	}
	for _, p := range Load().Providers {
		if p.RecycleSlowSegments != (p.SourceID == "modis" || p.SourceID == "viirs" || p.SourceID == "earthcare") {
			t.Fatal(p.SourceID)
		}
	}
	t.Setenv("SATDOWN_VIIRS_RECYCLE_SLOW_SEGMENTS", "false")
	for _, p := range Load().Providers {
		if p.SourceID == "viirs" && p.RecycleSlowSegments {
			t.Fatal("override ignored")
		}
	}
}

func TestEarthCAREUsesAdaptiveHTTPDefaults(t *testing.T) {
	for _, p := range Load().Providers {
		if p.SourceID == "earthcare" {
			if p.MinimumTransferConcurrency != 4 || p.InitialTransferConcurrency != 4 || p.TransferConcurrency != 4 || p.SegmentSizeBytes != 32<<20 || !p.LowThroughput.Enabled || !p.RecycleSlowSegments ||
				p.LowThroughput.StartupGrace != 20*time.Second || p.LowThroughput.Window != 20*time.Second ||
				p.LowThroughput.Sustain != 20*time.Second || p.LowThroughput.FloorBytesPerSecond != 512<<10 {
				t.Fatalf("unexpected EarthCARE transfer defaults: %+v", p)
			}
			return
		}
	}
	t.Fatal("EarthCARE worker missing")
}

func TestDownloadConfigFileOverridesUnifiedParameters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "download-parameters.json")
	data := `{
  "version": 1,
  "providers": {
    "earthcare": {
      "initial_transfer_concurrency": 4,
      "transfer_concurrency": 4,
      "verify_concurrency": 6,
      "request_timeout": "17m",
      "segment_size_bytes": 33554432,
      "recycle_slow_segments": true,
      "low_throughput": {
        "profile": "stable",
        "enabled": true,
        "startup_grace": "25s",
        "window": "30s",
        "sustain": "35s",
        "floor_bytes_per_second": 524288,
        "baseline_fraction": 0.2
      }
    }
  }
}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SATDOWN_DOWNLOAD_CONFIG_FILE", path)
	cfg := Load()
	if cfg.DownloadConfigError != nil {
		t.Fatal(cfg.DownloadConfigError)
	}
	for _, p := range cfg.Providers {
		if p.SourceID != "earthcare" {
			continue
		}
		if p.InitialTransferConcurrency != 4 || p.TransferConcurrency != 4 || p.VerifyConcurrency != 6 ||
			p.MinimumTransferConcurrency != 4 || p.RequestTimeout != 17*time.Minute || p.SegmentSizeBytes != 32<<20 ||
			p.LowThroughput.Profile != "stable" || p.LowThroughput.StartupGrace != 25*time.Second ||
			p.LowThroughput.Window != 30*time.Second || p.LowThroughput.Sustain != 35*time.Second ||
			p.LowThroughput.FloorBytesPerSecond != 512<<10 || p.LowThroughput.BaselineFraction != 0.2 {
			t.Fatalf("unified download override was not applied: %+v", p)
		}
		return
	}
	t.Fatal("EarthCARE provider missing")
}

func TestDownloadConfigFileRejectsUnknownProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "download-parameters.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"providers":{"unknown":{"transfer_concurrency":4}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SATDOWN_DOWNLOAD_CONFIG_FILE", path)
	if cfg := Load(); cfg.DownloadConfigError == nil {
		t.Fatal("unknown provider should reject the normalized parameter file")
	}
}
