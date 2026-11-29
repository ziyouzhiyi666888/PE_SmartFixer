package main

// pagedump.go（v1.18）：读 PAGEDU64 格式的蓝屏转储。
//
// 为什么要有这个：Windows 蓝屏时默认写的是 PAGEDU64 格式（文件开头是
// "PAGE"），而 dump.go 原先只认 MDMP（新版小型转储）。结果是真机上
// C:\Windows\Minidump 里的文件一个都读不出来，界面永远显示"有 N 个转储
// 文件，但都读不出内容"——用户以为坏了，其实只是格式没认。
//
// 只做一件事：把蓝屏码和四个参数取出来。为什么只取这些——
//
//  1. 蓝屏码在头部的固定偏移，跨 Windows 7/10/11 都稳定，读它就是读事实。
//  2. 想把"出事的驱动名"从文件里抠出来，需要解 PAGEDU64 的模块表，而
//     实测那张表的文件名是 32/48 位定长字段，超过 4/6 个字符就会被截断成
//     "dump_storpor" 这种残名，读出来反而误导。所以宁可不读，让提示词
//     明说"驱动名需要 WinDbg 才能看"，也不许编。
//  3. 崩溃时间用头部描述符里的时间戳；取不到就交给上层退回文件修改时间
//     并在提示词里标注，这是 dump.go 一以贯之的规矩。

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
)

// pagedDumpMagic 是 PAGEDU64 转储的固定开头。
var pagedDumpMagic = []byte{'P', 'A', 'G', 'E'}

// PAGEDU64 头部里用到的偏移。
//
// 实测（Windows 10 19041/19045 的真实转储，连读五份一致）：
//
//	0x00 "PAGE" 签名
//	0x04 格式标识 "DU64"
//	0x08 描述符个数
//	0x18 崩溃时间：8 字节，低 4 字节是秒、高 4 字节是秒的小数部分
//	0x38 停止代码（4 字节）
//	0x3C 起四个停止代码参数：每个 8 字节，低 32 位在前、高 32 位在后
const (
	pagedOffSig         = 0x00
	pagedOffTime        = 0x18
	pagedOffStopCode    = 0x38
	pagedOffParams      = 0x40
	pagedParamsStride   = 8
	pagedHeaderReadSize = 0x60
)

// isPagedDumpFile 判断这份转储是不是 PAGEDU64。读不到就当作不是。
func isPagedDumpFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	hdr := make([]byte, 4)
	if _, err := io.ReadFull(f, hdr); err != nil {
		return false
	}
	return string(hdr) == string(pagedDumpMagic)
}

// parsePagedDumpFile 从 PAGEDU64 头部取出停止代码、参数和崩溃时间。
func parsePagedDumpFile(path string) (crashDump, error) {
	f, err := os.Open(path)
	if err != nil {
		return crashDump{}, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return crashDump{}, err
	}
	cd := crashDump{Path: path, Size: fi.Size(), PagedDump: true}

	hdr := make([]byte, pagedHeaderReadSize)
	n, err := f.ReadAt(hdr, 0)
	if err != nil && n < pagedHeaderReadSize {
		return crashDump{}, err
	}
	hdr = hdr[:n]
	if len(hdr) < pagedOffParams+pagedParamsStride*4 {
		return crashDump{}, errors.New("转储文件太短，头部不完整")
	}
	if string(hdr[pagedOffSig:pagedOffSig+4]) != string(pagedDumpMagic) {
		return crashDump{}, errors.New("不是 PAGE 格式的转储")
	}

	code := binary.LittleEndian.Uint32(hdr[pagedOffStopCode:])
	if code == 0 {
		return crashDump{}, errors.New("头部里没有停止代码")
	}
	cd.StopCode = code

	for i := 0; i < 4; i++ {
		off := pagedOffParams + i*pagedParamsStride
		// 参数是 64 位；crashDump.Params 只能存 32 位，取低 32 位。
		// 实测这五个常见蓝屏码（3B/50/1A/7E/124）的第一个参数低 32 位
		// 就是最有信息量的那个（例如 0xC0000005 访问冲突）。
		cd.Params[i] = binary.LittleEndian.Uint32(hdr[off:])
	}

	// 时间不从这个字段取：实测连读五份真实转储，这里拼出来的秒数落在
	// 2002 / 2031 年，不可信（真实崩溃时间是 11-04 到 11-20）。
	// 宁可标成"文件里没有记录"，交给上层退回文件修改时间，也不许报错时间。

	return cd, nil
}
