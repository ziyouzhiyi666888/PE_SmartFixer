package main

// 合并弹窗的窗口过程与控件创建（v1.2 第 5 步）。
//
// 分工：mergedialog.go 是纯逻辑（可单测），本文件只负责把状态画到屏幕上、
// 把点击翻译回逻辑函数。所有 Win32 调用沿用 main.go 里已有的 LazyDLL 写法，
// 不新增任何第三方依赖。

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

// ---------- 额外的 Win32 入口（只在本文件用） ----------
var (
	procShowWindow     = user32.NewProc("ShowWindow")
	procEnableWindow   = user32.NewProc("EnableWindow")
	procUpdateWindow   = user32.NewProc("UpdateWindow")
	procGetScrollInfo  = user32.NewProc("GetScrollInfo")
	procGetScrollRange = user32.NewProc("GetScrollRange")
	procGetScrollPos   = user32.NewProc("GetScrollPos")
	procGetDlgItem     = user32.NewProc("GetDlgItem")
	procGetClassNameW  = user32.NewProc("GetClassNameW")
	procGetWindowTextW = user32.NewProc("GetWindowTextW")
	procSendDlgItem    = user32.NewProc("SendMessageW")
	procSetFocus       = user32.NewProc("SetFocus")
	kernel32Dialog     = syscall.NewLazyDLL("kernel32.dll")
	procGetModule      = kernel32Dialog.NewProc("GetModuleHandleW")
)

const (
	// 对话框样式
	DS_MODALFRAME = 0x00000080
	WS_CAPTION    = 0x00C00000
	WS_SYSMENU    = 0x00080000
	WS_POPUP      = 0x80000000

	// 按钮样式
	BS_PUSHBUTTON      = 0x00000000
	BS_AUTORADIOBUTTON = 0x00000009 // 同一父窗口下自动互斥
	BS_AUTOCHECKBOX    = 0x00000003
	BS_MULTILINE       = 0x00002000

	// 控件通知
	WM_CTLCOLORSTATIC = 0x0138 // 静态文本（单选项、勾选框）绘制前的颜色通知
	EN_VSCROLL        = 0x0602
	BM_CLICK          = 0x00F5
	BN_CLICKED        = 0

	// 滚动条取值
	SB_VERT = 1
	SB_HORZ = 0
	SIF_ALL = 0x17
	// EDIT 控件自己的滚动条方向跟滚动条控件相反：EM_GETSCROLLPOS/EM_SETSCROLLPOS
	// 不区分，但 GetScrollInfo 必须用 SB_HORZ 才能读到多行 EDIT 的纵向位置——
	// 这是 user32 的历史行为，多行 EDIT 的"垂直"滚动条挂在 SB_HORZ 上。
	SIF_POS   = 0x04
	SIF_RANGE = 0x01
	SIF_PAGE  = 0x02

	// 窗口显示
	SW_SHOW   = 5
	SW_HIDE   = 0
	SW_ENABLE = 1

	// 弹窗控件 ID（与主窗口的 100~105 不冲突）
	IDM_AGREE_EDIT   = 2001
	IDM_MODE_RO      = 2002
	IDM_MODE_GUARDED = 2003
	IDM_MODE_FULL    = 2004
	IDM_HISTORY      = 2005
	IDM_AGREE_CHK    = 2006
	IDM_BTN_OK       = 2007
	IDM_BTN_CANCEL   = 2008
	IDM_WARN_LABEL   = 2009
	IDM_FULL_CONSENT = 2010 // v1.3：完全模式的额外红字勾选
)

// SCROLLINFO 与 Win32 结构体逐字段对齐（顺序、宽度都不能动）
type SCROLLINFO struct {
	CbSize    uint32
	FMask     uint32
	NMin      int32
	NMax      int32
	NUPage    uint32
	NPos      int32
	NTrackPos int32
}

// mergeDialogResult 弹窗关闭后回传的决定
type mergeDialogResult struct {
	Mode          string
	UseHistoryImg bool
	OK            bool // false = 取消 / 未同意协议
}

var (
	mergeMu      sync.Mutex
	mergeHandles *mergeDialogHandleSet
)

