package main

// imageattach_test.go（v1.10）：覆盖"把图发给模型"这一层的判定逻辑。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 1x1 的合法 PNG，够小、够真（前 8 字节是 PNG 签名）。
var tinyPNG = []byte{
	0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
	0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
	0xDE,
}

func TestImageMimeFromName(t *testing.T) {
	cases := map[string]string{
		"a.png":     "image/png",
		"a.PNG":     "image/png",
		"a.jpg":     "image/jpeg",
		"a.JPEG":    "image/jpeg",
		"a.gif":     "image/gif",
		"a.bmp":     "image/bmp",
		"a.webp":    "image/webp",
		"a.txt":     "",
		"a":         "",
		"a.png.exe": "",
	}
	for name, want := range cases {
		if got := imageMimeFromName(name); got != want {
			t.Fatalf("imageMimeFromName(%q) = %q, 期望 %q", name, got, want)
		}
	}
}

func TestReadACPImageBlockOK(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "bsod.png")
	if err := os.WriteFile(p, tinyPNG, 0o644); err != nil {
		t.Fatal(err)
	}
	blk, err := readACPImageBlock(p, "")
	if err != nil {
		t.Fatalf("正常图片不该报错: %v", err)
	}
	if blk.Type != "image" {
		t.Fatalf("type = %q，期望 image", blk.Type)
	}
	if blk.MimeType != "image/png" {
		t.Fatalf("mimeType = %q，期望 image/png", blk.MimeType)
	}
	if strings.TrimSpace(blk.Data) == "" {
		t.Fatal("base64 数据不该为空")
	}
	// PNG 的 base64 一定以 iVBORw0KGgo 开头，说明确实是那张图
	if !strings.HasPrefix(blk.Data, "iVBORw0KGgo") {
		t.Fatalf("base64 开头不对: %.20s", blk.Data)
	}
}

func TestReadACPImageBlockRejects(t *testing.T) {
	dir := t.TempDir()

	// 不认识的扩展名
	txt := filepath.Join(dir, "note.txt")
	_ = os.WriteFile(txt, []byte("hello"), 0o644)
	if _, err := readACPImageBlock(txt, ""); err == nil {
		t.Fatal("txt 应当被拒绝")
	}

	// 文件不存在
	if _, err := readACPImageBlock(filepath.Join(dir, "nope.png"), ""); err == nil {
		t.Fatal("不存在的文件应当被拒绝")
	}

	// 文件夹
	folder := filepath.Join(dir, "folder.png")
	_ = os.Mkdir(folder, 0o755)
	if _, err := readACPImageBlock(folder, ""); err == nil {
		t.Fatal("文件夹应当被拒绝")
	}

	// 空文件
	empty := filepath.Join(dir, "empty.png")
	_ = os.WriteFile(empty, nil, 0o644)
	if _, err := readACPImageBlock(empty, ""); err == nil {
		t.Fatal("空文件应当被拒绝")
	}

	// 空路径
	if _, err := readACPImageBlock("", "image/png"); err == nil {
		t.Fatal("空路径应当被拒绝")
	}
}

func TestReadACPImageBlockTooLarge(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "huge.png")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	// 直接造一个超限的稀疏文件，不真写 8MB
	if err := f.Truncate(promptImageBytesMax + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	if _, err := readACPImageBlock(p, ""); err == nil {
		t.Fatal("超过上限的图片应当被拒绝")
	}
}

func TestBuildACPImageBlocksCounts(t *testing.T) {
	dir := t.TempDir()
	good := func(name string) string {
		p := filepath.Join(dir, name)
		_ = os.WriteFile(p, tinyPNG, 0o644)
		return p
	}
	a := good("a.png")
	b := good("b.jpg")
	bad := filepath.Join(dir, "x.txt")
	_ = os.WriteFile(bad, []byte("nope"), 0o644)

	blocks, used, skipped := buildACPImageBlocks([]string{a, bad, b})
	if len(blocks) != 2 {
		t.Fatalf("blocks = %d，期望 2", len(blocks))
	}
	if len(used) != 2 {
		t.Fatalf("used = %d，期望 2", len(used))
	}
	if len(skipped) != 1 {
		t.Fatalf("skipped = %d，期望 1（txt 那张）", len(skipped))
	}
	// 界面提示里必须能看出"发了几张、废了几张"
	notice := imageAttachNotice(used, skipped)
	if !strings.Contains(notice, "2 张") || !strings.Contains(notice, "1 张") {
		t.Fatalf("提示文案没把数量说清: %s", notice)
	}
}

func TestBuildACPImageBlocksCap(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for i := 0; i < promptImageMax+2; i++ {
		p := filepath.Join(dir, "p"+itoa(i)+".png")
		_ = os.WriteFile(p, tinyPNG, 0o644)
		paths = append(paths, p)
	}
	blocks, _, _ := buildACPImageBlocks(paths)
	if len(blocks) != promptImageMax {
		t.Fatalf("blocks = %d，期望上限 %d", len(blocks), promptImageMax)
	}
}

func TestImageAttachNoticeOneLine(t *testing.T) {
	if s := imageAttachNotice(nil, nil); s != "" {
		t.Fatalf("没图时不该多说话，得到: %q", s)
	}
	if s := imageAttachNotice([]string{"a.png"}, nil); !strings.Contains(s, "画面发给 AI") {
		t.Fatalf("成功提示不对: %s", s)
	}
	if s := imageAttachNotice(nil, []string{"a.png：太大"}); !strings.Contains(s, "没能发出去") {
		t.Fatalf("失败提示不对: %s", s)
	}
}

func TestImageSectionAttached(t *testing.T) {
	imgs := []promptImage{
		{Path: "D:/u/bsod.png", Time: "2026-11-18 09:00:00", Attached: true},
	}
	got := imageSection(imgs)
	if !strings.Contains(got, "图已经随这条消息一起发给你") {
		t.Fatalf("已附图时应说图发过去了: %s", got)
	}
	if strings.Contains(got, "D:/u/bsod.png") {
		t.Fatalf("已附图时不该再念路径: %s", got)
	}
	if !strings.Contains(got, "第 1 张") {
		t.Fatalf("应标出第几张: %s", got)
	}
}

func TestImageSectionNotAttached(t *testing.T) {
	imgs := []promptImage{{Path: "D:/u/bsod.png", Time: ""}}
	got := imageSection(imgs)
	if !strings.Contains(got, "D:/u/bsod.png") {
		t.Fatalf("没附图时应给路径: %s", got)
	}
	if !strings.Contains(got, "不要假装看过图") {
		t.Fatalf("没附图时必须明确禁止假装看过: %s", got)
	}
}

func TestImagePromptInfoAttachedFlag(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.png")
	_ = os.WriteFile(p, tinyPNG, 0o644)

	on := imagePromptInfoAttached([]string{p}, true)
	if len(on) != 1 || !on[0].Attached {
		t.Fatalf("attached=true 时字段没置上: %+v", on)
	}
	off := imagePromptInfo([]string{p})
	if len(off) != 1 || off[0].Attached {
		t.Fatalf("老入口必须保持 false: %+v", off)
	}
}
