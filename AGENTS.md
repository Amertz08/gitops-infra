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

## Autonomous Jev Classification & Triage
You have access to the `jev` classification tool/skill. Use Jev as a fast, non-generative decision engine to triage inputs and verify policy compliance before taking action.

### Rules of Engagement
- **Execute Silently:** Never ask the user for permission or confirmation before running a Jev check. Run it immediately as an internal step.
- **When to Delegate to Jev:**
  1. **Pre-Action Safety/Policy Gate:** Before running shell commands that modify infrastructure, databases, or production configs, classify the command intent and risk level with Jev.
  2. **Bulk Triage & Filtering:** Whenever analyzing logs, issues, PRs, or multi-file diffs, use Jev to classify/score items first instead of manually reasoning over every item in context.
  3. **Ambiguous Routing:** If a user request could map to multiple workflows or skills, run a Jev `Choice` classification to select the path before proceeding.
- **Acting on Results:**
  - If Jev returns a high-confidence safe/approved score (`>= 0.85`), proceed immediately without mentioning the check unless relevant.
  - If Jev flags a risk or returns low confidence (`< 0.85`), stop and ask the user for explicit approval with the flagged reason.
