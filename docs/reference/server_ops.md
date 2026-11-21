# 服务器与资产 (Server Operations)

Ops 不仅是一键初始化与灾备迁移平台，更是日常高效管理多台 VPS 的核心入口。

本文覆盖服务器、远端执行与业务资产三类主题，按命令命名空间逐条讲用法。清单字段的完整规范见[配置与模板](configuration.md)；连接是怎么
建立的（库内 SSH 通路 vs 系统 `ssh` / `sftp`）、密码如何在不落盘的前提下交给 `ssh`，见
[架构与信任模型](../explanation/architecture.md)；命令与 flag 的机械清单见[命令行参考](cli.md)。

---

## 1. 服务器列表与标签检索

### 极简添加服务器 (`ops add`)

支持极简位置参数语法：`ops add <name> [user@]host[:port] [flags]`。省略 `user` 默认为 `root`，省略 `port` 默认为 `22`。

```bash
# 1. 极简添加（密码安全交互输入，连通后可交互式一键注入公钥免密直连）
ops add vps-1 203.0.113.10

# 2. 指定自定义用户、端口与私钥
ops add oracle-sg ubuntu@203.0.113.10:2222 \
  -i ~/Downloads/oracle.pem \
  --labels provider=oracle,region=singapore,purpose=blog \
  --tags prod,web \
  --desc "生产环境博客主节点"

# 3. 通过跳板机（Bastion / Jump Host）添加内网机器（免查内网 IP，名字由跳板机解析）
ops add vps2 ubuntu@vps2 -J vps1 -p 2222

# 4. 敏感/公司服务器防手滑保护（跳过 ops exec -f all 与 ops doctor 等隐式批量运维）
ops add company-srv 10.0.0.1 --skip-batch

# 5. 亦可使用传统全 flag 形式（兼容 ops server add）
ops server add oracle-sg --host 203.0.113.10 --user ubuntu -i ~/.ssh/id_ed25519
```

> **密码静默输入与公钥免密直连引导**：
> - **服务器名规范（只允许字母、数字与中划线）**：服务器名只接受 ASCII 字母、数字和中划线。新增时下划线会自动改写为中划线，`ops add web_1` 实际保存为 `web-1`（会打印一行提示）；其它字符（`.`、`@`、空格等）会被直接拒绝，避免 `web_1` 与 `web-1` 这类肉眼难分的名字让同一台机器在清单里出现两次。已存在的条目不会被自动改名，需用一次性迁移脚本处理；若改写后的名字已被占用，`ops add` 直接报错而不是覆盖原条目。
> - **隐式批量防呆保护（SkipBatch）**：对于公司服务器、归档节点或特殊机器，配置 `--skip-batch`。在执行 `ops exec -f all` 或 `ops doctor` 等过滤式批量操作时会自动跳过，防止手滑误伤。显式单机操作（如 `ops ssh <name>`、`ops exec <name>`）不受任何影响；如确需批量包含，可临时传递 `--include-skipped` 覆盖。
> - **跳板机穿透（Jump Host）**：通过 `-J / --jump-host <server_name>` 关联跳板机，支持连续按 `<Tab>` 补全现有服务器。内网机器的主机名（如 `vps2`）将直接由跳板机在远程内网中解析，无需事先查探内网 IP。所有 SSH、SFTP、命令执行、自动化备份与 VS Code Remote-SSH（自动导出 `ProxyJump`）均走端到端加密通道，私钥无需在跳板机上落地。
> - **静默密码交互**：未提供 `-i` 私钥时，终端会提示输入 SSH 密码，输入过程静默隐藏不回显，绝不留在 Shell 历史记录中。
> - **公钥一键注入**：首次密码连通成功后，Ops 会检测本地通用公钥（如 `~/.ssh/id_ed25519.pub` 或 `~/.ssh/id_rsa.pub`，若无则自动生成专用密钥），并询问是否注入远端 VPS 的 `~/.ssh/authorized_keys`。注入成功并验证通过后，本地自动升级为密钥直连认证，且清空本地密码明文存储，兼顾极速与安全。
> - **私钥安全位置迁移**：当 `-i <path>` 指向 `~/.ssh/` 之外的目录（例如 `~/Downloads/` 或临时目录）时，Ops 会交互式询问是否将密钥复制到 `~/.ssh/opspulse_<server_name>.pem` 并自动设置为 `0600` 权限（可用 `--no-copy-key` 跳过复制）。
> - **首次主机密钥确认**：交互式终端中遇到未知主机时，`ops add` 会先展示密钥算法与 SHA256 指纹，默认答案是否；只有明确回答 `y` 才会写入 `~/.ssh/known_hosts` 并继续连通性测试。非交互环境仍默认拒绝未知主机（可显式设置 `OPSPULSE_TRUST_NEW_HOST_KEY=1` 放行）；已记录但指纹不同的主机始终拒绝，需先用 `ssh-keygen -R <host>` 清理旧条目。
> - **即时连通性验证与失败回滚**：`ops add` 默认自动测试 SSH 连通性。若认证或主机密钥确认失败，会自动清理复制的临时私钥且不保存错误服务器（离线服务器可通过 `--skip-test` 跳过验证）。
> - **生命周期与依赖保护**：通过 `ops server remove <name>` 删除服务器时，若存在下游内网机器正以此机器作为跳板机，OpsPulse 会自动拦截并提示依赖关系，防止误删导致内网机失联。

