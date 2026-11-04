package main

import (
	"fmt"
	"strings"
	"time"
)

// ============================================================
// v1.4 两级递进锁
//
// 这套判定回答的问题不是"修了几次"，而是"这台机器上还剩哪条路可走"。
// 判定顺序不能颠倒：
//
//	① 距离上次动手超过 24 小时 → 当作全新，三按钮全亮
//	② agent_count >= 3        → 全锁，只剩「导出诊断报告」
//	③ diagnose_count >= 3     → 锁截图 + 诊断，只剩「深度修复」
//	④ 否则                    → 三按钮全亮
//
// 为什么先看 agent 再看 human：深度修复失败 3 次，说明比常规诊断更强的
// 手段也用完了，这时候还允许常规诊断纯粹是浪费用户时间。
// ============================================================

// ActorHuman / ActorAgent 是 FixMemory.LastActor 的两个合法取值。
const (
	ActorHuman = "human" // 常规诊断（点「开始诊断」并执行完 AI 给的动作）
	ActorAgent = "agent" // 深度修复（点了「深度修复」并启动 Reasonix）
)

// 两个计数器的闸门。写成常量而不是字面量 3，
// 是为了让"改闸门"这件事只有一处要动。
const (
	humanFuseLimit = 3
	agentFuseLimit = 3
)

// fuseLevel 是四种界面状态。名字直接对应屏幕上的样子，不叫 fuseStage——
// 因为读代码的人关心的是"能点什么"，不是"第几阶段"。
type fuseLevel int

const (
	// fuseOpen：全新 / 超 24 小时 / 常规失败 1~2 次 —— 三按钮全亮
	fuseOpen fuseLevel = iota
	// fuseLockHuman：常规诊断 3 次没修好 —— 截图 + 诊断置灰，只剩深度修复
	fuseLockHuman
	// fuseLockAll：常规 3 次 + 深度修复 3 次都没修好 —— 全灰，只剩导出报告
	fuseLockAll
	// fuseClean：无病历 / 时间戳损坏 —— 等同于全新，并把文件销毁
	fuseClean
)

// String 只给测试和日志用，界面文案走 fuseBannerText。
func (l fuseLevel) String() string {
	switch l {
	case fuseClean:
		return "clean"
	case fuseLockAll:
		return "lock-all"
	case fuseLockHuman:
		return "lock-human"
	default:
		return "open"
	}
}

// ---------- 按钮可见性 ----------
//
// 三个常规按钮 + 一个只在全锁时出现的导出按钮。
// 单独抽出来是为了让"某个状态下哪些按钮可点"能被测试断言，
// 而不是散落在 createControls 和 WM_COMMAND 两层 if 里。

// btnImgEnabled 对应「📷 选择截图」。
// 常规诊断被锁后截图也没意义了——截了也没人看——所以它和诊断一起灰。
func btnImgEnabled(l fuseLevel) bool { return l == fuseOpen }

// btnStartEnabled 对应「🚀 开始诊断」。
func btnStartEnabled(l fuseLevel) bool { return l == fuseOpen }

// btnDeepEnabled 对应「🔧 深度修复」。
// 全锁之前一直可点：它正是"常规诊断不管用"时的那条路。
func btnDeepEnabled(l fuseLevel) bool { return l != fuseLockAll }

// btnExportVisible 对应「📄 导出诊断报告」。
// 注意是"显示/不显示"，不是"可点/不可点"——平时它根本不存在，
// 避免用户在有救的时候误点，把注意力从修复上引开。
func btnExportVisible(l fuseLevel) bool { return l == fuseLockAll }

// ---------- 判定 ----------

// decideFuse 是两级判定的纯函数，不碰磁盘。
//
// 时间戳解析失败视为初诊（fuseClean），和 v1.1 的保守方向一致：
// 病历坏了就当没病历，不能让一台正常机器因为一个坏 JSON 永远锁死。
func decideFuse(mem FixMemory, now time.Time) fuseLevel {
	t, err := time.ParseInLocation("2006-01-02 15:04:05", mem.LastRepairTime, time.Local)
	if err != nil {
		return fuseClean
	}
	if now.Sub(t) > 24*time.Hour {
		// 【24 小时主动防御】超过一天，判定上轮已修复成功，病历作废
		return fuseClean
	}
	// 顺序不可颠倒：先 agent 再 human
	if mem.AgentCount >= agentFuseLimit {
		return fuseLockAll
	}
	if mem.DiagnoseCount >= humanFuseLimit {
		return fuseLockHuman
	}
	return fuseOpen
}

// ---------- 界面文案 ----------

