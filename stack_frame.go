package salopulse

import (
	"path"
	"reflect"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
)

const (
	maxFrames = 50
	// Read more than is kept: the SDK's own frames are dropped first.
	maxCallers = 128
)

// StackFrame is one line of a stack trace. The JSON keys are the ones the
// Salopulse API and dashboard read (the same names the Ruby SDK sends).
type StackFrame struct {
	Filename    string `json:"file"`
	Lineno      int    `json:"line"`
	Function    string `json:"method"`
	AbsPath     string `json:"abs_path"`
	ContextLine any    `json:"context_line,omitempty"`
	InApp       bool   `json:"in_app"`
	// Package is the module a dependency frame comes from
	// ("github.com/lib/pq@v1.10.9"); empty for application and standard
	// library frames.
	Package string `json:"package,omitempty"`
}

var sdkPackage = reflect.TypeOf(Client{}).PkgPath()

var (
	mainModuleOnce sync.Once
	mainModulePath string
)

// mainModule returns the module path of the running program, when the binary
// carries build information.
func mainModule() string {
	mainModuleOnce.Do(func() {
		if info, ok := debug.ReadBuildInfo(); ok {
			mainModulePath = info.Main.Path
		}
	})
	return mainModulePath
}

// frameClassifier decides which frames belong to the application.
type frameClassifier struct {
	appRoot    string
	mainModule string
	goroot     string
}

func newFrameClassifier(appRoot string) *frameClassifier {
	return &frameClassifier{
		appRoot:    strings.TrimRight(appRoot, "/"),
		mainModule: mainModule(),
		goroot:     strings.TrimRight(runtime.GOROOT(), "/"),
	}
}

// capture returns the stack of the calling goroutine, newest frame first,
// without the SDK's own frames and without the runtime's panic machinery, so
// the first frame is the line of application code that failed.
func (fc *frameClassifier) capture() []StackFrame {
	pcs := make([]uintptr, maxCallers)
	n := runtime.Callers(2, pcs)
	if n == 0 {
		return nil
	}
	frames := runtime.CallersFrames(pcs[:n])
	out := make([]StackFrame, 0, maxFrames)
	leading := true
	for {
		fr, more := frames.Next()
		switch {
		case fr.File == "":
		case isSDKFrame(fr.Function, fr.File):
		case leading && strings.HasPrefix(fr.Function, "runtime."):
			// runtime.gopanic, runtime.panicmem, runtime.sigpanic ...
		default:
			leading = false
			out = append(out, StackFrame{
				Filename: fc.relativeFile(fr.File),
				Lineno:   fr.Line,
				Function: shortFunc(fr.Function),
				AbsPath:  fr.File,
				InApp:    fc.inApp(fr.Function, fr.File),
				Package:  modulePackage(fr.File),
			})
		}
		if !more || len(out) >= maxFrames {
			break
		}
	}
	return out
}

// sdkDir is the directory the SDK's own source files were compiled from, in
// the same form (absolute or -trimpath) the runtime reports for its frames.
var sdkDir = func() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return ""
	}
	return path.Dir(file)
}()

func isSDKFrame(function, file string) bool {
	// The SDK's own tests call the capture functions directly.
	if strings.HasSuffix(file, "_test.go") {
		return false
	}
	if strings.HasPrefix(function, sdkPackage+".") {
		return true
	}
	// When the compiler inlines an SDK function into the application, the
	// closures inside it are named after the application's function
	// ("main.main.Middleware.func1.1"). Their code still lives here.
	return sdkDir != "" && path.Dir(file) == sdkDir
}

func (fc *frameClassifier) inApp(function, file string) bool {
	if modulePackage(file) != "" {
		return false
	}
	if fc.goroot != "" && strings.HasPrefix(file, fc.goroot+"/") {
		return false
	}
	if fc.appRoot != "" {
		return insideRoot(file, fc.appRoot)
	}

	pkg := funcPackage(function)
	if fc.mainModule != "" {
		return pkg == "main" || pkg == fc.mainModule || strings.HasPrefix(pkg, fc.mainModule+"/")
	}
	// No build information (for example "go run file.go"). With -trimpath
	// the standard library shows up as "net/http/server.go"; its import
	// paths never contain a dot in the first element.
	if !strings.HasPrefix(file, "/") && pkg != "main" && !strings.Contains(firstPathElement(pkg), ".") {
		return false
	}
	return true
}

// insideRoot reports whether file lies under root; "/app" must not claim
// "/app-old/x.go".
func insideRoot(file, root string) bool {
	return file == root || strings.HasPrefix(file, root+"/")
}

func (fc *frameClassifier) relativeFile(file string) string {
	if fc.appRoot == "" || !insideRoot(file, fc.appRoot) {
		return file
	}
	return strings.TrimPrefix(strings.TrimPrefix(file, fc.appRoot), "/")
}

// modulePackage extracts "module@version" from the path of a dependency's
// source file, with or without -trimpath:
//
//	/home/u/go/pkg/mod/github.com/lib/pq@v1.10.9/conn.go
//	github.com/lib/pq@v1.10.9/conn.go
func modulePackage(file string) string {
	if i := strings.Index(file, "/pkg/mod/"); i >= 0 {
		file = file[i+len("/pkg/mod/"):]
	} else if strings.HasPrefix(file, "/") {
		return ""
	}
	at := strings.Index(file, "@v")
	if at < 0 {
		return ""
	}
	end := strings.IndexByte(file[at:], '/')
	if end < 0 {
		return ""
	}
	return file[:at+end]
}

// funcPackage returns the import path a function belongs to:
// "net/http.(*ServeMux).ServeHTTP" -> "net/http".
func funcPackage(function string) string {
	slash := strings.LastIndex(function, "/")
	dot := strings.Index(function[slash+1:], ".")
	if dot < 0 {
		return function
	}
	return function[:slash+1+dot]
}

func firstPathElement(pkg string) string {
	if i := strings.Index(pkg, "/"); i >= 0 {
		return pkg[:i]
	}
	return pkg
}

func shortFunc(fn string) string {
	if i := strings.LastIndex(fn, "/"); i >= 0 {
		fn = fn[i+1:]
	}
	return fn
}

// stackTrace renders the frames the way a Ruby backtrace reads
// ("file:line:in 'method'"), newest first. The API groups errors by the first
// line of this text with its line number removed, and it recognizes the
// number only in this shape.
func stackTrace(frames []StackFrame) string {
	var b strings.Builder
	for i, f := range frames {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(f.AbsPath)
		b.WriteByte(':')
		b.WriteString(strconv.Itoa(f.Lineno))
		b.WriteString(":in '")
		b.WriteString(f.Function)
		b.WriteByte('\'')
	}
	return b.String()
}
