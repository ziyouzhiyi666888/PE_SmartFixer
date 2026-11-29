package main

// dump_test.go（v1.9）：崩溃转储读取的测试。
//
// 全部用手工构造的 dmp 字节，不依赖真实文件：
//   - 真实 minidump 在测试机上不一定有，而且体积巨大，不适合进仓库；
//   - 手工构造能精确覆盖"字段对不对""损坏文件怎么处理""旧的怎么办"。
//
// 构造函数 buildTestDump 按微软公开的 MINIDUMP 结构写出最小可解析文件：
// 头部 + 两个流（异常流、模块列表流）+ 模块名字符串。

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testDumpOpts 是构造一个假 dmp 的参数。
type testDumpOpts struct {
	StopCode   uint32
	Param0     uint32
	Param1     uint32
	Param2     uint32
	Param3     uint32
	CrashTime  time.Time // 零值表示头部时间戳写 0
	ModuleName string    // 空串表示不带模块名
	ModuleBase uint64
	ModuleSize uint32
	FaultAddr  uint64 // 0 表示不指定（用 ModuleBase+0x10）
}

// buildTestDump 造一个能被我方解析器读懂的 minidump 字节串。
func buildTestDump(o testDumpOpts) []byte {
	const (
		headerSize = 0x20
		dirSize    = 12
	)
	hasModule := strings.TrimSpace(o.ModuleName) != ""

	nStreams := uint32(1) // 异常流必有
	if hasModule {
		nStreams++
	}

	// 布局：[头部][流目录][异常流][模块列表][模块名字符串]
	excOff := headerSize + int(nStreams)*dirSize
	// 异常流内容区：MINIDUMP_EXCEPTION_STREAM 前半段 = 8 字节线程块 +
	// 异常记录（0x18 固定字段 + 0x20 四个参数） = 0x40 字节。
	excData := make([]byte, 0x60) // 8 字节线程块 + 0x18 固定字段 + 4 个 8 字节参数
	mlOff := excOff + len(excData)

	var mlData []byte
	var nameOff int
	if hasModule {
		mlData = make([]byte, 8+108) // 头 + 一个模块
		nameOff = mlOff + len(mlData)
	}

	// ---- 异常流内容 ----
	binary.LittleEndian.PutUint32(excData[8:], o.StopCode)
	addr := o.FaultAddr
	if addr == 0 && hasModule {
		addr = o.ModuleBase + 0x10
	}
	binary.LittleEndian.PutUint64(excData[8+0x10:], addr)
	binary.LittleEndian.PutUint32(excData[8+0x18:], 4)
	params := []uint32{o.Param0, o.Param1, o.Param2, o.Param3}
	for i, p := range params {
		binary.LittleEndian.PutUint64(excData[8+0x20+i*8:], uint64(p))
	}

	// ---- 模块列表内容 ----
	nameBytes := make([]byte, 0)
	if hasModule {
		u := []uint16{}
		for _, r := range o.ModuleName {
			u = append(u, uint16(r))
		}
		nameBytes = make([]byte, 4+len(u)*2)
		binary.LittleEndian.PutUint32(nameBytes, uint32(len(u)*2))
		for i, c := range u {
			binary.LittleEndian.PutUint16(nameBytes[4+i*2:], c)
		}

		binary.LittleEndian.PutUint32(mlData[0:], 1) // NumberOfModules
		e := mlData[8:]
		binary.LittleEndian.PutUint64(e[0:], o.ModuleBase)
		binary.LittleEndian.PutUint32(e[8:], o.ModuleSize)
		binary.LittleEndian.PutUint32(e[0x14:], uint32(nameOff))
	}

	total := headerSize + int(nStreams)*dirSize + len(excData) + len(mlData) + len(nameBytes)
	buf := make([]byte, total)

	// ---- 头部 ----
	copy(buf[0:], []byte("MDMP"))
	binary.LittleEndian.PutUint32(buf[4:], 0xA793)
	binary.LittleEndian.PutUint32(buf[0x08:], nStreams)
	binary.LittleEndian.PutUint32(buf[0x0C:], headerSize) // 流目录紧跟头部
	if !o.CrashTime.IsZero() {
		binary.LittleEndian.PutUint32(buf[0x14:], uint32(o.CrashTime.Unix()))
	}

	// ---- 流目录 ----
	d := buf[headerSize:]
	binary.LittleEndian.PutUint32(d[0:], dumpStreamException)
	binary.LittleEndian.PutUint32(d[4:], uint32(len(excData)))
	binary.LittleEndian.PutUint32(d[8:], uint32(excOff))

	if hasModule {
		d2 := d[dirSize:]
		binary.LittleEndian.PutUint32(d2[0:], dumpStreamModuleList)
		binary.LittleEndian.PutUint32(d2[4:], uint32(len(mlData)))
		binary.LittleEndian.PutUint32(d2[8:], uint32(mlOff))
	}

	// ---- 各段内容 ----
	copy(buf[excOff:], excData)
	if hasModule {
		copy(buf[mlOff:], mlData)
		copy(buf[nameOff:], nameBytes)
	}
	return buf
}

