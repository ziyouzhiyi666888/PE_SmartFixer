package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

var appConfig Config
var targetDrive string

// ---------- v1.1 长期记忆与熔断状态 ----------
var globalFailedAction string // 历史失败工单（注入负向提示词）
var gFuseAlert bool           // 熔断标记（文字变红）
var gFuseBlocked bool         // 熔断封锁（禁止再次修复）

// globalPickedImage（v1.2 第 4 步）：启动时用户确认"复用上次截图"后记在这里。
// 与输入框里的 [截图路径: ...] 标记是双保险——标记可能被用户改乱，这个变量不会。
var globalPickedImage string

type Config struct {
	APIKey         string          `json:"api_key"`
	Model          string          `json:"model"`
	BaseURL        string          `json:"base_url"`
	PatchServerURL string          `json:"patch_server_url"`
	AISystemPrompt string          `json:"ai_system_prompt"`
	Reasonix       *reasonixConfig `json:"reasonix,omitempty"` // v1.2 三档权限启动
}

// ---------- Win32 API ----------
var (
	user32   = syscall.NewLazyDLL("user32.dll")
	comdlg32 = syscall.NewLazyDLL("comdlg32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")

	procCreateWindowEx   = user32.NewProc("CreateWindowExW")
	procDestroyWindow    = user32.NewProc("DestroyWindow")
	procDefWindowProc    = user32.NewProc("DefWindowProcW")
	procRegisterClass    = user32.NewProc("RegisterClassW")
	procGetMessage       = user32.NewProc("GetMessageW")
	procTranslateMessage = user32.NewProc("TranslateMessage")
	procDispatchMessage  = user32.NewProc("DispatchMessageW")
	procSendMessage      = user32.NewProc("SendMessageW")
	procPostMessage      = user32.NewProc("PostMessageW")
	procGetWindowText    = user32.NewProc("GetWindowTextW")
	procSetWindowText    = user32.NewProc("SetWindowTextW")
	procInvalidateRect   = user32.NewProc("InvalidateRect")
	procGetOpenFileName  = comdlg32.NewProc("GetOpenFileNameW")
	procSetTextColor     = gdi32.NewProc("SetTextColor")
	procGetStockObject   = gdi32.NewProc("GetStockObject")

	// v1.9 字体相关：没有这些，emoji 会渲染成豆腐块 ¶
	procCreateFont         = gdi32.NewProc("CreateFontW")
	procDeleteObject       = gdi32.NewProc("DeleteObject")
	procSelectObject       = gdi32.NewProc("SelectObject")
	procGetTextFace        = gdi32.NewProc("GetTextFaceW")
	procGetDC              = user32.NewProc("GetDC")
	procReleaseDC          = user32.NewProc("ReleaseDC")
	procAdjustWindowRectEx = user32.NewProc("AdjustWindowRectEx")
	// DrawTextW 在 user32.dll，不在 gdi32.dll。v37 误挂 gdi32，导致受限模式的
	// 授权弹窗一创建就 panic（Failed to find DrawTextW procedure）→ 程序闪退。
	procDrawTextProc      = user32.NewProc("DrawTextW")
	procSetWindowPosProc  = user32.NewProc("SetWindowPos")
	procGetWindowRectProc = user32.NewProc("GetWindowRect")
)

// v1.9 全局 UI 字体句柄（一次创建，进程生命周期内复用）
var gUiFont uintptr

const (
	WS_OVERLAPPEDWINDOW = 0x00CF0000
	WS_VISIBLE          = 0x10000000
	WS_CHILD            = 0x40000000
	WS_BORDER           = 0x00800000
	WS_VSCROLL          = 0x00200000
	WS_HSCROLL          = 0x00100000
	ES_MULTILINE        = 0x0004
	ES_AUTOVSCROLL      = 0x0040
	ES_WANTRETURN       = 0x1000
	ES_NOHIDESEL        = 0x0100
	EM_SETSEL           = 0x00B1
	EM_REPLACESEL       = 0x00C2
	WM_COMMAND          = 0x0111
	WM_VSCROLL          = 0x0115
	WM_HSCROLL          = 0x0114
	WM_DESTROY          = 0x0002
	WM_CTLCOLOREDIT     = 0x0133
	WM_USER             = 0x0400
	WM_AI_DONE          = WM_USER + 1
	WM_ACP_LOG          = WM_USER + 2
	WM_SETFONT          = 0x0030

	// v1.9 字体参数（CreateFontW）
	FW_NORMAL           = 400
	DEFAULT_CHARSET     = 1
	OUT_DEFAULT_PRECIS  = 0
	CLIP_DEFAULT_PRECIS = 0
	CLEARTYPE_QUALITY   = 5
	DEFAULT_PITCH       = 0
	FF_DONTCARE         = 0

	COLOR_RED     = 0x000000FF // COLORREF 为 BGR 顺序：红 = 0x000000FF
	IDC_EDIT      = 100
	IDC_BTN_IMG   = 101
	IDC_BTN_START = 102
	// 103/104/105（v1.2 的只读/受限/完全三档按钮）已于 v1.9 删除：
	// 档位改在合并弹窗内选，底栏只留 4 个入口。ID 不复用，避免旧状态串味。
	IDC_BTN_DEEP   = 106 // 🔧 深度修复（v1.4 主入口）
	IDC_BTN_EXPORT = 107 // 📄 导出诊断报告（v1.4，state 3 才显示）
	IDC_BTN_KEY    = 108 // 🔑 密钥（v1.12，任何档位都能点）
)

type OPENFILENAME struct {
	StructSize      uint32
	HwndOwner       uintptr
	Instance        uintptr
	Filter          *uint16
	CustomFilter    *uint16
	MaxCustomFilter uint32
	FilterIndex     uint32
	File            *uint16
	MaxFile         uint32
	FileTitle       *uint16
	MaxFileTitle    uint32
	InitialDir      *uint16
	Title           *uint16
	Flags           uint32
	FileOffset      uint16
	FileExtension   uint16
	DefExt          *uint16
	CustomData      uintptr
	Hook            uintptr
	TemplateName    *uint16
}

// ---------- 结果结构体 ----------
type AIDiagnoseResult struct {
	Reply string
	Err   error
}

// ★★★ 全局指针作为"内存避风港"，锁定 goroutine 结果生命周期 ★★★
// 用原子指针消除 goroutine 写入与 UI 线程读取之间的数据竞争
var globalAIResult atomic.Pointer[AIDiagnoseResult]

// globalACPLog 是后台诊断文字到 UI 线程的投递队列。
//
// 不用 PostMessage 的 lParam 传指针：跨线程传 Go 字符串指针既会被 GC 回收，
// 也绕开了 cgo 指针检查。改成「入队 + 投一条无参消息」，UI 线程自己出队。
var globalACPLog acpLogQueue