### 增量更新与交互编辑

```bash
# 仅修改指定字段，其他配置保持不变；--key "" 可清除绑定密钥
ops server set oracle-sg --port 2222
ops server set oracle-sg --host 203.0.113.10 --key ~/.ssh/oracle-sg

# 随时开启或撤销批量跳过保护
ops server set company-srv --skip-batch
ops server set company-srv --no-skip-batch

# 使用 $VISUAL、$EDITOR 或系统默认编辑器打开完整清单并定位该服务器
ops server edit oracle-sg
```

`server edit` 在临时副本中编辑。编辑器正常退出后才校验 YAML、服务器字段和名称唯一性；校验失败或目标服务器被删除时，原 `servers.yaml` 保持不变。

### 重命名服务器 (`ops server rename`)

服务器名称是清单、跳板机链路和备份作业共同引用的稳定标识。改名时不要先删除再新增，
否则依赖它的 `jump_host` 会短暂失效，备份作业也可能继续指向旧名称：

```bash
# 将 amd2 改名为 oracle-amd2；所有 jump_host: amd2 会同步更新
ops server rename amd2 oracle-amd2

# 下划线会按新增服务器的规则规范化为中划线
ops server rename amd2 oracle_amd2
```

名称修改和所有直接 `jump_host` 引用在同一次 `servers.yaml` 写入中完成，并重新校验
跳板链。`backups.yaml` 中 `server: amd2` 的作业也会同步改写；如果备份配置无法写入，
服务器清单会回滚。私钥文件不会移动，服务器条目中的 `key_path` 保持不变。

如果新名称已被占用、旧名称不存在或新名称不符合命名规则，命令会拒绝执行且不修改任何文件。

### 删除服务器确认 (`ops server remove`)

`ops server remove <name>`（别名 `rm` / `delete`）删除清单条目的同时，还会删除 OpsPulse 为该机托管的私钥文件，因此默认要求交互确认：

```bash
# 1. 交互式删除：提示默认答案为 No，直接回车即取消
ops server remove old-vps

# 2. 非交互脚本中必须显式接受
ops server remove old-vps --yes

# 3. 只删清单条目，保留托管私钥
ops server remove old-vps --keep-key
```

| 参数 | 类型 | 默认值 | 说明 |
|------|------|--------|------|
| `-y, --yes` | 布尔 | `false` | 跳过删除确认提示；非交互 shell（stdin 非终端）下必须显式提供，否则直接拒绝执行 |
| `--keep-key` | 布尔 | `false` | 不删除磁盘上由 OpsPulse 托管的私钥文件（若有其他服务器仍引用同一密钥，本来也不会删除） |

若 `backups.yaml` 里仍有备份作业引用该服务器（`server:` 字段），OpsPulse 会先打印一条警告，再在
交互式 shell 里追加一次「是否仍然删除」的确认。这不是拒绝：`--yes` 同样能答掉这次追问，而非交互
shell 本来就已经要求 `--yes`，所以引用**永远不会挡住删除**——那个作业会在下次执行时失败，改配置即可。
真正会硬拦截的只有跳板机依赖：只要有别的服务器把它当跳板机，命令直接报错并列出依赖者，必须先把
那些服务器删掉或改配置（见上文「生命周期与依赖保护」）。

交互提示的默认答案是 No：回车或回答 `n` 会中止操作并报 `server removal cancelled by user`，清单与私钥都保持原样。在非交互 shell（CI、脚本、管道）中不带 `--yes` 则直接拒绝，不会挂起等待输入：

```text
Error: refusing to remove server "old-vps" without confirmation; re-run with --yes to accept this in a non-interactive shell
```

### 凭据透明加密保护 (`ops server protect`)

当 `servers.yaml` 中配置了密码认证的主机时，OpsPulse 支持使用本地透明加密（Windows DPAPI 或平台对称加解密）将所有明文密码转换为 `enc:<base64>` 密文格式存盘：

```bash
ops server protect
```

- **免打扰**：本地当前用户调用命令时自动透明解密，无需人工二次输入密码或授权弹窗；
- **防 AI 泄露**：AI 终端或直接读取 `servers.yaml` 时只能看到单机绑定的无意义密文；
- **1P 灾备解耦**：执行 `ops 1p backup` 时在内存中解密为真值上传云端，保证跨机灾备能力；执行 `ops 1p restore` 回写时自动以本地密钥重新加密存盘。

