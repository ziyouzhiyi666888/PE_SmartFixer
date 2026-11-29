package main

// evtx_test.go（v1.19）：EVTX BugCheck 事件读取的测试。
//
// 全部用手工构造的 EVTX 字节，不依赖真实文件。
// 构造函数 buildTestEvtx 生成最小可解析的 EVTX 文件：
// 文件头 + 一个 Chunk（含若干记录）。
//
// BugCheck 事件的核心数据在 BinXml 里是 UTF-16LE 编码的十六进制字符串，
// 例如 "0x0000003b (0x00000000c0000005, ...)"。
// 这里构造的是这段字符串的 UTF-16LE 编码字节。

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// buildUTF16LE 把 ASCII 字符串转成 UTF-16LE 字节。
func buildUTF16LE(s string) []byte {
	out := make([]byte, len(s)*2)
	for i, c := range s {
		out[i*2] = byte(c)
		out[i*2+1] = 0
	}
	return out
}

// buildBugCheckData 构造 BugCheck 事件的 BinXml 数据段。
// 格式: "0xHHHHHHHH (0xHHHH..., 0xHHHH..., 0xHHHH..., 0xHHHH...)"
func buildBugCheckData(stopCode uint32, params [4]uint64) []byte {
	// 构造类似：0x0000003b (0x00000000c0000005, 0x0000000000000000, ...)
	s := "0x" + hex8(stopCode) + " (0x" + hex16(params[0]) +
		", 0x" + hex16(params[1]) +
		", 0x" + hex16(params[2]) +
		", 0x" + hex16(params[3]) + ")"
	return buildUTF16LE(s)
}

// timeToFiletime 把 Go time.Time 转成 Windows FILETIME。
func timeToFiletime(t time.Time) uint64 {
	if t.IsZero() {
		return 0
	}
	const epochDiff = 116444736000000000
	nsec := t.UnixNano()
	return uint64(nsec/100) + epochDiff
}

// buildTestEvtxRecord 构造一条 EVTX 记录。
func buildTestEvtxRecord(recordID uint64, t time.Time, binxml []byte) []byte {
	// 记录头 24 字节 + BinXml + 尾部 Size 副本 4 字节
	size := uint32(24 + len(binxml) + 4)
	// 对齐到 8 字节
	if size%8 != 0 {
		size = (size/8 + 1) * 8
	}
	rec := make([]byte, size)
	binary.LittleEndian.PutUint32(rec[0:], evtxRecordMagic)
	binary.LittleEndian.PutUint32(rec[4:], size)
	binary.LittleEndian.PutUint64(rec[8:], recordID)
	binary.LittleEndian.PutUint64(rec[0x10:], timeToFiletime(t))
	copy(rec[0x18:], binxml)
	binary.LittleEndian.PutUint32(rec[size-4:], size) // 尾部副本
	return rec
}

// buildTestEvtx 构造一个最小可解析的 EVTX 文件。
func buildTestEvtx(records [][]byte) []byte {
	// 文件头：4096 字节
	fileHeader := make([]byte, evtxFileHeaderSize)
	copy(fileHeader[:8], "ElfFile\x00")

	// Chunk：64KB
	chunk := make([]byte, evtxChunkSize)
	copy(chunk[:8], "ElfChnk\x00")

	// 把记录放进 Chunk（从偏移 0x200 开始）
	pos := evtxChunkHeaderSize
	for _, rec := range records {
		if pos+len(rec) > evtxChunkSize {
			break
		}
		copy(chunk[pos:], rec)
		pos += len(rec)
	}

	buf := make([]byte, evtxFileHeaderSize+evtxChunkSize)
	copy(buf, fileHeader)
	copy(buf[evtxFileHeaderSize:], chunk)
	return buf
}

// writeTestEvtx 把构造的 EVTX 写到临时文件。
func writeTestEvtx(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatalf("写测试 EVTX 失败：%v", err)
	}
	return p
}

// ========== 测试用例 ==========

