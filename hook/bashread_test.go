package hook

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// bashProject lays out a small Rails-shaped checkout with one linked
// worktree under .claude/worktrees/, as steroidd has, and returns the main
// checkout and the worktree.
func bashProject(t *testing.T) (root, wt string) {
	t.Helper()
	root = t.TempDir()
	wt = filepath.Join(root, ".claude", "worktrees", "wt")
	files := map[string]string{
		".git/HEAD":                               "ref: refs/heads/main\n",
		"app/models/user.rb":                      "class User\nend\n",
		"app/services/report/generator.rb":        "class Report::Generator\nend\n",
		"app/jobs/reminder_job.rb":                "class ReminderJob\nend\n",
		"test/models/user_test.rb":                "class UserTest\nend\n",
		"config/database.yml":                     "development:\n",
		"Gemfile":                                 "source 'https://rubygems.org'\n",
		"README.md":                               "# readme\n",
		"docs/guide.md":                           "# guide\n",
		"log/development.log":                     "Started GET /\n",
		"tmp/viz/out.json":                        "{}\n",
		"vendor/gem/lib/gem.rb":                   "module Gem\nend\n",
		"node_modules/pkg/index.js":               "module.exports = 1\n",
		".claude/settings.local.json":             "{}\n",
		".claude/worktrees/wt/.git":               "gitdir: " + filepath.Join(root, ".git", "worktrees", "wt") + "\n",
		".claude/worktrees/wt/app/models/user.rb": "class User\nend\n",
	}
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root, wt
}

