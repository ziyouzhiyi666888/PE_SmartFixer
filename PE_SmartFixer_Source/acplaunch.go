package main

// ACP 会话启动层 —— v1.2 第 6 步的落地部分。
//
// 作用：把 `reasonix run`（控制台 TUI，审批靠 y/n）换成 `reasonix acp`
// （stdio JSON-RPC），审批请求由 ShowPermissionDialog 弹 Win32 窗来接。
//
// 命令行依据 cli/acp.go:38 acpCommand 的真实 flag 表：
//
//	reasonix acp [--model X] [--permission-mode M] [--workspace-only] [--profile P]
//
// 坑（已核对源码）：acp 模式下 **stdout 是协议通道，任何别的东西写进去都会污染帧**。
// reasonix 自己的日志走 stderr，我们这边也不许往它的 stdout 写。

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// acpLaunchConfig 是一次 ACP 会话的启动参数。
type acpLaunchConfig struct {
	Exe        string // reasonix.exe 绝对路径
	ConfigPath string // config.toml（可空）
	WorkDir    string // 会话 cwd
	Mode       string // 三档权限之一
	Model      string // 可空，空则由 config.toml 的 default_model 决定
}

// acpSession 持有一个跑起来的 ACP 会话：进程 + 客户端 + 会话 id。
type acpSession struct {
	cfg     acpLaunchConfig
	cmd     *exec.Cmd
	client  *acpClient
	session string

	mu         sync.Mutex
	closed     bool
	stderrTail []string // 最近若干行 stderr，出错时拼进提示文案

	// onLog 把后台诊断写进界面（主输入框），可为 nil。
	onLog func(string)
}

// acpHandshakeTimeout 是 initialize + session/new 的上限。
// PE 里首次启动要加载配置与模型清单，给足 60 秒；超时说明真的起不来。
const acpHandshakeTimeout = 60 * time.Second

// buildACPEnv 拼出 reasonix acp 子进程的完整环境。
//
// 依据 V1.2_PLAN.md 第七章「7 条环境变量」——这是与用户定过的做法：
// 只维护一份 key（config.json 的 api_key），由主程序注入给子进程，
// 不在 reasonix 侧再配一遍。config.toml 里 api_key_env = "QIANWEN_API_KEY"
// 与之对应，两边必须一致。
//
// ⚠️ 但 v2.37.0 实测：**系统环境变量里的 key 它不读**，报错原文
//
//	"shell environment variables are not read"
//
// 它只认 $REASONIX_HOME/.env 文件。所以真正让 key 生效的是
// ensureReasonixEnvFile()（每次启动会话前把 key 写进那个文件），
// 这里注入 QIANWEN_API_KEY 只是保险（万一某个版本会读环境变量）。
//
// 必须 append(os.Environ(), ...) 而不是只给这几个：只给这几个会丢掉
// SystemRoot / USERPROFILE 等关键变量，程序直接起不来。同名后者覆盖前者。
func buildACPEnv(cfg acpLaunchConfig) []string {
	env := append(os.Environ(), "QIANWEN_API_KEY="+appConfig.APIKey)

	// REASONIX_HOME 是配置文件的位置决定项，不是可选优化。
	// reasonix acp **没有 --config 参数**（实测 flag 表只有 -model/-planner/
	// -profile/-sandbox-bash/-sandbox-network/-workspace-only），
	// 配置固定读 $REASONIX_HOME/config.toml：
	//   internal/contract/config/storage_roots.go:67
	//     {id: RootHome, env: "REASONIX_HOME", ...}
	//   internal/contract/config/paths.go:41,52  userConfigDir()=Home()=Dir(RootHome)
	// 所以 cfg.ConfigPath 存的是 "…\\reasonix\\config.toml"，这里取它的目录。
	// 不设它，reasonix 会去 %APPDATA%\\reasonix 找，读不到我们的 provider 配置。
	//
	if p := strings.TrimSpace(cfg.ConfigPath); p != "" {
		if dir := filepath.Dir(p); dir != "" && dir != "." {
			env = append(env, "REASONIX_HOME="+dir)
			env = append(env, reasonixWritableEnv(dir)...)
		}
	}

	// 便携 Git Bash 的命令必须能被 shell 工具找到。
	//
	// 依据（v2.37.0 + 随包便携 bash 实测）：软件目录下 bash\ 里有两层
	//   bash\bin\     只有 bash.exe / git.exe / sh.exe 三个
	//   bash\usr\bin\ 366 个，ls / head / cat / printf / mkdir 全在这
	// 只把 bash 目录本身交给 reasonix 时，它内部的 PATH 里没有 usr\bin，
	// 于是 AI 想用 `ls` / `head` 探路时全部落空。真实会话里 AI 的原话是
	//   "coreutils 在" … "head 都不可用" … "ls 有意思"
	// 结果是它连自己在哪个目录都判断不出来，思考几分钟后什么都不做。
	//
	// 配置文件的 [tools.shell] 不可靠：启动日志里长期有
	//   warning: config upgrade failed: lock config edits: … Access is denied
	// 配置升级失败时这一段可能压根没被读进去。所以这里从环境上兜底：
	// 把两个目录都塞到 PATH 最前面，不管它最终执行哪个 bash，命令都找得到。
	if dirs := portableBashDirs(); len(dirs) > 0 {
		env = append(env, "PATH="+strings.Join(dirs, ";")+";"+os.Getenv("PATH"))
	}
	return env
}

