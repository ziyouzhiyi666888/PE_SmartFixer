package main

// dump.go（v1.9）：读目标系统盘的蓝屏崩溃记录（minidump 文件头）。
//
// 为什么要这个：v1.8 之前程序里没有任何一处解析 dump 的代码，深度修复只能
// 看到"目录里有几个 dmp、多大、什么时候"，二进制读出来是乱码。这一版只做
// 一件事——把文件头里的错误码、参数、出事时正在跑的驱动、崩溃时间取出来，
// 拼成一段人话，交给 AI 当"线索"。
//
// 设计原则（每一条都对应一个真实的坑）：
//
//  1. 只读文件开头一小段。minidump 可以是几百 MB，整读在 PE 里要好几秒，
//     而需要的信息全在前 32KB 里。
//  2. 时间取文件头里记录的崩溃时间，不取文件修改时间。文件时间会被拷贝、
//     杀毒、备份改写；头里的时间是系统崩溃那一刻写死的。
//  3. "最新"不等于"这次"。dump 不是每次蓝屏都能写出来（磁盘驱动自己崩了、
//     分区满了、系统关了转储）。所以必须把"距今几天"一起交给 AI，超过阈值
//     明确标注"可能不是这次崩溃"。宁可说没有，也不许拿旧记录硬充。
//  4. 永不返回错误给调用方。读不到就返回"没有记录"，绝不阻断深度修复启动。

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// minidumpMagic 是 minidump 文件的固定开头（"MDMP"）。
var minidumpMagic = []byte{'M', 'D', 'M', 'P'}

// minidumpHeaderSize 是我们需要读的头部长度。
//
// 布局（小端）：
//
//	0x00 Signature  4 字节 "MDMP"
//	0x04 Version    4 字节
//	0x08 NumberOfStreams 4 字节
//	0x0C StreamDirectoryRva 4 字节
//	0x10 CheckSum   4 字节
//	0x14 TimeDateStamp 4 字节（Unix 秒）
//	0x18 Flags      8 字节
//
// 后面的流目录才知道崩溃信息在文件哪个位置，所以先读到这里，再按目录去取。
const minidumpHeaderSize = 0x20

// dumpMaxCandidates 最多检查几个候选文件。
//
// Minidump 目录里可能有几十上百个文件，每个都要 open+read 前 32KB，
// 在 PE 的慢盘上会明显拖时间。按修改时间倒序取前若干个足够——真正最新的
// 一定在这个窗口里，除非有人手工改了时间。
const dumpMaxCandidates = 8

// dumpStaleDays 超过这么多天就标注"可能不是这次崩溃"。
//
// 取 7 天：蓝屏多半是"最近才出问题"才送修，一周以前的记录参考价值有限，
// 但也不至于完全没用，所以是"标注"而不是"丢弃"。
const dumpStaleDays = 7

// dumpMaxDriverName 驱动名只保留这么长，太长会撑爆提示词。
const dumpMaxDriverName = 120

// crashDump 是一份解析出来的崩溃记录。
type crashDump struct {
	Path       string    // 文件绝对路径
	PagedDump  bool      // true 表示是 PAGEDU64 格式（系统蓝屏时默认写的那种）
	StopCode   uint32    // 停止代码，例如 0x0000007E
	Params     [4]uint32 // 停止代码的四个参数
	DriverName string    // 出事时正在执行的模块名，可能为空
	Time       time.Time // 崩溃时间，零值表示文件里没记
	Size       int64     // 文件大小，用于说明"是完整转储还是小型转储"
	Truncated  bool      // 驱动名被截断过
}

// crashInfo 是一次"查这个盘的崩溃记录"的完整结果。
type crashInfo struct {
	Found       bool           // 是否找到了可用记录
	Dump        crashDump      // Found 为真时有效
	Age         time.Duration
	Stale       bool           // 记录太旧，可能不是这次崩溃
	NoTime      bool           // 文件里没有时间信息，无法判断新旧
	Reason      string         // 没找到时的原因，直接给人看
	Pattern     crashPattern   // 多条转储关联分析（v1.19）
	Evtx        []evtxBugCheck // System.evtx 中的 BugCheck 事件（v1.19）
	EvtxMissing string         // 查了 System.evtx 但没找到时的说明（v1.19）
}