// mergeDialogHandleSet 保存一次弹窗会话内的所有句柄。
//
// 用包级变量而不是闭包捕获：窗口过程必须是 C 可调用的函数指针，
// NewCallback 只接固定签名的函数，拿不到闭包环境。
// 有互斥锁保护，PE 里同一时刻只会有一次弹窗。
type mergeDialogHandleSet struct {
	Hwnd     uintptr
	Edit     uintptr
	Warn     uintptr
	ChkAgree uintptr
	ChkExtra uintptr // v1.3：完全模式的额外红字勾选（平时禁用置灰）
	BtnOK    uintptr
	ChkHist  uintptr
	ModeBtns map[uintptr]string // 控件 ID → 权限档位
	Layout   mergeDlgLayout     // 创建时算好的纵向布局
	State    mergeDialogState
	Result   mergeDialogResult
	Agreed   bool
	Done     bool
}

// 合并弹窗的布局常量（v1.10）。
//
// v1.9 及以前全部控件尺寸写死、窗口本体却是 620x560 的**外框**尺寸，
// 客户区只有约 604x521。结果：按 y=662 摆放的「同意并启动/取消」两个按钮
// 完全落在窗口外，用户根本点不到，弹窗永远关不掉 —— 实测截图确认。
// 现在改为：先按控件高度算出客户区需要多高，再 AdjustWindowRectEx 反推
// 窗口尺寸，保证所有控件都在可见区域内。
const (
	mergeDlgW       = 620
	mergeDlgPadX    = 20  // 左右内边距
	mergeDlgEditTop = 15  // 协议正文距顶
	mergeDlgEditH   = 300 // 协议正文高度
	mergeDlgEditGap = 15  // 正文与档位区的间距
	mergeDlgModeH   = 22  // 单个档位单选框高度
	mergeDlgModeGap = 2   // 档位之间
	mergeDlgWarnH   = 20  // 警告行
	mergeDlgChkH    = 40  // 勾选框（多行）高度
	mergeDlgChkGap  = 4
	mergeDlgBtnH    = 30
	mergeDlgBottomP = 15 // 按钮行距底
)

// mergeDlgLayout 记录一次布局算出的纵向坐标，创建控件与计算窗口尺寸共用，
// 避免"算窗口大小时用的是另一套常量"这类两边不一致的老问题。
type mergeDlgLayout struct {
	ModesY   int32
	WarnY    int32
	HistY    int32 // -1 表示没有历史截图那一行
	ExtraY   int32
	AgreeY   int32
	BtnY     int32
	ClientH  int32
	HistUsed bool
}

// computeMergeLayout 纯函数：给定是否有历史截图，算出全部纵向坐标。
func computeMergeLayout(hasHist bool) mergeDlgLayout {
	var l mergeDlgLayout
	y := int32(mergeDlgEditTop + mergeDlgEditH + mergeDlgEditGap)

	l.ModesY = y
	y += 3 * (mergeDlgModeH + mergeDlgModeGap)

	l.WarnY = y
	y += mergeDlgWarnH + 6

	if hasHist {
		l.HistUsed = true
		l.HistY = y
		y += mergeDlgModeH + 4
	} else {
		l.HistY = -1
	}

	l.ExtraY = y
	y += mergeDlgChkH + mergeDlgChkGap

	l.AgreeY = y
	y += mergeDlgChkH + mergeDlgChkGap

	l.BtnY = y
	y += mergeDlgBtnH + mergeDlgBottomP

	l.ClientH = y
	return l
}

