# Webuddy 2.0 全新企业级私有化部署与验收指南

Webuddy 2.0 默认**100% 自托管在客户自己的服务器 / VPC / 内网机房**，代码、TMH 业务图谱、审查记录、自动化测试真机截图与 `/mcp/v2` 共享上下文全部落盘在客户侧持久化卷中，**零数据回传给供应商**。

---

## 三种私有化部署模式对比

| 部署模式 | 适用环境 | 核心命令 | 内置能力 |
| :--- | :--- | :--- | :--- |
| **模式 A：Docker Compose 标准部署（推荐）** | 有外网或国内镜像源的 Linux / macOS 服务器 | `./start.sh` | MySQL 8.4 + 平台镜像 + `webuddy_core` + Headless Chromium + `/data` 持久化卷 + 10 条内置 SOP |
| **模式 B：完全离线 / 断网内网部署** | 金融/政企纯内网、隔离 VPC | 有网机 `./start.sh export-offline`<br/>内网机 `./start.sh load-offline && ./start.sh` | 零外网依赖，`webuddy-offline-bundle.tar.gz` 一包带走全部镜像 |
| **模式 C：单机轻量无 Docker（systemd）** | 低配云主机、测试机、无法跑 Docker 的宿主机 | 编译 `agentflow` 单二进制 + `systemd` | 占用极低（<150MB 内存），配合 `AGENTFLOW_MCP_V2_STORE` 与 `AGENTFLOW_AUTOTEST_DIR` 持久化 |

---

## 模式 A：Docker Compose 3 分钟标准私有化部署

```bash
git clone https://github.com/auntunt/webuddy-next-loopforge.git
cd webuddy-next-loopforge
./start.sh
```

`compose.yaml` 已默认配置以下企业级持久化环境变量（全部挂载在持久化卷 `platform-data:/data` 与 `${WEBUDDY_DATA_DIR}`）：
- `AGENTFLOW_MCP_V2_STORE=/data/mcp_v2.json` — `/mcp/v2` 共享上下文、Token Scope 策略与审计日志
- `AGENTFLOW_AUTOTEST_DIR=/data/autotest` — AI 自动化测试固化脚本、版本快照、判例库与 Chrome 真机截图
- `WEBUDDY_CORE_DIR=/app/webuddy_core` — 内置零依赖 TMH 多语言代码图谱引擎
- 镜像已内置 `chromium`，开箱即支持 **Headless Chrome CDP 0-Token 真机回归与五步自愈**。

---

## 模式 B：完全离线 / 内网断网部署（Air-Gapped）

1. **在有网跳板机导出离线镜像包**：
   ```bash
   ./start.sh export-offline webuddy-offline-bundle.tar.gz
   ```
2. **将代码目录与 `webuddy-offline-bundle.tar.gz` 拷贝至内网目标机并一键导入启动**：
   ```bash
   ./start.sh load-offline webuddy-offline-bundle.tar.gz
   ./start.sh
   ```

---

## 模式 C：单二进制 + systemd 轻量部署（生产已验证）

```bash
CGO_ENABLED=0 go build -o /opt/webuddy-loopforge/bin/agentflow ./cmd/agentflow
```

建议在 `/etc/systemd/system/webuddy-loopforge.service.d/mcp-v2.conf` 中显式固定持久化目录（避免落入 `/tmp`）：
```ini
[Service]
Environment=WEBUDDY_DATA_DIR=/opt/webuddy-loopforge/data
Environment=AGENTFLOW_MCP_V2_STORE=/opt/webuddy-loopforge/data/mcp_v2.json
Environment=AGENTFLOW_AUTOTEST_DIR=/opt/webuddy-loopforge/data/autotest
```

---

## 部署后一键全功能自动化验收（含完整 `/mcp/v2` 多 Agent 测试）

任意模式启动完成后，执行一条命令即可端到端验收 **健康检查 + 10 条内置 SOP + `/mcp/v2` 9 工具多 Agent 协作 + 并发乐观锁 + 密钥拦截 + 审计留存**：

```bash
./start.sh verify http://127.0.0.1:8090
# 或直接验证已部署的域名（传入个人访问密钥）：
bash scripts/verify-private-deploy.sh https://webuddy.bbstack.date <YOUR_API_TOKEN>
```
