//go:build windows

package tray

import (
	"context"
	"errors"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/ccblaisdell/modpack-sync/internal/icon"
)

var (
	user32  = windows.NewLazySystemDLL("user32.dll")
	shell32 = windows.NewLazySystemDLL("shell32.dll")

	pRegisterClassEx   = user32.NewProc("RegisterClassExW")
	pCreateWindowEx    = user32.NewProc("CreateWindowExW")
	pDefWindowProc     = user32.NewProc("DefWindowProcW")
	pGetMessage        = user32.NewProc("GetMessageW")
	pTranslateMessage  = user32.NewProc("TranslateMessage")
	pDispatchMessage   = user32.NewProc("DispatchMessageW")
	pPostMessage       = user32.NewProc("PostMessageW")
	pPostQuitMessage   = user32.NewProc("PostQuitMessage")
	pDestroyWindow     = user32.NewProc("DestroyWindow")
	pRegisterWindowMsg = user32.NewProc("RegisterWindowMessageW")
	pCreatePopupMenu   = user32.NewProc("CreatePopupMenu")
	pAppendMenu        = user32.NewProc("AppendMenuW")
	pTrackPopupMenu    = user32.NewProc("TrackPopupMenu")
	pDestroyMenu       = user32.NewProc("DestroyMenu")
	pSetForeground     = user32.NewProc("SetForegroundWindow")
	pGetCursorPos      = user32.NewProc("GetCursorPos")
	pCreateIcon        = user32.NewProc("CreateIcon")
	pDestroyIcon       = user32.NewProc("DestroyIcon")
	pGetSystemMetrics  = user32.NewProc("GetSystemMetrics")
	pShellNotifyIcon   = shell32.NewProc("Shell_NotifyIconW")
)

const (
	wmNull       = 0x0000
	wmDestroy    = 0x0002
	wmClose      = 0x0010
	wmLButtonUp  = 0x0202
	wmRButtonUp  = 0x0205
	wmApp        = 0x8000
	trayCallback = wmApp + 1

	nimAdd    = 0
	nimDelete = 2
	nifMsg    = 0x1
	nifIcon   = 0x2
	nifTip    = 0x4

	mfString    = 0x0
	mfSeparator = 0x800

	tpmRightButton = 0x2
	tpmBottomAlign = 0x20
	tpmReturnCmd   = 0x100

	smCxSmIcon = 49

	idOpen = 1
	idSync = 2
	idQuit = 3
)

type wndClassEx struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     windows.Handle
	HIcon         windows.Handle
	HCursor       windows.Handle
	HbrBackground windows.Handle
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       windows.Handle
}

type msg struct {
	HWnd    windows.HWND
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
}

type point struct{ X, Y int32 }

type notifyIconData struct {
	CbSize           uint32
	HWnd             windows.HWND
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            windows.Handle
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         windows.GUID
	HBalloonIcon     windows.Handle
}

