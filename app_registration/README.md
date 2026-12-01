# Go 扫码注册参考实现

独立 Go 模块，要求 **Go 1.22+**，只使用标准库。行为契约见本目录上一级的 `../CONTRACT.md`，不是正式 SDK，不依赖 OpenAPI / Channel / Stream SDK，也不会连接消息通道或自动打印、保存凭据。欢迎语由平台在新机器人的单聊里发送，本示例只负责在 begin 时把自定义文案交给服务端。

## 运行环境与安装

- 安装 Go 1.22 或更新版本，并保证 `go version`、`go env GOMOD` 可用。本模块的运行时代码、CLI 和测试均只使用 Go 标准库，无需另外安装第三方 Go 依赖。
- `go.mod` 中的模块路径 `example.com/dingtalk-app-registration` 是**示例占位符，不是可从公网 `go get` 下载的模块**。不要对该路径执行 `go get`，也不要把它当作已发布 SDK 的 import 地址。
- 直接使用时，复制整个 `go/` 目录到自己的示例目录，在该目录执行 `go test` / `go run`；集成到已有 Go 模块时，可复制包源码并调整 import，或保留此目录为本地模块后，在宿主 `go.mod` 使用本地文件路径：
  ```sh
  go mod edit -require=example.com/dingtalk-app-registration@v0.0.0
  go mod edit -replace=example.com/dingtalk-app-registration=../dingtalk-app-registration-examples/go
  ```
  将 replace 右侧换成实际的本地相对或绝对路径。这里的版本号与 `example.com` 路径都只是本地示例标识，不表示公网存在该版本；部署到其它机器时也要一起带上本地目录。
- 上述零第三方依赖仅指本注册示例。**Channel SDK 是另一套可选的运行期消息接入依赖，有它自己的安装、版本和凭据要求**；`STREAM` 注册模式不会自动下载、配置或启动 Channel SDK。需要接收消息/卡片回调的宿主应另行按照所选 Channel SDK 的文档接入，不要把这些要求与本模块的标准库依赖混为一谈。

## 快速验证（完全离线）

在本目录执行：

```sh
go test -race -count=1 ./...
go vet ./...
go run ./cmd/register
go run ./cmd/register --mock
go run ./cmd/register --mock --robot-name 灵跃
go run ./cmd/register --mock --robot-name 灵跃 --welcome-message 你好
go run ./cmd/register --mock --mode HTTPS --outgoing-url https://example.test/callback
```

无参数只显示帮助，`--mock` 使用注入的模拟 transport、时钟和等待函数，不访问网络，不创建应用，不实等轮询间隔。模拟 transport 会像真实服务端一样在 `SUCCESS` 响应里返回 `robot_name`：带 `--robot-name` 时等于请求中预填的名称，否则是固定的模拟名称「MOCK 机器人」；完成时以「模拟」标注打印。带 `--welcome-message` 时还会打印 begin 请求里的 `welcome_message`（同样标注为模拟，本演示不会真的发送）。注册完成后 `--mock` 会用返回的 device code 演示一次「再次 poll 查询当前名称」，模拟 transport 像真实服务端一样返回改名后的名称（原名称加「（已改名）」）并再次带上模拟凭据；打印时明确标注是模拟数据、非服务端返回。所有测试均离线，不需要也不读取真实凭据。

**只有显式 `--run` 才允许发起生产请求。** 例如（以下命令不是离线验证步骤）：

```sh
go run ./cmd/register --run --mode STREAM --robot-name 灵跃 --welcome-message "你好，我是灵跃" --timeout 2h --request-timeout 15s
go run ./cmd/register --run --mode HTTPS --outgoing-url https://your-host.example/callback
```

线上注册可能创建或连接应用，并由平台发送欢迎语（平台预配置文案、默认模板，或 `--welcome-message` 指定的自定义文案）。本示例本身不启动消息通道、不主动调用发送消息接口。Ctrl-C / SIGTERM 通过 `context.Context` 取消。首版没有服务端撤销接口：本地取消、超时或回调失败并不代表已撤销服务端创建、发布、审批操作；不要自动重新注册。