// TestScanUTF16HexValues：从 UTF-16LE 字节里提取十六进制值。
func TestScanUTF16HexValues(t *testing.T) {
	s := "0x0000003B (0x00000000C0000005, 0xFFFFF804060D86D3, 0xFFFF9A019A01ECA0, 0x0000000000000000)"
	data := buildUTF16LE(s)
	vals := scanUTF16HexValues(data)
	if len(vals) < 5 {
		t.Fatalf("期望至少 5 个值，实际 %d", len(vals))
	}
	if vals[0] != 0x0000003B {
		t.Fatalf("第一个值应是 0x3B，实际 0x%X", vals[0])
	}
	if vals[1] != 0x00000000C0000005 {
		t.Fatalf("第二个值应是 0xC0000005，实际 0x%X", vals[1])
	}
}

// TestScanUTF16HexValuesEmpty：空数据不 panic。
func TestScanUTF16HexValuesEmpty(t *testing.T) {
	if vals := scanUTF16HexValues(nil); len(vals) != 0 {
		t.Fatal("空数据应返回空切片")
	}
	if vals := scanUTF16HexValues([]byte{1, 2, 3}); len(vals) != 0 {
		t.Fatal("无十六进制值应返回空切片")
	}
}

// TestScanUTF16HexValuesCaseInsensitive：大小写都要认。
func TestScanUTF16HexValuesCaseInsensitive(t *testing.T) {
	s := "0Xabcdef01 0x0A0B0C0D"
	data := buildUTF16LE(s)
	vals := scanUTF16HexValues(data)
	if len(vals) != 2 {
		t.Fatalf("期望 2 个值，实际 %d", len(vals))
	}
	if vals[0] != 0xABCDEF01 {
		t.Fatalf("大写 X 也要认：期望 0xABCDEF01，实际 0x%X", vals[0])
	}
}

// TestExtractBugCheckFromBinXml：能从 BinXml 里提取 BugCheck 数据。
func TestExtractBugCheckFromBinXml(t *testing.T) {
	ts := time.Date(2026, 11, 20, 15, 30, 0, 0, time.UTC)
	ft := timeToFiletime(ts)
	data := buildBugCheckData(0x3B, [4]uint64{0xC0000005, 0xFFFFF804060D86D3, 0, 0})

	bc, ok := extractBugCheckFromBinXml(data, ft)
	if !ok {
		t.Fatal("应该能提取到 BugCheck 数据")
	}
	if bc.StopCode != 0x3B {
		t.Fatalf("停止代码错：0x%X", bc.StopCode)
	}
	if bc.Params[0] != 0xC0000005 {
		t.Fatalf("参数 0 错：0x%X", bc.Params[0])
	}
	if bc.Params[1] != 0xFFFFF804060D86D3 {
		t.Fatalf("参数 1 错：0x%X", bc.Params[1])
	}
	// 时间也要正确
	if bc.Time.IsZero() {
		t.Fatal("时间不应为零")
	}
}

// TestExtractBugCheckRejectsNoHex：没有十六进制值时不应该瞎认。
func TestExtractBugCheckRejectsNoHex(t *testing.T) {
	data := buildUTF16LE("The system has rebooted without cleanly shutting down first.")
	if _, ok := extractBugCheckFromBinXml(data, 0); ok {
		t.Fatal("没有十六进制值不应认成 BugCheck")
	}
}

// TestExtractBugCheckRejectsSingleHex：只有一个十六进制值不够。
func TestExtractBugCheckRejectsSingleHex(t *testing.T) {
	data := buildUTF16LE("Error code 0x80070005")
	if _, ok := extractBugCheckFromBinXml(data, 0); ok {
		t.Fatal("只有一个十六进制值不应认成 BugCheck")
	}
}

// TestExtractBugCheckRejectsZeroCode：停止码为 0 不要。
func TestExtractBugCheckRejectsZeroCode(t *testing.T) {
	data := buildBugCheckData(0, [4]uint64{0xC0000005, 0, 0, 0})
	if _, ok := extractBugCheckFromBinXml(data, 0); ok {
		t.Fatal("停止码为 0 不应认成 BugCheck")
	}
}

