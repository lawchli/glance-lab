# glance-lab-collector API 参考（中文）

面向 Linux / WSL2 的独立只读监控后端。Go 标准库实现，编译成一个二进制；不依赖前端、Python、数据库或 Prometheus 客户端库。所有采样在后台运行，HTTP 只读取缓存，不触发命令、文件扫描或上游请求。

## 构建和运行

```sh
GOTOOLCHAIN=local GOMAXPROCS=2 GOCACHE="$HOME/.cache/portal-go" CGO_ENABLED=0 go build -p 2 -o glance-lab-collector .
GOTOOLCHAIN=local GOMAXPROCS=2 GOCACHE="$HOME/.cache/portal-go" go vet -p 2 ./...
GOTOOLCHAIN=local GOMAXPROCS=2 GOCACHE="$HOME/.cache/portal-go" go test -p 2 ./...
./glance-lab-collector --config config.example.json
```

Go 版本按 go.mod 使用本机 1.27.4，不下载其他工具链。直接运行 `./glance-lab-collector` 也可以。`--listen` 覆盖配置文件中的监听地址；`--help` 查看参数。配置只在启动时读取，未知字段或无效间隔会导致启动失败。SIGINT / SIGTERM 会关闭 HTTP、后台协程和自己的 nvidia-smi 子进程。

沙盒试跑使用 `./glance-lab-collector --config /tmp/collector-smoke.json --listen 127.0.0.1:8012`；正式部署由宿主侧安排进程管理。当前交付没有安装或启动正式服务。

## 配置

完整默认值见 [config.example.json](config.example.json)。支持 `~/` 展开为运行用户的 home，不展开 `$VAR`；路径建议使用绝对路径。空目录或不存在的目录会返回不可用，不会创建目录。

| 字段 | 默认值 | 说明 |
|---|---|---|
| listen | `127.0.0.1:8002` | HTTP 监听地址 |
| allowed_origins | `[]` | 浏览器 CORS 精确来源列表，例如 `["http://myhost:8000"]`；无路径、无末尾 `/`，不支持通配符 |
| sample_seconds | `2` | 系统、tmux 和日志的采样秒数，也是 GPU 流的间隔，范围 1–60 |
| history_seconds | `3600` | GPU / CPU / 内存的历史保留秒数；至少一个采样周期，最多 86400 秒、10000 点 |
| metadata_seconds | `10` | 进程、会话活动、额度和训练数据的采样间隔 |
| proc_root | `/proc` | Linux procfs 或测试夹具目录，bwrap 沙盒（scripts/sandbox-collector.sh）自动改成 `/hostproc` |
| hwmon_root | `/sys/class/hwmon` | 读取 `hwmon*/temp*_input`，单位毫摄氏度 |
| disk_paths | `["/"]` | statfs 目标路径，可为空数组；9p 与普通文件系统均可 |
| nvidia_smi | `""` | 留空时先找 PATH，再找 `/usr/lib/wsl/lib/nvidia-smi`；也可指定程序名或路径 |
| tmux_snapshot | `~/.local/state/glance-lab/tmux-snapshot.tsv` | 外部生产的 TSV 文件，最大 1 MiB |
| tmux_panes_dir | `""` | 外部生产的窗格索引和文本目录，空字符串禁用窗格输出 |
| tmux_stale_seconds | `60` | 会话快照按文件 mtime 判断过期，窗格按 captured_at 判断 |
| tail_lines | `20` | 快照和尾部接口默认的行数，范围 1–150 |
| logs | `[]` | 最多 100 项。每项填唯一 name、path 或 glob（二选一），kind 供前端分类 |
| usage_snapshot | `""` | 外部可信脚本生成的 codexbar JSON 路径，空字符串仅使用 Codex rollout 额度 |
| usage_stale_seconds | `900` | 按额度快照 updated_at 判断过期，范围 1–86400 |
| claude_root | `~/.claude/projects` | Claude 会话目录 |
| codex_root | `~/.codex/sessions` | Codex 会话元数据、活动和额度的目录 |
| agy_root | `~/.gemini/antigravity-cli/conversations` | agy 会话目录 |
| session_limit | `100` | 三种会话合并后最多返回数，优先主会话，组内按 mtime 倒序。范围 1–10000 |
| session_recent_seconds | `86400` | 只列最近一天修改的会话，可调，最多一年 |
| tensorboard_root | `~/runs` | TensorBoard runs 根目录 |
| training | `null` | 最多 32 个数据源，每项填 type、唯一 name 和 root。省略或填 null 时用 tensorboard_root 注册名为 tensorboard 的来源。填 [] 关闭训练曲线 |
| experiments_url | `""` | 可选：转发另一个 JSON 状态接口到 /api/experiments（glance-lab 没有自带对应组件）；空字符串禁用；支持无凭据 HTTP(S) |
| experiments_seconds | `10` | 上游刷新间隔；单次超时 4 秒、响应最大 4 MiB，不跟随重定向 |

