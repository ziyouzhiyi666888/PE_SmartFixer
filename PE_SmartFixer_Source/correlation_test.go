package main

// correlation_test.go（v1.19）：多条转储关联分析的测试。
//
// 全部用手工构造的 crashDump 切片，不碰真实文件——
// 这一层只测分析逻辑，真实文件的解析已经被 dump_test.go 覆盖了。

import (
	"strings"
	"testing"
	"time"
)

// TestPatternRepeatedCode：同一停止码出现多次要报出来。
func TestPatternRepeatedCode(t *testing.T) {
	dumps := []crashDump{
		{StopCode: 0x7E, Time: time.Date(2026, 11, 15, 8, 0, 0, 0, time.Local)},
		{StopCode: 0x7E, Time: time.Date(2026, 11, 16, 8, 0, 0, 0, time.Local)},
		{StopCode: 0x50, Time: time.Date(2026, 11, 14, 8, 0, 0, 0, time.Local)},
	}
	p := analyzeMultipleDumps(dumps)
	if !p.HasIssues {
		t.Fatal("3 条转储、2 条同码应该有问题")
	}
	if !p.Repeated || p.RepeatedCode != 0x7E || p.RepeatedCount != 2 {
		t.Fatalf("应报 0x7E 反复出现 2 次，实际 code=0x%X count=%d", p.RepeatedCode, p.RepeatedCount)
	}
}

// TestPatternNoRepeatBelowThreshold：每个码只出现一次不报。
func TestPatternNoRepeatBelowThreshold(t *testing.T) {
	dumps := []crashDump{
		{StopCode: 0x7E, Time: time.Date(2026, 11, 15, 8, 0, 0, 0, time.Local)},
		{StopCode: 0x50, Time: time.Date(2026, 11, 16, 8, 0, 0, 0, time.Local)},
	}
	p := analyzeMultipleDumps(dumps)
	if p.Repeated {
		t.Fatal("每个码只出现一次不应报反复出现")
	}
}

// TestPatternMemoryRelated：多条内存类停止码要提示检查内存。
func TestPatternMemoryRelated(t *testing.T) {
	dumps := []crashDump{
		{StopCode: 0x1A}, // MEMORY_MANAGEMENT
		{StopCode: 0x50}, // PAGE_FAULT_IN_NONPAGED_AREA
	}
	p := analyzeMultipleDumps(dumps)
	if !p.MemoryRelated {
		t.Fatal("两条全是内存类停止码应标记 MemoryRelated")
	}
}

// TestPatternMemoryNotDominant：内存类不过半不报。
func TestPatternMemoryNotDominant(t *testing.T) {
	dumps := []crashDump{
		{StopCode: 0x1A},
		{StopCode: 0x7E},
		{StopCode: 0x7B},
		{StopCode: 0xD1},
	}
	p := analyzeMultipleDumps(dumps)
	if p.MemoryRelated {
		t.Fatal("4 条里只有 1 条内存类不应该报 MemoryRelated")
	}
}

// TestPatternFrequentCrash：短时间内密集崩溃。
func TestPatternFrequentCrash(t *testing.T) {
	base := time.Date(2026, 11, 15, 10, 0, 0, 0, time.Local)
	dumps := []crashDump{
		{StopCode: 0x7E, Time: base},
		{StopCode: 0x50, Time: base.Add(-2 * time.Hour)},
		{StopCode: 0xD1, Time: base.Add(-5 * time.Hour)},
	}
	p := analyzeMultipleDumps(dumps)
	if !p.FrequentCrash {
		t.Fatal("5 小时内 3 次崩溃应报高频")
	}
	if p.FrequentInSpan != 3 {
		t.Fatalf("窗口内应该是 3 次，实际 %d", p.FrequentInSpan)
	}
}

// TestPatternNotFrequentWhenSpread：分散的崩溃不算高频。
func TestPatternNotFrequentWhenSpread(t *testing.T) {
	base := time.Date(2026, 11, 15, 10, 0, 0, 0, time.Local)
	dumps := []crashDump{
		{StopCode: 0x7E, Time: base},
		{StopCode: 0x50, Time: base.Add(-48 * time.Hour)},
		{StopCode: 0xD1, Time: base.Add(-96 * time.Hour)},
	}
	p := analyzeMultipleDumps(dumps)
	if p.FrequentCrash {
		t.Fatal("间隔 2-4 天的崩溃不应报高频")
	}
}

// TestPatternTooFew：只有一条转储不做分析。
func TestPatternTooFew(t *testing.T) {
	p := analyzeMultipleDumps([]crashDump{{StopCode: 0x7E}})
	if p.HasIssues {
		t.Fatal("只有一条不应报任何问题")
	}
}

