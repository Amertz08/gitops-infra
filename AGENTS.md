# Agent directions

## Making changes

Never commit directly to `main`. To change anything:

1. `git checkout main && git pull --ff-only origin main` so the branch starts from the most recent `main`.
2. `git checkout -b <branch>` and make the changes there.
3. Push the branch and open a PR against `main`.

## Pull requests

When a PR is merged, delete its branch in both places:

1. Remote: `git push origin --delete <branch>`
2. Local: switch to `main`, `git pull --ff-only origin main`, then `git branch -D <branch>` (`-D` because a squash merge leaves the branch's commits looking unmerged).

Confirm the PR is merged (`gh pr view <N> --json state`) before deleting.