### 二维码展示边界

命令行示例在 `OnQRCode` 中将经过校验的验证链接直接展示给当前终端用户，可打开链接完成授权，不必先接入图形界面或二维码库。验证链接是会话敏感信息，只能在个人终端使用，不应在共享终端、CI 或采集 stdout 的日志服务中运行线上示例；服务端集成应替换为可信的私有展示界面。App Secret、nonce、device code 和整个 QRCode 对象不输出。`--mock` 输出的 example.test 链接是明确标注的离线模拟，不是真实授权页。

支持参数：`--mock` / `--run`（互斥且必须选一个）、`--help`、`--mode STREAM|HTTPS`、`--outgoing-url`、`--source`、`--robot-name NAME`、`--welcome-message TEXT`、`--timeout`、`--request-timeout`。`source` 未提供时不发送；显式空字符串仍视为已提供。`--robot-name` 在 `--mock` 和 `--run` 下都可用，只是授权页上的预填名称；完成时只有在服务端返回了 `robot_name` 的情况下才打印生效名称（`--mock` 打印的是模拟值并标注），否则提示服务端未返回名称。`--welcome-message` 在 `--mock` 和 `--run` 下都可用：`--run` 会先提示注册成功后这段文案会由新机器人发给创建人；超长（trim 后 500 个及以上码点）报 `INVALID_OPTIONS`，不回显输入。`--run` 不会自动发起「再次 poll 查询当前名称」的请求，`--mock` 会演示一次。

## 库接口

模块路径为示例占位 `example.com/dingtalk-app-registration`，包名 `registration`；宿主可复制本模块或用本地 `replace` 引用。主要接口：

```go
func NewClient(cfg Config) (*Client, error)
func BuildScopeGrantLink(clientID string, source *string) (string, error)
func (c *Client) Register(ctx context.Context, opts Options) (*Credentials, error)
func (c *Client) FetchRobotName(ctx context.Context, deviceCode string) (string, error)
func (c *Client) CloseIdleConnections()
```

宿主集成结构：

```go
client, err := registration.NewClient(registration.Config{})
if err != nil {
    return err
}
defer client.CloseIdleConnections()

creds, err := client.Register(ctx, registration.Options{
    Mode: registration.Stream, // 零值也默认 STREAM
    RobotName: "灵跃",         // 可选：授权页预填的机器人名称，用户可在页面上修改
    WelcomeMessage: "你好，我是灵跃。", // 可选：发布后由新机器人单聊发给创建人的自定义欢迎语
    OnQRCode: func(qr registration.QRCode) error {
        // 同步、短时地把 qr.URL 交给可信展示界面。
        // qr.VerificationURI / qr.UserCode 是服务端原值，不重写链接。
        // qr.ExpiresIn 为向下取整的剩余秒数，可为 0；ExpiresAt 为 Unix 毫秒。
        return showQRCode(qr) // 宿主实现，不要写日志或持久化会话信息
    },
    OnState: func(state registration.State) error {
        return showState(state) // 可省略
    },
})
if err != nil {
    // errors.As(err, &registrationError)，读取 Code / Stage。
    return err
}
// creds.ClientID / creds.ClientSecret 可供宿主显式读取。
// creds.RobotName 是服务端返回的、已发布的机器人名称；空串表示服务端未返回。
// creds.UserID 是完成授权操作的用户 staffId，creds.CorpID 是应用所属组织 corpId。
// 两者均来自 SUCCESS 的 user_id / corp_id，空串表示服务端未提供；不用于推导身份。
// creds.DeviceCode 是本次会话的 device code（会话敏感，见下文），可用于再次查询名称。
// 本参考实现不自动使用、打印、写盘或建立连接。
_ = creds

// 之后需要“当前”名称时（例如用户已在开发者后台改名），在 device code 有效期内
// （begin 起 7200 秒）只发一次 poll 查询；不 init、不 begin、不重试：
name, err := client.FetchRobotName(ctx, creds.DeviceCode)
if err != nil {
    return err // 同样是 *registration.Error；不再有效时为 SESSION_EXPIRED
}
_ = name // 服务端此刻的生效名称；空串表示服务端未返回
```

