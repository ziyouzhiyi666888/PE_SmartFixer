package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDeepProgressTitleCoversAllPhases(t *testing.T) {
	phases := []deepPhase{
		deepPhaseStarting, deepPhaseRunning, deepPhaseDone,
		deepPhaseCancelled, deepPhaseFailed, deepPhaseTimeout,
	}
	seen := map[string]bool{}
	for _, p := range phases {
		title := deepProgressTitle(p)
		if strings.TrimSpace(title) == "" {
			t.Fatalf("phase %d 标题为空", p)
		}
		if seen[title] {
			t.Fatalf("phase %d 和其他态标题重复：%s", p, title)
		}
		seen[title] = true
	}
}

func TestDeepProgressRunningTextAnswersFourQuestions(t *testing.T) {
	st := deepRunStats{
		StartedAt:  time.Now().Add(-90 * time.Second),
		Mode:       ModeGuarded,
		ToolCalls:  7,
		WriteCalls: 2,
	}
	txt := deepProgressRunningText(st)
	musts := []string{
		"在做什么",                       // 它在干什么
		"已运行",                        // 跑了多久
		"30 分钟",                      // 上限
		"中断",                         // 能不能停
		"不会自动撤销",                     // 停了也不回滚
		modeDisplayName(ModeGuarded), // 当前档位要写出来
	}
	for _, m := range musts {
		if !strings.Contains(txt, m) {
			t.Fatalf("进行中正文缺少 %q：\n%s", m, txt)
		}
	}
}

func TestDeepProgressDoneTextSaysNoChangeWhenNothingChanged(t *testing.T) {
	st := deepRunStats{
		StartedAt:  time.Now().Add(-2 * time.Minute),
		EndedAt:    time.Now(),
		Mode:       ModeGuarded,
		ToolCalls:  5,
		WriteCalls: 0,
		StopReason: "end_turn",
	}
	txt := deepProgressDoneText(st)
	if !strings.Contains(txt, "没有做任何修改") {
		t.Fatalf("零写入时必须明说没改东西，否则用户会以为跑完=修好：\n%s", txt)
	}
	// 无论改没改，都必须说清「验收是重启一次」
	if !strings.Contains(txt, "重启") {
		t.Fatalf("已结束正文必须说明真正的验收是重启一次：\n%s", txt)
	}
}

func TestDeepProgressDoneTextWithWrites(t *testing.T) {
	st := deepRunStats{
		StartedAt:  time.Now().Add(-5 * time.Minute),
		EndedAt:    time.Now(),
		Mode:       ModeFull,
		ToolCalls:  12,
		WriteCalls: 3,
		StopReason: "end_turn",
	}
	txt := deepProgressDoneText(st)
	if strings.Contains(txt, "没有做任何修改") {
		t.Fatalf("有写入时不能说没改东西：\n%s", txt)
	}
	if !strings.Contains(txt, "3") {
		t.Fatalf("正文应包含写入次数 3：\n%s", txt)
	}
}

func TestDeepProgressFailedTextWarnsPossiblePartialChange(t *testing.T) {
	st := deepRunStats{
		StartedAt: time.Now().Add(-time.Minute),
		EndedAt:   time.Now(),
		Err:       errors.New("connection reset"),
	}
	for _, timedOut := range []bool{false, true} {
		txt := deepProgressFailedText(st, timedOut)
		if !strings.Contains(txt, "可能已经改了一些东西") {
			t.Fatalf("timedOut=%v 时必须提醒可能已改动且不回滚：\n%s", timedOut, txt)
		}
	}
	if !strings.Contains(deepProgressFailedText(st, true), "30 分钟") {
		t.Fatalf("超时态应写明 30 分钟上限")
	}
}

func TestDeepProgressCancelledTextIsCalm(t *testing.T) {
	st := deepRunStats{StartedAt: time.Now().Add(-time.Minute), EndedAt: time.Now(), Interrupted: true}
	txt := deepProgressCancelledText(st)
	if !strings.Contains(txt, "中断") {
		t.Fatalf("中断正文应含「中断」：\n%s", txt)
	}
	// 用户主动停的，不应出现失败态的强警告
	if strings.Contains(txt, "可能已经改了一些东西") {
		t.Fatalf("用户主动中断不该用失败态的警告口吻：\n%s", txt)
	}
}

