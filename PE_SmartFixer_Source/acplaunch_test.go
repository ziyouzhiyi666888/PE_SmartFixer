package main

import (
	"strings"
	"testing"
)

// containsArg 判断参数切片里是否恰好有某个完整参数。
//
// 必须用「完整相等」而不是 contains 子串：--workspace-only 与
// --permission-mode 的值可能互相包含，用子串匹配会误判通过。
func containsArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

// TestBuildACPArgsAlwaysLocksWorkspace 三个档位都必须带 --workspace-only。
//
// 这是 v1.4 的核心约束：范围锁与档位正交，完全模式也锁。
// 出处 acp.go:46，生效点 tool_environment.go:70-72（writeRoots 被覆盖成
// []string{root}）。漏了这条，AI 就能往 D/E/F 盘、U 盘、PE 内存盘乱写。
func TestBuildACPArgsAlwaysLocksWorkspace(t *testing.T) {
	modes := []string{ModeReadOnly, ModeGuarded, ModeFull}
	for _, m := range modes {
		cfg := acpLaunchConfig{Exe: `X:\PE_SmartFixer\reasonix.exe`, Mode: m, WorkDir: `C:\`}
		args := buildACPArgs(cfg)

		if !containsArg(args, "--workspace-only") {
			t.Errorf("档位 %s 的启动参数缺少 --workspace-only: %v", m, args)
		}
	}
}

// TestBuildACPArgsNeverPassesPermissionMode 启动参数里不许出现 --permission-mode。
//
// v2.37.0 的 `reasonix acp` 子命令没有这个 flag（_rx_src 的 2.51.0 有，
// 但 exe 是 2.37.0，版本不一致）。传了会让进程以
// `flag provided but not defined: -permission-mode` 直接退出。
//
// 权限档位改走 ACP 协议的 session/set_config_option（configId=tool_approval），
// 见 startACPSession 与 acpToolApproval。
func TestBuildACPArgsNeverPassesPermissionMode(t *testing.T) {
	for _, m := range []string{ModeReadOnly, ModeGuarded, ModeFull, "__bogus__"} {
		cfg := acpLaunchConfig{Exe: "rx.exe", Mode: m, WorkDir: `C:\`}
		args := buildACPArgs(cfg)
		if containsArg(args, "--permission-mode") {
			t.Errorf("档位 %s 不该传 --permission-mode（v2.37.0 无此 flag）: %v", m, args)
		}
		// 档位值本身也不该以裸参数形式出现，避免被 shell 当成子命令
		if containsArg(args, m) {
			t.Errorf("档位 %s 的值不该出现在启动参数里: %v", m, args)
		}
	}
}

// TestBuildACPArgsNeverPassesConfig 启动参数里不许出现 --config。
//
// 同理，v2.37.0 的 acp 没有 --config，配置文件固定读
// $REASONIX_HOME/config.toml（storage_roots.go:67 + paths.go:38）。
// 我们靠 buildACPEnv 注入 REASONIX_HOME 来指定目录。
func TestBuildACPArgsNeverPassesConfig(t *testing.T) {
	cfg := acpLaunchConfig{
		Exe:        "rx.exe",
		Mode:       ModeGuarded,
		ConfigPath: `X:\config.toml`,
		WorkDir:    `C:\`,
	}
	args := buildACPArgs(cfg)
	if containsArg(args, "--config") {
		t.Errorf("不该传 --config（v2.37.0 无此 flag）: %v", args)
	}
}

// TestBuildACPArgsOptionalFlags 可选参数为空时不出现，非空时按顺序带上。
func TestBuildACPArgsOptionalFlags(t *testing.T) {
	min := acpLaunchConfig{Exe: "rx.exe", Mode: ModeGuarded}
	args := buildACPArgs(min)
	if containsArg(args, "--model") {
		t.Errorf("未配置 model 时不该出现 --model: %v", args)
	}

	full := acpLaunchConfig{
		Exe:   "rx.exe",
		Mode:  ModeFull,
		Model: "qwen3.8-flash",
	}
	got := buildACPArgs(full)
	joined := strings.Join(got, " ")
	for _, want := range []string{"--model qwen3.8-flash", "--workspace-only"} {
		if !strings.Contains(joined, want) {
			t.Errorf("参数里缺少 %q，实际: %v", want, got)
		}
	}
	if got[0] != "acp" {
		t.Errorf("第一个参数必须是子命令 acp，实际 %q", got[0])
	}
}

// TestBuildACPArgsTrimsModel 前后空格不能带进参数。
//
// config.json 是用户手改的，很容易留下空格；带进去会让 reasonix
// 找不到对应的 provider。
func TestBuildACPArgsTrimsModel(t *testing.T) {
	cfg := acpLaunchConfig{
		Exe:   "rx.exe",
		Mode:  ModeGuarded,
		Model: "  qwen3.8-flash  ",
	}
	args := buildACPArgs(cfg)
	if containsArg(args, "  qwen3.8-flash  ") {
		t.Errorf("model 未裁剪空格: %v", args)
	}
	if !containsArg(args, "qwen3.8-flash") {
		t.Errorf("裁剪后的 model 丢了: %v", args)
	}
}

// TestAcpToolApprovalMapping 三档翻译成 v2.37.0 的 tool_approval 取值。
//
// 实测值集合来自 session/new 返回的 configOptions（id=tool_approval）：
//
//	ask  — Ask before permission-gated tool calls
//	auto — Follow configured permission rules without fallback prompts
//	yolo — Approve tool calls except protected decisions
func TestAcpToolApprovalMapping(t *testing.T) {
	cases := []struct {
		mode string
		want string
	}{
		{ModeReadOnly, "auto"},
		{ModeGuarded, "ask"},
		{ModeFull, "yolo"},
		// 未知/空档位必须回落到最保守的 ask，绝不能是 yolo
		{"", "ask"},
		{"__bogus__", "ask"},
		{"read-only", "auto"},
	}
	for _, c := range cases {
		if got := acpToolApproval(c.mode); got != c.want {
			t.Errorf("acpToolApproval(%q) = %q，期望 %q", c.mode, got, c.want)
		}
	}
}

// TestAcpToolApprovalNeverYoloForUnknown 单独钉死"未知档位不得放开权限"。
//
// 这条是安全属性，不是普通映射：配置写错时宁可多问，也不能静默放开。
func TestAcpToolApprovalNeverYoloForUnknown(t *testing.T) {
	for _, m := range []string{"", " ", "__bogus__", "ASK", "Yolo", "RO"} {
		if got := acpToolApproval(m); got == "yolo" {
			t.Fatalf("未知档位 %q 被判成 yolo，会静默放开全部修改", m)
		}
	}
}

// TestReasonixWritableEnvRedirectsAllUserDirs：Reasonix 所有默认落在用户目录的
// 可写路径都必须被重定向到它自己的 home。
//
// 这是 PE 里能不能用的前提，不是优化：
//   - TEMP/TMP：Reasonix 在 os.TempDir() 下建会话临时目录，写不进去 shell 全废
//   - LOCALAPPDATA：workspace lease 锁在 %LOCALAPPDATA%\reasonix\workspace-leases，
//     写不进去时每一个命令都报 Access is denied 且会静默绕道
//   - APPDATA：会话与缓存
func TestReasonixWritableEnvRedirectsAllUserDirs(t *testing.T) {
	home := `X:\Program Files\PE_SmartFixer\reasonix`
	got := reasonixWritableEnv(home)
	want := map[string]string{
		"TEMP":         home,
		"TMP":          home,
		"LOCALAPPDATA": home,
		"APPDATA":      home,
	}
	for _, kv := range got {
		eq := strings.Index(kv, "=")
		if eq <= 0 {
			t.Fatalf("格式不对: %q", kv)
		}
		k, v := kv[:eq], kv[eq+1:]
		exp, ok := want[k]
		if !ok {
			t.Errorf("出现了预期外的变量 %q", k)
			continue
		}
		if v != exp {
			t.Errorf("%s = %q, want %q", k, v, exp)
		}
		delete(want, k)
	}
	for k := range want {
		t.Errorf("缺少变量 %s", k)
	}
}

// TestBuildACPEnvRedirectsUserDirs：buildACPEnv 必须真的把这四条塞进子进程环境，
// 而且必须追加在 os.Environ() 之后（同名后者覆盖前者）。
func TestBuildACPEnvRedirectsUserDirs(t *testing.T) {
	cfg := acpLaunchConfig{ConfigPath: `X:\PE\reasonix\config.toml`}
	env := buildACPEnv(cfg)
	last := map[string]string{}
	for i, kv := range env {
		eq := strings.Index(kv, "=")
		if eq <= 0 {
			continue
		}
		last[kv[:eq]] = kv + "|" + itoa(i)
	}
	for _, k := range []string{"TEMP", "TMP", "LOCALAPPDATA", "APPDATA", "REASONIX_HOME"} {
		if _, ok := last[k]; !ok {
			t.Fatalf("子进程环境缺少 %s", k)
		}
	}
	// 最后一个 LOCALAPPDATA 必须是 reasonix 目录，而不是系统原来那个
	v := last["LOCALAPPDATA"]
	if !strings.Contains(v, `X:\PE\reasonix`) {
		t.Errorf("LOCALAPPDATA 没有被覆盖到 reasonix 目录，实际: %s", v)
	}
}
