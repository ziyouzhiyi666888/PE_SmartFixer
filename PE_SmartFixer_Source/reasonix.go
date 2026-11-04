package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// ===== v1.2：Reasonix 三档权限启动 =====
//
// 设计依据（详见 V1.2_PLAN.md 第三章）：
//   - deny 规则在所有档位都生效（approval_orchestration.go:253）
//   - 但 matchGlob 是字节级、区分大小写的（permission.go:88-113），
//     混合大小写（Reg Delete）、多空格（reg  delete）、Format.com 等写法会漏网
//   - 这些漏网的命令落到 fallback（即 mode="ask"），
//     而完全模式（bypassPermissions）会「skip ordinary approval-gated decisions」，
//     等于静默放行
//
// 因此完全模式必须在 Windows 侧再包一层弹窗确认：
//   1. 点按钮 → 先弹一个「确认进入完全模式」的 Win32 对话框
//   2. 用户点「确定」才真正启动 reasonix
//   3. 用户点「取消」→ 不启动，并把结果回写到主界面输入框

const (
	// 三档权限模式。**这两个名字不是 reasonix 的原生取值**，是我们自己的稳定标识：
	//   - 只用于 config.json、协议文案、提示词、测试
	//   - 真正传给 reasonix 的值由 acpToolApproval() 翻译（见下）
	//
	// 为什么不直接用 reasonix 的取值：v2.37.0 的权限只有 ask/auto/yolo 三个值，
	// 没有"只读"。只读在我们的产品语义里是独立一档（不写任何东西），
	// 它靠 permissions.deny 规则实现，与 tool_approval 正交。
	ModeReadOnly = "read-only"         // 👁 只读体检：只查询，任何写操作都拒绝
	ModeGuarded  = "ask"               // ✋ 受限操作：可能修改系统的命令逐条询问
	ModeFull     = "bypassPermissions" // ⚡ 完全授权：不再逐条询问（仍受 deny 规则与保护决策约束）
)

// reasonix v2.37.0 的 tool_approval 取值（实测自 initialize 后 session/new 的
// configOptions[].options，以及 session/set_config_option 的接受范围）：
//
//	ask  — "Ask before permission-gated tool calls"（默认值）
//	auto — "Follow configured permission rules without fallback prompts"
//	yolo — "Approve tool calls except protected decisions"
//
// 三档映射（acpToolApproval）：
//
//	👁 只读体检 → auto + 只读白名单式的 deny 规则
//	✋ 受限模式 → ask
//	⚡ 完全模式 → yolo
//
// ⚠️ 注意 "auto" 不是"只读"！源码注释是"按配置的 permission 规则执行，不再兜底询问"。
// 只读靠的是 permissions.deny。若 config.toml 里 deny 写漏了，auto 档会直接执行，
// 所以 config.toml 必须配全 deny 规则，这一条写在 config.toml 的注释里。
const (
	toolApprovalAsk  = "ask"
	toolApprovalAuto = "auto"
	toolApprovalYolo = "yolo"
)

// acpToolApproval 把我们的档位翻译成 v2.37.0 的 tool_approval 取值。
//
// 未知档位一律回落到 ask（最保守的"逐条问"），绝不回落到 yolo——
// 宁可多问几次，也不能因为配置写错就静默放开全部修改。
func acpToolApproval(mode string) string {
	switch mode {
	case ModeFull:
		return toolApprovalYolo
	case ModeReadOnly:
		return toolApprovalAuto
	case ModeGuarded:
		return toolApprovalAsk
	default:
		return toolApprovalAsk
	}
}

// 默认配置
const (
	defaultReasonixExe    = `X:\Program Files\PE_SmartFixer\reasonix.exe`
	defaultReasonixConfig = `X:\Program Files\PE_SmartFixer\config.toml`
	// defaultReasonixModel 必须与 config.toml 里 [[providers]] 的 name 完全一致。
	// 它是 provider 名，不是 model 字段值——会话里最终显示成 "provider/model"。
	//
	// v34 教训：这里写死旧模型名 qwen3.8-flash，而 config.json 的 reasonix.model
	// 是空串、config.toml 已换成 qwen3.8-max，于是程序拿旧名字去建会话，
	// reasonix 直接回 unknown model 错误，表现成「点完深度修复，窗口一闪就没」。换模型时这里必须同步改，
	// 或者让用户把 config.json 的 reasonix.model 填上（填了就不走这个默认值）。
	defaultReasonixModel = "qwen3.8-max"
)