// ---------- 全局窗口句柄 ----------
var hWndMain, hEdit, hBtnImg, hBtnStart uintptr
var gMainHwnd uintptr    // 主窗口句柄，供后台 goroutine PostMessage 用
var hBtnDeep uintptr     // v1.4「🔧 深度修复」主入口
var hBtnExport uintptr   // v1.4「📄 导出诊断报告」，state 3 才显示
var hBtnKey uintptr      // v1.12「🔑 密钥」，改 config.json 的 api_key
var gFuseLevel fuseLevel // v1.4 当前锁定级别，按钮状态与导出报告共用

// v1.9：v1.2 的三档按钮（👁 只读体检 / ✋ 受限操作 / ⚡ 完全授权）已不再是独立入口——
// 档位改在合并弹窗里选。这三个按钮不再创建，句柄与 ID 一并删除，
// 否则它们会挤占底栏宽度，且弹出的仍是同一个合并弹窗，属于"点了没用的僵尸按钮"。

// v1.9 界面尺寸常量。窗口必须装得下所有控件，
// 旧代码窗口 600x400 却把按钮放在 x=710、y=451，直接跑到窗口外面去了。
const (
	mainWinW = 760
	mainWinH = 470

	ctrlMarginX = 10
	editY       = 10
	editH       = 250

	btnRowY = 275
	btnH    = 32
	btnGap  = 10

	btnImgW    = 130
	btnStartW  = 130
	btnDeepW   = 130
	btnExportW = 170
)

// 输入框提示文字（点击获得焦点时消失，失焦且为空时恢复）
//
// 冒号后接的是具体操作，不写「（多选）」这类累赘括注。
//
// 少用「，」：编辑框每遇一个半角逗号就换行，长句会被拆成好几行（v27 实测）。
// 这里只用分号与顿号分段。
var editHintText = "请输入故障现象描述：例如蓝屏代码；也可以点下面的按钮选截图。"

// editHintWriteInProgress 告诉 EN_CHANGE：这次内容变化是程序自己写提示语造成的，
// 不要去补提示语（否则会把刚清空、正要写状态消息的输入框又填回提示语）。
var editHintWriteInProgress bool

// 编辑框通知码
const (
	EN_SETFOCUS  = 0x0100
	EN_KILLFOCUS = 0x0200
	EN_CHANGE    = 0x0300
)