`HTTPS` 模式必须提供合法 HTTPS `OutgoingURL`，禁止 URL 内用户名/密码；`STREAM` 禁止提供该字段。模式区分大小写。可用 `Source *string` 区分“未提供”和空值。`Timeout` 零值为两小时，负数非法；既可缩短也可延长。`OnQRCode` 必需，`OnState` 与 `OnScopeGrantReady` 可选。`RobotName string` 零值即未提供，规则见下文「机器人名称」；`WelcomeMessage string` 零值即未提供，规则见下文「欢迎语」，两者互相独立、可同时提供。

### scope 权限补充引导

```go
func BuildScopeGrantLink(clientID string, source *string) (string, error)
```

该纯字符串函数固定生成 `https://open-dev.dingtalk.com/page/scope` 链接，使用标准库 `url.Values.Encode()` 编码 query。`clientID` 会先 trim；空白值报 `INVALID_OPTIONS`、stage=`validate`，零请求。`source=nil` 时省略参数；非 nil 时原样保留（包括空串，生成 `source=`）。没有也不接受 `scopes` 入参。它只定位已有应用和来源，不携带 scope 清单、client secret、device code 或操作者身份，**不联网、不自动打开页面、不授予权限**。

此引导**仅适用于企业内部应用**。操作者需登录应用所属企业，并具备该应用的管理员、所有者（owner）或协作者权限。缺少哪些权限由页面根据平台默认权限集、已授权项和在途项实时计算，不在 URL 中传 scope；默认集、免审/需审规则和审批流程均由平台处理。

`Options.OnScopeGrantReady func(ScopeGrantInfo) error` 是可选的同步通知。仅在注册结果完整校验成功、原 `SUCCESS` 的 `OnState` 回调成功之后调用一次；`ScopeGrantInfo` 含 `ClientID`、原始非空白 `Source` 和由上述函数构造的 `URL`，不含 client secret 或 device code。注册时未传 `Source` 或其为空白时仍可正常注册，但不调用该回调。回调 error/panic 与其他回调一样归为 `CALLBACK_ERROR`，返回后检查取消和预算，出错时不返回注册结果。未设置回调时行为不变。收到通知只表示可以引导操作者去补充权限，不表示已经授权；本库绝不自动授权或打开链接。宿主也可对任意已有企业内部应用直接调用 `BuildScopeGrantLink`，无需重新注册。

CLI 在注册成功后、且提供了非空白 `--source` 时展示引导链接；`--mock` 明确标注为模拟，`--run` 只展示提示。两者都不会自动访问该链接，链接中的 `clientId` 不是密钥，输出仍不包含 client secret 或 device code。

### 时间与回调

- 默认单请求 15 秒；`Config.RequestTimeout` 可调整，零值使用默认值，负数非法。
- 内部默认使用 `time.Now()` 携带的单调时钟；展示期限为墙钟 Unix 毫秒。总预算从注册开始计入网络、回调、等待；init nonce TTL 从 init 发出时起算，device TTL 从 begin 发出时起算。
- begin 完成后，实际预算取总预算、device TTL 和调用者 context deadline 的较早者。nonce 过期不发送 begin；过期二维码不交付回调。超时与取消不伪造服务端状态。
- 第一次 poll 前先等待 `interval`，之后每次请求完成才重新等待，无会话内并发 poll。重复状态不重复通知，允许 `SELECTING → CREATING` 等中间态切换。
- 成功时先完整校验凭据及模式，再通知 `SUCCESS`；配置了 `OnScopeGrantReady` 且注册 `Source` 非空白时，随后再通知 scope 引导链接。`FAIL` / `EXPIRED` 先通知对应状态，再返回专用错误。未知状态为协议错误。
- 回调同步调用；返回 error 或 panic 转换为 `CALLBACK_ERROR`，不保留原始异常。回调返回后再次检查取消和预算。Go 无法安全强制终止任意同步回调，宿主必须保证回调短时、不阻塞；`runtime.Goexit` 等非正常控制流也不属于可恢复的 panic。

