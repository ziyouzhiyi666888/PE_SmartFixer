package main

// 深度修复的「开工之后」三类小窗口（v1.4）。
//
//	① 进行中窗：独立小窗，非模态，可最小化、可移开，带【中断会话】按钮
//	② 结束窗：模态，用户点了「我知道了」才关
//	③ 失败/超时窗：模态，同上
//
// 窗口骨架沿用 acpui_windows.go / dialog_windows.go 已验证的写法：
// RegisterClass + CreateWindowEx + 自跑 GetMessage 循环。
//
// 与另外两个弹窗的关键差别：进行中窗跑在自己的 goroutine 里，
// 而它的窗口过程是包级变量的 NewCallback——所以这里用独立的消息循环，
// 并且在窗口销毁后必须把 permissionHandles 同款的包级指针置空，
// 否则下一次弹窗会拿到已销毁的句柄。

import (
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"
	"unsafe"
)

const (
	// 进度小窗控件 ID（与主窗口 100~105、合并窗 2001~2010、审批窗 3001~3099 都不冲突）
	IDG_BODY      = 4001
	IDG_BTN_STOP  = 4002
	IDG_BTN_CLOSE = 4003

	// WM_TIMER：定时刷新正文用（值取自 winuser.h）
	WM_TIMER = 0x0113
)

// 进度小窗的布局常量。createProgressControls 与 progressWindowHeight
// 必须共用同一组数字，否则正文和按钮会互相踩（v27 的空白/压边就是这么来的）。
const (
	progressPadTop    = int32(15)  // 正文上边距
	progressPadMid    = int32(15)  // 正文与按钮之间
	progressPadBottom = int32(15)  // 最底下留白
	progressBtnH      = int32(38)  // 按钮高度
	progressLineH     = int32(15)  // 9px 字体每行占约 15 px
	progressHScrollH  = int32(17)  // 横向滚动条高度（挂 WS_HSCROLL 后必须从正文高度里扣）
	progressMaxH      = int32(600) // 窗口高度上限
	progressMinH      = int32(280) // 窗口高度下限
)

// progressWindowHeight 按正文实际行数估算窗口高度，夹在 [280, 600] 之间。
//
// 估算方式刻意粗糙（按字符数折行），因为这里只需要「别留一大片空白」，
// 差一两行无所谓；正文超出部分靠滚动条看。
//
// 字号依赖拿不到，所以给足高度再让控件自己撑满：先按 9px 估一个下限，
// 建窗时再按真实字体量一次（progressMeasureBody），取两者较大值。
func progressWindowHeight(body string) int32 {
	lines := 0
	for _, ln := range strings.Split(body, "\n") {
		// 9px 字体下正文区宽约 595 px，一行约放 60 个汉字
		n := utf8.RuneCountInString(ln)
		if n == 0 {
			lines++
			continue
		}
		lines += (n + 59) / 60
	}
	// body 高度里已经含横向滚动条（progressHScrollH），所以这里也要加回来
	h := progressPadTop + int32(lines)*progressLineH + progressHScrollH +
		progressPadMid + progressBtnH + progressPadBottom
	if h > progressMaxH {
		h = progressMaxH
	}
	if h < progressMinH {
		h = progressMinH
	}
	return h
}

// 定时器相关入口只在本文件用，主程序里没定义
var (
	procSetTimer  = user32.NewProc("SetTimer")
	procKillTimer = user32.NewProc("KillTimer")
)

// progressWindow 是一次进度窗的全部状态。
//
// 因为窗口过程必须是 C 可调用的函数指针（拿不到闭包），
// 状态只能挂在包级变量上。用互斥锁保护，因为：
// 窗口在 UI goroutine 里跑，而 stats 计数在 ACP 读循环 goroutine 里更新。
type progressWindow struct {
	Hwnd      uintptr
	Body      uintptr
	StopBtn   uintptr
	CloseBtn  uintptr
	Modal     bool // true = 必须点按钮才关；false = 非模态，可随时隐藏
	Done      bool
	Stopping  bool          // 用户点了【中断会话】
	OnStop    func()        // 点中断时回调（调用方负责真正 Cancel 会话）
	Snap      func() string // 每次刷新时取最新正文
	lastShown string
	BodyH     int32 // 正文控件高度，建窗时算好，createProgressControls 直接用
}