// minidumpSearchDirs 列出某个系统盘下的转储位置。
//
// MEMORY.DMP 放在 Windows 根目录（完整转储或内核转储），小型转储在
// Minidump 子目录。两处都要看：有些系统只留一个。
func minidumpSearchDirs(systemDrive string) (files []string, dirs []string) {
	d := strings.TrimSpace(systemDrive)
	d = strings.TrimSuffix(d, ":")
	d = strings.TrimSuffix(d, "\\")
	d = strings.TrimSpace(d)
	if len(d) != 1 {
		return nil, nil
	}
	root := strings.ToUpper(d) + ":\\Windows"
	dirs = []string{filepath.Join(root, "Minidump")}
	files = []string{filepath.Join(root, "MEMORY.DMP")}
	return files, dirs
}

// collectDumpCandidates 找出候选文件，按修改时间从新到旧，最多 dumpMaxCandidates 个。
func collectDumpCandidates(systemDrive string) []string {
	files, dirs := minidumpSearchDirs(systemDrive)
	if len(files) == 0 {
		return nil
	}

	type entry struct {
		path string
		mod  time.Time
	}
	var es []entry

	for _, d := range dirs {
		ents, err := os.ReadDir(d)
		if err != nil {
			continue // 目录不存在是常态（系统没开转储），不是错误
		}
		for _, e := range ents {
			if e.IsDir() {
				continue
			}
			if !strings.EqualFold(filepath.Ext(e.Name()), ".dmp") {
				continue
			}
			p := filepath.Join(d, e.Name())
			fi, err := e.Info()
			if err != nil {
				continue
			}
			es = append(es, entry{path: p, mod: fi.ModTime()})
		}
	}
	for _, f := range files {
		fi, err := os.Stat(f)
		if err != nil || fi.IsDir() {
			continue
		}
		es = append(es, entry{path: f, mod: fi.ModTime()})
	}

	sort.Slice(es, func(i, j int) bool { return es[i].mod.After(es[j].mod) })
	if len(es) > dumpMaxCandidates {
		es = es[:dumpMaxCandidates]
	}
	out := make([]string, 0, len(es))
	for _, e := range es {
		out = append(out, e.path)
	}
	return out
}

// dumpTimeDate 是 dump 头部里的时间字段位置。
const (
	offTimeDateStamp = 0x14
	offStreams       = 0x08
	offStreamDirRva  = 0x0C
)

// dumpStreamException 是"异常"流的类型号，停止代码在里面。
const dumpStreamException = 6

// dumpStreamSystemInfo 是"系统信息"流的类型号，用来确认文件完整。
const dumpStreamSystemInfo = 7

// dumpStreamModuleList 是"模块列表"流的类型号，用来把地址换成驱动名。
const dumpStreamModuleList = 4

