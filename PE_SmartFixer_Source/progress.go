package main

// 深度修复「开工之后」的三块提示（v1.4）。
//
// 使用前的授权弹窗回答的是「要不要让它动手、动到哪一步」；
// 本文件回答的是另外三件事：
//
//	① 它现在在干什么、还要等多久、能不能中断
//	② 它跑完了，到底改了什么（以及「没改」也是一种结果）
//	③ 它崩了/超时了，改到一半的东西怎么办
//
// 分工与 mergedialog.go 一致：本文件是纯逻辑（文案 + 状态判定），
// 不碰任何 Win32，可以 go test 直接测；
// 画窗口在 progressui_windows.go。

import (
	"fmt"
	"strings"
	"time"
)

// 深度修复一轮的生命周期状态。
type deepPhase int

const (
	deepPhaseStarting  deepPhase = iota // 握手阶段（起进程 + initialize + session/new）
	deepPhaseRunning                    // 已握手，正在执行
	deepPhaseDone                       // 正常结束
	deepPhaseCancelled                  // 用户点了中断
	deepPhaseFailed                     // 进程错误 / 协议错误
	deepPhaseTimeout                    // 超过 30 分钟上限
)

// deepRunStats 是一轮会话里我们实际能统计到的东西。
//
// 刻意不统计「AI 改了几次文件/注册表」——ACP 协议只把工具调用以
// tool_call / tool_call_update 通知发过来，不带「这算不算一次修改」的语义，
// 我们按标题猜会猜错。这里的数量都是「我们数得准的」。
type deepRunStats struct {
	StartedAt   time.Time
	EndedAt     time.Time
	ToolCalls   int // 收到的 tool_call 通知条数
	WriteCalls  int // 其中被判为「写」（edit/delete/move/execute）的条数
	Messages    int // agent 正式回答的段落数
	StopReason  string
	Err         error
	Mode        string // 三档之一
	WorkDir     string // 会话工作目录（= 目标系统盘根）
	Interrupted bool

	// LastBlockedNote 是最近一次「被权限规则拦下」的结果摘要（来自工具返回文本）。
	// 用来在收尾窗里提醒用户：AI 报「已阻塞」时，先看磁盘上到底有没有真的改动，
	// 因为 v2.37.0 实测出现过「文件已写成、AI 却报 blocked」的情况。
	LastBlockedNote string

	// RegChanges 是这一轮真正改成的注册表项，一条一句人话（v1.11）。
	// 空表示没改过——收尾窗据此决定要不要出「改了什么、备份在哪」那一段。
	RegChanges []string
	// RegBackups 是回滚所需备份文件的路径，与 RegChanges 一一对应。
	RegBackups []string
	// RegRejected 记录用户点了「不改」或申请单没过校验的次数（一句话原因）。
	RegRejected []string
	// RegFailed 是「要改但没改成功」的原因，空表示没有这回事。
	RegFailed string
}

// deepProgressTitle 是三类弹窗的标题。
//
// 刻意不用「成功/失败」这种绝对词：我们无法验证系统是否真的能开机，
// 只能说「这一轮跑完了」和「这一轮没跑完」。
func deepProgressTitle(phase deepPhase) string {
	switch phase {
	case deepPhaseStarting:
		return "🔧 深度修复正在启动"
	case deepPhaseRunning:
		return "🔧 深度修复进行中"
	case deepPhaseDone:
		return "🔧 深度修复已结束"
	case deepPhaseCancelled:
		return "🔧 深度修复已中断"
	case deepPhaseFailed:
		return "⚠️ 深度修复异常结束"
	case deepPhaseTimeout:
		return "⚠️ 深度修复超时中止"
	}
	return "🔧 深度修复"
}

// ---------- ① 进行中 ----------