func TestFormatDeepDuration(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{0, "0 秒"},
		{45 * time.Second, "45 秒"},
		{90 * time.Second, "1 分 30 秒"},
		{3 * time.Minute, "3 分钟"},
		{95 * time.Minute, "1 小时 35 分"},
	}
	for _, c := range cases {
		if got := formatDeepDuration(c.d); got != c.want {
			t.Fatalf("formatDeepDuration(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

func TestDeepStopReasonLabel(t *testing.T) {
	if got := deepStopReasonLabel("end_turn"); got == "end_turn" {
		t.Fatalf("end_turn 应翻译成中文")
	}
	if got := deepStopReasonLabel("cancelled"); got == "cancelled" {
		t.Fatalf("cancelled 应翻译成中文")
	}
	// 未知值原样返回，不编造
	if got := deepStopReasonLabel("weird_reason"); got != "weird_reason" {
		t.Fatalf("未知 stopReason 应原样返回，got %q", got)
	}
}

func TestDeepProgressClassifyPriority(t *testing.T) {
	// 中断优先级最高
	st := deepRunStats{Interrupted: true, Err: errors.New("x")}
	if got := deepProgressClassify(st, true); got != deepPhaseCancelled {
		t.Fatalf("中断应压过超时，got %d", got)
	}
	// cancelled stopReason 也算中断
	if got := deepProgressClassify(deepRunStats{StopReason: "cancelled"}, false); got != deepPhaseCancelled {
		t.Fatalf("stopReason=cancelled 应判为中断，got %d", got)
	}
	// 超时压过普通错误
	if got := deepProgressClassify(deepRunStats{Err: errors.New("x")}, true); got != deepPhaseTimeout {
		t.Fatalf("超时应压过普通错误，got %d", got)
	}
	// 有错 → 失败
	if got := deepProgressClassify(deepRunStats{Err: errors.New("x")}, false); got != deepPhaseFailed {
		t.Fatalf("有错误应判失败，got %d", got)
	}
	// 没错 → 已结束
	if got := deepProgressClassify(deepRunStats{}, false); got != deepPhaseDone {
		t.Fatalf("无错误应判已结束，got %d", got)
	}
}

func TestDeepIsWriteTool(t *testing.T) {
	reads := []string{"read", "search", "think", "fetch"}
	for _, k := range reads {
		if deepIsWriteTool(k) {
			t.Fatalf("%q 是只读，不该算写入", k)
		}
	}
	writes := []string{"edit", "delete", "move", "execute"}
	for _, k := range writes {
		if !deepIsWriteTool(k) {
			t.Fatalf("%q 会改系统，必须算写入", k)
		}
	}
	// 未知 kind 保守算写入：宁可多报也不能漏报
	if !deepIsWriteTool("some_new_kind") {
		t.Fatalf("未知 tool kind 必须保守判为写入")
	}
}

func TestDeepRunStateCountsUpdates(t *testing.T) {
	run := &deepRunState{}
	run.onUpdate(acpSessionUpdate{Kind: "message", Text: "hi"})
	run.onUpdate(acpSessionUpdate{Kind: "thought", Text: "hmm"})
	run.onUpdate(acpSessionUpdate{Kind: "tool", ToolKind: "read"})
	run.onUpdate(acpSessionUpdate{Kind: "tool", ToolKind: "edit"})
	st := run.snapshot()
	if st.Messages != 1 {
		t.Fatalf("Messages = %d, want 1", st.Messages)
	}
	if st.ToolCalls != 2 {
		t.Fatalf("ToolCalls = %d, want 2", st.ToolCalls)
	}
	if st.WriteCalls != 1 {
		t.Fatalf("WriteCalls = %d, want 1（只有 edit 算写）", st.WriteCalls)
	}
	if st.Interrupted {
		t.Fatalf("Interrupted 不该为真")
	}
}

func TestOneLineFlattens(t *testing.T) {
	got := oneLine("a\r\nb\tc")
	if strings.ContainsAny(got, "\r\n\t") {
		t.Fatalf("oneLine 应去掉换行制表符，got %q", got)
	}
}

// TestDeepBlockedNote 钉住「被权限规则拦下」的识别口径。
//
// 依据：reasonix 文档原文 "A Deny is a hard block in every mode: the tool never
// executes and the model receives a blocked result"，返回文本以 blocked: 开头。
func TestDeepBlockedNote(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"deny 命中", "blocked: this session has no interactive approver", true},
		{"大写", "Blocked: deny rule matched", true},
		{"带前导空白", "  \n blocked: x", true},
		{"普通输出", "hello", false},
		{"空串", "", false},
		{"只是提到 blocked", "the file content says blocked inside", false},
	}
	for _, c := range cases {
		got := deepBlockedNote(c.in)
		if (got != "") != c.want {
			t.Fatalf("%s: deepBlockedNote(%q) = %q, want non-empty=%v", c.name, c.in, got, c.want)
		}
	}
}

// TestDeepProgressClassifyBlocked 钉住：正常结束但被拦过一步，归到失败档，
// 这样收尾窗不会只说一句「已完成」，用户能看见「有一步没做成」。
func TestDeepProgressClassifyBlocked(t *testing.T) {
	st := deepRunStats{StopReason: "end_turn", ToolCalls: 3, WriteCalls: 1,
		LastBlockedNote: "blocked: deny rule matched"}
	if got := deepProgressClassify(st, false); got != deepPhaseFailed {
		t.Fatalf("被拦过一步应归失败档，got %v", got)
	}

	// 用户主动中断优先，仍归中断档。
	st.Interrupted = true
	if got := deepProgressClassify(st, false); got != deepPhaseCancelled {
		t.Fatalf("用户中断优先，got %v", got)
	}
}