// ShowMergeDialog 弹出合并弹窗（阻塞直到用户做出选择）。
// 返回的决定由调用方决定怎么用；OK=false 表示不启动。
func ShowMergeDialog() mergeDialogResult {
	mergeMu.Lock()
	defer mergeMu.Unlock()

	state := newMergeDialogState()
	hs := &mergeDialogHandleSet{
		State:    state,
		ModeBtns: map[uintptr]string{},
	}
	mergeHandles = hs
	defer func() { mergeHandles = nil }()

	className := syscall.StringToUTF16Ptr("PESmartFixerMergeDlg")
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
		LpfnWndProc:   syscall.NewCallback(mergeDialogProc),
		HbrBackground: 0x00000005, // COLOR_WINDOW+1
		LpszClassName: className,
	}
	hInst, _, _ := procGetModule.Call(0)
	wc.HInstance = hInst
	procRegisterClass.Call(uintptr(unsafe.Pointer(&wc)))

	// 先算布局，再由客户区反推窗口外框尺寸
	layout := computeMergeLayout(state.HasHistoryImg)
	hs.Layout = layout
	winW, winH := mergeDlgWindowSize(mergeDlgW, layout.ClientH)
	if !mergeDlgSizeSane(uintptr(winW), uintptr(winH)) {
		// 尺寸算错就宁可弹不出来也别弹个半截窗口：内部控件全在窗外等于用户被困住。
		MessageBox("合并弹窗尺寸计算异常，已中止。请反馈该问题。", "内部错误", 0x00000010)
		return mergeDialogResult{}
	}

	title := syscall.StringToUTF16Ptr("⚠️ 使用 AI 智能体前请阅读")
	hwnd, _, _ := procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(title)),
		WS_POPUP|WS_CAPTION|WS_SYSMENU|WS_VISIBLE,
		200, 120, uintptr(winW), uintptr(winH),
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return mergeDialogResult{}
	}
	hs.Hwnd = hwnd
	createMergeDialogControls(hs)
	mergeDialogSyncAgreeState(hs) // 初始：协议没滚完，勾选框禁用

	procShowWindow.Call(hwnd, SW_SHOW)
	procUpdateWindow.Call(hwnd)

	// 自己跑消息循环：模态语义靠"在这里结不了束"实现，不依赖 DialogBox
	var msg struct {
		Hwnd    uintptr
		Message uint32
		WParam  uintptr
		LParam  uintptr
		Time    uint32
		Pt      struct{ X, Y int32 }
	}
	for !hs.Done {
		ret, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if ret == 0 || ret == ^uintptr(0) {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
		runtime.KeepAlive(msg)
	}
	return hs.Result
}

