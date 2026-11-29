package main

// 图片采集的三层降级（v1.2 第 4 步 C）。
//
// 问题的由来：PE 里 X: 是内存盘，程序退出即丢；而目标系统盘下次可能是另一个盘符。
// 用户第二轮进 PE 想"继续上次那个故障"，手上却没有那张蓝屏图了。
//
// 三层降级就是回答"这一轮到底拿什么图去问 AI"：
//
//	第 1 层  系统盘业务目录 %SystemDrive%:\Windows\pe_case\ —— 持久，跨重启可用
//	第 2 层  exe 同目录的 pe_case\ —— U 盘/PE 盘留在原地，系统盘认不出来时兜底
//	第 3 层  现场选图（base64 直传）—— 前两层都没有，用户重新选，绝不阻断诊断
//
// 选图的优先级反过来：用户这轮亲手选的图永远最优先，
// 其次才是病史里那张"上次的图"（会弹窗确认，不会偷偷用）。
//
// 本文件只放纯逻辑与可测试函数；真正落盘在 casefile.go，病史读写在 registry.go。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// 图片来源（用于在界面上告诉用户"这张图是哪来的"）
const (
	imageSourceNone     = ""
	imageSourcePicked   = "本轮选择"
	imageSourceSystem   = "系统盘历史"
	imageSourcePortable = "PE目录历史"
)

// imagePlan 一轮诊断实际要发给 AI 的图片集合。
//
// 单独建结构体而不是裸 slice，是为了把"这些图是从哪来的"一并带到 UI：
// 用户看到"用上次那张图在诊断"，才知道不用重复截图；
// 也能在图片全部失效时明确告知，而不是静默地只发文字。
type imagePlan struct {
	Paths  []string // 实际要读的绝对路径（第 3 层是用户现场选的）
	Source string   // imageSource* 之一
	Note   string   // 给用户看的一句话说明
}

// empty 判断这一轮没有任何图片可用
func (p imagePlan) empty() bool {
	return len(p.Paths) == 0
}

// isAsciiLetter 判断字符是否是 ASCII 字母（盘符校验专用，不接受全角/Unicode 字母）
func isAsciiLetter(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

// normalizeDrive 把各种写法的盘符统一成大写单字母（"c" / "C:" / " c: " → "C"）。
// 不合法一律返回空串——这是所有"拼进路径前"的第一道闸门。
func normalizeDrive(drive string) string {
	d := strings.TrimSuffix(strings.TrimSpace(drive), ":")
	if len(d) != 1 || !isAsciiLetter(d[0]) {
		return ""
	}
	return strings.ToUpper(d)
}

// portableCaseDir 第 2 层：exe 同目录下的 pe_case。
//
// 用 os.Executable() 而不是 os.Getwd()：PE 里工作目录可能被启动脚本改过，
// 而 exe 的位置才是"这个程序住在哪张盘上"的可靠答案。
func portableCaseDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	// 这里刻意用单层目录名 "pe_case"：caseDirName 是 "Windows\\pe_case"，
	// 是挂在系统盘下的完整相对路径，不适合当 exe 旁边的目录名。
	return filepath.Join(filepath.Dir(exe), "pe_case")
}

// exeOnSystemDrive 判断 exe 是否正好住在目标系统盘上。
//
// 这条判断的意义：如果程序就装在 X:\Program Files\... 系统盘里，
// 那第 2 层和第 1 层其实是同一个位置，不必重复找一遍。
func exeOnSystemDrive(drive string) bool {
	d := normalizeDrive(drive)
	if d == "" {
		return false
	}
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	return strings.EqualFold(filepath.VolumeName(exe), d+":")
}

// pickHistoricalImage 在"没有本轮新图"时找一个历史图片，按第 1 层 → 第 2 层顺序。
//
// 返回路径与来源；都找不到返回 ("", imageSourceNone)。
// 注意这里**只找路径，不替用户决定要不要用**——是否采用由 UI 弹窗确认。
func pickHistoricalImage() (string, string) {
	// 第 1 层：系统盘业务目录（病史里记的文件名 + 当前盘符重新拼接）
	if p := lastImagePath(); p != "" {
		return p, imageSourceSystem
	}
	// 第 2 层：exe 同目录的 pe_case（系统盘认不出来时，U 盘上那份还在）
	if dir := portableNewestImage(); dir != "" && !exeOnSystemDrive(targetDrive) {
		return dir, imageSourcePortable
	}
	return "", imageSourceNone
}

// portableNewestImage 只在"第 1 层拿不到"时被调用，返回 exe 旁边 pe_case 里最新的一张图。
// 抽成函数是为了让单测能单独验证"第 1 层为空时第 2 层才生效"。
func portableNewestImage() string {
	d := portableCaseDir()
	if d == "" {
		return ""
	}
	return newestImageIn(d)
}