metadata_seconds、experiments_seconds、tmux_stale_seconds 的范围是 1–86400 秒。默认历史环形缓冲各 1800 点，仅占内存；停机即丢失。实际采样中断时不补点，也不会用 0 填充。重启和采样偏移可能使点数少于上限。

下面的配置片段可合并进主配置。路径对应采集器进程可见的挂载位置，usage_snapshot 和日志路径按实际生产者输出调整。

```json
{
  "tmux_panes_dir":"~/.local/state/glance-lab/tmux-panes",
  "usage_snapshot":"~/.local/state/glance-lab/usage.json",
  "tail_lines":20,
  "logs":[
    {"name":"train","glob":"~/training/job-*/nohup.out","kind":"training"},
    {"name":"agy","path":"~/training/agy.log","kind":"agent"}
  ],
  "training":[
    {"type":"tensorboard","name":"tb","root":"~/runs"},
    {"type":"jsonl","name":"jobs","root":"~/training"},
    {"type":"mlflow","name":"mlflow","root":"~/mlruns"},
    {"type":"wandb","name":"wandb","root":"~/project"}
  ]
}
```

Glance 从服务端读取接口无需 CORS。Dashy 在浏览器中请求时，把浏览器地址栏中的完整来源加入 allowed_origins；允许来源的 OPTIONS 返回 204，并允许 Accept 和 Content-Type 请求头，其他来源的 OPTIONS 返回 403。所有接口都没有认证，CORS 仅控制浏览器读取；远程开放监听需由宿主的网络和反向代理决定访问范围。

## 接口约定

GET 接口返回 JSON，字段 snake_case，时间戳为 Unix 秒；`*_seconds`、uptime 是时长。内存和磁盘数值都是 byte，GPU 时钟为 MHz，功率 W，温度 °C，占用率为 0–100。

各数据源带有状态：

```json
{"available":true,"stale":false,"updated_at":1795016430}
```

`updated_at` 是成功采样时间；tmux 用快照 mtime。0 表示没有成功采样。失败时带安全的 `error` 描述，不返回命令输出、完整命令行或上游错误正文。GPU 流失败时保留旧值并置 available=false、stale=true；实验上游失败后若有旧值则仍 available=true，同时 stale=true。其他数据源读取失败会返回本次可获取的部分数据和明确状态，前端应先判断状态。刚启动尚未采样时，各接口可能暂时只有状态字段，前端需容忍。

### GET /api/gpu

每张卡按 UUID 独立保存历史，index 来自驱动。N/A 为 null；mem_used / used / total 为 byte。每张卡有独立 updated_at。多 GPU 的行依次到达，所以同一响应各卡的时间可能相差一个采样周期。

```json
{
  "available":true,"stale":false,"updated_at":1795016430,
  "gpus":[{
    "index":0,"name":"NVIDIA GeForce RTX 4070 Laptop GPU","uuid":"GPU-example",
    "updated_at":1795016430,
    "utilization":{"gpu":1,"memory":0},
    "memory":{"used":950009856,"total":8585740288},
    "power":{"draw":4.56,"limit":null},
    "temperature":44,"fan":null,"clocks":{"sm":360,"mem":405},"pstate":"P8",
    "history":[{"time":1795016430,"util":1,"mem_used":950009856,"power":4.56,"temp":44}]
  }],
  "processes":{"available":true,"stale":false,"updated_at":1795016425,"items":[]}
}
```

原生 Linux 的 processes.items 例如：

```json
[{"gpu_uuid":"GPU-example","pid":1234,"process_name":"python","used_memory":1073741824}]
```

采样只启动一个常驻 `nvidia-smi --query-gpu=... --format=csv,noheader,nounits -lms 2000`，没有逐次创建 GPU 查询进程。流退出/连续无有效数据（3 个采样周期加 5 秒）后，1、2、4…60 秒退避重启；稳定运行 30 秒后重置退避。compute-apps 每 10 秒另查一次，超时 5 秒。WSL 返回空进程列表是正常的。无 nvidia-smi 或无 GPU 时接口仍为 HTTP 200：

