package main

// v1.11 申请单的"动手"部分：挂载目标系统的注册表 → 读旧值 → 存备份 → 写新值 → 读回确认。
//
// 与 registry.go 里 FixRegistryOffline 的区别：
//   - FixRegistryOffline 是给常规诊断用的，服务名由白名单指令给定，新值写死 0，不读回；
//   - 这里的新值和键名来自 AI 的申请单，必须逐条校验、存旧值、写完读回。
//
// 每一次执行都在自己的挂载实例上完成：挂上 → 读 → 备份 → 写 → 读回 → 卸载。
// 故意做成"一次一个键"，因为挂载期间改多个键，中途失败就说不清改了哪些。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// regExecTimeout 单条 reg 命令的超时。PE 里磁盘慢，5 秒对 query 够、对 add 也够；
// 超时就当失败处理——宁可报没改成，也不能让程序假死。
const regExecTimeout = 8 * time.Second

// regSysTemp 是离线挂载点。必须与 rewriteRegForOfflineSafe 改写出的路径一致。
const regSysTemp = `HKLM\SysTemp`

// errRegDeclined 表示用户在弹窗里点了「不改」。
//
// 用哨兵错误而不是布尔返回值，是因为调用方本来就只关心 error；
// 单独一个值让"用户自己拒绝"和"改失败了"在收尾窗里能分开说。
var errRegDeclined = errors.New("用户选择不改")

// regRun 跑一条 reg.exe 命令，返回合并输出。cmd.exe /c 是为了让参数按 Windows 习惯切分。
func regRun(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), regExecTimeout)
	defer cancel()
	full := append([]string{"/c", "reg"}, args...)
	out, err := exec.CommandContext(ctx, "cmd.exe", full...).CombinedOutput()
	return string(out), err
}

// regLoadHive 把目标系统的 SYSTEM 挂到 HKLM\SysTemp。
// 返回卸载函数——无论后续成败都必须调，否则配置单元一直挂着，
// 用户下次再点深度修复会报"文件正在使用"。
func regLoadHive(systemHivePath string) (func(), error) {
	if _, err := os.Stat(systemHivePath); err != nil {
		return nil, fmt.Errorf("目标系统的注册表文件找不到（%s），这台机器可能不是 Windows 系统盘: %w", systemHivePath, err)
	}
	if out, err := regRun("load", regSysTemp, systemHivePath); err != nil {
		// 已经挂着（上一轮异常退出没卸）时，先卸再挂一次
		if strings.Contains(strings.ToLower(out), "being used") || strings.Contains(out, "正在使用") {
			_, _ = regRun("unload", regSysTemp)
			if out2, err2 := regRun("load", regSysTemp, systemHivePath); err2 != nil {
				return nil, fmt.Errorf("挂载注册表失败: %s, out: %s", err2, out2)
			}
		} else {
			return nil, fmt.Errorf("挂载注册表失败: %s, out: %s", err, out)
		}
	}
	unload := func() {
		_, _ = regRun("unload", regSysTemp)
	}
	return unload, nil
}

// regCurrentControlSet 读 Select\Current，返回 ControlSet001 这样的名字。
// 读不到就退回到申请单里写的分支——用户点的深度修复不该因为一个 Select 键卡住。
func regCurrentControlSet() (string, bool) {
	out, err := regRun("query", regSysTemp+`\Select`, "/v", "Current")
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "Current") || !strings.Contains(line, "REG_DWORD") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		v := fields[len(fields)-1]
		n, ok := parseIntAuto(v)
		if !ok || n <= 0 {
			return "", false
		}
		return fmt.Sprintf("ControlSet%03d", n), true
	}
	return "", false
}