// deepProgressRunningText 是「进行中」窗口的正文。
//
// 这段要回答用户四个问题，缺一个他就会慌：
// 它在干活吗 / 干到哪了 / 还要多久 / 我能不能关。
func deepProgressRunningText(st deepRunStats) string {
	var sb strings.Builder
	// 正文控件是 EDIT，它会把每行行首的空格吞掉（实测），
	// 所以层次一律靠【小节】、空行与「·」表达，不要用缩进对齐。
	sb.WriteString("AI 智能体已经接管这台电脑，正在自主排查并修复。\n\n")

	sb.WriteString("【它在做什么】\n")
	sb.WriteString("· 观察系统状态、执行命令、修改注册表与文件\n")
	sb.WriteString("· 每一步是否要问您，取决于您选的权限档位\n")
	sb.WriteString("· 当前档位：" + modeDisplayName(st.Mode) + "\n")
	if st.WorkDir != "" {
		sb.WriteString("· 可写入范围：仅 " + st.WorkDir + "（目标系统盘）\n")
	}
	sb.WriteString("\n")

	sb.WriteString("【进度】\n")
	if st.ToolCalls == 0 {
		sb.WriteString("· 还没有执行任何工具调用，AI 正在思考\n")
	} else {
		sb.WriteString(fmt.Sprintf("· 已执行 %d 个工具调用，其中 %d 个属于修改类\n", st.ToolCalls, st.WriteCalls))
	}
	if !st.StartedAt.IsZero() {
		sb.WriteString("· 已运行 " + formatDeepDuration(time.Since(st.StartedAt)) + "\n")
	}
	sb.WriteString("\n")

	sb.WriteString("【还要多久】\n")
	sb.WriteString("· 无法预估。取决于问题有多复杂、AI 要走多少弯路。\n")
	sb.WriteString("· 单个问题卡住时它会自己换思路，不必因为「看起来没动静」就关掉。\n")
	sb.WriteString("· 本程序给本轮设定的上限是 30 分钟，到点会强制中止。\n\n")

	sb.WriteString("【您可以随时中断】\n")
	sb.WriteString("· 点下面的【中断会话】即可，已经执行的动作不会自动撤销。\n")
	sb.WriteString("· 如果只是觉得慢，建议先不动它。半途中断会让系统停在比现在更乱的中间状态。\n")

	return sb.String()
}

// ---------- ② 结束 ----------

// deepProgressDoneText 是「正常结束」窗口的正文。
//
// 关键点：全程没做修改时必须明说「什么都没改」。
// 否则用户会以为「跑完了 = 修好了」，然后带着一台没修好的机器离开。
func deepProgressDoneText(st deepRunStats) string {
	var sb strings.Builder
	elapsed := ""
	if !st.StartedAt.IsZero() && !st.EndedAt.IsZero() {
		elapsed = formatDeepDuration(st.EndedAt.Sub(st.StartedAt))
	}

	sb.WriteString("本轮深度修复会话已结束")
	if elapsed != "" {
		sb.WriteString("，总用时 " + elapsed)
	}
	sb.WriteString("。\n\n")

	sb.WriteString("这一轮做了什么：\n")
	sb.WriteString(fmt.Sprintf("  · 工具调用 %d 个，其中修改类 %d 个\n", st.ToolCalls, st.WriteCalls))
	switch {
	case st.WriteCalls == 0:
		sb.WriteString("· 没有做任何修改——本轮只观察，没有动手改东西。\n")
	case st.WriteCalls == 1:
		sb.WriteString("· 做了 1 处修改。\n")
	default:
		sb.WriteString(fmt.Sprintf("  · 做了 %d 处修改。\n", st.WriteCalls))
	}
	if st.StopReason != "" {
		sb.WriteString("· 结束方式：" + deepStopReasonLabel(st.StopReason) + "\n")
	}
	sb.WriteString("\n")

	sb.WriteString("本程序**无法验证**修复是否真的有效：\n")
	sb.WriteString("· 它只能确认「AI 认为自己做完了」，不能确认「系统下次能开机」。\n")
	sb.WriteString("· 真正的验收是：重启一次，看能不能进桌面。\n\n")

	// v1.11：改过注册表就把「改了哪些键、备份在哪」写在建议之前。
	// 用户最想知道的就是这个，不该埋在最后。
	if sec := regResultsSection(st); sec != "" {
		sb.WriteString(sec)
		sb.WriteString("\n")
	}

	sb.WriteString("接下来建议：\n")
	sb.WriteString("  1. 先重启验证。进得去桌面，说明这一轮是有效的。\n")
	sb.WriteString("  2. 进不去，再回到本工具重试——程序会把这次记录算进递进锁。\n")
	sb.WriteString("  3. 如果反复进不去，请不要再反复自动修改，改用【导出诊断报告】\n")
	sb.WriteString("     找人看，越改越难恢复。\n")

	if st.WriteCalls > 0 {
		sb.WriteString("\n注意：深度修复的修改不记录回滚点，无法像常规诊断那样自动撤销。\n")
	}
	return sb.String()
}

// ---------- ③ 失败 / 超时 ----------

