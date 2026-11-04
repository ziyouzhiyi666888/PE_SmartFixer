package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 这些用例全部用 t.TempDir() 造真实文件，不碰真实盘符，也不依赖 PE 环境。

func TestCaseDirFor(t *testing.T) {
	cases := []struct{ drive, want string }{
		{"C", `C:\Windows\pe_case`},
		{"C:", `C:\Windows\pe_case`},
		{"d", `d:\Windows\pe_case`},
		{"  E:  ", `E:\Windows\pe_case`},
		{"", ""},  // 系统盘未识别 → 不写盘
		{":", ""}, // 只有冒号也算空
	}
	for _, c := range cases {
		if got := caseDirFor(c.drive); got != c.want {
			t.Errorf("caseDirFor(%q) = %q，期望 %q", c.drive, got, c.want)
		}
	}
}

// 盘符会被拼进文件路径，任何非单字母的输入都必须被挡下。
// 这条曾经是真 bug：旧的 TrimSuffix 实现把 "E:\工作区\_tmp" 原样拼成了
// "E:\工作区\_tmp:\Windows\pe_case"，Windows 直接报文件名语法错误。
func TestCaseDirForRejectsNonDrive(t *testing.T) {
	bad := []string{
		`E:\工作区\_tmp`,
		`C:\Windows`,
		`\\server\share`,
		`..\..\x`,
		"CD", // 两个字母
		"1",  // 数字
		" ",  // 空白
		"..", // 点
	}
	for _, d := range bad {
		if got := caseDirFor(d); got != "" {
			t.Errorf("非法盘符 %q 应返回空，实际 %q", d, got)
		}
		if validDriveLetter(d) {
			t.Errorf("validDriveLetter(%q) 应为 false", d)
		}
	}
	if !validDriveLetter("C") || !validDriveLetter("z:") {
		t.Error("合法盘符被误判")
	}
}

func TestImageFileNameDeterministic(t *testing.T) {
	data := []byte("fake png bytes")
	n1 := imageFileName(data, "shot.png")
	n2 := imageFileName(data, `E:\用户\桌面\shot.png`)
	if n1 != n2 {
		t.Fatalf("同一内容换路径后文件名应一致：%q vs %q", n1, n2)
	}
	if !strings.HasSuffix(n1, ".png") {
		t.Errorf("扩展名应为 .png，实际 %q", n1)
	}
	if !isHexFileName(n1) {
		t.Errorf("生成的文件名未通过 isHexFileName 校验：%q", n1)
	}
	if len(strings.TrimSuffix(n1, ".png")) != 16 {
		t.Errorf("哈希长度应为 16，实际 %q", n1)
	}
}

func TestImageFileNameDifferentContent(t *testing.T) {
	a := imageFileName([]byte("aaa"), "x.png")
	b := imageFileName([]byte("bbb"), "x.png")
	if a == b {
		t.Fatalf("不同内容不应产生同一文件名：%q", a)
	}
}

func TestImageFileNameExtFallback(t *testing.T) {
	// 不支持的扩展名回落为 .png，绝不能把 .exe/.txt 当图片存
	if n := imageFileName([]byte("x"), "evil.exe"); !strings.HasSuffix(n, ".png") {
		t.Errorf("非图片扩展名应回落 .png，实际 %q", n)
	}
	// 大写扩展名统一转小写
	if n := imageFileName([]byte("x"), "SHOT.PNG"); !strings.HasSuffix(n, ".png") {
		t.Errorf("大写扩展名应转小写，实际 %q", n)
	}
	if n := imageFileName([]byte("x"), "photo.JPEG"); !strings.HasSuffix(n, ".jpeg") {
		t.Errorf("JPEG 应保留为 .jpeg，实际 %q", n)
	}
}

func TestIsHexFileNameRejectsTraversal(t *testing.T) {
	// 黑匣子可能被手改或写脏，这些都必须拒绝——绝不拿它拼路径
	bad := []string{
		`..\..\Windows\System32\cmd.exe`,
		`../../etc/passwd`,
		`C:\Windows\notepad.exe`,
		"a3f2b1c9e8d7f6a5/../../evil.png",
		"a3f2b1c9e8d7f6a5.png:stream",
		"short.png",
		"a3f2b1c9e8d7f6a5.txt", // 扩展名不是图片
		"A3F2B1C9E8D7F6A5.png", // 大写十六进制也拒（生成时全是小写）
		"g3f2b1c9e8d7f6a5.png", // 非十六进制字符
		"",                     // 空
		`\\server\share\x.png`, // UNC
	}
	for _, n := range bad {
		if isHexFileName(n) {
			t.Errorf("应拒绝的文件名被放行: %q", n)
		}
	}
	if !isHexFileName("a3f2b1c9e8d7f6a5.png") {
		t.Error("合法文件名被误拒")
	}
}