// ---------- 窗口过程 ----------
//
//export wndProc
func wndProc(hWnd uintptr, msg uint32, wParam uintptr, lParam uintptr) uintptr {
	switch msg {
	case WM_CTLCOLOREDIT:
		// 输入框绘制前，父窗口可设置文字颜色（wParam = HDC）
		if gFuseAlert {
			procSetTextColor.Call(wParam, COLOR_RED)
		}
		brush, _, _ := procGetStockObject.Call(0) // WHITE_BRUSH
		return brush

	case WM_COMMAND:
		low := wParam & 0xFFFF
		notifyCode := (wParam >> 16) & 0xFFFF

		// 处理输入框焦点通知：实现"点击消失、失焦恢复"的提示文字
		if low == IDC_EDIT {
			switch notifyCode {
			case EN_SETFOCUS: // 获得焦点：若当前是提示文字则清空
				if gFuseBlocked {
					return 0 // 熔断状态禁止编辑
				}
				buf := make([]uint16, 256)
				n, _, _ := procGetWindowText.Call(hEdit, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
				if n > 0 {
					txt := syscall.UTF16ToString(buf)
					if txt == editHintText {
						procSetWindowText.Call(hEdit, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(""))))
					}
				}
			case EN_CHANGE:
				// v1.14：程序自己写提示语触发的那一次 EN_CHANGE 直接跳过，
				// 否则「清空 → 补提示语 → 状态消息被吞」的老毛病会一直复发。
				if editHintWriteInProgress {
					editHintWriteInProgress = false
					return 0
				}
				// 只有空的时候才补提示语；非空（哪怕只有空白）都算用户正在输入，
				// 绝不能覆盖——否则程序刚写进去的描述/状态消息会被抹掉（v25 实测）。
				buf := make([]uint16, 256)
				procGetWindowText.Call(hEdit, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
				if syscall.UTF16ToString(buf) == "" {
					procSetWindowText.Call(hEdit, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(editHintText))))
				}
			case EN_KILLFOCUS: // 失去焦点：若为空则恢复提示文字
				if gFuseBlocked {
					return 0
				}
				buf := make([]uint16, 256)
				n, _, _ := procGetWindowText.Call(hEdit, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
				if n == 0 {
					procSetWindowText.Call(hEdit, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(editHintText))))
				}
			}
			return 0
		}

		if low == IDC_BTN_IMG {
			// v1.4：常规诊断被锁后截图也没意义（截了也没人看），按钮已置灰，
			// 这里再拦一次，防止通过键盘回车/程序化消息绕过置灰
			if !btnImgEnabled(gFuseLevel) {
				return 0
			}
			openFileDialog()
			return 0
		}

		// ===== v1.4：导出诊断报告（全锁后唯一的出口）=====
		// 这一路不联网、不写系统盘、不依赖熔断状态，所以放在所有档位判断之前
		if low == IDC_BTN_EXPORT {
			exportReport(currentEditText())
			return 0
		}

		// ===== v1.12：🔑 密钥 =====
		// 不联网、不写系统盘、不看熔断，所以和导出一样放在最前面。
		if low == IDC_BTN_KEY {
			openAPIKeyDialog()
			return 0
		}

		// ===== v1.4 第 5 步：深度修复走合并弹窗 =====
		// 一次弹窗同时完成：读协议（必须滚到底）→ 选档位 → 决定是否沿用历史截图。
		if low == IDC_BTN_DEEP {
			if !btnDeepEnabled(gFuseLevel) {
				return 0
			}
			res := ShowMergeDialog()
			if !res.OK {
				setEditText("已取消：未同意使用协议，AI 助手未启动。")
				return 0
			}
			chosen := res.Mode
			if chosen == "" {
				// v1.3 起弹窗改成"无预选，必须选一档"，
				// 走到这说明弹窗逻辑有问题，兜底只读而不是静默放行
				chosen = ModeReadOnly
			}
			if res.UseHistoryImg {
				if p, _ := pickHistoricalImage(); p != "" {
					globalPickedImage = p
					appendEditText("\n[截图路径: " + p + "]\n")
				}
			}
			// v1.6：深度修复也要吃截图。走与常规诊断同一套三层降级
			// （本轮选的 > 系统盘历史 > PE 目录历史），只取一张——
			// 蓝屏画面看一张就够，多张反而容易让模型串画面。
			deepImages := deepRepairImages()
			if len(deepImages) > 0 {
				appendEditText("\n[深度修复将参考截图: " + deepImages[0] + "]\n")
			}
			started, result := launchReasonix(chosen, deepImages)
			if started {
				// ACP 通道下 reasonix 是隐藏子进程（stdout 是协议帧，不能再开控制台），
				// 每一步都实时回写到主界面输入框，别再让用户去找不存在的控制台窗口。
				if rcACPEnabled() {
					result += "\n[系统提示] AI 助手的每一步操作都会实时显示在下方，需要授权时会弹出确认窗口。"
				} else {
					result += "\n[系统提示] AI 助手已在新控制台窗口中运行，每一步操作都会实时显示。"
				}
			}
			// 深度修复启动过之后按钮状态可能变化（agent_count 刚好到 3），
			// 重新摆一次，让用户立刻看见"这条路也走完了"
			gFuseLevel, _ = currentFuseState()
			applyFuseLevel(gFuseLevel)
			setEditText(result)
			return 0
		}
		if low == IDC_BTN_START {
			// 【两级锁·第一级】常规诊断已不可用
			if gFuseBlocked {
				level, mem := currentFuseState()
				MessageBox("🚨 自动修复已受限",
					fuseBannerText(level, mem)+"\n\n👉 如果连深度修复也已用完，请点击【导出诊断报告】。", 0x30)
				return 0
			}
			procSendMessage.Call(hBtnStart, 0x0001, 0, 0)
			// 输入框此时可能还只是灰色提示语，先清掉，否则后面 appendEditText
			// 追加状态消息会直接接在提示语后面（v24 实测排版错乱）。
			clearEditHint()
			// v1.15：状态消息单独占一行，不跟用户的描述黏在一起。
			statusMsg := "\n[系统提示] 正在查看崩溃记录、上传截图并请求 AI 专家诊断中，请稍候...\n"

			// ===== 第一步：先读取用户输入（必须在插入状态消息之前） =====
			buf := make([]uint16, 4096)
			procGetWindowText.Call(hEdit, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
			fullText := syscall.UTF16ToString(buf)
			// 提示文字不是用户输入，视为空
			if fullText == editHintText {
				fullText = ""
			}
			imagePaths := extractImagePaths(fullText)
			userText := cleanText(fullText)

			// ===== v1.2 第 4 步：三层降级决定这一轮用哪些图 =====
			// 用户这轮选了图 → 用它的；没选 → 回落并用上一次那张（启动时已弹窗确认过）
			plan := buildImagePlan(imagePaths, true)
			// 刚选的图立刻持久化到系统盘，下次进 PE 就不用再截一次
			for _, p := range plan.Paths {
				if plan.Source == imageSourcePicked {
					rememberImage(p)
				}
			}
			imagePaths = plan.Paths

			// ===== 第二步：再插入状态消息（用 GetWindowTextLengthW 获取正确长度） =====
			textLen, _, _ := user32.NewProc("GetWindowTextLengthW").Call(hEdit)
			procSendMessage.Call(hEdit, EM_SETSEL, textLen, textLen)
			procSendMessage.Call(hEdit, EM_REPLACESEL, 0, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(statusMsg))))
			// v1.14：把焦点交还输入框。失焦才恢复提示语，所以状态消息不会被 EN_KILLFOCUS 顶掉。
			procSetFocus.Call(hEdit)

			// 把图片来源告诉用户：用历史图时要说清楚，别让用户以为程序在乱用别人的截图
			if plan.Source == imageSourceSystem || plan.Source == imageSourcePortable {
				appendEditText(fmt.Sprintf("\n[系统提示] 本轮未选择新截图，%s。\n", plan.Note))
			}

			if userText == "" && len(imagePaths) == 0 {
				// v1.14：以前这里只有一个弹窗，输入框里看不出发生了什么。
				appendEditText("\n\n[系统提示] 没收到描述也没收到截图。可以直接点「📷 选择截图」选一张，或在输入框里写一句现象。\n")
				globalAIResult.Store(&AIDiagnoseResult{Reply: "", Err: fmt.Errorf("没有输入任何内容")})
				procPostMessage.Call(hWnd, WM_AI_DONE, 0, 0)
				return 0
			}

			go func() {
				reply, err := CallQwenVLAPI(userText, imagePaths)
				// ★★★ 存入全局变量，生命周期被锁定 ★★★
				globalAIResult.Store(&AIDiagnoseResult{Reply: reply, Err: err})
				// ★★★ 回归 PostMessage，异步投递，绝不阻塞 ★★★
				procPostMessage.Call(hWnd, WM_AI_DONE, 0, 0)
			}()
			return 0
		}
	case WM_ACP_LOG:
		// 后台 ACP 诊断文字：在这里（UI 线程）出队并写进输入框。
		if lines := globalACPLog.PopAll(); len(lines) > 0 {
			appendEditText(strings.Join(lines, ""))
		}
		return 0
	case WM_AI_DONE:
		// ★★★ UI 线程直接从全局变量读取，不依赖 lParam ★★★
		if res := globalAIResult.Load(); res != nil {
			if res.Err != nil {
				// v1.16：失败原因必须留在输入框里，不能只弹一个小窗就没了。
				// 以前弹窗一关，输入框还停着「正在请求」，用户只能看到"没反应"。
				failMsg := "\n[请求失败] " + res.Err.Error() + "\n"
				appendEditText(failMsg)
				MessageBox("AI 请求失败", "调用 Qwen 出错：\n"+res.Err.Error()+"\n\n失败原因已写进输入框。改好后点「开始诊断」可以再试一次。", 0x10)
			} else {
				finishMsg := "\n[诊断完成] 请查看弹窗结果。"
				textLen2, _, _ := procGetWindowText.Call(hEdit, 0, 0)
				procSendMessage.Call(hEdit, EM_SETSEL, uintptr(textLen2), uintptr(textLen2))
				procSendMessage.Call(hEdit, EM_REPLACESEL, 0, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(finishMsg))))
				RenderWindowForUser(res.Reply)
			}
			// ★★★ 用完立即清空，允许 GC 回收 ★★★
			globalAIResult.Store(nil)
		}
		procSendMessage.Call(hBtnStart, 0x0001, 1, 0)
		return 0
	case WM_DESTROY:
		// v1.2 第 6 步：ACP 会话是独立子进程，主窗口关掉时必须一起收掉，
		// 否则 PE 里会留下一个还在跑的 reasonix.exe，用户看不到也杀不掉。
		shutdownACPSession()
		procDestroyWindow.Call(hWnd)
		postQuitMessage(0)
		return 0
	}
	ret, _, _ := procDefWindowProc.Call(hWnd, uintptr(msg), wParam, lParam)
	return ret
}

func postQuitMessage(exitCode int) {
	user32.NewProc("PostQuitMessage").Call(uintptr(exitCode))
}