// portableBashDirs 返回随包便携 bash 里"命令实际所在"的目录，按优先级排。
//
// 目录跟随主程序所在位置（PE 里盘符会变，不能写死盘符）：先看主程序旁边的
// bash\usr\bin 与 bash\bin；主程序目录里没有（例如开发时从别处启动）再退回
// 当前工作目录找一次。都没有时返回空，调用方保持原 PATH 不动。
func portableBashDirs() []string {
	var roots []string
	if exe, err := os.Executable(); err == nil {
		roots = append(roots, filepath.Dir(exe))
	}
	if wd, err := os.Getwd(); err == nil {
		roots = append(roots, wd)
	}
	for _, root := range roots {
		var dirs []string
		for _, sub := range []string{
			filepath.Join("bash", "usr", "bin"),
			filepath.Join("bash", "bin"),
		} {
			p := filepath.Join(root, sub)
			if fi, statErr := os.Stat(p); statErr == nil && fi.IsDir() {
				dirs = append(dirs, p)
			}
		}
		if len(dirs) > 0 {
			return dirs
		}
	}
	return nil
}

// reasonixWritableEnv 把 Reasonix 所有"默认落在用户目录"的可写路径
// 重定向到它自己的目录（home）下。
//
// ⚠️ 这不是优化，是 PE 里能不能用的前提。三条实测依据（v2.37.0 真进程）：
//
//  1. 临时目录：Reasonix 在 os.TempDir() 下建 reasonix-session-tmp-xxx
//     （internal/state/sessiontemp/manager.go tempRoot() 只读 TEMP）。
//     PE 里 TEMP 常指向 X:\Windows\Temp 或不可写的 C:\Windows\Temp，
//     实测报 `open C:\Windows\Temp: Access is denied` 后所有 shell 调用失败。
//
//  2. 工作区写锁：shell 工具每次执行前要在
//     %LOCALAPPDATA%\reasonix\workspace-leases\ 下申请一个 lease。
//     实测写不进去时**每一个命令都失败**，报
//     `acquire workspace write lease: ... Access is denied`，
//     而且 Reasonix 会静默改用旁路手段（读 /proc/registry/...）绕过，
//     用户看到的只是"命令没执行"，完全不知道权限出了问题。
//
//  3. 会话与缓存：sessions/ cache/ 默认也在 %LOCALAPPDATA%，
//     PE 里那个盘是内存盘，写进去重启即失效，且不保证有权限。
//
// 所以这里把 TEMP/TMP/LOCALAPPDATA/APPDATA 全部指到 home 目录。
// home 是 exe 同级目录（PE 里通常在 X:\Program Files\PE_SmartFixer\reasonix），
// 一定可写——程序能启动就说明这个目录可写。
//
// 顺序很重要：同名变量后者覆盖前者，所以这四条必须追加在 os.Environ() 之后。
func reasonixWritableEnv(home string) []string {
	return []string{
		"TEMP=" + home,
		"TMP=" + home,
		"LOCALAPPDATA=" + home,
		"APPDATA=" + home,
	}
}

