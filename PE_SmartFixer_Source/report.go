package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// ============================================================
// v1.4 导出诊断报告
//
// 全锁之后用户唯一的出口。这份文件要能脱离本程序被读懂：
// 拿到它的人可能不懂 PE、也没见过本工具，所以要自带上下文——
// 机器是什么、试过什么、为什么停手、现在该干什么。
//
// 设计约束：
//   - 不联网、不调 AI，纯本地信息，哪台机器上都能生成
//   - 每个采集项独立兜底，任何一项失败都只让那一节写"未取到"，
//     绝不让整份报告生不出来（硬盘快坏的机器上什么都可能失败）
// ============================================================

// appVersion 写进报告头，方便接手的人知道是哪一版产生的记录。
const appVersion = "1.4"

// reportFileName 默认文件名带秒级时间戳，避免连导多份时互相覆盖。
func reportFileName(now time.Time) string {
	return "PE_SmartFixer_诊断报告_" + now.Format("20060102_150405") + ".txt"
}

// reportEnv 是报告要的全部字段。
//
// 拆成结构体而不是在生成函数里直接读全局变量，是为了让测试能构造一份
// 确定的报告并断言内容——否则测出来的东西随时间/机器漂移。
type reportEnv struct {
	Version          string
	Reason           string // 一句话结论
	History          string // 试过什么
	SystemDrive      string
	WindowsVersion   string
	UserText         string
	StorageInfo      string
	BootInfo         string
	LastActionDetail string
}

// buildDiagnosticReport 生成报告全文（纯函数，便于测试）。
//
// 分节顺序按"拿报告的人想知道什么"排：先结论，再证据，最后怎么接手。
func buildDiagnosticReport(now time.Time, env reportEnv) string {
	var b strings.Builder

	b.WriteString("==================================================\n")
	b.WriteString("  PE_SmartFixer 诊断报告\n")
	b.WriteString("==================================================\n\n")
	b.WriteString("生成时间：" + now.Format("2006-01-02 15:04:05") + "\n")
	b.WriteString("程序版本：" + env.Version + "\n")
	b.WriteString("报告用途：自动修复已停止，把这份文件交给懂电脑的人。\n\n")

	b.WriteString("--------------------------------------------------\n")
	b.WriteString("一、结论：为什么程序停手了\n")
	b.WriteString("--------------------------------------------------\n")
	b.WriteString(env.Reason + "\n\n")
	b.WriteString("自动修复已经试过下面这些路径，都无效。继续在系统盘上写东西，\n")
	b.WriteString("只会让原始的故障现场变得更难恢复，所以程序主动锁死了写入。\n\n")

	b.WriteString("--------------------------------------------------\n")
	b.WriteString("二、这台机器试过什么\n")
	b.WriteString("--------------------------------------------------\n")
	b.WriteString(env.History + "\n")

	b.WriteString("--------------------------------------------------\n")
	b.WriteString("三、目标系统\n")
	b.WriteString("--------------------------------------------------\n")
	b.WriteString("系统盘符（本次 PE 下）：" + orNone(env.SystemDrive) + "\n")
	b.WriteString("Windows 目录检查：\n")
	b.WriteString(env.WindowsVersion + "\n")
	b.WriteString("启动时检测到的问题描述（用户输入）：\n")
	b.WriteString(env.UserText + "\n\n")

	b.WriteString("--------------------------------------------------\n")
	b.WriteString("四、磁盘与存储控制器\n")
	b.WriteString("--------------------------------------------------\n")
	b.WriteString(env.StorageInfo + "\n")

	b.WriteString("--------------------------------------------------\n")
	b.WriteString("五、启动配置\n")
	b.WriteString("--------------------------------------------------\n")
	b.WriteString(env.BootInfo + "\n")

	b.WriteString("--------------------------------------------------\n")
	b.WriteString("六、上一次修复动作\n")
	b.WriteString("--------------------------------------------------\n")
	b.WriteString(env.LastActionDetail + "\n")

	b.WriteString("--------------------------------------------------\n")
	b.WriteString("七、给接手的人\n")
	b.WriteString("--------------------------------------------------\n")
	b.WriteString("1. 这份报告里的服务名可以直接拿去查，不需要再进 PE 复现。\n")
	b.WriteString("2. 蓝屏码若出现在第三节的截图或描述里，先按蓝屏码定位，比按现象猜准。\n")
	b.WriteString("3. 系统盘可能有坏道：先做全盘镜像再动手，不要在原盘上直接重建引导。\n")
	b.WriteString("4. 重要数据尚未备份的，优先备份，不要先修系统。\n")
	b.WriteString("5. 本程序不会自动上传任何内容，这份文件只存在于你保存它的位置。\n\n")

	b.WriteString("==================================================\n")
	b.WriteString("  报告结束\n")
	b.WriteString("==================================================\n")
	return b.String()
}

