package main

import (
	"os"
	"strings"
	"time"
)

// prompt.go（v1.6）：深度修复发给 AI 的第一轮提示词。
//
// 为什么单独一个文件：这段文案是产品的一部分，要能被单测覆盖、能被逐字
// 审阅。放在 acplaunch.go 里会和进程管理混在一起，改一句话都要翻 500 行。
//
// 设计原则（逐条对应"为什么这么写"）：
//
//  1. 用户的原文放最前面。模型对开头最敏感，他描述的现象比任何模板都重要。
//  2. 每一段都是一个"开关"：没有相应数据，整段消失，不留空标题。
//     空标题会让模型以为"程序查了但没查到"，从而做出错误推断。
//  3. 盘符一律用变量 targetDrive，不写死 C:。PE 里盘符会被重新分配，
//     U 盘可能就被分到 C:——写死 C: 是把模型指向错误的分区。
//  4. 三档的差异只写在【本次权限档位】一节，其余共用。文案必须与 Reasonix
//     源码里的真实行为一致（只读直接拒绝不弹窗 / 受限只读直接放行 /
//     完全仍有若干强制询问），否则用户在弹窗里看到的承诺和实际不符。

// promptImageMax 是最多往提示词里列几张图。
//
// 截图是给人看的，模型一次看三张以上反而容易把不同画面混在一起，
// 所以显式限制并在超出时说明"只列了前 N 张"。
const promptImageMax = 3

// promptImage 是一张要交给模型的截图。
type promptImage struct {
	Path string // 绝对路径，已确认存在
	Time string // 拍摄/落盘时间，可为空

	// Attached 表示这张图的画面已经随消息发给模型了（v1.10 读图）。
	// false 时提示词里只有路径，模型看不到画面——文案必须说清楚，
	// 否则模型会"假装看过图"给出一堆编出来的错误码。
	Attached bool
}

// buildDeepPrompt 拼出发给 AI 的第一轮指令。
//
// 参数全部是"变量"，对应主界面与病历里的真实数据：
//
//	userText     用户输入框里的原话（cleanText 后的）
//	images       这一轮要用的截图（buildImagePlan 定下来的）
//	mode         三档之一（read-only / ask / bypassPermissions）
//	targetDrive  系统盘单字母，可能是空串
//	osVersion    readWindowsVersion 的结果，可能是空串
//	mem          长期记忆，字段可能全零
//
// 返回的字符串可以直接喂给 ACP 的 session/prompt。
func buildDeepPrompt(userText string, images []promptImage, mode, targetDrive, osVersion string, mem FixMemory) string {
	return buildDeepPromptWithCrash(userText, images, mode, targetDrive, osVersion, mem, crashInfo{})
}

