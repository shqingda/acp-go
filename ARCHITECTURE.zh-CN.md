# acp-go 源码导读

acp-go 是 ACP v2 的 Go SDK，只负责消息、连接和会话更新的含义，不含模型、界面或存储。

```text
acp/       协议类型，客户端和智能体两侧的连接，启动智能体子进程
  └─ jsonrpc/   逐行读写 JSON，匹配请求与响应，取消和排队
state/     把会话更新累积成当前状态，依赖 acp/
internal/acpgen   读取 schema/ 里锁定的 Schema，生成 acp/*_gen.go
```

从一次 `session/prompt` 开始读。客户端用 [ClientConn.Prompt](acp/client_gen.go) 发请求，[Conn.Call](jsonrpc/conn.go) 负责匹配响应。会话进度通过独立的 `session/update` 通知送达。收到请求响应只能说明这次调用有了结果，判断回合是否结束要读会话状态。

## 连接里的两条路径

```text
调用方  Call → 登记 pending[id] → 写一行 → 等待响应、取消或断线
                                      ↑
读循环  readLoop → 解码 → 响应 ──→ deliverResponse
                       → 取消 ──→ inflight[id] 对应的 cancel
                       → 请求和普通通知 → FIFO → dispatch
                                                  ├ 通知按序执行完
                                                  └ 请求另起 goroutine
```

- **为什么先登记再写？** 对端可能马上回复。出站调用用 pending 等结果，入站请求用 inflight 存取消函数。两端可以同时使用相同的 ID。mu 保护这两张表和启动标记，writeMu 单独保护整行写入，等待响应时不持锁。
- **通知里能再发请求吗？** 能。读循环直接分发响应，不必等当前通知处理完。[队列](jsonrpc/queue.go)不限制容量，读循环不会因队列满而卡住。代价是处理速度长期落后时会积压内存。请求要等排在它之前的通知处理完才启动，之后可以与其他请求和后续通知并发。
- **请求还在排队时如何取消？** 入站请求在入队前就注册了取消函数。`$/cancel_request` 直接取消对应上下文，处理器启动时可能已经观察到取消。出站调用取消时移除 pending 并尝试通知对端，迟到的响应找不到等待者。这里的取消针对 RPC 请求，ACP 的 `session/cancel` 针对会话回合。
- **何时算关闭？** 读循环先处理非空尾行，再记录结束原因、关闭 Done 通道并关闭队列。分发器排空已有消息后取消公共上下文并解除 Wait 的阻塞。Wait 不等待每个并发请求处理器返回。主动 Close 会先取消上下文，再关闭可关闭的流。若输入流不可关闭，仍要等读取返回。

可以对照 [连接测试](jsonrpc/conn_test.go) 中的 TestCallFromNotificationHandlerDoesNotDeadlock、TestNotificationsInOrderAndBeforeLaterRequests 和 TestEOFFailsPendingCalls。

## 从通知还原会话

[Session.Apply](state/session.go) 校验会话 ID 后交给唯一入口 ApplyUpdate。同一消息 ID 的片段依次追加，整条消息按字段更新。时间线只在对象首次出现时记录位置。

以标题为例，假设当前值为「旧标题」。[Patch](acp/patch.go) 的三种输入分别是省略 title 时保留原值，传 null 时清空指针，传空字符串时保留一个指向空字符串的指针。只用一个普通指针解码会丢失前两者的区别。对应测试见 [TestToolCallPatchSemantics](state/session_test.go)。

## 生成器怎么读

从 [main.go](internal/acpgen/main.go) 校验锁定的 Schema 开始。[ordjson.go](internal/acpgen/ordjson.go) 保留对象键顺序，[schema.go](internal/acpgen/schema.go) 识别引用、字段和需要 Patch 的定义。[gen.go](internal/acpgen/gen.go) 先分析哪些定义会被联合分支吸收，再按稳定顺序输出，避免重复声明。

- [types.go](internal/acpgen/types.go) 决定字段类型、枚举和容错解码。
- [unions.go](internal/acpgen/unions.go) 处理分支判别、未知变体和可合并成同一结构的变体。
- [methods.go](internal/acpgen/methods.go) 生成双向调用和处理器接口。

改生成器后运行 `go generate ./...`，核对 `acp/*_gen.go`。纯重构要求生成文件逐字节一致。

## 关键取舍

| 决定 | 得到什么 | 代价 |
|---|---|---|
| 通知按序，请求并发 | 更新不会乱序，慢请求不挡住别人 | 处理器要自己保证并发安全 |
| 队列不设上限 | 读循环不会和处理器互相等待 | 处理长期落后时积压内存 |
| 类型由 Schema 生成 | 协议升级时不靠手抄 | 要维护生成器 |
| `Patch` 区分缺失和 `null` | 增量更新不会误清字段 | 读取比普通指针多一步 |
| 没有第三方运行时依赖 | 引入成本低 | JSON-RPC 由自己维护 |