```json
{"available":false,"stale":true,"updated_at":0,"error":"nvidia-smi unavailable, stopped, or invalid output; retrying","gpus":[],"processes":{"available":false,"stale":true,"updated_at":0,"error":"compute query unavailable","items":[]}}
```

### GET /api/system

CPU 首次采样没有差值，所以 usage_percent 和每核值为 null；后续从 /proc/stat 差分计算，idle 包括 iowait，不重复计算 guest。内存 used = MemTotal − MemAvailable；老内核缺 MemAvailable 时以 free + buffers + cached + reclaimable − shmem 估算。

```json
{
  "available":true,"stale":false,"updated_at":1795016430,
  "cpu":{"usage_percent":4.2,"cores":{"cpu0":6.1,"cpu1":2.3}},
  "load":[0.21,0.12,0.12],
  "memory":{"total":12540809216,"available":10913464320,"used":1627344896,"used_percent":12.98,"swap_total":0,"swap_used":0},
  "uptime":94529.93,
  "temperatures":{"available":false,"stale":true,"updated_at":0,"error":"no readable temperature sensors","sensors":[]},
  "disks":[{"path":"/mnt/c","available":true,"stale":false,"updated_at":1795016430,"filesystem":"9p","total":482459586560,"used":366080090112,"available_bytes":116379496448}],
  "history":[{"time":1795016430,"cpu":4.2,"mem_used":1627344896,"mem_percent":12.98}]
}
```

load 顺序为 1、5、15 分钟。原生 Linux 温度有值时，sensors 例如 `[{"sensor":"coretemp/temp1_input","label":"Package id 0","celsius":43.5}]`；WSL 无温度返回不可用，不返回虚构的 0。磁盘 used = blocks − bfree，available_bytes 使用 bavail，所以包含保留块的文件系统上 total 不一定等于 used + available_bytes。ext 系列显示为 `ext`，未识别文件系统显示 magic 十六进制；不存在的路径有 available=false。

前端可以独立渲染 CPU 和内存组件。CPU 当前值用 `cpu.usage_percent` 和 `cpu.cores`，曲线用 `history[].time` 和 `history[].cpu`，其中 null 表示缺少 CPU 差分。内存当前值用 `memory`，曲线用 `history[].time` 和 `history[].mem_percent` 或 `history[].mem_used`。两个组件可以共享一次 /api/system 请求。

### GET /api/tmux

```json
{
  "available":true,"stale":false,"updated_at":1795016430,
  "sessions":[{
    "session_name":"train","windows":1,"created":1795001438,"attached":0,"activity":1795001438,
    "pane":{
      "tail":["step 3500/7000","saving checkpoint"],"captured_at":1795016429,"line_count":150,
      "stale":false,"progress":{"percent":50,"raw":"step 3500/7000"}
    }
  }]
}
```

文件太旧仍返回会话，但 stale=true，error 为 `tmux snapshot too old`；文件缺失/无效则 available=false。输入是 session_name、windows、created、attached、activity 五列 TSV，可带标题行。空文件代表无会话。

**采集器从不连接 tmux，也不生成快照。** 宿主独立任务每 10–30 秒写入并原子 rename 到配置路径即可。生产者可使用 `tmux list-sessions -F '#{session_name}\t#{session_windows}\t#{session_created}\t#{session_attached}\t#{session_activity}'` 的对应格式，但需让列间是实际 Tab（某些 shell/tmux 不展开文字 `\t`）。样例见 samples/tmux-snapshot.tsv。不要向采集器开放 tmux socket。

可选的 `pane` 来自外部脚本约每 5 秒生成的 `tmux_panes_dir`。其中 `index.tsv` 按会话名、文件名、抓取时间（Unix 秒）、行数排列，列之间为 Tab。文件名可以是基名 `train` 或 `train.txt`，对应目录内的 `train.txt`。会话没有可读窗格时省略 `pane`。其中 `line_count` 是脚本上报的计数，`tail` 是采集器清理后返回的末尾行，`stale` 独立按抓取时间判断。样例见 `samples/tmux-panes/`。

