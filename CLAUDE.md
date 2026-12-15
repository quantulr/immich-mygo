# Claude Code 项目指南

## 项目约束

- 本项目使用 Go 和 `github.com/egoist/mygo` 构建 Immich 桌面客户端，界面必须保持为 MyGo 原生 UI。任何情况下都不要引入或使用 WebView。
- 与用户沟通及新增项目文档使用中文；代码标识符保留英文。
- 保留工作区里已有的用户改动，不要擅自重置或覆盖。
- 只有用户明确要求时才添加或运行测试；只有用户明确要求时才提交或推送。合并分支也需要用户明确要求。

## 项目结构

- `main.go`：应用入口、窗口配置和主视图分派。
- `mainui.go`：登录后的主窗口、侧边栏（含回收站入口与分割线）、标题栏搜索与筛选（方式、类型、收藏、人物、相册）、标题栏的查看相似图片与多选按钮、照片/收藏/相册页面（含相册名称筛选与右键菜单，以及从详情进入相册后的定位与高亮）、搜索结果页、相似图片页、时间线网格（含拖选多选）与底部悬浮操作条、回收站页面（含每张照片距自动删除的天数徽标，以及多选后的恢复与永久删除）、上传任务列表，以及照片瓦片与相册的按压反馈。
- `timeline.go`：Immich 时间线、收藏、相册、人物、搜索、相似图片与回收站（`IsTrashed`）的数据请求与转换，缩略图、头像、动图原图和资源详情，批量收藏、移到回收站、从回收站恢复与永久删除的请求，以及按服务器回收站保留天数（`/server/config` 的 `TrashDays`）与资产 `UpdatedAt` 计算自动删除的剩余天数；Immich 不提供每个资源的 `deletedAt`，移入回收站的时间用 `UpdatedAt` 近似。
- `immich.go`：服务器地址规范化、连通性检查、登录、账号信息与退出登录的请求，以及把请求错误换成用户可读的提示。
- `albums.go`：相册的重命名、删除、向相册批量添加资源与从相册批量移除资源。
- `explore.go`：探索页面（那年今日与人物各一行预览，以及各自的全部页面）、回忆数据请求与加载，以及回忆页的筛选（是否显示即将到来的回忆）。
- `upload.go`：从本地选择照片与视频上传到 Immich，并把上传成功的资源加入相册（含进度与结果提示）。
- `socket.go`：跟随 Immich 的 Socket.IO WebSocket（`/api/socket.io`），按服务器事件自动刷新当前页面与相册列表，并在资源移入回收站、恢复或永久删除时清理倒计时缓存。
- `viewer.go`：照片查看器、标题栏的收藏（回收站查看器中隐藏）、相似图片与删除按钮（普通时间线移到回收站，回收站中确认后永久删除）、详情面板（文件名可选中复制）、照片导航（含箭头随指针悬停淡入、左右切换与删除后切到相邻照片的滑动过渡，以及 Delete 键删除）与缩放平移、GIF 动图播放，以及缩略图与查看器之间的过渡。
- `video.go`：视频与 Live Photo 播放。
- `login.go`、`session.go`：服务器连接、登录、会话恢复及凭据存储，以及登录步骤之间的过渡。
- `prefs.go`：界面偏好持久化，例如详情面板的默认状态、是否显示即将到来的回忆、主题与语言。
- `settings.go`：设置窗口，以及明暗主题（跟随系统/浅色/深色）与界面语言（跟随系统/简体中文/English）的选择与应用。
- `thumbs.go`：受内存预算约束的缩略图缓存及并发加载限制。
- `mygo.json`：应用名称、标识符、版本与消息目录配置（`i18n` 的源语言为 `zh-Hans`）。
- `openapi/immich-openapi-specs.json`：Immich OpenAPI 规范快照。
- `immichapi/immich.gen.go`：由 OpenAPI 规范生成的 API 客户端；不要手工编辑。
- `locales/`：中英文界面消息目录；`zh-Hans.json` 为源语言，`en.json` 为英文。`catalog_gen.go` 由 `go tool mygo generate` 生成，不要手工编辑。
- `*_test.go`：用 `ui.NewTester` 在无窗口下驱动视图的测试，覆盖登录流程、时间线、照片页、相册、会话、偏好、缩略图缓存与视频流。