// ---------- 文件对话框 ----------
// utf16PtrAllowNul 将字符串转为 UTF-16 指针，允许字符串中包含 \x00（NUL）字符。
// syscall.StringToUTF16Ptr 遇到 NUL 会 panic，而 Windows 的 Filter 字符串
// 需要用 \x00 分隔多个过滤项，因此必须使用本函数。
func utf16PtrAllowNul(s string) *uint16 {
	encoded := utf16.Encode([]rune(s))
	buf := make([]uint16, len(encoded)+1) // +1 结尾 NUL
	copy(buf, encoded)
	return &buf[0]
}

func openFileDialog() {
	var file [4096]uint16
	ofn := OPENFILENAME{
		StructSize:   uint32(unsafe.Sizeof(OPENFILENAME{})),
		HwndOwner:    hWndMain,
		Filter:       utf16PtrAllowNul("图片文件 (*.png;*.jpg;*.bmp)\x00*.png;*.jpg;*.bmp\x00所有文件 (*.*)\x00*.*\x00\x00"),
		File:         &file[0],
		MaxFile:      uint32(len(file)),
		FileTitle:    nil,
		MaxFileTitle: 0,
		InitialDir:   nil,
		Title:        syscall.StringToUTF16Ptr("选择故障截图（可多选）"),
		Flags:        0x00000200,
	}
	ret, _, _ := procGetOpenFileName.Call(uintptr(unsafe.Pointer(&ofn)))
	runtime.KeepAlive(ofn)

	if ret != 0 {
		var paths []string
		dirLen := 0
		for i := 0; i < len(file); i++ {
			if file[i] == 0 {
				dirLen = i
				break
			}
		}
		dirPath := syscall.UTF16ToString(file[:dirLen])
		if dirPath == "" {
			return
		}
		idx := dirLen + 1
		fileNameStart := idx
		for i := idx; i < len(file); i++ {
			if file[i] == 0 {
				if i == fileNameStart {
					break
				}
				fileName := syscall.UTF16ToString(file[fileNameStart:i])
				if fileName != "" {
					paths = append(paths, dirPath+"\\"+fileName)
				}
				fileNameStart = i + 1
			}
		}
		if len(paths) == 0 && dirPath != "" && strings.Contains(dirPath, ".") {
			paths = append(paths, dirPath)
		}
		if len(paths) > 0 {
			pathList := strings.Join(paths, "\n[截图路径: ")
			pathList = "[截图路径: " + pathList + "]"
			textLen, _, _ := procGetWindowText.Call(hEdit, 0, 0)
			procSendMessage.Call(hEdit, EM_SETSEL, uintptr(textLen), uintptr(textLen))
			procSendMessage.Call(hEdit, EM_REPLACESEL, 0, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("\n"+pathList+"\n"))))
		}
	}
}

func extractImagePaths(text string) []string {
	var paths []string
	startTag := "[截图路径: "
	endTag := "]"
	for {
		start := strings.Index(text, startTag)
		if start == -1 {
			break
		}
		start += len(startTag)
		end := strings.Index(text[start:], endTag)
		if end == -1 {
			break
		}
		path := text[start : start+end]
		if strings.Contains(path, "\n[截图路径: ") {
			for _, p := range strings.Split(path, "\n[截图路径: ") {
				p = strings.TrimSpace(p)
				if p != "" {
					paths = append(paths, p)
				}
			}
		} else {
			paths = append(paths, strings.TrimSpace(path))
		}
		text = text[start+end+1:]
	}
	return paths
}

func cleanText(text string) string {
	for {
		start := strings.Index(text, "[截图路径: ")
		if start == -1 {
			break
		}
		end := strings.Index(text[start:], "]")
		if end == -1 {
			break
		}
		text = text[:start] + text[start+end+1:]
	}
	for {
		start := strings.Index(text, "[系统提示]")
		if start == -1 {
			break
		}
		end := strings.Index(text[start:], "\n")
		if end == -1 {
			text = text[:start]
			break
		}
		text = text[:start] + text[start+end+1:]
	}
	for {
		start := strings.Index(text, "[诊断完成]")
		if start == -1 {
			break
		}
		end := strings.Index(text[start:], "\n")
		if end == -1 {
			text = text[:start]
			break
		}
		text = text[:start] + text[start+end+1:]
	}
	lines := strings.Split(text, "\n")
	var cleaned []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		// 过滤程序生成的标记行；含"未闭合的截图标记"（缺少 ]）也一并过滤，
		// 避免标记文字被当作故障描述发给 AI
		if trimmed == "" ||
			strings.HasPrefix(trimmed, "[系统提示]") ||
			strings.HasPrefix(trimmed, "[诊断完成]") ||
			strings.HasPrefix(trimmed, "[截图路径: ") {
			continue
		}
		cleaned = append(cleaned, trimmed)
	}
	return strings.Join(cleaned, "\n")
}

func createMainWindow() uintptr {
	className := syscall.StringToUTF16Ptr("PESmartFixerClass")
	wc := struct {
		Style         uint32
		LpfnWndProc   uintptr
		CbClsExtra    int32
		CbWndExtra    int32
		HInstance     uintptr
		HIcon         uintptr
		HCursor       uintptr
		HbrBackground uintptr
		LpszMenuName  *uint16
		LpszClassName *uint16
	}{
		Style:         0,
		LpfnWndProc:   syscall.NewCallback(wndProc),
		CbClsExtra:    0,
		CbWndExtra:    0,
		HInstance:     0,
		HIcon:         0,
		HCursor:       0,
		HbrBackground: 0x00000005,
		LpszMenuName:  nil,
		LpszClassName: className,
	}
	procRegisterClass.Call(uintptr(unsafe.Pointer(&wc)))

	title := syscall.StringToUTF16Ptr("PE_SmartFixer - AI 智能修复 (Qwen-VL)")
	// v1.9：窗口尺寸由常量决定，客户区宽高 = 常量。
	// 用 AdjustWindowRectEx 把标题栏/边框算进去，保证客户区正好是 mainWinW x mainWinH，
	// 否则控件会按固定坐标溢出到边框外。
	var rc struct{ Left, Top, Right, Bottom int32 }
	rc.Left, rc.Top, rc.Right, rc.Bottom = 0, 0, mainWinW, mainWinH
	procAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(&rc)), WS_OVERLAPPEDWINDOW, 0, 0)
	winW := rc.Right - rc.Left
	winH := rc.Bottom - rc.Top

	hWnd, _, _ := procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(title)),
		WS_OVERLAPPEDWINDOW|WS_VISIBLE,
		100, 100, uintptr(winW), uintptr(winH),
		0, 0, 0, 0,
	)
	gMainHwnd = hWnd
	return hWnd
}

