package main

// ACP 协议层单测（v1.2 第 6 步）。
//
// 不启动 reasonix、不碰 Win32：用一个内存里的假 agent（io.Pipe 对）扮演对端，
// 覆盖「帧分类 / NDJSON 读取 / 请求-响应配对 / 反向审批 / 通知分派」这几条
// 一旦写错就会静默死锁的路径。

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

// acpTestTimeout 防止任何一条路径卡死把整个测试挂住。
func acpTestTimeout(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// fakeAgent 扮演 reasonix 一侧：写帧给客户端、读客户端写出来的帧。
type fakeAgent struct {
	inR  *io.PipeReader // 客户端从这里读
	inW  *io.PipeWriter // 假 agent 往这里写
	outR *io.PipeReader // 假 agent 从这里读客户端输出
	outW *io.PipeWriter // 客户端往这里写
}

func newFakeAgent() *fakeAgent {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	return &fakeAgent{inR: inR, inW: inW, outR: outR, outW: outW}
}

func (f *fakeAgent) client() *acpClient {
	return newACPClient(f.inR, f.outW)
}

// send 写一行 JSON 给客户端。
func (f *fakeAgent) send(t *testing.T, obj map[string]any) {
	t.Helper()
	raw, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := f.inW.Write(append(raw, '\n')); err != nil {
		t.Fatalf("write to client: %v", err)
	}
}

// recv 读客户端写出的一行 JSON。
func (f *fakeAgent) recv(t *testing.T) map[string]any {
	t.Helper()
	br := bufio.NewReader(f.outR)
	line, err := br.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		t.Fatalf("read from client: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(line, &out); err != nil {
		t.Fatalf("客户端写出非法 JSON: %q (%v)", string(line), err)
	}
	return out
}

// ---------- 帧分类 ----------

func TestClassifyACPFrame(t *testing.T) {
	idRaw := json.RawMessage(`1`)
	cases := []struct {
		name  string
		frame acpFrame
		want  acpFrameKind
	}{
		{"响应（有 id 无 method）", acpFrame{ID: &idRaw, Result: json.RawMessage(`{}`)}, acpFrameResponse},
		{"请求（有 id 有 method）", acpFrame{ID: &idRaw, Method: "session/request_permission"}, acpFrameRequest},
		{"通知（无 id 有 method）", acpFrame{Method: "session/update"}, acpFrameNotification},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := classifyACPFrame(&c.frame); got != c.want {
				t.Fatalf("classify = %v, want %v", got, c.want)
			}
		})
	}
}

func TestACPCallErrorString(t *testing.T) {
	e := &acpRPCError{Code: -32601, Message: "method not found"}
	if !strings.Contains(e.Error(), "-32601") || !strings.Contains(e.Error(), "method not found") {
		t.Fatalf("错误文案丢了关键信息: %s", e.Error())
	}
}

// ---------- NDJSON 读取 ----------

func TestReadACPLineHandlesCRLFAndBlankLines(t *testing.T) {
	src := "{\"a\":1}\r\n\r\n{\"b\":2}\n"
	br := bufio.NewReader(strings.NewReader(src))

	first, err := readACPLine(br)
	if err != nil {
		t.Fatalf("第一行读取失败: %v", err)
	}
	if string(first) != `{"a":1}` {
		t.Fatalf("第一行 = %q，CRLF 没剥干净", string(first))
	}

	second, err := readACPLine(br)
	if err != nil {
		t.Fatalf("第二行（跳过空行后）读取失败: %v", err)
	}
	if string(second) != `{"b":2}` {
		t.Fatalf("第二行 = %q", string(second))
	}
}

func TestReadACPLineRejectsOversize(t *testing.T) {
	huge := strings.Repeat("x", acpMaxFrameBytes+16)
	br := bufio.NewReaderSize(strings.NewReader(huge+"\n"), 1024)
	if _, err := readACPLine(br); err == nil {
		t.Fatal("超长帧没有被拒绝")
	}
}