// reasonixConfig 定义从 config.json 读取的 reasonix 相关设置。
// 缺省值保证：即使 config.json 里没有这一段，也能正常启动。
type reasonixConfig struct {
	Exe    string `json:"exe"`
	Config string `json:"config"`
	Mode   string `json:"mode"`

	// v1.2 第 6 步：ACP 通道开关。
	//
	// false（缺省）= 老路子：`reasonix run` 开新控制台跑 TUI，审批在控制台里 y/n。
	// true        = 新路子：`reasonix acp` 走 stdio JSON-RPC，审批弹 Win32 窗口。
	//
	// 默认保持 false 是刻意的：v1.1 的 TUI 路径已在 PE 里跑通过，
	// 新通道先让愿意尝鲜的人在 config.json 里显式打开，不做静默切换。
	ACP bool `json:"acp"`

	// Model 只在 ACP 模式下透传给 `--model`；空则用 config.toml 的 default_model。
	Model string `json:"model"`
}

// loadReasonixConfig 从已加载的 appConfig 里取 reasonix 设置，缺省值兜底。
// 注意：这里不重复读文件，appConfig 在启动时已经解析好了。
func loadReasonixConfig() reasonixConfig {
	rc := reasonixConfig{
		Exe:    defaultReasonixExe,
		Config: defaultReasonixConfig,
		Mode:   ModeGuarded,
	}
	if appConfig.Reasonix == nil {
		return rc
	}
	r := appConfig.Reasonix
	if strings.TrimSpace(r.Exe) != "" {
		rc.Exe = strings.TrimSpace(r.Exe)
	}
	if strings.TrimSpace(r.Config) != "" {
		rc.Config = strings.TrimSpace(r.Config)
	}
	if strings.TrimSpace(r.Mode) != "" {
		rc.Mode = strings.TrimSpace(r.Mode)
	}
	rc.Model = strings.TrimSpace(r.Model)
	if rc.Model == "" {
		// 必须补一个缺省值：`reasonix acp` 的 --model 不给的话，
		// session/new 会直接报 model "X" is not configured（v2.37.0 实测）。
		// 这个值要对应 config.toml 里 [[providers]] 的 name。
		rc.Model = defaultReasonixModel
	}
	// ACP 开关必须在这里落到 rc 上，否则 rc.ACP 永远是零值 false，
	// 用户即使在 config.json 里写了 "acp": true 也照样走老 TUI 分支。
	rc.ACP = r.ACP

	// v1.2 发布版：config.json 里写的是相对路径（reasonix/reasonix.exe）。
	// 相对路径必须按 exe 所在目录解析，不能按当前工作目录——
	// 从 PE 快捷方式、开始菜单或别的目录启动时工作目录不一定是程序目录，
	// 那样 os.Stat 会直接报「找不到 Reasonix 程序」。
	rc.Exe = resolveFromExeDir(rc.Exe)
	rc.Config = resolveFromExeDir(rc.Config)
	return rc
}

// resolveFromExeDir 把相对路径拼到 exe 所在目录；绝对路径原样返回。
//
// 拿不到 exe 路径时也原样返回，让 os.Stat 给出原本的错误提示，
// 不做静默兜底（静默兜底会让"配置写错"变成"随机能跑/不能跑"）。
func resolveFromExeDir(p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	exe, err := os.Executable()
	if err != nil {
		return p
	}
	return filepath.Join(filepath.Dir(exe), filepath.FromSlash(p))
}

// rcACPEnabled 报告当前是否走 ACP 通道（stdio JSON-RPC）。
// 只供 UI 文案分流用：ACP 下 reasonix 是隐藏子进程，没有控制台窗口，
// 不能对用户说"到新控制台窗口里看"。
func rcACPEnabled() bool {
	return loadReasonixConfig().ACP
}

// isValidMode 校验权限档位，防止 config.json 写错导致 reasonix 报错退出。
func isValidMode(m string) bool {
	switch m {
	case ModeReadOnly, ModeGuarded, ModeFull:
		return true
	}
	return false
}

// modeDisplayName 返回给用户看的中文档位名。
func modeDisplayName(m string) string {
	switch m {
	case ModeReadOnly:
		return "👁 只读体检"
	case ModeGuarded:
		return "✋ 受限操作"
	case ModeFull:
		return "⚡ 完全授权"
	}
	return m
}

// fullModeNoticeText 是完全模式启动后写进日志/界面的一行说明（v1.3）。
//
// v1.2 时这里是一个二次确认 MessageBox；v1.3 把确认搬进了合并弹窗
// （协议第六章 + 独立红字勾选），所以这里只剩提示文案，不再拦截。
// 保留该函数是为了让"完全模式下黑名单仍生效但有漏网可能"这件事
// 在启动后仍然能被用户看到，而不是只在弹窗里出现过一次。
func fullModeNoticeText(exe, config, workdir string) string {
	var sb strings.Builder
	sb.WriteString("⚠️ 完全授权模式：AI 可不经询问直接执行系统命令。\n")
	sb.WriteString("deny 黑名单规则仍然生效，但按字节大小写匹配，\n")
	sb.WriteString("「Reg Delete」这类混合大小写写法可能漏网。\n")
	if exe != "" {
		sb.WriteString("程序: " + exe + "\n")
	}
	if config != "" {
		sb.WriteString("配置: " + config + "\n")
	}
	if workdir != "" {
		sb.WriteString("工作目录: " + workdir + "\n")
	}
	return sb.String()
}