同一目录里还可以有 `windows.tsv`，列出每个窗口和窗格，有了它会话会多一个 `window_list`（没有这个文件就省略，旧脚本照常可用）。列依次是 session_name、window_index、window_name、window_active、pane_index、pane_active、command、path、filename、captured_at、line_count，Tab 分隔，可带标题行；filename 为空表示这个窗格没抓输出。解析不了的行单独跳过。没有 index.tsv 时，会话的 `pane` 取当前窗口的当前窗格。

```json
"window_list":[{"index":0,"name":"train","active":true,"panes":[
  {"index":0,"active":true,"command":"python","path":"/home/you/project","captured_at":1795016429,"line_count":150,"progress":{"percent":50,"raw":"step 3500/7000"}},
  {"index":1,"active":false,"command":"nvtop","path":"/home/you","captured_at":1795016429,"line_count":12}]}]
```

`scripts/tmux_feeder.sh`（仓库根目录） 一次写齐快照、index.tsv、windows.tsv 和每个窗格的 `pane-N.txt`（N 是 tmux 的 pane id），默认每 5 秒一次，`--once` 只跑一次。路径用环境变量 `TMUX_FEED_SNAPSHOT`、`TMUX_FEED_PANES_DIR` 指定，`TMUX_FEED_INTERVAL` 和 `TMUX_FEED_LINES`（默认 200）可调。tmux 3.4 会把 `-F` 里的控制字符转义（Tab 变成 `_`），所以脚本先用 `<|>` 分隔再换成 Tab。内容没变的窗格文件不重写，已关掉的窗格文件会删掉。

### GET /api/tmux/{session}/tail?lines=150&pane=1.0

```json
{
  "session_name":"train","captured_at":1795016429,"line_count":150,"stale":false,
  "tail":["warming up","step 3500/7000","saving checkpoint"],
  "progress":{"percent":50,"raw":"step 3500/7000"}
}
```

加 `pane=窗口.窗格`（比如 `pane=1.0`）取某个窗格的输出，这需要 windows.tsv；格式不对返回 400，没有这个窗格返回 404。会话名按 URL 路径段编码。省略 lines 时用 tail_lines，超过 150 按 150 处理，无效或非正整数返回 400。窗格快照缺失时返回 404，过期的快照仍返回旧行及 `stale:true`。

### GET /api/logs

```json
{
  "available":true,"stale":false,"updated_at":1795016430,
  "logs":[{
    "name":"train","path":"/home/you/training/job-7/nohup.out","kind":"training",
    "available":true,"stale":false,"updated_at":1795016430,
    "size":189012,"modified_at":1795016428,
    "tail":["Epoch 3/10","checkpoint saved"],
    "progress":{"percent":30,"raw":"Epoch 3/10"}
  }]
}
```

path 和 glob 只选一种。glob 使用 Go 文件名通配语法，匹配多个普通文件时选择 mtime 最新的一个，时间相同时取路径字典序最前的一个。缺少文件时保留配置的 name 和 kind，并在该项返回 `available:false`。日志按 sample_seconds 刷新，每个文件最多读取末尾 64 KiB。窗格和日志都会清除 ANSI 转义序列，回车重绘按行处理。两者都在缓存末尾 20 行内找最新的 tqdm、step、Epoch、`[12/40]` 或百分比进度。百分比范围为 0–100。找到时返回 `progress.percent` 与清理后的原行 `progress.raw`，否则省略 progress。

### GET /api/logs/{name}/tail?lines=1

```json
{
  "name":"train","path":"/home/you/training/job-7/nohup.out","kind":"training",
  "available":true,"stale":false,"updated_at":1795016430,
  "size":189012,"modified_at":1795016428,"tail":["checkpoint saved"],
  "progress":{"percent":30,"raw":"Epoch 3/10"}
}
```

lines 的默认值、上限和错误码与 tmux 尾部接口相同。未配置的 name 返回 404，文件暂不可读则返回该日志的不可用状态。progress 来自同一份缓存，可能对应请求行数之外的行。窗格和日志尾部会暴露配置来源的原始可见输出，部署时只挂载允许门户用户看到的文件。

### GET /api/agents