// ---------- 请求 / 响应配对 ----------

func TestACPRequestResponseRoundTrip(t *testing.T) {
	ctx := acpTestTimeout(t)
	fa := newFakeAgent()
	c := fa.client()
	c.Start()
	defer c.Close()

	go func() {
		req := fa.recv(t)
		if req["method"] != "initialize" {
			t.Errorf("收到的 method = %v", req["method"])
		}
		if req["jsonrpc"] != "2.0" {
			t.Errorf("jsonrpc = %v", req["jsonrpc"])
		}
		fa.send(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      req["id"],
			"result":  map[string]any{"protocolVersion": 1},
		})
	}()

	res, err := c.Initialize(ctx)
	if err != nil {
		t.Fatalf("initialize 失败: %v", err)
	}
	if !strings.Contains(string(res), "protocolVersion") {
		t.Fatalf("result = %s", string(res))
	}
}

func TestACPRequestSurfacesRPCError(t *testing.T) {
	ctx := acpTestTimeout(t)
	fa := newFakeAgent()
	c := fa.client()
	c.Start()
	defer c.Close()

	go func() {
		req := fa.recv(t)
		fa.send(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      req["id"],
			"error":   map[string]any{"code": -32601, "message": "boom"},
		})
	}()

	_, err := c.Initialize(ctx)
	if err == nil {
		t.Fatal("RPC 错误没有冒出来")
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Fatalf("错误信息丢失: %v", err)
	}
}

// ---------- 反向审批（第 6 步的核心） ----------

func TestACPPermissionRequestIsAnswered(t *testing.T) {
	fa := newFakeAgent()
	c := fa.client()

	var gotParams acpPermissionParams
	c.onPermission = func(p acpPermissionParams) acpPermissionOutcome {
		gotParams = p
		return acpPermissionOutcome{OptionID: "opt-reject"}
	}
	c.Start()
	defer c.Close()

	fa.send(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      77,
		"method":  "session/request_permission",
		"params": map[string]any{
			"sessionId": "s1",
			"toolCall": map[string]any{
				"toolCallId": "tc1",
				"name":       "shell",
				"kind":       "execute",
				"title":      "reg delete HKLM\\X",
				"rawInput":   map[string]any{"command": "reg delete HKLM\\X /f"},
			},
			"options": []map[string]any{
				{"optionId": "opt-allow", "name": "Allow", "kind": "allow_once"},
				{"optionId": "opt-reject", "name": "Reject", "kind": "reject_once"},
			},
		},
	})

	reply := fa.recv(t)
	if reply["id"] == nil {
		t.Fatalf("回包没带 id: %v", reply)
	}
	outcome, ok := reply["result"].(map[string]any)["outcome"].(map[string]any)
	if !ok {
		t.Fatalf("回包结构不对: %v", reply)
	}
	if outcome["outcome"] != "selected" || outcome["optionId"] != "opt-reject" {
		t.Fatalf("回包 = %v，期望 selected/opt-reject", outcome)
	}
	if gotParams.ToolCall.ToolCallID != "tc1" {
		t.Fatalf("回调收到的 toolCallId = %q", gotParams.ToolCall.ToolCallID)
	}
	if len(gotParams.Options) != 2 {
		t.Fatalf("回调收到 %d 个选项", len(gotParams.Options))
	}
}

func TestACPPermissionCancelledWhenNoOption(t *testing.T) {
	fa := newFakeAgent()
	c := fa.client()
	c.onPermission = func(acpPermissionParams) acpPermissionOutcome {
		return acpPermissionOutcome{} // 用户点了取消
	}
	c.Start()
	defer c.Close()

	fa.send(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      9,
		"method":  "session/request_permission",
		"params":  map[string]any{"sessionId": "s1", "options": []any{}},
	})

	reply := fa.recv(t)
	outcome := reply["result"].(map[string]any)["outcome"].(map[string]any)
	if outcome["outcome"] != "cancelled" {
		t.Fatalf("取消没回 cancelled: %v", outcome)
	}
	if _, has := outcome["optionId"]; has {
		t.Fatal("cancelled 不该带 optionId")
	}
}

