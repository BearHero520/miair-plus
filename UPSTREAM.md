# 来源与许可

MiAir Plus 使用 GPL-3.0，完整文本见 LICENSE。

- MiAir Next: https://github.com/deerwan/miair-next ，本次工作基于之前本地版本，追溯基线 `163afd07f3175c6686b9c0cb0322f4e300c7699e`。
- MiAir: https://github.com/KiriChen-Wind/MiAir ，作为功能与产品参考。
- 继承的 Vue 前端、图标和 UPnP SCPD 描述来自上述 MiAir Next 开发线；已调整页面、品牌、交互与 Go API。
- 小米 MiNA / 账号协议结构参考 MiAir Next 与其使用的 miservice-fork；新实现使用 Go net/http。
- `internal/airplay/airport.go` 中的 AirPort RSA key 是广泛公开的协议互操作常量，来自旧版代码。它不是部署者私钥、用户密钥或账号凭据。
- Go 依赖的许可证由各自 module 保留；版本记录在 go.mod / go.sum。前端依赖记录在 package-lock.json。
- `internal/miplay` 为本项目基于 GPL-3.0 独立编写的纯 Go 小米妙播（MiPlay）接收端协议互操作实现，不包含任何 AGPL-3.0 或闭源第三方实现代码。

AirPlay 2 与本地 ALSA 音频原生组件来自 [Shairport Sync 5.8.3-dev (`ae361563`)](https://github.com/mikebrady/shairport-sync/commit/ae361563cc0b67bd123899e6a12f13eaa5ce00b0)（启用 `--with-mrp-relay`，包含 Apple Home 封面与控制修复 `5.8.3-dev-5-g55cd3832` 及原生自定义端口支持）、[NQPTP 1.2.9](https://github.com/mikebrady/nqptp/tree/1.2.9)（`smi11`）、[FFmpeg n8.1](https://github.com/FFmpeg/FFmpeg/tree/n8.1)（启用 `--enable-alsa --enable-outdev=alsa`）及 Debian `alsa-lib`（`libasound2` / `libasound2-data`）。各组件保持各自许可证；FFmpeg 使用 GPLv3 构建选项。构建脚本、精确 Git 提交、Debian 源包版本、许可证随运行库一并保存；完整对应源码在同版 Release 的两个 `airplay2-sources-*.tar.xz` 附件中提供。它们是独立原生组件，不宣称是 Go 重写。

发布的 FPK 内提供 source.tar.gz，包括本项目对应源码、前端源码、依赖锁文件与构建脚本；第三方依赖可从对应锁定版本的公开源下载。