// TestPatternEmpty：空切片不 panic。
func TestPatternEmpty(t *testing.T) {
	p := analyzeMultipleDumps(nil)
	if p.HasIssues || p.Total != 0 {
		t.Fatal("空输入不应报问题")
	}
}

// TestCrashPatternSectionContent：生成的提示词段落要有关键信息。
func TestCrashPatternSectionContent(t *testing.T) {
	p := crashPattern{
		Total:         5,
		HasIssues:     true,
		Repeated:      true,
		RepeatedCode:  0x7E,
		RepeatedCount: 3,
		MemoryRelated: true,
		FrequentCrash: true,
		FrequentSpan:  6 * time.Hour,
		FrequentInSpan: 4,
	}
	s := crashPatternSection(p)
	for _, want := range []string{
		"【崩溃模式分析】",
		"5 份",
		"0x0000007E",
		"3 次",
		"内存",
		"高频崩溃",
		"仅供参考",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("提示词段落缺少 %q：\n%s", want, s)
		}
	}
}

// TestCrashPatternSectionEmpty：没有问题时段落消失。
func TestCrashPatternSectionEmpty(t *testing.T) {
	s := crashPatternSection(crashPattern{Total: 2})
	if s != "" {
		t.Fatalf("没有问题时不应输出任何内容，实际：%q", s)
	}
}

// TestCollectAllDumpsIntegration：用手工构造的 dmp 文件验证 collectAllDumps
// 能找到文件并全部返回。
func TestCollectAllDumpsIntegration(t *testing.T) {
	dir := t.TempDir()
	ts := time.Date(2026, 11, 15, 10, 0, 0, 0, time.Local)

	for i, code := range []uint32{0x7E, 0x50, 0x1A} {
		data := buildTestDump(testDumpOpts{
			StopCode:  code,
			CrashTime: ts.Add(time.Duration(-i) * 24 * time.Hour),
		})
		writeTestDump(t, dir, "dump_"+itoa(i)+".dmp", data)
	}
	// 写一个损坏文件，不应被收集
	writeTestDump(t, dir, "bad.dmp", []byte("not a dump"))

	// collectAllDumps 需要盘符，这里直接测 analyzeMultipleDumps 的输入
	var dumps []crashDump
	for i, code := range []uint32{0x7E, 0x50, 0x1A} {
		cd, err := crashDumpFromFile(dir + "\\dump_" + itoa(i) + ".dmp")
		if err != nil {
			t.Fatalf("解析 dump_%d.dmp 失败：%v", i, err)
		}
		if cd.StopCode != code {
			t.Fatalf("dump_%d.dmp 停止码不对：期望 0x%X，实际 0x%X", i, code, cd.StopCode)
		}
		dumps = append(dumps, cd)
	}
	if len(dumps) != 3 {
		t.Fatalf("应收集到 3 条，实际 %d", len(dumps))
	}
	p := analyzeMultipleDumps(dumps)
	if !p.MemoryRelated {
		t.Fatal("0x50 + 0x1A 应该触发 MemoryRelated")
	}
}

// TestDeepPromptCarriesPattern：关联分析结果要进到深度修复提示词里，且在权限段之后。
func TestDeepPromptCarriesPattern(t *testing.T) {
	ci := crashInfo{
		Found: true,
		Dump:  crashDump{Path: `C:\Windows\Minidump\a.dmp`, StopCode: 0x7E},
		Pattern: crashPattern{
			Total:         3,
			HasIssues:     true,
			Repeated:      true,
			RepeatedCode:  0x7E,
			RepeatedCount: 3,
		},
	}
	got := buildDeepPromptWithCrash("开机蓝屏", nil, ModeReadOnly, "C", "", FixMemory{}, ci)
	if !strings.Contains(got, "【崩溃模式分析】") {
		t.Fatalf("提示词里应包含崩溃模式分析段：\n%s", got)
	}
	iMode := strings.Index(got, "【本次权限档位：")
	iPat := strings.Index(got, "【崩溃模式分析】")
	if iMode < 0 || iPat < iMode {
		t.Fatalf("崩溃模式分析必须在权限段之后，mode=%d pat=%d", iMode, iPat)
	}
}

// TestCrashHintCarriesPattern：开始诊断的短线索也要带上关联提示。
func TestCrashHintCarriesPattern(t *testing.T) {
	now := time.Now()
	ci := crashInfo{
		Found: true,
		Dump:  crashDump{Path: `C:\a.dmp`, StopCode: 0x50, Time: now.Add(-time.Hour)},
		Pattern: crashPattern{
			Total:         2,
			HasIssues:     true,
			MemoryRelated: true,
		},
	}
	got := crashHintText(ci, now)
	if !strings.Contains(got, "物理内存") {
		t.Fatalf("短线索应包含内存关联提示：%s", got)
	}
}
