package review

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
)

const syncJob = `<?php
class SyncJob {
    public function handle() {
        foreach ($this->rows() as $row) {
            try {
                $this->writeRow($row);
            } catch (Throwable $e) {
                $errors++;
            }
        }
        $run->update([
            'status' => 'completed',
            'error_count' => $errors,
        ]);
    }
}
`

// lateFinding is on the catch: it names no field and no reader.
const lateFinding = `{"path":"app/SyncJob.php","start_line":7,"end_line":9,"severity":"major","category":"reliability","title":"Failed rows are lost",` +
	`"body":"` + "`writeRow()`" + ` errors are only counted, so the run counts as the last successful sync and the rows are never retried.","confidence":0.9}`

func reader(cond string) string {
	return "<?php\nclass RunRepository {\n    public function lastGood(): ?Run\n    {\n        $q = Run::query()->latest();\n        $q->where('status', 'completed');\n" +
		cond + "        return $q->first();\n    }\n\n    public function unrelated() {\n        return 1;\n    }\n}\n"
}

func added(path, content string) string {
	return "@@ -0,0 +1," + strconv.Itoa(strings.Count(content, "\n")) + " @@\n+" + strings.ReplaceAll(strings.TrimSuffix(content, "\n"), "\n", "\n+") + "\n"
}

func TestStateReadersForLaterEffects(t *testing.T) {
	guard := "        $q->where('error_count', 0);\n"
	for _, c := range []struct {
		name          string
		changed, repo map[string]string // besides the job
		noContent     bool
		verdict       string
		want, not     []string
		kept          bool
		kind          string
	}{
		{name: "guard in another changed file", changed: map[string]string{"app/RunRepository.php": reader(guard)}, verdict: "false_positive",
			want: []string{`<code path="app/RunRepository.php"`, "    7 |         $q->where('error_count', 0);", "    3 |     public function lastGood"}, not: []string{"unrelated"}},
		{name: "guard, only the diff", changed: map[string]string{"app/RunRepository.php": reader(guard)}, noContent: true, verdict: "false_positive",
			want: []string{"    7 |         $q->where('error_count', 0);"}},
		{name: "reader checks only the status", changed: map[string]string{"app/RunRepository.php": reader("")}, verdict: "confirmed",
			want: []string{"    6 |         $q->where('status', 'completed');"}, kept: true},
		{name: "guard in an unchanged file", repo: map[string]string{"app/RunRepository.php": reader(guard), "tests/RunTest.php": reader(guard)}, verdict: "false_positive",
			want: []string{`<code path="app/RunRepository.php"`, "    7 |         $q->where('error_count', 0);"}, not: []string{"tests/RunTest.php"}},
		{name: "reader not shown", changed: map[string]string{"app/Other.php": "<?php\nfunction other() {\n}\n"}, verdict: "question",
			want: []string{"(no reader found"}, kept: true, kind: KindQuestion},
	} {
		for _, layout := range []string{"shared", "per_step"} {
			t.Run(c.name+"/"+layout, func(t *testing.T) {
				now := map[string]string{"app/SyncJob.php": syncJob}
				for p, s := range c.changed {
					now[p] = s
				}
				in := Input{Repo: defaults()}
				for _, p := range sortedMapKeys(now) {
					in.Files = append(in.Files, fileOf(t, p, diff.Added, added(p, now[p])))
				}
				in.Content = func(_ context.Context, p string) ([]byte, error) {
					if s, ok := now[p]; ok && !c.noContent {
						return []byte(s), nil
					}
					return nil, errors.New("no such file")
				}
				if c.repo != nil {
					repo := MapSearch{}
					for p, s := range c.repo {
						repo[p] = []byte(s)
					}
					in.Search = repo
				}
				lim := limits()
				lim.PromptLayout = layout
				fake := &scripted{
					review: func(r llm.Request) (string, error) { return `{"files":[],"comments":[` + lateFinding + `]}`, nil },
					verify: `{"verdicts":[{"id":1,"verdict":"` + c.verdict + `","reason":"r","confidence":0.9,"preexisting":false}],"missed":[]}`,
				}
				res, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet, FindingsOnly: true}).Run(context.Background(), in)
				if err != nil {
					t.Fatal(err)
				}
				block := ""
				for _, r := range fake.requests {
					if r.Schema == verifySchema {
						_, block, _ = strings.Cut(r.Messages[len(r.Messages)-1].Content, "\n<state_readers>\n")
						block, _, _ = strings.Cut(block, "</state_readers>")
					}
				}
				for _, w := range c.want {
					if !strings.Contains(block, w) {
						t.Errorf("lacks %q:\n%s", w, block)
					}
				}
				for _, w := range c.not {
					if strings.Contains(block, w) {
						t.Errorf("has %q:\n%s", w, block)
					}
				}
				if (len(res.Findings) == 1) != c.kept || c.kept && res.Findings[0].Kind != c.kind {
					t.Errorf("findings = %+v", res.Findings)
				}
			})
		}
	}
}

