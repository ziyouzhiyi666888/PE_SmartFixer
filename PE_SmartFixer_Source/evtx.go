package main

// evtx.go（v1.19）：从离线系统盘的 System.evtx 里提取 BugCheck 事件。
//
// 为什么要这个：PAGEDU64 转储里拿不到可信的驱动名（文件名字段是定长截断的），
// 但事件日志里的 BugCheck 事件（EventID 1001，来源 "BugCheck"）记录了完整的
// 停止代码、四个参数，有时还带着出事驱动的信息。两个数据源交叉印证，AI 的诊
// 断更准。
//
// 实现方式：不完整解析 EVTX 的 BinXml（那东西几千行都写不完），而是在记录级别
// 做定向扫描：
//
//  1. 验证文件头 "ElfFile"，拒绝非 EVTX 文件。
//  2. 按 64KB 切块遍历（每个 Chunk 以 "ElfChnk" 开头）。
//  3. 在 Chunk 内按记录魔数（0x00002a2a）定位每条记录。
//  4. 在记录的 BinXml 字节里扫描 UTF-16LE 格式的 BugCheck 数据模式——
//     BugCheck 事件的 EventData 包含一段字符串，格式为：
//       "0xHHHHHHHH (0xHHHH..., 0xHHHH..., 0xHHHH..., 0xHHHH...)"
//     这个模式非常有辨识度，别的事件几乎不会出现。
//  5. 从记录头部取 FILETIME 时间戳作为事件时间。
//
// 设计原则（每一条都对应一个真实的坑）：
//
//  1. 永不返回错误给调用方。读不到就返回空切片，绝不阻断深度修复启动。
//  2. 大文件不全读。System.evtx 可能有几十 MB，在 PE 的慢盘上全读进内存
//     会明显卡顿。按 Chunk 逐块读，每块 64KB。
//  3. 时间取记录头里的 FILETIME，不取文件时间。事件日志会被压缩、移动、
//     备份，文件时间不可信。
//  4. 最多返回 evtxMaxResults 条，防止事件日志里堆了几百条旧 BugCheck
//     把提示词撑爆。

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// evtxMaxResults 最多返回几条 BugCheck 事件。
const evtxMaxResults = 8

// evtxMaxFileSize 超过这个大小就不读了（100MB），保护慢盘。
const evtxMaxFileSize = 100 << 20

// evtxBugCheck 是从事件日志里读出来的一条 BugCheck 事件。
type evtxBugCheck struct {
	StopCode uint32
	Params   [4]uint64
	Time     time.Time // 事件记录时间
}

// evtxFilePath 返回目标系统盘上 System.evtx 的路径。
func evtxFilePath(systemDrive string) string {
	d := strings.TrimSpace(systemDrive)
	d = strings.TrimSuffix(d, ":")
	d = strings.TrimSuffix(d, "\\")
	d = strings.TrimSpace(d)
	if len(d) != 1 {
		return ""
	}
	return strings.ToUpper(d) + ":\\Windows\\System32\\winevt\\Logs\\System.evtx"
}

// scanEvtxBugChecks 从目标盘的 System.evtx 里提取 BugCheck 事件。
//
// 永远不返回错误：读不到就返回 nil。
func scanEvtxBugChecks(systemDrive string) []evtxBugCheck {
	path := evtxFilePath(systemDrive)
	if path == "" {
		return nil
	}
	return parseEvtxBugChecks(path)
}

// parseEvtxBugChecks 解析一个 EVTX 文件里的 BugCheck 事件。
func parseEvtxBugChecks(path string) []evtxBugCheck {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil || fi.Size() < evtxFileHeaderSize || fi.Size() > evtxMaxFileSize {
		return nil
	}

	// ---- 验证文件头 ----
	hdr := make([]byte, evtxFileHeaderSize)
	if _, err := f.ReadAt(hdr, 0); err != nil {
		return nil
	}
	if string(hdr[:8]) != "ElfFile\x00" {
		return nil
	}

	// ---- 逐 Chunk 遍历 ----
	var results []evtxBugCheck
	fileSize := fi.Size()

	for off := int64(evtxFileHeaderSize); off+evtxChunkSize <= fileSize && len(results) < evtxMaxResults; off += evtxChunkSize {
		chunk := make([]byte, evtxChunkSize)
		n, err := f.ReadAt(chunk, off)
		if err != nil && n < evtxChunkHeaderSize {
			continue
		}
		chunk = chunk[:n]

		if string(chunk[:8]) != "ElfChnk\x00" {
			continue
		}

		// 在 Chunk 内遍历记录
		recs := extractBugChecksFromChunk(chunk)
		results = append(results, recs...)
	}

	if len(results) > evtxMaxResults {
		results = results[:evtxMaxResults]
	}
	return results
}

