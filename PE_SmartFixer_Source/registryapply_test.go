package main

// v1.11 申请单的测试。
//
// 铁律：这些用例**绝不碰本机真实注册表**。只测纯逻辑（解析、校验、规格化、
// 备份文本、提取块、接线行为），凡是会调用 reg.exe 的分支一律不测——
// 一台开发机被单测改了服务启动方式，比漏测更严重。

import (
	"strings"
	"testing"
)

// ---- 解析：正常形状 ----

func TestParseRegApplySingle(t *testing.T) {
	body := `{"service":"SYSTEM\\ControlSet001\\Services\\iaStorV","value":"Start","new":"0","why":"被禁用","risk":"起不来"}`
	got, err := parseRegApply(body)
	if err != nil {
		t.Fatalf("不该报错: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("应解析出 1 条，实际 %d", len(got))
	}
	c := got[0]
	if c.Branch != `SYSTEM\ControlSet001` {
		t.Errorf("分支不对: %q", c.Branch)
	}
	if c.Service != "iaStorV" {
		t.Errorf("服务名不对: %q", c.Service)
	}
	if c.ValueName != "Start" {
		t.Errorf("值名不对: %q", c.ValueName)
	}
	if c.NewValue != "0x00000000" {
		t.Errorf("新值应归一成 0x 形式，实际 %q", c.NewValue)
	}
	if c.Kind != "REG_DWORD" {
		t.Errorf("Start 应是 REG_DWORD，实际 %q", c.Kind)
	}
}

func TestParseRegApplyMultiple(t *testing.T) {
	body := `{"service":"SYSTEM\\ControlSet001\\Services\\a","value":"Start","new":"2","why":"","risk":""}
{"service":"SYSTEM\\ControlSet001\\Services\\b","value":"Type","new":"1","why":"","risk":""}`
	got, err := parseRegApply(body)
	if err != nil {
		t.Fatalf("不该报错: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("应解析出 2 条，实际 %d", len(got))
	}
}

func TestParseRegApplyGroupIsString(t *testing.T) {
	body := `{"service":"SYSTEM\\ControlSet001\\Services\\disk","value":"Group","new":"Boot Bus Extender","why":"","risk":""}`
	got, err := parseRegApply(body)
	if err != nil {
		t.Fatalf("不该报错: %v", err)
	}
	if got[0].Kind != "REG_SZ" {
		t.Errorf("Group 应是 REG_SZ，实际 %q", got[0].Kind)
	}
	if got[0].NewValue != "Boot Bus Extender" {
		t.Errorf("Group 新值被改坏了: %q", got[0].NewValue)
	}
}

// ---- 解析：各种该拒绝的形状 ----

func TestParseRegApplyRejectsUnknownValue(t *testing.T) {
	body := `{"service":"SYSTEM\\ControlSet001\\Services\\a","value":"ImagePath","new":"C:\\x.sys"}`
	if _, err := parseRegApply(body); err == nil {
		t.Fatal("ImagePath 不该被受理——白名单只放开 Start/Type/Group/Tag")
	}
}

func TestParseRegApplyRejectsBadStartValue(t *testing.T) {
	for _, v := range []string{"5", "-1", "abc", ""} {
		body := `{"service":"SYSTEM\\ControlSet001\\Services\\a","value":"Start","new":"` + v + `"}`
		if _, err := parseRegApply(body); err == nil {
			t.Errorf("Start=%q 应当被拒", v)
		}
	}
}

func TestParseRegApplyAcceptsHex(t *testing.T) {
	body := `{"service":"SYSTEM\\ControlSet001\\Services\\a","value":"Start","new":"0x3"}`
	got, err := parseRegApply(body)
	if err != nil {
		t.Fatalf("0x3 应当被接受: %v", err)
	}
	if got[0].NewValue != "0x00000003" {
		t.Errorf("应归一成 0x00000003，实际 %q", got[0].NewValue)
	}
}

func TestParseRegApplyRejectsServicePath(t *testing.T) {
	cases := []string{
		// 不在 Services 下面
		`SYSTEM\ControlSet001\Control`,
		// 少一级
		`SYSTEM\ControlSet001\Services`,
		// 多一级（子键）
		`SYSTEM\ControlSet001\Services\a\Parameters`,
		// 分支不是 ControlSetNNN
		`SYSTEM\WOW6432Node\Services\a`,
		// 服务名里带斜杠
		`SYSTEM\ControlSet001\Services\a\b`,
	}
	for _, p := range cases {
		body := `{"service":"` + strings.ReplaceAll(p, `\`, `\\`) + `","value":"Start","new":"2"}`
		if _, err := parseRegApply(body); err == nil {
			t.Errorf("%q 应当被拒", p)
		}
	}
}

func TestParseRegApplyAcceptsHKLMPrefix(t *testing.T) {
	body := `{"service":"HKEY_LOCAL_MACHINE\\SYSTEM\\ControlSet002\\Services\\x","value":"Start","new":"1"}`
	got, err := parseRegApply(body)
	if err != nil {
		t.Fatalf("带 HKLM 前缀应当被接受: %v", err)
	}
	if got[0].Branch != `SYSTEM\ControlSet002` {
		t.Errorf("前缀没剥干净: %q", got[0].Branch)
	}
}

func TestParseRegApplyRejectsDuplicateKey(t *testing.T) {
	body := `{"service":"SYSTEM\\ControlSet001\\Services\\a","value":"Start","new":"2"}
{"service":"SYSTEM\\ControlSet001\\Services\\a","value":"start","new":"3"}`
	if _, err := parseRegApply(body); err == nil {
		t.Fatal("同一个键出现两次应当整批拒绝，不然哪次生效说不清")
	}
}

func TestParseRegApplyRejectsTooMany(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 5; i++ {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(`{"service":"SYSTEM\\ControlSet001\\Services\\s`)
		b.WriteString(string(rune('a' + i)))
		b.WriteString(`","value":"Start","new":"2"}`)
	}
	if _, err := parseRegApply(b.String()); err == nil {
		t.Fatal("超过 4 条应当拒绝")
	}
}

func TestParseRegApplyRejectsGarbage(t *testing.T) {
	for _, body := range []string{"", "  ", "我不知道", `{"service":`, `[]`} {
		if _, err := parseRegApply(body); err == nil {
			t.Errorf("%q 应当被拒", body)
		}
	}
}

// ---- 字符串值清洗 ----

func TestNormalizeRegString(t *testing.T) {
	ok := map[string]string{
		"Boot Bus Extender":       "Boot Bus Extender",
		"  System Bus Extender  ": "System Bus Extender",
	}
	for in, want := range ok {
		got, good := normalizeRegString(in)
		if !good || got != want {
			t.Errorf("%q 应被接受并裁成 %q，实际 %q/%v", in, want, got, good)
		}
	}
	bad := []string{
		"",
		"a;b",                   // 分号会破坏 .reg 语法
		"a\"; \"b",              // 引号会破坏 .reg 语法
		`a\b`,                   // 反斜杠
		"a\nb",                  // 换行
		strings.Repeat("x", 65), // 太长
	}
	for _, in := range bad {
		if _, good := normalizeRegString(in); good {
			t.Errorf("%q 应当被拒", in)
		}
	}
}

// ---- 提取申请单 ----

func TestExtractRegApplyBlocks(t *testing.T) {
	text := "我先看看情况。\n" +
		regApplyBegin + "\n" +
		`{"service":"a"}` + "\n" +
		regApplyEnd + "\n" +
		"以上就是我的判断。"
	got := extractRegApplyBlocks(text)
	if len(got) != 1 {
		t.Fatalf("应抠出 1 块，实际 %d", len(got))
	}
	if strings.TrimSpace(got[0]) != `{"service":"a"}` {
		t.Errorf("抠出来的正文不对: %q", got[0])
	}
}

func TestExtractRegApplyBlocksUnclosedDropped(t *testing.T) {
	text := regApplyBegin + "\n" + `{"service":"a"}` + "\n"
	if got := extractRegApplyBlocks(text); len(got) != 0 {
		t.Fatalf("没闭合的块必须整段丢弃，实际抠出 %d 块", len(got))
	}
}

func TestExtractRegApplyBlocksIndentedMarker(t *testing.T) {
	// 模型常把标记缩进或加空格，必须容错
	text := "  " + regApplyBegin + "  \n{\"a\":1}\n\t" + regApplyEnd + "\t\n"
	if got := extractRegApplyBlocks(text); len(got) != 1 {
		t.Fatalf("缩进的标记也应当认，实际 %d 块", len(got))
	}
}

func TestExtractRegApplyBlocksEmptyBody(t *testing.T) {
	text := regApplyBegin + "\n" + regApplyEnd + "\n"
	if got := extractRegApplyBlocks(text); len(got) != 0 {
		t.Fatalf("空块不该被当成申请单，实际 %d 块", len(got))
	}
}

// ---- 备份文本 ----

func TestRegBackupContent(t *testing.T) {
	ch := regChange{Branch: `SYSTEM\ControlSet001`, Service: "iaStorV", ValueName: "Start", Kind: "REG_DWORD", NewValue: "0x00000000"}
	got := regBackupContent(ch, "0x00000003")
	if !strings.Contains(got, "Windows Registry Editor Version 5.00") {
		t.Error("备份必须是合法 .reg 头")
	}
	if !strings.Contains(got, `[HKEY_LOCAL_MACHINE\SYSTEM\ControlSet001\Services\iaStorV]`) {
		t.Errorf("备份里的键路径不对:\n%s", got)
	}
	if !strings.Contains(got, `"Start"=dword:00000003`) {
		t.Errorf("备份里应当存**旧值** 00000003:\n%s", got)
	}
	if strings.Contains(got, "dword:00000000") {
		t.Error("备份绝不能被改写成新值")
	}
	if !strings.Contains(got, "\r\n") {
		t.Error(".reg 必须用 CRLF，记事本和 regedit 都认这个")
	}
}

func TestRegBackupContentString(t *testing.T) {
	ch := regChange{Branch: `SYSTEM\ControlSet001`, Service: "disk", ValueName: "Group", Kind: "REG_SZ"}
	got := regBackupContent(ch, "System Bus Extender")
	if !strings.Contains(got, `"Group"="System Bus Extender"`) {
		t.Errorf("字符串值备份格式不对:\n%s", got)
	}
}

// ---- 路径与动作 ----

func TestRegApplyKeyPath(t *testing.T) {
	got := regApplyKeyPath(`SYSTEM\ControlSet001`, "iaStorV")
	want := `HKLM\SysTemp\SYSTEM\ControlSet001\Services\iaStorV`
	if got != want {
		t.Errorf("键路径不对:\n got=%q\nwant=%q", got, want)
	}
}

func TestRegChangeAction(t *testing.T) {
	ch := regChange{Service: "iaStorV", ValueName: "Start", NewValue: "0x00000000"}
	got := regChangeAction(ch)
	if !strings.HasPrefix(got, "REG|iaStorV|Start=") {
		t.Errorf("动作串应以 REG|服务| 开头（兼容老语法）: %q", got)
	}
	// 老病历里的 REG|iaStorV 不能被 humanizeAction 弄坏
	if s := humanizeAction("REG|iaStorV"); s == "" || strings.Contains(s, "REG|") {
		t.Errorf("老语法也要能翻成人话，实际 %q", s)
	}
	// 新语法要能翻成含服务名的人话
	s := humanizeAction(got)
	if !strings.Contains(s, "iaStorV") {
		t.Errorf("新语法翻出来应含服务名，实际 %q", s)
	}
}

func TestRegValueLabel(t *testing.T) {
	if got := regValueLabel("Start", "0x00000003"); !strings.Contains(got, "手动") {
		t.Errorf("Start=3 应翻成「手动」，实际 %q", got)
	}
	if got := regValueLabel("Tag", "0x00000002"); got != "2" {
		t.Errorf("Tag 应当就显示数字，实际 %q", got)
	}
}

// ---- 提示词与文案 ----

func TestRegApplyNoticeMentionsMarkers(t *testing.T) {
	n := regApplyNotice()
	if !strings.Contains(n, regApplyBegin) || !strings.Contains(n, regApplyEnd) {
		t.Error("说明里必须给出申请单的起止标记，否则模型不知道怎么写")
	}
	if !strings.Contains(n, "Start") {
		t.Error("说明里必须点明只认 Start/Type/Group/Tag")
	}
}

func TestBuildDeepPromptIncludesNoticeOnlyForWritable(t *testing.T) {
	base := buildDeepPromptWithCrash("蓝屏", nil, ModeFull, "C", "Windows 10", FixMemory{}, crashInfo{})
	if !strings.Contains(base, regApplyBegin) {
		t.Error("完全模式的提示词里必须有申请单说明")
	}
	ro := buildDeepPromptWithCrash("蓝屏", nil, ModeReadOnly, "C", "Windows 10", FixMemory{}, crashInfo{})
	if strings.Contains(ro, regApplyBegin) {
		t.Error("只读档不该教它写申请单——那一档程序层就拒绝写")
	}
}

func TestRegApplyDialogBodyForbidsSilentApply(t *testing.T) {
	items := []regApplyItem{{
		Change:     regChange{Service: "iaStorV", ValueName: "Start", NewValue: "0x00000000", Why: "被禁用"},
		OldValue:   "0x00000003",
		BackupPath: `C:\Windows\iaStorV_reg_backup.reg`,
	}}
	body := regApplyDialogBody(items)
	for _, want := range []string{"iaStorV", `C:\Windows\iaStorV_reg_backup.reg`, "改成", "不改"} {
		if !strings.Contains(body, want) {
			t.Errorf("弹窗正文里应当出现 %q，实际:\n%s", want, body)
		}
	}
}

// ---- 编排：regOffice ----

func TestRegOfficeDisabledInReadOnly(t *testing.T) {
	o := newRegOffice("C", false)
	body := regApplyBegin + "\n" + `{"service":"SYSTEM\\ControlSet001\\Services\\a","value":"Start","new":"2"}` + "\n" + regApplyEnd
	if _, handled := o.feed(body, true); handled {
		t.Fatal("只读档不该受理申请单")
	}
}

func TestRegOfficeIgnoresShortChunks(t *testing.T) {
	o := newRegOffice("C", true)
	if _, handled := o.feed("好，我先看看。", false); handled {
		t.Fatal("碎片不该触发受理")
	}
}

func TestRegOfficeBadBlockRecordsRejectionWithoutTouchingDisk(t *testing.T) {
	o := newRegOffice("Z", true) // Z 盘不存在：真执行也只会立刻报错，但走到校验就该停
	body := regApplyBegin + "\n" + `{"service":"SYSTEM\\ControlSet001\\Services\\a","value":"ImagePath","new":"x"}` + "\n" + regApplyEnd
	fb, handled := o.feed(body, true)
	if !handled {
		t.Fatal("校验失败也是一次受理，必须回报给 AI")
	}
	if !strings.Contains(fb, "没通过程序校验") {
		t.Errorf("回执应说清是校验没过，实际 %q", fb)
	}
	var st deepRunStats
	o.snapshotRegResults(&st)
	if len(st.RegChanges) != 0 {
		t.Error("校验失败的申请单不能算成已改")
	}
	if len(st.RegRejected) != 1 {
		t.Errorf("应当记一条拒绝原因，实际 %d 条", len(st.RegRejected))
	}
}

func TestRegOfficeBufferClearedAfterScan(t *testing.T) {
	o := newRegOffice("Z", true)
	o.feed("这是一段没有任何申请单的普通回答，长度足够触发一次扫描。", false)
	o.mu.Lock()
	left := o.replyBuf.Len()
	o.mu.Unlock()
	if left != 0 {
		t.Errorf("扫过之后缓冲必须清空，否则下一片会带着旧内容再扫一遍（同一张单被受理两次）。剩余 %d 字节", left)
	}
}

func TestRegResultsSectionEmptyWhenNothing(t *testing.T) {
	if s := regResultsSection(deepRunStats{}); s != "" {
		t.Errorf("什么都没改时不该输出这一段，实际 %q", s)
	}
}

func TestRegResultsSectionListsChangesAndBackups(t *testing.T) {
	st := deepRunStats{
		RegChanges: []string{"iaStorV 的 Start：3（手动） → 0（开机最早加载）"},
		RegBackups: []string{`C:\Windows\iaStorV_reg_backup.reg`, `C:\Windows\iaStorV_reg_backup.reg`},
		RegRejected: []string{
			"用户拒绝：disk 的 Group：System Bus Extender → Boot Bus Extender",
		},
	}
	s := regResultsSection(st)
	if !strings.Contains(s, "iaStorV") {
		t.Error("必须列出改成了什么")
	}
	if !strings.Contains(s, `C:\Windows\iaStorV_reg_backup.reg`) {
		t.Error("必须给出备份路径，用户要退回去时只有这条路")
	}
	if strings.Count(s, `iaStorV_reg_backup.reg`) != 1 {
		t.Error("同一个备份文件不该重复列两次")
	}
	if !strings.Contains(s, "用户拒绝") {
		t.Error("被拒的也要列，不然用户不知道哪些没改")
	}
}

func TestRegResultsSectionReportsFailure(t *testing.T) {
	st := deepRunStats{RegFailed: "reg add 返回 5：拒绝访问"}
	s := regResultsSection(st)
	if !strings.Contains(s, "出错了") || !strings.Contains(s, "拒绝访问") {
		t.Errorf("失败必须以人话呈现，实际:\n%s", s)
	}
	if !strings.Contains(s, "备份") {
		t.Error("失败时要点明可以靠备份退回")
	}
}

// ---- 收尾窗接线 ----

func TestDoneWindowShowsRegistrySection(t *testing.T) {
	st := deepRunStats{RegChanges: []string{"iaStorV 的 Start：3（手动） → 0（开机最早加载）"}}
	s := deepProgressDoneText(st)
	if !strings.Contains(s, "iaStorV") {
		t.Errorf("结束窗里必须写清改了哪个键:\n%s", s)
	}
	if strings.Index(s, "iaStorV") > strings.Index(s, "接下来建议") {
		t.Error("注册表记录应排在建议之前——那是用户最想先看到的")
	}
}

func TestFailedWindowShowsRegistrySection(t *testing.T) {
	st := deepRunStats{Err: errRegDeclined, RegRejected: []string{"用户拒绝：a 的 Start：2 → 0"}}
	s := deepProgressFailedText(st, false)
	if !strings.Contains(s, "用户拒绝") {
		t.Errorf("失败窗也要带上注册表记录:\n%s", s)
	}
}
