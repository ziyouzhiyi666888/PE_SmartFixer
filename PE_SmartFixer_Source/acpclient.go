package main

// ACP（Agent Client Protocol）客户端协议层 —— v1.2 第 6 步。
//
// 依据 `_rx_src/internal/frontend/acp` 的真实实现，不靠猜：
//   - 传输：stdin/stdout 上的 **NDJSON**（一行一个 JSON 对象），不是 Content-Length 分帧
//     （server.go:135 `bufio.NewReaderSize(c.r, 64<<10)` + `readLine`）
//   - 入口：`reasonix acp [--model X] [--permission-mode M]`（cli/acp.go:38 acpCommand）
//   - 握手：initialize{protocolVersion:1} → session/new{cwd} → session/prompt{sessionId,prompt}
//     （protocol.go:24 `ProtocolVersion = 1`；service.go:100-105 注册）
//   - 审批：agent **反向**发 `session/request_permission` 请求，客户端必须回
//     {"outcome":{"outcome":"selected","optionId":...}} 或 {"outcome":{"outcome":"cancelled"}}
//     （protocol.go:762-790）
//   - 取消：客户端发 `session/cancel` 通知（service.go:125 HandleNotify）
//
// 本文件不碰任何 Win32 API，纯 io + encoding/json，便于单测。
// 真正的弹窗在 acpui_windows.go，通过 onPermission 回调注入。

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// acpProtocolVersion 是 ACP v1 的协议版本号（protocol.go:24）。
const acpProtocolVersion = 1

// acpMaxFrameBytes 是单帧上限。reasonix 侧上限见 server.go maxMessageBytes，
// 这里给同样的量级；工具返回的大结果（含图片 base64）可能到几 MB。
const acpMaxFrameBytes = 32 << 20

// ---------- JSON-RPC 帧 ----------

// acpFrame 是线上的一行 JSON。
// 用「method 是否为空」区分响应，用「有没有 id」区分请求与通知，
// 与 server.go:97-105 的 inbound 判定一致。
type acpFrame struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *acpRPCError     `json:"error,omitempty"`
}

// acpRPCError 是 JSON-RPC 2.0 的错误体（protocol.go:26-30 的错误码子集）。
type acpRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *acpRPCError) Error() string {
	if e == nil {
		return "acp: nil error"
	}
	if len(e.Data) > 0 && string(e.Data) != "null" {
		return fmt.Sprintf("acp 错误 %d: %s (%s)", e.Code, e.Message, string(e.Data))
	}
	return fmt.Sprintf("acp 错误 %d: %s", e.Code, e.Message)
}

// acpFrameKind 区分三种入站帧。
type acpFrameKind int

const (
	acpFrameResponse     acpFrameKind = iota // 有 id、无 method：对我们请求的回答
	acpFrameRequest                          // 有 id、有 method：agent 反过来求我们（审批就走这条）
	acpFrameNotification                     // 无 id、有 method：单向通知
)

// classifyACPFrame 判定入站帧类型。
// 判定顺序不能反：响应可能带 result/error 而没有 method；
// 请求与通知的唯一区别就是有没有 id。
func classifyACPFrame(f *acpFrame) acpFrameKind {
	if strings.TrimSpace(f.Method) == "" {
		return acpFrameResponse
	}
	if f.ID != nil && len(*f.ID) > 0 && string(*f.ID) != "null" {
		return acpFrameRequest
	}
	return acpFrameNotification
}

// acpCallResult 是 request 的返回：要么 result，要么 err。
type acpCallResult struct {
	Result json.RawMessage
	Err    error
}

// ---------- 审批相关类型（protocol.go:745-790） ----------

// acpPermissionOption 是 agent 给出的一个选项。
type acpPermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // allow_once / allow_always / reject_once / reject_always
}