```json
{
  "available":true,"stale":false,"updated_at":1795016430,
  "processes":[{
    "pid":1162168,"kind":"claude","mode":"print","model":"claude-opus-5-5",
    "session_id":"cse_01EXAMPLE0000000000000","cwd":null,
    "started_at":1794994203,"elapsed_seconds":22227
  }],
  "sessions":[
    {
      "kind":"claude","id":"parent-session","modified_at":1795016400,"size":6692907,
      "recent_events":[
        {"time":1795016396,"type":"tool_call","role":"assistant","tool":"Bash","preview":"Tool call"},
        {"time":1795016398,"type":"tool_result","role":"user","tool":"Bash","preview":"Tool result"},
        {"time":1795016400,"type":"assistant","role":"assistant","preview":"训练日志已刷新。"}
      ]
    },
    {"kind":"claude","id":"agent-child","parent_id":"parent-session","modified_at":1795016420,"size":504707}
  ],
  "session_sources":[
    {"kind":"claude","available":true,"stale":false,"updated_at":1795016430},
    {"kind":"codex","available":true,"stale":false,"updated_at":1795016430},
    {"kind":"agy","available":true,"stale":false,"updated_at":1795016430}
  ]
}
```

kind 为 claude / codex / agy；mode 为 rc / print / exec / interactive。model 和 session_id 未识别则 null，不猜默认模型。识别 `--model`、`-m`、`--session-id`、`--resume`、Claude SDK 会话 URL，以及 Codex `resume UUID` / `exec resume UUID`。只输出这些字段，绝不输出 argv、cmdline、提示词、MCP 参数或配置。读取参数有 2 MiB 上限，超长参数之后的模型/会话参数可能无法识别。

进程启动时间使用 procfs 的 btime + starttime / Linux USER_HZ(100)，秒级精度，适用于目标 amd64 / arm64 Linux。识别优先使用 cmdline 的 argv[0]，包括 Claude 的 `…/claude/versions/<版本>` 路径。bwrap 沙盒里的采集器可从 `/hostproc` 读取宿主进程的 cmdline 和 stat。exe 不可读时仍能识别上述命令，cwd 不可读时返回 null。Claude Remote Control 的会话 ID 优先取 `--sdk-url` 中的 `cse_…`。

`/api/agents` 在以下布局查找常规文件，跳过符号链接。

- Claude：`<project>/*.jsonl` 和 `<project>/<session>/subagents/agent-*.jsonl`，子代理额外有 parent_id。
- Codex：`YYYY/MM/DD/rollout-*.jsonl`，从文件名末尾提取 UUID。
- agy：根目录 `*.db`。

sessions 先列主会话，再列 Claude 子代理，两组内各按修改时间倒序。默认最近 24 小时、合计最多 100 条。每个目录有独立 session_sources 状态。目录缺失时仍返回可见进程，无法读完整目录时保留已扫描部分并标不可用。

列表中最近 10 分钟内有改动的 Claude 主会话、子代理和 Codex 会话带可选的 `recent_events`。每次最多读取每个文件末尾 128 KiB，按文件顺序给出最后 5 条可解析且带时间的事件。type 表示事件类型，role 和 tool 在识别到时出现。preview 最多 160 个 Unicode 字符，合并换行，常见密钥格式与长随机串用 `…` 替换。工具事件的 preview 是固定短语，工具输入、工具输出正文和思考内容不进入接口。agy 仅有会话元数据，可通过 logs 查看它的外部输出。

### GET /api/usage

```json
{
  "available":true,"stale":false,"updated_at":1795058300,
  "codex":{
    "available":true,"stale":false,"updated_at":1795058291,
    "name":"Codex","plan":"Plus","source":"codexbar",
    "five_hour":{"used_percent":50,"resets_at":1795068053},
    "weekly":{"used_percent":80,"resets_at":1795226019},
    "windows":[
      {"label":"Session","window_minutes":300,"used_percent":50,"resets_at":1795068053},
      {"label":"Weekly","window_minutes":10080,"used_percent":80,"resets_at":1795226019}
    ],
    "reset_credits":{"available":3,"next_expires_at":1796066633},
    "credits":{"available":false,"remaining":0},
    "extra_usage":{"used":0,"limit":0,"unit":"Credits","period":"Extra usage"},
    "pace":{"primary":"4% in deficit","secondary":"8% in deficit"}
  },
  "claude":{
    "available":true,"stale":false,"updated_at":1795058291,
    "name":"Claude Code","plan":"Max","source":"codexbar",
    "weekly":{"used_percent":90,"resets_at":1795078800},
    "windows":[
      {"label":"Weekly","window_minutes":10080,"used_percent":90,"resets_at":1795078800},
      {"label":"Fable only","window_minutes":10080,"used_percent":100,"resets_at":1795078799,"extra":true}
    ]
  },
  "agy":{"available":false,"stale":true,"updated_at":0,"error":"no local usage source"}
}
```

