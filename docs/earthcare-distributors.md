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

MAAP 新订单限定为每种产品最近三个可用处理基线。下单时可指定其中一个，留空则包含最多三版，后续按日期分批检索沿用下单时的范围。访问集合和观测日期仍决定实际可下载的文件。历史订单、年历、官方索引和 G-Portal 不受此限制。

控制面启动时读取 [ESA 时间线](https://portal.maap.eo.esa.int/ini/EarthCARE/baseline/ec_baselines.html)，此后每 5 分钟检查一次。按产品拆分 Available Baselines，按部署日期保留最近三个不同代码。弹窗按官方图表的起点和时长展示完整部署历史，区分可选、历史可用和不可用基线。图表右端表示官方展示截止日。下载页可通过弹窗筛选目录，也可在已选产品中分别指定基线。弹窗中的部署日表示处理器上线时间，适用起始日表示可处理的观测日期起点。

同步失败时保留上一次成功结果，1 分钟后重试。首次同步前或时间线未列出该产品时，使用 2026-12-16 的内置快照，并用该产品各 MAAP 集合中索引到的更新代码补充。快照未列出的产品使用官方索引中最近三个不同代码。官方明确列为无可用基线或没有可确认记录的产品暂不接受订单。

## 凭据与归档

在 G-Portal 注册账号后，从 **User account services** 生成密钥对并下载私钥。生成时 G-Portal 同步注册对应公钥。进入系统 **数据访问 → 凭据**，新增 **JAXA G-Portal SSH 凭据**，填写 G-Portal 用户名、上传无口令私钥，再绑定到 **EarthCARE** 访问配置。MAAP 的现有 Token 继续绑定到独立的 EarthCARE 访问配置。 [JAXA 公钥认证公告](https://www.gportal.jaxa.jp/notice/notice/view/1502?lang=en) · [MAAP Token 入口](https://portal.maap.eo.esa.int/ini/services/auth/token/90dToken.php)

控制面通过私有套接字向下载器传递文件流，私钥保存在控制面的 Vault。JAXA SFTP 提供文件长度和修改时间，控制面用官方主机指纹校验连接。传输中断后重新读取该文件，归档时保留本地 SHA-256。 [JAXA SFTP 主机指纹](https://www.gportal.jaxa.jp/notice/notice/view/1514?lang=en)

归档根为 `Satellite_DATA/earthcare/EarthCARE`。MAAP 路径为 `MAAP/<仪器或系列>/<处理级别>/<产品代码>/<处理基线>/YYYY/MM/DD/<STAC Item ID>/`。例如 `MAAP/Synergy/L2B/AC__CLP_2B/CB/` 下，同一 Item 的 `.h5`、`.HDR` 等资产保留原名并放在同一个 Item 目录中。`JAXA/` 镜像 G-Portal 的 `/product/Standard/EarthCARE/` 子层级，例如 `JAXA/CPR+ATLID/2B.AC_CLP/vC/2026/01/20/`。原始文件名保留完整版本后缀，例如 `_vCb.h5`。日期取 UTC 观测起始日，集合由索引记录。`AC_CLP` 是历史外层目录名，规范产品键仍为 `AC__CLP_2B`，旧目录暂不作为独立产品或处理基线。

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
| `BMA_FLX_2B` | 16082001 | 0 | ESA L2 Cal/Val、ESA L2 Commissioning |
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