// parseIntAuto 解析 0x 前缀或十进制整数。
func parseIntAuto(s string) (int, bool) {
	s = strings.TrimSpace(s)
	var n int64
	var err error
	if strings.HasPrefix(strings.ToLower(s), "0x") {
		_, err = fmt.Sscanf(s[2:], "%x", &n)
	} else {
		_, err = fmt.Sscanf(s, "%d", &n)
	}
	if err != nil {
		return 0, false
	}
	return int(n), true
}

// regReadValue 读一个值，返回规格化后的值（DWORD 统一 0x0000000X，字符串去引号）。
// 第二个返回值表示"这个键/值存不存在"——不存在不是错误，但必须区分开，
// 因为「读不到旧值」意味着没有可回滚的依据，界面上要提示用户。
func regReadValue(branch, service, valueName string) (string, bool) {
	out, err := regRun("query", regApplyKeyPath(branch, service), "/v", valueName)
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(out, "\n") {
		t := strings.TrimSpace(line)
		if !strings.HasPrefix(t, valueName) {
			continue
		}
		fields := strings.Fields(t)
		if len(fields) < 3 {
			continue
		}
		kind := fields[1]
		raw := strings.Join(fields[2:], " ")
		switch kind {
		case "REG_DWORD":
			n, ok := parseIntAuto(raw)
			if !ok {
				return raw, true
			}
			return fmt.Sprintf("0x%08X", uint32(n)), true
		case "REG_SZ", "REG_EXPAND_SZ":
			return strings.TrimSpace(raw), true
		}
		return strings.TrimSpace(raw), true
	}
	return "", false
}

// regWriteValue 写一个值，写完不在这里校验（由调用方读回）。
func regWriteValue(branch, service string, ch regChange) error {
	args := []string{"add", regApplyKeyPath(branch, service), "/v", ch.ValueName, "/t", ch.Kind, "/d", ch.NewValue, "/f"}
	out, err := regRun(args...)
	if err != nil {
		return fmt.Errorf("写注册表失败: %s, out: %s", err, out)
	}
	return nil
}

// regValuesEqual 比较读回的值与期望值。DWORD 忽略大小写与前导零，字符串按原样。
func regValuesEqual(kind, got, want string) bool {
	if kind == "REG_DWORD" {
		g, ok1 := parseIntAuto(strings.TrimSpace(got))
		w, ok2 := parseIntAuto(strings.TrimSpace(want))
		if ok1 && ok2 {
			return g == w
		}
		return strings.EqualFold(strings.TrimSpace(got), strings.TrimSpace(want))
	}
	return strings.TrimSpace(got) == strings.TrimSpace(want)
}

