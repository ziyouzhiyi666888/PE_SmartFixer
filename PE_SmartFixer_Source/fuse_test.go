package main

import (
	"strings"
	"testing"
	"time"
)

// fixTime 是一个固定的"现在"，避免测试依赖真实时钟。
var fuseNow = time.Date(2026, 11, 1, 12, 0, 0, 0, time.Local)

// fmtTime 用与生产代码一致的时间格式造时间戳。
func fuseTimeStr(t time.Time) string { return t.Format("2006-01-02 15:04:05") }

// TestDecideFuseOrderAgentBeforeHuman 是两级判定最核心的断言：
// 两个计数器都到 3 时，必须判成全锁，不能被常规诊断的锁先截住。
func TestDecideFuseOrderAgentBeforeHuman(t *testing.T) {
	mem := FixMemory{
		LastRepairTime: fuseTimeStr(fuseNow.Add(-1 * time.Hour)),
		DiagnoseCount:  3,
		AgentCount:     3,
	}
	if got := decideFuse(mem, fuseNow); got != fuseLockAll {
		t.Fatalf("两个计数器都满 3，应判全锁，实际=%v", got)
	}
}

// TestDecideFuseLevels 覆盖四个级别的判定路径。
func TestDecideFuseLevels(t *testing.T) {
	inWindow := fuseTimeStr(fuseNow.Add(-2 * time.Hour))
	cases := []struct {
		name string
		mem  FixMemory
		want fuseLevel
	}{
		{"空文件", FixMemory{}, fuseClean},
		{"超出 24 小时", FixMemory{LastRepairTime: fuseTimeStr(fuseNow.Add(-25 * time.Hour)), DiagnoseCount: 9, AgentCount: 9}, fuseClean},
		{"时间戳坏掉", FixMemory{LastRepairTime: "不是时间", DiagnoseCount: 9}, fuseClean},
		{"窗口内但零次", FixMemory{LastRepairTime: inWindow}, fuseOpen},
		{"常规 2 次", FixMemory{LastRepairTime: inWindow, DiagnoseCount: 2}, fuseOpen},
		{"常规 3 次", FixMemory{LastRepairTime: inWindow, DiagnoseCount: 3}, fuseLockHuman},
		{"深度 1 次", FixMemory{LastRepairTime: inWindow, AgentCount: 1}, fuseOpen},
		{"深度 3 次", FixMemory{LastRepairTime: inWindow, AgentCount: 3}, fuseLockAll},
		{"深度 3 次常规 0 次", FixMemory{LastRepairTime: inWindow, AgentCount: 3, DiagnoseCount: 0}, fuseLockAll},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := decideFuse(c.mem, fuseNow); got != c.want {
				t.Fatalf("decideFuse=%v，期望 %v", got, c.want)
			}
		})
	}
}

// TestDecideFuse24HourBoundary 确认 24 小时是"严格大于"才清零。
func TestDecideFuse24HourBoundary(t *testing.T) {
	exactly := fuseTimeStr(fuseNow.Add(-24 * time.Hour))
	mem := FixMemory{LastRepairTime: exactly, DiagnoseCount: 3}
	if got := decideFuse(mem, fuseNow); got != fuseLockHuman {
		t.Fatalf("正好 24 小时不应清零，应仍锁定，实际=%v", got)
	}
	justOver := fuseTimeStr(fuseNow.Add(-24*time.Hour - time.Second))
	mem2 := FixMemory{LastRepairTime: justOver, DiagnoseCount: 3}
	if got := decideFuse(mem2, fuseNow); got != fuseClean {
		t.Fatalf("超过 24 小时 1 秒应清零，实际=%v", got)
	}
}