### HTTP、安全与错误

固定生产地址为 `https://oapi.dingtalk.com`，仅 JSON POST：

1. `/app/registration/init`：仅可选的 `source`。
2. `/app/registration/begin`：`nonce`、`mode`，HTTPS 时增加 `outgoing_url`；提供 `Options.RobotName` 时增加 `settings`（JSON 字符串，见下文「机器人名称」）；提供 `Options.WelcomeMessage` 时增加**顶层**字段 `welcome_message`（JSON 字符串，见下文「欢迎语」）。
3. `/app/registration/poll`：`device_code`。`Register` 按间隔轮询直到终态；`FetchRobotName` 对已完成的会话只发一次。

`settings` 只在提供机器人名称时发送，且只含 `defaultRobotName` 一个键；`welcome_message` 不在 `settings` 里，而是 begin 请求体的顶层字段。本示例不发送 `addons` 等其他未确认字段。响应按契约读取顶层字段，出现的未知字段一律忽略。只接受 HTTP 2xx、单个 JSON 对象、数值零 `errcode`（不是布尔 false）；TTL / interval 必须是可由 `time.Duration` 表示的正整数字面量，不接受小数或指数记法。验证链接必须 HTTPS 且无 userinfo，原样传给回调。

默认响应体上限 1 MiB，可用 `Config.MaxResponseBytes` 调整。禁止自动跟随重定向。**任何 HTTP / 业务错误都不自动重试，包括 poll；更不会重放 init / begin 或自动开启新会话。** 默认 transport 禁用 HTTP/2 的透明 stream 重试，并清除请求的 `GetBody`，防止标准 HTTP/1 transport 重放失败 POST。仍使用标准库的 TLS 证书验证。

所有库错误为 `*registration.Error`，可通过 `errors.As` 检查：

- `Code`、`Stage`（`validate` / `init` / `begin` / `poll` / `callback`）。
- 可选安全数值 `HTTPStatus`、`ServerCode`（仅可表示为 int64 的业务码）。
- 无原始 `errmsg` / `fail_reason`、body、请求数据、URL、nonce、device code、secret 或底层 cause，也不提供 `Unwrap`。

错误分类：`INVALID_OPTIONS`、`ABORTED`、`TIMEOUT`、`REQUEST_TIMEOUT`、`INIT_OUTCOME_UNKNOWN`、`BEGIN_OUTCOME_UNKNOWN`、`TRANSPORT_ERROR`、`HTTP_ERROR`、`API_ERROR`、`PROTOCOL_ERROR`、`CALLBACK_ERROR`、`REGISTRATION_FAILED`、`SESSION_EXPIRED`。init / begin 的网络失败、请求超时或响应读取失败使用相应 `OUTCOME_UNKNOWN`，说明“结果未知，不要盲重试”；显式本地取消和总预算超时仍为 `ABORTED` / `TIMEOUT`。

`Credentials.String()`、`GoString()` 和 `MarshalJSON()` 都脱敏（所有字段包括 `RobotName`、`UserID`、`CorpID`、`DeviceCode` 均为 `json:"-"`），包括值、指针以及常见嵌套格式化 / JSON 序列化。实际字段仍可访问；若宿主显式记录 `creds.ClientSecret`、反射拆解对象或自定义序列化，脱敏保护不再适用。服务端 ID 只接收字符串，不数值化，不从其他字段猜值。只有请求 STREAM 才允许成功响应省略 mode。

`SUCCESS` 还可选返回 `user_id`、`corp_id`，分别映射 `Credentials.UserID`（完成授权操作的用户 staffId）与 `Credentials.CorpID`（应用所属组织 corpId）。键缺失、`null`、空串或纯空白均保持空串；非空字符串原样保留；数字、布尔、对象或数组报 `PROTOCOL_ERROR`、stage=`poll`。非 `SUCCESS` 响应中的这两个字段一律忽略。它们只来自服务端，不从 device code、预填名称或其他字段推导，也不能替代权限页的操作者身份校验。`FetchRobotName` 遇到这两个字段时与其他凭据一样丢弃，仍只返回名称。

