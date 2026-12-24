package review

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
)

const roleClass = `<?php
class Role {
    // Editors; shown as "Senior reviewer" since 2024.
    const EDITOR = 4;
    const AUTHOR = 5;
    const VIEWER = 6;

    public static function labels() {
        return [
            self::EDITOR => 'Senior reviewer',
            self::AUTHOR => 'Writer',
        ];
    }
    const REPORT_TYPES = [
        self::AUTHOR,
        self::VIEWER,
    ];
}
`

func TestConstantDefinitions(t *testing.T) {
	routes := "<?php\nRoute::group(['middleware' => 'role:' . Role::EDITOR], $x);\n"
	report := "<?php\nforeach (Role::REPORT_TYPES as $type) {\n    $rows[] = name($type);\n}\n"
	finding := func(path, title, body string) string {
		return fmt.Sprintf(`{"path":%q,"start_line":2,"end_line":2,"severity":"major","category":"security","title":%q,"body":%q,"confidence":0.9}`, path, title, body)
	}
	locked := finding("routes.php", "Senior reviewers are locked out", "The migration names the senior reviewer, but the group only lets `Role::EDITOR` in.")
	many := MapSearch{}
	for i := range grepLimit + 1 {
		many[fmt.Sprintf("f%03d.php", i)] = []byte("<?php\n$x = Role::EDITOR;\n")
	}
	for _, c := range []struct {
		name, path, code, finding string
		search                    CodeSearch
		verdict                   string
		review, verify, not       []string
		kept                      bool
		kind                      string
	}{
		{name: "same role under two names", path: "routes.php", code: routes, finding: locked, search: MapSearch{"app/Role.php": []byte(roleClass)}, verdict: "false_positive",
			review: []string{`<constant name="Role::EDITOR" path="app/Role.php" line="4">`, "self::EDITOR => 'Senior reviewer'"},
			verify: []string{"    3 |     // Editors; shown as", "    4 |     const EDITOR = 4;", "   10 |             self::EDITOR => 'Senior reviewer'"}},
		{name: "different roles", path: "routes.php", code: routes, search: MapSearch{"app/Role.php": []byte(roleClass)}, verdict: "confirmed",
			finding: finding("routes.php", "Authors are locked out", "The migration grants `Role::AUTHOR`, but the group only lets `Role::EDITOR` in."),
			verify:  []string{`name="Role::EDITOR"`, `name="Role::AUTHOR"`, "    5 |     const AUTHOR = 5;"}, kept: true},
		{name: "value not in the list", path: "report.php", code: report, search: MapSearch{"app/Role.php": []byte(roleClass)}, verdict: "false_positive",
			finding: finding("report.php", "Wrong name for type 4", "For type 4 the report shows an empty name."),
			review:  []string{`<constant name="Role::REPORT_TYPES"`},
			verify:  []string{"   14 |     const REPORT_TYPES = [", "   16 |         self::VIEWER,", "    6 |     const VIEWER = 6;", "    5 |     const AUTHOR = 5;"}},
		{name: "definition not found", path: "routes.php", code: routes, finding: locked, search: MapSearch{"app/User.php": []byte("<?php\n$x = Role::EDITOR;\n")}, verdict: "question",
			verify: []string{"- `Role::EDITOR`: no definition found"}, not: []string{"<constant name="}, kept: true, kind: KindQuestion},
		{name: "search cut short", path: "routes.php", code: routes, finding: locked, search: many, verdict: "question",
			verify: []string{"- `Role::EDITOR`: not found: the search was cut short"}, not: []string{"<constant name="}, kept: true, kind: KindQuestion},
		{name: "search fails", path: "routes.php", code: routes, finding: locked, search: failingSearch{}, verdict: "question",
			verify: []string{"- `Role::EDITOR`: lookup failed"}, not: []string{"<constant name="}, kept: true, kind: KindQuestion},
	} {
		for _, layout := range []string{"shared", "per_step"} {
			t.Run(c.name+"/"+layout, func(t *testing.T) {
				in := Input{Repo: defaults(), Search: c.search, Files: []diff.File{fileOf(t, c.path, diff.Added, added(c.path, c.code))}}
				in.Content = func(_ context.Context, p string) ([]byte, error) {
					if p == c.path {
						return []byte(c.code), nil
					}
					return nil, errors.New("no such file")
				}
				lim := xfLimits()
				lim.PromptLayout = layout
				verify := true
				lim.Verify = &verify
				fake := &scripted{
					review: func(llm.Request) (string, error) { return `{"files":[],"comments":[` + c.finding + `]}`, nil },
					verify: `{"verdicts":[{"id":1,"verdict":"` + c.verdict + `","reason":"r","confidence":0.9,"preexisting":false}],"missed":[]}`,
				}
				res, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet, FindingsOnly: true}).Run(context.Background(), in)
				if err != nil {
					t.Fatal(err)
				}
				var review, check string
				for _, r := range fake.requests {
					if r.Schema == verifySchema {
						check = r.Messages[len(r.Messages)-1].Content
						if k := strings.LastIndex(check, "<constants>\n"); k >= 0 { // the per-step prompt has the reviewer's first
							check = check[k:]
						}
					} else {
						review += r.Prefix + r.Messages[0].Content
					}
				}
				for _, w := range c.review {
					if !strings.Contains(review, w) {
						t.Errorf("the reviewer lacks %q:\n%s", w, review)
					}
				}
				for _, w := range c.verify {
					if !strings.Contains(check, w) {
						t.Errorf("the verifier lacks %q:\n%s", w, check)
					}
				}
				for _, w := range c.not {
					if strings.Contains(review+check, w) {
						t.Errorf("a definition is shown: %q", w)
					}
				}
				if (len(res.Findings) == 1) != c.kept || c.kept && res.Findings[0].Kind != c.kind {
					t.Errorf("findings = %+v", res.Findings)
				}
			})
		}
	}
}