// applyRegChanges 执行一批申请单里的改动。
//
// 顺序刻意固定为「先全部读旧值 → 全部存备份 → 再逐个写 → 每个写完立刻读回」：
//   - 读旧值或备份失败时，一个字节都还没改，用户不会处于"改了一半"的状态；
//   - 写阶段中途失败时，前面已改的键都已有备份，病历里也有对应记录。
func applyRegChanges(drive string, changes []regChange, confirm func([]regApplyItem) bool) ([]regApplyItem, error) {
	if len(changes) == 0 {
		return nil, fmt.Errorf("没有要改的键")
	}
	d := strings.TrimSpace(drive)
	if d == "" {
		return nil, fmt.Errorf("没有识别出目标系统盘，改不了")
	}
	hivePath := d + `:\Windows\System32\config\SYSTEM`
	unload, err := regLoadHive(hivePath)
	if err != nil {
		return nil, err
	}
	defer unload()

	// CurrentControlSet 只是一个别名，写它就是写当前那份；读旧值必须先翻译成真实分支，
	// 否则 reg query 查 CurrentControlSet 也能查，但备份文件里的路径会不好读。
	if cs, ok := regCurrentControlSet(); ok {
		for i := range changes {
			if strings.EqualFold(changes[i].Branch, "CurrentControlSet") {
				changes[i].Branch = cs
			}
		}
	}

	items := make([]regApplyItem, 0, len(changes))
	for _, ch := range changes {
		old, ok := regReadValue(ch.Branch, ch.Service, ch.ValueName)
		if !ok {
			old = "" // 读不到就留空，界面上会提示"原本读不到"
		}
		item := regApplyItem{
			Change:     ch,
			OldValue:   old,
			BackupPath: regApplyBackupPath(d, ch.Service),
		}
		// 备份：一个服务一个 .reg 文件。同一服务改两个键时，第二个键会追加进同一个文件，
		// 所以先读已有内容再拼，避免覆盖掉第一张备份。
		if err := writeRegBackup(item); err != nil {
			return nil, fmt.Errorf("备份失败，已中止修改（一个键都还没改）: %w", err)
		}
		items = append(items, item)
	}

	// 备份全部落盘之后、真正写入之前，才弹窗问人。
	// 顺序不能调：先问再备份，用户点了执行却备份失败，就得中途放弃；
	// 先备份再问，用户点不改，最坏只是多一个用不上的 .reg 文件。
	if confirm != nil && !confirm(items) {
		return items, errRegDeclined
	}

	for _, it := range items {
		if err := regWriteValue(it.Change.Branch, it.Change.Service, it.Change); err != nil {
			return items, err
		}
		got, ok := regReadValue(it.Change.Branch, it.Change.Service, it.Change.ValueName)
		if !ok {
			return items, fmt.Errorf("写完之后读不回来了（%s 的 %s），请手工核对", it.Change.Service, it.Change.ValueName)
		}
		if !regValuesEqual(it.Change.Kind, got, it.Change.NewValue) {
			return items, fmt.Errorf("写完之后读回来的值不对：期望 %s，实际 %s（%s 的 %s）",
				it.Change.NewValue, got, it.Change.Service, it.Change.ValueName)
		}
	}
	return items, nil
}

// writeRegBackup 把旧值追加进备份文件。已有同名键时不重复写（保留最初的那个值）。
func writeRegBackup(it regApplyItem) error {
	p := it.BackupPath
	if it.OldValue == "" {
		// 旧值读不到就没有"原值"可存；写一行注释说明，方便用户手工判断
		content := "Windows Registry Editor Version 5.00\r\n\r\n; " + it.Change.Service +
			" 的 " + it.Change.ValueName + " 在修改前读不到（原本可能不存在）\r\n"
		if existing, err := os.ReadFile(p); err == nil && strings.Contains(string(existing), it.Change.ValueName) {
			return nil
		}
		return appendFile(p, content)
	}
	// 备份里已经有这个值就不再覆盖 —— 保留最原始的那个值，回滚才是回到原点
	if existing, err := os.ReadFile(p); err == nil {
		if strings.Contains(string(existing), `"`+it.Change.ValueName+`"`) {
			return nil
		}
		return appendFile(p, "\r\n"+regValueLine(it.Change, it.OldValue))
	}
	return appendFile(p, regBackupContent(it.Change, it.OldValue))
}

// appendFile 追加写（不存在则创建）。
func appendFile(path, content string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(content)
	return err
}

// regValueLine 生成备份文件里的一行值（不含段头），用于追加到已有备份。
func regValueLine(ch regChange, oldValue string) string {
	if ch.Kind == "REG_DWORD" {
		v := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(oldValue)), "0x")
		if v == "" {
			v = "0"
		}
		if len(v) < 8 {
			v = strings.Repeat("0", 8-len(v)) + v
		}
		return "\"" + ch.ValueName + "\"=dword:" + strings.ToLower(v) + "\r\n"
	}
	return "\"" + ch.ValueName + "\"=\"" + oldValue + "\"\r\n"
}

// RestoreRegistryValue 按备份文件把某个服务的注册表值退回去。
// 复用 v1.2 已验证的 rewriteRegForOfflineSafe，杜绝写进 PE 自己的注册表。
func RestoreRegistryValue(drive, service string) error {
	return RestoreRegistryStart(drive, service)
}
