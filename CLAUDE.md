# Claude Code 项目指南

## 项目约束

- 本项目使用 Go 和 `github.com/egoist/mygo` 构建 Immich 桌面客户端，界面必须保持为 MyGo 原生 UI。任何情况下都不要引入或使用 WebView。
- 与用户沟通及新增项目文档使用中文；代码标识符保留英文。
- 保留工作区里已有的用户改动，不要擅自重置或覆盖。
- 只有用户明确要求时才添加或运行测试；只有用户明确要求时才提交或推送。合并分支也需要用户明确要求。

## 项目结构

- `main.go`：应用入口、窗口配置和主视图分派。
- `mainui.go`：登录后的主窗口、侧边栏、标题栏搜索与筛选（类型、收藏、人物、相册）、照片/收藏/相册页面（含相册名称筛选）、搜索结果页、时间线网格、时间线多选与底部悬浮操作栏，以及照片瓦片与相册的按压反馈。
- `timeline.go`：Immich 时间线、相册、人物、搜索、缩略图、动图原图和资源详情的数据请求与转换，以及批量收藏与移到回收站的请求。
- `albums.go`：相册的重命名、删除与向相册批量添加资源。
- `explore.go`：探索页面（那年今日与人物各一行预览，以及各自的全部页面）、回忆数据请求与加载，以及回忆页的筛选（是否显示即将到来的回忆）。
- `upload.go`：从本地选择照片与视频上传到 Immich，并把上传成功的资源加入相册（含进度与结果提示）。
- `socket.go`：跟随 Immich 的 Socket.IO WebSocket（`/api/socket.io`），按服务器事件自动刷新当前页面与相册列表。
- `viewer.go`：照片查看器、详情面板、照片导航（含箭头随指针悬停淡入）与缩放平移、GIF 动图播放，以及缩略图与查看器之间的过渡。
- `video.go`：视频与 Live Photo 播放。
- `login.go`、`session.go`：服务器连接、登录、会话恢复及凭据存储，以及登录步骤之间的过渡。
- `prefs.go`：界面偏好持久化，例如详情面板的默认状态、是否显示即将到来的回忆、主题与语言。
- `settings.go`：设置窗口，以及明暗主题（跟随系统/浅色/深色）与界面语言（跟随系统/简体中文/English）的选择与应用。
- `thumbs.go`：受内存预算约束的缩略图缓存及并发加载限制。
- `openapi/immich-openapi-specs.json`：Immich OpenAPI 规范快照。
- `immichapi/immich.gen.go`：由 OpenAPI 规范生成的 API 客户端；不要手工编辑。
- `locales/`：中英文界面消息目录；`zh-Hans.json` 为源语言，`en.json` 为英文。`catalog_gen.go` 由 `go tool mygo generate` 生成，不要手工编辑。

## 开发与验证

项目使用 `go.mod` 指定的 Go 版本和 MyGo 版本。修改 MyGo UI、生命周期或焦点行为前，先阅读 `.agents/skills/mygo-maintenance/SKILL.md`，并核对当前锁定版本的 API。

常用命令：

```sh
gofmt -w <修改过的 Go 文件>
go build ./...
go vet ./...
go tool mygo vet .
go test ./...
```

遵循用户要求，除非用户明确要求测试或验证，否则不要添加或运行测试。修改 `openapi/immich-openapi-specs.json` 后，用 `go generate ./immichapi` 重新生成客户端，不要直接编辑生成文件。修改 `locales/*.json` 后，用 `go tool mygo generate` 重新生成 `locales/catalog_gen.go`。

排查界面布局或动效时，可把临时诊断程序放在以 `_` 开头的目录（如 `_scratch/`）里，`go build ./...` 会忽略它；配合 `ui.NewTester` 做无窗口渲染验证，用完后删除。

## MyGo UI 约定

- 将应用数据和控件状态保存在应用状态中；不要跨构建帧保存 `ui.Element` 或 `ui.Context`。
- 对有状态控件使用稳定且唯一的 `c.Key(...)`；处理展开、隐藏和重建时留意控件身份与焦点状态。
- 网络请求和耗时工作放在 UI 线程之外，通过 `Window.Update` 发布结果。
- 优先使用 MyGo 控件，保留键盘操作、焦点和辅助功能行为；沿用应用的主题、尺寸和动效风格。
- 面向用户的文字使用 `locales` 包生成的访问器，日期使用 `timeline.go` 的 `formatDate`（CLDR 骨架）；不要新增硬编码的界面文案。
- 缩略图与照片查看器之间的过渡使用 `ui.ElementTransition` 的 `Match`、`Fly` 和 `ScaleContent`；两处图片共用 `photoMatch` 身份。
- 共享 `Match` 的两个元素要有不同的身份（不同的 `c.Key` 或位置），同一位置的替换会被当作同一个元素而不触发过渡；元素接管时两端盒子应一致，避免多出一次缩放动画。
- GIF 动图用 `ui.NewGIFDecoder` 和 `ui.NewVideoPlayer` 配合 `ui.Video` 播放：预览接口返回的是静态首帧，动图要读取 `original`；是否动图由资源时长判断（类型为图片且 `duration > 0`）。
- 列表项的按压反馈用 `PressedButton()`（按钮 0 为主键）读取按下状态；`Pressed()` 会给每个读它的列表项打上 hover 标记，指针划过大量瓦片时逐帧重建整个视图。遮罩层放在子元素末尾，并加 `IgnoreInput(true)`，以免抢走点击或改变其后兄弟的身份。
- 玻璃材质（`glass.Glass{}`）的元素不要用 `Motion.Blur`：MyGo 会把带模糊的元素画进独立图层，玻璃在该图层里读到空背景，进场时会呈现为不透明面板，模糊结束后才跳回玻璃。
- 指针悬停引起的淡入淡出用 `AnimatePose`（只重绘）而不是 `AnimateTo` 加 `Opacity`（逐帧重建视图）；`Pose.Fade` 为 0 时不透明、为 1 时消失，且不改变命中范围。
- 步骤切换的方向性退出由父元素的 `ChildExit` 决定，旧元素最后构建的 `Exit` 方向可能已经过期；不要用 `AfterExits` 延迟新步骤进入，它会带来空白段并可能清掉 `AutoFocus` 刚取得的焦点。
- 内容驱动的高度过渡同时开 `Height` 与 `Position`（居中容器会随高度移动），并给过渡的元素加 `Clip()`，否则内容会溢出动画中的盒子。