// writeTestDump 把字节写到临时文件，返回路径。
func writeTestDump(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatalf("写测试文件失败：%v", err)
	}
	return p
}

// TestParseMinidumpBasic：最基本的字段都要读对。
func TestParseMinidumpBasic(t *testing.T) {
	dir := t.TempDir()
	ts := time.Date(2026, 11, 15, 22, 31, 0, 0, time.Local)
	data := buildTestDump(testDumpOpts{
		StopCode:   0x0000007E,
		Param0:     0xC0000005,
		Param1:     0xFFFFF801,
		Param2:     0x00000000,
		Param3:     0x00000000,
		CrashTime:  ts,
		ModuleName: "iaStorA.sys",
		ModuleBase: 0xFFFFF80000000000,
		ModuleSize: 0x100000,
	})
	p := writeTestDump(t, dir, "111526-12345-01.dmp", data)

	cd, err := crashDumpFromFile(p)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if cd.StopCode != 0x0000007E {
		t.Fatalf("停止代码错，期望 0x7E，实际 0x%X", cd.StopCode)
	}
	if cd.Params[0] != 0xC0000005 || cd.Params[1] != 0xFFFFF801 {
		t.Fatalf("参数错：%v", cd.Params)
	}
	if cd.DriverName != "iaStorA.sys" {
		t.Fatalf("模块名错，期望 iaStorA.sys，实际 %q", cd.DriverName)
	}
	if !cd.Time.Equal(ts) {
		t.Fatalf("崩溃时间错，期望 %v，实际 %v", ts, cd.Time)
	}
}

// TestParseNonMinidumpRejected：不是 minidump 的文件要被拒，不能瞎解析。
func TestParseNonMinidumpRejected(t *testing.T) {
	dir := t.TempDir()
	p := writeTestDump(t, dir, "junk.dmp", []byte("hello world, not a dump file at all"))
	if _, err := crashDumpFromFile(p); err == nil {
		t.Fatal("非 minidump 文件应当报错")
	}
}

// TestParseTruncatedDump：文件比头部还短，不能 panic。
func TestParseTruncatedDump(t *testing.T) {
	dir := t.TempDir()
	p := writeTestDump(t, dir, "short.dmp", []byte("MDMP"))
	if _, err := crashDumpFromFile(p); err == nil {
		t.Fatal("截断文件应当报错")
	}
}

// TestParseCorruptStreamDir：流目录位置离谱时不能越界读。
func TestParseCorruptStreamDir(t *testing.T) {
	dir := t.TempDir()
	buf := buildTestDump(testDumpOpts{StopCode: 0x7E, CrashTime: time.Now()})
	// 把流目录位置指到文件外
	binary.LittleEndian.PutUint32(buf[0x0C:], uint32(len(buf)+1000))
	p := writeTestDump(t, dir, "bad.dmp", buf)
	if _, err := crashDumpFromFile(p); err == nil {
		t.Fatal("损坏的流目录应当报错")
	}
}

// TestScanPicksNewest：目录里有多份时，取崩溃时间最新的那份。
func TestScanPicksNewest(t *testing.T) {
	dir := t.TempDir()
	old := time.Date(2026, 10, 1, 8, 0, 0, 0, time.Local)
	mid := time.Date(2026, 11, 10, 8, 0, 0, 0, time.Local)
	newest := time.Date(2026, 11, 16, 8, 0, 0, 0, time.Local)

	// 故意让"最新的文件"拥有最旧的修改时间，验证不看修改时间
	files := []struct {
		name string
		ts   time.Time
		code uint32
	}{
		{"a.dmp", old, 0x50},
		{"b.dmp", newest, 0x7E},
		{"c.dmp", mid, 0xD1},
	}
	for _, f := range files {
		p := writeTestDump(t, dir, f.name, buildTestDump(testDumpOpts{
			StopCode:  f.code,
			CrashTime: f.ts,
		}))
		mt := time.Date(2020, 1, 1, 0, 0, 0, 0, time.Local)
		if f.name == "b.dmp" {
			mt = time.Date(2019, 1, 1, 0, 0, 0, 0, time.Local)
		}
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatalf("改时间失败：%v", err)
		}
	}

	// 直接测解析层的选择逻辑：喂目录给 scanCrashes 需要盘符，
	// 这里改用逐文件解析 + dumpNewer 验证，避免依赖真实盘符。
	var best crashDump
	for _, f := range files {
		cd, err := crashDumpFromFile(filepath.Join(dir, f.name))
		if err != nil {
			t.Fatalf("解析 %s 失败：%v", f.name, err)
		}
		if best.Path == "" || dumpNewer(cd, best) {
			best = cd
		}
	}
	if best.StopCode != 0x7E {
		t.Fatalf("应当选中最新的 0x7E，实际 0x%X（%s）", best.StopCode, best.Path)
	}
}