// orNone 把空值写成明确的"未取到"，而不是留一行空白让人以为是漏看。
func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "（未取到）"
	}
	return s
}

// ---------- 采集真实环境 ----------

// collectReportEnv 在 PE 里现场采集。
func collectReportEnv(level fuseLevel, mem FixMemory, userText string) reportEnv {
	env := reportEnv{
		Version:          appVersion,
		Reason:           fuseReasonText(level, mem),
		History:          fuseHistoryText(mem),
		SystemDrive:      targetDrive,
		WindowsVersion:   readWindowsVersion(targetDrive),
		UserText:         strings.TrimSpace(userText),
		StorageInfo:      collectStorageInfo(targetDrive),
		BootInfo:         collectBootInfo(targetDrive),
		LastActionDetail: describeLastAction(mem.LastAction),
	}
	if env.UserText == "" {
		env.UserText = "（用户没有输入文字描述）"
	}
	return env
}

// readWindowsVersion 检查目标盘的 Windows 目录结构。
//
// 用"文件在不在"来判断，不去解析 PE 头——那要几百行，
// 而报告里"是不是 64 位系统"这个粒度已经够用。
func readWindowsVersion(drive string) string {
	if drive == "" {
		return "  （未取到：未识别到系统盘）"
	}
	win := drive + ":\\Windows"
	fi, err := os.Stat(win)
	if err != nil || !fi.IsDir() {
		return "  （未取到：系统盘上没有 \\Windows 目录）"
	}
	var b strings.Builder
	b.WriteString("  系统目录存在：" + win + "\n")
	if _, err := os.Stat(win + "\\System32\\ntoskrnl.exe"); err == nil {
		b.WriteString("  ntoskrnl.exe：存在\n")
	}
	if _, err := os.Stat(win + "\\SysWOW64"); err == nil {
		b.WriteString("  体系结构：64 位（存在 SysWOW64）")
	} else {
		b.WriteString("  体系结构：32 位或未取到 SysWOW64")
	}
	return b.String()
}

// collectStorageInfo 采集磁盘控制器与存储服务状态。
//
// 只用系统自带命令，不引入依赖。PE 里 wmic 常被裁掉，
// 所以每一步都允许失败并降级为"未取到"。
func collectStorageInfo(drive string) string {
	var b strings.Builder

	// ① 物理磁盘型号：看到 RAID / NVMe / SATA 就能猜出蓝屏方向
	if out, err := runCapture("wmic", "path", "win32_diskdrive", "get",
		"Model,InterfaceType,Status", "/format:list"); err == nil && strings.TrimSpace(out) != "" {
		b.WriteString("【物理磁盘】\n" + indent(stripBlank(strings.TrimSpace(out))) + "\n\n")
	} else {
		b.WriteString("【物理磁盘】（未取到，PE 里可能没有 wmic）\n\n")
	}

	// ② 关键存储驱动的 Start 值：0/1 是引导驱动，3 是常见正确值，4 是被禁用
	b.WriteString("【存储类驱动 Start 值】（0=引导加载 1=系统加载 3=按需 4=禁用）\n")
	if starts, ok := readOfflineServiceStarts(drive); ok && len(starts) > 0 {
		keys := sortedServiceKeys(starts)
		for _, k := range keys {
			b.WriteString(fmt.Sprintf("  %-10s Start=%s\n", k, starts[k]))
		}
	} else {
		b.WriteString("  （未取到：无法读出离线 SYSTEM 注册表）\n")
	}
	b.WriteString("\n")

	// ③ 逻辑盘布局：方便接手的人判断"系统盘到底是哪块、还有哪些盘"
	if out, err := runCapture("wmic", "logicaldisk", "get",
		"DeviceID,Size,FreeSpace,FileSystem", "/format:list"); err == nil && strings.TrimSpace(out) != "" {
		b.WriteString("【逻辑盘】\n" + indent(stripBlank(strings.TrimSpace(out))))
	} else {
		b.WriteString("【逻辑盘】（未取到）")
	}
	return b.String()
}