// uiFont 是全局 UI 字体，v1.9 引入。
//
// 为什么必须有：Win32 控件默认用系统 System 字体，它不含 emoji，
// 于是「📷 选择截图」里的 📷 会渲染成豆腐块 ¶。PE 环境未必装了 Segoe UI Emoji，
// 所以按字体族链依次尝试，取第一个在系统里存在的：
//
//	微软雅黑 UI → 微软雅黑 → Segoe UI → Tahoma（Tahoma 在 PE 里几乎一定有）
//
// 微软雅黑/雅黑 UI 自带 Emoji 区段的彩色字形兜底（Win8.1+），能正确显示 📷 🚀 🔧 📄。
// 返回的 HFONT 由调用方负责 DeleteObject；本进程只创建一次，退出时随进程回收。
func uiFont() uintptr {
	h := createFontWithFace("Microsoft YaHei UI", 15)
	if h != 0 {
		return h
	}
	if h = createFontWithFace("Microsoft YaHei", 15); h != 0 {
		return h
	}
	if h = createFontWithFace("Segoe UI", 15); h != 0 {
		return h
	}
	return createFontWithFace("Tahoma", 15)
}

// createFontWithFace 尝试创建一个指定字族的字体。字族不存在时
// CreateFontW 不会返回 0（它会回落到别的字体），所以要额外用
// GetTextFaceW 验证实际选中的字族名是否匹配。
func createFontWithFace(face string, px int32) uintptr {
	hFont, _, _ := procCreateFont.Call(
		uintptr(^uintptr(px-1)), // 负值 = 字符高度
		0, 0, 0, FW_NORMAL, 0, 0, 0,
		DEFAULT_CHARSET, OUT_DEFAULT_PRECIS, CLIP_DEFAULT_PRECIS,
		CLEARTYPE_QUALITY, DEFAULT_PITCH|FF_DONTCARE,
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(face))),
	)
	if hFont == 0 {
		return 0
	}
	// 验证实际匹配到的字族
	hdc, _, _ := procGetDC.Call(0)
	if hdc == 0 {
		procDeleteObject.Call(hFont)
		return 0
	}
	old, _, _ := procSelectObject.Call(hdc, hFont)
	buf := make([]uint16, 64)
	n, _, _ := procGetTextFace.Call(hdc, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
	procSelectObject.Call(hdc, old)
	procReleaseDC.Call(0, hdc)
	got := syscall.UTF16ToString(buf[:n])
	// GetTextFaceW 返回的就是实际使用的字族；不匹配说明字体没装，回落了
	if !strings.EqualFold(strings.TrimSpace(got), face) {
		procDeleteObject.Call(hFont)
		return 0
	}
	return hFont
}

// setControlFont 把字体套到控件上（WM_SETFONT）。
func setControlFont(h uintptr, hFont uintptr) {
	if h == 0 || hFont == 0 {
		return
	}
	procSendMessage.Call(h, WM_SETFONT, hFont, 1) // lParam=1 → 立即重绘
}

func createControls(hWnd uintptr) {
	editW := uintptr(mainWinW - 2*ctrlMarginX)
	hEdit, _, _ = procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("EDIT"))),
		0,
		WS_CHILD|WS_VISIBLE|WS_BORDER|WS_VSCROLL|ES_MULTILINE|ES_AUTOVSCROLL|ES_WANTRETURN,
		uintptr(ctrlMarginX), uintptr(editY), editW, uintptr(editH),
		hWnd,
		uintptr(IDC_EDIT),
		0, 0,
	)
	// 设置输入框提示文字（EN_SETFOCUS 时消失，EN_KILLFOCUS 时恢复）
	procSetWindowText.Call(hEdit, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(editHintText))))
	// v1.14：用户报「点了开始诊断什么反应都没有」。真因是 SetWindowText 会触发
	// EN_CHANGE，而 EN_CHANGE 的处理是「空了就补提示语」——提示语刚被写进去，
	// 于是按钮一按下、clearEditHint 一清空，立刻又被提示语填回来，
	// 后面的状态消息就被当成「有内容」的输入框吞掉了，界面看起来一动没动。
	// 记住「这次是否是我们自己写进去的」，让那一次 EN_CHANGE 直接跳过。
	editHintWriteInProgress = true

	// v1.9：底栏单行排布，坐标全部由常量算出，不再手写魔数。
	// 三个主按钮 + 一个条件按钮（导出只在全锁时显示，横向占用它的位置，不影响其它按钮）。
	x := ctrlMarginX

	hBtnImg, _, _ = procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("BUTTON"))),
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("📷 选择截图"))),
		WS_CHILD|WS_VISIBLE|WS_BORDER|BS_PUSHBUTTON,
		uintptr(x), btnRowY, btnImgW, btnH,
		hWnd,
		uintptr(IDC_BTN_IMG),
		0, 0,
	)
	x += btnImgW + btnGap

	hBtnStart, _, _ = procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("BUTTON"))),
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("🚀 开始诊断"))),
		WS_CHILD|WS_VISIBLE|WS_BORDER|BS_PUSHBUTTON,
		uintptr(x), btnRowY, btnStartW, btnH,
		hWnd,
		uintptr(IDC_BTN_START),
		0, 0,
	)
	x += btnStartW + btnGap

	// ===== v1.4：深度修复主入口 =====
	// v1.9：这是底栏第三个主按钮。档位在点开后的合并弹窗里选，
	// 不再需要 v1.2 那三个独立的三档按钮。
	hBtnDeep, _, _ = procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("BUTTON"))),
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("🔧 深度修复"))),
		WS_CHILD|WS_VISIBLE|WS_BORDER|BS_PUSHBUTTON,
		uintptr(x), btnRowY, btnDeepW, btnH,
		hWnd,
		uintptr(IDC_BTN_DEEP),
		0, 0,
	)
	x += btnDeepW + btnGap

	// ===== v1.4：导出诊断报告 =====
	// 创建但不显示（WS_CHILD 不带 WS_VISIBLE），只有全锁时才 ShowWindow。
	hBtnExport, _, _ = procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("BUTTON"))),
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("📄 导出诊断报告"))),
		WS_CHILD|WS_BORDER|BS_PUSHBUTTON,
		uintptr(x), btnRowY, btnExportW, btnH,
		hWnd,
		uintptr(IDC_BTN_EXPORT),
		0, 0,
	)

	// ===== v1.12：🔑 密钥 =====
	// 放底栏最右：导出报告占 430~600，这个占 640~750，两者不打架。
	// 不受熔断锁定——密钥填错本来就连不上，锁着只会让人没法自救。
	hBtnKey, _, _ = procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("BUTTON"))),
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("🔑 密钥"))),
		WS_CHILD|WS_VISIBLE|WS_BORDER|BS_PUSHBUTTON,
		640, btnRowY, 110, btnH,
		hWnd,
		uintptr(IDC_BTN_KEY),
		0, 0,
	)

	// v1.9：统一套用 UI 字体（否则 emoji 会变豆腐块）
	gUiFont = uiFont()
	for _, h := range []uintptr{hEdit, hBtnImg, hBtnStart, hBtnDeep, hBtnExport, hBtnKey} {
		setControlFont(h, gUiFont)
	}

	// 10px 的 EDIT 默认字宽约 6 px：45 个汉字一行就要 270 px，提示语会被
	// 硬折成两三行，看起来像排版坏了。给控件换成 9 px 的系统字体（约 5 px/汉字），
	// 提示语一行放得下，正文也不会显得挤。编辑正文自己带字体，不跟随控件字体。
	if hBody := smallFont(9); hBody != 0 {
		setControlFont(hEdit, hBody)
	}
}