// acpPermissionToolCall 描述待批准的那次工具调用。
type acpPermissionToolCall struct {
	ToolCallID string          `json:"toolCallId"`
	Name       string          `json:"name,omitempty"`
	Title      string          `json:"title,omitempty"`
	Kind       string          `json:"kind,omitempty"`
	Status     string          `json:"status,omitempty"`
	RawInput   json.RawMessage `json:"rawInput,omitempty"`
}

// acpPermissionParams 是 session/request_permission 的 params。
type acpPermissionParams struct {
	SessionID string                `json:"sessionId"`
	ToolCall  acpPermissionToolCall `json:"toolCall"`
	Options   []acpPermissionOption `json:"options"`
}

// acpPermissionOutcome 是客户端的选择结果。
type acpPermissionOutcome struct {
	// OptionID 为空表示用户取消（回 outcome=cancelled）
	OptionID string
}

// acpPermissionResult 是回给 agent 的 result 外壳。
type acpPermissionResult struct {
	Outcome struct {
		Outcome  string `json:"outcome"`
		OptionID string `json:"optionId,omitempty"`
	} `json:"outcome"`
}

// ---------- 会话更新（protocol.go:574 起） ----------

// acpSessionUpdate 是把 session/update 通知归一化后的结构。
// 原协议是 tagged union，这里只抽 PE 场景真正要显示的三类：
// 助手正文、思考过程、工具调用状态。其余（可用命令、配置项、plan）直接忽略。
type acpSessionUpdate struct {
	Kind     string // "message" | "thought" | "tool" | "other"
	Text     string // message/thought 的正文，或 tool 的标题
	ToolKind string // tool 的 ACP kind：read/edit/delete/move/search/execute/think/fetch/other
}

