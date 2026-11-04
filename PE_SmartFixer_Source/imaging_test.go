package main

// 第 4 步 C 的测试：三层降级的调度逻辑。
//
// 这里刻意不测 UI（弹窗在 PE 里跑，测试里没有窗口），
// 只测"给定输入 → 用哪张图"这个纯决策：它是降级链的全部风险所在。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTempImage(t *testing.T, dir, name string, payload []byte) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, payload, 0644); err != nil {
		t.Fatalf("写图片失败: %v", err)
	}
	return p
}

func TestNormalizeDrive(t *testing.T) {
	cases := map[string]string{
		"C":     "C",
		"c":     "C",
		"C:":    "C",
		" c: ":  "C",
		"":      "",
		"CC":    "",
		"C:\\":  "",
		"1":     "",
		"Ｃ":     "", // 全角字母不算盘符
		"..\\x": "",
	}
	for in, want := range cases {
		if got := normalizeDrive(in); got != want {
			t.Errorf("normalizeDrive(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFilterExistingImagesDropsMissingAndNonImages(t *testing.T) {
	dir := t.TempDir()
	good := writeTempImage(t, dir, "a.png", []byte("x"))
	txt := writeTempImage(t, dir, "b.txt", []byte("y"))
	sub := filepath.Join(dir, "c.png")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}

	got := filterExistingImages([]string{good, txt, sub, filepath.Join(dir, "nope.png"), "  "})
	if len(got) != 1 || got[0] != good {
		t.Fatalf("过滤后应只剩 1 张可用图，实际: %v", got)
	}
}

func TestBuildImagePlanPrefersUserPicked(t *testing.T) {
	dir := t.TempDir()
	picked := writeTempImage(t, dir, "p.png", []byte("picked"))

	plan := buildImagePlan([]string{picked}, true) // 就算允许用历史图，也要让位于用户选择
	if plan.Source != imageSourcePicked {
		t.Fatalf("用户本轮选图应优先，实际来源: %q", plan.Source)
	}
	if len(plan.Paths) != 1 || plan.Paths[0] != picked {
		t.Fatalf("路径不对: %v", plan.Paths)
	}
}

func TestBuildImagePlanNoHistoryWhenDisallowed(t *testing.T) {
	// 用户明确说"不要用上次那张"：即便历史图存在也不能带出来
	oldTarget := targetDrive
	targetDrive = ""
	defer func() { targetDrive = oldTarget }()

	plan := buildImagePlan(nil, false)
	if plan.Source != imageSourceNone || !plan.empty() {
		t.Fatalf("禁用历史图时不应返回任何图片，实际: %+v", plan)
	}
	if !strings.Contains(plan.Note, "未选择") {
		t.Errorf("说明文字应指出本轮没选图，实际: %q", plan.Note)
	}
}

func TestNewestImageInPicksLatest(t *testing.T) {
	dir := t.TempDir()
	oldPath := writeTempImage(t, dir, "old.png", []byte("old"))
	newPath := writeTempImage(t, dir, "new.jpg", []byte("new"))
	writeTempImage(t, dir, "note.txt", []byte("not an image"))

	// 用修改时间拉开差距，避免同秒写入导致 flaky
	oldTime := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	if got := newestImageIn(dir); got != newPath {
		t.Fatalf("应取最新的图片，want %q, got %q", newPath, got)
	}
}

func TestNewestImageInMissingDir(t *testing.T) {
	if got := newestImageIn(filepath.Join(t.TempDir(), "absent")); got != "" {
		t.Fatalf("目录不存在应返回空串，实际: %q", got)
	}
}

func TestPortableCaseDirEndsWithPeCase(t *testing.T) {
	d := portableCaseDir()
	if d == "" {
		t.Fatal("exe 路径可读时不应返回空串")
	}
	if !strings.HasSuffix(strings.ToLower(d), "pe_case") {
		t.Fatalf("第 2 层目录名应以 pe_case 结尾，实际: %q", d)
	}
	if strings.Contains(strings.ToLower(d), "windows") {
		t.Fatalf("第 2 层不应挂在 Windows 目录下，实际: %q", d)
	}
}

func TestExeOnSystemDriveRejectsBadDrive(t *testing.T) {
	if exeOnSystemDrive("") || exeOnSystemDrive("XY") || exeOnSystemDrive("1") {
		t.Fatal("非法盘符一律应返回 false")
	}
}

func TestHistoryImagePromptContainsKeyInfo(t *testing.T) {
	msg := historyImagePrompt(imageSourceSystem, `D:\Windows\pe_case\a3f2b1c9e8d7f6a5.png`, "2026-10-31 10:00:00")
	for _, want := range []string{"系统盘历史", `D:\Windows\pe_case\a3f2b1c9e8d7f6a5.png`, "2026-10-31 10:00:00", "选「否」", "只按文字描述"} {
		if !strings.Contains(msg, want) {
			t.Errorf("确认文案缺少 %q\n实际:\n%s", want, msg)
		}
	}
}

func TestHistoryImagePromptEmptyTimeFallsBack(t *testing.T) {
	msg := historyImagePrompt(imageSourcePortable, `E:\pe_case\x.png`, "")
	if !strings.Contains(msg, "上一轮") {
		t.Errorf("时间缺失时应回落到「上一轮」，实际:\n%s", msg)
	}
}