// buildDeepPromptWithCrash 在 buildDeepPrompt 的基础上多带一份崩溃记录。
//
// 为什么要单独一个函数：v1.9 之前所有测试都在调 buildDeepPrompt，加一个必填
// 参数会把几十个用例全改一遍且看不出意图。这里保留老三档的行为不变，
// 新数据通过新入口传进来，谁需要谁用。
func buildDeepPromptWithCrash(userText string, images []promptImage, mode, targetDrive, osVersion string, mem FixMemory, crash crashInfo) string {
	var sb strings.Builder

	// ---- ① 用户原文 ----
	text := strings.TrimSpace(userText)
	if text == "" {
		// 正常情况下 acplaunch 已经在前面拦掉了。真走到这里说明调用方漏了检查，
		// 给一句中性的话，总比发一个空 prompt 让模型自己瞎猜强。
		text = "（用户没有填写现象描述）"
	}
	sb.WriteString("【用户描述的现象】\n")
	sb.WriteString(text)
	sb.WriteString("\n")

	// ---- ② 故障截图（有图才出现） ----
	if sec := imageSection(images); sec != "" {
		sb.WriteString("\n")
		sb.WriteString(sec)
	}

	// ---- ③ 运行环境 ----
	sb.WriteString("\n")
	sb.WriteString(envSection(targetDrive, osVersion))

	// ---- ④ 本次权限档位（三档唯一不同处） ----
	sb.WriteString("\n")
	sb.WriteString(modeSection(mode, targetDrive))

	// ---- ⑤ 上次崩溃记录（有记录才有内容；查过没查到也留一句，避免模型以为没查） ----
	if sec := crashSection(crash, time.Now()); sec != "" {
		sb.WriteString("\n")
		sb.WriteString(sec)
	} else if sec := crashMissingSection(crash); sec != "" {
		sb.WriteString("\n")
		sb.WriteString(sec)
	}

	// ---- ⑤.1 多条转储关联分析（v1.19，发现模式才出现） ----
	if sec := crashPatternSection(crash.Pattern); sec != "" {
		sb.WriteString("\n")
		sb.WriteString(sec)
	}

	// ---- ⑤.2 事件日志 BugCheck 记录（v1.19，有记录或显式查过才出现） ----
	if sec := evtxBugCheckSection(crash.Evtx); sec != "" {
		sb.WriteString("\n")
		sb.WriteString(sec)
	} else if crash.EvtxMissing != "" {
		sb.WriteString("\n")
		sb.WriteString(crash.EvtxMissing)
	}

	// ---- ⑥ 之前的尝试（三条各自有条件，全空则整段消失） ----
	if sec := historySection(mem); sec != "" {
		sb.WriteString("\n")
		sb.WriteString(sec)
	}

	// ---- ⑦ 申请单说明（只有能改东西的档位才教它怎么写；只读档给了也白搭） ----
	if mode != ModeReadOnly {
		sb.WriteString("\n")
		sb.WriteString(regApplyNotice())
	}

	// ---- ⑧ 行为要求（末条三档共用） ----
	sb.WriteString("\n")
	sb.WriteString(behaviorSection(mode, targetDrive))

	return sb.String()
}

// imageSection 生成【故障截图】一节。没图返回空串。
//
// v1.10 起区分两种投递方式：
//   - 图片本身已经随消息发给了模型（Attached=true）→ 只报张数与时间，
//     绝不再念一遍路径。念路径会让模型误以为"文件在那儿、我得自己去读"，
//     而去读又会被 --workspace-only 挡在 U 盘外面（v1.9 实测的坑）。
//   - 只给了路径（Attached=false，例如模型不收图）→ 老实说"我看不到图"，
//     并让模型去盘里翻或者叫用户直接说蓝屏代码。
func imageSection(images []promptImage) string {
	if len(images) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("【故障截图】\n")
	if anyImageAttached(images) {
		sb.WriteString("用户拍下了故障画面，图已经随这条消息一起发给你了，你直接看就行。\n")
	} else {
		sb.WriteString("用户拍下了故障画面，顺序按时间由近到远：\n")
	}
	shown := 0
	anyAttached := false
	for _, img := range images {
		if shown >= promptImageMax {
			break
		}
		p := strings.TrimSpace(img.Path)
		if p == "" {
			continue
		}
		if img.Attached {
			// 图已经发出去了，这一行只交代"第几张、什么时候拍的"
			sb.WriteString("- 第 " + itoa(shown+1) + " 张")
			if t := strings.TrimSpace(img.Time); t != "" {
				sb.WriteString("（" + t + "）")
			}
			sb.WriteString("\n")
			anyAttached = true
		} else {
			sb.WriteString("- " + p)
			if t := strings.TrimSpace(img.Time); t != "" {
				sb.WriteString("（" + t + "）")
			}
			sb.WriteString("\n")
		}
		shown++
	}
	if shown == 0 {
		// 有切片但路径全是空的，等于没图——不要留一个空小节
		return ""
	}
	if len(images) > shown {
		sb.WriteString("（共 " + itoa(len(images)) + " 张，以上只列了前 " + itoa(shown) + " 张。）\n")
	}
	if anyAttached {
		sb.WriteString("看图上写的是哪个错误码、哪一行提示，别自己编。图看不清就说看不清。\n")
	} else {
		sb.WriteString("注意：这些图的像素没有发给你，你只能看到路径，看不到画面。\n")
		sb.WriteString("不要假装看过图。要么用只读命令去那个路径确认文件在不在，要么直接问用户图上写的是什么错误码。\n")
	}
	return sb.String()
}

