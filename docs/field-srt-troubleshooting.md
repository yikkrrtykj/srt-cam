# SRT-CAM 现场排障手册

制作端报告画面卡顿时，先记下**哪一路、哪一刻、制作端实际选中了什么**。在工作台用同一时段查看 **SRT Input → Relay → SRT Output**，最后同 Encoder / Decoder 的时间线和设备日志交叉确认。SRT-CAM 能指出 VPS 观测到异常的方向。具体 ISP、路由节点、编解码或 SDI 设备的根因需要另一端或现场网络证据。

## 1. 指标怎么读

| 工作台指标 | 数据来源与变化 | 何时关注以及如何核验 |
| --- | --- | --- |
| Stream State、Input / Output Bitrate、Video Frame Rate | 当前 socket 状态、方向速率和 VPS 估算媒体帧率。SRT 会话可以已连接但处于无媒体状态。 | 对照计划开播时间、Encoder 输出码率和 Decoder 实收。只有接收端能证实远端解码帧率和实际画面。 |
| Source / Destination Address | VPS 所见 SRT 对端。NAT、不同 ISP 出口或重连都可能改变地址。 | 对齐会话角色、端口及路由。Bonding 按 Path 核验成员，地址本身不能证实制作端已切换。 |
| Received / Sent Packets 与 Bytes | 本机 SRT 协议方向计数增量。计数受码率、包大小、重传及统计有效性影响。字节显示采用 1 KB = 1,000 B。 | 对照同方向吞吐和同长度时窗。应用消息、SRT 包、TS 包三者不可互作分母。 |
| Lost Packets | Input 检测缺失，Output 显示本机发送侧丢失统计。有重传恢复时也可能增长。 | 看 Skipped / Dropped 是否同步增加，再看 RTT、缓冲及 Decoder 实际画面。 |
| Retransmitted Packets (RX) / Resent Packets | Input 收到重传，Output 本机发送重传。仅在同一口径、同一实例和完整可比分母下显示百分比。 | 重传上升提示链路恢复工作增加。直接用 Lost 减 Retrans 得不到媒体恢复率。 |
| Skipped / Dropped Packets / Late Packets | Skipped 为本机接收方向 SRT 最终弃包，Dropped 为本机发送方向弃包，Late 为接收侧迟到统计。 | Skipped 或 Dropped 与卡顿同时出现时优先定位该传输段。Late 单独增加还需验证最终弃包和画面。 |
| RTT / Latency | RTT 是当前一段会话往返时间，Latency 是单连接协商缓冲延迟。Makito 统计中也按该段连接显示。 | 将 RTT 变化和重传、弃包放在同一时间线上。Latency 是恢复预算的一部分，不等同端到端延迟，也无固定比例保证。 |
| Receive Buffer / Send Buffer | libsrt 按毫秒度量各方向的缓冲。接收缓冲受缺失和递交节奏影响，发送缓冲受待确认数据影响。 | Input 看 RTT 上升、有效接收缓冲变化和 Skipped；Output 看发送缓冲持续堆积、Resent 和 Dropped。单点快照没有持续性的证据。 |
| Link Bandwidth / Max Bandwidth | 当前链路带宽估计与 SRT 发送上限。Makito 的 Path Max Bandwidth 和 Max Bandwidth 也应分别读。 | 对照实际码率、可用链路容量和跨流量。上限不能当成实际可用 ISP 带宽。 |
| Reconnections | 观察到的真实重连增量，首次连接另计。 | 若与画面中断对齐，核对发端、VPS 与收端谁先失连及何时恢复。 |
| Relay Received Messages / Forwarded (Local) / Send Errors | 应用层看到的入站消息、本机发送接口接受和失败。比率分母包括期初积压。 | 对齐症状发生时刻和输入输出速率。本机提交成功以后仍需核对远端 Decoder。 |
| Waiting / Connected / Unknown-state / Unclassified Drops | 队列满时的实际连接状态分类。旧遥测可保留总量而缺少分类。 | Waiting 常见于先推后拉流。Connected 需要看 VPS 和下游两段。状态未知时不要根据现在的连接来回填。 |
| Reconnect Flush / Shutdown Drops / Pending | 重连清旧数据、停止丢弃和期末排队加在途。 | 独立看时间线。Diagnostics 给出期初、期末、消息和字节守恒。Accounting Mismatch 需要检查实例变化和实际采样边界。 |
| Queue Level / Peak Queue / Forwarding P99 | 当前应用队列、启动以来峰值、当前滚动窗口内 VPS 转发延迟分位。 | 队列和 P99 同增时对照 Queue Wait、SRT Send、CPU、UDP 及下游 Send Buffer。历史区间的峰值和启动以来峰值不能混读。 |
| TS Packets / Continuity / Sync / Transport Errors | VPS 输入或本机发送方向的 TS 解析。Continuity 是 CC，Sync 是 TS 格式同步，Transport 是 TEI。 | 先比较哪个观测点先出现错误。CC 可能原先就存在，也可能由丢包造成，不能单独断言 Encoder 故障。 |
| Active PIDs / TS Lock | 当前识别到的 PID 及 TS 格式识别状态。 | 结合配置与媒体存在性，PID 数并非轨道数，Lock 也不代表视频已解码。看不到有效 TS 时不能认定零错误。 |
| Bonding Group / Member Path | Native SRT 组级唯一媒体与各物理路径独立观测。Makito Path Redundancy 的路径名称可类比，计数实现以各端为准。 | 同看组丢弃和组速率。单成员异常时仍可能由另一路保护，成员速率之和不是逻辑码率。 |
| VPS CPU / Memory / UDP Errors / Socket Buffer | 管理侧主机采样及引擎 socket 容量。请求与生效容量不同，部分限制可能在操作系统。 | 判断是否多个通道同刻受影响。结合 SRT 缓冲、主机接口/队列和调度数据。仅一个 CPU 或 UDP 计数不能确认根因。 |
| Partial Data / N/A | 样本缺失、旧版本不支持、数据过期、混合口径或分母不明。 | 先看可核验覆盖边界和实例，保留实际已观测的错误。N/A 与有效观测为零不同。 |

