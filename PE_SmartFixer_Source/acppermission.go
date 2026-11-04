package main

// 审批请求的「纯逻辑」部分 —— v1.2 第 6 步。
//
// 分工与 mergedialog.go 一致：本文件只做决策与文案，不碰 Win32，
// 因此可以用单测覆盖「选项排布 / 默认按钮 / 空选项兜底」这些真出过问题的地方。
// 真正画按钮在 acpui_windows.go。

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// acpOptionLabel 把 ACP 的 optionKind 翻成用户看得懂的中文 + 风险提示。
//
// 四种 kind 是 ACP v1 的线上枚举（protocol.go:750-756），不能自造：
//
//	allow_once / allow_always / reject_once / reject_always
func acpOptionLabel(kind string) string {
	switch strings.TrimSpace(kind) {
	case "allow_once":
		return "允许这一次"
	case "allow_always":
		return "允许并记住（本次会话不再问）"
	case "reject_once":
		return "拒绝这一次"
	case "reject_always":
		return "拒绝并记住（本次会话不再问）"
	}
	return ""
}

// acpOptionRisk 返回该选项的风险等级，用于按钮排序与默认焦点。
// 0 = 最安全（拒绝），1 = 中性，2 = 放行（危险）。
func acpOptionRisk(kind string) int {
	switch strings.TrimSpace(kind) {
	case "reject_once", "reject_always":
		return 0
	case "allow_once":
		return 1
	case "allow_always":
		return 2
	}
	return 1
}

// sortPermissionOptions 把选项按「安全 → 危险」排好，并保证顺序稳定。
//
// 为什么要重排：agent 给的顺序不保证（不同版本 reasonix 顺序不同），
// 而弹窗里第一个按钮是默认焦点 —— 让「拒绝」永远在第一位，
// 用户条件反射敲回车时不会误放行。
func sortPermissionOptions(opts []acpPermissionOption) []acpPermissionOption {
	out := make([]acpPermissionOption, len(opts))
	copy(out, opts)
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := acpOptionRisk(out[i].Kind), acpOptionRisk(out[j].Kind)
		if ri != rj {
			return ri < rj
		}
		return out[i].OptionID < out[j].OptionID
	})
	return out
}

// pickDefaultOption 选出默认按钮对应的 optionId。
// 规则：风险最低的那一个；全空则返回空串（视为取消）。
func pickDefaultOption(opts []acpPermissionOption) string {
	sorted := sortPermissionOptions(opts)
	if len(sorted) == 0 {
		return ""
	}
	return sorted[0].OptionID
}

// findOption 按 optionId 找选项，找不到返回 false。
func findOption(opts []acpPermissionOption, id string) (acpPermissionOption, bool) {
	for _, o := range opts {
		if o.OptionID == id {
			return o, true
		}
	}
	return acpPermissionOption{}, false
}

// truncateRunes 按字符（不是字节）截断，避免把中文截成半个字。
func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}

// acpPermissionBody 组装弹窗正文：说清「要执行什么、在哪个工具里、参数是什么」。
//
// 参数（rawInput）是用户判断的唯一依据，必须原样展示 —— 不美化、不摘要，
// 因为漏掉一个参数就可能让用户误放行一条危险命令。
func acpPermissionBody(p acpPermissionParams) string {
	var sb strings.Builder

	sb.WriteString("AI 助手请求执行一个需要你批准的操作。\n\n")

	if name := strings.TrimSpace(p.ToolCall.Name); name != "" {
		sb.WriteString("工具: " + name + "\n")
	}
	if kind := strings.TrimSpace(p.ToolCall.Kind); kind != "" {
		sb.WriteString("类别: " + acpToolKindLabel(kind) + "\n")
	}
	title := strings.TrimSpace(p.ToolCall.Title)
	if title == "" {
		title = "（未提供标题）"
	}
	sb.WriteString("操作: " + title + "\n")

	if raw := strings.TrimSpace(string(p.ToolCall.RawInput)); raw != "" && raw != "null" {
		sb.WriteString("\n参数原文:\n")
		sb.WriteString(prettyRawInput(p.ToolCall.RawInput))
		sb.WriteString("\n")
	}

	sb.WriteString("\n请选择如何处理。默认按钮是「拒绝」，回车不会误放行。")
	return sb.String()
}

// prettyRawInput 尽量把 rawInput 排版成可读的多行；失败就原样返回。
func prettyRawInput(raw json.RawMessage) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return truncateRunes(string(raw), 2000)
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return truncateRunes(string(raw), 2000)
	}
	return truncateRunes(string(out), 2000)
}

// acpToolKindLabel 把 ACP 的 toolCall.kind 翻成中文。
// 取值来自 ACP v1 规范（read / edit / delete / move / search / execute / think / fetch / other）。
func acpToolKindLabel(kind string) string {
	switch strings.TrimSpace(kind) {
	case "read":
		return "读取文件"
	case "edit":
		return "修改文件"
	case "delete":
		return "删除文件"
	case "move":
		return "移动文件"
	case "search":
		return "搜索"
	case "execute":
		return "执行命令"
	case "think":
		return "思考"
	case "fetch":
		return "联网获取"
	case "other":
		return "其他"
	}
	return kind
}

// acpPermissionTitle 是弹窗标题。带上危险操作的醒目程度。
//
// 标题栏用系统默认字体渲染，emoji 在 WinPE 里会变成豆腐块，
// 所以标题只用 ASCII + 中文，醒目程度交给前缀文字表达。
func acpPermissionTitle(opts []acpPermissionOption) string {
	def := pickDefaultOption(opts)
	if o, ok := findOption(opts, def); ok && strings.HasPrefix(o.Kind, "allow") {
		return "AI 请求授权 - 注意：没有拒绝项"
	}
	return "AI 请求授权 - PE_SmartFixer"
}

// describeChosenOption 生成回写到主界面的记录文案。
func describeChosenOption(outcome acpPermissionOutcome, opts []acpPermissionOption) string {
	if strings.TrimSpace(outcome.OptionID) == "" {
		return "已拒绝：用户在授权弹窗点了取消"
	}
	o, ok := findOption(opts, outcome.OptionID)
	if !ok {
		return fmt.Sprintf("已选择: %s", outcome.OptionID)
	}
	label := acpOptionLabel(o.Kind)
	if label == "" {
		label = o.Name
	}
	return "已选择: " + label
}