// anyImageAttached 判断这一批图里有没有真的把画面发出去。
func anyImageAttached(images []promptImage) bool {
	for _, img := range images {
		if img.Attached {
			return true
		}
	}
	return false
}

// envSection 生成【运行环境】一节。
//
// targetDrive 为空是必须处理的真实情况：硬盘掉线、RAID 驱动没加载、
// 或者用户根本还没挂上那个分区，都可能让探测失败。
func envSection(targetDrive, osVersion string) string {
	var sb strings.Builder
	sb.WriteString("【运行环境】\n")
	sb.WriteString("- 你在 WinPE 的只读救援环境里运行，用户刚经历了蓝屏，进不去系统。\n")
	if d := strings.TrimSpace(targetDrive); d != "" {
		sb.WriteString("- 目标系统盘是 " + d + ":（不是 C:，PE 里的盘符是重新分配的）。\n")
		sb.WriteString("- 临时文件、日志、脚本请放在 X: 盘，不要污染目标系统盘。\n")
	} else {
		sb.WriteString("- 未能自动识别系统盘。请先用 diskpart 的 list volume，或逐个 dir X:\\Windows 确认，再动手。\n")
		sb.WriteString("- 临时文件、日志、脚本请放在 X: 盘。\n")
	}
	if v := strings.TrimSpace(osVersion); v != "" {
		sb.WriteString("- 目标系统版本：" + v + "\n")
	}
	return sb.String()
}

// modeSection 生成【本次权限档位】一节，这是三档唯一的差异处。
//
// 每一句都对应 reasonix 源码里的真实行为，不是产品文案：
//   - 只读：verdict.go 的 ReadOnly 判定 → 写操作直接拒绝；
//     ⚠️ 但 v2.37.0 实测：只读档内部用的是 tool_approval=auto，
//     而 auto **不是只读**，它照样会对未命中 deny 规则的工具调用发审批请求。
//     所以"不弹窗"这句话是错的，已改掉——实测 reg query 在只读档下弹了 2 次审批框。
//   - 受限：permission.go decideBashSubject → 只读命令直接放行，改动的才问
//   - 完全：approval.go bypassAllowsLocked → 直接放行，但
//     RequiresFreshHumanApprovalTool 那一批仍然强制询问
func modeSection(mode, targetDrive string) string {
	var sb strings.Builder
	sb.WriteString("【本次权限档位：" + modeDisplayName(mode) + "】\n")

	switch mode {
	case ModeReadOnly:
		sb.WriteString("- 你这一轮没有写权限。任何修改注册表、写系统文件、改引导配置、启停服务的操作，都会在程序层被直接拒绝。\n")
		sb.WriteString("- 注意：这一档下你执行的命令仍然会弹窗让用户逐条点「允许」，弹窗不代表你做错了，但也意味着用户会被频繁打扰——所以只跑必要的查询，不要为了「多确认一下」而多跑命令。\n")
		sb.WriteString("- 被拒绝后不要换一种写法反复尝试绕过，那只会浪费时间。\n")
		sb.WriteString("- 被拒绝（blocked）时，只有在你确认修改已经真正写入磁盘、并且已经读回验证过的情况下，才可以在最终回答里说明「修改已完成」。如果没有任何写操作成功，就直接说明没写成、卡在哪，绝对不要谎报完成。\n")
		sb.WriteString("- 你的任务是：只做观察和诊断，最后给出明确的修复建议，告诉用户需要改什么、为什么改、改坏了怎么退回去。\n")

	case ModeGuarded:
		sb.WriteString("- 只读的查询命令（dir、reg query、sc query、diskpart 的 list 类）会直接执行，不会打扰用户。\n")
		sb.WriteString("- 任何可能修改系统的操作，程序会在执行前弹窗询问用户，用户必须手工点「允许」才会执行。所以不要指望它一定能执行成功。\n")
		sb.WriteString("- 用户点了「拒绝」，说明他不认可这一步。停下来问清楚，不要换个写法再试一次。\n")
		sb.WriteString("- 一次只提一个修改动作，改完确认结果再提下一个。用户要看清每一步。\n")
		sb.WriteString("- 内联脚本（powershell -Command、cmd /c、bash -c）、eval、xargs、find -exec 这一类，无论哪一档都会强制询问用户，不会因为是查询就放行。\n")
		sb.WriteString("- 注册表：你也不能直接执行 reg add。要改服务/驱动的启动方式，按【申请单】那一节写，程序会替你读旧值、存备份、弹窗问用户。\n")

	case ModeFull:
		sb.WriteString("- 用户已经在弹窗里明确看过风险说明、勾选同意，并在三档里主动选择了这一档。\n")
		sb.WriteString("- 常规的修改操作不会再弹窗询问，命令执行后立即生效，而且没有撤销按钮。\n")
		sb.WriteString("- 仍然有少数请求会强制询问用户（写程序配置、退出沙箱、联网出网等），遇到时按提示等用户决定。\n")
		sb.WriteString("- 危险动作（删注册表键、格盘、改启动配置、sc delete、删系统文件）执行前，先用一句话说明你在做什么、为什么、失败了怎么退回去。\n")
		sb.WriteString("- 注意：程序配置里的 deny 黑名单（deny = [\"Bash(diskpart*)\", ...]）在这一档同样生效，是硬拦，任何模式都不执行。请把它当成不存在，自己判断风险，不要试探边界。\n")
		sb.WriteString("- 注册表：你也不能直接执行 reg add。要改服务/驱动的启动方式，按【申请单】那一节写。弹窗确认是程序的固定流程，这一档也绕不过——不是不信任你，是因为改错了这台机器就起不来了。\n")

	default:
		// 未知档位：宁可当只读讲，也不能鼓励它动手
		sb.WriteString("- 当前档位未识别，按最保守的方式处理：只做只读排查，不要尝试任何修改。\n")
	}

	if d := strings.TrimSpace(targetDrive); d != "" {
		sb.WriteString("- 无论哪一档，可写范围都被限制在 " + d + ":\\ 以内，其他盘符写不进去，不要尝试。\n")
	}
	return sb.String()
}