// TestFileTimeConversion：FILETIME 和 time.Time 互转要正确。
func TestFileTimeConversion(t *testing.T) {
	// 2026-11-20 15:30:00 UTC
	ts := time.Date(2026, 11, 20, 15, 30, 0, 0, time.UTC)
	ft := timeToFiletime(ts)
	back := filetimeToTime(ft)
	diff := ts.Sub(back)
	if diff < 0 {
		diff = -diff
	}
	if diff > time.Second {
		t.Fatalf("时间互转误差过大：原始 %v，恢复 %v", ts, back)
	}
}

// TestFileTimeZero：零值 FILETIME 返回零值 time.Time。
func TestFileTimeZero(t *testing.T) {
	if !filetimeToTime(0).IsZero() {
		t.Fatal("零值 FILETIME 应返回零值时间")
	}
}

// TestParseEvtxBugChecksIntegration：完整流程测试——构造 EVTX → 解析 → 验证。
func TestParseEvtxBugChecksIntegration(t *testing.T) {
	ts1 := time.Date(2026, 11, 20, 15, 30, 0, 0, time.UTC)
	ts2 := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)

	rec1 := buildTestEvtxRecord(1, ts1,
		buildBugCheckData(0x7E, [4]uint64{0xC0000005, 0xFFFFF80100000000, 0, 0}))
	rec2 := buildTestEvtxRecord(2, ts2,
		buildBugCheckData(0x50, [4]uint64{0xFFFFF6FC40001000, 0, 0, 0}))
	// 一条非 BugCheck 记录
	rec3 := buildTestEvtxRecord(3, ts1, buildUTF16LE("Just a normal event log entry"))

	evtxData := buildTestEvtx([][]byte{rec1, rec2, rec3})
	dir := t.TempDir()
	path := writeTestEvtx(t, dir, "System.evtx", evtxData)

	results := parseEvtxBugChecks(path)
	if len(results) != 2 {
		t.Fatalf("应找到 2 条 BugCheck 事件，实际 %d", len(results))
	}

	if results[0].StopCode != 0x7E {
		t.Fatalf("第 1 条停止码错：0x%X", results[0].StopCode)
	}
	if results[1].StopCode != 0x50 {
		t.Fatalf("第 2 条停止码错：0x%X", results[1].StopCode)
	}
	if results[0].Params[0] != 0xC0000005 {
		t.Fatalf("第 1 条参数 0 错：0x%X", results[0].Params[0])
	}
}

// TestParseEvtxBadFile：非 EVTX 文件不 panic，返回空。
func TestParseEvtxBadFile(t *testing.T) {
	dir := t.TempDir()
	p := writeTestEvtx(t, dir, "bad.evtx", []byte("hello world"))
	if results := parseEvtxBugChecks(p); len(results) != 0 {
		t.Fatal("非 EVTX 文件应返回空切片")
	}
}

// TestParseEvtxTooShort：文件太短不 panic。
func TestParseEvtxTooShort(t *testing.T) {
	dir := t.TempDir()
	p := writeTestEvtx(t, dir, "short.evtx", []byte("ElfFile\x00"))
	if results := parseEvtxBugChecks(p); len(results) != 0 {
		t.Fatal("太短的文件应返回空切片")
	}
}

// TestParseEvtxNoRecords：有文件头和 Chunk 头但没有记录。
func TestParseEvtxNoRecords(t *testing.T) {
	evtxData := buildTestEvtx(nil)
	dir := t.TempDir()
	p := writeTestEvtx(t, dir, "empty.evtx", evtxData)
	if results := parseEvtxBugChecks(p); len(results) != 0 {
		t.Fatal("空 Chunk 应返回空切片")
	}
}