额度每 metadata_seconds 秒刷新。可信的宿主脚本（scripts/usage_snapshot.py）定时运行 codexbar，捕获已去掉账号信息的快照，采集器读取配置的 usage_snapshot。支持 Codex、Claude 和 agy（快照中也叫 antigravity）。各 provider 的 `windows`、`reset_credits`、`credits`、`extra_usage`、`pace` 按快照原值透传，可选字段随来源出现。`pace` 样例按窗口分为 primary 和 secondary，可直接显示短文本；`extra:true` 的窗口可作为附加额度显示。完整样例见 `samples/usage-snapshot.json`。

`five_hour` 和 `weekly` 沿用原格式，分别对应 300 和 10080 分钟。Claude 与 Codex 从非附加窗口选取。agy 分别按 `Gemini 5-hour` 和 `Gemini weekly` 选取，仍兼容旧快照的 `Gemini Models`。used_percent 是已用百分比，resets_at 为 Unix 秒或 null。Codex 缺少某个快照窗口时使用 rollout 的对应窗口。rollout 从 codex_root 按 mtime 选择最新文件，最多读尾部 256 KiB，取完整的 rate_limits 对象，独立于会话列表限制。顶层 available 表示至少一家可用。在有可用来源时，顶层 stale 表示这些来源都已过期。

### GET /api/experiments

```json
{
  "available":true,"stale":false,"updated_at":1795016430,"attempted_at":1795016430,
  "data":{"jobs":[],"status":"idle"}
}
```

data 是上游完整 JSON，示例内部字段只是演示，不对实验看板 schema 作假设。请求失败时保留最近成功的 data 和 updated_at，更新 attempted_at、stale=true 和 error；从未成功则 data=null、available=false。按配置定时刷新，访问该 API 不会刷新上游。

### GET /api/tensorboard

```json
{
  "available":true,"stale":false,"updated_at":1795016430,
  "runs":[{"name":"experiment-a/train","modified_at":1795016420,"event_files":2,"total_size":123456,"scalars_available":true}]
}
```

每个包含 `events.out.tfevents.*` 普通文件的目录算一个 run，name 相对配置根目录。根目录直接包含 event 文件时 name 为 `.`。modified_at 为该目录 event 文件的最新 mtime，total_size 为这些文件总大小。scalars_available 表示使用同一根目录的训练数据源已经缓存了标量。首次采样后两份缓存最多可能相差一个刷新周期，曲线查询以 /api/training/runs 为准。

### GET /api/training/runs

```json
{
  "available":true,"stale":false,"updated_at":1795058291,
  "sources":[
    {"name":"tb","type":"tensorboard","available":true,"stale":false,"updated_at":1795058291},
    {"name":"jobs","type":"jsonl","available":true,"stale":false,"updated_at":1795058291}
  ],
  "runs":[
    {"source":"tb","type":"tensorboard","run":"demo_run","tags":["eval/psnr","train/loss"],
     "last_step":7000,"updated_at":1795058280},
    {"source":"jobs","type":"jsonl","run":"job-7","tags":["train/loss","val/accuracy"],
     "last_step":1200,"updated_at":1795058200}
  ]
}
```

`source` 是配置名称，`type` 是适配器类型，`run` 用相对根目录的路径（根目录本身为 `.`）。MLflow 的 run 为 `<实验>/<run ID>`。tags 按字典序排列，last_step 是该 run 所有标量的最大步数。目录已出现训练文件但未写标量时，tags 为空，last_step 为 0。run 的 updated_at 是相关文件的最新 mtime。sources 提供每个来源的独立状态，来源出错时仍可使用其他来源或已成功解析的部分。

### GET /api/training/series?source=tb&run=demo_run&tag=train%2Floss&max_points=2

```json
{
  "source":"tb","run":"demo_run","tag":"train/loss","point_count":35,
  "points":[
    {"step":200,"time":1794973950.2,"value":0.14},
    {"step":7000,"time":1794974383.49,"value":0.038}
  ]
}
```

source、run、tag 必填，按 URL 查询参数编码。point_count 是降采样前的缓存点数。点按 step 升序，同一步有多条记录时优先保留时间较晚的值。时间相同则取文件路径字典序靠后、文件内靠后的记录。time 是 Unix 秒，可带小数。max_points 默认 500，上限 5000。LTTB 保留首尾点，max_points=1 时仅返回最后一点。可选的 `smooth=0.8` 在降采样前进行指数平滑，权重 0 代表原值，范围是 `0 ≤ smooth < 1`。参数无效返回 400，曲线不在缓存中返回 404。

