# 项目工作规范

## 项目定位

`satellite-data`（`nuist-fy-lab/satellite-data`）是统一的多源卫星与再分析科学数据发现、持久化订单调度、归档索引与下载同步单仓（旧 `satellite-data-downloader` 仓库已归档）。覆盖 GOES-16/17/18/19、Himawari-8/9、MODIS、VIIRS、MTG (FCI)、IASI / IASI-NG、EarthCARE、CALIPSO、CloudSat、GPM（核心卫星与 IMERG）与 ERA5 / ERA5-Land，全部对接官方对象存储、STAC/CMR 或标准认证 API，不依赖已废弃 FTP 或网页爬虫。

项目提供四个静态二进制。

- `satellited`：控制面（HTTP API、内嵌前端 `web/`、官方目录、可用性日历、状态与归档索引、加密凭据 Vault 与本机授权网关、订单调度）。
- `satellite-data-downloader`：数据面（按数据源隔离的下载队列、断点续传、流式校验、暂存与原子归档），仅通过本机私有 Unix Socket 与 `satellited` 通信。
- `satellite-checksum-sidecar`：低 I/O 优先级历史归档校验和巡检进程，与实时下载解耦。
- `satellite`：轻量用户 CLI，仅通过 API Key 与中心通信，不接触上游凭据，也不直接下载文件。

## 开发、测试与 CI/CD

- **在本机工作区编辑源码并运行测试。** `c2ln7` 生产节点只安装 GitHub Actions 发布并经校验的静态产物（`CGO_ENABLED=0`、`GOOS=linux`、`GOARCH=amd64`、`GOAMD64=v1`）。
- **本仓库为公开仓库，CI/CD 固定使用 GitHub 托管的 `ubuntu-latest` Runner**（不要切到仅用于私有仓库的 `c2ln1-org` ghpool）。流水线按 `deploy/ci/plan.py` 的局部依赖图增量触发模块测试、构建与 `ci-latest` / `ci-pr-<num>-<sha12>` 发布，详见 `docs/ci-cd.md`。
- 提交前按改动范围执行本地验证：
  - 修改 Go 代码后运行 `gofmt`、`go vet`、`go test`。涉及 `internal/state`、`internal/downloadcoord`、`internal/httpapi`、`internal/central`、`internal/egress`、`internal/dataplane/{access,store,server,transfer,pipeline}` 时补充 `go test -race`。
  - 前端保持零外部运行时构建依赖。修改 `web/` 后，对 `web/static/*.js` 和 `web/*.mjs` 逐文件运行 `node --check`，再运行 `node --test web/era5.test.mjs web/download-timezones.test.mjs web/download-order-audit.test.mjs web/calendar-index.test.mjs web/catalog-inventory.test.mjs web/modern-portal.test.mjs`。更新共享 CSS 版本时同步入口页与登录页，并按 CI 命令运行 `web/style.test.mjs`。Firefox 桌面和移动端布局由 CI 校验。
  - 部署、维护和迁移脚本以 Python 3.11 为最低支持版本。改动 `deploy/` 后运行 `PYTHONDONTWRITEBYTECODE=1 python3.11 -m unittest discover -s deploy/ci/tests -v`、`python3.11 -m unittest discover -s deploy/tests -p 'test_*.py'` 与 `bash -n deploy/publish-ci-release.sh`。
- 保持 Go 纯静态可编译（无 CGO 依赖）与目录职责清晰，不引入与目标无关的框架或外部构建链。

## `c2ln7` 生产部署与运维

- **单主与进程管理。** 集群家目录共享 GPFS，生产应用使用 `SATELLITE_REQUIRE_HOST=c2ln7` 和站点 `active` 标记。应用的 Process Compose 配置在 `~/.config/c2ln7-satellite/`，数据库配置在 `~/.config/c2ln7-postgresql/`。分别使用站点的 `ctl process list -o json` 查看状态，通过 `ctl process restart <name>` 重启指定进程。三个应用进程为 `satellited`、`satellite-data-downloader` 和 `satellite-checksum-sidecar`，应用站点还管理网页入口和下载出口隧道。`c2ln6` 的两个站点已停用。
- **运行目录与状态。** 应用的私有 Unix Socket 位于节点本地 `/tmp/c2ln7-satellite-3012/`，该目录用作 `$XDG_RUNTIME_DIR`，权限为 `0700`。控制面使用 `satellite-data/central.sock` 和 `satellite-data/archive-events.sock`，下载器使用 `satellite-data-downloader/downloader.sock`，应用 Process Compose 使用 `control.sock`。`satellited` 在 `127.0.0.1:8787` 提供 HTTP 服务。PostgreSQL 使用同一运行目录下的 `nsmc-postgresql/` 套接字目录，数据目录仍位于 `nuist_data1`。下载器状态库位于共享 GPFS 上的 `~/.local/state/satellite-data-downloader/downloader.sqlite3`。
- **归档与暂存。** 通用归档为 `/misc/nuist_data1/public_sharing/Satellite_DATA`。下载器启用 `SATDOWN_ARCHIVE_GROUP_GEOSTATIONARY`，按 `goes/GOES-*` 与 `himawari/Himawari-*` 归档。EarthCARE 按 `earthcare/<产品代码>/<YYYYMMDD>/` 归档，日期取文件名中的观测起始时间。Himawari-9 历史资料归档于 `himawari/Himawari-9/AHI/historical`，保留产品及分段目录。ERA5 逐小时资料按变量和 UTC 日期写入 `Satellite_DATA/era5` 的 `SingleLayer` 或 `PressureLayer`，详细配置见 [集中访问](docs/central-access.md)。`public_sharing/ERA5` 存放历史资料及 CDS 原始结果。下载默认暂存于 `~/.local/state/satellite-data-downloader/delivery`，另配置 `SATDOWN_DATA1_DOWNLOAD_ROOT` 用于 `nuist_data1` 上的暂存。
- **内存目标。** `satellited`、下载器与校验进程的 Go `GOMEMLIMIT` 分别为 `256MiB`、`96MiB` 和 `32MiB`。这是运行时内存软目标。核查内存时以节点实测为准。