var (
	progressWinMu   sync.Mutex
	progressWin     *progressWindow
	progressWinOnce sync.Once
)

// progressWindowClass 注册一次即可，用 sync.Once 防止反复 RegisterClass 失败。
func progressWindowClass() *uint16 {
	name := syscall.StringToUTF16Ptr("PESmartFixerProgress")
	procRegisterClass.Call(uintptr(unsafe.Pointer(&struct {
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
		LpfnWndProc:   syscall.NewCallback(progressWindowProc),
		HbrBackground: 0x00000005, // COLOR_WINDOW+1
		LpszClassName: name,
	})))
	return name
}

// ShowProgressWindow 弹出进度小窗，阻塞到窗口关闭为止。
//
// 调用方：① 进行中窗在独立 goroutine 里调用，不阻塞主界面
//
//	② 结束/失败窗在主界面线程上调用（模态，语义上就该占着）
//
// title/体由调用方通过 snap 提供，窗口只负责画与刷新。
func ShowProgressWindow(title string, snap func() string, modal bool, onStop func()) {
	progressWinMu.Lock()
	if progressWin != nil {
		// 已经有进度窗开着（理论上不该发生，防御一下）
		progressWinMu.Unlock()
		return
	}

	win := &progressWindow{Modal: modal, OnStop: onStop, Snap: snap}
	progressWin = win
	progressWinMu.Unlock()

	defer func() {
		progressWinMu.Lock()
		progressWin = nil
		progressWinMu.Unlock()
	}()

	progressWinOnce.Do(func() {})

	className := progressWindowClass()
	hInst, _, _ := procGetModule.Call(0)

	// 窗口高度按正文实际行数定：正文短的时候不该留一大片空白，
	// 但这个窗口每秒刷新，正文会长到十几个工具调用，所以给个上限并可滚动。
	win.lastShown = safeSnap(snap)
	winH := uintptr(progressWindowHeight(win.lastShown))
	hwnd, _, _ := procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(title))),
		WS_POPUP|WS_CAPTION|WS_SYSMENU|WS_VISIBLE,
		220, 120, 640, winH,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return
	}
	win.Hwnd = hwnd
	// 正文高度在建窗时就定死，createProgressControls 直接用它，
	// 免得两处各算一遍（v28 的按钮被裁就是两套算式漂移）。
	win.BodyH = int32(winH) - progressPadTop - progressPadMid -
		progressBtnH - progressPadBottom
	createProgressControls(win)

	procShowWindow.Call(hwnd, SW_SHOW)
	procUpdateWindow.Call(hwnd)

	runProgressMessageLoop(win)
}

// safeSnap 包一层 recover：snap 从别的 goroutine 取状态，
// 万一那边 panic 不能让窗口过程跟着崩。
func safeSnap(snap func() string) string {
	if snap == nil {
		return ""
	}
	var s string
	func() {
		defer func() {
			if r := recover(); r != nil {
				s = "（读取进度时出错，界面已失效，请关闭本窗口）"
			}
		}()
		s = snap()
	}()
	return s
}