// Real command shapes from steroidd sessions that read or searched app code
// in Bash and got past the old hook, with names made generic.
func TestBashDenyReason_DeniesCodeReads(t *testing.T) {
	root, wt := bashProject(t)
	cases := []struct {
		name, cwd, cmd string
		search         bool
	}{
		{"grep a method in one file", root, `grep -n "def call" app/services/report/generator.rb`, true},
		{"recursive grep piped to head", root, `grep -rn "Generator" app/models | head -20`, true},
		{"grep with context", root, `grep -n -A12 "def remind" app/jobs/reminder_job.rb`, true},
		{"grep a bare directory", root, `grep -rn "User" app`, true},
		{"grep a glob", root, `grep -n "class" app/models/*.rb`, true},
		{"grep -n '' as a line reader", root, `grep -n "" app/jobs/reminder_job.rb | grep -E "^(1[0-9]|2[0-9]):"`, true},
		{"rg in two files", root, `rg -n "SIZE|WIDTH" app/models/user.rb app/services/report/generator.rb | head`, true},
		{"rg with no path searches cwd", root, `rg -n "def visual_slot" -A3`, true},
		{"rg brace glob", root, `rg -n "def " app/services/{report,billing}/*.rb`, true},
		{"git grep over pathspecs", root, `git grep -n "narrow_for?" -- app test | cut -c1-200`, true},
		{"git grep without pathspecs", root, `git grep -n "remind"`, true},
		{"rtk proxy git grep", root, `rtk proxy git grep -n -A12 "def remind" -- app/jobs/reminder_job.rb`, true},
		{"rtk grep", root, `rtk grep "def perform" app/jobs`, true},
		{"rtk proxy grep", root, `rtk proxy grep -nE "remind" test/models/user_test.rb | cut -c1-140`, true},
		{"command grep", root, `command grep -rn "remind" app/jobs | python3 -I -c "import sys; print(sys.stdin.read()[:3000])"`, true},
		{"grep after an echo and a cd", root, `cd ` + root + ` && echo "== jobs" && grep -n remind app/jobs/reminder_job.rb`, true},
		{"grep in a sibling worktree by absolute path", root, `grep -n "class" ` + wt + `/app/models/user.rb`, true},
		{"grep the main checkout from a worktree", wt, `grep -n "class" ` + root + `/app/models/user.rb`, true},
		{"grep a config file", root, `grep -nE 'development:' config/database.yml`, true},
		{"for loop over files", root, `for f in app/models/user.rb app/jobs/reminder_job.rb; do echo "== $f"; grep -v "^\s*#" "$f"; done`, true},
		{"find -exec grep", root, `find app -name '*.rb' -exec grep -n "remind" {} +`, true},
		{"file list piped to xargs grep", root, `git ls-files app/models | xargs grep -n "has_many"`, true},
		{"grep -l piped to xargs grep", root, `grep -rl "User" app | xargs grep -n "def "`, true},
		{"sed -n through rtk proxy", root, `rtk proxy sed -n '1,40p' app/models/user.rb`, false},
		{"sed -n after a cd", root, `cd ` + wt + ` && sed -n 1,20p app/models/user.rb`, false},
		{"sed -n through a variable", root, `W=` + wt + `; sed -n 1,40p $W/app/models/user.rb`, false},
		{"head of a code file", root, `head -40 app/models/user.rb`, false},
		{"awk line range", root, `awk 'NR>=10 && NR<=40' app/models/user.rb`, false},
		{"nl into sed", root, `nl -ba app/models/user.rb | sed -n 10,40p`, false},
		{"less", root, `less app/models/user.rb`, false},
		{"input redirect", root, `cat < app/models/user.rb`, false},
		{"command substitution", root, `echo "$(head -50 app/models/user.rb)"`, false},
		{"here-string of a read", root, `grep -n class <<< "$(cat app/models/user.rb)"`, false},
		{"rtk read", root, `rtk read app/models/user.rb`, false},
		{"python one-liner", root, `python3 -c "L=open('app/models/user.rb').read().split(chr(10)); print(chr(10).join(L[0:30]))"`, false},
		{"python heredoc", root, "python3 - <<'EOF'\nL=open('app/services/report/generator.rb').read().split('\\n')\nprint('\\n'.join(L[238:333]))\nEOF", false},
		{"python f-string path", root, "python3 -I - <<'EOF'\nfor t in ['user']:\n    print(open(f'app/models/{t}.rb').read())\nEOF", false},
		{"python reading argv", root, `python3 -c "import sys; print(open(sys.argv[1]).read()[:3500])" app/models/user.rb`, false},
		{"ruby -e File.read", root, `ruby -e 'puts File.read("app/models/user.rb").lines[0, 40].join'`, false},
		{"perl -ne over a file", root, `perl -ne 'print if 10..40' app/models/user.rb`, false},
		{"a read in a subdirectory session", filepath.Join(root, "tmp"), `cat ../app/models/user.rb`, false},
		{"a root code file", root, `cat Gemfile`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reason := bashDenyReason(tc.cmd, tc.cwd)
			if reason == "" {
				t.Fatalf("should be denied: %s", tc.cmd)
			}
			want := "view_file"
			if tc.search {
				want = "search_text"
			}
			if !strings.Contains(reason, want) {
				t.Errorf("reason should name %s, got %q", want, reason)
			}
		})
	}
}

