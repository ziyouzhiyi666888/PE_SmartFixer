package main

// v1.11 申请单的"编排"部分：从 AI 的回答里认出申请单 → 校验 → 读旧值存备份 →
// 弹窗问人 → 写 → 读回 → 写病历 → 把结论回给 AI。
//
// 为什么单独一个文件：
//   - registryapply.go 是纯逻辑（能单测、不碰系统）
//   - registryexec.go 是执行层（只跟 reg 命令打交道）
//   - 这里负责"什么时候触发、跟谁说、失败怎么收拾"，三块职责不能混
//
// 放在 acplaunch.go 里会让那个文件继续膨胀，而 acplaunch.go 已经 900 多行。

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// regClaimMinRunes 是允许触发一次申请单判定的最短长度。
//
// 设 20 是为了过滤掉流式输出刚吐出来的"好""我来看看"这种碎句子——
// 它们不可能包含一整张申请单，每片都去正则扫一遍纯属浪费。
const regClaimMinRunes = 20

// regClaimMaxRounds 一轮会话里最多受理几张申请单。
//
// 给 8 足够：一个服务改 Start+Type 就算一张，8 张已经能覆盖"存储驱动 +
// 关键服务全部起不来"这种最坏的场面。再多就是 AI 在乱试了，不如停下来。
const regClaimMaxRounds = 8

// regOffice 管住一轮会话里"申请单"的全部状态。
//
// 并发：ACP 读循环 goroutine 调 offer()，同一 goroutine 里随后弹窗执行，
// 所以这里其实只有一个写者，但用锁包住是因为收尾窗（UI goroutine）
// 会读 count/lastMsg，跨 goroutine 必须同步。
type regOffice struct {
	mu       sync.Mutex
	drive    string // 目标系统盘符，来自启动时的 targetDrive
	enabled  bool   // 只读档不开——那一档程序层就拒绝写，受理了也没处执行
	replyBuf strings.Builder
	seen     int // 已经处理过几张申请单（防重复受理同一张）
	applied  int
	changes  []string // 已改成的人话描述
	backups  []string
	rejected []string
	lastMsg  string
	failed   string
}

func newRegOffice(drive string, enabled bool) *regOffice {
	return &regOffice{drive: strings.TrimSpace(drive), enabled: enabled}
}

// 包级单例：与 gACPSession 同生命周期，startReasonixACP 里创建，收尾时清空。
var (
	regOfficeMu sync.Mutex
	gRegOffice  *regOffice
)

func setRegOffice(o *regOffice) {
	regOfficeMu.Lock()
	gRegOffice = o
	regOfficeMu.Unlock()
}

func clearRegOffice() {
	regOfficeMu.Lock()
	gRegOffice = nil
	regOfficeMu.Unlock()
}

func currentRegOffice() *regOffice {
	regOfficeMu.Lock()
	defer regOfficeMu.Unlock()
	return gRegOffice
}

// snapshotRegResults 把执行结果抄进 deepRunStats，供收尾窗使用。
func (o *regOffice) snapshotRegResults(st *deepRunStats) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	st.RegChanges = append([]string{}, o.changes...)
	st.RegBackups = append([]string{}, o.backups...)
	st.RegRejected = append([]string{}, o.rejected...)
	st.RegFailed = o.failed
}

// feed 收一段 AI 的正式回答，够长就试一次申请单。
//
// 返回一段要回给 AI 的话（已经改了什么 / 被拒了 / 没通过校验），以及是否真的
// 处理到了什么。返回空串表示"这段里没有申请单"，调用方什么都不用做。
//
// 为什么要攒着而不是逐片扫：reasonix 把回答按流式分片吐，
// [申请单] 和 JSON 常常被切在两片之间。攒到换行结尾再扫，
// 命中率比逐片高得多，也不用担心半张申请单被送去执行（extractRegApplyBlocks
// 本来就要求闭合标记，这里再挡一次）。
func (o *regOffice) feed(text string, force bool) (feedback string, handled bool) {
	if o == nil || !o.enabled {
		return "", false
	}
	if text != "" {
		o.replyBuf.WriteString(text)
	}
	if !force && o.replyBuf.Len() < regClaimMinRunes {
		return "", false
	}
	// 无论这次命中没有，扫过就清空：不清的话下一片会带着上一片一起再扫一遍，
	// 同一张申请单被受理两次就是二次修改。
	pending := o.replyBuf.String()
	o.replyBuf.Reset()
	if strings.TrimSpace(pending) == "" {
		return "", false
	}
	blocks := extractRegApplyBlocks(pending)
	if len(blocks) == 0 {
		return "", false
	}
	return o.handle(blocks), true
}