// Run shows the tray icon and blocks until ctx ends, the icon's Quit is chosen, or
// the window loop fails. It needs a desktop session: over SSH it returns an error.
func Run(ctx context.Context, m Menu) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	icon, err := createIcon()
	if err != nil {
		return err
	}
	defer pDestroyIcon.Call(uintptr(icon))

	var hwnd windows.HWND
	nid := notifyIconData{UID: 1, UFlags: nifMsg | nifIcon | nifTip, UCallbackMessage: trayCallback, HIcon: icon}
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	copy(nid.SzTip[:], windows.StringToUTF16("Pack Share"))
	taskbarCreated, _, _ := pRegisterWindowMsg.Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("TaskbarCreated"))))

	call := func(f func()) {
		if f != nil {
			go f()
		}
	}
	add := func() bool {
		nid.HWnd = hwnd
		r, _, _ := pShellNotifyIcon.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
		return r != 0
	}
	showMenu := func() {
		menu, _, _ := pCreatePopupMenu.Call()
		if menu == 0 {
			return
		}
		defer pDestroyMenu.Call(menu)
		appendItem := func(flags, id uintptr, text string) {
			var p uintptr
			if text != "" {
				p = uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(text)))
			}
			pAppendMenu.Call(menu, flags, id, p)
		}
		appendItem(mfString, idOpen, "Open Pack Share")
		appendItem(mfString, idSync, "Sync now")
		appendItem(mfSeparator, 0, "")
		appendItem(mfString, idQuit, "Quit Pack Share")
		var pt point
		pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
		// The menu closes on an outside click only when our window is foreground.
		pSetForeground.Call(uintptr(hwnd))
		cmd, _, _ := pTrackPopupMenu.Call(menu, tpmRightButton|tpmBottomAlign|tpmReturnCmd,
			uintptr(pt.X), uintptr(pt.Y), 0, uintptr(hwnd), 0)
		pPostMessage.Call(uintptr(hwnd), wmNull, 0, 0)
		switch cmd {
		case idOpen:
			call(m.Open)
		case idSync:
			call(m.SyncNow)
		case idQuit:
			call(m.Quit)
		}
	}

	wndProc := windows.NewCallback(func(h, message, wparam, lparam uintptr) uintptr {
		switch {
		case message == trayCallback:
			switch lparam & 0xffff {
			case wmLButtonUp:
				call(m.Open)
			case wmRButtonUp:
				showMenu()
			}
			return 0
		case message == uintptr(taskbarCreated) && taskbarCreated != 0:
			add() // Explorer restarted; put the icon back.
			return 0
		case message == wmClose:
			pDestroyWindow.Call(h)
			return 0
		case message == wmDestroy:
			pShellNotifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
			pPostQuitMessage.Call(0)
			return 0
		}
		r, _, _ := pDefWindowProc.Call(h, message, wparam, lparam)
		return r
	})

	var inst windows.Handle
	_ = windows.GetModuleHandleEx(0, nil, &inst)
	className := windows.StringToUTF16Ptr("PackShareTray")
	wc := wndClassEx{LpfnWndProc: wndProc, HInstance: inst, LpszClassName: className}
	wc.CbSize = uint32(unsafe.Sizeof(wc))
	if r, _, err := pRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return errors.New("registering the tray window class: " + err.Error())
	}
	// A plain hidden window (not message-only) so it receives TaskbarCreated.
	h, _, err := pCreateWindowEx.Call(0, uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("Pack Share"))), 0, 0, 0, 0, 0, 0, 0, uintptr(inst), 0)
	if h == 0 {
		return errors.New("creating the tray window: " + err.Error())
	}
	hwnd = windows.HWND(h)
	if !add() {
		pDestroyWindow.Call(h)
		return errors.New("no notification area to add the icon to (is there a desktop session?)")
	}

	go func() {
		<-ctx.Done()
		pPostMessage.Call(h, wmClose, 0, 0)
	}()

	var mm msg
	for {
		r, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&mm)), 0, 0, 0)
		if int32(r) <= 0 { // 0 is WM_QUIT, -1 is an error
			return nil
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&mm)))
		pDispatchMessage.Call(uintptr(unsafe.Pointer(&mm)))
	}
}

// createIcon builds an HICON from the drawn pixels at the notification area's size.
func createIcon() (windows.Handle, error) {
	want, _, _ := pGetSystemMetrics.Call(smCxSmIcon)
	px, size := icon.BGRA(max(int(want), 16))
	// 1 bit per pixel, each row padded to 16 bits; all zero, so the alpha channel decides the shape.
	andMask := make([]byte, (size+15)/16*2*size)
	h, _, err := pCreateIcon.Call(0, uintptr(size), uintptr(size), 1, 32,
		uintptr(unsafe.Pointer(&andMask[0])), uintptr(unsafe.Pointer(&px[0])))
	if h == 0 {
		return 0, errors.New("creating the tray icon: " + err.Error())
	}
	return windows.Handle(h), nil
}