// fuseBannerText 是启动时写进主输入框的那段话。
//
// 每个状态都必须回答用户一个问题："我现在还能干什么，为什么。"
// 状态 0 返回空串——没失败的机器不该被一段话吓一跳。
func fuseBannerText(l fuseLevel, mem FixMemory) string {
	switch l {
	case fuseLockAll:
		return "\n🚨 常规诊断 " + itoa(mem.DiagnoseCount) + " 次 + 深度修复 " + itoa(mem.AgentCount) + " 次均未成功。\n" +
			"系统已锁定全部自动修复功能。\n\n" +
			"这通常意味着：物理硬盘坏道 / 主控损坏 / 底层引导被破坏 / 勒索病毒。\n" +
			"继续自动修改只会让原始数据更难恢复。\n\n" +
			"👉 请点击【导出诊断报告】，把文件发给懂电脑的人或维修店。\n" +
			"👉 如果可能，请先用 U 盘备份重要文件。\n"

	case fuseLockHuman:
		return "\n⚠️ 常规诊断已连续 " + itoa(mem.DiagnoseCount) + " 次未能修复。\n" +
			"现在只能使用【深度修复】，由 AI 智能体自主排查并动手修复。\n" +
			"注意：深度修复会消耗较多 token，且改动无法逐条撤销。\n" +
			lastActionLine(mem) +
			"\n👉 点【深度修复】继续。截图和常规诊断已置灰——同样的思路再试一次不会有不同结果。\n"

	default:
		// fuseOpen / fuseClean：状态 0 彻底安静；状态 1 给出上一次的回滚与禁区提示
		if mem.DiagnoseCount > 0 && mem.LastAction != "" {
			return "\n⚠️ 上一次修复未成功（动作：" + mem.LastAction + "）已自动回滚。\n" +
				"已把这条路径列为禁区，请重新描述现象后再诊断。\n"
		}
		return ""
	}
}

// lastActionLine 把"上次是智能体动的手"这件事补进提示里——
// 没有这句，用户会以为是程序自己改的。
func lastActionLine(mem FixMemory) string {
	if mem.LastActor != ActorAgent || mem.LastAction == "" {
		return ""
	}
	return "（上一次动手的是智能体，动作：" + mem.LastAction + "）\n"
}

// itoa 是 strconv.Itoa 的短别名，只为让上面几段文案读起来不被 import 打断。
func itoa(n int) string { return fmt.Sprintf("%d", n) }

// ---------- 导出报告要用的摘要 ----------

// fuseReasonText 用一句话解释"为什么锁住了"，写进导出的报告里。
func fuseReasonText(l fuseLevel, mem FixMemory) string {
	switch l {
	case fuseLockAll:
		return "常规诊断 " + itoa(mem.DiagnoseCount) + " 次与深度修复 " + itoa(mem.AgentCount) +
			" 次均未使系统恢复引导，判定为非软件层面的故障（硬件/引导区/病毒），程序主动停止继续写入。"
	case fuseLockHuman:
		return "常规诊断连续 " + itoa(mem.DiagnoseCount) +
			" 次未能修复，程序已停止自动执行有限动作，改由深度修复（能执行任意命令）继续排查。"
	case fuseClean:
		return "无历史记录或记录已过期（距上次超过 24 小时），按首次诊断处理。"
	default:
		return "未触发锁定。"
	}
}

// fuseHistoryText 是报告里的"这台机器都试过什么"一段。
//
// 诚实说明：JSON 只存最后一次的 last_action，更早的动作内容已被覆盖，
// 所以这里只能给次数和最近一次的具体动作，不编造完整时间线。
func fuseHistoryText(mem FixMemory) string {
	var b strings.Builder
	b.WriteString("常规诊断次数（diagnose_count）：" + itoa(mem.DiagnoseCount) + "\n")
	b.WriteString("深度修复启动次数（agent_count）：" + itoa(mem.AgentCount) + "\n")
	if mem.LastRepairTime != "" {
		b.WriteString("最近一次常规诊断： " + mem.LastRepairTime + "\n")
	}
	if mem.AgentLastTime != "" {
		b.WriteString("最近一次深度修复： " + mem.AgentLastTime + "\n")
	}
	if mem.LastAction != "" {
		who := "未知（老版本记录）"
		switch mem.LastActor {
		case ActorHuman:
			who = "常规诊断"
		case ActorAgent:
			who = "深度修复（智能体）"
		}
		b.WriteString("最近一次动作：" + mem.LastAction + "（由" + who + "执行）\n")
	}
	b.WriteString("\n注意：病历只保留最后一次的动作内容，更早的动作已被覆盖，\n" +
		"上面只有次数是累计的，无法还原每一次的细节。\n")
	return b.String()
}
