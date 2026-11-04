package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

type PresenterResponse struct {
	RiskLevel string `json:"risk_level"`
	UserDesc  string `json:"user_desc"`
	DocAction string `json:"doc_action"`
}

// fixJSONEscapes 修复 AI 返回 JSON 中的非法反斜杠转义。
// 例如 "SYSTEM32\DRIVERS" 中的 \D 不是合法 JSON 转义，会导致 json.Unmarshal 失败，
// 需将非法 \ 转义为字面量 \\。
func fixJSONEscapes(s string) string {
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' {
			sb.WriteByte(c)
			continue
		}
		if i+1 < len(s) {
			n := s[i+1]
			if strings.ContainsRune("\"\\/bfnrtu", rune(n)) {
				// 合法转义序列，原样保留
				sb.WriteByte(c)
				sb.WriteByte(n)
				i++
			} else {
				// 非法转义：\ 视为字面量反斜杠
				sb.WriteByte('\\')
				sb.WriteByte('\\')
				sb.WriteByte(n)
				i++
			}
		} else {
			// \ 在末尾，转义为字面量
			sb.WriteByte('\\')
			sb.WriteByte('\\')
		}
	}
	return sb.String()
}

func RenderWindowForUser(jsonFromAI string) {
	// 先修复 AI 返回 JSON 中的非法转义（如 SYSTEM32\DRIVERS）
	jsonFromAI = fixJSONEscapes(jsonFromAI)

	var pr PresenterResponse
	if err := json.Unmarshal([]byte(jsonFromAI), &pr); err != nil {
		msg := fmt.Sprintf("解析 AI 药方失败: %v\n原始内容: %s", err, jsonFromAI)
		messageBox("解析错误", msg, 0x10)
		return
	}
	switch pr.RiskLevel {
	case "SAFE":
		title := "🔧 安全修复建议 (SAFE)"
		msg := "故障原因: " + pr.UserDesc + "\n\n是否执行修复操作？"
		ret := messageBox(title, msg, 0x24) // MB_YESNO|MB_ICONQUESTION
		if ret == 6 {                       // IDYES
			ExecuteSurgery(pr.DocAction)
		} else {
			messageBox("操作取消", "已取消修复", 0x40)
		}
	case "WARNING":
		title := "⚠️ 警告修复建议 (WARNING)"
		msg := "故障原因: " + pr.UserDesc + "\n\n是否执行修复操作？"
		ret := messageBox(title, msg, 0x34) // MB_YESNO|MB_ICONWARNING
		if ret == 6 {                       // IDYES
			ExecuteSurgery(pr.DocAction)
		} else {
			messageBox("操作取消", "已取消修复", 0x40)
		}
	case "CRITICAL":
		// 高危：显示诊断结果 + AI 建议，人工确认后决定是否修复
		title := "🚨 物理熔断触发 - 高危警告"
		msg := "硬盘可能存在物理损坏或严重病毒！\n\n故障原因: " + pr.UserDesc
		if pr.DocAction != "" {
			msg += "\n\nAI 建议修复动作: " + pr.DocAction
		}
		msg += "\n\n⚠️ 高危问题可能涉及硬件损坏，强烈建议先备份数据！\n是否仍然执行修复？"
		ret := messageBox(title, msg, 0x34) // MB_YESNO|MB_ICONWARNING
		if ret == 6 {                       // IDYES
			ExecuteSurgery(pr.DocAction)
		} else {
			messageBox("操作取消", "已取消修复，请尽快备份数据！", 0x40)
		}
	default:
		messageBox("未知风险等级", "AI 返回了无法识别的风险等级: "+pr.RiskLevel, 0x10)
	}
}