**`Credentials.DeviceCode` 是会话敏感信息**，与 App Secret、nonce 同级：注册成功时始终存在，等于 begin 响应的 `device_code`。在有效期内（begin 起 7200 秒）凭它可以重复 poll 取回该会话的凭据，因此不要写日志、落盘或随响应返回给前端；示例程序不打印它。它的用途只有一个：在有效期内调用 `FetchRobotName` 查询当前名称（见下文）。

### 机器人名称

- `Options.RobotName`（零值 = 未提供）只是授权页上**预填**的机器人名称，用户可以在授权页上修改，因此它不是最终生效的名称。
- 提供时，begin 请求体带 `settings` 字段。它的值是**JSON 字符串**而不是嵌套对象，例如 `"settings": "{\"defaultRobotName\":\"灵跃\"}"`。库负责对引号、反斜杠、控制字符和非 ASCII 字符做正确的 JSON 转义；`settings` 内只有 `defaultRobotName` 一个键。欢迎语是另一个独立的顶层字段 `welcome_message`，不放在 `settings` 里。
- 发送前先做 `strings.TrimSpace`；trim 后为空（含空串、纯空白）视为未提供，此时 begin 请求体与之前完全一致、不含 `settings`。trim 后按 **UTF-16 code unit** 计数（与服务端 / Java `String.length()` 一致，emoji 等增补字符算 2 个，而不是按字节或 rune），超过 64 报 `INVALID_OPTIONS`、stage=`validate`，不发起任何请求（包括 init）。服务端也会做同样的裁剪和校验。
- 最终生效的名称以 poll 响应 `status=SUCCESS` 时的可选字段 `robot_name`（snake_case）为准，读取到 `Credentials.RobotName`：它是已发布、实际生效的机器人名称。**不要用 `defaultRobotName` 推导生效名称**。`robot_name` 可能缺失（旧会话、依赖失败、机器人下线等），此时 `Credentials.RobotName` 为空串；值为 `null` 或纯空白也视为未返回；非空字符串原样放入（不再 trim）。字段存在但不是字符串（数字 / 布尔 / 对象 / 数组）报 `PROTOCOL_ERROR`、stage=`poll`，与可选 ID 的校验口径一致。非 `SUCCESS` 响应里即使出现 `robot_name` 也一律忽略，不会暴露。

### 欢迎语

- `Options.WelcomeMessage`（零值 = 未提供）是自定义打招呼文案。应用创建 / 连接成功并发布后（或审批通过后），由新机器人单聊发给创建人。
- 它是服务端的**弱依赖**：发送失败只记服务端日志，不影响注册结果，`Register` 照常返回凭据；是否发送不开放配置。不传时使用平台预配置文案或默认模板。
- 提供时，begin 请求体带**顶层**字段 `welcome_message`，值为 JSON 字符串（`"welcome_message": "你好，欢迎使用"`），不在 `settings` 里；`settings` 仍只含 `defaultRobotName`。与 `Options.RobotName` 互相独立，可只提供其一或同时提供。库负责对引号、反斜杠、换行、emoji、`<>&` 等做正确的 JSON 转义，按 JSON 解析后的值与输入一致。
- 发送前先做 `strings.TrimSpace`；trim 后为空（含空串、纯空白）视为未提供，此时 begin 请求体与之前完全一致、不含 `welcome_message`。trim 后按 **Unicode 码点**计数（`utf8.RuneCountInString`，emoji 算 1 个，不是 UTF-16 码元也不是字节），必须 **少于 500**：499 个通过、500 个报 `INVALID_OPTIONS`、stage=`validate`，不发起任何请求（包括 init），错误信息不含文案。服务端规则相同，会直接报参数错误。
- 本示例只负责把文案交给服务端，不自己调用发送消息接口；`--run` 带 `--welcome-message` 时会提示注册成功后这段文案将发给创建人。

### 查询当前机器人名称：`FetchRobotName`

```go
func (c *Client) FetchRobotName(ctx context.Context, deviceCode string) (string, error)
```

