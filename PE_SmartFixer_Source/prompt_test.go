package main

import (
	"strings"
	"testing"
)

// TestDeepPromptStartsWithUserText：用户原话必须在最前面。
// 模型对开头最敏感，把他自己的描述埋在后面会明显降低判断质量。
func TestDeepPromptStartsWithUserText(t *testing.T) {
	got := buildDeepPrompt("开机蓝屏 0x7B", nil, ModeReadOnly, "D", "Windows 10 Pro 19045", FixMemory{})
	if !strings.HasPrefix(got, "【用户描述的现象】\n开机蓝屏 0x7B") {
		t.Fatalf("用户原话必须紧跟在标题后，实际开头：%q", got[:40])
	}
	if strings.Index(got, "开机蓝屏 0x7B") > 40 {
		t.Fatalf("用户原话被挤到太后面了，位置=%d", strings.Index(got, "开机蓝屏 0x7B"))
	}
}

// TestDeepPromptEmptyUserText：调用方漏检查时也不能发出空 prompt。
func TestDeepPromptEmptyUserText(t *testing.T) {
	got := buildDeepPrompt("   ", nil, ModeGuarded, "C", "", FixMemory{})
	if !strings.Contains(got, "用户没有填写现象描述") {
		t.Fatalf("空输入必须有占位说明，实际：\n%s", got)
	}
}

// TestImageSectionSwitchesOffWithoutImages：没图整段消失，不留空标题。
func TestImageSectionSwitchesOffWithoutImages(t *testing.T) {
	if s := imageSection(nil); s != "" {
		t.Fatalf("无图应返回空串，实际 %q", s)
	}
	// 有切片但路径全空，等于没图
	if s := imageSection([]promptImage{{Path: ""}, {Path: "  "}}); s != "" {
		t.Fatalf("路径全空也应返回空串，实际 %q", s)
	}
	got := buildDeepPrompt("x", nil, ModeReadOnly, "C", "", FixMemory{})
	if strings.Contains(got, "【故障截图】") {
		t.Fatalf("无图时不应出现【故障截图】标题：\n%s", got)
	}
}

// TestImageSectionListsPathsAndTime：有图时必须带绝对路径，带时间。
func TestImageSectionListsPathsAndTime(t *testing.T) {
	imgs := []promptImage{
		{Path: `D:\Windows\pe_case\a1b2c3d4e5f60718.png`, Time: "2026-11-01 09:00:00"},
	}
	s := imageSection(imgs)
	if !strings.Contains(s, "【故障截图】") {
		t.Fatalf("应含标题：%q", s)
	}
	if !strings.Contains(s, `D:\Windows\pe_case\a1b2c3d4e5f60718.png`) {
		t.Fatalf("必须给出完整路径：%q", s)
	}
	if !strings.Contains(s, "2026-11-01 09:00:00") {
		t.Fatalf("应带时间：%q", s)
	}
}

// TestImageSectionCapsAtThree：超过三张只列前三张，并明确说明。
func TestImageSectionCapsAtThree(t *testing.T) {
	imgs := []promptImage{
		{Path: `D:\a.png`}, {Path: `D:\b.png`}, {Path: `D:\c.png`}, {Path: `D:\d.png`},
	}
	s := imageSection(imgs)
	if strings.Contains(s, `D:\d.png`) {
		t.Fatalf("第 4 张不该出现：%q", s)
	}
	if !strings.Contains(s, "只列了前 3 张") {
		t.Fatalf("应说明截断：%q", s)
	}
	if !strings.Contains(s, "共 4 张") {
		t.Fatalf("应报告总数：%q", s)
	}
}