// EVTX 格式常量
const (
	evtxFileHeaderSize = 4096  // 文件头固定 4KB
	evtxChunkSize      = 65536 // 每个 Chunk 固定 64KB
	evtxChunkHeaderSize = 512  // Chunk 头部大小
	evtxRecordMagic    = 0x00002a2a
)

// extractBugChecksFromChunk 在一个 Chunk 内扫描所有记录，返回 BugCheck 事件。
func extractBugChecksFromChunk(chunk []byte) []evtxBugCheck {
	if len(chunk) < evtxChunkHeaderSize {
		return nil
	}

	var results []evtxBugCheck

	// 记录从 Chunk 偏移 0x200 开始
	pos := evtxChunkHeaderSize
	for pos+28 < len(chunk) { // 记录头至少 24 字节 + 一点内容
		// 找记录魔数
		if pos+4 > len(chunk) {
			break
		}
		magic := binary.LittleEndian.Uint32(chunk[pos:])
		if magic != evtxRecordMagic {
			pos++
			continue
		}

		// 记录头：
		// 0x00: Magic (4)
		// 0x04: Size (4)
		// 0x08: RecordId (8)
		// 0x10: Timestamp (8) — FILETIME
		// 0x18: BinXml 数据开始
		if pos+0x18 > len(chunk) {
			break
		}
		recSize := int(binary.LittleEndian.Uint32(chunk[pos+4:]))
		if recSize < 0x18 || recSize > 65536 || pos+recSize > len(chunk) {
			pos += 4
			continue
		}

		record := chunk[pos : pos+recSize]
		ts := binary.LittleEndian.Uint64(record[0x10:])
		binxml := record[0x18:]

		// 在 BinXml 里扫描 BugCheck 数据模式
		if bc, ok := extractBugCheckFromBinXml(binxml, ts); ok {
			results = append(results, bc)
		}

		pos += recSize
	}
	return results
}

// extractBugCheckFromBinXml 在一条记录的 BinXml 字节里寻找 BugCheck 数据。
//
// BugCheck 事件的 EventData 包含一段这样的字符串（UTF-16LE）：
//   "0x0000003b (0x00000000c0000005, 0xfffff804060d86d3, ...)"
//
// 策略：扫描 UTF-16LE 编码的 "0x" 后跟十六进制数字的模式。如果在一条记录
// 里找到 ≥ 2 个这样的值，且第一个看起来像 32 位停止码（≤8 位十六进制），
// 就认定是 BugCheck 数据。
func extractBugCheckFromBinXml(data []byte, filetime uint64) (evtxBugCheck, bool) {
	hexValues := scanUTF16HexValues(data)
	if len(hexValues) < 2 {
		return evtxBugCheck{}, false
	}

	// 第一个值应该是 32 位停止码（高 32 位为 0 或值本身 ≤ 0xFFFFFFFF）
	code := hexValues[0]
	if code > 0xFFFFFFFF {
		return evtxBugCheck{}, false
	}

	// 额外验证：停止码不能是 0（和 dump.go 一致），也不能太离谱
	if code == 0 {
		return evtxBugCheck{}, false
	}

	bc := evtxBugCheck{
		StopCode: uint32(code),
		Time:     filetimeToTime(filetime),
	}
	for i := 0; i < 4 && i+1 < len(hexValues); i++ {
		bc.Params[i] = hexValues[i+1]
	}
	return bc, true
}

