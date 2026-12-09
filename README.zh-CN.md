# glance-lab（中文简介）

给一台 ML 工作站和上面跑的 AI 编程代理做的自托管面板：GPU、CPU、内存和磁盘；Claude Code、
Codex、Antigravity 的会话和额度；tmux 窗格和日志尾部；TensorBoard / JSONL / MLflow 训练曲线；Docker 容器状态、资源占用、日志查看与受保护启停控制；
以及机器上其他网页工具的入口。一页看完，手机上也好用，常驻内存约 30 MB。

glance-lab 是 [Glance](https://github.com/glanceapp/glance) 的分支，加了一组 `lab-*` 组件和一个
只读的采集服务（collector）。Glance 原有的功能都还在。界面文字目前是简体中文。

## 安装（推荐：systemd 用户服务）

需要：带 systemd 的 Linux（WSL2 在 `/etc/wsl.conf` 里开 `systemd=true`）、Go 1.27+、Python 3。
可选：`nvidia-smi`、`tmux`、Antigravity 的 `agy`、`bwrap`。安装脚本会去 GitHub 下载最新版
CodexBar 命令行（额度组件用，核对官方 sha256；不想要就加 `--no-codexbar`）。仓库里只放
glance-lab 自己的代码，Go 依赖在编译时下载，图表是 Go 直接生成的 SVG，前端是原生 JS，没有框架和 npm。
完整依赖表见英文 README 的 Dependencies 一节。

```sh
deploy/install.sh        # 编译、装到 ~/.local/share/glance-lab、启动用户服务，不需要 root
loginctl enable-linger "$USER"   # 退出登录后也保持运行
```

配置在 `~/.config/glance-lab/`：`glance.yml`（页面，保存即生效）、`collector.json`（采集什么，改完
`systemctl --user restart glance-lab-collector`）、`glance-lab.env`（监听地址等）。默认只监听
`127.0.0.1:8000`；要在手机上用，把 `GLANCE_LAB_HOST` 改成 Tailscale 等内网地址。

备选：Docker Compose（`docker-compose.yml`），tmux 和额度两个采集脚本仍装在宿主上
（`deploy/install.sh --feeders`）。详细步骤、可选的 bubblewrap 沙盒、升级和卸载见
[docs/glance-lab/DEPLOY.md](docs/glance-lab/DEPLOY.md)（英文）。

## 注意

页面会显示进程列表、会话名、代理最近事件的一行预览和 tmux 输出，打开页面的人还能增删服务卡，**不要暴露到公网**。
只监听本机或内网，或者打开 Glance 自带的 `auth:` 登录。`lab-docker` 默认只读（`allow-actions: false`），开启写控制或挂载 Docker socket 后尤其需要注意访问权限与 `protected` 保护名单。

## 许可

AGPL-3.0（沿用 Glance）。字体、图标和主题配色的来源与许可见
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