- 用途：对**已完成**的注册会话，读取此刻的生效机器人名称。用户在开发者后台改名后，再次 poll 得到的 `robot_name` 会随之变化（名称实时读取），因此不要长期缓存注册时拿到的 `Credentials.RobotName`。
- 行为：只发**一次** `POST /app/registration/poll`，请求体恰为 `{"device_code": ...}`（原样发送，不 trim）；不 init、不 begin、不等待、不重试、不触发回调。只受调用者 `ctx` 与 `Config.RequestTimeout` 约束（没有会话预算）。
- `device_code` 有效期为 begin 起 7200 秒。过期后服务端返回 `status=FAIL` 或 `EXPIRED`，对应 `SESSION_EXPIRED`、stage=`poll`——这正是「已不可查询」的信号，宿主不应据此重新注册。
- 成功响应里除 `robot_name` 外还可能再次带上 `client_id`、`client_secret`、`agent_id`、`robot_code`、`unified_app_id`、`user_id`、`corp_id`、`mode` 等；库**一律丢弃**，只返回名称字符串。
- `robot_name` 的读取口径与 `Register` 一致：非空字符串原样返回（不 trim）；缺失 / `null` / 纯空白返回空串和 nil error；其他 JSON 类型报 `PROTOCOL_ERROR`、stage=`poll`。
- 错误语义（均为 `*registration.Error`，不含 device code、名称以外的响应内容或任何凭据）：
  - 空白 `deviceCode` 或 nil ctx → `INVALID_OPTIONS`，stage=`validate`，零请求；ctx 已取消 / 已超时 → `ABORTED` / `TIMEOUT`，stage=`validate`，零请求（先校验入参，再看 ctx，与 `Register` 一致）。
  - 非 2xx → `HTTP_ERROR`；`errcode != 0` → `API_ERROR`（保留可表示的 `ServerCode`）；非法 JSON、缺 `status` → `PROTOCOL_ERROR`。
  - `status=SUCCESS` → 名称；`FAIL` / `EXPIRED` → `SESSION_EXPIRED`；其他状态（`WAITING` 等中间态，说明会话其实还没完成，以及未知状态）→ `PROTOCOL_ERROR`。以上 stage 均为 `poll`。
  - 网络失败 / 响应读取失败 → `TRANSPORT_ERROR`；单请求超时（`Config.RequestTimeout` 到期）→ `REQUEST_TIMEOUT`；请求中 ctx 被取消 → `ABORTED`，ctx deadline 到期 → `TIMEOUT`。没有任何 `OUTCOME_UNKNOWN`：这是只读查询，宿主可自行决定是否再查。

### 运行期消息与卡片回调（需另行接入 Channel SDK）

`Register` 只完成扫码注册，不会启动 Stream 连接、注册回调或接收消息。宿主若还要在机器人运行期处理 IM 消息与互动卡片动作，需使用创建结果中的应用凭据，按所选 **Channel SDK** 的文档另行初始化客户端，并至少处理：

| 运行期 topic | 用途 |
| --- | --- |
| `/v1.0/im/bot/messages/get` | 接收机器人 IM 消息 |
| `/v1.0/card/instances/callback` | 接收互动卡片动作回调 |

Channel SDK 的 `OnCardAction` 订阅应对应 `/v1.0/card/instances/callback`；具体回调结构体、应答方式、重连和鉴权配置以所用 SDK 版本为准。本模块没有 `OnCardAction` 实现，也不会替宿主完成该订阅。

这里只说明这两个运行期入口，**不表示注册会自动配置 reaction、入退群、文档评论等完整事件模板**。这些能力需要相应平台配置、模板和宿主订阅，不能由 `Mode: STREAM` 或本示例推断为已经具备。

## 测试注入与局限

`Config` 提供独立的 `Transport http.RoundTripper`、`Now func() time.Time`、`Wait func(context.Context, time.Duration) error`，便于完全离线测试。假等待函数应推进假时钟；HTTP / wait 的实际 context deadline 根据剩余时长建立，不能直接使用假墙钟时间。注入依赖必须遵守 deadline / cancel，transport 自身也不得重试；若宿主注入不合作的阻塞 transport / Wait，库不另开 goroutine 强制终止它，以免产生后台悬挂或不确定的额外请求。并发调用客户端时，注入函数也须并发安全。