// deepProgressFailedText 是「异常结束 / 超时」窗口的正文。
//
// 这段最重要的一句话是「它可能已经改了一些东西」。
// 现在的实现里失败只报一行错误，用户会以为「什么都没发生，重来一次就行」，
// 实际上下次进来时注册表可能已经是半改状态。
func deepProgressFailedText(st deepRunStats, timedOut bool) string {
	var sb strings.Builder

	if timedOut {
		sb.WriteString("本轮深度修复超过了 30 分钟的上限，已被强制中止。\n\n")
	} else if st.Err != nil {
		sb.WriteString("本轮深度修复没有正常结束，进程异常退出了。\n\n")
	} else {
		// 走到这里说明 AI 自己结束了，但有操作被权限规则拦下过。
		// 不能沿用「进程异常退出」的说法，那会让用户以为软件崩了。
		sb.WriteString("本轮已经跑完，但有操作被权限规则拦住了，没做成。\n\n")
	}

	if st.Err != nil {
		sb.WriteString("原因：\n  " + oneLine(st.Err.Error()) + "\n\n")
	}
	if note := strings.TrimSpace(st.LastBlockedNote); note != "" {
		sb.WriteString("被拦下的那一步，程序收到的原话：\n  " + note + "\n\n")
	}

	sb.WriteString("⚠️ 它可能已经改了一些东西\n")
	sb.WriteString("· 它执行过的动作是真实生效的，不会因为本轮结束而回滚。\n")
	elapsed := ""
	if !st.StartedAt.IsZero() && !st.EndedAt.IsZero() {
		elapsed = formatDeepDuration(st.EndedAt.Sub(st.StartedAt))
	}
	line := fmt.Sprintf("  · 它执行了 %d 个工具调用，其中修改类 %d 个。\n", st.ToolCalls, st.WriteCalls)
	if elapsed != "" {
		line = fmt.Sprintf("  · 运行 %s，它执行了 %d 个工具调用，其中修改类 %d 个。\n",
			elapsed, st.ToolCalls, st.WriteCalls)
	}
	sb.WriteString(line)
	if st.Err != nil || timedOut {
		sb.WriteString("· 也就是说：这台机器现在可能处于「改到一半」的状态。\n\n")
	} else {
		sb.WriteString("· 也就是说：已做成的不会撤回，没做成的也不会自己补上。\n\n")
	}

	if st.Err != nil {
		sb.WriteString("接下来怎么做：\n")
		switch {
		case st.WriteCalls == 0:
			sb.WriteString("  1. 这一轮没做修改，直接重试即可，不必担心残留。\n")
		default:
			sb.WriteString("  1. 不要再反复自动修改。先在重试前重新描述现象，让 AI 先看清现状再动手。\n")
		}
		sb.WriteString("  2. 如果想先确认状态，请用【只读体检】档位——它只看不改。\n")
		sb.WriteString("  3. 反复失败时请改用【导出诊断报告】，把文件发给懂电脑的人。\n")
	} else {
		sb.WriteString("接下来怎么做：\n")
		sb.WriteString("  1. 先自己确认一下要改的东西现在是什么样，别只看 AI 的结论。\n")
		sb.WriteString("     v2.37.0 实测出现过「文件其实已经写进去了、AI 却报 blocked」的情况，\n")
		sb.WriteString("     所以「已阻塞」不等于「没改动」，也不等于「改坏了」。\n")
		sb.WriteString("  2. 改不进去常见原因是权限不够（要以管理员身份运行）或命令被规则挡住。\n")
		sb.WriteString("  3. 想再跑一次，换个说法把现象描述清楚，不要重复同一条命令。\n")
	}

	if sec := regResultsSection(st); sec != "" {
		sb.WriteString(sec)
		sb.WriteString("\n")
	}

	if st.Err != nil || timedOut {
		sb.WriteString("\n本次异常已计入失败次数，会影响后续可用功能（递进锁）。\n")
	} else {
		// 这一轮是正常结束的，只是有一步被拦下，不算软件的失败，
		// 不该消耗递进锁的失败额度。
		sb.WriteString("\n这一轮是正常结束的，只是有一步没做成，不计入失败次数。\n")
	}
	return sb.String()
}

// ---------- 工具函数 ----------

// formatDeepDuration 把时长格式化成中文，避免出现「1h2m3.456789s」这种机器味。
func formatDeepDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	sec := int(d.Seconds())
	if sec < 60 {
		return fmt.Sprintf("%d 秒", sec)
	}
	min := sec / 60
	sec = sec % 60
	if min < 60 {
		if sec == 0 {
			return fmt.Sprintf("%d 分钟", min)
		}
		return fmt.Sprintf("%d 分 %d 秒", min, sec)
	}
	hour := min / 60
	min = min % 60
	return fmt.Sprintf("%d 小时 %d 分", hour, min)
}

// deepStopReasonLabel 把 ACP 的 stopReason 翻成中文。
//
// 协议里只有 end_turn / cancelled 两种（protocol.go:562-565），
// 未知值原样返回，不编造中文。
func deepStopReasonLabel(reason string) string {
	switch reason {
	case "end_turn":
		return "AI 认为本轮已完成"
	case "cancelled":
		return "被中断"
	case "":
		return ""
	}
	return reason
}

