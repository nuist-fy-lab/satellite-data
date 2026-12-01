# Module CI/CD

The active repository is `nuist-fy-lab/satellite-data`. The legacy
`nuist-fy-lab/satellite-data-downloader` repository is archived.

This repository is public and uses GitHub-hosted runners. Private
`nuist-fy-lab` repositories use the c2ln1 organization runner scale set
`c2ln1-org`, fixed to Slurm partition `p1shr`, 4 CPUs and 16 GiB.

## Local Git hooks / 本地 Git 钩子

在每个工作树运行一次 `npm ci` 安装 Husky。提交时检查暂存差异的空白问题，并对暂存的
Go 文件运行 `gofmt` 检查，对 JavaScript、Python 和 Shell 文件检查语法。修改 Python
文件时使用 Python 3.11 或更新版本，可通过 `SATELLITE_DEPLOY_PYTHON` 指定解释器。
检查保留工作区和暂存区的内容，完整测试由开发者按改动范围运行，并由 CI 复验。

## Selection / 模块触发

Every PR and push to `main` runs a small selection job and the final `test`
check. Expensive jobs run only when selected. Go modules are selected using the
transitive local import graph, including tests and platform-specific files.
Shared packages automatically select all consumers; newly added standalone
libraries also receive tests. Non-Go package resources, including embedded SQL,
JSON profiles and Web assets, invalidate their consumers.

每个 PR 和 main 推送均运行轻量选路与最终 `test` 检查，按需运行耗时任务。
共享包按传递依赖触发所有使用方，避免只根据目录名称漏掉跨模块影响。

| Example change / 改动 | Go tests, race checks and builds / Go 检查与构建 | Other checks / 其他检查 |
| --- | --- | --- |
| `cmd/satellite/` | CLI | — |
| `cmd/satellited/` | Control plane / 控制面 | PostgreSQL migration and state integration |
| `cmd/satellite-data-downloader/` | Downloader / 下载器 | — |
| `cmd/satellite-checksum-sidecar/` | Sidecar | — |
| `internal/state/` | Control plane | PostgreSQL |
| `internal/dataplane/transfer/` | Downloader + Sidecar | — |
| `internal/dataplane/model/` | Control plane + Downloader + Sidecar | PostgreSQL (state consumes this contract) |
| `web/static/` | Control plane (embedded assets) | JavaScript, styles, HTML, desktop/mobile Firefox |
| `web/*.test.mjs`, `web/visual-check.mjs` | — | Web checks only |
| `deploy/systemd/` | — | Deployment tests, host guards, deployment archive |
| `deploy.sh` | — | Deployment tests / 部署检查 |
| Migration scripts / 数据库迁移脚本 | — | PostgreSQL + deployment checks and archive |
| `README*`, `docs/`, `.husky/`, root npm configuration | — | Selection and final status only |
| `go.mod`, `go.sum`, CI infrastructure, unknown root inputs | All / 全量 | All / 全量 |

Related modules test their command and transitive dependency packages; race
checks retain the existing state, dispatch, HTTP and dataplane coverage. Tests
can introduce additional consumers, so the table describes the current graph.
The workflow summary lists the actual selection for each run. Configure branch
protection against the always-running `test` check.

GitHub-hosted Ubuntu runs the complete race suites for the selected packages
with cgo enabled and runs the desktop and mobile layouts in Firefox ESR. The
jobs have wall-clock limits that also cover process shutdown. A failed browser
run uploads the geckodriver log and screenshots captured before the failure.

To reproduce the calendar and HTTP checks in a disposable Linux workspace,
use the workflow's versions of Go, Node.js and Selenium, a C compiler, and the
Firefox ESR and geckodriver versions printed by the workflow:

```sh
npm install --prefix /tmp/satellite-visual --no-save --ignore-scripts selenium-webdriver@4.35.0
FIREFOX_BIN=/path/to/firefox GECKODRIVER=/path/to/geckodriver \
  GECKODRIVER_LOG=/tmp/satellite-geckodriver.log NODE_PATH=/tmp/satellite-visual/node_modules \
  timeout --kill-after=15s 4m node web/visual-check.mjs
CGO_ENABLED=1 timeout --kill-after=15s 8m \
  go test -race -count=1 -timeout=5m ./internal/state ./internal/httpapi
```

## Releases / 发布

PRs compare their head against the merge base with the target branch. Pushes
compare against the **last published `ci-latest` target**, so failed, superseded
or skipped runs cannot hide unpublished changes. A missing or unrelated base
triggers a complete bootstrap build. Documentation-only pushes skip publishing
when there are no outstanding runtime changes.

