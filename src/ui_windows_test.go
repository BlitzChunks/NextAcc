package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestUISourcesRemainUTF8WithoutMojibake(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		b, err := os.ReadFile(file)
		if err != nil || !utf8.Valid(b) {
			t.Fatal("Invalid UTF-8", file, err)
		}
		for _, bad := range []string{"\u00c3", "\u00c2", "\u00c4", "\u00c5", "\ufffd", "\u00e2\u20ac"} {
			if strings.Contains(string(b), bad) {
				t.Fatal("Mojibake detected", file)
			}
		}
	}
	text, _ := os.ReadFile("main_windows.go")
	for _, want := range []string{"Güncelleme moduna geç", "Orijinal moda dön", "Anonim Veri Gönder"} {
		if !strings.Contains(string(text), want) {
			t.Fatal("Missing Unicode UI label", want)
		}
	}
}
func TestNoStartupSharing(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "main_windows.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if fn.Name.Name != "runUI" && fn.Name.Name != "main" {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "startShare" {
					t.Fatal("Startup initiates sharing")
				}
			}
			return true
		})
	}
}
func TestExecutableResourcesProvideLargeAndSmallIcons(t *testing.T) {
	large, small := loadAppIcons()
	if large == 0 || small == 0 {
		t.Fatal("Executable icon resources missing")
	}
	user.NewProc("DestroyIcon").Call(large)
	user.NewProc("DestroyIcon").Call(small)
}

func TestAllPanelActionsAreLockedInEitherTransition(t *testing.T) {
	for _, mode := range []string{"original", "update", "restoring", "entering"} {
		a, b, c := controlAvailability(mode, true, true, false)
		if a || b || c {
			t.Fatal("Transition leaves active action", mode)
		}
	}
	for _, message := range []uint32{0x10, 0x111, 0x112, 0xA1, 0xA3} {
		if !interactionBlocked(true, message) || interactionBlocked(false, message) {
			t.Fatal("Incorrect input lock", message)
		}
	}
	for _, message := range []uint32{wmWork, 0xF, 0x113} {
		if interactionBlocked(true, message) {
			t.Fatal("Blocked progress/painting while busy")
		}
	}
}
func TestToggleHasCircularThumbAndMovesLeftToRight(t *testing.T) {
	r := rect{0, 0, 360, 48}
	track, left := toggleRects(r, 0)
	_, right := toggleRects(r, 1)
	if left.Right-left.Left != left.Bottom-left.Top || right.Right-right.Left != right.Bottom-right.Top {
		t.Fatal("Toggle thumb is not circular")
	}
	if right.Left <= left.Left || left.Left <= track.Left || right.Right >= track.Right {
		t.Fatal("Invalid toggle geometry")
	}
}
