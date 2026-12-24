package mail_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/consent"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// templateKey is SkyNotify's rule for a Notification type and a template key
// (its pkg/validator and the check constraints of both tables): it refuses
// any other.
var templateKey = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,62}[a-z0-9]$`)

var (
	// dotted is what every key looks like, a refused one too.
	dotted = regexp.MustCompile(`^[a-zA-Z][\w-]*(\.[a-zA-Z][\w-]*)+$`)
	// named are the constants and maps outside this package that hold one.
	named = regexp.MustCompile(`([a-z]Type|TemplateKey|Templates?)$`)
	// answer are the codes SkyNotify answers with, which this package reads.
	answer = regexp.MustCompile(`^(notification|mail_task)\.`)
)

// SkyNotify takes every key core sends. The keys are read from the code: every
// one written in this package, and elsewhere the constants and maps named as
// one, so a new key needs no line here.
func TestSkyNotifyTakesEveryKey(t *testing.T) {
	t.Parallel()
	keys := map[string]string{}
	files := token.NewFileSet()
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			collect := func(node ast.Node) {
				ast.Inspect(node, func(n ast.Node) bool {
					if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if value, err := strconv.Unquote(lit.Value); err == nil && dotted.MatchString(value) && !answer.MatchString(value) {
							keys[value] = files.Position(lit.Pos()).String()
						}
					}
					return true
				})
			}
			if filepath.Base(filepath.Dir(path)) == "mail" {
				for _, decl := range file.Decls {
					if g, ok := decl.(*ast.GenDecl); !ok || g.Tok != token.IMPORT {
						collect(decl)
					}
				}
				return nil
			}
			ast.Inspect(file, func(n ast.Node) bool {
				if spec, ok := n.(*ast.ValueSpec); ok && len(spec.Names) == 1 && named.MatchString(spec.Names[0].Name) {
					for _, value := range spec.Values {
						collect(value)
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// One of each place: the reading finds them.
	for _, key := range []string{mail.TeamTaskDueSoonType, mail.DefaultWelcomeTemplateKey, consent.DefaultConfirmTemplateKey, news.NoticeTemplates[news.NoticeDecided]} {
		if keys[key] == "" {
			t.Errorf("%q is not found in the code", key)
		}
	}
	for key, at := range keys {
		if !templateKey.MatchString(key) {
			t.Errorf("%s: SkyNotify refuses %q", at, key)
		}
	}
}
