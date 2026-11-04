package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var repNow = time.Date(2026, 11, 1, 21, 5, 9, 0, time.Local)

// TestReportFileNameHasNoIllegalChars 报告要能存到 U 盘上（常是 FAT32/exFAT），
// 文件名里出现 : * ? " < > | 会让保存直接失败。
func TestReportFileNameHasNoIllegalChars(t *testing.T) {
	name := reportFileName(repNow)
	if !strings.HasSuffix(name, ".txt") {
		t.Fatalf("报告应是 .txt，实际=%q", name)
	}
	if !strings.Contains(name, "20261101") {
		t.Fatalf("文件名应含日期，实际=%q", name)
	}
	for _, bad := range []string{":", "*", "?", "\"", "<", ">", "|", "/", "\\"} {
		if strings.Contains(name, bad) {
			t.Fatalf("文件名含非法字符 %q：%q", bad, name)
		}
	}
}

// TestBuildDiagnosticReportHasAllSevenSections 七章缺一章，
// 接手的人就会漏看那一类线索，所以结构本身要被测住。
func TestBuildDiagnosticReportHasAllSevenSections(t *testing.T) {
	env := reportEnv{
		Version:          "1.4",
		Reason:           "常规诊断失败 3 次，深度修复失败 3 次",
		History:          "常规诊断 3 次\n深度修复 3 次",
		SystemDrive:      "C",
		WindowsVersion:   "  Windows 目录存在",
		UserText:         "开机蓝屏 INACCESSIBLE_BOOT_DEVICE",
		StorageInfo:      "  Controller: iaStorV",
		BootInfo:         "  UEFI 引导配置存在",
		LastActionDetail: "原始记录：REG|iaStorV",
	}
	got := buildDiagnosticReport(repNow, env)
	for _, want := range []string{
		"PE_SmartFixer 诊断报告",
		"一、结论",
		"二、这台机器试过什么",
		"三、目标系统",
		"四、磁盘与存储控制器",
		"五、启动配置",
		"六、上一次修复动作",
		"七、给接手的人",
		"2026-11-01 21:05:09",
		"INACCESSIBLE_BOOT_DEVICE",
		"1.4",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("报告缺少 %q", want)
		}
	}
	if !strings.HasSuffix(got, "==================================================\n") {
		t.Fatal("报告应以结束线收尾")
	}
}

// TestBuildDiagnosticReportNeverEmpty 空环境（什么都没采到）也必须出一份完整报告，
// 而不是打不开的空文件——这正是"全锁"时最可能的场景。
func TestBuildDiagnosticReportNeverEmpty(t *testing.T) {
	got := buildDiagnosticReport(repNow, reportEnv{Version: appVersion})
	if len(got) < 500 {
		t.Fatalf("空环境的报告太短（%d 字节），可能漏章", len(got))
	}
	if strings.Contains(got, "\n\n\n\n") {
		t.Fatal("不应出现连续多个空行")
	}
}

// TestOrNone 空值必须写成"未取到"，不能留空白让人误判。
func TestOrNone(t *testing.T) {
	if got := orNone("  "); got == "" || !strings.Contains(got, "未取到") {
		t.Fatalf("空值应写未取到，实际=%q", got)
	}
	if got := orNone("C"); got != "C" {
		t.Fatalf("非空值应原样返回，实际=%q", got)
	}
}

// TestParseHexOrDec 注册表里的 Start 可能是十进制也可能是十六进制字符串。
func TestParseHexOrDec(t *testing.T) {
	cases := map[string]int{
		"0":   0,
		"3":   3,
		"0x3": 3,
		"4":   4,
		"":    0,
		"0X0": 0,
	}
	for in, want := range cases {
		if got := parseHexOrDec(in); got != want {
			t.Errorf("parseHexOrDec(%q)=%d，期望 %d", in, got, want)
		}
	}
}

