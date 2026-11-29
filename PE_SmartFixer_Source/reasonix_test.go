package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestIsValidMode 三档权限取值必须与 Reasonix --permission-mode 对齐
func TestIsValidMode(t *testing.T) {
	valid := []string{"read-only", "ask", "bypassPermissions"}
	for _, m := range valid {
		if !isValidMode(m) {
			t.Errorf("isValidMode(%q) = false, 期望 true", m)
		}
	}
	invalid := []string{"", "write", "auto", "dontAsk", "bypass", "READ-ONLY"}
	for _, m := range invalid {
		if isValidMode(m) {
			t.Errorf("isValidMode(%q) = true, 期望 false（不在三档内应拒绝）", m)
		}
	}
}

// TestModeDisplayName 每个档位都必须有中文名，不能回落到原值
func TestModeDisplayName(t *testing.T) {
	cases := map[string]string{
		ModeReadOnly: "👁 只读体检",
		ModeGuarded:  "✋ 受限操作",
		ModeFull:     "⚡ 完全授权",
	}
	for mode, want := range cases {
		if got := modeDisplayName(mode); got != want {
			t.Errorf("modeDisplayName(%q) = %q, 期望 %q", mode, got, want)
		}
	}
}

// TestFullModeNoticeTextWarnsDenyRules 完全模式提示文案必须明确告知：
//  1. deny 规则仍在生效
//  2. 存在大小写漏网风险（这是必须写进协议的直接原因）
//
// 这两条是产品承诺，文案丢了等于安全说明失效。
// v1.3 起这里不再是拦截式二次确认（确认搬到合并弹窗），只保留提示，
// 所以不再断言"是否继续启动"这种提问句。
func TestFullModeNoticeTextWarnsDenyRules(t *testing.T) {
	text := fullModeNoticeText(`X:\app\reasonix.exe`, `X:\app\config.toml`, `X:\app`)

	required := []string{
		"完全授权",       // 档位名
		"deny",       // 必须点名 deny 规则
		"混合大小写",      // 已知漏网点名
		"Reg Delete", // 具体例子
	}
	for _, kw := range required {
		if !strings.Contains(text, kw) {
			t.Errorf("提示文案缺少关键字 %q\n当前文案:\n%s", kw, text)
		}
	}

	// 路径信息必须展示，用户才知道自己启动的是哪个程序
	for _, p := range []string{`X:\app\reasonix.exe`, `X:\app\config.toml`} {
		if !strings.Contains(text, p) {
			t.Errorf("提示文案缺少路径 %q", p)
		}
	}
}

// TestFullModeNoticeTextOmitsEmptyPaths 路径为空时不应输出空行标签
func TestFullModeNoticeTextOmitsEmptyPaths(t *testing.T) {
	text := fullModeNoticeText("", "", "")
	if strings.Contains(text, "程序:") || strings.Contains(text, "配置:") {
		t.Errorf("路径为空时不应输出标签行\n当前文案:\n%s", text)
	}
	if !strings.Contains(text, "完全授权") {
		t.Errorf("即使路径为空，档位说明也必须保留")
	}
}

// TestLoadReasonixConfigDefaults config.json 里没有 reasonix 段时必须有可用缺省值
func TestLoadReasonixConfigDefaults(t *testing.T) {
	old := appConfig
	defer func() { appConfig = old }()

	appConfig = Config{} // 没有 Reasonix 段
	rc := loadReasonixConfig()

	if rc.Exe != defaultReasonixExe {
		t.Errorf("缺省 exe = %q, 期望 %q", rc.Exe, defaultReasonixExe)
	}
	if rc.Config != defaultReasonixConfig {
		t.Errorf("缺省 config = %q, 期望 %q", rc.Config, defaultReasonixConfig)
	}
	if rc.Mode != ModeGuarded {
		t.Errorf("缺省 mode = %q, 期望 %q（默认走受限档，最安全）", rc.Mode, ModeGuarded)
	}
}