// parseMinidumpFile 打开一个 dmp 文件，只读需要的小块，返回解析结果。
func parseMinidumpFile(path string) (crashDump, error) {
	f, err := os.Open(path)
	if err != nil {
		return crashDump{}, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return crashDump{}, err
	}
	cd := crashDump{Path: path, Size: fi.Size()}

	hdr := make([]byte, minidumpHeaderSize)
	if _, err := f.ReadAt(hdr, 0); err != nil {
		return crashDump{}, err
	}
	if !bytes.Equal(hdr[:4], minidumpMagic) {
		return crashDump{}, errors.New("不是 minidump 文件")
	}

	ts := binary.LittleEndian.Uint32(hdr[offTimeDateStamp:])
	if ts > 0 {
		cd.Time = time.Unix(int64(ts), 0)
	}

	nStreams := binary.LittleEndian.Uint32(hdr[offStreams:])
	dirRva := binary.LittleEndian.Uint32(hdr[offStreamDirRva:])
	// 每个目录项 12 字节：类型 4 + 数据大小 4 + 数据位置 4。
	// 上限防住损坏文件里离谱的 nStreams。
	if nStreams == 0 || nStreams > 512 || dirRva == 0 || int64(dirRva) >= fi.Size() {
		return cd, errors.New("流目录位置异常")
	}

	dir := make([]byte, int(nStreams)*12)
	if _, err := f.ReadAt(dir, int64(dirRva)); err != nil {
		return cd, err
	}

	readStream := func(typeID uint32) ([]byte, bool) {
		for i := uint32(0); i < nStreams; i++ {
			b := dir[i*12:]
			t := binary.LittleEndian.Uint32(b[0:])
			size := binary.LittleEndian.Uint32(b[4:])
			rva := binary.LittleEndian.Uint32(b[8:])
			if t != typeID || size == 0 || rva == 0 {
				continue
			}
			// 只接受落在文件内的区间；损坏文件里这些值可能是垃圾。
			if int64(rva)+int64(size) > fi.Size() || size > 1<<20 {
				return nil, false
			}
			buf := make([]byte, size)
			if _, err := f.ReadAt(buf, int64(rva)); err != nil {
				return nil, false
			}
			return buf, true
		}
		return nil, false
	}

	// ---- 异常流：停止代码 + 参数 + 出错地址 ----
	var faultAddr uint64
	if ex, ok := readStream(dumpStreamException); ok && len(ex) >= 24 {
		// MINIDUMP_EXCEPTION_STREAM：
		//	0x00 ThreadId 4
		//	0x04 对齐 4
		//	0x08 ExceptionRecord（MINIDUMP_EXCEPTION）：
		//		0x00 ExceptionCode 4
		//		0x04 ExceptionFlags 4
		//		0x08 ExceptionRecord 指针 8
		//		0x10 ExceptionAddress 8
		//		0x18 NumberParameters 4
		//		0x1C 对齐 4
		//		0x20 ExceptionInformation[15] 8×15
		exOff := uint32(8) // 跳过 ThreadId 与对齐
		cd.StopCode = binary.LittleEndian.Uint32(ex[exOff:])
		if len(ex) >= int(exOff)+0x20 {
			faultAddr = binary.LittleEndian.Uint64(ex[exOff+0x10:])
			n := binary.LittleEndian.Uint32(ex[exOff+0x18:])
			if n > 4 {
				n = 4
			}
			for i := uint32(0); i < n; i++ {
				p := exOff + 0x20 + i*8
				if int(p)+8 > len(ex) {
					break
				}
				// 参数是 64 位，但实际业务值都在低 32 位，取低半即可。
				cd.Params[i] = uint32(binary.LittleEndian.Uint64(ex[p:]))
			}
		}
	}

	// ---- 模块列表：把出错地址换算成模块名 ----
	if faultAddr != 0 {
		if ml, ok := readStream(dumpStreamModuleList); ok && len(ml) >= 4 {
			if name := moduleNameForAddress(ml, faultAddr); name != "" {
				if len([]rune(name)) > dumpMaxDriverName {
					name = string([]rune(name)[:dumpMaxDriverName])
					cd.Truncated = true
				}
				cd.DriverName = name
			}
		}
	}

	if cd.StopCode == 0 {
		return cd, errors.New("没有异常流，读不出停止代码")
	}
	return cd, nil
}

