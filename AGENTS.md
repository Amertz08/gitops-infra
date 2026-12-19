# Agent directions

## Pull requests

When a PR is merged, delete its branch in both places:

1. Remote: `git push origin --delete <branch>`
2. Local: switch to `main`, `git pull --ff-only origin main`, then `git branch -D <branch>` (`-D` because a squash merge leaves the branch's commits looking unmerged).

Confirm the PR is merged (`gh pr view <N> --json state`) before deleting.
