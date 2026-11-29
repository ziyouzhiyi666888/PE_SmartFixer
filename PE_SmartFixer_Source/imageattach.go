package main

// imageattach.go（v1.10）：把用户选的蓝屏截图真的"给模型看"。
//
// 为什么要有这个文件：
//   v1.9 及之前，深度修复拿到截图后只在提示词里写一句"图在 D:\xx.png"。
//   而 D 盘是 U 盘，reasonix 的文件范围被 --workspace-only 锁在目标系统盘，
//   模型既看不到像素、又读不到那个文件——它只能凭空猜，或者在收尾时说
//   "我读不到这张图"。常规诊断那条线是走视觉接口的，所以肉眼上"程序能看图"，
//   但深度修复这条线其实一直是瞎的。
//
// 现在改成 ACP 正式协议的图片内容块：
//
//	{"type":"image","mimeType":"image/png","data":"<base64>"}
//
// reasonix 收到后会存进本会话的附件目录，再按"当前模型收不收图"决定
// 是把像素发给模型（vision=true）还是只给一个 @引用（vision 未声明）。

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// promptImageBytesMax 单张图的上限。
//
// 手机拍的蓝屏截图一般 200KB～3MB；给到 8MB 足够，再大就是用户选了
// 不相干的照片。超了就不发像素，退回"只给路径"的老行为，
// 不在 PE 那种小内存环境里硬撑一个几十兆的 base64。
const promptImageBytesMax = 8 << 20

// imageMimeFromName 按扩展名给 MIME。
//
// 只认这几种：浏览器/手机截图不出别的格式；认不出来的不发，
// 免得模型那边把 JPEG 当 PNG 解出一团花屏。
func imageMimeFromName(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".bmp":
		return "image/bmp"
	case ".webp":
		return "image/webp"
	}
	return ""
}

// acpImageBlock 是一张图的内容块（ACP ContentBlock 的 image 变体）。
type acpImageBlock struct {
	Type     string `json:"type"`
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

// readACPImageBlock 读一张图并转成可以直接塞进 session/prompt 的内容块。
//
// 失败一律返回 error 让调用方降级（只发文字），不 panic、不阻断启动：
// 图读不出来最多是"这一轮看不到画面"，绝不该让整个深度修复起不来。
func readACPImageBlock(path, mime string) (acpImageBlock, error) {
	p := strings.TrimSpace(path)
	if p == "" {
		return acpImageBlock{}, fmt.Errorf("图片路径为空")
	}
	if strings.TrimSpace(mime) == "" {
		mime = imageMimeFromName(p)
	}
	if mime == "" {
		return acpImageBlock{}, fmt.Errorf("不认识的图片格式: %s", filepath.Ext(p))
	}
	info, err := os.Stat(p)
	if err != nil {
		return acpImageBlock{}, fmt.Errorf("读不到图片: %w", err)
	}
	if info.IsDir() {
		return acpImageBlock{}, fmt.Errorf("这是文件夹不是图片: %s", p)
	}
	if info.Size() <= 0 {
		return acpImageBlock{}, fmt.Errorf("图片是空的: %s", p)
	}
	if info.Size() > promptImageBytesMax {
		return acpImageBlock{}, fmt.Errorf("图片太大（%s，上限 %s）", sizeText(info.Size()), sizeText(promptImageBytesMax))
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return acpImageBlock{}, fmt.Errorf("读不出图片内容: %w", err)
	}
	return acpImageBlock{
		Type:     "image",
		MimeType: mime,
		Data:     base64.StdEncoding.EncodeToString(raw),
	}, nil
}

// buildACPImageBlocks 把深度修复挑出来的图（最多 promptImageMax 张）转成内容块。
//
// 返回的 skipped 是"看得见但发不出去"的那些图的原因，用于在界面上说一句人话，
// 免得用户以为程序在偷偷吞图。
func buildACPImageBlocks(paths []string) (blocks []acpImageBlock, used []string, skipped []string) {
	for _, p := range paths {
		if len(blocks) >= promptImageMax {
			break
		}
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		blk, err := readACPImageBlock(p, "")
		if err != nil {
			skipped = append(skipped, p+"："+err.Error())
			continue
		}
		blocks = append(blocks, blk)
		used = append(used, p)
	}
	return blocks, used, skipped
}

// imageAttachNotice 把"这一轮图发没发出去"翻成一句人话，给界面显示。
func imageAttachNotice(used, skipped []string) string {
	switch {
	case len(used) > 0 && len(skipped) > 0:
		return "[截图] 已把 " + itoa(len(used)) + " 张图的画面发给 AI；另有 " + itoa(len(skipped)) + " 张没用上（" + strings.Join(skipped, "；") + "）"
	case len(used) > 0:
		return "[截图] 已把这张图的画面发给 AI，它会直接看图判断。"
	case len(skipped) > 0:
		return "[截图] 图没能发出去（" + strings.Join(skipped, "；") + "），这一轮只能按文字描述判断。"
	}
	return ""
}
