# EarthCARE 双平台目录与下载

核对日期为 2026 年 12 月 11 日。G-Portal 使用 JAXA 公布的 40 个 EarthCARE 数据集编号。MAAP 使用 STAC 集合中的产品代码，并补录逐产品检索已证实存在的条目。两边共列出 59 个产品代码，其中 38 个重合、G-Portal 单列 2 个、MAAP 单列 19 个。数量按产品代码去重，目录命中与账号下载权限分别核验。 [JAXA 数据集编号](https://img.gportal.jaxa.jp/upload/COMMON/G-Portal_datasetID_list.pdf) · [ESA MAAP 产品供应表](https://portal.maap.eo.esa.int/earthcare/earthcare-data-offer/) · [MAAP STAC API](https://catalog.maap.eo.esa.int/catalogue/)

## 主要差异

| 项目 | JAXA G-Portal | ESA MAAP |
| --- | --- | --- |
| 目录查询 | 匿名 CSW，按数据集编号查询 | 匿名 STAC，按集合及产品代码查询 |
| 下载认证 | G-Portal 用户名与 SSH 私钥，公钥由 G-Portal 注册 | 用 ESA 长期 Token 换取短期访问 Token |
| 文件协议 | SFTP，`sftp.gportal.jaxa.jp:22`。此次样本均返回原生 H5 | HTTPS，按目录返回 H5、HDR 等独立资产，部分产品提供封装包 |
| 版本与集合 | 原生文件名保留产品处理版本，如 `vCb`。文件头 `File_Class.DD` 是独立的官方处理基线，不能由 `vCb` 推导 | 公开、Cal/Val 和 Commissioning 为访问集合，处理基线由 STAC 条目或文件名标识 |
| 目录独有产品 | `AUX__2D`、`AUX__3D` | 19 个代码，逐项见下表 |
| 样本差异 | 2026-11-30 有 33 个代码返回记录。`ACM_CAP_2B` 为 89 条，`ALL_3D__2B` 为 0 条 | 同日公开 ESA L2 集合中 `ACM_CAP_2B` 和 `ALL_3D__2B` 均返回 90 条 |

样本使用两个接口各自的日期匹配条件，计数用于描述查询结果。G-Portal 的 `AUX__2D` 和 `AUX__3D` 在 2026-11-30 样本无记录，2026-06-20 各返回 124 条。MAAP 部分目录元数据未列出实际可检索的产品，例如公开 ESA L2 集合中的 `ACM_CAP_2B`、`ALL_3D__2B`，以及辅助集合中的轨道和姿态数据，现已补录。 [G-Portal CSW 说明](https://www.gportal.jaxa.jp/information/csw?lang=en) · [MAAP STAC 使用说明](https://portal.maap.eo.esa.int/ini/kb/books/enhanced-data-access/page/query-the-esa-maap-catalog)

两边相同产品的核对粒度为产品代码、轨道、Frame、平台原生版本和可读取的处理基线。同一观测的文件可能有不同封装或头部字段。订单保留所选平台的文件名和资产标识，同名同大小不足以证明两个平台的文件字节一致。

当前索引将 JAXA 文件名中的 `vAb` 保存为“处理版本”，将 MAAP 的 `BA` 等值保存为“处理基线”。JAXA `File_Class.DD` 位于 HDF5 文件头，G-Portal CSW 记录不返回该字段，现有目录索引暂不把它补写成基线。读取 JAXA 文件头后应以独立字段保存，不能复用 `processing_version`。

## 年历与新订单

年历默认合并当年已归档的处理基线或产品版本，可切换到单个基线或版本。MAAP 标准目录中尚未校验的文件按观测日期单列，紫框和全年待校验数涵盖该产品全部基线。待校验文件不计入已归档容量或完整日。

### 选择 MAAP 处理基线

在单产品或批量基线选择器中点击带圆圈问号的 **推荐依据**，可查看各产品的审核日期、科学依据、分段生效日和官方来源。展开说明不会切换当前模式。

下单时可以选择 [ESA 官方时间线](https://portal.maap.eo.esa.int/ini/EarthCARE/baseline/ec_baselines.html) 列出的全部可用基线。每个产品独立设置。目录筛选仅用于查找产品，年历仍按已归档基线展示。下载页和年历的分发渠道默认 MAAP，可改选 JAXA 或全部。下载页选 MAAP 时只列可用基线，选 JAXA 时只列处理版本。**更多筛选 → 访问集合** 默认勾选公开集合，Cal/Val 和 Commissioning 需主动勾选。下载页只列已勾选集合的产品。下单只检索所选集合，在产品的时间设置中勾选 **同时查找 Cal/Val 和 Commissioning 集合** 后才合并其他集合。JAXA 渠道当前在下载页和年历暂时下线，选项置灰，产品不可选。恢复时移除 `web/static/app.js` 中 `offlineDistributors` 的对应项。接口和 CLI 不受影响。G-Portal 的处理版本沿用独立的 `processing_version`。

| 模式 | 选择与下载规则 |
| --- | --- |
| 最新基线 | 对同一观测时间和轨道帧，在选定集合的实际结果中保留部署日期最新的可用基线。关联集合与所有分页合并后再选择。 |
| 统一基线 | 勾选一个或多个基线。整个时段只接受勾选的版本，匹配多个时全部保留。预览按日标出哪些代码缺少全部或部分观测。 |
| 稳定业务 | 按产品科学质量、处理器修正及已知问题人工审核，按 UTC 观测日期分段。出现缺档或覆盖未知时，用户可以明确选择只下载推荐版本并跳过缺档，也可以更换模式或调整时间。未审核或全段无可用推荐时不能按此模式下单。 |

预览读取本地的 MAAP 轻量清单，按 UTC 日合并连续且结果相同的区间。清单只保存每个 Item 的观测起始时间、轨道帧和处理基线，按产品和月份压缩存储，覆盖全部 MAAP 集合。后台每 6 小时核对当月（月末后延续 3 天），每 24 小时核对历史月份，ESA 的 Item 数量有变化时重新列出该月。首次部署时先同步 Validated 集合，再同步其他集合。清单尚未覆盖的日期改用按日资产索引，该索引只跟随已归档文件的日期范围。预览遇到两者都没有的日期时，将所选产品和时段加入高优先级索引队列，页面自动刷新到补查完成，响应的 `indexing` 给出等待查询和等待重试的天数。观测后 30 天内索引的日期在下次预览时每天最多复查一次。查到结果前，日期依据官方适用起始日推测，单独标为未知。稳定业务需要等补查结束后再确认缺档，其余模式可以直接下单。部署日记录处理器何时上线，历史重处理可能使有效观测日期早于部署日。访问权限、上游增删和观测边界可能使实际文件与预览有差异。下单时服务端重新核对预览，发现推荐、时间或可用结果变化会要求重新预览。已提交订单固定候选基线和已审核分段，旧订单保留原有检索语义。

### 同步与人工审核

控制面启动时加载上次成功解析的基线表并检查官网，此后每天北京时间 03:15 同步。仅解析图表数据，在校验产品、基线和日期后原子替换状态目录中的 `maap-baselines.json` 及内存快照。请求失败或图表异常时保留上次结果，30 分钟后重试。首次离线启动使用随版本提供的 `internal/maapbaseline/available.json`。时间线未收录的产品使用正式目录已索引的代码，明确标为不可用的版本不能通过本地索引重新加入。

人工审核文件为 [stable.json](../internal/maapbaseline/stable.json)。每个产品记录研究用途与理由、按 UTC 观测起始日升序排列的基线分段及审核日期。空白 `reviewed_on` 表示待审。修改推荐时清空审核日期，经人工核对并确认后才填写日期并发布。官网同步只更新可用清单，不增补或改写推荐。若官网撤下已推荐的代码，预览显示相应缺失，下载不会改用别的代码。

2026-12-27 审核通过 37 个产品，共 86 个分段。以下日期为 UTC 观测起始日，每个分段延续到下一段开始。首段之前没有推荐。

| 产品 | 已审核的推荐分段 |
| --- | --- |
| `ACM_CAP_2B` | 2024-07-25 起 BA、2025-11-18 起 BC |
| `AC__TC__2B` | 2024-07-25 起 BA、2025-11-18 起 BC、2026-11-25 起 BD |
| `ATL_CTH_2A` | 2026-08-04 起 BD、2026-11-11 起 CA |
| `AM__CTH_2B` | 2026-08-04 起 BD、2026-11-11 起 CA |
| `CPR_NOM_1B` | 2024-06-12 起 DA、2026-03-23 起 DB |
| `CPR_CLD_2A` | 2026-10-22 起 BD |
| `CPR_FMR_2A` | 2024-06-11 起 BA、2025-11-18 起 BC、2026-08-04 起 BD、2026-10-22 起 BE |
| `CPR_TC__2A` | 2024-06-11 起 BA、2025-11-18 起 BC、2026-08-04 起 BD、2026-10-22 起 BE |
| `AC__CLP_2B` | 2024-07-27 起 CB |
| `ATL_NOM_1B` | 2026-07-13 起 BF、2026-07-15 起 CA |
| `ATL_FM__2A` | 2024-07-25 起 BA、2025-10-02 起 BB、2025-11-18 起 BC、2026-10-22 起 BE、2026-11-11 起 CA |
| `ATL_EBD_2A` | 2024-07-25 起 BA、2025-10-02 起 BB、2025-11-18 起 BC、2026-09-08 起 BD、2026-10-22 起 BE、2026-11-11 起 CA |
| `ATL_TC__2A` | 2026-10-22 起 BE、2026-11-11 起 CA |
| `ATL_ICE_2A` | 2026-10-22 起 BE、2026-11-11 起 CA（依据偏弱） |
| `ATL_ALD_2A` | 2026-08-04 起 BD、2026-11-11 起 CA |
| `ATL_CLA_2A` | 2024-07-25 起 CB（依据偏弱） |
| `CPR_CD__2A` | 2024-12-06 起 BA、2025-11-18 起 BC、2026-08-04 起 BD、2026-10-22 起 BE |
| `CPR_ECO_2A` | 2024-06-12 起 CC |
| `CPR_CLP_2A` | 2024-06-12 起 CB（依据偏弱） |
| `MSI_NOM_1B` | 2024-07-16 起 BA、2025-11-18 起 BC、2026-04-23 起 BD、2026-07-15 起 CA |
| `MSI_RGR_1C` | 2024-07-16 起 BA、2025-11-18 起 BC、2026-04-23 起 BD、2026-07-15 起 CA |
| `MSI_CM__2A` | 2025-11-18 起 BC、2026-06-09 起 BD、2026-11-11 起 CA（依据偏弱） |
| `MSI_COP_2A` | 2025-11-18 起 BC、2026-06-09 起 BD、2026-11-11 起 CA（依据偏弱） |
| `MSI_AOT_2A` | 2025-11-18 起 BC、2026-11-11 起 CA（依据偏弱） |
| `MSI_CLP_2A` | 2024-07-17 起 CA（依据偏弱） |
| `BBR_NOM_1B` | 2024-06-26 起 BA、2025-11-18 起 BC、2026-07-15 起 CA |
| `BBR_SNG_1B` | 2024-06-26 起 BA、2025-11-18 起 BC、2026-07-15 起 CA |
| `ACM_COM_2B` | 2026-08-04 起 BD（依据偏弱） |
| `ACM_CLP_2B` | 2024-07-30 起 BB（依据偏弱） |
| `AM__ACD_2B` | 2026-08-04 起 BD、2026-11-11 起 CA（依据偏弱） |
| `ACM_RT__2B` | 2026-11-11 起 BD（依据偏弱） |
| `ALL_3D__2B` | 2026-08-04 起 BD（依据偏弱） |
| `ALL_DF__2B` | 2026-11-11 起 BD（依据偏弱） |
| `ALL_RAD_2B` | 2024-07-30 起 BB（依据偏弱） |
| `BM__RAD_2B` | 2026-08-04 起 BD、2026-11-11 起 CA |
| `BMA_FLX_2B` | 2026-09-08 起 BD、2026-10-22 起 BE、2026-11-11 起 CA |
| `AUX_JSG_1D` | 2024-06-12 起 BA、2025-11-18 起 BC、2026-07-15 起 CA |

`evidence` 为 `weak` 的推荐缺少定量验证或完整的质量说明，页面用棕黄色标注“依据偏弱”。`ATL_FM__2A` 在 2026-08-04 至 2026-10-22 只有未推荐的 BD，按稳定业务下单时会提示缺档。`ATL_AER_2A` 保持未审核：ESA 说明其激光雷达比和消光除水云外未作多次散射校正，科研宜使用 `ATL_EBD_2A`。`CPR_APC_2A` 是天线指向的中间产品，各版本没有官方更新说明，也保持未审核。ESA 用 CA 重处理的历史数据上架后，需要重新审核 ATLID、MSI 和 BBR 的分段起点。

审核时对照 [ESA 发布范围及质量说明入口](https://portal.maap.eo.esa.int/earthcare/earthcare-data-offer/) 和官方时间线中的处理器说明，核查定标、反演算法、质量标志、变量格式、重处理与受影响时段。文献中的实验版本与公开产品需要分开核对。例如 [Hogan 等的验证研究](https://amt.copernicus.org/articles/19/8417/2026/amt-19-8417-2026.html) 使用修改过的 ACM-CAP BC。C-PRO 处理器特别提醒雷达定标问题，因此新版本出现后应优先安排人工复核。下载前还应检查 CPR 在 2024-12-06 之前的多普勒速度质量警示。

### 接口与 CLI

`POST /api/v1/downloads/maap-baselines/preview` 接受 `product_key`、`start`、`end`、`related_collections`、`baseline_mode` 和 `processing_baselines`。时间采用左闭右开的 UTC 区间。仅 `uniform` 需要非空代码数组。响应的 `segments` 提供 `baselines`、`missing`、`unknown`，`revision` 用于提交时校对。稳定业务必须带 `baseline_revision`。当 `requires_choice` 为真时，只有明确同意跳过缺档才传 `baseline_gap_action=skip`。当 `blocked` 为真时必须调整选择。批量请求按产品分别放入 `options`。兼容旧字段 `processing_baseline` 作为统一单选。

```sh
satellite download submit --product earthcare:EarthCAREL2Validated_MAAP:AC__TC__2B \
  --start 2025-11-01 --end 2025-11-30 --processing-baseline BA,BC --preview-baselines
```

`--preview-baselines` 只预览一个产品。使用 `--baseline-mode stable` 时先预览，再以相同产品、日期和选项将预览标志改为 `--baseline-revision REV`。仅在确认缺档后添加 `--baseline-gap-action skip`。

## 固定出口

EarthCARE 的文件下载、目录查询（ESA MAAP STAC、JAXA G-Portal CSW）和 ESA 基线表每日同步固定使用下载出口配置中的 `east-hpc` 线路，不回退到节点直连或 VWAN。配置缺少该线路时直接报错，基线表沿用上次成功结果。修改该线路的地址后需要重启 `satellited`，目录查询和基线同步才会使用新地址。MAAP 查询 20 秒内没有响应时断开，并在同一线路重试一次。未配置下载出口的开发环境使用进程默认网络。

## 凭据与归档

在 G-Portal 注册账号后，从 **User account services** 生成密钥对并下载私钥。生成时 G-Portal 同步注册对应公钥。进入系统 **数据访问 → 凭据**，新增 **JAXA G-Portal SSH 凭据**，填写 G-Portal 用户名、上传无口令私钥，再绑定到 **EarthCARE** 访问配置。MAAP 的现有 Token 继续绑定到独立的 EarthCARE 访问配置。 [JAXA 公钥认证公告](https://www.gportal.jaxa.jp/notice/notice/view/1502?lang=en) · [MAAP Token 入口](https://portal.maap.eo.esa.int/ini/services/auth/token/90dToken.php)

控制面通过私有套接字向下载器传递文件流，私钥保存在控制面的 Vault。JAXA SFTP 提供文件长度和修改时间，控制面用官方主机指纹校验连接。传输中断后重新读取该文件，归档时保留本地 SHA-256。 [JAXA SFTP 主机指纹](https://www.gportal.jaxa.jp/notice/notice/view/1514?lang=en)

归档根为 `Satellite_DATA/earthcare/EarthCARE`。MAAP 路径为 `MAAP/<仪器或系列>/<处理级别>/<产品代码>/<处理基线>/YYYY/MM/DD/<STAC Item ID>/`。例如 `MAAP/Synergy/L2B/AC__CLP_2B/CB/` 下，同一 Item 的科学数据文件保留原名，下载与归档排除 HDR 和 JPEG 预览图。`JAXA/` 镜像 G-Portal 的 `/product/Standard/EarthCARE/` 子层级，例如 `JAXA/CPR+ATLID/2B.AC_CLP/vC/2026/01/20/`。原始文件名保留完整版本后缀，例如 `_vCb.h5`。日期取 UTC 观测起始日，集合由索引记录。`AC_CLP` 是历史外层目录名，规范产品键仍为 `AC__CLP_2B`，旧目录暂不作为独立产品或处理基线。

MAAP 与 JAXA 任务在入队和领取下载任务时检查本地归档。已有同名文件时，下载器核对官方大小、文件格式或已登记的摘要，并计算本地 SHA-256。文件完整且读取期间未变化时原地登记，保留任务编号和订单关联。校验冲突转入复核，避免覆盖原文件。

历史巡检依次处理 `EarthCARE/MAAP/` 和 `EarthCARE/JAXA/`，按渠道核对官方目录中的文件名、版本、观测日和大小。JAXA 仅处理 G-Portal 标准目录。已登记且路径、大小、修改时间未变的文件跳过巡检。本地完整性记录与官方校验记录分别保存。

## 逐产品对照

G-Portal 样本为 2026-11-30，空白用「—」表示该平台目录清单中未列出。MAAP 列中的「公开」表示目录集合分类，实际文件访问由账号授权决定。表内只计入能映射到独立产品代码的记录。

| 产品代码 | G-Portal 数据集编号 | G-Portal 样本记录数 | MAAP 集合 |
| --- | --- | ---: | --- |
| `ACM_CAP_2B` | 16052002 | 89 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `ACM_CLP_2B` | 16052000 | 124 | JAXA L2 Cal/Val、JAXA L2 Commissioning、JAXA L2 公开 |
| `ACM_COM_2B` | 16052003 | 89 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `ACM_RT__2B` | 16052001 | 89 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `AC__CLP_2B` | 16042000 | 124 | JAXA L2 Cal/Val、JAXA L2 Commissioning、JAXA L2 公开 |
| `AC__TC__2B` | 16042001 | 89 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `ALL_3D__2B` | 16062002 | 0 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `ALL_DF__2B` | 16062001 | 89 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `ALL_RAD_2B` | 16062000 | 124 | JAXA L2 Cal/Val、JAXA L2 Commissioning、JAXA L2 公开 |
| `AM__ACD_2B` | 16072001 | 124 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `AM__CTH_2B` | 16072000 | 124 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `AM__MO__2B` | 16082000 | 0 | ESA L2 Cal/Val、ESA L2 Commissioning |
| `ATL_AER_2A` | 16012002 | 124 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `ATL_ALD_2A` | 16012007 | 124 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `ATL_CLA_2A` | 16012000 | 124 | JAXA L2 Cal/Val、JAXA L2 Commissioning、JAXA L2 公开 |
| `ATL_CSC_1B` | — | — | L1 Cal/Val |
| `ATL_CTH_2A` | 16012006 | 124 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `ATL_DCC_1B` | — | — | L1 Cal/Val |
| `ATL_EBD_2A` | 16012003 | 124 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `ATL_FM__2A` | 16012001 | 124 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `ATL_FSC_1B` | — | — | L1 Cal/Val |
| `ATL_ICE_2A` | 16012005 | 124 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `ATL_NOM_1B` | 16011000 | 124 | L1 Cal/Val、L1 公开 |
| `ATL_TC__2A` | 16012004 | 124 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `AUX_CCOG_B` | — | — | 辅助数据（Cal/Val） |
| `AUX_JSG_1D` | 16101000 | 124 | L1 Cal/Val、L1 公开 |
| `AUX_MET_1D` | — | — | L1 Cal/Val、X-MET |
| `AUX_ORBPRE` | — | — | 辅助数据（Cal/Val）、轨道数据 |
| `AUX_ORBRES` | — | — | 辅助数据（Cal/Val） |
| `AUX__2D` | 16104000 | 0 | — |
| `AUX__3D` | 16104001 | 0 | — |
| `BBR_LIN_1B` | — | — | L1 Cal/Val |
| `BBR_NOM_1B` | 16031000 | 0 | L1 Cal/Val、L1 公开 |
| `BBR_SNG_1B` | — | — | L1 Cal/Val、L1 公开 |
| `BBR_SOL_1B` | — | — | L1 Cal/Val |
| `BMA_FLX_2B` | 16082001 | 0 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `BM__RAD_2B` | 16092000 | 0 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `CPR_APC_2A` | — | — | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `CPR_CD__2A` | 16002003 | 89 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `CPR_CLD_2A` | 16002005 | 89 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `CPR_CLP_2A` | 16002001 | 124 | JAXA L2 Cal/Val、JAXA L2 Commissioning、JAXA L2 公开 |
| `CPR_ECO_2A` | 16002000 | 124 | JAXA L2 Cal/Val、JAXA L2 Commissioning、JAXA L2 公开 |
| `CPR_FMR_2A` | 16002002 | 89 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `CPR_NOM_1B` | 16001000 | 124 | L0/L1 Commissioning、L1 Cal/Val、L1 公开 |
| `CPR_TC__2A` | 16002004 | 89 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `GEO_ATTOBS` | — | — | 辅助数据（Cal/Val） |
| `GEO_ORBOBS` | — | — | 辅助数据（Cal/Val） |
| `MPL_ORBSCT` | — | — | 轨道数据 |
| `MSI_AOT_2A` | 16022003 | 124 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `MSI_BBS_1B` | — | — | L1 Cal/Val |
| `MSI_CLP_2A` | 16022000 | 124 | JAXA L2 Cal/Val、JAXA L2 Commissioning、JAXA L2 公开 |
| `MSI_CM__2A` | 16022001 | 124 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `MSI_COP_2A` | 16022002 | 124 | ESA L2 Cal/Val、ESA L2 Commissioning、ESA L2 公开 |
| `MSI_DRK_1B` | — | — | L1 Cal/Val |
| `MSI_NOM_1B` | 16021000 | 124 | L1 Cal/Val、L1 公开 |
| `MSI_RGR_1C` | 16021001 | 124 | L1 Cal/Val、L1 公开 |
| `MSI_SD1_1B` | — | — | L1 Cal/Val |
| `MSI_SD2_1B` | — | — | L1 Cal/Val |
| `MSI_TRF_1B` | — | — | L1 Cal/Val |
