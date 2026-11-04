package main

// v1.2 第 4 步：图片复用 + 病史扩展
//
// 为什么要有这个文件：
//
//	X: 是 WinPE 的内存盘（boot.wim 解压而来），重启就全没了。
//	而"三次修不好"这个场景本身必然跨重启——修一次、重启、看还蓝不蓝、再进 PE。
//	如果图片只留在用户拖进来的原路径上，第二次进 PE 那个路径早就不存在了，
//	合并弹窗里"上次选的那张图"永远拿不回来。
//
// 所以这里的核心规则只有一条：
//
//	绝不保存绝对路径，业务数据一律复制到 %SystemDrive%\Windows\pe_case\，
//	黑匣子里只记文件名，读取时用"当前"系统盘拼回去。
//
// 盘符下次进 PE 可能从 C: 变成 D:，只要记的是文件名而不是路径，就永远不会错。

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// caseDirName 业务数据目录名，挂在目标系统盘的 Windows 下
const caseDirName = "Windows\\pe_case"

// imageExts 允许持久化的图片扩展名（小写）
var imageExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true,
	".bmp": true, ".gif": true, ".webp": true,
}

// caseDirFor 返回指定盘符下的业务数据目录。drive 传 "C" 或 "C:" 都可。
//
// 只有"单个 ASCII 字母（忽略大小写）+ 可选冒号"才算合法盘符，其余一律返回空串。
// 这条校验不是形式主义：盘符会被拼进文件路径，如果不校验，
// 传进来的 "\\server\\share"、"..\\..\\x"、"C:\\Windows" 都能拼出可写的危险路径。
// 返回空串的语义是"我没法确定往哪写"——调用方必须据此放弃写盘，
// 宁可这次不存，也不能写到 PE 内存盘或用户目录里。
func caseDirFor(drive string) string {
	d := strings.TrimSuffix(strings.TrimSpace(drive), ":")
	if len(d) != 1 {
		return ""
	}
	c := d[0]
	isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
	if !isLetter {
		return ""
	}
	return d + ":\\" + caseDirName
}

// validDriveLetter 判断传入值是否是合法单字母盘符，供测试与调用方复用。
func validDriveLetter(drive string) bool {
	return caseDirFor(drive) != ""
}

// currentCaseDir 用"当前"探测到的系统盘拼接目录。
func currentCaseDir() string {
	return caseDirFor(targetDrive)
}

// imageFileName 计算图片的持久化文件名：SHA-256 前 16 位 + 原扩展名。
//
// 用内容哈希而不是时间戳或原文件名，好处是：
//   - 同一张图重复拖入只会存一份（自动去重）
//   - 不含任何路径信息，天然免疫盘符变化
//   - 文件名可预测，便于测试与人工核对
func imageFileName(data []byte, origName string) string {
	sum := sha256.Sum256(data)
	ext := strings.ToLower(filepath.Ext(origName))
	if !imageExts[ext] {
		ext = ".png"
	}
	return hex.EncodeToString(sum[:])[:16] + ext
}

// isHexFileName 校验文件名确实是"16 位小写十六进制 + 合法扩展名"。
// 读取黑匣子里的记录时用它做防御：黑匣子可能被手工改过或被别的程序写脏，
// 出现 "../.."、绝对路径、盘符等一律拒绝，绝不用它去拼路径。
func isHexFileName(name string) bool {
	if strings.ContainsAny(name, "\\/:*?\"<>|") {
		return false
	}
	if filepath.Base(name) != name {
		return false
	}
	ext := strings.ToLower(filepath.Ext(name))
	if !imageExts[ext] {
		return false
	}
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	if len(stem) != 16 {
		return false
	}
	for _, c := range stem {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// marshalFixMemory 序列化病史，单独抽出来便于测试"零值不落盘"的行为。
func marshalFixMemory(mem FixMemory) (string, error) {
	out, err := json.Marshal(mem)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// saveImageToFakeRoot 是 saveImageToCase 的可测试版本：把"盘根"换成任意目录。
//
// 生产代码里盘根永远是 <盘符>:\，但测试不能真往 C: 盘写东西，
// 所以把"拼根目录"这一步抽成参数。两条路径共用下面这段实现，
// 保证测试跑的和线上跑的是同一段逻辑。
func saveImageToFakeRoot(srcPath, rootDir string) (string, error) {
	return saveImageUnder(srcPath, filepath.Join(rootDir, caseDirName))
}

// saveImageToCase 把图片复制到业务目录，返回"只有文件名"的持久化记录。
//
// 失败时返回空串和原因。调用方必须能接受失败：
// 图存不下来不该阻断诊断本身，只是下次进 PE 找不回这张图而已。
func saveImageToCase(srcPath, drive string) (string, error) {
	dir := caseDirFor(drive)
	if dir == "" {
		return "", fmt.Errorf("系统盘未识别，无法持久化图片")
	}
	return saveImageUnder(srcPath, dir)
}

// saveImageUnder 真正的落盘实现：读图 → 算哈希 → 去重 → 原子写入。
func saveImageUnder(srcPath, dir string) (string, error) {
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return "", fmt.Errorf("读取图片失败: %w", err)
	}
	if len(data) == 0 {
		return "", fmt.Errorf("图片为空: %s", srcPath)
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("创建业务目录失败: %w", err)
	}
	name := imageFileName(data, srcPath)
	dst := filepath.Join(dir, name)
	// 已存在且大小一致视为同一张图，直接复用，避免重复写盘
	if st, err := os.Stat(dst); err == nil && st.Size() == int64(len(data)) {
		return name, nil
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return "", fmt.Errorf("写入图片失败: %w", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("图片落盘改名失败: %w", err)
	}
	return name, nil
}

// resolveCaseImage 用"当前"系统盘把文件名拼回绝对路径。
// 文件名不合法或盘符未识别时返回空串——绝不用可疑内容拼路径。
func resolveCaseImage(name, drive string) string {
	if !isHexFileName(name) {
		return ""
	}
	dir := caseDirFor(drive)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, name)
}

// imageDataURI 第三层降级：把图片读成 base64 内嵌进请求体。
//
// 什么时候用：业务目录读不到（比如用户手动删了、或换了台机器只带了 exe），
// 但内存里还留着图片字节。代价是请求体变大，所以只在最后一步用。
func imageDataURI(data []byte, name string) string {
	if len(data) == 0 {
		return ""
	}
	ext := strings.ToLower(filepath.Ext(name))
	mime := "image/png"
	switch ext {
	case ".jpg", ".jpeg":
		mime = "image/jpeg"
	case ".bmp":
		mime = "image/bmp"
	case ".gif":
		mime = "image/gif"
	case ".webp":
		mime = "image/webp"
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}