// ensureReasonixEnvFile 把 config.json 里的 api_key 写进 $REASONIX_HOME/.env。
//
// 为什么必须这么做（v2.37.0 实测，不是推测）：
//
//	$ reasonix run "hi"            → error: provider "X": no stored key for
//	                                 QIANWEN_API_KEY in …\.env; run 'reasonix setup'
//	$ reasonix acp … session/new   → error: model "X" has no API key:
//	                                 add QIANWEN_API_KEY=<key> to …\.env or run
//	                                 `reasonix setup` (shell environment variables are not read)
//
// 也就是说 reasonix 只认它自己目录下的 .env，不认我们注入的环境变量。
// 而用户只该填一次 key（软件自己的 config.json），所以由程序来同步这份 .env。
//
// 失败不阻断启动：写不进去时让 reasonix 自己报错，报错文案里会指明缺什么，
// 比在这里吞掉错误再抛一个含糊的"启动失败"更有用。
func ensureReasonixEnvFile(cfg acpLaunchConfig) error {
	key := strings.TrimSpace(appConfig.APIKey)
	if key == "" || isPlaceholderAPIKey(key) {
		return fmt.Errorf("config.json 里的 api_key 还没填（当前是占位符），Reasonix 无法调用模型")
	}
	p := strings.TrimSpace(cfg.ConfigPath)
	if p == "" {
		return fmt.Errorf("未配置 reasonix.config，无法定位 .env 位置")
	}
	dir := filepath.Dir(p)
	if dir == "" || dir == "." {
		return fmt.Errorf("reasonix.config 路径无法取目录: %s", p)
	}
	envPath := filepath.Join(dir, ".env")

	// 保留用户可能手工写进去的其它变量，只覆盖我们这一行。
	lines := []string{}
	if b, err := os.ReadFile(envPath); err == nil {
		for _, ln := range strings.Split(string(b), "\n") {
			t := strings.TrimSpace(ln)
			if t == "" || strings.HasPrefix(t, "QIANWEN_API_KEY=") {
				continue
			}
			lines = append(lines, ln)
		}
	}
	lines = append(lines, "QIANWEN_API_KEY="+key)
	if err := os.WriteFile(envPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		return fmt.Errorf("写 Reasonix 凭据文件失败:\n%s\n%v", envPath, err)
	}
	return nil
}

// isPlaceholderAPIKey 判断 key 是不是还停在示例值上。
//
// config.json 出厂带的是「你的百炼api key」这种中文占位符，直接拿去请求
// 只会得到 401，但错误信息会很含糊（说 key 无效），不如提前拦下说清楚。
func isPlaceholderAPIKey(k string) bool {
	k = strings.TrimSpace(k)
	if k == "" {
		return true
	}
	for _, marker := range []string{"你的", "填入", "请填写", "YOUR_", "xxx", "XXX"} {
		if strings.Contains(k, marker) {
			return true
		}
	}
	return false
}

// buildACPArgs 拼出 reasonix acp 的启动参数。
//
// 抽成独立函数是为了能单测——原先这些 append 直接写在 startACPSession 里，
// 紧挨着 exec.Command，无法在不真起进程的情况下验证。
func buildACPArgs(cfg acpLaunchConfig) []string {
	args := []string{"acp"}
	// --model 是必须的：不给它，session/new 会报
	//   model "X" is not configured
	// （v2.37.0 实测。注意它要的是 config.toml 里 [[providers]] 的 name，
	//  不是 model 字段——providers 的 name 就是 "qwen3.8-flash"，
	//  会话里最终拿到的 modelId 是 "qwen3.8-flash/qwen3.8-flash" 这种 provider/model 形式。）
	if m := strings.TrimSpace(cfg.Model); m != "" {
		args = append(args, "--model", m)
	}
	// ⚠️ 这里**不再传 --permission-mode**。
	//
	// v2.37.0 的 `reasonix acp` 根本没有这个 flag（_rx_src 的 2.51.0 有，
	// 但手上的 exe 是 2.37.0，版本不一致，不能照源码推）。
	// 传了不但不生效，还会因为 flag 未定义直接退出。
	// 权限改用 ACP 协议的 session/set_config_option 设置，见 startACPSession。
	//
	// v1.4：范围锁死。三个档位一律加，与权限档位正交——
	// 档位管"问不问"，这个管"能写到哪里"，互不替代。
	//
	// 出处 internal/frontend/cli/acp.go:46：
	//   "ignore configured extra write roots and confine writes to the session cwd"
	// 生效点 internal/assembly/boot/tool_environment.go:70-72：
	//   writeRoots 被覆盖成 []string{root}，allowWriteRoots 被置 nil。
	//
	// 边界（必须清楚，否则会误以为它是万能锁）：
	//   ✅ 普通文件读写：按路径判定，锁得住
	//   ❌ 注册表（reg add/delete）、分区表（diskpart）、BCD/UEFI（bcdedit）、
	//      进程服务（sc/taskkill）：不走文件路径，这条参数管不到，
	//      只能靠档位审批与 permissions.deny 兜底
	args = append(args, "--workspace-only")
	return args
}

