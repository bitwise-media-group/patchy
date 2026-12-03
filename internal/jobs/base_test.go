// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package jobs

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The synthetic base holds every file in the archive, including ones that are
// tracked upstream but match a .gitignore rule, so a fix to such a file
// reaches the changeset however commit.sh stages it (issue #760).
func TestBaseCommitKeepsTrackedIgnoredFiles(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	tests := []struct {
		name   string
		commit string
	}{
		// The prompt's contract: stage named paths, then commit.
		{"staged by path", "git add src/app/index.js\ngit commit -qm 'fix(security): escape'"},
		// A looser script must not drop the edit without a word.
		{"commit -a", "git commit -qam 'fix(security): escape'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := t.TempDir()
			// The archive: the repository ignores *.js but tracks this one.
			writeFile(t, repo, ".gitignore", "*.js\n")
			writeFile(t, repo, "src/app/index.js", "render(input);\n")
			writeFile(t, repo, "README.md", "app\n")

			sh(t, repo, "set -eu\n"+baseCommitScript)
			if files := sh(t, repo, "git ls-files"); !strings.Contains(files, "src/app/index.js") {
				t.Fatalf("base commit tracks %q, want the ignored-but-tracked src/app/index.js", files)
			}

			// The agent's fix, plus build output the ignore rule is for.
			writeFile(t, repo, "src/app/index.js", "render(escape(input));\n")
			writeFile(t, repo, "dist/bundle.js", "built\n")
			sh(t, repo, "set -eu\n"+tt.commit)

			if got := sh(t, repo, "git diff --name-only HEAD~1 HEAD"); got != "src/app/index.js" {
				t.Errorf("committed %q, want only src/app/index.js", got)
			}
			if got := sh(t, repo, "git status --porcelain"); got != "" {
				t.Errorf("working tree after commit = %q, want clean", got)
			}
		})
	}
}

// sh runs script in dir with git isolated from the host's configuration,
// returning trimmed stdout.
func sh(t *testing.T, dir, script string) string {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"HOME="+t.TempDir(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=patchy", "GIT_AUTHOR_EMAIL=patchy@invalid",
		"GIT_COMMITTER_NAME=patchy", "GIT_COMMITTER_EMAIL=patchy@invalid",
		"PATCHY_BASE_SHA=0123456789abcdef0123456789abcdef01234567",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