func TestACPUnknownRequestGetsMethodNotFound(t *testing.T) {
	fa := newFakeAgent()
	c := fa.client()
	c.Start()
	defer c.Close()

	fa.send(t, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "fs/read_text_file",
		"params": map[string]any{"path": "x"},
	})

	reply := fa.recv(t)
	errObj, ok := reply["error"].(map[string]any)
	if !ok {
		t.Fatalf("未知方法应回 error: %v", reply)
	}
	if int(errObj["code"].(float64)) != -32601 {
		t.Fatalf("错误码 = %v，期望 -32601", errObj["code"])
	}
}

// ---------- 通知 ----------

func TestACPSessionUpdateDispatched(t *testing.T) {
	fa := newFakeAgent()
	c := fa.client()
	updates := make(chan acpSessionUpdate, 4)
	c.onUpdate = func(u acpSessionUpdate) { updates <- u }
	c.Start()
	defer c.Close()

	fa.send(t, map[string]any{
		"jsonrpc": "2.0", "method": "session/update",
		"params": map[string]any{
			"sessionId": "s1",
			"update": map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content":       map[string]any{"type": "text", "text": "正在检查引导分区"},
			},
		},
	})

	select {
	case u := <-updates:
		if u.Kind != "message" || u.Text != "正在检查引导分区" {
			t.Fatalf("解出的更新 = %+v", u)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("通知没有派发到 onUpdate")
	}
}

func TestDecodeSessionUpdateVariants(t *testing.T) {
	cases := []struct {
		raw      string
		wantKind string
		wantOK   bool
	}{
		{`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}`, "message", true},
		{`{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"想"}}`, "thought", true},
		{`{"sessionUpdate":"tool_call","title":"reg delete"}`, "tool", true},
		{`{"sessionUpdate":"plan","entries":[]}`, "other", false},
	}
	for _, c := range cases {
		got, ok := decodeACPSessionUpdate(json.RawMessage(c.raw))
		if ok != c.wantOK || (ok && got.Kind != c.wantKind) {
			t.Fatalf("%s → %+v ok=%v，期望 kind=%s ok=%v", c.raw, got, ok, c.wantKind, c.wantOK)
		}
	}
}

// ---------- 断连处理 ----------

func TestACPDisconnectFailsPendingRequest(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	fa := newFakeAgent()
	c := fa.client()
	c.Start()

	go func() {
		fa.recv(t)     // 读走请求，不回包
		fa.inW.Close() // 对端断开
	}()

	_, err := c.Initialize(ctx)
	if err == nil {
		t.Fatal("对端断开后请求应失败，而不是一直等")
	}
}

// ---------- 审批逻辑（acppermission.go） ----------

func TestSortPermissionOptionsPutsRejectFirst(t *testing.T) {
	opts := []acpPermissionOption{
		{OptionID: "a", Kind: "allow_always"},
		{OptionID: "b", Kind: "allow_once"},
		{OptionID: "c", Kind: "reject_once"},
		{OptionID: "d", Kind: "reject_always"},
	}
	sorted := sortPermissionOptions(opts)
	if sorted[0].Kind != "reject_always" && sorted[0].Kind != "reject_once" {
		t.Fatalf("第一个选项不是拒绝类: %+v", sorted[0])
	}
	if sorted[len(sorted)-1].Kind != "allow_always" {
		t.Fatalf("最后一个不是最危险的 allow_always: %+v", sorted[len(sorted)-1])
	}
	// 原切片不能被改
	if opts[0].OptionID != "a" {
		t.Fatal("sortPermissionOptions 改动了入参")
	}
}