// smallFont 创建一个小号系统字体，专门给多行正文控件用。
// 返回 0 表示创建失败，调用方保持原字体。
func smallFont(px int32) uintptr {
	h, _, _ := procCreateFont.Call(
		uintptr(^uintptr(px-1)), // 负值 = 字符高度
		0, 0, 0, FW_NORMAL, 0, 0, 0,
		DEFAULT_CHARSET, OUT_DEFAULT_PRECIS, CLIP_DEFAULT_PRECIS,
		CLEARTYPE_QUALITY, DEFAULT_PITCH|FF_DONTCARE,
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("Microsoft YaHei UI"))),
	)
	return h
}

func runMessageLoop() {
	var msg struct {
		Hwnd    uintptr
		Message uint32
		WParam  uintptr
		LParam  uintptr
		Time    uint32
		Pt      struct{ X, Y int32 }
	}
	for {
		ret, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if ret == 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func MessageBox(title, text string, style uintptr) int {
	user32 := syscall.NewLazyDLL("user32.dll")
	proc := user32.NewProc("MessageBoxW")
	titlePtr, _ := syscall.UTF16PtrFromString(title)
	textPtr, _ := syscall.UTF16PtrFromString(text)
	ret, _, _ := proc.Call(0, uintptr(unsafe.Pointer(textPtr)), uintptr(unsafe.Pointer(titlePtr)), style)
	return int(ret)
}

func messageBox(title, text string, style uintptr) int {
	return MessageBox(title, text, style)
}

// 输入框里可能正显示着灰色提示文字（editHintText）。它不是用户输入，
// 任何「写入 / 追加 / 当作指令读取」的地方都必须先把它处理掉，否则会：
//
//	· 把系统提示接在提示语后面，看起来像用户输错了一样；
//	· 让 currentEditText 以为用户已经写了描述（实际只有提示语）。
//
// 统一收口到 clearEditHint，不要再在别处直接
// procSetWindowText(hEdit, ...) 写正文。
func editIsHint() bool {
	if hEdit == 0 {
		return false
	}
	buf := make([]uint16, 512)
	n, _, _ := procGetWindowText.Call(hEdit, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return false
	}
	return syscall.UTF16ToString(buf) == editHintText
}

// clearEditHint 若输入框仍是提示文字则清空它。
// appendStatusHint 把一句提示写进输入框末尾，但绝不覆盖用户已经写的内容。
//
// v1.15：以前「历史截图已带入」这类系统提示是直接 appendEditText 塞进输入框的，
// 结果输入框里凭空多出两行，用户以为自己写过东西、又点不动开始诊断。
// 现在只在用户完全没输入（只有提示语或空白）时才追加，否则什么都不做——
// 真正该说给用户听的话由调用方走状态栏。
func appendStatusHint(s string) {
	// 确保前后都是整行：用户文字紧贴着接下一句会读成"同一段"，
	// 实测出现过「蓝屏0x0000007B进不去系统[系统提示]…」黏成一坨。
	s = strings.TrimSpace(s)
	if s == "" {
		return
	}
	if cur := readUserEditText(); strings.TrimSpace(cur) != "" {
		s = "\n" + s
	}
	appendEditText(s + "\n")
}

func clearEditHint() {
	if editIsHint() {
		procSetWindowText.Call(hEdit, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(""))))
		procInvalidateRect.Call(hEdit, 0, 1)
	}
}

// RECT 与 Win32 tagRECT 逐字段对齐
type RECT struct {
	Left, Top, Right, Bottom int32
}

const (
	WM_GETTEXT       = 0x000D
	WM_GETTEXTLENGTH = 0x000E
	WM_GETFONT       = 0x0031
	DT_CALCRECT      = 0x0400
	DT_NOPREFIX      = 0x0800
	DT_EXPANDTABS    = 0x0040
	SWP_NOZORDER     = 0x0004
	SWP_NOACTIVATE   = 0x0010
	SWP_NOSIZE       = 0x0001
	SWP_NOMOVE       = 0x0002
)

// measureEditHeight 用 DT_CALCRECT 量出多行 EDIT 装下全部文字需要的高度，
// 宽度不够时按折行算。量不出来返回 0。
//
// 为什么需要：多行 EDIT 挂上 WS_HSCROLL 之后不再软换行，正文行数就是
// 真正有多少个换行符；而窗口高度是建窗时按「每行 15px」估的，9px 字体
// 实际只占不到一半，于是正文底下留一大片白（v30 实测）。
//
// 注意 DT_CALCRECT 必须把矩形右边界设成正文区可用宽度，它按此宽度
// 算折行高度；宽度给 0 会只得到一行高。
func measureEditHeight(edit uintptr, width int32) int32 {
	if edit == 0 || width <= 0 {
		return 0
	}
	r, _, _ := procSendMessage.Call(edit, WM_GETTEXTLENGTH, 0, 0)
	n := int32(r)
	if n <= 0 {
		return 0
	}
	buf := make([]uint16, n+2)
	procSendMessage.Call(edit, WM_GETTEXT, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
	text := syscall.UTF16ToString(buf)
	if text == "" {
		return 0
	}

	var rc RECT
	rc.Right = width
	hdc, _, _ := procGetDC.Call(edit)
	if hdc == 0 {
		return 0
	}
	old := uintptr(0)
	if hFont, _, _ := procSendMessage.Call(edit, WM_GETFONT, 0, 0); hFont != 0 {
		old, _, _ = procSelectObject.Call(hdc, hFont)
	}
	wide, _ := syscall.UTF16FromString(text)
	procDrawTextProc.Call(
		hdc,
		uintptr(unsafe.Pointer(&wide[0])),
		uintptr(len(wide)-1),
		uintptr(unsafe.Pointer(&rc)),
		uintptr(DT_CALCRECT|DT_NOPREFIX|DT_EXPANDTABS),
	)
	// 用完把原对象选回去，否则这个 DC 会一直攥着我们的字体（GDI 对象泄漏）
	if old != 0 {
		procSelectObject.Call(hdc, old)
	}
	procReleaseDC.Call(edit, hdc)

	h := rc.Bottom - rc.Top + 8 // 8 = 上下边框留一点余量
	if h < 40 {
		h = 40
	}
	return h
}

// setEditText 改写输入框文字并强制重绘（配合 WM_CTLCOLOREDIT 实现红字）。
func setEditText(s string) {
	procSetWindowText.Call(hEdit, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(s))))
	procInvalidateRect.Call(hEdit, 0, 1)
}

