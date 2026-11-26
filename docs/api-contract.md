# API 契约说明（code / msg / data）

所有 API 返回统一信封：

```json
{ "code": <int>, "msg": "<string>", "data": <object|array> }
```

## 成功码（重要）

历史原因，成功码不统一，客户端必须按接口区分：

| 接口 | 成功 code |
|---|---|
| `/api/containers` | `0` |
| `/api/container/stats` | `0` |
| `/api/container/updates` | `0` |
| `/api/container/:id/update/cancel`、`/api/container/:id/update/rollback` | `0` |
| 其余所有接口（auth / compose / image / version / backup / …） | `200` |

**判断成功的服务端标准**（`jsonOrError` 与客户端一致）：`code == 0 || code == 200`。
新增客户端时务必同时接受两者；已有 Web/Swift/Flutter 端均按此处理（Flutter 的容器列表接口强制要求 `0`）。

> 统一为单一 `200` 需要服务端与所有 App 同步发版，暂列为独立事项；
> 在此之前以本文档为准，不要假设所有接口都返回 200。

## 错误码

| code | 含义 |
|---|---|
| `400` | 参数错误 / `type` 参数非法 |
| `401` | 未授权（由 go-zero 中间件/登录逻辑返回，HTTP 状态同步为 401） |
| `404` | 资源不存在（更新记录、镜像等） |
| `409` | 业务冲突（容器已更新、镜像被占用、禁止删除运行中/自身/ compose 纳管容器） |
| `500` | 服务端内部错误 |
| `50000` | 框架层未分类错误（httpx 默认 handler） |

## GET 副作用接口（已弃用，保留兼容）

以下 GET 会写文件，不要用预取/爬虫访问；请使用 POST 版本：

| Deprecated GET | 推荐 POST |
|---|---|
| `/api/container/backup` | `POST /api/container/backup` |
| `/api/container/backup2compose` | `POST /api/container/backup2compose` |

## 新增的批量/清理接口

| 方法 | 路径 | 说明 |
|---|---|---|
| `DELETE` | `/api/container/:id` | 删除已停止的容器；自身容器、compose 纳管容器、运行中容器一律拒绝 |
| `POST` | `/api/images/prune` | 批量清理未使用镜像；body `{dryRun, danglingOnly}`；`dryRun=true` 只返回清单 |
| `GET` | `/api/networks/orphans` | 列出未被容器使用的网络 |
| `POST` | `/api/networks/orphans/clean` | body `{ids:[...]}`，清理前再次确认无容器连接 |
| `POST` | `/api/compose/trash/purge` | 清空 compose 回收站；query `olderThanHours` 仅清理过期项 |

## 容器采纳为 compose 栈

`POST /api/container/:id/adopt`，body `{filename?, switch?}`：

- `switch=false`（默认）：只生成配置预览。返回 `filename/serviceName/projectName/content/requiredEnv/warnings`。
  容器专属的环境变量、命令、标签值一律写成 `${DC_ADOPT_...?}` 引用（带 `?` 的强引用），
  原值保存在服务端内存，**不会以明文出现在配置或接口响应中**。
- `switch=true`：校验并写入 stacks → 后台切换：原容器改名为 `<项目>-<服务>-bak-<时间戳>` 保留 →
  按原配置创建带 compose 标签的新容器 → 启动 → 健康确认（60s 窗口）。
  **任一步失败自动回滚**：删除新容器、备份改回原名并恢复运行。返回 `taskID`，
  进度与结论经 `GET /api/progress/:taskid` 查询。

支持的配置范围：镜像、端口映射（需固定宿主端口）、bind/命名卷挂载、环境变量、
restart 策略、自定义网络（以 external 方式保留原网络）、healthcheck、labels、user、
entrypoint/command（与镜像默认不同时）。暂不支持：`--mount` 高级挂载与 tmpfs、
随机宿主端口、`--rm` 容器、compose/swarm 纳管容器、DC 自身容器。
compose 部署任务结果新增 `hints` 字段：地址池耗尽、容器名冲突、端口占用等
已知失败会给出可操作提示（`steps` 同步附带，老客户端读 `output` 不受影响）。