// startACPSession 启动 reasonix acp 并完成握手。
//
// 失败时返回的 error 已经包含「可操作」的原因（stderr 尾巴），
// 调用方直接 messageBox 即可，不需要再拼一遍。
func startACPSession(cfg acpLaunchConfig, onUpdate func(acpSessionUpdate)) (*acpSession, error) {
	if strings.TrimSpace(cfg.Exe) == "" {
		return nil, fmt.Errorf("未配置 reasonix.exe 路径")
	}
	if _, err := os.Stat(cfg.Exe); err != nil {
		return nil, fmt.Errorf("找不到 Reasonix 程序:\n%s", cfg.Exe)
	}

	// key 必须先落到 reasonix 自己的 .env 里，否则 session/new 会以
	// "model X is not configured" 的形式报错——那句提示具有严重误导性，
	// 看起来像模型配错了，实际是没 key。
	if err := ensureReasonixEnvFile(cfg); err != nil {
		acpDiag("ensureReasonixEnvFile 失败: %v", err)
		return nil, err
	}
	acpDiag("启动 ACP: exe=%s workdir=%s mode=%s", cfg.Exe, cfg.WorkDir, cfg.Mode)

	args := buildACPArgs(cfg)

	cmd := exec.Command(cfg.Exe, args...)
	cmd.Dir = cfg.WorkDir
	cmd.Env = buildACPEnv(cfg)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("建立 stdin 管道失败: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("建立 stdout 管道失败: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("建立 stderr 管道失败: %w", err)
	}

	if err := cmd.Start(); err != nil {
		acpDiag("cmd.Start 失败: %v", err)
		return nil, fmt.Errorf("启动 Reasonix(ACP) 失败:\n%v\n\n常见原因：\n  - exe 路径不对\n  - config.toml 里 [tools.shell] 的 bash 路径不存在\n  - PE 里 TEMP/TMP 指向了不可写的盘", err)
	}

	s := &acpSession{cfg: cfg, cmd: cmd, onLog: acpDiagToUI}
	s.client = newACPClient(stdout, stdin)
	s.client.onUpdate = onUpdate
	s.client.onPermission = func(p acpPermissionParams) acpPermissionOutcome {
		// 读循环里同步弹窗：用户不做决定，agent 就不会往下走（模态语义）
		out := ShowPermissionDialog(p)
		s.note(fmt.Sprintf("[授权] %s → %s",
			acpPermissionToolTitle(p), describeChosenOption(out, p.Options)))
		return out
	}
	s.client.Start()

	// stderr 必须持续排空，否则 reasonix 写满管道会被阻塞（经典死锁）
	go s.drainStderr(stderr)

	ctx, cancel := context.WithTimeout(context.Background(), acpHandshakeTimeout)
	defer cancel()

	// 握手阶段看门狗：超时前每秒留一行心跳，日志里能看出到底卡在哪一步。
	handshakeDone := make(chan struct{})
	go func() {
		t0 := time.Now()
		tk := time.NewTicker(time.Second)
		defer tk.Stop()
		for {
			select {
			case <-handshakeDone:
				acpDiag("握手阶段耗时 %.1fs", time.Since(t0).Seconds())
				return
			case <-tk.C:
				acpDiag("握手等待中… %.0fs", time.Since(t0).Seconds())
				if s.onLog != nil {
					s.onLog(fmt.Sprintf("[系统提示] AI 助手正在启动，已等 %.0f 秒…\n", time.Since(t0).Seconds()))
				}
			}
		}
	}()

	if _, err := s.client.Initialize(ctx); err != nil {
		s.killGraceful()
		acpDiag("握手失败: %v", err)
		return nil, fmt.Errorf("ACP 握手失败: %v\n%s", err, s.stderrSummary())
	}
	acpDiag("握手完成")
	sid, err := s.client.NewSession(ctx, cfg.WorkDir)
	if err != nil {
		s.killGraceful()
		acpDiag("创建会话失败: %v", err)
		return nil, fmt.Errorf("创建 ACP 会话失败: %v\n%s", err, s.stderrSummary())
	}
	s.session = sid

	// 权限档位：靠 ACP 协议设，不靠启动参数（v2.37.0 的 acp 子命令没有
	// --permission-mode，见 buildACPArgs 注释）。
	//
	// 这一步失败必须直接放弃启动，不能"设不上就按默认跑"——
	// 默认值是 ask，但如果哪天默认值变了，静默降级会变成静默放开权限，
	// 那是这个程序最不该犯的错。
	approval := acpToolApproval(cfg.Mode)
	if err := s.client.SetConfigOption(ctx, sid, "tool_approval", approval); err != nil {
		acpDiag("下发档位失败: %v", err)
		s.killGraceful()
		return nil, fmt.Errorf("设置权限档位失败（tool_approval=%s）: %v\n%s", approval, err, s.stderrSummary())
	}
	close(handshakeDone)
	acpDiag("档位已下发 mode=%s approval=%s sessionId=%s", cfg.Mode, approval, sid)
	s.note(fmt.Sprintf("[权限] 档位 %s → tool_approval=%s", modeDisplayName(cfg.Mode), approval))

	return s, nil
}

// Prompt 发一轮用户输入，阻塞直到这一轮结束；返回 stopReason。
// images 是随本轮一起发出去的图片内容块（v1.10 读图），可以为空。
func (s *acpSession) Prompt(ctx context.Context, text string, images []acpImageBlock) (string, error) {
	if strings.TrimSpace(s.session) == "" {
		return "", fmt.Errorf("会话尚未建立")
	}
	return s.client.Prompt(ctx, s.session, text, images)
}