func TestPickDefaultOptionIsSafest(t *testing.T) {
	opts := []acpPermissionOption{
		{OptionID: "x", Kind: "allow_once"},
		{OptionID: "y", Kind: "reject_once"},
	}
	if got := pickDefaultOption(opts); got != "y" {
		t.Fatalf("默认选项 = %q，期望拒绝项 y", got)
	}
	if got := pickDefaultOption(nil); got != "" {
		t.Fatalf("空选项表应返回空串，得到 %q", got)
	}
}

func TestAcpOptionLabelCoversAllFourKinds(t *testing.T) {
	for _, k := range []string{"allow_once", "allow_always", "reject_once", "reject_always"} {
		if acpOptionLabel(k) == "" {
			t.Fatalf("kind %q 没有中文标签", k)
		}
	}
	if acpOptionLabel("mystery") != "" {
		t.Fatal("未知 kind 不该编造标签")
	}
}

func TestAcpPermissionBodyShowsRawInputVerbatim(t *testing.T) {
	p := acpPermissionParams{
		ToolCall: acpPermissionToolCall{
			Name:     "shell",
			Kind:     "execute",
			Title:    "执行命令",
			RawInput: json.RawMessage(`{"command":"reg delete HKLM\\SOFTWARE\\X /f"}`),
		},
		Options: []acpPermissionOption{{OptionID: "a", Kind: "allow_once"}},
	}
	body := acpPermissionBody(p)
	if !strings.Contains(body, "reg delete") {
		t.Fatalf("正文没有原样展示命令:\n%s", body)
	}
	if !strings.Contains(body, "执行命令") {
		t.Fatal("正文没有工具类别说明")
	}
	if !strings.Contains(body, "拒绝") {
		t.Fatal("正文没有提示默认是拒绝")
	}
}

func TestDescribeChosenOption(t *testing.T) {
	opts := []acpPermissionOption{{OptionID: "a", Kind: "allow_once"}}
	if got := describeChosenOption(acpPermissionOutcome{}, opts); !strings.Contains(got, "拒绝") {
		t.Fatalf("取消的文案 = %q", got)
	}
	got := describeChosenOption(acpPermissionOutcome{OptionID: "a"}, opts)
	if !strings.Contains(got, "允许这一次") {
		t.Fatalf("放行的文案 = %q", got)
	}
}

func TestPrettyRawInputFallsBackOnInvalidJSON(t *testing.T) {
	got := prettyRawInput(json.RawMessage(`not json`))
	if got != "not json" {
		t.Fatalf("非法 JSON 应原样返回，得到 %q", got)
	}
}

func TestTruncateRunesKeepsChineseIntact(t *testing.T) {
	s := strings.Repeat("蓝", 10)
	got := truncateRunes(s, 5)
	if len([]rune(got)) != 5 {
		t.Fatalf("截断后 rune 数 = %d，期望 5（不能切半个中文）", len([]rune(got)))
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("截断后应有省略号: %q", got)
	}
}

// TestACPWriteFrameIsNDJSON 确认写出去的是「一行一个 JSON」，不是数组也不是分帧。
func TestACPWriteFrameIsNDJSON(t *testing.T) {
	var buf bytes.Buffer
	c := newACPClient(nil, &buf)
	if err := c.Notify("session/cancel", map[string]any{"sessionId": "s1"}); err != nil {
		t.Fatalf("notify 失败: %v", err)
	}
	out := buf.String()
	if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
		t.Fatalf("输出不是单行 NDJSON: %q", out)
	}
	var f acpFrame
	if err := json.Unmarshal([]byte(strings.TrimSuffix(out, "\n")), &f); err != nil {
		t.Fatalf("输出无法解析: %v", err)
	}
	if f.Method != "session/cancel" {
		t.Fatalf("method = %q", f.Method)
	}
	if f.ID != nil {
		t.Fatal("通知不该带 id")
	}
}