// TestEnvSectionUsesTargetDriveNotC：盘符必须是变量，不能写死 C:。
func TestEnvSectionUsesTargetDriveNotC(t *testing.T) {
	s := envSection("D", "Windows 10 Pro 19045")
	if !strings.Contains(s, "目标系统盘是 D:") {
		t.Fatalf("应使用探测到的盘符：%q", s)
	}
	if strings.Contains(s, "C: 盘通常只读") {
		t.Fatalf("旧的写死 C: 文案必须消失：%q", s)
	}
	if !strings.Contains(s, "Windows 10 Pro 19045") {
		t.Fatalf("应带系统版本：%q", s)
	}
}

// TestEnvSectionFallbackWhenDriveUnknown：盘符探测失败时不能拼出 ":\Windows"。
func TestEnvSectionFallbackWhenDriveUnknown(t *testing.T) {
	s := envSection("", "")
	if strings.Contains(s, "：\\") || strings.Contains(s, "盘是 :") {
		t.Fatalf("盘符为空时拼出了非法文案：%q", s)
	}
	if !strings.Contains(s, "未能自动识别系统盘") {
		t.Fatalf("应给出回退指引：%q", s)
	}
	if !strings.Contains(s, "diskpart") {
		t.Fatalf("回退指引应给出可操作命令：%q", s)
	}
}

// TestModeSectionThreeVariantsDiffer：三档的档位段必须真的不同。
func TestModeSectionThreeVariantsDiffer(t *testing.T) {
	ro := modeSection(ModeReadOnly, "C")
	gs := modeSection(ModeGuarded, "C")
	fl := modeSection(ModeFull, "C")
	if ro == gs || gs == fl || ro == fl {
		t.Fatal("三档文案不能相同")
	}
}

// TestModeSectionReadOnlyIsHonest：只读档必须说清"写被直接拒绝 + 但命令仍会弹窗"。
//
// 对应两件事：
//  1. 源码 verdict.go 的 Policy.ReadOnly 判定直接返回 RefusalReadOnly → 写操作被拒
//  2. v2.37.0 实测：只读档内部 tool_approval=auto，auto 不是只读，
//     实测 reg query 在只读档下弹了 2 次审批框 → 不能说"不会弹窗"
func TestModeSectionReadOnlyIsHonest(t *testing.T) {
	s := modeSection(ModeReadOnly, "C")
	for _, want := range []string{"没有写权限", "直接拒绝", "仍然会弹窗"} {
		if !strings.Contains(s, want) {
			t.Fatalf("只读档缺少 %q：\n%s", want, s)
		}
	}
	if strings.Contains(s, "不会弹窗") {
		t.Fatalf("只读档不能声称不会弹窗——实测 auto 档照样弹审批框：\n%s", s)
	}
}

// TestModeSectionGuardedIsHonest：受限档必须说清"只读命令直接执行"。
// 对应的源码行为：permission.go decideBashSubject 对只读命令直接放行。
func TestModeSectionGuardedIsHonest(t *testing.T) {
	s := modeSection(ModeGuarded, "C")
	for _, want := range []string{"直接执行", "弹窗询问", "强制询问"} {
		if !strings.Contains(s, want) {
			t.Fatalf("受限档缺少 %q：\n%s", want, s)
		}
	}
	if strings.Contains(s, "每条命令") {
		t.Fatalf("不能说「每条命令都问」，源码里只读命令不问：\n%s", s)
	}
}

// TestModeSectionFullIsHonest：完全档必须承认仍有强制询问，且 deny 在这一档同样是硬拦。
func TestModeSectionFullIsHonest(t *testing.T) {
	s := modeSection(ModeFull, "C")
	for _, want := range []string{"不会再弹窗询问", "没有撤销按钮", "强制询问", "硬拦"} {
		if !strings.Contains(s, want) {
			t.Fatalf("完全档缺少 %q：\n%s", want, s)
		}
	}
	if strings.Contains(s, "按字节精确匹配") {
		t.Fatalf("deny 规则已改成 Bash(xxx*) 形式，不再按字节精确匹配，文案不能再这么说：\n%s", s)
	}
}