// Cancel 请求取消当前一轮。
func (s *acpSession) Cancel() error {
	if strings.TrimSpace(s.session) == "" {
		return nil
	}
	return s.client.Cancel(s.session)
}

// Close 结束会话：先礼后兵 —— 关 stdin 让对端正常退出，超时再强杀。
func (s *acpSession) Close(timeout time.Duration) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()

	s.client.Close()
	if s.cmd != nil && s.cmd.Process != nil {
		// 关掉 stdin（= client 的 out）会让 acp 侧读到 EOF 并自己退出
		_ = s.cmd.Process.Signal(os.Interrupt)
	}

	done := make(chan struct{})
	go func() {
		if s.cmd != nil {
			_ = s.cmd.Wait()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		if s.cmd != nil && s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		<-done
	}
}

// kill 是出错路径上的立即收尾，不等待。
func (s *acpSession) kill() {
	s.client.Close()
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
		_, _ = s.cmd.Process.Wait()
	}
}

// killGraceful 是 kill 的「先让 stderr 读完再收尸」版本。
//
// 握手失败时进程往往已经自己退出了，此时 cmd.Wait 会把 stdout/stderr 管道关掉，
// 紧接着的 drainStderr 就读到 "file already closed"，reasonix 真正留下的那几行
// 报错反而丢失。这里先等进程退出、留出排空窗口，再关客户端。
func (s *acpSession) killGraceful() {
	if s.cmd != nil && s.cmd.Process != nil {
		time.Sleep(300 * time.Millisecond)
		_ = s.cmd.Process.Kill()
		_, _ = s.cmd.Process.Wait()
	}
	time.Sleep(200 * time.Millisecond)
	s.client.Close()
}

// drainStderr 持续读 stderr，保留尾巴用于报错。
//
// 每一行都同步落 acp_diag.log 并回显到界面：reasonix 出问题只会说在 stderr，
// 以前这些字被吞在内存里、只有返回 error 时才被看见，导致「启动了但没反应」
// 这种故障无从定位（v33 实测只留下「启动 ACP」一行）。
func (s *acpSession) drainStderr(r io.Reader) {
	br := bufio.NewReaderSize(r, 32<<10)
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			t := strings.TrimRight(line, "\r\n")
			if t != "" {
				s.note(t)
				acpDiag("[stderr] %s", t)
				if s.onLog != nil {
					s.onLog("[reasonix] " + t + "\n")
				}
			}
		}
		if err != nil {
			acpDiag("[stderr] 读取结束: %v", err)
			return
		}
	}
}

// note 把一行诊断信息追加到尾巴（最多 40 行）。
func (s *acpSession) note(line string) {
	if strings.TrimSpace(line) == "" {
		return
	}
	s.mu.Lock()
	s.stderrTail = append(s.stderrTail, line)
	if len(s.stderrTail) > 40 {
		s.stderrTail = s.stderrTail[len(s.stderrTail)-40:]
	}
	s.mu.Unlock()
}

// stderrSummary 把最近的 stderr 拼成一段用于弹窗的说明。
func (s *acpSession) stderrSummary() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.stderrTail) == 0 {
		return "（没有更多诊断信息）"
	}
	start := 0
	if len(s.stderrTail) > 8 {
		start = len(s.stderrTail) - 8
	}
	return "最近的日志：\n" + strings.Join(s.stderrTail[start:], "\n")
}

// acpPermissionToolTitle 取审批请求里最能说明「要干什么」的一行。
func acpPermissionToolTitle(p acpPermissionParams) string {
	if t := strings.TrimSpace(p.ToolCall.Title); t != "" {
		return t
	}
	if n := strings.TrimSpace(p.ToolCall.Name); n != "" {
		return n
	}
	return "未知操作"
}

// ---------- 与主界面接线 ----------

var (
	acpSessionMu sync.Mutex
	gACPSession  *acpSession
)

