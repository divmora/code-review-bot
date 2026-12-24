package review

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// File use: a finding can blame a file the change doesn't touch ("the old
// bundle still calls the removed endpoint"). That is only a problem when
// something loads the file, which neither the reviewer nor the verifier can
// see. So each such file is looked up by name, and the verifier gets what
// was found.

const (
	maxFileUses      = 8 // files looked up per verification call
	maxFileUsesNamed = 5 // places named per file
)

// folderLoaded are folders whose files frameworks and tools load without
// anything naming them: not being named says nothing about those.
var folderLoaded = setOf("migrations", "migrate", "config", "conf", "commands", "console", "tasks", "jobs", "cron", "routes", "pages", "providers",
	"listeners", "observers", "policies", "events", "middleware", "seeders", "seeds", "factories", "fixtures", "test", "tests", "__tests__", "spec",
	"lang", "locales", "locale", "i18n", "translations", "plugins", "hooks", "bin", "scripts.d", ".github", "workflows")

// loadedUnnamed are the types whose files are loaded without their names: by
// package, folder or project (Go, C#, Swift, Terraform), found by annotation
// (Java, Kotlin), or named another way (Ruby's autoload turns user_profile.rb
// into UserProfile; C files are often built by pattern).
var loadedUnnamed = setOf(".go", ".java", ".kt", ".kts", ".scala", ".groovy", ".clj", ".cs", ".fs", ".vb", ".razor", ".cshtml", ".swift", ".m", ".mm",
	".c", ".cc", ".cpp", ".cxx", ".rb", ".rake", ".erb", ".haml", ".slim", ".ex", ".exs", ".heex", ".erl", ".tf", ".tfvars", ".yml", ".yaml")

const fileUseNote = `<note>
Files the candidate findings name that this pull request does not change, and which other lines of the repository name
them, by file name or by the name without its extension. A finding whose problem lies in such a file (a stale copy, an
old bundle, something left behind) is only real when the file is used. "Named nowhere" means it is most likely unused:
the finding is then a "false_positive", unless the code shown loads such files some other way (a name built from parts)
or it is a kind of file that is used without being named: an entry page or script, configuration, a migration, a
command, a test, or anything a framework or build tool loads by folder. Being named is not proof of use either: read how.
Not searched: vendor, node_modules, third_party, dist and build folders, *.min.js, binary files, other repositories.
</note>
`

// blamedFiles are the unchanged files of the repository that a finding
// names with their path.
func blamedFiles(ctx context.Context, in Input, f Finding) []string {
	var out []string
	for _, m := range fileNameRe.FindAllString(f.Title+"\n"+f.Body, -1) {
		p := normPath(strings.SplitN(m, ":", 2)[0])
		if !strings.Contains(p, "/") || p == f.Path || slices.Contains(out, p) || !usefulTerm(baseName(p)) {
			continue
		}
		if slices.ContainsFunc(in.Files, func(c diff.File) bool { return c.Path == p || c.OldPath == p }) {
			continue
		}
		if _, err := in.Search.File(ctx, p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// fileUseBlock says for each unchanged file the findings name whether
// anything in the repository names it.
func fileUseBlock(ctx context.Context, in Input, fs []Finding) string {
	if in.Search == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, crossFileTime)
	defer cancel()
	var files []string
	for _, f := range fs {
		for _, p := range blamedFiles(ctx, in, f) {
			if !slices.Contains(files, p) && len(files) < maxFileUses {
				files = append(files, p)
			}
		}
	}
	var b strings.Builder
	for _, p := range files {
		if line := fileUse(ctx, in, p); line != "" {
			b.WriteString("- " + p + ": " + line + "\n")
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "\n<file_use>\n" + fileUseNote + b.String() + "</file_use>\n"
}

// fileUse looks a file up; "" when that says nothing about it.
func fileUse(ctx context.Context, in Input, p string) string {
	names := []string{baseName(p)}
	if stem, _, ok := strings.Cut(names[0], "."); ok && usefulTerm(stem) {
		names = append(names, stem)
	} else if moduleExts[path.Ext(p)] {
		return "" // imported by a name too short to look up
	}
	var uses []string
	seen := map[string]bool{}
	for _, n := range names {
		ms, more, err := in.Search.Grep(ctx, n, grepLimit)
		if err != nil {
			return ""
		}
		if more {
			return fmt.Sprintf("%q is in more than %d lines, too common to tell", n, grepLimit)
		}
		for _, m := range ms {
			at := fmt.Sprintf("%s:%d", m.Path, m.Line)
			if m.Path != p && !seen[at] {
				seen[at] = true
				uses = append(uses, strings.TrimSpace(matchLine(m)))
			}
		}
	}
	if len(uses) == 0 {
		if ext := strings.ToLower(path.Ext(p)); loadedUnnamed[ext] {
			return "not named elsewhere, which is normal for " + ext + " files: count it as used"
		}
		if slices.ContainsFunc(strings.Split(strings.ToLower(path.Dir(p)), "/"), func(d string) bool { return folderLoaded[d] }) {
			return "not named elsewhere, which is normal for files in its folder: count it as used"
		}
		return "named nowhere else (searched for " + strings.Join(names, ", ") + ")"
	}
	out := fmt.Sprintf("named in %s:\n  %s", plural(len(uses), "other line", "other lines"), strings.Join(uses[:min(len(uses), maxFileUsesNamed)], "\n  "))
	if in.SearchAtBase {
		out += "\n  (searched before this change)"
	}
	return out
}