// handle 逐张处理申请单。
func (o *regOffice) handle(blocks []string) string {
	var outs []string
	for _, b := range blocks {
		o.mu.Lock()
		if o.applied+len(o.rejected) >= regClaimMaxRounds {
			o.mu.Unlock()
			outs = append(outs, fmt.Sprintf("程序已受理 %d 次注册表修改，本轮不再受理新的申请单。请直接用文字把还要改什么写清楚，交给用户判断。", regClaimMaxRounds))
			break
		}
		o.seen++
		drive := o.drive
		o.mu.Unlock()

		changes, err := parseRegApply(b)
		if err != nil {
			msg := "申请单没通过程序校验：" + err.Error() + "。这一张一个字都没改。"
			o.mu.Lock()
			o.rejected = append(o.rejected, err.Error())
			o.lastMsg = msg
			o.mu.Unlock()
			acpDiag("[申请单] 校验失败：%v", err)
			outs = append(outs, msg)
			continue
		}

		acpDiag("[申请单] 解析出 %d 条改动：%s", len(changes), regChangesBrief(changes))

		items, err := applyRegChanges(drive, changes, func(ready []regApplyItem) bool {
			body := regApplyDialogBody(ready)
			acpDiag("[申请单] 等待用户确认，共 %d 条", len(ready))
			return ShowRegApplyDialog(body)
		})

		if err == errRegDeclined {
			msg := "用户点了「不改」。这台电脑上什么都没动，备份文件也已经写好放在那里。不要再提同一张申请单，把想改的东西用文字说明给用户，让他自己决定。"
			o.mu.Lock()
			for _, it := range items {
				o.rejected = append(o.rejected, "用户拒绝："+regChangeHuman(it.Change, it.OldValue))
			}
			o.lastMsg = "用户拒绝了这张申请单，没有改动。"
			o.mu.Unlock()
			acpDiag("[申请单] 用户拒绝，未写入")
			outs = append(outs, msg)
			continue
		}
		if err != nil {
			msg := regApplySummary(items, err)
			o.mu.Lock()
			o.failed = err.Error()
			o.lastMsg = msg
			o.mu.Unlock()
			acpDiag("[申请单] 执行失败：%v", err)
			outs = append(outs, msg+"。不要再尝试同一条路，把情况和用户说清楚。")
			continue
		}

		// 成功：逐条记进病历，留痕（老语法 REG|服务名 仍然兼容）
		for _, it := range items {
			recordFixRound(regChangeAction(it.Change))
			o.mu.Lock()
			o.changes = append(o.changes, regChangeHuman(it.Change, it.OldValue))
			o.backups = append(o.backups, it.BackupPath)
			o.mu.Unlock()
		}
		o.mu.Lock()
		o.applied += len(items)
		sum := regApplySummary(items, nil)
		o.lastMsg = sum
		o.mu.Unlock()
		acpDiag("[申请单] 执行成功，%d 条已改并读回确认", len(items))
		outs = append(outs, sum+"\n\n改完了，你可以继续往下排查。")
	}
	if len(outs) == 0 {
		return ""
	}
	return strings.Join(outs, "\n\n")
}

// regChangesBrief 是日志用的一行摘要。
func regChangesBrief(changes []regChange) string {
	var parts []string
	for _, ch := range changes {
		parts = append(parts, ch.Service+"."+ch.ValueName+"="+ch.NewValue)
	}
	return strings.Join(parts, ", ")
}

// regResultsSection 是写在收尾窗里的「这一轮改了什么」。
//
// 没改过任何东西就返回空串——不要给没改过的一轮硬塞一段"本次未修改"
// 制造噪音，用户只需要不知道自己改了什么的那一段。
func regResultsSection(st deepRunStats) string {
	if len(st.RegChanges) == 0 && len(st.RegRejected) == 0 && st.RegFailed == "" {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n注册表改动记录：\n")
	if len(st.RegChanges) > 0 {
		sb.WriteString(fmt.Sprintf("　· 改成了 %d 项，每一项改完都读回来核对过：\n", len(st.RegChanges)))
		for _, c := range st.RegChanges {
			sb.WriteString("　　　" + c + "\n")
		}
		if len(st.RegBackups) > 0 {
			sb.WriteString("　· 旧值备份（要退回去就靠它）：\n")
			seen := map[string]bool{}
			for _, b := range st.RegBackups {
				if seen[b] {
					continue
				}
				seen[b] = true
				sb.WriteString("　　　" + b + "\n")
			}
		}
	} else {
		sb.WriteString("　· 注册表一项都没改。\n")
	}
	if len(st.RegRejected) > 0 {
		sb.WriteString("　· 没改的：\n")
		for _, r := range st.RegRejected {
			sb.WriteString("　　　" + r + "\n")
		}
	}
	if st.RegFailed != "" {
		sb.WriteString("　· 出错了：" + oneLine(st.RegFailed) + "\n")
		sb.WriteString("　　　如果写了一半失败，会用上面那份备份退回；不确定就重启看现象。\n")
	}
	return sb.String()
}

// regNow 单独抽出来是为了让测试能注入固定时间（病历里要写时间）。
var regNow = time.Now