// currentEditText 读主输入框当前内容；提示文字视为空。
func currentEditText() string {
	// 注意：这里会把「还没被清掉的提示文字」原样返回，
	// 需要「用户真正写了什么」请用 readUserEditText。
	if hEdit == 0 {
		return ""
	}
	buf := make([]uint16, 4096)
	procGetWindowText.Call(hEdit, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	s := syscall.UTF16ToString(buf)
	if s == editHintText {
		return ""
	}
	return s
}

// shutdownACPSession 在程序退出时收尾（WM_DESTROY 里调）。
func shutdownACPSession() {
	acpSessionMu.Lock()
	s := gACPSession
	gACPSession = nil
	acpSessionMu.Unlock()
	if s != nil {
		s.Close(3 * time.Second)
	}
}

// startReasonixACP 启动 ACP 模式的 reasonix，立刻返回，实际工作在后台跑。
//
// 为什么必须异步：ACP 一轮对话可能是几十秒到几分钟，而且中途会弹审批窗。
// 卡在 WM_COMMAND 里会让主界面完全失去响应（连"取消"都点不了）。
func startReasonixACP(rc reasonixConfig, mode, workdir string, images []string) (bool, string) {
	userText := strings.TrimSpace(readUserEditText())
	if userText == "" {
		msg := "请先在输入框里写清楚要修什么问题，再启动 AI 助手。\n\nACP 模式是把你的描述直接作为第一轮指令发给 AI，没有描述它无从下手。"
		messageBox("还没输入问题描述", msg, 0x30)
		return false, msg
	}

	// v1.10：先把图读成内容块。读不出来的（格式不认、太大、读不动）不进块，
	// 但它们仍然会出现在提示词的路径清单里，模型至少知道"用户拍过这张图"。
	// 注意顺序：必须在拼提示词之前算好，因为提示词里要按"发没发出去"换文案。
	imgBlocks, imgUsed, imgSkipped := buildACPImageBlocks(images)
	if notice := imageAttachNotice(imgUsed, imgSkipped); notice != "" {
		acpDiag("%s", notice)
	}

	// v1.6：提示词在这里一次性拼好。图片、盘符、系统版本、病历都是"变量"，
	// 拼装逻辑全在 prompt.go 里，可单测。这里只负责把数据凑齐。
	prompt := buildDeepPromptWithCrash(
		userText,
		imagePromptInfoAttached(images, len(imgBlocks) > 0),
		mode,
		targetDrive,
		readWindowsVersion(targetDrive),
		loadFixMemoryForPrompt(),
		scanCrashesForPrompt(targetDrive),
	)

	// 同一时刻只允许一个 ACP 会话，避免两轮对话抢同一个工作目录
	acpSessionMu.Lock()
	if gACPSession != nil {
		acpSessionMu.Unlock()
		msg := "已有一个 AI 助手会话在运行，请等它结束或先关闭。"
		messageBox("会话已存在", msg, 0x30)
		return false, msg
	}
	acpSessionMu.Unlock()

	cfg := acpLaunchConfig{
		Exe:        rc.Exe,
		ConfigPath: rc.Config,
		WorkDir:    workdir,
		Mode:       mode,
		Model:      rc.Model,
	}

	appendEditText("\n\n[系统提示] 正在建立 AI 助手会话（ACP 通道）…\n")

	// v1.4：深度修复被拉起一次就记一次，不看它成没成。
	// 放在这里而不是 startACPSession 里，是因为底层进程可能握手失败根本没起来，
	// 但用户"这次尝试"已经发生了——他点了、等了一会儿、又回来了。
	recordAgentLaunch()

	// 这一轮的全部可统计状态。UI 线程只读，ACP 读循环只写，
	// 所以所有读写都走 deepRunMu。
	run := &deepRunState{
		stats: deepRunStats{
			StartedAt: time.Now(),
			Mode:      mode,
			WorkDir:   workdir,
		},
	}

	// v1.11：申请单办公室。只读档不设 —— 那一档程序层拒绝一切写操作，
	// 受理申请单等于骗 AI"能改"，最后只会多一次白跑。
	if mode != ModeReadOnly {
		setRegOffice(newRegOffice(targetDrive, true))
	} else {
		clearRegOffice()
	}

	// ① 先弹「进行中」小窗：它是非模态的，用户可以把窗口挪开继续用主界面。
	// 它跑在自己的 goroutine 里，因为 ShowProgressWindow 内部是阻塞的消息循环。
	go func() {
		defer func() {
			// 进行中窗只负责「进行中」这一态；结束态由下面另弹。
			_ = recover()
		}()
		ShowProgressWindow("🔧 深度修复进行中", func() string {
			return deepProgressRunningText(run.snapshot())
		}, false, func() {
			// 用户点了【中断会话】：真正取消在下面收到 Stopping 后做
			run.markInterrupted()
		})
	}()

	go func() {
		lastKind := ""
		sess, err := startACPSession(cfg, func(u acpSessionUpdate) {
			run.onUpdate(u)
			switch u.Kind {
			case "message":
				acpDiag("[回答] %s", truncRunes(u.Text, 400))
				appendEditText(u.Text)
				// v1.11：AI 的正式回答里可能夹着改注册表的申请单。
				// 攒够一段就试着受理：解析 → 读旧值 → 备份 → 弹窗 → 写 → 读回。
				// 受理结果必须回给 AI（作为工具结果），否则它以为还在等，
				// 会自己再试一遍 reg add，然后撞上 deny 白跑一轮。
				if office := currentRegOffice(); office != nil {
					if fb, handled := office.feed(u.Text, false); handled {
						appendEditText("\n\n[系统] " + oneLine(fb) + "\n\n")
						acpDiag("[申请单] 回给 AI：%s", truncRunes(fb, 400))
						injectToolResult(fb)
					}
				}
			case "thought":
				acpDiag("[思考] %s", truncRunes(u.Text, 400))
				// 思考是流式分片吐出来的，逐片加前缀会把一句话切成一堆碎片，
				// 所以只在「从别类切回思考」时打一次前缀，后续分片直接续上。
				if lastKind != "thought" {
					appendEditText("\n[思考] ")
				}
				appendEditText(u.Text)
			case "tool":
				// v1.11：AI 开始动手了，说明它的话已经说完，这时候把攒着的
				// 半段回复再扫一次（流式输出末尾常常没有独立的一段）。
				if office := currentRegOffice(); office != nil {
					if fb, handled := office.feed("", true); handled {
						appendEditText("\n\n[系统] " + oneLine(fb) + "\n\n")
						acpDiag("[申请单] 回给 AI：%s", truncRunes(fb, 400))
						injectToolResult(fb)
					}
				}
				if u.Text != "" {
					acpDiag("[工具] %s", truncRunes(u.Text, 400))
					appendEditText("\n[工具] " + u.Text + "\n")
				}
			}
			lastKind = u.Kind
		})
		if err != nil {
			run.markFailed(err)
			CloseProgressWindow()
			setEditText("[ACP 启动失败] " + err.Error())
			showDeepFailureWindow(run)
			messageBox("启动失败", err.Error(), 0x10)
			return
		}

		acpSessionMu.Lock()
		gACPSession = sess
		acpSessionMu.Unlock()

		appendEditText("[系统提示] 会话已建立，开始执行。每个需要授权的操作都会弹窗询问。\n\n")

		// 一轮对话的上限给 30 分钟：PE 里排查+修复本来就慢，
		// 但也不能无限等（进程僵死时用户至少能拿到超时提示）。
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()

		// 用户点了小窗里的【中断会话】→ 发 session/cancel。
		// 用独立 goroutine 轮询，因为 Prompt 是阻塞的，主流程里插不进检查。
		cancelWatch := make(chan struct{})
		go func() {
			ticker := time.NewTicker(500 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-cancelWatch:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					if ProgressWindowStopping() {
						_ = sess.Cancel()
						run.markInterrupted()
						cancel()
						return
					}
				}
			}
		}()

		reason, err := sess.Prompt(ctx, prompt, imgBlocks)
		close(cancelWatch)
		acpDiag("Prompt 返回 reason=%q err=%v ctxErr=%v", reason, err, ctx.Err())

		timedOut := err != nil && ctx.Err() == context.DeadlineExceeded
		run.markEnded(reason, err)

		// v1.11：AI 最后一句话里如果还夹着没受理的申请单，收尾前补一次。
		if office := currentRegOffice(); office != nil {
			if fb, handled := office.feed("", true); handled {
				appendEditText("\n\n[系统] " + oneLine(fb) + "\n\n")
				acpDiag("[申请单] 收尾补受理：%s", truncRunes(fb, 400))
			}
			office.snapshotRegResults(&run.stats)
		}

		if err != nil {
			appendEditText(fmt.Sprintf("\n\n[本轮异常结束] %v\n", err))
		} else {
			appendEditText("\n\n[本轮结束] " + deepStopReasonLabel(reason) + "\n")
		}

		acpSessionMu.Lock()
		if gACPSession == sess {
			gACPSession = nil
		}
		acpSessionMu.Unlock()
		sess.Close(5 * time.Second)
		clearRegOffice()

		// ② ③ 收尾窗：先关掉「进行中」，再按结果弹「结束」或「失败/超时」。
		// 这两个是模态的，用户不点掉就一直留着——那是刻意的：
		// 「跑完了改了什么」不该滑过去。
		CloseProgressWindow()
		phase := run.finishPhase(timedOut)
		if phase == deepPhaseCancelled {
			showDeepCancelledWindow(run)
		} else if phase == deepPhaseDone {
			showDeepDoneWindow(run)
		} else {
			showDeepFailureWindow(run)
		}
	}()

	return true, "已以「" + modeDisplayName(mode) + "」模式启动 AI 助手（ACP 通道，授权走弹窗）"
}