文件每 metadata_seconds 秒扫描一次，按文件身份、大小和 mtime 复用解析缓存。HTTP 查询只在内存中做查找、平滑和降采样。单次配置最多缓存 4096 个训练文件，关联的标量总点数连同 tag 元数据按 50 万点的预算计，达到上限时相关来源标记 stale 并报告 `training cache limit reached`。TensorBoard 逐条校验 TFRecord，忽略尚未写完的尾记录和超过 8 MiB 的单条记录。JSONL、CSV 和 MLflow 的单行读取上限为 1 MiB。

### GET /api/all

一次返回 gpu、system、tmux、agents、usage、experiments、tensorboard、logs、training 九个独立缓存。training 与 /api/training/runs 一致，曲线点按需单独取。各数据源按自己的周期刷新。下例为刚启动、尚未首采时的响应。

```json
{
  "gpu":{"available":false,"stale":true,"updated_at":0,"error":"waiting for first sample"},
  "system":{"available":false,"stale":true,"updated_at":0,"error":"waiting for first sample"},
  "tmux":{"available":false,"stale":true,"updated_at":0,"error":"waiting for first sample"},
  "agents":{"available":false,"stale":true,"updated_at":0,"error":"waiting for first sample"},
  "usage":{
    "available":false,"stale":true,"updated_at":0,"error":"waiting for first sample",
    "codex":{"available":false,"stale":true,"updated_at":0,"error":"waiting for first sample"},
    "claude":{"available":false,"stale":true,"updated_at":0,"error":"no local usage source"},
    "agy":{"available":false,"stale":true,"updated_at":0,"error":"no local usage source"}
  },
  "experiments":{"available":false,"stale":true,"updated_at":0,"error":"waiting for first sample"},
  "tensorboard":{"available":false,"stale":true,"updated_at":0,"error":"waiting for first sample"},
  "logs":{"available":false,"stale":true,"updated_at":0,"error":"waiting for first sample"},
  "training":{"available":false,"stale":true,"updated_at":0,"error":"waiting for first sample","sources":[],"runs":[]}
}
```

### GET /metrics

Prometheus 0.0.4 文本，HTTP Content-Type 为 `text/plain; version=0.0.4`；此接口不是 JSON：

```text
# HELP glance_lab_gpu_available GPU stream availability.
# TYPE glance_lab_gpu_available gauge
glance_lab_gpu_available 1
# HELP glance_lab_gpu_utilization_percent GPU utilization percent.
# TYPE glance_lab_gpu_utilization_percent gauge
glance_lab_gpu_utilization_percent{index="0",uuid="GPU-example",name="NVIDIA GPU"} 1
# HELP glance_lab_cpu_usage_percent CPU busy percent.
# TYPE glance_lab_cpu_usage_percent gauge
glance_lab_cpu_usage_percent{cpu="total"} 4.2
glance_lab_cpu_usage_percent{cpu="cpu0"} 6.1
```

包含 GPU 利用率、内存控制器利用率、显存用量/总量、功率/上限、温度/风扇；CPU 总量及每核占用；系统内存 total/used/available；磁盘 total/used/available。GPU 标签 index/uuid/name，CPU 标签 cpu，磁盘标签 path/filesystem。不可用字段（包括 fan/power.limit 的 N/A）省略，不制造 0；GPU 流不可用时 glance_lab_gpu_available=0 并省略旧的读数，系统有 glance_lab_system_available。历史不会导出到 Prometheus。

### GET /healthz

```json
{"ok":true}
```

表示 HTTP 进程存活，不要求 GPU、会话目录或上游存在；各源状态在自己的接口里判断。GET 路由也支持 HEAD；其他方法返回 405，未知路径返回 404。全部响应设置 Cache-Control: no-store。

## 怎么接入一个新的训练工具

1. 在采集器可见的训练根目录下给每次运行建一个子目录，例如 `~/training/job-7/`。每次记录标量时，追加一行到这个目录的 `metrics.jsonl` 并及时 flush。step 是整数，time 建议填 Unix 秒。其他字段名就是曲线 tag，填有限数值即可。

   ```jsonl
   {"step":1000,"time":1795058100.25,"train/loss":0.19,"val/accuracy":0.8}
   {"step":1200,"time":1795058200.25,"train/loss":0.14,"val/accuracy":0.84}
   ```

