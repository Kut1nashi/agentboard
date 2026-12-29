package focus

// WindowInfo describes a visible top-level window.
type WindowInfo struct {
	Handle uint64 `json:"handle"`
	PID    uint32 `json:"pid"`
	Title  string `json:"title"`
}

// Result reports the outcome of a FocusWindow attempt.
type Result struct {
	Focused bool       `json:"focused"`
	Flashed bool       `json:"flashed"`
	Window  WindowInfo `json:"window"`
	Message string     `json:"message"`
}