字段、单位、分母和 Makito 差异见 [统计字段映射](haivision-statistics-mapping.md)。

## 2. 现场顺序

1. 记录制作端开始卡顿及恢复时间，身份包括信号组、线路、被选中的 Decoder、画面和音频表现。设备时钟使用统一时区或 UTC。
2. 看 SRT Input 的码率、RTT、Receive Buffer、Lost、Retransmitted (RX) 与 Skipped。断连与已连接无媒体要分开。
3. 看 Relay 的 Send Errors、Connected Drops、Waiting Drops、Queue Level 和 Forwarding P99。确认峰值对应的范围。
4. 看 SRT Output 的 RTT、Send Buffer、Resent 与 Dropped。只有 VPS 本机发送正常时，仍需下一步确认 Decoder。
5. 并排比较 Input / Output TS Errors。出现错误的位置和时间有助于缩小范围。TS Lock 只是格式识别。
6. 在 Diagnostics 检查主机 CPU、UDP 收发、Socket Buffer、Queue Wait 与 SRT Send。对齐其他通道的同一时刻。
7. 从 Makito Encoder 拉输出统计，从 Decoder 拉收流和解码统计，再对照制作端输出。观察实际主备切换与音视频连续性。
8. 在现场防火墙、交换机、ISP 出口和授权拨测中沿实际路径找证据。检查接口错误、队列、QoS、路由切换、单路径和现场时钟一致性。

## 3. 案例

以下数值均为演示。比较的时段和条件应来自实际事件，数值也不构成告警阈值。

