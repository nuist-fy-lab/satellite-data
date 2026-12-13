# Download egress transport: single SSH + GOST RTCP relay

On iStoreOS, Earth Engine raster transfers and CDS result transfers have
independent CRM allocations. Both use the satellite WAN scheduler with
measured per-connection throughput, periodic probes and health checks.
The configured VWAN providers supply CRM Reality and Hysteria2 candidates.
Google OAuth uses the Earth Engine group without contributing speed samples.
Configure the independent East-HPC listeners with `SATELLITE_GEE_PROXIES`.
GEE selects only these listeners and prefers recent measured raster goodput.
The router weights CRM VWAN candidates using GEE throughput at the observed
concurrency, including active connections that make no progress. Existing
connections retain their selected VWAN when the weights change.
Enable `SATELLITE_CDS_CRM_EGRESS=1` on sites with the adaptive `east-hpc`
proxy. CDS submission, status and result URL lookup retain the bound account's
route. The signed result file uses the adaptive proxy.

For ERA5 results larger than 256 MiB the downloader probes byte-range
support and a strong ETag. It starts with four 256 MiB ranges and can grow
to eight per file. The CDS CRM relay shares eight stream slots across all
files. Other routes retain their per-IP limits. The official submission
limit and the number of simultaneous result files stay unchanged.

Each range acquires a route separately. The gateway reuses HTTP/1.1
connections within an account, credential revision and route. A stalled
or persistently slow stream can be replaced without closing its peers.
The downloader retries a failed range up to twice, defers rate limits to
the task scheduler, and checkpoints synced ranges with SHA-256 digests.
It checks the staged ranges and calculates a whole-file digest before
handoff. Servers without safe range support use the single-stream path.

The production data plane runs in `infra-pool` and has a direct route from
its compute node alongside the iStoreOS routes. The nine WAN-specific
SOCKS5 routes are exposed locally at `127.0.0.1:14881–14889`; the East-HPC
HTTP proxy group is exposed at `127.0.0.1:17980–17984`, with the existing
parallel relay entry at `17985`. These are application-facing ports and must
remain stable when the transport layer changes.

The transport is **one SSH connection per WAN from iStoreOS to the HPC login
node selected by the scheduler**, followed by a GOST RTCP reverse connection
to the private GOST Relay on `c2ln4`. The login node is not pinned: when the
scheduler assigns another node, the RTCP client registers the same logical
WAN route through the relay. There is no second SSH `ProxyCommand` / `ssh -W`
hop in the migrated Satellite paths. iStoreOS manages the SSH sessions with
procd. c2ln4 runs the persistent relay as a user service, and `infra-pool`
manages its local GOST forwarders with Process Compose.

The current relay allocation is:

| Purpose | Reverse SSH port on the login node | c2ln4 RTCP listener | Application pool endpoint |
| --- | ---: | ---: | ---: |
| WAN 1–9 | `42381–42389` | `25181–25189` | `14881–14889` |
| East-HPC base + four parallel paths | `42390–42394` | `25190–25194` | `17980–17984` |
| Metrics socket | `42396` | `25196` | `east-hpc-metrics.sock` (Unix Socket) |

The legacy metrics ports `42395` and `25195` remain reserved while the
original download SSH session is in service.

`17985` remains the existing East-HPC relay/fallback entry and is not one of
the five RTCP-backed HTTP proxy listeners. The metrics collector remains on
iStoreOS and serves aggregate-only `GET /snapshot`. Since 2026-12-11,
`satellite-gost-ssh-metrics` carries these requests on its own SSH connection
through the c2ln4 RTCP relay. This keeps snapshots out of the download
connection's send queue. The application pool exposes the result through its
private Unix socket.

`./deploy.sh --proxy-metrics-only` checks the active pool's summary without
deploying service binaries. If the forwarder still points to the legacy port,
the installer verifies the dedicated relay, updates only the metrics process,
and saves the change for the active stack and future allocations. Regular
releases verify the summary before and after activating changed binaries.
The router's dedicated SSH session is supervised separately by procd.

Both services read `SATELLITE_DOWNLOAD_EGRESS_FILE`, with separate files in
production. The control plane uses
`~/.config/<site>-satellite/download-egress.json` for routing, and the downloader
uses `~/.config/satellite-data/download-egress.ssh.json` for worker limits.
These files describe logical routes and their observed public egress IPs.
`deploy/systemd/satellite-download-egress.ssh.json.example` illustrates the JSON
schema.

The egress pool applies only to file-body fetches at the central gateway;
catalogue discovery, account authentication, and CDS job control continue to
use the provider access profiles. Each file keeps one selected route for its
entire transfer, including Range retries in the download worker.