// newestImageIn 在目录里找最新的一张图片（按修改时间），找不到返回空串。
//
// 用于第 2 层兜底：那个目录里可能有多张图，但没有病史指针可用，
// 只能取最新的——最后保存的那张，大概率就是用户最关心的那次故障。
func newestImageIn(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var best string
	var bestTime int64 = -1
	for _, e := range entries {
		if e.IsDir() || !isImageName(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if t := info.ModTime().Unix(); t > bestTime {
			bestTime = t
			best = filepath.Join(dir, e.Name())
		}
	}
	return best
}

// isImageName 判断文件名是否是支持的图片扩展名（不区分大小写）
func isImageName(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	_, ok := imageExts[ext]
	return ok
}

// buildImagePlan 决定这一轮发给 AI 的图片（三层降级的调度入口）。
//
// userPicked 是本轮用户在输入框里点名/现场选的图：
//   - 有 → 直接用，不再翻历史（用户的选择最高优先）
//   - 无 → 找历史图；useHistory=false 表示用户已明确说"不要用上次那张"
//
// 这个函数不做任何 UI 交互，纯逻辑，便于单测覆盖每条分支。
func buildImagePlan(userPicked []string, useHistory bool) imagePlan {
	picked := filterExistingImages(userPicked)
	if len(picked) > 0 {
		return imagePlan{Paths: picked, Source: imageSourcePicked}
	}
	if !useHistory {
		return imagePlan{Source: imageSourceNone, Note: "本轮未选择截图"}
	}
	p, src := pickHistoricalImage()
	if p == "" {
		return imagePlan{Source: imageSourceNone, Note: "没有可用的历史截图，请点击「选择截图」重选一次"}
	}
	return imagePlan{
		Paths:  []string{p},
		Source: src,
		Note:   fmt.Sprintf("已自动带入%s的截图：%s", src, filepath.Base(p)),
	}
}

// filterExistingImages 丢掉不存在/是目录/扩展名不支持的文件，保持原顺序。
//
// 之所以要过滤而不是直接报错：用户输入的路径可能已被删掉，
// 这时候让整轮诊断失败是过度反应——能用的图先用起来。
func filterExistingImages(paths []string) []string {
	var out []string
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || !isImageName(p) {
			continue
		}
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			continue
		}
		out = append(out, p)
	}
	return out
}

// resolveImageRef 把病史里存的文件名解析成绝对路径（对第 1、2 层都适用）。
//
// 单独抽出来的理由：给测试留一个"注入不同根目录"的入口，
// 生产路径 resolveCaseImage 仍然走 targetDrive。
func resolveImageRef(name, drive string) string {
	return resolveCaseImage(name, drive)
}

// deepRepairImages 给深度修复挑图（v1.6）。
//
// 走完整的 buildImagePlan：本轮在输入框里点名的图优先，其次回落到
// 系统盘 pe_case 里的历史图，再其次 PE 目录里的。只取第一张——
// 蓝屏画面一张就足够判断，多张反而会让模型把不同画面串在一起。
//
// 显式补一条：启动时用户已经确认"复用上次截图"（globalPickedImage），
// buildImagePlan 的历史层不一定能找到它（比如那张图还躺在 U 盘原路径上，
// 没被 rememberImage 收进 pe_case），所以这里优先用 globalPickedImage。
func deepRepairImages() []string {
	if p := strings.TrimSpace(globalPickedImage); p != "" {
		if kept := filterExistingImages([]string{p}); len(kept) > 0 {
			return kept[:1]
		}
	}
	plan := buildImagePlan(nil, true)
	if len(plan.Paths) == 0 {
		return nil
	}
	return plan.Paths[:1]
}

// historyImagePrompt 生成"上次还有一张截图，要不要用"的确认文案。
//
// 文案必须把三件事讲清楚，否则用户没法做决定：
//  1. 这张图是上次留下的，不是这次刚选的
//  2. 它存在哪、叫什么名字（用户能自己去核对）
//  3. 选"否"也不会中断——可以不配图直接按文字诊断
func historyImagePrompt(source, path, lastTime string) string {
	when := lastTime
	if when == "" {
		when = "上一轮"
	}
	return "发现上次留下的故障截图（" + source + "）：\n\n" +
		"  时间：" + when + "\n" +
		"  文件：" + path + "\n\n" +
		"是否在本次诊断中直接使用这张图？\n\n" +
		"选「是」：不重新截图，直接用这张图诊断。\n" +
		"选「否」：忽略它，本次只按文字描述诊断（也可以之后点「📷 选择截图」换一张）。"
}

// offerHistoricalImage 启动时把上次的截图"带回来"。
//
// 这是第 4 步 C 的 UI 侧：只在这一轮没有新图、且确实找到了历史图时才弹窗。
// 三个刻意为之的取舍：
//   - 默认按钮是「否」：不替用户拍板用历史数据
//   - 不阻断启动：用户点否/关窗都只是不用这张图，程序照常可用
//   - 把路径打进输入框：用户随时能在界面上看到"这一轮配的是哪张图"
func offerHistoricalImage() {
	if globalPickedImage != "" {
		return // 已经有图了，不打扰
	}
	path, source := pickHistoricalImage()
	if path == "" {
		return
	}
	mem, err := loadFixMemory(fixMemoryPath())
	lastTime := ""
	if err == nil {
		lastTime = mem.LastImageTime
	}
	ret := messageBox("📎 发现上次的故障截图",
		historyImagePrompt(source, path, lastTime),
		0x24|0x00000100) // MB_YESNO|MB_ICONQUESTION|MB_DEFBUTTON2（默认是"否"）
	if ret != 6 { // 非 IDYES → 用户选择不用
		return
	}
	globalPickedImage = path
	// v1.15：不再把这两行硬塞进输入框。
	// 输入框是用户写故障描述的地方，凭空多出两行字会让人以为自己写过东西；
	// 且旧写法 appendEditText 会先清提示语再整段写，看上去像"点了按钮出来一堆字"。
	// 现在只在用户确实没输入时给一句提示，其它情况只在窗口标题旁的状态栏说。
	appendStatusHint("\n[截图路径: " + path + "]\n")
}