| 场景与指标 | 观察顺序与疑似段落 | 下一步和结论边界 |
| --- | --- | --- |
| 1. Input Lost 由 0 增至 110，RX Retrans 增加，Skipped 为 0，制作画面正常 | Input Lost → Retrans → Skipped → Decoder；入口发生丢失与恢复活动 | 核对 RTT 和恢复窗口。两种计数相近不能作为恢复包数。 |
| 2. Input RTT 由 80 到 170 ms，Receive Buffer 下降，Skipped 增 7 | Input RTT → Buffer → Skipped → TS；入口有最终弃包 | 比较 Encoder 同时刻统计、ISP 出口和国际路径。不能由 VPS 单侧确定哪家 ISP。 |
| 3. 双侧均 10 Mb/s，Output Dropped 增 22 | Output Dropped → Send Buffer → Decoder；发送侧有弃包 | 看接收端晚包、实际帧和网络。平均码率正常不能抹掉错误，也无法换算丢帧数。 |
| 4. Input 稳定，Relay 队列从 20 到 390 / 512 | Queue Level → Queue Wait → P99 → Send Buffer；本机有积压 | 查看下游压力、CPU 和 UDP。水位高本身不能判定 VPS 配置不足。 |
| 5. Connected Drops 增 18，Output RTT 和 Send Buffer 随后一直高位 | Output 缓冲与 RTT → Relay Queue → Decoder；下游压力可能反映到本机队列 | 比对下游接口和接收端。它只证实有关联，不证实某个国际路由故障。 |
| 6. 多路 P99 同时从 0.2 到 11 ms，主机 CPU 和 UDP 接收错误同刻升高 | Diagnostics 主机 → 多路 Queue Wait → Input/Output；疑似 VPS 资源或调度 | 对照 CPU steal、服务活动、网卡与 socket。不要以单一 CPU 值决定升级。 |
| 7. Encoder 输入异常，VPS 会话仍 Connected，Input 码率为 0 | Encoder 输入/输出 → Input Bitrate → Source Address；疑似上游停止输出 | 查 SDI 输入、节目配置和预期停播。VPS 无法从连接态知道源设备发生何种故障。 |
| 8. Input CC 先增 12，Output 同时段增 12 | Input TS → Input Skipped → Encoder 输出；异常在 VPS 入站时已存在 | 复核发端 TS 和入口丢失。CC 单独不能辨别编码器与传输。 |
| 9. VPS 发送正常、Output 无弃包，制作画面卡顿 | Decoder 接收和解码 → 实际输出 → 接收端 LAN；VPS 未在可观测点定位到原因 | 查 Decoder、SDI、制作系统和接收路径。本机成功提交不能宣布端到端正常。 |
| 10. Bonding Path 1 Lost 增 40，Group Drops 0，逻辑码率稳定 | Member → Group → 落地节目；物理路径异常 | 检查该路径接口和 ISP，确认组仍有保护能力。未观测到实际切换时不把备路状态当成制作端选路。 |
| 11. Waiting Drops 增 3,625，第一次拉流后 Connected Drops 为 0 | Relay 分类 → 首次连接时间 → Output；等待拉流阶段队列丢弃 | 对齐推流和拉流启动顺序。不能把累计 Waiting 归为正常在播后的丢包。 |
| 12. 选定窗口有 20 秒缺测，已观察到 Input CC 增 3 | Partial Data → 覆盖 → 已知 CC；Input 存在已知错误 | 查实例、采集和另一端记录。缺测区间没有证据，既不能确认为正常也不能定位确定根因。 |

## 4. 现场速查