// injectToolResult 把程序自己的执行结果当成一条工具返回喂回给 AI。
//
// 为什么这么做：申请单是 AI 写的，但真正执行的是程序。如果程序改完
// 不告诉它，AI 会以为申请单没落地，自己再去敲 reg add，撞上 deny 白跑，
// 最后在收尾窗里报一句"已阻塞"，用户看到的是"明明改了却说没改"。
//
// 这里走的是 ACP 的 session/prompt（作为新的一轮 user 消息），不是伪造
// 工具调用——协议里用户侧只能发 prompt，伪装 tool_call 会污染它自己的记录。
func injectToolResult(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	acpSessionMu.Lock()
	sess := gACPSession
	acpSessionMu.Unlock()
	if sess == nil {
		return
	}
	// 单独 goroutine：这条 prompt 要等 AI 把话说完才会返回，
	// 在读循环里同步调用等于自己等自己，必死锁。
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if _, err := sess.Prompt(ctx, "[程序回执]\n"+text, nil); err != nil {
			acpDiag("[申请单] 回执投递失败：%v", err)
		}
	}()
}

// deepRunState 是一轮深度修复的共享状态，带锁。
//
// 两把 goroutine 同时碰它：ACP 读循环写 stats，UI goroutine 读 snapshot()。
type deepRunState struct {
	mu    sync.Mutex
	stats deepRunStats
}