The downloader computes its source-specific worker ceiling and starting
concurrency from the existing provider settings multiplied by the number of
**unique public IPs**. The centre independently enforces each source's
`per_ip_limits`, sharing slots when multiple WAN routes have the same NAT
address. File verification concurrency and scheduler rates do not change.
The cap remains bounded to 128 workers per source and the centre's per-IP
defaults, even if the supplied configuration requests a larger limit.

When a route fails to dial, it is excluded from new allocations for 30 seconds.
The failed file is retried normally by the downloader and may choose a different
route on the next attempt. There is no implicit direct fallback if all
relay-backed routes fail. The centre exposes the active route counts and cooldown flags at
`GET /v1/egress/status` on its private Unix socket.

When a WAN MAC or private source IP changes, update the iStoreOS WAN binding.
Verify the outbound IP from each application pool route and confirm that the
corresponding procd and RTCP sessions are healthy. If the public NAT address
changes, update both egress files, restart the two services and verify their
concurrency limits.

An optional route with `"backup": true, "sources": ["modis", "viirs"]`
can serve each listed download provider. It uses the existing worker budget.
Configure its observed exit IP so routes sharing that address share each
provider's per-IP quota. The pool periodically measures per-connection file
throughput. A backup that is at least 20% faster can take new transfers, and
the primary is retried as conditions change. Provider rejections cool down
that provider on the backup route. Connection failures cool down the route.

The download egress page shows connections and both rates by route group
and provider. Live rates use recent byte counts sampled every five seconds.
The smoothed rate is an exponential moving average with a 30-second time
constant. Each transfer counts once even if multiple routes share an IP.

When a route's measured speed for a source is below 20% of the fastest
recently measured healthy route, the gateway limits that route to one active
transfer for the source. A faster route at its concurrency limit still counts
in the comparison. In-progress transfers keep their routes, and an idle slow
route can be measured again. Failed or stale routes do not set the benchmark.

`"explore_fast_route_capacity": true` lets a healthy primary route with at
least 80% of the best recent single-connection rate test an extra transfer
above its per-IP
limit. The test compares aggregate throughput in 30-second windows at each
limit. A gain of at least 10% keeps the extra slot temporarily. Insufficient
gain, a failed route, or a trial that cannot collect a full window returns
the original limit for new allocations. Routes sharing an IP keep their
normal shared limit. Backup proxies retain their original limits. The
downloader's worker caps remain in force.

The optional proxy protocol breakdown uses the dedicated Mihomo instance's
connection counters. Configure its controller with `external-controller-unix`
in a root-only directory on the router. Run `deploy/mihomo-egress-metrics.py`
with `--controller` pointing to that socket, `--listen` pointing to a different
socket in a private directory, and `--inbound-port` set to the proxy's mixed
port. The dedicated SSH and GOST RTCP path forwards the collector to a private
local Unix socket. Set
`SATELLITE_PROXY_EGRESS_METRICS_SOCKET` on `satellited` to that local socket path.
The collector serves only `GET /snapshot` with aggregate counts and rates.
Protocol metrics cover the dedicated proxy's inbound connections across all
sources. Sampling can miss connections that close between snapshots, and
proxy connections may be reused, so those figures use a different counting
scope from the gateway's file transfer totals.

To test adaptive WAN routing for the dedicated proxy, place
`mihomo_wan_routing.py` beside the collector. Use it to generate a candidate
config beside the proxy's cached `provider.yaml`, passing the approved VWAN
indices on the command line. The generated config uses a separate node variant
on each WAN and keeps the original proxy group as the default. Validate and
install the candidate before running the collector with `--adaptive`.
The collector adjusts six round-robin shares from recent per-connection
throughput and health results. It reserves at most one share for slow or
unmeasured paths and normally changes at most one share per decision. Failed
paths are dropped promptly, with the original group used when all paths fail
health checks. Mihomo also checks the adaptive group itself and can skip it
in favor of the original group. A share is a proportion of new connections. The satellite
source concurrency and public-IP limits still apply on the control plane.
During a controlled rollback, remove `--adaptive`, restore the backed-up
Mihomo config, and reload the dedicated instance.

The `satellited` log records `download egress selected` once per acquired
transfer. Search by `source` and `route`. `event_at` is UTC. `reason`
distinguishes primary sampling, throughput-based selection, backup trials,
faster backups, and lack of available primary routes. The log includes the
per-connection speed estimates when samples exist, and the primary comparison
when a backup is selected over a measured primary. `download egress cooldown`
records its `scope`, `blocked_until` in UTC, and the HTTP status when an upstream
response triggered a source cooldown.

### Nodes that require an outbound proxy

Set `SATELLITE_USE_ENV_PROXY=1` and configure `HTTPS_PROXY`, `HTTP_PROXY` and
`NO_PROXY` for the control plane and the downloader on hosts without direct
internet access. This lets direct account routes and public checksum lookups
use the environment's outbound proxy. Account-specific proxies and explicit
download routes retain precedence.
