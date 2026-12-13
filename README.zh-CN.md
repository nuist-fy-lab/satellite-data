# Satellite Data（多源卫星科学数据中心）

[English](README.md) | **简体中文**

[`nuist-fy-lab`](https://github.com/nuist-fy-lab) 统一的多源卫星与再分析科学数据发现、订单调度、归档索引与同步服务。

## 项目概览

`satellite-data` 提供统一的 Web 门户、HTTP API 与轻量级命令行工具（`satellite`），用于多源地球观测卫星及再分析资料的目录检索、持久订单提交与本地归档可用性追踪。

## 支持的数据源

所有数据源均对接官方云存储对象接口、STAC/CMR 目录或标准认证 API，不依赖已废弃的旧版 FTP 或网页爬虫：

| 数据源 | 覆盖产品 / 载荷 | 目录发现与传输机制 |
| :--- | :--- | :--- |
| **GOES-16 / 17 / 18 / 19** | ABI L1b / L2 | NOAA NODD 对象存储（优先使用 Google Cloud Storage） |
| **Himawari-8 / 9** | AHI 全圆盘 / 区域 | NOAA NODD 匿名 S3 |
| **MODIS (Terra / Aqua)** | Collection 6.1 / 7 L1B & L2 | LAADS API v2 目录 + Token 认证断点 HTTPS |
| **VIIRS (SNPP / NOAA-20 / 21)** | L1B & L2 科学产品 | NASA CMR / LAADS + Earthdata Cloud HTTPS |
| **MTG (Meteosat-12)** | FCI | EUMETSAT Data Store OpenSearch + OAuth2 |
| **IASI / Metop-A、-B、-C** | L1C 全光谱与主成分、L2 大气探测和痕量气体廓线、仪器噪声协方差 | EUMETSAT Data Store Browse / OpenSearch + OAuth2 |
| **IASI-NG / Metop-SG-A1** | 预运行全球 L1C 校准光谱辐射产品 | EUMETSAT Data Store Browse / OpenSearch + OAuth2 |
| **EarthCARE** | L1 / L2 轨道产品及辅助资料 | ESA MAAP STAC + HTTPS、JAXA G-Portal CSW + SFTP |
| **CALIPSO** | CALIOP L1 / L2 | NASA CMR + Earthdata Login ASDC HTTPS |
| **GPM** | 核心卫星 DPR、GMI 和联合反演产品，IMERG Early、Late、Final 降水 | NASA CMR 目录 + Earthdata Login 认证的 GES DISC HTTPS |
| **Copernicus Sentinel** | Sentinel-1C/D SAR、Sentinel-2 MSI、Sentinel-3 OLCI／SLSTR／SRAL 与协同产品、Sentinel-5P TROPOMI、Sentinel-6 测高与微波辐射计 | Copernicus Data Space OData 目录 + OAuth2 认证 HTTPS |
| **CloudSat** | 2B-GEOPROF / CPR | CIRA DPC THREDDS 目录 + 认证 HTTPServer |
| **ERA5 / ERA5-Land** | 逐时 / 月平均单层与等压面 | Copernicus CDS STAC 目录 + 异步子集定制提取 |
| **CAMS EAC4** | 全球大气成分再分析，三小时时次，含单层、气压层与模式层 | Copernicus ADS STAC 目录与异步子集提取 |

## 核心特性

- **下载任务与三层去重**：一次提交最多 32 个产品，各产品可分别设置观测区间、日历周期、扫描时次和波段，由中心自动调度。系统对同一用户重复提交、跨任务同文件请求和已核验归档文件分别去重。见[产品时间选择](docs/download-tasks.md)。
- **自动可用性日历与增量归档索引**：支持静止卫星固定时次网格与极轨卫星过境事件时间轴的年度/日内通道级覆盖展示。后台索引器按数据源自适应限速，自动同步本地归档变更与上游官方目录。
- **按需申请与归档**。在网页「再分析数据」或 CLI 选择 ERA5、ERA5-Land 或 CAMS EAC4 的变量、层、时次和区域。中心按 UTC 月组织请求，按请求规模拆批，异步下载并核验归档。

## CLI 使用指南

### 1. 首次配置

登录 Web 门户并在 CLI 页面创建 API Key（前缀为 `satellite_v1_`），随后运行：

```bash
satellite config set
```

配置文件默认保存在 `~/.config/satellite/config.json`（权限 `0600`），仅记录中心地址与 CLI API Key。自动化环境中也可通过 `SATELLITE_SERVER`、`SATELLITE_API_KEY` 或 `SATELLITE_CONFIG` 环境变量指定。

### 2. 浏览目录与查询可用性

```bash
# 查看支持的数据源并搜索产品
satellite source list
satellite product list --search temperature --json
satellite product list --source earthcare --level L2
satellite product show --product goes18:ABI-L1b-RadF

# 查询单日或指定时间范围（最长 31 天）的官方数据颗粒
satellite query list --product goes18:ABI-L1b-RadF --day 2024-01-01 --band 6
satellite query list \
  --source goes18 \
  --collection goes18:ABI-L1b-RadF \
  --start 2026-09-22T09:00:00Z \
  --end 2026-09-22T10:00:00Z
```

### 3. 提交与查看下载订单

订单提交后由服务端持久化调度执行，CLI 可立即断开连接：

```bash
# 按通道和整点时次提交单产品下载
satellite download submit \
  --product goes18:ABI-L1b-RadF \
  --start 2023-06-01 --end 2023-06-30 \
  --band 6 --hourly

# 跨数据源多产品下载任务
satellite download submit \
  --product modis:C1443536017-LAADS \
  --product goes18:ABI-L1b-RadF \
  --start 2023-05-03 --end 2023-05-10

# ERA5 子集归档订单（--end 含当日）
satellite download submit \
  --product era5:reanalysis-era5-single-levels \
  --start 2024-01-01 --end 2024-01-02 \
  --variable 2m_temperature \
  --area 32.25,118.5,32,118.75

# CAMS EAC4 单层示例，申请 2020 年 2 月全部 8 个 UTC 时次
satellite download submit \
  --product cams:cams-global-reanalysis-eac4 \
  --start 2020-02-01 --end 2020-02-29 \
  --variable particulate_matter_2.5um --variable total_aerosol_optical_depth_550nm \
  --area 26,119,21,124 --data-format netcdf_zip

# 查看订单状态
satellite download status --id 1 --json
satellite download batch-status --id 1
```

CAMS EAC4 的气压层请求使用相同的数据集标识，增加 `--pressure-level` 并选择对应变量。单层与气压层各建一张订单。模式层可通过 `--inputs-file` 指定。NetCDF 结果以 ZIP 归档。

> **说明**：管理员还可使用 `satellite era5 schema|submit|status|result` 直接操作底层 CDS 原始任务。

## HTTP API 概览

所有页面与 API 均需网页登录会话（`GET /login`）或有效的 `Bearer` CLI API Key：

| 接口 | 说明 |
| :--- | :--- |
| `GET /healthz` | 服务健康检查 |
| `GET /api/v1/sources` | 获取已配置的数据源列表 |
| `GET /api/v1/catalog?source=<id>` | 浏览指定数据源的官方产品目录 |
| `GET /api/v1/search?...` | 交互式数据检索（最长 7 天窗口） |
| `POST /api/v1/downloads` | 创建单产品或多产品持久化下载订单 |
| `GET /api/v1/archive/index-status` | 查询本地归档扫描状态、年份覆盖与索引队列 |
| `GET /api/v1/monitor/downloads?window=1h` | 获取按数据源隔离的吞吐率与活跃并发监控（`realtime` 至 `1w`） |
| `GET /api/v1/reanalysis/schema` | ERA5、ERA5-Land 与 CAMS EAC4 的请求参数结构 |
| `GET /api/v1/reanalysis/inventory` | 再分析数据本地库存与请求溯源 |