// createProgressControls 摆放正文与按钮。
//
// 按钮按 modal 分两种：
//   - 进行中（非模态）：【中断会话】
//   - 结束/失败（模态）：【我知道了】
func createProgressControls(win *progressWindow) {
	h := win.Hwnd

	// 正文高度 = 窗口高 - 上留白 - 正文到按钮的间隔 - 按钮高 - 底部留白。
	// 由 ShowProgressWindow 建窗时算好放进 win.BodyH，这里不再二次推导。
	bodyH := win.BodyH
	if bodyH < 100 {
		bodyH = 100
	}

	body, _, _ := procCreateWindowEx.Call(
		0x00000200, // WS_EX_CLIENTEDGE
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("EDIT"))),
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(win.lastShown))),
		// WS_HSCROLL 不能省：没有横向滚动条时多行 EDIT 会按控件宽度软换行，
		// 进度正文里的【小节】与空行会被折行吃掉，读起来是一整坨（v29 实测）。
		WS_CHILD|WS_VISIBLE|WS_BORDER|WS_VSCROLL|WS_HSCROLL|ES_MULTILINE|ES_AUTOVSCROLL|ES_READONLY,
		20, uintptr(progressPadTop), 595, uintptr(bodyH),
		h, uintptr(IDG_BODY), 0, 0,
	)
	win.Body = body

	// 正文用 9px 小字：默认 10px 系统字体下一行只放得下 40 多个汉字，
	// 正文全挤在一起看着像一坨（v27 实测）。按钮保持 UI 字体。
	if hFont := smallFont(9); hFont != 0 {
		setControlFont(body, hFont)
	}

	btnY := progressPadTop + bodyH + progressPadMid
	if win.Modal {
		win.CloseBtn = createLabelBtn(h, IDG_BTN_CLOSE, "我知道了", 20, btnY, 595, progressBtnH,
			uintptr(BS_DEFPUSHBUTTON|WS_TABSTOP))
	} else {
		win.StopBtn = createLabelBtn(h, IDG_BTN_STOP, "中断会话", 20, btnY, 595, progressBtnH,
			uintptr(BS_PUSHBUTTON|WS_TABSTOP))
	}

	// 建窗时的高度是按行数估的（9px/行），实际字体会差出不少像素，
	// 于是窗口底下留一大片白、按钮浮在中间。这里按真实文字量一次高度，
	// 并把按钮挪到正文正下方（v30 实测：32 行的估算只用了不到一半）。
	//
	// 【重要】正文高度建完就固定，不在定时器里重算：正文每秒都在长，
	// 窗口跟着抖会闪得没法看（v31 试过，作废）。
	win.BodyH = refitProgressBody(win)
}

// refitProgressBody 按正文真实文字量重排正文高度与按钮位置，返回正文高度。
//
// 只做「收缩」不做「撑大」：正文短的时候把底下那片空白收掉；
// 一旦正文长到超过当前高度，就保持不动、交给滚动条（v29 实测：
// 固定 300px 时正文只有十几行，底下空出来一大片）。
func refitProgressBody(win *progressWindow) int32 {
	h := win.Hwnd
	body := win.Body
	if body == 0 {
		return win.BodyH
	}
	// 量文字需要的高度
	need := measureEditHeight(body, 595)
	if need >= win.BodyH-4 {
		return win.BodyH // 装得下（或装不下），都不动
	}
	below := win.StopBtn
	if win.Modal {
		below = win.CloseBtn
	}
	procSetWindowPosProc.Call(body, 0, 20, uintptr(progressPadTop), 595, uintptr(need),
		uintptr(SWP_NOZORDER|SWP_NOACTIVATE))
	btnY := progressPadTop + need + progressPadMid
	if below != 0 {
		procSetWindowPosProc.Call(below, 0, 20, uintptr(btnY), 595, uintptr(progressBtnH),
			uintptr(SWP_NOZORDER|SWP_NOACTIVATE))
	}
	// 窗口高度收到「按钮下沿 + 底部留白」
	var rc RECT
	procGetWindowRectProc.Call(below, uintptr(unsafe.Pointer(&rc)))
	var wr RECT
	procGetWindowRectProc.Call(h, uintptr(unsafe.Pointer(&wr)))
	want := int32(rc.Bottom-wr.Top) + progressPadBottom
	if want < progressMinH {
		want = progressMinH
	}
	if want > progressMaxH {
		want = progressMaxH
	}
	if want != int32(wr.Bottom-wr.Top) {
		// 只改高度：cx 必须显式给窗口宽度 640，传 0 会把窗口压成 0 宽，
		// 界面上表现为进度窗「消失」（v38 实测，与审批窗同一个坑）。
		procSetWindowPosProc.Call(h, 0, 0, 0, 640, uintptr(want),
			uintptr(SWP_NOMOVE|SWP_NOZORDER|SWP_NOACTIVATE))
	}
	return need
}