// historySection 生成【之前的尝试】一节。三条都为空时返回空串。
//
// 拆成三个独立函数是为了让"哪条出现、哪条不出现"能被单测逐个钉住。
func historySection(mem FixMemory) string {
	lines := []string{
		historyActionLine(mem),
		historyDiagnoseLine(mem),
		historyAgentLine(mem),
	}
	body := strings.Join(lines, "")
	if strings.TrimSpace(body) == "" {
		return ""
	}
	return "【之前的尝试】\n" + body +
		"这些记录来自本程序在同一个系统盘上留下的病历文件。不要重复已经失败的方向。\n"
}

// historyActionLine 上一次到底改了什么。
//
// 只有"系统真的做过了动作"才写——LastAction 为空说明上一次根本没走到执行，
// 这时候写"上次改过 xx"会让模型去查一个不存在的问题。
func historyActionLine(mem FixMemory) string {
	act := strings.TrimSpace(mem.LastAction)
	if act == "" {
		return ""
	}
	who := "本程序"
	if mem.LastActor == ActorAgent {
		who = "AI 智能体（上一轮深度修复时）"
	}
	return "- 上一次" + who + "执行过：" + humanizeAction(act) + "（原始记录：" + act + "）\n"
}

// historyDiagnoseLine 常规诊断失败了几次。
func historyDiagnoseLine(mem FixMemory) string {
	if mem.DiagnoseCount <= 0 {
		return ""
	}
	s := "- 常规诊断（把截图交给视觉模型出修复方案）已经做过 " + itoa(mem.DiagnoseCount) + " 次，都没能让系统正常启动。\n"
	if mem.LastAction == "" {
		s += "  上一次没有真正执行任何修改，只是给出了建议。\n"
	}
	return s
}