// TestScanCrashesNoDir：没有任何转储目录时必须给出原因，不返回空。
func TestScanCrashesNoDir(t *testing.T) {
	ci := scanCrashes("Q", time.Now()) // Q 盘基本不存在
	if ci.Found {
		t.Fatalf("不存在的盘不应找到记录")
	}
	if strings.TrimSpace(ci.Reason) == "" {
		t.Fatal("没找到时必须给出原因，否则提示词里会出现空白")
	}
}

// TestScanCrashesBadDrive：盘符为空/非法时不能 panic。
func TestScanCrashesBadDrive(t *testing.T) {
	for _, d := range []string{"", "  ", "AB", "1", "中文"} {
		ci := scanCrashes(d, time.Now())
		if ci.Found {
			t.Fatalf("盘符 %q 不该找到记录", d)
		}
	}
}

// TestCrashSectionStale：超过 7 天的记录要明确标注"可能不是这次"。
func TestCrashSectionStale(t *testing.T) {
	now := time.Date(2026, 11, 18, 10, 0, 0, 0, time.Local)
	old := now.Add(-40 * 24 * time.Hour)
	ci := crashInfo{
		Found: true,
		Age:   now.Sub(old),
		Stale: true,
		Dump: crashDump{
			Path:       `C:\Windows\Minidump\old.dmp`,
			StopCode:   0x0000007E,
			DriverName: "old.sys",
			Time:       old,
			Size:       1024 * 512,
		},
	}
	s := crashSection(ci, now)
	for _, want := range []string{"可能不是这次崩溃", "0x0000007E", "old.sys", "距"} {
		if !strings.Contains(s, want) {
			t.Fatalf("崩溃段缺少 %q：\n%s", want, s)
		}
	}
	if !strings.Contains(s, "不等于「谁把系统弄崩的」") {
		t.Fatalf("必须写明这不是定论：\n%s", s)
	}
}

// TestCrashSectionFresh：刚崩过的记录不该带"可能不是这次"的警告。
func TestCrashSectionFresh(t *testing.T) {
	now := time.Date(2026, 11, 18, 10, 0, 0, 0, time.Local)
	recent := now.Add(-3 * time.Hour)
	ci := crashInfo{
		Found: true,
		Age:   now.Sub(recent),
		Dump:  crashDump{Path: `C:\Windows\MEMORY.DMP`, StopCode: 0x124, Time: recent},
	}
	s := crashSection(ci, now)
	if strings.Contains(s, "可能不是这次崩溃") {
		t.Fatalf("3 小时前的记录不该被标成旧记录：\n%s", s)
	}
	if !strings.Contains(s, "3 小时前") {
		t.Fatalf("应显示距今多久：\n%s", s)
	}
	if !strings.Contains(s, "硬件") {
		t.Fatalf("0x124 应带一句人话提示：\n%s", s)
	}
}

// TestCrashSectionNoTime：文件里没有时间时，要明说无法判断。
func TestCrashSectionNoTime(t *testing.T) {
	now := time.Now()
	ci := crashInfo{Found: true, NoTime: true, Dump: crashDump{Path: `C:\a.dmp`, StopCode: 0x50}}
	s := crashSection(ci, now)
	if !strings.Contains(s, "无法判断是不是这次") {
		t.Fatalf("没时间时必须说明：\n%s", s)
	}
}

// TestCrashMissingSection：查过没查到也要留一段，避免模型以为没查。
func TestCrashMissingSection(t *testing.T) {
	s := crashMissingSection(crashInfo{Reason: "目标盘里没有找到任何崩溃转储文件"})
	for _, want := range []string{"【上次崩溃记录】", "不代表没崩过", "不要编造"} {
		if !strings.Contains(s, want) {
			t.Fatalf("没找到时的说明缺少 %q：\n%s", want, s)
		}
	}
	// 没查（Reason 为空）时整段消失
	if crashMissingSection(crashInfo{}) != "" {
		t.Fatal("没有原因时不应输出空段落")
	}
}