// moduleNameForAddress 在 MINIDUMP_MODULE_LIST 里找出包含 addr 的那个模块。
//
// 布局：
//
//	0x00 NumberOfModules 4
//	0x04 对齐 4
//	0x08 MINIDUMP_MODULE[NumberOfModules]
//
// MINIDUMP_MODULE 每个 108 字节，我们只用前三个字段：
//
//	0x00 BaseOfImage 8  模块加载地址
//	0x08 SizeOfImage 4  模块大小
//	0x0C CheckSum 4（跳过）
//	0x10 TimeDateStamp 4（跳过）
//	0x14 ModuleNameRva 4 → MINIDUMP_STRING{ Length(4 字节，字节数) ; Buffer(UTF-16LE) }
func moduleNameForAddress(ml []byte, addr uint64) string {
	const moduleSize = 108
	n := binary.LittleEndian.Uint32(ml[0:])
	if n == 0 || n > 4096 {
		return ""
	}
	const base = 8
	for i := uint32(0); i < n; i++ {
		off := base + int(i)*moduleSize
		if off+0x18 > len(ml) {
			return ""
		}
		e := ml[off:]
		imgBase := binary.LittleEndian.Uint64(e[0:])
		imgSize := uint64(binary.LittleEndian.Uint32(e[8:]))
		if imgSize == 0 || addr < imgBase || addr >= imgBase+imgSize {
			continue
		}
		nameRva := binary.LittleEndian.Uint32(e[0x14:])
		// 名字字符串不在模块列表自身的缓冲区里，而是在文件的另一个位置。
		// 这里拿不到文件句柄，交给调用方用 makeModuleNameReader 取。
		return "@rva:" + itoa(int(nameRva))
	}
	return ""
}

// crashDumpFromFile 解析并补齐模块名（需要再读一次文件里的字符串）。
func crashDumpFromFile(path string) (crashDump, error) {
	if isPagedDumpFile(path) {
		return parsePagedDumpFile(path)
	}
	cd, err := parseMinidumpFile(path)
	if err != nil {
		return cd, err
	}
	if strings.HasPrefix(cd.DriverName, "@rva:") {
		rva := strings.TrimPrefix(cd.DriverName, "@rva:")
		cd.DriverName = readMinidumpString(path, rva)
		if cd.DriverName == "" {
			cd.DriverName = "（无法定位模块名）"
		}
	}
	return cd, nil
}

// readMinidumpString 按 RVA 读一条 MINIDUMP_STRING。
func readMinidumpString(path, rvaText string) string {
	rva, ok := atoiSafe(rvaText)
	if !ok || rva <= 0 {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return ""
	}
	if int64(rva)+4 > fi.Size() {
		return ""
	}
	lenBuf := make([]byte, 4)
	if _, err := f.ReadAt(lenBuf, int64(rva)); err != nil {
		return ""
	}
	n := binary.LittleEndian.Uint32(lenBuf)
	// 长度是"字节数"，上限 4096 字节，挡住损坏文件里的离谱值。
	if n == 0 || n > 4096 || n%2 != 0 {
		return ""
	}
	if int64(rva)+4+int64(n) > fi.Size() {
		return ""
	}
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, int64(rva)+4); err != nil {
		return ""
	}
	// UTF-16LE → string
	u := make([]uint16, 0, n/2)
	for i := 0; i+1 < len(buf); i += 2 {
		u = append(u, binary.LittleEndian.Uint16(buf[i:]))
	}
	return strings.TrimSpace(utf16ToString(u))
}

// utf16ToString 把 UTF-16 码点切片转成 Go 字符串，遇到 0 结束。
func utf16ToString(u []uint16) string {
	var sb strings.Builder
	for _, c := range u {
		if c == 0 {
			break
		}
		sb.WriteRune(rune(c))
	}
	return sb.String()
}

// scanCrashes 查一个系统盘的崩溃记录，返回最新的那一条（若可用）。
//
// 永远不返回错误：调用方拿到的一定是一个可以直接拼进提示词的结构。
func scanCrashes(systemDrive string, now time.Time) crashInfo {
	cands := collectDumpCandidates(systemDrive)
	if len(cands) == 0 {
		return crashInfo{Reason: "目标盘里没有找到任何崩溃转储文件"}
	}

	var best crashDump
	var bestErr error
	var validDumps []crashDump
	found := false
	bad := 0
	for _, p := range cands {
		cd, err := crashDumpFromFile(p)
		if err != nil {
			bad++
			bestErr = err
			continue
		}
		validDumps = append(validDumps, cd)
		// 有时间的按时间比，没时间的退化成按修改时间（目录排序已经是这个顺序）
		if !found || dumpNewer(cd, best) {
			best = cd
			found = true
		}
	}
	if !found {
		r := "目标盘里有 " + itoa(len(cands)) + " 个转储文件，但都读不出内容"
		if bestErr != nil {
			r += "（" + bestErr.Error() + "）"
		}
		return crashInfo{Reason: r}
	}

	ci := crashInfo{
		Found:   true,
		Dump:    best,
		Pattern: analyzeMultipleDumps(validDumps),
	}
	if best.Time.IsZero() {
		ci.NoTime = true
		return ci
	}
	ci.Age = now.Sub(best.Time)
	if ci.Age < 0 {
		ci.Age = 0
	}
	if ci.Age > dumpStaleDays*24*time.Hour {
		ci.Stale = true
	}
	return ci
}