## 开发与验证

项目使用 `go.mod` 指定的 Go 版本和 MyGo 版本。修改 MyGo UI、生命周期或焦点行为前，先按 `.agents/skills/mygo-skills/SKILL.md` 的指引，用 `go tool mygo skills get maintenance` 阅读当前锁定版本的维护指南（需要原生模块时再读 `native-modules`），并核对当前锁定版本的 API（源码位置：`go list -m -f '{{.Dir}}' github.com/egoist/mygo`）。

常用命令：

```sh
gofmt -w <修改过的 Go 文件>
go build ./...
go vet ./...
go tool mygo vet .
go tool mygo i18n check
go tool mygo dev      # 开发模式运行，改动后自动重新构建并重启
go tool mygo build    # 构建生产版本
go test ./...
```

`go tool mygo dev` 输出里的两类警告：`Gdk-WARNING … VK_ERROR_OUT_OF_DATE_KHR` 是 GTK/Vulkan 在窗口重建交换链时的提示，可以忽略；`mygo: … reads a signal outside any binding` 是开发模式的诊断，指出应用在视图构建体里读了 signal（或 `Context` 的 `Theme`、`Preferences` 等窗口值）而不会跟随它更新，原因和处理见「MyGo UI 约定」。

遵循用户要求，除非用户明确要求测试或验证，否则不要添加或运行测试。修改 `openapi/immich-openapi-specs.json` 后，用 `go generate ./immichapi` 重新生成客户端，不要直接编辑生成文件。修改 `locales/*.json` 后，用 `go tool mygo generate` 重新生成 `locales/catalog_gen.go`。

排查界面布局或动效时，可把临时诊断程序放在以 `_` 开头的目录（如 `_scratch/`）里，`go build ./...` 会忽略它；配合 `ui.NewTester` 做无窗口渲染验证，用完后删除。

## MyGo UI 约定

