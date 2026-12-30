//go:build windows

package focus

import (
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

const (
	swRestore  = 9
	flashwAll  = 3
	flashwTmr  = 12
)

var (
	user32                     = syscall.NewLazyDLL("user32.dll")
	kernel32                   = syscall.NewLazyDLL("kernel32.dll")
	procEnumWindows            = user32.NewProc("EnumWindows")
	procIsWindowVisible        = user32.NewProc("IsWindowVisible")
	procGetWindowTextW         = user32.NewProc("GetWindowTextW")
	procGetWindowTextLengthW   = user32.NewProc("GetWindowTextLengthW")
	procIsIconic               = user32.NewProc("IsIconic")
	procShowWindow             = user32.NewProc("ShowWindow")
	procGetForegroundWindow    = user32.NewProc("GetForegroundWindow")
	procGetWindowThreadProcess = user32.NewProc("GetWindowThreadProcessId")
	procAttachThreadInput      = user32.NewProc("AttachThreadInput")
	procSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	procFlashWindowEx          = user32.NewProc("FlashWindowEx")
	procGetCurrentThreadId     = kernel32.NewProc("GetCurrentThreadId")
)

type flashWInfo struct {
	cbSize    uint32
	hwnd      uintptr
	dwFlags   uint32
	uCount    uint32
	dwTimeout uint32
}

var (
	enumMu       sync.Mutex
	enumOnce     sync.Once
	enumCallback uintptr
	enumResults  []WindowInfo
)

func enumWindowsProc(hwnd uintptr, _ uintptr) uintptr {
	vis, _, _ := procIsWindowVisible.Call(hwnd)
	if vis == 0 {
		return 1
	}
	length, _, _ := procGetWindowTextLengthW.Call(hwnd)
	if length == 0 {
		return 1
	}
	buf := make([]uint16, length+1)
	procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(length+1))
	title := strings.TrimSpace(syscall.UTF16ToString(buf))
	if title == "" {
		return 1
	}
	var pid uint32
	procGetWindowThreadProcess.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	enumResults = append(enumResults, WindowInfo{
		Handle: uint64(hwnd),
		PID:    pid,
		Title:  title,
	})
	return 1
}

// ListWindows returns all visible top-level windows with non-empty titles.
// Reuses a single syscall.NewCallback slot to prevent exhausting Go's callback table.
func ListWindows() ([]WindowInfo, error) {
	enumMu.Lock()
	defer enumMu.Unlock()

	enumOnce.Do(func() {
		enumCallback = syscall.NewCallback(enumWindowsProc)
	})

	enumResults = make([]WindowInfo, 0, 32)
	ret, _, err := procEnumWindows.Call(enumCallback, 0)
	if ret == 0 && len(enumResults) == 0 && err != nil && err != syscall.Errno(0) {
		enumResults = nil
		return nil, fmt.Errorf("EnumWindows failed: %w", err)
	}
	out := make([]WindowInfo, len(enumResults))
	copy(out, enumResults)
	enumResults = nil
	return out, nil
}

// FocusWindow locates a visible window by exact PID or case-insensitive title substring
// and brings it to the foreground. If SetForegroundWindow is blocked by Windows focus
// stealing protection, it falls back to FlashWindowEx on the taskbar icon.
func FocusWindow(query string) (Result, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return Result{}, fmt.Errorf("window query is required")
	}
	windows, err := ListWindows()
	if err != nil {
		return Result{}, err
	}

	var matched *WindowInfo
	if pidVal, perr := strconv.ParseUint(q, 10, 32); perr == nil {
		targetPID := uint32(pidVal)
		for i := range windows {
			if windows[i].PID == targetPID {
				matched = &windows[i]
				break
			}
		}
	}
	if matched == nil {
		lowerQ := strings.ToLower(q)
		for i := range windows {
			if strings.Contains(strings.ToLower(windows[i].Title), lowerQ) {
				matched = &windows[i]
				break
			}
		}
	}
	if matched == nil {
		return Result{}, fmt.Errorf("no visible window matching %q", q)
	}

	hwnd := uintptr(matched.Handle)
	iconic, _, _ := procIsIconic.Call(hwnd)
	if iconic != 0 {
		procShowWindow.Call(hwnd, swRestore)
	}

	var setRet uintptr
	func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		fgHwnd, _, _ := procGetForegroundWindow.Call()
		var fgPID uint32
		fgThread, _, _ := procGetWindowThreadProcess.Call(fgHwnd, uintptr(unsafe.Pointer(&fgPID)))
		curThread, _, _ := procGetCurrentThreadId.Call()

		if fgThread != 0 && curThread != 0 && fgThread != curThread {
			if ret, _, _ := procAttachThreadInput.Call(curThread, fgThread, 1); ret != 0 {
				defer procAttachThreadInput.Call(curThread, fgThread, 0)
			}
		}

		setRet, _, _ = procSetForegroundWindow.Call(hwnd)
	}()

	if setRet != 0 {
		return Result{
			Focused: true,
			Window:  *matched,
			Message: fmt.Sprintf("Focused window %q (PID %d)", matched.Title, matched.PID),
		}, nil
	}

	// Fallback: flash taskbar entry so user sees it immediately.
	fi := flashWInfo{
		cbSize:  uint32(unsafe.Sizeof(flashWInfo{})),
		hwnd:    hwnd,
		dwFlags: flashwAll | flashwTmr,
		uCount:  3,
	}
	procFlashWindowEx.Call(uintptr(unsafe.Pointer(&fi)))
	return Result{
		Focused: false,
		Flashed: true,
		Window:  *matched,
		Message: fmt.Sprintf("Windows denied direct focus; flashed window %q (PID %d)", matched.Title, matched.PID),
	}, nil
}