// dumpNewer 判断 a 是否比 b 更新。
func dumpNewer(a, b crashDump) bool {
	if !a.Time.IsZero() && !b.Time.IsZero() {
		return a.Time.After(b.Time)
	}
	if !a.Time.IsZero() != !b.Time.IsZero() {
		// 一个有准确时间、一个没有：有时间的优先，因为那是崩溃那一刻写的
		return !a.Time.IsZero()
	}
	return a.Path > b.Path // 都没时间时给个确定性顺序，避免同一份文件来回变
}

// crashSection 生成提示词里的【上次崩溃记录】一节。没有可用记录返回空串。
//
// 这一节的语气是刻意保守的：写"线索"不写"结论"，并且把"距今多久"摆在
// 显眼位置——AI 很容易把一段现成的事实当成唯一证据，必须提前拦住。
func crashSection(ci crashInfo, now time.Time) string {
	if !ci.Found {
		return ""
	}
	cd := ci.Dump

	var sb strings.Builder
	sb.WriteString("【上次崩溃记录】（程序从系统转储文件里读出，仅供参考）\n")

	if ci.NoTime {
		sb.WriteString("- 崩溃时间：文件里没有记录，无法判断是不是这次\n")
	} else {
		sb.WriteString("- 崩溃时间：" + cd.Time.Local().Format(timeFormatHuman) + "（距今 " + ageText(ci.Age) + "）\n")
		if ci.Stale {
			sb.WriteString("- ⚠️ 这条记录已经超过 " + itoa(dumpStaleDays) + " 天，**很可能不是这次崩溃**。" +
				"用户今天的故障可能根本没有写出转储（磁盘驱动崩了、分区满了、转储功能被关掉都会这样）。\n")
		}
	}

	code := "0x" + hex8(cd.StopCode)
	sb.WriteString("- 停止代码：" + code)
	if h := stopCodeHint(cd.StopCode); h != "" {
		sb.WriteString("（" + h + "）")
	}
	sb.WriteString("\n")

	sb.WriteString("- 参数：")
	for i, p := range cd.Params {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString("0x" + hex8(p))
	}
	sb.WriteString("\n")

	if d := strings.TrimSpace(cd.DriverName); d != "" {
		sb.WriteString("- 崩溃时正在运行的模块：" + d + "\n")
	}
	sb.WriteString("- 文件：" + cd.Path)
	if cd.Size > 0 {
		sb.WriteString("（" + sizeText(cd.Size) + "）")
	}
	sb.WriteString("\n")

	sb.WriteString("**怎么用**：这是崩溃那一刻的现场，只能说明「倒在哪里」，**不等于「谁把系统弄崩的」**。" +
		"真正的原因可能是内存条、硬盘、供电或驱动冲突，现场只是线索之一。" +
		"请把它和你自己的观察、以及用户描述结合起来判断，不要仅凭这一条下结论。\n")

	return sb.String()
}

// crashMissingSection 生成"查了但没有记录"的一节。
//
// 这一节必须存在：不写的话，模型会把"没提到"理解成"程序没查"，然后自己猜。
func crashMissingSection(ci crashInfo) string {
	if strings.TrimSpace(ci.Reason) == "" {
		return ""
	}
	return "【上次崩溃记录】\n- 程序查了目标盘的转储目录，" + ci.Reason + "。\n" +
		"- 没有崩溃记录**不代表没崩过**：转储文件可能没写出来（磁盘驱动自己崩了、分区满了、转储功能关闭）。\n" +
		"- 因此请不要把「没有记录」当成「系统没崩溃」，也不要编造崩溃原因，以用户描述和实际查到的情况为准。\n"
}