// TestModeSectionScopeClause：识别到盘符时三档都要写明可写范围。
func TestModeSectionScopeClause(t *testing.T) {
	for _, m := range []string{ModeReadOnly, ModeGuarded, ModeFull} {
		s := modeSection(m, "E")
		if !strings.Contains(s, `可写范围都被限制在 E:\`) {
			t.Fatalf("%s 档缺少范围说明：\n%s", m, s)
		}
	}
	// 盘符未知时不出现范围句，避免拼出 ":\"
	if s := modeSection(ModeFull, ""); strings.Contains(s, "可写范围") {
		t.Fatalf("盘符未知时不该出现范围句：\n%s", s)
	}
}

// TestUnknownModeFallsBackToReadOnly：未知档位宁可当只读。
func TestUnknownModeFallsBackToReadOnly(t *testing.T) {
	s := modeSection("__bogus__", "C")
	if !strings.Contains(s, "最保守") {
		t.Fatalf("未知档位应回退到保守口径：\n%s", s)
	}
}

// TestHistorySectionAllEmptyDisappears：病历全零时整段消失。
func TestHistorySectionAllEmptyDisappears(t *testing.T) {
	if s := historySection(FixMemory{}); s != "" {
		t.Fatalf("空病历应返回空串，实际 %q", s)
	}
	got := buildDeepPrompt("x", nil, ModeReadOnly, "C", "", FixMemory{})
	if strings.Contains(got, "【之前的尝试】") {
		t.Fatalf("空病历时不应出现该段：\n%s", got)
	}
}

// TestHistoryActionLineRequiresAction：没有动作就不该编造"上次改过"。
func TestHistoryActionLineRequiresAction(t *testing.T) {
	if s := historyActionLine(FixMemory{DiagnoseCount: 2}); s != "" {
		t.Fatalf("LastAction 为空时应返回空串，实际 %q", s)
	}
	s := historyActionLine(FixMemory{LastAction: "REG|iaStorV", LastActor: ActorAgent})
	if !strings.Contains(s, "AI 智能体") {
		t.Fatalf("应由智能体执行的动作要标明主体：%q", s)
	}
	if !strings.Contains(s, "iaStorV") {
		t.Fatalf("应带上服务名：%q", s)
	}
}

// TestHistoryDiagnoseLine：常规诊断次数。
func TestHistoryDiagnoseLine(t *testing.T) {
	if s := historyDiagnoseLine(FixMemory{}); s != "" {
		t.Fatalf("0 次应返回空串，实际 %q", s)
	}
	s := historyDiagnoseLine(FixMemory{DiagnoseCount: 2, LastAction: ""})
	if !strings.Contains(s, "2 次") {
		t.Fatalf("应写明次数：%q", s)
	}
	if !strings.Contains(s, "没有真正执行") {
		t.Fatalf("没执行过要说清：%q", s)
	}
}

// TestHistoryAgentLineSaysLaunchNotFailure：必须说"启动就算"，不能暗示失败。
func TestHistoryAgentLineSaysLaunchNotFailure(t *testing.T) {
	if s := historyAgentLine(FixMemory{}); s != "" {
		t.Fatalf("0 次应返回空串，实际 %q", s)
	}
	s := historyAgentLine(FixMemory{AgentCount: 2, AgentLastTime: "2026-11-01 20:00:00"})
	if !strings.Contains(s, "启动过 2 次") {
		t.Fatalf("应写明启动次数：%q", s)
	}
	if !strings.Contains(s, "不代表每一次都失败") {
		t.Fatalf("必须声明启动≠失败：%q", s)
	}
	if !strings.Contains(s, "2026-11-01 20:00:00") {
		t.Fatalf("应带最近时间：%q", s)
	}
}

// TestHistorySectionPartialOnly：只有一条有数据时，只出现那一条。
func TestHistorySectionPartialOnly(t *testing.T) {
	s := historySection(FixMemory{DiagnoseCount: 1})
	if !strings.Contains(s, "【之前的尝试】") {
		t.Fatalf("应出现标题：%q", s)
	}
	if strings.Contains(s, "深度修复（就是你现在做的这件事）") {
		t.Fatalf("AgentCount=0 时不该出现智能体那条：%q", s)
	}
}

// TestHumanizeAction：动作语法翻人话。
func TestHumanizeAction(t *testing.T) {
	cases := []struct{ in, want string }{
		{"REG|iaStorV", "把启动服务 iaStorV 的启动类型改回正常值"},
		{"FILE|foo.sys|System32\\drivers", "替换文件 foo.sys（位于 System32\\drivers）"},
		{"__weird__", "__weird__"},
	}
	for _, c := range cases {
		if got := humanizeAction(c.in); got != c.want {
			t.Fatalf("humanizeAction(%q)=%q，期望 %q", c.in, got, c.want)
		}
	}
	// 多动作用分号连接
	got := humanizeAction("REG|iaStorV;REG|storahci")
	if strings.Count(got, "；") != 1 {
		t.Fatalf("多动作应以；连接：%q", got)
	}
}

// TestBehaviorSectionMentionsDrive：行为要求要指名哪个盘不要碰。
func TestBehaviorSectionMentionsDrive(t *testing.T) {
	s := behaviorSection(ModeGuarded, "F")
	if !strings.Contains(s, "F: 盘") {
		t.Fatalf("应指名盘符：%q", s)
	}
	if !strings.Contains(s, "硬件故障") {
		t.Fatalf("应给出停手条件：%q", s)
	}
	// 只读档要多一句"只给建议"
	if s := behaviorSection(ModeReadOnly, "F"); !strings.Contains(s, "只能给建议") {
		t.Fatalf("只读档应额外说明：%q", s)
	}
}

// TestImagePromptInfoFiltersEmpty：空路径不进提示词。
func TestImagePromptInfoFiltersEmpty(t *testing.T) {
	got := imagePromptInfo([]string{"", "  ", `C:\Windows\notepad.exe`})
	if len(got) != 1 {
		t.Fatalf("应只剩 1 条，实际 %d", len(got))
	}
	if got[0].Path != `C:\Windows\notepad.exe` {
		t.Fatalf("路径被改了：%q", got[0].Path)
	}
	if got[0].Time == "" {
		t.Fatal("真实存在的文件应读到修改时间")
	}
}

// TestFullPromptHasAllSections：全量输入时六段齐全且顺序固定。
func TestFullPromptHasAllSections(t *testing.T) {
	mem := FixMemory{
		LastAction:    "REG|iaStorV",
		LastActor:     ActorAgent,
		DiagnoseCount: 2,
		AgentCount:    1,
		AgentLastTime: "2026-11-01 20:00:00",
	}
	got := buildDeepPrompt("开机报 0x7B", []promptImage{{Path: `D:\a.png`}},
		ModeGuarded, "D", "Windows 10 Pro 19045", mem)

	order := []string{"【用户描述的现象】", "【故障截图】", "【运行环境】", "【本次权限档位", "【之前的尝试】", "【行为要求】"}
	last := -1
	for _, sec := range order {
		idx := strings.Index(got, sec)
		if idx < 0 {
			t.Fatalf("缺少小节 %q：\n%s", sec, got)
		}
		if idx < last {
			t.Fatalf("小节顺序错乱：%q 出现在前面了", sec)
		}
		last = idx
	}
}

// TestFullPromptHasNoStrayColonBackslash：盘符为空时全文不能出现 ":\" 这种碎片。
func TestFullPromptHasNoStrayColonBackslash(t *testing.T) {
	got := buildDeepPrompt("x", nil, ModeFull, "", "", FixMemory{})
	if strings.Contains(got, "：\\") {
		t.Fatalf("出现了非法路径碎片：\n%s", got)
	}
}