// createMergeDialogControls 按 computeMergeLayout 算出的坐标摆放所有控件。
// 纵向坐标全部来自 layout，保证与窗口尺寸用的是同一套数字。
func createMergeDialogControls(hs *mergeDialogHandleSet) {
	h := hs.Hwnd
	lay := hs.Layout

	editW := int32(mergeDlgW - 2*mergeDlgPadX)
	innerW := int32(mergeDlgW - 2*30)

	// ① 协议正文：多行可滚动 EDIT，只读
	// v1.3：开局无预选档位，先灌一段"请选择档位"的中性说明，
	// 用户点某一档后再整篇换成那一档的正文（见 mergeDialogApplyMode）。
	initialText := agreementTextFor(hs.State.DefaultMode)
	hs.Edit, _, _ = procCreateWindowEx.Call(
		0x00000200, // WS_EX_CLIENTEDGE，让滚动区有立体边框
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("EDIT"))),
		0,
		// ES_MULTILINE 单独用会吞掉回车（正文变成一行），必须配对 ES_WANTRETURN；
		// 加 ES_NOHIDESEL 免得失焦后看不清选中文本。WS_BORDER 与 WS_EX_CLIENTEDGE
		// 同时开会描两道框，只留 CLIENTEDGE。
		WS_CHILD|WS_VISIBLE|WS_VSCROLL|ES_MULTILINE|ES_AUTOVSCROLL|ES_WANTRETURN|ES_NOHIDESEL,
		uintptr(mergeDlgPadX), uintptr(mergeDlgEditTop), uintptr(editW), uintptr(mergeDlgEditH),
		h, uintptr(IDM_AGREE_EDIT), 0, 0,
	)
	procSetWindowText.Call(hs.Edit, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(initialText))))
	setControlFont(hs.Edit, mergedUiFont()) // 协议正文也要用雅黑，否则行高估算对不上

	// ② 权限单选：v1.3 起不预选任何一档，只创建不点
	hs.ModeBtns[IDM_MODE_RO] = ModeReadOnly
	hs.ModeBtns[IDM_MODE_GUARDED] = ModeGuarded
	hs.ModeBtns[IDM_MODE_FULL] = ModeFull
	y := lay.ModesY
	for _, id := range []uintptr{IDM_MODE_RO, IDM_MODE_GUARDED, IDM_MODE_FULL} {
		mode := hs.ModeBtns[id]
		btn, _, _ := procCreateWindowEx.Call(
			0,
			uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("BUTTON"))),
			uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(modeOptionLabel(mode)))),
			WS_CHILD|WS_VISIBLE|BS_AUTORADIOBUTTON,
			30, uintptr(y), uintptr(innerW), uintptr(mergeDlgModeH),
			h, id, 0, 0,
		)
		setControlFont(btn, mergedUiFont())
		if mode == hs.State.DefaultMode {
			procSendMessage.Call(btn, BM_CLICK, 0, 0)
		}
		y += mergeDlgModeH + mergeDlgModeGap
	}

	// ③ 警告行：随档位切换而变化
	hs.Warn = createLabel(h, IDM_WARN_LABEL, mergeDialogWarnText(hs.State.DefaultMode),
		30, lay.WarnY, innerW, mergeDlgWarnH)

	// ④ 历史截图（只有确实存在时才创建）
	if hs.State.HasHistoryImg && lay.HistY >= 0 {
		when := hs.State.HistoryTime
		if when == "" {
			when = "上一轮"
		}
		text := fmt.Sprintf("☐ 沿用上次的截图（%s）：%s", when, hs.State.HistoryPath)
		hs.ChkHist = createLabelBtn(h, IDM_HISTORY, "☐ "+trimCheckboxPrefix(text),
			30, lay.HistY, innerW, mergeDlgModeH, BS_AUTOCHECKBOX)
	}

	// ⑤ 完全模式额外勾选：v1.3 新增。创建但禁用（灰），
	// 只有选中 ⚡ 完全模式 才 EnableWindow 放开。不禁用的话用户能提前勾上，
	// 切档位时会以为"我已经同意过了"，等于绕过了这一步的意义。
	hs.ChkExtra = createLabelBtn(h, IDM_FULL_CONSENT, "☐ "+fullModeConsentText(),
		30, lay.ExtraY, innerW, mergeDlgChkH, BS_AUTOCHECKBOX|BS_MULTILINE)

	// ⑥ 同意勾选框：初始禁用（协议没滚到底）
	hs.ChkAgree = createLabelBtn(h, IDM_AGREE_CHK, "☐ "+agreementConsentText(),
		30, lay.AgreeY, innerW, mergeDlgChkH, BS_AUTOCHECKBOX|BS_MULTILINE)

	// ⑦ 按钮：右对齐，「同意并启动」在右，「取消」再往右
	okW := int32(120)
	cancelW := int32(100)
	hs.BtnOK = createLabelBtn(h, IDM_BTN_OK, "同意并启动",
		int32(mergeDlgW)-mergeDlgPadX-cancelW-10-okW, lay.BtnY, okW, mergeDlgBtnH, BS_PUSHBUTTON)
	createLabelBtn(h, IDM_BTN_CANCEL, "取消",
		int32(mergeDlgW)-mergeDlgPadX-cancelW, lay.BtnY, cancelW, mergeDlgBtnH, BS_PUSHBUTTON)

	// 初始态：无档位 → 红字框禁用
	mergeDialogSyncExtraState(hs)
}

// mergeDlgWindowSize 由客户区尺寸反推窗口外框尺寸。
// 不这么做就会重演 v1.8 的错误：第四个参数传的是外框尺寸，
// 而控件坐标按客户区排，标题栏高度把那点余量全吃掉。
// mergeDlgSizeSane 兜一道：窗口尺寸必须能装下全部控件。
// 探针实测 v1.10 曾把 clientH 与 clientW 两个参数传反，
// AdjustWindowRectEx 照样返回 1，于是窗口变成 577x659 高瘦条、
// 编辑框横向戳出屏幕、「取消」按钮落到窗口外 —— 参数顺序错误完全不报错。
func mergeDlgSizeSane(w, h uintptr) bool {
	return w >= uintptr(mergeDlgW) && h >= 200 && w < 4000 && h < 4000
}