// acpContentBlock 是消息片段的内容块（protocol.go ContentBlock）。
type acpContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// decodeACPSessionUpdate 解析一条 session/update。
// 解析失败不报错：协议允许客户端忽略不认识的变体（reasonix 侧也是这么容错的）。
func decodeACPSessionUpdate(raw json.RawMessage) (acpSessionUpdate, bool) {
	var env struct {
		SessionUpdate string          `json:"sessionUpdate"`
		Content       json.RawMessage `json:"content"`
		Title         string          `json:"title,omitempty"`
		Kind          string          `json:"kind,omitempty"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return acpSessionUpdate{}, false
	}
	switch env.SessionUpdate {
	case "agent_message_chunk", "agent_thought_chunk":
		var blk acpContentBlock
		if err := json.Unmarshal(env.Content, &blk); err != nil {
			return acpSessionUpdate{Kind: "other"}, false
		}
		kind := "message"
		if env.SessionUpdate == "agent_thought_chunk" {
			kind = "thought"
		}
		return acpSessionUpdate{Kind: kind, Text: blk.Text}, true
	case "tool_call", "tool_call_update":
		return acpSessionUpdate{Kind: "tool", Text: env.Title, ToolKind: env.Kind}, true
	}
	return acpSessionUpdate{Kind: "other"}, false
}

// ---------- 客户端 ----------

// acpClient 是 ACP 客户端。零值不可用，用 newACPClient 构造。
//
// 并发模型：
//   - 一个读循环 goroutine 独占 in，按 id 分派响应、按 method 分派请求/通知
//   - 调用方可以从任意 goroutine 并发调 Request（writeMu 串行化写）
//   - 回调（onPermission/onUpdate/onNotice）在读循环里同步执行，
//     所以 onPermission 阻塞（弹窗等用户点）期间读循环是停的 —— 这正是我们要的模态语义，
//     但 onPermission 里绝不能再发 Request（会自己等自己）。
type acpClient struct {
	in  io.Reader
	out io.Writer

	writeMu sync.Mutex
	idMu    sync.Mutex
	nextID  int64

	mu      sync.Mutex
	pending map[int64]chan acpCallResult

	// 读循环回调，可在 start 之前赋值
	onPermission func(acpPermissionParams) acpPermissionOutcome
	onUpdate     func(acpSessionUpdate)
	onNotice     func(kind, text string)

	closeOnce sync.Once
	done      chan struct{}
	errMu     sync.Mutex
	readErr   error
}

// newACPClient 用一对读写流构造客户端（生产环境传 cmd.StdinPipe/StdoutPipe）。
func newACPClient(in io.Reader, out io.Writer) *acpClient {
	return &acpClient{
		in:      in,
		out:     out,
		pending: make(map[int64]chan acpCallResult),
		done:    make(chan struct{}),
	}
}

// Start 启动读循环，返回后调用方才能发请求。
func (c *acpClient) Start() {
	go c.readLoop()
}

// Done 在读循环退出（stdout 关闭 / 读错误）后关闭。
func (c *acpClient) Done() <-chan struct{} { return c.done }

// Err 返回读循环的终止原因，正常关闭时为 nil。
func (c *acpClient) Err() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	return c.readErr
}

// Close 关闭客户端：唤醒所有等待中的请求并让读循环退出。
// 不负责关底层进程，进程由调用方（launch 层）管理。
func (c *acpClient) Close() {
	c.closeOnce.Do(func() {
		c.failPending(errors.New("acp: 客户端已关闭"))
	})
}

func (c *acpClient) setReadErr(err error) {
	c.errMu.Lock()
	if c.readErr == nil {
		c.readErr = err
	}
	c.errMu.Unlock()
}

func (c *acpClient) failPending(err error) {
	c.mu.Lock()
	pending := c.pending
	c.pending = make(map[int64]chan acpCallResult)
	c.mu.Unlock()
	for _, ch := range pending {
		select {
		case ch <- acpCallResult{Err: err}:
		default:
		}
	}
}

// readLoop 逐行读 NDJSON 并分派。
// 用 bufio.Reader 而不是 Scanner：Scanner 有 64KiB 单 token 上限，
// 大段工具结果会被截断报 ErrTooLong。
func (c *acpClient) readLoop() {
	defer close(c.done)
	br := bufio.NewReaderSize(c.in, 64<<10)
	for {
		line, err := readACPLine(br)
		if len(line) > 0 {
			c.dispatchLine(line)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				c.setReadErr(err)
			}
			c.failPending(errors.New("acp: 连接已断开"))
			return
		}
	}
}

// readACPLine 读一行（去掉尾部换行），超长则报错。
func readACPLine(br *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := br.ReadSlice('\n')
		buf = append(buf, chunk...)
		if len(buf) > acpMaxFrameBytes {
			return nil, fmt.Errorf("acp: 单条消息超过 %d 字节上限", acpMaxFrameBytes)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		// 去掉 \n 与可能的 \r（Windows 管道不会加 \r，但防御一下）
		buf = trimLineEnding(buf)
		if len(bytesTrimSpace(buf)) == 0 {
			// 空行：不是帧，继续读下一行
			if err != nil {
				return nil, err
			}
			buf = buf[:0]
			continue
		}
		return buf, err
	}
}

func trimLineEnding(b []byte) []byte {
	if n := len(b); n > 0 && b[n-1] == '\n' {
		b = b[:n-1]
	}
	if n := len(b); n > 0 && b[n-1] == '\r' {
		b = b[:n-1]
	}
	return b
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

// dispatchLine 解析一行并分派；解析失败只上报不中断（协议容错）。
func (c *acpClient) dispatchLine(line []byte) {
	var f acpFrame
	if err := json.Unmarshal(line, &f); err != nil {
		c.notice("parse", "收到无法解析的 ACP 帧: "+err.Error())
		return
	}
	switch classifyACPFrame(&f) {
	case acpFrameResponse:
		c.handleResponse(&f)
	case acpFrameRequest:
		c.handleRequest(&f)
	case acpFrameNotification:
		c.handleNotification(&f)
	}
}

func (c *acpClient) handleResponse(f *acpFrame) {
	id, ok := acpFrameIDInt(f.ID)
	if !ok {
		c.notice("protocol", "响应帧的 id 不是整数，已忽略")
		return
	}
	c.mu.Lock()
	ch, found := c.pending[id]
	if found {
		delete(c.pending, id)
	}
	c.mu.Unlock()
	if !found {
		// 迟到的响应（请求已超时/取消）：丢弃，不算错误
		return
	}
	if f.Error != nil {
		ch <- acpCallResult{Err: f.Error}
		return
	}
	ch <- acpCallResult{Result: f.Result}
}

// handleRequest 处理 agent 反向发来的请求。
// 目前 ACP v1 里 agent → client 的请求只有 session/request_permission，
// 以及客户端声明 fs/terminal 能力后才会出现的 fs/*、terminal/*。
// 我们只声明「无能力」，所以只会收到审批请求；其余一律回 MethodNotFound，
// 让 agent 走本地兜底（clientio.go:22-25 的 ok=false 语义）。
func (c *acpClient) handleRequest(f *acpFrame) {
	switch f.Method {
	case "session/request_permission":
		var p acpPermissionParams
		if err := json.Unmarshal(f.Params, &p); err != nil {
			c.replyError(f.ID, -32602, "审批请求参数无法解析: "+err.Error())
			return
		}
		var out acpPermissionOutcome
		if c.onPermission != nil {
			out = c.onPermission(p)
		}
		res := acpPermissionResult{}
		if strings.TrimSpace(out.OptionID) == "" {
			res.Outcome.Outcome = "cancelled"
		} else {
			res.Outcome.Outcome = "selected"
			res.Outcome.OptionID = out.OptionID
		}
		c.replyResult(f.ID, res)
	default:
		c.replyError(f.ID, -32601, "客户端未实现该方法: "+f.Method)
	}
}

func (c *acpClient) handleNotification(f *acpFrame) {
	switch f.Method {
	case "session/update":
		var p struct {
			SessionID string          `json:"sessionId"`
			Update    json.RawMessage `json:"update"`
		}
		if err := json.Unmarshal(f.Params, &p); err != nil {
			return
		}
		if u, ok := decodeACPSessionUpdate(p.Update); ok && c.onUpdate != nil {
			c.onUpdate(u)
		}
	}
}

func (c *acpClient) notice(kind, text string) {
	if c.onNotice != nil {
		c.onNotice(kind, text)
	}
}

// ---------- 发送 ----------

// Request 发一个 JSON-RPC 请求并等响应。
// ctx 取消时不再等待（但对端仍可能稍后回，那条响应会被 handleResponse 丢弃）。
func (c *acpClient) Request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.allocID()
	ch := make(chan acpCallResult, 1)
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()

	frame := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		frame["params"] = params
	}
	if err := c.writeFrame(frame); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}

	select {
	case res := <-ch:
		return res.Result, res.Err
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, ctx.Err()
	}
}

// Notify 发一个单向通知（无 id、不等响应）。
func (c *acpClient) Notify(method string, params any) error {
	frame := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		frame["params"] = params
	}
	return c.writeFrame(frame)
}

func (c *acpClient) replyResult(id *json.RawMessage, result any) {
	raw, err := json.Marshal(result)
	if err != nil {
		c.replyError(id, -32603, "结果无法编码: "+err.Error())
		return
	}
	_ = c.writeFrame(map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(*id),
		"result":  json.RawMessage(raw),
	})
}

func (c *acpClient) replyError(id *json.RawMessage, code int, msg string) {
	_ = c.writeFrame(map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(*id),
		"error":   map[string]any{"code": code, "message": msg},
	})
}

// writeFrame 写一行 JSON。
//
// 必须用 Encoder 而不是 Marshal+Write：Encoder 会正确处理内嵌 RawMessage，
// 且我们关掉 HTML 转义，与 reasonix 侧（server.go:113 SetEscapeHTML(false)）对齐。
func (c *acpClient) writeFrame(frame any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	enc := json.NewEncoder(c.out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(frame); err != nil {
		return fmt.Errorf("acp: 写帧失败: %w", err)
	}
	return nil
}

func (c *acpClient) allocID() int64 {
	c.idMu.Lock()
	defer c.idMu.Unlock()
	c.nextID++
	return c.nextID
}

// acpFrameIDInt 把 id 解析成 int64。ACP 用数字 id；字符串 id 也容许（转成数字）。
func acpFrameIDInt(raw *json.RawMessage) (int64, bool) {
	if raw == nil || len(*raw) == 0 {
		return 0, false
	}
	var n int64
	if err := json.Unmarshal(*raw, &n); err == nil {
		return n, true
	}
	var s string
	if err := json.Unmarshal(*raw, &s); err == nil {
		var parsed int64
		if _, err := fmt.Sscanf(s, "%d", &parsed); err == nil {
			return parsed, true
		}
	}
	return 0, false
}

// ---------- 会话流程 ----------

// acpClientInfo 是我们声明的客户端身份。
func acpClientInfo() map[string]any {
	// 版本号只是给对方日志看的，不参与任何协议判定；
	// 主程序里没有统一的版本常量，这里写死一个语义化标签即可。
	return map[string]any{"name": "PE_SmartFixer", "version": "1.3"}
}

// clientCapabilities 声明「我什么能力都没有」。
//
// 这是刻意的：clientio.go:22-25 里 hasAny() 为 false 时，reasonix 完全不走
// fs/*、terminal/* 反向代理，所有文件与命令都在 reasonix 自己进程里跑。
// PE 里我们不想让 agent 反过来读我们的内存态，也不需要它的「未保存缓冲区」语义。
func clientCapabilities() map[string]any {
	return map[string]any{
		"fs": map[string]any{"readTextFile": false, "writeTextFile": false},
	}
}

// Initialize 完成握手，返回 agent 声明的能力（可能为空）。
func (c *acpClient) Initialize(ctx context.Context) (json.RawMessage, error) {
	return c.Request(ctx, "initialize", map[string]any{
		"protocolVersion":    acpProtocolVersion,
		"clientInfo":         acpClientInfo(),
		"clientCapabilities": clientCapabilities(),
	})
}

// NewSession 开一个会话，返回 sessionId。
func (c *acpClient) NewSession(ctx context.Context, cwd string) (string, error) {
	raw, err := c.Request(ctx, "session/new", map[string]any{"cwd": cwd})
	if err != nil {
		return "", err
	}
	var res struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", fmt.Errorf("acp: session/new 返回无法解析: %w", err)
	}
	if strings.TrimSpace(res.SessionID) == "" {
		return "", errors.New("acp: session/new 没有返回 sessionId")
	}
	// 会话一建好就把 tool_approval 的初始值记下来：
	// 这是 reasonix 的默认档位，也是后面 SetConfigOption 有没有真正改掉它的对照。
	if cur, ok := acpConfigOptionValue(raw, "tool_approval"); ok {
		acpDiag("session/new 初始 tool_approval=%s", cur)
	} else {
		acpDiag("session/new 响应里没有 tool_approval，原始响应：%s", string(raw))
	}
	return res.SessionID, nil
}

// SetConfigOption 改会话级配置。权限档位就是靠它设的——configId 传
// "tool_approval"，取值 ask / auto / yolo（v2.37.0 实测；见 acpToolApproval 注释）。
//
// 为什么不用启动参数：v2.37.0 的 `reasonix acp` 子命令根本没有
// --permission-mode 这个 flag（传了会被忽略，不报错也不生效）。
// _rx_src（2.51.0）里有，说明该版本与手上的 exe 不一致，不能照源码推。
func (c *acpClient) SetConfigOption(ctx context.Context, sessionID, configID, value string) error {
	raw, err := c.Request(ctx, "session/set_config_option", map[string]any{
		"sessionId": sessionID,
		"configId":  configID,
		"value":     value,
	})
	if err != nil {
		acpDiag("set_config_option 失败 configId=%s value=%s err=%v", configID, value, err)
		return err
	}
	// 对端成功时返回 {"configOptions":[...]}。这里必须读回并核对：
	// 只确认“没报错”是不够的——如果 reasonix 静默忽略了这个值，
	// 我们仍会以为档位设对了，用户看到的却是“完全模式还是要授权”。
	if cur, ok := acpConfigOptionValue(raw, configID); ok {
		acpDiag("set_config_option 回读 configId=%s 请求值=%s 实际值=%s", configID, value, cur)
		if cur != "" && cur != value {
			return fmt.Errorf("权限档位没有生效：请求 %s=%s，reasonix 回读为 %s\n原始响应：%s",
				configID, value, cur, string(raw))
		}
	} else {
		acpDiag("set_config_option 响应里没有 %s 的回读值，原始响应：%s", configID, string(raw))
	}
	return nil
}

// acpConfigOptionValue 从 set_config_option / session/new 的响应里
// 取出某个配置项的 currentValue。
//
// 响应形如 {"configOptions":[{"id":"tool_approval","currentValue":"yolo",...}]}。
// 返回 ("", false) 表示响应里根本没提到这一项——那本身就是可疑信号。
func acpConfigOptionValue(raw json.RawMessage, configID string) (string, bool) {
	var res struct {
		ConfigOptions []struct {
			ID           string `json:"id"`
			CurrentValue string `json:"currentValue"`
		} `json:"configOptions"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", false
	}
	for _, o := range res.ConfigOptions {
		if o.ID == configID {
			return o.CurrentValue, true
		}
	}
	return "", false
}

