# Central Access Ownership

`satellite-data` owns all provider credentials, accounts, proxies, expiry metadata,
authentication and the AES-GCM Vault. `satellite-data-downloader` owns only task
queues, transfers, verification and archive promotion. It no longer reads tokens
from environment variables or opens a master key.

The CLI controls centre operations including download tasks, catalogue queries,
administrator-owned ERA5 requests and access profiles. The centre holds all
provider secrets and handles upstream authentication. The download workers
transfer files through the centre. The CLI uses metadata and references for
credentials and proxies.

The CLI authenticates only with a Satellite API Key created on the web page.
`GET/POST/DELETE /api/v1/me/api-keys` are owner-web-session-only; mutations
also require `X-Satellite-Action: 1` and reject foreign origins. The full Key is
returned once with `Cache-Control: no-store`. Only its SHA-256 digest and public
ID are stored; list responses contain no Secret. Revocation and disabling an
owner take effect at the next request. Administrator keys can manage access
profiles through the CLI access API. API key management and changes to the
credential and proxy stores require a portal session. The CLI uses
`satellite config set` for hidden input and private `0600` configuration, sends
Bearer authorization only to the configured centre and never follows redirects.

## CLI access profiles

An administrator's CLI API key can list credential and proxy references and
create, update or delete access profiles for any supported source.

```sh
satellite access list --json
satellite access save --source cloudsat --alias "CloudSat archive" --credential 10 --proxy-mode fixed --proxy 3
satellite access save --id 21 --source cloudsat --alias "CloudSat archive" --credential 10 --proxy-mode fixed --proxy 3 --enabled=false
satellite access delete --id 21
```

Use the IDs returned by the list and save commands. Supply the desired routing
settings when editing a profile. Omitting `--credential` retains the saved
credential on an existing authenticated profile. A fixed proxy requires
`--proxy-mode fixed --proxy ID`. Deleting a profile leaves the saved credential
and proxy available to other profiles.

## EarthCARE credentials

Bind separate access profiles for ESA MAAP and JAXA G-Portal to the EarthCARE
source. MAAP uses its existing offline token. G-Portal requires the account
username and private key generated in **User account services**. Add the key
through **数据访问 → 凭据 → JAXA G-Portal SSH 凭据**.
See the [EarthCARE product comparison](earthcare-distributors.md).

## Earthdata credentials for MODIS and VIIRS

In **数据访问 → 访问配置**, add a MODIS or VIIRS profile and select an
Earthdata credential. Manage its token and expiry under **凭据**. The
same Vault entry can also be referenced by CALIPSO.

For each MODIS or VIIRS fetch, the centre prefers a bound LAADS token for
the native archive and a bound Earthdata token for the LAADS Earthdata
Cloud endpoint. Within each credential kind, account priority and rotation
still apply. An expired Earthdata token is skipped for MODIS and VIIRS.
The catalogue still prefers native archive links when both links are
available. Earthdata Login must authorize the account for the LAADS
application before a Cloud download can succeed.

## GPM access through GES DISC

GPM Core Observatory and IMERG collection discovery uses the public NASA CMR
catalogue, with a separate product key for each CMR collection version. Native
HDF5 and NetCDF files are downloaded from `data.gesdisc.earthdata.nasa.gov`.
IMERG has half-hourly and daily Early, Late and Final products, plus monthly
Final. Availability comes from the individual collections' CMR records.

