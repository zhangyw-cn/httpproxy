# WebSocket 抓包设计规格

**日期：** 2026-12-13  
**状态：** 待审阅  
**范围：** 解密或明文代理路径上的 WebSocket 帧抓取。HTTP/1.1 `Upgrade` 和 HTTP/2 扩展 CONNECT 共用一个解析器。消息放在流量旁边的环里。界面在详情中增加「消息」页。

## 1. 目标

一条 WebSocket 连接仍是一条流量。握手完成后，两侧的数据帧按时间收成文本或二进制消息，连接还开着时详情跟着更新。关闭帧不单独成行，连接结束时把这条流量标成已结束。

成功标准：

- HTTP/1.1 的 `101` 隧道和 HTTP/2 扩展 CONNECT（方法 `CONNECT`，`:protocol` 为 `websocket`）都拆帧。其他 HTTP/2 流仍按请求/响应转发。
- 消息是重组后的文本和二进制。分片收成一条。Ping/Pong 默认不记。
- `capture_ws_ping` 写入 `config.yaml`，默认 `false`，重启后保持。打开之后，所有连接此后的 Ping 和 Pong 都记，打开之前的不补。
- 单条载荷沿用当时的 `max_body`，超出截断并标记。`max_ws_messages` 默认 `1000`，与 `max_flows` 无关。满了丢掉最旧的，转发继续。
- 抓包关闭时，HTTPS 仍是盲隧道。明文 WebSocket 仍转发，但不写入环。

## 2. 非目标

- 不把每条消息列成流量表里的一行，不新增流量表列。
- 不记录关闭帧，不展示关闭码。
- 不改字节，不插入关闭帧，不重放。
- 不实现 `permessage-deflate` 解压。未协商扩展时，任一保留位置上即按协议错误停止这一侧的记录。协商了该扩展时，只放行数据帧上的 RSV1：消息仍以原来的 `text` 或 `binary` 入库，`payload` 是压缩后的字节，界面按十六进制显示，不尝试解压。RSV2 或 RSV3 仍是协议错误。
- 不新增命令行参数，不新增浏览器自动化测试。
- 抓包中途关掉时，不拆掉已经打开的这条连接的记录。

## 3. 架构

四块，中间用一条完整消息相连。

**帧解析器**只认 RFC 6455。一个方向一个解析器。客户端到服务器的一侧要求掩码，并解开掩码。服务器到客户端的一侧要求不带掩码。它把分片收成一条文本或二进制再交出去。Ping/Pong 只在开关打开时交出去。关闭帧通知「这一侧已关闭」，不产出消息。它不碰 HTTP、存储和界面。管道根据握手响应的 `Sec-WebSocket-Extensions` 是否包含 `permessage-deflate`，告诉解析器这条连接允许数据帧使用 RSV1。请求头里有、响应头里没有，则不允许。允许时，控制帧上的 RSV1 仍是协议错误。

**管道**有两条，都只做双向转发，并把经过的字节交给对应方向的解析器：

- HTTP/1.1：现在的 `101` 隧道。
- HTTP/2：在现有解密后的 HTTP/2 连接上识别扩展 CONNECT。其他流不变。

字节先拷到对端。解析器读的是旁边的同一份。解析和记消息不挡住转发。

**消息环**在 `internal/store`，和流量同一把锁，按流量 id 存放。序号在写入时分配，两侧共用一个从 1 开始的递增序号，滚出去也不回收。超过条数上限就丢掉最旧的。流量被清空或被 `max_flows` 淘汰时，环一起丢掉。调低条数上限时，已有的环立刻滚到新上限。

消息追加不经过按值拷贝 `Flow` 的记录队列。

**什么时候记。** 握手时这条流量已经被决定要抓，才写入环。不抓的连接只转发，HTTP/2 扩展 CONNECT 也要双向转发。抓包关掉时，HTTPS 仍是整段盲隧道，看不到里面的 HTTP/2 WebSocket。明文 WebSocket 走 HTTP/1.1 管道，但不写入环。已经决定要抓的连接，中途关掉抓包，仍记到结束。

## 4. 流量字段

`Flow` 和 `FlowSummary` 都增加 `websocket`（JSON `websocket`，省略时为假）。

- HTTP/1.1 成功进入隧道：状态码 `101`，`websocket` 为真。
- HTTP/2 成功进入隧道：方法 `CONNECT`，状态码是上游返回的 2xx，`websocket` 为真。
- 没有进入隧道：不建环。上游不能双向转发、上游拒绝，或 HTTP/2 流没能接上时，沿用失败流量，有状态码或 `error`，没有消息。

握手完成时不写 `FinishedAt`，`DurationMs` 为 0。两侧都已关闭，或任一方向的拷贝结束，才写 `FinishedAt`。`DurationMs` 从 `StartedAt` 算到这时。结束时还没拼完的分片丢掉，不入库。一侧的关闭帧不截断另一侧的记录。