func TestConstRefs(t *testing.T) {
	for line, want := range map[string]string{
		"if ($r === Role::EDITOR || $r == self::VIEWER) {": "Role::EDITOR VIEWER",
		"Role::EDITOR->value, Role::find(1), Foo::class":   "Role::EDITOR",
		"status === Status.Active && Status.of(x)":         "Status::Active",
		"if x > MAX_ROWS:":    "MAX_ROWS",
		"$x = 'NOT_A_CONST';": "",
	} {
		if got := strings.Trim(fmt.Sprint(constRefs(line, false)), "[]"); got != want {
			t.Errorf("%s: %q, want %q", line, got, want)
		}
	}
	if got := constRefs("if s == status.Done && x.Load() { var r *http.Request }", true); !slices.Equal(got, []constRef{{"status", "Done"}}) {
		t.Errorf("Go: %v", got)
	}
}

func TestConstDefinitionForms(t *testing.T) {
	for _, c := range []struct {
		code string
		line int // 0: none
	}{
		{"class A {\n    public const int DONE = 1;\n}", 2},
		{"class A {\n    CONST DONE = 1;\n}", 2},
		{"enum Status: string {\n    case DONE = 'done';\n}", 2},
		{"switch (x) {\n    case DONE:\n        break;\n}", 0},
		{"enum Status {\n    NEW,\n    DONE,\n}", 3},
		{"import {\n    DONE,\n} from './x';", 0},
		{"public enum Status {\n    DONE(\"done\");\n}", 2},
		{"class A {\n  public static final String DONE = \"done\";\n}", 2},
		{"export const Status = {\n  DONE: 'done',\n};", 2},
		{"send({\n  DONE: 'done',\n});", 0},
		{"const (\n\tNEW Status = iota\n\tDONE\n)", 3},
		{"DONE = \"done\"", 1},
		{"if x == DONE:", 0},
		{"if (x === DONE) {", 0},
		{"const y = Status.DONE;", 0},
		{"const y = DONE;", 0},
		{"define('DONE', 1);", 1},
		{"// const DONE = 1", 0},
	} {
		lines := strings.Split(c.code, "\n")
		sure, inside := defPatterns("DONE")
		got := 0
		for i := range lines {
			if isConstDef(lines, i, sure, inside) {
				got = i + 1
				break
			}
		}
		if got != c.line {
			t.Errorf("line %d, want %d:\n%s", got, c.line, c.code)
		}
	}
	// Two classes with the same constant: the named one is meant.
	in := Input{Repo: defaults(), Search: MapSearch{"a/Bill.php": []byte("<?php\nclass Bill {\n const DONE = 1;\n}\n"), "a/Task.php": []byte("<?php\nclass Task {\n const DONE = 7;\n}\n")}}
	if d := newConstLookup(in, nil).find(context.Background(), constRef{"Task", "DONE"}, "x.php"); d.path != "a/Task.php" || d.line != 3 {
		t.Errorf("%+v", d)
	}
	if d := newConstLookup(in, nil).find(context.Background(), constRef{"Order", "DONE"}, "x.php"); !strings.Contains(d.why, "not found in Order; other classes") {
		t.Errorf("%+v", d)
	}
	if d := newConstLookup(in, nil).find(context.Background(), constRef{"", "DONE"}, "x.php"); !strings.Contains(d.why, "2 constants have this name") {
		t.Errorf("%+v", d)
	}
}

// A list used close to the cited line matters too, shown or not.
func TestConstantsNearTheFinding(t *testing.T) {
	code := "<?php\nif (in_array($t, Role::REPORT_TYPES)) {\n    $x = Vendor::LIMIT;\n    save($t);\n}\n"
	f := fileOf(t, "a.php", diff.Added, added("a.php", code))
	in := Input{Repo: defaults(), Files: []diff.File{f}, Search: MapSearch{"app/Role.php": []byte(roleClass)}}
	got := constantBlock(context.Background(), in, []Finding{{Path: "a.php", StartLine: 4, EndLine: 4, Title: "T", Body: "Wrong type saved."}}, []*diff.File{&f}, nil)
	if !strings.Contains(got, `<constant name="Role::REPORT_TYPES"`) || !strings.Contains(got, "- `Vendor::LIMIT`: no definition found") {
		t.Error(got)
	}
}

// A role used everywhere is found by its class, and shown once per prompt.
func TestCommonConstant(t *testing.T) {
	repo := MapSearch{"z/Role.php": []byte(roleClass), "a/Plan.php": []byte("<?php\nclass Plan {\n const EDITOR = 1;\n}\n")}
	for i := range grepLimit + 50 {
		repo[fmt.Sprintf("f%03d.php", i)] = []byte("<?php\n$x = Role::EDITOR;\n")
	}
	in := Input{Repo: defaults(), Search: repo}
	d := newConstLookup(in, nil).find(context.Background(), constRef{"Role", "EDITOR"}, "x.php")
	if d.path != "z/Role.php" || d.line != 4 {
		t.Fatalf("%+v", d)
	}
	block := "<file>\n<constants>\n" + constNote + d.render("Role::EDITOR") + "</constants>\n<diff>\n"
	seen := map[string]bool{}
	if got := dropRepeatedConstants(block, seen); got != block {
		t.Errorf("the first one changed:\n%s", got)
	}
	if got := dropRepeatedConstants(block, seen); got != "<file>\n<diff>\n" {
		t.Errorf("shown twice:\n%s", got)
	}
}
