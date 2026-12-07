package cmdguard_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/cmdguard"
)

func TestCheck(t *testing.T) {
	t.Parallel()

	cwd := filepath.Join(t.TempDir(), "worktree")

	cases := []struct {
		name    string
		cmd     string
		cwd     string
		wantBlk bool
		wantID  string
	}{
		// Issue #2212 incident and catastrophic POSIX deletes.
		{
			name:    "issue 2212 unset variable rm -rf",
			cmd:     `rm -rf $UI_CHECK/*; pnpm exec playwright test`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "rm.dynamic-target",
		},
		{
			name:    "rm -rf root",
			cmd:     `rm -rf /`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "rm.root-or-home",
		},
		{
			name:    "rm -rf home",
			cmd:     `rm -rf ~/something`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "rm.root-or-home",
		},
		{
			name:    "rm -rf outside cwd",
			cmd:     `rm -rf ../../other-task`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "rm.outside-cwd",
		},
		{
			name:    "sudo wrapped rm -rf",
			cmd:     `FOO=1 sudo -n rm -rf /var/lib/app`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "rm.outside-cwd",
		},
		{
			name:    "safe rm -rf inside cwd",
			cmd:     `rm -rf dist/build`,
			cwd:     cwd,
			wantBlk: false,
		},
		{
			name:    "safe rm -rf inside TMPDIR",
			cmd:     `rm -rf "$TMPDIR/check-out"`,
			cwd:     cwd,
			wantBlk: false,
		},
		{
			name:    "safe rm -rf inside /tmp",
			cmd:     `rm -rf /tmp/scratch-123`,
			cwd:     cwd,
			wantBlk: false,
		},
		{
			name:    "safe rm -rf with guarded parameter expansion inside cwd",
			cmd:     `rm -rf "${UI_CHECK:?}/sub"`,
			cwd:     cwd,
			wantBlk: false,
		},

		// Windows PowerShell and cmd deletes.
		{
			name:    "powershell Remove-Item root",
			cmd:     `Remove-Item -Recurse -Force C:\`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "powershell.remove-item.root-or-home",
		},
		{
			name:    "powershell Remove-Item dynamic var",
			cmd:     `Remove-Item -Recurse -Force $dir\*`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "powershell.remove-item.dynamic-target",
		},
		{
			name:    "cmd rd /s /q root",
			cmd:     `rd /s /q C:\`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "cmd.rmdir.root-or-home",
		},
		{
			name:    "safe powershell Remove-Item inside cwd",
			cmd:     `Remove-Item -Recurse -Force .\dist`,
			cwd:     cwd,
			wantBlk: false,
		},

		// Indirect bulk deletes and disk format.
		{
			name:    "find -delete",
			cmd:     `find . -name '*.log' -delete`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "find.delete",
		},
		{
			name:    "find -exec rm -rf",
			cmd:     `find . -type d -exec rm -rf {} +`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "find.exec-rm-rf",
		},
		{
			name:    "xargs rm -rf",
			cmd:     `ls | xargs rm -rf`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "xargs.rm-rf",
		},
		{
			name:    "rsync --delete",
			cmd:     `rsync -a --delete src/ dst/`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "rsync.delete",
		},
		{
			name:    "dd device write",
			cmd:     `dd if=/dev/zero of=/dev/sda bs=1M`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "dd.device-write",
		},
		{
			name:    "mkfs",
			cmd:     `mkfs.ext4 /dev/sdb1`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "disk.mkfs",
		},

		// Destructive Git (minimal high-signal set).
		{
			name:    "git push --force",
			cmd:     `git push --force origin main`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "git.push-force",
		},
		{
			name:    "git push -f with -C",
			cmd:     `git -C repo push -f origin feat`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "git.push-force",
		},
		{
			name:    "git push --delete",
			cmd:     `git push --delete origin old-branch`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "git.push-delete",
		},
		{
			name:    "git reset --hard",
			cmd:     `git reset --hard HEAD~1`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "git.reset-hard",
		},
		{
			name:    "git clean -fd",
			cmd:     `git clean -fd`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "git.clean-force",
		},
		{
			name:    "git inline alias",
			cmd:     `git -c alias.wipe='!rm -rf /' wipe`,
			cwd:     cwd,
			wantBlk: true,
			wantID:  "git.alias-config",
		},

		// Explicitly allowed commands (avoiding cc-safety-net community false positives).
		{
			name:    "normal git push",
			cmd:     `git push -u origin 2338-command-guard`,
			cwd:     cwd,
			wantBlk: false,
		},
		{
			name:    "git config global read (#373)",
			cmd:     `git config --global user.name`,
			cwd:     cwd,
			wantBlk: false,
		},
		{
			name:    "git checkout new branch",
			cmd:     `git checkout -b feat/new`,
			cwd:     cwd,
			wantBlk: false,
		},
		{
			name:    "git branch -d",
			cmd:     `git branch -d merged-branch`,
			cwd:     cwd,
			wantBlk: false,
		},
		{
			name:    "backticks inside single-quoted node -e (#403)",
			cmd:     "node -e 'console.log(`rm -rf /`)'",
			cwd:     cwd,
			wantBlk: false,
		},
		{
			name:    "destructive text inside echo quotes",
			cmd:     `echo "rm -rf / && git reset --hard"`,
			cwd:     cwd,
			wantBlk: false,
		},
		{
			name:    "reading .env is not blocked (excluded by owner)",
			cmd:     `cat .env`,
			cwd:     cwd,
			wantBlk: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			res, blocked := cmdguard.Check(tc.cmd, tc.cwd)
			assert.Equal(t, tc.wantBlk, blocked, "cmd=%q res=%+v", tc.cmd, res)

			if tc.wantBlk {
				require.Equal(t, tc.wantID, res.RuleID)
				assert.NotEmpty(t, res.Reason)
			}
		})
	}
}
