package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

var testNow = time.Date(2026, 10, 31, 21, 0, 0, 0, time.Local)

func TestMergeImageIntoMemoryAcceptsHex(t *testing.T) {
	mem := mergeImageIntoMemory(FixMemory{}, "a3f2b1c9e8d7f6a5.png", testNow)
	if mem.LastImage != "a3f2b1c9e8d7f6a5.png" {
		t.Errorf("LastImage 应为 a3f2b1c9e8d7f6a5.png，实际 %q", mem.LastImage)
	}
	if mem.LastImageTime != "2026-10-31 21:00:00" {
		t.Errorf("LastImageTime 格式不对: %q", mem.LastImageTime)
	}
}

func TestMergeImageIntoMemoryRejectsUnsafe(t *testing.T) {
	old := FixMemory{LastImage: "0123456789abcdef.png", LastImageTime: "old"}
	bad := []string{
		`..\..\evil.png`,
		`C:\Windows\notepad.exe`,
		`a3f2b1c9e8d7f6a5.png:stream`,
		"short.png",
		"a3f2b1c9e8d7f6a5.txt",
	}
	for _, b := range bad {
		got := mergeImageIntoMemory(old, b, testNow)
		if got.LastImage != old.LastImage {
			t.Errorf("脏文件名 %q 不应覆盖旧记录，实际变成 %q", b, got.LastImage)
		}
	}
}

func TestMergeImageIntoMemoryEmptyKeepsOld(t *testing.T) {
	old := FixMemory{LastImage: "0123456789abcdef.png"}
	got := mergeImageIntoMemory(old, "", testNow)
	if got.LastImage != "0123456789abcdef.png" {
		t.Error("空文件名应保留上一轮的图，而不是清空")
	}
}

// 向后兼容：v1.1 写下的黑匣子没有 last_image 字段，必须照常能读，
// 不能因为多了新字段就判断为"损坏"从而丢掉整份病历。
func TestFixMemoryBackwardCompatible(t *testing.T) {
	oldJSON := []byte(`{"last_repair_time":"2026-08-24 10:30:00","diagnose_count":2,"last_action":"REG|iaStorV"}`)
	mem, err := parseFixMemory(oldJSON)
	if err != nil {
		t.Fatalf("旧版黑匣子解析失败: %v", err)
	}
	if mem.DiagnoseCount != 2 || mem.LastAction != "REG|iaStorV" {
		t.Error("旧字段读取不正确")
	}
	if mem.LastImage != "" || mem.FuseEverTriggered {
		t.Error("新字段应为零值")
	}
}

// 新字段为空时必须 omitempty，不能写出 "last_image":"" 污染旧版程序的读取
func TestFixMemoryOmitsEmptyNewFields(t *testing.T) {
	out, err := marshalFixMemory(FixMemory{DiagnoseCount: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`"last_image"`, `"fuse_ever_triggered"`} {
		if contains(out, bad) {
			t.Errorf("零值不该出现在 JSON 里，却发现 %s：%s", bad, out)
		}
	}
}

func TestMarkFuseTriggeredIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mem.json")
	if err := writeFixMemory(path, FixMemory{DiagnoseCount: 3, LastAction: "REG|x"}); err != nil {
		t.Fatal(err)
	}
	// 模拟 markFuseTriggered 的读-改-写
	mem, err := loadFixMemory(path)
	if err != nil {
		t.Fatal(err)
	}
	mem.FuseEverTriggered = true
	if err := writeFixMemory(path, mem); err != nil {
		t.Fatal(err)
	}
	back, err := loadFixMemory(path)
	if err != nil {
		t.Fatal(err)
	}
	if !back.FuseEverTriggered {
		t.Error("熔断标记没写进去")
	}
	// 关键：旧字段不能被这次写入抹掉
	if back.DiagnoseCount != 3 || back.LastAction != "REG|x" {
		t.Error("写熔断标记时破坏了原有病历")
	}
}

func TestLastImagePathNoDrive(t *testing.T) {
	old := targetDrive
	defer func() { targetDrive = old }()
	targetDrive = ""
	if got := lastImagePath(); got != "" {
		t.Errorf("系统盘未识别时应返回空，实际 %q", got)
	}
}

func TestRememberImageNoDrive(t *testing.T) {
	old := targetDrive
	defer func() { targetDrive = old }()
	targetDrive = ""
	if got := rememberImage(`C:\whatever.png`); got != "" {
		t.Errorf("系统盘未识别时不应记录图片，实际 %q", got)
	}
}

// 小工具：避免额外 import bytes
func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestCaseDirCreatesRealDirs(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "in.png")
	if err := os.WriteFile(src, []byte("payload-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	// 用真实的 t.TempDir 当"盘根"，验证 saveImageToCase 的目录创建与去重分支
	fakeRoot := filepath.Join(dir, "root")
	if err := os.MkdirAll(fakeRoot, 0755); err != nil {
		t.Fatal(err)
	}
	name, err := saveImageToFakeRoot(src, fakeRoot)
	if err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	if !isHexFileName(name) {
		t.Fatalf("返回的文件名不合法: %q", name)
	}
	stored := filepath.Join(fakeRoot, "Windows", "pe_case", name)
	if _, err := os.Stat(stored); err != nil {
		t.Fatalf("文件没落到预期位置 %s: %v", stored, err)
	}
	// 再存一次同样的内容：应走"已存在则复用"分支，不报错也不新增文件
	name2, err := saveImageToFakeRoot(src, fakeRoot)
	if err != nil || name2 != name {
		t.Fatalf("重复保存应复用同名文件，得到 %q err=%v", name2, err)
	}
}
