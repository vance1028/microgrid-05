# BENZHI_README

## 项目说明

- 项目：vance1028/microgrid-05
- 项目用途：额济纳旗源网荷储微电网运行值班长统筹后端。围绕主网失电黑启动、离网运行、同期并网、 电池舱工作票优先级裁决、温度告警与工单派发、储能不足时柴发保障及故障恢复等业务流程， 实现一个接近生产形态的 Go HTTP 服务。
- Go 工具链：`golang:1.26`
- 前端工具链：无

## 标准构建、运行和测试命令

进入容器后执行：

```bash
# 编译
cd '/app' && GOTOOLCHAIN=local go build ./...

# 启动
cd '/app' && GOTOOLCHAIN=local go run ./cmd/server

# 测试
cd '/app' && GOTOOLCHAIN=local go test ./...
```

## Docker 构建和进入容器

```bash
chmod +x build_benzhi_docker.sh
./build_benzhi_docker.sh benzhi-task-105-amd64 linux/amd64
./build_benzhi_docker.sh benzhi-task-105-arm64 linux/arm64
docker run -it benzhi-task-105-amd64:latest
docker run -it --platform linux/arm64 benzhi-task-105-arm64:latest
```

## 题目验证命令

1. 预期退出码 1：`go test ./internal/api/ -run TestWatch -count=1 -v`

## Bug 复现

Bug 现象、触发步骤和完整错误信息见 `BUG_REPRO.md`。