// TestLoadReasonixConfigOverride config.json 显式配置应覆盖缺省值
func TestLoadReasonixConfigOverride(t *testing.T) {
	old := appConfig
	defer func() { appConfig = old }()

	appConfig = Config{Reasonix: &reasonixConfig{
		Exe:    `E:\custom\rx.exe`,
		Config: `E:\custom\cfg.toml`,
		Mode:   ModeReadOnly,
	}}
	rc := loadReasonixConfig()

	if rc.Exe != `E:\custom\rx.exe` {
		t.Errorf("exe 未被覆盖: %q", rc.Exe)
	}
	if rc.Config != `E:\custom\cfg.toml` {
		t.Errorf("config 未被覆盖: %q", rc.Config)
	}
	if rc.Mode != ModeReadOnly {
		t.Errorf("mode 未被覆盖: %q", rc.Mode)
	}
}

// TestLoadReasonixConfigTrimsSpace 配置里带空格应被裁掉，否则路径打不开
func TestLoadReasonixConfigTrimsSpace(t *testing.T) {
	old := appConfig
	defer func() { appConfig = old }()

	appConfig = Config{Reasonix: &reasonixConfig{
		Exe:  "  X:\\rx.exe  ",
		Mode: " ask ",
	}}
	rc := loadReasonixConfig()

	if rc.Exe != `X:\rx.exe` {
		t.Errorf("exe 未裁剪空格: %q", rc.Exe)
	}
	if rc.Mode != ModeGuarded {
		t.Errorf("mode 未裁剪空格: %q", rc.Mode)
	}
}

// TestLoadReasonixConfigRelativePaths 相对路径应基于 exe 所在目录转成绝对路径
func TestLoadReasonixConfigRelativePaths(t *testing.T) {
	old := appConfig
	defer func() { appConfig = old }()

	appConfig = Config{Reasonix: &reasonixConfig{
		Exe:    `reasonix\reasonix.exe`,
		Config: `reasonix\config.toml`,
	}}
	rc := loadReasonixConfig()

	if !filepath.IsAbs(rc.Exe) || !strings.HasSuffix(rc.Exe, filepath.Join("reasonix", "reasonix.exe")) {
		t.Errorf("相对 exe 路径未正确展开: %q", rc.Exe)
	}
	if !filepath.IsAbs(rc.Config) || !strings.HasSuffix(rc.Config, filepath.Join("reasonix", "config.toml")) {
		t.Errorf("相对 config 路径未正确展开: %q", rc.Config)
	}
}

// TestReasonixWorkDirUsesTargetDrive 工作目录必须是目标系统盘根。
//
// 这个值同时是 --workspace-only 的唯一可写根（tool_environment.go:70-72
// 把 writeRoots 覆盖成 []string{root}）。如果它退回成 exe 所在目录，
// 而 exe 装在 PE 内存盘（X:\PE_SmartFixer\），智能体就会被锁在 PE 盘里，
// 连目标系统盘都碰不到——深度修复直接废掉。
func TestReasonixWorkDirUsesTargetDrive(t *testing.T) {
	old := targetDrive
	defer func() { targetDrive = old }()

	cases := []struct {
		drive string
		want  string
	}{
		{"C", `C:\`},
		{"E", `E:\`},
		{"Z", `Z:\`},
		{"  C  ", `C:\`}, // 探测结果带空格时也要能拼出合法路径
	}
	for _, c := range cases {
		targetDrive = c.drive
		if got := reasonixWorkDir(); got != c.want {
			t.Errorf("targetDrive=%q 时 reasonixWorkDir()=%q，期望 %q", c.drive, got, c.want)
		}
	}
}

// TestReasonixWorkDirNeverBareColon 目标盘为空时必须能回退，不能拼出 ":" 这种非法路径。
//
// targetDrive 为空说明系统盘探测失败。这时 --workspace-only 仍然会带上，
// 所以回退目录不能是空的、也不能是根目录，否则 reasonix 起不来或锁错地方。
func TestReasonixWorkDirNeverBareColon(t *testing.T) {
	oldTarget := targetDrive
	oldCfg := appConfig
	defer func() {
		targetDrive = oldTarget
		appConfig = oldCfg
	}()

	targetDrive = ""
	appConfig = Config{Reasonix: &reasonixConfig{Exe: `X:\PE_SmartFixer\reasonix.exe`}}

	got := reasonixWorkDir()
	if got == "" || got == ":" || got == `:\` {
		t.Fatalf("targetDrive 为空时返回非法路径 %q", got)
	}
	if got != `X:\PE_SmartFixer` {
		t.Errorf("回退应为 exe 所在目录 X:\\PE_SmartFixer，实际 %q", got)
	}
}