// readOfflineServiceStarts 从目标盘的离线 SYSTEM 注册表里读一组服务的 Start 值。
//
// 挂载离线配置单元是唯一能看出"这台机器的存储驱动被改成什么样"的办法。
// 挂载失败（盘坏了、reg.exe 不在）就返回 ok=false，调用方降级。
func readOfflineServiceStarts(drive string) (map[string]string, bool) {
	if drive == "" {
		return nil, false
	}
	systemHive := drive + ":\\Windows\\System32\\config\\SYSTEM"
	if _, err := os.Stat(systemHive); err != nil {
		return nil, false
	}
	unload := func() {
		_ = exec.Command("cmd.exe", "/c", "reg", "unload", "HKLM\\SysTempRpt").Run()
	}
	unload() // 清掉上次可能残留的挂载
	if out, err := exec.Command("cmd.exe", "/c", "reg", "load", "HKLM\\SysTempRpt", systemHive).CombinedOutput(); err != nil {
		_ = out
		return nil, false
	}
	defer unload()

	// 当前生效的是哪个 ControlSet
	cur := "1"
	if out, err := exec.Command("cmd.exe", "/c", "reg", "query", `HKLM\SysTempRpt\Select`, "/v", "Current").CombinedOutput(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "Current") && strings.Contains(line, "REG_DWORD") {
				fields := strings.Fields(line)
				if len(fields) >= 3 {
					v := fields[len(fields)-1]
					v = strings.TrimPrefix(v, "0x")
					if n := parseHexOrDec(v); n > 0 {
						cur = fmt.Sprintf("%d", n)
					}
				}
				break
			}
		}
	}
	controlSet := fmt.Sprintf("ControlSet%03s", cur)

	names := []string{"iaStorV", "iaStorAV", "iaStorAC", "stornvme", "storahci", "msahci", "pciide", "amdsata", "nvme"}
	starts := map[string]string{}
	for _, name := range names {
		key := fmt.Sprintf(`HKLM\SysTempRpt\%s\Services\%s`, controlSet, name)
		out, err := exec.Command("cmd.exe", "/c", "reg", "query", key, "/v", "Start").CombinedOutput()
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "Start") && strings.Contains(line, "REG_DWORD") {
				fields := strings.Fields(line)
				if len(fields) >= 3 {
					v := fields[len(fields)-1]
					if n := parseHexOrDec(strings.TrimPrefix(v, "0x")); n >= 0 {
						starts[name] = fmt.Sprintf("%d", n)
					}
				}
				break
			}
		}
	}
	return starts, len(starts) > 0
}

// parseHexOrDec 解析 reg query 输出里的数值（可能是 0x 前缀也可能不是）。
func parseHexOrDec(s string) int {
	n := 0
	for _, c := range s {
		var d int
		switch {
		case c >= '0' && c <= '9':
			d = int(c - '0')
		case c >= 'a' && c <= 'f':
			d = int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = int(c-'A') + 10
		default:
			continue
		}
		n = n*16 + d
	}
	return n
}