测试涵盖成功、全部中间态和终态、重复及回退切换、精确请求字段、STREAM / HTTPS、参数与响应校验、取消 / deadline / 总预算 / nonce TTL / device TTL、回调错误与 panic、凭据脱敏、错误信息脱敏、body 上限与关闭、重定向及所有阶段无重试。`user_id` / `corp_id` 覆盖有值、缺失、`null`、空白、非字符串类型、非 `SUCCESS` 忽略、`FetchRobotName` 丢弃及默认格式化 / JSON 脱敏。机器人名称覆盖：`settings` 恰为 JSON 字符串且解析后等于 trim 后的名称、引号 / 反斜杠 / 换行 / emoji / `<>&` 等特殊字符按 JSON 解析后的值往返、UTF-16 长度边界（64 通过、65 拒绝且零请求；32 个 emoji 通过、33 个拒绝）、空串 / 纯空白不发送、`robot_name` 缺失 / `null` / 空白 / 非字符串类型、非 `SUCCESS` 响应里的 `robot_name` 被忽略，以及命令行 `--mock --robot-name` 打印名称且不打印密钥。欢迎语覆盖：`welcome_message` 是 begin 顶层字段且 `settings` 里没有它、与 `RobotName` 同时提供互不干扰（STREAM / HTTPS）、特殊字符按 JSON 解析后的值往返、码点边界（499 个 ASCII 通过、500 个拒绝且零请求；499 个 emoji 即 998 个 UTF-16 码元通过、500 个 emoji 拒绝，证明按码点而非 UTF-16 计数）、空串 / 纯空白不发送、带欢迎语时 begin 的 `errcode != 0` 报 `API_ERROR` 且不重试。`FetchRobotName` 覆盖：恰好一次 poll 且请求体恰为 `device_code`（无 init / begin / 等待）、成功响应里的凭据不进入返回值或错误、`robot_name` 缺失 / `null` / 空白 / 非字符串、`FAIL` / `EXPIRED` → `SESSION_EXPIRED`、中间态与未知状态 → `PROTOCOL_ERROR`、空白 device code / 预取消 ctx 零请求、网络失败 / 请求超时 / 调用中取消 / 调用中 deadline 各自的错误分类且不重试、注册结果含 `DeviceCode` 且默认格式化 / JSON 序列化脱敏，以及命令行 `--mock --robot-name 灵跃 --welcome-message 你好` 输出两者（标注模拟）和改名后的名称且不含任何密钥或 device code。时间边界主要使用假时钟，真实 context 到期的最小测试使用纳秒请求预算，不实等秒级 TTL。

示例不提供自动重试、服务端取消、持久化、完整二维码 UI 或应用消息连接能力。

## 验证范围

- **离线**：自动化测试与 `--mock` 全部通过，不访问真实接口。
- **线上冒烟（2026-11-27，未扫码）**：直接调用本实现，用真实网络走通了 init、带机器人名称与欢迎语的 begin、首次 poll 返回 `WAITING`，随后取消；没有创建应用，也没有发送欢迎语。线上返回的验证链接为 HTTPS，域名 `open-dev.dingtalk.com`，带预填的 `robotName` 参数。
- **真实注册（2026-11-27，Node.js 实现，连接已有应用）**：用户扫码并选择连接一个已有应用后，状态依次为 `WAITING → SCANNED → SUCCESS`；`SUCCESS` 响应里的凭据、`mode`、各项 ID 和 `robot_name` 被正确解析，`robot_name` 是该已有机器人的生效名称而不是预填名称；注册后用 device code 查询当前名称，返回的也是这个名称。其余三种语言没有各自再做真实注册。
- **未实测**：新建应用这条路径（`CREATING`、`PUBLISHING` 等状态，以及预填名称成为新机器人的名称）、`welcome_message` 的实际发送效果、device code 过期后的真实表现、HTTPS 模式的 begin，以及请求在途时被中断的取消。