func (r *deepRunState) snapshot() deepRunStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stats
}

// onUpdate 从 ACP 通知里累计我们数得准的计数。
func (r *deepRunState) onUpdate(u acpSessionUpdate) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch u.Kind {
	case "message":
		r.stats.Messages++
	case "tool":
		r.stats.ToolCalls++
		// reasonix 把「被权限规则拦下」作为工具结果文本吐回来（前缀 blocked:），
		// 记下来供收尾窗使用——不然 AI 只报一句「已阻塞」，用户无处可查。
		if note := deepBlockedNote(u.Text); note != "" {
			r.stats.LastBlockedNote = note
		}
		if deepIsWriteTool(u.ToolKind) {
			r.stats.WriteCalls++
		}
	}
}

func (r *deepRunState) markInterrupted() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stats.Interrupted = true
}

func (r *deepRunState) markFailed(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stats.Err = err
	r.stats.EndedAt = time.Now()
}

func (r *deepRunState) markEnded(reason string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stats.StopReason = reason
	r.stats.Err = err
	r.stats.EndedAt = time.Now()
}

func (r *deepRunState) finishPhase(timedOut bool) deepPhase {
	return deepProgressClassify(r.snapshot(), timedOut)
}

// ---------- 三个收尾窗的薄封装（UI 线程外调用安全） ----------

func showDeepDoneWindow(run *deepRunState) {
	st := run.snapshot()
	ShowProgressWindow("🔧 深度修复已结束",
		func() string { return deepProgressText(deepPhaseDone, st) }, true, nil)
}

func showDeepCancelledWindow(run *deepRunState) {
	st := run.snapshot()
	ShowProgressWindow("🔧 深度修复已中断",
		func() string { return deepProgressText(deepPhaseCancelled, st) }, true, nil)
}

func showDeepFailureWindow(run *deepRunState) {
	st := run.snapshot()
	timedOut := st.Err != nil && strings.Contains(st.Err.Error(), "deadline exceeded")
	phase := deepPhaseFailed
	if timedOut {
		phase = deepPhaseTimeout
	}
	ShowProgressWindow(deepProgressTitle(phase),
		func() string { return deepProgressText(phase, st) }, true, nil)
}

// loadFixMemoryForPrompt 读长期记忆给提示词用。
//
// 读失败（文件不存在/损坏）就返回零值，不能让"读不到病历"阻止深度修复启动——
// 病历是锦上添花的信息，不是启动前提。
func loadFixMemoryForPrompt() FixMemory {
	data, err := os.ReadFile(fixMemoryPath())
	if err != nil {
		return FixMemory{}
	}
	mem, err := parseFixMemory(data)
	if err != nil {
		return FixMemory{}
	}
	return mem
}

// scanCrashesForPrompt 查目标盘的崩溃记录给提示词用。
//
// 和 loadFixMemoryForPrompt 一个态度：读不到就让这一段消失，绝不让
// "查崩溃记录"这件事妨碍深度修复启动。区别在于——查过但没查到也要留下
// 一句说明，否则模型会把"没提到"当成"程序没查"从而自己编。
func scanCrashesForPrompt(targetDrive string) crashInfo {
	d := strings.TrimSpace(targetDrive)
	if d == "" {
		return crashInfo{Reason: "没有识别出目标系统盘，转储目录无从查起"}
	}
	ci := scanCrashes(d, time.Now())
	ci.Evtx = scanEvtxBugChecks(d)
	if len(ci.Evtx) == 0 {
		ci.EvtxMissing = evtxMissingSection(d)
	}
	return ci
}

// truncRunes 按字符（不是字节）截断，避免把中文/emoji 切成半个字。
func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
