package main

// 第 5 步合并弹窗的纯逻辑测试。
//
// 弹窗本身在 PE 里跑（这里没有窗口），但"协议没读完不能勾""档位翻译成启动参数"
// 这些判断错了就是安全问题，所以必须用测试钉死。

import (
	"strings"
	"testing"
)

func TestAgreementReachedRequiresScrollToBottom(t *testing.T) {
	cases := []struct {
		name     string
		pos      int32
		max      int32
		page     int32
		expected bool
	}{
		{"刚打开，顶部", 0, 100, 30, false},
		{"滚到一半", 40, 100, 30, false},
		{"滚到底部", 100, 100, 30, true},
		{"滚过头（夹紧后仍是到底）", 120, 100, 30, true},
		{"内容不足一屏", 0, 0, 30, true},
	}
	for _, c := range cases {
		if got := agreementReached(c.pos, c.max, c.page); got != c.expected {
			t.Errorf("%s: agreementReached(%d,%d,%d) = %v, want %v",
				c.name, c.pos, c.max, c.page, got, c.expected)
		}
	}
}

func TestMergeResultModeRejectsWithoutAgreement(t *testing.T) {
	for _, mode := range mergeModeOptions {
		if _, ok := mergeResultMode(false, mode); ok {
			t.Errorf("未同意协议时不应放行档位 %q", mode)
		}
	}
}

func TestMergeResultModeAcceptsAllValidModes(t *testing.T) {
	for _, mode := range mergeModeOptions {
		got, ok := mergeResultMode(true, mode)
		if !ok || got != mode {
			t.Errorf("同意后档位 %q 应原样返回，实际 (%q,%v)", mode, got, ok)
		}
	}
}

func TestMergeResultModeRejectsInvalidMode(t *testing.T) {
	for _, bad := range []string{"", "yolo", "BYPASSPERMISSIONS", "danger-full-access"} {
		if _, ok := mergeResultMode(true, bad); ok {
			t.Errorf("非法档位 %q 不应放行", bad)
		}
	}
}

func TestModeOptionLabelCoversAllModes(t *testing.T) {
	for _, mode := range mergeModeOptions {
		label := modeOptionLabel(mode)
		if label == "" || label == mode {
			t.Errorf("档位 %q 缺少可读标签", mode)
		}
	}
	// v1.3 起无预选，推荐标记移到受限档（它才是谈得上"修复又可控"的那档）
	if !strings.Contains(modeOptionLabel(ModeGuarded), "推荐") {
		t.Error("受限档标签应标注「推荐」")
	}
	// 完全档必须写出风险与不可撤销
	if !strings.Contains(modeOptionLabel(ModeFull), "风险") {
		t.Error("完全档标签应写明「风险」")
	}
	// 受限档不能声称"每条命令都询问"——源码实测只读命令直接放行
	if strings.Contains(modeOptionLabel(ModeGuarded), "每条") {
		t.Error("受限档标签不能说「每条命令都询问」，只读命令是不弹窗的")
	}
}

func TestMergeDialogWarnTextIsModeSpecific(t *testing.T) {
	ro := mergeDialogWarnText(ModeReadOnly)
	gd := mergeDialogWarnText(ModeGuarded)
	fl := mergeDialogWarnText(ModeFull)
	if ro == gd || gd == fl || ro == fl {
		t.Fatal("三个档位的提示文案必须各不相同，否则用户看不出区别")
	}
	// 完全模式的提示必须讲清"黑名单仍生效但有漏网可能"这个真实边界
	for _, want := range []string{"deny", "漏网"} {
		if !strings.Contains(fl, want) {
			t.Errorf("完全模式提示缺少关键信息 %q：%s", want, fl)
		}
	}
	// 未选档位要有明确指引，不能返回空串让那一行变成空白
	if mergeDialogWarnText("") == "" {
		t.Error("未选档位时应提示「请选择」，不能空着")
	}
	if mergeDialogWarnText("bogus") == "" {
		t.Error("非法档位也应给出提示文案，不能留空")
	}
}

