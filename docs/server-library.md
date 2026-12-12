# NAS 共享资料库

Next.js 提供界面、登录、搜索及共享历史。Go 服务读写原有 SQLite 收藏表，处理点播请求，并在同一进程内下载和追更。每个资料库运行一个 Go 实例。

播放器通过 `/api/vod/open` 使用现有登录会话取得有效期六小时的签名。后端给每个子清单和媒体资源生成独立签名，AirPlay 接收端可以直接使用。签名独立于收藏状态。播放页打开时读取收藏，保持当前播放会话；查看最新收藏和下载进度可以重新打开收藏页。

在线观看只读正式文件。缺失时转发上游，收藏任务通过同目录的 `.dl` 文件下载，关闭后原子改名。同一集的目录由作品、收藏代次和剧集标识确定。取消收藏会撤销下载任务、删除该代次的文件。已打开的媒体文件可以继续读，后续请求缺片时回源。

新下载使用源资源标识的 SHA-256 命名，清单保留上游映射。普通 AES-128 切片按原有 IV 解密后保存，保留 TS/fMP4 封装；字节范围资源保留对应范围。对旧下载，先读原来的 index.m3u8 和 pN-rNNNNNN 文件。旧切片缺失时根据源清单重新定位；回源需要源站仍可访问，并沿用清单内容固定的约定。

## 本地开发

需要 Node.js、Go 和可用的 C 编译器（SQLite 使用 CGO）。两个终端使用相同的 PASSWORD、LIBRARY_DATA_DIR 和 LIBRARY_MEDIA_DIR，目录使用绝对路径。默认开发后端端口为 8090。

```sh
# 终端一，在仓库根目录
npm ci
npm run dev

# 终端二
cd backend
go run .
```

## NAS

容器内数据目录为 /data 和 /media。SQLite 需要 NAS 本地磁盘，备份使用 SQLite 一致性备份或停机备份。Web 和 worker 使用同一镜像及签名配置。现有 Compose 命令 node dist/worker.cjs 会启动 Go 服务。Docker 构建默认把点播请求转到 http://worker:8090，本地开发默认转到 http://127.0.0.1:8090。可在构建时用 VOD_BACKEND_URL 指定地址。

LIBRARY_CONCURRENT_DOWNLOADS 默认 2，LIBRARY_REFRESH_MS 默认 1800000，LIBRARY_MIN_FREE_BYTES 默认 67108864。后台断电后重新调度未完成任务，并复用原子发布的文件。


## Apple / Safari AirPlay 投屏

- iPhone / iPad 使用系统原生 `<video controls>` 控件播放签名 HLS 地址，直接将影片交给 AirPlay 接收设备；桌面 Safari 在 ArtPlayer 内通过原生 HLS 交接签名 URL，均不依赖浏览器 Cookie。
- 播放前通过 `/api/playback` 签发六小时有效的绑定 URL 凭证（包含目标 URL 与广告过滤开关）；过期后重新打开本集即可获取新地址。

## 构建与发布 pying 镜像

需要 Docker Buildx；默认使用 `mubuildx` 构建器，版本号自动拼装 `<package.json version>-pying.<PYING_REV>`：

```bash
make build                         # 构建本机平台镜像并加载到本地 Docker
make push                          # 构建 amd64/arm64 并推送到 registry.pying.ca/libretv
make push PYING_REV=2              # 或直接指定 VERSION=...
```
