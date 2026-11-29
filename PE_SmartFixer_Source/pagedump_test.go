package main

// pagedump_test.go（v1.18）：PAGEDU64 转储解析的单测。
//
// 全部用 t.TempDir() 里现造的二进制，不碰本机真实转储——真实文件在
// C:\Windows\Minidump，测试机上不一定有，也不该依赖它。

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// buildPagedHeader 造一段够长的 PAGEDU64 头部。
func buildPagedHeader(stopCode uint32, params [4]uint64, unixSec uint32) []byte {
	h := make([]byte, pagedHeaderReadSize+16)
	copy(h[pagedOffSig:], pagedDumpMagic)
	copy(h[0x04:], []byte("DU64"))
	binary.LittleEndian.PutUint32(h[0x08:], 15)
	binary.LittleEndian.PutUint32(h[pagedOffTime:], unixSec)
	binary.LittleEndian.PutUint32(h[pagedOffStopCode:], stopCode)
	for i := 0; i < 4; i++ {
		off := pagedOffParams + i*pagedParamsStride
		binary.LittleEndian.PutUint32(h[off:], uint32(params[i]))
		binary.LittleEndian.PutUint32(h[off+4:], uint32(params[i]>>32))
	}
	return h
}

func writeTempDump(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatalf("写临时转储失败: %v", err)
	}
	return p
}

func TestIsPagedDumpFile(t *testing.T) {
	paged := writeTempDump(t, "a.dmp", buildPagedHeader(0x3B, [4]uint64{}, 1700000000))
	if !isPagedDumpFile(paged) {
		t.Fatal("PAGE 开头的文件应当被认成 PAGEDU64")
	}
	mdmp := writeTempDump(t, "b.dmp", []byte("MDMP\x93\xa7\x00\x00...."))
	if isPagedDumpFile(mdmp) {
		t.Fatal("MDMP 开头的文件不该被认成 PAGEDU64")
	}
	if isPagedDumpFile(filepath.Join(t.TempDir(), "不存在.dmp")) {
		t.Fatal("读不到的文件应当返回 false，不应该 panic")
	}
}

func TestParsePagedDumpStopCodeAndParams(t *testing.T) {
	h := buildPagedHeader(0x3B, [4]uint64{0xC0000005, 0xFFFFF804060D86D3, 0xFFFFF2019A01ECA0, 0}, 1700000000)
	p := writeTempDump(t, "112026-7203-01.dmp", h)

	cd, err := parsePagedDumpFile(p)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if !cd.PagedDump {
		t.Fatal("PagedDump 标记应当为 true")
	}
	if cd.StopCode != 0x3B {
		t.Fatalf("停止代码读错了: %#x", cd.StopCode)
	}
	if cd.Params[0] != 0xC0000005 {
		t.Fatalf("第 1 个参数读错了: %#x", cd.Params[0])
	}
	if cd.Params[1] != 0x060D86D3 {
		t.Fatalf("第 2 个参数应当只留低 32 位: %#x", cd.Params[1])
	}
	if cd.Size != int64(len(h)) {
		t.Fatalf("文件大小不对: %d", cd.Size)
	}
}

func TestParsePagedDumpTimeNotTrusted(t *testing.T) {
	// 实测真实转储里 0x18 处的 8 字节拼不出可信时间（读出来是 2002/2031 年），
	// 所以解析结果必须是"没有时间"，交给上层退回文件修改时间。
	const sec = uint32(1763616324)
	h := buildPagedHeader(0x50, [4]uint64{}, sec)
	p := writeTempDump(t, "t.dmp", h)

	cd, err := parsePagedDumpFile(p)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if !cd.Time.IsZero() {
		t.Fatalf("这个字段不可信，不该采信，实际读出了 %v", cd.Time)
	}
	if cd.StopCode != 0x50 {
		t.Fatalf("时间不采信不影响停止代码: %#x", cd.StopCode)
	}
}

func TestParsePagedDumpRejectsBadInput(t *testing.T) {
	// 短文件
	short := writeTempDump(t, "short.dmp", append([]byte("PAGE"), make([]byte, 8)...))
	if _, err := parsePagedDumpFile(short); err == nil {
		t.Fatal("太短的文件应当报错")
	}
	// 签名不对
	bad := buildPagedHeader(0x3B, [4]uint64{}, 1700000000)
	copy(bad[pagedOffSig:], []byte("XXXX"))
	wrong := writeTempDump(t, "wrong.dmp", bad)
	if _, err := parsePagedDumpFile(wrong); err == nil {
		t.Fatal("签名不对应当报错")
	}
	// 停止代码为 0 视为没有信息
	zero := writeTempDump(t, "zero.dmp", buildPagedHeader(0, [4]uint64{}, 1700000000))
	if _, err := parsePagedDumpFile(zero); err == nil {
		t.Fatal("停止代码为 0 应当报错，而不是给出 0x00000000 这种假信息")
	}
}

func TestCrashDumpFromFileDispatchesPaged(t *testing.T) {
	h := buildPagedHeader(0x1A, [4]uint64{0x61941}, 1700000000)
	p := writeTempDump(t, "1a.dmp", h)

	cd, err := crashDumpFromFile(p)
	if err != nil {
		t.Fatalf("crashDumpFromFile 应当能分派到 PAGEDU64: %v", err)
	}
	if cd.StopCode != 0x1A || !cd.PagedDump {
		t.Fatalf("分派结果不对: %#x paged=%v", cd.StopCode, cd.PagedDump)
	}
	if hint := stopCodeHint(cd.StopCode); hint == "" {
		t.Fatal("0x1A 应当有中文提示")
	}
}

func TestPagedDumpFeedsCrashHint(t *testing.T) {
	h := buildPagedHeader(0x3B, [4]uint64{0xC0000005}, 1700000000)
	_ = writeTempDump(t, "x.dmp", h)
	cd, err := parsePagedDumpFile(writeTempDump(t, "y.dmp", h))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	ci := crashInfo{Found: true, Dump: cd, NoTime: true}
	text := crashHintText(ci, cd.Time)
	if !contains(text, "0x0000003B") {
		t.Fatalf("提示词里应当出现停止代码，实际：%s", text)
	}
	if contains(text, "C:\\\\Windows\\\\Minidump") {
		t.Fatal("诊断用的线索不应该念文件路径")
	}
}