第一次写入 `error` 时，以及连接结束时，推送现有的 `flow.updated` 摘要。摘要带 `websocket`，不带消息载荷。

## 5. 消息

`GET /api/flows/:id/messages?after=<seq>` 返回：

```json
{ "reset": false, "messages": [] }
```

未知 id 与 `GET /api/flows/:id` 相同，返回 404。流量存在但不是 WebSocket：200，`reset` 为假，`messages` 为空。

环是空的：`reset` 为假，`messages` 为空。环非空时，`after` 省略，或 `after` 比最旧的 `seq` 还小：`reset` 为真，`messages` 是当前整环，从旧到新。否则 `reset` 为假，只返回 `seq` 更大的消息。没有写入环的帧不分配 `seq`，包括被关掉的 Ping/Pong、关闭帧、协议错误帧，以及结束时丢掉的半条分片。

每条消息：

| 字段 | 含义 |
|---|---|
| `seq` | 整数，从 1 递增 |
| `direction` | `client`（发向服务器）或 `server`（发向客户端） |
| `opcode` | `text`、`binary`、`ping`、`pong` |
| `compressed` | 这条数据帧是否带 RSV1。只有连接协商了 `permessage-deflate` 时才会为真 |
| `size` | 拼好后的原始字节数 |
| `truncated` | 载荷是否被当时的 `max_body` 截断 |
| `time` | 这条消息拼完的时间 |
| `payload` | 截断后的字节。JSON 里是 base64，和现有 body 一样 |

组装时最多留下当时的 `max_body` 字节，多出来的只计数，把这条消息读完，然后再读下一条。空载荷也算一条，并占用序号。`size` 是截断前的长度。

实时事件沿用现有 `Event`，增加 `seq`：

```json
{ "type": "ws.message", "flow_id": "<id>", "seq": 12 }
```

不带载荷。详情正打开这条流量时，用本地最大 `seq` 作为 `after` 去补。序号对不上或 `reset` 为真时，用响应换掉本地列表。

条数上限变小并实际滚出消息时，对每条被滚过的流量再广播：

```json
{ "type": "ws.reset", "flow_id": "<id>" }
```

正打开该详情时，不带 `after` 重拉，用响应换掉本地列表。没有滚出的不广播。

## 6. 配置

设置页在「保留条数」和「正文上限」旁边增加两项。保存仍走现有的整份 `PUT /api/config`。

- `capture_ws_ping`：布尔，默认 `false`。打开后，两侧新的 Ping 和 Pong 都记，并占用条数名额。关掉之后不再记新的，已经在环里的留着。控制帧拼完时读取当时的运行时值。
- `max_ws_messages`：整数，至少 1，默认 `1000`。

写入每条消息时读取当时的 `capture_ws_ping`、`max_ws_messages` 和运行时 `max_body`（含已有的命令行覆盖）。已经写入的载荷不按新的 `max_body` 重切。

YAML 里缺这两项，或值为 null，分别读成 `false` 和 `1000`。启动不为此改写已有文件。新写出的 `config.yaml` 包含这两项。类型不对，或 `max_ws_messages` 小于 1，配置拒绝加载。内部错误为 `capture_ws_ping must be a boolean` 和 `max_ws_messages must be an integer >= 1`。HTTP 400 的文案为「记录 Ping/Pong 必须是布尔值」和「WebSocket 消息条数必须是大于等于 1 的整数」。

JSON 的配置接口和现有字段一样，要求带上这两项。没有对应的命令行参数。保存后运行时值与文件一致，并立刻用于之后的帧；条数变小时立刻滚已有的环。

界面标签为「记录 Ping/Pong」和「WebSocket 消息条数」。开关随整份配置保存。条数输入框与「保留条数」相同。

## 7. 界面

普通流量的详情仍是「标头 / 请求 / 响应」。`websocket` 为真时，后面再加一页「消息」。当前停在「消息」而选中的流量不是 WebSocket 时，回到「标头」。

握手的头仍在「标头」。「请求」和「响应」仍是升级前的正文。帧只出现在「消息」。

「消息」页上面是列表，下面是选中那条的载荷。列表从旧到新。用户已经停在底部时，新消息到来就跟着滚到底；用户往上翻时不抢滚动。每行有方向、类型、长度、时间：

- `client` 显示「发送」，`server` 显示「接收」。
- 类型显示「文本」「二进制」「Ping」「Pong」。
- 未压缩的文本用载荷第一行做预览。二进制、Ping、Pong 和 `compressed` 为真的消息只显示类型和长度。

还没有任何消息时，列表写「尚无消息」。最小 `seq` 大于 1，或这次拉取 `reset` 为真且环不是从 `seq` 1 开始时，列表顶部写「更早的消息已丢弃」。选中的 `seq` 已经不在环里时，清空选中。