// Among files with a field of the same name, the one about the same model is
// shown, also when the bug is that it never checks the field.
func TestStateReadersOfTheSameModel(t *testing.T) {
	job := "<?php\nclass Notify {\n    public function handle() {\n        CallLog::create([\n            'status' => 'failed',\n            'send_status' => 0,\n        ]);\n    }\n}\n"
	repo := MapSearch{
		"app/Pick.php":                        []byte("<?php\nclass Pick {\n    public function due() {\n        return User::whereNotIn('id', CallLog::pluck('user_id'))->get();\n    }\n}\n"),
		"database/migrations/1_call_logs.php": []byte("<?php\nif (x) {\n$t->integer('send_status');\n}\n"),
	}
	for i := range 9 {
		repo[fmt.Sprintf("app/A%d.php", i)] = []byte("<?php\nclass Other {\n    public function x() {\n        if ($mail->send_status > 0) { return 1; }\n    }\n}\n")
	}
	f := fileOf(t, "app/Notify.php", diff.Added, added("app/Notify.php", job))
	in := Input{Repo: defaults(), Search: repo, Files: []diff.File{f}}
	got := stateBlock(context.Background(), in, []Finding{{Path: "app/Notify.php", StartLine: 5, EndLine: 5, Body: "The next run never retries this user."}},
		[]*diff.File{&f}, map[string]string{"app/Notify.php": job}, 9000)
	if i, j := strings.Index(got, "app/Pick.php"), strings.Index(got, "app/A0.php"); i < 0 || j < i || strings.Contains(got, "migrations/") {
		t.Error(got)
	}
}

// The query names the short field and the table on different lines.
func TestStateReadersInSQL(t *testing.T) {
	send := "package sms\n\nfunc markSent(id int) {\n\tdb.Exec(`UPDATE sms_outbox SET status = $1`, db.StatusSent)\n}\n"
	repo := MapSearch{
		"store/due.go":  []byte("package store\n\nfunc due(limit int) {\n\trows := db.Query(`\n\t\tSELECT id\n\t\tFROM sms_outbox\n\t\tWHERE status = $1\n\t\tLIMIT $2`, st, limit)\n}\n"),
		"store/user.go": []byte("package store\n\nfunc users() {\n\tif u.status == 1 {\n\t}\n}\n"),
	}
	f := fileOf(t, "sms/send.go", diff.Added, added("sms/send.go", send))
	in := Input{Repo: defaults(), Search: repo, Files: []diff.File{f}}
	got := stateBlock(context.Background(), in, []Finding{{Path: "sms/send.go", StartLine: 4, EndLine: 4, Body: "The next run sends it again."}},
		[]*diff.File{&f}, map[string]string{"sms/send.go": send}, 9000)
	if !strings.Contains(got, "WHERE status = $1") || strings.Contains(got, "store/user.go") {
		t.Error(got)
	}
}

// One large file doesn't take every place, and the reader that tests the
// constant that was written comes first.
func TestPickReaders(t *testing.T) {
	var rs []stateReader
	for i := range 9 {
		rs = append(rs, stateReader{path: "big.php", line: i})
	}
	for i := range rs {
		rs[i].from = i
	}
	rs = append(rs, stateReader{path: "x.php", rank: 1, exact: true}, stateReader{path: "y.php", fit: 2}, stateReader{path: "z.php", fit: 1})
	got := ""
	for _, r := range pickReaders(rs) {
		got += r.path + " "
	}
	if got != "x.php big.php big.php big.php z.php y.php " {
		t.Error(got)
	}
}