func TestSaveAndResolveRoundTrip(t *testing.T) {
	// 在临时目录里造一个假的 PE 结构：<tmp>\Windows\pe_case\
	// 只验证 save/resolve 的核心契约——存进去只拿到文件名，读回来能拼回同一份内容。
	// 注意：resolveCaseImage 只接受单字母盘符，所以这里直接验证"文件名 → 相对拼接"，
	// 不伪造盘符（伪造盘符曾在旧实现里被当成合法盘符拼出非法路径）。
	dir := t.TempDir()
	src := filepath.Join(dir, "screen.png")
	content := []byte("\x89PNG\r\n\x1a\n fake body")
	if err := os.WriteFile(src, content, 0644); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	name := imageFileName(data, src)
	if !isHexFileName(name) {
		t.Fatalf("文件名不合法: %q", name)
	}

	// 把图片放到伪造的业务目录，模拟"第二次进 PE 时文件还在"
	caseDir := filepath.Join(dir, "Windows", "pe_case")
	if err := os.MkdirAll(caseDir, 0755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(caseDir, name)
	if err := os.WriteFile(dst, data, 0644); err != nil {
		t.Fatal(err)
	}

	back, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("读回失败: %v", err)
	}
	if string(back) != string(content) {
		t.Error("读回内容与原图不一致")
	}

	// 拼路径那一侧：合法文件名 + 合法盘符必须拼得出来，且以文件名结尾
	got := resolveCaseImage(name, "C")
	if got == "" {
		t.Fatal("resolveCaseImage 对合法输入返回空")
	}
	if !strings.HasSuffix(got, name) {
		t.Errorf("拼回的路径应以文件名结尾：%q", got)
	}
	if !strings.HasPrefix(got, `C:\Windows\pe_case`) {
		t.Errorf("拼回的路径应在系统盘业务目录下：%q", got)
	}
}

func TestSaveImageEmptyOrMissing(t *testing.T) {
	dir := t.TempDir()
	if _, err := saveImageToCase(filepath.Join(dir, "nope.png"), "C"); err == nil {
		t.Error("文件不存在时应报错")
	}
	empty := filepath.Join(dir, "empty.png")
	_ = os.WriteFile(empty, nil, 0644)
	if _, err := saveImageToCase(empty, "C"); err == nil {
		t.Error("空文件应报错")
	}
}

func TestSaveImageNoDrive(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.png")
	_ = os.WriteFile(src, []byte("x"), 0644)
	// 系统盘未识别时必须拒绝，绝不能写到 PE 内存盘
	if _, err := saveImageToCase(src, ""); err == nil {
		t.Error("系统盘为空时应拒绝写盘")
	}
}

func TestResolveRejectsUnsafeName(t *testing.T) {
	if got := resolveCaseImage(`..\..\evil.png`, "C"); got != "" {
		t.Errorf("危险文件名应返回空，实际 %q", got)
	}
	if got := resolveCaseImage("a3f2b1c9e8d7f6a5.png", ""); got != "" {
		t.Errorf("系统盘为空应返回空，实际 %q", got)
	}
}

func TestImageDataURI(t *testing.T) {
	uri := imageDataURI([]byte("abc"), "x.png")
	if !strings.HasPrefix(uri, "data:image/png;base64,") {
		t.Errorf("PNG 前缀不对: %q", uri)
	}
	for ext, want := range map[string]string{
		"x.jpg":  "data:image/jpeg;base64,",
		"x.jpeg": "data:image/jpeg;base64,",
		"x.bmp":  "data:image/bmp;base64,",
		"x.webp": "data:image/webp;base64,",
	} {
		if got := imageDataURI([]byte("abc"), ext); !strings.HasPrefix(got, want) {
			t.Errorf("%s 前缀应为 %q，实际 %q", ext, want, got)
		}
	}
	if imageDataURI(nil, "x.png") != "" {
		t.Error("空数据应返回空串")
	}
}