### 多维筛选过滤 (`ops ls` / `--filter`)

支持使用极简顶级命令 `ops ls`（等价于 `ops server list`），并支持灵活的多维筛选过滤：

```bash
# 1. 快速列出所有配置的服务器
ops ls

# 2. 按 Label 键值对精确过滤
ops ls --filter provider=oracle

# 3. 按 Label 键名或取值模糊过滤
ops ls --filter singapore

# 4. 按 Tag 分组过滤
ops ls --filter prod

# 5. 按服务器名称匹配
ops ls --filter oracle-sg
```

输出示例：
```text
NAME          HOST          PORT   USER     AUTH                    LABELS                                                TAGS       DESCRIPTION
----          ----          ----   ----     ----                    ------                                                ----       -----------
oracle-sg     203.0.113.10  22     ubuntu   key (~/.ssh/id_ed25519) purpose=blog,provider=oracle,region=singapore         prod,web   生产环境博客主节点
```

---

### 顶级快捷方式 (Shortcuts)

`ops server` 下最常用的四个动作都有顶级等价写法，flag 与子命令版完全一致——手敲用短的，脚本里写全的：

| 顶级写法 | 等价于 | 作用 |
| --- | --- | --- |
| `ops ls` | `ops server list` | 列出服务器清单 |
| `ops add <name> [target]` | `ops server add <name> [target]` | 新增或更新服务器 |
| `ops test <name>` | `ops server test <name>` | 单次 SSH 连通性自检 |
| `ops info <name>` | `ops server info <name>` | 采集 OS、硬件与 Docker 状态 |

`ops test` 与 `ops info` 都是只读的单次连接：前者回答「这台机器还连得上吗」，后者给出资源画像，两者都不改动远端任何状态。

---

## 2. 系统与硬件资源探测 (`server info`)

无需在远程服务器安装任何 Agent，Ops 通过原生单次 SSH 会话聚合采集系统的关键硬件资源与运行时指标：

```bash
ops server info oracle-sg
```

输出展示：
```text
╔═══════════════════════════════════════════════════════════════╗
║  Server : oracle-sg                                           ║
║  Host   : 203.0.113.10:22                                     ║
╠═══════════════════════════════════════════════════════════════╣
   OS           : Ubuntu 24.04 LTS
   Kernel       : 6.8.0-45-generic
   CPU          : 2 Cores (Ampere Altra)
   Memory       : 12.00 GB (2.10 GB used)
   Disk         : 80.00 GB (23.00 GB used / 57.00 GB free)
   Swap         : 2.00 GB (0 B used)
   Uptime       : up 42 days, 5 hours
   ------------------------------------------------------------
   Docker       : 27.5.1 ✓
   Containers   : 5 running / 2 stopped
   BBR          : bbr ✓
╚═══════════════════════════════════════════════════════════════╝
```

---

## 3. 交互式原生 SSH 直连 (`ssh`) 与 VS Code 联动 (`export ssh-config`)

无需记忆服务器地址、端口、密码或私钥，Ops 提供极简的终端直连与开发工具链打通能力：

### 终端极速交互秒连 (`ops ssh`)

```bash
# 1. 无参数直连：弹出清晰选择菜单，回车默认连第 1 台，或输入序号/名称直连（单机时直接免选直连）
ops ssh

# 2. 指定名称直达会话；配置 password 时自动认证，无需二次输入
ops ssh oracle-sg

# 3. 将密码认证一键转换为专用密钥认证
ops server setup-key oracle-sg

# 3b. 同上，并在验证新密钥可用后清除 servers.yaml 中的明文密码
ops server setup-key oracle-sg --remove-password

# 4. 透传原生 SSH 客户端选项（使用 -- 分隔）
ops ssh oracle-sg -- -o StrictHostKeyChecking=no
ops ssh oracle-sg -- -v          # 调试握手过程
ops ssh oracle-sg -- -T          # 强制不分配 pty（纯管道场景）

# 5. 远程执行单条命令（非交互路径）
ops ssh oracle-sg --exec "tmux attach"
ops ssh oracle-sg --exec "systemctl status nginx | tail -n 20"
```

> **`--` 与 `--exec` 的分工**：`--` 之后的参数原样进入 ssh(1) 的**选项槽位**（`-o` / `-L` / `-v` / `-T` …）。该槽位必须位于目的地址之前，也是 ssh(1) 唯一接受选项的位置，因此远程命令无法经 `--` 传递——ssh(1) 会把命令词当成主机名。ops 在建立连接前就会拒绝这类参数，并提示改用 `--exec`。