2. 如果工具写 CSV，使用同一目录下的 `metrics.csv`，首行含 step 和要发布的 tag，也可加 time。CSV 每行一条记录。JSONL 和 CSV 的 time 也接受 RFC3339 字符串，省略时以 0 表示未知时间。

   ```csv
   step,time,train/loss,val/accuracy
   1000,1795058100.25,0.19,0.8
   1200,1795058200.25,0.14,0.84
   ```

3. 配置 `{"type":"jsonl","name":"jobs","root":"~/training"}`，重启采集器。`GET /api/training/runs` 将显示 `source=jobs` 和 `run=job-7`，每次刷新都能看到新写入的数据。训练工具与采集器可以各自运行，只有文件路径需要互相可见。

已有 TensorBoard 输出时，type 设为 tensorboard，root 指向 runs 目录。适配器读取早期的 simple_value 和 TF2 的零维数值 tensor，字段布局可查看官方 protobuf 定义。[Event](https://github.com/tensorflow/tensorflow/blob/v2.20.0/tensorflow/core/util/event.proto)、[Summary](https://github.com/tensorflow/tensorflow/blob/v2.20.0/tensorflow/core/framework/summary.proto)、[TensorProto](https://github.com/tensorflow/tensorflow/blob/v2.20.0/tensorflow/core/framework/tensor.proto)

已有 MLflow 文件存储时，type 设为 mlflow，root 指向 `mlruns`。读取 `mlruns/<实验>/<run>/metrics/<key>` 下的每个指标文件，包括带斜杠的 key。每行是 `时间戳毫秒 数值 步数`。应用通过 MLflow SDK 正常记录即可。

已有 Weights & Biases（wandb）时，type 设为 wandb，root 指向包含 `wandb/` 的目录（或 `wandb/` 本身）。在线和离线 run 都会在本地写 `wandb/{offline-,}run-<时间>-<id>/run-<id>.wandb`，适配器直接读这个文件，不需要安装 wandb、也不需要登录或联网。只读数值型的 history；字符串、布尔、图片、直方图等跳过，`_step`、`_timestamp` 用作步数和时间，嵌套字典的键用 `.` 连接（与 wandb 网页一致，例如 `eval.psnr`）。run 名为相对路径，`label` 字段给出 wandb 的显示名。`latest-run` 符号链接会被跳过，不会重复。写到一半的尾部记录会在下次文件变化时重读。

## 终端看曲线

默认从运行中的采集器 `http://127.0.0.1:8002` 取数据。需要指定其他地址时加 `--url`。同名 run 出现在多个来源时用 `--source` 指定配置名称。

```sh
./glance-lab-collector tags --source tb --run demo_run
./glance-lab-collector plot --source tb --run demo_run --tag train/loss --width 80 --height 16
./glance-lab-collector tags --url http://127.0.0.1:8012 --run demo_run
```

`--dir` 直接读目录，可以传数据源根目录，也可以传单个 run 目录。传单个 run 目录时，`--run` 填 `.` 或目录名。可用 `--source tensorboard`、`--source jsonl`、`--source mlflow` 或 `--source wandb` 限定适配器。终端图使用 Unicode 盲文点阵，包含步数范围、绘出的值域和最后值。

```sh
./glance-lab-collector tags --dir samples/training/tensorboard --run demo_run
./glance-lab-collector plot --dir samples/training/tensorboard/demo_run --run . --tag train/loss
```

## 原生 Linux CUDA 服务器迁移

构建对应 Linux 架构的二进制，复制二进制及自己的 JSON 配置即可。将 disk_paths 改成实际挂载点，experiments_url 改成目标看板或设空；按实际用户调整三种会话目录、TensorBoard 根目录和 tmux 快照路径。默认 proc_root、hwmon_root 通常无需变更；nvidia_smi 留空即可找 PATH，多卡自动按 UUID 分开采样。

运行用户需要能够读取 procfs、hwmon、配置中的来源，以及查询 NVIDIA 驱动。会话、日志、训练目录和外部快照可只读挂载。容器里需要显式提供 GPU 查询能力和 procfs 可见性。将凭据和 tmux socket 保留在采集器文件系统之外。

历史保存在内存。默认每 10 秒扫描会话与训练目录，未变化的训练文件复用上一次解析结果。会话树或训练目录很大时，可以增大 metadata_seconds。多卡历史内存按卡数增长。