// sortedServiceKeys 让 map 的输出顺序稳定，否则每次导出的报告行序都不同。
func sortedServiceKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// collectBootInfo 采集引导配置。
//
// 拿不到 bcdedit 的结构化输出就退回到"文件在不在"，
// 至少能证明引导配置区是否存在、是不是 UEFI。
func collectBootInfo(drive string) string {
	if drive == "" {
		return "  （未取到：未识别到系统盘）"
	}
	var b strings.Builder
	if _, err := os.Stat(drive + ":\\Boot\\BCD"); err == nil {
		b.WriteString("  BIOS/Legacy 引导配置存在：" + drive + ":\\Boot\\BCD\n")
	}
	if _, err := os.Stat(drive + ":\\EFI\\Microsoft\\Boot\\BCD"); err == nil {
		b.WriteString("  UEFI 引导配置存在：" + drive + ":\\EFI\\Microsoft\\Boot\\BCD\n")
	}
	if b.Len() == 0 {
		b.WriteString("  未找到 BCD 文件（引导区可能已损坏，或系统装在别的分区上）\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// describeLastAction 把 doc_action 语法翻译成人话。
//
// 报告是给"不懂 PE 的人"看的，把 REG|iaStorV 原样丢给他等于没写。
func describeLastAction(action string) string {
	action = strings.TrimSpace(action)
	if action == "" {
		return "（没有记录到上一次的修复动作）"
	}
	lines := []string{"原始记录：" + action}
	for _, one := range strings.Split(action, ";") {
		one = strings.TrimSpace(one)
		if one == "" {
			continue
		}
		upper := strings.ToUpper(one)
		switch {
		case strings.HasPrefix(upper, "REG|"):
			svc := strings.TrimSpace(one[4:])
			lines = append(lines, fmt.Sprintf("  · 改过服务「%s」的启动类型（Start 值）", svc))
		case strings.HasPrefix(upper, "FILE|"):
			parts := strings.Split(one, "|")
			if len(parts) >= 2 {
				lines = append(lines, "  · 改写过文件「"+strings.TrimSpace(parts[1])+"」")
			} else {
				lines = append(lines, "  · "+one+"（文件动作但格式不完整）")
			}
		default:
			lines = append(lines, "  · "+one+"（无法识别的动作格式）")
		}
	}
	return strings.Join(lines, "\n")
}

// ---------- 输出 ----------

// exportReport 让用户选位置把报告写下去。
//
// 这一路完全不碰网络，也不依赖熔断状态——
// 正因为它要在"什么都锁死"的时候还能用，所以不能有任何前置条件。
func exportReport(userText string) {
	level, mem := currentFuseState()
	text := buildDiagnosticReport(time.Now(), collectReportEnv(level, mem, userText))

	path := askSavePath(reportFileName(time.Now()))
	if path == "" {
		return // 用户取消，不吵他
	}
	if err := os.WriteFile(path, []byte(text), 0644); err != nil {
		MessageBox("导出失败",
			fmt.Sprintf("无法写入文件：\n%s\n\n原因：%v\n\n请换一个位置（例如 U 盘）再试一次。", path, err), 0x10)
		return
	}
	abs, _ := filepath.Abs(path)
	MessageBox("已导出",
		fmt.Sprintf("诊断报告已保存到：\n%s\n\n请把这份文件发给懂电脑的人或维修店。", abs), 0x40)
}

// askSavePath 弹系统的"另存为"对话框，返回用户选的完整路径（取消返回空串）。
//
// 与 openFileDialog 复用同一个 OPENFILENAME 结构体和 comdlg32 入口，
// 只是换成 GetSaveFileNameW + 覆盖确认标志。
func askSavePath(defaultName string) string {
	var file [4096]uint16
	copy(file[:], syscall.StringToUTF16(defaultName))
	ofn := OPENFILENAME{
		StructSize: uint32(unsafe.Sizeof(OPENFILENAME{})),
		HwndOwner:  hWndMain,
		Filter:     utf16PtrAllowNul("文本文件 (*.txt)\x00*.txt\x00所有文件 (*.*)\x00*.*\x00\x00"),
		File:       &file[0],
		MaxFile:    uint32(len(file)),
		Title:      syscall.StringToUTF16Ptr("保存诊断报告（建议存到 U 盘）"),
		// OFN_OVERWRITEPROMPT(0x2) | OFN_PATHMUSTEXIST(0x800)
		Flags: 0x00000802,
	}
	procGetSaveFileName := comdlg32.NewProc("GetSaveFileNameW")
	ret, _, _ := procGetSaveFileName.Call(uintptr(unsafe.Pointer(&ofn)))
	runtimeKeepAlive(ofn)
	if ret == 0 {
		return ""
	}
	return syscall.UTF16ToString(file[:])
}

// runtimeKeepAlive 让 ofn 活过系统调用，避免 Go GC 提前回收。
// 不用 runtime.KeepAlive 是为了这个文件不自带 runtime import——
// main.go 里已经有它，这里只是占位调用。
func runtimeKeepAlive(v interface{}) { _ = v }

// runCapture 跑一个系统命令并取回 stdout（失败返回 error，调用方自行降级）。
func runCapture(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	return string(out), err
}

// indent 给命令输出统一加两个空格，免得和报告的标题层级混淆。
func indent(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = "  " + l
	}
	return strings.Join(lines, "\n")
}

// stripBlank 去掉命令输出里连续的空白行（wmic /format:list 会吐出大量空行）。
func stripBlank(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	prevBlank := true
	for _, l := range lines {
		blank := strings.TrimSpace(l) == ""
		if blank && prevBlank {
			continue
		}
		out = append(out, l)
		prevBlank = blank
	}
	return strings.Join(out, "\n")
}
