package handlers

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// generalCodeIsEnough are the statuses that say all there is to say: a
// refusal with one of them may carry the status's general code.
var generalCodeIsEnough = map[string]bool{"StatusUnauthorized": true, "StatusForbidden": true, "StatusNotFound": true}

// notRefusals are the statuses a route sets that refuse nothing.
var notRefusals = map[string]bool{
	"StatusOK": true, "StatusCreated": true, "StatusAccepted": true, "StatusNoContent": true, "StatusFound": true,
}

// answersItsOwnWay are the functions that refuse without a problem's code,
// each with its reason.
var answersItsOwnWay = map[string]string{
	"ErrorHandler":      "an unexpected failure: 500 internal_error is its code",
	"problemDetail":     "the helper itself",
	"Observe":           "guest apply: the error handler failed too, nothing is left to write",
	"LimitMediaUploads": "the error handler failed too, nothing is left to write",
	"HideFromEdge":      "guest apply: a route hidden behind an empty 404",
	"Unsubscribe":       "one-click unsubscribe: a mail provider reads the status only",
	"Withdraw":          "one-click withdrawal: a mail provider reads the status only",
}

// Every refusal says why. A 400, 409, 413, 422, 429 or 5xx needs a code of
// its own (docs/problem-codes.md), so no route may answer it with problem or
// problemDetail, with an empty code, or with a bare status.
func TestEveryRefusalNamesItsCode(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	files := token.NewFileSet()
	found, used := 0, map[string]bool{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				why := codelessRefusal(call)
				if why == "" {
					return true
				}
				found++
				if answersItsOwnWay[fn.Name.Name] != "" {
					used[fn.Name.Name] = true
					return true
				}
				t.Errorf("%s: %s in %s: give the refusal a code of its own (docs/problem-codes.md)", files.Position(call.Pos()), why, fn.Name.Name)
				return true
			})
		}
	}
	if found == 0 {
		t.Fatal("no call was read: the check sees nothing")
	}
	for name := range answersItsOwnWay {
		if !used[name] {
			t.Errorf("%s no longer refuses without a code: drop it from the list", name)
		}
	}
}

// codelessRefusal says what is wrong with a call that refuses without a code
// of its own, "" for any other call.
func codelessRefusal(call *ast.CallExpr) string {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		switch fn.Name {
		case "problem", "problemDetail":
			if len(call.Args) > 1 && !generalCodeIsEnough[statusName(call.Args[1])] {
				return fn.Name + " with a status that does not say why"
			}
		case "problemCode", "problemDetailCode", "problemWithFields":
			for _, arg := range call.Args {
				if literal, ok := arg.(*ast.BasicLit); ok && literal.Value == `""` {
					return fn.Name + " with an empty code"
				}
			}
		}
	case *ast.SelectorExpr:
		if (fn.Sel.Name == "Status" || fn.Sel.Name == "SendStatus") && len(call.Args) == 1 {
			if name := statusName(call.Args[0]); name != "" && !notRefusals[name] {
				return "a bare " + name
			}
		}
	}
	return ""
}

// statusName is the constant's name in fiber.StatusX, "" for anything else.
func statusName(e ast.Expr) string {
	selector, ok := e.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if pkg, ok := selector.X.(*ast.Ident); !ok || pkg.Name != "fiber" || !strings.HasPrefix(selector.Sel.Name, "Status") {
		return ""
	}
	return selector.Sel.Name
}

// The check itself: what it lets through and what it stops.
func TestCodelessRefusal(t *testing.T) {
	t.Parallel()
	for source, refused := range map[string]bool{
		`problem(c, fiber.StatusBadRequest, "Bad Request")`:                      true,
		`problem(c, fiber.StatusConflict, "Conflict")`:                           true,
		`problem(c, status, "Bad Request")`:                                      true,
		`problemDetail(c, fiber.StatusServiceUnavailable, "x", "y")`:             true,
		`problemCode(c, fiber.StatusBadRequest, "Bad Request", "")`:              true,
		`c.SendStatus(fiber.StatusBadRequest)`:                                   true,
		`c.Status(fiber.StatusConflict).JSON(v)`:                                 false, // the inner call is the one refused
		`c.Status(fiber.StatusConflict)`:                                         true,
		`problem(c, fiber.StatusNotFound, "Not Found")`:                          false,
		`problemCode(c, fiber.StatusBadRequest, "Bad Request", "event_invalid")`: false,
		`problemCode(c, fiber.StatusConflict, "Conflict", eventStatusCode(err))`: false,
		`c.SendStatus(fiber.StatusNoContent)`:                                    false,
		`h.service.Status(receipt)`:                                              false,
	} {
		expr, err := parser.ParseExpr(source)
		if err != nil {
			t.Fatal(err)
		}
		if why := codelessRefusal(expr.(*ast.CallExpr)); (why != "") != refused {
			t.Errorf("%s: %q, want refused %v", source, why, refused)
		}
	}
}
