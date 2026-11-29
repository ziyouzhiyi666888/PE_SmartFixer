package main

// correlation.go（v1.19）：多条转储关联分析。
//
// 为什么要这个：v1.18 之前 scanCrashes 只取"最新那一条"，但目录里可能
// 有好几份转储。连续多次同一停止码、或密集蓝屏、或反复出现内存类错误，
// 这些"模式"比单条记录的信息量大得多——能帮 AI 一眼分清"偶发软件故障"
// 和"硬件快要坏了"。
//
// 设计原则：
//
//  1. 只分析已经成功解析出停止码的转储。读不出来的文件不参与统计，
//     避免把"文件损坏"误判成"多种不同故障"。
//  2. 阈值宁严勿松：同一停止码出现 ≥ 2 次才报"反复出现"，
//     24 小时内 ≥ 3 次才报"高频崩溃"。避免拿一两次偶发往硬件故障上靠。
//  3. 输出是给 AI 看的提示词段落，不是给用户看的 UI。措辞保守：
//     只说"值得注意""建议检查"，不说"一定是 xx 坏了"。
//  4. 没有模式可报时返回空串，整段消失，不留空标题。

import (
	"sort"
	"strings"
	"time"
)

// correlationMinDumps 至少要有这么多条转储才做关联分析，否则没有统计意义。
const correlationMinDumps = 2

// correlationRepeatThreshold 同一停止码出现 ≥ 这个次数才报"反复出现"。
const correlationRepeatThreshold = 2

// correlationFrequentCount 在 correlationFrequentWindow 内 ≥ 这个次数报"高频"。
const correlationFrequentCount = 3

// correlationFrequentWindow 高频崩溃的时间窗口。
const correlationFrequentWindow = 24 * time.Hour

// crashPattern 是一次关联分析的完整结果。
type crashPattern struct {
	Total     int  // 参与分析的转储总数
	HasIssues bool // 是否发现了值得报告的模式

	// 下面三个字段互相不互斥，可以同时为真
	Repeated       bool   // 同一停止码反复出现
	RepeatedCode   uint32 // 反复出现的停止码
	RepeatedCount  int    // 出现次数
	MemoryRelated  bool   // 多条转储都是内存类错误
	FrequentCrash  bool   // 短时间内密集崩溃
	FrequentSpan   time.Duration
	FrequentInSpan int // 窗口内的崩溃次数
}

// memoryStopCodes 是与内存问题强相关的停止码集合。
//
// 只收最典型的几个。0x50 和 0x1A 是教科书级别的"换内存条"信号，
// 0xC5 和 0xC2 是驱动越界但经常指向内存条本身不稳定。
var memoryStopCodes = map[uint32]bool{
	0x0000001A: true, // MEMORY_MANAGEMENT
	0x00000050: true, // PAGE_FAULT_IN_NONPAGED_AREA
	0x000000C2: true, // BAD_POOL_CALLER
	0x000000C5: true, // DRIVER_CORRUPTED_EXPOOL
}

// analyzeMultipleDumps 对一组解析成功的转储做关联分析。
//
// dumps 里只应该包含 StopCode != 0 的记录。调用方负责过滤。
func analyzeMultipleDumps(dumps []crashDump) crashPattern {
	p := crashPattern{Total: len(dumps)}
	if len(dumps) < correlationMinDumps {
		return p
	}

	// ---- 1. 同一停止码反复出现 ----
	codeCount := make(map[uint32]int)
	for _, d := range dumps {
		codeCount[d.StopCode]++
	}
	var topCode uint32
	var topCount int
	for c, n := range codeCount {
		if n > topCount {
			topCode = c
			topCount = n
		}
	}
	if topCount >= correlationRepeatThreshold {
		p.Repeated = true
		p.RepeatedCode = topCode
		p.RepeatedCount = topCount
		p.HasIssues = true
	}

	// ---- 2. 多条都是内存类错误 ----
	memCount := 0
	for _, d := range dumps {
		if memoryStopCodes[d.StopCode] {
			memCount++
		}
	}
	// 至少 2 条内存相关，且占比过半
	if memCount >= 2 && memCount*2 >= len(dumps) {
		p.MemoryRelated = true
		p.HasIssues = true
	}

	// ---- 3. 短时间内密集崩溃 ----
	// 把有时间的转储按时间排序，看最新若干条是否落在窗口内
	var withTime []crashDump
	for _, d := range dumps {
		if !d.Time.IsZero() {
			withTime = append(withTime, d)
		}
	}
	if len(withTime) >= correlationFrequentCount {
		sort.Slice(withTime, func(i, j int) bool {
			return withTime[i].Time.After(withTime[j].Time)
		})
		newest := withTime[0].Time
		count := 0
		for _, d := range withTime {
			if newest.Sub(d.Time) <= correlationFrequentWindow {
				count++
			}
		}
		if count >= correlationFrequentCount {
			oldest := withTime[count-1].Time
			p.FrequentCrash = true
			p.FrequentSpan = newest.Sub(oldest)
			p.FrequentInSpan = count
			p.HasIssues = true
		}
	}

	return p
}

// crashPatternSection 生成【崩溃模式分析】提示词段落。
// 没有值得报告的模式时返回空串。
func crashPatternSection(p crashPattern) string {
	if !p.HasIssues {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("【崩溃模式分析】（程序分析了目标盘上的 " + itoa(p.Total) + " 份崩溃转储）\n")

	if p.Repeated {
		code := "0x" + hex8(p.RepeatedCode)
		hint := stopCodeHint(p.RepeatedCode)
		sb.WriteString("- ⚠️ 同一停止码 " + code + " 反复出现了 " + itoa(p.RepeatedCount) + " 次")
		if hint != "" {
			sb.WriteString("（" + hint + "）")
		}
		sb.WriteString("。同一个码反复出现，通常指向同一个根因——可能是某个驱动、某块硬件、或某个注册表配置。\n")
	}

	if p.MemoryRelated {
		sb.WriteString("- ⚠️ 多条崩溃记录都指向内存相关错误（MEMORY_MANAGEMENT / PAGE_FAULT / BAD_POOL 等），")
		sb.WriteString("强烈建议用户先检查物理内存条（拔插重装、换槽、跑 memtest86+），确认硬件没问题后再做软件层面修复。\n")
	}

	if p.FrequentCrash {
		sb.WriteString("- ⚠️ 在 " + ageText(p.FrequentSpan) + " 的窗口内发生了 " + itoa(p.FrequentInSpan) + " 次崩溃，")
		sb.WriteString("属于高频崩溃。这种密度通常意味着系统有严重的底层问题（硬件故障、驱动严重冲突、文件系统损坏），")
		sb.WriteString("单靠修改一两个注册表项不太可能解决。\n")
	}

	sb.WriteString("- 以上分析基于转储文件的数量和内容，仅供参考。请结合用户描述和实际查到的情况综合判断。\n")
	return sb.String()
}

// collectAllDumps 收集目标盘上所有能成功解析的转储。
//
// 与 scanCrashes 的区别：scanCrashes 只返回最新的一条，这里返回全部。
// 只返回 StopCode != 0 的记录，损坏的/读不出来的不参与。
func collectAllDumps(systemDrive string) []crashDump {
	cands := collectDumpCandidates(systemDrive)
	if len(cands) == 0 {
		return nil
	}
	var out []crashDump
	for _, p := range cands {
		cd, err := crashDumpFromFile(p)
		if err != nil || cd.StopCode == 0 {
			continue
		}
		out = append(out, cd)
	}
	return out
}