// TestAgreementTextSwitchesByMode 三档的协议正文必须真的不同，
// 且唯一变动的章节是第六章——否则"按档位切换"就没有意义。
func TestAgreementTextSwitchesByMode(t *testing.T) {
	seen := map[string]string{}
	for _, mode := range mergeModeOptions {
		text := agreementTextFor(mode)
		if !strings.Contains(text, "关于权限档位") {
			t.Errorf("档位 %q 的协议缺少第六章", mode)
		}
		for _, want := range []string{"一、这是什么", "五、AI 会出错", "九、责任承担"} {
			if !strings.Contains(text, want) {
				t.Errorf("档位 %q 的协议缺少通用条款 %q", mode, want)
			}
		}
		if prev, dup := seen[text]; dup {
			t.Errorf("档位 %q 与 %q 的协议正文完全相同，切换档位应换正文", mode, prev)
		}
		seen[text] = mode
	}

	// 完全模式正文必须点名"不逐条询问"和"执行后才显示"这两条真实行为
	full := agreementTextFor(ModeFull)
	for _, want := range []string{"完全模式", "不会逐条询问", "执行之后才显示", "混合大小写"} {
		if !strings.Contains(full, want) {
			t.Errorf("完全模式协议缺少关键说明 %q", want)
		}
	}
	// 受限模式必须避免"每条命令都询问"的错说法
	guarded := agreementTextFor(ModeGuarded)
	if strings.Contains(guarded, "每条命令都会") {
		t.Error("受限模式协议不能声称每条命令都询问")
	}
	if !strings.Contains(guarded, "只读") || !strings.Contains(guarded, "直接执行") {
		t.Error("受限模式协议应说明只读查询直接执行、不打扰")
	}
	// 只读模式必须说明变更操作是被直接拒绝，并且如实告知仍会弹窗
	ro := agreementTextFor(ModeReadOnly)
	if !strings.Contains(ro, "直接拒绝") {
		t.Error("只读模式协议应说明变更操作被直接拒绝")
	}
	// v2.37.0 实测：只读档 tool_approval=auto，照样弹审批框（reg query 弹了 2 次）
	if !strings.Contains(ro, "仍然会弹出询问窗口") {
		t.Error("只读模式协议必须如实告知命令仍会弹窗——实测 auto 档不是零弹窗")
	}
	if strings.Contains(ro, "不会询问您") {
		t.Error("只读模式协议不能说「不会询问您」，与实测不符")
	}
}

// TestRequireExtraConsentOnlyFull 只有完全模式需要额外红字勾选
func TestRequireExtraConsentOnlyFull(t *testing.T) {
	for _, mode := range mergeModeOptions {
		want := mode == ModeFull
		if got := requireExtraConsent(mode); got != want {
			t.Errorf("requireExtraConsent(%q) = %v, want %v", mode, got, want)
		}
	}
	if requireExtraConsent("") || requireExtraConsent("bogus") {
		t.Error("未知档位不应要求额外勾选")
	}
}

// TestMergeResultOKRequiresExtraConsentForFull 完整放行判定：
// 完全模式必须双勾，其他档位只要主协议勾了就行。
func TestMergeResultOKRequiresExtraConsentForFull(t *testing.T) {
	// 完全没有勾选：任何档位都不放行
	for _, mode := range mergeModeOptions {
		if _, ok := mergeResultOK(false, mode, true); ok {
			t.Errorf("未勾主协议时档位 %q 不应放行", mode)
		}
	}
	// 无预选（空档位）：勾了协议也不能放行
	if _, ok := mergeResultOK(true, "", true); ok {
		t.Error("未选择档位时不应放行")
	}
	// 完全模式：只勾主协议不够
	if _, ok := mergeResultOK(true, ModeFull, false); ok {
		t.Error("完全模式只勾主协议不应放行，必须再勾风险确认")
	}
	if m, ok := mergeResultOK(true, ModeFull, true); !ok || m != ModeFull {
		t.Error("完全模式双勾后应放行")
	}
	// 其余档位：主协议勾了即可
	for _, mode := range []string{ModeReadOnly, ModeGuarded} {
		if m, ok := mergeResultOK(true, mode, false); !ok || m != mode {
			t.Errorf("档位 %q 勾主协议后应放行", mode)
		}
	}
}

// TestConsentTextsAreNonEmpty 两个勾选框文案必须存在且互不相同
func TestConsentTextsAreNonEmpty(t *testing.T) {
	a := agreementConsentText()
	e := fullModeConsentText()
	if a == "" || e == "" {
		t.Fatal("勾选框文案不能为空")
	}
	if a == e {
		t.Fatal("主协议勾选与完全模式风险确认必须是两句不同的话")
	}
	if !strings.Contains(a, "自行承担") {
		t.Error("主协议勾选文案应包含自行承担的表述")
	}
	for _, want := range []string{"不会逐条询问", "无法撤销"} {
		if !strings.Contains(e, want) {
			t.Errorf("完全模式确认文案缺少 %q", want)
		}
	}
}

func TestAgreementTextCoversRequiredClauses(t *testing.T) {
	lines := trimmedAgreementLines()
	joined := strings.Join(lines, "\n")
	// 这些条款缺一条，用户就不知道自己同意了什么
	for _, want := range []string{
		"这是什么", "和常规诊断的区别", "token 消耗", "数据会离开这台电脑",
		"AI 会出错", "关于权限档位", "请先备份重要数据", "您可以随时停止", "责任承担",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("协议正文缺少必备条款：%q", want)
		}
	}
	if len(lines) < 20 {
		t.Errorf("协议正文过短（%d 行），可能被误删", len(lines))
	}
	// 不能写"免费"（仓库有打赏码与商业授权说法，写了自相矛盾）
	if strings.Contains(joined, "免费") {
		t.Error("协议不应出现「免费」表述")
	}
}

func TestAgreementHashIsStableAndCompact(t *testing.T) {
	h1 := agreementHash()
	h2 := agreementHash()
	if h1 != h2 {
		t.Fatal("同一份协议算出的哈希必须稳定")
	}
	if len(h1) != 16+len(".txt") {
		t.Fatalf("协议哈希应为 16 位十六进制 + 扩展名，实际 %q", h1)
	}
}