func mergeDlgWindowSize(clientW, clientH int32) (int32, int32) {
	r := struct{ Left, Top, Right, Bottom int32 }{0, 0, clientW, clientH}
	const style = WS_POPUP | WS_CAPTION | WS_SYSMENU // 与 CreateWindowEx 用的完全一致
	if ok, _, _ := procAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(&r)), style, 0, 0); ok != 0 {
		return r.Right - r.Left, r.Bottom - r.Top
	}
	return clientW, clientH + 40 // 兜底：按标题栏约 40px 估
}

func trimCheckboxPrefix(s string) string {
	return strings.TrimPrefix(s, "☐ 沿用上次的截图")
}

func createLabel(parent uintptr, id uintptr, text string, x, y, w, h int32) uintptr {
	hwnd, _, _ := procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("STATIC"))),
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(text))),
		WS_CHILD|WS_VISIBLE|0x00000200, // SS_LEFT
		uintptr(x), uintptr(y), uintptr(w), uintptr(h),
		parent, id, 0, 0,
	)
	setControlFont(hwnd, mergedUiFont()) // v1.9：否则 emoji 与中文都用 System 字体渲染
	return hwnd
}

func createLabelBtn(parent uintptr, id uintptr, text string, x, y, w, h int32, style uintptr) uintptr {
	hwnd, _, _ := procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("BUTTON"))),
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(text))),
		WS_CHILD|WS_VISIBLE|style,
		uintptr(x), uintptr(y), uintptr(w), uintptr(h),
		parent, id, 0, 0,
	)
	setControlFont(hwnd, mergedUiFont()) // v1.9：emoji 兜底
	return hwnd
}

// mergedUiFont 返回弹窗要用的字体。复用主窗口创建的那一个，
// 万一主窗口还没建（或创建失败）就现造一个。
func mergedUiFont() uintptr {
	if gUiFont != 0 {
		return gUiFont
	}
	gUiFont = uiFont()
	return gUiFont
}

// mergeDialogSyncAgreeState 根据"协议是否滚到底"启用/禁用同意勾选框
func mergeDialogSyncAgreeState(hs *mergeDialogHandleSet) {
	if hs.ChkAgree == 0 {
		return
	}
	procEnableWindow.Call(hs.ChkAgree, boolToFlag(hs.Agreed))
}

// mergeDialogSyncExtraState 根据当前档位启用/禁用"完全模式"的红字勾选。
//
// 只在 requireExtraConsent 为真的档位放开。一旦脱离完全模式，
// 连"已勾选"状态也一并清掉——留着的话下次再选完全模式会显示成已勾，
// 用户可能直接点确定，等于没看。
func mergeDialogSyncExtraState(hs *mergeDialogHandleSet) {
	if hs.ChkExtra == 0 {
		return
	}
	mode := mergeDialogSelectedMode(hs)
	allow := requireExtraConsent(mode)
	if !allow && mergeDialogChecked(hs, hs.ChkExtra) {
		// 主动取消勾选：BM_SETCHECK(0) = BST_UNCHECKED
		procSendMessage.Call(hs.ChkExtra, 0x00F1 /* BM_SETCHECK */, 0, 0)
	}
	procEnableWindow.Call(hs.ChkExtra, boolToFlag(allow))
}

// mergeDialogApplyMode 档位切换时刷新整个弹窗的档位相关内容。
//
// 三件事必须一起做，少一件都会出问题：
//  1. 换协议正文——第六章按档位不同，他刚读的不是现在这份
//  2. 滚动条归零 + 重新判定是否可勾选——必须对新的这份重读到底
//  3. 红字勾选随档位放开/收起
func mergeDialogApplyMode(hs *mergeDialogHandleSet, mode string) {
	if hs.Edit != 0 {
		procSetWindowText.Call(hs.Edit, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(agreementTextFor(mode)))))
		// EM_SETSEL(0,0) 把光标/滚动位置送回顶部
		procSendMessage.Call(hs.Edit, 0x00B1 /* EM_SETSEL */, 0, 0)
	}
	// 换正文后必须重算：内容长度变了，"到底了没有"必须重新判断
	hs.Agreed = mergeDialogEditAtBottom(hs)
	mergeDialogSyncAgreeState(hs)

	if hs.Warn != 0 {
		procSetWindowText.Call(hs.Warn, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(mergeDialogWarnText(mode)))))
	}
	mergeDialogSyncExtraState(hs)
}

