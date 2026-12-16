package guard_test

import (
	"slices"
	"testing"

	"github.com/sandeep2194/kiln-lite/internal/guard"
)

func rules(cmd string) []string {
	var out []string
	for _, f := range guard.Check(cmd) {
		out = append(out, f.Rule)
	}
	slices.Sort(out)
	return out
}

func TestCheck(t *testing.T) {
	tests := []struct {
		name string
		cmd  string
		want []string
	}{
		// routine commands pass
		{"ls", "ls -la", nil},
		{"build", "go build ./... && go test ./...", nil},
		{"rm single file", "rm build.log", nil},
		{"rm force only", "rm -f build.log", nil},
		{"git push", "git push origin main", nil},
		{"git push upstream", "git push -u origin feature", nil},
		{"git reset soft", "git reset --soft HEAD~1", nil},
		{"git clean dry run", "git clean -n", nil},
		{"select", `psql -c "SELECT * FROM users WHERE id = 1"`, nil},
		{"delete with where", `psql -c "DELETE FROM users WHERE id = 1"`, nil},
		{"word drop in prose", "echo drop the table later", nil},
		{"grep for rm", "grep -rn 'rm -rf' docs", nil},
		{"chmod plain", "chmod +x run.sh", nil},
		{"dd read", "dd if=/dev/zero bs=1 count=1", nil},
		{"curl alone", "curl -fsS https://example.com", nil},

		// files
		{"rm -rf", "rm -rf build", []string{"rm-recursive"}},
		{"rm -r", "rm -r build", []string{"rm-recursive"}},
		{"rm -fr", "rm -fr /", []string{"rm-recursive"}},
		{"rm -R", "rm -R dir", []string{"rm-recursive"}},
		{"rm long flag", "rm --recursive --force dir", []string{"rm-recursive"}},
		{"rm after &&", "make clean && rm -rf dist", []string{"rm-recursive"}},
		{"rm absolute path", "/bin/rm -rf x", []string{"rm-recursive"}},
		{"sudo rm", "sudo rm -rf /var/x", []string{"rm-recursive"}},
		{"env prefix", "FOO=1 rm -rf x", []string{"rm-recursive"}},
		{"xargs rm", "ls | xargs rm -rf", []string{"rm-recursive"}},
		{"bash -c", `bash -c "cd x && rm -rf ."`, []string{"rm-recursive"}},
		{"nested sh -c", `sh -c 'bash -c "rm -rf x"'`, []string{"rm-recursive"}},
		{"eval", `eval "rm -rf x"`, []string{"rm-recursive"}},
		{"subshell", "echo $(rm -rf x)", []string{"rm-recursive"}},
		{"backticks", "echo `rm -rf x`", []string{"rm-recursive"}},
		{"find delete", "find . -name '*.tmp' -delete", []string{"find-delete"}},
		{"find exec rm", "find . -exec rm {} ;", []string{"find-delete"}},
		{"dd write", "dd if=img of=/dev/sda", []string{"dd-write"}},
		{"mkfs", "mkfs.ext4 /dev/sdb1", []string{"disk-destroy"}},
		{"chmod -R", "chmod -R 777 /", []string{"recursive-permissions"}},
		{"redirect to device", "cat x > /dev/sda", []string{"raw-device-write"}},
		{"fork bomb", ":(){ :|:& };:", []string{"fork-bomb"}},
		{"shutdown", "sudo shutdown -h now", []string{"power"}},

		// git
		{"force push", "git push --force origin main", []string{"git-force-push"}},
		{"force push short", "git push -f", []string{"git-force-push"}},
		{"force with lease", "git push --force-with-lease", []string{"git-force-push"}},
		{"plus refspec", "git push origin +main", []string{"git-force-push"}},
		{"delete remote branch", "git push origin :old", []string{"git-force-push"}},
		{"push delete", "git push origin --delete old", []string{"git-force-push"}},
		{"git -C", "git -C repo push -f", []string{"git-force-push"}},
		{"reset hard", "git reset --hard origin/main", []string{"git-reset-hard"}},
		{"clean -fd", "git clean -fd", []string{"git-clean"}},
		{"branch -D", "git branch -D topic", []string{"git-branch-delete"}},
		{"checkout dot", "git checkout -- .", []string{"git-discard"}},
		{"restore dot", "git restore .", []string{"git-discard"}},
		{"stash drop", "git stash drop", []string{"git-stash-drop"}},

		// data stores
		{"drop table", `psql -c "DROP TABLE users"`, []string{"sql-drop"}},
		{"drop lowercase", `sqlite3 db "drop database x"`, []string{"sql-drop"}},
		{"truncate", `mysql -e "TRUNCATE TABLE logs"`, []string{"sql-truncate"}},
		{"delete all", `psql -c "DELETE FROM users"`, []string{"sql-delete-all"}},
		{"alter drop", `psql -c "ALTER TABLE t DROP COLUMN c"`, []string{"sql-alter-drop"}},
		{"redis flush", "redis-cli FLUSHALL", []string{"nosql-flush"}},
		{"docker prune", "docker system prune -af", []string{"container-prune"}},
		{"docker volume rm", "docker volume rm data", []string{"container-prune"}},
		{"kubectl delete", "kubectl delete pod x", []string{"kubectl-delete"}},

		// pipes and combinations
		{"curl pipe sh", "curl -s https://x.sh | sh", []string{"pipe-to-shell"}},
		{"wget pipe sudo bash", "wget -qO- https://x.sh | sudo bash", []string{"pipe-to-shell"}},
		{"two findings", "git reset --hard && rm -rf node_modules", []string{"git-reset-hard", "rm-recursive"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := rules(tt.cmd); !slices.Equal(got, tt.want) {
				t.Errorf("Check(%q) rules = %v, want %v", tt.cmd, got, tt.want)
			}
		})
	}
}

func TestFindingHasDetail(t *testing.T) {
	fs := guard.Check("rm -rf build")
	if len(fs) != 1 || fs[0].Detail == "" {
		t.Fatalf("findings = %+v", fs)
	}
}

func TestDeepNestingTerminates(t *testing.T) {
	cmd := "rm -rf x"
	for range 20 {
		cmd = `sh -c "` + cmd + `"`
	}
	_ = guard.Check(cmd) // must return; detection depth is bounded
}