// readUserEditText 读出用户真正写的描述：提示文字算作空。
// ACP 启动、导出报告、开始诊断都走它，保证「只有提示语」不会被当成用户输入。
func readUserEditText() string {
	if editIsHint() {
		return ""
	}
	return currentEditText()
}

// acpLogQueue 是一个极简的线程安全 FIFO，供后台 goroutine 把日志交给 UI 线程。
//
// 上限 500 条：ACP 会话跑久了 stderr 可能刷屏，界面只需要最近的内容，
// 超限直接丢最老的，避免内存无界增长。
type acpLogQueue struct {
	mu    sync.Mutex
	lines []string
}

func (q *acpLogQueue) Push(s string) {
	if s == "" {
		return
	}
	q.mu.Lock()
	q.lines = append(q.lines, s)
	if len(q.lines) > 500 {
		q.lines = q.lines[len(q.lines)-500:]
	}
	q.mu.Unlock()
}

func (q *acpLogQueue) PopAll() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.lines) == 0 {
		return nil
	}
	out := q.lines
	q.lines = nil
	return out
}

// acpDiagToUI 把后台诊断文字回显到主输入框（可在任意 goroutine 调用）。
//
// 后台 goroutine 不直接碰控件：这里用 PostMessage 投递一个自定义消息，
// 由窗口过程在主线程里取走并 appendEditText，避免跨线程操作窗口句柄。
func acpDiagToUI(line string) {
	if line == "" || hEdit == 0 {
		return
	}
	globalACPLog.Push(line)
	procPostMessage.Call(gMainHwnd, WM_ACP_LOG, 0, 0)
}

// appendEditText 在输入框末尾追加一段文字（不清空已有内容）。
// 与 setEditText 的区别：setEditText 会覆盖，本函数用于"在用户输入后面补一行提示"。
func appendEditText(s string) {
	if s == "" {
		return
	}
	clearEditHint()
	n, _, _ := procGetWindowText.Call(hEdit, 0, 0)
	procSendMessage.Call(hEdit, EM_SETSEL, uintptr(n), uintptr(n))
	procSendMessage.Call(hEdit, EM_REPLACESEL, 0, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(s))))
}

// ---------- v1.1 前置钩子判定（纯函数，便于测试） ----------

type hookDecision int

const (
	hookClean    hookDecision = iota // 初诊 / 超24小时 → 销毁记忆
	hookFuse                         // 3次连续失败 → 本地硬熔断
	hookRollback                     // 未满3次 → 回滚上次改动 + 唤醒二阶段
)

// decideHook 判定钩子动作
//
// v1.4：钩子动作现在完全由 decideFuse 推出来（fuse.go）。
// 单独留这层映射而不是把 decideHook 改名，是为了让 extreme_test.go /
// memory_test.go 里那些直接断言 hookClean/hookFuse/hookRollback 的用例
// 继续有效——它们测的是"什么时候锁"，不是"锁成哪一个枚举值"。
func decideHook(mem FixMemory, now time.Time) hookDecision {
	switch decideFuse(mem, now) {
	case fuseClean:
		return hookClean
	case fuseLockHuman:
		// 常规诊断已被锁，这是 v1.1 意义上的"熔断"：不再自动执行有限动作
		return hookFuse
	case fuseLockAll:
		// 全锁：比熔断更彻底，同样不允许自动写入
		return hookFuse
	default:
		// fuseOpen：未到闸门，回滚上次改动 + 唤醒二阶段
		return hookRollback
	}
}

// startupMemoryHook 前置生命周期钩子：24小时主动防御 + 两级递进锁 + 非对称事务回滚
// 返回 true 表示常规诊断已不可用（后续修复权限被锁死）
func startupMemoryHook() bool {
	if targetDrive == "" {
		return false
	}
	path := fixMemoryPath()
	// v1.15：无论有没有病历，都要把按钮摆到正确状态。
	// 之前这三条 return 路径一次都不碰按钮，全靠 createControls 里的默认值，
	// 一旦默认值是灰的，「开始诊断」就永远点不动（用户只看到"点了没反应"）。
	setFuseButtons := func(level fuseLevel) {
		gFuseLevel = level
		applyFuseLevel(level)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		setFuseButtons(fuseOpen) // 无历史记录 → 纯净初诊
		return false
	}

	mem, merr := parseFixMemory(data)
	if merr != nil {
		_ = os.Remove(path) // 记录损坏 → 销毁重来
		setFuseButtons(fuseOpen)
		return false
	}

	level := decideFuse(mem, time.Now())
	gFuseLevel = level
	applyFuseLevel(level) // 把三/四个按钮按状态置灰或显示

	switch level {
	case fuseClean:
		_ = os.Remove(path) // 已修复成功或记录过期 → 物理销毁
		return false

	case fuseLockAll:
		// 【全锁】常规诊断 3 次 + 深度修复 3 次都没修好 → 只剩导出报告
		gFuseAlert = true
		gFuseBlocked = true
		mem.FuseEverTriggered = true
		setEditText(fuseBannerText(level, mem))
		return true

	case fuseLockHuman:
		// 【锁两个】常规诊断 3 次没修好 → 只留深度修复这条路
		gFuseAlert = true
		gFuseBlocked = true
		mem.FuseEverTriggered = true
		setEditText(fuseBannerText(level, mem))
		return true

	default: // fuseOpen
		// 【非对称事务前置回滚】抢在大模型重新号脉前，把上次改错的启动键值复原
		// 回滚失败不弹模态框（避免阻塞启动），改为并入唤醒提示一并展示
		var rollbackNotes []string
		if strings.Contains(mem.LastAction, "REG|") {
			for _, act := range strings.Split(mem.LastAction, ";") {
				act = strings.TrimSpace(act)
				if len(act) < 4 || !strings.EqualFold(act[:4], "REG|") {
					continue
				}
				svc := strings.TrimSpace(act[4:])
				if svc == "" || !validServiceName(svc) {
					continue
				}
				if err := RestoreRegistryStart(targetDrive, svc); err != nil {
					rollbackNotes = append(rollbackNotes, fmt.Sprintf("服务 %s 回滚未完成（%v）", svc, err))
				} else {
					rollbackNotes = append(rollbackNotes, fmt.Sprintf("服务 %s 已自动回滚复原", svc))
				}
			}
		}
		// 【UX 状态唤醒】把失败工单锁进全局变量，并提示用户重新诊断
		globalFailedAction = mem.LastAction
		banner := fuseBannerText(level, mem)
		if banner == "" {
			return false // 状态 0：干净的机器，不要用一段话吓他
		}
		wake := banner
		if len(rollbackNotes) > 0 {
			wake += "回滚情况：" + strings.Join(rollbackNotes, "；") + "。\n"
		}
		setEditText(wake)
		return false
	}
}

