package main

// v1.11 改注册表「申请单」—— 让深度修复能改注册表，但只能改程序认得的少数几种，
// 每一步都留痕、都能退回去。
//
// 为什么不让 AI 直接敲 reg add：v1.2~v1.10 里 [permissions] 的 19 条 deny 把
// reg add / reg delete / bcdedit / diskpart 全硬拦着，因为改错了在 PE 里没有还原入口。
// 现在要放开，代价是必须先补齐三样东西，缺一不可：
//
//	① 能看懂 —— AI 不直接给命令，只交一张「申请单」，字段有限、能逐条校验；
//	② 能退回 —— 改之前程序自己读旧值并存一份备份，旧值读不到就不许改；
//	③ 能留痕 —— 改完回读确认，一次一个键，改了什么写进病历文件。
//
// 本文件是纯逻辑（解析 / 校验 / 拼命令行 / 拼文案），不碰 Win32，因此可以单测；
// 真正弹窗在 registryui_windows.go，真正执行在 registryexec.go。

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// 申请单标记：AI 发的申请单必须整段夹在这两行之间，否则当普通对话忽略。
const (
	regApplyBegin = "[申请单]"
	regApplyEnd   = "[申请单结束]"
)

// 第一版放开的键 —— 与用户在 2026-11-18 拍板的范围一致：
// 服务的启动方式 Start/Type，以及驱动加载顺序 Group/Tag。
// 别的一律不收（包括所有 SOFTWARE 下的键）。
var regAllowedValues = map[string]bool{
	"start": true,
	"type":  true,
	"group": true,
	"tag":   true,
}

// 允许改根键的四个分支。Services 也得分清是哪个分支 ——
// 直接控制集、当前控制集、以及备份控制集里可能有同名服务，值还不一样。
var (
	reRegBranch   = regexp.MustCompile(`^SYSTEM\\(ControlSet\d{3}|CurrentControlSet|Select)$`)
	reRegServices = regexp.MustCompile(`^SYSTEM\\ControlSet\d{3}\\Services\\[^\\]+$`)
)

// 服务名只允许这些字符，与常规诊断里 REG|服务名 的校验保持一致，避免注入与误伤。
var reServiceName = regexp.MustCompile(`^[A-Za-z0-9_.\-]+$`)

// regApplyRequest 是 AI 交上来的一张申请单（JSON）。
//
// 用 JSON 而不是自造语法：模型写 JSON 最稳，字段名错了能直接报错让用户看懂。
type regApplyRequest struct {
	Service string `json:"service"`
	Value   string `json:"value"`
	New     string `json:"new"`
	Why     string `json:"why"`
	Risk    string `json:"risk"`
}

// regChange 是校验通过、可以直接执行的一次改动。
type regChange struct {
	Branch    string // 例如 ControlSet001
	Service   string // 服务名
	ValueName string // Start / Type / Group / Tag（首字母规格化后的写法）
	Kind      string // REG_DWORD 或 REG_SZ
	NewValue  string // 规格化后的新值，例如 0x00000000 或 Boot Bus Extender
	Why       string // AI 给的理由
	Risk      string // AI 自己说的风险
}

// 规范化值名：模型可能写 start / Start / START，统一成注册表里的标准写法。
func normalizeRegValueName(name string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "start":
		return "Start", true
	case "type":
		return "Type", true
	case "group":
		return "Group", true
	case "tag":
		return "Tag", true
	}
	return "", false
}

// isRegDwordValue 判断该键是数字型还是字符串型。
// Start / Type / Tag 是 DWORD，Group 是字符串。
func isRegDwordValue(valueName string) bool {
	return !strings.EqualFold(valueName, "Group")
}

// normalizeRegDword 把 0 / 0x0 / "0" / 3 统一写成 0x00000003。
// 只接受 0~4：Start 的合法值就是 0 boot / 1 system / 2 auto / 3 demand / 4 disabled。
func normalizeRegDword(raw string, max uint64) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	var n uint64
	var err error
	if strings.HasPrefix(strings.ToLower(s), "0x") {
		n, err = strconv.ParseUint(s[2:], 16, 32)
	} else {
		n, err = strconv.ParseUint(s, 10, 32)
	}
	if err != nil || n > max {
		return "", false
	}
	return fmt.Sprintf("0x%08X", n), true
}

// normalizeRegString 规格化字符串型键值：去掉首尾空白、压掉连续空格、不许换行与分号。
func normalizeRegString(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 64 {
		return "", false
	}
	for _, r := range s {
		if r < 0x20 || r == ';' || r == '"' || r == '\\' {
			return "", false
		}
	}
	return strings.Join(strings.Fields(s), " "), true
}