// TestSortedServiceKeysIsDeterministic map 遍历无序，
// 不排序的话每次导出的报告行序都变，人工对比两版就无从下手。
func TestSortedServiceKeysIsDeterministic(t *testing.T) {
	m := map[string]string{"storahci": "0", "iaStorV": "0", "amdsata": "0", "nvme": "3"}
	want := []string{"amdsata", "iaStorV", "nvme", "storahci"}
	first := sortedServiceKeys(m)
	if len(first) != len(want) {
		t.Fatalf("数量不对：%v", first)
	}
	for i := range want {
		if first[i] != want[i] {
			t.Fatalf("排序不对：%v，期望 %v", first, want)
		}
	}
	// 再跑几次必须完全一致
	for i := 0; i < 20; i++ {
		again := sortedServiceKeys(m)
		for j := range first {
			if again[j] != first[j] {
				t.Fatalf("第 %d 次顺序变了：%v vs %v", i, again, first)
			}
		}
	}
	if got := sortedServiceKeys(nil); len(got) != 0 {
		t.Fatalf("空 map 应返回空切片，实际=%v", got)
	}
}

// TestDescribeLastActionTranslatesToPlainLanguage 报告是给不懂 PE 的人看的，
// 把 REG|iaStorV 原样丢过去等于没写。
func TestDescribeLastActionTranslatesToPlainLanguage(t *testing.T) {
	reg := describeLastAction("REG|iaStorV")
	if !strings.Contains(reg, "iaStorV") || !strings.Contains(reg, "启动类型") {
		t.Fatalf("REG 动作应翻译成「启动类型」，实际=%q", reg)
	}
	file := describeLastAction("FILE|iaStorAV.sys|Windows\\System32\\drivers")
	if !strings.Contains(file, "iaStorAV.sys") || !strings.Contains(file, "改写过文件") {
		t.Fatalf("FILE 动作应翻译成「改写过文件」，实际=%q", file)
	}
	multi := describeLastAction("REG|a;FILE|b|c")
	if strings.Count(multi, "  ·") != 2 {
		t.Fatalf("多个动作应逐条列出，实际=%q", multi)
	}
	if got := describeLastAction("  "); !strings.Contains(got, "没有记录") {
		t.Fatalf("空动作应明说没记录，实际=%q", got)
	}
	unknown := describeLastAction("WHATEVER|x")
	if !strings.Contains(unknown, "无法识别") {
		t.Fatalf("无法识别的动作要如实说，实际=%q", unknown)
	}
	// 原始记录必须保留，方便拿去搜索
	if !strings.Contains(multi, "原始记录：REG|a;FILE|b|c") {
		t.Fatal("必须保留原始记录串")
	}
}

// TestStripBlankAndIndent 采集输出里常带 wmic 的连续空行，
// 不清理会把报告撑得没人愿意读。注意：它只把"连续多行空白"压成一行，
// 段落之间的单个空行要保留——那是分隔，不是噪声。
func TestStripBlankAndIndent(t *testing.T) {
	raw := "a\r\n\r\n\r\n  b  \r\n\r\nc\n\n"
	got := stripBlank(raw)
	if strings.Contains(got, "\r") {
		t.Fatalf("应去掉 \\r，实际=%q", got)
	}
	if strings.Contains(got, "\n\n\n") {
		t.Fatalf("连续空行必须压缩，实际=%q", got)
	}
	if got != "a\n\n  b  \n\nc\n" {
		t.Fatalf("压缩结果不对：%q", got)
	}
	// 原样内容不能被吃掉
	for _, want := range []string{"a", "  b  ", "c"} {
		if !strings.Contains(got, want) {
			t.Fatalf("内容被吃掉 %q，实际=%q", want, got)
		}
	}
	ind := indent("x\ny")
	for _, line := range strings.Split(ind, "\n") {
		if !strings.HasPrefix(line, "  ") {
			t.Fatalf("每行都应缩进，实际=%q", line)
		}
	}
}

// TestCollectBootInfoWithoutDrive 没识别到系统盘时不能崩，也不能假装查到东西。
func TestCollectBootInfoWithoutDrive(t *testing.T) {
	got := collectBootInfo("")
	if !strings.Contains(got, "未取到") {
		t.Fatalf("无盘符应说明未取到，实际=%q", got)
	}
}

// TestBuildDiagnosticReportIsWriteable 报告最终要落成文件，
// 这里用真实磁盘写一遍，确认内容能原样保存再读回。
func TestBuildDiagnosticReportIsWriteable(t *testing.T) {
	text := buildDiagnosticReport(repNow, reportEnv{Version: appVersion, Reason: "测试原因"})
	dir := t.TempDir()
	p := filepath.Join(dir, reportFileName(repNow))
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatalf("写文件失败：%v", err)
	}
	back, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("读回失败：%v", err)
	}
	if string(back) != text {
		t.Fatal("写入再读回的内容与原文不一致（可能含非法字符）")
	}
}
