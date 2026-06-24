package salopulse

import (
	"runtime"
	"strings"
)

const maxFrames = 50

// StackFrame mirrors the contract's stack_frames[] entry shape.
type StackFrame struct {
	Filename    string `json:"filename"`
	Lineno      int    `json:"lineno"`
	Function    string `json:"function"`
	AbsPath     string `json:"abs_path"`
	ContextLine any    `json:"context_line"`
	InApp       bool   `json:"in_app"`
}

// frameMarkers identify framework/runtime files that are not in-app. Mirrors
// the spirit of StackFrameBuilder::FRAMEWORK_MARKERS for Go.
var frameMarkers = []string{"/go/pkg/mod/", "/usr/local/go/", "runtime/"}

// captureStackFrames walks the call stack starting above skip frames and builds
// contract-shaped frames. appRoot, when set, marks frames under it as in-app.
func captureStackFrames(skip int, appRoot string) []StackFrame {
	pcs := make([]uintptr, maxFrames)
	n := runtime.Callers(skip, pcs)
	if n == 0 {
		return nil
	}
	frames := runtime.CallersFrames(pcs[:n])
	out := make([]StackFrame, 0, n)
	for {
		fr, more := frames.Next()
		if fr.File != "" {
			out = append(out, StackFrame{
				Filename:    relativeFile(fr.File, appRoot),
				Lineno:      fr.Line,
				Function:    shortFunc(fr.Function),
				AbsPath:     fr.File,
				ContextLine: nil,
				InApp:       inApp(fr.File, appRoot),
			})
		}
		if !more {
			break
		}
	}
	return out
}

func inApp(file, appRoot string) bool {
	for _, m := range frameMarkers {
		if strings.Contains(file, m) {
			return false
		}
	}
	if appRoot == "" {
		return true
	}
	return strings.HasPrefix(file, appRoot)
}

func relativeFile(file, appRoot string) string {
	if appRoot == "" {
		return file
	}
	if strings.HasPrefix(file, appRoot) {
		return strings.TrimPrefix(strings.TrimPrefix(file, appRoot), "/")
	}
	return file
}

// shortFunc trims the package path from a fully-qualified function name.
func shortFunc(fn string) string {
	if i := strings.LastIndex(fn, "/"); i >= 0 {
		fn = fn[i+1:]
	}
	return fn
}

// stackTrace renders frames into a newline-joined string (contract stack_trace).
func stackTrace(frames []StackFrame) string {
	var b strings.Builder
	for i, f := range frames {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(f.AbsPath)
		b.WriteByte(':')
		b.WriteString(itoa(f.Lineno))
		b.WriteString(" in ")
		b.WriteString(f.Function)
	}
	return b.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
