package review

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
)

func TestCodeNames(t *testing.T) {
	for _, c := range []struct {
		body string
		want []string
	}{
		{"Names are encrypted; decrypt them with `NameCrypt::openText()` first.", []string{"openText", "NameCrypt"}},
		{"Call `$this->repo->findActive($id)` and set `is_active`.", []string{"findActive", "is_active"}},
		{"NameCrypt::openText() and loadAll() do this in JavaScript and PostgreSQL.", []string{"openText", "loadAll", "NameCrypt"}},
		{"See `app/Models/NameCrypt.php`, `old-bundle.js` and `/api/userNames`.", nil},
		{"Migration `2026_01_02_000003_add_role_column` runs too late.", nil}, // a file's name
		{"It answers `Something unexpected happened` when `id` is empty.", nil},
	} {
		if got := codeNames(Finding{Title: "T", Body: c.body}); !slices.Equal(got, c.want) {
			t.Errorf("%s\n got %q\nwant %q", c.body, got, c.want)
		}
	}
}

// The verifier is told which names a finding uses that no code has.
func TestUnknownNamesForTheVerifier(t *testing.T) {
	search := MapSearch{"lib/crypt.php": []byte("function sealPhone() {}\n"), "a.php": []byte("x\nloadNames();\ny\n")}
	comment := `{"path":"a.php","start_line":2,"end_line":2,"severity":"major","category":"bug","title":"Decrypt the names","body":"` +
		"`loadNames()` returns names that are stored encrypted, as `sealPhone()` does for phones. Use `NameCrypt::openText()`." + `","confidence":0.9}`
	for _, layout := range []string{"shared", "per_step"} {
		t.Run(layout, func(t *testing.T) {
			fake := &scripted{review: func(llm.Request) (string, error) { return `{"files":[],"comments":[` + comment + `]}`, nil }}
			lim := limits()
			lim.PromptLayout = layout
			in := Input{Files: []diff.File{mod(t, "a.php", "@@ -1,2 +1,3 @@\n x\n+loadNames();\n y")}, Repo: defaults(), Search: search}
			if _, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet, FindingsOnly: true}).Run(context.Background(), in); err != nil {
				t.Fatal(err)
			}
			prompt := ""
			for _, r := range fake.requests {
				if r.Schema == verifySchema {
					prompt = r.Messages[len(r.Messages)-1].Content
				}
			}
			if !strings.Contains(prompt, "\n- finding 1: openText, NameCrypt\n</unknown_names>") {
				t.Errorf("only the names no code has:\n%s", prompt)
			}
		})
	}
}

type failingSearch struct{ MapSearch }

func (failingSearch) Grep(context.Context, string, int) ([]Match, bool, error) {
	return nil, false, errors.New("no git")
}

func TestUnknownNamesNeedASearch(t *testing.T) {
	fs := []Finding{{Path: "a.php", Title: "T", Body: "Use `NameCrypt::openText()`."}}
	for _, s := range []CodeSearch{nil, failingSearch{}} {
		if got := unknownNamesBlock(context.Background(), Input{Search: s}, fs); got != "" {
			t.Errorf("without a search nothing is known: %s", got)
		}
	}
	// A name the change itself has is known, also one it removes.
	in := Input{Search: MapSearch{}, Files: []diff.File{mod(t, "b.php", "@@ -1,2 +1,2 @@\n-NameCrypt::openText();\n+y\n z")}}
	if got := unknownNamesBlock(context.Background(), in, fs); got != "" {
		t.Errorf("named in the diff: %s", got)
	}
}