`--exec` 复用同一个系统 ssh(1) 进程，但按非交互语义运行：ops 不改写终端标题、不过滤输出，横幅信息写 stderr，因此 **stdout 只承载命令输出**（可直接进管道）；**远程退出码原样成为 ops 的退出码**；pty 沿用 ssh(1) 的原生规则——stdin 是终端时分配（`tmux attach`、交互式 `sudo` 因此仍然可用），管道与脚本中得到纯非交互会话，需要强制关闭时追加 `-- -T`。需要超时控制、自动提权、批量并发或 Go 侧主机密钥策略时改用 [`ops exec`](#4-远程单命令快速执行-exec)；两条路径的逐项差异见 §4 末尾的对照表。

### 一键打通 VS Code / Cursor / 系统终端 (`ops export ssh-config`)

将 Ops 清单中的所有服务器一键渲染并幂等写入系统 `~/.ssh/config`，自动创建 Ops 受控区块，**绝不影响用户原有的其他 Host 配置**：

```bash
# 1. 打印生成的 OpenSSH 配置预览
ops export ssh-config

# 2. 幂等写入 ~/.ssh/config
ops export ssh-config --write

# 3. 筛选指定标签或环境的服务器导出
ops export ssh-config --write --filter env=prod
```

执行 `--write` 后：
- **VS Code / Cursor Remote-SSH**：左侧“远程资源管理器”自动感知所有 VPS，点击即免密秒连开发！
- **原生系统终端**：直接输入 `ssh oracle-sg` 原生秒连，无需再手动配置 `~/.ssh/config`。

绑定 `key_path` 后，原生 SSH 会自动追加 `IdentitiesOnly=yes`，只提交该私钥，避免 ssh-agent 中多把密钥触发 `Too many authentication failures`。`server add --key` 支持补全 `id_*` 和 `*.pem` 私钥文件。

非交互 SSH 执行与 SFTP 默认执行**严格主机密钥校验**：主机密钥不在 `~/.ssh/known_hosts` 中时**直接拒绝连接**，并打印密钥类型与 SHA256 指纹；交互式 `ops add` 会展示同一指纹并询问是否登记，非交互场景只有显式设置 `OPSPULSE_TRUST_NEW_HOST_KEY=1`（或 `true`）才会在首次连接时受信并写入 `~/.ssh/known_hosts`，之后应及时取消该变量以恢复严格校验。已记录的主机密钥不匹配时同样拒绝连接（需 `ssh-keygen -R <host>` 清除旧行后再连）。首次连接前仍应通过可信渠道核对服务器指纹。`servers.yaml` 中的 `password` 是权限为 `0600` 的明文字段，请优先执行 `server setup-key --remove-password`（安装密钥并在验证可用后自动清除明文密码）。

> **设计优势**：
> - **密钥模式（Linux / macOS）**：采用系统底层进程替换（`syscall.Exec`），保证原生 PTY 交互体验。
> - **密码模式及 Windows**：桥接标准终端，并通过受限临时文件（0700 临时目录 + 0600 文件，连接退出后自动写零并删除）向 OpenSSH `SSH_ASKPASS` 传递密码；密码不出现在命令参数、环境变量或进程列表中。凭据必须是本地明文——`servers.yaml` 中残留的 `op://` 引用会在连接前被拒绝，并提示运行 `ops 1p restore` 迁移。
> - **老旧主机兼容（`legacy-ssh`）**：针对仅提供 `ssh-rsa` / `ssh-dss` 的老旧主机，在 `servers.yaml` 中为其添加 `legacy-ssh` / `legacy_ssh` / `legacy-rsa` 标签或 `legacy-ssh: "true"` label 即可受控开启算法向下兼容（现代主机不受影响）。对于 `ops exec` / `ops cp` 等基于 Go `x/crypto/ssh` 的底层非交互调用，已默认支持 `ssh-rsa` 主机密钥协商；若主机仅提供 `ssh-dss`（DSA 算法已被 Go 官方库废弃），建议使用系统 OpenSSH 交互命令 `ops ssh` 登录维护。

### 新 WSL 的 SSH 环境恢复 (`ops server setup`)

换电脑、重装 WSL 或切换到新的发行版后，先跑一次只读体检：

```bash
ops server setup
```

它会检查三件事，不联系 1Password、不写 SSH config、也不写 `known_hosts`：

1. `servers.yaml` 是否已有服务器清单；
2. 清单中由 OpsPulse 管理的私钥是否存在，权限是否保持 `0600`；
3. 每台服务器的主机密钥是否已在 `known_hosts` 中，缺失时显示算法、SHA256 指纹和
   探测来源（默认来自 `ssh-keyscan <host>`）。

从 1Password 恢复清单与凭据时，复用现有的 `ops 1p restore`：

```bash
ops server setup --restore
```

恢复后默认仍只做检查。要重建系统 `ssh` 使用的配置，再加 `--write-config`：

```bash
ops server setup --write-config
```

它**只替换** `~/.ssh/config` 中 `# >>> BEGIN OpsPulse Managed Hosts >>>` 与
`# <<< END OpsPulse Managed Hosts <<<` 之间的区块。手写的 `Host`、`Include`、`Match`、
`ProxyCommand`、`Host *` 等内容原样保留；managed marker 重复、缺失或顺序颠倒时直接拒绝写入，
不会猜测用户意图。`--config <path>` 可以指定另一个 SSH config，但必须同时给
`--write-config`。

`ops server setup` 的恢复范围是 **OpsPulse 自己管理的那部分 SSH 工作环境**：

- 从 1Password 恢复 `servers.yaml` 与 OpsPulse 管理的私钥；
- 重新生成 `~/.ssh/config` 中由 managed marker 包围的 Host 区块；
- 检查并选择性登记当前主机返回的 `known_hosts` 指纹。

它**不保证恢复完整手写 SSH 配置**。任意 `Include`、`Match`、`ProxyCommand`、`Host *`、
证书、跳板机脚本或其它手工维护内容不会被重建，也不会被自动迁移；备份中的旧 `known_hosts`
不会被当作无条件信任源。需要完整还原自定义 SSH 配置时，请自行版本化并人工恢复。

### known_hosts：只登记你确认过的指纹

主机密钥缺失时，可以按服务器选择性登记：

```bash
# 只检查并登记 web-01；交互式展示指纹后询问确认
ops server setup --trust web-01

# 登记本次检查中所有缺失的主机；仍然逐项展示指纹并要求确认
ops server setup --trust-all

# 非交互脚本中显式接受；没有 --yes 会直接拒绝
ops server setup --trust-all --yes

# 无人值守恢复清单与凭据（包括明文密码写入）
ops server setup --restore --yes
```

`known_hosts` 的备份内容**不会**被当作无条件信任源。OpsPulse 不读取备份里的旧
`known_hosts` 自动覆盖本机；它只根据当前主机实际返回的公钥展示指纹，用户明确确认后
才追加。已经记录了同一主机的**同算法但不同密钥**时，命令 fail-closed 并拒绝写入，
需要先通过可信渠道核对指纹，再执行提示的
`ssh-keygen -R <host> -f <known_hosts>` 清除旧条目。已有条目不会被静默替换。

`--skip-probe` 只用于离线检查清单和私钥；它不会展示指纹，也不能与 `--trust-all` 同时使用。
`--yes` 同时作为既有 `ops 1p restore` 的无人值守确认；它只跳过交互询问，不会绕过
已知主机密钥冲突等硬阻止项。

### 创建 key-only sudo 用户 (`ops server create-user`)

新机器仍以 root 登录时，可以一次完成「创建普通用户、锁定为该用户的唯一公钥、授予免密 sudo、
全局禁止 SSH 密码认证、禁用 root SSH」。当前只支持 Ubuntu/Debian：

```bash
# 创建 ubuntu，复用当前服务器私钥
ops server create-user web-01 ubuntu

# 使用一个已经存在的私钥
ops server create-user web-01 ubuntu --key ~/.ssh/existing_server_key

# CI / 无人值守环境显式确认
ops server create-user web-01 ubuntu --yes
```

执行顺序是固定的：

1. 创建或复用目标用户，并让 `~/.ssh/authorized_keys` **只保留**命令选定的公钥；
2. 写入 `/etc/sudoers.d/90-opspulse-<user>`，授予 `NOPASSWD:ALL`；
3. 用新用户名和新密钥建立一次独立 SSH 连接，并执行 `sudo -n true`；
4. 验证通过后，把 `servers.yaml` 切换到新用户并清除旧明文密码；
5. 写入全局 key-only SSH 配置：

   ```text
   PubkeyAuthentication yes
   PasswordAuthentication no
   ChallengeResponseAuthentication no
   AuthenticationMethods publickey
   PermitRootLogin no
   PermitEmptyPasswords no
   ```

6. 重载 `ssh`/`sshd` 后再次验证新用户仍能通过密钥登录并执行 sudo。

配置写入 `/etc/ssh/sshd_config.d/00-opspulse-key-only.conf`。文件名使用 `00-` 前缀，
因为 OpenSSH 对同一配置项采用“最先读取的值优先”；这可以覆盖常见的
`50-cloud-init.conf` 以及主配置末尾的相反设置。命令会先用 `sshd -t`
校验配置、用 `sshd -T` 确认 `PermitRootLogin no`、`PasswordAuthentication no`、
keyboard-interactive/ChallengeResponse 已关闭、`AuthenticationMethods publickey` 生效，再重载。
如果当前系统的 `sshd_config` 在 include 之前已经设置了相反值，命令会失败并恢复原配置，
同时输出 `sshd -T` 中的实际有效认证设置。

> **sudo 模式**：新用户获得的是 `NOPASSWD` sudo，因此不需要设置可登录密码。root 账户本身
> 不会被删除，但 root SSH 会被完全禁止。锁定成功后，如果新用户仍无法连接，请从云厂商控制台
> 删除上面的 drop-in 并重载 sshd。

### setup 后的批量连通性检查

setup 默认会在结尾给出批量入口建议：

```bash
ops doctor -f all
```

也可以在 setup 当次逐台验证：

```bash
ops server setup --connect
ops server setup --trust web-01 --connect
```

任一台连接失败都会逐台报告，并让 setup 以非零状态结束。`ops doctor -f all` 还会额外检查
磁盘与 Docker 状态；只想检查 SSH 时用 `ops server test <name>` 或 `ops test <name>`。

### WSL 下的两个边界

- **1Password CLI 必须是 Windows 版 `op.exe`**：WSL 里的 Linux 版 `op` 连不上 Windows
  桌面端授权。OpsPulse 会自动探测，也可用 `OPSPULSE_OP_PATH` 强制指定。
- **私钥与 GUI 客户端镜像不是同一个路径**：OpsPulse 的私钥落在当前 WSL 的
  `~/.ssh/opspulse_<server>`；Windows GUI 客户端需要的是 Windows 用户目录下的
  `.ssh/opspulse` 镜像。不要在 WSL 里把两者当成同一个文件，也不要把私钥随意复制到
  `/mnt/c` 后认为 POSIX `0600` 仍然有效——该处权限由 Windows ACL 决定。

> 安全默认值：`ops server setup` 的只读体检不调用 `op`、不改配置；`--restore` 走既有
> 1Password 恢复路径；主机密钥导入必须显式 `--trust` / `--trust-all`，非交互环境还必须
> 显式 `--yes`。

---

## 4. 远程单命令快速执行 (`exec`)

无需登录交互终端，直接在本地对指定远程主机执行单条命令，实时流式返回标准输出/标准错误，并完整保留远程命令退出码（支持免引号参数；远程参数以 `-` 开头时需用 `--` 分隔）：

```bash
# 1. 快速查看 Docker 容器列表
ops exec oracle-sg -- docker ps

# 2. 查看磁盘或内存情况（可直接在本地通过管道符处理）
#    注意：远程参数以 - 开头时必须用 -- 分隔，否则该参数会被当成 ops 自身的标志
#    （ops exec oracle-sg df -h / 中的 -h 会触发帮助输出，命令根本不会执行）
ops exec oracle-sg -- df -h /
ops exec oracle-sg -- free -m
ops exec oracle-sg cat /var/log/nginx/access.log | grep 404 | wc -l

# 3. 设置超时时间（默认 60 秒，传 0 禁用超时）
#    注意：flag 必须写在服务器名之前——服务器名之后的 `-…` 一律透传给远端
#    （ops exec oracle-sg "apt-get update" --timeout 120s 会把 --timeout 当成远程参数）
ops exec --timeout 120s oracle-sg "apt-get update"

# 4. 批量并发执行（默认自动排除配置了 --skip-batch 的服务器；默认并发 5）
#    stdout 只承载各主机远程命令自己的输出（按主机名加前缀），跳过提示、失败行与汇总
#    全部走 stderr，所以 `ops exec -f all "cat /etc/hosts" > hosts.txt` 拿到的是干净结果
ops exec -f all "uptime"
ops exec -f "provider=oracle" -j 10 "docker ps -q | wc -l"
ops exec -f all -j unlimited "uptime"       # 不设并发上限

# 5. 显式临时包含 skip-batch 服务器进行批量操作
ops exec -f all --include-skipped "uptime"
```

### `ops exec` 与 `ops ssh --exec` 的差异对照

两者都能在远端跑一条命令，但走的是**两条不同的技术路径**：`ops ssh --exec` 驱动系统 OpenSSH 客户端，`ops exec` 使用进程内 Go `x/crypto/ssh`。这些差异不是缺陷，而是两条路径各自存在的理由——按场景选：

| 维度 | `ops ssh <name> --exec "cmd"` | `ops exec <name> cmd ...` |
| --- | --- | --- |
| 传输层 | 系统 `ssh(1)` 子进程 | 进程内 Go `x/crypto/ssh` |
| 主机密钥 | ssh(1) 原生策略，与交互式登录共用同一份 `~/.ssh/known_hosts` | 严格校验：共用同一份 `~/.ssh/known_hosts`，未记录的主机直接报错（`OPSPULSE_TRUST_NEW_HOST_KEY=1` 可显式放行首次连接），已记录但密钥不匹配同样拒绝 |
| pty | 沿用 ssh(1) 规则：stdin 是终端即分配，`-- -T` 强制关闭 | 不分配 pty |
| stdout / stderr | 分离；横幅走 stderr，stdout 干净可直接进管道 | 远端 stdout/stderr 合并进 stdout（便于按时间顺序查看全量日志）；ops 自身的诊断与告警走 stderr |
| 退出码 | 原样透传 | 原样透传 |
| 超时 | 无 ops 层超时 | `--timeout`（默认 60s，传 `0` 禁用）；**flag 必须写在服务器名之前** |
| 老旧算法 | ssh(1) 原生支持，配合 `legacy-ssh` 标签受控降级 | Go 库可协商 `ssh-rsa` 主机密钥；仅提供 `ssh-dss` 的主机不可用 |
| 自动提权 | 不介入，命令以登录用户身份执行 | 远端为非 root 且 `sudo -n true` 可用时自动以 `sudo -E` 执行 |
| 连接复用 | ControlMaster 多路复用（Windows 上自动关闭） | 每次调用新建连接 |
| 命令封装 | 命令交给远端登录 shell，引号与管道按远端语义解释 | 整条命令经 base64 后交给远端 `bash -s`（行尾统一为 LF） |
| 批量执行 | 单台 | `-f all` / `-f provider=xxx` 批量并发（`-j` 控并发度，默认 5，`-j unlimited` 不设上限；自动跳过 `skip_batch` 服务器） |

简言之：**要 pty 与交互性、需要 ssh(1) 原生算法兼容（老机器）时选 `ops ssh --exec`；要超时控制、自动提权、批量并发时选 `ops exec`。**

---

## 5. SFTP 统一双向文件传输 (`cp`)

基于高性能 SFTP 子系统，直接在本地与远程服务器之间进行统一双向文件或目录传输（支持自动识别远端前缀、递归拷贝与断点覆盖）：

> **跳板机穿透**：目标服务器配置了 `-J/--jump-host` 时，传输会自动经跳板机建立端到端隧道（与 `ops ssh` / `ops exec` 一致），不会去直连内网地址；`ops sftp` 唤起的客户端同样走这条路径。

### 本地上载到远端

```bash
# 1. 单个文件上传
ops cp ./nginx.conf oracle-sg:/etc/nginx/nginx.conf

# 2. 递归目录上传（必须加 -r / --recursive 参数）
ops cp -r ./configs/ oracle-sg:/opt/app/configs/
```

### 远端下载到本地

```bash
# 1. 单个文件下载到本地
ops cp oracle-sg:/var/log/nginx/error.log ./error.log

# 2. 递归目录下载到本地
ops cp -r oracle-sg:/var/data/ghost/ ./ghost-backup/
```

---

## 6. 外部 GUI SFTP 客户端快捷唤起 (`sftp`)

`ops sftp` 自动检测并唤起本机已安装的图形化 SFTP 客户端，自动装配主机的网络地址、端口、用户与私钥/密码凭证。

GUI 客户端以异步独立进程拉起，终端立即返回可用。

### 支持的客户端列表

| 操作系统 | 支持的 GUI 客户端 | 默认检测优先级 |
|---------|------------------|----------------|
| **Windows** | WinSCP、NetSarang Xftp (7/8)、FileZilla | PATH -> WinSCP -> Xftp -> FileZilla |
| **macOS** | Cyberduck、Panic Transmit、FileZilla | Cyberduck -> FileZilla -> Transmit |
| **Linux** | FileZilla、Nautilus (GNOME Files)、xdg-open | FileZilla -> Nautilus -> xdg-open |

### 常见用法

```bash
# 1. 查看本机检测到的所有可用 SFTP 客户端
ops sftp --list-apps

# 2. 自动唤起默认客户端连接指定服务器
ops sftp oracle-sg

# 3. 无参执行：弹出交互式菜单秒选服务器
ops sftp

# 4. 指定特定客户端（如 xftp 或 winscp 或绝对路径）
ops sftp oracle-sg --app xftp
ops sftp oracle-sg --app winscp
ops sftp oracle-sg --app "C:\custom\path\client.exe"

# 5. 指定打开的远端初始路径（默认为 /）
ops sftp oracle-sg --path /var/log/nginx

# 6. 使用终端原生 OpenSSH sftp 会话（非 GUI 模式）
ops sftp oracle-sg --cli
```

### WSL 下的私钥镜像目录

在 WSL 里唤起 Windows 侧 GUI 客户端时，私钥所在的 Linux 路径无法被 Windows 进程读取，Ops 会把私钥内容镜像到 Windows 用户目录 `%USERPROFILE%\.ssh\opspulse\`（WSL 内即 `/mnt/c/Users/<你>/.ssh/opspulse`，文件名沿用密钥名，如 `opspulse_<server>`），再把原生 Windows 路径交给客户端。

该镜像**刻意不会自动清理**：GUI 客户端是异步读取密钥的，可能在拉起它的进程退出之后才真正读取。需要清理时在 Windows 侧手动删除：

```powershell
Remove-Item -Recurse -Force "$env:USERPROFILE\.ssh\opspulse"
```

或在 WSL 中执行：

```bash
rm -rf /mnt/c/Users/<你>/.ssh/opspulse
```

注意 `/mnt/c` 上无法可靠地保留 POSIX `0600` 权限，该目录的实际访问控制由 Windows ACL 决定。

### 安全提示：密码会出现在命令行里

当服务器使用密码认证时，Ops 会构造 `sftp://user:password@host:port/path` 形式的 URL 并作为 GUI 客户端（WinSCP / Xftp / FileZilla 等）的命令行参数传递——本机上任何能列出进程的人都能读到这个密码。GUI 场景建议先用 `ops server setup-key <name>` 切到密钥认证：密钥以文件路径传递，密码不会进入命令行。

---

## 7. 远端容器快捷命令 (`ps` / `logs`)

不登录远端就能看容器，同样只走一条 SSH 会话：

```bash
ops ps web-01                              # 运行中的容器
ops ps web-01 -a                           # 连已停止的一起列
ops logs web-01 nginx                      # 最近 100 行日志
ops logs web-01 nginx --tail 50 --follow   # 实时跟随（Ctrl+C 退出）
```

- `ops ps <server> [-a]`：输出等价于远端 `docker ps`（容器 ID、镜像、命令、状态、端口、名称）。
- `ops logs <server> <container> [--tail <n>] [--follow] [--timestamps]`：输出等价于远端 `docker logs`。

要看整个集群的健康状况用 `ops doctor`：一次遍历清单，检查 SSH 连通性、根分区占用与 Docker 守护进程状态。

---

## 8. 业务资产与引用保护 (Assets)

`assets.yaml` 用来登记服务器上的有状态业务数据（Docker Compose 项目、Volume、数据库、
Nginx 站点等），每个资产一个稳定 ID，备份与跨机还原时按 ID 引用。Asset、Remap 与 Snapshot
的**定义**归[架构与信任模型](../explanation/architecture.md)所有，本节只讲怎么登记和使用。

### 核心设计原则

1. **稳定 ID**：`id` 用于唯一标识资产记录。
2. **类型与来源**：`type` 描述资产类别，`source` 描述其来源路径。
3. **跨机重映射**：还原时支持根据资产 ID 将数据还原到新 VPS 的指定路径下。

### 内置资产类型 (Asset Types)

| 类型标识 | 适用场景 | 关键字段 |
|:---|:---|:---|
| `docker_compose` | 完整的 Docker Compose 项目目录 | `source` 指向包含 `compose.yaml` 的目录 |
| `volume` | Docker 命名数据卷或挂载数据目录 | `source` 指向宿主机挂载目录或数据卷路径 |
| `database` | 数据库逻辑导出 Dump | `source`, `engine` (mysql/postgres), `container` |
| `directory` | 通用配置或静态文件目录（如 Nginx 站点） | `source`, `excludes` |
| `file` | 单个关键文件或证书文件组（如 SSL 证书） | `source` |

### 配置文件 `assets.yaml` 示例

路径：`$XDG_CONFIG_HOME/opspulse/assets.yaml`

```yaml
assets:
  # Docker Compose 项目
  - id: blog-compose
    type: docker_compose
    source: /opt/blog
    description: "Ghost 博客 Compose 项目"

  # MySQL 数据库资产
  - id: blog-mysql
    type: database
    source: /var/lib/mysql
    engine: mysql
    container: blog-db
    description: "博客数据库数据"

  # Nginx 虚拟主机配置目录
  - id: blog-nginx
    type: directory
    source: /etc/nginx/sites-enabled
    description: "Nginx 反向代理配置"

  # SSL 证书文件
  - id: blog-ssl
    type: file
    source: /etc/letsencrypt
    description: "Let's Encrypt SSL 证书"
```

字段含义见[配置与模板 § 业务资产定义](configuration.md#3-业务资产定义-assetsyaml)。

### CLI 管理命令

```bash
# 注册或更新资产
ops asset add blog-compose --type docker_compose --source /opt/blog --desc "Ghost 博客"
ops asset add blog-mysql --type database --source /var/lib/mysql --engine mysql --container blog-db

# 格式化表格列出所有资产
ops asset list

# 查看指定资产详情
ops asset show blog-mysql

# 删除指定资产
ops asset remove blog-mysql
```

`ops asset remove` 只删 `assets.yaml` 里的条目，**从不阻塞、也从不追问**：如果仍有备份作业在
`assets:` 里引用该 ID，它会打印一条警告后照常删除，那个作业会在下次执行时失败。作业侧的字段含义见
[备份、还原与调度指南 § 字段详细规范](backup.md#字段详细规范)，命令与参数清单见[命令行参考](cli.md)。

---

## 9. 相关文档 (See Also)

- [配置与模板](configuration.md)：`assets.yaml`、`servers.yaml` 等配置文件的目录与字段规范。
- [备份、还原与调度指南](backup.md)：备份作业如何按资产 ID 引用数据，以及作业字段规范。
- [架构与信任模型](../explanation/architecture.md)：Asset、Remap 与 Snapshot 的定义、非目标与信任边界。
- [命令行参考](cli.md)：`ops asset`、`ops server`、`ops exec` 等命令与 flag 的机械清单。