// historyAgentLine 深度修复被拉起过几次。
//
// AgentCount 是"启动就算一次"，不是"失败才算"，所以这里必须说清楚
// "被拉起 N 次"而不是"失败 N 次"——否则模型会以为前几轮都跑完了。
func historyAgentLine(mem FixMemory) string {
	if mem.AgentCount <= 0 {
		return ""
	}
	s := "- 深度修复（就是你现在做的这件事）已经被启动过 " + itoa(mem.AgentCount) + " 次。\n"
	if t := strings.TrimSpace(mem.AgentLastTime); t != "" {
		s += "  最近一次：" + t + "。\n"
	}
	s += "  注意：只要启动就算一次，不代表每一次都跑完了，也不代表每一次都失败了。\n"
	return s
}

// behaviorSection 是最后一段，三档共用。
func behaviorSection(mode, targetDrive string) string {
	d := strings.TrimSpace(targetDrive)
	driveNote := "系统盘"
	if d != "" {
		driveNote = d + ": 盘"
	}
	var sb strings.Builder
	sb.WriteString("【行为要求】\n")
	sb.WriteString("- 先说结论：你判断最可能的原因是什么，把握有多大。\n")
	sb.WriteString("- 再给出顺序化的排查步骤。每一步写清楚：你要执行什么、预期看到什么、看不到说明什么。\n")
	sb.WriteString("- 能用只读命令查清楚的事情，先用只读命令查，不要直接改。\n")
	sb.WriteString("- " + driveNote + "以外的分区、U 盘、PE 内存盘一律不要碰，那里没有能修好这台机器的东西。\n")
	sb.WriteString("- 不确定的事情直说不确定，不要编造命令输出或注册表项名称。\n")
	sb.WriteString("- 如果判断是硬件故障（硬盘坏道、主控损坏、内存故障），立刻停下来告诉用户，不要继续在软件层折腾。\n")
	if mode == ModeReadOnly {
		sb.WriteString("- 这一档你只能给建议，不要打印一大段需要用户手工复制的命令。直接说结论。\n")
	}
	return sb.String()
}

// humanizeAction 把 REG|xxx 或 FILE|xxx|yyy 翻成一句人话。
//
// 病历里存的是程序自己的动作语法（四层白名单校验过），但直接丢给模型
// 会让它猜。翻成人话能显著减少无效推理。
func humanizeAction(action string) string {
	parts := strings.Split(action, ";")
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if len(p) >= 4 && strings.EqualFold(p[:4], "REG|") {
			svc := strings.TrimSpace(p[4:])
			if svc != "" {
				out = append(out, "把启动服务 "+svc+" 的启动类型改回正常值")
				continue
			}
		}
		if len(p) >= 5 && strings.EqualFold(p[:5], "FILE|") {
			rest := strings.Split(p[5:], "|")
			name := strings.TrimSpace(rest[0])
			rel := ""
			if len(rest) > 1 {
				rel = strings.TrimSpace(rest[1])
			}
			if name != "" {
				if rel != "" {
					out = append(out, "替换文件 "+name+"（位于 "+rel+"）")
				} else {
					out = append(out, "替换文件 "+name)
				}
				continue
			}
		}
		// 认不出来的原样带上，总比丢掉强
		out = append(out, p)
	}
	if len(out) == 0 {
		return strings.TrimSpace(action)
	}
	return strings.Join(out, "；")
}

// imagePromptInfo 从图片计划转成提示词要用的结构。
//
// 时间统一取文件的修改时间：用户从「选择截图」选进来的图，其修改时间
// 就是他截图那一刻，比程序的处理时间更接近事实。
func imagePromptInfo(paths []string) []promptImage {
	return imagePromptInfoAttached(paths, false)
}

// imagePromptInfoAttached 与 imagePromptInfo 相同，但由调用方声明画面是否已随消息发出。
func imagePromptInfoAttached(paths []string, attached bool) []promptImage {
	out := make([]promptImage, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		out = append(out, promptImage{Path: p, Time: fileTimeText(p), Attached: attached})
	}
	return out
}

// fileTimeText 读文件的修改时间，格式与病历里其他时间一致。
func fileTimeText(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fi.ModTime().Format(timeFormatHuman)
}

// timeFormatHuman 与 registry.go 里记录 last_repair_time 的格式保持一致。
const timeFormatHuman = "2006-01-02 15:04:05"