// runProgressMessageLoop 自己跑消息循环直到窗口关闭。
//
// 定时刷新用 SetTimer：WM_TIMER 每 1 秒来一次，重算正文。
// 不用 ticker + 跨 goroutine SetWindowText，是因为控件的文字更新
// 必须在拥有它的线程上做，否则会有竞态。
func runProgressMessageLoop(win *progressWindow) {
	// 1 秒一次刷新
	procSetTimer.Call(win.Hwnd, 1, 1000, 0)
	defer procKillTimer.Call(win.Hwnd, 1)

	var msg struct {
		Hwnd    uintptr
		Message uint32
		WParam  uintptr
		LParam  uintptr
		Time    uint32
		Pt      struct{ X, Y int32 }
	}
	for !win.Done {
		ret, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if ret == 0 || ret == ^uintptr(0) {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
		runtime.KeepAlive(msg)
	}
}

// progressWindowProc 进度窗窗口过程。
func progressWindowProc(hWnd uintptr, msg uint32, wParam uintptr, lParam uintptr) uintptr {
	progressWinMu.Lock()
	win := progressWin
	progressWinMu.Unlock()
	if win == nil {
		ret, _, _ := procDefWindowProc.Call(hWnd, uintptr(msg), wParam, lParam)
		return ret
	}

	switch msg {
	case WM_TIMER:
		// 只刷新正文，不动按钮状态
		if win.Snap != nil {
			txt := safeSnap(win.Snap)
			if txt != win.lastShown {
				win.lastShown = txt
				procSetWindowText.Call(win.Body, uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(txt))))
			}
		}
		return 0

	case WM_COMMAND:
		ctrlID := int(wParam & 0xFFFF)
		switch ctrlID {
		case IDG_BTN_STOP:
			// 第一次点：进入「正在中断」状态，按钮文案改掉，防止连点
			progressWinMu.Lock()
			already := win.Stopping
			win.Stopping = true
			onStop := win.OnStop
			progressWinMu.Unlock()
			if !already && onStop != nil {
				go onStop()
			}
			if win.StopBtn != 0 {
				procSetWindowText.Call(win.StopBtn,
					uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("正在中断…"))))
				procEnableWindow.Call(win.StopBtn, 0)
			}
			return 0

		case IDG_BTN_CLOSE:
			progressWinMu.Lock()
			win.Done = true
			progressWinMu.Unlock()
			procDestroyWindow.Call(hWnd)
			return 0
		}
		return 0

	case WM_CTLCOLOREDIT, WM_CTLCOLORSTATIC:
		brush, _, _ := procGetStockObject.Call(0) // WHITE_BRUSH
		return brush

	case WM_CLOSE:
		// 模态结果窗：× 等同「我知道了」
		// 非模态进行中窗：× 只隐藏窗口，不中断会话——关窗 ≠ 停止工作，
		// 用户以为关掉就是取消，但它还在后台改注册表，这才是真正危险的事。
		if win.Modal {
			progressWinMu.Lock()
			win.Done = true
			progressWinMu.Unlock()
			procDestroyWindow.Call(hWnd)
		} else {
			procShowWindow.Call(hWnd, SW_HIDE)
			messageBox("深度修复仍在后台进行",
				"会话没有停止，它仍在修改系统。\n\n"+
					"要停止请重新打开本窗口点【中断会话】；\n"+
					"或者等它自然结束，结束时会自动弹结果窗口。", 0x40)
		}
		return 0

	case WM_DESTROY:
		progressWinMu.Lock()
		win.Done = true
		progressWinMu.Unlock()
		return 0
	}
	ret, _, _ := procDefWindowProc.Call(hWnd, uintptr(msg), wParam, lParam)
	return ret
}

// ProgressWindowStopping 报告用户是否已点过【中断会话】。
func ProgressWindowStopping() bool {
	progressWinMu.Lock()
	defer progressWinMu.Unlock()
	if progressWin == nil {
		return false
	}
	return progressWin.Stopping
}

// CloseProgressWindow 由外部（会话真正结束时）关掉进行中窗。
//
// 必须在 UI 线程之外调用的场景下也安全：PostMessage 而不是 DestroyWindow，
// 让窗口在自己的消息循环里正常收尾。
func CloseProgressWindow() {
	progressWinMu.Lock()
	win := progressWin
	progressWinMu.Unlock()
	if win == nil || win.Hwnd == 0 {
		return
	}
	procPostMessage.Call(win.Hwnd, WM_CLOSE, 0, 0)
}
