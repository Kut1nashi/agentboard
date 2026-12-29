//go:build !windows

package focus

import "fmt"

// ListWindows is not supported on non-Windows platforms in this zero-dependency build.
func ListWindows() ([]WindowInfo, error) {
	return nil, fmt.Errorf("native window focus is only supported on Windows in this build")
}

// FocusWindow returns a clear compatibility message on non-Windows platforms.
func FocusWindow(query string) (Result, error) {
	return Result{}, fmt.Errorf("native window focus for %q is only implemented on Windows; on Unix use your terminal multiplexer or window manager", query)
}
