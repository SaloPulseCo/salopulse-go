package salopulse

import "testing"

func TestModulePackage(t *testing.T) {
	cases := map[string]string{
		"/home/u/go/pkg/mod/github.com/lib/pq@v1.10.9/conn.go": "github.com/lib/pq@v1.10.9",
		"github.com/lib/pq@v1.10.9/conn.go":                    "github.com/lib/pq@v1.10.9",
		"/srv/app/internal/store/orders.go":                    "",
		"example.com/app/main.go":                              "",
		"net/http/server.go":                                   "",
	}
	for file, want := range cases {
		if got := modulePackage(file); got != want {
			t.Errorf("modulePackage(%q) = %q, want %q", file, got, want)
		}
	}
}

func TestFuncPackage(t *testing.T) {
	cases := map[string]string{
		"net/http.(*ServeMux).ServeHTTP":         "net/http",
		"main.main":                              "main",
		"github.com/lib/pq.(*conn).Exec":         "github.com/lib/pq",
		"example.com/app/store.Load.func1":       "example.com/app/store",
		"runtime.gopanic":                        "runtime",
		"github.com/acme/shop/internal/db.Query": "github.com/acme/shop/internal/db",
	}
	for fn, want := range cases {
		if got := funcPackage(fn); got != want {
			t.Errorf("funcPackage(%q) = %q, want %q", fn, got, want)
		}
	}
}

func TestInAppClassification(t *testing.T) {
	type frame struct {
		function, file string
		want           bool
	}

	withModule := &frameClassifier{mainModule: "example.com/shop", goroot: "/usr/local/go"}
	for _, f := range []frame{
		{"main.main", "/src/shop/main.go", true},
		{"example.com/shop/internal/store.Load", "/src/shop/internal/store/load.go", true},
		{"example.com/shop/internal/store.Load", "example.com/shop/internal/store/load.go", true}, // -trimpath
		{"example.com/shopping/x.Y", "/src/shopping/x/y.go", false},
		{"net/http.(*ServeMux).ServeHTTP", "/usr/local/go/src/net/http/server.go", false},
		{"net/http.(*ServeMux).ServeHTTP", "net/http/server.go", false}, // -trimpath
		{"github.com/lib/pq.(*conn).Exec", "/go/pkg/mod/github.com/lib/pq@v1.10.9/conn.go", false},
		{"github.com/lib/pq.(*conn).Exec", "github.com/lib/pq@v1.10.9/conn.go", false},
	} {
		if got := withModule.inApp(f.function, f.file); got != f.want {
			t.Errorf("module known: inApp(%q, %q) = %v, want %v", f.function, f.file, got, f.want)
		}
	}

	withRoot := &frameClassifier{appRoot: "/srv/app", mainModule: "example.com/shop", goroot: "/usr/local/go"}
	for _, f := range []frame{
		{"example.com/shop/store.Load", "/srv/app/store/load.go", true},
		{"example.com/other.Do", "/srv/app-old/other/do.go", false},
		{"example.com/shop/store.Load", "/somewhere/else/load.go", false},
	} {
		if got := withRoot.inApp(f.function, f.file); got != f.want {
			t.Errorf("AppRoot set: inApp(%q, %q) = %v, want %v", f.function, f.file, got, f.want)
		}
	}
	if got := withRoot.relativeFile("/srv/app/store/load.go"); got != "store/load.go" {
		t.Errorf("relativeFile = %q", got)
	}
	if got := withRoot.relativeFile("/srv/app-old/x.go"); got != "/srv/app-old/x.go" {
		t.Errorf("relativeFile outside root = %q", got)
	}

	unknown := &frameClassifier{goroot: "/usr/local/go"}
	for _, f := range []frame{
		{"main.handler", "/tmp/x/main.go", true},
		{"net/http.HandlerFunc.ServeHTTP", "net/http/server.go", false},
		{"net/http.HandlerFunc.ServeHTTP", "/usr/local/go/src/net/http/server.go", false},
		{"example.com/shop/store.Load", "/src/shop/store/load.go", true},
	} {
		if got := unknown.inApp(f.function, f.file); got != f.want {
			t.Errorf("no build info: inApp(%q, %q) = %v, want %v", f.function, f.file, got, f.want)
		}
	}
}