// Code that names no field doesn't use up its file's places before the
// functions that test the field, but gets one when there is room.
func TestPickReadersBareLast(t *testing.T) {
	got := pickReaders([]stateReader{
		{path: "a.php", from: 1, fit: 1}, {path: "a.php", from: 2, fit: 1},
		{path: "a.php", from: 3}, {path: "a.php", from: 4, rank: 1}, {path: "a.php", from: 5, rank: 2},
	})
	if len(got) != 3 || got[0].from != 3 || got[1].from != 4 || got[2].from != 5 {
		t.Errorf("%+v", got)
	}
	got = pickReaders([]stateReader{{path: "a.php", from: 1, fit: 1}, {path: "a.php", from: 2}})
	if len(got) != 2 {
		t.Errorf("%+v", got)
	}
}

// The class of a constant is what the state is about.
func TestStateSubjects(t *testing.T) {
	var w writtenState
	w.scan("$log->update(['status' => BillPush::FAILED]);")
	if len(w.subjects) != 1 || w.subjects[0] != "BillPush" {
		t.Errorf("%q", w.subjects)
	}
}

func TestReadRank(t *testing.T) {
	for line, want := range map[string]int{
		"$run->status = 'done';":          2,
		"$x = $run->error_count;":         1,
		"'error_count' => $errors,":       1,
		"if ($run->error_count > 0) {":    0,
		"$q->where('error_count', 0);":    0,
		"return $run->error_count === 0;": 0,
	} {
		if got := readRank(line); got != want {
			t.Errorf("%s: %d, want %d", line, got, want)
		}
	}
}

func TestStateWritten(t *testing.T) {
	for line, want := range map[string]string{
		"$run->error_count += 1;":                     "error_count|",
		"  self.last_synced_at = now()":               "last_synced_at|",
		"run.Status = RunStatus.Completed":            "Completed|Status",
		"'state' => 'done',":                          "|state,done",
		"repo.update(status=\"done\", failed_rows=n)": "failed_rows|status,done",
		"UPDATE runs SET sync_state = 'done'":         "sync_state|done",
		"if (run.errorCount == 0) {":                  "|",
		"$rows = load();":                             "|",
		"// run.error_count = 1":                      "|",
		"row.State = db.StatusSent":                   "StatusSent|State",
		"const status = 'done';":                      "|status,done",
		"slog.Info(\"x\", \"run_state\": run.id)":     "|",
		"  ErrorCount: failed,":                       "ErrorCount|",
	} {
		var w writtenState
		w.scan(line)
		if got := strings.Join(w.names, ",") + "|" + strings.Join(w.weak, ","); got != want {
			t.Errorf("%s: %s, want %s", line, got, want)
		}
	}
	w := writtenState{names: []string{"error_count"}, weak: []string{"status", "done"}}
	for line, want := range map[string]bool{"run.errorCount > 0": true, "WHERE status = 'done'": true, "return status;": false} {
		if w.reads(line) != want {
			t.Errorf("reads(%q) != %v", line, want)
		}
	}
}

func TestClaimsLater(t *testing.T) {
	for s, want := range map[string]bool{
		"The next sync run will skip these rows.":           true,
		"This counts as successful.":                        true,
		"The watermark advances past the failed rows.":      true,
		"The run is treated as the last completed one.":     true,
		"`id` can be nil here, which panics.":               false,
		"The SQL is built from the request's `name` field.": false,
	} {
		if claimsLater(Finding{Title: "T", Body: s}) != want {
			t.Errorf("%q: want %v", s, want)
		}
	}
	// Others' prompts stay as they are.
	if got := stateBlock(context.Background(), Input{}, []Finding{{Path: "a.go", Body: "x is nil"}}, nil, nil, 9000); got != "" {
		t.Error(got)
	}
}
