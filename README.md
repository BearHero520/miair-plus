# MiAir Plus

为小爱音箱扩展 DLNA、AirPlay 音乐投送与自定义音乐闹钟，配备简洁的磨砂风格管理界面，支持飞牛 fnOS。

[下载安装包](https://github.com/BearHero520/miair-plus/releases) · [兼容与测试说明](docs/COMPATIBILITY.md)

## 功能

### 音乐投送

- **USB / 本机声卡直出**：自动发现接入 NAS 的 USB 声卡 / DAC / 板载声卡，免登录小米账号即可启用为独立投送音箱；支持 Apple AirPlay 1/2 无损直出、DLNA、小米妙播、音乐闹钟、AI 语音播报与全屋同步延迟补偿（0–3000 ms），并提供一键发声测试与权限诊断。
- **小米妙播接收（实验性）**：纯 Go 实现小米妙播（MiPlay）接收端，支持小米手机系统控制中心「小米妙播」直接投送到 NAS USB 声卡（无损直出）或小爱音箱 / 全屋播放组。
- **DLNA 投送**：通过支持 DLNA 音频输出的音乐 App，将音乐投送到小爱音箱或本机声卡。
- **AirPlay 接收**：支持传统 AirPlay，提供可选的 AirPlay 2 预览功能；可在设置中选择 AirPlay 2 的目标音箱。
- **音箱管理**：米家扫码登录、刷新设备、启用音箱、自定义投送名称，查看服务与同步状态。
- **内置音频处理**：安装包自带 FFmpeg，支持音频解码与格式转换。
- **投送稳定性**：流式音频代理、连接恢复和操作状态追踪；播放、暂停与切歌直接在音乐 App 中操作。

### 音乐闹钟

- **上传音乐**：从电脑或手机上传音频，显示上传进度。
- **从 NAS 选择**：使用飞牛文件选择器，选择并授权已有音乐文件。
- **铃声库**：已导入的音乐保存在 `miair-plus/ringtones`，可重复选用。
- **灵活重复规则**：支持指定星期、法定工作日（含调休补班）、休息日（周末与放假日）以及仅法定节假日。
- **响铃设置**：选择目标音箱、时间、音量与最长播放时长，预览接下来三次响铃日期。
- **停止与延后**：支持试听、停止和延后 5 分钟；页面显示执行结果与失败原因。

支持 MP3、WAV、FLAC、OGG、AAC，单文件最大 100 MB。保存时提前准备铃声。播放方式可选“整首播放一次”、“循环播放整首”（2–20 次，包含第一遍）或“按时长播放”（播放一次，播完或达到 1–10 分钟上限后结束）。整首与循环模式不按分钟截断；停止或延后会终止本次播放。新闹钟默认整首播放，已有闹钟保留原来的时长设置。长音频与多次循环准备时间较长。

法定日历按中国大陆安排执行，内置 2026 年数据，支持自动与手动更新。断网时使用已有缓存；尚未收录的年份暂停法定日历规则并提示，不影响指定星期的闹钟。

闹钟需要 NAS 与音箱在线。本功能独立于小爱自带闹钟；语音“停止播放”和机身暂停键的效果取决于音箱型号。

### 管理界面与日志

- 左侧导航、右侧页面，主题蓝搭配半透明磨砂界面，支持深浅色外观。
- 精简总览，集中查看音箱与服务状态。
- 日志展示投送操作、执行耗时、失败原因、名称广播与连接恢复。
- 支持日志筛选、暂停刷新和脱敏诊断报告下载；启动失败保留排查日志。
- **自动检测更新**：默认在打开管理界面时及使用期间每小时检测 GitHub 正式版本，有新版本时显示提示。“设置”和“关于”提供检测开关、手动检测、更新说明与下载入口；仅提示更新，不自动安装。正常结果缓存一小时，手动检测与失败重试至少间隔一分钟。
- **配置导入与导出**：在“设置”下载 JSON 备份，包含已保存的应用设置、音箱偏好与闹钟规则，不含账号登录凭据、音乐文件及浏览器外观。导入支持最大 1 MB 文件，确认后整体校验并保存；格式错误时保留原配置。恢复全部闹钟时会先关闭它们，请检查音箱、重新选择铃声并保存后启用；未连接的音箱偏好会跳过。正在响铃或处理铃声时暂不允许导入。

## 安装与使用

### Docker（Linux x86_64 / ARM64）

使用仓库中的 `compose.yaml`，执行 `docker compose up -d`，访问 `http://NAS局域网IP:18310`。
镜像为 `bearhero/miair-plus:docker-2.0.9-1`，使用 host 网络，数据保存在 `./data`；内置 FFmpeg 与 AirPlay 2 组件。
完整安装、迁移、更新及注意事项见 [Docker 部署说明](docs/DOCKER.md)。

### 飞牛 FPK

1. 从 [Releases](https://github.com/BearHero520/miair-plus/releases) 下载 `all.fpk` 通用安装包，x86_64 与 ARM64 使用同一文件。
2. 在飞牛应用中心选择“手动安装”，安装后打开管理页面并创建管理员账号。
3. 进入“账号”完成米家扫码登录，在“音箱”中刷新并启用需要的设备。
4. 在“设置”中确认 NAS 局域网 IPv4 地址，让手机、NAS 和音箱处于同一局域网。
5. 在音乐 App 的 DLNA / AirPlay 输出列表中选择音箱。使用 AirPlay 2 时，先在设置中开启并选择目标音箱。
6. 设置闹钟时，进入“闹钟 → 新建闹钟”，选择音乐来源、音箱、时间与重复规则，然后保存。

管理页面默认端口为 `18310`，DLNA 与音频代理端口为 `8311`。局域网需要允许设备发现与组播通信，避免客户端隔离或端口冲突。投送名称更改后，音乐 App 可能需要重新打开设备列表以刷新缓存。

## 兼容范围

| 项目 | 说明 |
| --- | --- |
| NAS 架构 | Linux x86_64 / ARM64 通用 FPK；不支持 ARM32 |
| 小米音箱 | 支持小米云可发现的设备，具体型号的播放能力需实测 |
| USB / 本机声卡 | 支持 Linux ALSA 声卡（USB DAC、USB 声卡、板载声卡）；FPK 通过 `config/privilege` 声明 `audio` 组权限并内置 ALSA 配置，Docker 需映射 `/dev/snd:/dev/snd` |
| 小米妙播（MiPlay） | 实验性功能，单机默认模拟 1 个妙播接收端（TCP 8899、UDP 55982、mDNS UDP 5353），支持直出 USB 声卡或桥接小爱音箱 / 全屋播放，不同澎湃 OS / MIUI 版本需实机验收 |
| QQ 音乐、网易云音乐 | 使用 App 提供的 DLNA 音频投送入口，兼容性随版本与设备而异 |
| OPPO 系统投送 | 需要发送端提供 DLNA 音频输出 |
| AirPlay 2 | 预览功能，单个接收实例选择一个目标音箱；内置 Shairport Sync `5.8.3-dev`（启用 `--with-mrp-relay`，支持在苹果「家庭」App 面板显示播放封面与控制，升级前若已添加需先移除再重新添加，并将“扬声器与电视”设为“同一网络上的任何人”）与 NQPTP `1.2.9`；需要系统 D-Bus、Avahi 及可用的 TCP 接收端口（默认 7000，可在设置中自定义）及 UDP 319/320 端口 |
| 音频投送范围 | 不支持屏幕镜像、视频接收，不保证多房间精确同步 |

当前版本为 2.0.9，新增闹钟整首播放与按次数循环，修复移动端输入字号、AirPlay 音量请求阻塞及音箱音量同步；已通过模拟会话、真实 FFmpeg 与页面检查，NAS 实机投送仍待验证。2.0.8 修复内置 Shairport Sync 覆盖自定义端口的问题，支持在设置中自定义 AirPlay 2 TCP 端口（默认 7000）。端口保存、配置迁移与备份恢复已通过自动化测试，NAS 自定义端口投送仍需实机验收。2.0.6 新增自动检测更新、配置导入导出，并修复闹钟时间与重复规则的对齐。已通过自动化测试与桌面、手机宽度的页面检查，新增功能仍需在 NAS 上安装验收。此前 2.0.5 的投送与飞牛远程入口已获用户实测确认，其他音箱型号与发送端的兼容性仍需分别验证。详细状态见 [兼容与测试说明](docs/COMPATIBILITY.md)。

## 开发与构建

需要 Go 1.27.1+、Node.js 22+。音频处理需要 FFmpeg；AirPlay 2 使用 Shairport Sync 与 NQPTP，将 `MIAIR_AUDIO_DIR` 指向对应架构的原生运行库目录（含 `bin`、`lib`）。

```sh
cd frontend
npm ci
npm run typecheck
npm run build
cd ..
cp -R frontend/dist/. internal/web/dist/
go test ./...
go build -trimpath -o miair-plus ./cmd/miair-plus
./miair-plus --data ./data --listen :18310
```

Windows 可用 `Copy-Item frontend/dist/* internal/web/dist -Recurse -Force` 替代 `cp`。`--no-discovery` 可关闭组播广播，用于本地页面开发。

构建 FPK：
- **GitHub Actions（推荐，正式签名包）**：在仓库 Secrets 中配置 `FNPACK_SIGNING_KEY` 与 `FNPACK_SIGNING_CERT` 后，手动运行 `Build fnOS FPK` 工作流（默认输出 `x86,arm` 分架构签名包，可选 `all` 或关闭 `sign` 生成无签名调试包），在 Linux 环境下使用官方 `fnpack 1.3.3` 构建并保留 Unix 可执行权限。
- **本地构建**：安装官方 [fnpack](https://developer.fnnas.com/docs/cli/fnpack)（`V1.3.3+`，Windows 可放到仓库 `.tools/fnpack.exe`，`scripts/build.ps1` 会自动识别）。首次签名打包前，在证书和私钥所在目录执行 `fnpack cert import -key ./developer.key -crt ./developer.crt` 导入开发者证书（私钥仅保存在本机，可通过 `fnpack cert status` 查看状态），之后打包会自动签名。运行 GitHub Actions 的 `Build native AirPlay 2 runtime`，将两个架构的运行库分别解压到 `build/native/amd64` 与 `build/native/arm64` 后：Windows 执行 `scripts/build.ps1 -RuntimeDir <build/native绝对路径> -Platform x86,arm`（可选 `-Fnpack`、`-Key`/`-Cert` 或 `-NoSign`）；Linux 设置 `MIAIR_RUNTIME_DIR`（可选 `FNPACK_KEY`/`FNPACK_CERT`/`FNPACK_NOSIGN=1`/`MIAIR_FPK_PLATFORM=all|x86|arm|x86,arm`）后执行 `scripts/build.sh`。正式签名包建议在 Linux/macOS 或上述 GitHub Actions 工作流中构建，以保留 Unix 可执行权限。安装包输出到 `dist/`，原生运行库以 glibc 2.36 为基线。

## 数据与许可

应用配置保存在数据目录中；飞牛卸载前可按需备份 `${TRIM_PKGVAR}/data`。配置包含小米登录凭据，请勿公开上传。

项目采用 GPL-3.0 许可证。致谢 [miair-next](https://github.com/deerwan/miair-next)、[MiAir](https://github.com/KiriChen-Wind/MiAir) 及相关开源组件，来源与许可详见 [UPSTREAM.md](UPSTREAM.md)。调休日历使用 [holiday-cn](https://github.com/NateScarlet/holiday-cn) 数据。原生组件对应源码随 Release 提供，安装包内保留相关许可证。

## 手机飞牛 App 与远程访问

2.0.2 正式版起，应用中心入口通过飞牛统一网关访问 `/app/com-bearhero-miair-plus/`，复用系统域名与 HTTPS，局域网仍可直接访问 18310。移动端使用底部导航，账号、日志、关于位于“更多”。NAS 文件授权能力需要 fnOS 1.2.0401+、飞牛 App 1.34.0+。网关接入及 iOS 真机复测说明见 [手机端排查记录](docs/FNOS-MOBILE.md)。

## ☕ 支持与赞助

**MiAir Plus** 是由作者利用业余时间持续维护的免费开源项目。如果这个工具让你家里的小爱音箱更好用，欢迎通过以下方式支持项目持续迭代：

- ⭐ 给本仓库点一颗 **Star**，让更多飞牛 fnOS 与小爱音箱玩家发现它
- 💬 加入交流 QQ 群 **`1138090173`**，分享使用体验、反馈问题或参与测试与 PR 贡献
- ☕ 愿意的话，也可以请作者喝杯咖啡，为后续音箱兼容与长期维护添一份动力

> 赞助完全自愿，量力随心；你的每一次使用、反馈与推荐，同样是对开源作者最大的鼓励。非常感谢！

<div align="center">

| 支付宝 | 微信支付 |
| :---: | :---: |
| <img src="docs/assets/donate/alipay.jpg" alt="支付宝自愿打赏二维码" width="220" /> | <img src="docs/assets/donate/wechat.png" alt="微信支付自愿打赏二维码" width="220" /> |

</div>