- 将应用数据和控件状态保存在应用状态中；不要跨构建帧保存 `ui.Element` 或 `ui.Context`。
- 对有状态控件使用稳定且唯一的 `c.Key(...)`；处理展开、隐藏和重建时留意控件身份与焦点状态。
- 网络请求和耗时工作放在 UI 线程之外，通过 `Window.Update` 发布结果。
- 优先使用 MyGo 控件，保留键盘操作、焦点和辅助功能行为；沿用应用的主题、尺寸和动效风格。
- 面向用户的文字使用 `locales` 包生成的访问器，日期使用 `timeline.go` 的 `formatDate`（CLDR 骨架）；不要新增硬编码的界面文案。
- 视图只构建一次，随状态变化的内容靠绑定表达：`ui.Show(func() bool {…})`、`ui.For`，以及 `style.Dynamic`、`ui.Text`、`Tooltip` 等接受函数的属性，函数里先读 `a.rev.Get()`。
- `ui.DynamicOn(key, fn)` 只跟踪 `key`，`fn` 的函数体不跟踪：在 `fn` 里读到的状态只读一次，之后不再更新（搜索结果页曾因此一直停在「正在加载…」）。要随状态切换分支就用 `ui.Show`；只有 `key` 变化才需要重建时才用 `ui.DynamicOn`，并把 `fn` 依赖的状态放进 `key`。
- 指针事件路由到命中的最内层可点击元素：`OnClick`、`OnPointer`、`OnPress` 都让元素成为可点击的，按下时取最内层的那个作为按压目标，松开时只触发它的 `OnClick`。给子元素加 `OnPointer` 会让它抢走父元素的点击（相册封面曾因此点不开）：按压反馈的 `OnPointer` 要和 `OnClick` 放在同一个元素上。
- `Tooltip` 接受字符串或返回字符串的函数，函数是绑定，会跟随它读到的 signal。空字符串不显示提示，所以不需要提示时返回 `""`，而不是给一个之后才出现的提示。
- 缩略图与照片查看器之间的过渡使用 `ui.Animate(&ui.Transition{Match: photoMatch{id, cols, section, page}, Fly: true, ScaleContent: true})`；两处图片共用 `photoMatch` 身份，其中 `cols` 是格子所在网格的列数，`section` 是格子所在分栏，`page` 是卡片当前显示的页面（分栏本身、搜索结果或为相册挑照片）；查看器记下打开时那一格的列数、分栏与页面。列数变化（如切换侧边栏、缩放窗口）、切换分栏或切换页面时格子重建，身份不同，不会被当作共享元素飞出页面、盖住卡片标题。
- 共享 `Match` 的两个元素要有不同的身份（不同的 `c.Key` 或位置），同一位置的替换会被当作同一个元素而不触发过渡；元素接管时两端盒子应一致，避免多出一次缩放动画。
- GIF 动图用 `ui.NewGIFDecoder` 和 `ui.NewVideoPlayer` 配合 `ui.Video` 播放：预览接口返回的是静态首帧，动图要读取 `original`；是否动图由资源时长判断（类型为图片且 `duration > 0`）。
- 列表项的按压反馈：`Pressed()` 和 `PressedButton()` 在 MyGo 1.0 里已移除，用 `OnPointer` 读 `ev.Button == 0` 的 `PointerPress`、`PointerRelease`、`PointerCancel` 维护 `pressed` signal，再在 `style.Dynamic` 或 `ui.Show(pressed.Get, …)` 里使用。遮罩层放在子元素末尾，并加 `IgnoreInput(true)`，以免抢走点击或改变其后兄弟的身份。
- 玻璃材质（`glass.Glass{}`）的元素不要加 `style.Blur`：MyGo 会把带模糊的元素画进独立图层，玻璃在该图层里读到空背景，进场时会呈现为不透明面板，模糊结束后才跳回玻璃。进场和退场用 `style.Enter`、`style.Exit` 配合 `ui.Animate(&ui.Transition{…})`。
- 指针悬停引起的淡入淡出用 `style.Opacity(func() float32 {…})` 配合 `ui.Animate(&ui.Transition{Opacity: true})`：悬停状态变化时绑定只求值一次，过渡在重绘时进行，不重建视图。`ui.AnimateTo` 只用于要把动画值读进其他绑定的地方（侧边栏、搜索框、详情面板的宽度）。
- 步骤切换的方向性退出由父元素的 `ChildExit` 决定，旧元素最后构建的 `Exit` 方向可能已经过期；不要用 `AfterExits` 延迟新步骤进入，它会带来空白段并可能清掉 `AutoFocus` 刚取得的焦点。
- 内容驱动的高度过渡同时开 `Height` 与 `Position`（居中容器会随高度移动），并给过渡的元素加 `style.Overflow(style.Clip)`，否则内容会溢出动画中的盒子。
- 不可撤销操作的确认（如删除相册、回收站中永久删除）使用 `ui.AlertDialog`：点击任意按钮会先关闭弹窗再执行 `OnClick`，Escape 关闭弹窗，模态层会拦截下层的 `OverlayShortcut`。
- `Context` 的 `Theme()`、`Preferences()` 等窗口值按 signal 读取：在绑定里读会跟随变化，在视图构建体里读只读一次，并在开发模式下报告为 untracked。只读一次是有意为之的地方（如 `applyTheme` 里取当前偏好生成主题）可以用 `ui.Untrack(c.Preferences)` 包起来，以消除开发模式的警告。