// acpDiag 把诊断信息追加到 exe 同级目录的 acp_diag.log。
//
// 为什么落文件而不是只写界面：深度修复出问题时用户手上只有一张界面截图，
// 而 ACP 会话的握手细节（session/new 回了什么、档位有没有真的生效）
// 只存在于内存里，事后无从查证。这个日志就是为了让“下次出错能查”。
//
// 写不进去不影响主流程——诊断日志失败不该让功能跟着失败。
func acpDiag(format string, args ...any) {
	line := time.Now().Format("2006-01-02 15:04:05.000") + " " + fmt.Sprintf(format, args...) + "\n"
	exe, err := os.Executable()
	if err != nil {
		return
	}
	p := filepath.Join(filepath.Dir(exe), "acp_diag.log")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line)
}

// Prompt 发一轮用户输入，阻塞直到这一轮结束（stopReason）。
// 若本轮期间有审批请求，会在读循环里同步回调 onPermission。
//
// v1.10：新增 images 参数。每张图按 ACP 正式协议发成 image 内容块
// （type/mimeType/data），对端会存进会话附件目录——这是让深度修复
// 真的"看见"蓝屏截图的唯一通路，光给路径它读不到（文件在其范围外）。
func (c *acpClient) Prompt(ctx context.Context, sessionID, text string, images []acpImageBlock) (string, error) {
	blocks := make([]map[string]any, 0, len(images)+1)
	blocks = append(blocks, map[string]any{"type": "text", "text": text})
	for _, img := range images {
		if strings.TrimSpace(img.Data) == "" {
			continue
		}
		blocks = append(blocks, map[string]any{
			"type":     "image",
			"mimeType": img.MimeType,
			"data":     img.Data,
		})
	}
	raw, err := c.Request(ctx, "session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    blocks,
	})
	if err != nil {
		return "", err
	}
	var res struct {
		StopReason string `json:"stopReason"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", fmt.Errorf("acp: session/prompt 返回无法解析: %w", err)
	}
	return res.StopReason, nil
}

// Cancel 请求取消当前这一轮（通知，不等响应）。
func (c *acpClient) Cancel(sessionID string) error {
	return c.Notify("session/cancel", map[string]any{"sessionId": sessionID})
}
