# 下载器参数与热更新

下载器为所有数据源使用统一的 `DownloadParameters` 语义。数据源配置只描述数值和协议能力，传输、分段、慢连接回收与校验并发均通过同一套字段加载和校验。

运行配置文件默认位于 `~/.config/satellite-data/download-parameters.json`，也可以通过 `SATDOWN_DOWNLOAD_CONFIG_FILE` 指定。文件使用版本化 JSON，配置文件只需要列出要覆盖的来源，未列出的来源继续使用环境变量和内置默认值。

```json
{
  "version": 1,
  "providers": {
    "earthcare": {
      "minimum_transfer_concurrency": 4,
      "initial_transfer_concurrency": 4,
      "transfer_concurrency": 4,
      "verify_concurrency": 10,
      "request_timeout": "10m",
      "segment_size_bytes": 33554432,
      "recycle_slow_segments": true,
      "low_throughput": {
        "profile": "default",
        "enabled": true,
        "startup_grace": "20s",
        "window": "20s",
        "sustain": "20s",
        "floor_bytes_per_second": 524288,
        "baseline_fraction": 0.15
      }
    }
  }
}
```

通过下载器的本机 Unix Socket 调用 `POST /v1/config/reload`，新参数会在运行中加载。并发和校验 worker 会按新上限增减工作，后续任务和分段请求使用新的超时、分段与慢连接策略。正在执行的 HTTP 请求保持当前请求上下文，完成或重试后使用新配置。

`satellited` 仍然独占上游凭据，热更新接口只在下载器本机 Socket 暴露。该配置不改变出口池的公网线路并发额度。