func boolToFlag(b bool) uintptr {
	if b {
		return 1
	}
	return 0
}

// mergeDialogEditAtBottom 读取协议框的滚动位置，判断是否到底。
//
// 这里踩过两个坑，修之前协议可以不读就同意：
//  1. 方向：多行 EDIT 的纵向滚动条要用 SB_HORZ 问，传 SB_VERT 拿到的是
//     page=0、pos 恒定 0 的假数据（user32 的遗留行为）。
//  2. 到底判据：GetScrollInfo 的 NMax 是"最大滚动范围"，到底时
//     NPos == NMax - NPage，永远取不到 NMax。所以必须减掉一页。
func mergeDialogEditAtBottom(hs *mergeDialogHandleSet) bool {
	if hs.Edit == 0 {
		return true
	}
	var si SCROLLINFO
	si.CbSize = uint32(unsafe.Sizeof(si))
	si.FMask = SIF_ALL
	if ok, _, _ := procGetScrollInfo.Call(hs.Edit, SB_HORZ, uintptr(unsafe.Pointer(&si))); ok == 0 {
		return true // 没有滚动条 = 内容不足一屏
	}
	if si.NUPage == 0 {
		// 没有分页信息说明控件没有纵向滚动，已经能看全
		return true
	}
	// 到底时滚到最顶：NPos == NMax - NPage
	return si.NPos >= si.NMax-int32(si.NUPage)-1
}

// selectedMode 从控件的勾选状态里读出用户选的档位。
// 无预选时返回空串（v1.3），调用方用 isValidMode 拦截，不再兜底成只读。
func mergeDialogSelectedMode(hs *mergeDialogHandleSet) string {
	// map 迭代顺序随机：必须先按固定顺序查三档，否则「选中态」读出来的
	// 结果同样随机（曾导致明明选了受限模式却报"尚未选择档位"）。
	// 注意：这里必须用 GetDlgItem 拿到真实子控件句柄再 SendMessage，
	// 不能像早先那样把「ID」当 SendMessageW 的第一个参数传 —— 那样等于向
	// 一个不存在的窗口发消息，返回值是垃圾，BM_GETCHECK 永远读不到勾选态。
	for _, id := range []uintptr{IDM_MODE_RO, IDM_MODE_GUARDED, IDM_MODE_FULL} {
		mode, ok := hs.ModeBtns[id]
		if !ok {
			continue
		}
		ctrl, _, _ := procGetDlgItem.Call(hs.Hwnd, id)
		if ctrl == 0 {
			continue
		}
		state, _, _ := procSendMessage.Call(ctrl, 0x00F0 /* BM_GETCHECK */, 0, 0)
		if state == 1 {
			return mode
		}
	}
	return hs.State.DefaultMode
}

func mergeDialogChecked(hs *mergeDialogHandleSet, ctrl uintptr) bool {
	if ctrl == 0 {
		return false
	}
	state, _, _ := procSendMessage.Call(ctrl, 0x00F0 /* BM_GETCHECK */, 0, 0)
	return state == 1
}