// oneLine 去掉错误信息里的换行，避免把多行 stderr 直接灌进弹窗。
func oneLine(s string) string {
	s = strings.TrimSpace(s)
	replacer := strings.NewReplacer("\r\n", " / ", "\n", " / ", "\r", " / ", "\t", " ")
	s = replacer.Replace(s)
	for strings.Contains(s, " /  / ") {
		s = strings.ReplaceAll(s, " /  / ", " / ")
	}
	return s
}

// deepProgressClassify 判断一轮会话最终属于哪种收尾状态。
//
// 抽成函数是因为它的优先级有讲究，必须能单测：
// 超时优先于普通错误（用户最需要知道的是「被掐了」而不是「exit status 1」），
// 用户主动取消优先于超时（是他自己按的，不是系统掐的），
// 而「用户取消」和「服务端报 cancelled」必须归为一类。
func deepProgressClassify(st deepRunStats, timedOut bool) deepPhase {
	if st.Interrupted || st.StopReason == "cancelled" {
		return deepPhaseCancelled
	}
	if timedOut {
		return deepPhaseTimeout
	}
	if st.Err != nil {
		return deepPhaseFailed
	}
	if st.LastBlockedNote != "" {
		// 本轮有操作被权限规则拦下过。reasonix 在这种情况下仍会正常结束
		// （end_turn），界面却只显示「已完成」，用户看不到「有一步没做成」。
		// 归到 failed 档，收尾窗写清「哪些没做成、已做成的不会撤销」。
		return deepPhaseFailed
	}
	return deepPhaseDone
}

// deepBlockedNote 从工具返回文本里认出「是不是被权限拦了」。
//
// reasonix 对 deny 命中的工具返回的是纯文本 "blocked: ..."（文档原文：
// "A Deny is a hard block in every mode: the tool never executes and the model
// receives a blocked result"）。这里只做前缀判断，不做语义猜测。
func deepBlockedNote(text string) string {
	t := strings.TrimSpace(oneLine(text))
	if t == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(t), "blocked:") {
		return t
	}
	return ""
}

// deepProgressText 按最终状态选出对应正文，便于 UI 层一行调用。
func deepProgressText(phase deepPhase, st deepRunStats) string {
	switch phase {
	case deepPhaseRunning, deepPhaseStarting:
		return deepProgressRunningText(st)
	case deepPhaseDone:
		return deepProgressDoneText(st)
	case deepPhaseCancelled:
		return deepProgressCancelledText(st)
	case deepPhaseTimeout:
		return deepProgressFailedText(st, true)
	case deepPhaseFailed:
		return deepProgressFailedText(st, false)
	}
	return ""
}

// deepProgressCancelledText 是用户主动中断时的正文。
//
// 与「失败」分开写：这是用户自己的决定，不该用警告口吻教训他，
// 但必须说清「已经做的不会撤销」。
func deepProgressCancelledText(st deepRunStats) string {
	var sb strings.Builder
	sb.WriteString("您中断了本轮深度修复，会话已停止。\n\n")

	elapsed := ""
	if !st.StartedAt.IsZero() && !st.EndedAt.IsZero() {
		elapsed = formatDeepDuration(st.EndedAt.Sub(st.StartedAt))
	}
	if elapsed != "" {
		sb.WriteString("中断前已运行 " + elapsed + "。\n")
	}
	sb.WriteString(fmt.Sprintf("已执行工具调用 %d 个，其中修改类 %d 个。\n\n", st.ToolCalls, st.WriteCalls))

	if sec := regResultsSection(st); sec != "" {
		sb.WriteString(sec)
		sb.WriteString("\n")
	}

	if st.WriteCalls == 0 {
		sb.WriteString("好消息：中断前它没有做任何修改，系统状态与开始前一致。\n")
	} else {
		sb.WriteString("注意：中断只能阻止后续动作，已经执行的修改不会自动撤销。\n")
		sb.WriteString("深度修复不记录回滚点，这部分需要您自己确认。\n")
	}
	return sb.String()
}

// deepIsWriteTool 判断一次工具调用是不是「修改类」。
//
// 依据 ACP 的 ToolKind 取值（protocol.go 的 toolCall.kind）：
// read/search/think/fetch 是只读，edit/delete/move/execute 会改东西。
// 未知 kind 保守算作「写」——宁可多提示一次，也不要漏报一次修改。
func deepIsWriteTool(kind string) bool {
	switch kind {
	case "read", "search", "think", "fetch":
		return false
	case "edit", "delete", "move", "execute":
		return true
	}
	return true
}