### 发布与回滚

- GitHub Actions 发布并读回校验产物。生产安装与重启单独执行。安装前核对发布目标提交、`build-manifest.json` 和 `SHA256SUMS`。
- 从工作站运行 `./deploy.sh [--dry-run] <CI 发布标签> <完整提交 SHA>` 安装二进制。预检在本地下载并校验产物。执行安装时通过 `c2ln1` 连接 `c2ln7`，按二进制变化重启进程，验收失败时尝试恢复上一个发布。
- 生产版本安装到 `~/.local/opt/satellite-data/releases/` 下的独立目录，通过 `~/.config/c2ln7-satellite/release` 原子切换，保留原链接目标和配置以供回滚。以节点主机名和实际链接为准，迁移前的产物目录可以带旧节点编号。共享的 `~/.local/opt/satellite-data/current` 属于旧部署。
- 按变更范围重启进程。出口策略和监控由 `satellited` 加载，可单独重启控制面。控制面与数据面协议有变更时，部署匹配版本，按 `satellited`、下载器、校验进程的顺序重启。切换后核对 Process Compose 状态、控制面 `/healthz`、下载器私有 Socket 及相关功能读回。
- 涉及数据库、凭据或归档目录迁移时，先停受影响的进程并备份。保留历史数据、主密钥和队列状态。

### 下载出口

- 控制面的 `SATELLITE_DOWNLOAD_EGRESS_FILE` 指向 `~/.config/c2ln7-satellite/download-egress.json`。生产出口包括节点直连、`vwan1` 至 `vwan9` 直连，以及经 iStoreOS 的东方超算云代理 `east-hpc`。代理通过节点本地 `127.0.0.1:17980` 接入，与节点直连和九条 VWAN 直连共同参与各数据源的主线路调度。选路按源比较文件下载实测速率，仅影响新传输。明显偏慢的线路每源保留 1 条下载额度，快线可按实测总速率试加 1 条。目录查询和上游认证仍由数据源的访问配置管理。
- 下载器单独读取 `~/.config/satellite-data/download-egress.ssh.json` 计算工作并发。修改主线路数量或公网 IP 时，核对控制面与下载器的两份配置，并读回并发。共享公网 IP 的线路共用每源并发额度。当前两份配置各有 11 条主线路和 11 个独立公网 IP。MODIS 每公网 IP 基础上限为 3，下载器传输上限为 33，校验并发为 10。
- 在 **数据访问 → 下载出口** 查看逐条 VWAN、代理按源及按协议的活动连接、实时速率和平滑速率。展开 **VWAN → 代理路径** 可查各 WAN 与协议组合的健康状态和新连接分配份额。控制面私有 Socket 的 `GET /v1/egress/status` 提供按源和线路的统计。每条活动连接按实际出口计一次，平滑速率采用约 30 秒的指数平滑。
- iStoreOS 的 `east-hpc-proxy` 将 VLESS、Hysteria2 分别绑定 `vwan1` 至 `vwan9`。`east-hpc-metrics --adaptive` 每 15 秒根据健康和近期吞吐调整 6 个轮询份额，原代理组负责兜底。该服务从路由器本地 Mihomo 控制 Socket 采集代理入口的全部流量，经单层 SSH + GOST RTCP 动态反向 Relay（c2ln4）传至 c2ln7；c2ln7 通过本机 GOST Unix Socket 读取只读汇总。`SATELLITE_PROXY_EGRESS_METRICS_SOCKET` 指向节点本地 `east-hpc-metrics.sock`。代理连接数可能包含复用连接，和下载任务数口径不同。
- **生产传输拓扑。** iStoreOS 使用 procd 管理 `satellite-gost-ssh`（9 条 VWAN）和 `satellite-gost-ssh-east`（East-HPC 基础、并行及 metrics 通道）。每条连接 SSH 到调度器分配的 HPC 登录节点，由远端 GOST RTCP 客户端注册到 c2ln4 Relay。c2ln4 Relay 的 Satellite RTCP 端口为 `25181–25195`，iStoreOS 反向注册端口为 `42381–42395`。c2ln7 GOST 的下载出口端口为 `14881–14889`，East-HPC HTTP 代理端口为 `17980–17984`，Relay 汇总入口为 `17985`。metrics 使用节点本地 Unix Socket。保留九条 WAN 与四条并行通道的映射和端口。

## 安全与领域不变量

- **集中式凭据归属**（见 `docs/central-access.md`）：所有上游账号、Token、CDS 密钥、代理密码与 AES-GCM Vault 仅由 `satellited` 持有；下载器与 CLI 不接触明文上游凭据。严禁在日志、命令参数、文档或提交中输出、复制或写入真实凭据、数据库密码、API Key 或生产出口公网 IP（仓库示例统一使用 RFC 5737 文档地址）。
- **观测时间与归档一致性**：可用性日历、筛选与下载订单均以经核验的文件观测时间为准，不以文件落盘时间替代；订单仅在文件经校验并原子晋升至正式归档后才视为完成。
