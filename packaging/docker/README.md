![MiAir Plus](https://raw.githubusercontent.com/BearHero520/miair-plus/main/packaging/fpk/app/ui/images/icon_128.png)

# MiAir Plus

专为 NAS 与小爱音箱打造的轻量原生无线音频中枢，同时支持小爱音箱与 NAS 本机 / USB 声卡直出，提供 Linux `amd64` / `arm64` 多架构镜像。镜像内置含 ALSA 声卡输出支持的 FFmpeg、Shairport Sync（AirPlay 2 / Apple Home 封面控制）与 NQPTP，开箱即用。

- 项目源码与文档：[GitHub · BearHero520/miair-plus](https://github.com/BearHero520/miair-plus)
- 安装包与更新日志：[GitHub Releases](https://github.com/BearHero520/miair-plus/releases)
- 交流 QQ 群：`1138090173`

## 核心功能

- **多协议音乐投送**：支持 DLNA（网易云音乐 / QQ 音乐等）、Apple AirPlay / AirPlay 2 隔空播放，以及纯 Go 小米妙播（MiPlay，实验性）接收端。
- **本机 / USB 声卡直出**：自动发现接入 NAS 的多块 USB DAC / USB 声卡 / 板载声卡，免登录小米账号即可启用为独立投送音箱，支持无损 PCM 直出、音乐闹钟、AI 语音播报与一键发声测试。
- **全屋多音箱同步**：支持多台小爱音箱与本机声卡齐步发车（Sync Barrier）、分房间独立音量、单设备专属转码码率（多档位按需分流编码）、0–3000 ms 延迟微调与一键节拍校准。
- **实时音频可视化与纯 Go DSP**：实时 PCM 频谱、波形、极光声环与 dB 电平显示；内置纯 Go 实时音频处理，支持 5 档预设、自定义 5 段 EQ 方案、动态响度与睡眠定时。
- **自定义音乐闹钟**：支持上传音频、铃声库复用、中国大陆法定工作日 / 节假日（含调休补班）规则、整首与循环播放。
- **AI 语音接管（实验性）**：支持 DeepSeek 流式对话、小爱语音接管与第三方 OpenAI 兼容真人 TTS 音色引擎。

## 快速部署（Docker Compose）

> 必须使用 `network_mode: host` 以支持局域网 mDNS / SSDP 组播设备发现；普通 bridge 端口映射不能替代组播发现。

```yaml
services:
  miair-plus:
    image: bearhero/miair-plus:v2.2.0
    container_name: miair-plus
    network_mode: host
    restart: unless-stopped
    stop_grace_period: 30s
    environment:
      TZ: Asia/Shanghai
    volumes:
      - ./data:/data
    # 如需将 NAS 上的 USB 声卡 / 本机声卡作为投送音箱使用，请取消下方两行注释：
    # devices:
    #   - /dev/snd:/dev/snd
    logging:
      driver: json-file
      options:
        max-size: "10m"
        max-file: "3"
```

启动容器：

```sh
docker compose pull
docker compose up -d
```

打开 `http://NAS局域网IP:18310` 创建管理员账号，按需扫码登录小米账号或在「音箱」页启用本机 / USB 声卡，并在「设置」中确认 NAS 实际局域网 IPv4。

## 标签说明

- `latest`：最新正式版（Linux `amd64` / `arm64` 多架构）
- `v2.2.0` / `2.2.0`：固定版本标签，方便版本锁定与回退
- `edge`：开发测试构建（手动触发）

## 常用端口

| 协议 / 服务 | 端口 | 说明 |
| --- | --- | --- |
| Web 管理界面 | `18310/tcp` | 管理后台与 API |
| DLNA / 音频代理 | `8311/tcp` | 流式音频代理与 DLNA 投送 |
| AirPlay 2 | `7000/tcp`（可自定义）、`319-320/udp` | Shairport Sync 与 NQPTP 时钟 |
| 小米妙播（MiPlay） | `8899/tcp`、`55982/udp` | 控制通道与发现握手 |
| 局域网发现 | `5353/udp`、`1900/udp` | mDNS 与 SSDP 组播广播 |

## 数据与开源许可

- `./data:/data` 保存账号、配置、铃声与闹钟数据（包含小米登录凭据，请妥善备份，切勿公开上传）。
- 详细部署、迁移与排查说明见 [docs/DOCKER.md](https://github.com/BearHero520/miair-plus/blob/main/docs/DOCKER.md)。
- 本项目采用 **GPL-3.0** 开源许可证，为开源社区作品，与小米、苹果公司无关，完全免费使用。