| 现象 | 优先看哪些指标 | 怀疑段落 | 进一步确认方法 |
| --- | --- | --- | --- |
| 入口码率骤降或归零 | Input State、Bitrate、Skipped | Encoder / SRT Input | 查编码输出、源端交换机和实际 ISP 出口。 |
| 卡顿与最终弃包同刻增加 | Input Skipped、Output Dropped、两侧 TS Errors | 对应 SRT 方向 | 对齐发端或收端统计与制作输出。 |
| 播放掉帧同时本机队列上涨 | Connected Drops、Queue Wait、SRT Send、Send Buffer、P99 | Relay 或下游回压 | 查 VPS CPU/UDP 与接收端会话，确认哪项先变化。 |
| 正常推流、从未拉流 | Listening、Waiting Drops、首次会话 | 接收端尚未加入 | 核对拉流计划、调用方向与端口。 |
| 组正常单成员异常 | Member State、RTT、Group Drops、Group Bitrate | 单个物理路径 | 分路径核验，检查实际制作端选路。 |
| 本机数据正常而画面卡 | Output、Decoder 接收/解码、制作端输出 | VPS 之后仍有未观测段 | 同时采集 Decoder 和制作端画面，检查接收侧。 |
| 监控告警与画面不一致 | Stats Age、Instance、Observed Coverage | 统计链路或口径 | 标记证据缺口，核对同一时段，避免用最新画面倒推历史。 |

现场仍按 [Makito X4 / Field Validation](https://github.com/yikkrrtykj/srt-cam/issues/37) 记录硬件与公网证据。以上示例不替代实机验收。

## 多段证据与历史时间

- 新采样分别记录 Input、Output 和 Relay 的证据。两段 RTT 同时达到配置关注线、最终弃包为零时，两侧都提示关注。同一时段的 Relay I/O 异常也可单独出现。RTT 只描述测量结果，4×RTT 只作为入站延迟配置的经验参考。核对收发两端统计和实际画面，再确认发生异常的路径。
- 历史面板区分采样观测、旧故障码和事件表。区间累计计数与异常观测时刻分开。聚合显示实际首末观测时间，期间可能有恢复或缺测。同一时段当前通流与过去中断可以同时成立。
- 历史记录区分计划停播、引擎未运行、首次等待、此前已建连接断开、已连接无媒体和遥测缺失。旧数据有时只保留优先故障及经防抖的事件，单个旧故障码无法恢复未记录的第二方向，也无法证明等待或断开。结合当时事件、设备及接收端记录。
- Observed Coverage 显示真实采样边界；Boundary Offset 表示差值位于本地配置的采样步长内，完整窗口仍不判健康。单侧数据不足、长缺口或取数失败时只按已观测数据判断。工作台和 Diagnostics 均标明读取失败及上次成功范围。趋势图留空缺测点，保留已确认的空载码率零值。

## 5. 测试 VPS 升级窗口

待 Owner 确认界面和合并提交后，在 RackNerd 独立测试窗口仅重建 `srt-camd`。前端随 `deploy/Dockerfile.camd` 构建并嵌入 Go 二进制。媒体引擎仍为 `srt-engine/4.0.2`，十个引擎容器可继续使用现有镜像。用 Git 记录批准提交的完整 SHA，用本机 Docker 镜像 ID 核验实际运行版本。产品/前端 `V4.0.4` 与引擎版本分别读取。

1. 检查剩余磁盘、现有控制面镜像 ID、启动参数、挂载、当前十路引擎镜像与实例 ID。
2. 从批准 SHA 建独立工作树，使用 `docker build -f deploy/Dockerfile.camd -t srt-camd:workbench-<short-sha> .` 预构建。保留原 V4.0.3 控制面镜像及现有配置/数据挂载。
3. 复用原控制面网络、启动参数和挂载，仅替换控制面镜像。确认健康接口、登录、一个 SSE 连接、同组历史范围切换和实时方向状态。检查十个引擎的镜像、实例 ID 与实际软件收流。
4. 如需回退，在同一测试窗口用原 V4.0.3 控制面镜像和同一配置、SQLite 数据重启控制面，复查健康及收流。候选沿用 V4.0.3 历史存储格式。