// crashHintForDiagnose 给「🚀 开始诊断」拼一句崩溃线索，接在用户描述后面一起发。
//
// 为什么不用 crashSection：那一节是按「智能体能自己去看文件」写的，几百字，
// 而开始诊断只发一次短请求，塞太长反而会把真正要紧的画面提示挤掉。
// 这里只给硬事实：停止码、驱动名、多大岁数。
//
// 读不到不算失败：诊断链路在 v1.16 之前的既定行为是「读不到就照常发」，
// 所以这里把所有异常都吞成一句话，绝不返回 error。
func crashHintForDiagnose(systemDrive string, now time.Time) string {
	return crashHintText(scanCrashes(systemDrive, now), now)
}

// crashHintText 把一次扫描结果拼成给诊断用的短线索，纯函数，方便单测。
func crashHintText(ci crashInfo, now time.Time) string {
	if !ci.Found {
		r := strings.TrimSpace(ci.Reason)
		if r == "" {
			r = "没找到崩溃记录"
		}
		return "【崩溃记录】" + r + "。请以用户描述和截图上的画面为准，不要编造崩溃原因。\n"
	}
	cd := ci.Dump
	var sb strings.Builder
	sb.WriteString("【崩溃记录】系统盘里有崩溃转储（程序读到的现场，只是线索，不等于原因）\n")
	if ci.NoTime {
		sb.WriteString("- 崩溃时间：文件里没有记录\n")
	} else {
		sb.WriteString("- 崩溃时间：" + cd.Time.Local().Format(timeFormatHuman) + "（距今 " + ageText(ci.Age) + "）\n")
		if ci.Stale {
			sb.WriteString("- 这条已经超过 " + itoa(dumpStaleDays) + " 天，很可能不是这次崩溃\n")
		}
	}
	code := "0x" + hex8(cd.StopCode)
	sb.WriteString("- 停止代码：" + code)
	if h := stopCodeHint(cd.StopCode); h != "" {
		sb.WriteString("（" + h + "）")
	}
	sb.WriteString("\n")
	if d := strings.TrimSpace(cd.DriverName); d != "" {
		sb.WriteString("- 崩溃时正在运行的模块：" + d + "\n")
	} else if cd.PagedDump {
		// PAGEDU64 转储里没有可信的驱动名字段（实测文件名是定长字段，超过
		// 几个字符就被截断成残名），宁可不给，也不给错。
		sb.WriteString("- 出事的驱动：这份转储里没有可读的驱动名，需要 WinDbg 才能看到，不要猜\n")
	}
	if cd.PagedDump && len(cd.Params) > 0 && cd.Params[0] != 0 {
		sb.WriteString("- 停止代码第 1 个参数：" + "0x" + hex8(cd.Params[0]) + "\n")
	}
	if ci.Pattern.HasIssues {
		if ci.Pattern.Repeated {
			sb.WriteString("- 关联提示：同一停止代码 0x" + hex8(ci.Pattern.RepeatedCode) + " 已出现 " + itoa(ci.Pattern.RepeatedCount) + " 次\n")
		}
		if ci.Pattern.MemoryRelated {
			sb.WriteString("- 关联提示：多条记录指向内存类错误，建议检查物理内存\n")
		}
		if ci.Pattern.FrequentCrash {
			sb.WriteString("- 关联提示：短时间内高频崩溃（" + itoa(ci.Pattern.FrequentInSpan) + " 次）\n")
		}
	}
	sb.WriteString("- 用法：拿它当方向，跟用户说的现象对上了才采信；对不上要说明为什么对不上。\n")
	return sb.String()
}