In **数据访问 → 访问配置**, add a GPM profile and select an existing Earthdata
credential or create one. The credential can be shared with other Earthdata
profiles. The Earthdata Login account must
[authorize the GES DISC archive application](https://urs.earthdata.nasa.gov/documentation/for_users/how_to_preauth_app)
before downloading. Saved tokens stay in the central Vault.

## Google Earth Engine service accounts

In **数据访问 → 凭据 → 新增凭据**, choose **Google Earth Engine 服务账号**
and select the service account JSON key file. The optional run project
overrides the project in the key. **验证 GEE** verifies access by running
a constant expression in the registered project. Use a project with the
Earth Engine API enabled and grant the service account permission to run
computations. The JSON key is stored in the central Vault.

Operators can use `satellited --import-gee-credential <alias>` with the
key file on standard input to provision and check a credential through
the same vault. Set `SATELLITE_GEE_PROXIES` to the comma-separated loopback
SOCKS5 URLs for the independent VWAN-to-proxy relay connections in the
control-plane environment. For one listener, `SATELLITE_GEE_PROXY` is also
supported. OAuth, credential checks, health probes and raster downloads
require one of those proxies. Raster downloads reuse HTTP/1.1 connections
by relay, retry temporary failures and report bytes in the ERA5 outlet
counters. The scheduler allows up to 36 concurrent raster requests per
service and 10 per relay. Keep the combined requests from applications using
the same project within its Earth Engine quota.

**运行监控 → Google 服务连通性** reports the latest status, response time
and check time for Google OAuth and the Earth Engine API. The checks run once
per minute over the GEE route and validate the endpoints' unauthenticated
responses. Use **验证 GEE** to test the saved account's project permissions.

## Copernicus Sentinel access through CDSE

The Sentinel source uses the public [Copernicus Data Space OData catalogue](https://documentation.dataspace.copernicus.eu/APIs/OData.html)
for standard products from Sentinel-1C/D, Sentinel-2A/B/C, Sentinel-3A/B,
Sentinel-5P and Sentinel-6A/B. The product calendar uses OData sensing start
and end times, and product packages retain their official names. SAFE, SEN3
and SEN6 packages are archived as ZIP files. TROPOMI files remain NetCDF.

In **数据访问 → 访问配置**, bind a **Copernicus Data Space 账号** credential to
**Copernicus Sentinel**. Use a CDSE account that permits the documented
non-interactive username/password token exchange. The central Vault stores
the credential and refreshes the download tokens. The Sentinel download
worker defaults to two concurrent transfers across all egress routes.

## RN SOCKS5 for MODIS

The centre can create the disabled `RN-SOCKS5-MODIS` preset with
`satellited -ensure-rn-modis-proxy`. The preset is scoped only to `modis`, points
to `rn.fyzure.fyi:18423`, and does not change the existing MODIS account route.
The endpoint is encrypted in the central vault; the preset starts disabled so
downloads continue to use the current direct route.

To configure it, open **Access → IP Proxy Pool** and edit `RN-SOCKS5-MODIS`.
Enter the proxy username and password in their separate fields, or provide the
complete URL `socks5://USERNAME:PASSWORD@rn.fyzure.fyi:18423`. Enable the proxy
and save. Then edit the MODIS access profile and select **Fixed** with
`RN-SOCKS5-MODIS`. Select **Direct** to return MODIS to its direct route. The
username and password remain write-only and encrypted at rest.

Production reuses NSMC's `users` records for the portal password. Satellite owns
separate `satellite_api_keys` and `satellite_web_sessions` tables and distinct
token namespaces. NSMC Keys/sessions cannot be listed, authenticated or revoked
through Satellite, even by rewriting a token prefix. Existing NSMC sessions and
Keys are left untouched. Old Satellite access-page cookies must log in once at
the new portal entry; thereafter the credential page uses that same session.

ERA5 job submission and polling also accept Satellite CLI Keys belonging to an
enabled administrator. Nonadmin Keys remain read-only for ordinary operational
routes and cannot read CDS jobs; even admin Keys cannot manage credentials or
Keys. CDS provider credentials never leave the centre. A CLI result displays
asset metadata without printing the signed download URL.

The entire web portal is session-protected, not just the access page. The
`/login` page and login assets are public; unauthenticated pages redirect there
and data APIs return 401. Login is at `/api/v1/auth/login` (or `POST /login`),
session status at `/api/v1/auth/session`, and logout at `/api/v1/auth/logout`.
`/api/v1/access/*` uses that same portal session, requires the administrator
role and rejects cross-origin mutations; it does not ask for a second password.
Legacy access-login endpoints remain compatible aliases. Secret values are write-only.
Use Data Access to bind a CDS token to ERA5 and an ADS token to CAMS EAC4. Accept the dataset licence in the corresponding Copernicus portal.

Configuration (choose production paths explicitly):

- Centre: `SATELLITE_ACCESS_DB=/var/lib/satellite-data/access.sqlite3`
- Centre: `SATELLITE_ACCESS_MASTER_KEY=/etc/satellite-data/master.key`
- Both processes: centre `SATELLITE_CENTRAL_SOCKET` and downloader
  `SATDOWN_CENTRAL_SOCKET`, e.g. `/run/satellite-data/central.sock`

The socket is `0600`; both daemons must run as the same trusted service user.
When `XDG_RUNTIME_DIR` is available, both projects default their local IPC
sockets beneath that node-local directory. Do not place Unix sockets in a
shared HOME/state filesystem such as GPFS or NFS: another node can otherwise
unlink the pathname while the original process still holds the listener open.
On shared-HOME clusters, also pin the user services to the intended service
host. The c2ln1 deployment uses the drop-ins under
`deploy/systemd/c2ln1/` for that purpose.

The private fetch endpoint accepts only provider-allowlisted HTTPS asset URLs,
injects authentication centrally and streams the original status, Range, ETag
and content headers. No credentials or proxy passwords are returned to the
downloader. The centre must be reachable even for anonymous provider downloads.

## Coordinated Migration

Deploy only the matching, cloud-verified release artifacts. Do not rebuild on
the server. This change does not auto-migrate, auto-deploy or delete old data.

1. Keep both previous release binaries and service configurations for rollback.
2. Stop centre and downloader, and take local protected backups of the legacy
   SQLite database (including WAL state) and master key. Do not copy Secrets
   across machines or print them. Keep the original legacy database/key.
3. Set the centre paths above and import on the machine that already has the
   legacy files. The destination access database must be empty:

   ```sh
   /opt/satellite-data/satellited -migrate-access \
     -legacy-access-db "$HOME/.local/state/satellite-data-downloader/downloader.sqlite3" \
     -legacy-access-key "$HOME/.config/satellite-data-downloader/master.key"
   ```

   Only paths are arguments. The importer reads the source in read-only mode,
   decrypts in memory, re-encrypts under the centre key, preserves item IDs and
   commits all records atomically. A nonempty target or invalid payload aborts
   without overwriting anything. Counts, never Secret values, are reported.
4. Remove old token environment entries from active service configuration;
   credentials that only existed in environment files must be entered through
   the centre access page by their owner. Do not paste values into commands.
5. Start centre first, then downloader. Validate both systemd services,
   processes, sockets, health checks, access pools and one actual resumable
   transfer; inspect recent logs for new errors.

## Rollback

Stop both daemons, restore the previous binaries and service configuration,
then start the previous centre/downloader pair using the untouched legacy
database and key. Queue tables retain their existing layout. The new centre
access database/key should be retained separately, not copied into the old
downloader database. Do not remove either key until rollback is no longer needed.

## On-demand reanalysis orders

The ERA5 hourly archive groups observations by variable and UTC date in
`Satellite_DATA/era5/{SingleLayer,PressureLayer}/<code>/<YYYY>/YYYYMMDD.<code>.nc`.
The daily archive uses the global 0.25° grid (721 × 1440). Existing
481-row fields retain their original values between 60°S and 60°N. Earth
Engine requests just the two missing 120-row strips for these fields.
`archive_source` tracks the centre and `archive_polar_source` tracks both
caps. Only global fields count toward the calendar. Daily CDS jobs use
global GRIB in `.cds-staging/<job-id>/`. Within a calendar month, variables
with matching missing dates, UTC hours and levels can share one request.
At each free CDS slot the planner compares balanced variable and day partitions
of the earliest gap, keeping each request within 120,000 fields. Explicit size
rejections split variables first, then days.

The planner uses the latest 16 ready batches for the collection, filtering
for global GRIB. It takes stage medians for queue seconds per job and
processing, transfer and archive seconds per field. With fewer than three
observations at a stage, two seed values stabilize its median (7,457 seconds
in queue and 0.114, 0.268 and 0.2 seconds per field respectively).
Transfer time represents shared bandwidth. Archive time includes the wait
between download completion and publication.

The score adds the simulated time to drain the current blocks and the
bottleneck stage load for each additional active order-month. This estimates
long-run throughput using the current gaps as a proxy for future months.
Only the first batch is reserved. Later decisions use updated observations
and coverage. Accepted jobs and GEE reservations remain in place.

The worker checks the complete set of fields before writing any day. After atomic
NetCDF publication and a durable cleanup checkpoint, the worker removes
only that job's staged file. Ordinary non-daily orders keep their format. Orders from the hourly
ERA5 form extend these files and skip existing combinations of hour and level.
Eligible fields use Earth Engine first. The CDS receives only outstanding
selections. A coverage variable in each NetCDF records which slots have data.
The daily ERA5 pipelines admit up to 64 GEE batches and one upstream CDS request across
hourly single-level and pressure-level orders. GEE uses the supported cells
of a pressure-level request and CDS plans the remaining pressure levels on a
separate cursor. A GEE batch that needs CDS fallback releases its GEE slot
and waits for a CDS slot. Existing upstream jobs keep their original selections.
A successful CDS result releases the upstream slot as soon as its state is
persisted. Up to two result transfers (including verification) and one daily
archive merge can run alongside the next upstream request. Only a successful
merge completes the batch.

`GET /api/v1/downloads/{id}?details=1` returns `cds_timings` for active and
finished daily CDS jobs. Times are UTC. `submitted_at`, `running_at` and
`ready_at` use CDS creation, start and finish timestamps when available,
otherwise the first observed acceptance, running and successful states.
Polling every 15 seconds can miss a short running phase. Missing times,
including unavailable historical data, are omitted. `download_started_at`
records the first transfer attempt, `download_finished_at` the successful
transfer before verification, and `archived_at` the completed daily merge.
The download interval includes retries. The interval from download completion
to archive completion includes verification and waiting for the merge worker.

For GEE failures, inspect `$XDG_STATE_HOME/satellite-data/era5-gee-failures.jsonl`
(default `~/.local/state/satellite-data/era5-gee-failures.jsonl`) on the control
plane. The journal rotates at 16 MiB and retains three previous files (.1 to .3).
Group entries by order_id and batch_id. Each failed raster attempt records the
UTC observation hours, variable, levels, route, HTTP status when available and
reason code. A retry can recover; only `cds_fallback` lists the hours passed
back to CDS. Batch-level failures such as OAuth and archive errors are separate.

On the control-plane host, set `SATELLITE_ERA5_DAILY_PYTHON` to Python 3.11+
with NumPy, netCDF4 and ecCodes (Python package `eccodes`). `SATELLITE_ERA5_DAILY_ROOT` can override the default
`era5` subdirectory of the satellite archive. The control plane retains the
GEE key and OAuth exchange.

Use the reanalysis page or `POST /api/v1/downloads` for durable ERA5, ERA5-Land
and CAMS EAC4 archive orders. The API accepts a half-open UTC date range and
data-only inputs. Monthly means use complete UTC months. CAMS EAC4 accepts
single-level, pressure-level or model-level selections in separate orders. ADS
uses `netcdf_zip` for NetCDF. The centre archives the returned ZIP and records
the request variables, levels, area, times and dates for the inventory.

The centre batches hourly and three-hourly orders within a calendar month.
ERA5 groups consecutive days with identical missing fields up to the month
boundary, subject to field limits and the process date schema. Only CAMS
also applies a local uncompressed grid-volume target. Sources use
their own processes and credentials. See the [CDS efficiency guidance][cds]
and [ADS documentation][ads] for upstream limits and formats.

Before each execution POST, the centre persists a checkpoint. Accepted jobs
are bound to their original source, account and credential fingerprint.
After restart, the centre polls those jobs again. If the POST outcome is
uncertain, the order records the error for review. The downloader receives a
stable job reference resolved over the private socket. Upstream credentials
stay on the API hosts, and asset transfers can resume independently.
The order completes after verification and archive promotion.

Administrator keys can also submit and inspect raw CDS jobs through
`/api/v1/era5/requests` or `satellite era5`. Deploy matching control-plane
and downloader builds to enable CAMS transfers. The CAMS worker uses the common archive root.


[cds]: https://confluence.ecmwf.int/spaces/CKB/pages/174856258/Climate+Data+Store+CDS+documentation
[ads]: https://confluence.ecmwf.int/pages/viewpage.action?pageId=462880874