// ExecuteSurgery 支持多指令（; 分隔）
func ExecuteSurgery(docAction string) {
	if docAction == "" {
		messageBox("执行错误", "工单动作为空，AI 未返回修复动作", 0x10)
		return
	}

	// 如果包含分号，拆分为多个指令
	if strings.Contains(docAction, ";") {
		actions := strings.Split(docAction, ";")
		var failed []string
		var rejected []string
		successCount := 0
		for _, action := range actions {
			action = strings.TrimSpace(action)
			if action == "" {
				continue
			}
			if err := executeSingleSurgery(action); err != nil {
				failed = append(failed, fmt.Sprintf("%s: %v", action, err))
				// 解析阶段的错误说明模型给了非法动作，单独归类（v1.2 P0-2）
				if _, perr := parseDocAction(action); perr != nil {
					rejected = append(rejected, action)
				}
			} else {
				successCount++
			}
		}
		if len(failed) == 0 {
			recordFixRound(docAction) // 本轮修复已落地，写入硬盘黑匣子
			messageBox("全部操作成功", fmt.Sprintf("共 %d 个操作全部完成", successCount), 0x40)
		} else {
			if successCount > 0 {
				recordFixRound(docAction) // 有实际写入即记录本轮
			}
			msg := fmt.Sprintf("成功 %d 个，失败 %d 个:\n%s", successCount, len(failed), strings.Join(failed, "\n"))
			if len(rejected) > 0 {
				msg += fmt.Sprintf("\n\n⚠️ 其中 %d 个动作格式不合法，已拒绝执行：\n%s\n\n"+
					"AI 没有给出可执行的服务名或文件名，通常是因为截图信息不足。"+
					"建议换一张更清晰的蓝屏截图重试，或补充故障描述。\n"+
					"（程序不会自行猜测服务名，这是有意为之。）",
					len(rejected), strings.Join(rejected, "\n"))
			}
			messageBox("部分操作失败", msg, 0x10)
		}
		return
	}

	// 单个指令走原逻辑
	if err := executeSingleSurgery(docAction); err != nil {
		msg := err.Error()
		if _, perr := parseDocAction(docAction); perr != nil {
			msg += fmt.Sprintf("\n\n⚠️ AI 返回的动作格式不合法，已拒绝执行：%s\n"+
				"这通常是因为截图信息不足，AI 没有给出可执行的服务名或文件名。\n"+
				"建议换一张更清晰的蓝屏截图重试，或补充故障描述。\n"+
				"（程序不会自行猜测服务名，这是有意为之。）", docAction)
		}
		messageBox("操作失败", msg, 0x10)
	} else {
		recordFixRound(docAction) // 本轮修复已落地，写入硬盘黑匣子
		messageBox("操作成功", "修复完成", 0x40)
	}
}

// validServiceName 校验 Windows 服务名：只允许字母、数字、下划线、点、连字符
func validServiceName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '.' || r == '-'
		if !ok {
			return false
		}
	}
	return true
}

// validFileName 校验文件名：不允许路径分隔符和 Windows 非法字符
func validFileName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r == '\\' || r == '/' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|' {
			return false
		}
	}
	return true
}

// parseDocAction 解析工单指令，返回前缀及校验错误（不执行实际手术）
//
// 入参允许带空白（v1.2 P0-2）：先 TrimSpace 再按 | 切分，避免模型返回
// "REG | iaStorV" 这类带空格写法被误判为格式错误。
// 前缀也会先去掉首尾空白再转大写，所以 "reg|svc" / "Reg | svc" 都能识别。
//
// 但这里**只做去空格归一**，绝不替模型猜内容：
// 实测模型在信息不足时会返回 "无特定单一服务"（中文句子）、
// "CRITICAL_PROCESS_DIED"（把蓝屏码当服务名）、"REG"（缺服务名），
// 这些必须原样报错，不能脑补一个服务名去执行。
func parseDocAction(docAction string) (string, error) {
	docAction = strings.TrimSpace(docAction)
	if docAction == "" {
		return "", fmt.Errorf("工单动作为空")
	}
	parts := strings.SplitN(docAction, "|", 3)
	if len(parts) < 2 {
		return "", fmt.Errorf("格式错误，缺少 '|' 分隔符: %s", docAction)
	}
	prefix := strings.ToUpper(strings.TrimSpace(parts[0]))
	switch prefix {
	case "REG":
		if len(parts) > 2 {
			return prefix, fmt.Errorf("REG 指令格式错误: %s\n正确格式: REG|服务名\n如需修复文件请用: FILE|文件名|相对路径", docAction)
		}
		service := strings.TrimSpace(parts[1])
		if !validServiceName(service) {
			return prefix, fmt.Errorf("REG 服务名含非法字符或为空: %q\n服务名只允许字母、数字、下划线、点、连字符", service)
		}
		return prefix, nil
	case "FILE":
		if len(parts) < 3 {
			return prefix, fmt.Errorf("FILE 工单缺少相对路径参数: %s\n正确格式: FILE|文件名|相对路径", docAction)
		}
		fileName := strings.TrimSpace(parts[1])
		if !validFileName(fileName) {
			return prefix, fmt.Errorf("FILE 文件名含非法字符: %q\n文件名不允许包含 \\ / : * ? \" < > |", fileName)
		}
		return prefix, nil
	default:
		return prefix, fmt.Errorf("未知工单前缀: %s\n支持的前缀: REG (注册表服务) 或 FILE (系统文件)", prefix)
	}
}

// executeSingleSurgery 执行单个指令，增加参数校验，拒绝 REG 的多键值指令
func executeSingleSurgery(docAction string) error {
	prefix, err := parseDocAction(docAction)
	if err != nil {
		return err
	}
	parts := strings.SplitN(docAction, "|", 3)
	switch prefix {
	case "REG":
		service := strings.TrimSpace(parts[1])
		return FixRegistryOffline(targetDrive, service)
	case "FILE":
		fileName := strings.TrimSpace(parts[1])
		relPath := strings.TrimSpace(parts[2])
		return FixSystemFileOffline(targetDrive, fileName, relPath)
	default:
		return fmt.Errorf("未知工单前缀: %s", prefix)
	}
}