// TestFuseButtonVisibility 把"哪种状态哪个按钮能用"钉死，
// 这是用户最直接能看到的行为，不能靠人工点界面才发现错。
// 注意 fuseClean（病历文件被删/超 24h）走的是"完全放行"分支，
// 程序在 applyFuseLevel 里对它调用的是 btnImgEnabled/btnStartEnabled 的 fuseOpen 语义，
// 所以这里断言的是"和 fuseOpen 等价"而不是"全灰"。
func TestFuseButtonVisibility(t *testing.T) {
	cases := []struct {
		level            fuseLevel
		img, start, deep bool
		export           bool
	}{
		{fuseOpen, true, true, true, false},
		{fuseLockHuman, false, false, true, false},
		{fuseLockAll, false, false, false, true},
		{fuseClean, true, true, true, false},
	}
	for _, c := range cases {
		t.Run(c.level.String(), func(t *testing.T) {
			// fuseClean 在程序里先被转成"全新"再摆按钮，这里等价看待
			l := c.level
			if l == fuseClean {
				l = fuseOpen
			}
			if got := btnImgEnabled(l); got != c.img {
				t.Errorf("选择截图=%v，期望 %v", got, c.img)
			}
			if got := btnStartEnabled(l); got != c.start {
				t.Errorf("开始诊断=%v，期望 %v", got, c.start)
			}
			if got := btnDeepEnabled(l); got != c.deep {
				t.Errorf("深度修复=%v，期望 %v", got, c.deep)
			}
			if got := btnExportVisible(l); got != c.export {
				t.Errorf("导出报告=%v，期望 %v", got, c.export)
			}
		})
	}
}

// TestFuseCleanIsNotLocked 锁死一个易错点：fuseClean 不是"锁死"，
// 它是"病历作废、当第一次"，任何把 fuseClean 当锁死的改法都会让用户永远修不了。
func TestFuseCleanIsNotLocked(t *testing.T) {
	if btnDeepEnabled(fuseClean) != btnDeepEnabled(fuseOpen) {
		t.Fatal("fuseClean 必须和 fuseOpen 一样放行，否则超 24 小时后用户会被永久锁死")
	}
	if btnExportVisible(fuseClean) {
		t.Fatal("fuseClean 不该显示导出报告按钮")
	}
}

// TestFuseOpenHasNoBanner 全新机器不该有任何警告条。
func TestFuseOpenHasNoBanner(t *testing.T) {
	mem := FixMemory{LastRepairTime: fuseTimeStr(fuseNow)}
	if got := fuseBannerText(fuseOpen, mem); got != "" {
		t.Fatalf("全新状态不该有横幅，实际=%q", got)
	}
}

// TestFuseBannerOnOpenWithHistory 常规诊断失败过但没到 3 次时，
// 要给"上一轮已回滚"的提示，否则用户会以为没修过。
func TestFuseBannerOnOpenWithHistory(t *testing.T) {
	mem := FixMemory{
		LastRepairTime: fuseTimeStr(fuseNow),
		DiagnoseCount:  1,
		LastAction:     "REG|iaStorV",
		LastActor:      ActorHuman,
	}
	got := fuseBannerText(fuseOpen, mem)
	if !strings.Contains(got, "回滚") {
		t.Fatalf("应包含回滚提示，实际=%q", got)
	}
	if !strings.Contains(got, "iaStorV") {
		t.Fatalf("应点名上次动作，实际=%q", got)
	}
}

// TestFuseLockHumanBanner 常规诊断锁定时，横幅不能说"全锁"，
// 还要提示还有深度修复这条路。
func TestFuseLockHumanBanner(t *testing.T) {
	mem := FixMemory{
		LastRepairTime: fuseTimeStr(fuseNow),
		DiagnoseCount:  3,
		LastAction:     "REG|iaStorV",
		LastActor:      ActorHuman,
	}
	got := fuseBannerText(fuseLockHuman, mem)
	if !strings.Contains(got, "深度修复") {
		t.Fatalf("应提示还剩深度修复，实际=%q", got)
	}
	if strings.Contains(got, "导出诊断报告") {
		t.Fatalf("还没全锁不该提导出报告，实际=%q", got)
	}
}

// TestFuseLockAllBanner 全锁时必须指向导出报告这个唯一出口。
func TestFuseLockAllBanner(t *testing.T) {
	mem := FixMemory{
		LastRepairTime: fuseTimeStr(fuseNow),
		DiagnoseCount:  3,
		AgentCount:     3,
	}
	got := fuseBannerText(fuseLockAll, mem)
	if !strings.Contains(got, "导出诊断报告") {
		t.Fatalf("全锁必须指引导出报告，实际=%q", got)
	}
	if !strings.Contains(got, "3") {
		t.Fatalf("应带次数统计，实际=%q", got)
	}
}