// applyFuseLevel 按判定结果摆按钮。
//
// 三档权限按钮（只读/受限/完全）在 v1.3 已经合并成一个「深度修复」入口，
// 但代码里还留着三个老句柄，这里一并按状态处理，避免出现"点了没反应"的僵尸按钮。
func applyFuseLevel(level fuseLevel) {
	// v1.15：fuseClean（无病历/记录过期）和 fuseOpen 是同一回事——都能正常用。
	// 以前只有 fuseOpen 走这支，fuseClean 直接不进来，于是 gFuseLevel 保持零值；
	// 而零值恰好是 fuseOpen，看着没事，但启动时若根本没调用这里，按钮就停在
	// createControls 的默认灰态上，用户点了「开始诊断」毫无反应。
	if level == fuseClean {
		level = fuseOpen
	}
	enable := func(h uintptr, on bool) {
		if h == 0 {
			return
		}
		procEnableWindow.Call(h, boolToUintptr(on))
	}
	enable(hBtnImg, btnImgEnabled(level))
	enable(hBtnStart, btnStartEnabled(level))
	enable(hBtnDeep, btnDeepEnabled(level))
	// v1.9：v1.2 的三个三档按钮已删除，这里不再需要跟着深度修复一起置灰。

	if hBtnExport == 0 {
		return
	}
	// 导出按钮是"显示/不显示"，不是"可点/不可点"——
	// 平时它根本不存在，避免用户在有救的时候误点
	if btnExportVisible(level) {
		procShowWindow.Call(hBtnExport, SW_SHOW)
	} else {
		procShowWindow.Call(hBtnExport, SW_HIDE)
	}
}

// boolToUintptr 把 Go 布尔转成 Win32 的 BOOL，省得到处写 if…1/0。
func boolToUintptr(b bool) uintptr {
	if b {
		return 1
	}
	return 0
}

// currentFuseState 读一次磁盘病历并算当前状态。
// 导出报告和按钮状态都用它，保证两边永远是同一套判定。
func currentFuseState() (fuseLevel, FixMemory) {
	if targetDrive == "" {
		return fuseClean, FixMemory{}
	}
	mem, err := loadFixMemory(fixMemoryPath())
	if err != nil {
		return fuseClean, FixMemory{}
	}
	return decideFuse(mem, time.Now()), mem
}

// disableWow64Redirection 关闭 WOW64 文件系统重定向。
// 32 位程序在 64 位 Windows 上访问 C:\Windows\System32 会被透明重定向到
// C:\Windows\SysWOW64，导致：① 找不到系统盘（SysWOW64 下没有 config\SYSTEM）
// ② 修复 System32 下的文件会写错到 SysWOW64。故必须在扫描系统盘之前关闭。
// 在 32 位系统或 64 位进程中该调用返回 FALSE，无副作用。
func disableWow64Redirection() {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	proc := kernel32.NewProc("Wow64DisableWow64FsRedirection")
	var oldValue uintptr
	_, _, _ = proc.Call(uintptr(unsafe.Pointer(&oldValue)))
}

func main() {
	runtime.LockOSThread()
	disableWow64Redirection() // 必须在 ScanSystemDrive 之前
	_ = exec.Command("cmd.exe", "/c", "reg", "unload", "HKLM\\SysTemp").Run()

	// v1.14：配置按「程序自己所在目录」找，不看当前工作目录。
	// PE 里从快捷方式、U 盘、资源管理器拖进来启动时工作目录常常是 X:\ 或别处，
	// 老写法 os.ReadFile("config.json") 会直接报「无法读取」，用户只觉得点了没反应。
	configPath := resolveAgainstExeDir(configFilePath)
	data, err := os.ReadFile(configPath)
	if err != nil {
		MessageBox("配置错误",
			fmt.Sprintf("找不到配置文件：\n%s\n\n程序放在哪，config.json 就要放在同一个文件夹里。", configPath), 0x10)
		return
	}
	if err := json.Unmarshal(data, &appConfig); err != nil {
		MessageBox("配置错误", fmt.Sprintf("解析 config.json 失败: %v", err), 0x10)
		return
	}
	// v1.12：缺密钥不再直接退出。窗口照常打开，用户可以点右下角「🔑 密钥」填进去，
	// 保存后立刻生效——PE 里手边没有记事本的时候，退出等于把人堵在门外。
	if strings.TrimSpace(appConfig.APIKey) == "" {
		MessageBox("还差一步",
			"config.json 里还没有 api_key。程序会照常打开，\n请点右下角「🔑 密钥」填进去，保存后立刻生效。", 0x40)
	}
	if appConfig.BaseURL == "" {
		MessageBox("配置错误", "config.json 中缺少 base_url", 0x10)
		return
	}
	if appConfig.Model == "" {
		appConfig.Model = DefaultModel
	}
	// 【v1.2 P0-3 启动自检】发一次 max_tokens=1 的最小请求确认 api_key / base_url / model
	// 三者能配合工作。失败只提示、不退出：PE 里可能是网卡没起来，用户仍可先截图，
	// 等网络就绪后再点"开始诊断"重试。
	if err := ProbeModel(); err != nil {
		MessageBox("模型自检未通过",
			fmt.Sprintf("当前配置：\n  model    = %s\n  base_url = %s\n\n失败原因：\n%v\n"+
				"这不影响程序继续运行。密钥或地址不对，点右下角「🔑 密钥」重填；\n只是网络还没就绪的话，等网络恢复直接点「开始诊断」重试即可。",
				appConfig.Model, appConfig.BaseURL, err), 0x30)
	}

	targetDrive = ScanSystemDrive()
	if targetDrive == "" {
		MessageBox("提示", "未自动识别到系统盘，请确保 PE 正确加载硬盘。诊断时仍可继续。", 0x40)
	}

	hWndMain = createMainWindow()
	if hWndMain == 0 {
		MessageBox("错误", "创建窗口失败", 0x10)
		return
	}
	createControls(hWndMain)
	startupMemoryHook()    // 前置生命周期钩子（需 hEdit 已创建）
	offerHistoricalImage() // v1.2 第 4 步：把上次的截图带回来（需 hEdit 已创建）
	runMessageLoop()
}