// scanUTF16HexValues 扫描字节切片里所有 UTF-16LE 编码的十六进制值。
//
// 匹配模式："0x" 或 "0X" 后跟 1~16 位十六进制数字（0-9, a-f, A-F），
// 以非十六进制字符结束。
//
// 返回按出现顺序排列的值切片。最多返回 8 个，够用了。
func scanUTF16HexValues(data []byte) []uint64 {
	var values []uint64
	const maxValues = 8

	i := 0
	for i+3 < len(data) && len(values) < maxValues {
		// 找 UTF-16LE 的 "0" (0x30, 0x00) 后跟 "x" 或 "X" (0x78/0x58, 0x00)
		if data[i] == 0x30 && data[i+1] == 0x00 &&
			(data[i+2] == 0x78 || data[i+2] == 0x58) && data[i+3] == 0x00 {
			// 从 "0x" 之后开始读十六进制数字
			j := i + 4
			var val uint64
			digits := 0
			for j+1 < len(data) && digits < 16 {
				ch := data[j]
				hi := data[j+1]
				if hi != 0x00 {
					break // 不是 ASCII 范围的 UTF-16 字符
				}
				d, ok := hexDigitValue(ch)
				if !ok {
					break
				}
				val = val<<4 | uint64(d)
				digits++
				j += 2
			}
			if digits >= 1 {
				values = append(values, val)
				i = j
				continue
			}
		}
		i += 2 // UTF-16LE 按 2 字节步进
	}
	return values
}

// hexDigitValue 返回一个 ASCII 十六进制字符的值。
func hexDigitValue(ch byte) (byte, bool) {
	switch {
	case ch >= '0' && ch <= '9':
		return ch - '0', true
	case ch >= 'a' && ch <= 'f':
		return ch - 'a' + 10, true
	case ch >= 'A' && ch <= 'F':
		return ch - 'A' + 10, true
	}
	return 0, false
}

// filetimeToTime 把 Windows FILETIME（100 纳秒，从 1601-01-01 起）转成 Go time.Time。
func filetimeToTime(ft uint64) time.Time {
	if ft == 0 {
		return time.Time{}
	}
	// FILETIME 是从 1601-01-01 开始的 100 纳秒刻度
	// Unix 纪元是 1970-01-01，差 11644473600 秒
	const epochDiff = 116444736000000000 // 100ns 单位
	if ft < epochDiff {
		return time.Time{}
	}
	nsec := (ft - epochDiff) * 100
	return time.Unix(0, int64(nsec))
}

// evtxBugCheckSection 生成【事件日志 BugCheck 记录】提示词段落。
// 没有记录时返回空串。
func evtxBugCheckSection(events []evtxBugCheck) string {
	if len(events) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("【事件日志 BugCheck 记录】（程序从目标盘的 System.evtx 里读出）\n")

	for i, e := range events {
		if i >= 5 { // 提示词里最多列 5 条，太多了塞不下
			sb.WriteString("（还有 " + itoa(len(events)-5) + " 条更早的记录，已省略。）\n")
			break
		}
		code := "0x" + hex8(e.StopCode)
		sb.WriteString("- " + code)
		if h := stopCodeHint(e.StopCode); h != "" {
			sb.WriteString("（" + h + "）")
		}
		sb.WriteString("，参数：")
		for j, p := range e.Params {
			if j > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString("0x" + hex16(p))
		}
		if !e.Time.IsZero() {
			sb.WriteString("，时间：" + e.Time.Local().Format(timeFormatHuman))
		}
		sb.WriteString("\n")
	}

	sb.WriteString("- 事件日志里的 BugCheck 记录和转储文件是两个独立数据源，可以交叉验证。")
	sb.WriteString("如果两边的停止码和时间对得上，可信度更高。\n")
	return sb.String()
}

// evtxMissingSection 生成"查了事件日志但没有 BugCheck 记录"的说明。
//
// 与 crashMissingSection 同理：不写的话模型会以为程序没查。
func evtxMissingSection(systemDrive string) string {
	d := strings.TrimSpace(systemDrive)
	if d == "" {
		return ""
	}
	p := evtxFilePath(d)
	if p == "" {
		return ""
	}
	// 文件不存在就不报了——可能是 XP 或者事件日志被清掉
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return "【事件日志 BugCheck 记录】\n" +
		"- 程序查了目标盘的 System.evtx，没有找到 BugCheck 事件。\n" +
		"- 这不代表没崩过：事件日志可能被清空、文件可能损坏、也可能崩溃时来不及写入。\n"
}

// hex16 输出 16 位十六进制（大写）。用于 64 位参数。
func hex16(v uint64) string {
	const digits = "0123456789ABCDEF"
	b := make([]byte, 16)
	for i := 15; i >= 0; i-- {
		b[i] = digits[v&0xF]
		v >>= 4
	}
	return string(b)
}

// evtxSearchDir 返回事件日志目录，测试用。
func evtxSearchDir(systemDrive string) string {
	return filepath.Dir(evtxFilePath(systemDrive))
}