连接未结束时，列表角上写「连接中」。`FinishedAt` 写入之后改为「已结束」。

打开这条详情时先不带 `after` 拉一次，用响应替换本地列表。此后只要这条仍被选中，就处理它的 `ws.message` 和 `ws.reset`，人停在其他页时也照样更新。没选中这条时不拉载荷。

选中一条之后：

- 未压缩的文本按 UTF-8 显示。「美化 / 原始」只在这时出现。文本去掉空白后以 `{` 或 `[` 开头且能解析为 JSON 时，美化会缩进。非法 UTF-8 用替换字符显示。
- 二进制、Ping、Pong，以及协商了 `permessage-deflate` 后的压缩载荷，用十六进制：每字节两位小写，字节之间一个空格，末尾不加空格。不按文本解码。
- 载荷为空时写「(空)」。
- `truncated` 为真时，用和正文相同的说法：只保存了有限预览，并写出原始大小。

复制：没有选中时按钮不可用。未压缩文本复制当前美化或原始的字符串。其余复制十六进制；空载荷复制空字符串。

流量表的「耗时」：`websocket` 为真且 `finished_at` 为空时，用 `started_at` 到现在的时间，每秒刷新。结束后用 `duration_ms`。

## 8. 错误处理

某一侧出现协议错误时，这一侧不再记新消息，当前这帧不入库，另一侧继续记。字节照常拷到对端。`error` 只保留第一次，后来的不覆盖。已经在环里的消息留着。

协议错误的文案：

| 情况 | `error` |
|---|---|
| 未协商扩展时任一保留位置上；协商了 `permessage-deflate` 时数据帧的 RSV2 或 RSV3 置上，或控制帧的 RSV1 置上 | `websocket: reserved bits set` |
| 未知 opcode | `websocket: unknown opcode` |
| 控制帧被分片，或载荷超过 125 字节 | `websocket: bad control frame` |
| 客户端到服务器的帧没有掩码 | `websocket: client frame is not masked` |
| 服务器到客户端的帧带了掩码 | `websocket: server frame is masked` |
| Continuation 对不上当前消息 | `websocket: unexpected continuation` |

`compressed` 为假的文本帧不是合法 UTF-8 时，帧边界仍然有效，两侧都继续记。这条仍以 `text` 入库。第一次错误的文案是 `invalid UTF-8 in text frame`。压缩载荷不检查 UTF-8，也不因此写 `error`。

关闭帧不入库。读写失败时，若还没有 `error`，写入这次的错误文本。正常结束不写错误。单条超过 `max_body` 只截断并标 `truncated`，不写 `error`。

上游在 HTTP/1.1 升级后不能双向转发时，仍使用现有文案 `websocket upgrade: upstream body is not duplex`，不建环。

## 9. 测试

沿用 Go 测试和前端单元测试。

帧解析器不碰网络。覆盖掩码、分片、空载荷、关闭帧不产出消息、结束时丢掉未拼完的分片、Ping/Pong 开关、`max_body` 截断后仍能读下一条、上表里的协议错误只停这一侧、非法 UTF-8 仍以 `text` 入库。允许 RSV1 时，压缩数据帧以原 opcode 入库且 `compressed` 为真，之后还能读下一条。未允许时 RSV1 停止这一侧。

HTTP/1.1 在现有隧道测试上加：抓包开启时消息进环，对端字节与发出的一致；抓包关闭时只转发。握手完成时 `FinishedAt` 为空，连接结束后才写上。不能双向转发时没有环。

HTTP/2 单独测扩展 CONNECT 的双向原样转发和入环。普通 HTTP/2 请求不进解析器。上游拒绝时不建环。不抓的扩展 CONNECT 仍双向转发。

环和配置：超过条数丢掉最旧的，序号不回收；调低上限立刻滚；清空或淘汰流量时环一起没。旧 YAML 缺这两项时用默认值，且不改写文件。JSON 缺任一项则拒绝。`max_ws_messages` 小于 1 拒绝。

接口：`after` 只返回更大的序号；`after` 落在环外时 `reset` 为真并带上整环。`ws.message` 只有 `flow_id` 和 `seq`。上限调低并滚出时有 `ws.reset`。第一次 `error` 不被后来的盖掉。

界面：WebSocket 流量有「消息」页，普通流量没有；从「消息」切到普通流量会回到「标头」。文本走美化/原始，二进制和 Ping/Pong 走十六进制。需要时出现「更早的消息已丢弃」。设置里两项的默认值、缺项和拒绝文案与上面一致。

## 10. 文档

README 的 WebSocket 限制改成：两种隧道都会拆帧；Ping/Pong 由 `capture_ws_ping` 决定；消息条数由 `max_ws_messages` 限制。内存一节加上最坏情况：在现有每条流量最多三份 `max_body` 之外，全部 WebSocket 消息最多再占 `max_flows × max_ws_messages × max_body`。默认配置示例写入两个新字段。