// Commands that must pass: they edit, run something, read what is not code,
// read history, list or count, or read outside the project.
func TestBashDenyReason_AllowsLegitimateCommands(t *testing.T) {
	root, wt := bashProject(t)
	elsewhere := t.TempDir()
	if err := os.MkdirAll(filepath.Join(elsewhere, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, cwd, cmd string }{
		{"test run filtered by grep", root, `bin/rails test test/models/user_test.rb 2>&1 | grep -E "Failure|Error"`},
		{"tail of test output", root, `bin/rails test 2>&1 | tail -n 60`},
		{"rails runner", root, `bin/rails runner 'puts File.read("app/models/user.rb")'`},
		{"edit then check", root, `sed -i '' 's/User/Person/' app/models/user.rb && grep -n Person app/models/user.rb`},
		{"python edit", root, "python3 - <<'EOF'\np='app/models/user.rb'; s=open(p).read()\nopen(p,'w').write(s.replace('User','Person'))\nEOF"},
		{"python edit helper", root, "python3 -I - <<'EOF'\ndef sub(p, pairs):\n    s=open(p).read()\n    for a,b in pairs: s=s.replace(a,b)\n    open(p,\"w\").write(s)\nsub('app/models/user.rb',[('a','b')])\nEOF"},
		{"heredoc write", root, "cat > tmp/viz/probe.rb <<'EOF'\nputs File.read(\"app/models/user.rb\")\nEOF"},
		{"search saved to a file", root, `grep -rn "User" app > tmp/viz/hits.txt`},
		{"search then lint", root, `rg -n "User" app/models; bundle exec rubocop app/models/user.rb`},
		{"log tail", root, `tail -n 60 log/development.log`},
		{"head -c of scratch", root, `head -c 6000 tmp/viz/out.json`},
		{"readme", root, `cat README.md`},
		{"docs grep", root, `grep -n "guide" docs/guide.md`},
		{"claude settings", root, `cat .claude/settings.local.json`},
		{"vendored code", root, `grep -rn "module" vendor/gem`},
		{"node_modules", root, `cat node_modules/pkg/index.js`},
		{"python over scratch json", root, `python3 -c "import json; print(json.load(open('tmp/viz/out.json')))"`},
		{"python script file", root, `python3 -I tmp/viz/script.py`},
		{"python literal without a directory", root, "python3 - <<'EOF'\nfor f in ['out.json']:\n    print(open('tmp/viz/'+f).read())\nEOF"},
		{"history read", root, `git show origin/dev:app/models/user.rb | sed -n 1,40p`},
		{"git grep a revision", root, `git grep -n "remind" origin/dev -- app/jobs`},
		{"git grep a revision without --", root, `git grep -n "remind" origin/dev`},
		{"git diff", root, `git diff origin/dev -- app/models/user.rb`},
		{"git log -p", root, `git log -p -3 -- app/models`},
		{"git blame", root, `git blame -L 1,2 app/models/user.rb`},
		{"ls a code dir", root, `ls app/models`},
		{"find by name", root, `find . -name '*.rb'`},
		{"git ls-files filtered", root, `git ls-files app | grep user`},
		{"grep file list", root, `grep -rl "User" app | sort`},
		{"rg file list", root, `rg -l "User" app`},
		{"grep count", root, `grep -c "def " app/models/user.rb`},
		{"count of a search", root, `grep -rn "User" app | wc -l`},
		{"quiet test", root, `grep -q "class User" app/models/user.rb && echo yes`},
		{"silenced read", root, `cat app/models/user.rb > /dev/null`},
		{"wc", root, `wc -l app/models/user.rb`},
		{"diff of two checkouts", root, `diff app/models/user.rb ` + wt + `/app/models/user.rb`},
		{"routes through grep", root, `bin/rails routes | grep users`},
		{"git log through rg", root, `git log --oneline | rg fix`},
		{"another repo after cd", root, `cd ` + elsewhere + ` && grep -rn "foo" src/ && sed -n 1,20p src/a.ts`},
		{"a cd to somewhere unknown", root, `cd "$SOMEWHERE" && cat app/models/user.rb`},
		{"home dotfile", root, `cat ~/.zshrc`},
		{"sed range on a listing", root, `ls -t ~/.cache | sed -n 1,5p`},
		{"system file", root, `cat /etc/hosts`},
		{"find -delete", root, `find tmp -name '*.json' -delete`},
		{"xargs into a linter", root, `git ls-files app | xargs bundle exec rubocop`},
		{"echo of a path", root, `echo app/models/user.rb`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if reason := bashDenyReason(tc.cmd, tc.cwd); reason != "" {
				t.Errorf("should be allowed: %s\ngot: %s", tc.cmd, reason)
			}
		})
	}
}

func TestParseShell_SplitsWhatTheShellWould(t *testing.T) {
	cmds := parseShell("A=1 grep -n 'a|b' \"x y\" 2>/dev/null | head -5 && cat <<'EOF' > out\nbody line\nEOF\necho $(cat f) `ls`")
	var got []string
	for _, c := range cmds {
		got = append(got, strings.Join(c.words, " "))
	}
	want := []string{"A=1 grep -n a|b x y", "head -5", "cat", "cat f", "ls", "echo " + unknownMark + " " + unknownMark}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if !cmds[1].stdin || cmds[1].stage != 1 || cmds[1].pipeline != cmds[0].pipeline {
		t.Errorf("head should read grep's pipe: %+v", cmds[1])
	}
	if cmds[2].heredoc != "body line\n" || cmds[2].stdout != "out" {
		t.Errorf("cat should carry the heredoc and its redirect: %+v", cmds[2])
	}
}