// TestDeepPromptCarriesCrash：崩溃记录要真的进到提示词里，且在用户描述之后。
func TestDeepPromptCarriesCrash(t *testing.T) {
	now := time.Now()
	crash := crashInfo{
		Found: true,
		Dump:  crashDump{Path: `C:\Windows\Minidump\x.dmp`, StopCode: 0x7B, Time: now.Add(-2 * time.Hour)},
	}
	got := buildDeepPromptWithCrash("开机蓝屏 0x7B", nil, ModeReadOnly, "C", "", FixMemory{}, crash)
	if !strings.Contains(got, "【上次崩溃记录】") {
		t.Fatalf("提示词里应包含崩溃记录段：\n%s", got)
	}
	if !strings.Contains(got, "0x0000007B") {
		t.Fatalf("提示词里应包含停止代码：\n%s", got)
	}
	iUser := strings.Index(got, "【用户描述的现象】")
	iCrash := strings.Index(got, "【上次崩溃记录】")
	if iUser < 0 || iCrash < 0 || iCrash < iUser {
		t.Fatalf("崩溃记录应在用户描述之后，位置 user=%d crash=%d", iUser, iCrash)
	}
}

// TestDeepPromptCrashSectionAfterMode：崩溃记录不能挤到权限档位前面去。
//
// 权限那段是模型的行动边界，被后期信息挤到后面会让它忽略"这轮不能写"。
func TestDeepPromptCrashSectionAfterMode(t *testing.T) {
	crash := crashInfo{Found: true, Dump: crashDump{Path: `C:\a.dmp`, StopCode: 0x50}}
	got := buildDeepPromptWithCrash("x", nil, ModeReadOnly, "C", "", FixMemory{}, crash)
	iMode := strings.Index(got, "【本次权限档位：")
	iCrash := strings.Index(got, "【上次崩溃记录】")
	if iMode < 0 || iCrash < 0 || iCrash < iMode {
		t.Fatalf("崩溃记录必须在权限段之后，位置 mode=%d crash=%d", iMode, iCrash)
	}
}

// TestBuildDeepPromptUnchanged：老入口不传崩溃记录时，行为与之前一致。
func TestBuildDeepPromptUnchanged(t *testing.T) {
	a := buildDeepPrompt("开机蓝屏", nil, ModeGuarded, "C", "Win10", FixMemory{})
	b := buildDeepPromptWithCrash("开机蓝屏", nil, ModeGuarded, "C", "Win10", FixMemory{}, crashInfo{})
	if a != b {
		t.Fatalf("空崩溃记录时两个入口应完全一致：\nA=%q\nB=%q", a, b)
	}
	if strings.Contains(a, "【上次崩溃记录】") {
		t.Fatal("没有崩溃数据时不该出现这一节")
	}
}

// TestScanCrashesForPromptEmptyDrive：没识别出盘符时要给出可读的原因。
func TestScanCrashesForPromptEmptyDrive(t *testing.T) {
	ci := scanCrashesForPrompt("  ")
	if ci.Found {
		t.Fatal("空盘符不该找到记录")
	}
	if !strings.Contains(ci.Reason, "系统盘") {
		t.Fatalf("原因要说人话：%q", ci.Reason)
	}
}

// TestHex8AndSizeText：输出格式固定，避免提示词里出现 0x7E 与 0x0000007E 混用。
func TestHex8AndSizeText(t *testing.T) {
	if got := hex8(0x7E); got != "0000007E" {
		t.Fatalf("hex8(0x7E) 期望 0000007E，实际 %s", got)
	}
	if got := sizeText(512 * 1024); got != "512 KB" {
		t.Fatalf("sizeText 期望 512 KB，实际 %s", got)
	}
}

// TestAgeText：措辞固定，便于报告里统一口径。
func TestAgeText(t *testing.T) {
	cases := map[time.Duration]string{
		30 * time.Second:    "刚刚",
		10 * time.Minute:    "10 分钟前",
		5 * time.Hour:       "5 小时前",
		72 * time.Hour:      "3 天前",
		40 * 24 * time.Hour: "40 天前",
	}
	for d, want := range cases {
		if got := ageText(d); got != want {
			t.Fatalf("ageText(%v) 期望 %q，实际 %q", d, want, got)
		}
	}
}
