package schema

import "testing"

func TestAppID(t *testing.T) {
	if got, want := AppID("myapp", "myapp"), "can://myapp/myapp"; got != want {
		t.Errorf("AppID = %q, want %q", got, want)
	}
}

func TestDurableIDChain(t *testing.T) {
	// Reproduces the keystone worked example, segment by segment.
	app := AppID("myapp", "myapp")
	mod := ModuleID(app, "src/util.go")
	typ := TypeID(mod, "Hasher")
	call := CallableID(typ, "Hash(string)uint64")

	cases := []struct{ got, want string }{
		{mod, "can://myapp/myapp/go/src/util.go"},
		{typ, "can://myapp/myapp/go/src/util.go/Hasher"},
		{call, "can://myapp/myapp/go/src/util.go/Hasher/Hash(string)uint64"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("id = %q, want %q", c.got, c.want)
		}
	}
}

func TestModuleIDNormalizesPath(t *testing.T) {
	app := AppID("myapp", "myapp")
	// Backslashes become forward slashes; a leading slash is trimmed.
	if got, want := ModuleID(app, "\\pkg\\a.go"), "can://myapp/myapp/go/pkg/a.go"; got != want {
		t.Errorf("ModuleID = %q, want %q", got, want)
	}
	if got, want := ModuleID(app, "/pkg/a.go"), "can://myapp/myapp/go/pkg/a.go"; got != want {
		t.Errorf("ModuleID = %q, want %q", got, want)
	}
}

func TestModuleLevelFunctionParent(t *testing.T) {
	// A module-level function hangs off the module id, not a type.
	mod := ModuleID(AppID("myapp", "myapp"), "src/util.go")
	fn := CallableID(mod, "New64()")
	if want := "can://myapp/myapp/go/src/util.go/New64()"; fn != want {
		t.Errorf("CallableID = %q, want %q", fn, want)
	}
}

func TestOrdinalAndTagIDs(t *testing.T) {
	call := "can://myapp/myapp/go/src/util.go/Hasher/Hash(string)uint64"
	if got, want := OrdinalID(call, 15, 2), call+"@15:2"; got != want {
		t.Errorf("OrdinalID = %q, want %q", got, want)
	}
	if got, want := TagID(call, "entry"), call+"@entry"; got != want {
		t.Errorf("TagID = %q, want %q", got, want)
	}
	if got, want := LocalID(16, 2), "16:2"; got != want {
		t.Errorf("LocalID = %q, want %q", got, want)
	}
}

func TestSpanSlice(t *testing.T) {
	src := "package util\nfunc f() {}\n"
	// bytes [13,25) covers "func f() {}\n"
	s := NewSpan(2, 1, 2, 12, 13, 25)
	if got, want := s.Slice(src), "func f() {}\n"; got != want {
		t.Errorf("Slice = %q, want %q", got, want)
	}
}

func TestSpanSliceOutOfRangeIsEmpty(t *testing.T) {
	src := "abc"
	cases := []Span{
		{Bytes: [2]int{0, 99}}, // to past end
		{Bytes: [2]int{-1, 2}}, // negative from
		{Bytes: [2]int{2, 1}},  // inverted
	}
	for i, s := range cases {
		if got := s.Slice(src); got != "" {
			t.Errorf("case %d: Slice = %q, want empty", i, got)
		}
	}
}

func TestItoa(t *testing.T) {
	cases := map[int]string{0: "0", 7: "7", 42: "42", 1000: "1000", -3: "-3"}
	for in, want := range cases {
		if got := itoa(in); got != want {
			t.Errorf("itoa(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestIDs_AppOutermost(t *testing.T) {
	app := AppID("shop", "shop")
	cases := []struct{ got, want string }{
		{app, "can://shop/shop"},
		{ModuleID(app, "pkg/a.go"), "can://shop/shop/go/pkg/a.go"},
		{ExternalID(app, "database/sql", "DB.Query"), "can://shop/shop/@external/database/sql/DB/Query"},
		{GlobalOrdinal("X/F", "@entry"), "X/F@entry"},
		{GlobalOrdinal("X/F", "12:3"), "X/F@12:3"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("id = %q, want %q", c.got, c.want)
		}
	}
}

func TestCallBodyKeys(t *testing.T) {
	got := CallBodyKeys([][2]int{{5, 2}, {5, 2}, {6, 1}, {5, 2}, {6, 1}})
	want := []string{"5:2", "5:2/2", "6:1", "5:2/3", "6:1/2"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if len(CallBodyKeys(nil)) != 0 {
		t.Fatal("nil input must yield no keys")
	}
}

// TestPackageID (#72): the one place a package id is built. It is the
// version-less purl the sibling analyzers use (pkg:pypi/…, pkg:npm/…).
func TestPackageID(t *testing.T) {
	if got, want := PackageID("golang", "github.com/gorilla/mux"), "pkg:golang/github.com/gorilla/mux"; got != want {
		t.Errorf("PackageID = %q, want %q", got, want)
	}
}