// TestEvtxBugCheckSectionContent：提示词段落要有关键信息。
func TestEvtxBugCheckSectionContent(t *testing.T) {
	events := []evtxBugCheck{
		{
			StopCode: 0x7E,
			Params:   [4]uint64{0xC0000005, 0, 0, 0},
			Time:     time.Date(2026, 11, 20, 15, 30, 0, 0, time.Local),
		},
		{
			StopCode: 0x7B,
			Params:   [4]uint64{0, 0, 0, 0},
			Time:     time.Date(2026, 11, 18, 10, 0, 0, 0, time.Local),
		},
	}
	s := evtxBugCheckSection(events)
	for _, want := range []string{
		"【事件日志 BugCheck 记录】",
		"0x0000007E",
		"0x0000007B",
		"交叉验证",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("提示词段落缺少 %q：\n%s", want, s)
		}
	}
}

// TestEvtxBugCheckSectionEmpty：空事件列表返回空串。
func TestEvtxBugCheckSectionEmpty(t *testing.T) {
	if s := evtxBugCheckSection(nil); s != "" {
		t.Fatalf("空事件列表不应输出内容，实际：%q", s)
	}
}

// TestEvtxFilePath：盘符解析正确。
func TestEvtxFilePath(t *testing.T) {
	cases := map[string]string{
		"C":    "C:\\Windows\\System32\\winevt\\Logs\\System.evtx",
		"c":    "C:\\Windows\\System32\\winevt\\Logs\\System.evtx",
		"D":    "D:\\Windows\\System32\\winevt\\Logs\\System.evtx",
		" E ":  "E:\\Windows\\System32\\winevt\\Logs\\System.evtx",
		"":     "",
		"AB":   "",
		"中文":   "",
	}
	for input, want := range cases {
		got := evtxFilePath(input)
		if got != want {
			t.Errorf("evtxFilePath(%q) = %q, want %q", input, got, want)
		}
	}
}

// TestHex16：64 位十六进制输出格式固定。
func TestHex16(t *testing.T) {
	cases := map[uint64]string{
		0:                  "0000000000000000",
		0xC0000005:         "00000000C0000005",
		0xFFFFF804060D86D3: "FFFFF804060D86D3",
	}
	for v, want := range cases {
		if got := hex16(v); got != want {
			t.Errorf("hex16(0x%X) = %q, want %q", v, got, want)
		}
	}
}

// TestEvtxBugCheckSectionTruncates：超过 5 条要截断并说明。
func TestEvtxBugCheckSectionTruncates(t *testing.T) {
	var events []evtxBugCheck
	for i := 0; i < 8; i++ {
		events = append(events, evtxBugCheck{
			StopCode: uint32(0x7E + i),
			Time:     time.Date(2026, 11, 20-i, 10, 0, 0, 0, time.Local),
		})
	}
	s := evtxBugCheckSection(events)
	if !strings.Contains(s, "省略") {
		t.Fatalf("超过 5 条应提示省略：\n%s", s)
	}
	// 第 6 条的码不应该出现
	if strings.Contains(s, "0x"+hex8(0x7E+5)) {
		t.Fatalf("第 6 条不该出现在提示词里：\n%s", s)
	}
}

// TestDeepPromptCarriesEvtx：EVTX BugCheck 记录要进到深度修复提示词里，且在权限段之后。
func TestDeepPromptCarriesEvtx(t *testing.T) {
	ci := crashInfo{
		Evtx: []evtxBugCheck{
			{
				StopCode: 0x3B,
				Params:   [4]uint64{0xC0000005, 0, 0, 0},
				Time:     time.Date(2026, 11, 20, 15, 30, 0, 0, time.Local),
			},
		},
	}
	got := buildDeepPromptWithCrash("开机蓝屏", nil, ModeReadOnly, "C", "", FixMemory{}, ci)
	if !strings.Contains(got, "【事件日志 BugCheck 记录】") {
		t.Fatalf("提示词里应包含事件日志 BugCheck 段：\n%s", got)
	}
	iMode := strings.Index(got, "【本次权限档位：")
	iEvtx := strings.Index(got, "【事件日志 BugCheck 记录】")
	if iMode < 0 || iEvtx < iMode {
		t.Fatalf("事件日志段必须在权限段之后，mode=%d evtx=%d", iMode, iEvtx)
	}
}