main 推送以“上一次成功发布”为基线累计差异。即使前一次运行失败或因新提交而
跳过发布，后续推送也会补上所有尚未发布的模块。

After every selected check passes, same-repository PRs publish only rebuilt
assets to `ci-pr-<number>-<sha12>`. These prereleases are **partial bundles**.
Fork PRs run checks and retain short-lived artifacts without publishing releases.

On `main`, the publisher downloads and checks the existing bundle's GitHub
SHA-256 digests, then combines rebuilt artifacts with verified unchanged assets.
It independently checks the accumulated diff before allowing reuse. `ci-latest`
contains:

- `satellite`, `satellited`, `satellite-data-downloader`, `satellite-checksum-sidecar`;
- `deployment.tar.gz`, containing `deploy/systemd/` and the maintenance Python/MJS tools;
- `build-manifest.json`, with the bundle target and actual source SHA/digest per current asset;
- `SHA256SUMS`, covering every other asset, plus up to two prior binary bundle slots;
- layout screenshots when the Web checks ran.

An inherited binary's `source_sha` can be older than the bundle target. History
suffixes identify earlier **bundle targets**. A docs-only commit may be newer than
`ci-latest`; it does not need a new binary release. The first modular release
rebuilds everything and upgrades the old binary-only bundle automatically.

Publication is serialized. Stale runs skip publishing; failed creation or
read-back verification attempts to restore the previous release. Every new
release is downloaded again to check its target, asset digests, manifest,
checksums and unchanged inputs. Release publication does not install artifacts
or restart production services.

发布完成后会重新下载验证；若创建或读回校验失败，尝试恢复上一套发布。
此流水线发布可部署产物，不会自动重启生产服务。

## Production install / 生产安装

Run from the workstation with Bash, Python 3.11 or newer, GitHub CLI and SSH
access via `c2ln1` to `c2ln7`. Use the full commit SHA of the CI release.
Set `SATELLITE_DEPLOY_PYTHON` if the workstation interpreter is outside
`PATH`. On `c2ln7`, the installer uses `python3.11` and loads the cluster's
`python/3.11.12` module when needed. The production site's
`~/.config/c2ln7-satellite/active` marker must be present.
For maintenance and migration tools that import `sqlite3`, use a Python
3.11 environment with that module available, such as the site's `fzr`
Conda environment.

```sh
./deploy.sh --dry-run ci-latest <full-commit-sha>
./deploy.sh ci-latest <full-commit-sha>
```

校验 GitHub 发布目标、资产 SHA-256、构建清单和 `SHA256SUMS` 后，脚本在
`c2ln7` 安装服务二进制并原子切换 `~/.config/c2ln7-satellite/release`。仅重启
内容变化的服务，按控制面、下载器、校验进程的顺序执行。检查运行中的二进制、
控制面 HTTP 和下载器 Unix Socket。激活失败时尝试切回上一个版本并恢复已尝试
重启的服务。`--dry-run` 只下载和校验，适用于部署前核对提交和产物来源。

也可以指定 `ci-pr-<number>-<sha12>`。部分发布沿用当前版本中未提供的服务
二进制，安装前须核对其与发布基线的兼容性。使用此脚本执行二进制更新，
数据库迁移和站点配置变更按各自运维流程执行。

## Operations / 操作

For a PostgreSQL-backed control plane, set
`SATELLITED_ARCHIVE_SCAN_TEMP_TABLESPACE` to a dedicated tablespace on a
reliably mounted filesystem to place the archive scan's temporary table,
indexes and query spill there. Create the tablespace first and grant the
control plane's database role `CREATE` on it. The setting applies to the
scan session and its inventory reconciliation. The control plane closes that
session after the scan. Unset the setting before retiring the tablespace.

Run **CI → Run workflow → full: true** for a complete rebuild. Run
**Release verification** to verify the published rolling bundle; optionally
provide its expected SHA. An empty expected SHA accepts the published target,
allowing newer documentation commits on `main`.

Local checks for the CI implementation use Python 3.11 and Bash:

```sh
PYTHONDONTWRITEBYTECODE=1 python3.11 -m unittest discover -s deploy/ci/tests -v
bash -n deploy/publish-ci-release.sh
bash -n deploy.sh
python3.11 deploy/ci/plan.py --base <published-or-merge-base-sha> --head HEAD
```

Builds and service integration tests run in GitHub Actions. Production
installations on `c2ln7` consume the verified CI artifacts.