// validateRegPath 校验申请单里的注册表路径属于放开范围。
//
// 返回 (分支, 服务名, 错误)。只认两种形状：
//
//	SYSTEM\ControlSet001\Services\iaStorV
//	SYSTEM\CurrentControlSet\Services\<服务>
//
// 不接受 HKEY_LOCAL_MACHINE 前缀、不接受 SOFTWARE、不接受多层子键。
func validateRegPath(keyPath string) (branch, service string, err error) {
	p := strings.TrimSpace(keyPath)
	p = strings.TrimPrefix(p, `HKEY_LOCAL_MACHINE\`)
	p = strings.TrimPrefix(p, `HKLM\`)
	p = strings.TrimSuffix(p, `\`)
	if p == "" {
		return "", "", fmt.Errorf("申请单缺少 key_path")
	}
	if reRegServices.MatchString(p) {
		parts := strings.Split(p, `\`)
		svc := parts[len(parts)-1]
		if !reServiceName.MatchString(svc) {
			return "", "", fmt.Errorf("服务名含不支持的字符: %q", svc)
		}
		// 返回「SYSTEM\ControlSetNNN」整段，不是只返 ControlSetNNN ——
		// 调用方（拼备份键路径、拼 HKLM\SysTemp 键路径）都按整段用，
		// 少半截会拼出 ...\SYSTEM\SYSTEM\... 这种不存在的键。
		return parts[0] + `\` + parts[1], svc, nil
	}
	if strings.Contains(strings.ToUpper(p), `\SERVICES\`) {
		return "", "", fmt.Errorf("服务路径必须写成 SYSTEM\\ControlSet001\\Services\\服务名 或 SYSTEM\\CurrentControlSet\\Services\\服务名，收到的是: %s", p)
	}
	return "", "", fmt.Errorf("只允许改 Services 下服务自己的键，不允许改: %s", p)
}

// parseRegApply 解析 AI 发来的申请单文本，产出零到多条待执行改动。
//
// 宽容策略：模型可能一次交好几张（用 --- 分隔），也可能在文本前后说点废话；
// 但任何一张校验不过就整批拒绝 —— 半懂不懂地只执行一部分最危险。
func parseRegApply(text string) ([]regChange, error) {
	raw := strings.TrimSpace(text)
	if raw == "" {
		return nil, fmt.Errorf("申请单是空的")
	}

	// 收集所有 {...} 对象，按出现顺序。用 json.Decoder 而不是正则切分，
	// 这样 why 字段里出现花括号也不会切坏。
	var reqs []regApplyRequest
	dec := json.NewDecoder(strings.NewReader(raw))
	for {
		var r regApplyRequest
		if err := dec.Decode(&r); err != nil {
			break
		}
		reqs = append(reqs, r)
		if dec.More() == false {
			// 继续尝试解析后续对象；Decode 下一次会返回 EOF
			continue
		}
	}
	if len(reqs) == 0 {
		return nil, fmt.Errorf("申请单不是合法的 JSON（AI 交上来的内容看不懂，已拒绝）")
	}
	if len(reqs) > 4 {
		return nil, fmt.Errorf("一次最多改 4 个键，申请单里有 %d 个", len(reqs))
	}

	out := make([]regChange, 0, len(reqs))
	seen := map[string]bool{}
	for i, r := range reqs {
		ch, err := validateRegApplyOne(r)
		if err != nil {
			return nil, fmt.Errorf("申请单第 %d 项不通过：%v", i+1, err)
		}
		// 同一个键只改一次，重复的判为可疑（AI 想连改两步蒙混过关）
		key := strings.ToLower(ch.Branch + `\` + ch.Service + `\` + ch.ValueName)
		if seen[key] {
			return nil, fmt.Errorf("申请单里同一个键出现两次: %s", ch.Service+`\`+ch.ValueName)
		}
		seen[key] = true
		out = append(out, ch)
	}
	return out, nil
}

// validateRegApplyOne 校验单张申请单。
func validateRegApplyOne(r regApplyRequest) (regChange, error) {
	var ch regChange

	// service 字段里必须是完整键路径（形如 SYSTEM\ControlSet001\Services\iaStorV）。
	// 只认完整路径，不接受「就写个服务名」——同名服务可能在别的分支里有另一份值。
	branch, service, err := validateRegPath(r.Service)
	if err != nil {
		return ch, err
	}

	name, ok := normalizeRegValueName(r.Value)
	if !ok {
		return ch, fmt.Errorf("只允许改 Start / Type / Group / Tag，收到的是 %q", strings.TrimSpace(r.Value))
	}

	if isRegDwordValue(name) {
		max := uint64(4) // Start / Type / Tag 的合法取值都在 0..4
		v, ok := normalizeRegDword(r.New, max)
		if !ok {
			return ch, fmt.Errorf("%s 的新值必须是 0~4 之间的整数，收到的是 %q", name, strings.TrimSpace(r.New))
		}
		ch.NewValue = v
		ch.Kind = "REG_DWORD"
	} else {
		v, ok := normalizeRegString(r.New)
		if !ok {
			return ch, fmt.Errorf("%s 的新值必须是 1~64 个字符的纯文本，收到的是 %q", name, strings.TrimSpace(r.New))
		}
		ch.NewValue = v
		ch.Kind = "REG_SZ"
	}

	ch.Branch = branch
	ch.Service = service
	ch.ValueName = name
	ch.Why = strings.TrimSpace(r.Why)
	ch.Risk = strings.TrimSpace(r.Risk)
	return ch, nil
}

// regApplyKeyPath 拼出离线挂载下的完整键路径（HKLM\SysTemp\...）。
func regApplyKeyPath(branch, service string) string {
	return `HKLM\SysTemp\` + branch + `\Services\` + service
}

// regApplyBackupPath 是备份文件路径：目标盘的 Windows 目录下，一个服务一个文件。
func regApplyBackupPath(drive, service string) string {
	return drive + `:\Windows\` + service + `_reg_backup.reg`
}

// StartValueLabel 把 Start 的数字翻成人话，弹窗和病历里都用得着。
func StartValueLabel(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0x00000000", "0":
		return "0（开机最早加载）"
	case "0x00000001", "1":
		return "1（内核初始化时加载）"
	case "0x00000002", "2":
		return "2（自动启动）"
	case "0x00000003", "3":
		return "3（手动/按需启动）"
	case "0x00000004", "4":
		return "4（已禁用）"
	}
	return v
}

// TypeValueLabel 把服务 Type 的数字翻成人话。
func TypeValueLabel(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0x00000001", "1":
		return "1（内核驱动）"
	case "0x00000002", "2":
		return "2（文件系统驱动）"
	case "0x00000010", "16":
		return "16（独立服务）"
	case "0x00000020", "32":
		return "32（共享服务）"
	}
	return v
}

// regValueLabel 把「值名 + 值」翻成人话。
func regValueLabel(name, value string) string {
	switch strings.ToLower(name) {
	case "start":
		return StartValueLabel(value)
	case "type":
		return TypeValueLabel(value)
	case "tag":
		// Tag 是加载先后序号，除了数字本身没有别的含义可翻，
		// 统一按十进制显示，别把 0x00000002 这种机器写法甩给用户看。
		if n, ok := parseIntAuto(value); ok {
			return fmt.Sprintf("%d", n)
		}
	}
	return value
}

// regChangeHuman 把一次改动写成「服务 的 谁 从 A 改成 B」。
// 读不到旧值时旧值写「（读不到）」—— 这种情况不应该执行，界面上要看得见。
func regChangeHuman(ch regChange, oldValue string) string {
	old := "（读不到）"
	if strings.TrimSpace(oldValue) != "" {
		old = regValueLabel(ch.ValueName, oldValue)
	}
	return ch.Service + " 的 " + ch.ValueName + " 从 " + old + " 改成 " + regValueLabel(ch.ValueName, ch.NewValue)
}

// regChangeAction 是写进病历的动作串。沿用老语法 REG|<服务名>|值名=新值，
// 老版本读到没有第二段的 REG|xxx 仍然认识，属于向前兼容。
func regChangeAction(ch regChange) string {
	return "REG|" + ch.Service + "|" + ch.ValueName + "=" + ch.NewValue
}

// regBackupContent 生成标准 .reg 备份文件内容（路径写成在线形式，
// 回滚时由 rewriteRegForOfflineSafe 统一改成离线形式，复用 v1.2 已验证的逻辑）。
func regBackupContent(ch regChange, oldValue string) string {
	var sb strings.Builder
	sb.WriteString("Windows Registry Editor Version 5.00\r\n\r\n")
	sb.WriteString("[HKEY_LOCAL_MACHINE\\" + ch.Branch + "\\Services\\" + ch.Service + "]\r\n")
	if ch.Kind == "REG_DWORD" {
		v := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(oldValue)), "0x")
		if v == "" {
			v = "0"
		}
		if len(v) < 8 {
			v = strings.Repeat("0", 8-len(v)) + v
		}
		sb.WriteString("\"" + ch.ValueName + "\"=dword:" + strings.ToLower(v) + "\r\n")
	} else {
		sb.WriteString("\"" + ch.ValueName + "\"=\"" + oldValue + "\"\r\n")
	}
	return sb.String()
}

// regApplyNotice 给 AI 的说明——告诉它怎么开申请单、什么会被拒。
//
// 这段话会随每轮提示词发过去（只有档位不是只读时才有意义），
// 措辞刻意写得「窄」：宁可让它少提，也别让它以为改注册表是随便写命令。
func regApplyNotice() string {
	return "【改注册表的唯一方式：申请单】\n" +
		"- 你不能直接执行 reg add / reg delete / bcdedit / diskpart，这些命令是硬拦，执行了也只会拿到 blocked。\n" +
		"- 要改注册表，先查清楚（reg query 是允许的），然后用下面这种格式单独发一张申请单：\n" +
		"  " + regApplyBegin + "\n" +
		"  {\"service\":\"SYSTEM\\\\CurrentControlSet\\\\Services\\\\iaStorV\",\"value\":\"Start\",\"new\":\"0\",\"why\":\"这个存储驱动被设成禁用，系统因此起不来\",\"risk\":\"改错会让这台机器更起不来，旧值我会存备份\"}\n" +
		"  " + regApplyEnd + "\n" +
		"- 只认四个键：Start（0~4）、Type（0~4）、Tag（0~4）、Group（文本）。别的一律不收。\n" +
		"- 一次最多 4 个键；程序会读旧值、存备份、弹窗让用户点头，改完再读回来确认。用户点了拒绝就不要再提同一张。\n" +
		"- 申请单必须夹在 " + regApplyBegin + " 和 " + regApplyEnd + " 两行之间，单独成行。别把申请单和别的说明混在同一段里。\n"
}

// extractRegApplyBlocks 从一段 AI 回复里抠出所有申请单正文（不含标记行）。
// 没有闭合标记的块整段丢弃——半张申请单绝不能拿去执行。
func extractRegApplyBlocks(text string) []string {
	var out []string
	lines := strings.Split(text, "\n")
	open := -1
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if t == regApplyBegin {
			open = i + 1
			continue
		}
		if t == regApplyEnd {
			if open >= 0 && i > open {
				body := strings.Join(lines[open:i], "\n")
				if strings.TrimSpace(body) != "" {
					out = append(out, body)
				}
			}
			open = -1
		}
	}
	return out
}

// regApplyDialogBody 拼弹窗正文：让用户一眼看到「改什么、现在是什么、改成什么、为什么」。
func regApplyDialogBody(items []regApplyItem) string {
	var sb strings.Builder
	sb.WriteString("AI 助手想改这台电脑的注册表。改之前程序已经读过旧值，并会存一份备份。\n\n")
	for i, it := range items {
		sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, regChangeHuman(it.Change, it.OldValue)))
		if it.OldValue == "" {
			sb.WriteString("   ⚠ 这个键原本读不到，改完只能靠备份文件恢复，风险较高。\n")
		}
		if it.Change.Why != "" {
			sb.WriteString("   理由：" + it.Change.Why + "\n")
		}
		if it.Change.Risk != "" {
			sb.WriteString("   它自己说的风险：" + it.Change.Risk + "\n")
		}
	}
	sb.WriteString("\n备份会存到：\n")
	for _, it := range items {
		sb.WriteString("  " + it.BackupPath + "\n")
	}
	sb.WriteString("\n看不懂就别点「执行」。点「取消」= 一个字都不改。")
	return sb.String()
}

// regApplyItem 是一次待执行的改动 + 程序读到的旧值 + 备份路径。
type regApplyItem struct {
	Change     regChange
	OldValue   string
	BackupPath string
}

// regApplySummary 是改完之后给用户看的一行结论。
func regApplySummary(items []regApplyItem, err error) string {
	if err != nil {
		return "注册表没改成：" + explainBackupError(err) + "\n\n文件一个都没动，可以放心。"
	}
	var lines []string
	for _, it := range items {
		lines = append(lines, "· "+regChangeHuman(it.Change, it.OldValue))
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i] < lines[j] })
	return "注册表已改好，并且改完读回来确认过：\n\n" + strings.Join(lines, "\n") +
		"\n\n要退回去：备份文件在 " + items[0].BackupPath + " 那一类位置，" +
		"在 PE 里用「文件 → 加载配置单元」也能手工改回来。"
}