// launchReasonix 以指定权限档位启动 Reasonix。
//
// 行为约定：
//   - 启动失败：弹错误框说明原因，不静默失败
//   - 完全模式不再在这里二次确认：v1.3 起确认搬到合并弹窗里
//     （协议第六章写明该档真实行为 + 独立的红字勾选），
//     同一个风险问两遍只会让用户条件反射地连点确定，反而更危险
//
// 返回给调用方的是「是否成功发起启动」+ 面向用户的结果文案。
//
// v1.6：多了 images 参数——上一版在这里把用户选的截图丢掉了，
// 深度修复的 AI 完全看不到故障画面，只能靠用户打字描述。现在把
// buildImagePlan 定下来的路径一路传进去，由 prompt.go 拼进提示词。
func launchReasonix(mode string, images []string) (bool, string) {
	if !isValidMode(mode) {
		msg := fmt.Sprintf("权限档位配置错误: %q\n合法值: %s / %s / %s",
			mode, ModeReadOnly, ModeGuarded, ModeFull)
		messageBox("配置错误", msg, 0x10)
		return false, msg
	}

	rc := loadReasonixConfig()
	workdir := reasonixWorkDir()

	// 打不开 exe 时给出可操作的提示，而不是交给系统报一个看不懂的错
	if _, err := os.Stat(rc.Exe); err != nil {
		msg := fmt.Sprintf("找不到 Reasonix 程序:\n%s\n\n请在 config.json 的 reasonix.exe 里填正确路径。", rc.Exe)
		messageBox("启动失败", msg, 0x10)
		return false, msg
	}

	// ===== v1.2 第 6 步：ACP 通道 =====
	// 开了 acp 就改用 stdio JSON-RPC 驱动，审批由 Win32 弹窗接管。
	if rc.ACP {
		return startReasonixACP(rc, mode, workdir, images)
	}

	cmd := exec.Command(rc.Exe, "run",
		"--dir", workdir,
		"--permission-mode", mode,
	)
	cmd.Dir = workdir
	if strings.TrimSpace(rc.Config) != "" {
		// reasonix 支持 --config 指定配置文件；显式传避免读到用户目录里的旧配置
		cmd.Args = append(cmd.Args, "--config", rc.Config)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		// 新控制台窗口：保留逐步直播，用户能看到每一步（V1.2_PLAN.md 第三章要求）
		// syscall 包在 Go 1.20 未导出 CREATE_NEW_CONSOLE，用原始常量 0x00000010
		CreationFlags: 0x00000010,
	}

	if err := cmd.Start(); err != nil {
		msg := fmt.Sprintf("启动 Reasonix 失败:\n%v\n\n常见原因：\n  - exe 路径不对\n  - config.toml 里 [tools.shell] 的 bash 路径不存在\n  - PE 里 TEMP/TMP 指向了不可写的盘", err)
		messageBox("启动失败", msg, 0x10)
		return false, msg
	}
	return true, fmt.Sprintf("已以「%s」模式启动 AI 助手（%s）", modeDisplayName(mode), mode)
}

// reasonixWorkDir 返回 reasonix 的工作目录（会话 cwd）。
//
// v1.4 变更：优先返回【目标系统盘根目录】。
// 原因：这个目录同时被 --workspace-only 当作唯一可写根（tool_environment.go:70-72
// 把 writeRoots 直接覆盖成 []string{root}）。如果沿用"exe 所在目录"，
// 而 exe 装在 PE 内存盘（X:\PE_SmartFixer\），智能体就会被死死锁在 PE 盘里，
// 连目标系统盘都碰不到——那样深度修复等于废掉。
//
// 优先级：目标系统盘根 > exe 所在目录 > 当前目录。
// targetDrive 为空时必须有回退：否则会拼出 ":" 或 ":\" 这种非法路径，
// 导致 reasonix 起不来。调用点 launchReasonix 只会在用户点按钮后触发，
// 那时 targetDrive 早已探测完成，但回退分支仍然保留以防万一。
func reasonixWorkDir() string {
	if d := strings.TrimSpace(targetDrive); d != "" {
		return d + ":\\"
	}
	rc := loadReasonixConfig()
	if dir := filepath.Dir(rc.Exe); dir != "" && dir != "." {
		return dir
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}