// TestLastActionLineOnlyForAgent 只有智能体动的手才值得在横幅里点名：
// 人是自己点的按钮，他不需要在重启后再被提醒一遍。
func TestLastActionLineOnlyForAgent(t *testing.T) {
	agent := FixMemory{LastAction: "REG|iaStorV", LastActor: ActorAgent}
	if got := lastActionLine(agent); !strings.Contains(got, "iaStorV") {
		t.Fatalf("智能体的动作应被点名，实际=%q", got)
	}
	human := FixMemory{LastAction: "REG|iaStorV", LastActor: ActorHuman}
	if got := lastActionLine(human); got != "" {
		t.Fatalf("人的动作不该点名，实际=%q", got)
	}
	old := FixMemory{LastAction: "REG|iaStorV"} // 老文件没有 LastActor
	if got := lastActionLine(old); got != "" {
		t.Fatalf("未知来源不该点名，实际=%q", got)
	}
}

// TestFuseHistoryTextIsHonest 病历只保留最后一次动作，
// 历史文本必须自己说清楚这件事，否则用户会当成完整流水。
func TestFuseHistoryTextIsHonest(t *testing.T) {
	mem := FixMemory{
		DiagnoseCount: 2,
		AgentCount:    1,
		LastAction:    "FILE|iaStorAV.sys|Windows\\System32\\drivers",
		LastActor:     ActorAgent,
	}
	got := fuseHistoryText(mem)
	if !strings.Contains(got, "2") || !strings.Contains(got, "1") {
		t.Fatalf("应包含两个计数，实际=%q", got)
	}
	if !strings.Contains(got, "只保留") {
		t.Fatalf("必须声明只保留最后一次动作，实际=%q", got)
	}
}

// TestFuseReasonTextNonEmpty 三种非正常状态都必须给出可读原因。
func TestFuseReasonTextNonEmpty(t *testing.T) {
	mem := FixMemory{DiagnoseCount: 3, AgentCount: 3}
	for _, l := range []fuseLevel{fuseLockHuman, fuseLockAll} {
		if got := fuseReasonText(l, mem); strings.TrimSpace(got) == "" {
			t.Fatalf("%v 的原因文案不能为空", l)
		}
	}
}

// TestMergeAgentRoundAndHumanRound 确认两个计数器互不干扰，
// 且 last_actor 能跟着翻转——否则"是谁修的"就分不清了。
func TestMergeAgentRoundAndHumanRound(t *testing.T) {
	mem := FixMemory{DiagnoseCount: 1, LastAction: "REG|a"}
	afterHuman := mergeFixMemory(mem, "REG|a", fuseNow)
	if afterHuman.LastActor != ActorHuman {
		t.Fatalf("人手修后 last_actor 应为 human，实际=%q", afterHuman.LastActor)
	}
	if afterHuman.AgentCount != 0 {
		t.Fatalf("人手修不该增加 agent_count，实际=%d", afterHuman.AgentCount)
	}
	afterAgent := mergeAgentRound(afterHuman, fuseNow)
	if afterAgent.AgentCount != 1 {
		t.Fatalf("agent_count 应加 1，实际=%d", afterAgent.AgentCount)
	}
	if afterAgent.DiagnoseCount != afterHuman.DiagnoseCount {
		t.Fatalf("深度修复不该改动 diagnose_count：%d -> %d", afterHuman.DiagnoseCount, afterAgent.DiagnoseCount)
	}
	if afterAgent.LastActor != ActorAgent {
		t.Fatalf("深度修复后 last_actor 应为 agent，实际=%q", afterAgent.LastActor)
	}
	if afterAgent.AgentLastTime == "" {
		t.Fatal("agent_last_time 应被写入")
	}
}

// TestAgentRoundKeepsLastAction 深度修复不改 last_action（那个字段归写入动作系统用），
// 但必须能沿用上一轮的值，否则锁定横幅会变成空话。
func TestAgentRoundKeepsLastAction(t *testing.T) {
	mem := FixMemory{DiagnoseCount: 2, LastAction: "REG|iaStorV"}
	got := mergeAgentRound(mem, fuseNow)
	if got.LastAction != "REG|iaStorV" {
		t.Fatalf("last_action 不该被 agent 轮清掉，实际=%q", got.LastAction)
	}
}

// TestFuseLevelString 保证日志/报告里出现的是可读名字而不是数字。
func TestFuseLevelString(t *testing.T) {
	seen := map[string]bool{}
	for _, l := range []fuseLevel{fuseOpen, fuseLockHuman, fuseLockAll, fuseClean} {
		s := l.String()
		if s == "" {
			t.Fatalf("%d 没有名字", int(l))
		}
		if seen[s] {
			t.Fatalf("名字重复：%s", s)
		}
		seen[s] = true
	}
}