// stopCodeHint 给常见停止代码一句人话提示。返回空串表示没有收录。
//
// 只收录最常见的十几个：写多了反而容易误导，而且这些是跨版本稳定的。
func stopCodeHint(code uint32) string {
	switch code {
	case 0x0000000A:
		return "IRQL_NOT_LESS_OR_EQUAL，某个驱动在错误的优先级上访问了内存"
	case 0x0000001A:
		return "MEMORY_MANAGEMENT，内存管理出错，常见于内存条问题或驱动越界"
	case 0x0000001E:
		return "KMODE_EXCEPTION_NOT_HANDLED，内核模式异常未被处理"
	case 0x0000003B:
		return "SYSTEM_SERVICE_EXCEPTION，系统服务调用出错"
	case 0x00000050:
		return "PAGE_FAULT_IN_NONPAGED_AREA，访问了无效内存，常见于内存条问题"
	case 0x0000007B:
		return "INACCESSIBLE_BOOT_DEVICE，启动时读不到系统盘，常见于存储驱动缺失或模式改动（AHCI/RAID/IDE）"
	case 0x0000007E:
		return "SYSTEM_THREAD_EXCEPTION_NOT_HANDLED，某个驱动抛了未处理异常"
	case 0x0000007F:
		return "UNEXPECTED_KERNEL_MODE_TRAP，内核遇到不可恢复的陷阱，常见于硬件"
	case 0x0000009F:
		return "DRIVER_POWER_STATE_FAILURE，驱动没能正确响应电源状态切换"
	case 0x000000C2:
		return "BAD_POOL_CALLER，内存池被错误使用"
	case 0x000000C5:
		return "DRIVER_CORRUPTED_EXPOOL，驱动破坏了内存池"
	case 0x000000D1:
		return "DRIVER_IRQL_NOT_LESS_OR_EQUAL，驱动在错误优先级访问内存"
	case 0x000000ED:
		return "UNMOUNTABLE_BOOT_VOLUME，系统盘无法挂载，可能是文件系统损坏"
	case 0x000000EF:
		return "CRITICAL_PROCESS_DIED，关键系统进程意外结束"
	case 0x000000F4:
		return "CRITICAL_OBJECT_TERMINATION，关键对象意外终止，常见于硬盘掉线"
	case 0x00000109:
		return "CRITICAL_STRUCTURE_CORRUPTION，内核结构被篡改，可能是驱动或内存问题"
	case 0x00000124:
		return "WHEA_UNCORRECTABLE_ERROR，硬件报告不可纠正错误，常见于内存/CPU/供电"
	case 0x00000133:
		return "DPC_WATCHDOG_VIOLATION，某驱动卡住太久"
	case 0xC0000005:
		return "访问冲突（这个码通常出现在应用层，不是蓝屏主码）"
	}
	return ""
}

// hex8 输出 8 位十六进制（大写）。
func hex8(v uint32) string {
	const digits = "0123456789ABCDEF"
	b := make([]byte, 8)
	for i := 7; i >= 0; i-- {
		b[i] = digits[v&0xF]
		v >>= 4
	}
	return string(b)
}

// ageText 把时长说成人话："3 小时前" / "5 天前" / "刚刚"。
func ageText(d time.Duration) string {
	if d < time.Minute {
		return "刚刚"
	}
	if d < time.Hour {
		return itoa(int(d.Minutes())) + " 分钟前"
	}
	if d < 24*time.Hour {
		return itoa(int(d.Hours())) + " 小时前"
	}
	return itoa(int(d.Hours()/24)) + " 天前"
}

// sizeText 把字节数说成人话。
func sizeText(n int64) string {
	switch {
	case n >= 1<<30:
		return itoa(int(n>>30)) + " GB"
	case n >= 1<<20:
		return itoa(int(n>>20)) + " MB"
	case n >= 1<<10:
		return itoa(int(n>>10)) + " KB"
	}
	return itoa(int(n)) + " 字节"
}

// atoiSafe 解析非负整数，失败返回 false。比 strconv 少一个 import。
func atoiSafe(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
		if n > 1<<30 {
			return 0, false
		}
	}
	return n, true
}