// mergeDialogProc 弹窗窗口过程
func mergeDialogProc(hWnd uintptr, msg uint32, wParam uintptr, lParam uintptr) uintptr {
	hs := mergeHandles
	if hs == nil {
		ret, _, _ := procDefWindowProc.Call(hWnd, uintptr(msg), wParam, lParam)
		return ret
	}

	switch msg {
	case WM_COMMAND:
		low := wParam & 0xFFFF
		// 档位/勾选框的 BN_CLICKED 来自子控件，hwnd 参数是子控件句柄，
		checked := func(h uintptr) bool {
			if h == 0 {
				return false
			}
			st, _, _ := procSendMessage.Call(h, 0x00F0, 0, 0)
			return st == 1 // BST_CHECKED
		}
		checkedItem := func(id uintptr) bool {
			c, _, _ := procGetDlgItem.Call(hWnd, id)
			if c == 0 {
				return false
			}
			st, _, _ := procSendMessage.Call(c, 0x00F0, 0, 0)
			return st == 1
		}
		switch low {
		case IDM_AGREE_EDIT:
			// 协议被滚动：更新「是否可勾选」
			wasAgreed := hs.Agreed
			hs.Agreed = mergeDialogEditAtBottom(hs)
			if wasAgreed != hs.Agreed {
				mergeDialogSyncAgreeState(hs)
			}
			return 0
		case IDM_MODE_RO, IDM_MODE_GUARDED, IDM_MODE_FULL:
			// 档位切换：换正文 + 滚动归零 + 重判可勾选 + 红字框显隐，一次做完
			if m, ok := hs.ModeBtns[low]; ok {
				mergeDialogApplyMode(hs, m)
			}
			// 单选的勾选点要显式落到被点的这一档：探针或键盘发来的
			// WM_COMMAND 不会经过按钮的鼠标点击路径，user32 不会自动
			// 取消同组其他按钮。这里自己保证"组内只有一档被选"。
			for id := range hs.ModeBtns {
				c, _, _ := procGetDlgItem.Call(hWnd, id)
				if c == 0 {
					continue
				}
				procSendMessage.Call(c, 0x00F1 /* BM_SETCHECK */, map[bool]uintptr{true: 1, false: 0}[id == low], 0)
			}
			return 0
		case IDM_FULL_CONSENT:
			// 只是勾选变化，不需要额外处理
			return 0
		case IDM_BTN_CANCEL:
			hs.Result = mergeDialogResult{OK: false}
			hs.Done = true
			procDestroyWindow.Call(hWnd)
			return 0
		case IDM_BTN_OK:
			agreed := checked(hs.ChkAgree) || checkedItem(IDM_AGREE_CHK)
			mode := mergeDialogSelectedMode(hs)
			extra := checked(hs.ChkExtra) || checkedItem(IDM_FULL_CONSENT)
			final, ok := mergeResultOK(agreed, mode, extra)
			if !ok {
				// 未满足条件：明确告诉用户还差什么，不静默失败。
				// 三种情况文案必须不同，否则用户不知道该做什么。
				switch {
				case !isValidMode(mode):
					messageBox("尚未选择档位", "请先在上方选择一档权限档位（👁 / ✋ / ⚡）。不选择无法启动。", 0x30)
				case !agreed:
					messageBox("尚未同意", "请先把协议正文滚动到底部，然后勾选"+agreementConsentText()+"。", 0x30)
				default:
					messageBox("尚未确认风险", "完全模式需要额外确认。请勾选"+fullModeConsentText(), 0x30)
				}
				return 0
			}
			hs.Result = mergeDialogResult{
				Mode:          final,
				UseHistoryImg: mergeDialogChecked(hs, hs.ChkHist),
				// 上面两项都用「句柄 + 控件 ID」双读，见下方说明。
				OK: true,
			}
			hs.Done = true
			procDestroyWindow.Call(hWnd)
			return 0
		}
		return 0

	// 协议框滚动时 EN_VSCROLL/EN_HSCROLL 是以**通知消息**形式发给父窗口的，
	// 不是 WM_COMMAND —— 只处理 WM_COMMAND 的话，"滚到底自动放开同意勾选"
	// 永远不会触发，用户会以为勾选框坏了。
	case WM_VSCROLL, WM_HSCROLL:
		wasAgreed := hs.Agreed
		hs.Agreed = mergeDialogEditAtBottom(hs)
		if wasAgreed != hs.Agreed {
			mergeDialogSyncAgreeState(hs)
		}
		return 0

	case WM_CTLCOLOREDIT, WM_CTLCOLORSTATIC:
		// ��态文本用系统背景色，避免白底黑边
		brush, _, _ := procGetStockObject.Call(0) // WHITE_BRUSH
		return brush

	case WM_DESTROY:
		hs.Done = true
		return 0
	}
	ret, _, _ := procDefWindowProc.Call(hWnd, uintptr(msg), wParam, lParam)
	return ret
}
