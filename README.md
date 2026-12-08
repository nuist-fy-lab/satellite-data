# Satellite Data

**English** | [简体中文](README.zh-CN.md)

Unified multi-satellite scientific data discovery, ordering, archive indexing, and synchronization service for [`nuist-fy-lab`](https://github.com/nuist-fy-lab).

## Overview

`satellite-data` provides a central web portal, HTTP API, and thin CLI (`satellite`) for discovering, ordering, and indexing multi-source earth observation and reanalysis datasets.

The unified monorepo cleanly separates **catalogue discovery & order management** from **bulk data transfer** across cooperating local processes:

- **`satellited`**: Manages official product catalogues, availability calendars, local archive indexing (SQLite or PostgreSQL), provider credentials/routes, and persistent acquisition orders.
- **`satellite-data-downloader`**: Consumes approved asset tasks over a local Unix socket (`$XDG_RUNTIME_DIR`) and handles provider-isolated resumable downloads, checksum verification, staging, and atomic archive promotion.
- **`satellite-checksum-sidecar`**: Independently audits historical archived granules against official upstream checksums at throttled I/O rates without blocking live downloads.
- **`satellite` (thin CLI)**: Submits orders and queries catalogue or task status via Bearer API keys—never storing upstream provider credentials or executing transfers locally.

```text
Browser / satellite CLI
          │
          │ HTTPS (Session / CLI API Key)
          ▼
     satellited ◄───────────► SQLite (state & archive index)
          │
          │ Local Unix Sockets (tasks / routes / completion events)
          ▼
satellite-data-downloader ──► Verified Scientific Archive
```

## Supported Data Sources

All providers use official cloud object stores, STAC/CMR catalogues, or authenticated APIs—avoiding retired FTP endpoints and HTML scraping.

| Source | Products / Instruments | Discovery & Transfer Mechanism |
| :--- | :--- | :--- |
| **GOES-16 / 17 / 18 / 19** | ABI L1b / L2 | NOAA NODD object hierarchy (Google Cloud Storage primary) |
| **Himawari-8 / 9** | AHI Full-Disk / Target | NOAA NODD anonymous S3 |
| **MODIS (Terra / Aqua)** | Collection 6.1 / 7 L1B & L2 | LAADS API v2 catalogue + token-authenticated resumable HTTPS |
| **VIIRS (SNPP / NOAA-20 / 21)** | L1B & L2 science products | NASA CMR / LAADS + Earthdata Cloud HTTPS |
| **MTG (Meteosat-12)** | FCI | EUMETSAT Data Store OpenSearch + OAuth2 |
| **IASI / Metop-A, -B, -C** | L1C spectra / principal components, L2 sounding and trace-gas profiles, instrument noise covariance | EUMETSAT Data Store Browse / OpenSearch + OAuth2 |
| **IASI-NG / Metop-SG-A1** | Pre-operational global L1C calibrated spectral radiance | EUMETSAT Data Store Browse / OpenSearch + OAuth2 |
| **EarthCARE** | L1 / L2 orbits | ESA MAAP STAC + OIDC-protected HTTPS |
| **CALIPSO** | CALIOP L1 / L2 | NASA CMR + Earthdata Login ASDC HTTPS |
| **GPM** | Core Observatory DPR, GMI, combined products, and IMERG Early, Late and Final | NASA CMR + Earthdata Login GES DISC HTTPS |
| **Copernicus Sentinel** | Sentinel-1C/D SAR, Sentinel-2 MSI, Sentinel-3 OLCI/SLSTR/SRAL and synergy, Sentinel-5P TROPOMI, Sentinel-6 Poseidon-4 and AMR-C | Copernicus Data Space OData + OAuth2 HTTPS |
| **CloudSat** | 2B-GEOPROF / CPR | CIRA DPC THREDDS catalogue + authenticated HTTPServer |
| **ERA5 / ERA5-Land** | Hourly & monthly single/pressure levels | Copernicus CDS STAC catalogue + asynchronous subset retrieval |
| **CAMS EAC4** | Three-hourly atmospheric composition reanalysis on single, pressure and model levels | Copernicus ADS STAC catalogue and asynchronous subset retrieval |

## Key Capabilities

- **Download Tasks & Three-Layer Deduplication**: Submit up to 32 products once, with independent observation intervals, calendar periods, scan times and bands. The centre schedules them automatically. Deduplication covers identical user submissions, concurrent tasks targeting the same upstream asset, and verified archived files. See [product time selection](docs/download-tasks.md).
- **Automated Availability Calendar & Archive Indexing**: Tracks daily and sub-daily band/slot coverage across fixed-cadence geostationary grids and event-based overpass timelines. Background indexers incrementally reconcile local filesystem changes and upstream availability with adaptive per-provider rate pacing.
- **Centralized Credential & Route Governance**: Upstream tokens, OAuth2/OIDC credentials, CDS keys, and proxy routes are encrypted at rest inside `satellited` and managed exclusively by administrators.
- **On-demand reanalysis orders.** Select variables, levels, times and area for ERA5, ERA5-Land or CAMS EAC4. The centre groups requests by UTC month, splits larger batches and archives verified results.

## CLI Usage

### 1. Configuration

Sign in to the web portal, create a CLI API Key (`satellite_v1_...`), and configure the client:

```bash
satellite config set
```

The CLI stores only the server URL and API Key in `~/.config/satellite/config.json` (`0600`). You may also override them in automated environments via `SATELLITE_SERVER` and `SATELLITE_API_KEY` (or custom path `SATELLITE_CONFIG`).

### 2. Browsing Catalogues & Querying Availability

```bash
# List available sources and search products
satellite source list
satellite product list --search temperature --json
satellite product list --source earthcare --level L2
satellite product show --product goes18:ABI-L1b-RadF

# Query official granules for a single UTC day or an interval (up to 31 days)
satellite query list --product goes18:ABI-L1b-RadF --day 2024-01-01 --band 6
satellite query list \
  --source goes18 \
  --collection goes18:ABI-L1b-RadF \
  --start 2026-09-22T09:00:00Z \
  --end 2026-09-22T10:00:00Z
```

### 3. Submitting & Monitoring Download Orders

Orders are persistent and execute asynchronously on the server; the CLI can disconnect immediately after submission.

```bash
# Single-product order with band and hourly slot filters
satellite download submit \
  --product goes18:ABI-L1b-RadF \
  --start 2023-06-01 --end 2023-06-30 \
  --band 6 --hourly

# Multi-product batch order
satellite download submit \
  --product modis:C1443536017-LAADS \
  --product goes18:ABI-L1b-RadF \
  --start 2023-05-03 --end 2023-05-10

# ERA5 subset archive order (--end is inclusive)
satellite download submit \
  --product era5:reanalysis-era5-single-levels \
  --start 2024-01-01 --end 2024-01-02 \
  --variable 2m_temperature \
  --area 32.25,118.5,32,118.75

# CAMS EAC4 single-level example, all eight UTC times in February 2020
satellite download submit \
  --product cams:cams-global-reanalysis-eac4 \
  --start 2020-02-01 --end 2020-02-29 \
  --variable particulate_matter_2.5um --variable total_aerosol_optical_depth_550nm \
  --area 26,119,21,124 --data-format netcdf_zip

# Track asynchronous orders
satellite download status --id 1 --json
satellite download batch-status --id 1
```

Use the same CAMS EAC4 dataset for a separate pressure-level order with `--pressure-level` and matching variables. Use `--inputs-file` for model levels. NetCDF results are archived as ZIP files.

> **Note**: Low-level CDS inspection commands (`satellite era5 schema|submit|status|result`) are also available for administrator keys when interacting with raw upstream CDS jobs without creating archive orders.

## HTTP API Overview

All portal pages and API endpoints require either an authenticated web session (`GET /login`) or a `Bearer` CLI API Key:

| Endpoint | Description |
| :--- | :--- |
| `GET /healthz` | Service health check |
| `GET /api/v1/sources` | List configured satellite and reanalysis providers |
| `GET /api/v1/catalog?source=<id>` | Browse stored official product catalogue |
| `GET /api/v1/search?...` | Interactive granule search (up to 7-day window) |
| `POST /api/v1/download-tasks` | Submit one task with independent settings for each product |
| `GET /api/v1/download-tasks?page=1` | List tasks, at most 30 per page |
| `GET /api/v1/archive/index-status` | Local archive scan status, year coverage, and index queue state |
| `GET /api/v1/monitor/downloads?window=1h` | Provider-isolated transfer throughput and worker metrics (`realtime` to `1w`) |
| `GET /api/v1/reanalysis/schema` | Request schema for ERA5, ERA5-Land and CAMS EAC4 |
| `GET /api/v1/reanalysis/inventory` | Local reanalysis archive inventory and request provenance |

## Repository Layout

```text
cmd/
  satellite/                   Thin user CLI
  satellited/                  Central API and embedded web daemon
  satellite-data-downloader/   Provider-isolated resumable transfer daemon
  satellite-checksum-sidecar/  Low-priority historical archive checksum auditor
internal/
  app/                         Service orchestration and provider wiring
  archiveevent/                Shared IPC contract for archive completion notifications
  central/                     Encrypted credential vault & local authorization gateway
  dataplane/                   Downloader queue, IPC server, transfer engine & worker pools
  downloadcoord/               Persistent order scheduling, deduplication and reanalysis requests
  httpapi/                     REST & SSE endpoints
  indexer/                     Archive filesystem scanner & official calendar indexer
  model/                       Source / Collection / Granule / Asset domain models
  objectstore/                 Anonymous GCS and S3 listing clients
  provider/                    Source adapters (calipso, cloudsat, copernicus, earthcare, eumetsat: MTG + IASI, goes, himawari, laads)
  state/                       SQLite & lossless PostgreSQL persistence layer
web/                           Embedded dependency-free web interface
deploy/                        Legacy systemd units, historical c2ln1 host guards & maintenance tools
docs/                          Architecture and operations documentation
```

## Deployment & Configuration

GitHub Actions tests and builds affected modules (`CGO_ENABLED=0`, `GOAMD64=v1` static binaries). `ci-latest` always contains all four binaries plus `deployment.tar.gz`: unchanged assets are reused after digest and dependency checks, with each asset's actual source commit recorded in `build-manifest.json`. See [Module CI/CD](docs/ci-cd.md) for selection rules, release verification and manual full builds. The legacy [satellite-data-downloader repository](https://github.com/nuist-fy-lab/satellite-data-downloader) is archived; development and releases use this monorepo.

Production cluster node `c2ln7` runs the service stack under the `c2ln7-satellite` Process Compose project. Use [the deployment script](docs/ci-cd.md#production-install--生产安装) to install a verified CI release. `deploy/systemd/c2ln1/` contains the legacy systemd units.

Production egress uses the node's direct connection, nine iStoreOS WAN routes, and the East-HPC proxy group. The iStoreOS paths use a single SSH hop to a scheduler-assigned HPC login node and a GOST RTCP reverse connection through the private c2ln4 relay. See [download egress transport](docs/download-egress-ssh.md) for port mappings and operational checks.

Key environment variables for `satellited`:

| Variable | Purpose | Example / Default |
| :--- | :--- | :--- |
| `SATELLITED_STATE_DB` | Central state & index SQLite database | `~/.local/state/satellite-data/state.sqlite3` |
| `SATELLITE_CENTRAL_SOCKET` | Private IPC socket shared with downloader | `$XDG_RUNTIME_DIR/satellite-data/central.sock` |
| `SATELLITED_ARCHIVE` | General satellite archive root | `/misc/nuist_data1/public_sharing/Satellite_DATA` |
| `SATELLITED_EARTHCARE_ARCHIVE` | Dedicated EarthCARE archive root | `/misc/nuist_data1/public_sharing/Satellite_DATA/earthcare` |
| `SATELLITED_ERA5_ARCHIVE` | Dedicated ERA5 archive root | `/data/archive/ERA5` |
| `SATELLITED_HIMAWARI_ARCHIVE` | Historical Himawari archive root | `/misc/nuist_data1/public_sharing/Satellite_DATA/himawari/Himawari-9/AHI/historical` |

Set `SATDOWN_ARCHIVE_ROOT` to the same general archive root. With `SATDOWN_ARCHIVE_GROUP_GEOSTATIONARY=true`, the downloader publishes GOES and Himawari data under `goes/GOES-*` and `himawari/Himawari-*` and preserves its staging layout.
