# microgrid-duty

额济纳旗源网荷储微电网运行值班长统筹后端。围绕主网失电黑启动、离网运行、同期并网、
电池舱工作票优先级裁决、温度告警与工单派发、储能不足时柴发保障及故障恢复等业务流程，
实现一个接近生产形态的 Go HTTP 服务。

## 用途

- **黑启动**：主网单回路失电后，值班长通过构网型储能（电池舱）在 15 分钟内完成黑启动，
  风电、光伏与储能协同支撑辖区负荷离网运行。
- **同期并网**：主网恢复后向盟调度中心申请并网，确认电压/频率/相位同期条件后由自动同期
  装置平滑并网。
- **工作票裁决**：处于黑启动或并网支撑状态的电池舱禁止检修；检修须双人持票、先放电再挂牌；
  多班组争用时按优先级裁决。
- **温度告警**：电池舱温度超过 45°C 自动降功率并告警，值班长 10 分钟内派发工单，到场先隔离。
- **失败恢复**：黑启动失败或储能电量低于 20% 时自动切换备用柴发保障医院、水厂等关键负荷，
  同步上报调度并启动故障复盘，待储能恢复后重新并网。

## 技术栈

Go 1.26，仅使用标准库，无外部依赖，自包含可运行。

## 端口

默认监听 `59537`。

## 目录结构

```
cmd/server/main.go        HTTP 服务入口与种子数据
internal/domain           领域模型：电网模式、电池舱状态机、工作票、资产
internal/store            持久化边界（内存实现，可替换）
internal/app              应用编排：值班长 DutyOfficer（黑启动/同期/工单/温度/恢复）
internal/api              HTTP 接入层（含快照编码与黑启动后台守望）
internal/worker           后台任务：温度巡检、故障恢复监督、电池舱并行巡检
config                    配置加载与校验
```

## 启动方式

```bash
go run ./cmd/server
# 或指定配置
MICROGRID_CONFIG=config/config.json go run ./cmd/server
```

## 主要接口

| 方法 | 路径 | 说明 |
| ---- | ---- | ---- |
| GET  | /healthz | 健康检查 |
| GET  | /api/state | 微电网整体状态快照 |
| POST | /api/grid/blackout | 上报主网失电并触发黑启动 |
| POST | /api/grid/blackstart | 显式触发黑启动（幂等） |
| POST | /api/grid/blackstart/complete | 黑启动构网完成，进入离网 |
| POST | /api/grid/blackstart/fail | 标记黑启动失败 |
| POST | /api/grid/restore | 上报主网恢复 |
| POST | /api/grid/sync/apply | 向盟调度中心申请并网 |
| POST | /api/grid/sync/approve | 调度中心批准 |
| POST | /api/grid/sync/conditions | 上报同期条件 |
| POST | /api/grid/sync | 自动同期装置并网 |
| POST | /api/batteries/{id}/temperature | 上报电池舱温度 |
| POST | /api/batteries/{id}/work | 申请工作票（巡检/检修/运行） |
| POST | /api/batteries/{id}/discharge | 检修前放电完成 |
| POST | /api/batteries/{id}/lockout | 放电后挂牌 |
| POST | /api/batteries/{id}/release | 释放工作票 |
| POST | /api/batteries/{id}/recharge | 恢复储能电量 |
| POST | /api/workorders/{id}/dispatch | 派发工单 |
| POST | /api/workorders/{id}/close | 工单办结 |
| POST | /api/workorders/escalate | 将超期未派发的工单上报盟调度中心 |
| POST | /api/recovery/diesel | 手动切换柴发 |
| POST | /api/recovery/retry | 储能恢复后重新并网 |
| GET  | /api/alarms | 告警列表 |
| GET  | /api/workorders | 工单列表 |
| GET  | /api/reports | 调度报告/故障复盘列表 |
| GET  | /api/sweep | 电池舱并行巡检结论（SOC/温度/状态） |

### 工单超期上报

温度告警会按 `work_order_deadline`（默认 10 分钟）生成待派发工单。到期仍未派发的工单
必须上报盟调度中心：故障恢复监督后台每 `recovery_interval` 自动执行一次，值班长也可以
`POST /api/workorders/escalate` 立即执行。上报会把工单置为 `escalated`、追加一条
`work_order_overdue` 告警和一条 `work_order_escalated` 报告。

上报时会先把台账整理成「先电池舱、同舱内按截止时间、再按编号」的阅读顺序，便于按舱查看。
整理不改变该上报哪几张工单：**尚有时间的工单不会被上报**，超期的工单也不会被漏掉。

### 电池舱并行巡检

`GET /api/sweep` 对全部电池舱并行给出巡检结论，逐舱返回 SOC、温度、状态与是否健康，
并汇总 `unhealthy` 数量。判据取值班长自己的阈值配置，不另存一份副本。

## 测试方法

```bash
go fmt ./...
go mod tidy
go mod verify
go list -mod=readonly -m all
go build ./...
go test -timeout=120s -count=1 ./...
```

测试覆盖正常路径、错误路径、状态迁移、并发/取消行为与失败恢复，不依赖任何外部服务。

Dockerfile 里还有一个 `verify` 阶段，把上面这几项检查放进 builder 镜像里跑一遍：

```bash
docker build --target verify .
```

它是单独一个目标，不在默认构建路径上；`docker build .` 只出运行镜像，不跑测试。

## Docker

```bash
# 构建（支持 amd64 / arm64）
docker build -t microgrid-duty:latest .

# 运行
docker run --rm -p 59537:59537 microgrid-duty:latest

# 指定架构构建（多架构清单需要 --push 到 registry，本地 --load 一次只能装一个架构）
docker build --platform linux/amd64 -t microgrid-duty:amd64 .
docker build --platform linux/arm64 -t microgrid-duty:arm64 .
```

最终镜像基于 distroless，仅保留运行二进制与配置文件，`EXPOSE 59537`。
